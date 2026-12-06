package server

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"usdm-preview/internal/model"
	"usdm-preview/internal/parser"
	"usdm-preview/internal/render"
)

//go:embed templates/index.html
var templateFS embed.FS

var indexTmpl = template.Must(template.ParseFS(templateFS, "templates/index.html"))

// SSEBroker は接続中の Server-Sent Events クライアントを管理し、リロード通知を配信する。
type SSEBroker struct {
	mu      sync.Mutex
	clients map[chan int64]struct{}
}

// NewSSEBroker は初期化済みの SSEBroker を生成して返す。
//
// 戻り値:
//   - *SSEBroker: 新規作成されたブロッカーインスタンス
func NewSSEBroker() *SSEBroker {
	return &SSEBroker{
		clients: make(map[chan int64]struct{}),
	}
}

// subscribe は新しい SSE クライアント用の通知チャネルを登録して返す。
//
// 戻り値:
//   - chan int64: 更新バージョン番号を受信するバッファ付きチャネル
func (b *SSEBroker) subscribe() chan int64 {
	ch := make(chan int64, 1)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

// unsubscribe は登録済みの SSE クライアント用チャネルを解除してクローズする。
//
// 引数:
//   - ch: 解除対象の通知チャネル
func (b *SSEBroker) unsubscribe(ch chan int64) {
	b.mu.Lock()
	delete(b.clients, ch)
	b.mu.Unlock()
	close(ch)
}

// Notify は接続中のすべての SSE クライアントへ最新のバージョン番号を非ブロッキングで通知する。
// 未読の古いバージョンがバッファに残っている場合は差し替えて最新値を届ける。
//
// 引数:
//   - version: クライアントへ送信する更新バージョン番号
func (b *SSEBroker) Notify(version int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.clients {
		select {
		case ch <- version:
		default:
			// 未消費の古い通知を捨てて最新のバージョン番号を投入する
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- version:
			default:
			}
		}
	}
}

// PreviewState は /api/preview が返す JSON レスポンス構造を表す。
type PreviewState struct {
	HTML         string           `json:"html"`
	Error        string           `json:"error"`
	Warnings     []parser.Warning `json:"warnings"`
	Stats        model.Stats      `json:"stats"`
	UpdatedAt    string           `json:"updatedAt"`
	AssetVersion int64            `json:"assetVersion"`
	FileName     string           `json:"fileName"`
}

// Server は USDM プレビュー画面、JSON 状態 API、SSE ストリーム、および安全なローカル画像配信を提供する。
type Server struct {
	yamlPath     string
	baseDir      string
	scheme       model.IDScheme
	broker       *SSEBroker
	onSyncImages func([]string)

	mu             sync.RWMutex
	lastValidDoc   *model.Document
	lastValidHTML  string
	lastValidStats model.Stats
	lastWarnings   []parser.Warning
	lastError      string
	assetVersion   int64
	updatedAt      time.Time
}

// New は指定された YAML ファイルを対象とする Server を生成し、初回のパースと HTML 描画を実行する。
//
// 引数:
//   - yamlPath: プレビュー対象の USDM YAML ファイルパス
//   - scheme: ID 自動採番フォーマット設定
//   - onSyncImages: YAML 解析成功時にローカル画像パス一覧を通知するフック（nil 可）
//
// 戻り値:
//   - *Server: 初期化済みの Server インスタンス
//   - error: yamlPath の絶対パス解決に失敗した場合のエラー
func New(yamlPath string, scheme model.IDScheme, onSyncImages func([]string)) (*Server, error) {
	absYAML, err := filepath.Abs(yamlPath)
	if err != nil {
		return nil, fmt.Errorf("対象パスの解決に失敗しました: %w", err)
	}
	s := &Server{
		yamlPath:     absYAML,
		baseDir:      filepath.Dir(absYAML),
		scheme:       scheme,
		broker:       NewSSEBroker(),
		onSyncImages: onSyncImages,
		assetVersion: 1,
	}
	s.Reload(true)
	return s, nil
}

// SetSyncImagesHook は YAML のパース成功時にローカル画像パス一覧を受け取るコールバックを登録する。
//
// 引数:
//   - fn: 監視対象画像の同期に使用するコールバック関数
func (s *Server) SetSyncImagesHook(fn func([]string)) {
	s.mu.Lock()
	s.onSyncImages = fn
	s.mu.Unlock()
}

// CurrentLocalImages は直近の有効な USDM ドキュメント内で参照されている安全なローカル画像パスを返す。
//
// 戻り値:
//   - []string: 監視対象にすべきローカル画像絶対パスのスライス（未読み込み時は nil）
func (s *Server) CurrentLocalImages() []string {
	s.mu.RLock()
	doc := s.lastValidDoc
	baseDir := s.baseDir
	s.mu.RUnlock()
	if doc == nil {
		return nil
	}
	_, imgs := parser.ValidateDocument(doc, baseDir)
	return imgs
}

// Reload はファイル変更に応じて YAML の再パースおよび HTML の再描画を行い、SSE クライアントへ通知する。
// YAML 構文エラーが発生した場合は lastError を設定しつつ直前の有効な USDM HTML を保持する。
//
// 引数:
//   - yamlChanged: YAML ファイル自体が変更された場合は true、画像のみ更新された場合は false
func (s *Server) Reload(yamlChanged bool) {
	s.mu.Lock()
	s.assetVersion++
	ver := s.assetVersion
	now := time.Now()
	s.updatedAt = now
	existingDoc := s.lastValidDoc
	hook := s.onSyncImages
	s.mu.Unlock()

	if !yamlChanged && existingDoc != nil {
		// 画像のみ変更された場合は YAML を再読込せず、キャッシュバスティング番号を更新して再検証・再描画する
		warnings, _ := parser.ValidateDocument(existingDoc, s.baseDir)
		htmlStr, err := render.RenderHTML(existingDoc, render.Options{
			BaseDir:      s.baseDir,
			AssetVersion: ver,
		})
		if err == nil {
			s.mu.Lock()
			if s.lastError == "" {
				s.lastWarnings = warnings
			}
			s.lastValidHTML = htmlStr
			s.mu.Unlock()
		}
		s.broker.Notify(ver)
		return
	}

	res, err := parser.ParseFile(s.yamlPath, s.scheme)
	if err != nil {
		// 構文エラー等では直前の lastValidHTML を上書きせずエラー表示のみ更新する
		s.mu.Lock()
		s.lastError = err.Error()
		s.mu.Unlock()
		s.broker.Notify(ver)
		return
	}

	htmlStr, renderErr := render.RenderHTML(res.Document, render.Options{
		BaseDir:      s.baseDir,
		AssetVersion: ver,
	})
	if renderErr != nil {
		s.mu.Lock()
		s.lastError = renderErr.Error()
		s.mu.Unlock()
		s.broker.Notify(ver)
		return
	}

	s.mu.Lock()
	s.lastValidDoc = res.Document
	s.lastValidHTML = htmlStr
	s.lastValidStats = res.Stats
	s.lastWarnings = res.Warnings
	s.lastError = ""
	s.mu.Unlock()

	if hook != nil {
		hook(res.LocalImages)
	}
	s.broker.Notify(ver)
}

// Handler はプレビューサーバーの全ルートを登録した http.Handler を返す。
//
// 戻り値:
//   - http.Handler: "/", "/api/preview", "/events", "/assets", "/healthz" を処理するマルチプレクサ
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/preview", s.handleAPIPreview)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("/assets", s.handleAssets)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// snapshot は現在のサーバー状態を読み取りロック下で安全に複製し PreviewState として返す。
//
// 戻り値:
//   - PreviewState: 現時点の HTML・エラー・警告・統計情報のスナップショット
func (s *Server) snapshot() PreviewState {
	s.mu.RLock()
	defer s.mu.RUnlock()

	warnings := make([]parser.Warning, len(s.lastWarnings))
	copy(warnings, s.lastWarnings)

	updated := ""
	if !s.updatedAt.IsZero() {
		updated = s.updatedAt.Format("15:04:05")
	}
	htmlBody := s.lastValidHTML
	if htmlBody == "" {
		htmlBody = `<div class="empty-state">有効な USDM データがまだ読み込まれていません。</div>`
	}

	return PreviewState{
		HTML:         htmlBody,
		Error:        s.lastError,
		Warnings:     warnings,
		Stats:        s.lastValidStats,
		UpdatedAt:    updated,
		AssetVersion: s.assetVersion,
		FileName:     filepath.Base(s.yamlPath),
	}
}

// handleIndex はルートパス ("/") のリクエストに対して埋め込み HTML シェルを描画して返す。
//
// 引数:
//   - w: HTTP レスポンスライター
//   - r: HTTP リクエスト
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	snap := s.snapshot()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = indexTmpl.Execute(w, struct {
		Title     string
		FileName  string
		BodyHTML  template.HTML
		Error     string
		Warnings  []parser.Warning
		Stats     model.Stats
		UpdatedAt string
	}{
		Title:     snap.FileName,
		FileName:  snap.FileName,
		BodyHTML:  template.HTML(snap.HTML),
		Error:     snap.Error,
		Warnings:  snap.Warnings,
		Stats:     snap.Stats,
		UpdatedAt: snap.UpdatedAt,
	})
}

// handleAPIPreview は現在のプレビュー状態（HTML・エラー・警告・統計）を JSON で返す。
//
// 引数:
//   - w: HTTP レスポンスライター
//   - r: HTTP リクエスト
func (s *Server) handleAPIPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snap := s.snapshot()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(snap)
}

// handleEvents は Server-Sent Events (/events) ストリームを張り、更新通知および定期ハートビートを送信する。
//
// 引数:
//   - w: HTTP レスポンスライター（http.Flusher 実装が必要）
//   - r: HTTP リクエスト（切断検知に r.Context() を使用）
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.broker.subscribe()
	defer s.broker.unsubscribe(ch)

	_, _ = fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	// アイドル接続のタイムアウト切断を防ぐため 25 秒ごとにコメント行でキープアライブを送る
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ver, ok := <-ch:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(w, "event: reload\ndata: %d\n\n", ver)
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// handleAssets はクエリパラメータ path で指定されたローカル画像を検証したうえで安全に配信する。
// 基準ディレクトリ外へのパストラバーサルや許可外拡張子へのアクセスは 403 Forbidden で遮断する。
//
// 引数:
//   - w: HTTP レスポンスライター
//   - r: HTTP リクエスト（path クエリに YAML 基準ディレクトリからの相対パスを指定）
func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	absPath, _, err := parser.ResolveLocalImagePath(s.baseDir, relPath)
	if err != nil {
		http.Error(w, "forbidden or invalid asset path", http.StatusForbidden)
		return
	}

	contentType, ok := parser.AllowedImageContentType(absPath)
	if !ok {
		http.Error(w, "unsupported asset extension", http.StatusForbidden)
		return
	}

	f, err := os.Open(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to open asset", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	// MIME スニッフィング抑止とキャッシュ無効化ヘッダを付与して配信する
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

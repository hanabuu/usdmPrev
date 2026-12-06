package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"usdm-preview/internal/model"
	"usdm-preview/internal/server"
	"usdm-preview/internal/watcher"
)

// cliConfig はコマンドライン引数から解析された起動設定を保持する。
type cliConfig struct {
	FilePath     string // プレビュー対象の YAML ファイルパス
	Port         int    // 待ち受けポート番号（0 の場合は OS による自動割当）
	PortExplicit bool   // -p / --port でポートが明示指定されたか
	NoOpen       bool   // 起動時のブラウザ自動起動を抑止するか
	ShowHelp     bool   // ヘルプ表示のみ行って終了するか
}

// parseCLIArgs はコマンドライン引数を解析し、起動設定とバリデーション結果を返す。
// 標準の flag パッケージは位置引数の後ろにあるオプションを解釈しないため、
// 引数の順序を問わずフラグと位置引数を混在できるよう自前でループ解析している。
//
// 引数:
//   - args: コマンドライン引数のスライス（通常は os.Args[1:]）
//
// 戻り値:
//   - cliConfig: 解析済みの起動設定（Port のデフォルト値は 8080）
//   - error: 必須ファイル未指定・不正ポート・不明フラグ等の入力エラー
func parseCLIArgs(args []string) (cliConfig, error) {
	cfg := cliConfig{
		Port: 8080, // デフォルト待ち受けポート
	}

	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			// ヘルプ指定時は他の必須チェックを行わず即座に返却する
			cfg.ShowHelp = true
			return cfg, nil
		case arg == "--no-open":
			cfg.NoOpen = true
		case arg == "-f" || arg == "--file":
			// 次の要素をファイルパスとして消費する
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("%s にはファイルパスを指定してください", arg)
			}
			i++
			cfg.FilePath = args[i]
		case strings.HasPrefix(arg, "-f=") || strings.HasPrefix(arg, "--file="):
			// "--file=path" 形式の "=" より後ろを取り出す
			_, val, _ := strings.Cut(arg, "=")
			cfg.FilePath = val
		case arg == "-p" || arg == "--port":
			// 次の要素をポート番号として消費し範囲検証する
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("%s にはポート番号を指定してください", arg)
			}
			i++
			p, err := parsePort(args[i])
			if err != nil {
				return cfg, err
			}
			cfg.Port = p
			cfg.PortExplicit = true
		case strings.HasPrefix(arg, "-p=") || strings.HasPrefix(arg, "--port="):
			// "--port=8080" 形式の "=" より後ろを取り出して検証する
			_, val, _ := strings.Cut(arg, "=")
			p, err := parsePort(val)
			if err != nil {
				return cfg, err
			}
			cfg.Port = p
			cfg.PortExplicit = true
		case strings.HasPrefix(arg, "-"):
			// 未定義のフラグは早期エラーとして弾く
			return cfg, fmt.Errorf("不明なフラグです: %s", arg)
		default:
			// フラグ以外は位置引数として一時保持し、ループ後にファイルパスへ割り当てる
			positional = append(positional, arg)
		}
	}

	// -f / --file が未指定なら先頭の位置引数を対象 YAML ファイルとみなす
	if cfg.FilePath == "" && len(positional) > 0 {
		cfg.FilePath = positional[0]
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return cfg, fmt.Errorf("余分な引数があります: %s", strings.Join(positional, " "))
	}
	if cfg.FilePath == "" {
		return cfg, errors.New("対象 YAML ファイルパスを指定してください（例: usdm-preview ./examples/sample.yaml）")
	}
	return cfg, nil
}

// parsePort は文字列を 0〜65535 の TCP ポート番号として解析・検証する。
//
// 引数:
//   - raw: ポート番号を表す文字列（前後の空白はトリムされる）
//
// 戻り値:
//   - int: 解析されたポート番号（0〜65535）
//   - error: 数値変換失敗または範囲外の場合のエラー
func parsePort(raw string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 0 || p > 65535 {
		return 0, fmt.Errorf("ポート番号が不正です: %q (0〜65535)", raw)
	}
	return p, nil
}

// printUsage はコマンドの使い方とオプション一覧を標準エラー出力へ表示する。
func printUsage() {
	fmt.Fprintf(os.Stderr, `USDM YAML リアルタイムプレビューツール

使い方:
  usdm-preview [オプション] <YAMLファイル>
  usdm-preview -f <YAMLファイル> [-p 8080] [--no-open]

オプション:
  -f, --file <path>   プレビュー対象の USDM YAML ファイルパス
  -p, --port <port>   待ち受けポート番号（デフォルト: 8080、0 で空きポートを自動割当）
      --no-open       起動時のブラウザ自動起動を抑止する
  -h, --help          このヘルプを表示する
`)
}

// listenWithFallback は指定ポートで TCP リスナーを開始する。
// explicit が false でデフォルトポートが使用中の場合のみ、空きポート（:0）へ自動フォールバックする。
//
// 引数:
//   - port: 待ち受けを試みる TCP ポート番号（0 の場合は OS 任せ）
//   - explicit: ユーザーが -p / --port でポートを明示指定したかどうか
//
// 戻り値:
//   - net.Listener: 待ち受け開始済みの TCP リスナー
//   - int: 実際にバインドされたポート番号
//   - error: ソケットのバインドに失敗した場合のエラー
func listenWithFallback(port int, explicit bool) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err == nil {
		actualPort := ln.Addr().(*net.TCPAddr).Port
		return ln, actualPort, nil
	}
	// ユーザーが -p / --port で明示したポートが開けない場合はフォールバックせずエラーにする
	if explicit {
		return nil, 0, err
	}

	// デフォルトポート 8080 が競合している場合は OS に空きポートを割り当てさせる
	lnFallback, fallbackErr := net.Listen("tcp", ":0")
	if fallbackErr != nil {
		return nil, 0, err
	}
	actualPort := lnFallback.Addr().(*net.TCPAddr).Port
	log.Printf("ポート %d が使用中のため、空きポート %d を使用します", port, actualPort)
	return lnFallback, actualPort, nil
}

// openBrowser は実行環境（WSL2 または通常の Linux）を判定し、既定ブラウザで URL を開く。
// ブラウザ起動に失敗してもサーバー自体は継続できるよう、エラーはログ出力のみにとどめる。
//
// 引数:
//   - url: ブラウザで開くプレビューサーバーの URL（例: "http://localhost:8080"）
func openBrowser(url string) {
	// 環境変数または /proc/version から WSL2 上での実行かどうかを判定する
	isWSL := os.Getenv("WSL_DISTRO_NAME") != ""
	if !isWSL {
		if data, err := os.ReadFile("/proc/version"); err == nil {
			lower := strings.ToLower(string(data))
			isWSL = strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
		}
	}

	var cmd *exec.Cmd
	if isWSL {
		// WSL2 環境では wslview を優先し、なければ Windows 側の cmd.exe start を使う
		if _, err := exec.LookPath("wslview"); err == nil {
			cmd = exec.Command("wslview", url)
		} else if _, err := exec.LookPath("cmd.exe"); err == nil {
			cmd = exec.Command("cmd.exe", "/c", "start", "", url)
		}
	} else {
		// 通常の Linux デスクトップ環境では xdg-open を使用する
		if _, err := exec.LookPath("xdg-open"); err == nil {
			cmd = exec.Command("xdg-open", url)
		}
	}

	if cmd == nil {
		return
	}
	// ブラウザプロセスの終了を待たず非同期で起動する
	if err := cmd.Start(); err != nil {
		log.Printf("ブラウザ自動起動をスキップしました: %v", err)
	}
}

// main は CLI 引数の解析、プレビューサーバー・ファイル監視の初期化、
// HTTP 待ち受け、およびシグナル受信時のグレースフルシャットダウンを行うエントリポイントである。
func main() {
	// 1. コマンドライン引数の解析とヘルプ表示分岐
	cfg, err := parseCLIArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "エラー: %v\n\n", err)
		printUsage()
		os.Exit(2)
	}
	if cfg.ShowHelp {
		printUsage()
		return
	}

	// 2. 初回 YAML 読み込みと HTTP/SSE サーバーの初期化
	srv, err := server.New(cfg.FilePath, model.DefaultIDScheme(), nil)
	if err != nil {
		log.Fatalf("サーバー初期化エラー: %v", err)
	}

	// 3. ファイル監視の初期化（150ms デバウンスで YAML・画像変更を検知してリロード）
	w, err := watcher.New(cfg.FilePath, 150*time.Millisecond, func(ev watcher.ChangeEvent) {
		srv.Reload(ev.YAMLChanged)
	})
	if err != nil {
		log.Fatalf("ファイル監視の初期化エラー: %v", err)
	}
	// 初回モデルで参照中のローカル画像を監視対象へ登録し、以降のリロードでも同期されるようフックを設定
	w.SyncImages(srv.CurrentLocalImages())
	srv.SetSyncImagesHook(w.SyncImages)

	// Ctrl+C (SIGINT) / SIGTERM で監視と HTTP サーバーを安全に停止するためのコンテキスト
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go w.Run(ctx)

	// 4. TCP 待ち受け開始とブラウザ自動起動
	ln, actualPort, err := listenWithFallback(cfg.Port, cfg.PortExplicit)
	if err != nil {
		log.Fatalf("ポート待ち受けエラー: %v", err)
	}

	url := fmt.Sprintf("http://localhost:%d", actualPort)
	log.Printf("USDM Preview 起動: %s (対象: %s)", url, cfg.FilePath)

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, // Slowloris 対策としてヘッダ受信タイムアウトを設定
	}

	if !cfg.NoOpen {
		// 待ち受け開始と並行してブラウザを開く
		go openBrowser(url)
	}

	// 5. HTTP サーバーを別ゴルーチンで起動し、エラーまたは終了シグナルを待機する
	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpServer.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			log.Fatalf("HTTP サーバーエラー: %v", serveErr)
		}
	case <-ctx.Done():
		// 終了シグナル受信時は最大 3 秒待って接続中リクエストを完了させる
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}
}

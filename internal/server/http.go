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

// SSEBroker manages connected Server-Sent Events clients and broadcasts reload notifications.
type SSEBroker struct {
	mu      sync.Mutex
	clients map[chan int64]struct{}
}

// NewSSEBroker returns an initialized SSEBroker.
func NewSSEBroker() *SSEBroker {
	return &SSEBroker{
		clients: make(map[chan int64]struct{}),
	}
}

func (b *SSEBroker) subscribe() chan int64 {
	ch := make(chan int64, 1)
	b.mu.Lock()
	b.clients[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *SSEBroker) unsubscribe(ch chan int64) {
	b.mu.Lock()
	delete(b.clients, ch)
	b.mu.Unlock()
	close(ch)
}

// Notify sends a non-blocking reload version signal to all connected SSE clients.
func (b *SSEBroker) Notify(version int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.clients {
		select {
		case ch <- version:
		default:
			// Drain stale buffered version and enqueue the latest one.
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

// PreviewState represents the JSON payload returned by /api/preview.
type PreviewState struct {
	HTML         string           `json:"html"`
	Error        string           `json:"error"`
	Warnings     []parser.Warning `json:"warnings"`
	Stats        model.Stats      `json:"stats"`
	UpdatedAt    string           `json:"updatedAt"`
	AssetVersion int64            `json:"assetVersion"`
	FileName     string           `json:"fileName"`
}

// Server serves the USDM live-preview UI, JSON reload API, SSE stream, and safe local assets.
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

// New creates a Server for yamlPath and performs the initial parse/render load.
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

// SetSyncImagesHook registers a callback invoked with the latest safe local image paths
// whenever the YAML file parses successfully.
func (s *Server) SetSyncImagesHook(fn func([]string)) {
	s.mu.Lock()
	s.onSyncImages = fn
	s.mu.Unlock()
}

// CurrentLocalImages returns the local image paths referenced by the last valid document.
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

// Reload re-parses the YAML file (when yamlChanged is true or no valid model is loaded yet),
// bumps the asset cache-buster version, preserves the previous valid USDM HTML on syntax errors,
// and notifies SSE clients.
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
		// Only a referenced image changed: re-render HTML with the bumped assetVersion
		// and re-validate so missing-image warnings clear if a missing image was created.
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

// Handler returns the HTTP handler with all routes registered.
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

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

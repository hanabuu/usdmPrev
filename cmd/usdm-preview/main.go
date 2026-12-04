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

type cliConfig struct {
	FilePath     string
	Port         int
	PortExplicit bool
	NoOpen       bool
	ShowHelp     bool
}

func parseCLIArgs(args []string) (cliConfig, error) {
	cfg := cliConfig{
		Port: 8080,
	}

	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			cfg.ShowHelp = true
			return cfg, nil
		case arg == "--no-open":
			cfg.NoOpen = true
		case arg == "-f" || arg == "--file":
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("%s にはファイルパスを指定してください", arg)
			}
			i++
			cfg.FilePath = args[i]
		case strings.HasPrefix(arg, "-f=") || strings.HasPrefix(arg, "--file="):
			_, val, _ := strings.Cut(arg, "=")
			cfg.FilePath = val
		case arg == "-p" || arg == "--port":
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
			_, val, _ := strings.Cut(arg, "=")
			p, err := parsePort(val)
			if err != nil {
				return cfg, err
			}
			cfg.Port = p
			cfg.PortExplicit = true
		case strings.HasPrefix(arg, "-"):
			return cfg, fmt.Errorf("不明なフラグです: %s", arg)
		default:
			positional = append(positional, arg)
		}
	}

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

func parsePort(raw string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 0 || p > 65535 {
		return 0, fmt.Errorf("ポート番号が不正です: %q (0〜65535)", raw)
	}
	return p, nil
}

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

func listenWithFallback(port int, explicit bool) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err == nil {
		actualPort := ln.Addr().(*net.TCPAddr).Port
		return ln, actualPort, nil
	}
	if explicit {
		return nil, 0, err
	}
	// If default port 8080 is busy, automatically fall back to an ephemeral port.
	lnFallback, fallbackErr := net.Listen("tcp", ":0")
	if fallbackErr != nil {
		return nil, 0, err
	}
	actualPort := lnFallback.Addr().(*net.TCPAddr).Port
	log.Printf("ポート %d が使用中のため、空きポート %d を使用します", port, actualPort)
	return lnFallback, actualPort, nil
}

func openBrowser(url string) {
	isWSL := os.Getenv("WSL_DISTRO_NAME") != ""
	if !isWSL {
		if data, err := os.ReadFile("/proc/version"); err == nil {
			lower := strings.ToLower(string(data))
			isWSL = strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
		}
	}

	var cmd *exec.Cmd
	if isWSL {
		if _, err := exec.LookPath("wslview"); err == nil {
			cmd = exec.Command("wslview", url)
		} else if _, err := exec.LookPath("cmd.exe"); err == nil {
			cmd = exec.Command("cmd.exe", "/c", "start", "", url)
		}
	} else {
		if _, err := exec.LookPath("xdg-open"); err == nil {
			cmd = exec.Command("xdg-open", url)
		}
	}

	if cmd == nil {
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("ブラウザ自動起動をスキップしました: %v", err)
	}
}

func main() {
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

	srv, err := server.New(cfg.FilePath, model.DefaultIDScheme(), nil)
	if err != nil {
		log.Fatalf("サーバー初期化エラー: %v", err)
	}

	w, err := watcher.New(cfg.FilePath, 150*time.Millisecond, func(ev watcher.ChangeEvent) {
		srv.Reload(ev.YAMLChanged)
	})
	if err != nil {
		log.Fatalf("ファイル監視の初期化エラー: %v", err)
	}
	w.SyncImages(srv.CurrentLocalImages())
	srv.SetSyncImagesHook(w.SyncImages)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go w.Run(ctx)

	ln, actualPort, err := listenWithFallback(cfg.Port, cfg.PortExplicit)
	if err != nil {
		log.Fatalf("ポート待ち受けエラー: %v", err)
	}

	url := fmt.Sprintf("http://localhost:%d", actualPort)
	log.Printf("USDM Preview 起動: %s (対象: %s)", url, cfg.FilePath)

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if !cfg.NoOpen {
		go openBrowser(url)
	}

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
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}
}

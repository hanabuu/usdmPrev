package server_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"usdm-preview/internal/model"
	"usdm-preview/internal/server"
)

func TestServer_KeepPreviousValidViewOnErrorAndCacheBust(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(assetsDir, "sample.png")
	if err := os.WriteFile(imgPath, []byte("fake-png"), 0o644); err != nil {
		t.Fatal(err)
	}

	yamlPath := filepath.Join(dir, "spec.yaml")
	validYAML := `
category: サンプル仕様
groups:
  - name: G1
    requirements:
      - statement: "要求A"
        reason: "理由A"
        spec_groups:
          - name: SG1
            specs:
              - statement: "仕様A"
                images:
                  - path: "./assets/sample.png"
`
	if err := os.WriteFile(yamlPath, []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := server.New(yamlPath, model.DefaultIDScheme(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Valid initial preview.
	resp, err := http.Get(ts.URL + "/api/preview")
	if err != nil {
		t.Fatal(err)
	}
	var state1 server.PreviewState
	if err := json.NewDecoder(resp.Body).Decode(&state1); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if state1.Error != "" {
		t.Fatalf("expected no error initially, got %s", state1.Error)
	}
	if !strings.Contains(state1.HTML, "要求A") || !strings.Contains(state1.HTML, "REQ-001") {
		t.Fatalf("expected rendered HTML to contain requirement content")
	}

	// 2. Break YAML syntax: error banner appears while previous valid HTML stays intact.
	if err := os.WriteFile(yamlPath, []byte("category: [broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.Reload(true)

	resp, err = http.Get(ts.URL + "/api/preview")
	if err != nil {
		t.Fatal(err)
	}
	var state2 server.PreviewState
	if err := json.NewDecoder(resp.Body).Decode(&state2); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if state2.Error == "" {
		t.Fatalf("expected YAML parse error to be reported")
	}
	if !strings.Contains(state2.HTML, "要求A") {
		t.Fatalf("expected previous valid USDM HTML to remain intact on syntax error")
	}

	// 3. Fix YAML, then trigger image-only reload and verify AssetVersion increases.
	if err := os.WriteFile(yamlPath, []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.Reload(true)
	srv.Reload(false)

	resp, err = http.Get(ts.URL + "/api/preview")
	if err != nil {
		t.Fatal(err)
	}
	var state3 server.PreviewState
	if err := json.NewDecoder(resp.Body).Decode(&state3); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if state3.Error != "" {
		t.Fatalf("expected error to clear after fix, got %s", state3.Error)
	}
	if state3.AssetVersion <= state1.AssetVersion {
		t.Fatalf("expected AssetVersion to increment, got %d <= %d", state3.AssetVersion, state1.AssetVersion)
	}
}

func TestServer_AssetsSecurity(t *testing.T) {
	parent := t.TempDir()
	base := filepath.Join(parent, "project")
	assets := filepath.Join(base, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "secret.png"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "ok.png"), []byte("pngdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "spec.yaml"), []byte("category: T\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := server.New(filepath.Join(base, "spec.yaml"), model.DefaultIDScheme(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Valid image returns 200.
	res, err := http.Get(ts.URL + "/assets?path=assets%2Fok.png")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid asset, got %d", res.StatusCode)
	}

	// Path traversal & disallowed extension return 403.
	for _, q := range []string{
		"../secret.png",
		"assets/../../secret.png",
		"/etc/passwd.png",
		"spec.yaml",
	} {
		r, err := http.Get(ts.URL + "/assets?path=" + q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("expected 403 for %q, got %d", q, r.StatusCode)
		}
	}

	// Missing valid-path image returns 404.
	r, err := http.Get(ts.URL + "/assets?path=assets%2Fnonexistent.png")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 for missing asset, got %d", r.StatusCode)
	}
}

func TestServer_SSEEvents(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "spec.yaml")
	if err := os.WriteFile(yamlPath, []byte("category: SSE\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := server.New(yamlPath, model.DefaultIDScheme(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	lineCh := make(chan string, 16)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lineCh <- scanner.Text()
		}
	}()

	// Wait for initial ": connected" comment.
	select {
	case line := <-lineCh:
		if line != ": connected" {
			t.Fatalf("expected ': connected', got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE connection header")
	}

	srv.Reload(true)

	sawReload := false
	deadline := time.After(2 * time.Second)
	for !sawReload {
		select {
		case line := <-lineCh:
			if line == "event: reload" {
				sawReload = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE reload event")
		}
	}
}

package watcher_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"usdm-preview/internal/watcher"
)

func TestWatcher_YAMLAtomicSaveAndImageSync(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "spec.yaml")
	if err := os.WriteFile(yamlPath, []byte("category: A\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(assetsDir, "fig.png")
	if err := os.WriteFile(imgPath, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	events := make(chan watcher.ChangeEvent, 10)
	w, err := watcher.New(yamlPath, 60*time.Millisecond, func(ev watcher.ChangeEvent) {
		events <- ev
	})
	if err != nil {
		t.Fatal(err)
	}
	w.SyncImages([]string{imgPath})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	// Give fsnotify goroutine a brief moment to enter select loop.
	time.Sleep(40 * time.Millisecond)

	// Simulate atomic editor save (write temp file then rename over target).
	tmpSave := filepath.Join(dir, ".spec.yaml.tmp")
	if err := os.WriteFile(tmpSave, []byte("category: B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpSave, yamlPath); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-events:
		if !ev.YAMLChanged {
			t.Fatalf("expected YAMLChanged=true, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for YAML change event")
	}

	// Modify watched local image file.
	if err := os.WriteFile(imgPath, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-events:
		if !ev.ImageChanged {
			t.Fatalf("expected ImageChanged=true, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for image change event")
	}

	// Unsync image and ensure edits no longer emit image events.
	w.SyncImages(nil)
	time.Sleep(30 * time.Millisecond)
	if err := os.WriteFile(imgPath, []byte("v3"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-events:
		t.Fatalf("expected no event after SyncImages(nil), got %+v", ev)
	case <-time.After(250 * time.Millisecond):
	}
}

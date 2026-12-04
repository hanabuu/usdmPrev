package watcher

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// ChangeEvent describes which watched resources changed during a debounced window.
type ChangeEvent struct {
	YAMLChanged  bool
	ImageChanged bool
}

// Watcher watches a target YAML file and dynamically synchronized local image files,
// invoking OnChange after debouncing bursty filesystem events.
type Watcher struct {
	fsw        *fsnotify.Watcher
	yamlPath   string
	yamlDir    string
	debounce   time.Duration
	onChange   func(ChangeEvent)
	mu         sync.Mutex
	imageFiles map[string]struct{}
	watched    map[string]int // path -> refcount for directories and files
}

// New creates a new Watcher for yamlPath with the given debounce duration.
// If debounce <= 0, it defaults to 150ms.
func New(yamlPath string, debounce time.Duration, onChange func(ChangeEvent)) (*Watcher, error) {
	if debounce <= 0 {
		debounce = 150 * time.Millisecond
	}
	absYAML, err := filepath.Abs(yamlPath)
	if err != nil {
		return nil, err
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	w := &Watcher{
		fsw:        fsw,
		yamlPath:   filepath.Clean(absYAML),
		yamlDir:    filepath.Dir(filepath.Clean(absYAML)),
		debounce:   debounce,
		onChange:   onChange,
		imageFiles: make(map[string]struct{}),
		watched:    make(map[string]int),
	}

	// Watch both the parent directory (for atomic temp-file rename saves)
	// and the YAML file itself if it already exists.
	if err := w.addWatchLocked(w.yamlDir); err != nil {
		_ = fsw.Close()
		return nil, err
	}
	if _, statErr := os.Stat(w.yamlPath); statErr == nil {
		_ = w.addWatchLocked(w.yamlPath)
	}

	return w, nil
}

// SyncImages updates the set of watched local image files and their parent directories
// to match imagePaths. Paths that do not yet exist still have their parent directories
// watched so subsequent creation triggers a reload.
func (w *Watcher) SyncImages(imagePaths []string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	next := make(map[string]struct{}, len(imagePaths))
	for _, p := range imagePaths {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		next[clean] = struct{}{}
	}

	// Remove images no longer referenced.
	for oldImg := range w.imageFiles {
		if _, keep := next[oldImg]; !keep {
			w.removeWatchLocked(oldImg)
			w.removeWatchLocked(filepath.Dir(oldImg))
		}
	}

	// Add newly referenced images.
	for newImg := range next {
		if _, exists := w.imageFiles[newImg]; !exists {
			_ = w.addWatchLocked(filepath.Dir(newImg))
			if _, statErr := os.Stat(newImg); statErr == nil {
				_ = w.addWatchLocked(newImg)
			}
		} else {
			// Ensure file itself is watched if it was created after initial sync.
			if w.watched[newImg] == 0 {
				if _, statErr := os.Stat(newImg); statErr == nil {
					_ = w.addWatchLocked(newImg)
				}
			}
		}
	}

	w.imageFiles = next
}

// Run processes filesystem events until ctx is canceled or the underlying watcher closes.
func (w *Watcher) Run(ctx context.Context) {
	var (
		timer   *time.Timer
		timerCh <-chan time.Time
		pending ChangeEvent
	)

	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(w.debounce)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(w.debounce)
		}
		timerCh = timer.C
	}

	defer func() {
		if timer != nil {
			timer.Stop()
		}
		_ = w.fsw.Close()
	}()

	for {
		select {
		case <-ctx.Done():
			return

		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
				continue
			}

			cleanName := filepath.Clean(ev.Name)
			if absName, err := filepath.Abs(cleanName); err == nil {
				cleanName = filepath.Clean(absName)
			}

			isYAML, isImage := w.classifyPath(cleanName)
			if !isYAML && !isImage {
				continue
			}

			// Re-register file watch after atomic rename/create.
			if ev.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
				w.ensureFileWatch(cleanName)
			}

			if isYAML {
				pending.YAMLChanged = true
			}
			if isImage {
				pending.ImageChanged = true
			}
			resetTimer()

		case <-timerCh:
			ev := pending
			pending = ChangeEvent{}
			timerCh = nil
			if (ev.YAMLChanged || ev.ImageChanged) && w.onChange != nil {
				w.onChange(ev)
			}

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			log.Printf("watcher error: %v", err)
		}
	}
}

func (w *Watcher) classifyPath(cleanAbs string) (isYAML bool, isImage bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if cleanAbs == w.yamlPath {
		isYAML = true
	}
	if _, ok := w.imageFiles[cleanAbs]; ok {
		isImage = true
	}
	return isYAML, isImage
}

func (w *Watcher) ensureFileWatch(cleanAbs string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if cleanAbs == w.yamlPath {
		if _, err := os.Stat(cleanAbs); err == nil {
			_ = w.addWatchLocked(cleanAbs)
		}
		return
	}
	if _, ok := w.imageFiles[cleanAbs]; ok {
		if _, err := os.Stat(cleanAbs); err == nil {
			_ = w.addWatchLocked(cleanAbs)
		}
	}
}

func (w *Watcher) addWatchLocked(path string) error {
	if path == "" {
		return nil
	}
	if w.watched[path] > 0 {
		w.watched[path]++
		return nil
	}
	if err := w.fsw.Add(path); err != nil {
		return err
	}
	w.watched[path] = 1
	return nil
}

func (w *Watcher) removeWatchLocked(path string) {
	count := w.watched[path]
	if count <= 0 {
		return
	}
	if count > 1 {
		w.watched[path] = count - 1
		return
	}
	delete(w.watched, path)
	_ = w.fsw.Remove(path)
}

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

// ChangeEvent はデバウンス期間内に検知された監視対象ファイルの変更種別を表す。
type ChangeEvent struct {
	YAMLChanged  bool // 対象 YAML ファイルが更新・作成・リネームされたか
	ImageChanged bool // 参照中のローカル画像ファイルが更新・作成・リネームされたか
}

// Watcher は対象 YAML ファイルおよび参照中のローカル画像ファイルを監視し、
// 短時間の連続イベントをデバウンスしたうえで変更通知コールバックを呼び出す。
type Watcher struct {
	fsw        *fsnotify.Watcher
	yamlPath   string
	yamlDir    string
	debounce   time.Duration
	onChange   func(ChangeEvent)
	mu         sync.Mutex
	imageFiles map[string]struct{}
	watched    map[string]int // パスごとの監視参照カウント（複数画像が同ディレクトリを共有する場合に安全に解除するため）
}

// New は yamlPath を監視する Watcher を生成して初期監視対象（親ディレクトリおよび YAML ファイル）を登録する。
//
// 引数:
//   - yamlPath: 監視対象とする USDM YAML ファイルパス
//   - debounce: 連続イベントをまとめるデバウンス待機時間（0 以下の場合は 150ms を使用）
//   - onChange: デバウンス完了時に呼び出される変更通知コールバック
//
// 戻り値:
//   - *Watcher: 初期化済みの Watcher インスタンス
//   - error: パス解決または fsnotify 監視登録に失敗した場合のエラー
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

	// エディタの原子的保存（一時ファイル作成→リネーム上書き）を取りこぼさないよう親ディレクトリも監視する
	if err := w.addWatchLocked(w.yamlDir); err != nil {
		_ = fsw.Close()
		return nil, err
	}
	if _, statErr := os.Stat(w.yamlPath); statErr == nil {
		_ = w.addWatchLocked(w.yamlPath)
	}

	return w, nil
}

// SyncImages は現在参照されているローカル画像ファイル群に合わせて監視対象を同期する。
// 参照から外れた画像の監視を解除し、新規に追加された画像とその親ディレクトリを監視へ追加する。
// まだディスク上に存在しない画像であっても親ディレクトリを監視しておくことで、後からの作成を検知できる。
//
// 引数:
//   - imagePaths: 新たに監視対象とすべきローカル画像ファイルパスのスライス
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

	// 参照されなくなった古い画像と親ディレクトリの監視参照カウントを減らす
	for oldImg := range w.imageFiles {
		if _, keep := next[oldImg]; !keep {
			w.removeWatchLocked(oldImg)
			w.removeWatchLocked(filepath.Dir(oldImg))
		}
	}

	// 新しく参照された画像とその親ディレクトリを監視へ追加する
	for newImg := range next {
		if _, exists := w.imageFiles[newImg]; !exists {
			_ = w.addWatchLocked(filepath.Dir(newImg))
			if _, statErr := os.Stat(newImg); statErr == nil {
				_ = w.addWatchLocked(newImg)
			}
		} else {
			// 初回同期時に未存在だった画像が後から作成された場合に備えてファイル監視を補完する
			if w.watched[newImg] == 0 {
				if _, statErr := os.Stat(newImg); statErr == nil {
					_ = w.addWatchLocked(newImg)
				}
			}
		}
	}

	w.imageFiles = next
}

// Run は ctx がキャンセルされるか fsnotify チャネルが閉じるまでファイルイベントを監視し、
// デバウンス後に onChange を呼び出すイベントループを実行する。
//
// 引数:
//   - ctx: 監視ループの終了を制御するコンテキスト
func (w *Watcher) Run(ctx context.Context) {
	var (
		timer   *time.Timer
		timerCh <-chan time.Time
		pending ChangeEvent
	)

	// タイマーが既に動いている場合は安全にドレインしてからデバウンス期間を延長する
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

			// リネーム上書きや新規作成の直後は inode が変わるためファイル自体の監視を再登録する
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

// classifyPath はイベントが発生したパスが監視対象の YAML またはローカル画像に該当するか判定する。
//
// 引数:
//   - cleanAbs: 正規化済みの絶対パス
//
// 戻り値:
//   - isYAML: 対象 YAML ファイルに一致する場合 true
//   - isImage: 監視中のローカル画像ファイルに一致する場合 true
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

// ensureFileWatch は対象ファイルが再作成・リネームされた後に fsnotify へ監視を再登録する。
//
// 引数:
//   - cleanAbs: 正規化済みの絶対パス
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

// addWatchLocked は w.mu ロック保持下で指定パスの参照カウントを増やし、初回のみ fsnotify に登録する。
//
// 引数:
//   - path: 監視対象に追加するファイルまたはディレクトリパス
//
// 戻り値:
//   - error: fsnotify への登録に失敗した場合のエラー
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

// removeWatchLocked は w.mu ロック保持下で指定パスの参照カウントを減らし、0 になった場合のみ監視を解除する。
//
// 引数:
//   - path: 監視対象から外すファイルまたはディレクトリパス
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

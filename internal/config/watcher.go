package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher calls a function when the configuration file or a file it imports
// changes, and when the process receives a signal.
type Watcher struct {
	root        string
	files       map[string]struct{}
	dirs        map[string]struct{}
	fileWatches map[string]struct{}
	debounce    time.Duration
	watcher     *fsnotify.Watcher
	onReload    func(string)
	onError     func(error)
	closeOnce   sync.Once
}

// NewWatcher begins to watch the configuration at path. Run reports the changes from
// then on, and changes that follow each other within debounce only once.
func NewWatcher(path string, debounce time.Duration) (*Watcher, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	w := &Watcher{
		root:        root,
		dirs:        map[string]struct{}{},
		fileWatches: map[string]struct{}{},
		debounce:    debounce,
		watcher:     watcher,
	}
	if err := w.refreshFiles(); err != nil {
		_ = watcher.Close()
		return nil, err
	}
	return w, nil
}

// Run calls onReload with the cause after each change and signal, until ctx ends.
func (w *Watcher) Run(ctx context.Context, signals <-chan os.Signal, onReload func(string), onError func(error)) {
	defer func() { _ = w.Close() }()
	w.onReload, w.onError = onReload, onError
	timer := time.NewTimer(w.debounce)
	timer.Stop()
	defer timer.Stop()
	// changed holds the events since the last quiet period by path.
	changed := map[string]fsnotify.Op{}

	for {
		select {
		case <-ctx.Done():
			return
		case sig, ok := <-signals:
			if !ok {
				signals = nil
				continue
			}
			w.refresh()
			w.onReload("signal:" + sig.String())
		case <-timer.C:
			w.handleChanges(changed)
			clear(changed)
		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			name := filepath.Clean(event.Name)
			if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				delete(w.fileWatches, name)
			}
			// Other files in the directory, such as a database, may change all
			// the time. They must not keep the quiet period from ending.
			if len(changed) == 0 || w.isWatched(name) {
				timer.Reset(w.debounce)
			}
			changed[name] |= event.Op
		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			w.onError(err)
		}
	}
}

// handleChanges reloads if any of the changed paths belongs to the
// configuration, before or after the change. A file that was not part of it can
// become one, when an import appears after the file that names it.
func (w *Watcher) handleChanges(changed map[string]fsnotify.Op) {
	relevant := fsnotify.Op(0)
	add := func() {
		for name, op := range changed {
			if w.isWatched(name) {
				relevant |= op
			}
		}
	}
	add()
	w.refresh()
	add()
	if relevant != 0 {
		w.onReload("fsnotify:" + relevant.String())
	}
}

func (w *Watcher) isWatched(path string) bool {
	_, isFile := w.files[path]
	_, isDirectory := w.dirs[path]
	return isFile || isDirectory
}

// Close stops watching. It is safe to call more than once.
func (w *Watcher) Close() error {
	if w == nil {
		return nil
	}
	var err error
	w.closeOnce.Do(func() { err = w.watcher.Close() })
	return err
}

func (w *Watcher) refresh() {
	if err := w.refreshFiles(); err != nil {
		w.onError(err)
	}
}

// refreshFiles follows the current imports. Directories are watched next to the
// files because editors and Kubernetes replace files instead of writing them.
func (w *Watcher) refreshFiles() error {
	paths, err := ConfigFiles(w.root)
	if err != nil {
		return err
	}
	files := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		files[path] = struct{}{}
		if err := w.watch(filepath.Dir(path), w.dirs); err != nil {
			return err
		}
		if err := w.watch(path, w.fileWatches); err != nil {
			return err
		}
	}
	w.files = files
	return nil
}

func (w *Watcher) watch(path string, watched map[string]struct{}) error {
	if _, exists := watched[path]; exists {
		return nil
	}
	if err := w.watcher.Add(path); err != nil {
		return fmt.Errorf("watch config path %s: %w", path, err)
	}
	watched[path] = struct{}{}
	return nil
}

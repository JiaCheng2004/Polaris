package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// quietTime is long for a test, because a busy computer can pause between two writes, and
// then the watcher rightly reports both. The tests run in parallel to make up for it.
const quietTime = 500 * time.Millisecond

// watched is a configuration in a directory of its own, and what its watcher reports.
type watched struct {
	t       *testing.T
	dir     string
	watcher *Watcher
	reports chan string
	errors  chan error
	signals chan os.Signal
}

func watch(t *testing.T, files map[string]string) *watched {
	t.Helper()
	t.Parallel()
	w := &watched{t: t, dir: t.TempDir(), reports: make(chan string, 100), errors: make(chan error, 1000), signals: make(chan os.Signal, 1)}
	for name, content := range files {
		w.write(name, content)
	}
	var err error
	if w.watcher, err = NewWatcher(filepath.Join(w.dir, "polaris.yaml"), quietTime); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.watcher.Close() })
	return w
}

func (w *watched) run(ctx context.Context) {
	w.watcher.Run(ctx, w.signals, func(cause string) { w.reports <- cause }, func(err error) { w.errors <- err })
}

func (w *watched) write(name, content string) {
	w.t.Helper()
	path := filepath.Join(w.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// reported waits for a report whose cause begins with cause.
func (w *watched) reported(cause string) {
	w.t.Helper()
	select {
	case got := <-w.reports:
		if !strings.HasPrefix(got, cause) {
			w.t.Fatalf("cause = %q, want %s…", got, cause)
		}
	case err := <-w.errors:
		w.t.Fatal(err)
	case <-time.After(10 * time.Second):
		w.t.Fatal("nothing was reported")
	}
}

// settled lets reports pass until there are none for a while.
func (w *watched) settled() {
	for {
		select {
		case <-w.reports:
		case <-time.After(quietTime + 200*time.Millisecond):
			return
		}
	}
}

func (w *watched) quiet() {
	w.t.Helper()
	select {
	case cause := <-w.reports:
		w.t.Fatalf("another report: %q", cause)
	case <-time.After(quietTime + 200*time.Millisecond):
	}
}

func TestWatcherReportsSignals(t *testing.T) {
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n"})
	go w.run(t.Context())
	w.signals <- syscall.SIGHUP
	w.reported("signal:")
}

func TestWatcherReportsChangesOnce(t *testing.T) {
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n"})
	go w.run(t.Context())
	w.write("polaris.yaml", "version: 3\n")
	w.write("polaris.yaml", "version: 3\nproviders: {}\n")
	w.reported("fsnotify:")
	w.quiet()
}

// The gateway reads the configuration after the watcher has begun and before it runs.
func TestWatcherReportsChangesFromItsBeginning(t *testing.T) {
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n"})
	w.write("polaris.yaml", "version: 3\nproviders: {}\n")
	go w.run(t.Context())
	w.reported("fsnotify:")
}

func TestWatcherFollowsImports(t *testing.T) {
	const importing = "version: 3\nimports: [./providers/provider.yaml]\n"
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n", "providers/provider.yaml": "version: 3\n"})
	go w.run(t.Context())

	w.write("polaris.yaml", importing)
	w.reported("fsnotify:")
	w.settled()
	w.write("providers/provider.yaml", "version: 3\nproviders: {}\n")
	w.reported("fsnotify:")
	w.settled()
	w.write("polaris.yaml", "version: 3\n")
	w.reported("fsnotify:")
	w.settled()
	w.write("providers/provider.yaml", "version: 3\n")
	w.quiet()
}

// Another process may write to the directory of the configuration all the time.
func TestWatcherHandlesUnrelatedFilesInTheDirectory(t *testing.T) {
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.run(ctx); close(done) }()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for index := 0; ; index++ {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				_ = os.WriteFile(filepath.Join(w.dir, "polaris.db"), []byte(strings.Repeat("x", index%100)), 0o600)
			}
		}
	}()

	w.quiet()
	// The missing import makes every look at the configuration visible as an error.
	started := time.Now()
	w.write("polaris.yaml", "version: 3\nimports: [missing.yaml]\n")
	select {
	case <-w.reports:
	case <-time.After(10 * time.Second):
		t.Fatal("nothing was reported")
	}
	w.quiet()
	close(stop)
	<-stopped
	cancel()
	<-done
	if reads, limit := len(w.errors), int(time.Since(started)/quietTime)+1; reads == 0 || reads > limit {
		t.Errorf("the configuration was read %d times, want between 1 and %d", reads, limit)
	}
}

func TestWatcherFollowsAReplacedFile(t *testing.T) {
	w := watch(t, map[string]string{"polaris.yaml": "version: 3\n"})
	path := filepath.Join(w.dir, "polaris.yaml")
	go w.run(t.Context())
	for range 3 {
		w.write("polaris.yaml.tmp", "version: 3\nrouting: {}\n")
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
		w.reported("fsnotify:")
		w.settled()
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.reports: // and an error, because there is no configuration
	case <-time.After(10 * time.Second):
		t.Fatal("nothing was reported")
	}
	w.settled()
	for len(w.errors) > 0 {
		t.Log("without a configuration:", <-w.errors)
	}
	w.write("polaris.yaml", "version: 3\n")
	w.reported("fsnotify:")
}

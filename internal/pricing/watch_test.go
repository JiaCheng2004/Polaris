package pricing

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "prices.yaml")
		modified := time.Now()
		write := func(rate string, at time.Time) {
			writePrices(t, path, "  own/model: {pricing: {per_call: "+rate+"}}\n")
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		var mu sync.Mutex
		var offered []float64
		var refusal error
		var log bytes.Buffer
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(time.Second / 2) // so that no interval ends while the test looks
			Watch(ctx, path, time.Second, slog.New(slog.NewTextHandler(&log, nil)), func(catalog *Catalog) error {
				mu.Lock()
				defer mu.Unlock()
				entry, _ := catalog.Lookup("own/model")
				offered = append(offered, entry.Pricing[PerCall])
				return refusal
			})
		}()
		expect := func(step string, want ...float64) {
			t.Helper()
			time.Sleep(3 * time.Second)
			mu.Lock()
			defer mu.Unlock()
			if len(offered) != len(want) {
				t.Fatalf("%s: prices %v were offered, want %v", step, offered, want)
			}
			for i := range want {
				if offered[i] != want[i] {
					t.Fatalf("%s: prices %v were offered, want %v", step, offered, want)
				}
			}
			offered = nil
		}

		expect("no file yet")
		write("1", modified)
		expect("the first look", 1)
		expect("no change")
		write("2", modified.Add(time.Minute))
		expect("a change", 2)
		write("3", modified.Add(-time.Hour))
		expect("an older file in its place", 3)
		write("10", modified.Add(-time.Hour))
		expect("another size at the same time", 10)
		write("invalid", modified)
		expect("a mistake")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		expect("no file")
		write("4", modified.Add(time.Hour))
		expect("the file is back", 4)

		refuse := func(err error) {
			mu.Lock()
			defer mu.Unlock()
			refusal = err
		}
		refuse(errors.New("not now"))
		write("5", modified.Add(2*time.Hour))
		expect("refused prices", 5, 5, 5)
		refuse(nil)
		expect("accepted at last", 5)

		stop()
		<-done
		if count := strings.Count(log.String(), "price file is invalid"); count != 1 {
			t.Errorf("one mistake was reported %d times", count)
		}
	})
}

func TestWatchDoesNothingWithoutAFileOrInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.yaml")
	writePrices(t, path, "  own/model: {pricing: {per_call: 1}}\n")
	apply := func(*Catalog) error { t.Error("prices were offered"); return nil }
	Watch(t.Context(), "", time.Millisecond, slog.New(slog.DiscardHandler), apply)
	Watch(t.Context(), path, 0, slog.New(slog.DiscardHandler), apply)
	Watch(t.Context(), path, -time.Second, slog.New(slog.DiscardHandler), apply)
}

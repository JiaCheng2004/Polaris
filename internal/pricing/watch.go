package pricing

import (
	"context"
	"log/slog"
	"os"
	"time"
)

// Watch loads the operator's price file again whenever it has changed, and hands
// the prices to apply, until ctx ends. Prices that apply refuses are offered again
// at the next interval.
//
// The file is compared by time and size and not by events, which are lost when it
// is on a mounted volume or replaced through a symbolic link.
func Watch(ctx context.Context, path string, interval time.Duration, logger *slog.Logger, apply func(*Catalog) error) {
	if path == "" || interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Nothing has been seen yet, so the first interval always loads the file. It may
	// have changed since the program read it.
	var seen os.FileInfo
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		info, err := os.Stat(path)
		if err != nil {
			logger.Warn("price file is not readable; keeping the current prices", "path", path, "error", err)
			continue
		}
		if seen != nil && info.ModTime().Equal(seen.ModTime()) && info.Size() == seen.Size() {
			continue
		}
		catalog, err := Load(path)
		if err != nil {
			logger.Error("price file is invalid; keeping the current prices", "error", err)
			seen = info
			continue
		}
		if err := apply(catalog); err != nil {
			logger.Error("prices were not accepted; keeping the current ones", "path", path, "error", err)
			continue
		}
		seen = info
		logger.Info("prices loaded", "path", path)
	}
}

// Package backlog works through overdue rows in batches, so that maintenance
// catches up after an outage without holding long transactions.
package backlog

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	maxBatch = 10_000
	// timeBudget keeps one maintenance step from delaying the steps after it.
	timeBudget = 30 * time.Second
	// maxFailures separates a few bad rows from a fault that hits every row.
	maxFailures = 10
)

// Drain calls step until it handles fewer rows than the batch size, fails, or
// has used its time budget. It returns the number of rows handled.
func Drain(ctx context.Context, batch int, step func(ctx context.Context, limit int) (int64, error)) (int64, error) {
	if batch < 1 || batch > maxBatch {
		return 0, fmt.Errorf("batch size must be between 1 and %d", maxBatch)
	}
	deadline := time.Now().Add(timeBudget)
	var total int64
	for {
		handled, err := step(ctx, batch)
		total += handled
		if err != nil || handled < int64(batch) || !time.Now().Before(deadline) {
			return total, err
		}
	}
}

// Each handles overdue rows one by one. list returns the ids of up to limit
// rows without those in skip. A row that fails is tried once, does not stop the
// rows behind it, and is named in the returned error. The returned number
// counts the rows that did not fail.
func Each(
	ctx context.Context,
	batch int,
	list func(ctx context.Context, skip []string, limit int) ([]string, error),
	handle func(ctx context.Context, id string) error,
) (int, error) {
	handled := 0
	failed := []string{}
	var failures []error
	_, err := Drain(ctx, batch, func(ctx context.Context, limit int) (int64, error) {
		ids, err := list(ctx, failed, limit)
		if err != nil {
			return 0, err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			if err := handle(ctx, id); err != nil {
				failed = append(failed, id)
				failures = append(failures, fmt.Errorf("%s: %w", id, err))
				if len(failures) == maxFailures {
					return 0, errors.New("too many failures")
				}
				continue
			}
			handled++
		}
		return int64(len(ids)), nil
	})
	return handled, errors.Join(append(failures, err)...)
}

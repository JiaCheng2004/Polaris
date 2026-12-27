package main

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/files"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

const (
	maintenanceInterval = time.Minute
	choreTime           = 5 * time.Minute // so that one that hangs does not end the maintenance

	recoverBatch = 100
	purgeBatch   = 1000

	// Finished records of projects stay for a while, to answer what became of them.
	reservationRetention = 7 * 24 * time.Hour
	sessionRetention     = 7 * 24 * time.Hour
	jobRetention         = 8 * 24 * time.Hour // a day longer than callers can ask for a video
)

// chore is a piece of recurring work. Every gateway of a deployment does all of them, so
// they have to share the work, and to go on where one that crashed has stopped.
type chore struct {
	name string
	// run returns what it did as attributes for the log, or nothing.
	run func(ctx context.Context) ([]any, error)
}

// maintain does the chores now and then once per interval, until ctx ends.
func maintain(ctx context.Context, logger *slog.Logger, interval time.Duration, chores []chore) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		for _, chore := range chores {
			chore.do(ctx, logger)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c chore) do(ctx context.Context, logger *slog.Logger) {
	if ctx.Err() != nil {
		return
	}
	defer contain(logger, c.name)
	limited, cancel := context.WithTimeout(ctx, choreTime)
	defer cancel()
	done, err := c.run(limited)
	switch {
	case ctx.Err() != nil: // the process ends
	case err != nil:
		logger.Error("maintenance failed", append([]any{"task", c.name, "error", err}, done...)...)
	case len(done) > 0:
		logger.Info("maintenance", append([]any{"task", c.name}, done...)...)
	}
}

// contain keeps a panic in the background from ending the requests of the process. It
// has to be deferred.
func contain(logger *slog.Logger, task string) {
	if problem := recover(); problem != nil {
		logger.Error("background task panicked", "task", task, "error", fmt.Sprint(problem), "stack", string(debug.Stack()))
	}
}

func rows[N int | int64](count N, err error) ([]any, error) {
	if count == 0 {
		return nil, err
	}
	return []any{"rows", count}, err
}

// projectChores end what crashed gateways have left behind in the tables of projects, and
// delete what is no longer needed.
func projectChores(projects *projectStores) []chore {
	return []chore{
		{"end abandoned realtime sessions", func(ctx context.Context) ([]any, error) {
			return rows(projects.sessions.RecoverExpired(ctx, recoverBatch))
		}},
		{"end abandoned jobs", func(ctx context.Context) ([]any, error) {
			result, err := projects.jobs.ReapExpired(ctx, recoverBatch)
			return rows(result.Requeued+result.Dead, err)
		}},
		{"settle abandoned budget reservations", func(ctx context.Context) ([]any, error) {
			return rows(projects.budgets.FinalizeExpired(ctx, recoverBatch))
		}},
		{"delete expired idempotency keys", func(ctx context.Context) ([]any, error) {
			return rows(projects.idempotency.PurgeExpired(ctx, purgeBatch))
		}},
		{"delete finished realtime sessions", func(ctx context.Context) ([]any, error) {
			return rows(projects.sessions.PurgeTerminal(ctx, time.Now().Add(-sessionRetention), purgeBatch))
		}},
		{"delete finished budget reservations", func(ctx context.Context) ([]any, error) {
			return rows(projects.budgets.PurgeFinished(ctx, time.Now().Add(-reservationRetention), purgeBatch))
		}},
		{"delete finished jobs", func(ctx context.Context) ([]any, error) {
			return rows(projects.jobs.PurgeFinished(ctx, time.Now().Add(-jobRetention), purgeBatch))
		}},
	}
}

// telemetryChores delete usage records and audit events whose retention is over.
func telemetryChores(telemetry store.TelemetryMaintenanceStore, cfg config.StoreConfig) []chore {
	purge := func(name string, days int, purge func(context.Context, time.Time, int) (int64, error)) chore {
		return chore{name, func(ctx context.Context) ([]any, error) {
			before := time.Now().UTC().AddDate(0, 0, -days)
			return rows(backlog.Drain(ctx, purgeBatch, func(ctx context.Context, limit int) (int64, error) {
				return purge(ctx, before, limit)
			}))
		}}
	}
	return []chore{
		purge("delete old usage records", cfg.LogRetentionDays, telemetry.PurgeRequestLogs),
		purge("delete old audit events", cfg.AuditRetentionDays, telemetry.PurgeAuditEvents),
	}
}

// fileChores delete expired files, and what deleted files and failed uploads have left at
// providers and in the object store.
func fileChores(tables files.CleanupStore, runtime *gwruntime.Holder, manager *reliability.Manager) []chore {
	return []chore{{"clean up files", func(ctx context.Context) ([]any, error) {
		snapshot := runtime.Current()
		result, err := files.Cleaner{Store: tables}.Sweep(execution.WithGate(ctx, manager), snapshot.Config, snapshot.Registry)
		if result == (files.CleanupResult{}) {
			return nil, err
		}
		return []any{
			"expired", result.ExpiredTombstoned,
			"abandoned_uploads", result.UploadsTombstoned,
			"upload_claims_deleted", result.UploadClaimsPurged,
			"provider_uploads_released", result.ProviderUploadsReaped,
			"copies_outdated", result.ProviderFilesRetired,
			"copies_deleted", result.Completed,
			"copies_postponed", result.Retried,
			"files_deleted", result.FilesFinalized,
		}, err
	}}}
}

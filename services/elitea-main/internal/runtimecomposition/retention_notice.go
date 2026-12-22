package runtimecomposition

import (
	"context"
	"log/slog"
)

type retentionBucketCounter interface {
	CountBucketsWithRetention(context.Context) (int64, error)
}

// WarnRetentionNotEnforced says once, at start, that buckets have a retention
// which nothing enforces here. The setting is off by default, so without this
// line an operator learns of it only from files that never go away.
func WarnRetentionNotEnforced(ctx context.Context, config Config, buckets retentionBucketCounter, logger *slog.Logger) {
	if config.MaintenanceSweepsEnabled {
		return
	}
	count, err := buckets.CountBucketsWithRetention(ctx)
	if err != nil {
		logger.WarnContext(ctx, "bucket retention is not enforced here, and the buckets that have one could not be counted", "err", err)
		return
	}
	if count == 0 {
		return
	}
	logger.WarnContext(ctx, "buckets have a retention that is not enforced: expired files are kept until the maintenance sweeps run (ELITEA_RUNTIME_MAINTENANCE_SWEEPS_ENABLED=true, which needs index scheduling)",
		"buckets", count)
}

package spi

import (
	"context"
	"log/slog"
)

// ReconcilePeriodic is the pass the store's supervisor runs every
// reconcileEvery, for the tests that tell it from the startup pass.
func (s *PostgresStore) ReconcilePeriodic(ctx context.Context) (int, error) {
	return s.reconcile(ctx, false)
}

// PoolMaxConns is the store pool's connection ceiling.
func (s *PostgresStore) PoolMaxConns() int32 { return s.pool.Config().MaxConns }

// AuthorizeCall is the listener's authorisation of one call (refusal tests).
func AuthorizeCall(ctx context.Context, method string, allowed []string, refusals RefusalReporter) error {
	_, err := authorizeCall(ctx, method, allowed, slog.New(slog.DiscardHandler), refusals)
	return err
}

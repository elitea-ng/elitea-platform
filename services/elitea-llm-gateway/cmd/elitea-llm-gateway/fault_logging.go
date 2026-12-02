package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

// describeForLog renders PostgreSQL driver errors safely in cause chains
// without connection strings, hosts, or credentials (FU-299 / FU-303).
func describeForLog(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Sprintf("%s (SQLSTATE %s)", pgErr.Message, pgErr.Code), true
	}
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return "could not connect to the database", true
	}
	return "", false
}

func shutdownObservability(provider *observability.Provider, logger *slog.Logger) bool {
	if provider == nil {
		return true
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := provider.Shutdown(shutdownCtx); err != nil {
		if logger != nil {
			logger.Error("observability shutdown error", "err", err)
		}
		return false
	}
	return true
}

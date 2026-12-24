package projectprovisioning

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	sqlStateDeadlockDetected = "40P01"
	maxDropAttempts          = 6
)

// dropBackoff is the wait after attempt. Tests replace it.
var dropBackoff = func(attempt int) time.Duration {
	return time.Duration(attempt) * 250 * time.Millisecond
}

// retryDeadlock runs statement again when PostgreSQL ended it to resolve a
// deadlock. DROP SCHEMA ... CASCADE locks every table of the schema in its own
// order, and a run that still stores results locks them in another; PostgreSQL
// then ends one of the two, and it may be the drop. The statement is its own
// transaction, so nothing of it stays, and the next attempt starts clean. The
// migration runner (internal/infra/db/migrate) treats the same error the same
// way. Any other error is returned at once.
func retryDeadlock(ctx context.Context, statement func() error) error {
	for attempt := 1; ; attempt++ {
		err := statement()
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || pgErr.Code != sqlStateDeadlockDetected || attempt == maxDropAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(dropBackoff(attempt)):
		}
	}
}

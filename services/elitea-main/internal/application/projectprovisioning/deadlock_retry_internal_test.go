package projectprovisioning

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRetryDeadlock(t *testing.T) {
	before := dropBackoff
	dropBackoff = func(int) time.Duration { return 0 }
	t.Cleanup(func() { dropBackoff = before })

	deadlock := fmt.Errorf("exec: %w", &pgconn.PgError{Code: sqlStateDeadlockDetected})
	other := &pgconn.PgError{Code: "42501"}
	for _, test := range []struct {
		name  string
		fails int
		err   error
		calls int
		want  error
	}{
		{"success is not repeated", 0, nil, 1, nil},
		{"a deadlock is tried again", 2, deadlock, 3, nil},
		{"it gives up with the deadlock", maxDropAttempts + 1, deadlock, maxDropAttempts, deadlock},
		{"another error is returned at once", 3, other, 1, other},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			err := retryDeadlock(context.Background(), func() error {
				calls++
				if calls <= test.fails {
					return test.err
				}
				return nil
			})
			if !errors.Is(err, test.want) || calls != test.calls {
				t.Fatalf("err = %v after %d calls, want %v after %d", err, calls, test.want, test.calls)
			}
		})
	}
}

func TestRetryDeadlockStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	deadlock := &pgconn.PgError{Code: sqlStateDeadlockDetected}
	err := retryDeadlock(ctx, func() error { return deadlock })
	if !errors.Is(err, context.Canceled) || !errors.Is(err, deadlock) {
		t.Fatalf("err = %v, want the canceled context and the deadlock", err)
	}
}

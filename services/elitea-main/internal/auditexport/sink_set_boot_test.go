package auditexport

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// noSinks is a SinkSource with no enabled record.
type noSinks struct{}

func (noSinks) EnabledSinks(context.Context) ([]StoredSink, error) { return nil, nil }

// A start before the migrations (the E2E stack starts elitea-main on an
// empty database, then migrates and restarts it) must not refuse the boot
// when the allowlist enables the export: the boot sync waits, and each pass
// runs it again until the tables exist.
func TestSinkSetBootWaitsForTheMigrations(t *testing.T) {
	missing := &pgconn.PgError{Code: "42P01", Message: `relation "elitea_runtime.audit_export_operator_boot" does not exist`}
	var calls []bool
	migrated := false
	set := &SinkSet{
		Source:  noSinks{},
		Factory: &SinkFactory{},
		Sync: func(_ context.Context, boot bool) error {
			calls = append(calls, boot)
			if !migrated {
				return missing
			}
			return nil
		},
	}
	if err := set.Boot(context.Background()); err != nil {
		t.Fatalf("Boot on a database without the export tables: %v, want no error", err)
	}
	if _, err := set.Sinks(context.Background()); !errors.As(err, new(*pgconn.PgError)) {
		t.Fatalf("a pass before the migrations: %v, want the missing table", err)
	}
	migrated = true
	if _, err := set.Sinks(context.Background()); err != nil {
		t.Fatalf("a pass after the migrations: %v", err)
	}
	if _, err := set.Sinks(context.Background()); err != nil {
		t.Fatalf("the next pass: %v", err)
	}
	// Boot, the failed pass and the first migrated pass run the boot sync;
	// the pass after that is inside the sync interval and runs none.
	want := []bool{true, true, true}
	if len(calls) != len(want) {
		t.Fatalf("sync calls %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("sync calls %v, want %v", calls, want)
		}
	}
}

// Any other boot sync error still refuses the boot.
func TestSinkSetBootRefusesOtherErrors(t *testing.T) {
	set := &SinkSet{Source: noSinks{}, Factory: &SinkFactory{}, Sync: func(context.Context, bool) error {
		return &pgconn.PgError{Code: "42501", Message: "permission denied"}
	}}
	if err := set.Boot(context.Background()); err == nil {
		t.Fatal("Boot accepted a permission error")
	}
	if err := (&SinkSet{Source: noSinks{}, Factory: &SinkFactory{}, Sync: func(context.Context, bool) error {
		return ErrSinkNameTaken
	}}).Boot(context.Background()); !errors.Is(err, ErrSinkNameTaken) {
		t.Fatalf("Boot: %v, want ErrSinkNameTaken", err)
	}
}

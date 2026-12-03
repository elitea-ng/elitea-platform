package repos

// The retention class security_signal (ADR-0058 decision 7, issue 2331)
// against a real PostgreSQL built from the ledgered migrations (shared 0300).
// Requires ELITEA_TEST_DATABASE_URL; skips otherwise.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

func TestRetentionClassSecuritySignal(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := NewRetentionPolicyRepo(pool)
	ctx := context.Background()

	// The seeded platform row: a 30-day floor, keep forever (nothing
	// enforces a maximum before the epoch sweeper, #2631), no override.
	seeded, err := store.PlatformPolicy(ctx, retention.ClassSecuritySignal)
	if err != nil {
		t.Fatalf("seeded row: %v", err)
	}
	if seeded.MinAgeDays != 30 || seeded.MaxAgeDays != nil || seeded.AllowProjectOverride || seeded.UpdatedBy != nil {
		t.Fatalf("seeded row = %+v, want min 30, keep forever, no override, never edited", seeded)
	}

	// A platform row saves.
	saved, err := store.SetPlatformPolicy(ctx, retention.Policy{Class: retention.ClassSecuritySignal, MinAgeDays: 30}, 1, nil)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.UpdatedBy == nil || *saved.UpdatedBy != 1 || saved.MaxAgeDays != nil {
		t.Fatalf("saved = %+v", saved)
	}
	// A maximum nothing enforces yet is refused, and the row stays.
	if _, err := store.SetPlatformPolicy(ctx, retention.Policy{
		Class: retention.ClassSecuritySignal, MinAgeDays: 30, MaxAgeDays: ptrInt(400),
	}, 1, nil); err == nil || !strings.Contains(err.Error(), retention.ErrNotEnforced.Error()) {
		t.Fatalf("a 400-day maximum = %v, want ErrNotEnforced", err)
	}
	if again, err := store.PlatformPolicy(ctx, retention.ClassSecuritySignal); err != nil || again.MaxAgeDays != nil {
		t.Fatalf("after a refused save = %+v, %v; want keep forever", again, err)
	}

	// The CHECK admits the eight classes and nothing else.
	_, err = pool.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, min_age_days)
VALUES ('security_signal_extra', 'platform', 0)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "retention_policy_data_class_check" {
		t.Fatalf("a ninth class = %v, want the data_class CHECK", err)
	}
	var classes int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = ANY ($1)`,
		classNames()).Scan(&classes); err != nil {
		t.Fatal(err)
	}
	if classes != len(retention.Classes) {
		t.Fatalf("%d seeded platform rows for the Go classes, want %d", classes, len(retention.Classes))
	}
}

func classNames() []string {
	out := make([]string, 0, len(retention.Classes))
	for _, c := range retention.Classes {
		out = append(out, string(c))
	}
	return out
}

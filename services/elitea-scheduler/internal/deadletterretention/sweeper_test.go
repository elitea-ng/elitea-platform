package deadletterretention

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// unusedStore fails the test on any database call.
type unusedStore struct{ t *testing.T }

func (u unusedStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	u.t.Fatal("the store was used")
	return nil, nil
}
func (u unusedStore) QueryRow(context.Context, string, ...any) pgx.Row {
	u.t.Fatal("the store was used")
	return nil
}
func (u unusedStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	u.t.Fatal("the store was used")
	return pgconn.CommandTag{}, nil
}

// A maintenance window suppresses the pass before it reads anything.
func TestMaintenanceSuppressesThePass(t *testing.T) {
	sweeper, err := New(unusedStore{t}, func(context.Context) bool { return true }, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || !stats.Suppressed {
		t.Fatalf("stats=%+v err=%v, want a suppressed pass", stats, err)
	}
	if outcome, err := sweeper.Pass(context.Background()); err != nil || outcome != "maintenance" {
		t.Fatalf("pass outcome %q err %v, want maintenance", outcome, err)
	}
}

func TestNewRefusesAMissingStoreOrGate(t *testing.T) {
	if _, err := New(nil, func(context.Context) bool { return false }, Config{}, nil); err == nil {
		t.Fatal("a sweeper without a store was built")
	}
	if _, err := New(unusedStore{t}, nil, Config{}, nil); err == nil {
		t.Fatal("a sweeper without a maintenance gate was built")
	}
}

// The daemon constructs, gates and runs the sweeper.
func TestTheDaemonRunsTheSweeper(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "cmd", "elitea-scheduler", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"deadletterretention.New(pool, maintenanceSwitch.Active", "deadLetterSweeper.Pass)", "AdminAuditDays:      cfg.AuditRetentionDays"} {
		if !strings.Contains(string(raw), fragment) {
			t.Errorf("cmd/elitea-scheduler/main.go no longer contains %q", fragment)
		}
	}
}

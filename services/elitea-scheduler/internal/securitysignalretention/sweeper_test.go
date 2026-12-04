package securitysignalretention

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
)

// errStop ends a pass at the candidate query, after the cutoff is known.
var errStop = errors.New("stop at the candidate query")

// recordingStore records every statement. The ledger is present; the
// candidate query records its arguments and stops the pass.
type recordingStore struct {
	queryRows []string
	queries   []string
	queryArgs [][]any
	begins    int
}

type boolRow struct{ v bool }

func (r boolRow) Scan(dest ...any) error {
	*(dest[0].(*bool)) = r.v
	return nil
}

func (s *recordingStore) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	s.queryRows = append(s.queryRows, sql)
	return boolRow{v: true}
}

func (s *recordingStore) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.queries = append(s.queries, sql)
	s.queryArgs = append(s.queryArgs, args)
	return nil, errStop
}

func (s *recordingStore) Begin(context.Context) (pgx.Tx, error) {
	s.begins++
	return nil, errors.New("no transaction in a unit test")
}

func (s *recordingStore) touched() int { return len(s.queryRows) + len(s.queries) + s.begins }

func openGate(context.Context) bool   { return false }
func closedGate(context.Context) bool { return true }

func days(n int) *int { return &n }

func fixedPolicy(d retentionpolicy.Decision) retentionpolicy.Reader {
	return func(context.Context) (retentionpolicy.Decision, error) { return d, nil }
}

func newTestSweeper(t *testing.T, store Store, gate Gate, policy retentionpolicy.Reader, at time.Time) *Sweeper {
	t.Helper()
	s, err := New(store, gate, policy, Config{}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.now = func() time.Time { return at }
	return s
}

// A maintenance window stops the pass before the policy, the ledger or any
// row is read (the pattern of auditretention's
// TestAMaintenanceWindowDeletesNothing).
func TestAMaintenanceWindowDeletesNothing(t *testing.T) {
	t.Parallel()
	store := &recordingStore{}
	policyRead := false
	policy := func(context.Context) (retentionpolicy.Decision, error) {
		policyRead = true
		return retentionpolicy.Decision{Set: true, MaxAgeDays: days(400)}, nil
	}
	sweeper := newTestSweeper(t, store, closedGate, policy, time.Now())
	stats, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if !stats.Suppressed || stats.Deleted != 0 || stats.Batches != 0 {
		t.Fatalf("stats %+v, want a suppressed pass that deleted nothing", stats)
	}
	if store.touched() != 0 || policyRead {
		t.Fatalf("a suppressed pass touched the database (%d statements, policy read %v)", store.touched(), policyRead)
	}
	outcome, err := sweeper.Pass(context.Background())
	if err != nil || outcome != routines.OutcomeMaintenance {
		t.Fatalf("Pass = %q, %v; want %q", outcome, err, routines.OutcomeMaintenance)
	}
}

// The seeded row (400 days, never saved) is the policy: the cutoff is 400
// days behind the clock. A saved keep-forever row deletes nothing and reads
// no ledger row.
func TestPolicyDecidesTheCutoff(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	store := &recordingStore{}
	_, err := newTestSweeper(t, store, openGate, fixedPolicy(retentionpolicy.Decision{Set: true, MaxAgeDays: days(400)}), now).
		Sweep(context.Background())
	if !errors.Is(err, errStop) || len(store.queryArgs) != 1 {
		t.Fatalf("err %v, %d candidate queries", err, len(store.queryArgs))
	}
	if got, want := store.queryArgs[0][0].(time.Time), now.Add(-400*24*time.Hour); !got.Equal(want) {
		t.Fatalf("cutoff %s, want %s", got, want)
	}

	for name, d := range map[string]retentionpolicy.Decision{
		"saved keep forever": {Set: true},
		"no policy row":      {},
	} {
		store := &recordingStore{}
		stats, err := newTestSweeper(t, store, openGate, fixedPolicy(d), now).Sweep(context.Background())
		if err != nil || !stats.KeptForever || store.touched() != 0 {
			t.Errorf("%s: stats %+v err %v, %d statements; want kept forever and no statement", name, stats, err, store.touched())
		}
	}
}

// A maximum below the ADR floor fails the pass rather than deleting.
func TestMaximumBelowTheFloorDeletesNothing(t *testing.T) {
	t.Parallel()
	store := &recordingStore{}
	_, err := newTestSweeper(t, store, openGate, fixedPolicy(retentionpolicy.Decision{Set: true, MaxAgeDays: days(29)}), time.Now()).
		Sweep(context.Background())
	if err == nil || !strings.Contains(err.Error(), "floor") || store.touched() != 0 {
		t.Fatalf("err %v, %d statements", err, store.touched())
	}
}

// A policy that cannot be read fails the pass with nothing deleted.
func TestUnreadablePolicyDeletesNothing(t *testing.T) {
	t.Parallel()
	store := &recordingStore{}
	boom := errors.New("policy unavailable")
	policy := func(context.Context) (retentionpolicy.Decision, error) { return retentionpolicy.Decision{}, boom }
	if _, err := newTestSweeper(t, store, openGate, policy, time.Now()).Sweep(context.Background()); !errors.Is(err, boom) || store.touched() != 0 {
		t.Fatalf("err %v, %d statements", err, store.touched())
	}
}

func TestNewRequiresStoreGateAndPolicy(t *testing.T) {
	t.Parallel()
	policy := fixedPolicy(retentionpolicy.Decision{})
	if _, err := New(nil, openGate, policy, Config{}, nil); err == nil {
		t.Error("no store accepted")
	}
	if _, err := New(&recordingStore{}, nil, policy, Config{}, nil); err == nil {
		t.Error("no gate accepted")
	}
	if _, err := New(&recordingStore{}, openGate, nil, Config{}, nil); err == nil {
		t.Error("no policy accepted")
	}
	s, err := New(&recordingStore{}, openGate, policy, Config{}, nil)
	if err != nil || s.Interval() != DefaultInterval || s.cfg.BatchSize != DefaultBatchSize || s.cfg.MaxBatchesPerPass != DefaultMaxBatchesPerPass {
		t.Fatalf("defaults: %+v %v", s, err)
	}
}

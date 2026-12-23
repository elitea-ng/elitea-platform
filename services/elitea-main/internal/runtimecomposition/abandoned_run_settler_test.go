package runtimecomposition

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type fakeAbandonedStore struct {
	batches [][]repos.SettledAbandonedRun
	graces  []time.Duration
	err     error
}

func (f *fakeAbandonedStore) SettleAbandonedRuns(_ context.Context, grace time.Duration, _ int) ([]repos.SettledAbandonedRun, error) {
	f.graces = append(f.graces, grace)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.batches) == 0 {
		return nil, nil
	}
	batch := f.batches[0]
	f.batches = f.batches[1:]
	return batch, nil
}

type fakeNotifier struct{ ids []string }

func (f *fakeNotifier) NotifyMainSettled(_ context.Context, id string, _ uint64, _ executionapp.SettlementOutcome) {
	f.ids = append(f.ids, id)
}

func TestAbandonedRunSettlerNotifiesEverySettledRunAndKeepsGoingOnAFullBatch(t *testing.T) {
	full := make([]repos.SettledAbandonedRun, abandonedRunSweepBatch)
	for i := range full {
		full[i] = repos.SettledAbandonedRun{ExecutionID: "e", Generation: 1, Outcome: executionapp.SettlementFailed, Cause: repos.AbandonedNoTerminal}
	}
	store := &fakeAbandonedStore{batches: [][]repos.SettledAbandonedRun{full, {{ExecutionID: "last", Generation: 1, Outcome: executionapp.SettlementCancelled, Cause: repos.AbandonedCancelled}}}}
	notifier := &fakeNotifier{}
	settler, err := newAbandonedRunSettler(store, notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := settler.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(notifier.ids) != abandonedRunSweepBatch+1 || notifier.ids[len(notifier.ids)-1] != "last" {
		t.Fatalf("notified %d runs, want %d", len(notifier.ids), abandonedRunSweepBatch+1)
	}
	for _, grace := range store.graces {
		if grace != repos.AbandonedRunGrace {
			t.Fatalf("grace = %s", grace)
		}
	}
}

func TestAbandonedRunSettlerReportsAStoreFailure(t *testing.T) {
	settler, err := newAbandonedRunSettler(&fakeAbandonedStore{err: errors.New("down")}, &fakeNotifier{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := settler.Sweep(t.Context()); err == nil {
		t.Fatal("a store failure was swallowed")
	}
}

func TestAbandonedRunSettlerNeedsItsDependencies(t *testing.T) {
	if _, err := newAbandonedRunSettler(nil, &fakeNotifier{}, slog.Default()); err == nil {
		t.Fatal("a missing store was accepted")
	}
}

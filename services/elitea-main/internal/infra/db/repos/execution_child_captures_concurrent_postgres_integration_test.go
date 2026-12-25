package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
)

var (
	captureApplication = na(23)
	captureVersion     = nv(29)
)

// captureWorld holds running executions of one project and one person.
type captureWorld struct {
	*effectsWorld
	repo   *ExecutionChildScopesRepository
	claims []storage.ContentClaim
}

func newCaptureWorld(t *testing.T, executions int) *captureWorld {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewExecutionChildScopesRepository(pool, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &captureWorld{effectsWorld: &effectsWorld{t: t, pool: pool}, repo: repo}
	for index := range executions {
		execution := fmt.Sprintf("%032x", 0xa000+index)
		w.job(execution, pn(1), "RUNNING")
		w.claims = append(w.claims, w.access(execution, pn(1), fmt.Sprintf("%032x", 0xb000+index), 1, byte(0x21+index)))
		w.admit(execution)
	}
	return w
}

// savedVersion is one saved version: the source and what Main froze from it.
type savedVersion struct {
	source, frozen json.RawMessage
}

func newSavedVersion(instructions string) savedVersion {
	source, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": instructions})
	frozen, _ := json.Marshal(map[string]any{"agent_type": "pipeline", "instructions": instructions, "frozen": true})
	return savedVersion{source: source, frozen: frozen}
}

func (w *captureWorld) capture(ctx context.Context, claim storage.ContentClaim, version savedVersion) error {
	digest := scope.FrozenDefinitionDigest(pn(1), captureApplication, captureVersion, version.frozen)
	return w.repo.CaptureFrozenSavedChildVersion(ctx, claim, captureApplication, captureVersion, digest, version.frozen, version.source)
}

func (w *captureWorld) captured(claim storage.ContentClaim) int {
	w.t.Helper()
	var count int
	if err := w.pool.QueryRow(w.t.Context(), `SELECT count(*) FROM elitea_runtime.execution_saved_child_captures WHERE execution_id=$1`, claim.ExecutionID).Scan(&count); err != nil {
		w.t.Fatal(err)
	}
	return count
}

// together runs every capture at the same moment and returns their answers.
func together(captures []func() error) []error {
	failures := make([]error, len(captures))
	start := make(chan struct{})
	var group sync.WaitGroup
	for index, capture := range captures {
		group.Go(func() {
			<-start
			failures[index] = capture()
		})
	}
	close(start)
	group.Wait()
	return failures
}

// Executions that reach the same new saved version at the same moment share
// its definition rows and its receipt. Each must get its own capture.
func TestPostgresConcurrentExecutionsCaptureOneSavedChildVersion(t *testing.T) {
	const executions, rounds = 4, 40
	w := newCaptureWorld(t, executions)
	for round := range rounds {
		version := newSavedVersion(fmt.Sprintf("shared %d", round))
		var captures []func() error
		for _, claim := range w.claims {
			captures = append(captures, func() error { return w.capture(t.Context(), claim, version) })
		}
		for execution, err := range together(captures) {
			if err != nil {
				t.Fatalf("round %d execution %d: %v", round, execution, err)
			}
		}
	}
	for _, claim := range w.claims {
		if got := w.captured(claim); got != rounds {
			t.Fatalf("execution %s has %d captures, want %d", claim.ExecutionID, got, rounds)
		}
	}
}

// Parallel branches of one execution capture different versions, and one
// version twice. The captures run one after the other and all succeed.
func TestPostgresConcurrentCapturesOfOneExecutionAllSucceed(t *testing.T) {
	const versions, rounds = 4, 15
	w := newCaptureWorld(t, 1)
	for round := range rounds {
		var captures []func() error
		for index := range versions {
			version := newSavedVersion(fmt.Sprintf("branch %d of round %d", index, round))
			capture := func() error { return w.capture(t.Context(), w.claims[0], version) }
			captures = append(captures, capture, capture)
		}
		for index, err := range together(captures) {
			if err != nil {
				t.Fatalf("round %d capture %d: %v", round, index, err)
			}
		}
	}
	if got := w.captured(w.claims[0]); got != versions*rounds {
		t.Fatalf("captures = %d, want %d", got, versions*rounds)
	}
}

// The limits of one execution hold when its captures run at the same moment:
// exactly the captures that fit are stored, and the others are refused.
func TestPostgresConcurrentCapturesKeepTheExecutionLimits(t *testing.T) {
	const contenders = 8
	for _, test := range []struct {
		name string
		// stored captures exist before the contenders start.
		stored, fit, padding int
	}{
		{name: "count", stored: 126, fit: 2},
		// Source and frozen bytes count: two captures of 2 x 900 KiB fit in 4 MiB.
		{name: "bytes", fit: 2, padding: 900 * 1024},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newCaptureWorld(t, 1)
			for index := range test.stored {
				if err := w.capture(t.Context(), w.claims[0], newSavedVersion(fmt.Sprintf("stored %d", index))); err != nil {
					t.Fatalf("stored capture %d: %v", index, err)
				}
			}
			var captures []func() error
			for index := range contenders {
				version := newSavedVersion(fmt.Sprintf("contender %d %s", index, strings.Repeat("x", test.padding)))
				captures = append(captures, func() error { return w.capture(t.Context(), w.claims[0], version) })
			}
			accepted := 0
			for index, err := range together(captures) {
				switch {
				case err == nil:
					accepted++
				case !errors.Is(err, scope.ErrDenied):
					t.Fatalf("contender %d: %v, want a refusal by the limit", index, err)
				}
			}
			if accepted != test.fit {
				t.Fatalf("accepted = %d, want %d", accepted, test.fit)
			}
			if got := w.captured(w.claims[0]); got != test.stored+test.fit {
				t.Fatalf("stored captures = %d, want %d", got, test.stored+test.fit)
			}
		})
	}
}

// A capture can wait on another execution's uncommitted row. It continues when
// that row commits, but only if its own claim still holds at that time.
func TestPostgresCaptureOfASavedChildWaitsAndChecksItsClaimAgain(t *testing.T) {
	for _, test := range []struct {
		name    string
		expired bool
		want    error
	}{
		{name: "the claim still holds"},
		{name: "the deadline passed during the wait", expired: true, want: scope.ErrDenied},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newCaptureWorld(t, 1)
			version := newSavedVersion("shared")
			first, err := w.pool.BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = first.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := captureMainSourceReference(t.Context(), pgxExecutor{queryer: first}, pn(1), objectids.UserIDFromTestNumber(11), captureApplication, captureVersion, version.source); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			second := make(chan error, 1)
			go func() { second <- w.capture(ctx, w.claims[0], version) }()
			waitForBlockedCapture(ctx, t, w.pool, second)
			if test.expired {
				w.exec(`UPDATE elitea_runtime.command_outbox SET deadline=clock_timestamp()-interval '1 second' WHERE execution_id=$1`, w.claims[0].ExecutionID)
			}
			if err := first.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := <-second; !errors.Is(got, test.want) {
				t.Fatalf("the waiting capture: %v, want %v", got, test.want)
			}
			want := 1
			if test.expired {
				want = 0
			}
			if got := w.captured(w.claims[0]); got != want {
				t.Fatalf("captures = %d, want %d", got, want)
			}
		})
	}
}

package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"testing"
	"time"

	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Two chats with the same settings store one definition row and one receipt
// between them. When their first messages arrive together, both captures insert
// the same rows, and both must return the one stored source: a capture that
// fails here refused the message with 422 (#4491).
func TestPostgresConcurrentCapturesOfOneDefinitionAllSucceed(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewExecutionChildScopesRepository(pool, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const chats = 4
	for _, test := range []struct {
		name string
		// stored: another person already stored the definition, so only the
		// receipts race.
		stored bool
		rounds int
	}{
		{name: "a new definition", rounds: 40},
		{name: "a definition another person stored", stored: true, rounds: 250},
	} {
		t.Run(test.name, func(t *testing.T) {
			for round := range test.rounds {
				request := app.RootSourceCaptureRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorID: objectids.UserIDFromTestNumber(11), VersionDetails: json.RawMessage(fmt.Sprintf(
					`{"agent_type":"agent","instructions":"","llm_settings":{"max_tokens":%d},"meta":{"stored":%t},"tools":[]}`,
					1000+round, test.stored))}
				if test.stored {
					other := request
					other.ActorID = objectids.UserIDFromTestNumber(12)
					if _, err := repo.CaptureOriginalRootSource(t.Context(), other); err != nil {
						t.Fatal(err)
					}
				}
				references := make([]scope.SourceReference, chats)
				failures := make([]error, chats)
				start := make(chan struct{})
				var group sync.WaitGroup
				for chat := range chats {
					group.Go(func() {
						<-start
						references[chat], failures[chat] = repo.CaptureOriginalRootSource(t.Context(), request)
					})
				}
				close(start)
				group.Wait()
				for chat := range chats {
					if failures[chat] != nil {
						t.Fatalf("round %d chat %d: %v", round, chat, failures[chat])
					}
					if references[chat] != references[0] {
						t.Fatalf("round %d: two sources for one definition", round)
					}
				}
			}
		})
	}
}

// The same race with the order fixed: the second capture waits on the first
// one's uncommitted row and continues when it commits.
func TestPostgresCaptureWaitsForTheSameDefinitionBeingStored(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewExecutionChildScopesRepository(pool, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	definition := json.RawMessage(`{"agent_type":"agent","instructions":"","llm_settings":{},"meta":{},"tools":[]}`)
	first, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(t.Context()) }()
	stored, err := captureMainSourceReference(t.Context(), pgxExecutor{queryer: first}, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(11), objectids.ApplicationID{}, objectids.ApplicationVersionID{}, definition)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		reference scope.SourceReference
		err       error
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	second := make(chan answer, 1)
	go func() {
		reference, captureErr := repo.CaptureOriginalRootSource(ctx,
			app.RootSourceCaptureRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ActorID: objectids.UserIDFromTestNumber(11), VersionDetails: definition})
		second <- answer{reference, captureErr}
	}()
	waitForBlockedCapture(ctx, t, pool, second)
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-second; got.err != nil || got.reference != stored {
		t.Fatalf("the second capture: reference=%+v err=%v", got.reference, got.err)
	}
}

// waitForBlockedCapture returns when a capture waits for a lock.
func waitForBlockedCapture[T any](ctx context.Context, t *testing.T, pool *pgxpool.Pool, done <-chan T) {
	t.Helper()
	for {
		select {
		case <-done:
			t.Fatal("the second capture did not wait for the first")
		case <-ctx.Done():
			t.Fatal("the second capture never blocked")
		default:
		}
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (
SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
  AND query LIKE '%execution_captured_definitions%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
	}
}

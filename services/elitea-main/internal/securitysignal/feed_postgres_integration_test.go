package securitysignal

// The live feed against the ledger (ADR-0058 E5.12, issue 2414): a signal
// ingested in a transaction is published once that transaction commits, and
// never when it rolls back. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestFeedPublishesAnIngestedSignalAfterCommitOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	var (
		mu        sync.Mutex
		published []FeedFrame
	)
	feed, err := NewFeed(FeedConfig{
		Committed: CommittedSignals(pool),
		Publish: func(_ context.Context, f FeedFrame) error {
			mu.Lock()
			defer mu.Unlock()
			published = append(published, f)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ing := newTestIngester()
	ing.SetFeed(feed)

	// Rolled back: offered, never visible, never published.
	rolledBack := validInput()
	errRollback := errors.New("roll back")
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := ing.Ingest(ctx, tx, rolledBack); err != nil {
			return err
		}
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatalf("rolled back ingest: %v", err)
	}

	// Open: offered, not yet committed, so not published.
	committed := validInput()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ing.Ingest(ctx, tx, committed); err != nil {
		t.Fatal(err)
	}
	feed.Round(ctx)
	mu.Lock()
	early := len(published)
	mu.Unlock()
	if early != 0 {
		t.Fatalf("published %d frames before the commit", early)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	feed.Round(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(published) != 1 || published[0].SignalID != committed.EventID {
		t.Fatalf("published %+v, want only the committed signal", published)
	}
	got := published[0]
	if got.ProjectID == nil || *got.ProjectID != committed.ProjectID || got.Type != committed.Type || got.Severity == "" {
		t.Fatalf("frame = %+v, want project %d and type %s", got, committed.ProjectID, committed.Type)
	}

	// A redelivery is a duplicate: no second frame is offered.
	ingestOne(t, pool, ing, committed)
	mu.Unlock()
	feed.Round(ctx)
	mu.Lock()
	if len(published) != 1 {
		t.Fatalf("a duplicate published again: %+v", published)
	}
}

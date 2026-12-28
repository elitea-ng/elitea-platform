package mcp_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
)

func TestPostgresBuilderChangesetsAtomicClaimAndTTLSweep(t *testing.T) {
	pool := newMCPPool(t)
	ctx := context.Background()
	store := mcp.NewPostgresBuilderChangesetStore(pool)
	if store == nil {
		t.Fatal("NewPostgresBuilderChangesetStore returned nil")
	}

	now := time.Now().UTC()
	csID := "0123456789abcdef0123456789abcdef"
	fp := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	inserted, err := store.Put(ctx, mcp.BuilderChangeset{
		ID:          csID,
		ProjectID:   objectids.ProjectIDFromTestNumber(1),
		UserID:      objectids.UserIDFromTestNumber(41),
		Fingerprint: fp,
		EntityType:  "agent",
		Op:          "create",
		AfterJSON:   json.RawMessage(`{"name":"PGAgent","description":"PG test"}`),
		Destructive: true,
		CreatedAt:   now,
		ExpiresAt:   now.Add(mcp.BuilderChangesetTTL),
	})
	if err != nil {
		t.Fatalf("Put changeset: %v", err)
	}

	// Fingerprint deduplication returns the same pending changeset.
	dedup, err := store.FindPendingByFingerprint(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), fp, now.Add(time.Minute))
	if err != nil || dedup == nil || dedup.ID != inserted.ID {
		t.Fatalf("FindPendingByFingerprint: dedup=%+v err=%v", dedup, err)
	}

	// Unconfirmed destructive changeset refuses ClaimApply.
	if _, err := store.ClaimApply(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), csID, now); err == nil {
		t.Fatal("expected ClaimApply on unconfirmed destructive changeset to fail")
	}

	// Confirm by wrong user cannot confirm; owner confirms.
	wrongConfirm, err := store.Confirm(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(99), csID, now)
	if err != nil || wrongConfirm {
		t.Fatalf("expected wrong user confirm false, got %v %v", wrongConfirm, err)
	}
	ok, err := store.Confirm(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), csID, now)
	if err != nil || !ok {
		t.Fatalf("owner confirm: ok=%v err=%v", ok, err)
	}

	// Concurrent atomic ClaimApply against real PostgreSQL: exactly 1 succeeds.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if claimed, err := store.ClaimApply(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), csID, now); err == nil && claimed != nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 ClaimApply winner in PostgreSQL, got %d", wins.Load())
	}

	// Expired changesets are swept in bounded batches.
	expiredID := "fedcba9876543210fedcba9876543210"
	_, err = store.Put(ctx, mcp.BuilderChangeset{
		ID:          expiredID,
		ProjectID:   objectids.ProjectIDFromTestNumber(1),
		UserID:      objectids.UserIDFromTestNumber(41),
		Fingerprint: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		EntityType:  "skill",
		Op:          "create",
		AfterJSON:   json.RawMessage(`{"name":"exp-skill"}`),
		CreatedAt:   now.Add(-2 * time.Hour),
		ExpiresAt:   now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("Put expired: %v", err)
	}
	swept, err := store.SweepExpired(ctx, objectids.ProjectIDFromTestNumber(1), now, 10)
	if err != nil || swept < 1 {
		t.Fatalf("SweepExpired: swept=%d err=%v", swept, err)
	}
}

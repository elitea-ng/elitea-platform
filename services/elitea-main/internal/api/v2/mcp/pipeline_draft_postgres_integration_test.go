package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
)

func TestPostgresPipelineDraftSessionsCASAndTTLSweep(t *testing.T) {
	pool := newMCPPool(t)
	ctx := context.Background()
	store := mcp.NewPostgresPipelineDraftStore(pool)
	if store == nil {
		t.Fatal("NewPostgresPipelineDraftStore returned nil")
	}

	now := time.Now().UTC()
	draftID := uuid.NewString()
	created, err := store.Create(ctx, mcp.PipelineDraftSession{
		ID:          draftID,
		ProjectID:   objectids.ProjectIDFromTestNumber(1),
		UserID:      objectids.UserIDFromTestNumber(41),
		Revision:    1,
		DocJSON:     json.RawMessage(`{"name":"PGPipe","trigger":"chat","state":{},"nodes":[]}`),
		TriggerType: "chat",
		CreatedAt:   now,
		UpdatedAt:   now,
		ExpiresAt:   now.Add(mcp.PipelineDraftTTL),
	})
	if err != nil {
		t.Fatalf("Create draft session: %v", err)
	}
	if created.Revision != 1 {
		t.Fatalf("expected revision 1, got %d", created.Revision)
	}

	// Foreign user and wrong project get uniform ErrDraftNotFound.
	if _, err := store.Get(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(99), draftID, now); !errors.Is(err, mcp.ErrDraftNotFound) {
		t.Fatalf("expected foreign user ErrDraftNotFound, got %v", err)
	}
	if _, err := store.Get(ctx, objectids.ProjectIDFromTestNumber(2), objectids.UserIDFromTestNumber(41), draftID, now); !errors.Is(err, mcp.ErrDraftNotFound) {
		t.Fatalf("expected wrong project ErrDraftNotFound, got %v", err)
	}

	// Concurrent 8-goroutine CAS at expected_revision=1: exactly 1 winner, 7 conflicts.
	var wins atomic.Int32
	var conflicts atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			nextDoc := json.RawMessage(`{"name":"PGPipe","trigger":"chat","state":{},"nodes":[{"id":"n1","type":"state_modifier"}]}`)
			if _, err := store.CompareAndSwap(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), draftID, 1, nextDoc, now.Add(time.Second)); err == nil {
				wins.Add(1)
			} else if errors.Is(err, mcp.ErrDraftRevisionConflict) {
				conflicts.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 7 {
		t.Fatalf("expected 1 CAS win and 7 conflicts, got wins=%d conflicts=%d", wins.Load(), conflicts.Load())
	}

	appID := objectids.ApplicationIDFromTestNumber(701)
	verID := objectids.ApplicationVersionIDFromTestNumber(801)
	swappedTarget, err := store.CompareAndSwapWithTarget(
		ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), draftID, 2,
		json.RawMessage(`{"name":"PGPipe","trigger":"chat","state":{},"nodes":[{"id":"n1","type":"state_modifier"}]}`),
		&appID, &verID, now.Add(2*time.Second),
	)
	if err != nil || swappedTarget.Revision != 3 || swappedTarget.ApplicationID == nil || *swappedTarget.ApplicationID != appID || swappedTarget.VersionID == nil || *swappedTarget.VersionID != verID {
		t.Fatalf("expected CompareAndSwapWithTarget to persist application_id=%s version_id=%s rev=3, got sess=%+v err=%v", appID, verID, swappedTarget, err)
	}

	// Expired draft sessions are swept in bounded batches without removing active drafts.
	expiredID := uuid.NewString()
	_, err = store.Create(ctx, mcp.PipelineDraftSession{
		ID:          expiredID,
		ProjectID:   objectids.ProjectIDFromTestNumber(1),
		UserID:      objectids.UserIDFromTestNumber(41),
		Revision:    1,
		DocJSON:     json.RawMessage(`{"name":"ExpiredPipe","trigger":"chat","state":{},"nodes":[]}`),
		TriggerType: "chat",
		CreatedAt:   now.Add(-2 * time.Hour),
		UpdatedAt:   now.Add(-2 * time.Hour),
		ExpiresAt:   now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("Create expired draft: %v", err)
	}
	swept, err := store.SweepExpired(ctx, objectids.ProjectIDFromTestNumber(1), now, 10)
	if err != nil || swept < 1 {
		t.Fatalf("SweepExpired: swept=%d err=%v", swept, err)
	}
	if _, err := store.Get(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(41), draftID, now); err != nil {
		t.Fatalf("active draft should survive sweep, got %v", err)
	}
}

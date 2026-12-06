package securitysignal

// The notice reference against a real PostgreSQL (ADR-0058 E6.8, issue
// 2680): stored for the first signal of a window (to the signal) and for a
// later one (to the window), minted at ingest for a refusal of a notice type
// that came without one, and looked up by the signal id and the window id.
// Runs when ELITEA_TEST_DATABASE_URL is set (newLedgerPool).

import (
	"context"
	"testing"
	"time"
)

func TestReferenceResolvesToTheSignalOrItsWindow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 6, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	ctx := context.Background()

	first := equalInput(1)
	first.NoticeReference = NewReference()
	firstRow, firstOut := mustIngest(t, pool, ing, first)
	if firstOut.Coalesced || firstRow.ID == 0 || firstOut.WindowID == 0 {
		t.Fatalf("the first signal: %+v", firstOut)
	}
	if ref, ok, err := ResolveReference(ctx, pool, first.NoticeReference); err != nil || !ok || ref.SignalID != firstRow.ID || ref.WindowID != 0 {
		t.Fatalf("the first signal's reference resolves to %+v (%v, %v), want signal %d", ref, ok, err, firstRow.ID)
	}
	if got, ok, err := ReferenceOfSignal(ctx, pool, firstRow.ID); err != nil || !ok || got != first.NoticeReference {
		t.Fatalf("ReferenceOfSignal = %q, %v, %v; want %q", got, ok, err, first.NoticeReference)
	}

	later := equalInput(2)
	later.NoticeReference = NewReference()
	if _, out := mustIngest(t, pool, ing, later); !out.Coalesced || out.WindowID != firstOut.WindowID {
		t.Fatalf("the later signal: %+v", out)
	}
	if ref, ok, err := ResolveReference(ctx, pool, later.NoticeReference); err != nil || !ok || ref.WindowID != firstOut.WindowID || ref.SignalID != 0 {
		t.Fatalf("the later signal's reference resolves to %+v (%v, %v), want window %d", ref, ok, err, firstOut.WindowID)
	}
	// The window's first folded reference; the first signal's stays on its row.
	clock.Set(clock.Now().Add(time.Second))
	third := equalInput(3)
	third.NoticeReference = NewReference()
	mustIngest(t, pool, ing, third)
	if got, ok, err := ReferenceOfWindow(ctx, pool, firstOut.WindowID); err != nil || !ok || got != later.NoticeReference {
		t.Fatalf("ReferenceOfWindow = %q, %v, %v; want %q", got, ok, err, later.NoticeReference)
	}
}

func TestIngestMintsTheReferenceOfANoticeTypeOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 6, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	ctx := context.Background()

	// A refusal of a notice type without a producer reference: minted.
	refused := equalInput(1)
	refusedRow, out := mustIngest(t, pool, ing, refused)
	if out.Coalesced {
		t.Fatalf("refusal: %+v", out)
	}
	ref, ok, err := ReferenceOfSignal(ctx, pool, refusedRow.ID)
	if err != nil || !ok || !ValidReference(ref) {
		t.Fatalf("no minted reference for a refusal: %q, %v, %v", ref, ok, err)
	}
	if r, ok, err := ResolveReference(ctx, pool, ref); err != nil || !ok || r.SignalID != refusedRow.ID {
		t.Fatalf("the minted reference resolves to %+v (%v, %v)", r, ok, err)
	}
	// A later refusal folded without one: its minted reference is the window's.
	folded := equalInput(2)
	if _, out := mustIngest(t, pool, ing, folded); !out.Coalesced {
		t.Fatalf("folded: %+v", out)
	}
	if got, ok, err := ReferenceOfWindow(ctx, pool, out.WindowID); err != nil || !ok || !ValidReference(got) || got == ref {
		t.Fatalf("ReferenceOfWindow = %q, %v, %v", got, ok, err)
	}

	// A platform signal and a flagged secret (the request went through):
	// no reference.
	platform := validInput()
	platform.Type, platform.Disposition, platform.Actor.Role, platform.ProjectID = "platform.sink_changed", DispositionObserved, "subject", 0
	flagged := validInput()
	flagged.Type, flagged.Disposition, flagged.Actor.Role = "content.secret", DispositionFlagged, "subject"
	for _, in := range []Input{platform, flagged} {
		row, out := mustIngest(t, pool, ing, in)
		if out.Coalesced || row.ID == 0 {
			t.Fatalf("%s: %+v", in.Type, out)
		}
		if got, ok, err := ReferenceOfSignal(ctx, pool, row.ID); err != nil || ok || got != "" {
			t.Errorf("%s %s has reference %q (%v, %v)", in.Type, in.Disposition, got, ok, err)
		}
	}

	// A signal id and a window id that hold no reference: not found.
	if got, ok, err := ReferenceOfSignal(ctx, pool, 1<<40); err != nil || ok || got != "" {
		t.Errorf("unknown signal: %q, %v, %v", got, ok, err)
	}
	if got, ok, err := ReferenceOfWindow(ctx, pool, 1<<40); err != nil || ok || got != "" {
		t.Errorf("unknown window: %q, %v, %v", got, ok, err)
	}
}

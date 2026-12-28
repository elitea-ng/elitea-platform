package securitysignal

// The notice reference against a real PostgreSQL (ADR-0058 E6.8, issue
// 2680): stored for the first signal of a window (to the signal) and for a
// later one (to the window), minted at ingest for a refusal of a notice type
// that came without one, and looked up by the signal id and the window id.
// Runs when ELITEA_TEST_DATABASE_URL is set (newLedgerPool).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// uuidForm is ref with the dashes of a uuid.
func uuidForm(ref string) string {
	return ref[:8] + "-" + ref[8:12] + "-" + ref[12:16] + "-" + ref[16:20] + "-" + ref[20:]
}

func TestReferenceResolvesToTheSignalOrItsWindow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 6, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	ctx := context.Background()

	first := equalInput(1)
	first.NoticeReference = NewReference()
	firstRow, firstOut := mustIngest(t, pool, ing, first)
	if firstOut.Coalesced || firstRow.ID == 0 || !firstOut.WindowID.Valid() {
		t.Fatalf("the first signal: %+v", firstOut)
	}
	if ref, ok, err := ResolveReference(ctx, pool, first.NoticeReference); err != nil || !ok || ref.SignalID != firstRow.ID || ref.WindowID.Valid() {
		t.Fatalf("the first signal's reference resolves to %+v (%v, %v), want signal %d", ref, ok, err, firstRow.ID)
	}
	// As a person pastes it from a ticket: upper case, surrounding space.
	if ref, ok, err := ResolveReference(ctx, pool, " "+strings.ToUpper(first.NoticeReference)+"\n"); err != nil || !ok || ref.SignalID != firstRow.ID {
		t.Fatalf("a pasted reference resolves to %+v (%v, %v)", ref, ok, err)
	}
	if _, _, err := ResolveReference(ctx, pool, uuidForm(first.NoticeReference)); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("a uuid form is still refused: %v", err)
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
	windowRef, ok, err := ReferenceOfWindow(ctx, pool, out.WindowID)
	if err != nil || !ok || !ValidReference(windowRef) || windowRef == ref {
		t.Fatalf("ReferenceOfWindow = %q, %v, %v", windowRef, ok, err)
	}
	// A flood of refusals without a reference adds no row past the window's
	// one minted reference; a producer's reference is still stored.
	for k := 3; k < 40; k++ {
		if _, out := mustIngest(t, pool, ing, equalInput(k)); !out.Coalesced {
			t.Fatalf("flood %d: %+v", k, out)
		}
	}
	clock.Set(clock.Now().Add(time.Second)) // later than the minted one
	shown := equalInput(40)
	shown.NoticeReference = NewReference()
	mustIngest(t, pool, ing, shown)
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references WHERE window_id IS NOT NULL`); n != 2 {
		t.Fatalf("%d window references after a flood, want the minted one and the shown one", n)
	}
	if r, ok, err := ResolveReference(ctx, pool, shown.NoticeReference); err != nil || !ok || r.WindowID != out.WindowID {
		t.Fatalf("the shown reference resolves to %+v (%v, %v)", r, ok, err)
	}
	if got, _, _ := ReferenceOfWindow(ctx, pool, out.WindowID); got != windowRef {
		t.Fatalf("ReferenceOfWindow moved to %q", got)
	}

	// A platform signal and a flagged secret (the request went through):
	// no reference.
	platform := validInput()
	platform.Type, platform.Disposition, platform.Actor.Role, platform.ProjectID = "platform.sink_changed", DispositionObserved, "subject", objectids.ProjectIDFromTestNumber(uint64(0))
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
	if got, ok, err := ReferenceOfWindow(ctx, pool, objectids.V4FromTestNumber[objectids.ObjectID](1<<40)); err != nil || ok || got != "" {
		t.Errorf("unknown window: %q, %v, %v", got, ok, err)
	}
}

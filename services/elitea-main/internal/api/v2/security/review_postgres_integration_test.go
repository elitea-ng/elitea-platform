package security_test

// The triage reviews against PostgreSQL (ADR-0058 E5.5a, issue 2407, shared
// 0361): setting each state appends a row and the newest row is the
// signal's state; the list filters by triage_state (new included); a false
// positive leaves every overview count and the open high-severity figure.
// Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
)

func reviewed(t *testing.T, store *security.PostgresStore, eventID string) security.ReviewedSignal {
	t.Helper()
	s, err := store.ReviewedSignal(context.Background(), eventID)
	if err != nil {
		t.Fatalf("read %s for review: %v", eventID, err)
	}
	return s
}

func appendReview(t *testing.T, store *security.PostgresStore, review security.NewReview) security.Review {
	t.Helper()
	out, err := store.AppendReview(context.Background(), review)
	if err != nil {
		t.Fatalf("append review: %v", err)
	}
	return out
}

func TestEachStateWritesARowAndTheNewestIsTheState(t *testing.T) {
	pool := newLedgerPool(t)
	store := security.NewPostgresStore(pool)
	ids := appendSignals(t, pool, []seed{
		{7, "prompt.injection", "high", "medium", 1 * time.Minute, false},
		{7, "prompt.injection", "high", "medium", 2 * time.Minute, false},
		{0, "access.authz_denied", "medium", "", 3 * time.Minute, false},
	})
	signal := reviewed(t, store, ids[0])
	if signal.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) || signal.ID <= 0 || signal.EventID != ids[0] {
		t.Fatalf("reviewed signal %+v", signal)
	}
	for _, state := range []string{security.TriageAcknowledged, security.TriageResolved, security.TriageFalsePositive} {
		got := appendReview(t, store, security.NewReview{Signal: signal, State: state, ReasonCode: "detector_error",
			Note: "the detector matched a test fixture", ReviewerID: objectids.UserIDFromTestNumber(42)})
		if got.State != state || got.ReasonCode == nil || *got.ReasonCode != "detector_error" {
			t.Fatalf("stored %+v, want %s", got, state)
		}
	}
	var rows int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signal_reviews WHERE signal_id = $1 AND project_id = $2 AND reviewer_user_id = '00000000-0000-0000-0000-000000000042'`,
		signal.ID, objectids.ProjectIDFromTestNumber(7)).Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("%d review rows (%v), want 3", rows, err)
	}
	// An action that is not a state change keeps the newest state.
	kept := appendReview(t, store, security.NewReview{Signal: signal, Action: security.ActionOpenUser, ReviewerID: objectids.UserIDFromTestNumber(42)})
	if kept.State != security.TriageFalsePositive || kept.Action == nil || *kept.Action != security.ActionOpenUser {
		t.Fatalf("an open_user row %+v, want the false_positive state kept", kept)
	}
	// On a new signal it is acknowledged.
	other := reviewed(t, store, ids[1])
	if got := appendReview(t, store, security.NewReview{Signal: other, Action: security.ActionOpenUser, ReviewerID: objectids.UserIDFromTestNumber(42)}); got.State != security.TriageAcknowledged {
		t.Fatalf("an action on a new signal: %+v, want acknowledged", got)
	}

	r := readRouter(pool)
	for state, want := range map[string][]string{
		security.TriageFalsePositive: {ids[0]},
		security.TriageAcknowledged:  {ids[1]},
		security.TriageNew:           {ids[2]},
		security.TriageResolved:      nil,
		security.TriageOpen:          {ids[1], ids[2]},
	} {
		got := idsOf(list(t, r, "/console/security_signals", url.Values{"triage_state": {state}}))
		slices.Sort(got)
		want = slices.Sorted(slices.Values(want))
		if !slices.Equal(got, want) {
			t.Fatalf("triage_state=%s: %v, want %v", state, got, want)
		}
	}
	all := list(t, r, "/console/security_signals", nil)
	for _, s := range all.Signals {
		want := map[string]string{ids[0]: security.TriageFalsePositive, ids[1]: security.TriageAcknowledged, ids[2]: security.TriageNew}[s.SignalID]
		if s.TriageState != want {
			t.Fatalf("signal %s triage_state %q, want %q", s.SignalID, s.TriageState, want)
		}
	}
	// The platform partition's review row has no project.
	platform := reviewed(t, store, ids[2])
	appendReview(t, store, security.NewReview{Signal: platform, State: security.TriageResolved, ReasonCode: "other", ReviewerID: objectids.UserIDFromTestNumber(42)})
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signal_reviews WHERE signal_id = $1 AND project_id IS NULL`,
		platform.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("platform review rows %d (%v), want 1 with no project", rows, err)
	}
}

func TestTheDatabaseRefusesALongNoteAndAStateOutsideTheList(t *testing.T) {
	pool := newLedgerPool(t)
	store := security.NewPostgresStore(pool)
	ids := appendSignals(t, pool, []seed{{7, "prompt.injection", "high", "medium", time.Minute, false}})
	signal := reviewed(t, store, ids[0])
	long := make([]rune, security.MaxNoteLength+1)
	for i := range long {
		long[i] = 'a'
	}
	for name, review := range map[string]security.NewReview{
		"long note":   {Signal: signal, State: security.TriageResolved, Note: string(long), ReviewerID: objectids.UserIDFromTestNumber(42)},
		"state":       {Signal: signal, State: "closed", ReviewerID: objectids.UserIDFromTestNumber(42)},
		"reason code": {Signal: signal, State: security.TriageResolved, ReasonCode: "bored", ReviewerID: objectids.UserIDFromTestNumber(42)},
	} {
		if _, err := store.AppendReview(context.Background(), review); err == nil {
			t.Fatalf("%s: the database took the row", name)
		}
	}
}

func TestAFalsePositiveLeavesTheOverviewCountsAndTheOpenHighFigure(t *testing.T) {
	pool := newLedgerPool(t)
	store := security.NewPostgresStore(pool)
	ids := appendSignals(t, pool, []seed{
		{7, "prompt.injection", "high", "medium", 1 * time.Minute, false},
		{7, "prompt.injection", "high", "medium", 2 * time.Minute, false},
		{8, "prompt.injection", "critical", "high", 3 * time.Minute, false},
		{8, "prompt.injection", "high", "medium", 4 * time.Minute, false},
	})
	query := security.AggregateQuery{Since: base, Until: base.Add(time.Hour), Bucket: time.Hour, TopN: 10}
	before, err := store.Aggregate(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if before.OpenHighSeverity != 4 || total(before) != 4 {
		t.Fatalf("before any review: open high %d, total %d, want 4 and 4", before.OpenHighSeverity, total(before))
	}
	// A false positive leaves every count; a resolved signal stays counted
	// but is no longer open; an acknowledged one is still open.
	appendReview(t, store, security.NewReview{Signal: reviewed(t, store, ids[0]), State: security.TriageFalsePositive, ReasonCode: "test_traffic", ReviewerID: objectids.UserIDFromTestNumber(42)})
	appendReview(t, store, security.NewReview{Signal: reviewed(t, store, ids[1]), State: security.TriageResolved, ReasonCode: "confirmed_abuse", ReviewerID: objectids.UserIDFromTestNumber(42)})
	appendReview(t, store, security.NewReview{Signal: reviewed(t, store, ids[2]), State: security.TriageAcknowledged, ReasonCode: "other", ReviewerID: objectids.UserIDFromTestNumber(42)})
	after, err := store.Aggregate(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if total(after) != 3 {
		t.Fatalf("series total %d, want the false positive left out (3)", total(after))
	}
	if after.OpenHighSeverity != 2 {
		t.Fatalf("open high %d, want 2 (the acknowledged and the new one)", after.OpenHighSeverity)
	}
	for _, p := range after.TopProjects {
		if p.ProjectID != nil && *p.ProjectID == objectids.ProjectIDFromTestNumber(uint64(7)) && p.Count != 1 {
			t.Fatalf("project 7 counts %d, want 1 without its false positive", p.Count)
		}
	}
	var sources int64
	for _, s := range after.TopSources {
		sources += s.Count
	}
	if sources != 3 {
		t.Fatalf("top sources count %d, want 3", sources)
	}
	// A later review that is not false_positive brings the signal back.
	appendReview(t, store, security.NewReview{Signal: reviewed(t, store, ids[0]), State: security.TriageAcknowledged, ReasonCode: "other", ReviewerID: objectids.UserIDFromTestNumber(42)})
	again, err := store.Aggregate(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if total(again) != 4 || again.OpenHighSeverity != 3 {
		t.Fatalf("after the reversal: total %d, open high %d, want 4 and 3", total(again), again.OpenHighSeverity)
	}
}

func total(c security.AggregateCounts) int64 {
	var n int64
	for _, p := range c.Series {
		n += p.Count
	}
	return n
}

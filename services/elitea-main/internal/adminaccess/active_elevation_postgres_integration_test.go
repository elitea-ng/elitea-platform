package adminaccess_test

// The user-level active-elevation check on the real schema (ADR-0064 decision
// 4, "Break-glass"; story F.1): one function that every admin MCP path calls,
// and AnswerElevationRequest too, so the paths cannot disagree.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

func TestActiveElevationIsTrueWhileAnElevationRunsInAnySessionAndFalseAfter(t *testing.T) {
	pool := newElevationDatabase(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	elevation := startAt(t, pool, now.Add(-time.Minute), time.Hour)
	ctx := t.Context()

	active := func(userID objectids.UserID, at time.Time) bool {
		t.Helper()
		got, err := adminaccess.ActiveElevation(ctx, pool, userID, at)
		if err != nil {
			t.Fatalf("ActiveElevation: %v", err)
		}
		return got
	}
	if !active(elevation.UserID, now) {
		t.Fatal("the person holds a running elevation and the check says no")
	}
	// The question is about the person, not about a session: the elevation is
	// bound to one browser session and the check does not name it.
	other := seedBrowserSession(t, pool, elevation.UserID)
	if other == elevation.BrowserSessionRef {
		t.Fatal("premise: a second session of the person")
	}
	if !active(elevation.UserID, now) {
		t.Error("a second session of the person changed the answer")
	}
	if active(objectids.UserIDFromTestNumber(1_000_000), now) {
		t.Error("another person is reported elevated")
	}
	if active(elevation.UserID, elevation.ExpiresAt.Add(time.Second)) {
		t.Error("an expired elevation is active")
	}
	if _, changed := endElevation(t, pool, adminaccess.ElevationEnd{
		ID: elevation.ID, Reason: adminaccess.ElevationEndHolder, At: now.Add(time.Minute),
	}); !changed {
		t.Fatal("the elevation did not end")
	}
	if active(elevation.UserID, now.Add(2*time.Minute)) {
		t.Error("an ended elevation is active")
	}
}

func TestActiveElevationIsFalseForARequestNobodyStarted(t *testing.T) {
	pool := newElevationDatabase(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	request := seededRequest(t, pool)
	if _, err := adminaccess.ActiveElevation(t.Context(), pool, request.UserID, now); err != nil {
		t.Fatal(err)
	}
	got, _ := adminaccess.ActiveElevation(t.Context(), pool, request.UserID, now)
	if got {
		t.Error("a person with no started elevation is elevated")
	}
}

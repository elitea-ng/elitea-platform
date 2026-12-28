package pipelinetriggers

// The two-digest compare of a bearer webhook (ADR-0069 decision 10, issue
// 4556): the current digest, then the previous one, both compared every time,
// and the previous one honoured only inside its window.

import (
	"testing"
	"time"
)

func TestBearerAcceptsThePreviousSecretOnlyInsideItsWindow(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	expired := now.Add(-time.Minute)
	current, previous := secretDigest("current"), secretDigest("previous")

	rotating := triggerRow{TokenHash: current, PreviousTokenHash: previous, PreviousSecretName: "p", PreviousValidUntil: &until}
	ended := triggerRow{TokenHash: current, PreviousTokenHash: previous, PreviousSecretName: "p", PreviousValidUntil: &expired}
	idle := triggerRow{TokenHash: current}

	for name, test := range map[string]struct {
		row       triggerRow
		presented string
		want      bool
	}{
		"current inside the window":  {rotating, "current", true},
		"previous inside the window": {rotating, "previous", true},
		"previous after the window":  {ended, "previous", false},
		"current after the window":   {ended, "current", true},
		"wrong inside the window":    {rotating, "other", false},
		"previous with no rotation":  {idle, "previous", false},
		"current with no rotation":   {idle, "current", true},
		"empty with a rotation":      {rotating, "", false},
		"the stand-in digest":        {idle, string(make([]byte, 32)), false},
	} {
		if got := bearerAccepted(secretDigest(test.presented), test.row, now); got != test.want {
			t.Errorf("%s: accepted = %v, want %v", name, got, test.want)
		}
	}
	// A presented digest that is the all-zero stand-in is never accepted for
	// a trigger with no previous secret, even when it is the stored digest of
	// nothing: the stand-in only keeps the compare the same width.
	if bearerAccepted(noPreviousDigest, idle, now) {
		t.Error("the stand-in digest was accepted")
	}
}

func TestPreviousSecretValidNeedsAnUnendedWindow(t *testing.T) {
	now := time.Now()
	later, earlier := now.Add(time.Second), now.Add(-time.Second)
	if previousSecretValid(triggerRow{}, now) {
		t.Error("a trigger with no rotation has a previous secret")
	}
	if !previousSecretValid(triggerRow{PreviousSecretName: "p", PreviousValidUntil: &later}, now) {
		t.Error("a window that has not ended is not valid")
	}
	if previousSecretValid(triggerRow{PreviousSecretName: "p", PreviousValidUntil: &earlier}, now) {
		t.Error("a window that has ended is valid")
	}
}

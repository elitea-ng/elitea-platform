package securitysignal

import (
	"errors"
	"testing"
	"time"
)

// A refusal other than a missing key counts toward MaxSummaryRejects; a
// missing key and a database failure never do.
func TestSweeperGivesUpOnlyOnRefusalsARetryDoesNotCure(t *testing.T) {
	s, err := NewSweeper(SweeperConfig{DB: nilDB{}, Ingester: NewIngester(IngesterConfig{})})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	keyMissing := reject(ReasonKeyMissing, ErrNoDigestKey)
	entry := reject("entry", ErrInvalidEntry)
	dbFailure := errors.New("connection reset")
	for range 2 * MaxSummaryRejects {
		s.backOff(1, now, givingUpRefusal(keyMissing))
		s.backOff(2, now, givingUpRefusal(dbFailure))
	}
	if s.givesUp(1) || s.givesUp(2) {
		t.Fatal("a missing key or a database failure gave a window up")
	}
	for n := 1; n < MaxSummaryRejects; n++ {
		if s.givesUp(3) {
			t.Fatalf("gave up after %d refusals", n-1)
		}
		s.backOff(3, now, givingUpRefusal(entry))
	}
	if !s.givesUp(3) {
		t.Fatalf("not given up after %d refusals", MaxSummaryRejects-1)
	}
	// The backoff doubles from the interval and stops at MaxSweepBackoff.
	if f := s.failures[2]; !f.next.Equal(now.Add(MaxSweepBackoff)) {
		t.Fatalf("backoff after %d failures: %v", f.attempts, f.next.Sub(now))
	}
	s.backOff(4, now, false)
	if f := s.failures[4]; !f.next.Equal(now.Add(DefaultSweepInterval)) {
		t.Fatalf("first backoff %v, want the interval", f.next.Sub(now))
	}
	s.backOff(4, now, false)
	if f := s.failures[4]; !f.next.Equal(now.Add(2 * DefaultSweepInterval)) {
		t.Fatalf("second backoff %v, want twice the interval", f.next.Sub(now))
	}
}

// nilDB is a SweeperDB the unit tests never call.
type nilDB struct{ SweeperDB }

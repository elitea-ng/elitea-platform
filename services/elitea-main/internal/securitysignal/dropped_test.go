package securitysignal

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// One episode is raised once; a drop after the key came back and the
// episode was raised starts a new one; a drop after the key came back but
// before the raise joins the unraised episode.
func TestLostEpisodeIsRaisedOncePerEpisode(t *testing.T) {
	var e lostEpisode
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	if _, ok := e.pending(); ok {
		t.Fatal("pending with no drop")
	}
	e.record(t0)
	e.record(t0.Add(time.Second))
	s, ok := e.pending()
	if !ok || s.count != 2 || !s.first.Equal(t0) || !s.last.Equal(t0.Add(time.Second)) {
		t.Fatalf("pending %+v %v", s, ok)
	}
	e.markRaised()
	e.record(t0.Add(2 * time.Second))
	if _, ok := e.pending(); ok {
		t.Fatal("a drop in a raised episode is raised again")
	}
	e.keyBack()
	e.record(t0.Add(time.Minute))
	if s, ok := e.pending(); !ok || s.count != 1 || !s.first.Equal(t0.Add(time.Minute)) {
		t.Fatalf("a new episode: %+v %v", s, ok)
	}
	e.keyBack()
	e.record(t0.Add(2 * time.Minute))
	if s, ok := e.pending(); !ok || s.count != 2 || !s.first.Equal(t0.Add(time.Minute)) {
		t.Fatalf("a drop after the key came back but before the raise must join the episode: %+v %v", s, ok)
	}
}

// The unkeyed marker has the keyed shape the ledger accepts, depends on the
// type and the reason only, and no deployment key may carry its prefix.
func TestFallbackDedupKey(t *testing.T) {
	a := fallbackDedupKey(TypeSignalDropped, ReasonKeyMissing)
	if !strings.HasPrefix(a, FallbackKeyID+":") || !keyedShaped(a) {
		t.Fatalf("marker %q", a)
	}
	if a != fallbackDedupKey(TypeSignalDropped, ReasonKeyMissing) || a == fallbackDedupKey(TypeSignalDropped, "other") {
		t.Fatal("the marker must be a function of the type and the reason")
	}
	err := ValidateDigestKeys([]DigestKey{{ID: FallbackKeyID, Secret: []byte(strings.Repeat("k", 32))}})
	if !errors.Is(err, ErrNoDigestKey) {
		t.Fatalf("a key with the reserved id: %v", err)
	}
}

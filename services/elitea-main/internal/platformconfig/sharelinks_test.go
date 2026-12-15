package platformconfig

import (
	"testing"
	"time"
)

func TestShareLinkMaxLifetimeBounds(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"1d": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
		"90d": 90 * 24 * time.Hour, "1y": 365 * 24 * time.Hour,
	} {
		l, ok := ParseShareLinkLifetime(raw)
		if !ok {
			t.Fatalf("%s is not in the vocabulary", raw)
		}
		if d, finite := l.Duration(); !finite || d != want {
			t.Errorf("%s = %v finite=%v, want %v", raw, d, finite, want)
		}
	}
	never, ok := ParseShareLinkLifetime("never")
	if !ok {
		t.Fatal("never is not in the vocabulary")
	}
	if _, finite := never.Duration(); finite {
		t.Error("never has a duration")
	}
	for _, bad := range []string{"", "1h", "2w", "forever", "30D"} {
		if _, ok := ParseShareLinkLifetime(bad); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A section never saved, or a hand-written row that is not in the vocabulary,
// reads as 30d: a bad row never widens the ceiling.
func TestShareLinkMaxLifetimeFromValues(t *testing.T) {
	for name, values := range map[string]Values{
		"never saved": {}, "garbage": {KeyShareLinkMaxLifetime: "forever"}, "not a string": {KeyShareLinkMaxLifetime: 7},
	} {
		if got := ShareLinkMaxLifetimeFromValues(values); got != ShareLink30Days {
			t.Errorf("%s: %q, want 30d", name, got)
		}
	}
	if got := ShareLinkMaxLifetimeFromValues(Values{KeyShareLinkMaxLifetime: "never"}); got != ShareLinkNever {
		t.Errorf("saved never read as %q", got)
	}
}

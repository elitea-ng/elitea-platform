package codingmeta

import (
	"strings"
	"testing"
	"time"
)

func TestResolveConsentMaxAge(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"": 8 * time.Hour, "8h": 8 * time.Hour, "90m": 90 * time.Minute, "15m": 15 * time.Minute, "24h": 24 * time.Hour,
	} {
		if got, err := ResolveConsentMaxAge(raw); err != nil || got != want {
			t.Errorf("%q = %s, %v; want %s", raw, got, err, want)
		}
	}
	// A value outside the range, or no duration, stops the process at start:
	// it is never clamped into a wider window.
	for _, raw := range []string{"14m", "0", "-1h", "25h", "720h", "8", "eight hours"} {
		if got, err := ResolveConsentMaxAge(raw); err == nil || !strings.Contains(err.Error(), ConsentMaxAgeEnv) {
			t.Errorf("%q = %s, %v; want an error that names %s", raw, got, err, ConsentMaxAgeEnv)
		}
	}
}

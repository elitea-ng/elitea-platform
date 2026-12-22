package scheduling

import "testing"

// TestCanonicalInstanceIDRejectsWhatItCannotProject documents the one
// answer that matters to the caller: "" means "nothing usable here", so the
// fallback runs instead of a name the scheduler would refuse.
func TestCanonicalInstanceIDRejectsWhatItCannotProject(t *testing.T) {
	for _, raw := range []string{"", "   ", "///", "-", "..."} {
		if got := canonicalInstanceID(raw); got != "" {
			t.Fatalf("canonicalInstanceID(%q) = %q, want the empty answer", raw, got)
		}
	}
	if got := canonicalInstanceID("Pod-7/Main"); got != "pod-7main" {
		t.Fatalf("canonicalInstanceID = %q, want %q", got, "pod-7main")
	}
}

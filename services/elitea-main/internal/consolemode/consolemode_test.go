package consolemode

import "testing"

// Today every value is answered as it was: the administration mode, the other
// modes, an unknown word, the empty string and different spellings.
func TestOfURLChangesNothingToday(t *testing.T) {
	for _, value := range []string{"administration", "default", "developer", "prompt_lib", "", "Administration", " administration", "console", "1"} {
		if got := OfURL(value); got != value {
			t.Errorf("OfURL(%q) = %q, want it unchanged", value, got)
		}
	}
	if !IsAdministrationURL("administration") {
		t.Error("administration is the administration mode")
	}
	for _, value := range []string{"default", "developer", "", "Administration", "console"} {
		if IsAdministrationURL(value) {
			t.Errorf("%q must not name the administration mode", value)
		}
	}
}

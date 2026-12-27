package consolemode

import "testing"

// A URL names the administration mode `console`. The stored spelling is not a
// URL value: it is answered as "", a mode nothing holds. Every other value is
// answered unchanged.
func TestOfURLTranslatesOnlyTheURLSpelling(t *testing.T) {
	if got := OfURL("console"); got != StoredModeAdministration || got != "administration" {
		t.Errorf("OfURL(console) = %q, want administration", got)
	}
	if got := OfURL("administration"); got != "" {
		t.Errorf("OfURL(administration) = %q, want it refused", got)
	}
	for _, value := range []string{"default", "developer", "prompt_lib", "", "Console", " console", "CONSOLE", "1"} {
		if got := OfURL(value); got != value {
			t.Errorf("OfURL(%q) = %q, want it unchanged", value, got)
		}
	}
	if !IsAdministrationURL("console") || IsAdministrationURL("administration") {
		t.Error("only `console` names the administration mode in a URL")
	}
	for _, value := range []string{"default", "developer", "", "Console"} {
		if IsAdministrationURL(value) {
			t.Errorf("%q must not name the administration mode", value)
		}
	}
}

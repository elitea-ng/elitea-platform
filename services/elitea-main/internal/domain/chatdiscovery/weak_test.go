package chatdiscovery

import "testing"

func TestWeakDescription(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, description string
		want              bool
	}{
		{"Refund Desk", "", true},
		{"Refund Desk", "   ", true},
		{"Refund Desk", "Helper", true},
		{"Refund Desk", "Nineteen characters", true},
		{"Refund Desk", "Twenty characters ok", false},
		{"Employee Onboarding Guide", " employee onboarding guide ", true},
		{"Refund Desk", "This is a test agent for testing.", true},
		{"Refund Desk", "Lorem ipsum dolor sit amet", true},
		{"Refund Desk", "Handles customer refund requests.", false},
		{"Helfer", "Prüft Eingangsrechnungen.", false},
		{"Helfer", "Перевіряє рахунки постачальників", false},
	} {
		if got := WeakDescription(tt.name, tt.description); got != tt.want {
			t.Errorf("WeakDescription(%q, %q) = %v", tt.name, tt.description, got)
		}
	}
}

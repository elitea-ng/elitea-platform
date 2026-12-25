package audit

import (
	"context"
	"strings"
	"testing"
)

// ADR-0058 E11.1b: v3 hashes actor_label, so only the name of a caller that
// is not a person may go in; an address never does.
func TestNonPersonLabelKeepsOnlyNonPersonalNames(t *testing.T) {
	for in, want := range map[string]string{
		"scim:Entra ID":      "scim:Entra ID",
		"token:900":          "token:900",
		"principal:system":   "principal:system",
		" system:scheduler ": "system:scheduler",
		"admin@corp.example": "",
		"scim:":              "",
		"":                   "",
		"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000042": "",
	} {
		if got := NonPersonLabel(in); got != want {
			t.Errorf("NonPersonLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// The clamp runs after the prefix check: a long allowed label is cut to the
// column width, never dropped.
func TestALongAllowedLabelIsClampedNotDropped(t *testing.T) {
	e := normalize(context.Background(), Event{ActorLabel: "scim:" + strings.Repeat("x", 400)})
	if len(e.ActorLabel) != maxActorLabel || !strings.HasPrefix(e.ActorLabel, "scim:") {
		t.Fatalf("actor_label %d bytes (%q...), want %d with its prefix", len(e.ActorLabel), e.ActorLabel[:min(10, len(e.ActorLabel))], maxActorLabel)
	}
}

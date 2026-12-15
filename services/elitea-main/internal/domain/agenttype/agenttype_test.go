package agenttype

import (
	"strings"
	"testing"
)

func TestValidAdmitsOnlyRunnableTypes(t *testing.T) {
	for _, ok := range []string{"openai", "pipeline"} {
		if !Valid(ok) {
			t.Errorf("Valid(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "react", "dial", "elitea", "codemie", "raw", "autogen", "llama", "xml", "agent"} {
		if Valid(bad) {
			t.Errorf("Valid(%q) = true", bad)
		}
	}
}

func TestMessageNamesTheAllowedValues(t *testing.T) {
	got := Message("react")
	for _, want := range []string{`"react"`, "openai", "pipeline", "omit agent_type"} {
		if !strings.Contains(got, want) {
			t.Errorf("Message = %q, missing %q", got, want)
		}
	}
}

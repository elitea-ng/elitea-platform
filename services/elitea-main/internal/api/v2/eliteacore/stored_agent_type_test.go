package eliteacore

import "testing"

// #3742: import and fork stored `react` and `dial`, which the runtime refuses.
func TestStoredAgentTypeAdmitsOnlyRunnableTypes(t *testing.T) {
	for in, want := range map[string]string{"": "openai", "agent": "openai", "openai": "openai", "pipeline": "pipeline"} {
		if got, ok := storedAgentType(in); !ok || got != want {
			t.Errorf("storedAgentType(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"react", "dial", "elitea", "xml", "llama"} {
		if _, ok := storedAgentType(bad); ok {
			t.Errorf("storedAgentType(%q) admitted", bad)
		}
	}
}

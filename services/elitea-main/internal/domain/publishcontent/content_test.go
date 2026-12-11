package publishcontent

import "testing"

func TestHasPlaceholder(t *testing.T) {
	for text, want := range map[string]bool{
		"TODO: fill in the tone guidance.":        true,
		"Lorem ipsum dolor":                       true,
		"Answer support questions in plain words": false,
	} {
		if got := HasPlaceholder(text); got != want {
			t.Errorf("HasPlaceholder(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestHasSecret(t *testing.T) {
	for text, want := range map[string]bool{
		// The issue 3534 fixture: hyphens after the prefix.
		"Use this test key for the demo API: sk-qa5-FAKE-0000000000000000000000000000": true,
		"sk-abcdefghijklmnopqrstuvwxyz":                   true,
		"api_key: something":                              true,
		"Authorization: Bearer abcdefghij123":             true,
		"Plan a task-based-orchestration-workflow for me": false,
		"Ask the user for their key, never store it":      false,
	} {
		if got := HasSecret(text); got != want {
			t.Errorf("HasSecret(%q) = %v, want %v", text, got, want)
		}
	}
}

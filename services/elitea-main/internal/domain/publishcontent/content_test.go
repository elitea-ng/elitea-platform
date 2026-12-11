package publishcontent

import "testing"

func TestHasPlaceholder(t *testing.T) {
	for text, want := range map[string]bool{
		"TODO: fill in the tone guidance.":            true,
		"Lorem ipsum dolor":                           true,
		"Write [REPLACE] with the team name":          true,
		"Answer support questions in plain words":     false,
		"Post updates to the team's Mastodon account": false,
		"Sync tasks with Todoist":                     false,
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
		"api_key: a1b2c3d4e5f6":                           true,
		"password=hunter22":                               true,
		"Authorization: Bearer abcdefghij123":             true,
		"Plan a task-based-orchestration-workflow for me": false,
		"Ask the user for their key, never store it":      false,
		"Set api_key: in your config file":                false,
		"Example: api_key: <your key>":                    false,
		"api_key=${SERVICE_KEY}":                          false,
	} {
		if got := HasSecret(text); got != want {
			t.Errorf("HasSecret(%q) = %v, want %v", text, got, want)
		}
	}
}

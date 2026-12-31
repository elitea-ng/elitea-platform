package repos

import (
	"encoding/json"
	"testing"
)

// The assistant of a chat without an agent shows the product name as the rest of
// the product writes it.
func TestAChatWithoutAnAgentShowsTheProductName(t *testing.T) {
	t.Parallel()
	var shown map[string]any
	if err := json.Unmarshal(participantDisplayMeta("dummy", map[string]any{}), &shown); err != nil {
		t.Fatalf("read the display name: %v", err)
	}
	if shown["name"] != "Elitea" {
		t.Errorf("the assistant is shown as %v, want Elitea", shown["name"])
	}
}

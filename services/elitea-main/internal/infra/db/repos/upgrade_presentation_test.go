package repos

import (
	"encoding/json"
	"regexp"
	"testing"
)

// The frame of a run that the switch ended says why and that it can be started
// again, and names no number and no object.
func TestUpgradeFrameSaysWhyAndThatTheRunCanStartAgain(t *testing.T) {
	raw, err := upgradeBrowserData()
	if err != nil {
		t.Fatal(err)
	}
	var event struct {
		Code        string `json:"code"`
		SafeMessage string `json:"safe_message"`
		Retryable   bool   `json:"retryable"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event.Code != UpgradeRunCode || event.SafeMessage != upgradeRunMessage || !event.Retryable {
		t.Fatalf("frame = %s", raw)
	}
	if regexp.MustCompile(`[0-9]`).MatchString(event.SafeMessage) {
		t.Fatalf("the message names a number: %s", event.SafeMessage)
	}
}

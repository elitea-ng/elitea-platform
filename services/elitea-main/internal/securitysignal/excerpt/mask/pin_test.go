package mask

import (
	"bytes"
	"os"
	"testing"
)

// TestSecretRulesArePinnedToThePlatformRuleSet fails when the embedded copy
// differs from the canonical rule file, which the Rust crate owns. Edit the
// Rust file and copy it here (and to the gateway); never edit a copy alone.
func TestSecretRulesArePinnedToThePlatformRuleSet(t *testing.T) {
	canonical, err := os.ReadFile("../../../../../../libs/rust/local-tools/src/handoff/secret_rules.json")
	if err != nil {
		t.Fatalf("read the canonical rule set: %v (if it moved, update this path; do not delete the pin)", err)
	}
	if !bytes.Equal(canonical, secretRulesJSON) {
		t.Fatal("excerpt/mask/secret_rules.json differs from libs/rust/local-tools/src/handoff/secret_rules.json; copy the canonical file here")
	}
	rules, err := loadSecretRules()
	if err != nil || len(rules) == 0 {
		t.Fatalf("the embedded rule set does not load: %v", err)
	}
}

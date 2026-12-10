package proxy

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestEveryInProcessGuardReasonIsAProxyReason holds the shared refusal
// reason table (ADR-0058 E3.4, issue 2372) to this proxy's vocabulary:
// every reason the Rust and Go in-process guards map a verdict to is one of
// the reasons above, so an egress.host_refused signal reads the same
// whichever guard refused.
func TestEveryInProcessGuardReasonIsAProxyReason(t *testing.T) {
	raw, err := os.ReadFile("../../../../libs/proto/contracts/egress-refusal-reasons-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Rust map[string]string `json:"rust"`
		Go   map[string]string `json:"go"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Rust) == 0 || len(file.Go) == 0 {
		t.Fatal("the reason table lost a guard's rows")
	}
	for side, rows := range map[string]map[string]string{"rust": file.Rust, "go": file.Go} {
		for verdict, reason := range rows {
			if !slices.Contains(allReasons, reason) {
				t.Errorf("%s verdict %s maps to %q, which is not a reason of metrics.go", side, verdict, reason)
			}
		}
	}
}

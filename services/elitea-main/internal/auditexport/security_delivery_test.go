package auditexport

import (
	"errors"
	"strings"
	"testing"
)

// Issue 3331: a security audit batch is delivered by chain position, so an
// event without a usable chain position (no chain, no sequence, no
// partition, or a hash that is not 32 hex bytes) is refused before anything
// is sent: it could not be skipped on a retry, and a healthy sink would get
// it again.
func TestASecurityAuditEventWithoutAChainPositionIsRefused(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	good := Event{EventID: "e1", Source: SourceSecurityAudit, Chain: &Chain{Partition: "7", Sequence: 3, Hash: hash}}
	if err := checkSecurityChains([]Event{good}); err != nil {
		t.Fatalf("a chained event: %v", err)
	}
	for name, c := range map[string]*Chain{
		"no chain":     nil,
		"no sequence":  {Partition: "7", Hash: hash},
		"no partition": {Sequence: 3, Hash: hash},
		"bad hash":     {Partition: "7", Sequence: 3, Hash: "zz"},
		"short hash":   {Partition: "7", Sequence: 3, Hash: "abcd"},
	} {
		e := good
		e.Chain = c
		if err := checkSecurityChains([]Event{good, e}); !errors.Is(err, errSecurityChainMissing) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

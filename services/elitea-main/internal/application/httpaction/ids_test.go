package httpaction

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func testApplication(n uint64) objectids.ApplicationID {
	return objectids.ApplicationIDFromTestNumber(n)
}
func testVersion(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

// The session scope is framed from the GUID text of both projects, as the
// worker frames it (agents/session.rs stable_identity). The value was computed
// apart from this code.
func TestRootGraphThreadFramesTheProjectGUIDs(t *testing.T) {
	got := RootGraphThread("tenant-a", objectids.ProjectIDFromTestNumber(9), objectids.ProjectIDFromTestNumber(10), "thread-a")
	const want = "e1:sj-nsAxfU8wv0-DQ9p-ZZ8lHK__wL0rr8iL0w-M0sr8"
	if got != want {
		t.Fatalf("RootGraphThread = %s, want %s", got, want)
	}
}

func TestRulePolicyWireCarriesTheProjectAsText(t *testing.T) {
	rule := Rule{ID: objectids.ObjectIDFromTestNumber(4), ProjectID: objectids.ProjectIDFromTestNumber(9), Revision: 2}
	if wire := string(rule.PolicyWire()); !strings.Contains(wire, `"project_id":"00000000-0000-0000-0000-000000000009"`) {
		t.Fatalf("policy wire = %s", wire)
	}
}

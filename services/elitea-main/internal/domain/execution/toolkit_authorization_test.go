package execution

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The toolkit of an authorization challenge is a GUID in canonical text
// (ADR-0068); a number, upper case and the nil GUID are not a toolkit.
func TestToolkitAuthorizationChallengeNamesTheToolkitByGUID(t *testing.T) {
	challenge := ToolkitAuthorizationRequired{
		ToolkitName: "Docs", ToolkitType: "mcp", ToolkitID: objectids.ToolkitIDFromTestNumber(17).String(),
		ServerURL: "https://mcp.example.com/",
	}
	if err := challenge.Validate(); err != nil {
		t.Fatalf("a GUID toolkit was refused: %v", err)
	}
	for _, id := range []string{"17", "00000000-0000-0000-0000-00000000001A", "00000000-0000-0000-0000-000000000000"} {
		challenge.ToolkitID = id
		if challenge.Validate() == nil {
			t.Errorf("toolkit id %q was accepted", id)
		}
	}
}

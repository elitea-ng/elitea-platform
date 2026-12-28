package configurations

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// storedResolutionFor refuses a project id outside the int32 range instead of
// narrowing it, and keeps every id inside it unchanged.
func TestStoredResolutionForRefusesOutOfRangeProject(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"2147483648", "4294967297", "0", "-1", "", "abc", "99999999999999999999", "7",
		"00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		if _, ok := storedResolutionFor(text, storedConfigurationRow{}); ok {
			t.Errorf("project %q was accepted", text)
		}
	}
	resolution, ok := storedResolutionFor(objectids.ProjectIDFromTestNumber(2147483647).String(), storedConfigurationRow{})
	if !ok || resolution.ProjectID != objectids.ProjectIDFromTestNumber(2147483647) {
		t.Errorf("project 2147483647 = %v, %v; want it unchanged", resolution.ProjectID, ok)
	}
}

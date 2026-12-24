package configurations

import "testing"

// storedResolutionFor refuses a project id outside the int32 range instead of
// narrowing it, and keeps every id inside it unchanged.
func TestStoredResolutionForRefusesOutOfRangeProject(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"2147483648", "4294967297", "0", "-1", "", "abc", "99999999999999999999"} {
		if _, ok := storedResolutionFor(text, storedConfigurationRow{}); ok {
			t.Errorf("project %q was accepted", text)
		}
	}
	resolution, ok := storedResolutionFor("2147483647", storedConfigurationRow{})
	if !ok || resolution.ProjectID.Int64() != 2147483647 {
		t.Errorf("project 2147483647 = %v, %v; want it unchanged", resolution.ProjectID, ok)
	}
}

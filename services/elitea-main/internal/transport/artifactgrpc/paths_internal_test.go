package artifactgrpc

import (
	"strings"
	"testing"
)

// A project is named by its GUID and nothing else: an old number, upper case, the
// nil GUID and an empty value are refused before any request is made.
func TestAProjectThatIsNotAGUIDIsRefused(t *testing.T) {
	for _, project := range []string{"7", "0", "-1", "", "abc", "00000000-0000-0000-0000-000000000000",
		strings.ToUpper("0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10")} {
		if path, err := bucketsPath(project); err == nil {
			t.Errorf("bucketsPath(%q) = %q, want a refusal", project, path)
		}
		if path, err := objectsPath(project, "docs", "a.md"); err == nil {
			t.Errorf("objectsPath(%q) = %q, want a refusal", project, path)
		}
	}
	if path, err := bucketsPath("00000000-0000-0000-0000-000000000007"); err != nil || path != "/api/v2/artifacts/buckets/"+"00000000-0000-0000-0000-000000000007" {
		t.Errorf("bucketsPath(GUID) = %q, %v", path, err)
	}
}

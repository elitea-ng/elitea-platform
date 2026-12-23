package eliteacore

import "testing"

// The project filter of the audit pages takes a GUID after the switch; a number,
// an upper-case or a braced form names no project.
func TestOptionalGUIDTakesOnlyTheCanonicalForm(t *testing.T) {
	const guid = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	if got := optionalGUID(guid); got == nil || got.String() != guid {
		t.Fatalf("the canonical GUID was not taken: %v", got)
	}
	for _, raw := range []string{"", "42", "6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F", "{" + guid + "}", "urn:uuid:" + guid} {
		if optionalGUID(raw) != nil {
			t.Fatalf("%q was taken as a GUID", raw)
		}
	}
}

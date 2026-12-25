package agentexecution

import "testing"

// TestPositiveProjectID_OnlyACanonicalGUIDAddressesAProject pins the path rule:
// a number, upper case, empty text and the nil GUID are not a project id, so
// the route answers them like a GUID nobody has.
func TestPositiveProjectID_OnlyACanonicalGUIDAddressesAProject(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"canonical GUID", "00000000-0000-4000-8000-000000000042", true},
		{"number", "42", false},
		{"upper case", "00000000-0000-4000-8000-00000000000A", false},
		{"empty", "", false},
		{"nil GUID", "00000000-0000-0000-0000-000000000000", false},
		{"not an id", "abc", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, ok := positiveProjectID(tc.raw); ok != tc.want {
				t.Fatalf("positiveProjectID(%q) = %v, want %v", tc.raw, ok, tc.want)
			}
		})
	}
}

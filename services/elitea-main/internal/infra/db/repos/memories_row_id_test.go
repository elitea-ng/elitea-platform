package repos

import "testing"

// A memory entry is a row with a number id, not an object with a GUID: the
// guard of the update and delete paths must accept the number and refuse
// every other form without a SQL error.
func TestMemoryRowIDIsTheCanonicalNumberOfARow(t *testing.T) {
	t.Parallel()
	for _, accepted := range []string{"1", "42", "9223372036854775807"} {
		if !isMemoryRowID(accepted) {
			t.Errorf("%q is a memory id and was refused", accepted)
		}
	}
	for _, refused := range []string{"", "0", "-1", "007", "+7", "1.0", " 7", "9223372036854775808",
		"00000000-0000-0000-0000-000000000007", "abc"} {
		if isMemoryRowID(refused) {
			t.Errorf("%q names no memory row and was accepted", refused)
		}
	}
}

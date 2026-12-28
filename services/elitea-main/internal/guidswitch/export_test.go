package guidswitch

import "testing"

// AddKindsForTest adds made-up kinds to the table of kinds for the rest of the
// test. The tests use their own small tables and must not depend on the real
// ones.
func AddKindsForTest(t *testing.T, specs ...KindSpec) {
	t.Helper()
	before := kindTable
	kindTable = append(append([]KindSpec(nil), kindTable...), specs...)
	t.Cleanup(func() { kindTable = before })
}

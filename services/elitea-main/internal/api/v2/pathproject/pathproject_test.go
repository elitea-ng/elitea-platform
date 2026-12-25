package pathproject

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestNotAGUIDIsNone(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "7", "0", "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000", " 00000000-0000-0000-0000-000000000007"} {
		if got := Of(value); got != None {
			t.Errorf("Of(%q) = %s, want None", value, got)
		}
	}
	want := objectids.ProjectIDFromTestNumber(7)
	if got := Of(want.String()); got != want {
		t.Fatalf("Of(a GUID) = %s, want %s", got, want)
	}
	if None.IsZero() || None[6]>>4 == 4 {
		t.Fatalf("None must not be zero or a version 4 GUID: %s", None)
	}
}

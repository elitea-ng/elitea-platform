package applications

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func versionText(n uint64) string {
	return objectids.ApplicationVersionIDFromTestNumber(n).String()
}

// Get embeds the DEFAULT version's details, not versions[0]'s (issue 1568).
func TestDetailVersionID(t *testing.T) {
	versions := []map[string]any{
		{"id": versionText(13), "name": "v3", "is_default": false},
		{"id": versionText(12), "name": "v2", "is_default": true},
		{"id": versionText(11), "name": "base", "is_default": false},
	}
	if got := detailVersionID(versions); got != versionText(12) {
		t.Fatalf("the flagged default must win, got %q", got)
	}
	versions[1]["is_default"] = false
	if got := detailVersionID(versions); got != versionText(11) {
		t.Fatalf("with no recorded default, base wins, got %q", got)
	}
	if got := detailVersionID(versions[:2]); got != versionText(13) {
		t.Fatalf("with neither, the first listed, got %q", got)
	}
	if got := detailVersionID(nil); got != "" {
		t.Fatalf("an empty list has none, got %q", got)
	}
	// A row without a usable id is never the answer: empty text, text that is
	// not a GUID, a number, upper case and the nil GUID all name no version.
	unusable := []map[string]any{
		{"id": "", "name": "base", "is_default": true},
		{"id": "x", "name": "base"},
		{"id": "7", "name": "v0"},
		{"id": "00000000-0000-0000-0000-000000000000", "name": "v0"},
		{"id": strings.ToUpper("aaaaaaaa-0000-4000-8000-00000000000a"), "name": "v0"},
		{"id": versionText(7), "name": "v7"},
	}
	if got := detailVersionID(unusable); got != versionText(7) {
		t.Fatalf("only a lower-case GUID counts, got %q", got)
	}
}

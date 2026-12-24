package mcp

import (
	"encoding/json"
	"testing"
)

// The version of a changeset is a number in the stored JSON, whichever kind
// of object it names.
func TestEntityVersionIDIsANumberInJSON(t *testing.T) {
	v := entityVersionIDFromInt64(12)
	out, err := json.Marshal(BuilderChangeset{ID: "c", VersionID: &v})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if n, ok := got["version_id"].(float64); !ok || n != 12 {
		t.Fatalf("version_id = %#v in %s", got["version_id"], out)
	}
	if applicationVersionPtr(nil) != nil || entityVersionPtr(nil) != nil {
		t.Fatal("a missing version must stay missing")
	}
	if a := applicationVersionPtr(&v); a == nil || a.Int64() != 12 {
		t.Fatalf("application version = %v", a)
	}
}

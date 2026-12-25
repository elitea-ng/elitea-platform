package mcp

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The version of a changeset is the canonical GUID text in the stored JSON,
// whichever kind of object it names.
func TestEntityVersionIDIsGUIDTextInJSON(t *testing.T) {
	v := objectids.ObjectIDFromTestNumber(12)
	out, err := json.Marshal(BuilderChangeset{ID: "c", VersionID: &v})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if text, ok := got["version_id"].(string); !ok || text != v.String() {
		t.Fatalf("version_id = %#v in %s", got["version_id"], out)
	}
	if applicationVersionPtr(nil) != nil || entityVersionPtr(nil) != nil {
		t.Fatal("a missing version must stay missing")
	}
	if a := applicationVersionPtr(&v); a == nil || *a != objectids.ApplicationVersionIDFromTestNumber(12) {
		t.Fatalf("application version = %v", a)
	}
}

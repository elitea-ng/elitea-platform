package generated

import (
	"net/url"
	"testing"

	"github.com/oapi-codegen/runtime"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const bindGUID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

// A number in an address binds like any text and reads as "no GUID", so the route
// answers it the way it answers a GUID that no object has (ADR-0068). The binder of
// the generated wrapper must not answer 400 for it.
func TestPathIDsBindWithoutErrorAndNumbersAreUnknown(t *testing.T) {
	for _, in := range []string{"7", "x", "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D", "00000000-0000-0000-0000-000000000000"} {
		var id ProjectId
		err := runtime.BindStyledParameterWithOptions("simple", "project_id", in, &id,
			runtime.BindStyledParameterOptions{ParamLocation: runtime.ParamLocationPath, Explode: false, Required: true, Type: "string", Format: "uuid"})
		if err != nil {
			t.Errorf("%q: the binder refused it: %v", in, err)
		}
		if _, ok := id.ID(); ok {
			t.Errorf("%q was taken as a GUID", in)
		}
	}
	var id ProjectId
	if err := runtime.BindStyledParameterWithOptions("simple", "project_id", bindGUID, &id,
		runtime.BindStyledParameterOptions{ParamLocation: runtime.ParamLocationPath, Explode: false, Required: true, Type: "string", Format: "uuid"}); err != nil {
		t.Fatal(err)
	}
	if got, ok := id.ID(); !ok || got.String() != bindGUID {
		t.Fatalf("a GUID was lost: %v %v", got, ok)
	}
}

func TestQueryIDsBind(t *testing.T) {
	values := url.Values{"project_id": {"7"}, "ids": {bindGUID, "7"}}
	var one *objectids.Ref[objectids.ProjectID]
	if err := runtime.BindQueryParameterWithOptions("form", true, false, "project_id", values, &one, runtime.BindQueryParameterOptions{Type: "string", Format: "uuid"}); err != nil {
		t.Fatalf("optional: %v", err)
	}
	if one == nil {
		t.Fatal("a given value is missing")
	}
	if _, ok := one.ID(); ok {
		t.Fatal("a number was a GUID")
	}
	var absent *objectids.Ref[objectids.ProjectID]
	if err := runtime.BindQueryParameterWithOptions("form", true, false, "missing", values, &absent, runtime.BindQueryParameterOptions{Type: "string", Format: "uuid"}); err != nil || absent != nil {
		t.Fatalf("absent: %v %v", absent, err)
	}
	var list []objectids.Ref[objectids.ToolkitID]
	if err := runtime.BindQueryParameterWithOptions("form", true, false, "ids", values, &list, runtime.BindQueryParameterOptions{Type: "string", Format: "uuid"}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list: %v", list)
	}
	if _, ok := list[0].ID(); !ok {
		t.Error("first is a GUID")
	}
	if _, ok := list[1].ID(); ok {
		t.Error("a number was a GUID")
	}
}

// Query ids that are not exploded, and a single id with explode on, read the same way.
func TestQueryIDsBindNotExploded(t *testing.T) {
	values := url.Values{"ids": {bindGUID + ",7"}}
	var list []objectids.Ref[objectids.ToolkitID]
	if err := runtime.BindQueryParameterWithOptions("form", false, false, "ids", values, &list, runtime.BindQueryParameterOptions{Type: "string", Format: "uuid"}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list: %v", list)
	}
	if _, ok := list[0].ID(); !ok {
		t.Error("first is a GUID")
	}
	if _, ok := list[1].ID(); ok {
		t.Error("a number was a GUID")
	}
}

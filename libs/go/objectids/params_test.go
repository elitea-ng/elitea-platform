package objectids_test

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestParamTreatsEverythingButAGUIDAsUnknown(t *testing.T) {
	if id, ok := objectids.Param[objectids.ProjectID](canonical); !ok || id.String() != canonical {
		t.Fatalf("%v %v", id, ok)
	}
	for _, in := range append(refused, "00000000-0000-0000-0000-000000000000") {
		if _, ok := objectids.Param[objectids.ProjectID](in); ok {
			t.Errorf("%q was taken as a GUID", in)
		}
	}
}

func TestOptionalParamAndList(t *testing.T) {
	if _, given, ok := objectids.OptionalParam[objectids.ToolkitID](""); given || !ok {
		t.Error("an empty value is not given")
	}
	if _, given, ok := objectids.OptionalParam[objectids.ToolkitID]("7"); !given || ok {
		t.Error("a number is given and unknown")
	}
	if id, given, ok := objectids.OptionalParam[objectids.ToolkitID](canonical); !given || !ok || id.String() != canonical {
		t.Error("a GUID is given")
	}
	other := "1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	ids, ok := objectids.ParamList[objectids.SkillID](canonical+","+other, "", other)
	if !ok || len(ids) != 3 || ids[1].String() != other {
		t.Errorf("%v %v", ids, ok)
	}
	if _, ok := objectids.ParamList[objectids.SkillID](canonical + ",7"); ok {
		t.Error("a number in a list")
	}
	if ids, ok := objectids.ParamList[objectids.SkillID](); !ok || ids == nil || len(ids) != 0 {
		t.Error("no values is an empty list")
	}
}

func TestRefNeverFailsToRead(t *testing.T) {
	var r objectids.Ref[objectids.ProjectID]
	for _, in := range []string{"7", "", "x", "00000000-0000-0000-0000-000000000000"} {
		if err := r.UnmarshalText([]byte(in)); err != nil {
			t.Errorf("%q: %v", in, err)
		}
		if _, ok := r.ID(); ok {
			t.Errorf("%q was a GUID", in)
		}
	}
	if err := r.UnmarshalText([]byte(canonical)); err != nil {
		t.Fatal(err)
	}
	if id, ok := r.ID(); !ok || id.String() != canonical || r.String() != canonical {
		t.Fatal("a GUID is lost")
	}
	var body struct {
		A objectids.Ref[objectids.ProjectID] `json:"a"`
		B objectids.Ref[objectids.ProjectID] `json:"b"`
		C objectids.Ref[objectids.ProjectID] `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a":7,"b":"`+canonical+`","c":null}`), &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body.A.ID(); ok {
		t.Error("a number was a GUID")
	}
	if _, ok := body.B.ID(); !ok {
		t.Error("a GUID was lost")
	}
	if _, ok := body.C.ID(); ok {
		t.Error("null was a GUID")
	}
	out, _ := json.Marshal(body)
	if string(out) != `{"a":null,"b":"`+canonical+`","c":null}` {
		t.Errorf("%s", out)
	}
}

func TestNewAndV4(t *testing.T) {
	a, b := objectids.New[objectids.ProjectID](), objectids.New[objectids.ProjectID]()
	if a == b || !a.Valid() {
		t.Fatal("random ids repeat")
	}
	if s := a.String(); s[14] != '4' || (s[19] != '8' && s[19] != '9' && s[19] != 'a' && s[19] != 'b') {
		t.Errorf("not version 4: %s", s)
	}
	if got := objectids.V4FromTestNumber[objectids.ProjectID](42).String(); got != "00000000-0000-4000-8000-000000000042" {
		t.Errorf("%s", got)
	}
	if got := objectids.FromTestNumber[objectids.ToolkitID](42); got != objectids.ToolkitIDFromTestNumber(42) {
		t.Errorf("%s", got)
	}
	ids, err := objectids.ParseList[objectids.ProjectID]([]string{canonical})
	if err != nil || objectids.Strings(ids)[0] != canonical {
		t.Errorf("%v %v", ids, err)
	}
	if _, err := objectids.ParseList[objectids.ProjectID]([]string{canonical, "7"}); err == nil {
		t.Error("a number in a list")
	}
}

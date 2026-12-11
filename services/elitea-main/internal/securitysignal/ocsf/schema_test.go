package ocsf

// The validator of the vendored OCSF 1.1.0 schema is ocsftest; these are
// the package's short names for it.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf/ocsftest"
)

type (
	vendoredSchema = ocsftest.Schema
	schemaAttr     = ocsftest.Attr
)

func loadSchema(t *testing.T) *vendoredSchema { return ocsftest.Load(t) }

func toDoc(t *testing.T, v any) map[string]any { return ocsftest.ToDoc(t, v) }

func requiredOf(e ocsftest.Entity) []string { return ocsftest.RequiredOf(e) }

// TestTheValidatorRefusesWhatItShould proves each check fires, so a green
// golden test is not a validator that accepts everything.
func TestTheValidatorRefusesWhatItShould(t *testing.T) {
	s := loadSchema(t)
	good := func() map[string]any {
		return toDoc(t, map[string]any{
			"activity_id": 1, "category_uid": 2, "class_uid": 2004, "type_uid": 200401, "time": 1, "severity_id": 1,
			"metadata":     map[string]any{"version": "1.1.0", "product": map[string]any{"name": "x", "vendor_name": "y"}},
			"finding_info": map[string]any{"uid": "u", "title": "t"},
		})
	}
	if p := s.Validate(good()); len(p) > 0 {
		t.Fatalf("a minimal finding is refused: %v", p)
	}
	cases := map[string]func(map[string]any){
		"class absent":      func(d map[string]any) { d["class_uid"] = json.Number("2999") },
		"required absent":   func(d map[string]any) { delete(d, "finding_info") },
		"object required":   func(d map[string]any) { delete(d["finding_info"].(map[string]any), "title") },
		"unknown attribute": func(d map[string]any) { d["user"] = map[string]any{"uid": "u"} },
		"enum value":        func(d map[string]any) { d["severity_id"] = json.Number("7") },
		"type":              func(d map[string]any) { d["time"] = "now" },
		"at_least_one":      func(d map[string]any) { d["metadata"].(map[string]any)["product"] = map[string]any{"vendor_name": "y"} },
		"array":             func(d map[string]any) { d["finding_info"].(map[string]any)["types"] = "x" },
	}
	for name, mutate := range cases {
		doc := good()
		mutate(doc)
		if p := s.Validate(doc); len(p) == 0 {
			t.Errorf("%s: the validator accepted it", name)
		} else if strings.TrimSpace(p[0]) == "" {
			t.Errorf("%s: empty problem", name)
		}
	}
}

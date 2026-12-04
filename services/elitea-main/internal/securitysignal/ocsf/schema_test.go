package ocsf

// A validator for the vendored OCSF 1.1.0 schema. The schema server exports
// its own JSON shape, not JSON Schema, so the checks are written against
// that shape (libs/jsonschema/audit/v1/ocsf/1.1.0/README.md lists them):
// the class exists; every required attribute of the class and of each
// object is present; no attribute outside the class or the object is set
// (the generic object "object", the type of unmapped, takes anything); the
// at_least_one and just_one constraints of an object hold; each value has
// its attribute's type (string, integer, float, boolean, object, array);
// an enum value is one of the enum.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

const vendoredSchemaPath = "../../../../../libs/jsonschema/audit/v1/ocsf/1.1.0/schema.json"

type schemaAttr struct {
	Type        string                     `json:"type"`
	ObjectType  string                     `json:"object_type"`
	IsArray     bool                       `json:"is_array"`
	Requirement string                     `json:"requirement"`
	Enum        map[string]json.RawMessage `json:"enum"`
}

type schemaEntity struct {
	UID         int                   `json:"uid"`
	Caption     string                `json:"caption"`
	CategoryUID int                   `json:"category_uid"`
	Attributes  map[string]schemaAttr `json:"attributes"`
	Constraints map[string][]string   `json:"constraints"`
}

type schemaType struct {
	Type string `json:"type"`
}

type vendoredSchema struct {
	Version string                  `json:"version"`
	Types   map[string]schemaType   `json:"types"`
	Classes map[string]schemaEntity `json:"classes"`
	Objects map[string]schemaEntity `json:"objects"`
}

var (
	schemaOnce   sync.Once
	schemaCached *vendoredSchema
	schemaErr    error
)

func loadSchema(t *testing.T) *vendoredSchema {
	t.Helper()
	schemaOnce.Do(func() {
		raw, err := os.ReadFile(vendoredSchemaPath)
		if err != nil {
			schemaErr = err
			return
		}
		var s vendoredSchema
		if err := json.Unmarshal(raw, &s); err != nil {
			schemaErr = err
			return
		}
		schemaCached = &s
	})
	if schemaErr != nil {
		t.Fatalf("read the vendored OCSF schema: %v", schemaErr)
	}
	return schemaCached
}

// classByUID is the vendored class with the uid.
func (s *vendoredSchema) classByUID(uid int) (schemaEntity, bool) {
	for _, c := range s.Classes {
		if c.UID == uid {
			return c, true
		}
	}
	return schemaEntity{}, false
}

// requiredOf are the required attributes of a class or object, sorted.
func requiredOf(e schemaEntity) []string {
	var out []string
	for name, a := range e.Attributes {
		if a.Requirement == "required" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// toDoc is v as the generic JSON a receiver parses.
func toDoc(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// validateEvent checks one OCSF event against the vendored schema and
// returns every problem.
func (s *vendoredSchema) validateEvent(doc map[string]any) []string {
	uid, err := doc["class_uid"].(json.Number).Int64()
	if err != nil {
		return []string{"class_uid is not an integer"}
	}
	class, ok := s.classByUID(int(uid))
	if !ok {
		return []string{fmt.Sprintf("class %d is not in the vendored schema", uid)}
	}
	var problems []string
	s.validateEntity("", class, doc, &problems)
	return problems
}

func (s *vendoredSchema) validateEntity(path string, e schemaEntity, doc map[string]any, problems *[]string) {
	add := func(format string, args ...any) { *problems = append(*problems, path+fmt.Sprintf(format, args...)) }
	for _, name := range requiredOf(e) {
		if _, ok := doc[name]; !ok {
			add("required attribute %s is absent", name)
		}
	}
	if names := e.Constraints["at_least_one"]; len(names) > 0 && !slices.ContainsFunc(names, func(n string) bool { _, ok := doc[n]; return ok }) {
		add("none of %v is present", names)
	}
	if names := e.Constraints["just_one"]; len(names) > 0 {
		n := 0
		for _, name := range names {
			if _, ok := doc[name]; ok {
				n++
			}
		}
		if n != 1 {
			add("%d of %v are present, want exactly one", n, names)
		}
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, name := range keys {
		attr, ok := e.Attributes[name]
		if !ok {
			add("attribute %s is not in the class or object", name)
			continue
		}
		s.validateValue(path+name, attr, doc[name], problems)
	}
}

func (s *vendoredSchema) validateValue(path string, attr schemaAttr, v any, problems *[]string) {
	if attr.IsArray {
		items, ok := v.([]any)
		if !ok {
			*problems = append(*problems, path+" is not an array")
			return
		}
		one := attr
		one.IsArray = false
		for i, item := range items {
			s.validateValue(fmt.Sprintf("%s[%d]", path, i), one, item, problems)
		}
		return
	}
	if attr.ObjectType != "" {
		obj, ok := v.(map[string]any)
		if !ok {
			*problems = append(*problems, path+" is not an object")
			return
		}
		def, ok := s.Objects[attr.ObjectType]
		if !ok {
			*problems = append(*problems, path+": object "+attr.ObjectType+" is not in the vendored schema")
			return
		}
		if len(def.Attributes) == 0 {
			return // the generic object: anything
		}
		s.validateEntity(path+".", def, obj, problems)
		return
	}
	if !s.scalarOK(attr.Type, v) {
		*problems = append(*problems, fmt.Sprintf("%s: %v is not of type %s", path, v, attr.Type))
		return
	}
	if len(attr.Enum) > 0 {
		key := fmt.Sprint(v)
		if _, ok := attr.Enum[key]; !ok {
			*problems = append(*problems, fmt.Sprintf("%s: %s is not a value of the enum", path, key))
		}
	}
}

// scalarOK checks a value against a scalar type, resolving a derived type
// (timestamp_t, uuid_t, ...) to its base type.
func (s *vendoredSchema) scalarOK(typ string, v any) bool {
	for range 4 {
		def, ok := s.Types[typ]
		if !ok || def.Type == "" || def.Type == typ {
			break
		}
		typ = def.Type
	}
	switch typ {
	case "string_t":
		_, ok := v.(string)
		return ok
	case "integer_t", "long_t":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	case "float_t":
		_, ok := v.(json.Number)
		return ok
	case "boolean_t":
		_, ok := v.(bool)
		return ok
	case "json_t":
		return true
	}
	return false
}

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
	if p := s.validateEvent(good()); len(p) > 0 {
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
		if p := s.validateEvent(doc); len(p) == 0 {
			t.Errorf("%s: the validator accepted it", name)
		} else if strings.TrimSpace(p[0]) == "" {
			t.Errorf("%s: empty problem", name)
		}
	}
}

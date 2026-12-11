// Package ocsftest is the validator of the vendored OCSF 1.1.0 schema, for
// the tests of the OCSF mapper (securitysignal/ocsf) and of the ocsf
// webhook format (auditexport). It is test support: no production file
// imports it.
//
// The schema server exports its own JSON shape, not JSON Schema, so the
// checks are written against that shape
// (libs/jsonschema/audit/v1/ocsf/1.1.0/README.md lists them): the class
// exists; every required attribute of the class and of each object is
// present; no attribute outside the class or the object is set (the generic
// object "object", the type of unmapped, takes anything); the at_least_one
// and just_one constraints of an object hold; each value has its
// attribute's type (string, integer, float, boolean, object, array); an
// enum value is one of the enum.
package ocsftest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// SchemaPath is the vendored schema, from the repository root.
const SchemaPath = "libs/jsonschema/audit/v1/ocsf/1.1.0/schema.json"

// RepoRoot is the repository root, found from this file's own path so a
// test of any package reads the same file.
func RepoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", "..")
}

// Attr is one attribute of a class or an object.
type Attr struct {
	Type        string                     `json:"type"`
	ObjectType  string                     `json:"object_type"`
	IsArray     bool                       `json:"is_array"`
	Requirement string                     `json:"requirement"`
	Enum        map[string]json.RawMessage `json:"enum"`
}

// Entity is one class or object of the schema.
type Entity struct {
	UID         int                 `json:"uid"`
	Caption     string              `json:"caption"`
	CategoryUID int                 `json:"category_uid"`
	Attributes  map[string]Attr     `json:"attributes"`
	Constraints map[string][]string `json:"constraints"`
}

// ScalarType is one scalar type; Type is its base type.
type ScalarType struct {
	Type string `json:"type"`
}

// Schema is the vendored schema.
type Schema struct {
	Version string                `json:"version"`
	Types   map[string]ScalarType `json:"types"`
	Classes map[string]Entity     `json:"classes"`
	Objects map[string]Entity     `json:"objects"`
}

// ClassByUID is the vendored class with the uid.
func (s *Schema) ClassByUID(uid int) (Entity, bool) {
	for _, c := range s.Classes {
		if c.UID == uid {
			return c, true
		}
	}
	return Entity{}, false
}

// RequiredOf are the required attributes of a class or object, sorted.
func RequiredOf(e Entity) []string {
	var out []string
	for name, a := range e.Attributes {
		if a.Requirement == "required" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

var (
	schemaOnce   sync.Once
	schemaCached *Schema
	schemaErr    error
)

// Load reads the vendored schema once.
func Load(t testing.TB) *Schema {
	t.Helper()
	schemaOnce.Do(func() {
		raw, err := os.ReadFile(filepath.Join(RepoRoot(), SchemaPath))
		if err != nil {
			schemaErr = err
			return
		}
		var s Schema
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

// ToDoc is v as the generic JSON a receiver parses.
func ToDoc(t testing.TB, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// Decode parses one encoded event the way ToDoc does (numbers kept exact).
func Decode(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Validate checks one OCSF event against the vendored schema and
// returns every problem.
func (s *Schema) Validate(doc map[string]any) []string {
	uid, err := doc["class_uid"].(json.Number).Int64()
	if err != nil {
		return []string{"class_uid is not an integer"}
	}
	class, ok := s.ClassByUID(int(uid))
	if !ok {
		return []string{fmt.Sprintf("class %d is not in the vendored schema", uid)}
	}
	var problems []string
	s.validateEntity("", class, doc, &problems)
	return problems
}

func (s *Schema) validateEntity(path string, e Entity, doc map[string]any, problems *[]string) {
	add := func(format string, args ...any) { *problems = append(*problems, path+fmt.Sprintf(format, args...)) }
	for _, name := range RequiredOf(e) {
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

func (s *Schema) validateValue(path string, attr Attr, v any, problems *[]string) {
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
func (s *Schema) scalarOK(typ string, v any) bool {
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

// Placeholders are the values a mapper invents when it has none (ADR-0058
// decision 1, "The rule for an absent required attribute"). No exported
// required attribute may hold one; extend the list when a new one is found.
var Placeholders = []string{
	"", "unknown", "n/a", "na", "none", "null", "nil", "-", "0", "placeholder", "unset", "undefined",
	"0.0.0.0", "::", "00000000-0000-0000-0000-000000000000",
}

// IsPlaceholder reports whether s is one of Placeholders, ignoring case
// and surrounding space.
func IsPlaceholder(s string) bool {
	return slices.Contains(Placeholders, strings.ToLower(strings.TrimSpace(s)))
}

// PlaceholdersInRequired lists every required attribute of the event doc
// (and the required and constraint attributes of each object in it) that
// holds a placeholder, is 0, is empty or is absent.
func (s *Schema) PlaceholdersInRequired(doc map[string]any) []string {
	uid, err := doc["class_uid"].(json.Number).Int64()
	if err != nil {
		return []string{"class_uid is not an integer"}
	}
	class, ok := s.ClassByUID(int(uid))
	if !ok {
		return []string{fmt.Sprintf("class %d is not in the vendored schema", uid)}
	}
	var problems []string
	for _, attr := range RequiredOf(class) {
		s.walkRequired(attr, class.Attributes[attr], doc[attr], &problems)
	}
	return problems
}

func (s *Schema) walkRequired(path string, attr Attr, v any, problems *[]string) {
	switch x := v.(type) {
	case string:
		if IsPlaceholder(x) {
			*problems = append(*problems, fmt.Sprintf("%s holds the placeholder %q", path, x))
		}
	case json.Number:
		if x.String() == "0" {
			*problems = append(*problems, path+" is 0")
		}
	case []any:
		if len(x) == 0 {
			*problems = append(*problems, path+" is empty")
		}
		for _, item := range x {
			s.walkRequired(path+"[]", attr, item, problems)
		}
	case map[string]any:
		def := s.Objects[attr.ObjectType]
		if len(x) == 0 {
			*problems = append(*problems, path+" is an empty object")
		}
		names := RequiredOf(def)
		for _, group := range def.Constraints {
			names = append(names, group...)
		}
		for _, name := range names {
			if child, ok := x[name]; ok {
				s.walkRequired(path+"."+name, def.Attributes[name], child, problems)
			}
		}
	case nil:
		*problems = append(*problems, path+" is absent")
	}
}

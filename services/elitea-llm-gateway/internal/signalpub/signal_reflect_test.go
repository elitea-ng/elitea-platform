package signalpub

// The no-content rule by construction (ADR-0058 section 4, AGENTS.md
// durable-message rule; #2345): every field of the wire type is an integer,
// a bool, a time, or a type of this package that a constructor checks
// against a closed set or a grammar. A plain string, bytes, a map or an
// interface fails, as does a new field until it is listed here with the
// reason it cannot carry content.

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// checkedTypes are the string types of this package and why content cannot
// reach them: each has a constructor with a closed set or a grammar, and
// Signal.Validate checks it again before a publish.
var checkedTypes = map[reflect.Type]string{
	reflect.TypeFor[EventID]():                 "lower-case uuid (ParseEventID)",
	reflect.TypeFor[Type]():                    "<category>.<name> of lower-case letters, digits and _ (ParseType)",
	reflect.TypeFor[Disposition]():             "closed set: guardrailoutcome.Dispositions (ParseDisposition)",
	reflect.TypeFor[Confidence]():              "closed set: low, medium, high",
	reflect.TypeFor[Token]():                   "lower-case identifier from code, 64 bytes at most (ParseToken)",
	reflect.TypeFor[Label]():                   "lower-case label from a detector's label set, 64 bytes at most (ParseLabel)",
	reflect.TypeFor[ExecutionID]():             "opaque run id of letters, digits and ._:-, 128 bytes at most (ParseExecutionID)",
	reflect.TypeFor[Stage]():                   "closed set: input, output, admission",
	reflect.TypeFor[RouteTemplate]():           "matched route pattern of letters, digits and /_.{}-, never the raw target (ParseRouteTemplate)",
	reflect.TypeFor[Origin]():                  "closed set: server, client",
	reflect.TypeFor[ActorRole]():               "closed set: subject, affected",
	reflect.TypeFor[ProvenanceKind]():          "closed set: the ADR-0058 provenance kinds (ParseProvenanceKind)",
	reflect.TypeFor[ProvenanceName]():          "envelope header identifier of ASCII letters, digits and _.:-, 128 bytes at most (ParseProvenanceName)",
	reflect.TypeFor[RecordID]():                "decimal row id, 1 to 2147483647, or a canonical lower-case uuid (ParseRecordID)",
	reflect.TypeFor[Digest]():                  "keyed digest: <key id of 32 bytes at most>:<64 lower-case hex> (ParseDigest)",
	reflect.TypeFor[NoticeReference]():         "32 lower-case hex characters from crypto/rand (NewNoticeReference, ParseNoticeReference)",
	reflect.TypeFor[URLHost]():                 "lower-case DNS name or canonical IP address and a port, 261 bytes at most (ParseURLHost)",
	reflect.TypeFor[ClientKey]():               "canonical IPv4 address or masked IPv6 /64 (ParseClientKey, ClientKeyOf)",
	reflect.TypeFor[objectids.ProjectID]():     "canonical GUID of a project, lower-case text and never a number (objectids.ProjectID)",
	reflect.TypeFor[objectids.ApplicationID](): "canonical GUID of an agent or pipeline, lower-case text and never a number (objectids.ApplicationID)",
	reflect.TypeFor[objectids.UserID]():        "canonical GUID of a person, lower-case text and never a number (objectids.UserID)",
	reflect.TypeFor[StepRef]():                 "envelope step reference <step id>:<side> of ASCII letters, digits and _.:-, 128 bytes at most (ParseStepRef)",
}

// boundedSlices are the slice types of this package and their bound.
var boundedSlices = map[reflect.Type]string{
	reflect.TypeFor[Labels](): "at most MaxLabels labels (Validate)",
}

func checkField(errorf func(string, ...any), path string, ft reflect.Type, seen map[reflect.Type]bool) {
	if ft.Kind() == reflect.Pointer {
		ft = ft.Elem()
	}
	if ft == reflect.TypeFor[time.Time]() {
		return
	}
	if _, ok := checkedTypes[ft]; ok {
		return
	}
	if _, ok := boundedSlices[ft]; ok {
		checkField(errorf, path+"[]", ft.Elem(), seen)
		return
	}
	switch ft.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Bool:
		if ft.PkgPath() != "" && !strings.HasSuffix(ft.PkgPath(), "/signalpub") {
			errorf("%s: %v is a numeric type of another package", path, ft)
		}
		return
	case reflect.Struct:
		if !strings.HasSuffix(ft.PkgPath(), "/signalpub") {
			errorf("%s: struct %v is not of this package", path, ft)
			return
		}
		if seen[ft] {
			return
		}
		seen[ft] = true
		for i := range ft.NumField() {
			f := ft.Field(i)
			checkField(errorf, path+"."+f.Name, f.Type, seen)
		}
		return
	}
	errorf("%s: %v (%s) can carry content; use an integer, a bool, a time or a checked type of this package, and list it here with its reason", path, ft, ft.Kind())
}

func TestSignalHasNoFieldContentCanReach(t *testing.T) {
	checkField(t.Errorf, "Signal", reflect.TypeFor[Signal](), map[reflect.Type]bool{})
}

// TestLocatorHoldsIntegersAndIDsOnly: a locator holds integers and the
// checked step reference id (E7.5, #2685), never text.
func TestLocatorHoldsIntegersAndIDsOnly(t *testing.T) {
	lt := reflect.TypeFor[Locator]()
	if lt.NumField() == 0 {
		t.Fatal("Locator has no fields")
	}
	ids := map[reflect.Type]bool{reflect.TypeFor[StepRef](): true}
	sawStep := false
	for i := range lt.NumField() {
		f := lt.Field(i)
		switch f.Type.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		default:
			if !ids[f.Type] {
				t.Errorf("Locator.%s is %v; a locator holds integers and checked ids only", f.Name, f.Type)
			}
			sawStep = sawStep || f.Type == reflect.TypeFor[StepRef]()
		}
	}
	if !sawStep {
		t.Error("Locator lost its step reference")
	}
	for _, bad := range []string{"", "a b", "s<1>", "ü", strings.Repeat("a", 129), "x\"y"} {
		if _, err := ParseStepRef(bad); err == nil {
			t.Errorf("ParseStepRef(%q) accepted", bad)
		}
	}
	if _, err := ParseStepRef("0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c:outputs"); err != nil {
		t.Error(err)
	}
}

// TestTheGuardRefusesContentShapes proves the check is not vacuous: each
// shape that could carry content fails it.
func TestTheGuardRefusesContentShapes(t *testing.T) {
	type withString struct{ Prompt string }
	type withBytes struct{ Body []byte }
	type withMap struct{ Extra map[string]int }
	type withAny struct{ Value any }
	type withStrings struct{ Matches []string }
	for _, typ := range []reflect.Type{
		reflect.TypeFor[withString](), reflect.TypeFor[withBytes](), reflect.TypeFor[withMap](),
		reflect.TypeFor[withAny](), reflect.TypeFor[withStrings](),
	} {
		failed := false
		checkField(func(string, ...any) { failed = true }, typ.Name(), typ, map[reflect.Type]bool{})
		if !failed {
			t.Errorf("%v passed the guard", typ)
		}
	}
}

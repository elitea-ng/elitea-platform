package ocsf

import (
	"slices"
	"sort"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// adminTypes are the seven administration types of ADR-0059 and the five of
// agentic administration (ADR-0064, F.4), twelve in all, and the class the
// ADR-0058 table gives each. They are listed by name, so the test holds
// whether or not a type is registered yet.
var adminTypes = map[string]int{
	"access.admin_local_signin":         ClassAuthentication,
	"access.admin_membership_granted":   ClassUserAccessManagement,
	"access.admin_role_changed":         ClassEntityManagement,
	"access.break_glass_activated":      ClassDetectionFinding,
	"access.break_glass_refused":        ClassDetectionFinding,
	"access.break_glass_review_overdue": ClassDetectionFinding,
	"platform.llm_route_changed":        ClassDetectionFinding,

	"access.agent_admin_client_authorized":     ClassAuthorizeSession,
	"access.agent_admin_refused":               ClassAPIActivity,
	"access.agent_admin_critical_applied":      ClassAPIActivity,
	"access.agent_admin_confirmation_declined": ClassAPIActivity,
	"derived.agent_admin_refusal_burst":        ClassDetectionFinding,
}

func TestThereAreTwelveAdministrationTypes(t *testing.T) {
	if len(adminTypes) != 12 {
		t.Fatalf("%d administration types, want twelve", len(adminTypes))
	}
}

// commonRequired are the required attributes every OCSF event has.
var commonRequired = []string{"activity_id", "category_uid", "class_uid", "metadata", "severity_id", "time", "type_uid"}

func TestEveryRegisteredTypeHasOneClass(t *testing.T) {
	names := map[string]bool{}
	for _, typ := range securitysignal.Builtin().Types() {
		names[typ.Name] = true
	}
	for name := range adminTypes {
		names[name] = true
	}
	for name := range names {
		class, ok := ClassFor(name)
		if !ok {
			t.Errorf("%s has no OCSF class: add it to the class table (table.go)", name)
			continue
		}
		if _, ok := Classes[class]; !ok {
			t.Errorf("%s maps to class %d, which is not in Classes", name, class)
		}
	}
	// A type named one by one is a registered type, so the table holds no
	// stale or misspelt name.
	for name := range typeClasses {
		if !securitysignal.Builtin().Known(name) {
			t.Errorf("the class table names %s, which is not registered", name)
		}
	}
}

func TestADR0059TypesHaveTheTableClass(t *testing.T) {
	for name, want := range adminTypes {
		if got, ok := ClassFor(name); !ok || got != want {
			t.Errorf("%s: class %d, want %d (ADR-0058 decision 1)", name, got, want)
		}
	}
}

func TestTableClassesAreInTheVendoredSchema(t *testing.T) {
	s := loadSchema(t)
	if s.Version != securitysignal.OCSFVersion {
		t.Fatalf("the vendored schema is OCSF %s, the export pins %s", s.Version, securitysignal.OCSFVersion)
	}
	for uid, c := range Classes {
		vendored, ok := s.ClassByUID(uid)
		if !ok {
			t.Errorf("class %d (%s) is not in the vendored OCSF %s schema", uid, c.Name, s.Version)
			continue
		}
		if vendored.Caption != c.Name || vendored.CategoryUID != c.CategoryUID {
			t.Errorf("class %d: %q category %d, the schema has %q category %d", uid, c.Name, c.CategoryUID, vendored.Caption, vendored.CategoryUID)
		}
		var own []string
		for _, name := range requiredOf(vendored) {
			if !slices.Contains(commonRequired, name) {
				own = append(own, name)
			}
		}
		want := slices.Clone(c.Required)
		sort.Strings(want)
		if !slices.Equal(own, want) {
			t.Errorf("class %d: required %v, the schema requires %v", uid, want, own)
		}
		for _, name := range commonRequired {
			if !slices.Contains(requiredOf(vendored), name) {
				t.Errorf("class %d: %s is not required in the schema", uid, name)
			}
		}
	}
}

// TestRequiredAttributesHaveASourceOrAPendingStory is the fill test: every
// required attribute of every registered type's class is filled from an
// envelope field (for the class, or for the type: TypeSources), or is
// pending with the producer story that adds the field. The pending list can
// only shrink: an entry whose attribute has a source, whose type is not
// registered or whose class lacks the attribute fails. A type source must
// stand for a required attribute its class leaves unfilled, and a partial
// entry names a type source that some producers of the type do not fill.
func TestRequiredAttributesHaveASourceOrAPendingStory(t *testing.T) {
	for uid, c := range Classes {
		sources := Sources[uid]
		if len(sources) != len(c.Required) {
			t.Errorf("class %d: %d sources for %d required attributes", uid, len(sources), len(c.Required))
		}
		for _, attr := range c.Required {
			if _, ok := sources[attr]; !ok {
				t.Errorf("class %d: %s has no source entry", uid, attr)
			}
		}
	}
	needed := map[TypeAttribute]bool{}
	for _, typ := range securitysignal.Builtin().Types() {
		class, _ := ClassFor(typ.Name)
		for _, attr := range Classes[class].Required {
			key := TypeAttribute{typ.Name, attr}
			if Sources[class][attr] != "" || TypeSources[key] != "" {
				continue
			}
			needed[key] = true
			if issue, ok := Pending[key]; !ok || issue <= 0 {
				t.Errorf("%s: class %d requires %s, which the envelope cannot fill and Pending names no producer story for", typ.Name, class, attr)
			}
		}
	}
	for key, issue := range Pending {
		if !needed[key] {
			t.Errorf("Pending %s/%s (#%d) is no longer needed: the attribute has a source or the type is gone; remove the entry", key.Type, key.Attribute, issue)
		}
	}
	for key := range TypeSources {
		class, ok := ClassFor(key.Type)
		if !ok || !securitysignal.Builtin().Known(key.Type) || !slices.Contains(Classes[class].Required, key.Attribute) ||
			Sources[class][key.Attribute] != "" {
			t.Errorf("TypeSources %s/%s does not stand for a required attribute its class leaves unfilled", key.Type, key.Attribute)
		}
	}
	for key, issue := range Partial {
		if TypeSources[key] == "" || issue <= 0 {
			t.Errorf("Partial %s/%s (#%d) has no type source or no story", key.Type, key.Attribute, issue)
		}
	}
}

// The exemptions #2366 removed stay removed: the API Activity attributes of
// its two types are filled by their producers, and the outside-caller
// src_endpoint of an outside call is the exported client address (E7.4, #2432), set by the export relay (#2335).
func TestDerivedRefusalTypesAreFilledNotPending(t *testing.T) {
	for _, typ := range []string{"access.credential_denied", "access.delegation_refused"} {
		for _, attr := range []string{"api", "src_endpoint"} {
			key := TypeAttribute{typ, attr}
			if _, pending := Pending[key]; pending || TypeSources[key] == "" {
				t.Errorf("%s/%s: pending %v, type source %q", typ, attr, pending, TypeSources[key])
			}
		}
	}
	for _, typ := range []string{"access.delegation_refused", "access.authz_denied"} {
		if Partial[TypeAttribute{typ, "src_endpoint"}] != 2335 {
			t.Errorf("the outside-caller src_endpoint of %s is not left to the export relay (#2335)", typ)
		}
	}
}

func TestClassForCoversCategoriesOnlyWhereTheADRDoes(t *testing.T) {
	// access.* and resource.* are named type by type: a new type of theirs
	// gets no class by accident.
	for _, name := range []string{"access.new_kind", "resource.new_kind", "unknown.kind"} {
		if class, ok := ClassFor(name); ok {
			t.Errorf("%s has class %d by default", name, class)
		}
	}
	for _, name := range []string{"content.x", "tool.x", "sandbox.x", "device.x", "derived.x", "platform.x"} {
		if class, _ := ClassFor(name); class != ClassDetectionFinding {
			t.Errorf("%s: class %d", name, class)
		}
	}
	if class, _ := ClassFor("egress.x"); class != ClassNetworkActivity {
		t.Errorf("egress.x: class %d", class)
	}
}

// TestCapReachedIsADetectionFinding pins #3316: a run cap stop is a
// decision Main made (the wall cap at lease renewal, the spend cap in its
// routine, the worker's cap in a settled frame), not a refused inbound
// call, so it has no api or src_endpoint to name and nothing is pending.
func TestCapReachedIsADetectionFinding(t *testing.T) {
	if class, ok := ClassFor("resource.cap_reached"); !ok || class != ClassDetectionFinding {
		t.Fatalf("resource.cap_reached: class %d, want %d", class, ClassDetectionFinding)
	}
	for key := range Pending {
		if key.Type == "resource.cap_reached" {
			t.Errorf("Pending still names resource.cap_reached/%s", key.Attribute)
		}
	}
	for key := range TypeSources {
		if key.Type == "resource.cap_reached" {
			t.Errorf("TypeSources names resource.cap_reached/%s", key.Attribute)
		}
	}
}

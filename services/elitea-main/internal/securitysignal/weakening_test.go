package securitysignal

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"
)

// adrDecision8Kinds is the change kind column of the decision 8 table of
// ADR-0058, in table order, with the one ADR-0059 R2.4 kind that exists and
// the re-anchor of ADR-0058 section 6 (E4.15a, issue 2571).
var adrDecision8Kinds = []string{
	"guardrail_row_disabled", "fail_mode_open",
	"store_disabled", "category_disabled",
	"severity_lowered",
	"rule_disabled", "rule_threshold_raised", "rule_confidence_raised",
	"route_removed", "route_narrowed",
	"sink_disabled", "sink_filter_narrowed", "sink_signals_off",
	"retention_shortened",
	"reconcile_window_shortened",
	"coalescing_widened",
	"hmac_key_rotated",
	"helm_value_changed",
	"break_glass_approval_off",
	"chain_reanchored",
	// Added to the class by ADR-0058 E3.13 (issue 2658): the clients' image
	// host list widened.
	"markdown_images_widened",
	// ADR-0058 section 6, E4.13a (issue 2400): the platform setting that
	// allows project export sinks turned off, which stops delivery to every
	// project sink (sink_disabled names one sink).
	"project_sinks_disabled",
	// ADR-0058 Amendment 2, ADR-0064 F.4 (issue 3807): an access-widening
	// change of agentic administration.
	"agentic_admin_widened",
	// ADR-0039 Amendment 2, A2.9 (issue 4134): the delegation setting that
	// requires a second approver is turned off.
	"delegation_second_approver_off",
	// Issue 4105: the setting that makes a project secret need a list of
	// allowed hosts is turned off.
	"secret_hosts_requirement_off",
	// ADR-0039 Amendment 2, A2.6 (issue 4133): the credential governance mode
	// is lowered.
	"credential_governance_weakened",
}

func TestWeakeningCatalogIsTheDecision8Table(t *testing.T) {
	var got []string
	for _, k := range WeakeningKinds() {
		got = append(got, k.Kind)
		if k.Owner == "" {
			t.Errorf("%s names no owning story", k.Kind)
		}
		if !attributeNamePattern.MatchString(k.Kind) {
			t.Errorf("%s is not a valid label value", k.Kind)
		}
	}
	if !slices.Equal(got, adrDecision8Kinds) {
		t.Fatalf("catalog = %q\nwant the decision 8 table %q", got, adrDecision8Kinds)
	}
	// Every kind is a value of the change attribute: its severity row is
	// high, and the administration kind critical.
	reg := Builtin()
	cd, _ := reg.Lookup(TypeControlDisabled)
	for _, k := range WeakeningKinds() {
		sev, err := cd.DefaultSeverity(DispositionObserved, k.Kind)
		want := SeverityHigh
		if k.Administration {
			want = SeverityCritical
		}
		if err != nil || sev != want {
			t.Errorf("%s: severity %s (%v), want %s", k.Kind, sev, err, want)
		}
	}
}

func TestRegisterAdministrationKind(t *testing.T) {
	saved := WeakeningKinds()
	t.Cleanup(func() {
		weakeningMu.Lock()
		weakeningCatalog = saved
		weakeningMu.Unlock()
	})
	if err := RegisterAdministrationKind(ChangeBreakGlassApprovalOff, "R2.4"); !errors.Is(err, ErrWeakeningKind) {
		t.Fatalf("a kind already in the catalog: %v", err)
	}
	if err := RegisterAdministrationKind("Bad Kind", "R2.4"); !errors.Is(err, ErrWeakeningKind) {
		t.Fatalf("an invalid name: %v", err)
	}
	if err := RegisterAdministrationKind("sso_trust_off", ""); !errors.Is(err, ErrWeakeningKind) {
		t.Fatalf("no owner: %v", err)
	}
	if err := RegisterAdministrationKind("sso_trust_off", "ADR-0059 R2.4"); err != nil {
		t.Fatal(err)
	}
	if !IsWeakeningKind("sso_trust_off") || !WeakeningKinds()[len(WeakeningKinds())-1].Administration {
		t.Fatal("the registered kind is not an administration kind of the catalog")
	}
}

func TestIsFloorIsTheRegistryRule(t *testing.T) {
	reg := Builtin()
	floors := FloorTypes(reg)
	if !slices.Contains(floors, TypeControlDisabled) || !slices.Contains(floors, TypeBreakGlassActivated) ||
		slices.Contains(floors, "platform.sink_test") {
		t.Fatalf("floor types = %q", floors)
	}
	for _, typ := range reg.Types() {
		if IsFloor(typ.Name) != IsFloorType(typ.Name) {
			t.Errorf("%s: IsFloor %v, IsFloorType %v", typ.Name, IsFloor(typ.Name), IsFloorType(typ.Name))
		}
	}
	if IsFloor("platform.not_registered") {
		t.Error("an unregistered type is a floor type")
	}
}

func defaultRoute() *Route {
	return &Route{Default: true, AllFloorTypes: true, RecipientPermission: "security.signals.view"}
}

func TestValidateFloorRoute(t *testing.T) {
	refused := map[string]*Route{
		"deleted":         nil,
		"not default":     {AllFloorTypes: true, RecipientPermission: "security.signals.view"},
		"floor types off": {Default: true, RecipientPermission: "security.signals.view"},
		"no recipients":   {Default: true, AllFloorTypes: true},
		"other holders":   {Default: true, AllFloorTypes: true, RecipientPermission: "security.signals.project.view"},
		"projects only":   {Default: true, AllFloorTypes: true, RecipientPermission: "security.signals.view", Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(uint64(4))}},
		"categories only": {Default: true, AllFloorTypes: true, RecipientPermission: "security.signals.view", Categories: []string{"access"}},
	}
	for name, after := range refused {
		if err := ValidateFloorRoute(RouteChange{Before: defaultRoute(), After: after}); !errors.Is(err, ErrFloorRoute) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	widened := defaultRoute()
	widened.Recipients = []objectids.UserID{objectids.UserIDFromTestNumber(9)}
	for name, change := range map[string]RouteChange{
		"widened":            {Before: defaultRoute(), After: widened},
		"unchanged":          {Before: defaultRoute(), After: defaultRoute()},
		"created":            {After: defaultRoute()},
		"another route gone": {Before: &Route{RecipientPermission: "x"}},
	} {
		if err := ValidateFloorRoute(change); err != nil {
			t.Errorf("%s: %v, want accepted", name, err)
		}
	}
}

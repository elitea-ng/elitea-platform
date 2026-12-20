package securitysignal

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordedTypes is every type name the registry has ever held. A type is
// never renamed and never removed: a new type is added here, and a retired
// type moves to retiredTypes and stays registered.
var recordedTypes = []string{
	"content.prompt_injection", "content.jailbreak", "content.policy_violation", "content.pii",
	"content.secret", "content.exfil_url", "content.provider_refusal",
	"content.output_contract_violation", "content.guardrail_unavailable",
	"tool.approval_rejected", "tool.untrusted_read_then_act", "tool.denied",
	"tool.definition_changed", "tool.failure_streak",
	"access.authn_failed", "access.authn_throttled", "access.authz_denied",
	"access.escalation_refused", "access.evidence_read", "access.cross_tenant",
	"access.credential_denied", "access.delegation_refused",
	"access.admin_role_changed", "access.admin_membership_granted",
	"access.break_glass_activated", "access.break_glass_refused", "access.break_glass_review_overdue",
	"access.admin_local_signin",
	"access.agent_admin_client_authorized", "access.agent_admin_refused",
	"access.agent_admin_critical_applied", "access.agent_admin_confirmation_declined",
	"derived.agent_admin_refusal_burst",
	"derived.admin_membership_spread",
	"derived.repeated_prompt_attack", "derived.injection_source", "derived.injection_author",
	"derived.local_injection",
	"derived.authn_burst", "derived.authn_spray", "derived.authz_probe",
	"derived.egress_probe", "derived.guardrail_fail_open", "derived.secret_exposure",
	"resource.rate_limited", "resource.budget_exceeded", "resource.cap_reached",
	"resource.breaker_tripped", "resource.suspended", "resource.user_restricted",
	"egress.host_refused", "egress.volume_limit", "egress.token_invalid",
	"sandbox.violation", "sandbox.resource_kill",
	"device.computer_use_denied", "device.secure_field_refused", "device.browser_action_rejected",
	"device.local_tool_rejected", "device.csp_violation",
	"platform.control_disabled", "platform.sink_changed", "platform.sink_test",
	"platform.inspection_disabled", "platform.chain_broken", "platform.export_degraded",
	"platform.signal_dropped", "platform.llm_route_changed",
	"platform.kill_switch_selftest_failed",
}

// retiredTypes is the recorded names that no producer emits any more.
var retiredTypes = []string{}

// otherValue stands for "any value without a row of its own" in wantSeverity.
const otherValue = "<other>"

// sev is one expected severity: a disposition, an attribute value (or ""
// for a type without an attribute, or otherValue) and the severity.
type sev struct {
	d Disposition
	v string
	s Severity
}

// wantSeverity is ADR-0058 decision 2, row by row, written out by hand so a
// changed registry value fails here. Every disposition a type can have must
// have a row here.
var wantSeverity = map[string][]sev{
	"content.prompt_injection":          {{blocked, "", SeverityHigh}, {flagged, "", SeverityMedium}, {warned, "", SeverityMedium}, {masked, "", SeverityMedium}},
	"content.jailbreak":                 {{blocked, "", SeverityMedium}, {flagged, "", SeverityMedium}, {warned, "", SeverityMedium}, {masked, "", SeverityMedium}},
	"content.policy_violation":          {{blocked, "", SeverityMedium}, {masked, "", SeverityMedium}, {flagged, "", SeverityMedium}, {warned, "", SeverityMedium}},
	"content.pii":                       {{masked, "", SeverityLow}, {blocked, "", SeverityMedium}, {flagged, "", SeverityLow}, {warned, "", SeverityLow}},
	"content.secret":                    {{blocked, "", SeverityHigh}, {masked, "", SeverityHigh}, {flagged, "", SeverityHigh}, {warned, "", SeverityHigh}},
	"content.exfil_url":                 {{flagged, "", SeverityMedium}, {blocked, "", SeverityHigh}, {warned, "", SeverityMedium}, {masked, "", SeverityMedium}},
	"content.provider_refusal":          {{blocked, "", SeverityLow}},
	"content.output_contract_violation": {{rejected, "", SeverityLow}},
	"content.guardrail_unavailable":     {{errorOpen, "", SeverityHigh}, {errorClosed, "", SeverityMedium}},
	"tool.approval_rejected":            {{rejected, "", SeverityLow}},
	"tool.untrusted_read_then_act":      {{approvalRequired, "", SeverityMedium}},
	"tool.denied":                       {{blocked, "", SeverityMedium}, {rejected, "", SeverityMedium}},
	"tool.definition_changed":           {{blocked, "", SeverityHigh}, {flagged, "", SeverityHigh}},
	"tool.failure_streak":               {{blocked, "", SeverityLow}, {suspended, "", SeverityLow}},
	"access.authn_failed":               {{rejected, "", SeverityLow}},
	"access.authn_throttled":            {{throttled, "", SeverityMedium}},
	"access.authz_denied":               {{rejected, "", SeverityLow}},
	"access.escalation_refused": {
		{rejected, "role_self_escalation", SeverityHigh},
		{rejected, "role_permission_reserved", SeverityHigh},
		{rejected, "role_self_assignment", SeverityHigh},
		{rejected, otherValue, SeverityMedium},
	},
	"access.evidence_read":      {{observed, "", SeverityLow}},
	"access.cross_tenant":       {{rejected, "", SeverityMedium}},
	"access.credential_denied":  {{rejected, "", SeverityMedium}},
	"access.delegation_refused": {{rejected, "", SeverityMedium}},
	"resource.rate_limited":     {{throttled, "", SeverityInfo}, {rejected, "", SeverityInfo}},
	"resource.budget_exceeded":  {{blocked, "", SeverityLow}},
	"resource.cap_reached":      {{blocked, "", SeverityLow}},
	"resource.breaker_tripped":  {{suspended, "", SeverityHigh}},
	// Taxonomy 1.11.0 (E3.7c, #2379): a start is high but for the
	// scheduled self-test; an end (observed) never pages.
	"resource.suspended": {
		{suspended, otherValue, SeverityHigh}, {suspended, "self_test", SeverityInfo},
		{observed, otherValue, SeverityInfo},
	},
	// Taxonomy 1.20.0 (E5.14a #2416, E5.14b #2676): a start is medium (the
	// causing signal already paged); an end never pages.
	"resource.user_restricted": {
		{throttled, "", SeverityMedium}, {approvalRequired, "", SeverityMedium}, {observed, "", SeverityInfo},
	},
	"egress.host_refused":            {{blocked, "", SeverityMedium}},
	"egress.volume_limit":            {{blocked, "", SeverityMedium}},
	"egress.token_invalid":           {{rejected, "", SeverityHigh}},
	"sandbox.violation":              {{blocked, "", SeverityHigh}},
	"sandbox.resource_kill":          {{blocked, "", SeverityInfo}},
	"device.computer_use_denied":     {{blocked, "", SeverityLow}, {rejected, "", SeverityLow}},
	"device.secure_field_refused":    {{blocked, "", SeverityMedium}, {rejected, "", SeverityMedium}},
	"device.browser_action_rejected": {{blocked, "", SeverityLow}, {rejected, "", SeverityLow}},
	"device.local_tool_rejected":     {{blocked, "", SeverityLow}, {rejected, "", SeverityLow}},
	"device.csp_violation":           {{blocked, "", SeverityLow}, {observed, "", SeverityLow}},
	"platform.control_disabled": {
		{observed, ChangeBreakGlassApprovalOff, SeverityCritical},
		{observed, otherValue, SeverityHigh},
	},
	"platform.sink_changed":                {{observed, "", SeverityHigh}},
	"platform.sink_test":                   {{observed, "", SeverityInfo}},
	"platform.inspection_disabled":         {{observed, "", SeverityMedium}},
	"platform.chain_broken":                {{observed, "", SeverityCritical}},
	"platform.export_degraded":             {{observed, "", SeverityHigh}},
	"platform.signal_dropped":              {{observed, "", SeverityHigh}},
	"platform.kill_switch_selftest_failed": {{observed, "", SeverityHigh}},
	// ADR-0059 decision 8 (R1.6, #2510): one row per rating value.
	"access.admin_role_changed": {
		{observed, "default", SeverityMedium}, {observed, "raised", SeverityHigh}, {observed, "break_glass", SeverityCritical},
	},
	"access.admin_membership_granted": {
		{observed, "default", SeverityMedium}, {observed, "raised", SeverityHigh}, {observed, "break_glass", SeverityCritical},
	},
	"platform.llm_route_changed": {{observed, "default", SeverityHigh}, {observed, "break_glass", SeverityCritical}},
	// ADR-0059 decision 8 (R2.4, #2518).
	"access.break_glass_activated":      {{observed, "default", SeverityCritical}},
	"access.break_glass_refused":        {{observed, "default", SeverityHigh}},
	"access.break_glass_review_overdue": {{observed, "default", SeverityHigh}, {observed, "terminal", SeverityCritical}},
	"access.admin_local_signin":         {{observed, "default", SeverityHigh}},
	// ADR-0064 F.4, taxonomy 1.22.0.
	"access.agent_admin_client_authorized": {
		{observed, "read", SeverityMedium}, {observed, "write", SeverityHigh}, {observed, "personal_data", SeverityHigh},
	},
	"access.agent_admin_refused":               {{blocked, otherValue, SeverityInfo}},
	"access.agent_admin_critical_applied":      {{observed, "", SeverityHigh}},
	"access.agent_admin_confirmation_declined": {{blocked, "", SeverityInfo}},
	"derived.agent_admin_refusal_burst":        {{observed, "", SeverityMedium}},
	// ADR-0059 R1.11 (#2578): the derived rule type.
	"derived.admin_membership_spread": {{observed, "", SeverityHigh}},
	"derived.repeated_prompt_attack":  {{observed, "", SeverityHigh}},
	"derived.injection_source":        {{observed, "", SeverityHigh}},
	"derived.injection_author":        {{observed, "", SeverityHigh}},
	// ADR-0058 E9.11b (#2703), taxonomy 1.17.0.
	"derived.local_injection": {{observed, "", SeverityMedium}},
	"derived.authn_burst":     {{observed, "", SeverityHigh}},
	"derived.authn_spray":     {{observed, "", SeverityHigh}},
	"derived.authz_probe":     {{observed, "", SeverityHigh}},
	// ADR-0058 E5.13b (#2674), taxonomy 1.14.0.
	"derived.egress_probe":        {{observed, "", SeverityHigh}},
	"derived.guardrail_fail_open": {{observed, "", SeverityHigh}},
	"derived.secret_exposure":     {{observed, "", SeverityHigh}},
}

func TestEveryTypeHasADefaultSeverity(t *testing.T) {
	for _, typ := range Builtin().Types() {
		if len(typ.Severity) == 0 {
			t.Errorf("%s has no default severity", typ.Name)
		}
		for _, d := range typ.Dispositions {
			if _, err := typ.DefaultSeverity(d, "x"); err != nil && (typ.Attribute == nil || len(typ.Attribute.Values) == 0) {
				t.Errorf("%s %s: %v", typ.Name, d, err)
			}
		}
	}
	// The registration refuses a type without one, so it cannot ship.
	err := NewRegistry().Register(Type{Name: "test.no_severity", Title: "t", Dispositions: []Disposition{blocked}})
	if !errors.Is(err, ErrInvalidType) {
		t.Fatalf("a type with no default severity was registered: %v", err)
	}
}

func TestSeverityTableCoversEveryRowOfEveryType(t *testing.T) {
	r := Builtin()
	for _, typ := range r.Types() {
		want, ok := wantSeverity[typ.Name]
		if !ok {
			t.Errorf("%s has no expected severity rows in this test", typ.Name)
			continue
		}
		// Every disposition the type can have has an expected row.
		for _, d := range typ.Dispositions {
			if !slices.ContainsFunc(want, func(w sev) bool { return w.d == d }) {
				t.Errorf("%s: no expected row for its disposition %q", typ.Name, d)
			}
		}
		// Every registry row is expected (none untested).
		for _, row := range typ.Severity {
			v := row.Value
			if typ.Attribute != nil && v == AnyValue {
				v = otherValue
			}
			if !slices.ContainsFunc(want, func(w sev) bool { return w.d == row.Disposition && w.v == v && w.s == row.Severity }) {
				t.Errorf("%s: registry row %s/%q=%s is not the expected one", typ.Name, row.Disposition, row.Value, row.Severity)
			}
		}
		for _, w := range want {
			value := w.v
			if w.v == otherValue {
				value = "some_other_code"
				// A closed set: a value of the set with no row of its own.
				if typ.Attribute != nil && len(typ.Attribute.Values) > 0 {
					for _, v := range typ.Attribute.Values {
						if !slices.ContainsFunc(typ.Severity, func(row SeverityRow) bool { return row.Disposition == w.d && row.Value == v }) {
							value = v
							break
						}
					}
				}
			}
			got, err := r.DefaultSeverity(typ.Name, w.d, value)
			if err != nil {
				t.Errorf("%s %s/%q: %v", typ.Name, w.d, w.v, err)
				continue
			}
			if got != w.s {
				t.Errorf("%s %s/%q: severity %s, want %s", typ.Name, w.d, w.v, got, w.s)
			}
		}
	}
	for name := range wantSeverity {
		if !r.Known(name) {
			t.Errorf("expected rows for %s, which is not registered", name)
		}
	}
}

func TestRegistrationRefusesAnUncoveredDisposition(t *testing.T) {
	cases := map[string]Type{
		"disposition without a row": {
			Name: "test.uncovered", Title: "t", Dispositions: []Disposition{blocked, flagged},
			Severity: []SeverityRow{{Disposition: blocked, Severity: SeverityHigh}},
		},
		"closed attribute value without a row": {
			Name: "test.rating", Title: "t", Dispositions: []Disposition{observed},
			Attribute: &Attribute{Name: "rating", Values: []string{"default", "raised"}},
			Severity:  []SeverityRow{{Disposition: observed, Value: "default", Severity: SeverityMedium}},
		},
		"open attribute without a fallback row": {
			Name: "test.codes", Title: "t", Dispositions: []Disposition{rejected},
			Attribute: &Attribute{Name: "refusal_code"},
			Severity:  []SeverityRow{{Disposition: rejected, Value: "a", Severity: SeverityHigh}},
		},
		"row for a disposition the type cannot have": {
			Name: "test.extra", Title: "t", Dispositions: []Disposition{blocked},
			Severity: []SeverityRow{{Disposition: blocked, Severity: SeverityHigh}, {Disposition: flagged, Severity: SeverityLow}},
		},
		"unknown severity": {
			Name: "test.sev", Title: "t", Dispositions: []Disposition{blocked},
			Severity: []SeverityRow{{Disposition: blocked, Severity: "urgent"}},
		},
		"unknown disposition": {
			Name: "test.disp", Title: "t", Dispositions: []Disposition{"frobnicated"},
			Severity: []SeverityRow{{Disposition: "frobnicated", Severity: SeverityHigh}},
		},
		"no title": {
			Name: "test.title", Dispositions: []Disposition{blocked},
			Severity: uniform(SeverityLow, blocked),
		},
		"window too long": {
			Name: "test.window", Title: "t", Dispositions: []Disposition{blocked},
			Severity: uniform(SeverityLow, blocked), Window: 30 * 24 * time.Hour,
		},
		"unknown window key": {
			Name: "test.key", Title: "t", Dispositions: []Disposition{blocked},
			Severity: uniform(SeverityLow, blocked), Key: "client",
		},
	}
	for name, typ := range cases {
		t.Run(name, func(t *testing.T) {
			r := NewRegistry()
			if err := r.Register(typ); !errors.Is(err, ErrInvalidType) {
				t.Fatalf("registered: %v", err)
			}
			if r.Known(typ.Name) {
				t.Fatal("a refused type is known")
			}
		})
	}
}

func TestEveryDetectorHasADeclaredConfidence(t *testing.T) {
	for _, d := range Builtin().Detectors() {
		if !d.Confidence.Valid() {
			t.Errorf("detector %s/%s has no declared confidence", d.Component, d.Name)
		}
	}
	r := NewRegistry()
	if err := r.RegisterDetector("gateway-guardrail", "pattern", ""); !errors.Is(err, ErrInvalidType) {
		t.Fatalf("a detector without a confidence was registered: %v", err)
	}
	if _, ok := r.Confidence("gateway-guardrail", "pattern"); ok {
		t.Fatal("a refused detector has a confidence")
	}
	if err := r.RegisterDetector("gateway-guardrail", "secret-format", ConfidenceHigh); err != nil {
		t.Fatal(err)
	}
	if c, ok := r.Confidence("gateway-guardrail", "secret-format"); !ok || c != ConfidenceHigh {
		t.Fatalf("confidence %q %v", c, ok)
	}
	if err := r.RegisterDetector("gateway-guardrail", "secret-format", ConfidenceLow); err == nil {
		t.Fatal("a detector was declared twice")
	}
}

func TestFloorTypes(t *testing.T) {
	r := Builtin()
	var floor []string
	for _, typ := range r.Types() {
		isFloor, err := r.Floor(typ.Name)
		if err != nil {
			t.Fatal(err)
		}
		if isFloor {
			floor = append(floor, typ.Name)
		}
	}
	// The list of ADR-0058 decision 2: every platform.* type except
	// platform.sink_test, the three access.break_glass_* types of
	// ADR-0059 R2.4 (#2518) and access.agent_admin_critical_applied of
	// ADR-0064 (F.4).
	want := []string{
		"access.agent_admin_critical_applied",
		"access.break_glass_activated", "access.break_glass_refused", "access.break_glass_review_overdue",
		"platform.chain_broken", "platform.control_disabled", "platform.export_degraded",
		"platform.inspection_disabled", "platform.kill_switch_selftest_failed", "platform.llm_route_changed", "platform.signal_dropped",
		"platform.sink_changed",
	}
	if !slices.Equal(floor, want) {
		t.Fatalf("floor types %v, want %v", floor, want)
	}
	for _, typ := range r.Types() {
		if strings.HasPrefix(typ.Name, "platform.") && typ.Name != "platform.sink_test" && !IsFloorType(typ.Name) {
			t.Errorf("%s is a platform type and not a floor type", typ.Name)
		}
	}
	if IsFloorType("platform.sink_test") {
		t.Fatal("platform.sink_test is a floor type")
	}
	for _, name := range []string{"access.break_glass_activated", "access.break_glass_refused", "access.break_glass_review_overdue", "platform.llm_route_changed"} {
		if !IsFloorType(name) {
			t.Errorf("%s is not a floor type", name)
		}
	}
	for _, name := range []string{"access.admin_local_signin", "access.admin_role_changed", "access.authn_failed", "derived.authz_probe"} {
		if IsFloorType(name) {
			t.Errorf("%s is a floor type", name)
		}
	}
}

func TestTypeNamesArePatternedUniqueAndNeverRemoved(t *testing.T) {
	r := Builtin()
	registered := map[string]Type{}
	for _, typ := range r.Types() {
		if !typeNamePattern.MatchString(typ.Name) || len(typ.Name) > maxTypeName {
			t.Errorf("%q does not match the signal.type pattern", typ.Name)
		}
		if typ.Category() != strings.Split(typ.Name, ".")[0] || typ.Category() == "" {
			t.Errorf("%s: category %q", typ.Name, typ.Category())
		}
		registered[typ.Name] = typ
	}
	seen := map[string]bool{}
	for _, name := range slices.Concat(recordedTypes) {
		if seen[name] {
			t.Errorf("%s is recorded twice", name)
		}
		seen[name] = true
		typ, ok := registered[name]
		if !ok {
			t.Errorf("%s was removed from the registry; a type is retired, never removed", name)
			continue
		}
		if typ.Retired != slices.Contains(retiredTypes, name) {
			t.Errorf("%s: retired flag %v disagrees with retiredTypes", name, typ.Retired)
		}
	}
	for _, name := range retiredTypes {
		if !seen[name] {
			t.Errorf("retired type %s is not recorded", name)
		}
	}
	for name := range registered {
		if !seen[name] {
			t.Errorf("%s is registered but not recorded in recordedTypes", name)
		}
	}
	// Two equal names cannot be registered.
	r2 := NewRegistry()
	typ := one("test.twice", "t", SeverityLow, blocked)
	if err := r2.Register(typ); err != nil {
		t.Fatal(err)
	}
	if err := r2.Register(typ); !errors.Is(err, ErrInvalidType) {
		t.Fatalf("a type was registered twice: %v", err)
	}
	for _, bad := range []string{"", "content", "Content.pii", "content.PII", "content..pii", "content.pii-x", "1content.pii", strings.Repeat("a", 60) + "." + strings.Repeat("b", 68)} {
		if err := NewRegistry().Register(one(bad, "t", SeverityLow, blocked)); !errors.Is(err, ErrInvalidType) {
			t.Errorf("%q was registered: %v", bad, err)
		}
	}
}

func TestAOneDayPerPersonWindowIsRegistrable(t *testing.T) {
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	// The shape access.admin_local_signin needs (ADR-0059 R2.4): one signal
	// per person per day, severity by the rating attribute.
	fixture := Type{
		Name: "test.local_signin_fixture", Title: "Fixture: local sign-in",
		Dispositions: []Disposition{observed},
		Attribute:    &Attribute{Name: "rating", Values: []string{"default", "break_glass"}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: "default", Severity: SeverityHigh},
			{Disposition: observed, Value: "break_glass", Severity: SeverityCritical},
		},
		Window: 24 * time.Hour, Key: KeySubject,
	}
	if err := r.Register(fixture); err != nil {
		t.Fatalf("register the fixture: %v", err)
	}
	window, key, err := r.WindowFor(fixture.Name)
	if err != nil || window != 24*time.Hour || key != KeySubject {
		t.Fatalf("window %s key %q err %v", window, key, err)
	}
	if s, err := r.DefaultSeverity(fixture.Name, observed, "break_glass"); err != nil || s != SeverityCritical {
		t.Fatalf("break_glass rating: %s %v", s, err)
	}
	if _, err := r.DefaultSeverity(fixture.Name, observed, "terminal"); !errors.Is(err, ErrUnknownValue) {
		t.Fatalf("a rating outside the closed set has a severity: %v", err)
	}
	if _, err := r.DefaultSeverity(fixture.Name, blocked, "default"); !errors.Is(err, ErrUnknownDisposition) {
		t.Fatalf("a disposition the type cannot have has a severity: %v", err)
	}
	// Every builtin type keeps the 60 second dedup-key default, except
	// access.admin_local_signin: one per person per day (ADR-0059 R2.4), and
	// platform.chain_broken: one per hour on the dedup key while the
	// scheduled verifier raises a break on every pass (E3.12, issue 2386).
	for _, typ := range Builtin().Types() {
		if typ.Name == TypeAdminLocalSignin {
			if typ.EffectiveWindow() != 24*time.Hour || typ.EffectiveKey() != KeySubject || typ.NoCoalesce {
				t.Errorf("%s: window %s key %s no-coalesce %v", typ.Name, typ.EffectiveWindow(), typ.EffectiveKey(), typ.NoCoalesce)
			}
			continue
		}
		if typ.Name == TypeChainBroken {
			if typ.EffectiveWindow() != ChainBrokenWindow || typ.EffectiveKey() != KeyDedup || typ.NoCoalesce {
				t.Errorf("%s: window %s key %s no-coalesce %v", typ.Name, typ.EffectiveWindow(), typ.EffectiveKey(), typ.NoCoalesce)
			}
			continue
		}
		if typ.EffectiveWindow() != DefaultWindow || typ.EffectiveKey() != KeyDedup {
			t.Errorf("%s: window %s key %s", typ.Name, typ.EffectiveWindow(), typ.EffectiveKey())
		}
	}
	// The fixture did not leak into the platform registry.
	if Builtin().Known(fixture.Name) {
		t.Fatal("the fixture is in the builtin registry")
	}
}

func TestLookupAnswersUnknowns(t *testing.T) {
	r := Builtin()
	if r.Known("content.not_a_type") {
		t.Fatal("an unknown type is known")
	}
	if _, err := r.DefaultSeverity("content.not_a_type", blocked, ""); !errors.Is(err, ErrUnknownType) {
		t.Fatalf("unknown type: %v", err)
	}
	if _, _, err := r.WindowFor("content.not_a_type"); !errors.Is(err, ErrUnknownType) {
		t.Fatalf("unknown type window: %v", err)
	}
	if _, err := r.Floor("content.not_a_type"); !errors.Is(err, ErrUnknownType) {
		t.Fatalf("unknown type floor: %v", err)
	}
	if _, err := r.DefaultSeverity("content.provider_refusal", flagged, ""); !errors.Is(err, ErrUnknownDisposition) {
		t.Fatalf("unknown disposition: %v", err)
	}
	// A returned type is a copy: changing it does not change the registry.
	typ, _ := r.Lookup("content.pii")
	typ.Severity[0].Severity = SeverityCritical
	if s, _ := r.DefaultSeverity("content.pii", masked, ""); s != SeverityLow {
		t.Fatalf("the registry changed through a lookup: %s", s)
	}
}

func TestNoCoalesceTypesSetNoWindow(t *testing.T) {
	base := Type{Name: "test.no_window", Title: "t", Dispositions: []Disposition{observed},
		Severity: uniform(SeverityLow, observed), NoCoalesce: true}
	if err := NewRegistry().Register(base); err != nil {
		t.Fatalf("a type that never coalesces was refused: %v", err)
	}
	withWindow := base
	withWindow.Window = time.Minute
	withKey := base
	withKey.Key = KeySubject
	for name, typ := range map[string]Type{"window": withWindow, "key": withKey} {
		if err := NewRegistry().Register(typ); !errors.Is(err, ErrInvalidType) {
			t.Errorf("a type that never coalesces with a %s was registered: %v", name, err)
		}
	}
	for _, name := range []string{TypeAdminRoleChanged, TypeAdminMembershipGranted, TypeLLMRouteChanged} {
		if typ, _ := Builtin().Lookup(name); !typ.NoCoalesce {
			t.Errorf("%s coalesces", name)
		}
	}
}

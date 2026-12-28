package securitysignal

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const testElevationID = "0193a3f1-0000-7000-8000-0000000000e1"

func elevationEvent(action securityaudit.ElevationAction, change securityaudit.ElevationChange, reasons ...string) securityaudit.SecurityEvent {
	change.Action = action
	if change.Source == "" {
		change.Source = securityaudit.ElevationSourceConsole
	}
	e := securityaudit.NewAdminElevation(securityaudit.AdminElevation{ActorUserID: change.UserID, Change: change})
	e.Reasons = append(e.Reasons, reasons...)
	e.ID, e.Time = testAuditEventID, time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	return e
}

func sealedRefusalEvent(cause, client, credential string) securityaudit.SecurityEvent {
	e := securityaudit.SecurityEvent{
		ID: testAuditEventID, Time: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		Type: securityaudit.TypeDecision, Action: SealedSignInRefusedAction, Effect: securityaudit.EffectDeny,
		Reasons:      []string{"cause:" + cause, "client:" + client},
		ResourceType: "sealed_credential", ResourceID: credential,
	}
	return e
}

func severityOf(t *testing.T, in Input) Severity {
	t.Helper()
	s, err := Builtin().DefaultSeverity(in.Type, in.Disposition, in.AttributeValue)
	if err != nil {
		t.Fatalf("%s %s: %v", in.Type, in.AttributeValue, err)
	}
	return s
}

func TestDeriveBreakGlassSignals(t *testing.T) {
	started := func(path string) securityaudit.SecurityEvent {
		return elevationEvent(securityaudit.ElevationStarted, securityaudit.ElevationChange{
			ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Level: "super_admin", Path: path, ReasonCode: "incident",
		})
	}
	cases := []struct {
		name     string
		event    securityaudit.SecurityEvent
		typ      string
		rating   string
		severity Severity
		labels   []string
		absent   []string
	}{
		{"approved activation", started("approved"), TypeBreakGlassActivated, RatingDefault, SeverityCritical,
			[]string{LabelElevation + testElevationID, LabelPath + "approved", LabelLevel + "super_admin"}, []string{LabelApprover + "none"}},
		{"self activation: approval off, no approver", started("self"), TypeBreakGlassActivated, RatingDefault, SeverityCritical,
			[]string{LabelPath + "self", LabelApprover + "none"}, nil},
		{"sealed activation", started("sealed"), TypeBreakGlassActivated, RatingDefault, SeverityCritical,
			[]string{LabelPath + "sealed", LabelApprover + "none"}, nil},
		{"denied request", elevationEvent(securityaudit.ElevationDenied, securityaudit.ElevationChange{
			ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Level: "admin", Path: "approved",
		}, "denial_reason:not_justified"), TypeBreakGlassRefused, RatingDefault, SeverityHigh,
			[]string{LabelCause + CauseDenied, LabelDenialReason + "not_justified", LabelElevation + testElevationID}, nil},
		{"move to unreviewed_no_reviewer", elevationEvent(securityaudit.ElevationUnreviewed, securityaudit.ElevationChange{
			ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Level: "admin", Path: "self", Source: securityaudit.ElevationSourceSystem,
		}), TypeBreakGlassReviewOverdue, RatingTerminal, SeverityCritical,
			[]string{LabelRating + RatingTerminal, LabelElevation + testElevationID, LabelSource + "system"}, nil},
		{"Form sign-in of an administrator", elevationEvent(securityaudit.ElevationLocalAdminSignin, securityaudit.ElevationChange{
			UserID: objectids.UserIDFromTestNumber(9),
		}), TypeAdminLocalSignin, RatingDefault, SeverityHigh, []string{LabelRating + RatingDefault}, nil},
		{"refused sealed sign-in", sealedRefusalEvent("verifier_mismatch", strings.Repeat("a", 32), testElevationID),
			TypeBreakGlassRefused, RatingDefault, SeverityHigh,
			[]string{LabelCause + "verifier_mismatch", LabelCredential + testElevationID}, nil},
		{"approval switched off", accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessBreakGlassApproval, Fields: []string{"approval_required"},
			Before: []string{"approval_required"}, ReasonCode: ReasonApprovalOffRequested,
		}), TypeControlDisabled, ChangeBreakGlassApprovalOff, SeverityCritical,
			[]string{LabelKind + "break_glass_approval", LabelChange + ChangeBreakGlassApprovalOff}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := DeriveSignal(tc.event)
			if !ok {
				t.Fatal("no signal")
			}
			if in.Type != tc.typ || in.AttributeValue != tc.rating || in.Disposition != DispositionObserved || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) {
				t.Fatalf("signal %+v", in)
			}
			if s := severityOf(t, in); s != tc.severity {
				t.Fatalf("severity %s, want %s", s, tc.severity)
			}
			want := append([]string{LabelAuditEvent + testAuditEventID}, tc.labels...)
			for _, label := range want {
				if !slices.Contains(in.Labels, label) {
					t.Errorf("labels %v lack %s", in.Labels, label)
				}
			}
			for _, label := range tc.absent {
				if slices.Contains(in.Labels, label) {
					t.Errorf("labels %v carry %s", in.Labels, label)
				}
			}
			for _, label := range in.Labels {
				if v, ok := Name(label); !ok || v != label {
					t.Errorf("label %q fails the label grammar", label)
				}
			}
		})
	}
}

// The signals carry ids and codes only: the reason code of an elevation is
// never copied, and a refused sign-in names no person and carries the keyed
// client digest only as its client key.
func TestBreakGlassSignalsCarryNoCallerText(t *testing.T) {
	in, _ := DeriveSignal(elevationEvent(securityaudit.ElevationStarted, securityaudit.ElevationChange{
		ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Level: "admin", Path: "self", ReasonCode: "incident",
	}))
	for _, label := range in.Labels {
		if strings.Contains(label, "incident") {
			t.Errorf("label %q copies the reason code", label)
		}
	}
	client := strings.Repeat("b", 32)
	in, _ = DeriveSignal(sealedRefusalEvent("malformed", client, ""))
	if in.Actor.Type != "unknown" || !in.Actor.UserID.IsZero() || in.ClientKey != client || in.AccountIdentifier != "" {
		t.Fatalf("refused sign-in %+v", in)
	}
	for _, label := range in.Labels {
		if strings.Contains(label, client) || strings.HasPrefix(label, LabelCredential) {
			t.Errorf("label %q", label)
		}
	}
}

// A refusal without its client digest is still raised (a floor type), under
// the fixed unknown client key; a resource id that is not a credential id is
// never copied into a label.
func TestARefusalWithoutAClientDigestIsStillRaised(t *testing.T) {
	in, ok := DeriveSignal(sealedRefusalEvent("malformed", "", "not-a-credential id"))
	if !ok || in.Type != TypeBreakGlassRefused || in.ClientKey != UnknownClientKey {
		t.Fatalf("signal %+v %v", in, ok)
	}
	for _, label := range in.Labels {
		if strings.HasPrefix(label, LabelCredential) {
			t.Errorf("label %q copies a resource id that is not a credential id", label)
		}
	}
}

// approver:none is claimed for the self and sealed paths only, never for an
// empty or unknown path.
func TestApproverNoneOnlyForThePathsWithoutAnApprover(t *testing.T) {
	for path, want := range map[string]bool{"approved": false, "self": true, "sealed": true, "": false, "future": false} {
		in, _ := DeriveSignal(elevationEvent(securityaudit.ElevationStarted, securityaudit.ElevationChange{
			ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Path: path,
		}))
		if got := slices.Contains(in.Labels, LabelApprover+"none"); got != want {
			t.Errorf("path %q: approver:none %v, want %v", path, got, want)
		}
	}
}

func TestDeriveBreakGlassSignalGivesNone(t *testing.T) {
	for name, e := range map[string]securityaudit.SecurityEvent{
		"requested": elevationEvent(securityaudit.ElevationRequested, securityaudit.ElevationChange{ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9)}),
		"approved":  elevationEvent(securityaudit.ElevationApproved, securityaudit.ElevationChange{ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9)}),
		"ended":     elevationEvent(securityaudit.ElevationEnded, securityaudit.ElevationChange{ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), EndReason: "holder"}),
		"credential used (the started event raises the activation)": elevationEvent(securityaudit.ElevationCredentialUsed,
			securityaudit.ElevationChange{UserID: objectids.UserIDFromTestNumber(9), CredentialID: testElevationID, Path: "sealed"}),
		"another decision": {Type: securityaudit.TypeDecision, Action: "authz.check", Effect: securityaudit.EffectDeny,
			Reasons: []string{"client:" + strings.Repeat("a", 32)}},
		"a Form sign-in that names nobody": elevationEvent(securityaudit.ElevationLocalAdminSignin, securityaudit.ElevationChange{}),
		"approval restored": accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessBreakGlassApproval, After: []string{"approval_required"}, ReasonCode: "approval_on_restored"}),
		"form admin refusal off": accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessBreakGlassFormAdmin, ReasonCode: "form_admin_refusal_off"}),
	} {
		if in, ok := DeriveSignal(e); ok {
			t.Errorf("%s gave %+v", name, in)
		}
	}
}

// Only a refused sealed sign-in among the decision events opens the
// observer's savepoint.
func TestObservesOnlyTheRefusedSealedSignInAmongDecisions(t *testing.T) {
	if !observes(sealedRefusalEvent("used", strings.Repeat("a", 32), "")) {
		t.Fatal("a refused sealed sign-in is not observed")
	}
	if observes(securityaudit.SecurityEvent{Type: securityaudit.TypeDecision, Action: "authz.check"}) {
		t.Fatal("another decision is observed")
	}
	if !observes(elevationEvent(securityaudit.ElevationStarted, securityaudit.ElevationChange{ElevationID: testElevationID})) {
		t.Fatal("an elevation event is not observed")
	}
}

func TestBreakGlassSignalIDsAreStable(t *testing.T) {
	e := elevationEvent(securityaudit.ElevationStarted, securityaudit.ElevationChange{ElevationID: testElevationID, UserID: objectids.UserIDFromTestNumber(9), Path: "self"})
	a, _ := DeriveSignal(e)
	b, _ := DeriveSignal(e)
	if a.EventID != b.EventID || a.EventID == testAuditEventID {
		t.Fatalf("ids %s %s", a.EventID, b.EventID)
	}
	e.ID = "0193a3f1-7c2e-7b6a-9d10-3c4e5f6a7b8d"
	if c, _ := DeriveSignal(e); c.EventID == a.EventID {
		t.Fatal("two audit events gave one signal id")
	}
}

// The daily raise: one id per elevation per UTC day, so a replay of the day
// is stored once and the next day's raise has its own row.
func TestReviewOverdueRaiseIDIsPerElevationPerDay(t *testing.T) {
	id := uuid.MustParse(testElevationID)
	at := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)
	raise := func(at time.Time) Input {
		return DeriveReviewOverdue(ReviewOverdue{ElevationID: id, UserID: objectids.UserIDFromTestNumber(9), Level: "admin", Path: "sealed", At: at})
	}
	first := raise(at)
	if first.Type != TypeBreakGlassReviewOverdue || first.AttributeValue != RatingDefault || severityOf(t, first) != SeverityHigh {
		t.Fatalf("raise %+v", first)
	}
	if !slices.Contains(first.Labels, LabelElevation+testElevationID) || !slices.Contains(first.Labels, LabelPath+"sealed") {
		t.Fatalf("labels %v", first.Labels)
	}
	if raise(at.Add(22*time.Hour)).EventID != first.EventID {
		t.Fatal("two raises on one UTC day have two ids")
	}
	if raise(at.Add(23*time.Hour)).EventID == first.EventID {
		t.Fatal("the next day's raise reuses the id")
	}
	other := DeriveReviewOverdue(ReviewOverdue{ElevationID: uuid.New(), UserID: objectids.UserIDFromTestNumber(9), At: at})
	if other.EventID == first.EventID {
		t.Fatal("two elevations share an id")
	}
}

func TestBreakGlassTypesAreFloorTypesAndWindowedAsDecided(t *testing.T) {
	r := Builtin()
	for _, name := range []string{TypeBreakGlassActivated, TypeBreakGlassRefused, TypeBreakGlassReviewOverdue} {
		if floor, err := r.Floor(name); err != nil || !floor {
			t.Errorf("%s is not a floor type: %v", name, err)
		}
	}
	if floor, _ := r.Floor(TypeAdminLocalSignin); floor {
		t.Error("access.admin_local_signin is a floor type")
	}
	for name, want := range map[string]struct {
		noCoalesce bool
		window     time.Duration
		key        WindowKey
	}{
		TypeBreakGlassActivated:     {true, DefaultWindow, KeyDedup},
		TypeBreakGlassReviewOverdue: {true, DefaultWindow, KeyDedup},
		TypeBreakGlassRefused:       {false, DefaultWindow, KeyDedup},
		TypeAdminLocalSignin:        {false, 24 * time.Hour, KeySubject},
	} {
		typ, _ := r.Lookup(name)
		if typ.NoCoalesce != want.noCoalesce || typ.EffectiveWindow() != want.window || typ.EffectiveKey() != want.key {
			t.Errorf("%s: no-coalesce %v window %s key %s", name, typ.NoCoalesce, typ.EffectiveWindow(), typ.EffectiveKey())
		}
		if typ.Attribute == nil || typ.Attribute.Name != RatingAttribute {
			t.Errorf("%s does not key its severity by rating", name)
		}
	}
	// The three R1.6 types carry break_glass at critical (#2510).
	for _, name := range []string{TypeAdminRoleChanged, TypeAdminMembershipGranted, TypeLLMRouteChanged} {
		if s, err := r.DefaultSeverity(name, DispositionObserved, RatingBreakGlass); err != nil || s != SeverityCritical {
			t.Errorf("%s break_glass: %s %v", name, s, err)
		}
	}
}

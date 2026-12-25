package securitysignal

import (
	"bytes"
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const testAuditEventID = "0193a3f1-7c2e-7b6a-9d10-3c4e5f6a7b8c"

func accessEvent(subjectType, subjectID string, project int64, c securityaudit.AccessChange) securityaudit.SecurityEvent {
	e := securityaudit.NewAdminAccessChanged(securityaudit.AdminAccessChanged{
		ActorUserID: objectids.UserIDFromTestNumber(7), SubjectType: subjectType, SubjectID: subjectID, TenantProjectID: objectids.ProjectIDFromTestNumber(uint64(project)), Change: c,
	})
	e.ID, e.Time = testAuditEventID, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	return e
}

func TestDeriveAdminAccessSignalRatesFromTheEventFacts(t *testing.T) {
	member := &securityaudit.MembershipFacts{}
	cases := []struct {
		name    string
		event   securityaudit.SecurityEvent
		typ     string
		rating  string
		project int64
	}{
		{"custom role assigned", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", After: []string{"helpdesk"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"admin assigned", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"helpdesk"}, After: []string{"admin", "helpdesk"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"super_admin removed", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"super_admin"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"admin unchanged beside another change", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"admin"}, After: []string{"admin", "helpdesk"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"admin of the default mode is not an administrator role", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "default", Source: "console", After: []string{"admin"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"direct grant of admin", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
			Before: []string{"admin"}, After: []string{"admin"}, Fields: []string{"direct_grant:admin"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"locked role", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", After: []string{"llm_manager"}, LockedRoles: []string{"llm_manager"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"bootstrap", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "bootstrap", After: []string{"helpdesk"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"operator", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "operator", After: []string{"helpdesk"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"reidentify added to a custom role", accessEvent("role", "administration:investigators", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration", Before: []string{"a.view"}, After: []string{"a.view", PermissionReidentify}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"reidentify kept, another added", accessEvent("role", "administration:investigators", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration", Before: []string{PermissionReidentify}, After: []string{"a.view", PermissionReidentify}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"reidentify pushed to project roles", accessEvent("project_roles", "team:viewer", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectPermissionsPushed, Mode: "default", After: []string{PermissionReidentify}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"admin permissions edited", accessEvent("role", "administration:admin", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration", Before: []string{"a"}, After: []string{"a", "b"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"custom role created", accessEvent("role", "administration:helpdesk", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleCreated, Mode: "administration"}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"custom role deleted", accessEvent("role", "default:reviewers", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleDeleted, Mode: "default", Before: []string{"a"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"role renamed", accessEvent("role", "administration:support", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleRenamed, Mode: "administration", Before: []string{"helpdesk"}, After: []string{"support"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"role change under an elevation", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "provisional", After: []string{"helpdesk"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingBreakGlass, 0},
		{"review confirmation is rated by its other facts", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"helpdesk"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"review confirmation of admin", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"admin"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"membership by a non-member", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: member}),
			TypeAdminMembershipGranted, RatingDefault, 42},
		{"membership of an administration role holder", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{MemberHoldsAdminRole: true}}),
			TypeAdminMembershipGranted, RatingRaised, 42},
		{"bulk invite", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{Bulk: true}}),
			TypeAdminMembershipGranted, RatingRaised, 42},
		{"membership under an elevation", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, ElevationID: "e-1", Membership: &securityaudit.MembershipFacts{Bulk: true}}),
			TypeAdminMembershipGranted, RatingBreakGlass, 42},
		{"provider route", accessEvent("global_provider", "5", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"data.base_url"}}),
			TypeLLMRouteChanged, RatingDefault, 0},
		{"provider route under an elevation", accessEvent("global_provider", "5", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"deleted"}, ElevationID: "e-1"}),
			TypeLLMRouteChanged, RatingBreakGlass, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := DeriveAdminAccessSignal(tc.event)
			if !ok {
				t.Fatal("no signal")
			}
			if in.Type != tc.typ || in.AttributeValue != tc.rating || numberOfTestProject(in.ProjectID) != tc.project {
				t.Fatalf("got %s/%s/project %s, want %s/%s/project %d", in.Type, in.AttributeValue, in.ProjectID, tc.typ, tc.rating, tc.project)
			}
			if _, err := Builtin().DefaultSeverity(in.Type, in.Disposition, in.AttributeValue); err != nil {
				t.Fatalf("the derived signal has no severity: %v", err)
			}
			if err := checkInputShape(in); err != nil {
				t.Fatalf("the derived signal is refused by ingest: %v", err)
			}
			if !slices.Contains(in.Labels, LabelAuditEvent+testAuditEventID) || !slices.Contains(in.Labels, LabelRating+tc.rating) {
				t.Fatalf("labels %v do not name the audit event and the rating", in.Labels)
			}
			hasElevation := slices.Contains(in.Labels, LabelElevation+"e-1")
			if hasElevation != (tc.rating == RatingBreakGlass) {
				t.Fatalf("labels %v: elevation label %v for rating %s", in.Labels, hasElevation, tc.rating)
			}
			if in.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(7), Role: "subject"}) {
				t.Fatalf("actor %+v", in.Actor)
			}
			// A membership names the account that received it (#2578), by
			// user id for ingest to replace; no other type names one.
			wantRecipient := objectids.UserID{}
			if tc.typ == TypeAdminMembershipGranted {
				wantRecipient = objectids.UserIDFromTestNumber(9)
			}
			if in.TargetUserID != wantRecipient || in.Target != nil {
				t.Fatalf("target user %s target %+v, want user %s and no target", in.TargetUserID, in.Target, wantRecipient)
			}
		})
	}
}

func TestMembershipRecipientIsTheSubjectUserOnly(t *testing.T) {
	for _, tc := range []struct {
		subjectType, subjectID string
		want                   objectids.UserID
	}{
		{"user", "00000000-0000-0000-0000-000000000009", objectids.UserIDFromTestNumber(9)}, {"user", "9", objectids.UserID{}}, {"user", "00000000-0000-0000-0000-000000000000", objectids.UserID{}}, {"user", "alice@example.com", objectids.UserID{}}, {"group", "00000000-0000-0000-0000-000000000009", objectids.UserID{}},
	} {
		e := accessEvent(tc.subjectType, tc.subjectID, 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}})
		in, ok := DeriveAdminAccessSignal(e)
		if !ok || in.TargetUserID != tc.want || in.Target != nil {
			t.Errorf("subject %s:%s: target user %s target %+v, want %s", tc.subjectType, tc.subjectID, in.TargetUserID, in.Target, tc.want)
		}
		if err := checkInputShape(in); err != nil {
			t.Errorf("subject %s:%s: %v", tc.subjectType, tc.subjectID, err)
		}
	}
}

// TestAProducerNamesAPersonTargetByUserIDOnly: a person in Target (any
// value, a user id, an email or a made-up surrogate) is refused, as are both
// together; an agent target is not.
func TestAProducerNamesAPersonTargetByUserIDOnly(t *testing.T) {
	base := func() Input {
		return Input{
			EventID: uuid.NewString(), Time: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), ProjectID: objectids.ProjectIDFromTestNumber(uint64(4)),
			Actor: InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(7), Role: "subject"},
			Type:  TypeAdminMembershipGranted, Disposition: DispositionObserved, AttributeValue: RatingDefault,
		}
	}
	for name, mutate := range map[string]func(*Input){
		"user target by id":    func(in *Input) { in.Target = &Target{Type: "user", ID: "00000000-0000-0000-0000-000000000009"} },
		"user target by email": func(in *Input) { in.Target = &Target{Type: "user", ID: "alice@example.com"} },
		"principal target":     func(in *Input) { in.Target = &Target{Type: "principal", ID: testSurrogate} },
		"target user id and target": func(in *Input) {
			in.TargetUserID = objectids.UserIDFromTestNumber(9)
			in.Target = &Target{Type: "application", ID: "3"}
		},
	} {
		in := base()
		mutate(&in)
		if err := checkInputShape(in); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for name, mutate := range map[string]func(*Input){
		"target user id": func(in *Input) { in.TargetUserID = objectids.UserIDFromTestNumber(9) },
		"agent target":   func(in *Input) { in.Target = &Target{Type: "application", ID: "3"} },
	} {
		in := base()
		mutate(&in)
		if err := checkInputShape(in); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

func TestReviewConfirmationNamesTheReviewedElevation(t *testing.T) {
	in, _ := DeriveAdminAccessSignal(accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
		Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"helpdesk"}, ElevationID: "e-1"}))
	if !slices.Contains(in.Labels, LabelReviewedElevation+"e-1") || slices.Contains(in.Labels, LabelElevation+"e-1") {
		t.Fatalf("labels %v", in.Labels)
	}
}

func TestDeriveAdminAccessSignalGivesNone(t *testing.T) {
	cases := map[string]securityaudit.SecurityEvent{
		"membership written by a member": accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{ActorIsMember: true, Bulk: true}}),
		"membership removed": accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, Before: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}}),
		"membership narrowed": accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, Before: []string{"admin", "viewer"}, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}}),
		"token scopes":            accessEvent("token", "3", 0, securityaudit.AccessChange{Kind: securityaudit.AccessTokenScopes, After: []string{"admin"}}),
		"identity trust":          accessEvent("identity_provider", "okta", 0, securityaudit.AccessChange{Kind: securityaudit.AccessIdentityTrust, Fields: []string{"issuer"}}),
		"break-glass approval":    accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{Kind: securityaudit.AccessBreakGlassApproval, ReasonCode: "approval_off_requested"}),
		"session reauthenticated": accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{Kind: securityaudit.AccessSessionReauthenticated}),
		"form admin refusal":      accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{Kind: securityaudit.AccessBreakGlassFormAdmin}),
	}
	for name, e := range cases {
		if in, ok := DeriveAdminAccessSignal(e); ok {
			t.Errorf("%s gave %s", name, in.Type)
		}
	}
	other := securityaudit.SecurityEvent{Type: securityaudit.TypeGrantChanged, ID: testAuditEventID}
	if _, ok := DeriveAdminAccessSignal(other); ok {
		t.Error("grant.changed gave a signal: R1.6 derives from admin.access.changed only")
	}
}

func TestDerivedSignalIDIsStablePerAuditEventAndType(t *testing.T) {
	e := accessEvent("global_provider", "5", 0, securityaudit.AccessChange{Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"created"}})
	a, _ := DeriveAdminAccessSignal(e)
	b, _ := DeriveAdminAccessSignal(e)
	if a.EventID != b.EventID || a.EventID == testAuditEventID {
		t.Fatalf("event ids %s %s", a.EventID, b.EventID)
	}
	if _, err := uuid.Parse(a.EventID); err != nil {
		t.Fatal(err)
	}
	e.ID = "0193a3f1-7c2e-7b6a-9d10-3c4e5f6a7b8d"
	if c, _ := DeriveAdminAccessSignal(e); c.EventID == a.EventID {
		t.Fatal("two audit events gave one signal id")
	}
}

func TestAdminAccessActorWithoutAPerson(t *testing.T) {
	for source, want := range map[string]InputActor{
		"bootstrap": {Type: "system", ID: "bootstrap", Role: "subject"},
		"operator":  {Type: "system", ID: "operator", Role: "subject"},
		"scim":      {Type: "system", ID: "scim", Role: "subject"},
		"":          {Type: "unknown", Role: "subject"},
		// A change by a principal that is not a user is never attributed to
		// a system named after its source.
		"console":     {Type: "unknown", Role: "subject"},
		"api":         {Type: "unknown", Role: "subject"},
		"provisional": {Type: "unknown", Role: "subject"},
	} {
		e := securityaudit.NewAdminAccessChanged(securityaudit.AdminAccessChanged{
			SubjectType: "user", SubjectID: "00000000-0000-0000-0000-000000000009",
			Change: securityaudit.AccessChange{Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: source, After: []string{"helpdesk"}},
		})
		e.ID, e.Time = testAuditEventID, time.Now()
		in, ok := DeriveAdminAccessSignal(e)
		if !ok || in.Actor != want {
			t.Errorf("source %q: actor %+v", source, in.Actor)
		}
		if err := checkInputShape(in); err != nil {
			t.Errorf("source %q: %v", source, err)
		}
	}
}

func TestLLMRouteChangedHasNoRaisedRating(t *testing.T) {
	if _, err := Builtin().DefaultSeverity(TypeLLMRouteChanged, DispositionObserved, RatingRaised); err == nil {
		t.Fatal("platform.llm_route_changed accepted the rating raised")
	}
	if !IsFloorType(TypeLLMRouteChanged) || IsFloorType(TypeAdminRoleChanged) || IsFloorType(TypeAdminMembershipGranted) {
		t.Fatal("floor types: only the platform.* type of R1.6 is one")
	}
}

// Without a deployment key (until #2560) a dropped signal logs at Debug, not
// Warn: it is expected on every admin change.
func TestAMissingDeploymentKeyLogsAtDebug(t *testing.T) {
	for name, tc := range map[string]struct {
		keys KeySource
		want string
	}{
		"no key":        {nil, "level=DEBUG"},
		"other failure": {testKeys(), "level=WARN"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			ing := NewIngester(IngesterConfig{Keys: tc.keys, Logger: slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			e := accessEvent("global_provider", "5", 0, securityaudit.AccessChange{Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"created"}})
			if name == "other failure" {
				// With a key, a failure for any other reason (here a trace id
				// the ledger cannot store) is unexpected: Warn.
				e.CorrelationID = "bad\x00trace"
			}
			if err := ing.observeAppend(context.Background(), &recordingTx{}, e); err == nil {
				t.Fatal("the signal was not refused")
			}
			if got := out.String(); !strings.Contains(got, tc.want) || !strings.Contains(got, e.ID) {
				t.Fatalf("log %q, want %s naming the audit event", got, tc.want)
			}
		})
	}
}

// The role labels name the managed role of a role change and the roles a
// membership added: the OCSF entity and privileges of the class table
// (#2627).
func TestAdminAccessSignalNamesTheTouchedRoles(t *testing.T) {
	member := &securityaudit.MembershipFacts{}
	many := make([]string, 0, maxRoleLabels+3)
	for i := range maxRoleLabels + 3 {
		many = append(many, fmt.Sprintf("role%02d", i))
	}
	cases := []struct {
		name  string
		event securityaudit.SecurityEvent
		roles []string
	}{
		{"assignment: assigned, removed and direct grant", accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
			Before: []string{"auditor", "viewer"}, After: []string{"helpdesk", "viewer"}, Fields: []string{"direct_grant:viewer"}}),
			[]string{"auditor", "helpdesk", "viewer"}},
		{"permissions of a role", accessEvent("role", "administration:investigators", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration", Before: []string{"a"}, After: []string{"a", "b"}}),
			[]string{"investigators"}},
		{"renamed role by its new name", accessEvent("role", "administration:support", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleRenamed, Mode: "administration", Before: []string{"helpdesk"}, After: []string{"support"}}),
			[]string{"support"}},
		{"project permissions push", accessEvent("project_roles", "team:viewer", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectPermissionsPushed, Mode: "default", After: []string{"x"}}),
			[]string{"viewer"}},
		{"membership: the added roles only", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, Before: []string{"viewer"}, After: []string{"editor", "viewer"}, Membership: member}),
			[]string{"editor"}},
		{"bounded", accessEvent("user", "00000000-0000-0000-0000-000000000009", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: many, Membership: member}),
			many[:maxRoleLabels]},
		{"provider route names no role", accessEvent("global_provider", "5", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"data.base_url"}}),
			nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := DeriveAdminAccessSignal(tc.event)
			if !ok {
				t.Fatal("no signal")
			}
			var roles []string
			for _, label := range in.Labels {
				if role, ok := strings.CutPrefix(label, LabelRole); ok {
					roles = append(roles, role)
				}
			}
			if !slices.Equal(roles, tc.roles) {
				t.Fatalf("role labels %v, want %v", roles, tc.roles)
			}
			if len(in.Labels) > maxLabels {
				t.Fatalf("%d labels, ingest keeps %d", len(in.Labels), maxLabels)
			}
			if err := checkInputShape(in); err != nil {
				t.Fatalf("the derived signal is refused by ingest: %v", err)
			}
		})
	}
}

// With every other label a standing-access signal can carry, the role
// labels still fit inside the labels ingest keeps, and a name that fails the
// label grammar takes no place under the bound.
func TestRoleLabelsFitBesideEveryOtherLabel(t *testing.T) {
	roles := []string{"bad|pipe", "bad@at", "bad\nline"}
	for i := range maxRoleLabels + 2 {
		roles = append(roles, fmt.Sprintf("role%02d", i))
	}
	e := accessEvent("user", "00000000-0000-0000-0000-000000000009", 0, securityaudit.AccessChange{
		Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "provisional",
		After: roles, ElevationID: "e-1"})
	in, ok := DeriveAdminAccessSignal(e)
	if !ok {
		t.Fatal("no signal")
	}
	var named []string
	for _, label := range in.Labels {
		if role, ok := strings.CutPrefix(label, LabelRole); ok {
			named = append(named, role)
		}
	}
	if len(named) != maxRoleLabels || named[0] != "role00" || slices.ContainsFunc(named, func(r string) bool { return strings.HasPrefix(r, "bad") }) {
		t.Fatalf("role labels %v", named)
	}
	if len(in.Labels) > maxLabels || !slices.Contains(in.Labels, LabelElevation+"e-1") || !slices.Contains(in.Labels, LabelSource+"provisional") {
		t.Fatalf("%d labels %v", len(in.Labels), in.Labels)
	}
}

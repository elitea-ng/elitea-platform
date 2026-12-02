package securitysignal

import (
	"bytes"
	"context"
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
		ActorUserID: 7, SubjectType: subjectType, SubjectID: subjectID, TenantProjectID: project, Change: c,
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
		{"custom role assigned", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", After: []string{"helpdesk"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"admin assigned", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"helpdesk"}, After: []string{"admin", "helpdesk"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"super_admin removed", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"super_admin"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"admin unchanged beside another change", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", Before: []string{"admin"}, After: []string{"admin", "helpdesk"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"admin of the default mode is not an administrator role", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "default", Source: "console", After: []string{"admin"}}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"direct grant of admin", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
			Before: []string{"admin"}, After: []string{"admin"}, Fields: []string{"direct_grant:admin"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"locked role", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console", After: []string{"llm_manager"}, LockedRoles: []string{"llm_manager"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"bootstrap", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "bootstrap", After: []string{"helpdesk"}}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"operator", accessEvent("user", "9", 0, securityaudit.AccessChange{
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
		{"role change under an elevation", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "provisional", After: []string{"helpdesk"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingBreakGlass, 0},
		{"review confirmation is rated by its other facts", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"helpdesk"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingDefault, 0},
		{"review confirmation of admin", accessEvent("user", "9", 0, securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"admin"}, ElevationID: "e-1"}),
			TypeAdminRoleChanged, RatingRaised, 0},
		{"membership by a non-member", accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: member}),
			TypeAdminMembershipGranted, RatingDefault, 42},
		{"membership of an administration role holder", accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{MemberHoldsAdminRole: true}}),
			TypeAdminMembershipGranted, RatingRaised, 42},
		{"bulk invite", accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{Bulk: true}}),
			TypeAdminMembershipGranted, RatingRaised, 42},
		{"membership under an elevation", accessEvent("user", "9", 42, securityaudit.AccessChange{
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
			if in.Type != tc.typ || in.AttributeValue != tc.rating || in.ProjectID != tc.project {
				t.Fatalf("got %s/%s/project %d, want %s/%s/project %d", in.Type, in.AttributeValue, in.ProjectID, tc.typ, tc.rating, tc.project)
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
			if in.Actor != (InputActor{Type: "user", UserID: 7, Role: "subject"}) {
				t.Fatalf("actor %+v", in.Actor)
			}
		})
	}
}

func TestReviewConfirmationNamesTheReviewedElevation(t *testing.T) {
	in, _ := DeriveAdminAccessSignal(accessEvent("user", "9", 0, securityaudit.AccessChange{
		Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "review", After: []string{"helpdesk"}, ElevationID: "e-1"}))
	if !slices.Contains(in.Labels, LabelReviewedElevation+"e-1") || slices.Contains(in.Labels, LabelElevation+"e-1") {
		t.Fatalf("labels %v", in.Labels)
	}
}

func TestDeriveAdminAccessSignalGivesNone(t *testing.T) {
	cases := map[string]securityaudit.SecurityEvent{
		"membership written by a member": accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{ActorIsMember: true, Bulk: true}}),
		"membership removed": accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, Before: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}}),
		"membership narrowed": accessEvent("user", "9", 42, securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, Before: []string{"admin", "viewer"}, After: []string{"viewer"}, Membership: &securityaudit.MembershipFacts{}}),
		"token scopes":            accessEvent("token", "3", 0, securityaudit.AccessChange{Kind: securityaudit.AccessTokenScopes, After: []string{"admin"}}),
		"identity trust":          accessEvent("identity_provider", "okta", 0, securityaudit.AccessChange{Kind: securityaudit.AccessIdentityTrust, Fields: []string{"issuer"}}),
		"break-glass approval":    accessEvent("configuration_section", "break_glass", 0, securityaudit.AccessChange{Kind: securityaudit.AccessBreakGlassApproval, ReasonCode: "approval_off_requested"}),
		"session reauthenticated": accessEvent("user", "9", 0, securityaudit.AccessChange{Kind: securityaudit.AccessSessionReauthenticated}),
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
			SubjectType: "user", SubjectID: "9",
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
			if err := ing.observeAdminAccess(context.Background(), &recordingTx{}, e); err == nil {
				t.Fatal("the signal was not refused")
			}
			if got := out.String(); !strings.Contains(got, tc.want) || !strings.Contains(got, e.ID) {
				t.Fatalf("log %q, want %s naming the audit event", got, tc.want)
			}
		})
	}
}

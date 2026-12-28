package securitysignal

// The access refusals of the request path (ADR-0058 E2.6a #2365, E2.9
// #2570) against a real PostgreSQL: an administration-plane refusal (the
// central gate, an administration-plane role change) lands in the platform
// partition and a project-plane refusal in the project's partition, with the
// actor as a surrogate (never the user id), and a route template of the
// router's table kept in signal.api. Runs when ELITEA_TEST_DATABASE_URL is
// set.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

func TestAccessRefusalsLandInTheirPlanesPartition(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	router := chi.NewRouter()
	router.Get("/api/v2/console/auth_users/{mode}", func(http.ResponseWriter, *http.Request) {})
	router.Get("/api/v2/projects/{projectID}/apps", func(http.ResponseWriter, *http.Request) {})
	table, err := NewRouteTable(router)
	if err != nil {
		t.Fatal(err)
	}
	ing.SetRoutes(table)

	var userID = objectids.UserIDFromTestNumber(4242)
	cases := []struct {
		name      string
		refusal   accesssignal.Refusal
		partition string
		severity  Severity
	}{
		{"central gate", accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserGUID: userID,
			Route: "/api/v2/console/auth_users/{mode}", Mode: "administration",
			Permissions: []string{"admin.auth.users.view"}, Code: "permission_not_held"}, PlatformPartition, SeverityLow},
		{"project route", accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserGUID: userID, ProjectID: objectids.ProjectIDFromTestNumber(uint64(77)),
			Route: "/api/v2/projects/{projectID}/apps", Mode: "default",
			Permissions: []string{"models.applications.edit"}, Code: "permission_not_held"}, part("77"), SeverityLow},
		{"administration plane escalation", accesssignal.Refusal{Kind: accesssignal.KindEscalationRefused, UserGUID: userID,
			Code: "role_self_escalation", Role: "editor", Permissions: []string{"admin.auth.users"}}, PlatformPartition, SeverityHigh},
		{"project plane escalation", accesssignal.Refusal{Kind: accesssignal.KindEscalationRefused, UserGUID: userID, ProjectID: objectids.ProjectIDFromTestNumber(uint64(78)),
			Code: "role_permission_not_held", Role: "admin", Permissions: []string{"projects.members.manage"}}, part("78"), SeverityMedium},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := DeriveAccessRefusalSignal(tc.refusal)
			if !ok {
				t.Fatal("not derived")
			}
			row, out := ingestOne(t, pool, ing, in)
			if out.Duplicate || out.Coalesced {
				t.Fatalf("outcome %+v", out)
			}
			c := canonicalOf(t, row)
			if row.Partition != tc.partition || c.Partition != tc.partition {
				t.Fatalf("partition = %q/%q, want %q", row.Partition, c.Partition, tc.partition)
			}
			if c.Signal.Severity != tc.severity {
				t.Fatalf("severity = %q, want %q", c.Signal.Severity, tc.severity)
			}
			if c.Actor.Type != "user" || c.Actor.ID == "" || c.Actor.ID == userID.String() {
				t.Fatalf("actor %+v: the row must name a surrogate, never the user id", c.Actor)
			}
			if tc.refusal.Route != "" && c.Signal.API != tc.refusal.Route {
				t.Fatalf("api = %q, want the route template %q", c.Signal.API, tc.refusal.Route)
			}
		})
	}
}

// ADR-0064 M0.3 (issue 3812): each approval of an administration MCP client is
// a row of its own, rated by the widest permission that was granted.
func TestAnApprovedAgentClientIsRatedByItsScopes(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	for _, tc := range []struct {
		class    string
		scopes   []string
		severity Severity
	}{
		{ScopeClassRead, []string{"admin:security:read"}, SeverityMedium},
		{ScopeClassRead, []string{"admin:security:read"}, SeverityMedium},
		{ScopeClassWrite, []string{"admin:security:read", "admin:security:write"}, SeverityHigh},
		{ScopeClassPersonalData, []string{"admin:security:read", "admin:personal_data"}, SeverityHigh},
	} {
		in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindAgentAdminClientAuthorized, UserGUID: objectids.UserIDFromTestNumber(4242),
			Reason: tc.class, Scopes: tc.scopes, EntityKind: accesssignal.EntityMCPClient, EntityID: "test.agent"})
		if !ok {
			t.Fatal("not derived")
		}
		row, out := ingestOne(t, pool, ing, in)
		c := canonicalOf(t, row)
		if out.Duplicate || out.Coalesced || c.Signal.Severity != tc.severity || c.Signal.Type != TypeAgentAdminClientAuthorized ||
			row.Partition != PlatformPartition || c.Target == nil || c.Target.ID != "test.agent" {
			t.Errorf("%s = %+v, outcome %+v, want %s", tc.class, c.Signal, out, tc.severity)
		}
		for _, scope := range tc.scopes {
			if !slices.Contains(c.Signal.Labels, LabelScope+scope) {
				t.Errorf("%s: the row does not name %s: %v", tc.class, scope, c.Signal.Labels)
			}
		}
	}
}

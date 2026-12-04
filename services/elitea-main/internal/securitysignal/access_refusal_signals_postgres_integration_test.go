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
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

func TestAccessRefusalsLandInTheirPlanesPartition(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	router := chi.NewRouter()
	router.Get("/api/v2/admin/auth_users/{mode}", func(http.ResponseWriter, *http.Request) {})
	router.Get("/api/v2/projects/{projectID}/apps", func(http.ResponseWriter, *http.Request) {})
	table, err := NewRouteTable(router)
	if err != nil {
		t.Fatal(err)
	}
	ing.SetRoutes(table)

	const userID = 4242
	cases := []struct {
		name      string
		refusal   accesssignal.Refusal
		partition string
		severity  Severity
	}{
		{"central gate", accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserID: userID,
			Route: "/api/v2/admin/auth_users/{mode}", Mode: "administration",
			Permissions: []string{"admin.auth.users.view"}, Code: "permission_not_held"}, PlatformPartition, SeverityLow},
		{"project route", accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserID: userID, ProjectID: 77,
			Route: "/api/v2/projects/{projectID}/apps", Mode: "default",
			Permissions: []string{"models.applications.edit"}, Code: "permission_not_held"}, "77", SeverityLow},
		{"administration plane escalation", accesssignal.Refusal{Kind: accesssignal.KindEscalationRefused, UserID: userID,
			Code: "role_self_escalation", Role: "editor", Permissions: []string{"admin.auth.users"}}, PlatformPartition, SeverityHigh},
		{"project plane escalation", accesssignal.Refusal{Kind: accesssignal.KindEscalationRefused, UserID: userID, ProjectID: 78,
			Code: "role_permission_not_held", Role: "admin", Permissions: []string{"projects.members.manage"}}, "78", SeverityMedium},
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
			if c.Actor.Type != "user" || c.Actor.ID == "" || c.Actor.ID == strconv.Itoa(userID) {
				t.Fatalf("actor %+v: the row must name a surrogate, never the user id", c.Actor)
			}
			if tc.refusal.Route != "" && c.Signal.API != tc.refusal.Route {
				t.Fatalf("api = %q, want the route template %q", c.Signal.API, tc.refusal.Route)
			}
		})
	}
}

package admin_test

// The admin routes' admin.access.changed events derive their security
// signals (ADR-0059 R1.6, issue #2510) in the change's transaction: role
// assignment, a matrix permission edit, a bulk invite and a provisional
// grant under an elevation. A failed signal never fails the route.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/provisionalgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// accessEventIDs answers the ids of the admin.access.changed events, in
// append order.
func accessEventIDs(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event_id::text FROM elitea_runtime.security_audit_outbox WHERE event_type = $1 ORDER BY seq`,
		string(securityaudit.TypeAdminAccessChanged))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// requireSignal asserts that the last admin.access.changed event derived
// exactly one signal of the type and severity.
func requireSignal(t *testing.T, pool *pgxpool.Pool, signalType string, severity securitysignal.Severity) signaltest.Signal {
	t.Helper()
	ids := accessEventIDs(t, pool)
	if len(ids) == 0 {
		t.Fatal("no admin.access.changed event")
	}
	got := signaltest.ForAuditEvent(t, pool, ids[len(ids)-1])
	if len(got) != 1 || got[0].Type != signalType || got[0].Severity != severity {
		t.Fatalf("signals of the last event = %+v, want one %s at %s", got, signalType, severity)
	}
	return got[0]
}

func TestAdminRoutesDeriveAdminAccessSignals(t *testing.T) {
	env := newEscalationEnvironment(t)
	signaltest.ApplyLedger(t, env.pool)
	signaltest.Install(t)
	plain, target := env.ids[escalationPlainTarget], env.ids[escalationTarget]
	router := env.as(escalationSuper)

	// Assigning admin: one high signal that names the audit event.
	expectStatus(t, adminDo(t, router, http.MethodPost, usersAction,
		map[string]any{"action": "set_admin_role", "user_id": plain, "role_name": "admin"}), http.StatusOK)
	requireSignal(t, env.pool, securitysignal.TypeAdminRoleChanged, securitysignal.SeverityHigh)

	// A custom role gains security.signals.reidentify through the matrix
	// (the matrix lists a permission some role holds).
	if _, err := env.pool.Exec(context.Background(), `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, $1 FROM public.auth_core__role WHERE mode = 'administration' AND name = 'modes_operator'`,
		securitysignal.PermissionReidentify); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, saveCell(t, router, centralMatrix, securitysignal.PermissionReidentify, "empty_role", true), http.StatusOK)
	requireSignal(t, env.pool, securitysignal.TypeAdminRoleChanged, securitysignal.SeverityHigh)

	// A custom role gains another permission: medium.
	expectStatus(t, saveCell(t, router, centralMatrix, "models.alpha.view", "empty_role", true), http.StatusOK)
	requireSignal(t, env.pool, securitysignal.TypeAdminRoleChanged, securitysignal.SeverityMedium)

	// A bulk invite by a non-member: high (bulk).
	expectStatus(t, adminDo(t, router, http.MethodPost, "/b/admin/invites_bulk/administration",
		map[string]any{"users": []int{target}, "projects": projectsOf(2), "role": "viewer"}), http.StatusOK)
	s := requireSignal(t, env.pool, securitysignal.TypeAdminMembershipGranted, securitysignal.SeverityHigh)
	if s.ProjectID != objectids.ProjectIDFromTestNumber(2) {
		t.Fatalf("the membership signal is owned by project %s, want %s", s.ProjectID, objectids.ProjectIDFromTestNumber(2))
	}
	if n := len(signaltest.Signals(t, env.pool)); n != 4 {
		t.Fatalf("%d signals, want 4", n)
	}
}

func TestAProvisionalGrantDerivesACriticalSignal(t *testing.T) {
	provisionalgrants.EnableForTest(t)
	env := elevatedAdminEnvironment(t)
	signaltest.ApplyLedger(t, env.pool)
	signaltest.Install(t)
	router := env.asSession(escalationAdmin, elevatedSessionRef)
	plain := env.ids[escalationPlainTarget]

	expectStatus(t, adminDo(t, router, http.MethodPost, usersAction,
		map[string]any{"action": "set_admin_role", "user_id": plain, "role_name": "editor"}), http.StatusOK)
	s := requireSignal(t, env.pool, securitysignal.TypeAdminRoleChanged, securitysignal.SeverityCritical)
	if _, ok := s.Label(securitysignal.LabelElevation); !ok {
		t.Fatalf("labels %v name no elevation", s.Labels)
	}

	expectStatus(t, adminDo(t, router, http.MethodPost, "/b/admin/invites_bulk/administration",
		map[string]any{"users": []int{plain}, "projects": projectsOf(2), "role": "editor"}), http.StatusOK)
	requireSignal(t, env.pool, securitysignal.TypeAdminMembershipGranted, securitysignal.SeverityCritical)
}

// Without a deployment key the signal is refused and counted; the route
// answers 200 and its change and event commit.
func TestARefusedSignalNeverFailsTheAdminRoute(t *testing.T) {
	env := newEscalationEnvironment(t)
	signaltest.ApplyLedger(t, env.pool)
	signaltest.InstallWith(t, securitysignal.NewIngester(securitysignal.IngesterConfig{}))
	plain := env.ids[escalationPlainTarget]
	expectStatus(t, adminDo(t, env.as(escalationSuper), http.MethodPost, usersAction,
		map[string]any{"action": "set_admin_role", "user_id": plain, "role_name": "admin"}), http.StatusOK)
	expectRoles(t, env, escalationPlainTarget, "admin")
	if n := len(accessEventIDs(t, env.pool)); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
	if got := signaltest.Signals(t, env.pool); len(got) != 0 {
		t.Fatalf("signals %+v", got)
	}
}

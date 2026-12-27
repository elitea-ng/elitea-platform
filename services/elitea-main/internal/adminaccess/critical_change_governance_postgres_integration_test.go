package adminaccess_test

// A guardrail row of the gateway governance written under an elevation is
// announced in the transaction of the write (ADR-0059 R2.8b, issue 3087):
// the handler of internal/api/gateway classifies the row (the middleware
// cannot), applies the elevation rule, and runs the announcement before its
// commit. On the real schema: gateway.governance_config, the ledger, the
// chained outbox and the notice outbox.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const (
	governanceGuardrail = `{"type":"guardrail","section":"guardrails","name":"%s","data":{"guardrail":{"stage":"input",` +
		`"detectors":[{"type":"secrets","action":"block"}]}},"enabled":true}`
	governanceRateLimit = `{"type":"rate_limit","section":"limits","name":"r","data":{},"enabled":true}`
)

// governanceAs sends one governance write as the elevated caller, with the
// context the restriction middleware gives a route whose handler classifies:
// the transaction hook set and the caller.
func governanceAs(t *testing.T, pool *pgxpool.Pool, caller adminaccess.ElevationCaller, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	pass := func(next http.Handler) http.Handler { return next }
	r := chi.NewRouter()
	r.Route("/api/v2/console/gateway", func(r chi.Router) {
		gateway.NewGovernanceHandler(pool).Register(r, gateway.GovernanceGates{
			View: pass, Manage: pass, Holds: func(*http.Request, ...string) bool { return true },
		})
	})
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := securityaudit.ContextWithTransactionHooks(request.Context())
	ctx = adminaccess.ContextWithElevationCaller(ctx, caller)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, request.WithContext(ctx))
	return w
}

func criticalChanges(t *testing.T, pool *pgxpool.Pool, elevation adminaccess.ElevationRecord) int {
	t.Helper()
	n := 0
	for _, event := range elevationEvents(t, pool, elevation.ID.String()) {
		if event.action == string(securityaudit.ElevationCriticalChange) {
			n++
		}
	}
	return n
}

func criticalNoticesFor(t *testing.T, pool *pgxpool.Pool, elevation adminaccess.ElevationRecord, action string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_auth.admin_access_notices
WHERE elevation_id = $1 AND kind = 'critical_change' AND detail ->> 'action' = $2`,
		elevation.ID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func governanceRows(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT id::text, type FROM gateway.governance_config`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		out[id] = kind
	}
	return out
}

func seedGovernanceRow(t *testing.T, pool *pgxpool.Pool, kind, name string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
INSERT INTO gateway.governance_config (type, section, name, data, enabled)
VALUES ($1, 'seeded', $2, '{"guardrail":{"stage":"input","detectors":[{"type":"secrets","action":"block"}]}}', true)
RETURNING id::text`, kind, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAGuardrailWriteUnderAnElevationIsAnnouncedInItsTransaction(t *testing.T) {
	pool, elevation, _ := criticalFixture(t)
	caller := criticalCaller(elevation, auditAppender(t))
	const (
		create = "POST /api/v2/console/gateway/governance guardrail"
		update = "PUT /api/v2/console/gateway/governance/{id} guardrail"
		remove = "DELETE /api/v2/console/gateway/governance/{id} guardrail"
	)

	w := governanceAs(t, pool, caller, http.MethodPost, "/api/v2/console/gateway/governance",
		strings.Replace(governanceGuardrail, "%s", "g1", 1))
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if n := criticalChanges(t, pool, elevation); n != 1 {
		t.Fatalf("after the create: %d critical_change events, want 1", n)
	}
	// The super_admin, the auditor and the approver of seededStart (admin).
	if n := criticalNoticesFor(t, pool, elevation, create); n != 3 {
		t.Fatalf("%d notice rows of the create, want 3", n)
	}

	// An update that turns another kind into a guardrail is a guardrail
	// write, and so is one of a stored guardrail into another kind.
	other := seedGovernanceRow(t, pool, "rate_limit", "turned")
	w = governanceAs(t, pool, caller, http.MethodPut, "/api/v2/console/gateway/governance/"+other,
		strings.Replace(governanceGuardrail, "%s", "g2", 1))
	if w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	stored := seedGovernanceRow(t, pool, "guardrail", "stored")
	w = governanceAs(t, pool, caller, http.MethodPut, "/api/v2/console/gateway/governance/"+stored, governanceRateLimit)
	if w.Code != http.StatusOK {
		t.Fatalf("update of a stored guardrail: %d %s", w.Code, w.Body)
	}
	if n := criticalNoticesFor(t, pool, elevation, update); n != 6 {
		t.Fatalf("%d notice rows of the two updates, want 6", n)
	}

	deleted := seedGovernanceRow(t, pool, "guardrail", "deleted")
	w = governanceAs(t, pool, caller, http.MethodDelete, "/api/v2/console/gateway/governance/"+deleted, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if n := criticalNoticesFor(t, pool, elevation, remove); n != 3 {
		t.Fatalf("%d notice rows of the delete, want 3", n)
	}
	if n := criticalChanges(t, pool, elevation); n != 4 {
		t.Fatalf("%d critical_change events, want one per write (4)", n)
	}

	// A row of another kind is no critical change: nothing is announced.
	w = governanceAs(t, pool, caller, http.MethodPost, "/api/v2/console/gateway/governance",
		strings.Replace(governanceRateLimit, `"name":"r"`, `"name":"r2"`, 1))
	if w.Code != http.StatusOK {
		t.Fatalf("create of a rate limit: %d %s", w.Code, w.Body)
	}
	if n := criticalChanges(t, pool, elevation); n != 4 {
		t.Fatalf("a rate limit row was announced: %d critical_change events", n)
	}
	// A write that matches no row is the same 404 as without an elevation.
	w = governanceAs(t, pool, caller, http.MethodDelete,
		"/api/v2/console/gateway/governance/00000000-0000-4000-8000-000000000000", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("delete of no row: %d %s", w.Code, w.Body)
	}
}

func TestAGuardrailWriteWhoseAnnouncementFailsIsRolledBack(t *testing.T) {
	pool, elevation, _ := criticalFixture(t)
	caller := criticalCaller(elevation, failingAppender{})
	stored := seedGovernanceRow(t, pool, "guardrail", "kept")
	before := governanceRows(t, pool)

	for name, send := range map[string]func() *httptest.ResponseRecorder{
		"create": func() *httptest.ResponseRecorder {
			return governanceAs(t, pool, caller, http.MethodPost, "/api/v2/console/gateway/governance",
				strings.Replace(governanceGuardrail, "%s", "new", 1))
		},
		"update": func() *httptest.ResponseRecorder {
			return governanceAs(t, pool, caller, http.MethodPut, "/api/v2/console/gateway/governance/"+stored,
				governanceRateLimit)
		},
		"delete": func() *httptest.ResponseRecorder {
			return governanceAs(t, pool, caller, http.MethodDelete, "/api/v2/console/gateway/governance/"+stored, "")
		},
	} {
		if w := send(); w.Code != http.StatusInternalServerError {
			t.Errorf("%s with the appender failing: %d %s, want 500", name, w.Code, w.Body)
		}
	}
	after := governanceRows(t, pool)
	if len(after) != len(before) || after[stored] != "guardrail" {
		t.Fatalf("the governance rows changed with no announcement: %v, want %v", after, before)
	}
	if n := criticalChanges(t, pool, elevation); n != 0 {
		t.Fatalf("%d critical_change events of rolled-back writes", n)
	}
}

// The write matches the id as a uuid, so an upper-case or unhyphenated
// spelling of a guardrail's id changes the guardrail. The classifying read
// must match it the same way, or that spelling changes a guardrail with no
// announcement.
func TestAnotherSpellingOfAGuardrailIDIsStillAnnounced(t *testing.T) {
	pool, elevation, _ := criticalFixture(t)
	caller := criticalCaller(elevation, auditAppender(t))
	const (
		update = "PUT /api/v2/console/gateway/governance/{id} guardrail"
		remove = "DELETE /api/v2/console/gateway/governance/{id} guardrail"
	)

	upper := strings.ToUpper(seedGovernanceRow(t, pool, "guardrail", "upper"))
	w := governanceAs(t, pool, caller, http.MethodPut, "/api/v2/console/gateway/governance/"+upper, governanceRateLimit)
	if w.Code != http.StatusOK {
		t.Fatalf("update by the upper-case id: %d %s", w.Code, w.Body)
	}
	if n := criticalNoticesFor(t, pool, elevation, update); n != 3 {
		t.Fatalf("%d notice rows of the upper-case update, want 3", n)
	}

	bare := strings.ReplaceAll(seedGovernanceRow(t, pool, "guardrail", "bare"), "-", "")
	w = governanceAs(t, pool, caller, http.MethodDelete, "/api/v2/console/gateway/governance/"+bare, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete by the unhyphenated id: %d %s", w.Code, w.Body)
	}
	if n := criticalNoticesFor(t, pool, elevation, remove); n != 3 {
		t.Fatalf("%d notice rows of the unhyphenated delete, want 3", n)
	}

	// An id that is no uuid matches no row: the same 404 as a miss.
	w = governanceAs(t, pool, caller, http.MethodDelete, "/api/v2/console/gateway/governance/not-a-uuid", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("delete by a malformed id: %d %s", w.Code, w.Body)
	}
}

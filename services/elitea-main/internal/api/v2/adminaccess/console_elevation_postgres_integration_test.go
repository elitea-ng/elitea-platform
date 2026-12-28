package adminaccess_test

// The capability document's elevation on PostgreSQL (ADR-0059 R3.10a, issue
// 2541): the console handler over the real resolver, the real roles and the
// real elevation ledger (shared 0269, 0280). An elevation started in one
// session is in that session's document, with its level and expiry, and in
// no other session's; after the end it is in none.

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type documentElevation struct {
	ID         string    `json:"id"`
	Level      string    `json:"level"`
	ExpiresAt  time.Time `json:"expires_at"`
	ServerTime time.Time `json:"server_time"`
}

func TestTheDocumentCarriesTheElevationOfItsSessionOnPostgreSQL(t *testing.T) {
	pool := newRequestDatabase(t)
	l := &ledgerHarness{pool: pool, settings: platformconfig.DefaultBreakGlassSettings()}
	routes := l.startRoutes(t, realAppender(t))
	admin, adminRef := seedAccount(t, pool, registry.RoleAdmin)
	seedAccount(t, pool, registry.RoleSecurityAuditor)

	documentRoutes := chi.NewRouter()
	console.NewHandler(legacyrbac.NewPostgresResolver(pool), console.NewPostgresRoles(pool),
		console.NewPostgresElevationReader(pool)).Register(documentRoutes)
	elevationOf := func(user auth.User) *documentElevation {
		t.Helper()
		rec := send(t, documentRoutes, user, http.MethodGet, "/capabilities", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("document: %d %s", rec.Code, rec.Body)
		}
		var doc struct {
			Elevation *documentElevation `json:"elevation"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Elevation
	}

	// The resolver evaluates an elevation at the wall clock, so this test
	// runs on it (liveNow).
	l.now = liveNow(t, pool)
	person, ref, id := l.approvedBy(t, routes, admin, adminRef)
	l.now = liveNow(t, pool)
	if got := elevationOf(sessionOf(person, ref)); got != nil {
		t.Fatalf("an approved request that has not started: elevation %+v, want null", got)
	}
	if rec := send(t, routes, freshSession(person, ref, l.now), http.MethodPost, startPath(id), ""); rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	stored, err := registry.ReadElevation(t.Context(), pool, id)
	if err != nil {
		t.Fatal(err)
	}

	got := elevationOf(sessionOf(person, ref))
	if got == nil || got.ID != id.String() || got.Level != registry.ElevationLevelAdmin || !got.ExpiresAt.Equal(stored.ExpiresAt) {
		t.Fatalf("the session that started it: elevation %+v, want %s at admin until %s", got, id, stored.ExpiresAt)
	}
	if got.ServerTime.IsZero() || !got.ServerTime.Before(got.ExpiresAt) {
		t.Fatalf("server_time %s, want the server's clock before the expiry %s", got.ServerTime, got.ExpiresAt)
	}

	// Another session of the same person holds no elevation.
	var otherRef int64
	if err := pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, created_at, last_seen_at, expires_at, idle_timeout_seconds)
VALUES (md5(random()::text) || md5(random()::text), $1, 'oidc', now(), now(), now() + interval '2 days', 0)
RETURNING ref`, person).Scan(&otherRef); err != nil {
		t.Fatal(err)
	}
	if got := elevationOf(sessionOf(person, otherRef)); got != nil {
		t.Fatalf("another session of the same person: elevation %+v, want null", got)
	}

	// After the end the session holds none.
	if rec := send(t, routes, freshSession(person, ref, l.now), http.MethodPost, endPath(id), ""); rec.Code != http.StatusOK {
		t.Fatalf("end: %d %s", rec.Code, rec.Body)
	}
	if got := elevationOf(sessionOf(person, ref)); got != nil {
		t.Fatalf("after the end: elevation %+v, want null", got)
	}
}

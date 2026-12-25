package admin_test

// Deleting an account through the admin bulk action clears the person's
// entries of the recent client telemetry window, in the account delete's
// transaction, through the security signal eraser's window cleaner
// (ADR-0058 decision 7 and E9.1c, issue 2698, shared 0347). Built from the
// whole migration history.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func seedClientReports(t *testing.T, window *repos.ClientTelemetryRecent, userID objectids.UserID, n int) {
	t.Helper()
	for range n {
		if _, err := window.Insert(context.Background(), repos.ClientTelemetryRecentEntry{
			ReceivedAt: time.Now(), ClientKind: "web", AppVersion: "1.0.0", Platform: "web",
			ErrorClass: "TypeError", Message: "x is undefined", UserID: userID,
		}); err != nil {
			t.Fatalf("seed a report: %v", err)
		}
	}
}

func clientReportsOf(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.client_telemetry_recent WHERE user_id = $1`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAuthUsersDeleteClearsThePersonsClientTelemetryWindow(t *testing.T) {
	pool := newPATExpiryCorpusPool(t)
	victim := createPerson(t, pool, "telemetry-victim@autotest.local")
	other := createPerson(t, pool, "telemetry-other@autotest.local")
	third := createPerson(t, pool, "telemetry-third@autotest.local")
	window := repos.NewClientTelemetryRecent(pool)
	seedClientReports(t, window, victim, 3)
	seedClientReports(t, window, other, 2)
	seedClientReports(t, window, third, 1)

	eraser := securitysignal.NewEraser(securitysignal.ErasureConfig{Telemetry: window})
	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(eraser)), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": victim}}}
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}

	if got := clientReportsOf(t, pool, victim); got != 0 {
		t.Fatalf("the window still holds %d entries of the deleted person", got)
	}
	if got := clientReportsOf(t, pool, other); got != 2 {
		t.Fatalf("the window holds %d entries of another person, want 2", got)
	}
	if got := clientReportsOf(t, pool, third); got != 1 {
		t.Fatalf("the window holds %d entries of the third person, want 1", got)
	}
}

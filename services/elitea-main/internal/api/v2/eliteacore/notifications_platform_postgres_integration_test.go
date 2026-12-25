package eliteacore_test

// The composition's notification routes after shared 0316 (issue 2485): a
// platform notification (no project) is the caller's in every project, so
// the list shows it, "mark all seen" and "delete all" reach it, and another
// user's platform rows and another project's rows stay out.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func TestCompositionNotificationsIncludeTheCallersPlatformRows(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", "0316_notifications_platform_scope.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("apply 0316: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at) VALUES
    ('40000000-0000-4000-8000-000000000001', FALSE, NULL, '00000000-0000-0000-0000-000000000007', '{}', 'personal_access_token_expiring', now() AT TIME ZONE 'UTC'),
    ('40000000-0000-4000-8000-000000000002', FALSE, '`+projectOf(3).String()+`', '00000000-0000-0000-0000-000000000007', '{}', 'run_finished', now() AT TIME ZONE 'UTC'),
    ('40000000-0000-4000-8000-000000000003', FALSE, '`+projectOf(4).String()+`', '00000000-0000-0000-0000-000000000007', '{}', 'run_finished', now() AT TIME ZONE 'UTC'),
    ('40000000-0000-4000-8000-000000000004', FALSE, NULL, '00000000-0000-0000-0000-000000000008', '{}', 'personal_access_token_expiring', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	handler := eliteacore.NewHandler(pool)
	router := chi.NewRouter()
	router.Get("/notifications/{projectID}", handler.Notifications)
	router.Put("/notifications/{projectID}", handler.UpdateNotification)
	router.Delete("/notifications/{projectID}", handler.UpdateNotification)
	do := func(method string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/notifications/"+projectOf(3).String(), nil)
		request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()}))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	count := func(where string) int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications WHERE `+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var listing struct {
		Rows []struct {
			UUID      string `json:"uuid"`
			CreatedAt string `json:"created_at"`
		} `json:"rows"`
	}
	recorder := do(http.MethodGet)
	if err := json.Unmarshal(recorder.Body.Bytes(), &listing); err != nil || len(listing.Rows) != 2 {
		t.Fatalf("list = %s (%v), want the project 3 row and the caller's platform row", recorder.Body.String(), err)
	}
	for _, row := range listing.Rows {
		if row.UUID != "40000000-0000-4000-8000-000000000001" && row.UUID != "40000000-0000-4000-8000-000000000002" {
			t.Fatalf("list carries a row it must not: %s", row.UUID)
		}
		if row.CreatedAt == "" || row.CreatedAt[len(row.CreatedAt)-1] != 'Z' {
			t.Fatalf("created_at = %q, want a UTC time", row.CreatedAt)
		}
	}

	do(http.MethodPut)
	if got := count(`is_seen AND user_id = '00000000-0000-0000-0000-000000000007'`); got != 2 {
		t.Fatalf("mark all seen marked %d of the caller's rows, want 2 (project 3 and platform)", got)
	}
	if got := count(`is_seen AND (user_id = '00000000-0000-0000-0000-000000000008' OR project_id = '` + projectOf(4).String() + `')`); got != 0 {
		t.Fatalf("mark all seen reached another user's or another project's row")
	}
	do(http.MethodDelete)
	if got := count(`user_id = 7`); got != 1 {
		t.Fatalf("delete all left %d of the caller's rows, want 1 (project 4)", got)
	}
	if got := count(`user_id = 8`); got != 1 {
		t.Fatalf("delete all removed another user's platform row")
	}
}

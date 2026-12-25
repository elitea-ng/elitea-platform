package admin_test

// Deleting an account removes the person from every security signal
// notification route's named recipients, in the account delete's
// transaction (ADR-0058 E5.6a, issue 2408, shared 0338); a failing step
// rolls the delete back. Built from the whole migration history.

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

type failingRouteEraser struct{}

func (failingRouteEraser) EraseRouteRecipients(context.Context, pgx.Tx, []objectids.UserID) error {
	return errors.New("route erasure failed")
}

func seedNamedRoute(t *testing.T, pool *pgxpool.Pool, name string, users ...objectids.UserID) objectids.ObjectID {
	t.Helper()
	ids := make([]objectids.UserID, len(users))
	for i, u := range users {
		ids[i] = u
	}
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.security_signal_notification_routes
    (name, min_severity, min_confidence, recipient_kind, recipient_user_ids, channels)
VALUES ($1, 'high', 'medium', 'users', $2, '{bell}') RETURNING id`, name, ids).Scan(&id); err != nil {
		t.Fatalf("seed route: %v", err)
	}
	return id
}

func routeUsers(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) []objectids.UserID {
	t.Helper()
	var users []objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`SELECT recipient_user_ids FROM elitea_runtime.security_signal_notification_routes WHERE id = $1`, id).Scan(&users); err != nil {
		t.Fatal(err)
	}
	return users
}

func TestAuthUsersDeleteRemovesThePersonFromNotificationRoutes(t *testing.T) {
	pool := newPATExpiryCorpusPool(t)
	victim := createPerson(t, pool, "route-victim@autotest.local")
	other := createPerson(t, pool, "route-other@autotest.local")
	both := seedNamedRoute(t, pool, "both", victim, other)
	alone := seedNamedRoute(t, pool, "alone", victim)
	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": victim}}}

	failing := adminUsersRouter(admin.NewHandler(pool,
		admin.WithSignalEraser(&recordingEraser{}), admin.WithRouteRecipientEraser(failingRouteEraser{})),
		&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, failing, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("failing delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := routeUsers(t, pool, alone); len(got) != 1 || got[0] != victim {
		t.Fatalf("a rolled-back delete changed a route: %v", got)
	}

	router := adminUsersRouter(admin.NewHandler(pool,
		admin.WithSignalEraser(&recordingEraser{}), admin.WithRouteRecipientEraser(notify.RecipientEraser{})),
		&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := routeUsers(t, pool, both); len(got) != 1 || got[0] != other {
		t.Fatalf("route both names %v, want only the other person", got)
	}
	if got := routeUsers(t, pool, alone); len(got) != 0 {
		t.Fatalf("route alone still names %v", got)
	}
}

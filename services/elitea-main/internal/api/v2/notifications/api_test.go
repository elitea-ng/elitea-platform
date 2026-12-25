package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/go-chi/chi/v5"
)

type currentNotificationStoreStub struct {
	userID         objectids.UserID
	notificationID objectids.NotificationID
	filter         notificationapp.ListFilter
	ids            []objectids.NotificationID
	all            bool
	isSeen         bool
	count          int64
	notifications  []notificationapp.Notification
	notification   notificationapp.Notification
	changed        int64
	err            error
	operation      string
}

func (stub *currentNotificationStoreStub) Count(
	_ context.Context,
	userID objectids.UserID,
	filter notificationapp.ListFilter,
) (int64, error) {
	stub.operation = "count"
	stub.userID, stub.filter = userID, filter
	return stub.count, stub.err
}

func (stub *currentNotificationStoreStub) List(
	_ context.Context,
	userID objectids.UserID,
	filter notificationapp.ListFilter,
) ([]notificationapp.Notification, error) {
	stub.operation = "list"
	stub.userID, stub.filter = userID, filter
	return append([]notificationapp.Notification(nil), stub.notifications...), stub.err
}

func (stub *currentNotificationStoreStub) Get(
	_ context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) (notificationapp.Notification, error) {
	stub.operation = "get"
	stub.userID, stub.notificationID = userID, notificationID
	return stub.notification, stub.err
}

func (stub *currentNotificationStoreStub) MarkSeen(
	_ context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) (notificationapp.Notification, error) {
	stub.operation = "mark"
	stub.userID, stub.notificationID = userID, notificationID
	return stub.notification, stub.err
}

func (stub *currentNotificationStoreStub) Delete(
	_ context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) error {
	stub.operation = "delete"
	stub.userID, stub.notificationID = userID, notificationID
	return stub.err
}

func (stub *currentNotificationStoreStub) BulkSetSeen(
	_ context.Context,
	userID objectids.UserID,
	ids []objectids.NotificationID,
	all,
	isSeen bool,
) (int64, error) {
	stub.operation = "bulk-update"
	stub.userID, stub.ids, stub.all, stub.isSeen = userID, append([]objectids.NotificationID(nil), ids...), all, isSeen
	return stub.changed, stub.err
}

func (stub *currentNotificationStoreStub) BulkDelete(
	_ context.Context,
	userID objectids.UserID,
	ids []objectids.NotificationID,
) (int64, error) {
	stub.operation = "bulk-delete"
	stub.userID, stub.ids = userID, append([]objectids.NotificationID(nil), ids...)
	return stub.changed, stub.err
}

func TestCurrentNotificationListPreservesCurrentFilterAndWireContract(t *testing.T) {
	createdAt := time.Date(2026, time.July, 31, 17, 50, 0, 123456000, time.UTC)
	updatedAt := createdAt.Add(time.Minute)
	store := &currentNotificationStoreStub{
		count: 1,
		notifications: []notificationapp.Notification{{
			ID: objectids.V4FromTestNumber[objectids.NotificationID](15), ProjectID: testProjectRef(objectids.ProjectIDFromTestNumber(2)), UserID: objectids.UserIDFromTestNumber(42),
			Meta: json.RawMessage(`{"message":"Budget index completed"}`), EventType: "budget_threshold",
			CreatedAt: createdAt, UpdatedAt: &updatedAt,
		}},
	}
	handler := &currentNotificationAPIHandler{store: store}
	request := currentNotificationAPIRequest(
		http.MethodGet,
		"/?limit=25&offset=3&sort_by=event_type&sort_order=asc&only_new=true&search=Budget+index&event_type=budget_threshold",
		nil,
		"",
	)
	response := httptest.NewRecorder()

	handler.list(response, request)

	if response.Code != http.StatusOK || store.userID != objectids.UserIDFromTestNumber(42) || store.operation != "list" {
		t.Fatalf("status=%d operation=%q user=%s body=%s", response.Code, store.operation, store.userID, response.Body.String())
	}
	wantFilter := notificationapp.ListFilter{
		OnlyNew: true, SearchWords: []string{"Budget", "index"}, EventType: "budget_threshold",
		SortBy: "event_type", SortOrder: "asc", Limit: 25, Offset: 3,
	}
	if !reflect.DeepEqual(store.filter, wantFilter) {
		t.Fatalf("filter=%+v want=%+v", store.filter, wantFilter)
	}
	body := response.Body.String()
	for _, want := range []string{
		`"total":1`, `"id":"00000000-0000-4000-8000-000000000015","uuid":"00000000-0000-4000-8000-000000000015"`, `"event_type":"budget_threshold"`,
		`"created_at":"2026-07-31T17:50:00Z"`, `"updated_at":"2026-07-31T17:51:00Z"`,
		`"meta":{"message":"Budget index completed"}`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("list body %q missing %q", body, want)
		}
	}
}

func TestCurrentNotificationOnlyTotalDoesNotReadRows(t *testing.T) {
	store := &currentNotificationStoreStub{count: 7}
	handler := &currentNotificationAPIHandler{store: store}
	response := httptest.NewRecorder()
	handler.list(response, currentNotificationAPIRequest(http.MethodGet, "/?only_total=true", nil, ""))
	if response.Code != http.StatusOK || store.operation != "count" || response.Body.String() != "{\"total\":7}\n" {
		t.Fatalf("status=%d operation=%q body=%q", response.Code, store.operation, response.Body.String())
	}
}

func TestCurrentNotificationDetailAndMarkSeenPreservePydanticTimestampShape(t *testing.T) {
	createdAt := time.Date(2026, time.July, 31, 17, 50, 0, 123456000, time.UTC)
	store := &currentNotificationStoreStub{notification: notificationapp.Notification{
		ID: objectids.V4FromTestNumber[objectids.NotificationID](15), IsSeen: true,
		ProjectID: testProjectRef(objectids.ProjectIDFromTestNumber(2)), UserID: objectids.UserIDFromTestNumber(42), Meta: json.RawMessage(`{"message":"Generic activity"}`),
		EventType: "arbitrary_activity", CreatedAt: createdAt, UpdatedAt: &createdAt,
	}}
	handler := &currentNotificationAPIHandler{store: store}
	for _, test := range []struct {
		name string
		call func(http.ResponseWriter, *http.Request)
		want string
	}{{"details", handler.details, "get"}, {"mark seen", handler.markSeen, "mark"}} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.call(response, currentNotificationAPIRequest(http.MethodGet, "/", nil, "00000000-0000-4000-8000-000000000015"))
			if response.Code != http.StatusOK || store.operation != test.want || store.userID != objectids.UserIDFromTestNumber(42) || store.notificationID != objectids.V4FromTestNumber[objectids.NotificationID](15) {
				t.Fatalf("status=%d operation=%q user/id=%s/%s body=%s", response.Code, store.operation, store.userID, store.notificationID, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), `"created_at":"2026-07-31T17:50:00.123456"`) ||
				strings.Contains(response.Body.String(), `17:50:00.123456Z`) {
				t.Fatalf("detail timestamp contract drifted: %s", response.Body.String())
			}
		})
	}
}

func TestCurrentNotificationBulkOperationsAreUserScoped(t *testing.T) {
	store := &currentNotificationStoreStub{changed: 2}
	handler := &currentNotificationAPIHandler{store: store}

	update := httptest.NewRecorder()
	handler.bulkUpdate(update, currentNotificationAPIRequest(
		http.MethodPut, "/", strings.NewReader(`{"ids":"all","is_seen":true}`), "",
	))
	if update.Code != http.StatusOK || store.operation != "bulk-update" || store.userID != objectids.UserIDFromTestNumber(42) ||
		!store.all || !store.isSeen || len(store.ids) != 0 || update.Body.String() != "{\"updated\":2}\n" {
		t.Fatalf("bulk update state=%+v body=%s", store, update.Body.String())
	}

	deleteResponse := httptest.NewRecorder()
	handler.bulkDelete(deleteResponse, currentNotificationAPIRequest(
		http.MethodDelete, "/", strings.NewReader(`{"ids":["00000000-0000-4000-8000-000000000015","00000000-0000-4000-8000-000000000016"]}`), "",
	))
	if deleteResponse.Code != http.StatusOK || store.operation != "bulk-delete" || store.userID != objectids.UserIDFromTestNumber(42) ||
		!reflect.DeepEqual(store.ids, []objectids.NotificationID{objectids.V4FromTestNumber[objectids.NotificationID](15), objectids.V4FromTestNumber[objectids.NotificationID](16)}) || deleteResponse.Body.String() != "{\"deleted\":2}\n" {
		t.Fatalf("bulk delete state=%+v body=%s", store, deleteResponse.Body.String())
	}
}

func TestCurrentNotificationMissingAndInvalidRequestsAreSafe(t *testing.T) {
	store := &currentNotificationStoreStub{err: notificationapp.ErrNotificationNotFound}
	handler := &currentNotificationAPIHandler{store: store}
	missing := httptest.NewRecorder()
	handler.details(missing, currentNotificationAPIRequest(http.MethodGet, "/", nil, "00000000-0000-4000-8000-000000000088"))
	if missing.Code != http.StatusBadRequest || missing.Body.String() != "{\"ok\":false,\"error\":\"Notification is not found\"}\n" {
		t.Fatalf("missing response status=%d body=%q", missing.Code, missing.Body.String())
	}

	// The old number and any other text answer exactly like an unknown id, and the
	// store is not asked.
	for _, id := range []string{"15", "not-an-id", "00000000-0000-0000-0000-000000000000"} {
		for name, call := range map[string]http.HandlerFunc{"details": handler.details, "mark": handler.markSeen, "delete": handler.delete} {
			store.operation = ""
			unreadable := httptest.NewRecorder()
			call(unreadable, currentNotificationAPIRequest(http.MethodGet, "/", nil, id))
			if unreadable.Code != missing.Code || unreadable.Body.String() != missing.Body.String() || store.operation != "" {
				t.Fatalf("%s of %q: status=%d body=%q operation=%q", name, id, unreadable.Code, unreadable.Body.String(), store.operation)
			}
		}
	}

	invalid := httptest.NewRecorder()
	handler.bulkUpdate(invalid, currentNotificationAPIRequest(
		http.MethodPut, "/", strings.NewReader(`{"ids":[1]}`), "",
	))
	if invalid.Code != http.StatusBadRequest || strings.Contains(invalid.Body.String(), "validation") {
		t.Fatalf("invalid response status=%d body=%q", invalid.Code, invalid.Body.String())
	}
}

func TestCurrentNotificationRouteBindsEveryMethodToCurrentPermission(t *testing.T) {
	tests := []struct {
		method     string
		path       string
		permission string
		body       string
	}{{http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007?only_total=true", CurrentNotificationsListPermission, ""},
		{http.MethodPut, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", CurrentNotificationUpdatePermission, `{"ids":[],"is_seen":true}`},
		{http.MethodDelete, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", CurrentNotificationDeletePermission, `{"ids":[]}`},
		{http.MethodGet, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-4000-8000-000000000015", CurrentNotificationDetailsPermission, ""},
		{http.MethodPut, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-4000-8000-000000000015", CurrentNotificationUpdatePermission, ""},
		{http.MethodDelete, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-4000-8000-000000000015", CurrentNotificationDeletePermission, ""},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			store := &currentNotificationStoreStub{}
			route := newCurrentNotificationAPITestRoute(t, store, test.permission)
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			authtest.SignIn(request, "00000000-0000-0000-0000-000000000042")
			request.RemoteAddr = "10.0.0.8:43120"
			response := httptest.NewRecorder()
			route.ServeHTTP(response, request)
			if response.Code < 200 || response.Code >= 300 || store.userID != objectids.UserIDFromTestNumber(42) {
				t.Fatalf("status=%d user=%s operation=%q body=%s", response.Code, store.userID, store.operation, response.Body.String())
			}
		})
	}
}

func TestCurrentNotificationRouteRejectsCrossProjectPermission(t *testing.T) {
	store := &currentNotificationStoreStub{}
	route := newCurrentNotificationAPITestRoute(t, store, "different.permission")
	request := httptest.NewRequest(http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", nil)
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000042")
	request.RemoteAddr = "10.0.0.8:43120"
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || store.operation != "" {
		t.Fatalf("status=%d operation=%q body=%s", response.Code, store.operation, response.Body.String())
	}
}

type currentNotificationPrincipalValidatorFunc func(context.Context, auth.User) (auth.User, error)

func (function currentNotificationPrincipalValidatorFunc) ValidatePrincipal(
	ctx context.Context,
	user auth.User,
) (auth.User, error) {
	return function(ctx, user)
}

func newCurrentNotificationAPITestRoute(
	t *testing.T,
	store notificationapp.Store,
	permission string,
) *CurrentNotificationAPIRoute {
	t.Helper()
	route, err := NewCurrentNotificationAPIRoute(
		store,
		apimw.AuthConfig{
			PrincipalValidator: currentNotificationPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
				if user.ID != "00000000-0000-0000-0000-000000000042" {
					return auth.User{}, errors.New("unexpected user")
				}
				return user, nil
			}),
			FormSessions: authtest.FormSessions{},
		},
		currentNotificationPermissionResolver{userID: objectids.UserIDFromTestNumber(42), permissions: []string{permission}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func currentNotificationAPIRequest(
	method,
	target string,
	body io.Reader,
	notificationID string,
) *http.Request {
	request := httptest.NewRequest(method, target, body)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000042"}))
	if notificationID == "" {
		return request
	}
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("notificationID", notificationID)
	return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
}

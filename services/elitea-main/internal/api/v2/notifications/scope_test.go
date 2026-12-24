package notifications

// A platform notification (no project in the database, shared 0316, issue
// 2485) reaches the wire as project_id 0 and scope "platform" on every read:
// the list, the delta, a single read, a mark-seen and the event stream. A
// project row keeps its project and reads scope "project". Client contract
// 1.75 keeps project_id a required integer (owner decision 2026-12-06), so
// a client before 1.75 still parses the row.

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

func scopeFixtures() []notificationapp.Notification {
	createdAt := time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC)
	return []notificationapp.Notification{
		{
			ID: 21, UUID: "1b0c6f3e-6e3e-4c43-9b1e-6a3c2b8a0e21", UserID: 42,
			Meta: json.RawMessage(`{"message":"Your token expires"}`), EventType: "personal_access_token_expiring",
			CreatedAt: createdAt,
		},
		{
			ID: 22, UUID: "1b0c6f3e-6e3e-4c43-9b1e-6a3c2b8a0e22", UserID: 42, ProjectID: testProjectRef(objectids.ProjectIDFromInt64(9)),
			Meta: json.RawMessage(`{"message":"Run finished"}`), EventType: "run_finished",
			CreatedAt: createdAt,
		},
	}
}

type scopedRow struct {
	ID        int32                `json:"id"`
	ProjectID *objectids.ProjectID `json:"project_id"`
	Scope     *string              `json:"scope"`
}

func assertScope(t *testing.T, row scopedRow, project objectids.ProjectID, scope string) {
	t.Helper()
	if row.ProjectID == nil || *row.ProjectID != project {
		t.Fatalf("row %d: project_id = %v, want %d (always present)", row.ID, row.ProjectID, project)
	}
	if row.Scope == nil || *row.Scope != scope {
		t.Fatalf("row %d: scope = %v, want %q", row.ID, row.Scope, scope)
	}
}

func TestPlatformNotificationsListAsProjectZeroWithScope(t *testing.T) {
	store := &currentNotificationStoreStub{count: 2, notifications: scopeFixtures()}
	handler := &currentNotificationAPIHandler{store: store}
	response := httptest.NewRecorder()
	handler.list(response, currentNotificationAPIRequest(http.MethodGet, "/", nil, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", response.Code, response.Body.String())
	}
	var listing struct {
		Rows []scopedRow `json:"rows"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil || len(listing.Rows) != 2 {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	assertScope(t, listing.Rows[0], 0, NotificationScopePlatform)
	assertScope(t, listing.Rows[1], 9, NotificationScopeProject)
	if strings.Contains(response.Body.String(), `"project_id":null`) {
		t.Fatalf("project_id must never be null on the wire: %s", response.Body.String())
	}
}

// A client marks a platform row seen the way it marks any row: the
// notification route of the project it is working in (the path project is
// authorization context; the row is found by user and id). No 0 in the path.
func TestAPlatformNotificationIsMarkedSeenThroughTheCallersProject(t *testing.T) {
	platform := scopeFixtures()[0]
	platform.IsSeen = true
	store := &currentNotificationStoreStub{notification: platform}
	handler := &currentNotificationAPIHandler{store: store}
	for name, call := range map[string]func(http.ResponseWriter, *http.Request){
		"details": handler.details, "mark seen": handler.markSeen,
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			call(response, currentNotificationAPIRequest(http.MethodPut, "/", nil, "21"))
			if response.Code != http.StatusOK || store.userID != 42 || store.notificationID != 21 {
				t.Fatalf("status=%d user/id=%d/%d body=%s", response.Code, store.userID, store.notificationID, response.Body.String())
			}
			var row scopedRow
			if err := json.Unmarshal(response.Body.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			assertScope(t, row, 0, NotificationScopePlatform)
		})
	}
}

func TestPlatformNotificationEventCarriesProjectZeroAndScope(t *testing.T) {
	for _, fixture := range scopeFixtures() {
		recorder := httptest.NewRecorder()
		event := notificationapp.Event{
			Cursor: int64(fixture.ID), UUID: fixture.UUID, ProjectID: fixture.ProjectID, UserID: fixture.UserID,
			Meta: fixture.Meta, EventType: fixture.EventType, CreatedAt: fixture.CreatedAt,
		}
		if err := writeCurrentNotificationEvent(recorder, event); err != nil {
			t.Fatalf("event %d: %v", fixture.ID, err)
		}
		body := recorder.Body.String()
		start := strings.Index(body, "data: ")
		if start < 0 {
			t.Fatalf("no data line: %q", body)
		}
		line := body[start+len("data: "):]
		line = line[:strings.Index(line, "\n")]
		var row scopedRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if fixture.ProjectID == nil {
			assertScope(t, row, 0, NotificationScopePlatform)
		} else {
			assertScope(t, row, objectids.ProjectIDFromInt64(fixture.ProjectID.Int64()), NotificationScopeProject)
		}
	}
}

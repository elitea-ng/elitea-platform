package notifications

// A platform notification (no project in the database, shared 0316, issue
// 2485) reaches the wire as project_id null and scope "platform" on every read:
// the list, the delta, a single read, a mark-seen and the event stream. A
// project row keeps its project and reads scope "project". Client contract
// 1.75 names the project by its GUID; a platform row has none (null).

import (
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

func scopeFixtures() []notificationapp.Notification {
	createdAt := time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC)
	return []notificationapp.Notification{
		{
			ID: objectids.V4FromTestNumber[objectids.NotificationID](21), UserID: objectids.UserIDFromTestNumber(42),
			Meta: json.RawMessage(`{"message":"Your token expires"}`), EventType: "personal_access_token_expiring",
			CreatedAt: createdAt,
		},
		{
			ID: objectids.V4FromTestNumber[objectids.NotificationID](22), UserID: objectids.UserIDFromTestNumber(42), ProjectID: testProjectRef(objectids.ProjectIDFromTestNumber(9)),
			Meta: json.RawMessage(`{"message":"Run finished"}`), EventType: "run_finished",
			CreatedAt: createdAt,
		},
	}
}

type scopedRow struct {
	ID        objectids.NotificationID `json:"id"`
	ProjectID *objectids.ProjectID     `json:"project_id"`
	Scope     *string                  `json:"scope"`
}

func assertScope(t *testing.T, row scopedRow, project *objectids.ProjectID, scope string) {
	t.Helper()
	if (row.ProjectID == nil) != (project == nil) || (project != nil && *row.ProjectID != *project) {
		t.Fatalf("row %s: project_id = %v, want %v", row.ID, row.ProjectID, project)
	}
	if row.Scope == nil || *row.Scope != scope {
		t.Fatalf("row %s: scope = %v, want %q", row.ID, row.Scope, scope)
	}
}

func TestPlatformNotificationsListWithNullProjectAndScope(t *testing.T) {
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
	assertScope(t, listing.Rows[0], nil, NotificationScopePlatform)
	assertScope(t, listing.Rows[1], testProjectRef(objectids.ProjectIDFromTestNumber(9)), NotificationScopeProject)
	if strings.Count(response.Body.String(), `"project_id":null`) != 1 {
		t.Fatalf("exactly the platform row has a null project_id: %s", response.Body.String())
	}
}

// A client marks a platform row seen the way it marks any row: the
// notification route of the project it is working in (the path project is
// authorization context; the row is found by user and id). No project id of 0 in the path.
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
			call(response, currentNotificationAPIRequest(http.MethodPut, "/", nil, "00000000-0000-4000-8000-000000000021"))
			if response.Code != http.StatusOK || store.userID != objectids.UserIDFromTestNumber(42) || store.notificationID != objectids.V4FromTestNumber[objectids.NotificationID](21) {
				t.Fatalf("status=%d user/id=%s/%s body=%s", response.Code, store.userID, store.notificationID, response.Body.String())
			}
			var row scopedRow
			if err := json.Unmarshal(response.Body.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			assertScope(t, row, nil, NotificationScopePlatform)
		})
	}
}

func TestPlatformNotificationEventCarriesNullProjectAndScope(t *testing.T) {
	for index, fixture := range scopeFixtures() {
		recorder := httptest.NewRecorder()
		event := notificationapp.Event{
			Cursor: int64(index + 1), ID: fixture.ID, ProjectID: fixture.ProjectID, UserID: fixture.UserID,
			Meta: fixture.Meta, EventType: fixture.EventType, CreatedAt: fixture.CreatedAt,
		}
		if err := writeCurrentNotificationEvent(recorder, event); err != nil {
			t.Fatalf("event %s: %v", fixture.ID, err)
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
			assertScope(t, row, nil, NotificationScopePlatform)
		} else {
			assertScope(t, row, fixture.ProjectID, NotificationScopeProject)
		}
	}
}

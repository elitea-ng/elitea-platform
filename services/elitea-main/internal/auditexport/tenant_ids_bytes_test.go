package auditexport

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// An exported record is part of a receiver's contract, and a chain link signs
// it. The project and application ids of the mappers are written as the
// lower-case GUID text, whatever Go type holds them, and the platform has none.
func TestExportedRecordsWriteIDsAsGUIDs(t *testing.T) {
	project := objectids.V4FromTestNumber[objectids.ProjectID](42)
	application := objectids.V4FromTestNumber[objectids.ApplicationID](11)
	t.Run("run step", func(t *testing.T) {
		raw, err := json.Marshal(FromRunStep(runStepRecord(t, func(r *runevidence.Record) {
			r.ProjectID, r.ApplicationID = project, &application
		})))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"tenant":{"project_id":"` + project.String() + `"}`, `"application_id":"` + application.String() + `",`, `"release_id":"` + objectids.V4FromTestNumber[objectids.ReleaseID](12).String() + `",`} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("run step record lacks %s:\n%s", want, raw)
			}
		}
	})
	t.Run("admin audit row", func(t *testing.T) {
		guid, user, entity := uuid.UUID(project), objectids.UserIDFromTestNumber(7), int64(9)
		row := AuditRow{ID: 5, Timestamp: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), UserGUID: &user, ProjectGUID: &guid,
			EventType: "api", Action: "PUT /x", EntityType: "toolkit", EntityID: &entity}
		event := FromAuditRow(row)
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"tenant":{"project_id":"`+project.String()+`"}`) || !strings.Contains(string(raw), `"target":{"type":"toolkit","id":"9"`) {
			t.Fatalf("admin audit record: %s", raw)
		}
		row.ProjectGUID = nil
		raw, _ = json.Marshal(FromAuditRow(row))
		if !strings.Contains(string(raw), `"tenant":{"project_id":null}`) {
			t.Fatalf("a row with no project must keep a null tenant: %s", raw)
		}
		cef := CEFLine(event)
		if !strings.Contains(cef, "eliteaProjectId="+project.String()) {
			t.Fatalf("the CEF line must carry the project as a GUID: %s", cef)
		}
	})
}

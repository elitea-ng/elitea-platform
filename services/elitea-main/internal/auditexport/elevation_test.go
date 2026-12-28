package auditexport

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// An admin.elevation event (ADR-0059 R2.3) is exported with its step under
// details.elevation, for every action of the list, and conforms to
// elitea.audit.v2.
func TestAdminElevationIsExportedWithItsStep(t *testing.T) {
	schema := compileSchema(t)
	const elevationID = "0b7c2d4e-0000-4000-8000-000000000001"
	for _, action := range securityaudit.ElevationActions() {
		t.Run(string(action), func(t *testing.T) {
			change := securityaudit.ElevationChange{
				Action: action, Source: securityaudit.ElevationSourceConsole, ElevationID: elevationID, UserID: objectids.UserIDFromTestNumber(42),
				Level: "super_admin", Path: "approved", ReasonCode: "identity_outage",
				ExpiresAt: time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC),
			}
			switch action {
			case securityaudit.ElevationEnded, securityaudit.ElevationExpired:
				change.EndReason = "holder"
			case securityaudit.ElevationNoteAdded:
				change.NoteID, change.NoteLength = "note-1", 40
			case securityaudit.ElevationCredentialIssued, securityaudit.ElevationCredentialRevoked:
				change = securityaudit.ElevationChange{Action: action, Source: securityaudit.ElevationSourceOperator,
					CredentialID: "cred-1"}
			case securityaudit.ElevationCredentialUsed:
				change.CredentialID = "cred-1"
			case securityaudit.ElevationLocalAdminSignin:
				change = securityaudit.ElevationChange{Action: action, Source: securityaudit.ElevationSourceConsole, UserID: objectids.UserIDFromTestNumber(42)}
			}
			record := securityRecord(t, securityaudit.TypeAdminElevation, func(e *securityaudit.SecurityEvent) {
				built := securityaudit.NewAdminElevation(securityaudit.AdminElevation{ActorUserID: objectids.UserIDFromTestNumber(7), Change: change})
				built.ID, built.Source, built.Time = e.ID, e.Source, e.Time
				*e = built
			})
			event, err := FromSecurityRecord(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := validate(t, schema, event); err != nil {
				t.Fatalf("admin.elevation does not conform to elitea.audit.v2: %v", err)
			}
			details, ok := event.Details.(SecurityAuditDetails)
			if !ok || details.Elevation == nil {
				t.Fatalf("details = %#v, want the elevation step", event.Details)
			}
			if details.Elevation.Action != string(action) || details.Elevation.Source != change.Source {
				t.Fatalf("elevation = %+v", details.Elevation)
			}
			if (details.Elevation.NoteLength != nil) != (action == securityaudit.ElevationNoteAdded) {
				t.Fatalf("note_length = %v on %s", details.Elevation.NoteLength, action)
			}
			if event.Action != action.EventAction() {
				t.Fatalf("action = %q", event.Action)
			}
		})
	}
}

// An elevation entry written by 8.x names its person by number. It is exported
// like the others, without the number, and conforms to the schema.
func TestAnElevationEntryOfV8IsExportedWithoutItsNumber(t *testing.T) {
	const written = `{"specversion":"1.0","id":"0192f0c1-7b6e-7c3a-8f00-00000000000a","source":"elitea-main/test",` +
		`"type":"ai.elitea.security.v1.admin.elevation","subject":"elevation/0b7c2d4e-0000-4000-8000-000000000001",` +
		`"time":"2026-11-24T09:00:00Z","datacontenttype":"application/json","dataschema":"urn:elitea:security-audit:v1",` +
		`"partitionkey":"0","sequence":"00000000000000000005","ocsfclassuid":3005,"ocsfcategoryuid":3,` +
		`"data":{"tenant_project_id":0,"action":"admin.elevation.started","effect":"allow",` +
		`"reasons":["action:started","source:console"],"principal_ref":"user:7","actor_chain":[],` +
		`"resource_type":"user","resource_id":"45","authorization_epoch":0,"revocation_epoch":0,` +
		`"elevation":{"action":"started","source":"console","elevation_id":"0b7c2d4e-0000-4000-8000-000000000001",` +
		`"user_id":45,"level":"admin","path":"approved","reason_code":"incident"}}}`
	event, err := FromSecurityRecord(securityaudit.Record{
		Seq: 105, PartitionKey: "0", PartitionSeq: 5, EventID: "0192f0c1-7b6e-7c3a-8f00-00000000000a",
		EventType: securityaudit.TypeAdminElevation, Event: []byte(written), CreatedAt: time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(t, compileSchema(t), event); err != nil {
		t.Fatalf("does not conform to elitea.audit.v2: %v", err)
	}
	details, ok := event.Details.(SecurityAuditDetails)
	if !ok || details.Elevation == nil || details.Elevation.Action != "started" || !details.Elevation.UserID.IsZero() {
		t.Fatalf("details = %#v", event.Details)
	}
}

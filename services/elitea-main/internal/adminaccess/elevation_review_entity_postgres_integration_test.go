package adminaccess_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// A change made under an elevation names its entity by GUID or by number. The
// review reads the GUID of a row that has one, the number as text of a row that
// has only a number, and nothing for a row that names none.
func TestElevationAuditRowsReadTheEntityAsAGUIDOrANumberText(t *testing.T) {
	db := dbtest.New(t)
	ctx := t.Context()
	elevation := uuid.New()
	const guid = "0a0b0c0d-0000-4000-8000-00000000000e"
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	for minute, row := range []struct{ kind, number, guid any }{
		{"agent", nil, guid},
		{"user", 42, nil},
		{nil, nil, nil},
	} {
		db.Exec(t, `
INSERT INTO centry.audit_events (timestamp, event_type, action, elevation_id, entity_type, entity_id, entity_guid)
VALUES ($1, 'api', $2, $3, $4, $5, $6)`, at.Add(time.Duration(minute)*time.Minute), "change", elevation, row.kind, row.number, row.guid)
	}
	rows, total, err := adminaccess.ElevationAuditRows(ctx, db.Pool, elevation, 10, 0)
	if err != nil || total != 3 || len(rows) != 3 {
		t.Fatalf("rows %d, total %d, err %v", len(rows), total, err)
	}
	got := []string{rows[0].EntityID, rows[1].EntityID, rows[2].EntityID}
	want := []string{guid, "42", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entity ids = %q, want %q", got, want)
		}
	}
}

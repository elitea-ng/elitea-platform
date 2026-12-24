package eliteacore_test

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

// A span names the entity of its row: the kind, and the GUID of an entity that
// has one or the number as text of one that keeps its number.
func TestAuditSpansCarryTheEntityTypeAndTheEntityID(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	const guid = "0a0b0c0d-0000-4000-8000-00000000000e"
	for _, row := range []struct {
		action, kind string
		number       any
		guid         any
	}{
		{"by guid", "agent", nil, guid},
		{"by number", "user", 42, nil},
		{"by neither", nil, nil, nil},
	} {
		if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, entity_type, entity_id, entity_guid, is_error)
VALUES ($1, 'api', $2, $3, $4, $5, false)`,
			baseInstant, row.action, row.kind, row.number, row.guid); err != nil {
			t.Fatalf("seed audit event: %v", err)
		}
	}
	type entityRow struct {
		Action     string  `json:"action"`
		EntityType *string `json:"entity_type"`
		EntityID   *string `json:"entity_id"`
	}
	listing := decodeOK[struct {
		Rows []entityRow `json:"rows"`
	}](t, auditGet(t, router, "/elitea_core/audit/administration?"+withSeedWindow("limit=50")), "GET audit")
	text := func(value *string) string {
		if value == nil {
			return "<none>"
		}
		return *value
	}
	got := map[string][2]string{}
	for _, row := range listing.Rows {
		got[row.Action] = [2]string{text(row.EntityType), text(row.EntityID)}
	}
	want := map[string][2]string{
		"by guid":    {"agent", guid},
		"by number":  {"user", "42"},
		"by neither": {"<none>", "<none>"},
	}
	for action, pair := range want {
		if got[action] != pair {
			t.Errorf("span %q entity = %v, want %v", action, got[action], pair)
		}
	}
}

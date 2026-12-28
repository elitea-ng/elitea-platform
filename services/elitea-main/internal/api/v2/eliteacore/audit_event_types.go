package eliteacore

// The Audit Trail event-type read (ADR-0058 E10.8, issue 3646):
// GET /api/v2/console/audit/event_types answers the vocabulary of
// centry.audit_events, audit.Vocabulary: every type of audit.EventTypes with
// its tab and label key, then the legacy types the user tab keeps showing,
// marked legacy. The page's type filter lists it, and the trail's reads
// refuse an event_type outside it (parseAuditRequest). It reads no table.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// auditEventTypesBody is the read's answer.
type auditEventTypesBody struct {
	EventTypes []audit.VocabularyEntry `json:"event_types"`
}

// AuditEventTypes serves GET /api/v2/console/audit/event_types, behind the
// Audit Trail permission (models.admin.audit_trail.view) like the trail's
// reads.
func AuditEventTypes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, auditEventTypesBody{EventTypes: audit.Vocabulary()})
}

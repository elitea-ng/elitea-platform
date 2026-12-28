package applications

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// WithAuditRecorder makes the version saves record a change of "Use project
// skills" (ADR-0050 amendment 3, decision 8). The version routes are content
// routes the audit middleware does not cover, so the event is written here.
func (h *Handler) WithAuditRecorder(recorder audit.Recorder) *Handler {
	h.audit = recorder
	return h
}

// checkProjectSkillsSetting refuses a body whose meta.use_project_skills is
// not a boolean.
func checkProjectSkillsSetting(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if err := projectskills.Check(meta); err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return false
	}
	// "Keep ready" of the modules (ADR-0073) is checked on the same routes.
	if err := keepready.Check(meta); err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return false
	}
	return true
}

// statedProjectSkills answers the value a body's meta states for the
// setting, and whether it states one.
func statedProjectSkills(body map[string]any) (on, stated bool) {
	meta, _ := body["meta"].(map[string]any)
	if _, present := meta[projectskills.MetaKey]; !present {
		return false, false
	}
	return projectskills.Enabled(meta), true
}

// latestProjectSkills reads "Use project skills" of the application's newest
// version: what a new version made from it carries unless it changes it. Off
// when there is none or it cannot be read.
func (h *Handler) latestProjectSkills(ctx context.Context, projectID, applicationID string) bool {
	schema, ok := tenantSchema(projectID)
	if h.pool == nil || !ok {
		return false
	}
	var on bool
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(meta -> $2 = 'true'::jsonb, false) FROM %s.application_versions
		  WHERE application_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, schema),
		applicationID, projectskills.MetaKey).Scan(&on)
	return err == nil && on
}

// recordProjectSkillsChange writes the audit event of a change of the
// setting: the person, the agent version and the new value.
func (h *Handler) recordProjectSkillsChange(ctx context.Context, actorID objectids.UserID, projectID, versionID string, on bool) {
	if h.audit == nil {
		return
	}
	value := "off"
	if on {
		value = "on"
	}
	project, projectOK := objectids.Param[objectids.ProjectID](projectID)
	version, _ := objectids.Param[objectids.ApplicationVersionID](versionID)
	// The audit row names the version by its GUID, in EntityGUID.
	event := audit.Event{
		Timestamp: time.Now().UTC(), UserGUID: audit.UserGUID(actorID), EventType: audit.EventTypeAPI,
		Action:     "Turned " + value + " \"Use project skills\" in an agent version",
		EntityType: "application_version", EntityGUID: audit.GUID(version),
	}
	if projectOK {
		event.ProjectID = &project
	}
	h.audit.Record(ctx, event)
}

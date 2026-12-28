package conversationskills

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// SettingsPath is the route of a conversation's skill setting.
const SettingsPath = "/conversation_skill_settings/prompt_lib/{projectID}/{conversationID}"

type settingsBody struct {
	ModelSkills *bool `json:"model_skills"`
}

// UpdateSettings serves PUT: the conversation's "Let the model use project
// skills" (ADR-0050 amendment 3, decision 3). Off means the conversation's
// turns get their pins and picks only, whichever agent or model answers. It
// follows the message-write rule, as a pin does: the setting steers every
// later turn. Every change is audited with the new value (decision 8).
func (h *Handler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	projectID, conversationID := chi.URLParam(r, "projectID"), chi.URLParam(r, "conversationID")
	if err := h.authorizeWrite(r.Context(), projectID, conversationID); err != nil {
		apierr.Write(w, err)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(raw) > maxBodyBytes {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	var body settingsBody
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.More() || body.ModelSkills == nil {
		apierr.Write(w, apierr.BadRequest("the body must be {\"model_skills\": true|false}"))
		return
	}
	conversation, err := h.repo.SetModelSkills(r.Context(), projectID, conversationID, *body.ModelSkills)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	value := "off"
	if *body.ModelSkills {
		value = "on"
	}
	audit.Annotate(r.Context(), audit.Annotation{
		Action:     "Turned " + value + " \"Let the model use project skills\" in a conversation",
		EntityType: "conversation", EntityGUID: audit.GUID(conversation),
	})
	writeJSON(w, http.StatusOK, map[string]any{"model_skills": *body.ModelSkills})
}

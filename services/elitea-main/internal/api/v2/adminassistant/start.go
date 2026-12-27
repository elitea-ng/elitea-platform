package adminassistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// MaxMessageBytes bounds the text of one turn.
const MaxMessageBytes = 8 * 1024

// conversationSource marks the conversation of a panel in the hidden project.
const conversationSource = "console_assistant"

// StartUseCase is the agent execution entry point a turn is started with: the
// same use case every chat start goes through, narrowed to the one method used.
type StartUseCase interface {
	StartCurrentApplication(context.Context, agentexecutionapp.CurrentApplicationStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error)
}

// ModelCatalog is the catalogue of models the hidden project may use, read the
// way the start of any agent reads it.
type ModelCatalog interface {
	Get(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error)
}

// CancelUseCase is the stop of a run, the one the chat's stop route runs. The
// start route calls it for a run whose turn could not be bound.
type CancelUseCase interface {
	Cancel(context.Context, agentexecutionapp.CurrentAgentCancelRequest) (agentexecutionapp.CurrentAgentCancelOutcome, error)
}

// ChatStore adds the participants of a conversation. A participant that is
// there already answers its own id, so the call is safe to repeat and to make
// from two replicas.
type ChatStore interface {
	AddParticipants(ctx context.Context, projectID, conversationID string, bodies []map[string]any) ([]objectids.ParticipantID, error)
}

// StartRequest is the body of a turn.
type StartRequest struct {
	Message string `json:"message"`
}

// StartResponse is the answer to a started turn. The events are read from
// EventsURL only: the generic chat routes refuse the hidden project.
type StartResponse struct {
	TurnID      string `json:"turn_id"`
	ExecutionID string `json:"execution_id"`
	EventsURL   string `json:"events_url"`
}

// Start starts one turn of an open panel. The order is the point:
//
//  1. the same checks as the opening, except the recent sign-in (made once, at
//     the opening);
//  2. the agent, the panel's conversation and the participants, all idempotent
//     and safe from two replicas;
//  3. the turn row, then the start of the run, then the bind of the run to the
//     turn.
//
// A run is redeemed for its grant by the turn's execution. When the worker
// redeems before the bind below is written, the redemption binds the person's
// own unbound turn itself (assistantgrant.IssueForExecution), so no retry is
// needed. When the start or the bind fails, the turn is dropped: a run with no
// turn finds no grant to redeem and ends by itself, and a panel that is closed
// issues none either.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, person, state, project, ok := h.admit(w, r, false)
	if !ok {
		return
	}
	panelID := chi.URLParam(r, "panelID")
	if !validUUID(panelID) || h.cfg.Start == nil || h.cfg.Chat == nil {
		h.refuse(r, principal, "turn_not_started")
		writeFault(w, http.StatusNotFound, faults.AdminAssistantPanelClosed)
		return
	}
	var body StartRequest
	r.Body = http.MaxBytesReader(w, r.Body, MaxMessageBytes+1024)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Message) == "" ||
		len(body.Message) > MaxMessageBytes || !utf8.ValidString(body.Message) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The message is empty or too long."})
		return
	}

	agent, err := EnsureAgent(ctx, h.cfg.Pool, project, person, state.AssistantModel)
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the agent could not be made", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	conversation, err := h.conversation(ctx, project, panelID, person)
	if errors.Is(err, assistantgrant.ErrPanelClosed) {
		h.refuse(r, principal, "panel_closed")
		writeFault(w, http.StatusConflict, faults.AdminAssistantPanelClosed)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the conversation could not be made", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	target, err := h.participants(ctx, project, conversation, person, agent)
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the participants could not be added", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}

	turn, err := assistantgrant.AddTurn(ctx, h.cfg.Pool, panelID, person)
	if errors.Is(err, assistantgrant.ErrPanelClosed) {
		h.refuse(r, principal, "panel_closed")
		writeFault(w, http.StatusConflict, faults.AdminAssistantPanelClosed)
		return
	}
	if errors.Is(err, assistantgrant.ErrTurnPending) {
		// One turn at a time: the panel's last turn has no run yet.
		writeFault(w, http.StatusConflict, faults.AdminAssistantTurnPending)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the turn could not be recorded", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	outcome, err := h.cfg.Start.StartCurrentApplication(ctx, agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID: project, ActorUserID: person, ConversationUUID: conversation,
		TargetParticipantID: target, QuestionID: uuid.NewString(), UserInput: body.Message,
	})
	if err != nil {
		h.dropTurn(ctx, turn)
		// The start may fail after the run was enqueued, and the worker may have
		// bound the turn already (the redemption does): the run is stopped and its
		// grant ends, so nothing goes on behind the 502 the person sees.
		if outcome.ExecutionID != "" || outcome.ResponseMessageID != "" {
			h.endTurn(ctx, project, person, turn, outcome.ResponseMessageID)
		}
		slog.ErrorContext(ctx, "console assistant: the run could not be started", "error", err)
		writeFault(w, http.StatusBadGateway, faults.AdminAssistantNotReady)
		return
	}
	if err := assistantgrant.BindExecution(ctx, h.cfg.Pool, turn, outcome.ExecutionID); err != nil {
		// The run exists and the turn does not know it. Dropping the turn means
		// the run's redemption finds nothing, so it gets no grant; the run is then
		// stopped through the chat's own stop use case, so it does not go on
		// without tools. When no stop is wired, or it fails, the run still has no
		// grant and can call nothing: it ends when the worker's redemption is
		// refused, and at the latest with the deadline of the execution.
		h.dropTurn(ctx, turn)
		h.stopRun(ctx, project, person, outcome.ResponseMessageID)
		slog.ErrorContext(ctx, "console assistant: the run could not be bound to its turn", "error", err)
		writeFault(w, http.StatusServiceUnavailable, faults.AdminAssistantNotReady)
		return
	}
	if err := assistantgrant.NoteResponse(ctx, h.cfg.Pool, turn, outcome.ResponseMessageID); err != nil {
		slog.ErrorContext(ctx, "console assistant: the answer message of the turn could not be noted", "error", err)
	}
	writeJSON(w, http.StatusAccepted, StartResponse{
		TurnID: turn, ExecutionID: outcome.ExecutionID,
		EventsURL: "/api/v2/console/assistant/turns/" + project.String() + "/" + outcome.ExecutionID + "/events",
	})
}

// modelReady is true when the turn has a model to run on. An empty
// assistant_model means the platform's default, resolved by the start's own
// rule (CatalogDefaultModel is the fallback resolveCurrentAgentModel makes); a
// named model must be in the catalogue now. A named model that is gone is NOT
// replaced by the default: the administrator named a model, perhaps because it
// is internal, and the answer is "not ready" until they change the setting.
func (h *Handler) modelReady(ctx context.Context, project objectids.ProjectID, model string) bool {
	if h.cfg.Models == nil {
		return false
	}
	catalog, err := h.cfg.Models.Get(ctx, configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: project,
		PublicProjectID: h.cfg.PublicProject, IncludeShared: true,
	})
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: the model catalogue could not be read", "error", err)
		return false
	}
	if model != "" {
		_, found := agentexecutionapp.CatalogModelByName(catalog, model, project, h.cfg.PublicProject)
		return found
	}
	_, found := agentexecutionapp.CatalogDefaultModel(catalog, project, h.cfg.PublicProject)
	return found
}

// stopRun stops a run whose turn could not be bound; a failure is logged only.
func (h *Handler) stopRun(ctx context.Context, project objectids.ProjectID, person objectids.UserID, responseMessageID string) {
	if h.cfg.Cancel == nil || responseMessageID == "" {
		return
	}
	_, err := h.cfg.Cancel.Cancel(context.WithoutCancel(ctx), agentexecutionapp.CurrentAgentCancelRequest{
		ProjectID: project, ActorUserID: person, ResponseMessageID: responseMessageID,
	})
	if err != nil {
		slog.ErrorContext(ctx, "console assistant: a run without a turn could not be stopped", "error", err)
	}
}

// endTurn ends the grant of a turn and stops its run.
func (h *Handler) endTurn(ctx context.Context, project objectids.ProjectID, person objectids.UserID, turn, responseMessageID string) {
	if _, err := assistantgrant.Revoke(context.WithoutCancel(ctx), h.cfg.Pool, turn, assistantgrant.Ended); err != nil {
		slog.ErrorContext(ctx, "console assistant: the grant of a failed turn could not be ended", "error", err)
	}
	h.stopRun(ctx, project, person, responseMessageID)
}

// stopRuns stops the runs of a panel that closed, best effort: the grants of the
// panel ended with the close in any case.
func (h *Handler) stopRuns(ctx context.Context, runs []assistantgrant.Running) {
	StopRuns(ctx, h.cfg.Pool, h.cfg.Cancel, runs)
}

// StopRuns stops runs that may still go on in a panel that closed, in the hidden
// project, through the chat's own stop. A failure is logged only.
func StopRuns(ctx context.Context, pool *pgxpool.Pool, cancel CancelUseCase, runs []assistantgrant.Running) {
	if cancel == nil || pool == nil || len(runs) == 0 {
		return
	}
	project, ready, err := assistantproject.ID(ctx, pool)
	if err != nil || !ready {
		return
	}
	for _, run := range runs {
		if _, err := cancel.Cancel(context.WithoutCancel(ctx), agentexecutionapp.CurrentAgentCancelRequest{
			ProjectID: project, ActorUserID: run.Person, ResponseMessageID: run.ResponseMessageID,
		}); err != nil {
			slog.ErrorContext(ctx, "console assistant: a run of a closed panel could not be stopped", "error", err)
		}
	}
}

func (h *Handler) dropTurn(ctx context.Context, turn string) {
	// The request may be over; the drop must not depend on it.
	if err := assistantgrant.DropTurn(context.WithoutCancel(ctx), h.cfg.Pool, turn); err != nil {
		slog.ErrorContext(ctx, "console assistant: a turn that no run owns could not be dropped", "error", err)
	}
}

// conversation returns the panel's conversation, made once under the panel row.
func (h *Handler) conversation(ctx context.Context, project objectids.ProjectID, panelID string, person objectids.UserID) (string, error) {
	var id string
	err := pgx.BeginFunc(ctx, h.cfg.Pool, func(tx pgx.Tx) error {
		var err error
		id, err = assistantgrant.PanelConversation(ctx, tx, panelID, person, func(ctx context.Context) (string, error) {
			var made string
			err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (name, is_private, author_id, meta, source, created_at)
VALUES ('Console assistant', TRUE, $1, $2::jsonb, $3, now() AT TIME ZONE 'utc') RETURNING id::text`,
				tenantschema.QuoteOrInvalid(project.String())),
				person, `{"is_hidden": true, "conversation_type": "console_assistant"}`, conversationSource).Scan(&made)
			return made, err
		})
		return err
	})
	return id, err
}

// participants adds the person and the agent and answers the agent's id.
func (h *Handler) participants(ctx context.Context, project objectids.ProjectID, conversation string, person objectids.UserID, agent Agent) (objectids.ParticipantID, error) {
	ids, err := h.cfg.Chat.AddParticipants(ctx, project.String(), conversation, []map[string]any{
		{"entity_name": "user", "entity_meta": map[string]any{"id": person, "project_id": project}},
		{
			"entity_name": "application",
			"entity_meta": map[string]any{"id": agent.ApplicationID, "project_id": project},
			"entity_settings": map[string]any{
				"version_id": agent.VersionID.String(), "agent_type": agent.AgentType,
				"variables": []any{}, "icon_meta": map[string]any{},
			},
		},
	})
	if err != nil {
		return objectids.ParticipantID{}, err
	}
	if len(ids) != 2 {
		return objectids.ParticipantID{}, fmt.Errorf("console assistant: %d participants answered, want 2", len(ids))
	}
	return ids[1], nil
}

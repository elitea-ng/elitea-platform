// Package discoveryclearances serves what a person allowed in one chat for the
// tools that the model found itself (ADR-0080, issue 5040): the list of the
// person's own answers and open questions, and the delete of one answer.
//
// An answer is written in one place only, where the decision on a card is
// recorded (repos.recordDiscoveryDecision). These routes cannot make one. Each
// person reads and deletes their own answers, also in a shared chat.
package discoveryclearances

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The routes.
const (
	ListPath   = "/conversation_discovery_clearances/prompt_lib/{projectID}/{conversationID}"
	DeletePath = "/conversation_discovery_clearance/prompt_lib/{projectID}/{conversationID}/{clearanceID}"
)

// Answer is one answer of the person that is kept for the chat.
type Answer struct {
	ID objectids.ObjectID `json:"id"`
	// Decision is allow_tool, allow_agent, consent or deny.
	Decision string `json:"decision"`
	// Kind is toolkit, or agent for an agent or a pipeline.
	Kind      string                          `json:"kind"`
	ToolkitID *objectids.ToolkitID            `json:"toolkit_id"`
	VersionID *objectids.ApplicationVersionID `json:"version_id"`
	// Name is the name of the toolkit or of the agent now, or empty when it is gone.
	Name string `json:"name"`
	// ToolName is empty for an answer about the whole toolkit or agent.
	ToolName  string    `json:"tool_name"`
	DecidedAt time.Time `json:"decided_at"`
}

// Question is an open question of the person: what the card of this call may
// offer.
type Question struct {
	ResponseMessageID objectids.ObjectID `json:"response_message_id"`
	ToolCallID        string             `json:"tool_call_id"`
	ToolkitName       string             `json:"toolkit_name"`
	ToolName          string             `json:"tool_name"`
	// AllowInChat: the card may offer "Allow in this chat".
	AllowInChat bool `json:"allow_in_chat"`
	// SignIn is the name of the person's own sign-in that the call would use for
	// the first time in this chat, or empty.
	SignIn string `json:"sign_in"`
	// OfferStop: it is the third question of the turn, or a later one.
	OfferStop bool `json:"offer_stop"`
}

// List is the answer of GET.
type List struct {
	Answers   []Answer   `json:"rows"`
	Questions []Question `json:"questions"`
}

// Repository is the storage, scoped to the caller.
type Repository interface {
	List(ctx context.Context, projectID, conversationID string) (List, error)
	Delete(ctx context.Context, projectID, conversationID string, id objectids.ObjectID) error
}

// Handler serves the routes.
type Handler struct {
	repo          Repository
	authorizeRead func(ctx context.Context, projectID, conversationID string) error
}

// NewHandler builds the handler. authorizeRead is the conversation read rule.
func NewHandler(repo Repository, authorizeRead func(ctx context.Context, projectID, conversationID string) error) *Handler {
	return &Handler{repo: repo, authorizeRead: authorizeRead}
}

// List serves GET.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	projectID, conversationID := chi.URLParam(r, "projectID"), chi.URLParam(r, "conversationID")
	if err := h.authorizeRead(r.Context(), projectID, conversationID); err != nil {
		apierr.Write(w, err)
		return
	}
	list, err := h.repo.List(r.Context(), projectID, conversationID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if list.Answers == nil {
		list.Answers = []Answer{}
	}
	if list.Questions == nil {
		list.Questions = []Question{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(list); err != nil {
		slog.WarnContext(r.Context(), "discovery clearances: the response was not written", "error", err)
	}
}

// Delete serves DELETE: the tool is asked for again from the next call.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID, conversationID := chi.URLParam(r, "projectID"), chi.URLParam(r, "conversationID")
	if err := h.authorizeRead(r.Context(), projectID, conversationID); err != nil {
		apierr.Write(w, err)
		return
	}
	id, ok := objectids.Param[objectids.ObjectID](chi.URLParam(r, "clearanceID"))
	if !ok {
		apierr.Write(w, apierr.NotFound("answer not found"))
		return
	}
	if err := h.repo.Delete(r.Context(), projectID, conversationID, id); err != nil {
		apierr.Write(w, err)
		return
	}
	audit.Annotate(r.Context(), audit.Annotation{
		Action: "Removed an answer for the tools of Auto-discovery from a conversation", EntityType: "conversation_discovery_clearance", EntityGUID: audit.GUID(id),
	})
	w.WriteHeader(http.StatusNoContent)
}

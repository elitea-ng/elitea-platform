package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

// RunStarted is the answer of Run now: the run was accepted and goes on in the
// background. The page follows it in the list (status, last run, reason).
type RunStarted struct {
	Status string `json:"status"`
}

// TurnFigure is one judged turn without a word of the chat.
type TurnFigure struct {
	ID              objectids.ObjectID `json:"id"`
	Label           string             `json:"label"`
	Status          string             `json:"status"`
	Reason          string             `json:"reason,omitempty"`
	Score           *float64           `json:"score"`
	DimensionScores map[string]float64 `json:"dimension_scores"`
	// HasText is true while a masked reading is kept; the text itself has its
	// own route and its own permission.
	HasText bool `json:"has_text"`
}

// RunFigures is the answer of the run read.
type RunFigures struct {
	ID          objectids.ObjectID `json:"id"`
	Mode        string             `json:"mode"`
	Trigger     string             `json:"trigger"`
	Status      string             `json:"status"`
	Outcome     string             `json:"outcome,omitempty"`
	Headline    *float64           `json:"headline"`
	JudgedTurns int                `json:"judged_turns"`
	Sampled     int                `json:"sampled_turns"`
	Fallback    string             `json:"fallback,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	ErrorCode   string             `json:"error_code,omitempty"`
	FinishedAt  *time.Time         `json:"finished_at"`
	CreatedAt   time.Time          `json:"created_at"`
	Turns       []TurnFigure       `json:"turns"`
}

// TurnReading is the masked text of one turn, for the evidence permission.
type TurnReading struct {
	ID        objectids.ObjectID `json:"id"`
	RunID     objectids.ObjectID `json:"run_id"`
	Rationale string             `json:"rationale"`
}

// seen answers whether the person may see the agent at all: the agent is
// watched in the project and not behind a folder the person cannot open.
func (h *Handler) seen(r *http.Request, projectID objectids.ProjectID, applicationID objectids.ApplicationID, viewer objectids.UserID) (agentmonitoring.Watched, bool, error) {
	list, err := h.store.ListWatchedFor(r.Context(), projectID, viewer)
	if err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	for _, w := range list {
		if w.ApplicationID == applicationID {
			return w, true, nil
		}
	}
	return agentmonitoring.Watched{}, false, nil
}

// applicationOf reads the agent GUID of the address. Text that is not a GUID
// answers like a GUID no agent has.
func applicationOf(w http.ResponseWriter, r *http.Request) (objectids.ApplicationID, bool) {
	id, ok := objectids.Param[objectids.ApplicationID](chi.URLParam(r, "applicationID"))
	if !ok {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return objectids.ApplicationID{}, false
	}
	return id, true
}

// objectsOf reads the named ids of the address. Text that is not a GUID answers
// like a GUID nothing has.
func objectsOf(w http.ResponseWriter, r *http.Request, names ...string) ([]objectids.ObjectID, bool) {
	out := make([]objectids.ObjectID, 0, len(names))
	for _, name := range names {
		id, ok := objectids.Param[objectids.ObjectID](chi.URLParam(r, name))
		if !ok {
			writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// RunNow serves POST: a run now of a watched agent, for the person who pressed
// it. It goes through the same scheduler, runner and gate as the routine, so
// the consent, the platform switch, the caps and the actor's access apply the
// same way; the person is the actor and is charged.
func (h *Handler) RunNow(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	if h.starter == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent monitoring runs are not available"})
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	application, ok := applicationOf(w, r)
	if !ok {
		return
	}
	user, ok := caller(w, r)
	if !ok {
		return
	}
	watched, found, err := h.seen(r, projectID, application, user)
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	if !found {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	// The run goes on when the browser or a proxy gives up waiting: a run that
	// lost its request would be cut off half way, and pressing the button again
	// would pay for the same turns twice. The runner bounds it (RunTimeout).
	// The refusals that can be told at once are told before the run is
	// accepted; the database applies the same guard again under the project
	// lock when the run is recorded, so two servers make one run.
	if err := h.store.RunNowRefusal(r.Context(), projectID, application); err != nil {
		h.refuseRun(r.Context(), w, err)
		return
	}
	target := agentmonitoring.Target{ProjectID: projectID, ApplicationID: application, Mode: watched.Mode, Actor: user}
	starter := h.starter
	// The run outlives this request: a closed connection must not end it.
	ctx := context.WithoutCancel(r.Context())
	h.spawn(func() {
		if _, err := starter.RunNow(ctx, target); err != nil &&
			!errors.Is(err, agentmonitoring.ErrRunInProgress) && !errors.Is(err, agentmonitoring.ErrRunTooSoon) &&
			!errors.Is(err, agentmonitoring.ErrDailyCap) {
			slog.ErrorContext(ctx, "agent monitoring: run now", "project_id", projectID, "application_id", target.ApplicationID, "error", err)
		}
	})
	writeJSON(w, http.StatusAccepted, RunStarted{Status: "accepted"})
}

func (h *Handler) refuseRun(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agentmonitoring.ErrRunInProgress):
		writeCode(w, http.StatusConflict, faults.MonitoringRunInProgress)
	case errors.Is(err, agentmonitoring.ErrRunTooSoon):
		writeCode(w, http.StatusTooManyRequests, faults.MonitoringRunTooSoon)
	default:
		h.internal(ctx, w, err)
	}
}

// RunFigures serves GET of one run: figures and codes only.
func (h *Handler) RunFigures(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	application, ok := applicationOf(w, r)
	if !ok {
		return
	}
	got, ok := objectsOf(w, r, "runID")
	if !ok {
		return
	}
	user, ok := caller(w, r)
	if !ok {
		return
	}
	if _, found, err := h.seen(r, projectID, application, user); err != nil {
		h.internal(r.Context(), w, err)
		return
	} else if !found {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	detail, err := h.store.RunDetail(r.Context(), projectID, application, got[0])
	if errors.Is(err, agentmonitoring.ErrRunNotFound) {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	out := RunFigures{
		ID: detail.Run.ID, Mode: detail.Run.Mode, Trigger: detail.Run.Trigger, Status: detail.Run.Status,
		Outcome: detail.Run.Outcome, Headline: detail.Run.Headline, JudgedTurns: detail.Run.Judged,
		Sampled: detail.Run.Sampled, Fallback: detail.Run.Fallback, Reason: detail.Run.Reason,
		ErrorCode: detail.Run.ErrorCode, FinishedAt: detail.Run.FinishedAt, CreatedAt: detail.Run.CreatedAt,
		Turns: make([]TurnFigure, 0, len(detail.Turns)),
	}
	for _, t := range detail.Turns {
		scores := t.DimensionScores
		if scores == nil {
			scores = map[string]float64{}
		}
		out.Turns = append(out.Turns, TurnFigure{
			ID: t.ID, Label: t.Label, Status: t.Status, Reason: t.Reason, Score: t.Score,
			DimensionScores: scores, HasText: t.HasText,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// TurnText serves GET of the masked text of one turn. It needs the evidence
// permission (the route's gate) and, now, a consent that still allows reading:
// a withdrawn consent or a switched-off platform setting suppresses the text at
// once, before the sweeper has erased it. The view is recorded first, and a
// view that cannot be recorded serves nothing.
func (h *Handler) TurnText(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	if h.viewed == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent monitoring evidence is not available"})
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	application, ok := applicationOf(w, r)
	if !ok {
		return
	}
	got, ok := objectsOf(w, r, "runID", "turnID")
	if !ok {
		return
	}
	user, ok := caller(w, r)
	if !ok {
		return
	}
	if _, found, err := h.seen(r, projectID, application, user); err != nil {
		h.internal(r.Context(), w, err)
		return
	} else if !found {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	consent, _, err := h.gate.Open(r.Context(), projectID)
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	if err := consent.Allows(); err != nil {
		var refusal *agentmonitoring.Refusal
		if errors.As(err, &refusal) {
			writeCode(w, http.StatusConflict, refusal.Code)
			return
		}
		h.internal(r.Context(), w, err)
		return
	}
	text, err := h.store.TurnText(r.Context(), projectID, application, got[0], got[1], consent.ID)
	if errors.Is(err, agentmonitoring.ErrRunNotFound) || (err == nil && text.Rationale == "") {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	if err := h.viewed.TurnViewed(r.Context(), agentmonitoring.TurnViewEvent{
		ProjectID: projectID, RunID: got[0], Viewer: user, ConversationUUID: text.ConversationUUID,
	}); err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, TurnReading{ID: text.TurnID, RunID: text.RunID, Rationale: text.Rationale})
}

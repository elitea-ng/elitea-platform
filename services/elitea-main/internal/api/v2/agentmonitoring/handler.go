// Package agentmonitoring serves project monitoring of agents (ADR-0040
// Amendment 1, issue 4129) under /api/v2/projects/{projectID}/agent_monitoring:
//
//	GET    /projects/{projectID}/agent_monitoring
//	    the Monitoring tab: the watched agents with status, score, trend, reason,
//	    mode and last run, the consent and the caps (monitoring.read)
//	GET    /projects/{projectID}/agent_monitoring/notice
//	    whether the chat must tell people that answers may be scored: one
//	    boolean, for everyone who can read chats of the project
//	PUT    /projects/{projectID}/agent_monitoring/agents/{applicationID}
//	    watch an agent, or change its mode (monitoring.manage); the 26th is
//	    refused with 409 monitoring.cap_reached
//	DELETE /projects/{projectID}/agent_monitoring/agents/{applicationID}
//	    stop watching it (monitoring.manage)
//	PUT    /projects/{projectID}/agent_monitoring/consent
//	    grant or revoke the project's consent to score agents from chat history
//	    (monitoring.consent, a signed-in browser session only)
//
// No response here has a field that can carry the text of a chat: figures,
// codes, labels and names of the project's own agents only. The permission
// gates are applied by Mount; a handler built without a store answers 503.
// Nothing here reads a chat turn: that is the turn reader's job alone.
package agentmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The permissions of A1.10, seeded by shared/0410.
const (
	PermissionRead    = "models.applications.evaluation.monitoring.read"
	PermissionManage  = "models.applications.evaluation.monitoring.manage"
	PermissionConsent = "models.applications.evaluation.monitoring.consent"
	PermissionAnalyze = "models.applications.evaluation.monitoring.analyze"
	// PermissionNotice is the chat's own list permission: the notice is for the
	// people whose chats may be scored, a viewer included, not for the
	// monitoring roles.
	PermissionNotice = "models.chat.conversations.list"
)

// The route patterns, relative to /api/v2.
const (
	OverviewPath = "/projects/{projectID}/agent_monitoring"
	AgentPath    = "/projects/{projectID}/agent_monitoring/agents/{applicationID}"
	NoticePath   = "/projects/{projectID}/agent_monitoring/notice"
	ConsentPath  = "/projects/{projectID}/agent_monitoring/consent"
	RunsPath     = "/projects/{projectID}/agent_monitoring/agents/{applicationID}/runs"
	RunPath      = "/projects/{projectID}/agent_monitoring/agents/{applicationID}/runs/{runID}"
	TurnPath     = "/projects/{projectID}/agent_monitoring/agents/{applicationID}/runs/{runID}/turns/{turnID}"
)

const maxBody = 4 << 10

// Store is *repos.MonitoringWatch.
type Store interface {
	ListWatchedFor(ctx context.Context, tenantProjectID objectids.ProjectID, viewer int64) ([]agentmonitoring.Watched, error)
	RecentRuns(ctx context.Context, tenantProjectID objectids.ProjectID, applicationIDs []objectids.ApplicationID, limit int) (map[int64][]agentmonitoring.RunSummary, error)
	SaveAgent(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string, by int64, limit int) (agentmonitoring.Watched, bool, error)
	RemoveAgent(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, by int64) (bool, error)
	AppendConsent(ctx context.Context, tenantProjectID objectids.ProjectID, state string, decidedBy int64, note string, since time.Time) (agentmonitoring.ConsentRecord, bool, error)
	RunDetail(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, runID int64) (agentmonitoring.RunDetail, error)
	TurnText(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, runID, turnID, consentID int64) (agentmonitoring.TurnText, error)
	// RunNowRefusal is nil, or ErrRunInProgress or ErrRunTooSoon.
	RunNowRefusal(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID) error
}

// Starter starts one run for a person who pressed Run now (*agentmonitoring.Scheduler).
type Starter interface {
	RunNow(ctx context.Context, target agentmonitoring.Target) (agentmonitoring.Result, error)
}

// Viewed records that a person opened a turn (*repos.MonitoringEvidence).
type Viewed interface {
	TurnViewed(ctx context.Context, event agentmonitoring.TurnViewEvent) error
}

// Gate is *agentmonitoring.Gate.
type Gate interface {
	Open(ctx context.Context, tenantProjectID objectids.ProjectID) (agentmonitoring.Consent, agentmonitoring.PlatformSettings, error)
}

// Holds answers whether the caller holds a permission in the path's project.
type Holds func(r *http.Request, permission string) (bool, error)

// Handler serves the routes.
type Handler struct {
	store   Store
	gate    Gate
	holds   Holds
	now     func() time.Time
	starter Starter
	viewed  Viewed
	// spawn runs an accepted run in the background; tests run it inline.
	spawn func(func())
}

// WithRuns sets what Run now and the turn read need. Without a starter Run now
// answers 503 and starts nothing; without a viewed recorder the turn text is
// never served (no event, no text).
func (h *Handler) WithRuns(starter Starter, viewed Viewed) *Handler {
	h.starter, h.viewed = starter, viewed
	return h
}

// New builds the handler. A nil store or gate answers 503 on every route.
func New(store Store, gate Gate, holds Holds) *Handler {
	return &Handler{store: store, gate: gate, holds: holds, now: time.Now, spawn: func(f func()) { go f() }}
}

// Mount registers the routes. gate wraps a route in the permission check.
func (h *Handler) Mount(r chi.Router, gate func(permission string) func(http.Handler) http.Handler) {
	r.With(gate(PermissionRead)).Get(OverviewPath, h.Overview)
	r.With(gate(PermissionNotice)).Get(NoticePath, h.Notice)
	r.With(gate(PermissionManage)).Put(AgentPath, h.PutAgent)
	r.With(gate(PermissionManage)).Delete(AgentPath, h.DeleteAgent)
	r.With(gate(PermissionConsent)).Put(ConsentPath, h.PutConsent)
	r.With(gate(PermissionManage)).Post(RunsPath, h.RunNow)
	r.With(gate(PermissionRead)).Get(RunPath, h.RunFigures)
	// The text of a turn is for the evidence permission alone (analyze:
	// admin only). An editor reads the figures and no word of a chat.
	r.With(gate(PermissionAnalyze)).Get(TurnPath, h.TurnText)
}

// Caps is the effective caps, in the section's own names.
type Caps struct {
	LookbackDays                   int `json:"lookback_days"`
	MaxTurnsPerAgent               int `json:"max_turns_per_agent"`
	MaxTurnsPerConversation        int `json:"max_turns_per_conversation"`
	MaxUserSharePercent            int `json:"max_user_share_percent"`
	MinTurns                       int `json:"min_turns"`
	MaxJudgedTurnsPerProjectPerDay int `json:"max_judged_turns_per_project_per_day"`
	MaxWatchedAgents               int `json:"max_watched_agents"`
	ReevaluateDays                 int `json:"reevaluate_days"`
}

// Consent is the project's consent as the tab shows it.
type Consent struct {
	// State is granted, revoked or none (never decided).
	State string `json:"state"`
	// Active is true only when a read of a chat would be allowed now: the
	// platform setting is on and the consent was granted after it was last
	// turned on.
	Active bool `json:"active"`
	// InactiveReason is consent_missing or platform_disabled when Active is
	// false; empty otherwise.
	InactiveReason string     `json:"inactive_reason,omitempty"`
	DecidedAt      *time.Time `json:"decided_at"`
}

// TrendPoint is one finished run's score.
type TrendPoint struct {
	RunID      int64     `json:"run_id"`
	Mode       string    `json:"mode"`
	Score      float64   `json:"score"`
	FinishedAt time.Time `json:"finished_at"`
}

// Agent is one watched agent in the list.
type Agent struct {
	ApplicationID objectids.ApplicationID `json:"application_id"`
	Name          string                  `json:"name"`
	Mode          string                  `json:"mode"`
	// Status is passed, warning, failed or not_evaluated.
	Status string `json:"status"`
	// Reason is a code of the closed list for not_evaluated, or the reason a
	// Hybrid run took the Live path; empty otherwise.
	Reason string `json:"reason,omitempty"`
	// Fallback is live when the last scored Hybrid run took the Live path.
	Fallback      string       `json:"fallback,omitempty"`
	Score         *float64     `json:"score"`
	Trend         []TrendPoint `json:"trend"`
	LastRunID     *int64       `json:"last_run_id"`
	LastRunStatus string       `json:"last_run_status,omitempty"`
	LastRunMode   string       `json:"last_run_mode,omitempty"`
	LastRunAt     *time.Time   `json:"last_run_at"`
	// JudgedTurns is how many turns the last run judged: "History, 3 turns".
	JudgedTurns int       `json:"judged_turns"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Overview is the answer of the tab.
type Overview struct {
	PlatformEnabled bool    `json:"platform_enabled"`
	Consent         Consent `json:"consent"`
	Caps            Caps    `json:"caps"`
	WatchedLimit    int     `json:"watched_limit"`
	CanManage       bool    `json:"can_manage"`
	CanConsent      bool    `json:"can_consent"`
	Agents          []Agent `json:"agents"`
}

// AgentRequest is the PUT body of an agent.
type AgentRequest struct {
	Mode string `json:"mode"`
}

// ConsentRequest is the PUT body of the consent. Note is optional, at most 500
// characters, and is never put in the audit event.
type ConsentRequest struct {
	Granted bool   `json:"granted"`
	Note    string `json:"note"`
}

func (h *Handler) ready(w http.ResponseWriter) bool {
	if h == nil || h.store == nil || h.gate == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent monitoring is not available"})
		return false
	}
	return true
}

func projectOf(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "projectID"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad project id"})
		return 0, false
	}
	return id, true
}

// Overview serves GET.
func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	consent, platform, err := h.gate.Open(ctx, objectids.ProjectIDFromInt64(projectID))
	if err != nil {
		// An unreadable consent or setting is shown as off, never as open.
		var refusal *agentmonitoring.Refusal
		if !errors.As(err, &refusal) {
			slog.WarnContext(ctx, "agent monitoring: the consent is unreadable", "error", err)
		}
	}
	caps := effectiveCaps(platform)
	viewer, ok := userID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no signed-in user"})
		return
	}
	watched, err := h.store.ListWatchedFor(ctx, objectids.ProjectIDFromInt64(projectID), viewer.Int64())
	if err != nil {
		h.internal(ctx, w, err)
		return
	}
	ids := make([]objectids.ApplicationID, 0, len(watched))
	for _, w := range watched {
		ids = append(ids, w.ApplicationID)
	}
	runs, err := h.store.RecentRuns(ctx, objectids.ProjectIDFromInt64(projectID), ids, 2*agentmonitoring.TrendLength)
	if err != nil {
		h.internal(ctx, w, err)
		return
	}
	body := Overview{
		PlatformEnabled: platform.Enabled,
		Consent:         consentView(consent),
		Caps:            caps,
		WatchedLimit:    caps.MaxWatchedAgents,
		Agents:          make([]Agent, 0, len(watched)),
	}
	body.CanManage, _ = h.holdsPermission(r, PermissionManage)
	body.CanConsent, _ = h.holdsPermission(r, PermissionConsent)
	for _, row := range watched {
		body.Agents = append(body.Agents, agentView(agentmonitoring.Derive(row, runs[row.ApplicationID.Int64()])))
	}
	writeJSON(w, http.StatusOK, body)
}

// Notice is the answer the chat reads to show its one-line notice.
type Notice struct {
	// ChatHistoryScored is true while a read of the project's chats would be
	// allowed: the same check the turn reader makes.
	ChatHistoryScored bool `json:"chat_history_scored"`
}

// Notice serves GET notice (ADR-0040 Amendment 1, O1). It answers one boolean
// and nothing about agents, runs or who decided. An unreadable consent is an
// error, not "false": the chat must not say that nothing is scored when the
// platform does not know.
func (h *Handler) Notice(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	consent, _, err := h.gate.Open(r.Context(), objectids.ProjectIDFromInt64(projectID))
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	writeJSON(w, http.StatusOK, Notice{ChatHistoryScored: consent.Allows() == nil})
}

func (h *Handler) holdsPermission(r *http.Request, permission string) (bool, error) {
	if h.holds == nil {
		return false, nil
	}
	return h.holds(r, permission)
}

// effectiveCaps is the platform caps. A platform value outside its bound is
// shown as the bound it breaks nowhere: it is shown as stored, and the reader
// refuses it (monitoring.caps_invalid). The watch limit never exceeds 25.
func effectiveCaps(platform agentmonitoring.PlatformSettings) Caps {
	c := platform.Caps
	limit := min(max(c.MaxWatchedAgents, 0), 25)
	return Caps{
		LookbackDays: c.LookbackDays, MaxTurnsPerAgent: c.MaxTurnsPerAgent,
		MaxTurnsPerConversation: c.MaxTurnsPerConversation, MaxUserSharePercent: c.MaxUserSharePercent,
		MinTurns: c.MinTurns, MaxJudgedTurnsPerProjectPerDay: c.MaxJudgedTurnsPerProjectPerDay,
		MaxWatchedAgents: limit, ReevaluateDays: platform.ReevaluateDays,
	}
}

func consentView(c agentmonitoring.Consent) Consent {
	out := Consent{State: "none"}
	if c.ID > 0 {
		out.State = "revoked"
		if c.Granted {
			out.State = "granted"
		}
		decided := c.GrantedAt
		out.DecidedAt = &decided
	}
	if err := c.Allows(); err != nil {
		if code, ok := agentmonitoring.RefusalCode(err); ok {
			out.InactiveReason = strings.TrimPrefix(string(code), "monitoring.")
		}
	} else {
		out.Active = true
	}
	return out
}

func agentView(row agentmonitoring.Row) Agent {
	out := Agent{
		ApplicationID: row.ApplicationID, Name: row.Name, Mode: row.Mode, Status: row.Status,
		Reason: row.Reason, Fallback: row.Fallback, Score: row.Score, UpdatedAt: row.UpdatedAt,
		Trend: make([]TrendPoint, 0, len(row.Trend)),
	}
	for _, point := range row.Trend {
		out.Trend = append(out.Trend, TrendPoint{RunID: point.RunID, Mode: point.Mode, Score: point.Score, FinishedAt: point.FinishedAt})
	}
	if run := row.LastRun; run != nil {
		id := run.ID
		out.LastRunID, out.LastRunStatus, out.LastRunMode, out.JudgedTurns = &id, run.Status, run.Mode, run.Judged
		at := run.CreatedAt
		if run.FinishedAt != nil {
			at = *run.FinishedAt
		}
		out.LastRunAt = &at
	}
	return out
}

// PutAgent serves PUT of one agent.
func (h *Handler) PutAgent(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	applicationID, err := strconv.ParseInt(chi.URLParam(r, "applicationID"), 10, 64)
	if err != nil || applicationID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad agent id"})
		return
	}
	var body AgentRequest
	if !decode(w, r, &body) {
		return
	}
	if !agentmonitoring.ValidMode(body.Mode) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be live, history or hybrid"})
		return
	}
	user, ok := userID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no signed-in user"})
		return
	}
	// The limit is the platform value, never above the hard bound of 25. A
	// setting that cannot be read leaves the hard bound: adding an agent reads
	// no chat, and the bound itself is not negotiable.
	limit := 25
	if _, platform, err := h.gate.Open(r.Context(), objectids.ProjectIDFromInt64(projectID)); err == nil {
		limit = max(effectiveCaps(platform).MaxWatchedAgents, 1)
	}
	watched, created, err := h.store.SaveAgent(r.Context(), objectids.ProjectIDFromInt64(projectID), objectids.ApplicationIDFromInt64(applicationID), body.Mode, user.Int64(), limit)
	switch {
	case errors.Is(err, agentmonitoring.ErrCapReached):
		writeCode(w, http.StatusConflict, faults.MonitoringCapReached)
		return
	case errors.Is(err, agentmonitoring.ErrAgentNotFound):
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	case err != nil:
		h.internal(r.Context(), w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, agentView(agentmonitoring.Derive(watched, nil)))
}

// DeleteAgent serves DELETE of one agent.
func (h *Handler) DeleteAgent(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	applicationID, err := strconv.ParseInt(chi.URLParam(r, "applicationID"), 10, 64)
	if err != nil || applicationID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad agent id"})
		return
	}
	user, ok := userID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no signed-in user"})
		return
	}
	removed, err := h.store.RemoveAgent(r.Context(), objectids.ProjectIDFromInt64(projectID), objectids.ApplicationIDFromInt64(applicationID), user.Int64())
	if err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	if !removed {
		writeCode(w, http.StatusNotFound, faults.MonitoringAgentNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PutConsent serves PUT of the consent. Only a signed-in browser session may
// change it; an API token or an MCP client is refused here, whatever its
// permissions (A1.2, D2).
func (h *Handler) PutConsent(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := projectOf(w, r)
	if !ok {
		return
	}
	if !browserSession(r) {
		writeCode(w, http.StatusForbidden, faults.MonitoringSessionRequired)
		return
	}
	var body ConsentRequest
	if !decode(w, r, &body) {
		return
	}
	if len([]rune(body.Note)) > 500 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "note is at most 500 characters"})
		return
	}
	user, ok := userID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no signed-in user"})
		return
	}
	state := "revoked"
	// since is when the platform switch was last turned on: a grant older than
	// it no longer counts, so the next grant is a new row.
	var since time.Time
	if body.Granted {
		state = "granted"
		// A grant needs the platform switch on (409 otherwise). A revoke does
		// not: withdrawing is always allowed.
		_, platform, err := h.gate.Open(r.Context(), objectids.ProjectIDFromInt64(projectID))
		if err != nil || !platform.Enabled {
			writeCode(w, http.StatusConflict, faults.MonitoringDisabledByPlatform)
			return
		}
		since = platform.EnabledSince
	}
	if _, _, err := h.store.AppendConsent(r.Context(), objectids.ProjectIDFromInt64(projectID), state, user.Int64(), body.Note, since); err != nil {
		h.internal(r.Context(), w, err)
		return
	}
	consent, platform, err := h.gate.Open(r.Context(), objectids.ProjectIDFromInt64(projectID))
	if err != nil {
		consent = agentmonitoring.Consent{}
	}
	writeJSON(w, http.StatusOK, struct {
		PlatformEnabled bool    `json:"platform_enabled"`
		Consent         Consent `json:"consent"`
	}{platform.Enabled, consentView(consent)})
}

func (h *Handler) internal(ctx context.Context, w http.ResponseWriter, err error) {
	slog.ErrorContext(ctx, "agent monitoring", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read or save agent monitoring"})
}

func browserSession(r *http.Request) bool {
	source, ok := auth.AuthenticationSourceFromContext(r.Context())
	if !ok || source != auth.AuthenticationSourceSession {
		return false
	}
	user, ok := auth.UserFromContext(r.Context())
	return ok && user.TokenID == "" && (user.AuthType == "session" || user.AuthType == "user")
}

// caller is the signed-in person, or the 401 that was written.
func caller(w http.ResponseWriter, r *http.Request) (int64, bool) {
	user, ok := userID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no signed-in user"})
		return 0, false
	}
	return user.Int64(), true
}

func userID(r *http.Request) (objectids.ApplicationID, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return 0, false
	}
	for _, candidate := range []string{user.UserID, user.ID} {
		if n, err := strconv.ParseInt(strings.TrimSpace(candidate), 10, 64); err == nil && n > 0 {
			return objectids.ApplicationIDFromInt64(n), true
		}
	}
	return 0, false
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return false
	}
	return true
}

func writeCode(w http.ResponseWriter, status int, code faults.Code) {
	writeJSON(w, status, map[string]string{"error": string(code), "code": string(code), "message": code.Sentence()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

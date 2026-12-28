package security

// The rules API (ADR-0058 decision 5 and decision 8, story E5.13a, issue
// 2415): the correlation rules with their code defaults, the values in
// effect and the last fire, and the administrator's override of one rule.
//
//	GET  /api/v2/console/security_signal_rules                  security.signals.view
//	PUT  /api/v2/console/security_signal_rules/{rule_id}        security.signals.manage
//	POST /api/v2/console/security_signal_rules/{rule_id}/reset  security.signals.manage
//	POST /api/v2/console/security_signal_rules/{rule_id}:dry_run security.signals.manage (dry_run.go)
//
// There is no delete route for any rule: rules are defined in code and a
// reset removes the override only. The two writes are `deny` under a
// break-glass elevation (ADR-0058 decision 8 rule 7; the administration
// action table). Each write commits with a config.changed security audit
// event, and the admin audit middleware writes its row; a detection-
// weakening change raises platform.control_disabled in the same
// transaction (rules.Manager).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The rules route patterns, relative to /api/v2/console.
const (
	AdminRulesPath     = "/security_signal_rules"
	AdminRulePath      = "/security_signal_rules/{rule_id}"
	AdminRuleResetPath = "/security_signal_rules/{rule_id}/reset"
)

// PermissionManage is the permission of a rule change (shared 0327).
const PermissionManage = adminaccess.SecuritySignalsManage

// RuleService is what the rules API needs (rules.Manager).
type RuleService interface {
	List(ctx context.Context) ([]rules.RuleState, error)
	Update(ctx context.Context, ruleID string, in rules.OverrideInput, authorID objectids.UserID) (rules.RuleState, error)
	Reset(ctx context.Context, ruleID string, authorID objectids.UserID) (rules.RuleState, error)
	// DryRun replays a draft over the stored signals and writes nothing
	// (E5.15, issue 2417).
	DryRun(ctx context.Context, ruleID string, in rules.DryRunInput) (rules.DryRunResult, error)
}

// RulesHandler serves the rules API.
type RulesHandler struct{ service RuleService }

// NewRulesHandler builds the handler. A nil service answers 503.
func NewRulesHandler(service RuleService) *RulesHandler {
	if m, ok := service.(*rules.Manager); ok && m == nil {
		service = nil
	}
	return &RulesHandler{service: service}
}

// MountAdmin registers the four routes on the /api/v2/console group: the
// list behind view, the update, the reset and the dry run behind manage. It
// registers no DELETE.
func (h *RulesHandler) MountAdmin(r chi.Router, view, manage func(http.Handler) http.Handler) {
	r.With(view).Get(AdminRulesPath, h.List)
	r.With(manage).Put(AdminRulePath, h.Update)
	r.With(manage).Post(AdminRuleResetPath, h.Reset)
	r.With(manage).Post(AdminRuleDryRunPath, h.DryRun)
}

// RuleList is the wire shape of the list (v2.yaml SecuritySignalRuleList).
type RuleList struct {
	Rules []RuleView `json:"rules"`
}

// RuleSettings are a rule's tunable values (v2.yaml SecuritySignalRuleSettings).
type RuleSettings struct {
	Enabled       bool   `json:"enabled"`
	Threshold     int    `json:"threshold"`
	WindowSeconds int64  `json:"window_seconds"`
	MinConfidence string `json:"min_confidence"`
	// Multiple is the baseline multiple of a rule with a baseline; null
	// otherwise. Threshold is then the floor.
	Multiple *float64 `json:"multiple"`
}

// RuleOverride is the stored override (v2.yaml SecuritySignalRuleOverride).
// It names no author: the audit trail does.
type RuleOverride struct {
	Enabled       bool                `json:"enabled"`
	Threshold     *int                `json:"threshold"`
	WindowSeconds *int64              `json:"window_seconds"`
	MinConfidence *string             `json:"min_confidence"`
	Multiple      *float64            `json:"multiple"`
	NotifyRouteID *objectids.ObjectID `json:"notify_route_id"`
	// Responses are the bound responses (E5.14a #2416, E5.14b #2676); an
	// empty object binds none.
	Responses rules.Responses `json:"responses"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// RuleBounds are the bounds an override is checked against.
type RuleBounds struct {
	MinThreshold     int     `json:"min_threshold"`
	MaxThreshold     int     `json:"max_threshold"`
	MinWindowSeconds int64   `json:"min_window_seconds"`
	MaxWindowSeconds int64   `json:"max_window_seconds"`
	MinMultiple      float64 `json:"min_multiple"`
	MaxMultiple      float64 `json:"max_multiple"`
}

// RuleView is one rule (v2.yaml SecuritySignalRule).
type RuleView struct {
	RuleID     string   `json:"rule_id"`
	Title      string   `json:"title"`
	Types      []string `json:"types"`
	NotifyOnly bool     `json:"notify_only"`
	// GroupKey is what the rule groups its counts by (rules.GroupBy).
	GroupKey string `json:"group_key"`
	// Severity is the registry's default severity of the derived type.
	Severity  string        `json:"severity"`
	Defaults  RuleSettings  `json:"defaults"`
	Effective RuleSettings  `json:"effective"`
	Override  *RuleOverride `json:"override"`
	// LastFiredAt is the newest fire of the last seven days; null when none.
	LastFiredAt *time.Time `json:"last_fired_at"`
	Bounds      RuleBounds `json:"bounds"`
	// Deletable is always false: no rule can be deleted.
	Deletable bool `json:"deletable"`
}

func settingsView(s rules.Settings, baseline bool) RuleSettings {
	out := RuleSettings{
		Enabled: s.Enabled, Threshold: s.Threshold, WindowSeconds: int64(s.Window / time.Second),
		MinConfidence: string(s.MinConfidence),
	}
	if baseline {
		m := s.Multiple
		out.Multiple = &m
	}
	return out
}

func ruleView(st rules.RuleState) RuleView {
	baseline := st.Default.Multiple > 0
	v := RuleView{
		RuleID: st.ID, Title: st.Title, Types: append([]string{}, st.Types...), NotifyOnly: st.NotifyOnly,
		GroupKey: string(st.GroupBy), Severity: string(st.Severity),
		Defaults: settingsView(st.Default, baseline), Effective: settingsView(st.Effective, baseline),
		LastFiredAt: st.LastFiredAt,
		Bounds: RuleBounds{
			MinThreshold: rules.MinThreshold, MaxThreshold: rules.MaxThreshold,
			MinWindowSeconds: int64(rules.MinWindow / time.Second), MaxWindowSeconds: int64(rules.MaxWindow / time.Second),
			MinMultiple: rules.MinMultiple, MaxMultiple: rules.MaxMultiple,
		},
	}
	if o := st.Override; o != nil {
		ov := &RuleOverride{
			Enabled: o.Enabled, Threshold: o.Threshold, WindowSeconds: o.WindowSeconds, Multiple: o.Multiple,
			NotifyRouteID: o.NotifyRouteID, Responses: o.Responses, UpdatedAt: o.UpdatedAt.UTC(),
		}
		if ov.Responses == nil {
			ov.Responses = rules.Responses{}
		}
		if o.MinConfidence != nil {
			c := string(*o.MinConfidence)
			ov.MinConfidence = &c
		}
		v.Override = ov
	}
	return v
}

// ruleUpdateBody is the update body (v2.yaml SecuritySignalRuleUpdate): the
// whole override; an absent or null value keeps the code default.
type ruleUpdateBody struct {
	Enabled       *bool               `json:"enabled"`
	Threshold     *int                `json:"threshold"`
	WindowSeconds *int64              `json:"window_seconds"`
	MinConfidence *string             `json:"min_confidence"`
	Params        *ruleParams         `json:"params"`
	NotifyRouteID *objectids.ObjectID `json:"notify_route_id"`
	// Responses binds the responses a firing starts; absent or null binds
	// none (every response but the notification is off by default).
	Responses rules.Responses `json:"responses"`
}

type ruleParams struct {
	Multiple *float64 `json:"multiple"`
}

// List answers every rule.
func (h *RulesHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	states, err := h.service.List(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal rules list failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not read the security signal rules")
		return
	}
	out := RuleList{Rules: make([]RuleView, 0, len(states))}
	for _, st := range states {
		out.Rules = append(out.Rules, ruleView(st))
	}
	writeJSON(w, http.StatusOK, out)
}

// Update replaces one rule's override.
func (h *RulesHandler) Update(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	author, ok := ruleAuthor(w, r)
	if !ok {
		return
	}
	var body ruleUpdateBody
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Enabled == nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "enabled is required")
		return
	}
	in := rules.OverrideInput{
		Enabled: *body.Enabled, Threshold: body.Threshold, WindowSeconds: body.WindowSeconds,
		NotifyRouteID: body.NotifyRouteID, Responses: body.Responses,
	}
	if body.MinConfidence != nil {
		c := securitysignal.Confidence(*body.MinConfidence)
		in.MinConfidence = &c
	}
	if body.Params != nil {
		in.Multiple = body.Params.Multiple
	}
	ruleID := chi.URLParam(r, "rule_id")
	st, err := h.service.Update(r.Context(), ruleID, in, author)
	if err != nil {
		writeRuleError(r.Context(), w, err)
		return
	}
	annotateRule(r.Context(), "security_signal_rule.updated", ruleID)
	writeJSON(w, http.StatusOK, ruleView(st))
}

// Reset removes one rule's override.
func (h *RulesHandler) Reset(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	author, ok := ruleAuthor(w, r)
	if !ok {
		return
	}
	ruleID := chi.URLParam(r, "rule_id")
	st, err := h.service.Reset(r.Context(), ruleID, author)
	if err != nil {
		writeRuleError(r.Context(), w, err)
		return
	}
	annotateRule(r.Context(), "security_signal_rule.reset", ruleID)
	writeJSON(w, http.StatusOK, ruleView(st))
}

func (h *RulesHandler) ready(w http.ResponseWriter) bool {
	if h == nil || h.service == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal rules are not available")
		return false
	}
	return true
}

// ruleAuthor is the signed-in person who makes the change.
func ruleAuthor(w http.ResponseWriter, r *http.Request) (objectids.UserID, bool) {
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok {
		apierr.WriteStatus(w, http.StatusUnauthorized, "the change needs a signed-in user")
		return objectids.UserID{}, false
	}
	return userID, true
}

func writeRuleError(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, rules.ErrUnknownRule):
		apierr.WriteStatus(w, http.StatusNotFound, "security signal rule not found")
	case errors.Is(err, rules.ErrOverrideOutOfBounds), errors.Is(err, rules.ErrNotifyRoute),
		errors.Is(err, rules.ErrResponseBinding):
		apierr.WriteStatus(w, http.StatusBadRequest, err.Error())
	default:
		slog.ErrorContext(ctx, "security signal rule change failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not change the security signal rule")
	}
}

// annotateRule names the rule in the admin audit row of the request.
func annotateRule(ctx context.Context, action, ruleID string) {
	audit.Annotate(ctx, audit.Annotation{Action: action, EntityType: "security_signal_rule", EntityName: ruleID})
}

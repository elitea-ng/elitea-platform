package security

// The rule dry run (ADR-0058 decision 9, story E5.15, issue 2417):
//
//	POST /api/v2/console/security_signal_rules/{rule_id}:dry_run   security.signals.manage
//
// It replays the stored signals of the rule's types in a time range
// (default 7 days, at most 30) through a draft of the rule's settings with
// the evaluator's own counting code and an in-memory counter store
// (rules.Manager.DryRun). It writes nothing, saves nothing and raises
// nothing; the answer is the number of fires, the first ten, and whether
// the scan's bound (rows, statement time) cut it short. Central only: the
// gate is the administration mode's, and no surrogate is resolved to a
// person.

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// AdminRuleDryRunPath is the dry run, relative to /api/v2/console.
const AdminRuleDryRunPath = "/security_signal_rules/{rule_id}:dry_run"

// dryRunBody is the request (v2.yaml SecuritySignalRuleDryRunRequest): the
// draft as an update would send it (an absent or null value is the code
// default) and the range.
type dryRunBody struct {
	Enabled       *bool       `json:"enabled"`
	Threshold     *int        `json:"threshold"`
	WindowSeconds *int64      `json:"window_seconds"`
	MinConfidence *string     `json:"min_confidence"`
	Params        *ruleParams `json:"params"`
	Since         *time.Time  `json:"since"`
	Until         *time.Time  `json:"until"`
}

// DryRunMatch is one fire (v2.yaml SecuritySignalRuleDryRunMatch). The group
// is named by its kinds, a pseudonym of its key, and the subject or target
// the ledger stores (a person by a surrogate, never a user id).
type DryRunMatch struct {
	FiredAt               time.Time `json:"fired_at"`
	WindowStart           time.Time `json:"window_start"`
	GroupKinds            string    `json:"group_kinds"`
	GroupKey              string    `json:"group_key"`
	Subject               *string   `json:"subject"`
	Target                *string   `json:"target"`
	Half                  *string   `json:"half"`
	Members               int       `json:"members"`
	ContributingSignalIDs []string  `json:"contributing_signal_ids"`
}

// DryRunView is the answer (v2.yaml SecuritySignalRuleDryRun).
type DryRunView struct {
	RuleID    string        `json:"rule_id"`
	Since     time.Time     `json:"since"`
	Until     time.Time     `json:"until"`
	Effective RuleSettings  `json:"effective"`
	Fires     int           `json:"fires"`
	Matches   []DryRunMatch `json:"matches"`
	Scanned   int           `json:"scanned"`
	MaxRows   int           `json:"max_rows"`
	Truncated bool          `json:"truncated"`
	// TruncatedBy is rows or time when the bound cut the scan short.
	TruncatedBy *string `json:"truncated_by"`
	// Coalesced is how many signals the coalescing summaries in the range
	// stand for: the replay cannot count them one by one, so a non-zero
	// value makes Fires a lower bound.
	Coalesced int64 `json:"coalesced"`
	// LowerBound is Coalesced > 0.
	LowerBound bool `json:"lower_bound"`
}

func dryRunView(res rules.DryRunResult, baseline bool) DryRunView {
	v := DryRunView{
		RuleID: res.RuleID, Since: res.Since.UTC(), Until: res.Until.UTC(), Effective: settingsView(res.Settings, baseline),
		Fires: res.Fires, Matches: make([]DryRunMatch, 0, len(res.Matches)), Scanned: res.Scanned, MaxRows: res.MaxRows,
		Truncated: res.Truncated, TruncatedBy: optional(res.TruncatedBy),
		Coalesced: res.Coalesced, LowerBound: res.Coalesced > 0,
	}
	for _, f := range res.Matches {
		v.Matches = append(v.Matches, DryRunMatch{
			FiredAt: f.At.UTC(), WindowStart: f.WindowStart.UTC(), GroupKinds: f.GroupKinds, GroupKey: f.Key,
			Subject: optional(f.Subject), Target: optional(f.Target), Half: optional(f.Half), Members: f.Members,
			ContributingSignalIDs: append([]string{}, f.Contributing...),
		})
	}
	return v
}

// DryRun replays one rule's draft over the stored signals.
func (h *RulesHandler) DryRun(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	if _, ok := ruleAuthor(w, r); !ok {
		return
	}
	var body dryRunBody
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
	in := rules.DryRunInput{Draft: rules.OverrideInput{
		Enabled: *body.Enabled, Threshold: body.Threshold, WindowSeconds: body.WindowSeconds,
	}}
	if body.MinConfidence != nil {
		c := securitysignal.Confidence(*body.MinConfidence)
		in.Draft.MinConfidence = &c
	}
	if body.Params != nil {
		in.Draft.Multiple = body.Params.Multiple
	}
	if body.Since != nil {
		in.Since = *body.Since
	}
	if body.Until != nil {
		in.Until = *body.Until
	}
	ruleID := chi.URLParam(r, "rule_id")
	res, err := h.service.DryRun(r.Context(), ruleID, in)
	switch {
	case errors.Is(err, rules.ErrDryRunRange):
		apierr.WriteStatus(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, rules.ErrDryRunBusy):
		w.Header().Set("Retry-After", "5")
		apierr.WriteStatus(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeRuleError(r.Context(), w, err)
		return
	}
	if res.Truncated {
		slog.InfoContext(r.Context(), "security signal rule dry run cut short by its bound",
			"rule", ruleID, "by", res.TruncatedBy, "scanned", res.Scanned)
	}
	writeJSON(w, http.StatusOK, dryRunView(res, res.Settings.Multiple > 0))
}

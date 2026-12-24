package runevidence

// notices.go — the guardrail notices of a run, for the chat (ADR-0043
// decision 1, issue 2012).
//
//	GET /guardrail_notices/prompt_lib/{projectID}/{runID}
//	    what the LLM gateway's guardrails did to the run's requests that the
//	    person must be told: blocked, redacted, warned, or a closed guardrail
//	    that could not run.
//
// The source is gateway.guardrail_verdicts, the table behind the run evidence
// read, so no hop is new: elitea-main already reads it. A notice names the
// stage, the action, the outcome, the guardrail (the governance entry's name)
// and the finding labels (rule ids such as `email`). It has no field that the
// inspected or the matched text can reach: the table has no such column.
//
// The route takes the permission that sends a chat message
// (models.chat.messages.create), not runs.evidence.read: a person who chats
// must learn why a message was refused, and the run evidence read is an audit
// permission. The notice is a summary of the verdict, with no step content.
// The gateway writes verdicts with its request log, up to one second after
// the request, so a client that asks at the end of a turn asks again once.
//
// The typed blocked notice (ADR-0058 decision 10, story E6.1b, issue 2679):
// each blocked and unavailable notice also carries `blocked_notice` (kind
// guardrail, the stage, the signal's reference, reported, and the control's
// name only when the organisation allows it), and the response carries the
// same notices as `blocked_notices`. A redaction and a warning are not
// refusals and get none. The detector and the labels never go into a
// blocked notice. The reference is looked up from the verdicts' event ids
// (GuardrailNoticeReferences) and never made up: a verdict whose signal has
// no reference gives a notice without one.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// NoticesPermission gates the notices route.
const NoticesPermission = "models.chat.messages.create"

// NoticesPath is the route pattern, relative to the /api/v2/elitea_core group.
const NoticesPath = "/guardrail_notices/prompt_lib/{projectID}/{runID}"

// maxNoticeVerdicts bounds the aggregated groups read for one run.
const maxNoticeVerdicts = 200

// MaxBlockedNotices bounds `blocked_notices` (the schema's maxItems).
const MaxBlockedNotices = 16

// BlockedNotice is the typed blocked notice (the BlockedNotice schema).
type BlockedNotice = outputapp.BlockedNotice

// Notice kinds.
const (
	NoticeBlocked     = "blocked"
	NoticeRedacted    = "redacted"
	NoticeWarned      = "warned"
	NoticeUnavailable = "unavailable"
)

// Notice is one guardrail's effect on a run, merged over the run's requests.
type Notice struct {
	// Kind is blocked, redacted, warned or unavailable.
	Kind string `json:"kind"`
	// Stage is input (the request to the model) or output (the answer).
	Stage string `json:"stage"`
	// Action is the detector's configured action: block, mask or warn. A
	// closed guardrail that failed reports the action it was set to.
	Action string `json:"action"`
	// Guardrail is the name of the governance entry.
	Guardrail string `json:"guardrail"`
	Detector  string `json:"detector"`
	// Labels are the finding labels, for example `email`. Never a value.
	Labels []string `json:"labels"`
	// Requests is the number of the run's LLM requests the notice covers.
	Requests    int       `json:"requests"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	// BlockedNotice is the typed notice of a blocked or unavailable notice
	// (client contract 1.72); absent for redacted and warned.
	BlockedNotice *BlockedNotice `json:"blocked_notice,omitempty"`

	// eventIDs are the verdicts' event ids, the key to the reference.
	eventIDs []string
}

// NoticesResponse is the notices response.
type NoticesResponse struct {
	RunID   string   `json:"run_id"`
	Notices []Notice `json:"notices"`
	// BlockedNotices are the blocked notices of the run, at most
	// MaxBlockedNotices, in first-seen order.
	BlockedNotices []BlockedNotice `json:"blocked_notices"`
}

func noticeKind(outcome string) (string, bool) {
	switch outcome {
	case guardrailoutcome.Blocked:
		return NoticeBlocked, true
	case guardrailoutcome.Masked:
		return NoticeRedacted, true
	case guardrailoutcome.Warned:
		return NoticeWarned, true
	case guardrailoutcome.ErrorClosed:
		return NoticeUnavailable, true
	}
	return "", false
}

// mergeNotices merges the verdicts of a run into one notice per (stage,
// guardrail, detector, kind), with the union of the labels, in first-seen
// order.
func mergeNotices(verdicts []repos.GuardrailNoticeVerdict) []Notice {
	type key struct{ stage, row, detector, kind string }
	index := map[key]int{}
	notices := []Notice{}
	for _, v := range verdicts {
		kind, ok := noticeKind(v.Outcome)
		if !ok {
			continue
		}
		k := key{v.Stage, v.Row, v.Detector, kind}
		i, seen := index[k]
		if !seen {
			i = len(notices)
			index[k] = i
			notices = append(notices, Notice{
				Kind: kind, Stage: v.Stage, Action: v.Action, Guardrail: v.Row, Detector: v.Detector,
				Labels: []string{}, FirstSeenAt: v.OccurredAt,
			})
		}
		n := &notices[i]
		n.Requests += max(v.Requests, 1)
		n.eventIDs = append(n.eventIDs, v.EventIDs...)
		for _, label := range v.Labels {
			if !strings.HasPrefix(label, "slot:") && !containsLabel(n.Labels, label) {
				n.Labels = append(n.Labels, label)
			}
		}
	}
	for i := range notices {
		sort.Strings(notices[i].Labels)
	}
	return notices
}

// refusal reports whether a notice kind refused the person: blocked, or a
// closed guardrail that could not run.
func refusal(kind string) bool { return kind == NoticeBlocked || kind == NoticeUnavailable }

// attachBlockedNotices sets the typed notice on each refusal and answers
// them in order, at most MaxBlockedNotices. references maps an event id to
// its signal's reference; policy is the control's name only when settings
// allow it.
func attachBlockedNotices(notices []Notice, references map[string]string, settings platformconfig.SecurityNoticeSettings) []BlockedNotice {
	out := []BlockedNotice{}
	for i := range notices {
		n := &notices[i]
		if !refusal(n.Kind) {
			continue
		}
		notice := BlockedNotice{Kind: outputapp.NoticeKindGuardrail, Reported: settings.Reported}
		if n.Stage == "input" || n.Stage == "output" {
			notice.Stage = n.Stage
		}
		if settings.ShowControlName {
			notice.Policy = boundedPolicy(n.Guardrail)
		}
		for _, id := range n.eventIDs {
			if ref, ok := references[id]; ok {
				notice.Reference = ref
				break
			}
		}
		n.BlockedNotice = &notice
		if len(out) < MaxBlockedNotices {
			out = append(out, notice)
		}
	}
	return out
}

// boundedPolicy is the control's name within the schema's bound, cut on a
// character boundary; blank is no name.
func boundedPolicy(name string) string {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) <= outputapp.MaxBlockedNoticePolicyRunes {
		return name
	}
	return strings.TrimSpace(string([]rune(name)[:outputapp.MaxBlockedNoticePolicyRunes]))
}

// refusalEventIDs are the event ids of the refusal notices, distinct.
func refusalEventIDs(notices []Notice) []string {
	seen := map[string]bool{}
	var ids []string
	for _, n := range notices {
		if !refusal(n.Kind) {
			continue
		}
		for _, id := range n.eventIDs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// noticeSettings answers the organisation's notice settings, the defaults
// without a source.
func (h *Handler) noticeSettings(ctx context.Context) platformconfig.SecurityNoticeSettings {
	if h.notices == nil {
		return platformconfig.DefaultSecurityNoticeSettings()
	}
	return h.notices.NoticeSettings(ctx)
}

func containsLabel(labels []string, s string) bool {
	for _, l := range labels {
		if l == s {
			return true
		}
	}
	return false
}

// GuardrailNotices answers the run's notices. A run with none, and a run that
// does not exist, answer an empty list.
func (h *Handler) GuardrailNotices(w http.ResponseWriter, r *http.Request) {
	projectID, runID, ok := h.run(w, r)
	if !ok {
		return
	}
	// A member reads the notices of their own runs only: the verdict rows carry
	// the user of the request, and the read is scoped to the caller.
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok || userID <= 0 {
		apierr.WriteStatus(w, http.StatusUnauthorized, "reading guardrail notices needs a signed-in user")
		return
	}
	verdicts, err := h.store.GuardrailNoticeVerdicts(r.Context(), objectids.ProjectIDFromInt64(projectID), userID, runID, maxNoticeVerdicts)
	if err != nil {
		writeError(r.Context(), w, err)
		return
	}
	notices := mergeNotices(verdicts)
	// The reference: only for event ids of the caller's own verdicts read
	// above. A failed lookup sends the notices without a reference rather
	// than failing the answer the person needs.
	references := map[string]string{}
	if ids := refusalEventIDs(notices); len(ids) > 0 {
		if found, err := h.store.GuardrailNoticeReferences(r.Context(), objectids.ProjectIDFromInt64(projectID), ids); err != nil {
			slog.WarnContext(r.Context(), "guardrail notices: reference lookup failed; notices sent without a reference",
				"run_id", runID, "error", err)
		} else {
			references = found
		}
	}
	blocked := attachBlockedNotices(notices, references, h.noticeSettings(r.Context()))
	writeJSON(w, http.StatusOK, NoticesResponse{RunID: runID, Notices: notices, BlockedNotices: blocked})
}

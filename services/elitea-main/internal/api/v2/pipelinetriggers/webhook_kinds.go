package pipelinetriggers

// The two kinds of webhook that do not run the version (ADR-0069).
//
// Both were made only by the old per-version trigger route, and both outlive
// it. The webhook routes make them now, with the owner, the secret, the replay
// protection, the delivery log and the rate limit every webhook has.
//
//   - external_condition_recheck (ADR-0045 Amendment 1, A1.7; issue 4123):
//     a GitHub webhook that moves the next poll of a wait for CI to now, and
//     does nothing else (recheck.go). It is signed with HMAC, it admits the four
//     events of a check, it has no variables, no choice at an approval, no
//     limits of its own and no mandate, and a grant is never made for it. It
//     does anything only while the platform setting external_wait_webhook_recheck
//     is on.
//   - workspace_thread (ADR-0045 decision 9): each call continues a handed-off
//     chat thread of the owner, with a stored grant as a schedule has it
//     (workspacethread.go). A grant of "run without asking" is never made for it.
//
// A kind is chosen when the webhook is made and never changes. The version is
// only the anchor of these two: it may be a pipeline or an agent, and it does
// not run.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// createKindInput is what parseWebhookCreate has read and createKind judges.
type createKindInput struct {
	mode        triggerAuthMode
	requested   requestedControls
	onApproval  platformconfig.OnApprovalRequired
	bodyKind    string
	versionKind string
}

// kindedCreate is the kind a create makes and what that kind stores.
type kindedCreate struct {
	kind     string
	controls triggerControls
	thread   threadTarget
}

// webhookKindMessage is the answer to a body that names a kind the version does not have.
func webhookKindMessage(versionKind string) string {
	return "`target_kind` must be `" + versionKind + "` (the kind of this version), `workspace_thread` or `external_condition_recheck`"
}

// createKind decides the kind of a new webhook from the body and checks the rules
// of that kind. It answers the refusal itself.
func (h *Handler) createKind(
	w http.ResponseWriter, r *http.Request, route webhookRoute, versionID objectids.ApplicationVersionID, raw []byte, in createKindInput,
) (kindedCreate, bool) {
	named, err := parseThreadTarget(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return kindedCreate{}, false
	}
	kind := in.versionKind
	switch {
	case named.recheck:
		kind = TargetKindExternalConditionRecheck
		if !recheckRulesHold(w, in) {
			return kindedCreate{}, false
		}
	case named.thread:
		kind = TargetKindWorkspaceThread
	case in.bodyKind != "" && in.bodyKind != kind:
		writeError(w, http.StatusBadRequest, webhookKindMessage(kind))
		return kindedCreate{}, false
	}
	var thread threadTarget
	if named.thread {
		var ok bool
		if thread, ok = h.checkThreadTarget(w, r, route.projectID, versionID, named); !ok {
			return kindedCreate{}, false
		}
	}
	controls, err := resolveControlsForKind(in.requested, in.mode, true, triggerRow{}, false, kind)
	switch {
	case errors.Is(err, errInvalidRecheckEvents):
		writeError(w, http.StatusBadRequest, err.Error())
		return kindedCreate{}, false
	case err != nil:
		writeError(w, http.StatusBadRequest,
			"`events` filters a GitHub or GitLab webhook only: a custom sender names no provider event")
		return kindedCreate{}, false
	}
	return kindedCreate{kind: kind, controls: controls, thread: thread}, true
}

// recheckRulesHold checks what a re-check webhook may be. Each refusal is a
// 400 that names the rule, and none of them reveals anything the caller may not see.
func recheckRulesHold(w http.ResponseWriter, in createKindInput) bool {
	switch {
	case in.mode.AuthMode != AuthModeHMACSHA256 || in.mode.Provider != ProviderGitHub:
		// A bearer secret in a URL would sit in proxy logs, and the sender is GitHub.
		writeError(w, http.StatusBadRequest,
			"`target_kind: external_condition_recheck` takes a GitHub webhook signed with HMAC: use `type: github`")
	case in.requested.overridesNamed && in.requested.overrides:
		writeError(w, http.StatusBadRequest, "a re-check webhook reads no variables: `allow_variable_overrides` must not be true")
	case in.onApproval != "":
		writeError(w, http.StatusBadRequest, "a re-check webhook starts no run, so it has no choice at an approval step")
	default:
		return true
	}
	return false
}

// webhookKindRunsVersion is a kind that runs the version it is anchored to.
// The other two kinds are anchored to a version of either kind and run nothing of it.
func webhookKindRunsVersion(kind string) bool {
	return kind == TargetKindAgent || kind == TargetKindPipeline
}

// kindChangeRefusal is why a change of a webhook of a kind that does not run
// the version names something that kind does not have, or "". The limits are the
// limits of a run; a re-check admits no run, and a thread turn is bounded by the
// limit of the thread (workspacethread.go).
func kindChangeRefusal(kind string, raw []byte) string {
	if webhookKindRunsVersion(kind) {
		return ""
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	named := func(fields ...string) bool {
		for _, field := range fields {
			if value, ok := probe[field]; ok && string(value) != "null" {
				return true
			}
		}
		return false
	}
	switch {
	case named("max_in_flight", "max_per_window", "max_waiting_approval"):
		return "a webhook of this kind has no run limits to set"
	case kind == TargetKindExternalConditionRecheck && named("allow_variable_overrides"):
		return "a re-check webhook reads no variables"
	case kind == TargetKindExternalConditionRecheck && named("on_approval_required"):
		return "a re-check webhook starts no run, so it has no choice at an approval step"
	}
	return ""
}

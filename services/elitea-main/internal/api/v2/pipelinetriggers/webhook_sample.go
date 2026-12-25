package pipelinetriggers

// Run with sample (ADR-0069 decision 9, issue 4555). A person tries a webhook
// with a body they type, without the sender and without the secret.
//
// WHO THE RUN IS. The caller. The run goes through the same admission as a
// delivery (the same limits, the same approval action, the same checks of the
// version), but with the identity of the person who asked and nothing else:
// it never takes the identity of the owner, and it never takes a grant or a
// mandate. A person who may not run the agent cannot run it here either.
//
// WHAT IT LEAVES. A run labelled "Webhook (sample)" in its transcript. It is
// not a delivery: no secret was shown, so the delivery list does not get a
// row, the replay set is not touched, and the "last used" of the webhook does
// not move.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
)

const (
	// OriginWebhookSample labels the transcript and the audit row of a run
	// that a person started with a sample body.
	OriginWebhookSample = "Webhook (sample)"

	// maxSampleBody is the most a sample body may hold: 512 KB.
	maxSampleBody = 512 * 1024

	webhookActionSample = "inbound_webhook.run_with_sample"
)

// isWebhookOrigin reports a run that a webhook started, by a sender or by a
// person with a sample.
func isWebhookOrigin(origin string) bool {
	return origin == OriginWebhook || origin == OriginWebhookSample
}

// sampleWebhookBody is what a sample run reads. Body is the body a sender
// would post, as JSON. Event is the event name a provider would send in its
// header, for a webhook that filters on events.
type sampleWebhookBody struct {
	Event string          `json:"event"`
	Body  json.RawMessage `json:"body"`
}

// RunWebhookWithSample runs a webhook once with a body the caller typed.
func (h *Handler) RunWebhookWithSample(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.seesWebhook(w, r, route, hook); !ok {
		return
	}
	// The caller must be able to run the agent: it runs as them.
	caller, ok := h.writer(w, r, route)
	if !ok {
		return
	}
	if hook.State == webhookStateRevoked || hook.State == webhookStatePendingAcceptance {
		writeCodedError(w, http.StatusConflict, codeStateConflict,
			"the webhook is "+hook.State+", which does not allow a sample run")
		return
	}
	if !webhookKindServed(hook.TargetKind) {
		writeCodedError(w, http.StatusNotImplemented, "webhook_kind_not_served",
			"this kind of webhook does not run on this release")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSampleBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the sample may hold at most 512 KB")
		return
	}
	var sample sampleWebhookBody
	if len(raw) == 0 || json.Unmarshal(raw, &sample) != nil || len(sample.Body) == 0 {
		writeError(w, http.StatusBadRequest, "the body must be a JSON object with a `body` and an optional `event`")
		return
	}
	trigger := hook.asTrigger()
	if reason := ignoredEventReason(trigger, sample.Event); reason != "" {
		writeCodedError(w, http.StatusUnprocessableEntity, "webhook_sample_event_ignored", reason)
		return
	}
	body := decodeInboundBody(sample.Body)
	variables := bodyVariables(body)
	if !trigger.AllowVariableOverrides {
		variables = nil
	}
	request := runRequest{
		ProjectID: route.projectID,
		// THE CALLER, never the owner. No Authority and no Resolution: a
		// sample run never takes a grant or a mandate.
		ActorUserID:        caller,
		VersionID:          hook.VersionID,
		Input:              body.Input,
		Origin:             OriginWebhookSample,
		Kinds:              pipelinesAndAgents,
		Payload:            sample.Body,
		PayloadSource:      payloadSource{Provider: trigger.Provider, Event: sample.Event},
		Variables:          variables,
		TriggerKind:        storedTargetKind(trigger),
		WebhookID:          trigger.WebhookID,
		WebhookOverrides:   trigger.Limits,
		OnApprovalRequired: trigger.OnApprovalRequired,
	}
	outcome, err := h.admit(r.Context(), route.schema, request)
	if h.refuseSampleRun(w, err) {
		return
	}
	h.annotateWebhook(r, webhookActionSample, hook, route.projectID)
	writeAccepted(w, route.projectID, outcome)
}

// refuseSampleRun answers a refused sample run and reports whether it did. The
// caller is signed in and holds the run permission, so the refusals can say
// what is wrong.
func (h *Handler) refuseSampleRun(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if status, body, refused := agentworkforce.HTTPRefusal(err); refused {
		writeJSON(w, status, body)
		return true
	}
	if status, body, refused := safety.HTTPRefusal(err); refused {
		writeJSON(w, status, body)
		return true
	}
	if status, body, refused := agentrelease.HTTPRefusal(err); refused {
		writeJSON(w, status, body)
		return true
	}
	switch {
	case errors.Is(err, ErrRunLimited):
		w.Header().Set("Retry-After", agentTriggerRetryAfterSeconds)
		writeError(w, http.StatusTooManyRequests, runLimitSenderText(err))
	case errors.Is(err, ErrRunForbidden):
		writeCodedError(w, http.StatusForbidden, codeRunPermissionRequired, "you may not run this version")
	case errors.Is(err, ErrVersionNotRunnable):
		writeError(w, http.StatusConflict, "the version of this webhook cannot be run")
	case errors.Is(err, ErrTriggerKindChanged):
		writeCodedError(w, http.StatusConflict, codeKindDiffers, "the version is no longer the kind this webhook was made for")
	case errors.Is(err, ErrInputTooLarge):
		writeError(w, http.StatusBadRequest, "`input` is too large")
	case errors.Is(err, ErrInvalidInput):
		writeError(w, http.StatusUnprocessableEntity, "`input` is not valid: it must be UTF-8 text without NUL characters")
	case errors.Is(err, ErrAgentInputRequired):
		writeError(w, http.StatusUnprocessableEntity,
			"`input` is required: this webhook starts an agent, and an agent needs text or a payload to read")
	case errors.Is(err, ErrRuntimeUnavailable):
		writeError(w, http.StatusServiceUnavailable, "this deployment cannot run pipelines or agents")
	default:
		h.log().Error("pipelinetriggers: sample run failed", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the run could not be started")
	}
	return true
}

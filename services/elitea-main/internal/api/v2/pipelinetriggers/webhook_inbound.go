package pipelinetriggers

// The hooks route — ADR-0069 decision 2 and 3, issue 4551.
//
//	POST /api/v2/hooks/{webhookID}
//	POST /api/v2/hooks/{webhookID}/{provider}
//
// Mounted on the ROOT mux, ABOVE the Auth group, exactly where the legacy
// inbound trigger is, and for the same reason (inbound.go): its only
// credential is the secret of the webhook.
//
// The address names no project. The steps are:
//
//  1. read the body once (a signature is computed over the bytes);
//  2. check that the id is the canonical text of a version 4 uuid;
//  3. read the directory (shared 0419) for the project of the webhook;
//  4. turn the project into its tenant schema;
//  5. read the webhook row in that schema;
//  6. from here the path is the one a legacy trigger takes (serveInbound):
//     provider suffix, secret, state, event filter, owner, replay, limits,
//     admission.
//
// Package rule 1 holds: nothing the caller sends selects a tenant or an
// identity. The caller names a webhook. The directory, which only the platform
// writes (in the transaction that creates the webhook), says where it is, and
// what runs comes out of the stored row.
//
// ONE ANSWER FOR EVERY CAUSE. A malformed id, an id with no directory row, a
// directory row whose project has no such webhook, a revoked webhook, a paused
// or suspended one, a webhook that waits for its new owner, a wrong provider
// suffix, a wrong secret and an owner without access all get the same status
// and the same body (webhookRefusal). Which cause it was is written only to
// the audit row and the security signal.
//
// WHAT IS NOT HIDDEN. An unknown id costs one indexed read and a known one
// costs a second read and the secret compare. The package accepts the same
// difference for a legacy trigger: the compare is skipped when no row exists,
// and a caller would have to guess 122 bits to get past it. No delay is added.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// reasonOwnerAccess is the audit reason of a delivery that found its owner
// without the run permission.
const reasonOwnerAccess = "the webhook's owner no longer holds " + RunPermission

// webhookKindServed reports the target kinds a webhook runs: the version
// (pipeline or agent), a turn on a handed-off thread, and the re-check of a
// wait for CI. The last two are the kinds the old per-version trigger had and
// no other route makes; a webhook of an unknown kind answers 501 after
// authentication.
func webhookKindServed(kind string) bool {
	switch kind {
	case TargetKindPipeline, TargetKindAgent, TargetKindWorkspaceThread, TargetKindExternalConditionRecheck:
		return true
	}
	return false
}

// Webhook admits one inbound call to a webhook.
func (h *Handler) Webhook(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	entityType := TargetKindPipeline
	var note *webhookDeliveryNote
	record := func(status int, projectID objectids.ProjectID, userID objectids.UserID, versionID objectids.ApplicationVersionID, reason string) {
		h.recordInbound(r, started, WebhookPath, status, entityType, projectID, userID, versionID, reason)
		note.written(r.Context(), status, reason)
	}

	if h.pool == nil {
		record(http.StatusServiceUnavailable, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "no database on this deployment")
		writeError(w, http.StatusServiceUnavailable, "webhooks are not available on this deployment")
		return
	}
	// THE BODY IS READ ONCE, FIRST, AND KEPT (inbound.go says why).
	raw, err := readInboundRaw(r)
	if err != nil {
		record(http.StatusRequestEntityTooLarge, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "body too large")
		writeError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return
	}
	body := decodeInboundBody(raw)

	id, ok := parseWebhookID(chi.URLParam(r, "webhookID"))
	if !ok {
		record(http.StatusUnauthorized, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "malformed webhook id")
		signalRefusalPresented(r, SignalReasonWebhookIDMalformed)
		writeError(w, http.StatusUnauthorized, webhookRefusal)
		return
	}
	project, err := h.webhookProject(r.Context(), id)
	switch {
	case errors.Is(err, ErrNotFound):
		record(http.StatusUnauthorized, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "no such webhook")
		signalRefusalPresented(r, SignalReasonWebhookUnknown)
		writeError(w, http.StatusUnauthorized, webhookRefusal)
		return
	case err != nil:
		h.log().Error("pipelinetriggers: inbound webhook directory lookup failed", "err", err)
		record(http.StatusServiceUnavailable, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "webhook lookup failed")
		writeError(w, http.StatusServiceUnavailable, "this webhook could not be checked")
		return
	}
	schema, err := tenantschema.Quote(project.String())
	if err != nil {
		h.log().Error("pipelinetriggers: the webhook directory names no project", "err", err)
		record(http.StatusServiceUnavailable, objectids.ProjectID{}, objectids.UserID{}, objectids.ApplicationVersionID{}, "webhook lookup failed")
		writeError(w, http.StatusServiceUnavailable, "this webhook could not be checked")
		return
	}
	hook, err := h.webhookByID(r.Context(), schema, id)
	switch {
	case errors.Is(err, ErrNotFound):
		// The directory and the webhook are written together, so a directory
		// row without its webhook is a fault of this deployment. The sender
		// gets the single refusal and the operator gets the log and the signal.
		h.log().Error("pipelinetriggers: a webhook directory row has no webhook", "project_id", project.String())
		record(http.StatusUnauthorized, project, objectids.UserID{}, objectids.ApplicationVersionID{}, "directory row without a webhook")
		signalRefusalPresented(r, SignalReasonWebhookDirectoryOrphan)
		writeError(w, http.StatusUnauthorized, webhookRefusal)
		return
	case err != nil:
		h.log().Error("pipelinetriggers: inbound webhook lookup failed", "err", err)
		record(http.StatusServiceUnavailable, project, objectids.UserID{}, objectids.ApplicationVersionID{}, "webhook lookup failed")
		writeError(w, http.StatusServiceUnavailable, "this webhook could not be checked")
		return
	}
	entityType = auditEntityType(hook.TargetKind)
	note = &webhookDeliveryNote{handler: h, schema: schema, id: id}

	h.serveInbound(w, r, inboundCall{
		schema: schema, projectID: project, trigger: hook.asTrigger(), raw: raw, body: body,
		record: record, refusalText: webhookRefusal, note: note,
	})
}

// webhookOwnerMayRun checks that the owner holds the run permission now, and
// answers the call when not. It reports whether the call goes on.
//
// An owner without access suspends the webhook and the sender gets the single
// refusal. A permission read that FAILS is not an owner without access: it
// answers 503, so that an outage of the resolver cannot suspend every webhook
// of a deployment, and the sender retries.
func (h *Handler) webhookOwnerMayRun(w http.ResponseWriter, r *http.Request, call inboundCall) bool {
	trigger := call.trigger
	allowed, err := HoldsRunPermission(r.Context(), h.permissions, call.projectID, trigger.CreatedBy)
	if err != nil {
		h.log().Error("pipelinetriggers: the owner of a webhook could not be checked", "err", err)
		call.record(http.StatusServiceUnavailable, call.projectID, trigger.CreatedBy, trigger.VersionID,
			"the owner's access could not be checked")
		writeError(w, http.StatusServiceUnavailable, "this webhook could not be checked")
		return false
	}
	if allowed {
		return true
	}
	h.suspendWebhookForOwner(r.Context(), call.schema, call.projectID, trigger)
	call.note.ownerAccess()
	call.record(http.StatusUnauthorized, call.projectID, trigger.CreatedBy, trigger.VersionID, reasonOwnerAccess)
	signalRefusal(r, call.projectID, SignalReasonOwnerAccessLost)
	writeError(w, http.StatusUnauthorized, call.refusalText)
	return false
}

// webhookDeliveryNote collects what the list of a webhook keeps of one call,
// and writes the row when the call is answered. It is armed only once the
// sender has shown the right secret: a flood of wrong secrets must not push
// real deliveries out of the list. Every method is safe on nil, which is what
// a legacy trigger has.
type webhookDeliveryNote struct {
	handler         *Handler
	schema          string
	id              uuid.UUID
	armed           bool
	signed          bool
	bodyBytes       int
	senderID        string
	event           string
	executionID     string
	versionID       objectids.ApplicationVersionID
	releaseID       objectids.ReleaseID
	repeat          bool
	ownerAccessLost bool
}

// The headers a sender puts its own delivery id in. None of them is signed
// except Standard Webhooks' `webhook-id`, so the value is a label for a
// person reading the list and never a key of anything.
var senderDeliveryHeaders = []string{StandardWebhooksIDHeader, "X-GitHub-Delivery", "X-Gitlab-Event-UUID"}

func (n *webhookDeliveryNote) authenticated(raw []byte, headers http.Header, signed bool) {
	if n == nil {
		return
	}
	n.armed, n.signed, n.bodyBytes = true, signed, len(raw)
	for _, name := range senderDeliveryHeaders {
		if value := strings.TrimSpace(headers.Get(name)); value != "" {
			n.senderID = value
			break
		}
	}
}

func (n *webhookDeliveryNote) sawEvent(event string) {
	if n != nil {
		n.event = event
	}
}

func (n *webhookDeliveryNote) repeated() {
	if n != nil {
		n.repeat = true
	}
}

func (n *webhookDeliveryNote) ownerAccess() {
	if n != nil {
		n.ownerAccessLost = true
	}
}

// ranAs notes the run the call started: its execution, the version it
// executed and the release, when it executed one (ADR-0069 decision 8).
func (n *webhookDeliveryNote) ranAs(outcome runOutcome) {
	if n != nil {
		n.executionID, n.versionID, n.releaseID = outcome.ExecutionID, outcome.VersionID, outcome.ReleaseID
	}
}

// written records the call as answered with status.
func (n *webhookDeliveryNote) written(ctx context.Context, status int, _ string) {
	if n == nil || !n.armed {
		return
	}
	n.handler.recordWebhookDelivery(ctx, n.schema, n.id, webhookDelivery{
		Outcome:          deliveryOutcomeOf(status, n.ownerAccessLost, n.repeat),
		HTTPStatus:       status,
		Event:            n.event,
		SenderDeliveryID: n.senderID,
		BodyBytes:        n.bodyBytes,
		ExecutionID:      n.executionID,
		VersionID:        n.versionID,
		ReleaseID:        n.releaseID,
		Signed:           n.signed,
	})
}

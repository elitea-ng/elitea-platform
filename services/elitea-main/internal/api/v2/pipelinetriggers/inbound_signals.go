package pipelinetriggers

// Inbound trigger refusals become security signals (ADR-0058 decision 3,
// story E2.3, issue #2359).
//
// Every 401 of Trigger is one access.authn_failed with a closed reason (the
// constants below), the plane pipeline_trigger and the route template. The
// signal is handed to the request's sink (internal/accesssignal) after the
// decision and never waits: the sink only enqueues, and a pre-authentication
// signal is folded per reason and client key per second before it costs a
// buffer entry, so a flood of wrong secrets, which already writes one audit
// row per request, adds no unbounded write. The status, the uniform refusal
// body and the audit row are unchanged.
//
// What a signal holds: the reason, the plane, the route template and the
// partition. Never the secret, a signature, the token id of the path or any
// other text of the request. The partition is the project only when the
// server resolved the trigger row in it; a malformed project id or an
// unknown trigger belongs to the platform partition, so a caller cannot
// write into a project's signals by naming it.
//
// A request that presents no credential at all raises nothing (owner
// decision on #3259: signed-out traffic is not an authentication failure).

import (
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// SignalPlane is the plane label of an inbound trigger refusal.
const SignalPlane = "pipeline_trigger"

// The reasons of an inbound trigger refusal: a closed set, one per 401
// branch of Trigger.
const (
	// SignalReasonProjectIDMalformed: the project id of the path is not a
	// project id.
	SignalReasonProjectIDMalformed = "project_id_malformed"
	// SignalReasonTriggerUnknown: no trigger with the path's token id in
	// that project.
	SignalReasonTriggerUnknown = "trigger_unknown"
	// SignalReasonProviderMismatch: the URL suffix is not the trigger's
	// provider.
	SignalReasonProviderMismatch = "provider_mismatch"
	// SignalReasonSecretInvalid: the secret or the signature does not match.
	SignalReasonSecretInvalid = "secret_invalid"
	// SignalReasonTriggerRevoked: the credential matched a revoked trigger.
	SignalReasonTriggerRevoked = "trigger_revoked"
	// SignalReasonCreatorNotParticipant: the credential matched; the trigger
	// creator no longer takes part in the workspace thread.
	SignalReasonCreatorNotParticipant = "creator_not_participant"
	// SignalReasonCreatorPermissionRevoked: the credential matched; the
	// creator no longer holds the run permission.
	SignalReasonCreatorPermissionRevoked = "creator_permission_revoked"
	// SignalReasonVersionGone: the credential matched; its version is gone.
	SignalReasonVersionGone = "version_gone"
	// SignalReasonKindChanged: the credential matched; the version is no
	// longer the kind the trigger was issued for.
	SignalReasonKindChanged = "kind_changed"
	// SignalReasonThreadGone: the credential matched; the workspace thread
	// is gone or no longer handed off.
	SignalReasonThreadGone = "thread_gone"

	// The reasons below belong to the hooks route (ADR-0069). Every one of
	// them is answered with the same single refusal.
	//
	// SignalReasonWebhookIDMalformed: the id of the address is not the
	// canonical text of a version 4 uuid.
	SignalReasonWebhookIDMalformed = "webhook_id_malformed"
	// SignalReasonWebhookUnknown: no directory row names the id.
	SignalReasonWebhookUnknown = "webhook_unknown"
	// SignalReasonWebhookDirectoryOrphan: the directory names a project and
	// that project has no such webhook. The two are written together, so this
	// is a fault of the deployment and not of the sender.
	SignalReasonWebhookDirectoryOrphan = "webhook_directory_orphan"
	// SignalReasonWebhookNotRunning: the credential matched; the webhook is
	// paused, suspended or waiting for its new owner to accept.
	SignalReasonWebhookNotRunning = "webhook_not_running"
	// SignalReasonOwnerAccessLost: the credential matched; the owner no
	// longer holds the run permission in the project.
	SignalReasonOwnerAccessLost = "owner_access_lost"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{
	SignalReasonProjectIDMalformed, SignalReasonTriggerUnknown, SignalReasonProviderMismatch,
	SignalReasonSecretInvalid, SignalReasonTriggerRevoked, SignalReasonCreatorNotParticipant,
	SignalReasonCreatorPermissionRevoked, SignalReasonVersionGone, SignalReasonKindChanged,
	SignalReasonThreadGone, SignalReasonWebhookIDMalformed, SignalReasonWebhookUnknown,
	SignalReasonWebhookDirectoryOrphan, SignalReasonWebhookNotRunning, SignalReasonOwnerAccessLost,
}

// signalRefusal hands one refusal to the request's signal sink. projectID is
// a project the server resolved the trigger in, or 0.
func signalRefusal(r *http.Request, projectID objectids.ProjectID, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, ProjectID: projectID, Reason: reason, Plane: SignalPlane,
	}))
}

// signalRefusalPresented is signalRefusal for a branch decided before the
// trigger row was read: it signals only when the request presented a
// credential on any carrier this package reads (a secret carrier, or the
// signature header of a provider preset). A trigger with a custom signature
// header is not known yet, so a request carrying only that header is
// treated as presenting none here.
func signalRefusalPresented(r *http.Request, reason string) {
	if !anyCredentialPresented(r) {
		return
	}
	signalRefusal(r, objectids.ProjectID{}, reason)
}

// anyCredentialPresented reports a request that carries a secret on one of
// the bearer carriers or a provider preset's signature header.
func anyCredentialPresented(r *http.Request) bool {
	if presentedSecret(r) != "" {
		return true
	}
	for _, header := range []string{GitHubSignatureHeader, StandardWebhooksSignatureHeader} {
		if strings.TrimSpace(r.Header.Get(header)) != "" {
			return true
		}
	}
	return false
}

// credentialPresented reports a request that carries the credential the
// trigger's stored mode reads: its signature header for a signing trigger,
// a secret carrier otherwise.
func credentialPresented(r *http.Request, trigger triggerRow) bool {
	if modeSigns(trigger.AuthMode) {
		return trigger.SignatureHeader != "" && strings.TrimSpace(r.Header.Get(trigger.SignatureHeader)) != ""
	}
	return presentedSecret(r) != ""
}

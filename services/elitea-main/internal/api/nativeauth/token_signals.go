package nativeauth

// Native sign-in refusals become security signals (ADR-0058 decision 3,
// story E2.3, issue #2359).
//
// Each refusal of a token request (a client that is not registered or is
// disabled, an authorization code that is invalid or replayed, a refresh
// token that is invalid, reused or of a revoked device) is one
// access.authn_failed, and each refusal of the endpoint's failure limits
// (token, authorize, revoke) one access.authn_throttled, handed to the
// request's sink (internal/accesssignal), which only enqueues: the OAuth
// answers, the device revocation of a replay and its audit row are
// unchanged. A token request that reaches the failure limit with this very
// failure gives the failure, not a second signal.
//
// A signal holds the reason, the plane, the stage and the route template:
// never the client id, the code, the verifier, the refresh token, the device
// name or anything else the caller sent. It belongs to the platform
// partition and names nobody. A malformed request (400 invalid_request) is
// not a refused credential and raises nothing; nor does a store that did
// not answer (503).

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// SignalPlane is the plane label of a native sign-in refusal.
const SignalPlane = "native"

// The reasons of a refused token request: a closed set.
const (
	// SignalReasonInvalidClient: the client is not registered or is
	// disabled.
	SignalReasonInvalidClient = "invalid_client"
	// SignalReasonInvalidGrant: the authorization code is invalid or
	// expired.
	SignalReasonInvalidGrant = "invalid_grant"
	// SignalReasonCodeReplay: the authorization code was already used (the
	// device it signed in is revoked).
	SignalReasonCodeReplay = "code_replay"
	// SignalReasonRefreshInvalid: the refresh token is invalid.
	SignalReasonRefreshInvalid = "refresh_invalid"
	// SignalReasonRefreshReuse: a rotated refresh token was used again (the
	// device is revoked).
	SignalReasonRefreshReuse = "refresh_reuse"
	// SignalReasonDeviceRevoked: the refresh token belongs to a revoked,
	// expired or deactivated device.
	SignalReasonDeviceRevoked = "device_revoked"
	// SignalReasonInvalidTarget: the `resource` is missing, unknown, not the
	// approved one, or sent by an app (RFC 8707).
	SignalReasonInvalidTarget = "invalid_target"
	// SignalReasonResourceDisabled: the server of the resource is switched
	// off.
	SignalReasonResourceDisabled = "resource_disabled"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{
	SignalReasonInvalidClient, SignalReasonInvalidGrant, SignalReasonCodeReplay,
	SignalReasonRefreshInvalid, SignalReasonRefreshReuse, SignalReasonDeviceRevoked,
	SignalReasonInvalidTarget, SignalReasonResourceDisabled,
}

// The limiter stages of the native sign-in.
const (
	SignalStageToken     = "native_token"
	SignalStageAuthorize = "native_authorize"
	SignalStageRevoke    = "native_revoke"
)

// signalFailed hands one refused token request to the request's sink.
func signalFailed(r *http.Request, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: reason, Plane: SignalPlane,
	}))
}

// signalThrottled hands one failure-limit refusal to the request's sink.
func signalThrottled(r *http.Request, stage string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnThrottled, Stage: stage, Plane: SignalPlane,
	}))
}

// signalAgentAdminRefused hands one refused grant for the administration MCP
// endpoint to the request's sink. The person and the client are known: the
// code or the refresh token was valid.
func signalAgentAdminRefused(r *http.Request, reason, clientID string, userID objectids.UserID) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: reason, UserGUID: userID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: clientID,
	}))
}

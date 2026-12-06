package scim

// SCIM credential refusals become security signals (ADR-0058 decision 3,
// story E2.3, issue #2359).
//
// The SCIM tree's bearer check and the token endpoint refuse a credential
// before anything else runs, and before the audit middleware (auth.go). Each
// refusal is now one access.authn_failed, and a refusal of the token
// endpoint's failure limit one access.authn_throttled, handed to the
// request's sink (internal/accesssignal), which only enqueues: no status,
// body, header or timing moves. A pre-authentication signal is folded per
// reason and client key per second, so a flood costs one buffer entry per
// client per second.
//
// A signal holds the reason, the plane and the route template: never the
// bearer, the client id, the client secret, or anything else the caller
// sent. It belongs to the platform partition and names nobody: a SCIM client
// is not a person.
//
// A request that presents no credential at all raises nothing (owner
// decision on #3259). A dependency fault (503) is not a statement about the
// caller and raises nothing either.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// The planes of a SCIM refusal.
const (
	// SignalPlaneBearer is the SCIM tree's bearer check.
	SignalPlaneBearer = "scim_bearer"
	// SignalPlaneToken is the SCIM OAuth token endpoint.
	SignalPlaneToken = "scim_token"
)

// The reasons of a SCIM refusal: a closed set.
const (
	// SignalReasonBearerMalformed: an Authorization header that is not a
	// usable bearer credential.
	SignalReasonBearerMalformed = "bearer_malformed"
	// SignalReasonBearerInvalid: a bearer the client store rejected.
	SignalReasonBearerInvalid = "bearer_invalid"
	// SignalReasonClientCredentialsIncomplete: a client id without a secret,
	// or a secret without a client id.
	SignalReasonClientCredentialsIncomplete = "client_credentials_incomplete"
	// SignalReasonClientInvalid: client authentication failed.
	SignalReasonClientInvalid = "client_invalid"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{
	SignalReasonBearerMalformed, SignalReasonBearerInvalid,
	SignalReasonClientCredentialsIncomplete, SignalReasonClientInvalid,
}

// SignalStageToken is the limiter stage of the token endpoint's failure
// limit.
const SignalStageToken = "scim_token"

// signalFailed hands one refused credential to the request's signal sink.
func signalFailed(r *http.Request, plane, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: reason, Plane: plane,
	}))
}

// signalThrottled hands one refusal of the token endpoint's failure limit to
// the request's signal sink.
func signalThrottled(r *http.Request) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnThrottled, Stage: SignalStageToken, Plane: SignalPlaneToken,
	}))
}

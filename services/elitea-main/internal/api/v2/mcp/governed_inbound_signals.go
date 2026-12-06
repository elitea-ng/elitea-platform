package mcp

// Governed inbound MCP refusals become security signals (ADR-0058 decision
// 3, story E2.3, issue #2359).
//
// Each 401 the resource server answers itself is one access.authn_failed
// with a closed reason, the plane mcp and the route template, handed to the
// request's sink (internal/accesssignal), which only enqueues: no status,
// challenge, body or timing moves. A platform credential the resource server
// passes on is refused, and signalled, by the authentication middleware
// (E2.2, #2358), never twice.
//
// A signal holds the reason, the plane and the route template: never the
// token, its claims, the OAuth client id or anything else the caller sent.
// It belongs to the platform partition (the project of the path is the
// caller's text) and names nobody: the token was not trusted, or its user is
// unknown or inactive.
//
// A request with no Authorization header raises nothing (owner decision on
// #3259). The 503 of a user store that did not answer is a dependency fault
// and raises nothing either.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// SignalPlane is the plane label of a governed MCP refusal.
const SignalPlane = "mcp"

// The reasons of a governed MCP refusal: a closed set.
const (
	// SignalReasonTokenInvalid: the verifier refused a token from a
	// recognised issuer.
	SignalReasonTokenInvalid = "token_invalid"
	// SignalReasonPrincipalInactive: the token verified; its user is unknown
	// or inactive.
	SignalReasonPrincipalInactive = "principal_inactive"
	// SignalReasonTokenNotAccepted: an OAuth-only endpoint got a credential
	// that is not a token of a recognised issuer.
	SignalReasonTokenNotAccepted = "token_not_accepted"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{SignalReasonTokenInvalid, SignalReasonPrincipalInactive, SignalReasonTokenNotAccepted}

// signalRefused hands one refusal to the request's signal sink.
func signalRefused(r *http.Request, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: reason, Plane: SignalPlane,
	}))
}

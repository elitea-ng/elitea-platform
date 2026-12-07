// Package clienttelemetry resolves which client telemetry policy applies to a
// caller (ADR-0058 §12, story E9.1a). The policy follows the DEVICE, not the
// bundle: the desktop renders the desktop build of the web application, and
// inside it the desktop policy applies, never the web one. So the kind is
// derived from the credential the server verified, never from a header, a
// query parameter or a body field of the request.
//
// For a native app that credential is its device session, and the session's
// platform is what the device declared when it signed in (a native client is
// public: nothing the server holds proves which build is on the other end).
// It is fixed for the session's life, and an honest build declares its own
// platform. The policy is the consent rule those builds apply. A modified
// client is outside it whatever kind it claims, and what any report may hold
// is bounded by the server's own checks on receipt (E9.1b), not by this kind.
// A native session whose platform maps to no kind (`other`) gets forbidden.
//
// The receiving route (E9.1b) and the device signal stories (E9.12) call
// KindOfCaller and PolicyFor; the token response and the platform settings
// deliver the caller's own entry.
package clienttelemetry

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// Kind is a client kind of the client_telemetry section.
type Kind string

const (
	KindWeb     Kind = "web"
	KindDesktop Kind = "desktop"
	KindMobile  Kind = "mobile"
)

// Kinds lists the three kinds.
func Kinds() []Kind { return []Kind{KindWeb, KindDesktop, KindMobile} }

// KindOfPlatform maps a native device session's platform
// (elitea_auth.native_sessions.platform) to a kind: macos, windows and linux
// are desktop; ios and android are mobile. `other` and anything else map to
// no kind (ok false).
func KindOfPlatform(platform string) (Kind, bool) {
	switch platform {
	case "macos", "windows", "linux":
		return KindDesktop, true
	case "ios", "android":
		return KindMobile, true
	default:
		return "", false
	}
}

// KindOfCaller answers the kind of an authenticated principal from what its
// credential validator verified: a browser session (single sign-on, Form or
// sealed break-glass) is web; a native device session is the kind of its
// session row's platform. Every other credential (a personal access token, a
// run token, a system token, a hand-built principal) is no client and answers
// ok false. auth.User carries no field a client can set: CredentialKind and
// NativePlatform are written only by the validators and never serialised, so
// a client-supplied kind cannot reach this function.
func KindOfCaller(user auth.User) (Kind, bool) {
	switch user.CredentialKind {
	case auth.CredentialKindSession, auth.CredentialKindForm, auth.CredentialKindSealed:
		return KindWeb, true
	case auth.CredentialKindNative:
		return KindOfPlatform(user.NativePlatform)
	default:
		return "", false
	}
}

// PolicyFor answers the policy of one kind from the section. An unknown kind
// answers forbidden: a kind this code cannot name may send nothing.
func PolicyFor(policy platformconfig.ClientTelemetryPolicy, kind Kind) string {
	switch kind {
	case KindWeb:
		return policy.Web
	case KindDesktop:
		return policy.Desktop
	case KindMobile:
		return policy.Mobile
	default:
		return platformconfig.TelemetryForbidden
	}
}

// EntryFor answers the object a client of kind receives: its policy and the
// section's level.
func EntryFor(policy platformconfig.ClientTelemetryPolicy, kind Kind) platformconfig.ClientTelemetry {
	return policy.Entry(PolicyFor(policy, kind))
}

// EntryForCaller answers the entry the platform settings response carries.
// A caller with no client kind (signed out, a personal access token, a run
// token) gets the web entry, because the web application is what reads that
// response in a browser. A native session whose platform maps to no kind
// gets forbidden at the section's level, never the web entry: the token
// response gives that device no entry either.
func EntryForCaller(policy platformconfig.ClientTelemetryPolicy, user auth.User, authenticated bool) platformconfig.ClientTelemetry {
	if !authenticated {
		return EntryFor(policy, KindWeb)
	}
	if kind, ok := KindOfCaller(user); ok {
		return EntryFor(policy, kind)
	}
	if user.CredentialKind == auth.CredentialKindNative {
		return platformconfig.ClientTelemetry{Policy: platformconfig.TelemetryForbidden, Level: policy.Level}
	}
	return EntryFor(policy, KindWeb)
}

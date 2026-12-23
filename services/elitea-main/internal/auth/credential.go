package auth

import (
	"errors"
	"fmt"
)

var (
	// ErrCredentialRejected is an ordinary authentication result: the supplied
	// credential is malformed, expired, revoked, or unknown.
	ErrCredentialRejected = errors.New("authentication credential rejected")
	// ErrCredentialValidationUnavailable identifies configuration, storage, or
	// integrity failures while checking a credential. Callers must fail closed
	// without converting this outage into anonymous or public access.
	ErrCredentialValidationUnavailable = errors.New("authentication credential validation unavailable")
	// ErrDeviceRevoked is a NATIVE credential whose device session (refresh-
	// token family) is revoked, expired, or belongs to a deactivated or deleted
	// user (ADR-0025 decision 4). It WRAPS ErrCredentialRejected, so every
	// caller that only knows "rejected" keeps treating it as a refusal; a caller
	// that recognises it answers `{"error":"device_revoked"}`, which a native
	// client reads as "wipe local data" rather than "refresh once".
	//
	// Only a validator that recognised a native credential may return it.
	ErrDeviceRevoked = fmt.Errorf("%w: device session revoked", ErrCredentialRejected)
	// ErrLegacyPATFormat is a personal access token in the legacy signed
	// format on a deployment that refuses that format
	// (ELITEA_PAT_LEGACY_FORMAT=reject, issue 2961). It WRAPS
	// ErrCredentialRejected; a caller that recognises it names the reason
	// `legacy_pat_format`, so the token's owner knows to replace it.
	ErrLegacyPATFormat = fmt.Errorf("%w: legacy personal access token format refused", ErrCredentialRejected)
	// ErrMCPTokenNotAccepted is a live or dead access token of an `mcp`-kind
	// client, or any session with an audience, sent to a general route
	// (ADR-0064 decision 4). Such a token opens the endpoint of its audience
	// and nothing else. It WRAPS ErrCredentialRejected, so a caller that
	// only knows "rejected" refuses it too.
	ErrMCPTokenNotAccepted = fmt.Errorf("%w: a token of an MCP client is not accepted here", ErrCredentialRejected)
	// ErrMCPResourceDisabled is a live access token of an `mcp`-kind client
	// sent to the route of its own resource while that resource is switched
	// off (ADR-0064 A2.11). It WRAPS ErrCredentialRejected too.
	ErrMCPResourceDisabled = fmt.Errorf("%w: the endpoint this token was issued for is switched off", ErrCredentialRejected)
)

package llmproxy

// The assembler of a model request (ADR-0058 decision 3, E1.19 #2567).
//
// The gateway honours an untrusted-content envelope or a tool-role part only
// on a request a trusted assembler built: the Rust worker, or a first-party
// engine (DeepWiki, Inventory). Otherwise a caller could wrap its own text in
// an envelope and be typed as the victim of an injection. So the signed
// identity tuple names the assembler (scheme v3, identity.go), and only this
// process sets it:
//
//   - modelgrpc marks the request context with the class of the PEER IDENTITY
//     the mTLS interceptor verified (AssemblerPeers.Mark): the worker's
//     configured identity, or the sub-application callback identity. The key
//     is unexported, so no header, body field or middleware can set it, and
//     the public /llm route never has it.
//   - resolveIdentity turns the class into the value: `worker`, or
//     `engine:<id>` where <id> is the provider of the verified callback
//     token's grant (CallbackEngineResolver), read only after the callback
//     execution id verified against the token that authenticated the call.
//   - stripIdentityHeaders removes an inbound X-Elitea-Assembler, so a value a
//     caller sends never reaches the signature.
//
// A value outside the bound (maxAssemblerLen, [a-z0-9:_-]) is not signed: the
// tuple is signed as v1/v2, with no assembler.

import (
	"context"
	"log/slog"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// HeaderAssembler carries the assembler in the signed tuple (v3).
const HeaderAssembler = "X-Elitea-Assembler"

const (
	// AssemblerWorker is the agent worker.
	AssemblerWorker = "worker"
	// AssemblerEnginePrefix starts an engine assembler: `engine:<id>`.
	AssemblerEnginePrefix = "engine:"
	// AssemblerDesktopPrefix starts a desktop assembler: `desktop:<device
	// id>` (ADR-0058 E9.11a, desktop_assembler.go). It is never a trusted
	// assembler: it only asks the gateway to check the device's signature.
	AssemblerDesktopPrefix = "desktop:"
	// maxAssemblerLen bounds the assembler value (owner decision, 2026-12-04).
	maxAssemblerLen = 64
	// maxEngineIDLen bounds the engine id after the prefix.
	maxEngineIDLen = 48
)

// assemblerPeer is the class of a verified peer identity.
type assemblerPeer int

const (
	peerNone assemblerPeer = iota
	peerWorker
	peerEngine
)

type assemblerPeerKey struct{}

// AssemblerPeers names the verified workload identities that assemble model
// requests: the worker's (ELITEA_MODEL_SERVICE_WORKER_IDENTITY) and the
// sub-application callback identity (ELITEA_MODEL_SERVICE_ENGINE_IDENTITY).
// An empty one maps no peer.
type AssemblerPeers struct {
	Worker string
	Engine string
}

// Mark returns ctx marked with the class of peerIdentity, the identity the
// mTLS interceptor verified for this call. A peer that matches neither
// identity leaves ctx unmarked (no assembler), as does an empty identity.
func (p AssemblerPeers) Mark(ctx context.Context, peerIdentity string) context.Context {
	class := peerNone
	switch {
	case peerIdentity == "":
	case p.Worker != "" && peerIdentity == p.Worker:
		class = peerWorker
	case p.Engine != "" && peerIdentity == p.Engine:
		class = peerEngine
	}
	return context.WithValue(ctx, assemblerPeerKey{}, class)
}

func assemblerPeerFrom(ctx context.Context) assemblerPeer {
	class, _ := ctx.Value(assemblerPeerKey{}).(assemblerPeer)
	return class
}

// CallbackEngineResolver is the optional part of an ExecutionVerifier that
// names the engine a callback token was minted for: the provider of the
// token's recorded grant (deepwiki, inventory). tokenID is the principal's
// token, the one that authenticated the request.
type CallbackEngineResolver interface {
	CallbackEngine(ctx context.Context, projectID, userID, tokenID string) (string, error)
}

// resolveAssembler is the assembler of a request whose identity id has
// already been resolved (execution id verified).
func resolveAssembler(ctx context.Context, verifier ExecutionVerifier, id identity) string {
	switch assemblerPeerFrom(ctx) {
	case peerWorker:
		return AssemblerWorker
	case peerEngine:
		// Only a verified callback execution names an engine: the id is kept
		// by verifiedExecutionID only when it names the token that
		// authenticated this call.
		if !strings.HasPrefix(id.executionID, CallbackExecutionPrefix) {
			return ""
		}
		resolver, ok := verifier.(CallbackEngineResolver)
		user, authenticated := principalToken(ctx)
		if !ok || !authenticated {
			return ""
		}
		ctx, cancel := context.WithTimeout(ctx, executionVerifyTimeout)
		defer cancel()
		engine, err := resolver.CallbackEngine(ctx, id.projectID, id.userID, user)
		if err != nil || !validEngineID(engine) {
			// Served without an assembler (untrusted). Say why: otherwise an
			// engine whose envelopes are not honoured leaves no trace. No
			// token, id or engine value is logged.
			reason := "no engine grant for the verified callback token"
			if err != nil {
				reason = "callback engine lookup failed"
			} else if engine != "" {
				reason = "engine id outside the assembler bound"
			}
			slog.Default().WarnContext(ctx, "llmproxy: engine model call signed without an assembler",
				slog.String("reason", reason))
			return ""
		}
		return AssemblerEnginePrefix + engine
	default:
		return ""
	}
}

// validAssembler reports whether value may be signed.
func validAssembler(value string) bool {
	if value == "" || len(value) > maxAssemblerLen {
		return false
	}
	if value == AssemblerWorker {
		return true
	}
	if device, ok := strings.CutPrefix(value, AssemblerDesktopPrefix); ok {
		return validDeviceID(device)
	}
	engine, ok := strings.CutPrefix(value, AssemblerEnginePrefix)
	return ok && validEngineID(engine)
}

func validEngineID(engine string) bool {
	if engine == "" || len(engine) > maxEngineIDLen {
		return false
	}
	for i := 0; i < len(engine); i++ {
		c := engine[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// principalToken is the token id of the authenticating principal.
func principalToken(ctx context.Context) (string, bool) {
	user, ok := auth.UserFromContext(ctx)
	if !ok || user.TokenID == "" {
		return "", false
	}
	return user.TokenID, true
}

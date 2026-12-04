package llmproxy

// The verified assembler of a request (ADR-0058 decision 3, E1.19 #2567).
//
// elitea-main signs who built a model request into the identity tuple
// (scheme v3, identity.go): "worker" for the agent worker, "engine:<id>" for a
// sub-application engine, derived from the verified mTLS peer of its own
// ModelService and the verified callback token, never from a caller's header.
// The gateway reads the assembler only from a tuple that verified under v3
// and keeps it on the request context (AssemblerFromContext) for the detectors
// that type untrusted content (E1.6a #2347): only a TRUSTED assembler's
// envelopes and tool-role parts may be honoured.
//
// Trust: "worker" is trusted; "engine:<id>" is trusted when <id> is in the
// first-party engine list (GATEWAY_FIRST_PARTY_ENGINES, default deepwiki and
// inventory). Any other engine is accepted as a plain, untrusted assembler:
// the request is served as before, and its envelopes are not honoured. A
// value outside the bound (64 bytes of [a-z0-9:_-]) is no assembler.

import (
	"context"
	"net/http"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

const (
	// AssemblerWorker is the agent worker.
	AssemblerWorker = "worker"
	// AssemblerEnginePrefix starts an engine assembler: "engine:<id>".
	AssemblerEnginePrefix = "engine:"
	maxAssemblerLen       = 64
)

// DefaultFirstPartyEngines are the engines this release ships.
var DefaultFirstPartyEngines = []string{"deepwiki", "inventory"}

// contextKeyAssembler carries the verified Assembler set by buildContext.
const contextKeyAssembler schemas.BifrostContextKey = "elitea-assembler"

// Assembler is the verified assembler of a request. The zero value is "no
// assembler": a direct call, or a tuple verified under v1/v2.
type Assembler struct {
	// Name is "worker", "engine:<id>" or empty.
	Name string
	// Trusted is true for the worker and a first-party engine.
	Trusted bool
}

// classifyAssembler is the Assembler of a verified assembler value.
func classifyAssembler(value string, firstParty map[string]bool) Assembler {
	if !assemblerInBound(value) {
		return Assembler{}
	}
	if value == AssemblerWorker {
		return Assembler{Name: value, Trusted: true}
	}
	if engine, ok := strings.CutPrefix(value, AssemblerEnginePrefix); ok && engine != "" {
		return Assembler{Name: value, Trusted: firstParty[engine]}
	}
	// A value elitea-main never signs: kept for the record, never trusted.
	return Assembler{Name: value}
}

func assemblerInBound(value string) bool {
	if value == "" || len(value) > maxAssemblerLen {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != ':' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// AssemblerFromContext is the verified assembler buildContext put on ctx;
// the zero Assembler when there is none.
func AssemblerFromContext(ctx context.Context) Assembler {
	if ctx == nil {
		return Assembler{}
	}
	assembler, _ := ctx.Value(contextKeyAssembler).(Assembler)
	return assembler
}

// WithFirstPartyEngines sets the engine ids whose assembler is trusted
// (GATEWAY_FIRST_PARTY_ENGINES). Without the option the handler trusts
// DefaultFirstPartyEngines.
func WithFirstPartyEngines(ids []string) HandlerOption {
	return func(h *Handler) { h.firstPartyEngines = engineSet(ids) }
}

func engineSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			set[id] = true
		}
	}
	return set
}

// verifiedAssembler is the Assembler of a request whose identity already
// verified (buildContext): only a v3 tuple names one.
func (h *Handler) verifiedAssembler(hdr http.Header) Assembler {
	if hdr.Get(headerAssembler) == "" {
		return Assembler{}
	}
	value, ok := verifyIdentity(hdr, h.identitySecret)
	if !ok || value == "" {
		return Assembler{}
	}
	engines := h.firstPartyEngines
	if engines == nil {
		engines = engineSet(DefaultFirstPartyEngines)
	}
	return classifyAssembler(value, engines)
}

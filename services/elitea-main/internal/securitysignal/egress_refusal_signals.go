package securitysignal

// Main's own outbound refusals (ADR-0058 section 3, story E3.5a, issue
// 2373).
//
// elitea-main dials hosts a tenant or an administrator names: webhook
// receivers, MCP servers and their OAuth endpoints, credential connection
// checks, the audit export webhook, Git hosts of Code workspaces, push
// services, identity providers, pipeline HTTP actions. The guard of
// internal/infra/egress refuses a metadata, loopback or private address, a
// host or port outside an allowlist, a scheme it does not dial, and a name
// that does not resolve, and hands each refusal to the observer installed
// here (EgressRefusalSignals.Observe, installed by cmd/elitea-main).
//
// Each refusal is one egress.host_refused (disposition blocked, severity
// medium from the registry):
//
//   - the label reason:<the egress proxy's reason> (the shared table of
//     ADR-0058 E3.4, libs/proto/contracts/egress-refusal-reasons-v1.json)
//     and the label surface:<the part of Main that dialled>;
//   - the refused destination as provenance {kind egress, url_host
//     host[:port]}: the host the caller named, never the URL's path, query
//     or userinfo and never the addresses it resolved to (ingest applies
//     the URL host grammar and drops a host that fails it, counted);
//   - the project of the request (egress.WithProject, set by the project
//     gates of the API layer once they authorised the caller), so the
//     signal lands in that project's partition; a refusal outside a project
//     (administrator configuration, the audit export, web push, an identity
//     provider) is in the platform partition;
//   - the person of the request as the actor when one is signed in, else a
//     system actor (elitea-main).
//
// The request path never waits for it: Observe derives the input and
// offers it to the request-path buffer's authenticated budget, which never
// blocks and drops and counts when full. The budget is the authenticated
// one because every surface runs for an authenticated caller or for Main
// itself; none is reachable before sign-in. Coalescing is ingest's (60
// seconds per dedup key): a retrying client that refuses many times in a
// window costs one row and the rule counters see every one.

import (
	"context"
	"net"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// LabelSurface names the part of elitea-main that refused an outbound call.
const LabelSurface = "surface:"

// MainSourceService is the src_endpoint.svc_name of Main's own signals.
const MainSourceService = "elitea-main"

// EgressRefusalInput is the ingest input of one refusal of Main's egress
// guard, and false for a refusal with no reason (a verdict outside the
// shared table) or no surface.
func EgressRefusalInput(r egress.Refusal, userID objectids.UserID, at time.Time) (Input, bool) {
	reason := r.Reason()
	if reason == "" || !r.Surface.Valid() {
		return Input{}, false
	}
	if at.IsZero() {
		at = time.Now()
	}
	in := Input{
		EventID:       uuid.NewString(),
		Time:          at.UTC(),
		ProjectID:     r.ProjectID,
		Type:          TypeEgressHostRefused,
		Disposition:   DispositionBlocked,
		Labels:        []string{LabelReason + reason, LabelSurface + string(r.Surface)},
		Origin:        OriginServer,
		SourceService: MainSourceService,
		Actor:         InputActor{Type: "system", ID: MainSourceService, Role: "subject"},
	}
	if userID.Valid() {
		in.Actor = InputActor{Type: "user", UserID: userID, Role: "subject"}
	}
	if host := egressRefusalHost(r.Host, r.Port); host != "" {
		in.Provenance = &InputProvenance{Kind: ProvenanceKindEgress, URLHost: host}
	}
	return in, true
}

// egressRefusalHost is host[:port] in the URL host form, or "" without a
// host.
func egressRefusalHost(host, port string) string {
	if host == "" {
		return ""
	}
	if port == "" {
		if net.ParseIP(host) != nil && net.ParseIP(host).To4() == nil {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(host, port)
}

// EgressRefusalSignals offers each refusal of Main's egress guard to the
// request-path buffer. A nil Buffer sends nothing.
type EgressRefusalSignals struct {
	Buffer *Buffer
	// Now is the clock; nil means time.Now (tests set it).
	Now func() time.Time
}

// Observe is the guard's refusal observer (egress.InstallRefusalObserver).
// It never blocks.
func (s EgressRefusalSignals) Observe(ctx context.Context, r egress.Refusal) {
	if s.Buffer == nil {
		return
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	var userID objectids.UserID
	if user, ok := auth.UserFromContext(ctx); ok {
		userID, _ = user.OwningUserID()
	}
	in, ok := EgressRefusalInput(r, userID, now())
	if !ok {
		return
	}
	if span := spanTraceID(ctx); span != "" {
		in.TraceID = span
	}
	s.Buffer.Offer(BudgetAuthenticated, in)
}

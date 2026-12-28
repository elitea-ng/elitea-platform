package securitysignal

// The egress proxy's refusal signals (ADR-0058 section 3, story E3.6,
// issue #2376): EgressAuditService.ReportSignals
// (internal/transport/runtimegrpc/egressaudit), adapted by
// internal/securitysignal/egresssink.
//
// The proxy aggregates one signal per refusal reason per run per window and
// sends its count. What the signal carries:
//
//   - type egress.host_refused (disposition blocked), egress.volume_limit
//     (blocked) or egress.token_invalid (rejected);
//   - the label reason:<the proxy's reason constant>;
//   - the refused destination as provenance {kind egress, url_host
//     host[:port]} (ingest applies the URL host grammar and drops a host
//     that fails it, counted); the egress endpoint field of the envelope
//     (#2372) replaces it;
//   - a run the proxy verified from its run token: the execution and the
//     project, so the signal lands in the project's partition and ingest
//     attaches the run;
//   - for a refusal whose run is unknown: no project (the platform
//     partition) and the client key (the peer address);
//   - a count above one as an aggregated signal (signal.count, first_seen,
//     last_seen), which moves the coalescing window and the rule counters
//     by its count, as the gateway's folded refusals do.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net"
	"strconv"
	"strings"
	"time"
)

// EgressProxySourceService is the src_endpoint.svc_name of an egress proxy
// signal.
const EgressProxySourceService = "elitea-egress-proxy"

// EgressProxySignal is one validated signal of the egress proxy.
type EgressProxySignal struct {
	EventID     string
	Type        string
	Reason      string
	Host        string
	Port        int
	ExecutionID string
	ProjectID   objectids.ProjectID
	ClientKey   string
	Count       int64
	FirstSeen   time.Time
	LastSeen    time.Time
}

// DeriveEgressProxySignal answers the ingest input of one proxy signal, and
// false for a type that is not an egress proxy type.
func DeriveEgressProxySignal(s EgressProxySignal) (Input, bool) {
	var disposition Disposition
	switch s.Type {
	case "egress.host_refused", "egress.volume_limit":
		disposition = DispositionBlocked
	case "egress.token_invalid":
		disposition = DispositionRejected
	default:
		return Input{}, false
	}
	if s.Count < 1 || s.Reason == "" {
		return Input{}, false
	}
	last := s.LastSeen
	if last.IsZero() {
		last = s.FirstSeen
	}
	in := Input{
		EventID:     s.EventID,
		Time:        last.UTC(),
		Type:        s.Type,
		Disposition: disposition,
		Labels:      []string{LabelReason + s.Reason},
		Origin:      OriginServer,
		Actor:       InputActor{Type: "unknown"},
		// The workload that dialled: the OCSF src_endpoint of the Network
		// Activity form (E4.6, #2393).
		SourceService: EgressProxySourceService,
	}
	if host := egressURLHost(s.Host, s.Port); host != "" {
		in.Provenance = &InputProvenance{Kind: ProvenanceKindEgress, URLHost: host}
	}
	if s.ProjectID.Valid() && s.ExecutionID != "" {
		in.ProjectID, in.ExecutionID = s.ProjectID, s.ExecutionID
	} else {
		in.ClientKey = s.ClientKey
	}
	if s.Count > 1 {
		in.aggregated = &aggregate{count: s.Count, first: s.FirstSeen.UTC(), last: last.UTC()}
	}
	return in, true
}

// egressURLHost is host[:port] in the URL host form (an IPv6 literal in
// brackets), or "" without a host.
func egressURLHost(host string, port int) string {
	if host == "" {
		return ""
	}
	if len(host) > 1 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	if port <= 0 || port > 65535 {
		// The proxy sends a bare IPv6 literal (SplitHostPort strips the
		// brackets), and a token refusal carries no port: write it in
		// brackets, the form URLHost answers for it.
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

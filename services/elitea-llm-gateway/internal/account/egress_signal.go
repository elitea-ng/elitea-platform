package account

// egress_signal.go: the security signal of a provider credential refused by
// the egress allowlist (ADR-0058 section 3, story E3.5b, issue #2374).
//
// A credential whose api_base names a host outside the allowlist is refused
// in GetKeysForProvider; the refusal is also a possible exfiltration attempt
// (a project member can author a base URL), so it becomes one
// egress.host_refused (severity medium) on the gateway's signal stream:
//
//   - reason:host-not-allowed (the egress proxy's vocabulary, E3.4 #2372);
//   - the refused destination, host and port, in provenance.url_host (Main
//     records the provenance kind egress). The host goes into the signal
//     ONLY: the log line and the returned error keep omitting it;
//   - the project of the request, and the credential's owner project as the
//     bounded label credential_project:<id>;
//   - the execution id of the request when it has one.
//
// LIMITER: one misconfigured credential on a busy route must not fill the
// detection stream (the publisher's flood aggregation covers resource.* and
// the edge identity refusals only). The refusals of one request project,
// credential and host are counted for a window (EgressSignalWindow) from
// the first, and the window's ONE message carries the count, published when
// the window ends (a ticker, or the next refusal after it). A signal is
// therefore published up to one window late. At most egressSignalMaxKeys
// windows are open; past that a refusal is published at once, alone (the
// publisher's bounded queue then drops and counts). Stop publishes every
// open window.
//
// Publishing never blocks and never changes the refusal: a nil publisher is
// a no-op and the refusal path is the one it was. There is no table
// backstop: a lost message is counted by type
// (gateway_security_signal_publish_failed_total) and elitea-main raises
// platform.signal_dropped from it (ADR-0058 decision 4).

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const (
	// EgressSignalWindow is the limiter's window per request project,
	// credential and host.
	EgressSignalWindow = 60 * time.Second
	// egressSignalTick is how often the open windows are checked.
	egressSignalTick = time.Second
	// egressSignalMaxKeys bounds the open windows.
	egressSignalMaxKeys = 1024
	// EgressRefusedSignalReason is the reason label value (the egress
	// proxy's vocabulary).
	EgressRefusedSignalReason = "host-not-allowed"
)

// ContextKeyExecutionID carries the runtime execution id of the request on
// its BifrostContext (set by the /llm handler from the signed identity).
const ContextKeyExecutionID schemas.BifrostContextKey = "elitea-execution-id"

type egressSignalKey struct {
	project, owner, config, host string
}

type egressSignalWindow struct {
	sig   signalpub.Signal
	count int64
	first time.Time
	last  time.Time
}

// egressSignals is the limiter in front of the publisher.
type egressSignals struct {
	pub    *signalpub.Publisher
	now    func() time.Time
	window time.Duration

	mu   sync.Mutex
	open map[egressSignalKey]*egressSignalWindow
}

func newEgressSignals(pub *signalpub.Publisher, now func() time.Time) *egressSignals {
	if now == nil {
		now = time.Now
	}
	return &egressSignals{pub: pub, now: now, window: EgressSignalWindow, open: map[egressSignalKey]*egressSignalWindow{}}
}

// SetSignalPublisher wires the publisher of the egress refusal signal and
// starts the limiter's ticker. The returned stop ends the ticker and
// publishes every open window; call it before the publisher stops. A nil
// publisher publishes nothing.
func (a *EliteaAccount) SetSignalPublisher(p *signalpub.Publisher) (stop func()) {
	if a == nil || p == nil {
		return func() {}
	}
	s := newEgressSignals(p, nil)
	a.egressSignals.Store(s)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(egressSignalTick)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				s.flush(false)
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-finished
			s.flush(true)
		})
	}
}

// refused counts one refusal of credential c for the request of ctx.
func (s *egressSignals) refused(ctx context.Context, projectID string, c credential) {
	if s == nil || s.pub == nil {
		return
	}
	at := s.now()
	sig, ok := egressRefusalSignal(ctx, projectID, c, at)
	if !ok {
		return
	}
	key := egressSignalKey{project: projectID, owner: c.ownerProjectID, config: c.configID, host: egressHostPort(c.apiBase)}
	var out []signalpub.Signal
	s.mu.Lock()
	out = s.takeLocked(at, false)
	if w, ok := s.open[key]; ok {
		w.count++
		if at.After(w.last) {
			w.last = at
		}
		if w.sig.ExecutionID != sig.ExecutionID {
			// Kept only while every refusal of the window agrees.
			w.sig.ExecutionID = ""
		}
	} else if len(s.open) < egressSignalMaxKeys {
		s.open[key] = &egressSignalWindow{sig: sig, count: 1, first: at, last: at}
	} else {
		out = append(out, sig)
	}
	s.mu.Unlock()
	for _, m := range out {
		s.pub.Publish(m)
	}
}

// flush publishes the windows that have ended (all of them when all is
// set).
func (s *egressSignals) flush(all bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	out := s.takeLocked(s.now(), all)
	s.mu.Unlock()
	for _, m := range out {
		s.pub.Publish(m)
	}
}

// takeLocked removes the ended windows and returns their messages.
func (s *egressSignals) takeLocked(now time.Time, all bool) []signalpub.Signal {
	var out []signalpub.Signal
	for k, w := range s.open {
		if !all && now.Sub(w.first) < s.window {
			continue
		}
		m := w.sig
		if w.count > 1 {
			m.Count = w.count
			m.LastSeen = w.last.UTC()
		}
		out = append(out, m)
		delete(s.open, k)
	}
	return out
}

// egressRefusalSignal builds the signal of one refusal; false when no event
// id can be minted.
func egressRefusalSignal(ctx context.Context, projectID string, c credential, at time.Time) (signalpub.Signal, bool) {
	id, err := uuid.NewRandom()
	if err != nil {
		return signalpub.Signal{}, false
	}
	s := signalpub.NewSignal(signalpub.EventID(id.String()), signalpub.TypeEgressHostRefused,
		signalpub.Disposition(guardrailoutcome.DispositionBlocked), at)
	s.Labels = signalpub.Labels{signalpub.Label("reason:" + EgressRefusedSignalReason)}
	if owner := positiveID(c.ownerProjectID); owner > 0 {
		s.Labels = append(s.Labels, signalpub.Label("credential_project:"+strconv.FormatInt(owner, 10)))
	}
	s.ProjectID = positiveID(projectID)
	if ctx != nil {
		if v, ok := ctx.Value(ContextKeyExecutionID).(string); ok {
			if e, err := signalpub.ParseExecutionID(v); err == nil {
				s.ExecutionID = e
			}
		}
	}
	if host, err := signalpub.ParseURLHost(egressHostPort(c.apiBase)); err == nil {
		s.Provenance = &signalpub.Provenance{URLHost: host}
	}
	return s, true
}

// egressHostPort is the destination of an api_base: the lower-case host and
// the port (the scheme's default when none is written), an IPv6 address in
// brackets; "" when it does not parse.
func egressHostPort(apiBase string) string {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http", "ws":
			port = "80"
		default:
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// positiveID parses a decimal id; 0 when it is not a positive integer.
func positiveID(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

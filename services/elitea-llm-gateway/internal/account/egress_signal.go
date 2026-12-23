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
// the window ends (the ticker, about once a second). A signal is therefore
// published up to one window late.
//
//   - What one refusal is: one credential refused for one request. bifrost
//     asks for keys on every attempt (a retry, a fallback), so a request
//     marks its context per credential and counts once.
//   - Bounded memory: at most egressSignalMaxKeys windows are open. Past
//     that, a refusal folds into the overflow window of its request project
//     (label aggregation:overflow, no credential, no host), and once
//     egressSignalMaxOverflow projects have one, into one window for every
//     project. A caller who authors many hosts cannot grow either table or
//     publish more than one message per window per table entry.
//   - A destination the url_host grammar cannot hold (after lower-casing,
//     dropping a trailing dot and converting an international name to its
//     ASCII form) is not left blank: the signal carries the label
//     destination:unrepresentable instead.
//   - Stop publishes every open window; a refusal after Stop is published
//     alone, so the publisher publishes it or counts it as dropped.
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
	"golang.org/x/net/idna"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// add folds one more refusal of execution id exec at at into w.
func (w *egressSignalWindow) add(at time.Time, exec signalpub.ExecutionID) {
	w.count++
	if at.After(w.last) {
		w.last = at
	}
	if w.sig.ExecutionID != exec {
		// Kept only while every refusal of the window agrees.
		w.sig.ExecutionID = ""
	}
}

// egressSignals is the limiter in front of the publisher.
type egressSignals struct {
	pub    *signalpub.Publisher
	now    func() time.Time
	window time.Duration

	mu sync.Mutex
	// open holds the windows per request project, credential and host;
	// overflow the windows per request project (egressOverflowAll for every
	// project) once open is full.
	open     map[egressSignalKey]*egressSignalWindow
	overflow map[string]*egressSignalWindow
	// closed is set by the final flush: a later refusal is published alone.
	closed bool
}

const (
	// egressSignalMaxOverflow bounds the overflow windows (one per request
	// project); past it every project shares egressOverflowAll.
	egressSignalMaxOverflow = 64
	egressOverflowAll       = "*"
	// LabelDestinationUnrepresentable marks a refusal whose destination the
	// url_host grammar cannot hold.
	LabelDestinationUnrepresentable = "destination:unrepresentable"
)

func newEgressSignals(pub *signalpub.Publisher, now func() time.Time) *egressSignals {
	if now == nil {
		now = time.Now
	}
	return &egressSignals{pub: pub, now: now, window: EgressSignalWindow,
		open: map[egressSignalKey]*egressSignalWindow{}, overflow: map[string]*egressSignalWindow{}}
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

// refused counts one refusal of credential c for the request of ctx. An
// open window costs one map lookup under the mutex; a signal is built only
// when a window opens.
func (s *egressSignals) refused(ctx context.Context, projectID string, c credential) {
	if s == nil || s.pub == nil || !claimEgressRefusal(ctx, c.configID) {
		return
	}
	at := s.now()
	exec := executionIDFromContext(ctx)
	key := egressSignalKey{project: projectID, owner: c.ownerProjectID, config: c.configID, host: egressHostPort(c.apiBase)}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		// After the final flush: alone, so the publisher publishes it or
		// counts it as dropped (it is stopping).
		if sig, ok := egressRefusalSignal(projectID, c, exec, at); ok {
			s.pub.Publish(sig)
		}
		return
	}
	defer s.mu.Unlock()
	if w, ok := s.open[key]; ok {
		w.add(at, exec)
		return
	}
	if len(s.open) < egressSignalMaxKeys {
		if sig, ok := egressRefusalSignal(projectID, c, exec, at); ok {
			s.open[key] = &egressSignalWindow{sig: sig, count: 1, first: at, last: at}
		}
		return
	}
	okey := projectID
	if _, ok := s.overflow[okey]; !ok && len(s.overflow) >= egressSignalMaxOverflow {
		okey = egressOverflowAll
	}
	if w, ok := s.overflow[okey]; ok {
		w.add(at, exec)
		return
	}
	if sig, ok := egressOverflowSignal(okey, exec, at); ok {
		s.overflow[okey] = &egressSignalWindow{sig: sig, count: 1, first: at, last: at}
	}
}

// flush publishes the windows that have ended, or all of them (and closes
// the limiter) when all is set.
func (s *egressSignals) flush(all bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	now := s.now()
	out := takeEnded(s.open, now, s.window, all)
	out = append(out, takeEnded(s.overflow, now, s.window, all)...)
	if all {
		s.closed = true
	}
	s.mu.Unlock()
	for _, m := range out {
		s.pub.Publish(m)
	}
}

// takeEnded removes the ended windows of table and returns their messages.
func takeEnded[K comparable](table map[K]*egressSignalWindow, now time.Time, window time.Duration, all bool) []signalpub.Signal {
	var out []signalpub.Signal
	for k, w := range table {
		if !all && now.Sub(w.first) < window {
			continue
		}
		m := w.sig
		if w.count > 1 {
			m.Count = w.count
			m.LastSeen = w.last.UTC()
		}
		out = append(out, m)
		delete(table, k)
	}
	return out
}

// claimEgressRefusal reports whether this is the first refusal of
// credential configID for the request of ctx, and marks it: bifrost asks
// for keys again on a retry or a fallback, which is not another refusal. A
// context that cannot be marked (not a BifrostContext) counts every call.
func claimEgressRefusal(ctx context.Context, configID string) bool {
	mc, ok := ctx.(interface {
		Value(key any) any
		SetValue(key, value any)
	})
	if !ok || mc == nil {
		return true
	}
	key := schemas.BifrostContextKey("elitea-egress-refusal-signalled:" + configID)
	if mc.Value(key) != nil {
		return false
	}
	mc.SetValue(key, true)
	return true
}

// executionIDFromContext is the request's execution id, "" when it has
// none or it does not fit the wire grammar.
func executionIDFromContext(ctx context.Context) signalpub.ExecutionID {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ContextKeyExecutionID).(string)
	e, err := signalpub.ParseExecutionID(v)
	if err != nil {
		return ""
	}
	return e
}

// newEgressSignal is the common part of an egress refusal signal.
func newEgressSignal(at time.Time) (signalpub.Signal, bool) {
	id, err := uuid.NewRandom()
	if err != nil {
		return signalpub.Signal{}, false
	}
	s := signalpub.NewSignal(signalpub.EventID(id.String()), signalpub.TypeEgressHostRefused,
		signalpub.Disposition(guardrailoutcome.DispositionBlocked), at)
	s.Labels = signalpub.Labels{signalpub.Label("reason:" + EgressRefusedSignalReason)}
	return s, true
}

// egressRefusalSignal builds the signal of one refusal; false when no event
// id can be minted.
func egressRefusalSignal(projectID string, c credential, exec signalpub.ExecutionID, at time.Time) (signalpub.Signal, bool) {
	s, ok := newEgressSignal(at)
	if !ok {
		return s, false
	}
	if owner := positiveID(c.ownerProjectID); owner > 0 {
		s.Labels = append(s.Labels, signalpub.Label("credential_project:"+strconv.FormatInt(owner, 10)))
	}
	s.ProjectID = objectids.ProjectIDFromInt64(positiveID(projectID))
	s.ExecutionID = exec
	if host, err := signalpub.ParseURLHost(egressHostPort(c.apiBase)); err == nil {
		s.Provenance = &signalpub.Provenance{URLHost: host}
	} else {
		s.Labels = append(s.Labels, LabelDestinationUnrepresentable)
	}
	return s, true
}

// egressOverflowSignal is the signal of an overflow window: the request
// project (none for egressOverflowAll), no credential, no host.
func egressOverflowSignal(project string, exec signalpub.ExecutionID, at time.Time) (signalpub.Signal, bool) {
	s, ok := newEgressSignal(at)
	if !ok {
		return s, false
	}
	s.Labels = append(s.Labels, signalpub.LabelOverflow)
	if project != egressOverflowAll {
		s.ProjectID = objectids.ProjectIDFromInt64(positiveID(project))
	}
	s.ExecutionID = exec
	return s, true
}

// egressHostPort is the destination of an api_base: the host lower-cased,
// without a trailing dot and with an international name in its ASCII
// (punycode) form, and the port (the scheme's default when none is
// written), an IPv6 address in brackets; "" when it does not parse.
func egressHostPort(apiBase string) string {
	u, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ascii, err := idna.Lookup.ToASCII(host); err == nil && ascii != "" {
		host = ascii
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
	return net.JoinHostPort(host, port)
}

// positiveID parses a decimal id; 0 when it is not a positive integer.
func positiveID(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

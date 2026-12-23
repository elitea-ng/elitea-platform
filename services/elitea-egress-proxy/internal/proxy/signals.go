package proxy

// Refusal signals (ADR-0058 section 3, story E3.6): every policy refusal
// also becomes a security signal while the run is live, not only an entry of
// the run summary at its end. Draining and the proxy's connection capacity
// raise none (refusalsignal.Unsignalled).
//
// The proxy aggregates before it sends: one signal per refusal reason per
// run per window (SignalWindow by default). A refusal whose run is unknown
// (no token, an invalid or an expired one, or a refusal that comes before
// the token is read) is keyed by its reason and its client key (the peer
// address: an IPv4 address, or the /64 of an IPv6 address). Both tables
// are bounded: a flood of tokenless requests costs a counter increment and
// at most one entry per (reason, client key), and once a table is full a
// new key is counted (egress_proxy_signal_overflow) and not kept.
//
// Recording takes a mutex over two maps and never blocks on the network: a
// closed window is handed to the sink (the audit reporter's bounded queue),
// which drops and counts when it is full. A refusal is never delayed by its
// signal.

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// SignalWindow is the default aggregation window.
const SignalWindow = 60 * time.Second

// The bounds of the aggregation tables.
const (
	maxRunSignalKeys     = 4096
	maxRunlessSignalKeys = 1024
	// maxSignalHostBytes bounds the host a signal carries: a host name of
	// 253 bytes, or a bracketed IPv6 literal.
	maxSignalHostBytes = 253 + 2
)

// Signal is one aggregated refusal signal: the refusals of one reason by one
// run (or one client key, when the run is unknown) in one window.
type Signal struct {
	// EventID is minted when the window closes; a retry sends the same one.
	EventID string
	Type    refusalsignal.Type
	Reason  string
	// Host and Port are the first refused destination of the window; empty
	// and 0 when the refusal came before both were known.
	Host string
	Port int
	// ExecutionID and ProjectID come from the verified run token; empty and
	// 0 when the run is unknown.
	ExecutionID string
	ProjectID   objectids.ProjectID
	// ClientKey is set only when the run is unknown.
	ClientKey string
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
}

type runSignalKey struct {
	executionID string
	reason      string
}

type runlessSignalKey struct {
	reason    string
	clientKey string
}

type signalEntry struct {
	signal Signal
}

// Signals aggregates refusals into signals.
type Signals struct {
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	runs    map[runSignalKey]*signalEntry
	runless map[runlessSignalKey]*signalEntry
	sink    func([]Signal)

	overflow atomic.Int64
	// unkeyed counts refusals with neither a run Main would accept nor a
	// client key (an unparsable peer address).
	unkeyed atomic.Int64
}

// NewSignals builds the aggregation; a window of 0 is SignalWindow, a nil
// clock is time.Now.
func NewSignals(window time.Duration, now func() time.Time) *Signals {
	if window <= 0 {
		window = SignalWindow
	}
	if now == nil {
		now = time.Now
	}
	return &Signals{
		window: window, now: now,
		runs:    map[runSignalKey]*signalEntry{},
		runless: map[runlessSignalKey]*signalEntry{},
	}
}

// SetSink sets the function that receives every closed window's signals. It
// must not block. Call it before refusals arrive.
func (s *Signals) SetSink(sink func([]Signal)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sink = sink
}

// Overflow is the number of refusals whose key did not fit a full table.
func (s *Signals) Overflow() int64 { return s.overflow.Load() }

// Unkeyed is the number of refusals that raised no signal because they had
// neither a valid run nor a client key; Main would refuse such a signal.
func (s *Signals) Unkeyed() int64 { return s.unkeyed.Load() }

// refusal is what the server knows of one refusal.
type refusal struct {
	reason      string
	executionID string
	projectID   objectids.ProjectID
	host        string
	port        int
	peer        string // the client's address, host:port as net/http has it
}

// record counts one refusal. A nil receiver records nothing.
func (s *Signals) record(r refusal) {
	if s == nil {
		return
	}
	typ, ok := refusalsignal.TypeOf(r.reason)
	if !ok {
		return
	}
	now := s.now()
	host := r.host
	if len(host) > maxSignalHostBytes {
		host = ""
	}
	port := r.port
	if port < 0 || port > 65535 {
		port = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var entry *signalEntry
	// A token refusal never has a run (the token did not verify), so it is
	// always keyed by the client. A run Main would not accept (an id outside
	// its grammar, no project) is keyed by the client too, so the refusal is
	// still a signal Main stores.
	if typ != refusalsignal.TokenInvalid && refusalsignal.ValidID(r.executionID) && r.projectID.Valid() {
		key := runSignalKey{executionID: r.executionID, reason: r.reason}
		entry = s.runs[key]
		if entry == nil {
			if len(s.runs) >= maxRunSignalKeys {
				s.overflow.Add(1)
				return
			}
			entry = &signalEntry{signal: Signal{
				Type: typ, Reason: r.reason, Host: host, Port: port,
				ExecutionID: r.executionID, ProjectID: r.projectID, FirstSeen: now,
			}}
			s.runs[key] = entry
		}
	} else {
		clientKey := ClientKey(r.peer)
		if clientKey == "" {
			s.unkeyed.Add(1)
			return
		}
		key := runlessSignalKey{reason: r.reason, clientKey: clientKey}
		entry = s.runless[key]
		if entry == nil {
			if len(s.runless) >= maxRunlessSignalKeys {
				s.overflow.Add(1)
				return
			}
			entry = &signalEntry{signal: Signal{
				Type: typ, Reason: r.reason, Host: host, Port: port, ClientKey: clientKey, FirstSeen: now,
			}}
			s.runless[key] = entry
		}
	}
	entry.signal.Count++
	entry.signal.LastSeen = now
}

// Flush hands every window that has been open for the window length to the
// sink; with all set (shutdown), every open window.
func (s *Signals) Flush(all bool) {
	if s == nil {
		return
	}
	now := s.now()
	var out []Signal
	s.mu.Lock()
	for key, entry := range s.runs {
		if all || now.Sub(entry.signal.FirstSeen) >= s.window {
			out = append(out, closeEntry(entry))
			delete(s.runs, key)
		}
	}
	for key, entry := range s.runless {
		if all || now.Sub(entry.signal.FirstSeen) >= s.window {
			out = append(out, closeEntry(entry))
			delete(s.runless, key)
		}
	}
	sink := s.sink
	s.mu.Unlock()
	if len(out) > 0 && sink != nil {
		sink(out)
	}
}

func closeEntry(entry *signalEntry) Signal {
	signal := entry.signal
	signal.EventID = uuid.NewString()
	return signal
}

// Run flushes closed windows until ctx ends. The caller flushes the open
// ones at shutdown (Flush(true)), before it closes the sink.
func (s *Signals) Run(ctx context.Context) {
	tick := s.window / 10
	if tick < 100*time.Millisecond {
		tick = 100 * time.Millisecond
	}
	if tick > time.Second {
		tick = time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Flush(false)
		}
	}
}

// ClientKey is the client key of a peer address ("host:port" or a bare
// address): the IPv4 address, or the /64 of an IPv6 address, as elitea-main
// keys a client. An address that does not parse is "".
func ClientKey(peer string) string {
	host := peer
	if h, _, err := net.SplitHostPort(peer); err == nil {
		host = h
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	address = address.Unmap().WithZone("")
	if address.Is4() {
		return address.String()
	}
	prefix, err := address.Prefix(64)
	if err != nil {
		return address.String()
	}
	return prefix.String()
}

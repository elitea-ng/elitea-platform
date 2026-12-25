// Package audit reports the proxy's run summaries to elitea-main's
// EgressAuditService (ADR-0034 decision 9: "Main's audit log receives a
// per-turn summary of the hosts reached and the hosts refused").
//
// The call is gRPC over mTLS to elitea-main's private control listener,
// never internal REST (AGENTS.md). The proxy presents its own client
// certificate (one DNS SAN); elitea-main admits only that identity
// (ELITEA_EGRESS_AUDIT_CLIENTS).
//
// Reporting never slows the proxy down: Submit is a non-blocking send into a
// bounded queue, and one goroutine delivers with a short retry. A summary
// that cannot be delivered is dropped, counted
// (egress_proxy_audit_dropped_total) and still in the proxy's own log
// (egress_proxy.run_summary). A report is a cumulative snapshot, so a later
// one supersedes a dropped one for the same run.
//
// The refusal signals (ADR-0058 section 3, story E3.6, ReportSignals) share
// the same bounded queue and the same delivery goroutine: a full queue drops
// and counts them (Dropped, SignalsDropped), a failed delivery too. A signal
// is never retried past its attempts: each carries an event id, so a retry
// that did reach Main stores nothing twice.
//
// A signal that never reached Main (a full queue, a delivery that failed
// every attempt, a queue that shutdown could not drain) is also counted per
// signal type, and reported to Main over ReportUndeliveredSignals (ADR-0058
// section 3, issue #3648), which raises platform.signal_dropped once per
// increase. That report has its own timer and never rides the queue it
// counts, so a full queue cannot drop it; Main stores it idempotently, so a
// retry raises nothing twice. A signal Main received and refused is not in
// it: Main counts its own refusals.
package audit

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/grpctrace"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/proxy"
)

// queueSize bounds the summaries waiting for delivery.
const queueSize = 1024

// attempts per summary, with retryDelay between them.
const (
	attempts   = 3
	retryDelay = 500 * time.Millisecond
)

// Undelivered-count reporting: the period of the report loop, and the
// longest a process with a count leaves it unreported, far below Main's
// one-day stale bound.
const (
	undeliveredInterval = 15 * time.Second
	undeliveredRefresh  = time.Hour
)

// Client is the calls the reporter makes (runtimev1.EgressAuditServiceClient).
type Client interface {
	ReportRunSummary(ctx context.Context, in *runtimev1.ReportRunSummaryRequestV1, opts ...grpc.CallOption) (*runtimev1.ReportRunSummaryResponseV1, error)
	ReportSignals(ctx context.Context, in *runtimev1.ReportSignalsRequestV1, opts ...grpc.CallOption) (*runtimev1.ReportSignalsResponseV1, error)
	ReportUndeliveredSignals(ctx context.Context, in *runtimev1.ReportUndeliveredSignalsRequestV1, opts ...grpc.CallOption) (*runtimev1.ReportUndeliveredSignalsResponseV1, error)
}

// item is one queued report: a run summary or a batch of signals.
type item struct {
	summary *runtimev1.ReportRunSummaryRequestV1
	signals *runtimev1.ReportSignalsRequestV1
}

// Reporter delivers summaries to elitea-main.
type Reporter struct {
	client    Client
	replicaID string
	timeout   time.Duration
	logger    *slog.Logger
	queue     chan item
	conn      *grpc.ClientConn

	delivered        atomic.Int64
	dropped          atomic.Int64
	signalsDelivered atomic.Int64
	signalsDropped   atomic.Int64
	wg               sync.WaitGroup
	closeOnce        sync.Once
	stop             chan struct{}

	// processID names this process in ReportUndeliveredSignals.
	processID string
	// interval is the undelivered report period (undeliveredInterval).
	interval time.Duration
	// undeliveredMu guards the undelivered counts by type, what Main last
	// acknowledged of them, and when.
	undeliveredMu  sync.Mutex
	undelivered    map[runtimev1.EgressSignalTypeV1]int64
	acknowledged   map[runtimev1.EgressSignalTypeV1]int64
	acknowledgedAt time.Time
	lastReportLog  time.Time
	// pausedUntil holds the reports back after an answer no retry changes
	// (an older Main without the method, a refused identity).
	pausedUntil time.Time
}

// Dial builds a reporter over an mTLS connection to cfg.Target. The client
// certificate is read again on every TLS handshake, so a renewed
// certificate is used without a restart.
func Dial(cfg config.AuditConfig, logger *slog.Logger) (*Reporter, error) {
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("audit: read the CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("audit: the CA file holds no certificate")
	}
	// Fail at start, not at the first report, when the pair does not load.
	if _, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile); err != nil {
		return nil, fmt.Errorf("audit: load the client certificate: %w", err)
	}
	serverName := cfg.ServerName
	if serverName == "" {
		host, _, err := net.SplitHostPort(cfg.Target)
		if err != nil {
			return nil, fmt.Errorf("audit: the target is not host:port: %w", err)
		}
		serverName = host
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		ServerName: serverName,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			pair, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
			if err != nil {
				return nil, err
			}
			return &pair, nil
		},
	}
	conn, err := grpc.NewClient(cfg.Target, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)), grpctrace.ClientOption())
	if err != nil {
		return nil, fmt.Errorf("audit: build the client: %w", err)
	}
	reporter := New(runtimev1.NewEgressAuditServiceClient(conn), cfg.ReplicaID, cfg.Timeout, logger)
	reporter.conn = conn
	return reporter, nil
}

// New builds a reporter over client, for tests and for Dial.
func New(client Client, replicaID string, timeout time.Duration, logger *slog.Logger) *Reporter {
	if logger == nil {
		logger = slog.Default()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if replicaID == "" {
		replicaID, _ = os.Hostname()
	}
	return &Reporter{
		client: client, replicaID: replicaID, timeout: timeout, logger: logger,
		queue: make(chan item, queueSize), stop: make(chan struct{}),
		processID: processID(replicaID), interval: undeliveredInterval,
		undelivered: map[runtimev1.EgressSignalTypeV1]int64{}, acknowledged: map[runtimev1.EgressSignalTypeV1]int64{},
	}
}

// processID is the replica id (at most 100 bytes) and a random suffix
// minted per process, so a restarted container reports in a new row.
func processID(replicaID string) string {
	if len(replicaID) > 100 {
		replicaID = replicaID[:100]
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return replicaID + "-" + hex.EncodeToString(b[:])
}

// Start runs the delivery loop and the undelivered report loop until Close.
func (r *Reporter) Start() {
	r.wg.Add(2)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				r.reportUndelivered(context.Background())
			case <-r.stop:
				return
			}
		}
	}()
	go func() {
		defer r.wg.Done()
		for {
			select {
			case queued := <-r.queue:
				r.deliverItem(queued)
			case <-r.stop:
				return
			}
		}
	}()
}

// Submit queues one summary. It never blocks; a full queue drops it.
func (r *Reporter) Submit(summary proxy.Summary) {
	select {
	case r.queue <- item{summary: r.request(summary)}:
	default:
		r.dropped.Add(1)
		r.logger.Warn("egress_proxy.audit_dropped", "execution_id", summary.ExecutionID, "reason", "queue-full")
	}
}

// Close stops the loop, then delivers what is queued until ctx ends (the
// shutdown sweep's replica_shutdown summaries come last).
func (r *Reporter) Close(ctx context.Context) {
	r.closeOnce.Do(func() { close(r.stop) })
	r.wg.Wait()
	for {
		select {
		case queued := <-r.queue:
			if ctx.Err() != nil {
				if queued.signals != nil {
					r.dropSignals(queued.signals.GetSignals())
				} else {
					r.dropped.Add(1)
				}
				continue
			}
			r.deliverItem(queued)
		default:
			// The drops of the drain, too, reach Main if it answers: with
			// a fresh bound, since the drain may have spent ctx.
			final, cancel := context.WithTimeout(context.Background(), r.timeout)
			r.reportUndelivered(final)
			cancel()
			if r.conn != nil {
				_ = r.conn.Close()
			}
			return
		}
	}
}

// Delivered and Dropped count run summaries only, for metrics and tests;
// signal batches have their own counters, so a signal drop (an older Main,
// a full queue) never reads as a lost run summary.
func (r *Reporter) Delivered() int64 { return r.delivered.Load() }
func (r *Reporter) Dropped() int64   { return r.dropped.Load() }

// SignalsDelivered and SignalsDropped count signals, one by one.
func (r *Reporter) SignalsDelivered() int64 { return r.signalsDelivered.Load() }
func (r *Reporter) SignalsDropped() int64   { return r.signalsDropped.Load() }

func (r *Reporter) deliverItem(queued item) {
	if queued.signals != nil {
		r.deliverSignals(queued.signals)
		return
	}
	r.deliver(queued.summary)
}

// SubmitSignals queues the signals of closed windows, in requests that fit
// Main's bound. It never blocks; a full queue drops and counts.
func (r *Reporter) SubmitSignals(signals []proxy.Signal) {
	for _, request := range r.signalRequests(signals) {
		select {
		case r.queue <- item{signals: request}:
		default:
			r.dropSignals(request.GetSignals())
			r.logger.Warn("egress_proxy.signals_dropped", "signals", len(request.GetSignals()), "reason", "queue-full")
		}
	}
}

// maxSignalsPerRequest is Main's bound on one ReportSignals request.
const maxSignalsPerRequest = 256

// signalRequests splits signals into requests of at most
// maxSignalsPerRequest signals and maxReportBytes bytes.
func (r *Reporter) signalRequests(signals []proxy.Signal) []*runtimev1.ReportSignalsRequestV1 {
	var (
		out     []*runtimev1.ReportSignalsRequestV1
		current *runtimev1.ReportSignalsRequestV1
		size    int
	)
	for _, s := range signals {
		entry := signalEntry(s)
		// A repeated field costs its tag and length prefix on top.
		n := proto.Size(entry) + 4
		if current == nil || len(current.Signals) >= maxSignalsPerRequest || size+n > maxReportBytes {
			current = &runtimev1.ReportSignalsRequestV1{ReplicaId: r.replicaID}
			size = proto.Size(current)
			out = append(out, current)
		}
		current.Signals = append(current.Signals, entry)
		size += n
	}
	return out
}

func signalEntry(s proxy.Signal) *runtimev1.EgressSignalV1 {
	return &runtimev1.EgressSignalV1{
		EventId: s.EventID, Type: signalType(s.Type), Reason: s.Reason,
		Host: s.Host, Port: uint32(max(s.Port, 0)), //nolint:gosec // a port is 0..65535
		ExecutionId: s.ExecutionID, ProjectId: projectText(s.ProjectID), ClientKey: s.ClientKey,
		Count: s.Count, FirstSeenUnixMs: s.FirstSeen.UnixMilli(), LastSeenUnixMs: s.LastSeen.UnixMilli(),
	}
}

func signalType(t refusalsignal.Type) runtimev1.EgressSignalTypeV1 {
	switch t {
	case refusalsignal.HostRefused:
		return runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED
	case refusalsignal.VolumeLimit:
		return runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT
	case refusalsignal.TokenInvalid:
		return runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID
	}
	return runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_UNSPECIFIED
}

// deliverSignals sends one batch with the same short retry as a summary. An
// answer that a retry cannot change (an older Main without ReportSignals,
// a refused identity, a malformed batch) is not retried.
func (r *Reporter) deliverSignals(request *runtimev1.ReportSignalsRequestV1) {
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(retryDelay):
			case <-r.stop:
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
		var response *runtimev1.ReportSignalsResponseV1
		response, err = r.client.ReportSignals(ctx, request)
		cancel()
		if err == nil {
			r.signalsDelivered.Add(int64(response.GetAccepted()))
			if refused := response.GetRefused(); refused > 0 {
				r.signalsDropped.Add(int64(refused))
			}
			return
		}
		if final(err) {
			break
		}
	}
	r.dropSignals(request.GetSignals())
	r.logger.Warn("egress_proxy.signals_dropped", "signals", len(request.GetSignals()), "reason", "delivery-failed",
		"code", status.Code(err).String())
}

func (r *Reporter) deliver(request *runtimev1.ReportRunSummaryRequestV1) {
	var err error
	for attempt := range attempts {
		if attempt > 0 {
			select {
			case <-time.After(retryDelay):
			case <-r.stop:
				// Shutting down: one more try happens in Close's drain.
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
		_, err = r.client.ReportRunSummary(ctx, request)
		cancel()
		if err == nil {
			r.delivered.Add(1)
			return
		}
	}
	r.dropped.Add(1)
	r.logger.Warn("egress_proxy.audit_dropped", "execution_id", request.GetExecutionId(), "reason", "delivery-failed",
		"error", err.Error())
}

func (r *Reporter) request(s proxy.Summary) *runtimev1.ReportRunSummaryRequestV1 {
	request := &runtimev1.ReportRunSummaryRequestV1{
		ReplicaId: r.replicaID, ExecutionId: s.ExecutionID, ProjectId: projectText(s.ProjectID),
		Final: s.Final, ReplicaShutdown: s.ReplicaShutdown, TokenExpiresAtUnix: s.TokenExpiresAt.Unix(),
		Connections: s.Connections, BytesUp: s.BytesUp, BytesDown: s.BytesDown, OtherHosts: s.OtherHosts,
	}
	for _, h := range s.HostsReached {
		request.HostsReached = append(request.HostsReached, &runtimev1.EgressHostReachedV1{
			Host: h.Host, Port: uint32(max(h.Port, 0)), Connections: h.Connections, BytesUp: h.BytesUp, BytesDown: h.BytesDown, //nolint:gosec // a port is 0..65535
		})
	}
	for _, h := range s.HostsRefused {
		request.HostsRefused = append(request.HostsRefused, &runtimev1.EgressHostRefusedV1{
			Host: h.Host, Port: uint32(max(h.Port, 0)), Reason: h.Reason, Count: h.Count, //nolint:gosec // a port is 0..65535
		})
	}
	fit(request)
	return request
}

// maxReportBytes keeps one report under elitea-main's control listener
// request bound (64 KiB) with room to spare.
const maxReportBytes = 56 << 10

// fit moves host entries into other_hosts until the report fits: the
// refused hosts go last, so what a run reached stays visible longest.
func fit(request *runtimev1.ReportRunSummaryRequestV1) {
	for proto.Size(request) > maxReportBytes {
		switch {
		case len(request.HostsReached) > len(request.HostsRefused):
			request.HostsReached = request.HostsReached[:len(request.HostsReached)-1]
		case len(request.HostsRefused) > 0:
			request.HostsRefused = request.HostsRefused[:len(request.HostsRefused)-1]
		default:
			return
		}
		request.OtherHosts++
	}
}

// dropSignals counts signals that never reached Main: on the gauge and by
// type for ReportUndeliveredSignals.
func (r *Reporter) dropSignals(signals []*runtimev1.EgressSignalV1) {
	r.signalsDropped.Add(int64(len(signals)))
	r.undeliveredMu.Lock()
	defer r.undeliveredMu.Unlock()
	for _, s := range signals {
		// A type Main does not know would make it refuse the whole report;
		// such a signal stays on the gauge only.
		if s.GetType() != runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_UNSPECIFIED {
			r.undelivered[s.GetType()]++
		}
	}
}

// Undelivered is the count of signals of a type that never reached Main.
func (r *Reporter) Undelivered(t refusalsignal.Type) int64 {
	r.undeliveredMu.Lock()
	defer r.undeliveredMu.Unlock()
	return r.undelivered[signalType(t)]
}

// reportUndelivered sends the undelivered counts when one changed since
// Main last acknowledged them, or when the last acknowledgement is
// undeliveredRefresh old. A failed report is logged at most once a minute
// and sent again at the next tick. An answer no retry changes (an older
// Main without the method, a refused identity, a malformed report) holds
// the reports back for undeliveredRefresh; the count stays on the gauge.
func (r *Reporter) reportUndelivered(parent context.Context) {
	r.undeliveredMu.Lock()
	counts, acknowledged := maps.Clone(r.undelivered), maps.Clone(r.acknowledged)
	due := len(counts) > 0 && time.Now().After(r.pausedUntil) &&
		(!maps.Equal(counts, acknowledged) || time.Since(r.acknowledgedAt) >= undeliveredRefresh)
	r.undeliveredMu.Unlock()
	if !due {
		return
	}
	request := &runtimev1.ReportUndeliveredSignalsRequestV1{ProcessId: r.processID}
	for _, t := range slices.Sorted(maps.Keys(counts)) {
		request.Undelivered = append(request.Undelivered, &runtimev1.EgressUndeliveredSignalsV1{Type: t, Count: counts[t]})
		if n, ok := acknowledged[t]; ok {
			request.Acknowledged = append(request.Acknowledged, &runtimev1.EgressUndeliveredSignalsV1{Type: t, Count: n})
		}
	}
	ctx, cancel := context.WithTimeout(parent, r.timeout)
	_, err := r.client.ReportUndeliveredSignals(ctx, request)
	cancel()
	r.undeliveredMu.Lock()
	defer r.undeliveredMu.Unlock()
	if err != nil {
		if final(err) {
			r.pausedUntil = time.Now().Add(undeliveredRefresh)
		}
		if time.Since(r.lastReportLog) >= time.Minute {
			r.lastReportLog = time.Now()
			r.logger.Warn("egress_proxy.undelivered_report_failed", "code", status.Code(err).String(),
				"note", "the undelivered signal counts are reported again at the next tick (one line a minute)")
		}
		return
	}
	r.acknowledged, r.acknowledgedAt = counts, time.Now()
}

// final reports an answer that no retry changes.
func final(err error) bool {
	switch status.Code(err) {
	case codes.Unimplemented, codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument:
		return true
	}
	return false
}

// projectText is the canonical text of a project, or empty text for none.
func projectText(id objectids.ProjectID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

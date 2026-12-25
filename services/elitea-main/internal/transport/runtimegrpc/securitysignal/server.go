// Package securitysignal serves elitea.security.v1.SecuritySignalService on
// elitea-main's platform listener (ADR-0058 section 4, story E2.4a, issue
// #2360): the one door through which a process that holds no run lease (the
// sub-application host, the scheduler) reports a security signal. Main stays
// the only writer of the ledger.
//
// The server authorises the caller's workload identity first
// (grpcauth.Allowlist, ELITEA_SECURITY_SIGNAL_CLIENTS), then checks every
// signal of the batch against the bounds of the proto and the closed table
// of reportable types (reportable.go), and only then hands the batch to the
// Ingester. A refused caller and a refused batch change nothing.
//
// This package does not import internal/securitysignal: the internal
// listener surface gate (internal/transport
// TestInternalHandlersNeverResolveTheAdministrationMode) refuses every
// package reachable from an internal listener that does. cmd/elitea-main
// adapts the ingester to the Ingester interface.
package securitysignal

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// Bounds of one report (the proto comments state them).
const (
	MaxSignals      = 100
	MaxLabels       = 16
	MaxLabelBytes   = 128
	MaxTypeBytes    = 128
	MaxClientKey    = 64
	MaxCount        = 1_000_000
	MaxAge          = time.Hour
	MaxClockAhead   = 5 * time.Minute
	maxDispositionB = 32
)

// Signal is one validated reported signal, as the Ingester receives it.
type Signal struct {
	EventID     string
	Type        string
	Disposition string
	OccurredAt  time.Time
	ProjectID   objectids.ProjectID
	ActorUserID objectids.UserID
	Labels      []string
	ClientKey   string
	// Count is 1 for a single occurrence; above 1, FirstSeen is set and the
	// signal is a summary of the reporter's window.
	Count     int64
	FirstSeen time.Time
}

// Ingester stores a validated batch in one transaction, all or nothing.
// It returns how many signals the ledger now holds (len(signals) on
// success). A *RefusedError means a signal was refused and nothing was
// written; ErrUnavailable (or any other error) means the batch could not be
// stored now and the reporter may retry.
type Ingester interface {
	Report(ctx context.Context, signals []Signal) (int, error)
}

// RefusedError is a batch the ingester refused: Reason is a bounded label
// ("project", "disposition", ...), never a value from the request.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "security signal report refused: " + e.Reason }

// ErrUnavailable is a batch that could not be stored now (the deployment
// key is missing, the database failed).
var ErrUnavailable = errors.New("security signal report not stored; retry")

// Reasons of the refusal counter (elitea_security_signal_report_refused_total,
// label reason). A bounded set: the request's values never become labels.
const (
	ReasonUnauthenticated = "unauthenticated"
	ReasonNotAllowed      = "not_allowed"
	ReasonBatch           = "batch"
	ReasonEventID         = "event_id"
	ReasonType            = "type"
	ReasonDisposition     = "disposition"
	ReasonTime            = "time"
	ReasonProject         = "project"
	ReasonActor           = "actor"
	ReasonLabel           = "label"
	ReasonClientKey       = "client_key"
	ReasonCount           = "count"
	ReasonDuplicate       = "duplicate_event"
	ReasonUnavailable     = "unavailable"
	// ReasonIngest is a refusal by ingest whose own reason is not one of
	// the above (it is counted with its reason on ingest's counter).
	ReasonIngest = "ingest"
)

// metricRefused is the refusal counter; the Prometheus exporter writes it
// as elitea_security_signal_report_refused_total.
const metricRefused = "elitea.security_signal.report.refused"

// Server is the report service.
type Server struct {
	securityv1.UnimplementedSecuritySignalServiceServer

	ingester Ingester
	clients  grpcauth.Allowlist
	now      func() time.Time
	refused  metric.Int64Counter
}

// Config builds a Server.
type Config struct {
	Ingester Ingester
	Clients  grpcauth.Allowlist
	// Meter may be nil for the global meter; Now may be nil for time.Now.
	Meter metric.Meter
	Now   func() time.Time
}

// NewServer builds the service. An allowlist that admits nobody is a
// configuration error: cmd/elitea-main registers no service instead.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Ingester == nil {
		return nil, errors.New("security signal report service requires an ingester")
	}
	if !cfg.Clients.Configured() {
		return nil, errors.New("security signal report service requires at least one client identity")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	refused, err := cfg.Meter.Int64Counter(metricRefused,
		metric.WithDescription("Security signal reports refused by the report service, by bounded reason."))
	if err != nil {
		refused = nil
	}
	return &Server{ingester: cfg.Ingester, clients: cfg.Clients, now: cfg.Now, refused: refused}, nil
}

// PlatformService is the service as the platform listener registers it.
func (s *Server) PlatformService() runtimegrpc.PlatformService {
	return runtimegrpc.PlatformService{
		Name:     securityv1.SecuritySignalService_ServiceDesc.ServiceName,
		Clients:  s.clients,
		Register: func(registrar grpc.ServiceRegistrar) { securityv1.RegisterSecuritySignalServiceServer(registrar, s) },
	}
}

// Report stores a batch of signals, all or nothing.
func (s *Server) Report(ctx context.Context, request *securityv1.ReportRequestV1) (*securityv1.ReportResponseV1, error) {
	// The listener's policy already admits only the allowlist; the handler
	// checks again so that it never runs for a caller off the list, however
	// it is registered.
	if _, err := s.clients.Authorize(ctx); err != nil {
		if status.Code(err) == codes.Unauthenticated {
			s.count(ctx, ReasonUnauthenticated)
		} else {
			s.count(ctx, ReasonNotAllowed)
		}
		return nil, err
	}
	signals, reason := s.validate(request)
	if reason != "" {
		s.count(ctx, reason)
		return nil, status.Error(codes.InvalidArgument, "The report was refused ("+reason+"); nothing was stored.")
	}
	accepted, err := s.ingester.Report(ctx, signals)
	if err != nil {
		var refused *RefusedError
		if errors.As(err, &refused) {
			s.count(ctx, refused.Reason)
			return nil, status.Error(codes.InvalidArgument, "The report was refused ("+refused.Reason+"); nothing was stored.")
		}
		s.count(ctx, ReasonUnavailable)
		return nil, status.Error(codes.Unavailable, "The report could not be stored; retry later.")
	}
	return &securityv1.ReportResponseV1{Accepted: int32(accepted)}, nil //nolint:gosec // accepted <= MaxSignals
}

func (s *Server) count(ctx context.Context, reason string) {
	if s.refused == nil {
		return
	}
	s.refused.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("reason", reason)))
}

// validate checks the whole batch; the first failing check names the
// reason and nothing reaches the ingester.
func (s *Server) validate(request *securityv1.ReportRequestV1) ([]Signal, string) {
	in := request.GetSignals()
	if len(in) == 0 || len(in) > MaxSignals {
		return nil, ReasonBatch
	}
	now := s.now()
	seen := make(map[string]struct{}, len(in))
	out := make([]Signal, 0, len(in))
	for _, r := range in {
		signal, reason := toSignal(r, now)
		if reason != "" {
			return nil, reason
		}
		if _, dup := seen[signal.EventID]; dup {
			return nil, ReasonDuplicate
		}
		seen[signal.EventID] = struct{}{}
		out = append(out, signal)
	}
	return out, ""
}

func toSignal(r *securityv1.ReportedSignalV1, now time.Time) (Signal, string) {
	id, err := uuid.Parse(r.GetEventId())
	if err != nil || id == uuid.Nil {
		return Signal{}, ReasonEventID
	}
	typ, disposition := r.GetType(), r.GetDisposition()
	if len(typ) > MaxTypeBytes {
		return Signal{}, ReasonType
	}
	entry, ok := reportableType(typ)
	if !ok {
		return Signal{}, ReasonType
	}
	if len(disposition) > maxDispositionB || !entry.allows(disposition) {
		return Signal{}, ReasonDisposition
	}
	occurred, ok := inWindow(r.GetOccurredAtUnixMs(), now)
	if !ok {
		return Signal{}, ReasonTime
	}
	// An empty project is the platform partition; any other text is the
	// canonical GUID of a project (an old number and the nil GUID are refused).
	var project objectids.ProjectID
	if text := r.GetProjectId(); text != "" {
		parsed, ok := objectids.Param[objectids.ProjectID](text)
		if !ok {
			return Signal{}, ReasonProject
		}
		project = parsed
	}
	// An empty person is no person; any other text is the canonical GUID of a
	// user (an old number and the nil GUID are refused, never read as none).
	var actor objectids.UserID
	if text := r.GetActorUserId(); text != "" {
		parsed, ok := objectids.Param[objectids.UserID](text)
		if !ok {
			return Signal{}, ReasonActor
		}
		actor = parsed
	}
	if len(r.GetLabels()) > MaxLabels {
		return Signal{}, ReasonLabel
	}
	for _, l := range r.GetLabels() {
		if !ValidLabel(l) {
			return Signal{}, ReasonLabel
		}
	}
	key := r.GetClientKey()
	if key != "" && (!entry.ClientKey || !validClientKey(key)) {
		// The clear client key is kept for access.* signals only (#2365,
		// #2570): a reporter cannot place an address on any other type.
		return Signal{}, ReasonClientKey
	}
	signal := Signal{
		// Any spelling uuid.Parse reads, stored in its canonical form, so a
		// retry spelled differently is still the same event.
		EventID: id.String(), Type: typ, Disposition: disposition, OccurredAt: occurred,
		ProjectID: project, ActorUserID: actor,
		Labels: append([]string(nil), r.GetLabels()...), ClientKey: key, Count: 1,
	}
	switch count := r.GetCount(); {
	case count < 0 || count > MaxCount:
		return Signal{}, ReasonCount
	case count > 1:
		first, ok := inWindow(r.GetFirstSeenUnixMs(), now)
		if !ok || first.After(occurred) {
			return Signal{}, ReasonCount
		}
		signal.Count, signal.FirstSeen = count, first
	case r.GetFirstSeenUnixMs() != 0:
		// A single occurrence has no window.
		return Signal{}, ReasonCount
	}
	return signal, ""
}

// inWindow converts Unix milliseconds and checks [now-MaxAge, now+MaxClockAhead].
func inWindow(ms int64, now time.Time) (time.Time, bool) {
	if ms <= 0 {
		return time.Time{}, false
	}
	t := time.UnixMilli(ms).UTC()
	if t.Before(now.Add(-MaxAge)) || t.After(now.Add(MaxClockAhead)) {
		return time.Time{}, false
	}
	return t, true
}

// ValidLabel is the label grammar of a report: 1 to 128 bytes of ASCII
// letters, digits, inner spaces and _ - . : / ( ) # +, starting with a
// letter or a digit and not ending with a space. It is a strict subset of
// the ledger's Name grammar (internal/securitysignal, tested there), so a
// label accepted here is never dropped by ingest.
func ValidLabel(l string) bool {
	if l == "" || len(l) > MaxLabelBytes || l[len(l)-1] == ' ' || !alnum(l[0]) {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !alnum(c) && c != ' ' && !strings.ContainsRune("_-.:/()#+", rune(c)) {
			return false
		}
	}
	return true
}

func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// validClientKey accepts the client key forms Main's own pre-authentication
// aggregation stores (browserauth.ClientKeyLevelsOf, ADR-0058 E0.6b), each
// in its canonical spelling only: the key level, an IPv4 address or an IPv6
// /64 (browserauth.AttemptClientKey), and the prefix level above it, an
// IPv4 /24 or an IPv6 /48 (a reporter that folds many keys of one prefix
// into one summary, E2.4d #2363). Any other prefix length, a prefix with
// host bits set, an IPv4-mapped IPv6 prefix and any non-canonical spelling
// are refused. The key is the reporter's claim either way: it is never
// verified, and it places the signal nowhere.
func validClientKey(k string) bool {
	if len(k) > MaxClientKey {
		return false
	}
	if a, err := netip.ParseAddr(k); err == nil {
		return a.Is4() && a.String() == k
	}
	p, err := netip.ParsePrefix(k)
	if err != nil || p.Masked() != p || p.String() != k || p.Addr().Is4In6() {
		return false
	}
	if p.Addr().Is4() {
		return p.Bits() == 24
	}
	return p.Bits() == 64 || p.Bits() == 48
}

// String names a Signal without its client key or labels (log safety).
func (s Signal) String() string {
	return fmt.Sprintf("signal{event_id=%s type=%s}", s.EventID, s.Type)
}

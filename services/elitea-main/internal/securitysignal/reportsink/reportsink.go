// Package reportsink adapts the security signal ingester to the report
// service (internal/transport/runtimegrpc/securitysignal, ADR-0058 E2.4a,
// issue #2360). It lives apart from both: the report service sits on an
// internal listener and must not import internal/securitysignal (internal
// /transport TestInternalHandlersNeverResolveTheAdministrationMode), so only
// cmd/elitea-main imports this package and hands the service the Sink.
package reportsink

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	report "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

// Ingester is the part of *securitysignal.Ingester the sink uses.
type Ingester interface {
	DigestKeyReady() bool
	IngestReported(ctx context.Context, tx pgx.Tx, inputs []securitysignal.Input) error
}

// Sink stores a validated report in one transaction, all or nothing.
type Sink struct {
	ingester Ingester
	db       securitysignal.TxBeginner
}

// New builds the sink.
func New(ingester Ingester, db securitysignal.TxBeginner) (*Sink, error) {
	if ingester == nil || db == nil {
		return nil, errors.New("security signal report sink requires an ingester and a database")
	}
	return &Sink{ingester: ingester, db: db}, nil
}

// Report implements report.Ingester.
func (s *Sink) Report(ctx context.Context, signals []report.Signal) (int, error) {
	// Without the deployment key every signal would be refused before any
	// write; answer Unavailable without offering the batch, so the reporter
	// retries within its bound and counts its own drop (as the gateway drain
	// pauses, E1.8).
	if !s.ingester.DigestKeyReady() {
		return 0, report.ErrUnavailable
	}
	inputs := make([]securitysignal.Input, len(signals))
	for n, signal := range signals {
		inputs[n] = Input(signal)
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", report.ErrUnavailable, err)
	}
	// A rollback after a commit is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := s.ingester.IngestReported(ctx, tx, inputs); err != nil {
		return 0, classify(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("%w: %w", report.ErrUnavailable, err)
	}
	return len(signals), nil
}

// classify maps an ingest error to the service's answer: a refusal the
// reporter caused is a *report.RefusedError with a bounded reason; a missing
// key, overrides that were never read and every database failure are
// ErrUnavailable.
func classify(err error) error {
	var rejected *securitysignal.RejectError
	if !errors.As(err, &rejected) {
		return fmt.Errorf("%w: %w", report.ErrUnavailable, err)
	}
	switch rejected.Reason {
	case securitysignal.ReasonKeyMissing, securitysignal.ReasonSeverityOverrides:
		return fmt.Errorf("%w: %s", report.ErrUnavailable, rejected.Reason)
	case securitysignal.ReasonProject:
		return &report.RefusedError{Reason: report.ReasonProject}
	case "type":
		return &report.RefusedError{Reason: report.ReasonType}
	case "disposition":
		return &report.RefusedError{Reason: report.ReasonDisposition}
	default:
		return &report.RefusedError{Reason: report.ReasonIngest}
	}
}

// Input is the ingest value of a reported signal. The reporter is a server
// workload (origin server); the person, when named, is the subject actor and
// ingest replaces the user id by the surrogate; otherwise the actor is
// unknown. A count above one is a summary of the reporter's window.
func Input(signal report.Signal) securitysignal.Input {
	in := securitysignal.Input{
		EventID:     signal.EventID,
		Time:        signal.OccurredAt,
		ProjectID:   signal.ProjectID.Int64(),
		Type:        signal.Type,
		Disposition: securitysignal.Disposition(signal.Disposition),
		Labels:      append([]string(nil), signal.Labels...),
		Origin:      securitysignal.OriginServer,
		Actor:       securitysignal.InputActor{Type: "unknown"},
	}
	if signal.ActorUserID > 0 {
		in.Actor = securitysignal.InputActor{Type: "user", UserID: signal.ActorUserID, Role: "subject"}
	}
	if signal.ClientKey != "" && report.AccessType(signal.Type) {
		in.ClientKey = signal.ClientKey
	}
	if signal.Count > 1 {
		in.Summary = &securitysignal.Summary{Count: signal.Count, FirstSeen: signal.FirstSeen, LastSeen: signal.OccurredAt}
	}
	return in
}

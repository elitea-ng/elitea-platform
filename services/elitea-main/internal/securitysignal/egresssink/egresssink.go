// Package egresssink adapts the security signal ingester to the egress
// proxy's ReportSignals (internal/transport/runtimegrpc/egressaudit,
// ADR-0058 E3.6, issue #2376). It lives apart from both: the egress audit
// service sits on an internal listener and must not import
// internal/securitysignal (internal/transport
// TestInternalHandlersNeverResolveTheAdministrationMode), so only
// cmd/elitea-main and the no-content journey import this package.
package egresssink

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Ingester is the part of *securitysignal.Ingester the sink uses.
type Ingester interface {
	DigestKeyReady() bool
	IngestBatch(ctx context.Context, tx pgx.Tx, inputs []securitysignal.Input) ([]securitysignal.BatchResult, error)
}

// Sink stores one ReportSignals batch in one transaction. A signal ingest
// refuses is refused alone; the others are stored. It also records the
// proxy's undelivered counts (RecordUndelivered, undelivered.go).
type Sink struct {
	ingester Ingester
	db       securitysignal.TxBeginner
	now      func() time.Time
}

var _ egresssignal.Store = (*Sink)(nil)

// New builds the sink.
func New(ingester Ingester, db securitysignal.TxBeginner) (*Sink, error) {
	if ingester == nil || db == nil {
		return nil, errors.New("egress signal sink requires an ingester and a database")
	}
	return &Sink{ingester: ingester, db: db, now: time.Now}, nil
}

// IngestEgressSignals implements egresssignal.Store. Redelivery of
// a stored event id stores nothing twice (ingest's duplicate rule).
func (s *Sink) IngestEgressSignals(ctx context.Context, signals []egresssignal.Signal) (int, error) {
	// Without the deployment key every signal would be refused before any
	// write: answer unavailable, so the proxy retries within its bound and
	// counts its own drop.
	if !s.ingester.DigestKeyReady() {
		return 0, egresssignal.ErrUnavailable
	}
	inputs := make([]securitysignal.Input, 0, len(signals))
	refused := 0
	for _, signal := range signals {
		in, ok := Input(signal)
		if !ok {
			refused++
			continue
		}
		inputs = append(inputs, in)
	}
	if len(inputs) == 0 {
		return refused, nil
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", egresssignal.ErrUnavailable, err)
	}
	// A rollback after a commit is a no-op.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	results, err := s.ingester.IngestBatch(ctx, tx, inputs)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", egresssignal.ErrUnavailable, err)
	}
	for _, r := range results {
		if r.Err == nil {
			continue
		}
		var rejected *securitysignal.RejectError
		if errors.As(r.Err, &rejected) &&
			(rejected.Reason == securitysignal.ReasonKeyMissing || rejected.Reason == securitysignal.ReasonSeverityOverrides) {
			// Not the signal's fault: the whole batch waits for a retry.
			return 0, fmt.Errorf("%w: %s", egresssignal.ErrUnavailable, rejected.Reason)
		}
		refused++
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("%w: %w", egresssignal.ErrUnavailable, err)
	}
	return refused, nil
}

// Input is the ingest value of one proxy signal.
func Input(signal egresssignal.Signal) (securitysignal.Input, bool) {
	return securitysignal.DeriveEgressProxySignal(securitysignal.EgressProxySignal{
		EventID: signal.EventID, Type: string(signal.Type), Reason: signal.Reason,
		Host: signal.Host, Port: signal.Port, ExecutionID: signal.ExecutionID, ProjectID: signal.ProjectID,
		ClientKey: signal.ClientKey, Count: signal.Count, FirstSeen: signal.FirstSeen, LastSeen: signal.LastSeen,
	})
}

package securitysignal

// The worker's security signals on the output plane (ADR-0058 section 4,
// "The worker path"; story E3.1, issue #2369).
//
// The output server reads a SecuritySignalV1 frame into a
// runtimesignal.WorkerSignal and hands it to WorkerSignals, which the
// composition root sets. In one transaction it:
//
//  1. reads the claim the frame names, by (execution_id, generation,
//     claim_attempt), from elitea_runtime.execution_claims, the authority
//     for "was this lease really issued to this worker for this
//     execution". No row, or a row whose workload identity, workload
//     session, producer, lease epoch or fence token (compared in constant
//     time) differs from the frame's and the verified peer's, is
//     runtimesignal.ErrLeaseNotIssued: nothing is written;
//  2. decides the attribution: the claim not released, its lease not
//     expired by the database clock, is current (ingest decides resolved or
//     unresolved); a released or expired claim is stale_lease, which ingest
//     stores and never upgrades. The partial unique index
//     execution_claims_active_idx makes an unreleased claim the active one;
//  3. ingests the signal under a savepoint: a refusal (ErrRejected: a type
//     the worker may not report, a disposition the type cannot have, a
//     missing key) is counted by ingest and the frame is settled all the
//     same;
//  4. raises one platform.signal_dropped when the frame reports signals the
//     worker dropped (dropped_before > 0), with the count as a label and as
//     the summary count.
//
// The worker's event id is not stored as it is: the ledger's event id is
// derived from the execution, the generation and it (UUID v5), so a
// redelivery adds no row and one execution's ids can never collide with
// another producer's or another execution's.

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// WorkerSignalTypes are the types the worker may report on the output
// plane (the producers of E3.2, E3.3, E3.4, E3.8 and E3.9). Any other type
// is refused by WorkerSignals and counted: the worker cannot raise an
// access.*, platform.* or other type that only Main or the gateway decides.
var WorkerSignalTypes = []string{
	"tool.denied",
	"tool.untrusted_read_then_act",
	"tool.definition_changed",
	"content.output_contract_violation",
	"egress.host_refused",
	"egress.volume_limit",
	"sandbox.resource_kill",
	"sandbox.violation",
}

// WorkerSourceService is the src_endpoint.svc_name and actor id of a worker
// signal.
const WorkerSourceService = "elitea-worker"

// The labels a worker signal's structured fields become. The tool label is
// the runtime safety signals' LabelTool, and LabelToolkitType is their
// LabelToolkit (runtime_safety_signals.go).
const (
	LabelHost        = "host:"
	LabelPort        = "port:"
	LabelToolkitType = LabelToolkit
	LabelCount       = "count:"
)

// workerSignalNamespace derives the ledger event ids of worker signals.
var workerSignalNamespace = uuid.MustParse("6f1c3a52-8d0e-4b7a-9e21-5c4d3b2a1f09")

// ErrNotAWorkerType is a type the worker may not report.
var ErrNotAWorkerType = errors.New("security signal type is not one the worker may report")

// WorkerSignals stores the worker's signal frames.
type WorkerSignals struct {
	db       TxBeginner
	ingester *Ingester
}

// NewWorkerSignals is the store the output server's WithSecuritySignals
// takes. Nil when either is nil (signals are then refused by the server).
func NewWorkerSignals(db TxBeginner, ingester *Ingester) *WorkerSignals {
	if db == nil || ingester == nil {
		return nil
	}
	return &WorkerSignals{db: db, ingester: ingester}
}

// workerClaimSQL reads the claim a signal frame names and the run's
// project. live is the database clock's answer to "is this lease current".
const workerClaimSQL = `
SELECT c.workload_identity, c.workload_session_id, c.producer_id, c.lease_epoch, c.fence_token,
       (c.released_at IS NULL AND c.lease_expires_at > clock_timestamp()) AS live,
       j.resource_project_id::bigint
  FROM elitea_runtime.execution_claims c
  JOIN elitea_runtime.execution_jobs j
    ON j.execution_id = c.execution_id AND j.generation = c.generation
 WHERE c.execution_id = $1 AND c.generation = $2 AND c.claim_attempt = $3`

// StoreWorkerSignal implements runtimesignal.WorkerSignalStore.
func (w *WorkerSignals) StoreWorkerSignal(ctx context.Context, s runtimesignal.WorkerSignal) (runtimesignal.WorkerSignalOutcome, error) {
	var out runtimesignal.WorkerSignalOutcome
	if s.Generation > uint64(1<<62) || s.ClaimAttempt > uint64(1<<62) || s.LeaseEpoch > uint64(1<<62) {
		return out, runtimesignal.ErrLeaseNotIssued
	}
	tx, err := w.db.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var (
		identity, session, producer string
		epoch                       int64
		projectID                   objectids.ProjectID
		token                       []byte
		live                        bool
	)
	err = tx.QueryRow(ctx, workerClaimSQL, s.ExecutionID, int64(s.Generation), int64(s.ClaimAttempt)).
		Scan(&identity, &session, &producer, &epoch, &token, &live, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, runtimesignal.ErrLeaseNotIssued
	}
	if err != nil {
		return out, fmt.Errorf("read the claim of a worker signal: %w", err)
	}
	if !leaseMatches(s, identity, session, producer, epoch, token) {
		return out, runtimesignal.ErrLeaseNotIssued
	}
	out.StaleLease = !live
	attribution := ""
	if out.StaleLease {
		attribution = AttributionStaleLease
	}
	in, err := DeriveWorkerSignal(s, projectID, attribution)
	if err != nil {
		// Counted as ingest counts its own refusals (result rejected,
		// reason type).
		w.ingester.countErr(ctx, err)
	} else {
		err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			_, o, err := w.ingester.IngestWithOutcome(ctx, sp, in)
			out.Duplicate = o.Duplicate
			return err
		})
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrRejected):
		out.Refused = true
		w.ingester.logDropped(ctx, in, "worker_signal", err)
	default:
		return runtimesignal.WorkerSignalOutcome{}, err
	}
	if dropped, ok := DeriveWorkerDroppedSignal(s, projectID, attribution); ok {
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			_, err := w.ingester.Ingest(ctx, sp, dropped)
			return err
		})
		switch {
		case err == nil:
			out.DroppedRaised = true
		case errors.Is(err, ErrRejected):
			w.ingester.logDropped(ctx, dropped, "worker_signal_dropped", err)
		default:
			return runtimesignal.WorkerSignalOutcome{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return runtimesignal.WorkerSignalOutcome{}, err
	}
	return out, nil
}

// leaseMatches is the lease check: every part of the claim equals the
// frame's, and the claim's workload identity is the verified peer's. The
// fence token is compared in constant time.
func leaseMatches(s runtimesignal.WorkerSignal, identity, session, producer string, epoch int64, token []byte) bool {
	ok := identity != "" && identity == s.WorkloadIdentity
	ok = session == s.WorkloadSessionID && ok
	ok = producer == s.ProducerID && ok
	ok = epoch > 0 && uint64(epoch) == s.LeaseEpoch && ok
	ok = len(token) == len(s.FenceToken) && len(token) > 0 && subtle.ConstantTimeCompare(token, s.FenceToken) == 1 && ok
	return ok
}

// WorkerSignalEventID is the ledger event id of a worker's event id in one
// execution generation.
func WorkerSignalEventID(executionID string, generation uint64, eventID string) string {
	return uuid.NewSHA1(workerSignalNamespace, []byte(executionID+"\x00"+strconv.FormatUint(generation, 10)+"\x00"+eventID)).String()
}

// DeriveWorkerSignal maps a worker signal to the ingest value. projectID is
// the run's project from Main's own records, never the frame's. A type the
// worker may not report is a refusal (ErrRejected, reason type, wrapping
// ErrNotAWorkerType).
func DeriveWorkerSignal(s runtimesignal.WorkerSignal, projectID objectids.ProjectID, attribution string) (Input, error) {
	in := Input{
		EventID:       WorkerSignalEventID(s.ExecutionID, s.Generation, s.EventID),
		Time:          s.OccurredAt,
		ProjectID:     max(projectID, 0),
		Actor:         InputActor{Type: "system", ID: WorkerSourceService, Role: "subject"},
		ExecutionID:   s.ExecutionID,
		Attribution:   attribution,
		Type:          s.Type,
		Disposition:   Disposition(s.Disposition),
		SourceService: WorkerSourceService,
	}
	if in.Time.IsZero() {
		in.Time = time.Now().UTC()
	}
	if s.Host != "" {
		in.Labels = append(in.Labels, LabelHost+s.Host)
	}
	if s.Port != 0 {
		in.Labels = append(in.Labels, LabelPort+strconv.FormatUint(uint64(s.Port), 10))
	}
	if s.ToolName != "" {
		in.Labels = append(in.Labels, LabelTool+s.ToolName)
	}
	if s.ToolkitType != "" {
		in.Labels = append(in.Labels, LabelToolkitType+s.ToolkitType)
	}
	if s.Count > 1 {
		in.Labels = append(in.Labels, LabelCount+strconv.FormatUint(s.Count, 10))
	}
	in.Labels = append(in.Labels, s.Labels...)
	if !slices.Contains(WorkerSignalTypes, s.Type) {
		return in, reject("type", fmt.Errorf("%w: %s", ErrNotAWorkerType, s.Type))
	}
	return in, nil
}

// DeriveWorkerDroppedSignal is the platform.signal_dropped of a frame that
// reports dropped signals: one per frame, the count as a label and as the
// summary count, the run as its correlation. Its event id is derived from
// the frame's signal, so a redelivered frame raises it once. projectID and
// attribution are the frame signal's (DeriveWorkerSignal): the drop belongs
// to the same project and lease as the signal that reports it.
func DeriveWorkerDroppedSignal(s runtimesignal.WorkerSignal, projectID objectids.ProjectID, attribution string) (Input, bool) {
	if s.DroppedBefore == 0 {
		return Input{}, false
	}
	at := s.OccurredAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	n := min(s.DroppedBefore, uint64(1<<40))
	return Input{
		EventID:       uuid.NewSHA1(workerSignalNamespace, []byte("dropped\x00"+WorkerSignalEventID(s.ExecutionID, s.Generation, s.EventID))).String(),
		Time:          at,
		ProjectID:     max(projectID, 0),
		Actor:         InputActor{Type: "system", ID: WorkerSourceService, Role: "subject"},
		ExecutionID:   s.ExecutionID,
		Attribution:   attribution,
		Type:          TypeSignalDropped,
		Disposition:   DispositionObserved,
		Labels:        []string{LabelCount + strconv.FormatUint(n, 10), "producer:" + WorkerSourceService},
		SourceService: WorkerSourceService,
		Summary:       &Summary{Count: int64(n), FirstSeen: at, LastSeen: at},
	}, true
}

var _ runtimesignal.WorkerSignalStore = (*WorkerSignals)(nil)

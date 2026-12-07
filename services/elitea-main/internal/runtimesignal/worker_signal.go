package runtimesignal

// The worker's security signals on the output plane (ADR-0058 section 4,
// "The worker path"; story E3.1, issue #2369).
//
// The output server (internal/transport/runtimegrpc/output) reads a
// SecuritySignalV1 frame into a WorkerSignal and hands it to its
// WorkerSignalStore. The composition root sets a store that checks the lease
// against elitea_runtime.execution_claims and ingests the signal
// (securitysignal.WorkerSignals). This package imports neither, so the
// output server never imports internal/securitysignal (the internal
// listener surface gate).

import (
	"context"
	"errors"
	"time"
)

// WorkerSignal is one SecuritySignalV1 frame as the output server read it:
// the lease the frame names, the verified workload identity of the
// connection, and the signal. Every string is bounded by the server before
// it reaches the store; none of them is free text.
type WorkerSignal struct {
	// The lease the frame names: the frame's identity and fence.
	ExecutionID       string
	Generation        uint64
	ClaimAttempt      uint64
	LeaseEpoch        uint64
	WorkloadSessionID string
	ProducerID        string
	FenceToken        []byte
	// WorkloadIdentity is the verified mTLS identity of the connection
	// (AuthorizeOutput); never a frame field.
	WorkloadIdentity string

	// EventID is the worker's event id (a UUID).
	EventID     string
	Type        string
	Disposition string
	Confidence  string
	Labels      []string
	Host        string
	Port        uint32
	ToolName    string
	ToolkitType string
	Count       uint64
	OccurredAt  time.Time
	// DroppedBefore counts the signals the worker dropped since its last
	// signal frame.
	DroppedBefore uint64
}

// WorkerSignalOutcome is what storing one frame did.
type WorkerSignalOutcome struct {
	// StaleLease: the lease had ended (released, expired or not the active
	// claim) and the signal was stored with attribution stale_lease.
	StaleLease bool
	// Duplicate: the event id was already stored (a redelivery).
	Duplicate bool
	// Refused: ingest refused the signal (it does not fit the registry or
	// the worker's types) and counted it. Nothing was written for it; the
	// frame is settled all the same, so a bad signal never blocks the
	// stream.
	Refused bool
	// DroppedRaised: a platform.signal_dropped was stored for
	// DroppedBefore.
	DroppedRaised bool
}

// WorkerSignalStore stores worker signals.
type WorkerSignalStore interface {
	StoreWorkerSignal(ctx context.Context, signal WorkerSignal) (WorkerSignalOutcome, error)
}

// ErrLeaseNotIssued: the frame names a lease that was never issued to the
// authenticated workload for that execution (no claim row for the attempt,
// another workload identity, session, producer, epoch or fence token).
// Nothing is written.
var ErrLeaseNotIssued = errors.New("the signal frame names a lease that was not issued to this workload")

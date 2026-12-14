package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrClaimedCommandNotFound is a claimed command that is not live: the
// generation is gone, settled or settling, no longer desired RUNNING, or
// names another command.
var ErrClaimedCommandNotFound = errors.New("the claimed command is not live")

// claimedCommandSQL reads the exact signed envelope a live claim was
// admitted under: the outbox row of the job's own generation and command,
// while the job is claimed or running and still desired RUNNING.
const claimedCommandSQL = `
SELECT o.prepared_signed_envelope_bytes
FROM elitea_runtime.execution_jobs AS j
JOIN elitea_runtime.command_outbox AS o
  ON o.execution_id = j.execution_id AND o.generation = j.generation
WHERE j.execution_id = $1
  AND j.generation = $2
  AND j.command_id = $3
  AND j.state IN ('CLAIMED', 'RUNNING')
  AND j.desired_state = 'RUNNING'
  AND o.retired_at IS NULL
  AND o.prepared_signed_envelope_bytes IS NOT NULL`

// ReadClaimedCommandEnvelope returns the signed command envelope (the
// marshalled SignedWorkerCommandEnvelopeV1) of a live claim, for the lease
// renewal that re-issues the claim's egress proxy run token (issue 3507).
// The caller verifies it as the claim did; this read only selects the one
// row the claim was admitted under, so the renewed token can never carry a
// policy the claim's own command does not.
func (r *ClaimsRepository) ReadClaimedCommandEnvelope(ctx context.Context, executionID string, generation uint64, commandID string) ([]byte, error) {
	if executionID == "" || generation == 0 || commandID == "" {
		return nil, ErrClaimedCommandNotFound
	}
	var envelope []byte
	err := r.store.QueryRow(ctx, claimedCommandSQL, executionID, int64(generation), commandID).Scan(&envelope)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrClaimedCommandNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the claimed command: %w", err)
	}
	return envelope, nil
}

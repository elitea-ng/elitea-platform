package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// A run whose worker has gone away without settling it (#4419).
//
// A worker settles a run by projecting its terminal output and then preparing
// a settlement, and Main takes both only under a live claim. When Main refuses
// the terminal output for good, for a cause nobody knew when the refusal was
// written, the worker gives up after a bound (agent_delivery.terminal_abandoned)
// and dead-letters the command. Nothing is left to settle the run: it stays
// CLAIMED or RUNNING, keeps its answer streaming, and keeps counting toward the
// running-execution limit until a person stops it.
//
// Main does not wait for the worker's word. A run is abandoned when it is in a
// live state, its desired state is RUNNING or CANCELLED, and its claims have
// all ended, the newest at least `grace` ago, with no progress since. Every
// path that keeps a run alive without a live claim is outside that: the
// command bus hands a command back within minutes (lease expiry, a retry
// delay of at most five minutes), a run that waits for a person's decision on
// a possibly-started step is SUSPENDED with a pending visit, and a run that
// waits for an approval, a card or an external condition has already settled
// (its terminal output is the pause). The grace is longer than all of them.
//
// Settling is one transaction under the job's row lock, in the lock order of
// #4344 (job, claims, answer, conversation). It takes the run's job with SKIP
// LOCKED and checks the predicate again under the lock, so several Main
// replicas, a late worker frame and a person's Stop each see either the whole
// settlement or none of it, and a run that is already terminal is never
// touched. Only the run's own answer is written, and only while it still
// streams: an answer that already shows a result, a pause or a stop is left
// as it is.

const (
	// AbandonedRunGrace is how long a run must have been without a live claim
	// and without progress before Main settles it. Command redelivery returns
	// a lost command within about a minute, a delayed retry within five, and a
	// rolling restart of the workers within a few; half an hour leaves each of
	// them room several times over.
	AbandonedRunGrace = 30 * time.Minute

	// abandonedRunSource names the provenance of a settlement Main wrote.
	abandonedRunSource = "run.abandoned"
)

// Why Main settled the run, for its log line and metric.
const (
	// AbandonedNoTerminal: no terminal output was ever projected. The run
	// failed with the reason of faults.RunAbandoned, and its answer says so.
	AbandonedNoTerminal = "no_terminal"
	// AbandonedTerminalProjected: the terminal output reached the chat and
	// only the settlement was missing. The run settles as that output said,
	// and the answer is not touched.
	AbandonedTerminalProjected = "terminal_projected"
	// AbandonedCancelled: the run was already asked to stop. It settles as
	// cancelled.
	AbandonedCancelled = "cancelled"
)

// SettledAbandonedRun is one run Main settled.
type SettledAbandonedRun struct {
	ExecutionID string
	Generation  uint64
	Outcome     executionapp.SettlementOutcome
	Cause       string
}

// AbandonedRunsRepository settles the runs that nothing else will settle.
type AbandonedRunsRepository struct {
	pool *pgxpool.Pool
}

// NewAbandonedRunsRepository builds the repository.
func NewAbandonedRunsRepository(pool *pgxpool.Pool) (*AbandonedRunsRepository, error) {
	if pool == nil {
		return nil, errors.New("abandoned runs repository: a database pool is required")
	}
	return &AbandonedRunsRepository{pool: pool}, nil
}

// abandonedRunPredicate selects an abandoned run (alias j, a row of
// execution_jobs). $1 is the grace in seconds.
const abandonedRunPredicate = `
    j.state IN ('CLAIMED', 'RUNNING')
AND j.desired_state IN ('RUNNING', 'CANCELLED')
AND NOT EXISTS (
      SELECT 1 FROM elitea_runtime.execution_claims AS live
      WHERE live.execution_id = j.execution_id AND live.generation = j.generation
        AND live.released_at IS NULL AND live.lease_expires_at > clock_timestamp())
AND NOT EXISTS (
      SELECT 1 FROM elitea_runtime.node_recovery_visits AS visit
      WHERE visit.execution_id = j.execution_id AND visit.generation = j.generation
        AND visit.status IN ('SUSPENDED', 'AUTHORIZED'))
AND GREATEST(
      COALESCE((SELECT max(COALESCE(c.released_at, c.lease_expires_at))
                FROM elitea_runtime.execution_claims AS c
                WHERE c.execution_id = j.execution_id AND c.generation = j.generation), j.admitted_at),
      COALESCE((SELECT s.updated_at FROM elitea_runtime.execution_replay_state AS s
                WHERE s.execution_id = j.execution_id AND s.generation = j.generation), j.admitted_at)
    ) < clock_timestamp() - make_interval(secs => $1::double precision)`

// maintenanceHoldsSettlement answers whether Main must not settle now: the
// maintenance switch is on, or it changed within the grace. A maintenance
// window stops the workers on purpose and long enough for every claim to
// expire; the runs it leaves behind come back when it ends, so for one grace
// after the window nothing counts as abandoned.
func maintenanceHoldsSettlement(ctx context.Context, tx pgx.Tx, grace time.Duration) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM centry.platform_config
    WHERE section = $1 AND key = $2
      AND (value = 'true'::jsonb
        OR updated_at > (clock_timestamp() AT TIME ZONE 'UTC') - make_interval(secs => $3::double precision)))`,
		platformconfig.SectionMaintenance, platformconfig.KeyMaintenanceEnabled, grace.Seconds()).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("abandoned runs: read the maintenance switch: %w", err)
	}
	return held, nil
}

// SettleAbandonedRuns settles at most limit abandoned runs and answers the
// ones it settled. A run that another replica, a worker or a person ended
// first is skipped, not an error.
func (r *AbandonedRunsRepository) SettleAbandonedRuns(ctx context.Context, grace time.Duration, limit int) ([]SettledAbandonedRun, error) {
	if r == nil || r.pool == nil || grace < time.Minute || limit <= 0 {
		return nil, errors.New("abandoned runs: a grace of at least a minute and a positive limit are required")
	}
	held, err := r.maintenanceHeld(ctx, grace)
	if err != nil || held {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, `
SELECT j.execution_id, j.generation
FROM elitea_runtime.execution_jobs AS j
JOIN elitea_runtime.agent_execution_jobs AS a
  ON a.execution_id = j.execution_id AND a.generation = j.generation AND a.capability_id = j.capability_id
WHERE `+abandonedRunPredicate+`
ORDER BY j.admitted_at, j.execution_id
LIMIT $2`, grace.Seconds(), limit)
	if err != nil {
		return nil, fmt.Errorf("abandoned runs: list: %w", err)
	}
	type candidate struct {
		ExecutionID string
		Generation  int64
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, fmt.Errorf("abandoned runs: list: %w", err)
	}
	var settled []SettledAbandonedRun
	for _, c := range candidates {
		run, ok, err := r.settleOne(ctx, c.ExecutionID, c.Generation, grace)
		if err != nil {
			// One run that cannot be settled must not hold the others.
			slog.WarnContext(faults.WithSupportRef(ctx, c.ExecutionID), "abandoned runs: a run was not settled",
				"execution_id", c.ExecutionID, "err", err)
			continue
		}
		if ok {
			settled = append(settled, run)
		}
	}
	return settled, nil
}

func (r *AbandonedRunsRepository) maintenanceHeld(ctx context.Context, grace time.Duration) (bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, fmt.Errorf("abandoned runs: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return maintenanceHoldsSettlement(ctx, tx, grace)
}

// abandonedRun is the locked row of a run to settle.
type abandonedRun struct {
	projectID objectids.ProjectID
	desired   string
	commandID string
}

// abandonedClaim is the newest claim of the run: the one its settlement is
// recorded under.
type abandonedClaim struct {
	id       string
	token    []byte
	identity string
	session  string
	producer string
	attempt  int64
	epoch    int64
}

// abandonedSettlement is the settlement row to write: a worker's own when the
// terminal output reached the chat, Main's when it never did.
type abandonedSettlement struct {
	outcome       executionapp.SettlementOutcome
	proposalID    string
	proposalBytes []byte
	proposalHash  []byte
	idempotency   string
	logicalOutput string
	eventID       string
	sequence      int64
	payloadDigest []byte
}

func (r *AbandonedRunsRepository) settleOne(ctx context.Context, executionID string, generation int64, grace time.Duration) (SettledAbandonedRun, bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// The switch is read again: a window may have opened since the list.
	if held, err := maintenanceHoldsSettlement(ctx, tx, grace); err != nil || held {
		return SettledAbandonedRun{}, false, err
	}
	// Lock the job row alone, then judge it: a claim committed while the
	// lock was awaited is seen by the second statement's own snapshot, which a
	// subquery of the locking statement would not be (READ COMMITTED rechecks
	// only the locked row's own columns).
	var run abandonedRun
	err = tx.QueryRow(ctx, `
SELECT j.projection_project_id, j.desired_state, j.command_id
FROM elitea_runtime.execution_jobs AS j
WHERE j.execution_id = $1 AND j.generation = $2 AND j.state IN ('CLAIMED', 'RUNNING')
FOR UPDATE OF j SKIP LOCKED`, executionID, generation).Scan(&run.projectID, &run.desired, &run.commandID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Settled, or locked by another replica, a worker or a person's Stop.
		return SettledAbandonedRun{}, false, nil
	}
	if err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("lock the run: %w", err)
	}
	var abandoned bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM elitea_runtime.execution_jobs AS j
    JOIN elitea_runtime.agent_execution_jobs AS a
      ON a.execution_id = j.execution_id AND a.generation = j.generation AND a.capability_id = j.capability_id
    WHERE j.execution_id = $2 AND j.generation = $3 AND `+abandonedRunPredicate+`)`,
		grace.Seconds(), executionID, generation).Scan(&abandoned); err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("judge the run: %w", err)
	}
	if !abandoned {
		return SettledAbandonedRun{}, false, nil
	}

	var claim abandonedClaim
	err = tx.QueryRow(ctx, `
SELECT claim_id, fence_token, workload_identity, workload_session_id, producer_id, claim_attempt, lease_epoch
FROM elitea_runtime.execution_claims
WHERE execution_id = $1 AND generation = $2
ORDER BY claim_attempt DESC LIMIT 1`, executionID, generation).Scan(
		&claim.id, &claim.token, &claim.identity, &claim.session, &claim.producer, &claim.attempt, &claim.epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return SettledAbandonedRun{}, false, errors.New("the run has no claim to record its settlement under")
	}
	if err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("read the newest claim: %w", err)
	}

	settlement, cause, err := abandonedRunSettlement(ctx, tx, executionID, generation, run)
	if err != nil {
		return SettledAbandonedRun{}, false, err
	}
	if err := writeAbandonedSettlement(ctx, tx, executionID, generation, claim, settlement); err != nil {
		return SettledAbandonedRun{}, false, err
	}
	if cause != AbandonedTerminalProjected {
		if err := presentAbandonedRun(ctx, tx, executionID, generation, run, settlement.outcome); err != nil {
			return SettledAbandonedRun{}, false, err
		}
	}
	if err := cancelNodeRecovery(ctx, pgxExecutor{queryer: tx}, executionID, uint64(generation)); err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("close the run's recovery visits: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SettledAbandonedRun{}, false, fmt.Errorf("commit: %w", err)
	}
	return SettledAbandonedRun{
		ExecutionID: executionID, Generation: uint64(generation), Outcome: settlement.outcome, Cause: cause,
	}, true, nil
}

// abandonedRunSettlement decides how the run ends and builds its settlement.
func abandonedRunSettlement(ctx context.Context, tx pgx.Tx, executionID string, generation int64, run abandonedRun) (abandonedSettlement, string, error) {
	logical := "agent-execution:" + executionID
	// A terminal output that reached the chat decides the outcome: the run
	// ended the way it said, only the settlement is missing, and the answer
	// must keep what it shows.
	var projected abandonedSettlement
	var outcome string
	err := tx.QueryRow(ctx, `
SELECT settlement_outcome, settlement_proposal_id, settlement_proposal_bytes, settlement_proposal_digest,
       settlement_idempotency_key, logical_output_id, event_id, sequence, payload_digest
FROM elitea_runtime.output_inbox
WHERE execution_id = $1 AND generation = $2 AND logical_output_id = $3 AND projected_at IS NOT NULL`,
		executionID, generation, logical).Scan(
		&outcome, &projected.proposalID, &projected.proposalBytes, &projected.proposalHash,
		&projected.idempotency, &projected.logicalOutput, &projected.eventID, &projected.sequence, &projected.payloadDigest)
	switch {
	case err == nil:
		projected.outcome = executionapp.SettlementOutcome(outcome)
		if projected.outcome == executionapp.SettlementSucceeded || projected.outcome == executionapp.SettlementFailed ||
			projected.outcome == executionapp.SettlementCancelled {
			return projected, AbandonedTerminalProjected, nil
		}
		// An unknown outcome would leave the run open for ever: a terminal
		// state is the point. Main records its own failed settlement, and the
		// answer, which already shows the terminal output, is left alone.
		settlement, err := synthesizedAbandonedSettlement(run, logical, executionapp.SettlementFailed)
		return settlement, AbandonedTerminalProjected, err
	case !errors.Is(err, pgx.ErrNoRows):
		return abandonedSettlement{}, "", fmt.Errorf("read the projected terminal output: %w", err)
	}

	cause := AbandonedNoTerminal
	final := executionapp.SettlementFailed
	if run.desired == string(runtimedomain.DesiredCancelled) {
		cause, final = AbandonedCancelled, executionapp.SettlementCancelled
	}
	settlement, err := synthesizedAbandonedSettlement(run, logical, final)
	return settlement, cause, err
}

// synthesizedAbandonedSettlement is the settlement Main records for a run no
// worker settled, under the names a worker gives its own settlement.
func synthesizedAbandonedSettlement(run abandonedRun, logical string, final executionapp.SettlementOutcome) (abandonedSettlement, error) {
	wire, err := settlementOutcomeProto(final)
	if err != nil {
		return abandonedSettlement{}, err
	}
	payload := runtimedomain.SHA256([]byte(abandonedRunSource + ":" + string(final)))
	// The names a worker gives its own settlement of this command.
	proposal := &runtimev1.SettlementProposalV1{
		ProposalId:              run.commandID + ":settlement",
		RequestedOutcome:        wire,
		TerminalLogicalOutputId: logical,
		TerminalEventId:         run.commandID + ":1",
		TerminalSequence:        1,
		TerminalPayloadDigest: &runtimev1.DigestV1{
			Algorithm: runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256,
			Value:     append([]byte(nil), payload[:]...),
		},
		PrepareIdempotencyKey: run.commandID + ":prepare-settlement",
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(proposal)
	if err != nil {
		return abandonedSettlement{}, fmt.Errorf("encode the settlement proposal: %w", err)
	}
	digest := runtimedomain.SHA256(encoded)
	return abandonedSettlement{
		outcome: final, proposalID: proposal.ProposalId, proposalBytes: encoded, proposalHash: digest[:],
		idempotency: proposal.PrepareIdempotencyKey, logicalOutput: logical, eventID: proposal.TerminalEventId,
		sequence: 1, payloadDigest: payload[:],
	}, nil
}

// writeAbandonedSettlement records the settlement, ends the job and ends the
// claims, the newest as the one that settled.
func writeAbandonedSettlement(ctx context.Context, tx pgx.Tx, executionID string, generation int64, claim abandonedClaim, s abandonedSettlement) error {
	receiptID, err := randomClaimID()
	if err != nil {
		return fmt.Errorf("generate the settlement receipt id: %w", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_settlements (
    execution_id, generation, claim_id, fence_token, workload_identity,
    workload_session_id, producer_id, claim_attempt, lease_epoch, settlement_receipt_id,
    proposal_id, proposal_bytes, proposal_digest, idempotency_key,
    disposition, final_logical_output_id, terminal_event_id,
    terminal_sequence, terminal_payload_digest, error_code, committed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, NULL, clock_timestamp())`,
		executionID, generation, claim.id, claim.token, claim.identity, claim.session, claim.producer,
		claim.attempt, claim.epoch, receiptID, s.proposalID, s.proposalBytes, s.proposalHash, s.idempotency,
		string(s.outcome), s.logicalOutput, s.eventID, s.sequence, s.payloadDigest); err != nil {
		return fmt.Errorf("insert the settlement: %w", err)
	}
	tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_jobs
SET state = $3, settled_at = clock_timestamp()
WHERE execution_id = $1 AND generation = $2 AND state IN ('CLAIMED', 'RUNNING')`,
		executionID, generation, settlementJobState(s.outcome))
	if err != nil {
		return fmt.Errorf("end the job: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("the job ended while it was being settled")
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_claims
SET released_at = COALESCE(released_at, clock_timestamp()),
    release_reason = CASE WHEN claim_id = $3 THEN 'SETTLED' ELSE COALESCE(release_reason, 'LEASE_EXPIRED') END
WHERE execution_id = $1 AND generation = $2 AND (claim_id = $3 OR released_at IS NULL)`,
		executionID, generation, claim.id); err != nil {
		return fmt.Errorf("end the claims: %w", err)
	}
	return nil
}

// presentAbandonedRun shows the browser and the chat how the run ended, when
// no output of its own did.
func presentAbandonedRun(ctx context.Context, tx pgx.Tx, executionID string, generation int64, run abandonedRun, outcome executionapp.SettlementOutcome) error {
	record := outputRecord{
		EventID: "abandoned:" + executionID + ":" + fmt.Sprint(generation), ExecutionID: executionID,
		Generation: uint64(generation), ProjectionProjectID: run.projectID,
	}
	executor := pgxExecutor{queryer: tx}
	var (
		browserData []byte
		err         error
	)
	failure := ""
	switch outcome {
	case executionapp.SettlementFailed:
		failure = faults.RunAbandoned.Sentence()
		browserData, err = json.Marshal(outputapp.FailureBrowserData{
			Code: string(faults.RunAbandoned), SafeMessage: failure, Retryable: true,
		})
	default:
		// A run Main already asked to stop, with a typed reason (a cap, an
		// approval outcome, a suspension), shows that reason as a worker's
		// cancellation would; any other stop shows a plain stop.
		var cancel mainCancel
		if cancel, err = readMainCancel(ctx, executor, executionID, uint64(generation)); err != nil {
			return err
		}
		if cancel.typed() {
			if browserData, err = cancel.browserData(ctx, executor); err == nil {
				err = cancel.presentResponse(ctx, executor, record)
			}
		} else {
			browserData = cancellationRetirementEventBytes
		}
	}
	if err != nil {
		return fmt.Errorf("encode how the run ended: %w", err)
	}
	if _, err := appendReplayEvent(ctx, executor, record, replayEventRuntimeFailure, browserData); err != nil {
		return fmt.Errorf("write the run's end to the replay log: %w", err)
	}
	return endAbandonedAnswer(ctx, tx, run.projectID, executionID, generation, failure)
}

// endAbandonedAnswer ends the run's own answer while it still streams. A
// failure text marks it as an error with the registered code; an empty one
// only ends the stream. An answer that no longer streams (a result, a pause,
// a stop) is left as it is.
func endAbandonedAnswer(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, executionID string, generation int64, failure string) error {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return err
	}
	meta := "message_group.meta"
	args := []any{executionID, generation}
	if failure != "" {
		meta = `message_group.meta || jsonb_build_object('is_error', TRUE, 'error', $3::text, 'error_code', $4::text)`
		args = append(args, failure, string(faults.RunAbandoned))
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %[1]s.chat_message_group AS message_group
SET is_streaming = FALSE,
    meta = %[2]s,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
FROM elitea_runtime.agent_execution_jobs AS agent,
     %[1]s.chat_conversations AS conversation
WHERE agent.execution_id = $1
  AND agent.generation = $2
  AND message_group.uuid::text = agent.client_message_id
  AND conversation.id = message_group.conversation_id
  AND conversation.uuid::text = agent.client_stream_id
  AND message_group.task_id = agent.execution_id
  AND message_group.meta->>'execution_generation' = agent.client_execution_generation
  AND message_group.is_streaming`, schema, meta), args...); err != nil {
		return fmt.Errorf("end the run's answer: %w", err)
	}
	return nil
}

// LogAbandonedRun records, after the commit, that Main settled a run.
func LogAbandonedRun(ctx context.Context, run SettledAbandonedRun) {
	ctx = faults.WithSupportRef(ctx, run.ExecutionID)
	attrs := []slog.Attr{
		slog.String("execution_id", run.ExecutionID), slog.String("outcome", string(run.Outcome)), slog.String("cause", run.Cause),
	}
	if run.Cause == AbandonedNoTerminal {
		faults.Log(ctx, slog.Default(), slog.LevelWarn, faults.New(faults.RunAbandoned, nil, attrs...))
		return
	}
	args := make([]any, 0, len(attrs))
	for _, a := range attrs {
		args = append(args, a)
	}
	slog.InfoContext(ctx, "run settled by Main after its worker went away", args...)
}

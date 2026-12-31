package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	interruptdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AgentExecutionJobsRepository persists only execution durability and current
// browser correlation. Conversation content and trace steps remain owned by
// the existing per-project chat schema.
type AgentExecutionJobsRepository struct {
	pool    *pgxpool.Pool
	signals *ExecutionInterruptSignals
	policy  AgentExecutionDispatchPolicy
	// catalogueProjectID is the ONE public project, the same id
	// CurrentAgentStartRepository admits a foreign participant from. The turn
	// INSERT repeats that admission rather than trusting the resolve that
	// preceded it: the two run in separate transactions, and this is the
	// statement that writes the row.
	catalogueProjectID objectids.ProjectID
	// publishWake, when set, is called after an admission commits a new job,
	// so the outbox publisher of this process publishes its command at once
	// instead of at the next poll. It is a hint: it carries no data and the
	// poll finds the row if a call is lost.
	publishWake func()
}

// SetPublishWake installs the after-commit wake of the outbox publisher. Call
// it during composition, before the repository serves.
func (r *AgentExecutionJobsRepository) SetPublishWake(wake func()) {
	r.publishWake = wake
}

func (r *AgentExecutionJobsRepository) ExpectedAgentExecution(
	ctx context.Context,
	executionID string,
	generation uint64,
) (outputapp.ExpectedAgentExecution, error) {
	if executionID == "" || generation == 0 || generation > math.MaxInt64 {
		return outputapp.ExpectedAgentExecution{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	row, err := sqlcgen.New(r.pool).GetExpectedAgentExecutionHeader(
		ctx,
		sqlcgen.GetExpectedAgentExecutionHeaderParams{
			ExecutionID: executionID,
			Generation:  int64(generation),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return outputapp.ExpectedAgentExecution{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	if err != nil {
		return outputapp.ExpectedAgentExecution{}, fmt.Errorf("load agent output binding: %w", err)
	}
	if row.LimitsRevision != r.policy.LimitsRevision || row.Generation <= 0 ||
		!row.ResourceProjectID.Valid() || !row.ProjectionProjectID.Valid() {
		return outputapp.ExpectedAgentExecution{}, outputapp.ErrInvalidAgentExecutionOutput
	}
	bundleDigest, err := storedDigest(row.InputBundleDigest)
	if err != nil {
		return outputapp.ExpectedAgentExecution{}, fmt.Errorf("stored agent input bundle digest: %w", err)
	}
	requestDigest, err := storedDigest(row.RequestContentDigest)
	if err != nil {
		return outputapp.ExpectedAgentExecution{}, fmt.Errorf("stored agent request digest: %w", err)
	}
	expected := outputapp.ExpectedAgentExecution{
		TenantID:                  row.TenantID,
		ResourceProjectID:         row.ResourceProjectID.String(),
		ProjectionProjectID:       row.ProjectionProjectID.String(),
		CapabilityID:              row.CapabilityID,
		CommandID:                 row.CommandID,
		ExecutionID:               row.ExecutionID,
		Generation:                uint64(row.Generation),
		LogicalOutputID:           "agent-execution:" + row.ExecutionID,
		InputBundleID:             row.InputBundleID,
		InputBundleDigest:         bundleDigest,
		RequestEntryID:            row.RequestEntryID,
		RequestImmutableVersion:   row.RequestImmutableVersion,
		RequestContentDigest:      requestDigest,
		ClientStreamID:            row.ClientStreamID,
		ClientMessageID:           row.ClientMessageID,
		ClientExecutionGeneration: row.ClientExecutionGeneration,
		SIOEvent:                  row.SioEvent,
	}
	if err := expected.Validate(); err != nil {
		return outputapp.ExpectedAgentExecution{}, fmt.Errorf("invalid stored agent output binding: %w", err)
	}
	return expected, nil
}

// SetInterruptSignals installs the after-commit live wake for the
// agent_hitl_resolved frames a regenerate or a new turn emits when it
// supersedes open cards. Call it during composition.
func (r *AgentExecutionJobsRepository) SetInterruptSignals(signals *ExecutionInterruptSignals) {
	r.signals = signals
}

func NewAgentExecutionJobsRepository(
	pool *pgxpool.Pool,
	policy AgentExecutionDispatchPolicy,
	catalogueProjectID objectids.ProjectID,
) (*AgentExecutionJobsRepository, error) {
	if pool == nil {
		return nil, errors.New("agent admission database is required")
	}
	if err := policy.validate(); err != nil {
		return nil, err
	}
	if !catalogueProjectID.Valid() {
		return nil, errors.New("agent admission catalogue project id is required")
	}
	return &AgentExecutionJobsRepository{
		pool:               pool,
		policy:             policy,
		catalogueProjectID: catalogueProjectID,
	}, nil
}

func (r *AgentExecutionJobsRepository) AdmitAgentExecution(
	ctx context.Context,
	admission agentexecutionapp.Admission,
) (executionapp.AdmissionOutcome, error) {
	if err := admission.Record.Validate(); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if !agentExecutionCapability(admission.Record.Job.CapabilityID) {
		return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
	}
	if err := admission.Binding.Validate(admission.Record.InputBundle); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if err := validateInputManifest(admission.Record.InputBundle); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if len(admission.Record.InputBundle.Manifest) > maxStoredInputManifestBytes ||
		len(admission.Record.InputBundle.Entries) != 1 ||
		len(admission.Record.InputBundle.Entries[0].Content) > executiondomain.MaxAgentExecutionInputBytes ||
		!boundedAgentAdmissionStrings(admission) ||
		admission.Record.Job.Generation > math.MaxInt64 ||
		admission.Record.Outbox.Generation > math.MaxInt64 {
		return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
	}
	if admission.CurrentTurn != nil {
		turn := admission.CurrentTurn
		if admission.CurrentAdhocTurn != nil ||
			admission.CurrentRegenerateTurn != nil ||
			admission.CurrentContinueTurn != nil ||
			admission.Record.Job.CapabilityID != executiondomain.AgentApplicationCapability ||
			turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			turn.ResponseMessageID != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}
	if admission.CurrentAdhocTurn != nil {
		turn := admission.CurrentAdhocTurn
		if admission.CurrentRegenerateTurn != nil || admission.CurrentContinueTurn != nil ||
			admission.Record.Job.CapabilityID != executiondomain.AgentAdhocCapability ||
			turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			turn.ResponseMessageID != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}
	if admission.CurrentRegenerateTurn != nil {
		turn := admission.CurrentRegenerateTurn
		if admission.CurrentContinueTurn != nil || turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			turn.ResponseMessageID != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID ||
			turn.ExecutionGeneration != admission.Binding.ClientExecutionGeneration ||
			(turn.Kind == agentexecutionapp.CurrentRegenerationApplication && admission.Record.Job.CapabilityID != executiondomain.AgentApplicationCapability) ||
			(turn.Kind == agentexecutionapp.CurrentRegenerationAdhoc && admission.Record.Job.CapabilityID != executiondomain.AgentAdhocCapability) {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}
	if admission.CurrentContinueTurn != nil {
		turn := admission.CurrentContinueTurn
		if turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			turn.ProjectionResponseID() != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID ||
			turn.ExecutionGeneration != admission.Binding.ClientExecutionGeneration ||
			admission.Binding.SIOEvent != "chat_continue_predict" ||
			(turn.Kind == agentexecutionapp.CurrentRegenerationApplication && admission.Record.Job.CapabilityID != executiondomain.AgentApplicationCapability) ||
			(turn.Kind == agentexecutionapp.CurrentRegenerationAdhoc && admission.Record.Job.CapabilityID != executiondomain.AgentAdhocCapability) {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}
	if admission.CurrentFanoutWakeTurn != nil {
		turn := admission.CurrentFanoutWakeTurn
		if admission.CurrentTurn != nil || admission.CurrentAdhocTurn != nil || admission.CurrentRegenerateTurn != nil ||
			admission.CurrentContinueTurn != nil || turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			admission.Record.IdempotencyKey != agentexecutionapp.FanoutWakeIdempotencyKey(turn.ResponseMessageID, turn.DecisionRevision) ||
			turn.ResponseMessageID != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID ||
			turn.ExecutionGeneration != admission.Binding.ClientExecutionGeneration ||
			admission.Binding.SIOEvent != "chat_continue_predict" {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}
	if admission.CurrentIdleCompactionTurn != nil {
		turn := admission.CurrentIdleCompactionTurn
		if admission.CurrentTurn != nil || admission.CurrentAdhocTurn != nil || admission.CurrentRegenerateTurn != nil ||
			admission.CurrentContinueTurn != nil || admission.CurrentFanoutWakeTurn != nil ||
			admission.HandoffCompletion != nil || admission.CloudThread || admission.Unattended != nil ||
			turn.Validate() != nil ||
			turn.ProjectID != resourceProjectIDUnchecked(admission.Record.Job.ResourceProjectID) ||
			admission.Record.IdempotencyKey != agentexecutionapp.IdleCompactionIdempotencyKey(turn.SourceExecutionID) ||
			turn.ResponseMessageID != admission.Binding.ClientMessageID ||
			turn.ConversationUUID != admission.Binding.ClientStreamID ||
			turn.ExecutionGeneration != admission.Binding.ClientExecutionGeneration ||
			admission.Binding.SIOEvent != "chat_continue_predict" {
			return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
		}
	}

	resourceProject, err := parseProjectID(admission.Record.Job.ResourceProjectID)
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("resource project: %w", err)
	}
	projectionProject, err := parseProjectID(admission.Record.Job.ProjectionProjectID)
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("projection project: %w", err)
	}

	queries := sqlcgen.New(r.pool)
	existing, digest, err := loadAgentAdmission(
		ctx,
		queries,
		admission.Record.IdempotencyScope,
		admission.Record.IdempotencyKey,
	)
	switch {
	case err == nil:
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, executionapp.ErrIdempotencyConflict
		}
		return existing, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return executionapp.AdmissionOutcome{}, fmt.Errorf("load agent idempotency binding: %w", err)
	}

	// Phase 1 reserves the durable slot behind the capability policy row lock
	// in a short, synchronous-commit-off transaction. Phase 2 then writes the
	// heavy durable rows without holding that lock (issue 965).
	if err := r.reserveAgentAdmission(ctx, admission); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	outcome, notices, err := r.materializeAgentAdmission(ctx, admission, resourceProject, projectionProject)
	if err == nil {
		// After commit: open tabs drop the cards a regenerate or new turn
		// superseded, and attach to an admitted wake's execution.
		r.signals.resolved(ctx, notices...)
		if outcome.Created && r.publishWake != nil {
			r.publishWake()
		}
	}
	if err != nil || !outcome.Created {
		// The reserve committed but this call did not commit a new job: an
		// error, a cancelled request, or a replay resolved against the durable
		// job. Release the slot now instead of leaving it to the reaper's
		// stale window, where it would refuse other starts for up to 90s.
		// Best effort: the reaper remains the backstop if this fails.
		r.releaseAgentAdmission(context.WithoutCancel(ctx), admission)
	}
	return outcome, err
}

// releaseAgentAdmission deletes the admission's reservation if it is still
// unmaterialized. It is a no-op after a successful materialize and after a
// replay whose reservation was materialized by the original start.
func (r *AgentExecutionJobsRepository) releaseAgentAdmission(
	ctx context.Context,
	admission agentexecutionapp.Admission,
) {
	_, _ = sqlcgen.New(r.pool).ReleaseAgentAdmissionReservation(
		ctx,
		sqlcgen.ReleaseAgentAdmissionReservationParams{
			CapabilityID:     admission.Record.Job.CapabilityID,
			IdempotencyScope: admission.Record.IdempotencyScope,
			IdempotencyKey:   admission.Record.IdempotencyKey,
		},
	)
}

// CheckAdmissionCapacity is the early, read-only form of the reservation
// trigger's cap test (ADR-0074, issue 4840): it answers a start whose
// capability is full before the start loads any state. It returns a
// *executionapp.AdmissionCapacityError exactly when the trigger would refuse
// the same start (the key is not already admitted, the persisted ceiling is
// this process's, and the slots taken reach it), and nil otherwise, including
// when the capability has no policy row yet and when the ceilings differ (the
// trigger names that case). A read that fails returns the error; the caller
// goes on to the trigger, which stays the one decision that counts.
func (r *AgentExecutionJobsRepository) CheckAdmissionCapacity(
	ctx context.Context,
	capabilityID, idempotencyScope, idempotencyKey string,
) error {
	row, err := sqlcgen.New(r.pool).AgentAdmissionRoom(ctx, sqlcgen.AgentAdmissionRoomParams{
		CapabilityID:     capabilityID,
		IdempotencyScope: idempotencyScope,
		IdempotencyKey:   idempotencyKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read agent admission room: %w", err)
	}
	if row.AlreadyAdmitted || row.MaxOutstanding != r.policy.MaxOutstanding || row.SlotsTaken < row.MaxOutstanding {
		return nil
	}
	return &executionapp.AdmissionCapacityError{CapabilityID: capabilityID, MaxOutstanding: r.policy.MaxOutstanding}
}

// reserveAgentAdmission claims the admission's durable slot. It runs in its own
// short transaction that disables synchronous_commit for the commit, and the
// agent_admission_reservations BEFORE INSERT trigger serializes concurrent
// starts on the capability policy row while re-computing the live cap. A replay
// (an identical reservation already present) is not an error: the insert's
// ON CONFLICT DO NOTHING drops the row and materialize reconciles against the
// durable job.
func (r *AgentExecutionJobsRepository) reserveAgentAdmission(
	ctx context.Context,
	admission agentexecutionapp.Admission,
) error {
	capabilityID := admission.Record.Job.CapabilityID
	err := r.reserveAgentAdmissionOnce(ctx, admission)
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "E9650" {
		return r.reserveAgentAdmissionError(capabilityID, err)
	}
	// E9650 means the capability policy row is missing. The guard trigger raised
	// it inside the reserve transaction, which is now aborted, so the row cannot
	// be created there. It is created out-of-band as an idempotent upsert, then
	// the reserve is retried in a fresh transaction where the mismatch (E9651)
	// and cap (E9652) checks apply as usual. This runs only before the first
	// start for a capability, not on the steady-state path (issue 965).
	if ensureErr := sqlcgen.New(r.pool).EnsureRuntimeAdmissionPolicy(
		ctx,
		sqlcgen.EnsureRuntimeAdmissionPolicyParams{
			CapabilityID:   capabilityID,
			MaxOutstanding: r.policy.MaxOutstanding,
		},
	); ensureErr != nil {
		return fmt.Errorf("ensure agent admission policy: %w", ensureErr)
	}
	if err = r.reserveAgentAdmissionOnce(ctx, admission); err != nil {
		return r.reserveAgentAdmissionError(capabilityID, err)
	}
	return nil
}

// reserveAgentAdmissionOnce runs the reservation in a single short transaction
// with synchronous_commit off and returns the raw reserve error so the caller
// can distinguish the policy-missing (E9650) case. A successful insert or a
// replay (an identical reservation already present) returns nil.
func (r *AgentExecutionJobsRepository) reserveAgentAdmissionOnce(
	ctx context.Context,
	admission agentexecutionapp.Admission,
) error {
	tx, err := r.pool.BeginTx(
		ctx,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
	)
	if err != nil {
		return fmt.Errorf("begin agent admission reserve: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	// The slot marker is durable only to the extent the reaper and the live cap
	// re-computation need it; skipping the commit fsync is what keeps this
	// transaction off the start-path critical section (issue 965).
	if _, err := tx.Exec(ctx, "SET LOCAL synchronous_commit = off"); err != nil {
		return fmt.Errorf("set agent reserve synchronous commit: %w", err)
	}
	_, err = sqlcgen.New(tx).ReserveAgentAdmission(
		ctx,
		sqlcgen.ReserveAgentAdmissionParams{
			CapabilityID:     admission.Record.Job.CapabilityID,
			IdempotencyScope: admission.Record.IdempotencyScope,
			IdempotencyKey:   admission.Record.IdempotencyKey,
			ExecutionID:      admission.Record.Job.ID,
			ConfiguredMax:    r.policy.MaxOutstanding,
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit agent admission reserve replay: %w", err)
		}
		committed = true
		return nil
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit agent admission reserve: %w", err)
	}
	committed = true
	return nil
}

// reserveAgentAdmissionError maps the reservation trigger's custom SQLSTATEs to
// the typed admission errors the API surface already reports. E9651 fails
// closed on a policy mismatch; E9652 is the transient capacity exhaustion;
// E9650 is an internal invariant (the policy row is missing).
func (r *AgentExecutionJobsRepository) reserveAgentAdmissionError(
	capabilityID string,
	err error,
) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "E9651":
			// The guard trigger (shared/0126) names both values in its
			// message; the persisted one is read back from it for the
			// operator, and reported as unknown if the text ever changes.
			var persisted, configured int64
			if _, scanErr := fmt.Sscanf(pgErr.Message, "agent admission policy mismatch: persisted %d configured %d", &persisted, &configured); scanErr != nil {
				persisted = 0
			}
			return admissionPolicyMismatchError(capabilityID, r.policy.MaxOutstanding, persisted)
		case "E9652":
			return &executionapp.AdmissionCapacityError{
				CapabilityID:   capabilityID,
				MaxOutstanding: r.policy.MaxOutstanding,
			}
		case "E9650":
			return fmt.Errorf("agent admission policy missing for capability %q: %w", capabilityID, err)
		}
	}
	return fmt.Errorf("reserve agent admission: %w", err)
}

// ReapAgentAdmissionReservations removes two kinds of row: unmaterialized
// reservations older than staleSeconds, the slots a start leaked by dying
// between its reserve commit and its materialize commit, and materialized
// reservations older than gcSeconds, which are replay shortcuts only —
// execution_jobs owns idempotency. The DELETE is idempotent, so every replica
// may run its own reaper without fencing.
func (r *AgentExecutionJobsRepository) ReapAgentAdmissionReservations(
	ctx context.Context,
	staleSeconds, gcSeconds int64,
) (int64, error) {
	rows, err := sqlcgen.New(r.pool).ReapAgentAdmissionReservations(
		ctx,
		sqlcgen.ReapAgentAdmissionReservationsParams{
			StaleSeconds: staleSeconds,
			GcSeconds:    gcSeconds,
		},
	)
	if err != nil {
		return 0, fmt.Errorf("reap agent admission reservations: %w", err)
	}
	return rows, nil
}

// regeneratedAgentKnown reports whether the turn names what its kind needs: an
// answer of an agent names the agent and its version, and an answer of a chat
// without an agent names neither (the statement then compares the nil GUID).
func regeneratedAgentKnown(turn agentexecutionapp.CurrentRegenerateTurn) bool {
	if turn.Kind == agentexecutionapp.CurrentRegenerationApplication {
		return turn.ApplicationID.Valid() && turn.ApplicationVersionID.Valid()
	}
	return turn.ApplicationID.IsZero() && turn.ApplicationVersionID.IsZero()
}

// materializeAgentAdmission writes the input bundle, execution job, binding,
// current turn and command outbox, then marks the reserved slot materialized in
// the same commit. It runs without the capability policy row lock: the slot was
// already reserved in phase 1. It re-checks the idempotency anchor under this
// transaction's own view so a concurrent start that committed between the pool
// pre-check and here is reported as a replay, never a second job.
func (r *AgentExecutionJobsRepository) materializeAgentAdmission(
	ctx context.Context,
	admission agentexecutionapp.Admission,
	resourceProject,
	projectionProject objectids.ProjectID,
) (executionapp.AdmissionOutcome, []resolvedNotice, error) {
	capabilityID := admission.Record.Job.CapabilityID
	var notices []resolvedNotice
	tx, err := r.pool.BeginTx(
		ctx,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
	)
	if err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("begin agent admission materialize: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	// The kill switch's fence (safety/fence.go), first so this transaction
	// holds nothing while a suspension commits.
	if err := fenceSuspendedAdmission(ctx, pgxExecutor{queryer: tx}); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	txQueries := sqlcgen.New(tx)
	// The send a continue turn completed in this transaction.
	var completedHandoff *workspacehandoff.Handoff
	var currentProjectID objectids.ProjectID
	if admission.CurrentTurn != nil {
		currentProjectID = admission.CurrentTurn.ProjectID
	} else if admission.CurrentAdhocTurn != nil {
		currentProjectID = admission.CurrentAdhocTurn.ProjectID
	} else if admission.CurrentRegenerateTurn != nil {
		currentProjectID = admission.CurrentRegenerateTurn.ProjectID
	} else if admission.CurrentContinueTurn != nil {
		currentProjectID = admission.CurrentContinueTurn.ProjectID
	} else if admission.CurrentFanoutWakeTurn != nil {
		currentProjectID = admission.CurrentFanoutWakeTurn.ProjectID
	} else if admission.CurrentIdleCompactionTurn != nil {
		currentProjectID = admission.CurrentIdleCompactionTurn.ProjectID
	}
	if currentProjectID.Valid() {
		if err := tenant.BindProject(
			ctx,
			tx,
			tenant.Project{ID: currentProjectID},
		); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("bind current agent project: %w", err)
		}
		conversationID := ""
		if admission.CurrentTurn != nil {
			conversationID = admission.CurrentTurn.ConversationUUID
		} else if admission.CurrentAdhocTurn != nil {
			conversationID = admission.CurrentAdhocTurn.ConversationUUID
		} else if admission.CurrentRegenerateTurn != nil {
			conversationID = admission.CurrentRegenerateTurn.ConversationUUID
		} else if admission.CurrentFanoutWakeTurn != nil {
			conversationID = admission.CurrentFanoutWakeTurn.ConversationUUID
		} else if admission.CurrentIdleCompactionTurn != nil {
			conversationID = admission.CurrentIdleCompactionTurn.ConversationUUID
		} else {
			conversationID = admission.CurrentContinueTurn.ConversationUUID
		}
		conversationUUID, err := currentConversationID(conversationID)
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, executionapp.ErrInvalidAdmission
		}
		// A send's continue turn completes the send first (ADR-0045
		// decision 8): the handoff row's lock comes before the
		// conversation's, as on every handoff path.
		if admission.HandoffCompletion != nil {
			if admission.CurrentTurn == nil && admission.CurrentAdhocTurn == nil {
				return executionapp.AdmissionOutcome{}, nil, executionapp.ErrInvalidAdmission
			}
			completed, err := completeHandoffInAdmission(ctx, tx, currentProjectID, conversationID,
				admission.Record.Job.ActorID, admission.HandoffCompletion)
			if err != nil {
				return executionapp.AdmissionOutcome{}, nil, err
			}
			completedHandoff = &completed
		}
		// A new question of a handed-off thread (ADR-0045 decision 9): the
		// resolve found it CLOUD_IDLE in its own read. The check repeats
		// here under the handoff row's share lock, before the conversation
		// lock (the handoff-first order), so a take back, a release or a
		// claim that changed the thread since then refuses this turn.
		if admission.CloudThread && admission.HandoffCompletion == nil &&
			(admission.CurrentTurn != nil || admission.CurrentAdhocTurn != nil) {
			if err := fenceCloudIdleThread(ctx, tx, currentProjectID, conversationID); err != nil {
				return executionapp.AdmissionOutcome{}, nil, err
			}
			// A schedule's or a trigger's turn: its approval snapshot is
			// written behind the fence, so a refused occurrence writes
			// nothing and a started turn has it from its first moment.
			if err := writeThreadRunPolicy(ctx, tx, currentProjectID, conversationID, admission.RunPolicy); err != nil {
				return executionapp.AdmissionOutcome{}, nil, err
			}
		}
		// The earlier answers the turn changes, before the conversation: a
		// final frame holds an answer when it reaches the conversation. An
		// idle compaction changes no answer, and a send's continue turn
		// locked them before it wrote the send's message.
		if admission.CurrentIdleCompactionTurn == nil && admission.HandoffCompletion == nil {
			if err := lockEarlierAnswers(ctx, pgxExecutor{queryer: tx}, currentProjectID, conversationID,
				existingAnswer(admission)); err != nil {
				return executionapp.AdmissionOutcome{}, nil, err
			}
		}
		if _, err := txQueries.LockCurrentAgentConversation(ctx, conversationUUID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return executionapp.AdmissionOutcome{}, nil, agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalConversationGone)
			}
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("lock current agent conversation: %w", err)
		}
	}

	existing, digest, err := loadAgentAdmission(
		ctx,
		txQueries,
		admission.Record.IdempotencyScope,
		admission.Record.IdempotencyKey,
	)
	switch {
	case err == nil:
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, nil, executionapp.ErrIdempotencyConflict
		}
		if completedHandoff != nil {
			// The send completed above, so this question was never admitted
			// at this epoch: a stored admission of it is another send's.
			return executionapp.AdmissionOutcome{}, nil, workspacehandoff.ErrStaleEpoch
		}
		if err := tx.Commit(ctx); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("commit agent admission replay: %w", err)
		}
		committed = true
		return existing, nil, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("reload agent idempotency binding: %w", err)
	}

	// Publication and expiry use the database clock. Keep admission timing
	// on that clock so host clock drift cannot change the durable deadline.
	timingRow, err := txQueries.LoadRuntimeAdmissionTiming(ctx, r.policy.DeadlineTTL.Milliseconds())
	if err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("load agent admission timing: %w", err)
	}
	timing, err := decodeAdmissionTiming(timingRow, r.policy.DeadlineTTL)
	if err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	if err := insertRuntimeInputBundle(
		ctx,
		txQueries,
		resourceProject,
		admission.Record,
		timing.AdmittedAt,
	); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	createdID, err := txQueries.InsertAgentExecutionJob(
		ctx,
		sqlcgen.InsertAgentExecutionJobParams{
			ExecutionID:         admission.Record.Job.ID,
			Generation:          int64(admission.Record.Job.Generation),
			CommandID:           admission.Record.Job.CommandID,
			TenantID:            admission.Record.Job.TenantID,
			ResourceProjectID:   resourceProject,
			ProjectionProjectID: projectionProject,
			ActorID:             admission.Record.Job.ActorID,
			PrincipalRef:        admission.Record.Job.ActorID,
			CapabilityID:        capabilityID,
			CapabilityVersion:   r.policy.CapabilityVersion,
			InputBundleID:       admission.Record.InputBundle.ID,
			RequestDigest:       append([]byte(nil), admission.Record.RequestDigest[:]...),
			IdempotencyScope:    admission.Record.IdempotencyScope,
			IdempotencyKey:      admission.Record.IdempotencyKey,
			State:               string(admission.Record.Job.State),
			AdmittedAt:          timestamp(timing.AdmittedAt),
			TriggerOrigin:       admission.Record.Job.TriggerOrigin.Stored(),
			// A nil list is NULL, which the statement's COALESCE stores as '{}'.
			MemoryToolkitIds: objectids.PGs(admission.MemoryToolkitIDs),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, digest, loadErr := loadAgentAdmission(
			ctx,
			txQueries,
			admission.Record.IdempotencyScope,
			admission.Record.IdempotencyKey,
		)
		if loadErr != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("load concurrent agent admission: %w", loadErr)
		}
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, nil, executionapp.ErrIdempotencyConflict
		}
		if rollbackErr := tx.Rollback(context.WithoutCancel(ctx)); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("rollback concurrent agent admission: %w", rollbackErr)
		}
		committed = true
		return existing, nil, nil
	}
	if err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("insert agent execution job: %w", err)
	}
	if createdID != admission.Record.Job.ID {
		return executionapp.AdmissionOutcome{}, nil, errors.New("agent execution job insert changed identity")
	}
	if err := txQueries.InsertAgentExecutionBinding(
		ctx,
		sqlcgen.InsertAgentExecutionBindingParams{
			ExecutionID:               admission.Record.Job.ID,
			Generation:                int64(admission.Record.Job.Generation),
			CapabilityID:              capabilityID,
			InputBundleID:             admission.Record.InputBundle.ID,
			RequestEntryID:            admission.Binding.RequestEntryID,
			ClientStreamID:            admission.Binding.ClientStreamID,
			ClientMessageID:           admission.Binding.ClientMessageID,
			ClientExecutionGeneration: admission.Binding.ClientExecutionGeneration,
			SioEvent:                  admission.Binding.SIOEvent,
		},
	); err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("insert agent execution binding: %w", err)
	}
	// The run's agent, so an agent suspension (shared 0194, the kill switch)
	// can find and cancel it. An ad hoc chat has none and keeps NULL.
	if applicationID := admission.ApplicationID(); applicationID.Valid() {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_execution_jobs SET application_id = $3
WHERE execution_id = $1 AND generation = $2`,
			admission.Record.Job.ID, int64(admission.Record.Job.Generation), applicationID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("record the run's agent: %w", err)
		}
	}
	// The participant the run answers as and its answer's addressees
	// (shared 0227, ADR-0050 decision 7b): the execution event stream stamps
	// them on each agent frame it serves. An answer is for everyone until
	// turn-taking addresses one (#1606), so the addressees start empty.
	if participantID := admission.ParticipantID(); participantID.Valid() {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_execution_jobs SET participant_id = $3, addressed_to = '{}'
WHERE execution_id = $1 AND generation = $2`,
			admission.Record.Job.ID, int64(admission.Record.Job.Generation), participantID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("record the run's participant: %w", err)
		}
	} else if wake := admission.CurrentFanoutWakeTurn; wake != nil {
		// A fan-out wake continues the parked run's answer: it answers as
		// the same participant, to the same addressees.
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_execution_jobs AS job
SET participant_id = parked.participant_id, addressed_to = parked.addressed_to,
    application_id = COALESCE(job.application_id, parked.application_id)
FROM elitea_runtime.agent_execution_jobs AS parked
WHERE job.execution_id = $1 AND job.generation = $2
  AND parked.execution_id = $3 AND parked.generation = $4`,
			admission.Record.Job.ID, int64(admission.Record.Job.Generation),
			wake.ParkedExecutionID, wake.ParkedGeneration); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("record the woken run's participant: %w", err)
		}
	} else if idle := admission.CurrentIdleCompactionTurn; idle != nil {
		// An idle compaction continues the source's session as the same
		// participant, to the same addressees.
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_execution_jobs AS job
SET participant_id = source.participant_id, addressed_to = source.addressed_to
FROM elitea_runtime.agent_execution_jobs AS source
WHERE job.execution_id = $1 AND job.generation = $2
  AND source.execution_id = $3 AND source.generation = $4`,
			admission.Record.Job.ID, int64(admission.Record.Job.Generation),
			idle.SourceExecutionID, idle.SourceGeneration); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("record the idle run's participant: %w", err)
		}
	}
	// The release the run executes (shared 0198, ADR-0040 decision 2), so
	// audit and incident review can name the exact definition of a run.
	if admission.ReleaseID.Valid() {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_execution_jobs SET release_id = $3
WHERE execution_id = $1 AND generation = $2`,
			admission.Record.Job.ID, int64(admission.Record.Job.Generation), admission.ReleaseID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("record the run's release: %w", err)
		}
	}
	// The run's toolkit types and browser session (shared 0201): a
	// toolkit_type suspension cancels it in flight, and its session's audit
	// events join it. ToolkitTypes is never nil from the admission service;
	// an empty list records "no toolkit".
	toolkitTypes := admission.ToolkitTypes
	if toolkitTypes == nil {
		toolkitTypes = []string{}
	}
	if err := stampAdmissionSafety(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
		int64(admission.Record.Job.Generation), admissionSafetyRecord{ToolkitTypes: toolkitTypes}); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	if err := recordNestedAgents(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
		int64(admission.Record.Job.Generation), resourceProject, admission.NestedApplications); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	if admission.CurrentFanoutWakeTurn == nil {
		if err := recordRootBudgetTx(ctx, pgxExecutor{queryer: tx}, admission, resourceProject); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	// A continuation is a new execution of the same response. The whole-run
	// wall cap counts from the start of the run it continues (ADR-0041
	// decision 3), so it copies that run's start.
	// A condition_resume run (ADR-0045 Amendment 1) is the exception: the
	// hours it waited held no worker and ran nothing, so its wall cap counts
	// from its own start; its counters carry (run_caps_carried).
	if admission.CurrentContinueTurn != nil && admission.CurrentContinueTurn.ConditionResume == nil {
		if err := inheritContinuedRunStart(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
			int64(admission.Record.Job.Generation), admission.Binding.ClientStreamID,
			admission.Binding.ClientMessageID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	// A person's message wins over an automatic continuation (#4048): the
	// continuation that streams is stopped, and the open chains end, in this
	// transaction and before the gate of the insert below reads the answers.
	// Its locks are those of lockEarlierAnswers.
	if personsNewQuestion(admission) && currentProjectID.Valid() {
		var actor objectids.UserID
		if admission.CurrentTurn != nil {
			actor = admission.CurrentTurn.ActorUserID
		} else {
			actor = admission.CurrentAdhocTurn.ActorUserID
		}
		_, stopped, supersedeErr := supersedeAutomaticContinuations(ctx, tx, currentProjectID,
			admission.Binding.ClientStreamID, actor)
		if supersedeErr != nil {
			return executionapp.AdmissionOutcome{}, nil, supersedeErr
		}
		notices = append(notices, stopped...)
		if err := endOpenChainsOfConversation(ctx, tx, admission.Binding.ClientStreamID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	if admission.CurrentTurn != nil {
		turn := admission.CurrentTurn
		if err := insertCurrentApplicationTurn(
			ctx,
			txQueries,
			admission.Record.Job.ID,
			*turn,
			r.catalogueProjectID,
		); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		// A new user turn supersedes the open cards of the conversation's
		// earlier responses (fanout-interrupt-decisions §5), atomically.
		superseded, err := supersedeEarlierTurnInterrupts(ctx, pgxExecutor{queryer: tx}, turn.ProjectID,
			turn.ConversationUUID, turn.ResponseMessageID, turn.ActorUserID)
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		notices = append(notices, superseded...)
		// The turn-taking rows (ADR-0050 decision 7c, agent_floor.go): a
		// new human message's exchange and its queued turns, or the start
		// of a queued turn, in this transaction.
		if err := admitFloor(ctx, tx, *turn, admission.Floor, admission.Record.Job.ID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		if err := recordContextView(ctx, tx, turn.ResponseMessageID, turn.ContextView); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		// The version that answers the turn (tenant/0264, ADR-0040
		// Amendment 1): the monitoring of chat turns scores one version.
		versionID, releaseID := answeringVersion(admission, turn.ApplicationVersionID)
		if err := recordAnsweringVersion(ctx, tx, turn.ResponseMessageID, versionID, releaseID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	} else if admission.CurrentAdhocTurn != nil {
		turn := admission.CurrentAdhocTurn
		if err := insertCurrentAdhocTurn(
			ctx,
			txQueries,
			admission.Record.Job.ID,
			*turn,
		); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		superseded, err := supersedeEarlierTurnInterrupts(ctx, pgxExecutor{queryer: tx}, turn.ProjectID,
			turn.ConversationUUID, turn.ResponseMessageID, turn.ActorUserID)
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		notices = append(notices, superseded...)
		if err := recordContextView(ctx, tx, turn.ResponseMessageID, turn.ContextView); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	} else if admission.CurrentRegenerateTurn != nil {
		if err := resetCurrentAgentResponse(
			ctx,
			tx,
			txQueries,
			admission.Record.Job.ID,
			*admission.CurrentRegenerateTurn,
		); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		// Regenerate and edit-and-resend supersede every open per-interrupt
		// card of the response in the same transaction that resets it
		// (fanout-interrupt-decisions §5), so a late ACK meets a closed card.
		regenerate := admission.CurrentRegenerateTurn
		if err := recordContextView(ctx, tx, regenerate.ResponseMessageID, regenerate.ContextView); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		// A regeneration may run another version than the answer it
		// replaces: the group records the version that gives the new one.
		versionID, releaseID := answeringVersion(admission, regenerate.ApplicationVersionID)
		if err := recordAnsweringVersion(ctx, tx, regenerate.ResponseMessageID, versionID, releaseID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		_, notice, err := closeOpenExecutionInterrupts(ctx, pgxExecutor{queryer: tx}, regenerate.ResponseMessageID,
			interruptdomain.StateSuperseded, interruptdomain.Closer{ActorUserID: regenerate.ActorUserID})
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("supersede open interrupt cards: %w", err)
		}
		// The reset removed the root pause of the response: it ends in the
		// approval ledger as superseded (ADR-0041 decision 5).
		if err := closeApprovalPauses(ctx, pgxExecutor{queryer: tx}, regenerate.ResponseMessageID,
			ApprovalOutcomeSuperseded, regenerate.ActorUserID, ""); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		notices = append(notices, notice)
	} else if admission.CurrentFanoutWakeTurn != nil {
		notice, err := admitCurrentFanoutWake(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
			admission.Record.Job.Generation, *admission.CurrentFanoutWakeTurn)
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		if err := recordRootBudgetTx(ctx, pgxExecutor{queryer: tx}, admission, resourceProject); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		notices = append(notices, notice)
	} else if admission.CurrentIdleCompactionTurn != nil {
		// No transcript write, no supersede, no live event (ADR-0050
		// decision 9b2): only the row moves QUEUED -> ADMITTED.
		if err := admitCurrentIdleCompaction(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
			*admission.CurrentIdleCompactionTurn); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	} else if admission.CurrentContinueTurn != nil {
		turn := *admission.CurrentContinueTurn
		// FU-269: read before the resume below consumes the pause.
		if err := recordPausedWriter(ctx, tx, admission.Record.Job.ID, int64(admission.Record.Job.Generation), turn); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
		if err := resumeCurrentContinueTurn(ctx, tx, txQueries, admission.Record.Job.ID, turn,
			admission.Record.Job.TriggerOrigin.Stored()); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	// A turn of an agent participant ends that agent's idle compaction in
	// this conversation (ADR-0050 decision 9b2): its QUEUED check, or its
	// running idle run, which is asked to stop. A peer's or a person's turn
	// never reaches here with this participant. Every agent turn names its
	// participant (each Validate requires TargetParticipantID; issue 1776
	// item 2), so no turn of an agent admits without one.
	if participantID := admission.ParticipantID(); participantID.Valid() && currentProjectID.Valid() {
		if err := cancelParticipantIdleCompactions(ctx, pgxExecutor{queryer: tx}, currentProjectID,
			admission.Binding.ClientStreamID, participantID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	// The unattended chain (ADR-0045 decision 4): the chain's first run, or
	// the continuation's chain check, in this transaction. A refused
	// continuation admits nothing.
	if err := admitAgentChain(ctx, tx, admission, projectionProject); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	// The send's continue turn runs from here: CLOUD_IDLE -> CLOUD_RUNNING
	// bound to this execution, in the transaction that completed the send.
	if completedHandoff != nil {
		if err := startHandoffCloudTurn(ctx, tx, *completedHandoff, admission.Record.Job.ID,
			admission.Binding.ClientMessageID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, err
		}
	}
	// The trace context of the request that admits the run (ADR-0058 E8.2):
	// the dispatcher copies it into the command, so the worker continues
	// this trace.
	traceparent, tracestate := outboxTraceContext(ctx)
	if err := txQueries.InsertRuntimeCommandOutbox(
		ctx,
		sqlcgen.InsertRuntimeCommandOutboxParams{
			OutboxID:       admission.Record.Outbox.ID,
			ExecutionID:    admission.Record.Outbox.ExecutionID,
			Generation:     int64(admission.Record.Outbox.Generation),
			StreamName:     r.policy.StreamName,
			ResourceClass:  r.policy.ResourceClass,
			IsolationClass: r.policy.IsolationClass,
			Priority:       int32(r.policy.Priority),
			Deadline:       timestamp(timing.Deadline),
			LimitsRevision: r.policy.LimitsRevision,
			Traceparent:    traceparent,
			Tracestate:     tracestate,
			CreatedAt:      timestamp(timing.AdmittedAt),
		},
	); err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("insert agent command outbox: %w", err)
	}
	facts := recordFacts(admission.Record, timing.AdmittedAt, agentApplicationVersionID(admission))
	facts.applicationID, facts.governed = admission.ApplicationID(), admission.GovernedCredentials
	if facts.applicationVersionID.Valid() {
		facts.bindingVersionID = admission.BindingVersionID
	}
	if _, err := admitExecutionProfile(ctx, tx, pgxRows(tx), r.policy.CredentialProfile, agentAdmissionPin(admission),
		facts); err != nil {
		return executionapp.AdmissionOutcome{}, nil, err
	}
	// Mark the reserved slot materialized in the same commit as the job.
	marked, err := txQueries.MarkAgentAdmissionMaterialized(
		ctx,
		sqlcgen.MarkAgentAdmissionMaterializedParams{
			CapabilityID:     capabilityID,
			IdempotencyScope: admission.Record.IdempotencyScope,
			IdempotencyKey:   admission.Record.IdempotencyKey,
		},
	)
	if err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("mark agent admission materialized: %w", err)
	}
	if marked == 0 {
		// The reaper reclaimed the reservation as stale while this materialize
		// was still running (a >60s wait on the conversation lock or the
		// pooler), and the guard may already have admitted another start into
		// the freed slot. Re-check the cap under the policy row lock, counting
		// this transaction's own job, before committing over it (issue 965).
		if _, err := txQueries.LockRuntimeAdmissionPolicy(ctx, capabilityID); err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("lock agent admission policy after reap: %w", err)
		}
		slots, err := txQueries.CountAgentAdmissionSlots(ctx, capabilityID)
		if err != nil {
			return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("count agent admission slots after reap: %w", err)
		}
		if slots > r.policy.MaxOutstanding {
			return executionapp.AdmissionOutcome{}, nil, &executionapp.AdmissionCapacityError{
				CapabilityID:   capabilityID,
				MaxOutstanding: r.policy.MaxOutstanding,
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return executionapp.AdmissionOutcome{}, nil, fmt.Errorf("commit agent admission: %w", err)
	}
	committed = true
	return executionapp.AdmissionOutcome{
		ExecutionID: admission.Record.Job.ID,
		CommandID:   admission.Record.Job.CommandID,
		Created:     true,
		AdmittedAt:  timing.AdmittedAt,
		Deadline:    timing.Deadline,
	}, notices, nil
}

func resetCurrentAgentResponse(
	ctx context.Context,
	tx pgx.Tx,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentRegenerateTurn,
) error {
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	targetParticipantID, ok := currentAgentDatabaseID(turn.TargetParticipantID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	if !regeneratedAgentKnown(turn) {
		return executionapp.ErrInvalidAdmission
	}
	projectID, ok := currentAgentDatabaseID(turn.ProjectID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	// A legal hold (ADR-0042 decision 4) keeps the answer this reset would
	// delete and the question an edit would overwrite.
	held, err := conversationHeldByUUID(ctx, tx, turn.ProjectID, turn.ConversationUUID)
	if err != nil {
		return err
	}
	if held {
		return agentexecutionapp.ErrConversationLegalHold
	}
	// Read BEFORE the reset strips the answer's cloud markers: whether this
	// regenerate rewinds a handed-off thread's cloud ref (decision 7).
	rewind, err := readCloudRegenerateRewind(ctx, tx, turn.ProjectID, turn.ConversationUUID, turn.ResponseMessageID)
	if err != nil {
		return err
	}
	row, err := queries.ResetCurrentAgentResponse(
		ctx,
		sqlcgen.ResetCurrentAgentResponseParams{
			ActorUserID: objectids.PG(turn.ActorUserID), TargetParticipantID: objectids.PG(targetParticipantID),
			ConversationID: conversationUUID, QuestionID: questionID,
			ResponseMessageID: responseMessageID, RegenerationKind: string(turn.Kind),
			ApplicationID:        turn.ApplicationID,
			ApplicationVersionID: turn.ApplicationVersionID,
			ExecutionGeneration:  turn.ExecutionGeneration, ExecutionID: executionID,
			ProjectID: objectids.PG(projectID),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ErrUnsupportedCurrentAgentStart
	}
	if err != nil {
		return fmt.Errorf("reset current agent response: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return errors.New("current agent regeneration returned an invalid response binding")
	}
	// The answer is replaced in its message group, so the text kept from the
	// answer it replaces goes with it (ADR-0040 A1.7, D6). The score stays. It
	// runs AFTER the reset has taken the response row FOR UPDATE: a monitoring
	// result stored by a judge call that began earlier either holds its FOR SHARE
	// lock on that row (the reset waited, and this erase sees what it stored) or
	// came after the reset's lock and finds the answer changed (RecordResults).
	// Before the lock there was a gap a result could slip through.
	if err := eraseMonitoringTextOfAnswer(ctx, tx, turn.ProjectID, turn.ResponseMessageID); err != nil {
		return err
	}
	if err := writeCloudRegenerateRewind(ctx, tx, turn.ProjectID, turn.ResponseMessageID, rewind); err != nil {
		return err
	}
	return rewriteCurrentAgentQuestion(ctx, queries, turn, conversationUUID, questionID)
}

// rewriteCurrentAgentQuestion writes an EDITED question's text onto its stored
// item, in the same transaction that has just reset the answer (issue 980).
//
// A retry carries no edit and this is a no-op — the ordinary regeneration does
// not touch the question at all.
//
// WHY THE ORDER IS RESET-THEN-REWRITE: the reset holds `FOR UPDATE` on the
// response row and is the statement that decides whether this caller may
// regenerate this turn at all. Rewriting first would let a request that the
// reset then refuses leave an edited question behind with its old answer
// underneath it.
//
// NO ROW MEANS REFUSED, NOT IGNORED. The statement matches nothing when the
// item named does not belong to this question — the only way that happens is a
// client naming another message's item — so the admission fails with the
// invalid-request error the route renders as 400. The alternative (treat it as
// "nothing to rewrite" and run anyway) would answer a question the user never
// asked while telling them it had been edited.
func rewriteCurrentAgentQuestion(
	ctx context.Context,
	queries *sqlcgen.Queries,
	turn agentexecutionapp.CurrentRegenerateTurn,
	conversationUUID objectids.ConversationID,
	questionID pgtype.UUID,
) error {
	if !turn.EditedQuestion.Requested() {
		return nil
	}
	// The zero uuid is this statement's "the caller named no item" — see the
	// query's own comment. It is not a value any row carries.
	itemUUID := pgtype.UUID{Bytes: [16]byte{}, Valid: true}
	if turn.EditedQuestion.ItemUUID != "" {
		parsed, err := currentPGUUID(turn.EditedQuestion.ItemUUID)
		if err != nil {
			return agentexecutionapp.ErrInvalidCurrentAgentStart
		}
		itemUUID = parsed
	}
	if _, err := queries.RewriteCurrentAgentQuestionText(
		ctx,
		sqlcgen.RewriteCurrentAgentQuestionTextParams{
			ConversationID: conversationUUID, QuestionID: questionID,
			ActorUserID: objectids.PG(turn.ActorUserID), ItemUuid: itemUUID,
			Content: turn.EditedQuestion.Text,
		},
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return agentexecutionapp.ErrInvalidCurrentAgentStart
		}
		return fmt.Errorf("rewrite current agent question: %w", err)
	}
	return nil
}

func resumeCurrentAgentHITL(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
) error {
	_, err := resumeCurrentAgentHITLRow(ctx, queries, executionID, turn)
	return err
}

// resumeCurrentContinueTurn resumes the paused response of one continuation,
// by its kind, in the admission transaction, and records the continued
// run's view of the conversation with it.
func resumeCurrentContinueTurn(
	ctx context.Context,
	tx pgx.Tx,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
	triggerOrigin string,
) error {
	var err error
	switch {
	case turn.ConditionResume != nil:
		// Main decided the condition card (ADR-0045 Amendment 1): no
		// approval decision row; the wake and the wait move with the job.
		if _, err = resumeCurrentAgentHITLRow(ctx, queries, executionID, turn); err == nil {
			err = admitConditionResumeRows(ctx, pgxExecutor{queryer: tx}, executionID, turn)
		}
	case turn.ContinuationKind == agentexecutionapp.CurrentContinuationStatic:
		// The decision rows of the continued waits commit with the
		// resume (ADR-0041 decision 5).
		err = resumeCurrentAgentStaticWithLedger(ctx, tx, queries, executionID, turn)
	case turn.ContinuationKind == agentexecutionapp.CurrentContinuationOutputLimit:
		err = resumeCurrentAgentOutputLimit(ctx, queries, executionID, turn)
	case turn.ContinuationKind == agentexecutionapp.CurrentContinuationAuthorization:
		err = resumeCurrentAgentAuthorization(ctx, queries, executionID, turn)
	default:
		err = resumeCurrentAgentHITLWithLedger(ctx, tx, queries, executionID, turn, triggerOrigin)
	}
	if err != nil {
		return err
	}
	// Issue 1892: the continued run's input is rebuilt from the conversation
	// as it stands now, so its view replaces the start's, with the resume. A
	// static continuation reuses its input and carries no record.
	return recordContextView(ctx, tx, turn.ResponseMessageID, turn.ContextView)
}

// resumeCurrentAgentHITLWithLedger consumes the pending set and, in the same
// admission transaction, writes one approval ledger decision row per
// decision (ADR-0041 decision 5).
func resumeCurrentAgentHITLWithLedger(
	ctx context.Context,
	tx pgx.Tx,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
	triggerOrigin string,
) error {
	row, err := resumeCurrentAgentHITLRow(ctx, queries, executionID, turn)
	if err != nil {
		return err
	}
	return recordRootApprovalDecisions(ctx, pgxExecutor{queryer: tx}, turn, row, triggerOrigin)
}

func resumeCurrentAgentHITLRow(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
) (sqlcgen.ResumeCurrentAgentHITLRow, error) {
	fail := func(err error) (sqlcgen.ResumeCurrentAgentHITLRow, error) {
		return sqlcgen.ResumeCurrentAgentHITLRow{}, err
	}
	projectID, projectIDValid := currentAgentDatabaseID(turn.ProjectID)
	targetParticipantID, targetParticipantIDValid := currentAgentDatabaseID(turn.TargetParticipantID)
	if !projectIDValid || !targetParticipantIDValid {
		return fail(executionapp.ErrInvalidAdmission)
	}
	var applicationKey objectids.ApplicationID
	var versionKey objectids.ApplicationVersionID
	if turn.Kind == agentexecutionapp.CurrentRegenerationApplication {
		var applicationKeyValid, versionKeyValid bool
		applicationKey, applicationKeyValid = currentAgentDatabaseID(turn.ApplicationID)
		versionKey, versionKeyValid = currentAgentDatabaseID(turn.ApplicationVersionID)
		if !applicationKeyValid || !versionKeyValid {
			return fail(executionapp.ErrInvalidAdmission)
		}
	}
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return fail(executionapp.ErrInvalidAdmission)
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return fail(executionapp.ErrInvalidAdmission)
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return fail(executionapp.ErrInvalidAdmission)
	}
	row, err := queries.ResumeCurrentAgentHITL(
		ctx,
		sqlcgen.ResumeCurrentAgentHITLParams{
			ActorUserID: objectids.PG(turn.ActorUserID), TargetParticipantID: objectids.PG(targetParticipantID),
			ConversationID: conversationUUID, QuestionID: questionID,
			ResponseMessageID: responseMessageID, ContinuationKind: string(turn.Kind),
			ApplicationID: applicationKey, ApplicationVersionID: versionKey,
			ExecutionGeneration: turn.ExecutionGeneration, ThreadID: turn.ThreadID,
			HitlDecisions: []byte(turn.HITLDecisions),
			ExecutionID:   executionID, ProjectID: objectids.PG(projectID),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(agentexecutionapp.ErrCurrentAgentHITLAlreadyResolved)
	}
	if err != nil {
		return fail(fmt.Errorf("resume current agent HITL: %w", err))
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return fail(errors.New("current agent continuation returned an invalid response binding"))
	}
	if err := segmentCurrentPipelineHITL(ctx, queries, executionID, turn, row); err != nil {
		return fail(err)
	}
	return row, nil
}

func resumeCurrentAgentOutputLimit(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
) error {
	projectID, projectIDValid := currentAgentDatabaseID(turn.ProjectID)
	targetParticipantID, targetParticipantIDValid := currentAgentDatabaseID(turn.TargetParticipantID)
	if !projectIDValid || !targetParticipantIDValid {
		return executionapp.ErrInvalidAdmission
	}
	var applicationKey objectids.ApplicationID
	var versionKey objectids.ApplicationVersionID
	if turn.Kind == agentexecutionapp.CurrentRegenerationApplication {
		var applicationKeyValid, versionKeyValid bool
		applicationKey, applicationKeyValid = currentAgentDatabaseID(turn.ApplicationID)
		versionKey, versionKeyValid = currentAgentDatabaseID(turn.ApplicationVersionID)
		if !applicationKeyValid || !versionKeyValid {
			return executionapp.ErrInvalidAdmission
		}
	}
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.ResumeCurrentAgentOutputLimit(
		ctx,
		sqlcgen.ResumeCurrentAgentOutputLimitParams{
			ActorUserID: objectids.PG(turn.ActorUserID), TargetParticipantID: objectids.PG(targetParticipantID),
			ConversationID: conversationUUID, QuestionID: questionID,
			ResponseMessageID: responseMessageID, ContinuationKind: string(turn.Kind),
			ApplicationID: applicationKey, ApplicationVersionID: versionKey,
			ExecutionGeneration: turn.ExecutionGeneration, ThreadID: turn.ThreadID,
			OutputLimitSequence: turn.OutputLimitSequence,
			ExecutionID:         executionID, ProjectID: objectids.PG(projectID),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ErrCurrentAgentOutputLimitAlreadyResolved
	}
	if err != nil {
		return fmt.Errorf("resume current agent output-limit continuation: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return errors.New("current agent output-limit continuation returned an invalid response binding")
	}
	return nil
}

func resumeCurrentAgentAuthorization(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentContinueTurn,
) error {
	projectID, projectIDValid := currentAgentDatabaseID(turn.ProjectID)
	targetParticipantID, targetParticipantIDValid := currentAgentDatabaseID(turn.TargetParticipantID)
	if !projectIDValid || !targetParticipantIDValid {
		return executionapp.ErrInvalidAdmission
	}
	var applicationKey objectids.ApplicationID
	var versionKey objectids.ApplicationVersionID
	if turn.Kind == agentexecutionapp.CurrentRegenerationApplication {
		var applicationKeyValid, versionKeyValid bool
		applicationKey, applicationKeyValid = currentAgentDatabaseID(turn.ApplicationID)
		versionKey, versionKeyValid = currentAgentDatabaseID(turn.ApplicationVersionID)
		if !applicationKeyValid || !versionKeyValid {
			return executionapp.ErrInvalidAdmission
		}
	}
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.ResumeCurrentAgentAuthorization(
		ctx,
		sqlcgen.ResumeCurrentAgentAuthorizationParams{
			ActorUserID: objectids.PG(turn.ActorUserID), TargetParticipantID: objectids.PG(targetParticipantID),
			ConversationID: conversationUUID, QuestionID: questionID,
			ResponseMessageID: responseMessageID, ContinuationKind: string(turn.Kind),
			ApplicationID: applicationKey, ApplicationVersionID: versionKey,
			ExecutionGeneration: turn.ExecutionGeneration, ThreadID: turn.ThreadID,
			HitlDecisions: []byte(turn.HITLDecisions),
			ExecutionID:   executionID, ProjectID: objectids.PG(projectID),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ErrCurrentAgentAuthorizationAlreadyResolved
	}
	if err != nil {
		return fmt.Errorf("resume current agent authorization: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return errors.New("current agent authorization continuation returned an invalid response binding")
	}
	return nil
}

func insertCurrentApplicationTurn(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentApplicationTurn,
	catalogueProjectID objectids.ProjectID,
) error {
	if !catalogueProjectID.Valid() {
		return executionapp.ErrInvalidAdmission
	}
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionItemID, err := currentPGUUID(turn.QuestionItemID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	targetParticipantID, ok := currentAgentDatabaseID(turn.TargetParticipantID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	applicationVersionID, ok := currentAgentDatabaseID(turn.ApplicationVersionID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	applicationID, ok := currentAgentDatabaseID(turn.ApplicationID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	projectID, ok := currentAgentDatabaseID(turn.ProjectID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	floor, ok := currentTurnFloorParams(turn)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.InsertCurrentApplicationTurn(
		ctx,
		sqlcgen.InsertCurrentApplicationTurnParams{
			QuestionAuthorParticipantID: objectids.PGOpt(floor.authorParticipant),
			ReplyToQuestionID:           floor.replyTo,
			QuestionAddressedTo:         objectids.PGs(floor.addressedTo),
			QuestionVisibility:          floor.visibility,
			QuestionCause:               floor.cause,
			ActorUserID:                 objectids.PG(turn.ActorUserID),
			TargetParticipantID:         objectids.PG(targetParticipantID),
			ApplicationVersionID:        applicationVersionID,
			ApplicationID:               applicationID,
			ConversationID:              conversationUUID,
			ProjectID:                   objectids.PG(projectID),
			QuestionID:                  questionID,
			QuestionMeta:                append([]byte(nil), turn.QuestionMeta...),
			QuestionItemID:              questionItemID,
			UserInput:                   turn.UserInput,
			ResponseMessageID:           responseMessageID,
			ExecutionID:                 executionID,
			ExecutionGeneration:         turn.QuestionID,
			CatalogueProjectID:          objectids.PG(catalogueProjectID),
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalTurnNotStored)
	}
	if err != nil {
		return fmt.Errorf("insert current agent chat turn: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return errors.New("current agent chat turn returned an invalid response binding")
	}
	return insertCurrentTurnAttachments(ctx, queries, objectids.FromPGOpt[objectids.MessageID](row.QuestionMessageGroupID), turn.Attachments)
}

// currentTurnFloorParams are the turn-taking question parameters of a turn
// (ADR-0050 decisions 7c and 7d): nils and an empty list for an ordinary
// turn, which writes its question as before.
type currentTurnFloor struct {
	authorParticipant *objectids.ParticipantID
	replyTo           pgtype.UUID
	addressedTo       []objectids.ParticipantID
	visibility        *string
	cause             *string
}

func currentTurnFloorParams(turn agentexecutionapp.CurrentApplicationTurn) (currentTurnFloor, bool) {
	floor := currentTurnFloor{addressedTo: make([]objectids.ParticipantID, 0, len(turn.QuestionAddressedTo))}
	if turn.QuestionAuthorParticipantID.Valid() {
		author, ok := currentAgentDatabaseID(turn.QuestionAuthorParticipantID)
		if !ok {
			return currentTurnFloor{}, false
		}
		floor.authorParticipant = &author
	}
	if turn.ReplyToQuestionID != "" {
		replyTo, err := currentPGUUID(turn.ReplyToQuestionID)
		if err != nil {
			return currentTurnFloor{}, false
		}
		floor.replyTo = replyTo
	}
	for _, id := range turn.QuestionAddressedTo {
		narrowed, ok := currentAgentDatabaseID(id)
		if !ok {
			return currentTurnFloor{}, false
		}
		floor.addressedTo = append(floor.addressedTo, narrowed)
	}
	if turn.QuestionVisibility != "" {
		visibility := turn.QuestionVisibility
		floor.visibility = &visibility
	}
	if turn.QuestionCause != "" {
		cause := turn.QuestionCause
		floor.cause = &cause
	}
	return floor, true
}

func insertCurrentAdhocTurn(
	ctx context.Context,
	queries *sqlcgen.Queries,
	executionID string,
	turn agentexecutionapp.CurrentAdhocTurn,
) error {
	conversationUUID, err := currentConversationID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionID, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	questionItemID, err := currentPGUUID(turn.QuestionItemID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	responseMessageID, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	adhocTargetParticipantID, ok := currentAgentDatabaseID(turn.TargetParticipantID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	adhocProjectID, ok := currentAgentDatabaseID(turn.ProjectID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.InsertCurrentAdhocTurn(
		ctx,
		sqlcgen.InsertCurrentAdhocTurnParams{
			ActorUserID: objectids.PG(turn.ActorUserID), TargetParticipantID: objectids.PG(adhocTargetParticipantID),
			ConversationID: conversationUUID, ProjectID: objectids.PG(adhocProjectID),
			QuestionID: questionID, QuestionMeta: append([]byte(nil), turn.QuestionMeta...),
			QuestionItemID: questionItemID, UserInput: turn.UserInput,
			ResponseMessageID: responseMessageID, ExecutionGeneration: turn.QuestionID,
			ExecutionID: executionID,
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalTurnNotStored)
	}
	if err != nil {
		return fmt.Errorf("insert current ad-hoc agent chat turn: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != responseMessageID {
		return errors.New("current ad-hoc agent chat turn returned an invalid response binding")
	}
	return insertCurrentTurnAttachments(ctx, queries, objectids.FromPGOpt[objectids.MessageID](row.QuestionMessageGroupID), turn.Attachments)
}

// insertCurrentTurnAttachments writes the turn's uploaded files as
// `attachment_message` items on the QUESTION group, in the SAME transaction
// that just created that group (#606 part 2).
//
// WHY THE QUESTION GROUP, AND WHY HERE. The legacy runtime attaches them to the
// user's message (rpc/chat_all.py:285-320), which is what makes the transcript
// render the file under the message the user sent it with; hanging them off the
// streaming response group instead would attribute the user's upload to the
// agent. And the admission transaction is the only place in this service where
// a message group is created at all — the worker writes no chat rows — so
// doing it anywhere else would mean a second transaction that can fail after
// the turn is already admitted, leaving an admitted turn whose attachments
// silently vanished.
//
// questionMessageGroupID comes back from the turn's own INSERT (its
// response_group's reply_to_id, which IS the question group) rather than from a
// follow-up SELECT on the question uuid: re-reading would be a second round
// trip for an id the statement already produced, and would read through the
// same uncommitted state anyway.
//
// order_index starts at 1: the question's text item holds 0
// (InsertCurrentApplicationTurn/InsertCurrentAdhocTurn write it there), and
// the legacy runtime enumerates its attachments from 1 for exactly that reason
// (rpc/chat_all.py:303).
func insertCurrentTurnAttachments(
	ctx context.Context,
	queries *sqlcgen.Queries,
	questionMessageGroupID *objectids.MessageID,
	attachments []agentexecutionapp.CurrentTurnAttachment,
) error {
	if len(attachments) == 0 {
		return nil
	}
	// A turn with attachments whose insert did not report a question group is
	// a contradiction — the response group is created with reply_to_id set
	// from the question group in the same statement — and must not degrade to
	// "write no attachments", which is indistinguishable from a turn that had
	// none. Fail the admission instead.
	if questionMessageGroupID == nil || questionMessageGroupID.IsZero() {
		return errors.New("current agent chat turn returned no question message group for its attachments")
	}
	for index, attachment := range attachments {
		itemID, err := currentPGUUID(attachment.ItemID)
		if err != nil {
			return executionapp.ErrInvalidAdmission
		}
		if err := queries.InsertCurrentAgentAttachmentItem(
			ctx,
			sqlcgen.InsertCurrentAgentAttachmentItemParams{
				ItemID:         itemID,
				OrderIndex:     int32(index) + 1,
				MessageGroupID: objectids.PG(*questionMessageGroupID),
				Name:           attachment.Name,
				Bucket:         attachment.Bucket,
				AttachmentType: attachment.AttachmentType,
				Content:        append([]byte(nil), attachment.Content...),
			},
		); err != nil {
			return fmt.Errorf("insert current agent chat attachment item: %w", err)
		}
	}
	return nil
}

// AgentAdmissionReplays reads committed agent admissions by idempotency key
// (agentexecution.AgentAdmissionReplays): the same lookup AdmitAgentExecution
// replays with.
type AgentAdmissionReplays struct {
	pool *pgxpool.Pool
}

// NewAgentAdmissionReplays builds the reader over pool.
func NewAgentAdmissionReplays(pool *pgxpool.Pool) *AgentAdmissionReplays {
	return &AgentAdmissionReplays{pool: pool}
}

// AgentAdmissionReplay answers the committed admission of scope and key.
func (r *AgentAdmissionReplays) AgentAdmissionReplay(ctx context.Context, scope, key string) (executionapp.AdmissionOutcome, runtimedomain.Digest, bool, error) {
	outcome, digest, err := loadAgentAdmission(ctx, sqlcgen.New(r.pool), scope, key)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{}, false, nil
	case err != nil:
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{}, false, err
	}
	return outcome, digest, true, nil
}

func resourceProjectIDUnchecked(value string) objectids.ProjectID {
	projectID, _ := objectids.ParseProjectID(value)
	return projectID
}

func loadAgentAdmission(
	ctx context.Context,
	queries *sqlcgen.Queries,
	scope,
	key string,
) (executionapp.AdmissionOutcome, runtimedomain.Digest, error) {
	row, err := queries.GetAgentExecutionAdmissionByIdempotency(
		ctx,
		sqlcgen.GetAgentExecutionAdmissionByIdempotencyParams{
			IdempotencyScope: scope,
			IdempotencyKey:   key,
		},
	)
	if err != nil {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{}, err
	}
	digest, err := storedDigest(row.RequestDigest)
	if err != nil {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{}, fmt.Errorf(
			"invalid stored agent request digest: %w",
			err,
		)
	}
	if row.Generation <= 0 || !row.AdmittedAt.Valid || !row.Deadline.Valid ||
		row.AdmittedAt.Time.IsZero() || !row.Deadline.Time.After(row.AdmittedAt.Time) {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{},
			errors.New("stored agent admission is invalid")
	}
	return executionapp.AdmissionOutcome{
		ExecutionID: row.ExecutionID,
		CommandID:   row.CommandID,
		Created:     false,
		AdmittedAt:  row.AdmittedAt.Time.UTC(),
		Deadline:    row.Deadline.Time.UTC(),
	}, digest, nil
}

func boundedAgentAdmissionStrings(admission agentexecutionapp.Admission) bool {
	record := admission.Record
	binding := admission.Binding
	values := []string{
		record.IdempotencyScope,
		record.IdempotencyKey,
		record.InputBundle.ID,
		record.InputBundle.Version,
		record.InputBundle.MediaType,
		record.Job.ID,
		record.Job.CommandID,
		record.Job.TenantID,
		record.Job.ResourceProjectID,
		record.Job.ProjectionProjectID,
		record.Job.ActorID,
		record.Job.CapabilityID,
		record.Outbox.ID,
		binding.RequestEntryID,
		binding.ClientStreamID,
		binding.ClientMessageID,
		binding.ClientExecutionGeneration,
		binding.SIOEvent,
	}
	for _, entry := range record.InputBundle.Entries {
		values = append(
			values,
			entry.ID,
			entry.Version,
			entry.SemanticRole,
			entry.ContentID,
			entry.MediaType,
			entry.Classification,
			entry.RequiredGrantAudience,
		)
	}
	for _, value := range values {
		if value == "" || len(value) > executiondomain.MaxIndexMetaCorrelationBytes ||
			strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}

func agentExecutionCapability(capabilityID string) bool {
	return capabilityID == executiondomain.AgentApplicationCapability ||
		capabilityID == executiondomain.AgentAdhocCapability
}

var _ agentexecutionapp.AtomicAdmissionStore = (*AgentExecutionJobsRepository)(nil)

// narrowRowID converts a domain id (int64) to the int32 the sqlc params use,
// refusing anything the target type cannot hold.
//
// Go's int64->int32 conversion is a SILENT TRUNCATION, and these ids address
// rows: 4294967300 becomes 4, so an out-of-range id would not fail — it would
// read or WRITE a different, entirely valid row. The columns are Postgres
// `integer`, so a value above MaxInt32 cannot correspond to any row and
// refusing is the only correct answer.
func resumeCurrentAgentStatic(ctx context.Context, queries *sqlcgen.Queries, executionID string, turn agentexecutionapp.CurrentContinueTurn) error {
	if turn.Validate() != nil || turn.PipelineStaticPause == nil {
		return executionapp.ErrInvalidAdmission
	}
	project, ok := currentAgentDatabaseID(turn.ProjectID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	participant, ok := currentAgentDatabaseID(turn.TargetParticipantID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	application, ok := currentAgentDatabaseID(turn.ApplicationID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	version, ok := currentAgentDatabaseID(turn.ApplicationVersionID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	conversation, err := currentPGUUID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	question, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	response, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	proof, err := json.Marshal(turn.PipelineStaticPause.Proof)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.ResumeCurrentAgentStatic(ctx, sqlcgen.ResumeCurrentAgentStaticParams{
		ActorUserID: objectids.PG(turn.ActorUserID), ProjectID: project, TargetParticipantID: objectids.PG(participant), ApplicationID: application, ApplicationVersionID: version,
		ConversationID: pgID[objectids.ConversationID](conversation), QuestionID: question, ResponseMessageID: response, ExecutionGeneration: turn.ExecutionGeneration, ThreadID: turn.ThreadID,
		StaticPauseJson: proof, InputDigest: turn.PipelineStaticPause.InputDigest, ExecutionID: executionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ErrUnsupportedCurrentAgentStart
	}
	if err != nil {
		return fmt.Errorf("resume current static continuation: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != response {
		return executionapp.ErrInvalidAdmission
	}
	return nil
}

func resumeCurrentAgentStaticTools(ctx context.Context, queries *sqlcgen.Queries, executionID string, turn agentexecutionapp.CurrentContinueTurn) error {
	if turn.Validate() != nil || turn.PipelineStaticTools == nil {
		return executionapp.ErrInvalidAdmission
	}
	project, ok := currentAgentDatabaseID(turn.ProjectID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	participant, ok := currentAgentDatabaseID(turn.TargetParticipantID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	application, ok := currentAgentDatabaseID(turn.ApplicationID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	version, ok := currentAgentDatabaseID(turn.ApplicationVersionID)
	if !ok {
		return executionapp.ErrInvalidAdmission
	}
	conversation, err := currentPGUUID(turn.ConversationUUID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	question, err := currentPGUUID(turn.QuestionID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	response, err := currentPGUUID(turn.ResponseMessageID)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	proof, err := json.Marshal(turn.PipelineStaticTools.Inventory)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	ids := make([]string, 0, len(turn.PipelineStaticTools.Selected))
	for _, decision := range turn.PipelineStaticTools.Selected {
		ids = append(ids, decision.PauseID)
	}
	selected, err := json.Marshal(ids)
	if err != nil {
		return executionapp.ErrInvalidAdmission
	}
	row, err := queries.ResumeCurrentAgentStaticTools(ctx, sqlcgen.ResumeCurrentAgentStaticToolsParams{
		ActorUserID: objectids.PG(turn.ActorUserID), ProjectID: project, TargetParticipantID: objectids.PG(participant), ApplicationID: application, ApplicationVersionID: version,
		ConversationID: pgID[objectids.ConversationID](conversation), QuestionID: question, ResponseMessageID: response, ExecutionGeneration: turn.ExecutionGeneration, ThreadID: turn.ThreadID,
		StaticToolsJson: proof, StaticPauseIds: selected, InputDigest: turn.PipelineStaticTools.InputDigest, ExecutionID: executionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ErrUnsupportedCurrentAgentStart
	}
	if err != nil {
		return fmt.Errorf("resume current static continuation: %w", err)
	}
	if !row.ResponseMessageGroupID.Valid || row.ResponseMessageID != response {
		return executionapp.ErrInvalidAdmission
	}
	return nil
}

// agentApplicationVersionID is the agent version a turn runs, which selects
// the agent identity binding in the security context; the zero id for an ad hoc turn.
func agentApplicationVersionID(admission agentexecutionapp.Admission) objectids.ApplicationVersionID {
	switch {
	case admission.CurrentTurn != nil:
		return admission.CurrentTurn.ApplicationVersionID
	case admission.CurrentRegenerateTurn != nil:
		return admission.CurrentRegenerateTurn.ApplicationVersionID
	case admission.CurrentContinueTurn != nil:
		return admission.CurrentContinueTurn.ApplicationVersionID
	case admission.CurrentIdleCompactionTurn != nil:
		// The source's version, so the idle run binds the source's agent
		// identity (ADR-0039, issue 1776).
		return admission.CurrentIdleCompactionTurn.ApplicationVersionID
	}
	return objectids.ApplicationVersionID{}
}

// agentAdmissionPin scopes an agent admission to the response message it
// produces, so a continuation (HITL, output-limit, authorization or static
// resume, or a parked fan-out's wake) of that response keeps the governed pin its run started under. A
// later turn of the same conversation writes a different response, so its
// revision never leaks into the resume of an earlier one.
func agentAdmissionPin(admission agentexecutionapp.Admission) admissionPin {
	// The same rule Submit applies to look up a governed predecessor, so the
	// mode resolution and the pin can never disagree on the scope.
	scope, continuation := agentexecutionapp.ContinuationOf(admission.CurrentTurn, admission.CurrentAdhocTurn,
		admission.CurrentRegenerateTurn, admission.CurrentContinueTurn, admission.CurrentFanoutWakeTurn,
		admission.CurrentIdleCompactionTurn)
	return admissionPin{executionID: admission.Record.Outbox.ExecutionID, continuationScope: scope, continuation: continuation}
}

func recordRootBudgetTx(
	ctx context.Context,
	tx sqlExecutor,
	admission agentexecutionapp.Admission,
	resourceProject objectids.ProjectID,
) error {
	budget := admission.RootBudget
	if budget == nil {
		return nil
	}
	if wake := admission.CurrentFanoutWakeTurn; wake != nil {
		tag, err := tx.Exec(ctx, `
WITH src AS (
    SELECT project_id, max_tokens, max_cost_micros,
           max_child_spawns, used_child_spawns, max_delegation_depth,
           hard_deadline, epoch
    FROM elitea_runtime.execution_root_budgets
    WHERE root_execution_id = COALESCE(
        (SELECT l.root_execution_id
         FROM elitea_runtime.run_chain_links AS l
         WHERE l.execution_id = $2
         LIMIT 1),
        $2
    )
      AND project_id = $3
    FOR SHARE
)
INSERT INTO elitea_runtime.execution_root_budgets (
    root_execution_id, project_id, max_tokens, max_cost_micros,
    max_child_spawns, used_child_spawns, max_delegation_depth,
    hard_deadline, epoch
)
SELECT $1, project_id, max_tokens, max_cost_micros,
       max_child_spawns, used_child_spawns, max_delegation_depth,
       hard_deadline, epoch
FROM src
ON CONFLICT (root_execution_id) DO NOTHING`,
			budget.RootExecutionID,
			wake.ParkedExecutionID,
			resourceProject,
		)
		if err != nil {
			return fmt.Errorf("carry over root budget envelope: %w", err)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM elitea_runtime.execution_root_budgets
    WHERE root_execution_id = $1 AND project_id = $2
)`, budget.RootExecutionID, resourceProject).Scan(&exists); err != nil {
				return fmt.Errorf("verify carried-over root budget envelope: %w", err)
			}
			if !exists {
				return fmt.Errorf("%w: parked orchestrator execution is missing root budget envelope", executionapp.ErrInvalidAdmission)
			}
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_root_budgets (
    root_execution_id, project_id, max_tokens, max_cost_micros,
    max_child_spawns, max_delegation_depth, hard_deadline
) VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (root_execution_id) DO NOTHING`,
		budget.RootExecutionID,
		resourceProject,
		int64(budget.MaxTokens),
		int64(budget.MaxCostMicros),
		int32(budget.MaxChildSpawns),
		int32(budget.MaxDelegationDepth),
		budget.HardDeadline.UTC(),
	); err != nil {
		return fmt.Errorf("record root budget envelope: %w", err)
	}
	return nil
}

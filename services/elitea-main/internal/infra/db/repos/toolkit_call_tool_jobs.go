package repos

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ToolkitCallToolDispatchPolicy is the same shape every other capability's
// policy has. It is an alias rather than a copy so a deployment cannot
// configure two capabilities' streams with structurally different rules.
type ToolkitCallToolDispatchPolicy = ExecutionDispatchPolicy

var ErrPendingToolkitCallToolDispatchNotFound = errors.New("pending tool-run dispatch not found")

// ToolkitCallToolJobsRepository owns toolkit admission and publication state.
// Production admission stores its signed command in the same transaction.
// The recovery publisher uses that command without a capability binding table.
type ToolkitCallToolJobsRepository struct {
	pool     *pgxpool.Pool
	policy   ToolkitCallToolDispatchPolicy
	preparer ToolkitCallToolEnvelopePreparer
}

func NewToolkitCallToolJobsRepository(
	pool *pgxpool.Pool,
	policy ToolkitCallToolDispatchPolicy,
	preparers ...ToolkitCallToolEnvelopePreparer,
) (*ToolkitCallToolJobsRepository, error) {
	if pool == nil {
		return nil, errors.New("tool-run admission database is required")
	}
	if err := policy.validate(); err != nil {
		return nil, err
	}
	if len(preparers) > 1 {
		return nil, errors.New("at most one tool-run envelope preparer is permitted")
	}
	repo := &ToolkitCallToolJobsRepository{pool: pool, policy: policy}
	if len(preparers) == 1 {
		if preparers[0] == nil {
			return nil, errors.New("tool-run envelope preparer is required")
		}
		repo.preparer = preparers[0]
	}
	return repo, nil
}

func (r *ToolkitCallToolJobsRepository) AdmitToolkitCallTool(
	ctx context.Context,
	admission toolkitcalltoolapp.Admission,
) (executionapp.AdmissionOutcome, error) {
	if err := admission.Record.Validate(); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if admission.Record.Job.CapabilityID != executiondomain.ToolkitCallToolCapability {
		return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
	}
	if err := admission.Binding.Validate(admission.Record.InputBundle); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if err := validateInputManifest(admission.Record.InputBundle); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if len(admission.Record.InputBundle.Manifest) > maxStoredInputManifestBytes ||
		len(admission.Record.InputBundle.Entries) != 3 ||
		!boundedToolRunAdmissionStrings(admission) ||
		admission.Record.Job.Generation > math.MaxInt64 ||
		admission.Record.Outbox.Generation > math.MaxInt64 {
		return executionapp.AdmissionOutcome{}, executionapp.ErrInvalidAdmission
	}
	resourceProject, err := parseProjectID(admission.Record.Job.ResourceProjectID)
	if err != nil || resourceProject > math.MaxInt32 {
		return executionapp.AdmissionOutcome{}, fmt.Errorf(
			"resource project: %w",
			errors.New("project ID must fit the current integer schema"),
		)
	}
	projectionProject, err := parseProjectID(admission.Record.Job.ProjectionProjectID)
	if err != nil || projectionProject > math.MaxInt32 {
		return executionapp.AdmissionOutcome{}, fmt.Errorf(
			"projection project: %w",
			errors.New("project ID must fit the current integer schema"),
		)
	}

	queries := sqlcgen.New(r.pool)
	existing, digest, err := loadToolRunAdmission(
		ctx, queries,
		admission.Record.IdempotencyScope, admission.Record.IdempotencyKey,
	)
	switch {
	case err == nil:
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, executionapp.ErrIdempotencyConflict
		}
		if err := verifyCodeToolkitReplay(ctx, r.pool, admission, existing.ExecutionID); err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		return existing, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return executionapp.AdmissionOutcome{}, fmt.Errorf("load tool-run idempotency binding: %w", err)
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite,
	})
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("begin tool-run admission transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	// The kill switch's fence (safety/fence.go), first.
	if err := fenceSuspendedAdmission(ctx, pgxExecutor{queryer: tx}); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	txQueries := sqlcgen.New(tx)
	if err := lockCodeToolkitParent(ctx, tx, admission); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	capabilityID := executiondomain.ToolkitCallToolCapability
	if err := txQueries.EnsureRuntimeAdmissionPolicy(ctx, sqlcgen.EnsureRuntimeAdmissionPolicyParams{
		CapabilityID:   capabilityID,
		MaxOutstanding: r.policy.MaxOutstanding,
	}); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("ensure tool-run admission policy: %w", err)
	}
	persistedMax, err := txQueries.LockRuntimeAdmissionPolicy(ctx, capabilityID)
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("lock tool-run admission policy: %w", err)
	}
	if persistedMax != r.policy.MaxOutstanding {
		return executionapp.AdmissionOutcome{}, admissionPolicyMismatchError(capabilityID, r.policy.MaxOutstanding, persistedMax)
	}

	existing, digest, err = loadToolRunAdmission(
		ctx, txQueries,
		admission.Record.IdempotencyScope, admission.Record.IdempotencyKey,
	)
	switch {
	case err == nil:
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, executionapp.ErrIdempotencyConflict
		}
		if err := verifyCodeToolkitReplay(ctx, tx, admission, existing.ExecutionID); err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return executionapp.AdmissionOutcome{}, fmt.Errorf("commit tool-run admission replay: %w", err)
		}
		committed = true
		return existing, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return executionapp.AdmissionOutcome{}, fmt.Errorf("reload tool-run idempotency binding: %w", err)
	}

	active, err := txQueries.CountActiveRuntimeExecutionsUpTo(ctx, sqlcgen.CountActiveRuntimeExecutionsUpToParams{
		CapabilityID:   capabilityID,
		MaxOutstanding: r.policy.MaxOutstanding,
	})
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("count active tool runs: %w", err)
	}
	if active >= r.policy.MaxOutstanding {
		if err := tx.Commit(ctx); err != nil {
			return executionapp.AdmissionOutcome{}, fmt.Errorf("commit tool-run capacity observation: %w", err)
		}
		committed = true
		return executionapp.AdmissionOutcome{}, &executionapp.AdmissionCapacityError{
			CapabilityID:   capabilityID,
			MaxOutstanding: r.policy.MaxOutstanding,
		}
	}

	timingRow, err := txQueries.LoadRuntimeAdmissionTiming(ctx, r.policy.DeadlineTTL.Milliseconds())
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("load tool-run admission timing: %w", err)
	}
	timing, err := decodeAdmissionTiming(timingRow, r.policy.DeadlineTTL)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if err := insertRuntimeInputBundle(
		ctx, txQueries, objectids.ProjectIDFromInt64(int64(int32(resourceProject))), admission.Record, timing.AdmittedAt,
	); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	memoryToolkits, err := callToolChildMemoryToolkits(ctx, tx, admission)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	createdID, err := txQueries.InsertToolkitCallToolJob(ctx, sqlcgen.InsertToolkitCallToolJobParams{
		ExecutionID:         admission.Record.Job.ID,
		Generation:          int64(admission.Record.Job.Generation),
		CommandID:           admission.Record.Job.CommandID,
		TenantID:            admission.Record.Job.TenantID,
		ResourceProjectID:   int32(resourceProject),
		ProjectionProjectID: int32(projectionProject),
		ActorID:             admission.Record.Job.ActorID,
		PrincipalRef:        admission.Record.Job.ActorID,
		CapabilityVersion:   r.policy.CapabilityVersion,
		InputBundleID:       admission.Record.InputBundle.ID,
		RequestDigest:       append([]byte(nil), admission.Record.RequestDigest[:]...),
		IdempotencyScope:    admission.Record.IdempotencyScope,
		IdempotencyKey:      admission.Record.IdempotencyKey,
		State:               string(admission.Record.Job.State),
		AdmittedAt:          timestamp(timing.AdmittedAt),
		// The resolved toolkit (type and id from the project's elitea_tools
		// row, never from the call's arguments) when it is a memory toolkit.
		MemoryToolkitIds:       memoryToolkits,
		AttributionExecutionID: admission.AttributionExecutionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// A concurrent admission won the unique idempotency index. Its outcome
		// is the answer, provided it hashed the same request.
		existing, digest, loadErr := loadToolRunAdmission(
			ctx, txQueries,
			admission.Record.IdempotencyScope, admission.Record.IdempotencyKey,
		)
		if loadErr != nil {
			return executionapp.AdmissionOutcome{}, fmt.Errorf("load concurrent tool-run admission: %w", loadErr)
		}
		if digest != admission.Record.RequestDigest {
			return executionapp.AdmissionOutcome{}, executionapp.ErrIdempotencyConflict
		}
		if err := verifyCodeToolkitReplay(ctx, tx, admission, existing.ExecutionID); err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		if rollbackErr := tx.Rollback(context.WithoutCancel(ctx)); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			return executionapp.AdmissionOutcome{}, fmt.Errorf("rollback concurrent tool-run admission: %w", rollbackErr)
		}
		committed = true
		return existing, nil
	}
	if err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("insert tool-run execution job: %w", err)
	}
	if createdID != admission.Record.Job.ID {
		return executionapp.AdmissionOutcome{}, errors.New("tool-run execution job insert changed identity")
	}
	// The run's toolkit type and browser session (shared 0201).
	if err := stampAdmissionSafety(ctx, pgxExecutor{queryer: tx}, admission.Record.Job.ID,
		int64(admission.Record.Job.Generation),
		admissionSafetyRecord{ToolkitTypes: toolkitAdmissionTypes(ctx)}); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	if err := bindCodeToolkitChild(ctx, tx, admission); err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	// The admitting request's trace context (ADR-0058 E8.2).
	traceparent, tracestate := outboxTraceContext(ctx)
	if err := txQueries.InsertRuntimeCommandOutbox(ctx, sqlcgen.InsertRuntimeCommandOutboxParams{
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
	}); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("insert tool-run command outbox: %w", err)
	}
	// A code-sandbox child of a governed run inherits the run's binding and
	// frozen credential references (issue 1557); a call outside any run does not.
	parentExecutionID := ""
	if admission.CodeParent != nil {
		parentExecutionID = admission.CodeParent.Admission.Job.ExecutionID
	}
	securityContext, err := admitChildExecutionProfile(ctx, tx, pgxRows(tx), r.policy.CredentialProfile,
		admissionPin{executionID: admission.Record.Outbox.ExecutionID}, recordFacts(admission.Record, timing.AdmittedAt, 0), parentExecutionID)
	if err != nil {
		return executionapp.AdmissionOutcome{}, err
	}
	// Commit command bytes with admission. A replacement process needs no caller state.
	if r.preparer != nil {
		// The command is prepared before the commit, so the worker egress
		// policy reads the input entries and security context this
		// transaction just wrote through it (a pool connection cannot see
		// them yet). A refused policy rolls the whole admission back and the
		// caller answers the refusal; nothing of the run is left behind.
		envelope, err := r.prepareAdmissionEnvelope(withWorkerEgressTx(ctx, tx), admission, timing.Deadline, securityContext)
		if err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		stored, err := txQueries.StorePreparedToolkitCallToolEnvelope(ctx, sqlcgen.StorePreparedToolkitCallToolEnvelopeParams{
			OutboxID: admission.Record.Outbox.ID, EnvelopeBytes: envelope.Bytes,
			EnvelopeDigest: envelope.Digest[:], SignatureProfile: envelope.SignatureProfile, KeyID: envelope.KeyID,
		})
		if err != nil {
			return executionapp.AdmissionOutcome{}, fmt.Errorf("store admitted tool-run envelope: %w", err)
		}
		if stored != 1 {
			return executionapp.AdmissionOutcome{}, errors.New("admitted tool-run envelope was not stored")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return executionapp.AdmissionOutcome{}, fmt.Errorf("commit tool-run admission: %w", err)
	}
	committed = true
	return executionapp.AdmissionOutcome{
		ExecutionID:     admission.Record.Job.ID,
		CommandID:       admission.Record.Job.CommandID,
		Created:         true,
		AdmittedAt:      timing.AdmittedAt,
		Deadline:        timing.Deadline,
		SecurityContext: securityContext,
	}, nil
}

func loadToolRunAdmission(
	ctx context.Context,
	queries *sqlcgen.Queries,
	scope, key string,
) (executionapp.AdmissionOutcome, runtimedomain.Digest, error) {
	row, err := queries.GetToolkitCallToolAdmissionByIdempotency(
		ctx,
		sqlcgen.GetToolkitCallToolAdmissionByIdempotencyParams{
			IdempotencyScope: scope,
			IdempotencyKey:   key,
		},
	)
	if err != nil {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{}, err
	}
	digest, err := storedDigest(row.RequestDigest)
	if err != nil {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{},
			fmt.Errorf("invalid stored tool-run request digest: %w", err)
	}
	if !row.AdmittedAt.Valid || !row.Deadline.Valid || row.AdmittedAt.Time.IsZero() ||
		!row.Deadline.Time.After(row.AdmittedAt.Time) || row.Generation <= 0 {
		return executionapp.AdmissionOutcome{}, runtimedomain.Digest{},
			errors.New("stored tool-run admission timing is invalid")
	}
	return executionapp.AdmissionOutcome{
		ExecutionID: row.ExecutionID,
		CommandID:   row.CommandID,
		Created:     false,
		AdmittedAt:  row.AdmittedAt.Time.UTC(),
		Deadline:    row.Deadline.Time.UTC(),
	}, digest, nil
}

func boundedToolRunAdmissionStrings(admission toolkitcalltoolapp.Admission) bool {
	record := admission.Record
	binding := admission.Binding
	values := []string{
		record.IdempotencyScope, record.IdempotencyKey,
		record.InputBundle.ID, record.InputBundle.Version, record.InputBundle.MediaType,
		record.Job.ID, record.Job.CommandID, record.Job.TenantID,
		record.Job.ResourceProjectID, record.Job.ProjectionProjectID,
		record.Job.ActorID, record.Job.CapabilityID, record.Outbox.ID,
		binding.ToolkitType, binding.ToolName,
		binding.SettingsEntryID, binding.ArgumentsEntryID,
	}
	for _, entry := range record.InputBundle.Entries {
		values = append(values,
			entry.ID, entry.Version, entry.SemanticRole, entry.ContentID,
			entry.MediaType, entry.Classification, entry.RequiredGrantAudience,
		)
	}
	for _, value := range values {
		if value == "" || len(value) > 256 || strings.ContainsRune(value, '\x00') {
			return false
		}
	}
	return len(binding.ToolkitVersion) <= 256 &&
		!strings.ContainsRune(binding.ToolkitVersion, '\x00')
}

var _ toolkitcalltoolapp.AtomicAdmissionStore = (*ToolkitCallToolJobsRepository)(nil)

// callToolChildMemoryToolkits is the memory toolkit a tool call is given. A
// direct call (the UI's tool test, an API call) gets its resolved toolkit when
// it is a memory toolkit. A call spawned FROM a run (a Code node's
// toolkit_call, whose toolkit id the code chose) gets it only if the PARENT
// execution was given it: a child never reaches a memory store its parent's
// run was not given. Read in the admission's transaction, after the parent is
// locked.
func callToolChildMemoryToolkits(ctx context.Context, tx pgx.Tx, admission toolkitcalltoolapp.Admission) ([]int64, error) {
	own := callToolMemoryToolkits(admission.Binding)
	if admission.CodeParent == nil || len(own) == 0 {
		return own, nil
	}
	parent := admission.CodeParent.Admission.Job
	var allowed bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM elitea_runtime.execution_jobs
    WHERE execution_id = $1 AND generation = $2 AND $3 = ANY (memory_toolkit_ids))`,
		parent.ExecutionID, int64(parent.OriginalGeneration), own[0]).Scan(&allowed); err != nil {
		return nil, fmt.Errorf("read the parent run's memory toolkits: %w", err)
	}
	if !allowed {
		return []int64{}, nil
	}
	return own, nil
}

// callToolMemoryToolkits is the memory toolkit a tool call's resolved
// toolkit names: itself when its type is `memory`, else none.
func callToolMemoryToolkits(binding executiondomain.ToolkitCallToolBinding) []int64 {
	if binding.ToolkitType == "memory" && binding.ToolkitID > 0 {
		return []int64{binding.ToolkitID.Int64()}
	}
	return []int64{}
}

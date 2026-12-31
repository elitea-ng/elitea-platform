// Package projectprovisioning creates a project and its tenant, which is the
// one capability that kept the legacy runtime on the critical path (#333). A
// deployment without it could serve the projects it already had; it could not
// take a new one.
//
// The reference is legacy/plugins/projects/utils/project_steps.py. This package
// reproduces that pipeline's SEMANTICS — the ordered steps, the per-step status
// records, the reverse-order compensation, and `create_success` as the marker
// that provisioning finished — not its transaction shape, which does not
// survive the port. See steps.go for the per-step port/drop disposition.
//
// WHY THIS IS NOT ONE TRANSACTION. migrate.Runner.ApplyTenant re-reads
// centry.project on a connection it takes from the pool itself, and opens its
// own transaction to apply the corpus. So the project row must be COMMITTED
// before the tenant corpus can be applied to it, and no single transaction can
// span both. The legacy runtime has the same shape for a different reason (it
// commits after every step), so the compensation model is a port rather than an
// invention.
//
// THE INVARIANT THAT MATTERS. `create_success` is written TRUE only after every
// step succeeded. It is not decoration: cmd/elitea-migrate's `-all-tenants`
// preflight hard-errors when ANY project with `create_success = TRUE` has no
// `p_<id>` schema, and that error fails migration for the whole deployment, not
// for the one project. So a half-provisioned project must never carry
// `create_success = TRUE`. Every failure path in this file preserves that,
// including the path where compensation itself fails.
package projectprovisioning

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/cleanupjournal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// TenantMigrator applies the embedded tenant history to one project's schema.
// It is an interface at the consumer so that provisioning can be tested without
// the real corpus, and so this package does not depend on the migrate runner's
// concrete *pgxpool.Pool constructor.
type TenantMigrator interface {
	ApplyTenant(ctx context.Context, projectID objectids.ProjectID) error
}

// ErrNameRequired reports an empty project name. The legacy ProjectCreatePD
// declares `name: constr(min_length=1)`, so an empty name is a 400 there too.
var ErrNameRequired = errors.New("projectprovisioning: project name is required")

// ErrOwnerRequired reports a missing or non-positive owner. The legacy runtime
// takes the owner from `g.auth.id` and never from the request body; so does the
// handler.
var ErrOwnerRequired = errors.New("projectprovisioning: owner id must be positive")

// Limits carries the per-project ceilings written to centry.project_quota.
// Field for field legacy/plugins/projects/models/pd/project.py's ProjectCreatePD,
// including its defaults — see DefaultLimits.
type Limits struct {
	DataRetentionLimit     int32
	TestDurationLimit      int32
	CPULimit               int32
	MemoryLimit            int32
	VCUHardLimit           int32
	VCUSoftLimit           int32
	VCULimitTotalBlock     bool
	StorageHardLimit       int32
	StorageSoftLimit       int32
	StorageLimitTotalBlock bool
}

// DefaultLimits are ProjectCreatePD's field defaults, transcribed exactly.
// A caller that omits a limit gets the same ceiling the legacy runtime would
// have given it.
func DefaultLimits() Limits {
	return Limits{
		DataRetentionLimit:     1_000_000_000,
		TestDurationLimit:      -1,
		CPULimit:               -1,
		MemoryLimit:            -1,
		VCUHardLimit:           5000,
		VCUSoftLimit:           4700,
		VCULimitTotalBlock:     false,
		StorageHardLimit:       10,
		StorageSoftLimit:       9,
		StorageLimitTotalBlock: false,
	}
}

// Request is one project-create instruction. Name and OwnerID are mandatory.
type Request struct {
	Name string
	// Plugins is stored verbatim on centry.project.plugins. Legacy defaults it
	// to the empty list and never validates the entries.
	Plugins []string
	// OwnerID is the authenticated caller. It is never read from a request body.
	OwnerID objectids.UserID
	// AdminEmails receive membership in the new project, with AdminRoles.
	// The legacy ProjectAdmin step does exactly this and skips silently when
	// the list is empty.
	AdminEmails []string
	// AdminRoles are the project roles AdminEmails are granted. The HTTP
	// handler hardcodes {"admin"}, as the legacy AdminAPI.post does.
	AdminRoles []string
	// Hidden provisions the admin assistant's hidden project (ADR-0064 section
	// 4) and nothing else: nobody in it (no administrator, no membership for
	// the owner; the project keeps its own system identity, which every
	// project is made with), and its marker row written in the transaction
	// that inserts the project, so it is never an ordinary project, not even
	// for a moment.
	Hidden bool
	Limits Limits
}

// Result is the outcome of one Provision call. Steps and RollbackSteps carry
// one record per step ATTEMPTED, in attempt order, which is the shape
// AdminAPI.post returns.
type Result struct {
	ProjectID     objectids.ProjectID
	Steps         []StepStatus
	RollbackSteps []StepStatus
	// Pending names the cleanup steps a delete left to the journal: those that
	// ran and failed, and those its budget did not reach (every one after
	// HandOffCleanup). Empty means the cleanup is complete. Journal retries
	// finish them.
	Pending []string
}

// ArtifactBootstrapper creates and removes a project's system buckets. It is
// satisfied by internal/application/artifactbootstrap.Bootstrapper, and is
// optional: a deployment that runs no artifact store configures none.
type ArtifactBootstrapper interface {
	BootstrapProjectBuckets(ctx context.Context, projectID string) error
	TeardownProjectBuckets(ctx context.Context, projectID string) error
}

// WorkspaceStorePurger deletes the objects of a project's workspace segments,
// from the physical store each lives in, and marks their rows purged. It is
// satisfied by internal/application/workspacestore.Service, the store the
// workspace writer uses (#3853).
type WorkspaceStorePurger interface {
	PurgeProject(ctx context.Context, projectID objectids.ProjectID) error
	// PurgeOrphanedProjects purges the segments of projects that are gone and
	// whose delete is recorded as completed; it answers the projects it purged.
	PurgeOrphanedProjects(ctx context.Context, limit int) ([]objectids.ProjectID, error)
}

// ProjectContentPurger deletes the objects of a project that no bucket row names
// (icons, avatars, agent media, skill files, run evidence, code frames and
// sandbox packages), and everything else under its prefix. It is satisfied by
// storage.ProjectContentPurger.
type ProjectContentPurger interface {
	PurgeProjectContent(ctx context.Context, projectID objectids.ProjectID) error
}

// KeyShredder destroys the keys of the encryption of private files of a deleted
// project, and records it (StepKeyShred). It is satisfied by objectkeys.Shredder.
type KeyShredder interface {
	// ShredProject destroys the keys of the project, writes the record of the
	// destruction in the database and outside it, and says how many versions it
	// destroyed and how many records it wrote. It is repeatable, and it destroys
	// nothing while a project row has the id.
	ShredProject(ctx context.Context, projectID objectids.ProjectID) (destroyed, recorded int, err error)
	// FinishSettled marks the destructions whose settle time is over as finished.
	FinishSettled(ctx context.Context) (int64, error)
}

// ProjectVaultBootstrapper creates and removes a project's secrets vault. It is
// satisfied by internal/api/v2/secrets.Handler.
//
// UNLIKE ArtifactBootstrapper, THIS ONE IS REQUIRED. The artifact bootstrapper
// is optional because a deployment can genuinely run no object store; there is
// no deployment that runs no vault, because the vault tables are in the same
// database as the project row and the model catalogue reads them on every page
// that shows a model. A Provisioner built without this dependency refuses to
// provision rather than creating projects with the #373 gap in them.
type ProjectVaultBootstrapper interface {
	EnsureProjectVault(ctx context.Context, projectID string) error
	// EnsureProjectSecretsHeaderValue seals the project's `X-SECRET` value in
	// the vault EnsureProjectVault created, and reports whether it wrote one
	// (#408). It is on this interface, and not done by the provisioner, for
	// the reason the whole interface exists: one minter owns every vault
	// write, because it alone knows how the key is wrapped.
	EnsureProjectSecretsHeaderValue(ctx context.Context, projectID string) (bool, error)
	RemoveProjectVault(ctx context.Context, projectID string) error
	// RemoveProjectVaultTx is RemoveProjectVault through a transaction the
	// caller owns (no commit, no rollback): the project delete revokes the vault
	// in the transaction that removes the project row.
	RemoveProjectVaultTx(ctx context.Context, tx pgx.Tx, projectID string) error
}

// ProjectDefaultModelSeeder copies the platform default model into a new
// project's vault (#6826). It is satisfied by
// configurations.PlatformModelDefaultService.
//
// It is optional, and its failure does not fail provisioning: a project with
// no stored default reads the platform default at request time anyway (see
// internal/application/configurations/platform_default_model.go). The seed
// only makes the choice the project's own, so a later change of the platform
// default does not move it.
type ProjectDefaultModelSeeder interface {
	SeedProjectModelDefault(ctx context.Context, projectID objectids.ProjectID) error
}

// Provisioner runs the project-create pipeline.
type Provisioner struct {
	pool     *pgxpool.Pool
	migrator TenantMigrator
	buckets  ArtifactBootstrapper
	vault    ProjectVaultBootstrapper
	// workspace purges the project's workspace segments on delete; nil where
	// no workspace store is composed (cleanupWorkspaceStore).
	workspace WorkspaceStorePurger
	// content purges what no bucket row names on delete (StepProjectContent);
	// nil where no object store is composed.
	content ProjectContentPurger
	// shredder destroys the project keys as the last step of a delete that
	// recorded keys (StepKeyShred); nil where no keys can exist.
	shredder KeyShredder
	// commit ends the deciding transaction of a delete. Nil is tx.Commit; a test
	// replaces it to simulate a commit that reports an error.
	commit        func(context.Context, pgx.Tx) error
	defaultModels ProjectDefaultModelSeeder
	logger        *slog.Logger
	// applications are the engines a delete removes the project's data from
	// (a DeepWiki wiki index, an Inventory graph), one journal step each. See
	// application_data.go. Empty where none is wired.
	applications []applicationCleanup
	// vectorCleanupAbandoned: the operator declared the vector store abandoned
	// (WithVectorCleanupAbandoned, ELITEA_VECTOR_CLEANUP_ABANDON=true); a
	// pending vector step on a replica without a vector remover is closed as
	// abandoned rather than left pending (application_data.go).
	vectorCleanupAbandoned bool
	// legacyVectorDatabases drops a deleted project's legacy PgVector database
	// and role (WithLegacyVectorDatabases); legacyVectorDatabasesRetired is the
	// operator's statement that their server is gone. See
	// legacy_vector_database.go.
	legacyVectorDatabases        LegacyVectorDatabases
	legacyVectorDatabasesRetired bool

	// lifecycle is the context whose end means the process is shutting down.
	// The detached cleanup runs of a delete derive from it, so a shutdown
	// reaches them and a client that hangs up does not. Never nil (New).
	lifecycle context.Context
	// inflight counts the detached cleanup runs (WaitForCleanups).
	inflight sync.WaitGroup
	// decisionLockTimeout and decisionStatementTimeout bound the deciding
	// transaction of a delete.
	decisionLockTimeout      time.Duration
	decisionStatementTimeout time.Duration

	// credentialChanges announces the removed vault of a deleted project to
	// the LLM gateway's credential cache (WithCredentialChanges). Nil
	// announces nothing.
	credentialChanges credentialchange.Notifier

	// tenantOwner is the narrow owner seam (issue 2965): the pool and the
	// migrator that run the tenant DDL (create_tenant_schema, the tenant
	// corpus, DROP SCHEMA) as the database owner role, while every other
	// statement runs on pool as the app role. Nil keeps the single-role
	// behaviour: the DDL runs on pool. See tenant_owner.go.
	tenantOwner *tenantOwner
}

// Option configures a Provisioner at construction time.
type Option func(*Provisioner)

// WithArtifactBuckets supplies the bucket bootstrapper. Without it the
// artifact_buckets step is inert — see createArtifactBuckets.
func WithArtifactBuckets(buckets ArtifactBootstrapper) Option {
	return func(p *Provisioner) { p.buckets = buckets }
}

// WithWorkspaceStore supplies the store that purges a deleted project's
// workspace segments. Without it a delete of a project that holds segment
// objects leaves the workspace_store step pending (#3853).
func WithWorkspaceStore(purger WorkspaceStorePurger) Option {
	return func(p *Provisioner) { p.workspace = purger }
}

// WithProjectContent supplies the purger of the content that has no bucket row.
// Without it a delete has no project_content step, as a deployment with no
// object store has nothing to purge.
func WithProjectContent(purger ProjectContentPurger) Option {
	return func(p *Provisioner) { p.content = purger }
}

// WithKeyShredder supplies the destroyer of the project keys. A delete that
// finds keys of the project records the step on its journal row whether or not a
// replica has this; a replica without it leaves the step pending, so the row
// cannot complete over a key.
func WithKeyShredder(shredder KeyShredder) Option {
	return func(p *Provisioner) { p.shredder = shredder }
}

// WithProjectVault supplies the secrets-vault bootstrapper (#373). It is an
// Option for symmetry with the rest of this constructor, not because it is
// optional: Provision refuses to run without it. See ProjectVaultBootstrapper.
func WithProjectVault(vault ProjectVaultBootstrapper) Option {
	return func(p *Provisioner) { p.vault = vault }
}

// WithCredentialChanges announces, after a project delete commits, that the
// project's vault and credential rows are gone (issue #3515), so the LLM
// gateway drops the secrets it cached for them. nil announces nothing.
func WithCredentialChanges(n credentialchange.Notifier) Option {
	return func(p *Provisioner) { p.credentialChanges = n }
}

// WithDefaultModelSeeder supplies the platform default model seed (#6826).
// Without it a new project stores no default and reads the platform default at
// request time. A typed nil is treated as absent (#377): a composition root
// that assigns a nil concrete pointer into the interface hands over a value
// that passes every `!= nil` check and then fails on a nil receiver.
func WithDefaultModelSeeder(seeder ProjectDefaultModelSeeder) Option {
	return func(p *Provisioner) {
		if seeder == nil || cleanupjournal.IsNilPointer(seeder) {
			return
		}
		p.defaultModels = seeder
	}
}

func New(pool *pgxpool.Pool, migrator TenantMigrator, logger *slog.Logger, options ...Option) *Provisioner {
	if logger == nil {
		logger = slog.Default()
	}
	provisioner := &Provisioner{
		pool: pool, migrator: migrator, logger: logger,
		lifecycle:                context.Background(),
		decisionLockTimeout:      DefaultDecisionLockTimeout,
		decisionStatementTimeout: DefaultDecisionStatementTimeout,
	}
	for _, option := range options {
		option(provisioner)
	}
	return provisioner
}

// WithLifecycleContext sets the context whose cancellation means the process is
// shutting down. A delete's cleanup run continues after the request that started
// it has answered, so it is bound to this context and not to the request's: on
// shutdown the run stops, releases its journal lease without counting an attempt,
// and the journal row stays open for the next process. Without it the runs are
// never cancelled by shutdown.
func WithLifecycleContext(ctx context.Context) Option {
	return func(p *Provisioner) {
		if ctx != nil {
			p.lifecycle = ctx
		}
	}
}

// WithDecisionTimeouts sets the lock_timeout and statement_timeout of a delete's
// deciding transaction. Zero keeps the default for that value.
func WithDecisionTimeouts(lock, statement time.Duration) Option {
	return func(p *Provisioner) {
		if lock > 0 {
			p.decisionLockTimeout = lock
		}
		if statement > 0 {
			p.decisionStatementTimeout = statement
		}
	}
}

// WaitForCleanups blocks until every detached cleanup run has ended, or ctx
// does. A process that wants its in-flight deletes to record their state before
// it exits cancels the lifecycle context and then waits here.
func (p *Provisioner) WaitForCleanups(ctx context.Context) error {
	finished := make(chan struct{})
	go func() {
		p.inflight.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Provision creates the project row, its tenant schema, its tenant migration
// state and its RBAC rows, then marks it created.
//
// On any step failure it compensates every ATTEMPTED step in reverse — the one
// that failed included, because a step can fail halfway through its own work —
// and returns the error together with both status lists, so the caller can
// report what was attempted and what was undone. That is the information
// AdminAPI.post's 400 branch carries.
func (p *Provisioner) Provision(ctx context.Context, request Request) (Result, error) {
	if strings.TrimSpace(request.Name) == "" {
		return Result{}, ErrNameRequired
	}
	if !request.OwnerID.Valid() {
		return Result{}, ErrOwnerRequired
	}
	// The vault is checked here beside the pool and the migrator, and for the
	// same reason: a project provisioned without one is not a project with a
	// missing extra, it is a project whose owner cannot pick a model (#373).
	// Failing before the first insert is the only failure that leaves nothing
	// behind.
	if p.pool == nil || p.migrator == nil || p.vault == nil {
		return Result{}, errors.New("projectprovisioning: provisioner is not configured")
	}

	state := &provisionState{request: request}
	result := Result{}
	started := time.Now()
	stepTimes := make([]any, 0, len(createSteps()))

	for _, step := range createSteps() {
		status := StepStatus{Step: step.name, Initialized: true}
		stepStarted := time.Now()
		err := step.create(ctx, p, state)
		stepTimes = append(stepTimes, slog.Int64(step.name, time.Since(stepStarted).Milliseconds()))
		if err != nil {
			status.setFailed(safeStepMessage(step.name))
			result.Steps = append(result.Steps, status)
			result.ProjectID = state.projectID
			p.logger.ErrorContext(ctx, "project provisioning step failed",
				"step", step.name, "project_id", state.projectID, "err", err)

			result.RollbackSteps = p.compensate(ctx, state, result.Steps)
			return result, fmt.Errorf("projectprovisioning: step %s: %w", step.name, err)
		}
		status.setOK()
		result.Steps = append(result.Steps, status)
	}

	// The completion marker, written last and on its own. The legacy runtime
	// sets create_success outside the step list too, for the same reason: it is
	// not a provisioning action, it is the assertion that provisioning
	// finished.
	//
	// If this write fails the tenant is fully built but unmarked, and every
	// reader that filters on create_success would ignore it — a project that
	// exists and is invisible. Compensating is the honest outcome.
	if err := p.markCreated(ctx, state.projectID); err != nil {
		p.logger.ErrorContext(ctx, "project provisioning could not be marked complete",
			"project_id", state.projectID, "err", err)
		result.ProjectID = state.projectID
		result.RollbackSteps = p.compensate(ctx, state, result.Steps)
		return result, fmt.Errorf("projectprovisioning: mark created: %w", err)
	}

	result.ProjectID = state.projectID
	// One line per created project, with the time of each step, so that an
	// operator who sees slow first sign-ins can tell which step takes it.
	p.logger.InfoContext(ctx, "project provisioned",
		"project_id", state.projectID,
		"elapsed_ms", time.Since(started).Milliseconds(),
		slog.Group("step_ms", stepTimes...))
	return result, nil
}

// markCreated flips create_success once every step has succeeded.
func (p *Provisioner) markCreated(ctx context.Context, projectID objectids.ProjectID) error {
	tag, err := p.pool.Exec(ctx,
		`UPDATE centry.project SET create_success = true WHERE id = $1`, projectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("project %s disappeared during provisioning", projectID)
	}
	return nil
}

// compensate undoes the steps that ran, in reverse order.
//
// EVERY ATTEMPTED STEP IS COMPENSATED, including the one that failed. This is
// not defensive padding — it is the difference between a clean rollback and a
// surviving tenant. project_schema creates the schema and THEN applies the
// corpus; when the corpus fails, the schema is already there while the step
// reports failure. Compensating only the steps that reported success left that
// schema behind, which the integration test caught. The legacy runtime appends
// each step to its progress list BEFORE calling create for the same reason, so
// this matches the reference as well as being correct. Every remove is written
// to tolerate a step that never ran.
//
// Unlike the legacy rollback loop — which has no per-step try/except, so the
// first undo that raises aborts every remaining undo and discards the progress
// report — every compensation here is isolated. One failing undo cannot strand
// the rest.
//
// THE SCHEMA DROP IS THE EXCEPTION, AND IT RUNS LAST (#374). Reverse order puts
// project_schema before project_model, so the schema went first and the row
// went second. A row delete that then failed left a project row whose schema is
// gone — the one state cmd/elitea-migrate's preflight refuses to run against,
// and that refusal stops migration for EVERY tenant in the deployment. So
// project_schema is lifted out of the loop and runs after it, and it runs only
// when the project row is proved gone. See removeTenantSchemaWhenTheRowIsGone.
//
// The remaining order is unchanged: every other undo runs in reverse, and the
// last of them removes the project row.
func (p *Provisioner) compensate(ctx context.Context, state *provisionState, attempted []StepStatus) []StepStatus {
	// Compensation must still run when the request context is already done —
	// otherwise a client disconnect during provisioning leaves the tenant
	// half-created. WithoutCancel keeps the deadline off but the values on.
	ctx = context.WithoutCancel(ctx)

	touched := make(map[string]struct{}, len(attempted))
	for _, status := range attempted {
		touched[status.Step] = struct{}{}
	}

	steps := createSteps()
	rollback := make([]StepStatus, 0, len(steps))
	var schemaStep *step
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		if _, ok := touched[step.name]; !ok {
			continue
		}
		if step.name == StepProjectSchema {
			schemaStep = &steps[i]
			continue
		}
		status := StepStatus{Step: step.name, Initialized: true}
		if err := step.remove(ctx, p, state); err != nil {
			status.setFailed(safeStepMessage(step.name))
			p.logger.ErrorContext(ctx, "project provisioning compensation failed",
				"step", step.name, "project_id", state.projectID, "err", err)
		} else {
			status.setOK()
		}
		rollback = append(rollback, status)
	}
	if schemaStep != nil {
		rollback = append(rollback, p.removeTenantSchemaWhenTheRowIsGone(ctx, state, *schemaStep))
	}
	return rollback
}

// removeTenantSchemaWhenTheRowIsGone drops the tenant schema, but only after it
// proves that no centry.project row names it.
//
// The tenant data is the part that cannot be rebuilt. So the schema is the LAST
// thing the delete removes, and it is held back on any doubt: a project row
// that is still there, and a read that cannot say whether it is still there,
// both keep the schema. The step is then reported as not run, the caller learns
// which step was held back, and the delete converges on a retry.
//
// Holding the schema back is always the recoverable choice. A project row with
// its schema is a usable project. A project row without its schema stops
// cmd/elitea-migrate for the whole deployment.
func (p *Provisioner) removeTenantSchemaWhenTheRowIsGone(
	ctx context.Context, state *provisionState, schemaStep step,
) StepStatus {
	status := StepStatus{Step: schemaStep.name, Initialized: true}
	if !state.projectID.IsZero() {
		var survived bool
		if err := p.pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, state.projectID,
		).Scan(&survived); err != nil {
			status.setFailed(heldBackStepMessage(schemaStep.name))
			p.logger.ErrorContext(ctx, "tenant schema kept because the project row could not be read",
				"step", schemaStep.name, "project_id", state.projectID, "err", err)
			return status
		}
		if survived {
			status.setFailed(heldBackStepMessage(schemaStep.name))
			p.logger.ErrorContext(ctx, "tenant schema kept because the project row is still there",
				"step", schemaStep.name, "project_id", state.projectID)
			return status
		}
	}
	if err := schemaStep.remove(ctx, p, state); err != nil {
		status.setFailed(safeStepMessage(schemaStep.name))
		p.logger.ErrorContext(ctx, "project provisioning compensation failed",
			"step", schemaStep.name, "project_id", state.projectID, "err", err)
		return status
	}
	// The schema is gone: the journal row of the rollback (removeProjectModel)
	// has nothing left to do. A failure to remove it leaves the row, which the
	// reconciler completes.
	if !state.projectID.IsZero() {
		if _, err := p.pool.Exec(ctx,
			`DELETE FROM centry.project_deletions WHERE project_id = $1 AND completed_at IS NULL`, state.projectID,
		); err != nil {
			p.logger.WarnContext(ctx, "the cleanup journal row of a rolled back project was kept",
				"project_id", state.projectID, "err", err)
		}
	}
	status.setOK()
	return status
}

// provisionState carries values between steps. It replaces the legacy mutable
// `context` kwargs bag, which is the source of two defects this port does not
// reproduce: a step that returns a scalar instead of a dict silently fails to
// populate the next step's argument, and a compensation invoked before its
// step ran raises TypeError on the missing key.
type provisionState struct {
	request      Request
	projectID    objectids.ProjectID
	systemUserID objectids.UserID
}

// projectIDString is the canonical project GUID text, for the interfaces that take one.
func (s *provisionState) projectIDString() string {
	return s.projectID.String()
}

// tenantSchema is the tenant schema name for the project being provisioned.
// The DDL path still quotes it.
func (s *provisionState) tenantSchema() (string, error) {
	return tenantschema.Name(s.projectID.String())
}

// safeStepMessage is what the caller is told about a failed step.
//
// The legacy runtime puts `str(exception)` in the status `msg`, which crosses a
// trust boundary with a raw database error in it. AGENTS.md forbids that, and
// the cause is logged with the project id instead. The step NAME is the part a
// caller can act on, and it is preserved exactly.
func safeStepMessage(step string) string {
	return "step " + step + " did not complete"
}

// heldBackStepMessage is what the caller is told about a step that did not run
// because running it would have made the damage worse.
//
// It is a different message from safeStepMessage on purpose. "did not complete"
// and "was not started, to keep the tenant data" call for different operator
// actions, and one message for both states would hide which one happened.
func heldBackStepMessage(step string) string {
	return "step " + step + " was not started, because the project row is still there"
}

// deleteTenantLedger removes the tenant migration ledger rows for a project
// whose schema is being dropped, on q.
//
// Without this the ledger would claim the corpus is applied to a schema that no
// longer exists. Nothing reuses a SERIAL id in practice, so this is hygiene
// rather than a correctness fix — but a ledger that describes an absent target
// is exactly the kind of stale record that makes a later diagnosis wrong.
//
// It runs on the owner pool when there is one (issue 2965): the app role may
// read the ledger and never write it, so a compromised service cannot make
// elitea-migrate re-apply or refuse a history.
func deleteTenantLedger(ctx context.Context, q *pgxpool.Pool, projectID objectids.ProjectID) error {
	// The ledger schema is created on demand by the migrate runner, so on a
	// failure before the first ApplyTenant it may not exist at all.
	var exists bool
	if err := q.QueryRow(ctx,
		`SELECT to_regclass('elitea_runtime.schema_migrations') IS NOT NULL`,
	).Scan(&exists); err != nil {
		return fmt.Errorf("resolve migration ledger: %w", err)
	}
	if !exists {
		return nil
	}
	if _, err := q.Exec(ctx, `
DELETE FROM elitea_runtime.schema_migrations
WHERE target_kind = 'tenant' AND target_id = $1`,
		projectID.String(),
	); err != nil {
		return fmt.Errorf("delete tenant ledger rows: %w", err)
	}
	return nil
}

// dropTenantSchema removes the project's tenant ledger rows, then its schema
// and everything in it, as one owner operation.
func (p *Provisioner) dropTenantSchema(ctx context.Context, projectID objectids.ProjectID) error {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return fmt.Errorf("drop tenant schema: %w", err)
	}
	statement := "DROP SCHEMA IF EXISTS " + schema + " CASCADE"
	return p.ownerDDL(ctx, projectID, OperationTenantSchemaDrop, func(pool *pgxpool.Pool) error {
		// Ledger first: if the DROP succeeds and this fails, the ledger would
		// claim a corpus is applied to a schema that no longer exists.
		if err := deleteTenantLedger(ctx, pool, projectID); err != nil {
			return err
		}
		if err := retryDeadlock(ctx, func() error {
			_, err := pool.Exec(ctx, statement)
			return err
		}); err != nil {
			return fmt.Errorf("drop tenant schema: %w", err)
		}
		return nil
	})
}

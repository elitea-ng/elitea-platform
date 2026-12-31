package projectprovisioning

// Project deletion — the symmetric half issue #333 asks for.
//
// The reference is legacy/plugins/projects/api/v2/project.py's `delete_project`,
// which walks the create steps in REVERSE calling each step's `delete`, and
// answers 200 whatever happens. This delete reuses the same `remove` functions
// the create path compensates with, but it is shaped differently (#1211):
//
//  1. ONE TRANSACTION DECIDES (decideDeletion). It locks the project row
//     FOR UPDATE, refuses while the project has work in flight, REVOKES THE
//     PROJECT'S IDENTITY (the vault, the system token and user, the project
//     roles and their memberships, the token bindings), records what is left to
//     clean up in the journal (centry.project_deletions, shared/0161), deletes
//     every row that references the project and the project row itself, and
//     commits. The credentials therefore die atomically with the row. If any of
//     it fails the project is unchanged and fully usable, and the delete answers
//     ErrProjectNotRemoved.
//  2. THE SLOW AND EXTERNAL CLEANUP RUNS FROM THE JOURNAL (runCleanup), after
//     the commit: the artifact bytes (object store), the tenant schema, a
//     legacy PgVector database where one remains (legacy_vector_database.go),
//     and the project's data in every wired application engine (DeepWiki wiki indexes,
//     Inventory graphs, elitea-vector namespaces, over gRPC;
//     application_data.go). Every step is idempotent and marks
//     itself done in the journal row. The run is DETACHED from the request: it
//     starts in a goroutine of its own, under its own deadline (cleanupTimeout)
//     and holding the row's lease, and the request waits for it only for a short
//     budget (WithCleanupBudget). When the budget runs out the request answers
//     with the steps still pending and the run goes on, so "cleanup continues in
//     the background" is true even with the reconciler off. The run is bound to
//     the process lifecycle (WithLifecycleContext), not to the request: a
//     shutdown stops it and releases the lease WITHOUT counting an attempt or
//     growing the backoff. ProjectDeletionReconciler (ClaimNextDeletion /
//     ResumeDeletion) retries whatever a run did not finish, with backoff, until
//     the journal row is complete.
//
// AN ID CAN COME BACK. A project id is normally never reused, but explicit ids
// and restored databases make it possible, and the journal is the only record of
// work still owed for an id. Two guards keep the two apart. Before EVERY
// destructive step runCleanup checks, on its own connection, that no
// centry.project row exists for the id; if one does, the journal row is closed
// as superseded (cleanup.superseded) and nothing is touched. And Provision
// refuses to create a project whose id has an incomplete journal row.
//
// LEFTOVERS WITH NO JOURNAL ROW. A project deleted by an older build, or by a
// delete that died before the journal existed, can have no row and still have its
// tenant schema or live buckets. A DELETE that finds no
// project row looks for those leftovers; if any exist and no journal row does, it
// adopts them (inserts the journal row) and cleans up as usual. Nothing left and
// no journal row is the 404.
//
// WHY THE ROW GOES FIRST. A project row that survives is a usable project, and a
// project whose row is gone can no longer get new work: execution_jobs carries
// foreign keys to centry.project(id) on both resource_project_id and
// projection_project_id, so an admission for a deleted project fails. Every
// irreversible step (the schema, the bytes, the vectors) therefore runs
// on a project that nothing can use any more, and a failure in the transaction
// that decides is a delete that did not happen. There is no in-between state for
// a resolver or a worker to see.
//
// WHY THE IDENTITY IS NOT IN THE JOURNAL. A credential that outlives the
// deleted row for the length of a retry backoff is a window in which a deleted
// project's system PAT still validates. The identity rows are plain SQL in this
// database, so they go in the deciding transaction and die with the row.
//
// THE TENANT ROWS ARE CASCADED IN THE DECISION, THE EMPTY SCHEMA LATER. The
// tenant tables carry owner_id foreign keys to centry.project(id) ON DELETE
// CASCADE (tenant 0131), so deleting the project row deletes the tenant's rows
// in the deciding transaction. That cascade takes row locks on the tenant rows
// and waits behind a session that holds one (a UI write, a late worker write)
// while this transaction holds the project row lock, so the transaction runs
// under a lock_timeout and a statement_timeout: a blocked or slow cascade fails
// the decision cleanly (ErrProjectNotRemoved), the project is unchanged and the
// delete can be retried. What stays for the journal is the schema OBJECT:
// DROP SCHEMA ... CASCADE takes an ACCESS EXCLUSIVE lock on every table in it,
// which would wait behind any session that still reads a tenant table, and the
// table files are unlinked at commit. The empty schema is not a credential:
// nothing can reach it through a deleted project, and cmd/elitea-migrate reads
// projects and not schemas, so it can never see a project row whose schema is
// missing. It stays a journal step (#374).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/cleanupjournal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ErrProjectNotFound reports a delete for a project id that has no row.
var ErrProjectNotFound = errors.New("projectprovisioning: project does not exist")

// ErrProjectNotRemoved reports a delete whose deciding transaction failed. The
// project is unchanged and fully usable: nothing was removed and no cleanup was
// recorded. A retry is safe.
var ErrProjectNotRemoved = errors.New("projectprovisioning: project was not removed")

// ErrTenantSchemaNotRemoved reports a delete that removed the project row and
// has not dropped the tenant schema yet.
//
// It is a storage leak and not a stopper: cmd/elitea-migrate reads projects and
// not schemas, so a schema with no project row does not block migration. The
// delete still reports it, because a route that answers 200 for a job it did not
// finish is the failure mode this package exists to avoid. The cleanup journal
// retries it.
var ErrTenantSchemaNotRemoved = errors.New("projectprovisioning: tenant schema was not removed")

// ErrWorkspaceNotRemoved reports a delete that removed the project and left its
// workspace segments' objects or the rows of the workspace tables behind: the
// store that holds them failed or is not configured. The segment rows are kept
// on purpose, as the artifact bucket rows are: they are the only handle on the
// bytes in a dedicated workspace bucket. The cleanup journal retries.
var ErrWorkspaceNotRemoved = errors.New("projectprovisioning: workspace store was not purged")

// ErrArtifactsNotRemoved reports a delete that removed the project and left live
// artifact buckets behind: their object purge failed, or no object store is
// configured to run it.
//
// The bucket rows are kept on purpose. They are the only handle on the bytes
// under p/<id>/, and a project id is never reused, so nothing else could find
// those bytes again. The cleanup journal retries the purge.
var ErrArtifactsNotRemoved = errors.New("projectprovisioning: artifact buckets were not purged")

// ErrProjectContentNotRemoved reports a delete that removed the project and
// left objects that no bucket row names: a bucket without a row, or a platform
// scope that carries the project in its keys. The cleanup journal retries.
var ErrProjectContentNotRemoved = errors.New("projectprovisioning: project content without a bucket row was not purged")

// ErrProjectOnHold reports a delete refused because a legal hold names the
// project (or an agent of it) and the project has keys of the encryption of
// private files: destroying them cannot be undone, and the hold exists to keep
// the evidence. Nothing changed. The error is a *ProjectHeldError, which names the
// hold.
var ErrProjectOnHold = errors.New("projectprovisioning: the project is under a legal hold; release the hold, then retry the delete")

// ProjectHeldError is ErrProjectOnHold with the hold that stopped the delete.
type ProjectHeldError struct {
	// HoldID is the id of the hold, as the retention routes show it.
	HoldID string
}

func (e *ProjectHeldError) Error() string {
	return fmt.Sprintf("%s (hold %s)", ErrProjectOnHold.Error(), e.HoldID)
}

// Is makes errors.Is(err, ErrProjectOnHold) true.
func (e *ProjectHeldError) Is(target error) bool { return target == ErrProjectOnHold }

// ErrKeysNotDestroyed reports a delete that removed the project and has not
// destroyed its keys yet: another step is not done, the keys cannot be reached,
// or the record of the destruction could not be written. The cleanup journal
// retries, and the step is the last one.
var ErrKeysNotDestroyed = errors.New("projectprovisioning: the keys of the project were not destroyed")

// ErrProjectIDInCleanup reports a Provision that drew a project id whose delete
// has not finished cleaning up. The create is refused and rolled back; the id is
// consumed and the next create draws another.
var ErrProjectIDInCleanup = errors.New("projectprovisioning: project id still has cleanup to finish")

// ErrProjectWorkActive reports a delete refused because the project still has
// work that is not terminal (#1211): an index run, an agent execution or a
// toolkit call, on either side of the job (the project whose resources it uses,
// or the project it projects into). All of it uses rows the delete removes, so deleting under running work would
// kill that work mid-write. The delete waits: stop or let the work finish, then
// retry. It is returned only by the deciding transaction, which then rolls
// back, so a refused delete leaves the project exactly as it was and the 409
// the route answers is true.
var ErrProjectWorkActive = errors.New("projectprovisioning: project has active runs; stop them or wait for them to finish, then retry the delete")

// cleanupTimeout bounds one run of a project's cleanup steps. The run is
// detached from the request (the project row is already gone, so a client that
// hangs up must not abandon the cleanup half way), so this is its deadline.
// Each journal write a run makes is on a context of its own
// (cleanupjournal.BookkeepingContext), so a run that hit its deadline still
// records what it did. leaseMargin is added to a run's bound to make its lease.
// Variables so a test can shrink them.
var (
	cleanupTimeout = 5 * time.Minute
	leaseMargin    = time.Minute
)

// cleanupLease is how long a run bounded by bound owns a journal row: the bound
// plus a margin. A run that dies leaves the lease to expire, and the reconciler
// picks the row up again after it.
func cleanupLease(bound time.Duration) time.Duration { return bound + leaseMargin }

// Defaults of the options that tune a delete (WithDecisionTimeouts).
const (
	// DefaultDecisionLockTimeout bounds a lock wait inside the deciding
	// transaction once it holds the project row (the tenant cascade).
	DefaultDecisionLockTimeout = 5 * time.Second
	// DefaultDecisionStatementTimeout bounds each statement of the deciding
	// transaction.
	DefaultDecisionStatementTimeout = 60 * time.Second
)

// The journal's retry backoff: the first failed run waits deletionRetryBase,
// each further failure doubles it, up to deletionRetryMax. Stored in the row
// (next_attempt_at), so it survives restarts and is shared by replicas.
var (
	deletionRetryBase = time.Minute
	deletionRetryMax  = time.Hour
)

// activeWorkSQL counts the project's execution_jobs in any non-terminal state,
// whatever the capability. The state list is the shared definition in
// domain/execution (execution.NonTerminalJobStateStrings; migration 0033
// carries a SQL copy of the same set), bound as one text[] parameter. QUARANTINED is terminal
// for this purpose: a quarantined job is not executing, and counting it would
// make a project with one stuck job undeletable.
//
// A job counts when the project is EITHER side of it: resource_project_id (whose
// resources the job uses) or projection_project_id (where it projects its
// results).
const activeWorkSQL = `
SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE (resource_project_id = $1 OR projection_project_id = $1)
  AND state = ANY($2::text[])`

// backupJobActiveSQL tells whether the project has a backup or restore job that
// is queued or running. to_regclass keeps the statement valid on a database
// that has not run migration 0451.
const backupJobActiveSQL = `
SELECT CASE WHEN to_regclass('centry.project_backup_jobs') IS NULL THEN false
  ELSE EXISTS (SELECT 1 FROM centry.project_backup_jobs WHERE (project_guid = $1 OR target_project_guid = $1) AND state IN ('queued', 'running')) END`

// projectKeysSQL tells whether the project has a key of the encryption of private
// files. to_regclass keeps the statement valid on a database that has not run
// migration 0439.
const projectKeysSQL = `
SELECT CASE WHEN to_regclass('elitea_storage.project_keys') IS NULL THEN false
  ELSE EXISTS (SELECT 1 FROM elitea_storage.project_keys WHERE project_guid = $1) END`

// projectHoldSQL gives the oldest active legal hold that names the project, or one
// of its agents. Null when there is none.
const projectHoldSQL = `
SELECT CASE WHEN to_regclass('elitea_runtime.legal_holds') IS NULL THEN NULL
  ELSE (SELECT id::text FROM elitea_runtime.legal_holds
         WHERE scope IN ('project', 'agent') AND released_at IS NULL AND project_guid = $1
         ORDER BY created_at, id LIMIT 1) END`

// DeprovisionOption adjusts one Deprovision call.
type DeprovisionOption func(*deprovisionConfig)

type deprovisionConfig struct {
	skipActiveWork bool
	// budget is how long the call waits for the cleanup after the decision
	// commits. Zero with handOff false means it waits for the whole run.
	budget  time.Duration
	handOff bool
}

// SkipActiveWorkCheck makes Deprovision skip the count of non-terminal work. For
// the one caller that deletes a project it knows cannot be running anything: the
// personal-project ensurer repairing a project whose creation never finished
// (create_success=false). The project's job rows are deleted with it, as for
// any delete. An explicit DELETE request never passes it.
func SkipActiveWorkCheck() DeprovisionOption {
	return func(c *deprovisionConfig) { c.skipActiveWork = true }
}

// WithCleanupBudget bounds how long Deprovision waits for the journal's cleanup
// steps after the decision commits. The run itself is not bounded by it: when the
// budget runs out Deprovision returns the steps still undone in Result.Pending
// and the run continues in the background, under its own deadline
// (cleanupTimeout). The reconciler finishes whatever that run leaves. The
// default, with no option, is to wait for the whole run.
func WithCleanupBudget(budget time.Duration) DeprovisionOption {
	return func(c *deprovisionConfig) { c.budget = budget }
}

// HandOffCleanup makes Deprovision return as soon as the decision commits. The
// cleanup run is started in the background exactly as for a budget that has
// already run out; every step is reported pending. For the login path, which
// must not wait for an object store or a vector server.
func HandOffCleanup() DeprovisionOption {
	return func(c *deprovisionConfig) { c.handOff = true }
}

// deletionCleanup is the journal record: what the deciding transaction found is
// left to clean up, and which cleanup steps are done. It is everything a later
// run needs, because by then the project row (and with it every way to
// re-derive these facts) is gone.
//
// It holds only what a step reads. The tenant schema name derives from the
// project id; the identity rows are gone with the decision; the bucket rows are
// the artifact step's own handle and it lists them itself.
//
// ROWS WRITTEN BEFORE #1359 also carry vector_database and
// quiet_drop_failures, which decoding ignores, and had_vector_store, which is
// read again: it is the evidence that puts the legacy PgVector drop
// (StepProjectPgvectorDrop, legacy_vector_database.go) on the row. A row that
// finished that step under an older build has it done and does not run it
// again.
type deletionCleanup struct {
	Done map[string]bool `json:"done"`
	// Notes holds a message per step: what a step that was marked done without
	// doing its work recorded ("gave up: ...", "skipped: ...", "engine does not
	// support deletion", "failed permanently: ..."), the engine's summary of an
	// application step that did its work ("deleted 2 graph(s)"), or what a
	// failed application step did before it failed (a partial deletion).
	Notes map[string]string `json:"notes,omitempty"`
	// Superseded is set when the journal row was closed because a project with
	// the id exists again; nothing was cleaned.
	Superseded bool `json:"superseded,omitempty"`
	// Apps names the applications whose engine holds data for the project and
	// must be asked to delete it, one journal step each (`<app>_data`), as
	// recorded by the replica that decided the delete. Every run takes its
	// application steps from here, not from the running process
	// (application_data.go).
	Apps []string `json:"apps,omitempty"`
	// ActiveRuns is how many non-terminal execution jobs the project had when
	// the delete was decided: zero unless the active-work check was skipped
	// (SkipActiveWorkCheck). DecidedAt is when. The vector step waits
	// VectorDropSettle after DecidedAt while ActiveRuns > 0: a worker that was
	// writing vectors keeps a verified claim token in elitea-vector's cache
	// for a few seconds after its job rows are gone (application_data.go).
	ActiveRuns int64     `json:"active_runs,omitempty"`
	DecidedAt  time.Time `json:"decided_at,omitempty"`
	// HadVectorStore is the evidence, read by the deciding transaction, that
	// the project has a legacy PgVector database (legacy_vector_database.go):
	// it puts the drop step on the row even where no replica can drop it, so
	// the row cannot complete over the data.
	HadVectorStore bool `json:"had_vector_store,omitempty"`
	// HadProjectKeys is the evidence, read by the deciding transaction, that the
	// project had keys of the encryption of private files (ADR-0063). It puts the
	// step key_shred on the row, as the last one: the row cannot complete over a
	// key, and a delete of a project without keys has no such step.
	HadProjectKeys bool `json:"had_project_keys,omitempty"`
}

// cleanupStep is one idempotent journal step. note is an optional message for a
// step that succeeded without doing anything ("skipped: ...").
type cleanupStep struct {
	name string
	// notDone is the sentinel a failure of the step is reported as.
	notDone error
	run     func(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, cleanup *deletionCleanup) (note string, err error)
}

// cleanupSteps is the journal's base step list, in the order a run takes it.
// The bytes go first (the bucket rows are their only handle), the tenant schema
// after.
//
// The identity steps (the vault, the system token and user, the project roles
// and the memberships that cascade from them, the token bindings) are not here:
// they ran in the deciding transaction.
//
// A run takes the provisioner's list (Provisioner.cleanupSteps), which is this
// plus, where owed, the legacy PgVector drop (legacy_vector_database.go) and
// one step per wired application (application_data.go).
func cleanupSteps() []cleanupStep {
	return []cleanupStep{
		// Before the buckets: the workspace purge names its objects by the
		// project's hidden workspace bucket, which the next step soft-deletes.
		{name: StepWorkspaceStore, notDone: ErrWorkspaceNotRemoved, run: cleanupWorkspaceStore},
		{name: StepArtifactBuckets, notDone: ErrArtifactsNotRemoved, run: cleanupArtifactBuckets},
		{name: StepProjectSchema, notDone: ErrTenantSchemaNotRemoved, run: withState(removeProjectSchema)},
	}
}

// cleanupSteps is the step list a run of a journal ROW takes: the base steps,
// the legacy PgVector drop when the row or this replica owes it
// (legacy_vector_database.go), then the data of every application the row
// recorded (#1243, #1244; application_data.go). The application steps come last so a failing engine
// never delays the schema, and so the base list's indices
// are stable for the code and tests that address them.
func (p *Provisioner) cleanupSteps(cleanup *deletionCleanup) []cleanupStep {
	steps := cleanupSteps()
	// The content that no bucket row names (#4516), where an object store is
	// composed. After the base list, so that its indices stay.
	if p.content != nil {
		steps = append(steps, projectContentStep())
	}
	if cleanup == nil {
		return steps
	}
	// The legacy PgVector drop, when the row or this replica owes it, after
	// the base steps and before the engines (legacy_vector_database.go).
	if p.legacyVectorStepOwed(cleanup) {
		steps = append(steps, legacyVectorStep())
	}
	steps = append(steps, applicationSteps(cleanup.Apps)...)
	// The destruction of the project keys is the last step, always: it waits for
	// every step before it.
	if cleanup.HadProjectKeys {
		steps = append(steps, keyShredStep())
	}
	return steps
}

// keyShredRecheck is how long the key step waits before the journal asks again
// when a step before it is not done. The other step has its own schedule; this
// one is a planned pause, no attempt is counted.
const keyShredRecheck = time.Minute

// keyShredStep destroys the keys of the project. It is the last step of the row
// and runs only when every other step of the row is done. runCleanup runs it only
// while no project row has the id, as it does every step.
func keyShredStep() cleanupStep {
	return cleanupStep{name: StepKeyShred, notDone: ErrKeysNotDestroyed, run: cleanupKeyShred}
}

func cleanupKeyShred(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, cleanup *deletionCleanup) (string, error) {
	if p.shredder == nil {
		p.logger.ErrorContext(ctx, "project delete cleanup: the journal recorded keys of the project but this replica cannot destroy them; the step waits for a replica that can",
			"project_id", projectID)
		return "", notWiredError{app: "project key"}
	}
	for _, other := range p.cleanupSteps(cleanup) {
		if other.name != StepKeyShred && !cleanup.Done[other.name] {
			return "", plannedWait{remaining: keyShredRecheck, reason: "the step " + other.name + " is not done"}
		}
	}
	destroyed, recorded, err := p.shredder.ShredProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	if destroyed == 0 && recorded == 0 {
		return "", nil
	}
	p.logger.InfoContext(ctx, "project delete: the keys of the project are destroyed",
		"project_id", projectID, "versions", destroyed, "records_written", recorded)
	return fmt.Sprintf("destroyed %d key version(s)", destroyed), nil
}

// FinishKeyShreds marks the destructions of keys whose settle time is over as
// finished: no process can hold the key in memory any more. The project delete
// reconciler calls it on every pass. It does nothing where no keys exist.
func (p *Provisioner) FinishKeyShreds(ctx context.Context) (int, error) {
	if p.shredder == nil {
		return 0, nil
	}
	finished, err := p.shredder.FinishSettled(ctx)
	return int(finished), err
}

// plannedWait is the outcome of a step that cannot run yet and says when to ask
// again: a planned pause, not a failure. The step is pending, no attempt is
// counted and no error is reported.
type plannedWait struct {
	remaining time.Duration
	reason    string
}

func (e plannedWait) Error() string { return "the step waits: " + e.reason }

// decisionSteps are the steps the deciding transaction performs, in the order
// the response reports them. They are reported OK once the decision commits.
func decisionSteps() []string {
	return []string{StepProjectSecrets, StepSystemToken, StepSystemUser, StepProjectPermissions}
}

// projectContentStep removes the objects that the bucket rows do not name: the
// buckets without a row (icons, avatars, agent media, skill files), and the
// platform scopes that carry the project in their keys (run evidence, code
// frames, sandbox packages). It lists by prefix, so it needs no row, and a
// repeat finds only what is left. Run after the artifact step; a failure stays
// pending in the journal and is retried like the others.
func projectContentStep() cleanupStep {
	return cleanupStep{name: StepProjectContent, notDone: ErrProjectContentNotRemoved, run: cleanupProjectContent}
}

func cleanupProjectContent(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, _ *deletionCleanup) (string, error) {
	if p.content == nil {
		return "skipped: no object store is composed on this replica", nil
	}
	err := p.content.PurgeProjectContent(ctx, projectID)
	var kept interface{ KeptContent() bool }
	if errors.As(err, &kept) && kept.KeptContent() {
		// Content of a run that a legal hold covers, or that an export has not
		// received, stays until the hold is released: a planned wait, not a failure.
		// The keys of the project are destroyed after it, so they stay too.
		return "", plannedWait{remaining: contentHeldRecheck, reason: "content is kept by a legal hold or a waiting export"}
	}
	return "", err
}

// contentHeldRecheck is how long the content step waits before it asks again
// while a hold or an export keeps content.
const contentHeldRecheck = time.Hour

// withState adapts a create step's remove function to a journal step.
func withState(remove func(context.Context, *Provisioner, *provisionState) error) func(context.Context, *Provisioner, objectids.ProjectID, *deletionCleanup) (string, error) {
	return func(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, _ *deletionCleanup) (string, error) {
		return "", remove(ctx, p, &provisionState{projectID: projectID})
	}
}

// cleanupArtifactBuckets purges the project's live buckets, removes the
// soft-deleted rows the purge leaves, and fails while a live bucket remains.
// The soft-deleted rows are removed even when a purge failed, so a retry only
// ever sees the buckets still to purge.
func cleanupArtifactBuckets(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, _ *deletionCleanup) (string, error) {
	purgeErr := removeArtifactBuckets(ctx, p, &provisionState{projectID: projectID})
	var present bool
	if err := p.pool.QueryRow(ctx,
		`SELECT to_regclass('elitea_storage.buckets') IS NOT NULL`).Scan(&present); err != nil {
		return "", errors.Join(purgeErr, fmt.Errorf("resolve elitea_storage.buckets: %w", err))
	}
	if present {
		if _, err := p.pool.Exec(ctx,
			`DELETE FROM elitea_storage.buckets AS b WHERE b.project_id = $1 AND b.deleted_at IS NOT NULL
  AND NOT (b.bucket_type = 'workspace'
           AND to_regclass('elitea_runtime.workspace_segments') IS NOT NULL
           AND EXISTS (SELECT 1 FROM elitea_runtime.workspace_segments AS s WHERE s.project_id = b.project_id AND s.object_deleted_at IS NULL))`, projectID); err != nil {
			return "", errors.Join(purgeErr, fmt.Errorf("delete purged bucket rows: %w", err))
		}
	}
	if purgeErr != nil {
		return "", purgeErr
	}
	live, err := p.liveBucketCount(ctx, projectID)
	if err != nil {
		return "", err
	}
	if live > 0 {
		return "", fmt.Errorf("%d live bucket(s) left to purge", live)
	}
	return "", nil
}

// workspaceTables are the project's workspace rows, children before nothing:
// none has a foreign key, and each statement takes the project id as $1. The
// segments come last, after the purge has marked every object gone.
var workspaceTables = []string{
	"elitea_runtime.workspace_change_diffs",
	"elitea_runtime.workspace_turn_changes",
	"elitea_runtime.workspace_refs",
	"elitea_runtime.workspace_handoffs",
	"elitea_runtime.workspace_segments",
}

// cleanupWorkspaceStore purges the project's workspace segments' objects
// through the store the workspace writer uses, then deletes the project's rows
// in every workspace table (#3853). The bytes go first, the rows after: a
// segment row is the only handle on an object in a dedicated bucket, so a crash
// between the two leaves rows a repeat finds, never objects nothing names. Each
// statement is scoped to the project, and a repeat of any part is a no-op.
func cleanupWorkspaceStore(ctx context.Context, p *Provisioner, projectID objectids.ProjectID, _ *deletionCleanup) (string, error) {
	return "", p.removeWorkspaceStore(ctx, projectID)
}

// removeWorkspaceStore is the step's work, repeatable at any point: the bytes,
// then the rows, then the soft-deleted workspace bucket row the purge named the
// objects by (the artifact step leaves it while segment objects remain).
func (p *Provisioner) removeWorkspaceStore(ctx context.Context, projectID objectids.ProjectID) error {
	present := map[string]bool{}
	for _, table := range workspaceTables {
		var exists bool
		if err := p.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			return fmt.Errorf("resolve %s: %w", table, err)
		}
		present[table] = exists
	}
	if present["elitea_runtime.workspace_segments"] {
		if p.workspace != nil {
			if err := p.workspace.PurgeProject(ctx, projectID); err != nil {
				return fmt.Errorf("purge workspace segments: %w", err)
			}
		} else {
			var live int64
			if err := p.pool.QueryRow(ctx,
				`SELECT count(*) FROM elitea_runtime.workspace_segments WHERE project_id = $1 AND object_deleted_at IS NULL`,
				projectID).Scan(&live); err != nil {
				return fmt.Errorf("count workspace segments: %w", err)
			}
			if live > 0 {
				return fmt.Errorf("%d workspace segment(s) hold objects and no workspace store is configured to purge them", live)
			}
		}
	}
	for _, table := range workspaceTables {
		if !present[table] {
			continue
		}
		if _, err := p.pool.Exec(ctx, `DELETE FROM `+table+` WHERE project_id = $1`, projectID); err != nil {
			return fmt.Errorf("delete rows in %s: %w", table, err)
		}
	}
	var bucketsPresent bool
	if err := p.pool.QueryRow(ctx, `SELECT to_regclass('elitea_storage.buckets') IS NOT NULL`).Scan(&bucketsPresent); err != nil {
		return fmt.Errorf("resolve elitea_storage.buckets: %w", err)
	}
	if bucketsPresent {
		if _, err := p.pool.Exec(ctx,
			`DELETE FROM elitea_storage.buckets WHERE project_id = $1 AND bucket_type = 'workspace' AND deleted_at IS NOT NULL`,
			projectID); err != nil {
			return fmt.Errorf("delete the soft-deleted workspace bucket row: %w", err)
		}
	}
	return nil
}

// ReconcileWorkspaceOrphans finishes what a delete left when the replica that
// ran it did not know the workspace step (a rolling upgrade: an older replica
// completes a journal row from its own, shorter step list, and a completed row
// is never reopened). It purges the workspace store of up to limit projects
// that have segment objects, a completed journal row and no project row, and
// answers how many it finished. It never touches a project that exists, one
// whose journal row is still open (that row's own run does the step), or one
// that is missing with no recorded delete.
func (p *Provisioner) ReconcileWorkspaceOrphans(ctx context.Context, limit int) (int, error) {
	if p.pool == nil || p.workspace == nil {
		return 0, nil
	}
	ids, err := p.workspace.PurgeOrphanedProjects(ctx, limit)
	finished := 0
	var failures []error
	if err != nil {
		failures = append(failures, err)
	}
	for _, id := range ids {
		if err := p.removeWorkspaceStore(ctx, id); err != nil {
			failures = append(failures, err)
			continue
		}
		finished++
	}
	return finished, errors.Join(failures...)
}

// failure is the joined error a failed step contributes: the sentinel a caller
// maps, and the cause.
func (step cleanupStep) failure(err error) error {
	return fmt.Errorf("%w: %w", step.notDone, err)
}

// Deprovision removes a project and everything provisioning created for it. See
// the file comment for the two phases.
//
// The answers:
//
//   - ErrProjectNotFound: no project row, no journal row for the id, and nothing
//     left over (also the loser of two concurrent deletes: it waits for the
//     winner's row lock, then finds the row gone and the journal row present).
//   - ErrProjectWorkActive: refused, nothing changed.
//   - ErrProjectNotRemoved: the deciding transaction failed (a blocked or slow
//     cascade included), nothing changed.
//   - nil: the project is gone and its identity is revoked. Result.Pending names
//     the cleanup steps still to run (all of them after HandOffCleanup, those the
//     budget did not reach otherwise); empty means every step is done. Pending
//     steps are being run in the background.
//   - otherwise: the project is gone, and the joined error names every cleanup
//     step that ran and failed (ErrArtifactsNotRemoved, ErrTenantSchemaNotRemoved,
//     or an application step's). They are in Result.Pending too, and the
//     journal retries them.
//
// A project row that is already gone but whose tenant schema or live buckets
// remain, with no journal row, is ADOPTED: a journal row is
// written for the leftovers and they are cleaned as for any delete.
//
// Result.RollbackSteps reports project_model (the deciding transaction), the
// identity steps it performed, and then every journal step.
//
// THE CONNECTIONS. The deciding transaction is one pool connection and takes no
// other while it holds the project row: everything it reads, it reads through
// the transaction. The cleanup takes one connection at a time per step. No
// session advisory lock and no dedicated connection is held, so two deletes on
// a pool of two connections cannot starve each other.
func (p *Provisioner) Deprovision(ctx context.Context, projectID objectids.ProjectID, options ...DeprovisionOption) (Result, error) {
	if !projectID.Valid() {
		return Result{}, ErrProjectNotFound
	}
	var config deprovisionConfig
	for _, option := range options {
		option(&config)
	}
	// The vault is required here for the same reason Provision requires it: a
	// delete that skipped the vault would leave rows keyed `project-<id>` with
	// no project.
	if p.pool == nil || p.vault == nil {
		return Result{}, errors.New("projectprovisioning: provisioner is not configured")
	}

	cleanup, err := p.decideDeletion(ctx, projectID, config.skipActiveWork)
	adopted := false
	if errors.Is(err, ErrProjectNotFound) {
		var adoptErr error
		cleanup, adoptErr = p.adoptLeftovers(ctx, projectID)
		switch {
		case adoptErr != nil:
			p.logger.ErrorContext(ctx, "project delete: the project row is gone and the check for its leftovers failed",
				"project_id", projectID, "err", adoptErr)
			status := StepStatus{Step: StepProjectModel, Initialized: true}
			status.setFailed(safeStepMessage(StepProjectModel))
			return Result{ProjectID: projectID, RollbackSteps: []StepStatus{status}},
				fmt.Errorf("%w: look for leftovers of project %s: %w", ErrProjectNotRemoved, projectID, adoptErr)
		case cleanup == nil:
			return Result{}, ErrProjectNotFound
		}
		adopted, err = true, nil
	}
	if err != nil {
		if errors.Is(err, ErrProjectWorkActive) || errors.Is(err, ErrProjectOnHold) {
			return Result{}, err
		}
		p.logger.ErrorContext(ctx, "project delete did not happen: the deciding transaction failed",
			"project_id", projectID, "err", err)
		status := StepStatus{Step: StepProjectModel, Initialized: true}
		status.setFailed(safeStepMessage(StepProjectModel))
		return Result{ProjectID: projectID, RollbackSteps: []StepStatus{status}}, err
	}

	decided := []StepStatus{}
	if !adopted {
		model := StepStatus{Step: StepProjectModel, Initialized: true}
		model.setOK()
		decided = append(decided, model)
		for _, name := range decisionSteps() {
			status := StepStatus{Step: name, Initialized: true}
			status.setOK()
			decided = append(decided, status)
		}
	}

	// The row is gone. The cleanup runs DETACHED from the request: a client that
	// hangs up (or a proxy timeout) must not abandon it half way, and neither
	// must the request's budget. It has a deadline of its own and holds the
	// journal row's lease meanwhile.
	// A client that hangs up does not end the wait early: the budget does (and
	// the run, which has a bound of its own), so the answer is never a guess.
	finished := p.startCleanup(projectID, cleanup)

	var (
		result     Result
		cleanupErr error
	)
	if config.handOff {
		result = p.pendingResult(projectID, cleanup, nil)
	} else {
		var expiry <-chan time.Time
		if config.budget > 0 {
			timer := time.NewTimer(config.budget)
			defer timer.Stop()
			expiry = timer.C
		}
		select {
		case outcome := <-finished:
			result, cleanupErr = outcome.result, outcome.err
		case <-expiry:
			result = p.pendingFromJournal(ctx, projectID)
		}
	}
	result.RollbackSteps = append(decided, result.RollbackSteps...)
	return result, cleanupErr
}

// cleanupOutcome is what a detached run reports to the request that started it.
type cleanupOutcome struct {
	result Result
	err    error
}

// startCleanup starts one cleanup run in a goroutine of its own and returns the
// channel its outcome arrives on (buffered: a request that stopped waiting does
// not strand the run). The run derives from the provisioner's lifecycle context,
// not from any request.
func (p *Provisioner) startCleanup(projectID objectids.ProjectID, cleanup *deletionCleanup) <-chan cleanupOutcome {
	finished := make(chan cleanupOutcome, 1)
	p.inflight.Add(1)
	go func() {
		defer p.inflight.Done()
		result, _, err := p.runCleanup(p.lifecycle, projectID, cleanup)
		finished <- cleanupOutcome{result: result, err: err}
	}()
	return finished
}

// pendingResult builds the answer for a delete whose cleanup is still running:
// the steps in done are reported OK, every other step of the row pending.
func (p *Provisioner) pendingResult(projectID objectids.ProjectID, cleanup *deletionCleanup, done map[string]bool) Result {
	result := Result{ProjectID: projectID}
	for _, step := range p.cleanupSteps(cleanup) {
		if done[step.name] {
			status := StepStatus{Step: step.name, Initialized: true}
			status.setOK()
			result.RollbackSteps = append(result.RollbackSteps, status)
			continue
		}
		result.Pending = append(result.Pending, step.name)
		result.RollbackSteps = append(result.RollbackSteps, StepStatus{Step: step.name})
	}
	return result
}

// pendingFromJournal answers a request whose budget ran out while the run goes
// on: it reads which steps the journal records as done. A row that is complete
// has nothing pending; a read that fails reports every step pending, which is
// true of anything not yet recorded.
func (p *Provisioner) pendingFromJournal(runCtx context.Context, projectID objectids.ProjectID) Result {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	var (
		encoded   []byte
		completed *time.Time
	)
	if err := p.pool.QueryRow(ctx,
		`SELECT cleanup, completed_at FROM centry.project_deletions WHERE project_id = $1`, projectID,
	).Scan(&encoded, &completed); err != nil {
		// The row cannot be read: report this replica's own step list, the
		// best approximation of what the row recorded.
		return p.pendingResult(projectID, &deletionCleanup{Apps: p.ApplicationsWired()}, nil)
	}
	var cleanup deletionCleanup
	if err := json.Unmarshal(encoded, &cleanup); err != nil {
		return p.pendingResult(projectID, &deletionCleanup{Apps: p.ApplicationsWired()}, nil)
	}
	done := cleanup.Done
	if completed != nil {
		done = map[string]bool{}
		for _, step := range p.cleanupSteps(&cleanup) {
			done[step.name] = true
		}
	}
	return p.pendingResult(projectID, &cleanup, done)
}

// decideDeletion is the one transaction that decides a delete (#1211).
//
//  1. Bound the transaction: statement_timeout from here, lock_timeout once the
//     project row is held. The cascade of step 6 can wait behind a session that
//     holds a tenant row; it must fail the decision and not hold the project row
//     lock for ever.
//  2. Lock the project row FOR UPDATE; no row is ErrProjectNotFound. A second
//     delete of the same project waits here and then finds the row gone.
//  3. Unless skipActiveWork, count the project's non-terminal execution_jobs. Any
//     is ErrProjectWorkActive: roll back, nothing has changed.
//  4. Record which application engines must be asked to delete the project's
//     data (recordCleanup).
//  5. Insert the journal row, leased to the run that follows.
//  6. Revoke the identity: the vault, the system token and user, the project
//     roles (and the memberships that cascade from them) and the token
//     bindings. They die atomically with the row.
//  7. Delete every row that references the project, and the project row (which
//     cascades through the tenant tables' owner_id foreign keys).
//  8. Commit.
//
// Any failure after step 1 is wrapped in ErrProjectNotRemoved: the transaction
// rolls back and the project is exactly as it was. A commit that returns an
// error is the one ambiguous case (the server may have committed before the
// connection broke); it is settled by asking on a fresh connection.
func (p *Provisioner) decideDeletion(ctx context.Context, projectID objectids.ProjectID, skipActiveWork bool) (*deletionCleanup, error) {
	notRemoved := func(what string, err error) error {
		return fmt.Errorf("%w: %s for project %s: %w", ErrProjectNotRemoved, what, projectID, err)
	}
	transaction, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, notRemoved("begin", err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()

	// set_config(..., true) is SET LOCAL with a bind parameter: both settings end
	// with the transaction.
	if _, err := transaction.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`,
		timeoutSetting(p.decisionStatementTimeout)); err != nil {
		return nil, notRemoved("bound statements", err)
	}

	var locked objectids.ProjectID
	switch err := transaction.QueryRow(ctx,
		`SELECT id FROM centry.project WHERE id = $1 FOR UPDATE`, projectID,
	).Scan(&locked); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrProjectNotFound
	case err != nil:
		return nil, notRemoved("lock project", err)
	}
	// After the project row lock, so a second delete that waits for the first
	// is bounded by the statement timeout and then finds the row gone, rather
	// than failing on the short lock bound.
	if _, err := transaction.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`,
		timeoutSetting(p.decisionLockTimeout)); err != nil {
		return nil, notRemoved("bound lock waits", err)
	}

	// Counted whether or not it is enforced: a skipped check records how many
	// runs the delete cut off, which the vector step reads.
	var active int64
	if err := transaction.QueryRow(ctx, activeWorkSQL, projectID, execution.NonTerminalJobStateStrings()).Scan(&active); err != nil {
		return nil, notRemoved("count active work", err)
	}
	if active > 0 && !skipActiveWork {
		p.logger.WarnContext(ctx, "project delete refused: work is active",
			"project_id", projectID, "active_runs", active)
		return nil, ErrProjectWorkActive
	}

	// A running backup or restore reads or writes the project: the delete
	// waits for it (issue 3920). The job table comes from a shared migration,
	// so a database that does not have it yet holds no job.
	var backupRunning bool
	if err := transaction.QueryRow(ctx, backupJobActiveSQL, projectID).Scan(&backupRunning); err != nil {
		return nil, notRemoved("count active backup jobs", err)
	}
	if backupRunning && !skipActiveWork {
		p.logger.WarnContext(ctx, "project delete refused: a backup or restore is active", "project_id", projectID)
		return nil, ErrProjectWorkActive
	}

	// Keys of the encryption of private files: a project that has them is not
	// deleted under a legal hold (the destruction cannot be undone, and the hold
	// exists to keep the evidence), and its row gets the last step that destroys
	// them (ADR-0063, issue 4522). A project with no keys is deleted as before.
	var hadKeys bool
	if err := transaction.QueryRow(ctx, projectKeysSQL, projectID).Scan(&hadKeys); err != nil {
		return nil, notRemoved("read the project keys", err)
	}
	if hadKeys {
		var holdID *string
		if err := transaction.QueryRow(ctx, projectHoldSQL, projectID).Scan(&holdID); err != nil {
			return nil, notRemoved("read the legal holds", err)
		}
		if holdID != nil {
			p.logger.WarnContext(ctx, "project delete refused: the project is under a legal hold",
				"project_id", projectID, "hold_id", *holdID)
			return nil, &ProjectHeldError{HoldID: *holdID}
		}
	}

	cleanup := p.recordCleanup()
	cleanup.ActiveRuns = active
	cleanup.HadProjectKeys = hadKeys
	cleanup.DecidedAt = time.Now().UTC()
	// Before the tenant rows cascade: one of the two pieces of evidence is the
	// tenant's own configuration row.
	if err := recordLegacyVectorEvidence(ctx, transaction, projectID, cleanup); err != nil {
		return nil, notRemoved("read legacy PgVector evidence", err)
	}
	encoded, err := json.Marshal(cleanup)
	if err != nil {
		return nil, notRemoved("encode cleanup", err)
	}
	// A journal row for this id that is COMPLETE belongs to an earlier project
	// that had the same id (a restored database, a test that resets the
	// sequence): reopen it. One that is INCOMPLETE would mean its cleanup is
	// still owed for a project whose row exists again; refuse rather than
	// overwrite a record of work not done (the cleanup supersedes such a row
	// itself when it finds the project).
	//
	// The lease is stamped with clock_timestamp(), not now(): now() is the
	// transaction's start, and a decision that waited on a lock would hand the
	// run a lease that already ran down. The run restamps it when it starts.
	var journaled objectids.ProjectID
	switch err := transaction.QueryRow(ctx, `
INSERT INTO centry.project_deletions (project_id, cleanup, created_at, next_attempt_at, claimed_until)
VALUES ($1, $2::jsonb, clock_timestamp(), clock_timestamp(),
        clock_timestamp() + make_interval(secs => $3::float8))
ON CONFLICT (project_id) DO UPDATE
SET cleanup = EXCLUDED.cleanup,
    created_at = EXCLUDED.created_at,
    attempts = 0,
    last_error = NULL,
    next_attempt_at = EXCLUDED.next_attempt_at,
    claimed_until = EXCLUDED.claimed_until,
    completed_at = NULL
WHERE centry.project_deletions.completed_at IS NOT NULL
RETURNING project_id`,
		projectID, string(encoded), cleanupLease(cleanupTimeout).Seconds(),
	).Scan(&journaled); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, notRemoved("write cleanup journal",
			errors.New("an incomplete cleanup journal row already exists for this project id; it must finish before the id can be deleted again"))
	case err != nil:
		return nil, notRemoved("write cleanup journal", err)
	}

	if err := p.revokeIdentity(ctx, transaction, projectID); err != nil {
		return nil, notRemoved("revoke identity", err)
	}
	if err := deleteProjectRows(ctx, transaction, projectID); err != nil {
		return nil, notRemoved("delete project rows", err)
	}
	// The change hook of the request, in this transaction: the announcement
	// of a project delete made under an elevation (ADR-0059 R2.8b, issue
	// 3087) commits with the delete, and a failed one rolls it back.
	if err := securityaudit.RunChangeHook(ctx, transaction, projectID.String()); err != nil {
		return nil, notRemoved("announce the change", err)
	}
	// Committed even if the request was cancelled meanwhile: a commit cut off by
	// the client would leave the caller unsure whether the row went.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	commit := p.commit
	if commit == nil {
		commit = func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) }
	}
	if err := commit(commitCtx, transaction); err != nil {
		// The answer to a failed commit is not the error: the server may have
		// applied the transaction before the connection failed. Ask a fresh
		// connection. Row gone and journal present is a delete that happened.
		committed, checkErr := p.deletionCommitted(ctx, projectID)
		switch {
		case checkErr != nil:
			return nil, notRemoved("commit (outcome unknown: "+checkErr.Error()+")", err)
		case !committed:
			return nil, notRemoved("commit", err)
		}
		p.logger.WarnContext(ctx, "the commit of a project delete returned an error, but the delete is in place",
			"project_id", projectID, "err", err)
	}
	// The vault and every row of the project went with the commit: the LLM
	// gateway drops what it cached for them (issue #3515).
	credentialchange.Notify(p.credentialChanges, func(n credentialchange.Notifier) {
		n.VaultChanged(context.WithoutCancel(ctx), projectID)
	})
	return cleanup, nil
}

// timeoutSetting renders a duration as a Postgres timeout setting in
// milliseconds (at least 1, since 0 would disable the bound).
func timeoutSetting(timeout time.Duration) string {
	return strconv.FormatInt(max(timeout.Milliseconds(), 1), 10) + "ms"
}

// adoptLeftovers handles a DELETE that found no project row. It looks for what a
// delete would still have to clean up for that id: the tenant schema and live
// artifact buckets. A journal row for the id (complete or not) means the delete
// already happened and the cleanup is the journal's: not adopted. With leftovers
// and no journal row it inserts one and returns the record for the cleanup run. It returns nil when there is nothing to adopt.
//
// The insert is conditional on the project row still being absent and on no
// journal row existing, so it cannot cross a concurrent Provision or delete: a
// project that appears afterwards finds the journal row incomplete and the
// cleanup supersedes it (see runCleanup).
func (p *Provisioner) adoptLeftovers(ctx context.Context, projectID objectids.ProjectID) (*deletionCleanup, error) {
	var journaled bool
	if err := p.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM centry.project_deletions WHERE project_id = $1)`, projectID,
	).Scan(&journaled); err != nil {
		return nil, fmt.Errorf("read cleanup journal: %w", err)
	}
	if journaled {
		return nil, nil
	}

	schemaName, err := tenantschema.Name(projectID.String())
	if err != nil {
		return nil, fmt.Errorf("look for the tenant schema: %w", err)
	}
	var schema bool
	if err := p.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = $1)`,
		schemaName,
	).Scan(&schema); err != nil {
		return nil, fmt.Errorf("look for the tenant schema: %w", err)
	}
	live, err := p.liveBucketCount(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !schema && live == 0 {
		return nil, nil
	}

	cleanup := &deletionCleanup{Done: map[string]bool{}, Apps: p.ApplicationsWired()}
	encoded, err := json.Marshal(cleanup)
	if err != nil {
		return nil, fmt.Errorf("encode cleanup: %w", err)
	}
	var inserted objectids.ProjectID
	switch err := p.pool.QueryRow(ctx, `
INSERT INTO centry.project_deletions (project_id, cleanup, created_at, next_attempt_at, claimed_until)
SELECT $1::uuid, $2::jsonb, clock_timestamp(), clock_timestamp(),
       clock_timestamp() + make_interval(secs => $3::float8)
WHERE NOT EXISTS (SELECT 1 FROM centry.project WHERE id = $1::uuid)
ON CONFLICT (project_id) DO NOTHING
RETURNING project_id`,
		projectID, string(encoded), cleanupLease(cleanupTimeout).Seconds(),
	).Scan(&inserted); {
	case errors.Is(err, pgx.ErrNoRows):
		// A project or a journal row appeared meanwhile: nothing to adopt.
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("adopt leftovers: %w", err)
	}
	p.logger.WarnContext(ctx, "adopted the leftovers of a project that has no row and no cleanup journal",
		"project_id", projectID, "tenant_schema", schema, "live_buckets", live)
	return cleanup, nil
}

// deletionCommitted reports, on a connection of its own, whether a delete of the
// project took effect: the project row is gone AND its journal row exists. The
// two are written in one transaction, so seeing both is seeing the commit.
func (p *Provisioner) deletionCommitted(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupjournal.BookkeepingTimeout)
	defer cancel()
	var rowExists, journalExists bool
	if err := p.pool.QueryRow(checkCtx, `
SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1),
       EXISTS (SELECT 1 FROM centry.project_deletions WHERE project_id = $1)`,
		projectID).Scan(&rowExists, &journalExists); err != nil {
		return false, err
	}
	return !rowExists && journalExists, nil
}

// revokeIdentity removes, through the deciding transaction, every credential and
// membership the project owns: the vault, the system token and user, the token
// bindings and the project roles (the assignments cascade from the role and from
// the user). They are the same functions the create path compensates with. A
// project provisioned before the system user existed has none; an absent row is
// not an error.
func (p *Provisioner) revokeIdentity(ctx context.Context, transaction pgx.Tx, projectID objectids.ProjectID) error {
	state := &provisionState{projectID: projectID}
	if err := p.vault.RemoveProjectVaultTx(ctx, transaction, state.projectIDString()); err != nil {
		return fmt.Errorf("remove project secrets vault: %w", err)
	}
	var systemUserID objectids.UserID
	switch err := transaction.QueryRow(ctx,
		`SELECT id FROM public.auth_core__user WHERE email = $1`, systemUserEmail(projectID),
	).Scan(&systemUserID); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read system user: %w", err)
	}
	if err := deleteSystemToken(ctx, transaction, systemUserID); err != nil {
		return err
	}
	if err := deleteSystemUser(ctx, transaction, systemUserID); err != nil {
		return err
	}
	return deleteProjectPermissions(ctx, transaction, projectID)
}

// recordCleanup reads, through the deciding transaction, what the cleanup
// journal has to remember: which application engines (this replica's) must be
// asked to delete its data.
func (p *Provisioner) recordCleanup() *deletionCleanup {
	return &deletionCleanup{Done: map[string]bool{}, Apps: p.ApplicationsWired()}
}

// runCleanup runs every journal step not yet done, records each one that
// succeeds, and closes the run in the journal row: attempts, last_error, the
// next retry or completed_at, and the lease released. Failures are reported per
// step and joined; none hides another. It reports whether the journal row ended
// complete.
//
// parent is the context whose end means the PROCESS is stopping (the
// provisioner's lifecycle for a delete's own run, the reconciler's context for a
// resumed one). The run's own deadline (cleanupTimeout) is derived from it, so
// the two are told apart: a step cut off by the deadline is a failure and backs
// off; one cut off by parent is an interruption, and the run releases the lease
// without counting an attempt or growing the backoff (last_error is
// "interrupted").
//
// The journal writes use a context of their own (cleanupjournal.BookkeepingContext), so a run
// whose context ended still records the steps it finished. A step not reached
// because the deadline passed is pending, not failed: it has no status of its own
// and no error, and the journal row stays open for the next run.
//
// BEFORE EVERY STEP the run checks, on its own connection, that no project row
// exists for the id. Every step destroys data keyed by the id, and an id can
// come back (explicit ids, a restored database): if a project exists, the
// journal row is closed as superseded and nothing is touched. Provision's own
// check of the journal closes the race from the other side.
func (p *Provisioner) runCleanup(parent context.Context, projectID objectids.ProjectID, cleanup *deletionCleanup) (Result, bool, error) {
	if cleanup.Done == nil {
		cleanup.Done = map[string]bool{}
	}
	ctx, cancel := context.WithTimeout(parent, cleanupTimeout)
	defer cancel()
	// The lease the decision stamped may have run down while that transaction
	// waited on a lock; the run owns the row for its full bound from here.
	p.restampLease(ctx, projectID)

	result := Result{ProjectID: projectID}
	var (
		failures    []error
		interrupted bool
		// close is what the run leaves for the journal row: which steps failed
		// (an attempt, named in last_error), which merely wait (a planned
		// pause, neither), and the schedule each asks for.
		closing runClose
	)
	for _, step := range p.cleanupSteps(cleanup) {
		status := StepStatus{Step: step.name, Initialized: true}
		if cleanup.Done[step.name] {
			status.setOK()
			result.RollbackSteps = append(result.RollbackSteps, status)
			continue
		}
		if parent.Err() != nil {
			interrupted = true
			result.RollbackSteps = append(result.RollbackSteps, StepStatus{Step: step.name})
			result.Pending = append(result.Pending, step.name)
			continue
		}
		if ctx.Err() != nil {
			// The run's bound is spent: leave the step to the journal.
			result.RollbackSteps = append(result.RollbackSteps, StepStatus{Step: step.name})
			result.Pending = append(result.Pending, step.name)
			closing.fail(step.name, 0)
			continue
		}

		var (
			note string
			err  error
		)
		if exists, checkErr := p.projectRowExists(ctx, projectID); checkErr != nil {
			err = fmt.Errorf("check that the project id is still free: %w", checkErr)
		} else if exists {
			p.logger.WarnContext(ctx, "project delete cleanup superseded: a project with this id exists again, so nothing is cleaned",
				"project_id", projectID, "step", step.name)
			cleanup.Superseded = true
			completed := p.closeSuperseded(ctx, projectID)
			return Result{ProjectID: projectID, RollbackSteps: result.RollbackSteps}, completed, nil
		} else {
			note, err = step.run(ctx, p, projectID, cleanup)
		}

		var (
			closed   closedWithNote
			notWired notWiredError
			waiting  waitingForRuns
			planned  plannedWait
			refused  identityRefused
		)
		switch {
		case err == nil:
			status.setOK()
			status.Msg = note
			cleanup.Done[step.name] = true
			if note != "" {
				if cleanup.Notes == nil {
					cleanup.Notes = map[string]string{}
				}
				cleanup.Notes[step.name] = note
			}
			p.markCleanupStep(ctx, projectID, step.name, note)
		case parent.Err() != nil:
			// The process is stopping: this is not the step's failure.
			interrupted = true
			result.RollbackSteps = append(result.RollbackSteps, StepStatus{Step: step.name})
			result.Pending = append(result.Pending, step.name)
			continue
		case errors.As(err, &planned):
			// A step that comes after others waits for them (the key step): a
			// planned pause. Pending, no attempt, no error.
			status = StepStatus{Step: step.name}
			result.Pending = append(result.Pending, step.name)
			closing.wait(step.name, planned.remaining)
		case errors.As(err, &waiting):
			// The vector step waits out the settle after a forced delete
			// (application_data.go): a PLANNED pause, not a failure. The step
			// is pending, no attempt is counted, no error is reported, and the
			// row's next attempt is the end of the pause. Logged by the step.
			status = StepStatus{Step: step.name}
			result.Pending = append(result.Pending, step.name)
			closing.wait(step.name, waiting.remaining)
		case errors.As(err, &notWired):
			// This replica cannot run the step the row recorded (application_
			// data.go): pending, not failed on the engine's account. The run
			// counts it as not finished, so the row stays open with a backoff,
			// and the run's error names the step and the reason for the
			// reconciler's log. Logged by the step.
			status = StepStatus{Step: step.name}
			result.Pending = append(result.Pending, step.name)
			closing.fail(step.name, 0)
			failures = append(failures, step.failure(err))
		case errors.As(err, &closed):
			// Done without the work, for a reason a retry cannot change; the
			// note says which (application_data.go). Logged by the step.
			status.setOK()
			status.Msg = closed.note
			cleanup.Done[step.name] = true
			p.markCleanupStep(ctx, projectID, step.name, closed.note)
		default:
			// A failed step. The vector store refusing this process's identity
			// (identityRefused, logged by the step at Error) is one too, except
			// that THIS step asks for the journal's longest pause: only an
			// operator unblocks it. Any other failed step keeps its attempt-
			// based schedule, and the row's next attempt is the earliest of
			// the steps' own.
			retryAfter := time.Duration(0)
			if errors.As(err, &refused) {
				retryAfter = deletionRetryMax
			} else {
				p.logger.ErrorContext(ctx, "project delete cleanup step failed; the cleanup journal retries it",
					"step", step.name, "project_id", projectID, "err", err)
			}
			status.setFailed(safeStepMessage(step.name))
			failures = append(failures, step.failure(err))
			closing.fail(step.name, retryAfter)
			result.Pending = append(result.Pending, step.name)
			if note != "" {
				// A failed step that still reports what it did (an engine that
				// deleted part of the project's data): kept on the row.
				if cleanup.Notes == nil {
					cleanup.Notes = map[string]string{}
				}
				cleanup.Notes[step.name] = note
				p.recordCleanupNote(ctx, projectID, step.name, note)
			}
		}
		result.RollbackSteps = append(result.RollbackSteps, status)
	}
	if interrupted {
		p.logger.InfoContext(ctx, "project delete cleanup interrupted by shutdown; the journal row stays open for the next run",
			"project_id", projectID)
		p.releaseInterrupted(ctx, projectID)
		return result, false, errors.Join(failures...)
	}
	completed := p.finishCleanupRun(ctx, projectID, closing)
	return result, completed, errors.Join(failures...)
}

// runClose is what one cleanup run leaves for finishCleanupRun: the steps that
// FAILED (named in last_error, counted as one attempt) and the steps that
// merely WAIT (a planned pause: not counted, not an error), with the schedule
// each asks for. The row's next attempt is the EARLIEST schedule any step
// asks for: a step that wants the longest pause (the vector store refused this
// process's identity) never delays a step that would succeed on its ordinary
// retry.
type runClose struct {
	failed  []string
	waiting []string
	// attemptBased: some failed step takes the attempt-based schedule
	// (deletionRetryBase doubling per run, capped at deletionRetryMax).
	attemptBased bool
	// fixed is the shortest fixed pause any step asked for (a refused
	// identity: deletionRetryMax; a settle wait: what is left of it); zero
	// when none did.
	fixed time.Duration
}

// fail records a failed step. retryAfter is the fixed pause the step asks for;
// zero means the attempt-based schedule.
func (c *runClose) fail(step string, retryAfter time.Duration) {
	c.failed = append(c.failed, step)
	c.ask(retryAfter)
}

// wait records a step that waits out a planned pause of retryAfter.
func (c *runClose) wait(step string, retryAfter time.Duration) {
	c.waiting = append(c.waiting, step)
	c.ask(max(retryAfter, time.Second))
}

func (c *runClose) ask(retryAfter time.Duration) {
	if retryAfter <= 0 {
		c.attemptBased = true
		return
	}
	if c.fixed == 0 || retryAfter < c.fixed {
		c.fixed = retryAfter
	}
}

// complete reports whether the run left nothing undone.
func (c runClose) complete() bool { return len(c.failed) == 0 && len(c.waiting) == 0 }

// projectRowExists reports whether a project with the id exists, on a connection
// of the run's own.
func (p *Provisioner) projectRowExists(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	var exists bool
	if err := p.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, projectID,
	).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// restampLease gives the run its full lease from now: the decision stamped one
// when it inserted the row, and a decision that waited on a lock has used part of
// it. A failure is logged only; the decision's lease still stands.
func (p *Provisioner) restampLease(runCtx context.Context, projectID objectids.ProjectID) {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET claimed_until = clock_timestamp() + make_interval(secs => $2::float8)
WHERE project_id = $1 AND completed_at IS NULL`,
		projectID, cleanupLease(cleanupTimeout).Seconds()); err != nil {
		p.logger.WarnContext(ctx, "could not restamp the lease of a cleanup run",
			"project_id", projectID, "err", err)
	}
}

// markCleanupStep records one finished step in the journal row, with an optional
// note. A failure is logged only: the step is idempotent, so the worst outcome is
// that a later run repeats it.
func (p *Provisioner) markCleanupStep(runCtx context.Context, projectID objectids.ProjectID, step, note string) {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET cleanup = CASE WHEN $3::text = '' THEN jsonb_set(cleanup, ARRAY['done', $2::text], 'true'::jsonb, true)
    ELSE jsonb_set(jsonb_set(cleanup, ARRAY['done', $2::text], 'true'::jsonb, true),
                   '{notes}', COALESCE(cleanup->'notes', '{}'::jsonb) || jsonb_build_object($2::text, $3::text), true)
    END
WHERE project_id = $1`, projectID, step, note); err != nil {
		p.logger.WarnContext(ctx, "could not record a finished cleanup step; a later run repeats it",
			"project_id", projectID, "step", step, "err", err)
	}
}

// recordCleanupNote stores a step's note WITHOUT marking the step done: what a
// failed step did before it failed (a partial engine deletion). A failure is
// logged only.
func (p *Provisioner) recordCleanupNote(runCtx context.Context, projectID objectids.ProjectID, step, note string) {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET cleanup = jsonb_set(cleanup, '{notes}', COALESCE(cleanup->'notes', '{}'::jsonb) || jsonb_build_object($2::text, $3::text), true)
WHERE project_id = $1`, projectID, step, note); err != nil {
		p.logger.WarnContext(ctx, "could not record a cleanup step's note",
			"project_id", projectID, "step", step, "err", err)
	}
}

// closeSuperseded closes a journal row whose id belongs to a live project again:
// completed, flagged cleanup.superseded, lease released. It reports whether the
// row is closed.
func (p *Provisioner) closeSuperseded(runCtx context.Context, projectID objectids.ProjectID) bool {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET cleanup = jsonb_set(cleanup, '{superseded}', 'true'::jsonb, true),
    completed_at = clock_timestamp(),
    claimed_until = NULL,
    last_error = NULL
WHERE project_id = $1 AND completed_at IS NULL`, projectID); err != nil {
		p.logger.WarnContext(ctx, "could not close a superseded cleanup journal row; the next run closes it",
			"project_id", projectID, "err", err)
		return false
	}
	return true
}

// releaseInterrupted ends a run the process stopped: the lease is released, the
// row records "interrupted", and neither attempts nor the backoff move, so a
// restart does not make the cleanup of every in-flight delete wait longer.
func (p *Provisioner) releaseInterrupted(runCtx context.Context, projectID objectids.ProjectID) {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET last_error = 'interrupted', claimed_until = NULL
WHERE project_id = $1 AND completed_at IS NULL`, projectID); err != nil {
		p.logger.WarnContext(ctx, "could not release the lease of an interrupted cleanup run; it expires on its own",
			"project_id", projectID, "err", err)
	}
}

// finishCleanupRun closes one run in the journal row. With nothing undone the
// row is complete. Otherwise the row stays open and its next attempt is the
// EARLIEST pause any undone step asks for (runClose): the attempt-based
// backoff (deletionRetryBase doubling per failed run, capped at
// deletionRetryMax) when a failed step takes it, a fixed pause when every step
// asked for one (the longest, for an identity the store refused; the rest of
// the settle, for the vector step's planned wait). A run that completes the
// row or leaves FAILED steps counts one attempt (failed steps are named in
// last_error, names only: a raw error can carry SQL or addresses); a run that
// left only planned waits counts nothing and clears last_error. It reports whether the row is now complete.
func (p *Provisioner) finishCleanupRun(runCtx context.Context, projectID objectids.ProjectID, closing runClose) bool {
	ctx, cancel := cleanupjournal.BookkeepingContext(runCtx)
	defer cancel()
	var (
		lastError *string
		fixed     *float64
	)
	if len(closing.failed) > 0 {
		message := "steps did not complete: " + fmt.Sprint(closing.failed)
		lastError = &message
	}
	if closing.fixed > 0 {
		seconds := closing.fixed.Seconds()
		fixed = &seconds
	}
	attemptBased := closing.attemptBased
	if !closing.complete() && fixed == nil {
		// Open with no schedule asked for cannot happen (every fail/wait asks
		// for one); keep the row retrying rather than parked for ever.
		attemptBased = true
	}
	// LEAST ignores NULL: the attempt-based pause when it applies, the fixed
	// one when asked for, the smaller of the two when both. `attempts` in SET
	// reads the row's value before this run's increment.
	if _, err := p.pool.Exec(ctx, `
UPDATE centry.project_deletions
SET attempts = attempts + CASE WHEN $3::boolean OR $2::text IS NOT NULL THEN 1 ELSE 0 END,
    last_error = $2::text,
    completed_at = CASE WHEN $3::boolean THEN clock_timestamp() END,
    next_attempt_at = CASE WHEN $3::boolean THEN next_attempt_at
        ELSE clock_timestamp() + make_interval(secs => LEAST(
            CASE WHEN $4::boolean THEN LEAST($5::float8 * power(2, LEAST(attempts, 30)), $6::float8) END,
            $7::float8)) END,
    claimed_until = NULL
WHERE project_id = $1`,
		projectID, lastError, closing.complete(), attemptBased,
		deletionRetryBase.Seconds(), deletionRetryMax.Seconds(), fixed,
	); err != nil {
		p.logger.WarnContext(ctx, "could not close the cleanup run in the journal; the reconciler retries the row",
			"project_id", projectID, "err", err)
		return false
	}
	return closing.complete()
}

// ClaimNextDeletion claims ONE incomplete journal row that is older than grace,
// past its backoff and not leased, and leases it for one cleanup run
// (cleanupTimeout plus a margin). ok is false when there is none.
//
// One row per claim, and the claim is its own short transaction: FOR UPDATE
// SKIP LOCKED picks the row (a row another replica is claiming right now is
// skipped, not waited for) and the same statement stamps the lease. The caller
// works that row (ResumeDeletion), then claims the next. A lease is therefore
// held only by a row that is being worked, never by one waiting in a local
// queue behind slow neighbours, and no lock or connection is held while the
// steps run.
func (p *Provisioner) ClaimNextDeletion(ctx context.Context, grace time.Duration) (projectID objectids.ProjectID, ok bool, err error) {
	if p.pool == nil {
		return objectids.ProjectID{}, false, errors.New("projectprovisioning: provisioner is not configured")
	}
	if grace < 0 {
		return objectids.ProjectID{}, false, errors.New("projectprovisioning: claim needs a non-negative grace")
	}
	switch err := p.pool.QueryRow(ctx, `
WITH claimable AS (
    SELECT project_id
    FROM centry.project_deletions
    WHERE completed_at IS NULL
      AND created_at < clock_timestamp() - make_interval(secs => $1)
      AND next_attempt_at <= clock_timestamp()
      AND (claimed_until IS NULL OR claimed_until < clock_timestamp())
    ORDER BY next_attempt_at, project_id
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
UPDATE centry.project_deletions AS journal
SET claimed_until = clock_timestamp() + make_interval(secs => $2)
FROM claimable
WHERE journal.project_id = claimable.project_id
RETURNING journal.project_id`,
		grace.Seconds(), cleanupLease(cleanupTimeout).Seconds(),
	).Scan(&projectID); {
	case errors.Is(err, pgx.ErrNoRows):
		return objectids.ProjectID{}, false, nil
	case err != nil:
		return objectids.ProjectID{}, false, fmt.Errorf("projectprovisioning: claim project deletion: %w", err)
	}
	return projectID, true, nil
}

// ResumeDeletion runs the remaining cleanup steps of a journal row the caller
// has claimed (ClaimNextDeletion). completed is true only when the journal row
// ends complete: every step done, the row superseded by a live project, or the
// row already complete. A run that leaves a step FAILED is (false, err), where
// err joins the leftovers. (false, nil) is a run that left nothing failed but
// the row open: the process stopped it (the lease is released and the attempt
// is not counted), or every undone step is a planned wait (the vector step's
// settle after a forced delete; the row's next attempt is the end of the
// wait, no attempt is counted). A project with no journal row is
// ErrProjectNotFound.
//
// ctx is the context whose end means the process is stopping.
func (p *Provisioner) ResumeDeletion(ctx context.Context, projectID objectids.ProjectID) (completed bool, err error) {
	if p.pool == nil || p.vault == nil {
		return false, errors.New("projectprovisioning: provisioner is not configured")
	}
	var (
		encoded []byte
		done    *time.Time
	)
	switch err := p.pool.QueryRow(ctx,
		`SELECT cleanup, completed_at FROM centry.project_deletions WHERE project_id = $1`, projectID,
	).Scan(&encoded, &done); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, ErrProjectNotFound
	case err != nil:
		return false, fmt.Errorf("projectprovisioning: read cleanup journal of project %s: %w", projectID, err)
	}
	if done != nil {
		return true, nil
	}
	var cleanup deletionCleanup
	if err := json.Unmarshal(encoded, &cleanup); err != nil {
		return false, fmt.Errorf("projectprovisioning: decode cleanup journal of project %s: %w", projectID, err)
	}
	_, completed, err = p.runCleanup(ctx, projectID, &cleanup)
	return completed, err
}

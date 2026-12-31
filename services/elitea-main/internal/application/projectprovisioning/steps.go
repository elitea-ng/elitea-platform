package projectprovisioning

// The step pipeline, and the port/drop disposition issue #333 asks for.
//
// The legacy sequence (legacy/plugins/projects/utils/project_steps.py:319-332)
// is:
//
//     project_model → project_schema → project_permissions → system_user →
//     system_token → project_secrets → minio_buckets → rabbit_vhost →
//     influx_databases → project_admin
//
// PORTED, in the same relative order:
//
//   project_model        The centry.project row, its project_quota row and its
//                        statistic row. /projects/quota and /projects/statistics
//                        (#246) read those two tables and answer 404 without
//                        them, so a project provisioned without this step would
//                        report "no such project" on its own settings page.
//   project_schema       create_tenant_schema('p_<id>') then the tenant corpus.
//                        The legacy runtime runs CreateSchema + create_all
//                        inside its one step; this is the same two halves.
//   project_permissions  The per-project roles. The legacy runtime writes ROLES ONLY and no
//                        auth_core__project_role_permission rows, so permission
//                        resolution falls back to the central default-mode
//                        grants by role NAME. legacyrbac.projectPermissions()
//                        implements exactly that fallback, and it is suppressed
//                        for any project that carries per-project rows — so
//                        seeding permissions here would silently CUT a new
//                        project off from every grant migration 0062-0069 adds.
//   system_user          The `system_user_<id>@centry.user` identity.
//   system_token         Its PAT, named 'api'.
//   project_secrets      The project's rows in centry.secrets_key and
//                        centry.secrets_data — an EMPTY vault under a fresh
//                        Fernet key. See createProjectSecrets for why this step
//                        was first dropped and then restored (#373).
//   artifact_buckets     The project's `reports` and `tasks` system buckets.
//   project_admin        Membership for the administrators of the project.
//
// DROPPED, with the reason:
//
//   rabbit_vhost         AGENTS.md forbids the Arbiter transport, and this
//                        platform's durable worker transport is NATS JetStream.
//                        The legacy runtime itself skips this step unless
//                        ARBITER_RUNTIME is "rabbitmq", so dropping it is
//                        parity with a non-Arbiter deployment rather than a
//                        behaviour change. This is the drop the issue asked to
//                        confirm.
//   influx_databases     No component of this platform reads or writes InfluxDB.
//                        The legacy runtime gates the step on
//                        CENTRY_USE_INFLUX, which is false by default, so it is
//                        already inert on a stock deployment.
//
// NOT PORTED, from an event:
//
//   project_created      the legacy runtime fires this event AFTER it commits
//                        create_success (project_steps.py:369), and two
//                        listeners consume it. One creates the project's
//                        pgvector credentials
//                        (elitea_core/events/vectorstore.py:9); the other
//                        creates a LiteLLM team and key.
//
//                        Neither half is reproduced. The pgvector half was,
//                        once, as a project_pgvector step (#371); it was
//                        removed with the per-project PgVector store (#1359):
//                        every vector of this platform is in Qdrant behind
//                        elitea-vector, keyed by project, so a new project
//                        needs nothing provisioned to index.
//
//                        The LiteLLM half was never reproduced: this platform's
//                        LLM path is Bifrost, and nothing consumes a LiteLLM
//                        team or key.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Step names, as they appear in a Result's status records.
const (
	StepProjectModel       = "project_model"
	StepProjectSchema      = "project_schema"
	StepProjectPermissions = "project_permissions"
	StepSystemUser         = "system_user"
	StepSystemToken        = "system_token"
	StepProjectSecrets     = "project_secrets"
	StepArtifactBuckets    = "artifact_buckets"
	// StepWorkspaceStore is reported by Deprovision only: the project's
	// workspace segments (their objects, in whichever physical store holds
	// them) and the rows of the workspace tables (#3853). It runs before
	// StepArtifactBuckets, which soft-deletes the hidden workspace bucket the
	// purge names the objects by.
	StepWorkspaceStore = "workspace_store"
	StepProjectAdmin   = "project_admin"
	// StepProjectContent is reported by Deprovision only, and only where an
	// object store is composed: the objects of the project that no bucket row
	// names, and everything else under its prefix (storage.ProjectContentPurger).
	StepProjectContent = "project_content"
	// StepKeyShred is reported by Deprovision only, and only for a project that
	// had keys of the encryption of private files (ADR-0063, issue 4522): the
	// destruction of those keys. It is the LAST step of the journal row: it waits
	// until every other step is done, and it runs only while no project has the id.
	StepKeyShred = "key_shred"
	// StepDeepWikiData and StepInventoryData are reported by Deprovision only,
	// and only where the application's engine is wired (WithApplicationData):
	// the deletion of the project's wiki search indexes, or of its Inventory
	// graphs, in that engine over its platform gRPC service (#1243, #1244).
	// Cleanup-journal steps; ApplicationDataStep derives them from the
	// application's name.
	StepDeepWikiData  = "deepwiki_data"
	StepInventoryData = "inventory_data"
	// StepVectorData is the same kind of step for elitea-vector (ADR-0031
	// decision 4: "a project: deleting it calls DropProject, which removes
	// every source"), wired as the application AppVector ("vector",
	// infra/vectorclient.App). It removes every vector namespace of the
	// project — toolkit indexes and wikis alike — in every collection. It is
	// the project's vector deletion (#1359 removed the per-project PgVector
	// database and its project_pgvector_drop step). How it differs from the
	// engine steps: application_data.go.
	StepVectorData = AppVector + "_data"
)

// systemProjectRole is the project role the per-project system identity holds.
//
// The legacy `auth.get_roles(mode='default')` returns `system` alongside admin/
// editor/viewer, so its `admin_add_role` creates a `system` project role as a
// side effect. This repository names the role explicitly here instead.
//
// THE CENTRAL ROLE OF THE SAME NAME MATTERS, AND IT USED NOT TO EXIST.
// legacyrbac resolves a project role that carries no per-project grant rows
// through the CENTRAL default-mode role of the same name
// (internal/infra/legacyrbac/postgres.go). 001_initial.sql seeded admin, editor
// and viewer only. This role therefore matched nothing. The project-system PAT
// that a scheduled execution runs on resolved the EMPTY set. Every worker
// callback answered 403, while the same run started by a human succeeded.
//
// migrations/shared/0089_central_system_role.sql seeds the central role and
// grants it the worker callback surface. Read that file before you change the
// name here: the two have to agree, and nothing checks the spelling for you
// except migrations/administration_secret_and_system_role_grants_postgres_integration_test.go.
//
// It must exist. queries/auth_pat.sql's GetActiveProjectSystemIdentity joins
// through auth_core__project_user_role, so a system user with no project role
// assignment gets no token at all — the shape
// authsvc/purpose_token_postgres_integration_test.go pins as
// "missing-system-role".
const systemProjectRole = "system"

type step struct {
	name   string
	create func(ctx context.Context, p *Provisioner, state *provisionState) error
	remove func(ctx context.Context, p *Provisioner, state *provisionState) error
}

func createSteps() []step {
	return []step{
		{name: StepProjectModel, create: createProjectModel, remove: removeProjectModel},
		{name: StepProjectSchema, create: createProjectSchema, remove: removeProjectSchema},
		{name: StepProjectPermissions, create: createProjectPermissions, remove: removeProjectPermissions},
		{name: StepSystemUser, create: createSystemUser, remove: removeSystemUser},
		{name: StepSystemToken, create: createSystemToken, remove: removeSystemToken},
		// project_secrets sits where the legacy runtime puts it: after
		// system_token and before the bucket step. The position is load-bearing
		// in the OTHER direction — compensation walks this list in reverse —
		// but nothing in the vault depends on a later step, and no later step
		// reads the vault, so the placement is parity rather than a constraint.
		{name: StepProjectSecrets, create: createProjectSecrets, remove: removeProjectSecrets},
		{name: StepArtifactBuckets, create: createArtifactBuckets, remove: removeArtifactBuckets},
		{name: StepProjectAdmin, create: createProjectAdmin, remove: removeProjectAdmin},
	}
}

/* ── project_model ─────────────────────────────────────────────────────── */

// createProjectModel writes the project row and its two companion rows.
//
// The legacy runtime commits after each of the three inserts. This does all
// three in ONE transaction, which is a strict improvement available here and
// not there: the three rows are in the same database, so either the project
// exists with its quota and statistics or it does not exist at all. There is no
// state in which /projects/quota answers 404 for a project the list endpoint
// returns.
func createProjectModel(ctx context.Context, p *Provisioner, state *provisionState) error {
	transaction, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()

	plugins := state.request.Plugins
	if plugins == nil {
		// TEXT[] NOT NULL-by-default column; the legacy runtime defaults the
		// field to [].
		plugins = []string{}
	}

	// create_success stays FALSE until every step has succeeded. See the
	// package comment for why that ordering is load-bearing.
	if err := transaction.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id, plugins, create_success, keycloak_groups)
VALUES ($1, $2, $3, false, '{}')
RETURNING id`,
		state.request.Name, state.request.OwnerID, plugins,
	).Scan(&state.projectID); err != nil {
		return fmt.Errorf("insert project: %w", err)
	}
	if state.request.Hidden {
		// In the transaction of the project row: no other session ever sees
		// this project without its marker.
		if _, err := transaction.Exec(ctx,
			`INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`,
			state.projectID); err != nil {
			return fmt.Errorf("mark the hidden project: %w", err)
		}
	}

	// A project id whose delete has not finished cleaning up is not ours to
	// reuse (explicit ids and restored sequences make it possible): the cleanup
	// still owes that id's tenant schema, buckets and vector database, and a new
	// project would start on top of them while the cleanup then destroys it.
	// runCleanup refuses to touch a project that exists; this refuses to create
	// one that the cleanup still owns. Read after the insert, in the same
	// transaction, so either side of a race sees the other.
	var owed bool
	if err := transaction.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM centry.project_deletions
               WHERE project_id = $1 AND completed_at IS NULL)`,
		state.projectID,
	).Scan(&owed); err != nil {
		return fmt.Errorf("check cleanup journal: %w", err)
	}
	if owed {
		// Forget the id: the compensation of a failed create runs every remove
		// step for state.projectID, and those must not touch the schema, buckets
		// and vector database that belong to the earlier project's cleanup.
		reused := state.projectID
		state.projectID = objectids.ProjectID{}
		return fmt.Errorf("%w: project id %s", ErrProjectIDInCleanup, reused)
	}

	limits := state.request.Limits
	if _, err := transaction.Exec(ctx, `
INSERT INTO centry.project_quota (
    project_id, data_retention_limit, test_duration_limit, cpu_limit,
    memory_limit, vcu_hard_limit, vcu_soft_limit, vcu_limit_total_block,
    storage_hard_limit, storage_soft_limit, storage_limit_total_block
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		state.projectID,
		limits.DataRetentionLimit, limits.TestDurationLimit, limits.CPULimit,
		limits.MemoryLimit, limits.VCUHardLimit, limits.VCUSoftLimit,
		limits.VCULimitTotalBlock, limits.StorageHardLimit, limits.StorageSoftLimit,
		limits.StorageLimitTotalBlock,
	); err != nil {
		return fmt.Errorf("insert project quota: %w", err)
	}

	// dast_scans and sast_scans are left to their column defaults (-1), exactly
	// as the legacy runtime leaves them; every counter defaults to 0.
	if _, err := transaction.Exec(ctx, `
INSERT INTO centry.statistic (project_id, start_time)
VALUES ($1, (now() AT TIME ZONE 'utc'))`,
		state.projectID,
	); err != nil {
		return fmt.Errorf("insert project statistic: %w", err)
	}

	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// removeProjectModel deletes the project row, its two companion rows, and every
// shared row that points at it.
//
// THE MECHANISM ISSUE #374 ASKS TO RECORD: the delete REMOVES THE REFERENCING
// ROWS. It does not disarm a foreign key and it does not add one. Seven foreign
// keys name centry.project(id) with no ON DELETE action, so a project that ever
// ran an agent turn or an index ingest could not be deleted at all — the row
// delete failed on the first of them. See referencingDeletes for the list and
// for the order.
//
// All of it runs in ONE transaction, the referencing rows included. Either the
// project and everything that names it go together, or nothing goes. A partial
// delete cannot commit, so the project row and its tenant schema stay in step.
func removeProjectModel(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.projectID.IsZero() {
		return nil
	}
	transaction, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()

	if err := deleteProjectRows(ctx, transaction, state.projectID); err != nil {
		return err
	}
	// The row goes first and the schema after it (see compensate), so a process
	// that ends between the two, or a drop that fails, would leave a schema that
	// no row and no journal names. The journal row is written in the SAME
	// transaction as the row delete: the schema is then always owed to the
	// cleanup journal, which the deletion reconciler and the next start finish.
	if err := journalTenantSchema(ctx, transaction, p, state.projectID); err != nil {
		return err
	}
	return transaction.Commit(ctx)
}

// journalTenantSchema writes the cleanup journal row of a project whose rows are
// being deleted while its tenant schema exists, inside the caller's transaction.
// A project that made no schema (the failure came earlier) needs none.
func journalTenantSchema(ctx context.Context, transaction pgx.Tx, p *Provisioner, projectID objectids.ProjectID) error {
	schemaName, err := tenantschema.Name(projectID.String())
	if err != nil {
		return fmt.Errorf("name the tenant schema: %w", err)
	}
	encoded, err := json.Marshal(&deletionCleanup{Done: map[string]bool{}, Apps: p.ApplicationsWired()})
	if err != nil {
		return fmt.Errorf("encode cleanup: %w", err)
	}
	if _, err := transaction.Exec(ctx, `
INSERT INTO centry.project_deletions (project_id, cleanup, created_at, next_attempt_at, claimed_until)
SELECT $1::uuid, $2::jsonb, clock_timestamp(), clock_timestamp(),
       clock_timestamp() + make_interval(secs => $3::float8)
WHERE EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = $4)
ON CONFLICT (project_id) DO NOTHING`,
		projectID, string(encoded), cleanupLease(cleanupTimeout).Seconds(), schemaName); err != nil {
		return fmt.Errorf("journal the tenant schema: %w", err)
	}
	return nil
}

// deleteProjectRows deletes the project row, its two companion rows and every
// shared row that points at it, inside the caller's transaction. The
// create-failure rollback (removeProjectModel) and the delete's decision
// transaction (decideDeletion) both use it, so the two cannot drift apart.
func deleteProjectRows(ctx context.Context, transaction pgx.Tx, projectID objectids.ProjectID) error {
	// The referencing rows (#374) first, then the project-owned rows that no
	// foreign key ties to the project (C1). See referencingDeletes and
	// projectOwnedDeletes for what each list holds and what stays.
	for _, cleanup := range append(referencingDeletes(), projectOwnedDeletes()...) {
		// A deployment that has not applied the shared history yet does not
		// have these tables. deleteTenantLedger guards the same way, and an
		// undefined table would abort the whole transaction.
		var present bool
		if err := transaction.QueryRow(ctx,
			`SELECT to_regclass($1) IS NOT NULL`, cleanup.table,
		).Scan(&present); err != nil {
			return fmt.Errorf("resolve %s: %w", cleanup.table, err)
		}
		if !present {
			continue
		}
		if cleanup.admit != "" {
			if _, err := transaction.Exec(ctx, cleanup.admit, projectID); err != nil {
				return fmt.Errorf("admit the delete of %s: %w", cleanup.table, err)
			}
		}
		if _, err := transaction.Exec(ctx, cleanup.statement, projectID); err != nil {
			return fmt.Errorf("delete rows in %s: %w", cleanup.table, err)
		}
	}

	for _, statement := range []string{
		`DELETE FROM centry.statistic WHERE project_id = $1`,
		`DELETE FROM centry.project_quota WHERE project_id = $1`,
		`DELETE FROM centry.project WHERE id = $1`,
	} {
		if _, err := transaction.Exec(ctx, statement, projectID); err != nil {
			return fmt.Errorf("delete project rows: %w", err)
		}
	}
	return nil
}

// referencingDelete is one table to clear before the project row goes.
type referencingDelete struct {
	// table is the qualified name, used both as the to_regclass guard argument
	// and as the key the coverage test compares against the live catalogue.
	table string
	// statement takes the project id as $1.
	statement string
	// admit, when set, runs just before statement in the same transaction,
	// with the project id as $1. It sets the transaction-local setting a
	// guarded table's DELETE trigger asks for (the approval ledger, shared
	// 0315), so the trigger admits this project's rows and nothing else.
	admit string
}

// referencingDeletes clears every shared row that would block the project row
// delete, in an order that leaves nothing dangling at any point.
//
// WHY A LIST RATHER THAN A CASCADE. The seven foreign keys are declared in
// shipped migrations, and a migration carries a content checksum, so the
// declarations cannot be edited. Adding ON DELETE CASCADE to them would also
// make every future project delete silently destroy the execution and index
// attestation records, without a reader of this package being able to see it.
// The list states what a delete removes.
//
// THE ORDER. Two of these tables hold rows that no project column selects:
// index_ingest_results and configuration_validation_results reach the project
// only through their execution job. They come first, because they block the
// tables below them. execution_jobs comes next to last of the runtime tables,
// because it cascades to the claims, the settlements, the outbox and the ingest
// jobs. input_bundles comes after it, because a job names its bundle.
//
// COVERAGE IS TESTED, NOT ASSUMED. A migration that adds a foreign key to
// centry.project reopens this defect. TestEveryBlockingForeignKeyIsCovered
// reads the live catalogue and fails while a table that can block the delete is
// absent from this list.
func referencingDeletes() []referencingDelete {
	// The project's execution jobs. Both project columns select them: a job
	// carries the project that owns the resource and the project the result is
	// projected into, and either one can name this project.
	const jobsOfProject = `
    SELECT job.execution_id, job.generation
    FROM elitea_runtime.execution_jobs AS job
    WHERE job.resource_project_id = $1 OR job.projection_project_id = $1`

	return []referencingDelete{

		// The per-interrupt HITL ledger (shared/0157): audit, then cards (they
		// reference the job and the consuming claim), then the per-response row.
		{
			table: "elitea_runtime.execution_interrupt_audit",
			statement: `DELETE FROM elitea_runtime.execution_interrupt_audit
WHERE (root_response_id, interrupt_key) IN (
    SELECT card.root_response_id, card.interrupt_key FROM elitea_runtime.execution_interrupts AS card
    WHERE card.project_id = $1 OR (card.execution_id, card.generation) IN (` + jobsOfProject + `))`,
		},
		// Waits for an external condition (shared 0395) before the cards and
		// jobs they name; then the project's poll targets.
		{
			table:     "elitea_runtime.external_waits",
			statement: `DELETE FROM elitea_runtime.external_waits WHERE project_id = $1`,
		},
		{
			table:     "elitea_runtime.external_condition_targets",
			statement: `DELETE FROM elitea_runtime.external_condition_targets WHERE project_id = $1`,
		},
		{
			table: "elitea_runtime.execution_interrupts",
			statement: `DELETE FROM elitea_runtime.execution_interrupts
WHERE project_id = $1 OR (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		// Wakes (shared/0170) reference the per-response row and the parked job.
		{
			table: "elitea_runtime.execution_interrupt_wakes",
			statement: `DELETE FROM elitea_runtime.execution_interrupt_wakes
WHERE project_id = $1 OR (parked_execution_id, parked_generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_interrupt_responses",
			statement: `DELETE FROM elitea_runtime.execution_interrupt_responses
WHERE project_id = $1`,
		},

		// Remove recovery and immutable Code children before their execution owner.
		{
			table: "elitea_runtime.node_recovery_audit",
			statement: `DELETE FROM elitea_runtime.node_recovery_audit
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.node_recovery_control_outbox",
			statement: `DELETE FROM elitea_runtime.node_recovery_control_outbox
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.node_recovery_visits",
			statement: `DELETE FROM elitea_runtime.node_recovery_visits
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.original_code_owner_receipts",
			statement: `DELETE FROM elitea_runtime.original_code_owner_receipts
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.code_workspace_snapshots",
			statement: `DELETE FROM elitea_runtime.code_workspace_snapshots
WHERE resource_project_id = $1 OR (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.original_code_intents",
			statement: `DELETE FROM elitea_runtime.original_code_intents
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.original_code_visits",
			statement: `DELETE FROM elitea_runtime.original_code_visits
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.code_debug_artifacts",
			statement: `DELETE FROM elitea_runtime.code_debug_artifacts
WHERE project_id = $1 OR (execution_id, original_generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_http_effects",
			statement: `DELETE FROM elitea_runtime.execution_http_effects
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_saved_child_definitions",
			statement: `DELETE FROM elitea_runtime.execution_saved_child_definitions
WHERE resource_project_id = $1 OR (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_saved_child_captures",
			statement: `DELETE FROM elitea_runtime.execution_saved_child_captures
WHERE resource_project_id = $1 OR (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_saved_child_scopes",
			statement: `DELETE FROM elitea_runtime.execution_saved_child_scopes
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.execution_delegated_launches",
			statement: `DELETE FROM elitea_runtime.execution_delegated_launches
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.index_ingest_results",
			statement: `
DELETE FROM elitea_runtime.index_ingest_results
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			table: "elitea_runtime.configuration_validation_results",
			statement: `
DELETE FROM elitea_runtime.configuration_validation_results
WHERE (execution_id, generation) IN (` + jobsOfProject + `)`,
		},
		{
			// Also a cascade child of execution_jobs. This statement takes the
			// rows this project owns whose job belongs to another project.
			table: "elitea_runtime.index_result_artifacts",
			statement: `
DELETE FROM elitea_runtime.index_result_artifacts WHERE resource_project_id = $1`,
		},
		{
			table: "elitea_runtime.execution_replay_events",
			statement: `
DELETE FROM elitea_runtime.execution_replay_events WHERE projection_project_id = $1`,
		},
		{
			table: "elitea_runtime.execution_replay_state",
			statement: `
DELETE FROM elitea_runtime.execution_replay_state WHERE projection_project_id = $1`,
		},
		{
			table: "elitea_runtime.execution_jobs",
			statement: `
DELETE FROM elitea_runtime.execution_jobs
WHERE resource_project_id = $1 OR projection_project_id = $1`,
		},
		{
			// Per-root orchestrator budget envelopes (shared/0299).
			table:     "elitea_runtime.execution_root_budgets",
			statement: `DELETE FROM elitea_runtime.execution_root_budgets WHERE project_id = $1`,
		},
		{
			// A desktop thread's queued hand-offs (shared/0282); they
			// cascade from the project too.
			table:     "elitea_runtime.local_floor_hands",
			statement: `DELETE FROM elitea_runtime.local_floor_hands WHERE project_id = $1`,
		},
		{
			// A desktop local turn (shared/0155): no worker job, no children.
			table:     "elitea_runtime.local_turn_executions",
			statement: `DELETE FROM elitea_runtime.local_turn_executions WHERE project_id = $1`,
		},
		{
			table:     "elitea_runtime.execution_definition_source_refs",
			statement: `DELETE FROM elitea_runtime.execution_definition_source_refs WHERE resource_project_id = $1`,
		},
		{
			table:     "elitea_runtime.execution_captured_definitions",
			statement: `DELETE FROM elitea_runtime.execution_captured_definitions WHERE resource_project_id = $1`,
		},
		{
			table: "elitea_runtime.input_bundles",
			statement: `
DELETE FROM elitea_runtime.input_bundles WHERE resource_project_id = $1`,
		},
		{
			table: "elitea_runtime.index_generation_counters",
			statement: `
DELETE FROM elitea_runtime.index_generation_counters WHERE resource_project_id = $1`,
		},
	}
}

// projectOwnedDeletes clears the shared rows that belong to the project but
// carry no foreign key to centry.project (C1, found during the 2026-10
// regression cleanup). Each statement takes the project id as $1.
//
// The artifact bucket rows go here only when they are soft-deleted; the
// delete cascades to their object rows and transfer grants. The physical
// objects are purged by TeardownProjectBuckets, which soft-deletes a bucket
// only after its purge succeeded. A LIVE row is a bucket whose purge failed,
// never ran (no object store is configured), or has not run yet: a project
// delete removes the project row FIRST and purges afterwards, from its cleanup
// journal (#1211). That row is the only handle on the bytes under
// p/<id>/<bucket>/, so it stays; the journal's artifact_buckets step purges it
// and then removes the soft-deleted rows itself (cleanupArtifactBuckets).
//
// Request logs, usage events, audit events and the budget accumulators
// (gateway.llm_budget_accumulators) are deliberately NOT here. They are the
// history of what the project spent and did, and they outlive it. The
// accumulators are the one money source of /analytics_costs and the budgets
// API. A delete of them would also not hold: the scheduler's budget write-back
// re-creates the row for any delta that was in flight at delete time.
func projectOwnedDeletes() []referencingDelete {
	return []referencingDelete{
		{
			table:     "elitea_storage.buckets",
			statement: `DELETE FROM elitea_storage.buckets WHERE project_id = $1 AND deleted_at IS NOT NULL`,
		},
		{
			table:     "elitea_storage.bucket_permissions",
			statement: `DELETE FROM elitea_storage.bucket_permissions WHERE project_id = $1`,
		},
		{
			table:     "elitea_storage.project_storage_policy",
			statement: `DELETE FROM elitea_storage.project_storage_policy WHERE project_id = $1`,
		},
		{
			table:     "elitea_storage.attachment_chunks",
			statement: `DELETE FROM elitea_storage.attachment_chunks WHERE project_id = $1`,
		},
		{
			// project_id is TEXT on this table.
			table:     "public.pipeline_runs",
			statement: `DELETE FROM public.pipeline_runs WHERE project_id = ($1::uuid)::text`,
		},
		{
			table:     "centry.social_pins",
			statement: `DELETE FROM centry.social_pins WHERE project_id = $1`,
		},
		{
			table:     "elitea_runtime.tool_call_records",
			statement: `DELETE FROM elitea_runtime.tool_call_records WHERE project_id = $1`,
		},
		{
			// The audit rows reference their rule; they go first.
			table:     "elitea_runtime.http_action_rule_audit",
			statement: `DELETE FROM elitea_runtime.http_action_rule_audit WHERE project_id = $1`,
		},
		{
			table:     "elitea_runtime.http_action_rules",
			statement: `DELETE FROM elitea_runtime.http_action_rules WHERE project_id = $1`,
		},
		{
			// The DB action rule audit rows reference their rule; they go first.
			table:     "elitea_runtime.db_action_rule_audit",
			statement: `DELETE FROM elitea_runtime.db_action_rule_audit WHERE project_id = $1`,
		},
		{
			table:     "elitea_runtime.db_action_rules",
			statement: `DELETE FROM elitea_runtime.db_action_rules WHERE project_id = $1`,
		},
		{
			// The project's approval ledger rows (shared 0211; issue 2484,
			// ADR-0058 E11.4). The ledger's trigger refuses every other
			// delete (0315): admit names this project, so it admits this
			// project's rows only. A row an active legal hold covers STAYS
			// (owner decision 2026-12-06, as the signal partition keeps
			// held epochs): the step_record retention pass deletes it once
			// the hold is released (RunSteps.PurgeDeletedProjectApprovals).
			// The mirrored security audit events stay in their own chain.
			table: "elitea_runtime.approval_ledger",
			admit: `SELECT set_config('elitea.approval_ledger_delete', 'project:' || ($1::uuid)::text, true)`,
			statement: `DELETE FROM elitea_runtime.approval_ledger AS l
WHERE l.project_id = $1
  AND NOT elitea_runtime.approval_ledger_held(l.project_id, l.execution_id, l.actor_user_id)
  AND NOT elitea_runtime.approval_ledger_user_held(l.actor_user_guid)`,
		},
		{
			// The project's consent to score agents from chat history (shared
			// 0410, ADR-0040 Amendment 1, issue 4129). The table is
			// append-only; its trigger admits a delete only when the
			// transaction names this project, as the approval ledger does. A row
			// left behind would be the "granted" newest row of any project
			// later created with this id. Who decided and when stays in the
			// project's security audit chain.
			table:     "elitea_lifecycle.monitoring_consents",
			admit:     `SELECT set_config('elitea.monitoring_consent_delete', 'project:' || ($1::uuid)::text, true)`,
			statement: `DELETE FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = $1`,
		},
		{
			// The audit events of withdrawals that are still to be written
			// (shared 0411, issue 4131): ids only.
			table:     "elitea_lifecycle.monitoring_audit_retries",
			statement: `DELETE FROM elitea_lifecycle.monitoring_audit_retries WHERE tenant_project_id = $1`,
		},
		{
			// The watch list of the project (shared 0410). Its application ids
			// belong to the tenant schema that is dropped; a row left behind
			// would name another agent if the id came back.
			table:     "elitea_lifecycle.monitored_agents",
			statement: `DELETE FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = $1`,
		},
		{
			// Where the project's inbound webhooks are (shared 0419, ADR-0069
			// decision 3). The webhook rows are in the tenant schema that is
			// dropped; a directory row left behind would send a call to a
			// project that has no such webhook, and boot refuses that.
			table:     "elitea_runtime.inbound_webhook_directory",
			statement: `DELETE FROM elitea_runtime.inbound_webhook_directory WHERE project_id = $1`,
		},
		{
			// The project's export dead letters (shared 0310, issue 2483):
			// refused copies of its events, not their history; the events
			// themselves stay in their source tables.
			table:     "elitea_runtime.audit_export_dead_letters",
			statement: `DELETE FROM elitea_runtime.audit_export_dead_letters WHERE project_id = $1`,
		},
	}
}

/* ── project_schema ────────────────────────────────────────────────────── */

// createProjectSchema builds the tenant.
//
// create_tenant_schema is the repository's single definition of the baseline
// tenant tables and is idempotent: a schema that is built is left as it is. On
// a database that has not been switched it is 001_initial.sql's function (number
// keys). The switch to GUIDs replaces it with a copy of the converted shape
// (internal/guidswitch/tenant_baseline.go), which also records the tenant
// migrations that the shape holds, so that ApplyTenant, which then brings the
// schema to the head of migrations/tenant/, applies only the newer ones. No
// table definition is restated in Go, which is what issue #333 requires.
func createProjectSchema(ctx context.Context, p *Provisioner, state *provisionState) error {
	// Both halves are DDL, so both run through the owner seam (issue 2965):
	// on the owner pool when one is configured, each with its audit event.
	schema, err := state.tenantSchema()
	if err != nil {
		return fmt.Errorf("create tenant schema: %w", err)
	}
	if err := p.ownerDDL(ctx, state.projectID, OperationTenantSchemaCreate, func(pool *pgxpool.Pool) error {
		if _, err := pool.Exec(ctx, `SELECT create_tenant_schema($1)`, schema); err != nil {
			return fmt.Errorf("create tenant schema: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	// ApplyTenant re-reads centry.project on its own pooled connection, so this
	// can only run after createProjectModel committed. It is idempotent through
	// the migration ledger: versions already recorded for this project are
	// skipped, and the whole history applies in one transaction.
	migrator := p.tenantMigrator()
	return p.ownerDDL(ctx, state.projectID, OperationTenantSchemaMigrate, func(pool *pgxpool.Pool) error {
		if err := migrator.ApplyTenant(ctx, state.projectID); err != nil {
			return fmt.Errorf("apply tenant migrations: %w", err)
		}
		return grantGatewayTenant(ctx, pool, schema)
	})
}

// grantGatewayTenantSQL gives the LLM gateway's narrow role (issue 2966,
// shared 0377) read access to the new schema's configuration table, where it
// resolves provider rows. Three statements: a call of a function that does
// not exist fails at parse time, whatever a CASE around it says, so a
// database that has not run 0377 yet is probed first; then the recorded role
// is read, and the grant runs only when there is one. An install without a
// gateway role never calls the owner-only function, so a provisioning pool
// that may not execute it is not refused for a grant it does not need.
const (
	gatewayTenantGrantPresentSQL = `SELECT to_regprocedure('elitea_runtime.grant_gateway_tenant(text)') IS NOT NULL`
	gatewayRoleRecordedSQL       = `SELECT elitea_runtime.gateway_role() IS NOT NULL`
	grantGatewayTenantSQL        = `SELECT elitea_runtime.grant_gateway_tenant($1)`
)

// grantGatewayTenant runs as the owner, on the pool of the tenant DDL: the
// GRANT needs the owner of the table, and the function is not callable by
// PUBLIC. With a gateway role recorded, a failure fails the step: the gateway
// would otherwise resolve no provider of the new project.
func grantGatewayTenant(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var present bool
	if err := pool.QueryRow(ctx, gatewayTenantGrantPresentSQL).Scan(&present); err != nil {
		return fmt.Errorf("probe the gateway tenant grant: %w", err)
	}
	if !present {
		return nil
	}
	var recorded bool
	if err := pool.QueryRow(ctx, gatewayRoleRecordedSQL).Scan(&recorded); err != nil {
		return fmt.Errorf("read the recorded gateway role: %w", err)
	}
	if !recorded {
		return nil
	}
	var granted int
	if err := pool.QueryRow(ctx, grantGatewayTenantSQL, schema).Scan(&granted); err != nil {
		return fmt.Errorf("grant the gateway role the tenant configuration: %w", err)
	}
	return nil
}

func removeProjectSchema(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.projectID.IsZero() {
		return nil
	}
	// The ledger rows and the schema go in one owner operation.
	return p.dropTenantSchema(ctx, state.projectID)
}

/* ── project_permissions ───────────────────────────────────────────────── */

// createProjectPermissions creates the project's roles, and only its roles.
//
// See the disposition note at the top of this file for why no
// auth_core__project_role_permission row is written: doing so would suppress
// legacyrbac's central fallback and cut the project off from the corpus grants.
func createProjectPermissions(ctx context.Context, p *Provisioner, state *provisionState) error {
	// Every central default-mode role name, plus `system`. The legacy runtime
	// derives the list from auth.get_roles(mode='default'), which includes
	// `system` there.
	//
	// The UNION is kept although shared/0088 now seeds a central `system` role
	// and the SELECT above it therefore returns the name already. It is
	// idempotent under the ON CONFLICT clause. It also keeps provisioning
	// correct on a database whose central role list is not the shape the
	// migration assumed. An operator can rename or remove a central role.
	// A project with no `system` role issues no system PAT at all.
	if _, err := p.pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name)
SELECT $1, role_name
FROM (
    SELECT name AS role_name FROM public.auth_core__role WHERE mode = 'default'
    UNION
    SELECT $2::text
) AS project_roles
ON CONFLICT (project_id, name) DO NOTHING`,
		state.projectID, systemProjectRole,
	); err != nil {
		return fmt.Errorf("create project roles: %w", err)
	}
	return nil
}

// removeProjectPermissions deletes the project's roles and the token bindings
// that name it.
//
// The legacy counterpart is a no-op, which leaves orphan
// auth_core__project_role and auth_core__project_user_role rows behind after a
// project is deleted — its own deletion path has the same hole. Compensating
// properly here is a deliberate correction: the rows describe a project that
// will not exist, and auth_core__project_user_role cascades from the role, so
// one delete clears both.
//
// The binding delete is the same invariant one level up (ADR-0018,
// spec-llm-project-scope §7.3): a binding must not outlive membership. Removing
// one user from a project revokes that user's bindings for it, in
// eliteacore.UsersDelete. Removing the whole project takes every membership
// with it through the role cascade, so it must take every binding too.
// elitea_identity.token_project_binding.project_id carries no foreign key —
// centry.project is legacy-owned as well — so nothing deletes these rows for
// us.
//
// Both statements run in one transaction. Half a teardown leaves bindings that
// name a project no longer there, which is the state this function exists to
// prevent.
func removeProjectPermissions(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.projectID.IsZero() {
		return nil
	}
	transaction, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()

	if err := deleteProjectPermissions(ctx, transaction, state.projectID); err != nil {
		return err
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// execer is the write half of a pgx pool, connection or transaction. The remove
// statements take one so the same SQL runs on its own connection (the create
// compensation) and inside the transaction that decides a delete (#1211).
type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// deleteProjectPermissions is removeProjectPermissions' two statements on a
// connection or transaction the caller owns. Run on a pool they are two
// statements; the caller wraps them in a transaction when they must be one.
func deleteProjectPermissions(ctx context.Context, db execer, projectID objectids.ProjectID) error {
	if _, err := db.Exec(ctx,
		`DELETE FROM elitea_identity.token_project_binding WHERE project_id = $1`,
		projectID,
	); err != nil {
		return fmt.Errorf("delete token project bindings: %w", err)
	}
	if _, err := db.Exec(ctx,
		`DELETE FROM public.auth_core__project_role WHERE project_id = $1`,
		projectID,
	); err != nil {
		return fmt.Errorf("delete project roles: %w", err)
	}
	return nil
}

/* ── system_user ───────────────────────────────────────────────────────── */

// createSystemUser creates the project's system identity and gives it the
// `system` project role.
//
// This is not optional decoration. Three subsystems resolve a project's system
// PAT through queries/auth_pat.sql's GetActiveProjectSystemPAT —
// infra/storage/index_runtime_context.go, runtimecomposition's index-schedule
// token, and authcomposition's graph — and that query matches the identity by
// the literal email below. A project provisioned without it answers every
// indexing request with "active project-system PAT not found".
func createSystemUser(ctx context.Context, p *Provisioner, state *provisionState) error {
	email := systemUserEmail(state.projectID)
	name := systemUserName(state.projectID)

	// The legacy runtime probes for an existing user first and skips creation.
	// ON CONFLICT does the same thing without the race, and without the defect
	// the legacy early return carries (it returns a bare int rather than a
	// dict, so the next step loses its argument and re-provisioning fails
	// outright).
	var userID objectids.UserID
	if err := p.pool.QueryRow(ctx, `
WITH created AS (
    INSERT INTO public.auth_core__user (email, name)
    VALUES ($1, $2)
    ON CONFLICT (email) DO NOTHING
    RETURNING id
)
SELECT id FROM created
UNION ALL
SELECT id FROM public.auth_core__user WHERE email = $1
LIMIT 1`,
		email, name,
	).Scan(&userID); err != nil {
		return fmt.Errorf("create system user: %w", err)
	}
	state.systemUserID = userID
	if state.request.Hidden {
		// The one account that may be a member of the hidden project is named
		// by its id before it is given a role: the membership trigger of shared
		// 0448 compares that id, not an address.
		if _, err := p.pool.Exec(ctx,
			`UPDATE `+assistantproject.Table+` SET system_user_id = $2 WHERE project_guid = $1`,
			state.projectID, userID,
		); err != nil {
			return fmt.Errorf("name the system user of the hidden project: %w", err)
		}
	}

	// The role assignment GetActiveProjectSystemPAT joins through.
	if _, err := p.pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $1, $2, role.id
FROM public.auth_core__project_role AS role
WHERE role.project_id = $1 AND role.name = $3
ON CONFLICT (project_id, user_id, role_id) DO NOTHING`,
		state.projectID, userID, systemProjectRole,
	); err != nil {
		return fmt.Errorf("assign system role: %w", err)
	}
	return nil
}

func removeSystemUser(ctx context.Context, p *Provisioner, state *provisionState) error {
	return deleteSystemUser(ctx, p.pool, state.systemUserID)
}

func deleteSystemUser(ctx context.Context, db execer, systemUserID objectids.UserID) error {
	if systemUserID.IsZero() {
		return nil
	}
	// auth_core__token and auth_core__project_user_role both cascade from the
	// user row, so this also removes the PAT created by the next step.
	if _, err := db.Exec(ctx,
		`DELETE FROM public.auth_core__user WHERE id = $1`, systemUserID,
	); err != nil {
		return fmt.Errorf("delete system user: %w", err)
	}
	return nil
}

func systemUserEmail(projectID objectids.ProjectID) string {
	// PROJECT_USER_EMAIL_TEMPLATE, and the literal
	// GetActiveProjectSystemIdentity reconstructs in SQL. Changing either without the other breaks the join.
	return fmt.Sprintf("system_user_%s@centry.user", projectID)
}

func systemUserName(projectID objectids.ProjectID) string {
	// PROJECT_USER_NAME_TEMPLATE. middleware/project_resolver.go recognises this
	// prefix when mapping a system principal back to its project.
	return fmt.Sprintf(":system:project:%s:", projectID)
}

/* ── system_token ──────────────────────────────────────────────────────── */

// createSystemToken writes nothing (issue 2961).
//
// It used to insert a no-expiry legacy-format row named `api` for the system
// user, which the runtime then signed again for every scheduled run. A read
// of auth_core__token together with the signing key gave a working
// credential for the project. The runtime now mints a NEW 24-hour v2 token
// of purpose `project_system` for each scheduled run
// (authsvc.PurposeTokenMinter), so the project needs no stored token. The
// step stays, with its name, so the recorded step list of a provisioning
// run keeps its shape; its compensation still removes what an earlier
// release wrote.
func createSystemToken(_ context.Context, _ *Provisioner, state *provisionState) error {
	if state.systemUserID.IsZero() {
		return errors.New("system user was not created")
	}
	return nil
}

func removeSystemToken(ctx context.Context, p *Provisioner, state *provisionState) error {
	return deleteSystemToken(ctx, p.pool, state.systemUserID)
}

// deleteSystemToken deletes every token of the system user: the `api` row
// an earlier release wrote and the purpose tokens of scheduled runs. The
// system user is removed next, and none of its tokens may outlive it.
//
// The rows that name a token by token_id carry no foreign key, so they are
// deleted first, in the same statement, as the scheduler's purpose-token
// sweep does (services/elitea-scheduler authstateretention): a lifecycle or
// callback grant row must never outlive its token, where a later token
// reusing nothing but a recycled id could inherit it.
func deleteSystemToken(ctx context.Context, db execer, systemUserID objectids.UserID) error {
	if systemUserID.IsZero() {
		return nil
	}
	if _, err := db.Exec(ctx, `
WITH doomed AS (
    SELECT id FROM public.auth_core__token WHERE user_id = $1
), bindings AS (
    DELETE FROM elitea_identity.token_project_binding WHERE token_id IN (SELECT id FROM doomed)
), lifecycles AS (
    DELETE FROM elitea_identity.token_lifecycle WHERE token_id IN (SELECT id FROM doomed)
), grants AS (
    DELETE FROM elitea_identity.callback_token_grant WHERE token_id IN (SELECT id FROM doomed)
)
DELETE FROM public.auth_core__token WHERE id IN (SELECT id FROM doomed)`,
		systemUserID,
	); err != nil {
		return fmt.Errorf("delete system token: %w", err)
	}
	return nil
}

/* ── project_secrets ───────────────────────────────────────────────────── */

// createProjectSecrets gives the project an empty secrets vault (#373).
//
// RESTORED, after being dropped. The disposition note at the top of this file
// used to record this step as deliberately dropped, on the reasoning that the
// Go vault mints a project's Fernet key lazily on first write and reports an
// absent vault as an empty list, so provisioning one would create state nothing
// reads. The first half was true; the second was not, and #373 was what the
// gap cost:
//
//   - infra/storage/postgres_secret_vault.go's load() turned pgx.ErrNoRows into
//     the generic ErrContentUnavailable;
//   - infra/storage/model_defaults.go's Load failed the WHOLE read on it;
//   - api/v2/configurations/models.go turned that into a 500.
//
// The model picker asks that route for its catalogue, so a project with no
// vault rows presented to its owner as "the product has no models". A customer
// given a new project could not pick a model and so could not start a chat
// turn, which made project creation incomplete for a deployment without the
// legacy runtime.
//
// THAT CHAIN IS NOW BROKEN AT ITS FIRST LINK, and this step is not what holds
// it. An absent vault is a distinct answer (storage.ErrVaultAbsent) and each
// reader that consults the vault for a DEFAULT reads it as "never set", so a
// project with no vault answers 200. Do not read the step as the thing that
// keeps the model picker working, and do not delete it on the strength of that:
// it stays because the legacy runtime provisions the vault with the project,
// and because it keeps every vault minted by the one minter
// (api/v2/secrets.Handler).
//
// The vault is created empty and is then given ONE value: the project's
// `secrets_header_value` (#408). The legacy runtime additionally stores an
// approle blob in centry.project.secrets_json; that column stays dead here, its
// only occurrence in Go being the sqlc struct field, so this reproduces the
// half with a reader.
//
// The write is delegated rather than reimplemented. secrets.Handler is the only
// code that mints a vault key, and it alone knows whether SECRETS_MASTER_KEY
// wraps it; a second minter would write vaults that handler cannot open, and it
// never overwrites an unreadable vault, so the project would 500 for ever.
func createProjectSecrets(ctx context.Context, p *Provisioner, state *provisionState) error {
	if p.vault == nil {
		// Provision refuses a Provisioner with no vault, so this is unreachable
		// through it. Deprovision reaches the remove half with the same field,
		// and a step that silently did nothing is the shape #373 was.
		return errors.New("project vault bootstrapper is not configured")
	}
	if err := p.vault.EnsureProjectVault(ctx, state.projectIDString()); err != nil {
		return fmt.Errorf("create project secrets vault: %w", err)
	}
	// The `X-SECRET` value (#408). The vault is created empty, and an empty
	// vault is what made the value guessable: the legacy check_secret_header
	// reads `secrets.get("secrets_header_value", "secret")`, so a project that
	// never set one accepts the literal string "secret" on the version-details
	// route. Writing a random value here removes that state for every project
	// created from now on; secrets.BackfillProjectSecretsHeaderValues removes
	// it for the projects that already exist.
	//
	// IT IS PART OF THIS STEP AND NOT A STEP OF ITS OWN. The value has no
	// meaning without the vault that holds it, and one step means one
	// compensation: removeProjectSecrets deletes the vault rows, so the value
	// goes with them.
	written, err := p.vault.EnsureProjectSecretsHeaderValue(ctx, state.projectIDString())
	if err != nil {
		return fmt.Errorf("create project secrets header value: %w", err)
	}
	if !written {
		// Only a re-run over a vault that already holds a value reaches this,
		// and the value is kept rather than replaced. Say so: a project that
		// inherited a value is not the same as one that was given its own.
		p.logger.InfoContext(ctx, "the project vault already holds an X-SECRET value; keeping it",
			"project_id", state.projectIDString())
	}
	seedProjectDefaultModel(ctx, p, state)
	return nil
}

// seedProjectDefaultModel copies the platform default model into the vault
// this step just created (#6826). It is part of this step for the reason the
// X-SECRET value is: it has no meaning without the vault, and
// removeProjectSecrets removes it with the vault.
//
// A failure is logged and does not fail the step. The project still reads the
// platform default at request time, so the seed is a convenience and not a
// requirement; failing a whole tenant over it would be the worse outcome.
func seedProjectDefaultModel(ctx context.Context, p *Provisioner, state *provisionState) {
	if p.defaultModels == nil {
		return
	}
	if err := p.defaultModels.SeedProjectModelDefault(ctx, state.projectID); err != nil {
		p.logger.WarnContext(ctx, "the platform default model was not copied to the new project; it reads the platform default at request time",
			"project_id", state.projectIDString(), "err", err)
	}
}

// removeProjectSecrets deletes the vault, and with it the `X-SECRET` value
// createProjectSecrets sealed in it (#408).
//
// The delete is what compensates BOTH halves of the step. The value lives in
// centry.secrets_data, which RemoveProjectVault deletes in the same
// transaction as centry.secrets_key, so a compensated project has no vault and
// no value rather than a vault holding a credential nothing can reach.
//
// Removing an absent vault is success, so this is safe for a step that failed
// before it created anything.
func removeProjectSecrets(ctx context.Context, p *Provisioner, state *provisionState) error {
	if p.vault == nil || state.projectID.IsZero() {
		return nil
	}
	if err := p.vault.RemoveProjectVault(ctx, state.projectIDString()); err != nil {
		return fmt.Errorf("remove project secrets vault: %w", err)
	}
	return nil
}

/* ── artifact_buckets ──────────────────────────────────────────────────── */

// createArtifactBuckets creates the project's `reports` and `tasks` buckets.
//
// internal/application/artifactbootstrap already ports this step exactly, and
// its own doc comment records that nothing calls it because no project-creation
// path existed: "every project created after this migration ships has no system
// buckets". This is that call site.
//
// The bucket names are metadata rows rather than physical MinIO buckets — the
// S3 backend keys one configured bucket by project prefix — but the artifacts
// HTTP API answers 404 for a bucket with no row, so the rows are what make a new
// project's artifact surface reachable.
//
// The dependency is optional: a deployment with artifacts disabled configures no
// bootstrapper, and the step then reports success without doing anything rather
// than failing provisioning over a subsystem that deployment does not run.
func createArtifactBuckets(ctx context.Context, p *Provisioner, state *provisionState) error {
	if p.buckets == nil {
		return nil
	}
	if err := p.buckets.BootstrapProjectBuckets(ctx, state.projectIDString()); err != nil {
		return fmt.Errorf("bootstrap project buckets: %w", err)
	}
	return nil
}

func removeArtifactBuckets(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.projectID.IsZero() {
		return nil
	}
	if p.buckets == nil {
		// No object store is configured, so nothing can purge the bytes. A
		// project with no live bucket has nothing to purge. A project WITH one
		// must not report this step as done: its bytes stay in storage.
		live, err := p.liveBucketCount(ctx, state.projectID)
		if err != nil {
			return err
		}
		if live > 0 {
			return fmt.Errorf("teardown project buckets: %d live bucket(s) and no object store to purge them", live)
		}
		return nil
	}
	if err := p.buckets.TeardownProjectBuckets(ctx, state.projectIDString()); err != nil {
		return fmt.Errorf("teardown project buckets: %w", err)
	}
	return nil
}

// liveBucketCount counts the project's artifact buckets that are not
// soft-deleted. A deployment without the storage schema has none.
func (p *Provisioner) liveBucketCount(ctx context.Context, projectID objectids.ProjectID) (int, error) {
	if p.pool == nil {
		return 0, nil
	}
	var present bool
	if err := p.pool.QueryRow(ctx,
		`SELECT to_regclass('elitea_storage.buckets') IS NOT NULL`,
	).Scan(&present); err != nil {
		return 0, fmt.Errorf("resolve elitea_storage.buckets: %w", err)
	}
	if !present {
		return 0, nil
	}
	// The same set TeardownProjectBuckets purges (one sqlc definition, #3530).
	live, err := sqlcgen.New(p.pool).CountProjectBucketsForTeardown(ctx, projectID)
	if err != nil {
		return 0, fmt.Errorf("count live buckets: %w", err)
	}
	return int(live), nil
}

/* ── project_admin ─────────────────────────────────────────────────────── */

// createProjectAdmin gives the project's administrators membership.
//
// NARROWED FROM THE REFERENCE, deliberately. The legacy
// `add_user_to_project_or_create` CREATES an account — in Keycloak and in
// auth_core — for an address it does not recognise, with a hardcoded temporary
// password. Minting an identity as a side effect of creating a project is not a
// behaviour this route should carry, and this platform has a dedicated invite
// surface for it (internal/api/v2/eliteacore's UsersCreate). So an address that
// matches no existing user FAILS the step.
//
// Failing is the point. Silently skipping an unknown address would answer 201
// while the administrator the caller named has no access — the "answers 200,
// provisioned nothing" shape this codebase keeps re-shipping. The whole create
// rolls back instead, and the caller sees which step failed.
//
// THE EMPTY-LIST RULE (#375). A request that names NO administrator used to
// return at once, which answered 201 for a project that had a schema, roles, a
// quota, a system user and a system token — and no human member at all.
// queries/auth_projects.sql's ListCurrentUserProjects inner-joins membership,
// so the project was absent from its own maker's list; legacyrbac's
// projectPermissions returns nothing without an assignment, so every
// default-mode route on it answered 403. The project could not be opened by
// anybody, including the person who had just created it.
//
// Issue #375 offered two rules and asked for one to be chosen and recorded.
// THE RULE CHOSEN IS: the MAKER of the project becomes its administrator when
// the request names nobody else. The alternative — refuse a create with no
// `project_admin_email` — was rejected for two reasons. It would turn a
// currently-accepted request into an error, which breaks a caller to fix a
// defect that a default can fix instead; and centry.project.owner_id already
// records the maker as the owner, so granting that same person the `admin`
// project role makes the membership table agree with a fact the project row
// already states rather than inventing a new one.
//
// The fallback applies ONLY to the empty case. A request that names
// administrators is left exactly as it was: the maker does not silently join a
// project it created for somebody else, which is the behaviour a platform
// operator onboarding a customer depends on.
//
// A request that names administrators but no ROLES takes the fallback too. The
// HTTP handler always sends `admin`, so that shape can only arrive from a
// programmatic caller; it used to grant nobody anything, and the invariant this
// step now holds is that a provisioned project always has an administrator.
func createProjectAdmin(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.request.Hidden {
		return nil
	}
	if len(state.request.AdminEmails) == 0 {
		return createOwnerMembership(ctx, p, state)
	}
	roles := state.request.AdminRoles
	if len(roles) == 0 {
		return createOwnerMembership(ctx, p, state)
	}

	for _, email := range state.request.AdminEmails {
		// Matched case-insensitively, as the legacy runtime lowercases before
		// comparing.
		tag, err := p.pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $1, account.id, role.id
FROM public.auth_core__user AS account
JOIN public.auth_core__project_role AS role
  ON role.project_id = $1 AND role.name = ANY($3::text[])
WHERE lower(account.email) = lower($2)
  AND account.suspended = false
ON CONFLICT (project_id, user_id, role_id) DO NOTHING`,
			state.projectID, email, roles,
		)
		if err != nil {
			return fmt.Errorf("assign project administrator: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// Either the address matches no active account, or the assignment
			// already existed. Distinguish them, so a re-run stays idempotent
			// while a typo still fails.
			var member bool
			if err := p.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
    FROM public.auth_core__user AS account
    JOIN public.auth_core__project_user_role AS assignment
      ON assignment.user_id = account.id AND assignment.project_id = $1
    WHERE lower(account.email) = lower($2)
)`, state.projectID, email).Scan(&member); err != nil {
				return fmt.Errorf("verify project administrator: %w", err)
			}
			if !member {
				return fmt.Errorf("%w: %s", ErrUnknownAdminEmail, email)
			}
		}
	}
	return nil
}

// ownerProjectRole is the project role the maker of a project receives when the
// request names no administrator.
//
// It is `admin` and not one of state.request.AdminRoles: those roles are what
// the caller asked for the people it NAMED, and this branch runs precisely when
// it named nobody. The role has to be the administrative one, because the
// purpose of the grant is that the maker can administer the project it just
// made — a viewer could not add the first member.
const ownerProjectRole = "admin"

// createOwnerMembership makes the maker of the project its administrator.
//
// It is the empty-`project_admin_email` branch of createProjectAdmin; see that
// function for the rule and why it was chosen.
func createOwnerMembership(ctx context.Context, p *Provisioner, state *provisionState) error {
	if !state.request.OwnerID.Valid() {
		// Provision rejects a missing owner before any step runs, so this
		// cannot be reached through it.
		return ErrOwnerRequired
	}
	// Matched on the id rather than on an address: the owner is the
	// authenticated caller that Provision was given, never a body field.
	tag, err := p.pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $1, account.id, role.id
FROM public.auth_core__user AS account
JOIN public.auth_core__project_role AS role
  ON role.project_id = $1 AND role.name = $3
WHERE account.id = $2
  AND account.suspended = false
ON CONFLICT (project_id, user_id, role_id) DO NOTHING`,
		state.projectID, state.request.OwnerID, ownerProjectRole,
	)
	if err != nil {
		return fmt.Errorf("assign project owner membership: %w", err)
	}
	if tag.RowsAffected() != 0 {
		return nil
	}
	// Either the owner has no active account, or the assignment already
	// existed. Distinguish them, so a re-run stays idempotent while an owner
	// that cannot be resolved still fails — a project whose maker cannot open
	// it is the whole defect this branch exists to prevent.
	var member bool
	if err := p.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
    FROM public.auth_core__project_user_role AS assignment
    WHERE assignment.project_id = $1 AND assignment.user_id = $2
)`, state.projectID, state.request.OwnerID).Scan(&member); err != nil {
		return fmt.Errorf("verify project owner membership: %w", err)
	}
	if !member {
		return fmt.Errorf("%w: %s", ErrUnknownOwner, state.request.OwnerID)
	}
	return nil
}

func removeProjectAdmin(ctx context.Context, p *Provisioner, state *provisionState) error {
	if state.projectID.IsZero() || state.request.Hidden {
		return nil
	}
	if len(state.request.AdminEmails) == 0 || len(state.request.AdminRoles) == 0 {
		// The branch createOwnerMembership took. Nothing to undo for a
		// Deprovision, which carries no request and therefore no owner.
		if !state.request.OwnerID.Valid() {
			return nil
		}
		if _, err := p.pool.Exec(ctx,
			`DELETE FROM public.auth_core__project_user_role
             WHERE project_id = $1 AND user_id = $2`,
			state.projectID, state.request.OwnerID,
		); err != nil {
			return fmt.Errorf("remove project owner membership: %w", err)
		}
		return nil
	}
	// Only the assignments this step could have made. The system user's own
	// assignment is removed by removeSystemUser.
	if _, err := p.pool.Exec(ctx, `
DELETE FROM public.auth_core__project_user_role AS assignment
USING public.auth_core__user AS account
WHERE assignment.project_id = $1
  AND assignment.user_id = account.id
  AND lower(account.email) = ANY($2::text[])`,
		state.projectID, lowerAll(state.request.AdminEmails),
	); err != nil {
		return fmt.Errorf("remove project administrators: %w", err)
	}
	return nil
}

// ErrUnknownAdminEmail reports a project_admin_email that matches no active
// account. The handler maps it to 400.
var ErrUnknownAdminEmail = errors.New("projectprovisioning: no active account for administrator email")

// ErrUnknownOwner reports an owner id with no active account (#375).
//
// It is NOT mapped to 400. The owner is the authenticated caller rather than a
// body field, so an owner that resolves to no account is an inconsistency
// inside the deployment and not something the caller can correct by sending a
// different request. The create is rolled back and reported as a 500.
var ErrUnknownOwner = errors.New("projectprovisioning: no active account for project owner")

func lowerAll(values []string) []string {
	lowered := make([]string, 0, len(values))
	for _, value := range values {
		lowered = append(lowered, strings.ToLower(value))
	}
	return lowered
}

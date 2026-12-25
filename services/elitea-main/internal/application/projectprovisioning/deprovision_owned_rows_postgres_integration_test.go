package projectprovisioning_test

// C1, found during the 2026-10 regression cleanup: deleting a project left
// its artifact bucket rows (three of them not even soft-deleted), the S3
// objects under p/<id>/, and rows in public.pipeline_runs, centry.social_pins,
// gateway.llm_budget_accumulators and elitea_runtime.tool_call_records. None
// of those tables carries a foreign key to centry.project, so nothing blocked
// the delete and nothing cleared them.
//
// The test seeds one row per table for the doomed project AND for a
// bystander id, deletes the project, and counts. The bystander rows prove
// the statements are scoped to the project rather than truncating.
//
// Two rows deliberately stay (review of #1026). A live bucket whose object
// purge failed is the only handle on its bytes, so it is kept for a retry.
// The budget accumulators are the spend history, like usage and audit rows.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/artifactbootstrap"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// accumulatorRows counts the budget accumulator rows of $1. They must
// survive a project delete.
const accumulatorRows = `SELECT count(*) FROM gateway.llm_budget_accumulators WHERE project_id = $1`

// purgeStore is the slice of storage.ObjectStore that TeardownProjectBuckets
// calls: List and DeleteBatch. Any other call panics on the nil embedded
// interface. DeleteBatch fails for every bucket named in failing.
type purgeStore struct {
	storage.ObjectStore
	mu      sync.Mutex
	objects map[string]map[string]bool // bucket -> keys
	failing map[string]bool
}

func newPurgeStore() *purgeStore {
	return &purgeStore{objects: map[string]map[string]bool{}, failing: map[string]bool{}}
}

func (s *purgeStore) seed(bucket, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects[bucket] == nil {
		s.objects[bucket] = map[string]bool{}
	}
	s.objects[bucket][key] = true
}

func (s *purgeStore) setFailing(bucket string, failing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing[bucket] = failing
}

func (s *purgeStore) count(bucket string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects[bucket])
}

func (s *purgeStore) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page := storage.ListPage{}
	for key := range s.objects[q.Bucket.Bucket()] {
		page.Objects = append(page.Objects, storage.ObjectInfo{Key: key})
	}
	return page, nil
}

func (s *purgeStore) DeleteBatch(_ context.Context, refs []storage.ObjectRef) (storage.BatchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := storage.BatchResult{}
	for _, ref := range refs {
		if s.failing[ref.Bucket()] {
			return result, errors.New("simulated object store timeout")
		}
		delete(s.objects[ref.Bucket()], ref.Key())
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

type bucketRepos struct {
	*repos.ArtifactBucketsRepository
	*repos.ArtifactObjectsRepository
}

// newPurgingProvisioner wires the real artifact bootstrapper, over the real
// bucket repositories, to store.
func newPurgingProvisioner(t *testing.T, pool *pgxpool.Pool, store storage.ObjectStore) *projectprovisioning.Provisioner {
	t.Helper()
	buckets, err := repos.NewArtifactBucketsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := repos.NewArtifactObjectsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	return projectprovisioning.New(pool, migrate.New(pool, platformmigrations.Files), nil,
		projectprovisioning.WithProjectVault(v2secrets.NewHandler(pool)),
		projectprovisioning.WithArtifactBuckets(
			artifactbootstrap.NewBootstrapper(bucketRepos{buckets, objects}, store)))
}

func countRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		t.Fatalf("count: %v\n%s", err, query)
	}
	return count
}

func stepFailed(steps []projectprovisioning.StepStatus, name string) bool {
	for _, status := range steps {
		if status.Step == name {
			return status.OK != nil && !*status.OK
		}
	}
	return false
}

// ownedRowTables names every table C1 lists, plus the storage tables that
// belong to a bucket or a project. Each query counts the rows of $1.
var ownedRowTables = map[string]string{
	"elitea_storage.buckets":                    `SELECT count(*) FROM elitea_storage.buckets WHERE project_id = $1`,
	"elitea_storage.objects":                    `SELECT count(*) FROM elitea_storage.objects o JOIN elitea_storage.buckets b ON b.id = o.bucket_id WHERE b.project_id = $1`,
	"elitea_storage.bucket_permissions":         `SELECT count(*) FROM elitea_storage.bucket_permissions WHERE project_id = $1`,
	"elitea_storage.project_storage_policy":     `SELECT count(*) FROM elitea_storage.project_storage_policy WHERE project_id = $1`,
	"elitea_storage.attachment_chunks":          `SELECT count(*) FROM elitea_storage.attachment_chunks WHERE project_id = $1`,
	"public.pipeline_runs":                      `SELECT count(*) FROM public.pipeline_runs WHERE project_id = ($1::uuid)::text`,
	"centry.social_pins":                        `SELECT count(*) FROM centry.social_pins WHERE project_id = $1`,
	"elitea_runtime.tool_call_records":          `SELECT count(*) FROM elitea_runtime.tool_call_records WHERE project_id = $1`,
	"elitea_runtime.http_action_rules":          `SELECT count(*) FROM elitea_runtime.http_action_rules WHERE project_id = $1`,
	"elitea_runtime.http_action_rule_audit":     `SELECT count(*) FROM elitea_runtime.http_action_rule_audit WHERE project_id = $1`,
	"elitea_runtime.db_action_rules":            `SELECT count(*) FROM elitea_runtime.db_action_rules WHERE project_id = $1`,
	"elitea_runtime.db_action_rule_audit":       `SELECT count(*) FROM elitea_runtime.db_action_rule_audit WHERE project_id = $1`,
	"elitea_runtime.approval_ledger":            `SELECT count(*) FROM elitea_runtime.approval_ledger WHERE project_id = $1`,
	"elitea_lifecycle.monitoring_consents":      `SELECT count(*) FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = $1`,
	"elitea_lifecycle.monitoring_audit_retries": `SELECT count(*) FROM elitea_lifecycle.monitoring_audit_retries WHERE tenant_project_id = $1`,
	"elitea_lifecycle.monitored_agents":         `SELECT count(*) FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = $1`,
	"elitea_runtime.inbound_webhook_directory":  `SELECT count(*) FROM elitea_runtime.inbound_webhook_directory WHERE project_id = $1`,
	"elitea_runtime.audit_export_dead_letters": `SELECT count(*) FROM elitea_runtime.audit_export_dead_letters WHERE project_id = $1
	    OR (event #>> '{tenant,project_id}') = ($1::uuid)::text`,
}

func seedProjectOwnedRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID) {
	t.Helper()
	statements := []string{
		// A live user bucket, a soft-deleted one, and an object row.
		`INSERT INTO elitea_storage.buckets (project_id, name, bucket_type) VALUES ($1, 'user-bucket', 'local')`,
		`INSERT INTO elitea_storage.buckets (project_id, name, bucket_type, deleted_at) VALUES ($1, 'gone-bucket', 'local', now())`,
		`INSERT INTO elitea_storage.objects (bucket_id, key, byte_length)
		 SELECT id, 'a.txt', 1 FROM elitea_storage.buckets WHERE project_id = $1 AND name = 'user-bucket'`,
		`INSERT INTO elitea_storage.bucket_permissions (project_id, user_id, bucket, permissions) VALUES ($1, '00000000-0000-0000-0000-000000000001', 'user-bucket', ARRAY['read'])`,
		`INSERT INTO elitea_storage.project_storage_policy (project_id) VALUES ($1)`,
		`INSERT INTO elitea_storage.attachment_chunks (project_id, conversation_id, file_id, chunk_index, total_chunks, file_name, bytes)
		 VALUES ($1, 'c', 'f', 0, 1, 'f.txt', '\x00')`,
		`INSERT INTO public.pipeline_runs (execution_id, project_id, application_id, version_id, conversation_uuid, origin)
		 VALUES ('exec-' || ($1::uuid)::text, ($1::uuid)::text, '00000000-0000-0000-0000-000000000005'::uuid, '00000000-0000-0000-0000-000000000009'::uuid, gen_random_uuid()::text, 'manual')`,
		`INSERT INTO centry.social_pins (entity, user_id, project_id, entity_id, created_at, updated_at) VALUES ('application', '00000000-0000-0000-0000-000000000001', $1, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		`INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end)
		 VALUES ($1::uuid, 'project', ($1::uuid)::text, date_trunc('month', now()), date_trunc('month', now()) + interval '1 month')`,
		`INSERT INTO elitea_runtime.tool_call_records (project_id, source, source_ref, tool_name, started_at)
		 VALUES ($1::uuid, 'agent_turn', 'ref-' || ($1::uuid)::text, 'search', now())`,
		`INSERT INTO elitea_runtime.http_action_rules (project_id, name, origin, path_template, method, configuration_id, toolkit, tool, created_by, updated_by)
		 VALUES ($1::uuid, 'orders.lookup', 'https://api.example.com', '/v1/orders', 'GET', '00000000-0000-0000-0000-000000000000', 'openapi', 'get_order', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001')`,
		`INSERT INTO elitea_runtime.http_action_rule_audit (rule_id, revision, project_id, actor_id, action, rule_json)
		 SELECT id, 1, project_id, '00000000-0000-0000-0000-000000000001', 'create', '{}'::jsonb FROM elitea_runtime.http_action_rules WHERE project_id = $1::uuid`,
		`INSERT INTO elitea_runtime.db_action_rules (project_id, name, configuration_id, dialect, database_name, mode, created_by, updated_by)
		 VALUES ($1::uuid, 'warehouse.read', '00000000-0000-0000-0000-000000000001', 'postgres', 'analytics', 'read', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001')`,
		`INSERT INTO elitea_runtime.db_action_rule_audit (rule_id, revision, project_id, actor_id, action, rule_json)
		 SELECT id, 1, project_id, '00000000-0000-0000-0000-000000000001', 'create', '{}'::jsonb FROM elitea_runtime.db_action_rules WHERE project_id = $1::uuid`,
		// An approval decision of the project (shared 0315: deleted in the
		// decision transaction, issue 2484).
		`INSERT INTO elitea_runtime.approval_ledger (project_id, execution_id, interrupt_id, path, phase, outcome, actor_kind, actor_user_guid, audit_event_id)
		 VALUES ($1::uuid, 'exec-al-' || ($1::uuid)::text, 'i-1', 'root', 'decision', 'approved', 'user', '00000000-0000-0000-0000-000000000001', gen_random_uuid())`,
		// The consent to score agents from chat history and the watch list
		// (shared 0410, issue 4129): the consent table is append-only, and a
		// project delete must still remove its rows, so that a project created
		// later with the same id does not start with a grant.
		`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES ($1, 'granted', '00000000-0000-0000-0000-000000000001')`,
		`INSERT INTO elitea_lifecycle.monitoring_audit_retries (consent_id, tenant_project_id, decided_by)
		 SELECT id, tenant_project_id, '00000000-0000-0000-0000-000000000001' FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = $1 LIMIT 1`,
		`INSERT INTO elitea_lifecycle.monitored_agents (tenant_project_id, application_id, mode) VALUES ($1, '00000000-0000-0000-0000-000000000005'::uuid, 'live')`,
		// The directory row of an inbound webhook of the project (shared 0419).
		`INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES (gen_random_uuid(), $1)`,
		// Two export dead letters of the project (shared 0310): the insert
		// names no project, as a replica of the previous release writes
		// it, so the trigger derives it from the envelope.
		`INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
		 SELECT 'run_step:' || ($1::uuid)::text || n, gen_random_uuid()::text, 'webhook', '422', 5,
		        jsonb_build_object('source', 'run_step', 'tenant', jsonb_build_object('project_id', $1::uuid))
		   FROM generate_series(1, 2) AS n`,
	}
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement, projectID); err != nil {
			t.Fatalf("seed project %s: %v\n%s", projectID, err, statement)
		}
	}
}

func countOwnedRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(ownedRowTables))
	for table, query := range ownedRowTables {
		var count int
		if err := pool.QueryRow(ctx, query, projectID).Scan(&count); err != nil {
			t.Fatalf("count %s for project %s: %v", table, projectID, err)
		}
		counts[table] = count
	}
	return counts
}

func TestDeprovisionRemovesTheProjectOwnedRowsThatHaveNoForeignKey(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	store := newPurgeStore()
	provisioner := newPurgingProvisioner(t, pool, store)
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Owned Rows", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID
	bystander := objectids.ProjectIDFromTestNumber(100000)

	seedProjectOwnedRows(ctx, t, pool, projectID)
	seedProjectOwnedRows(ctx, t, pool, bystander)
	store.seed("user-bucket", "a.txt")
	// The monitoring runs, their turn results (with the text of a rationale) and
	// the evidence of the project live in its tenant schema (tenant 0265, 0271,
	// issue 4131): they must go with it, not stay under the id.
	schema := projectSchemaName(projectID)
	for _, statement := range []string{
		`INSERT INTO ` + schema + `.monitoring_runs (application_id, application_version_id, mode, status, judged_count)
		 VALUES ('00000000-0000-0000-0000-000000000005'::uuid, '00000000-0000-0000-0000-000000000009'::uuid, 'history', 'finished', 1)`,
		`INSERT INTO ` + schema + `.monitoring_turn_results (run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid,
		        text_digest, answering_version_id, label, status, score, rationale)
		 SELECT id, gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000009'::uuid, 'User 1', 'ok', 80, 'on topic'
		   FROM ` + schema + `.monitoring_runs`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the monitoring rows of the project: %v", err)
		}
	}
	for table, rows := range countOwnedRows(ctx, t, pool, projectID) {
		if rows == 0 {
			t.Fatalf("the seed wrote no row in %s, so the delete proves nothing there", table)
		}
	}

	if result, err := provisioner.Deprovision(ctx, projectID); err != nil {
		t.Fatalf("deprovision: %v (steps=%+v)", err, result.RollbackSteps)
	}

	for table, rows := range countOwnedRows(ctx, t, pool, projectID) {
		if rows != 0 {
			t.Errorf("%s kept %d row(s) of the deleted project %s", table, rows, projectID)
		}
	}
	for table, rows := range countOwnedRows(ctx, t, pool, bystander) {
		if rows == 0 {
			t.Errorf("%s lost the bystander project's rows: the delete is not scoped", table)
		}
	}
	for _, table := range []string{"monitoring_runs", "monitoring_turn_results"} {
		if countRows(ctx, t, pool, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, schema, table) != 0 {
			t.Errorf("%s.%s outlived the deleted project", schema, table)
		}
	}
	if store.count("user-bucket") != 0 {
		t.Errorf("the object store kept %d object(s) of the deleted project", store.count("user-bucket"))
	}
	// The spend history outlives the project, like usage and audit rows.
	if got := countRows(ctx, t, pool, accumulatorRows, projectID); got != 1 {
		t.Errorf("budget accumulator rows of the deleted project = %d, want the 1 kept as history", got)
	}
}

// A bucket whose object purge fails keeps its row and its object rows, so a
// retry can still find and purge its bytes. The delete reports the residue
// instead of answering success.
func TestDeprovisionKeepsABucketWhosePurgeFailed(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	store := newPurgeStore()
	provisioner := newPurgingProvisioner(t, pool, store)
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Purge Fails", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID
	for _, statement := range []string{
		`INSERT INTO elitea_storage.buckets (project_id, name, bucket_type) VALUES ($1, 'docs', 'local')`,
		`INSERT INTO elitea_storage.objects (bucket_id, key, byte_length)
		 SELECT id, 'a.txt', 1 FROM elitea_storage.buckets WHERE project_id = $1 AND name = 'docs'`,
	} {
		if _, err := pool.Exec(ctx, statement, projectID); err != nil {
			t.Fatal(err)
		}
	}
	store.seed("docs", "a.txt")
	store.setFailing("docs", true)

	result, err := provisioner.Deprovision(ctx, projectID)
	if !errors.Is(err, projectprovisioning.ErrArtifactsNotRemoved) {
		t.Fatalf("deprovision with a failed purge = %v, want ErrArtifactsNotRemoved", err)
	}
	if !stepFailed(result.RollbackSteps, projectprovisioning.StepArtifactBuckets) {
		t.Errorf("artifact_buckets step is not reported failed: %+v", result.RollbackSteps)
	}
	if got := countRows(ctx, t, pool, `SELECT count(*) FROM centry.project WHERE id = $1`, projectID); got != 0 {
		t.Fatalf("project row survived: %d", got)
	}
	liveDocs := `SELECT count(*) FROM elitea_storage.buckets WHERE project_id = $1 AND name = 'docs' AND deleted_at IS NULL`
	if got := countRows(ctx, t, pool, liveDocs, projectID); got != 1 {
		t.Fatalf("live 'docs' bucket rows = %d, want the 1 kept for a retry", got)
	}
	docsObjects := `SELECT count(*) FROM elitea_storage.objects o JOIN elitea_storage.buckets b ON b.id = o.bucket_id
		WHERE b.project_id = $1 AND b.name = 'docs'`
	if got := countRows(ctx, t, pool, docsObjects, projectID); got != 1 {
		t.Fatalf("'docs' object rows = %d, want 1", got)
	}
	// The system buckets purged cleanly, so their rows went.
	if got := countRows(ctx, t, pool, `SELECT count(*) FROM elitea_storage.buckets WHERE project_id = $1 AND name <> 'docs'`, projectID); got != 0 {
		t.Errorf("purged bucket rows left = %d, want 0", got)
	}

	// The store recovers. The project row is gone, so another delete is a 404;
	// the cleanup journal kept the purge and its next run finishes it (#1211).
	store.setFailing("docs", false)
	if _, err := provisioner.Deprovision(ctx, projectID); !errors.Is(err, projectprovisioning.ErrProjectNotFound) {
		t.Fatalf("second delete = %v, want ErrProjectNotFound", err)
	}
	if completed, err := provisioner.ResumeDeletion(ctx, projectID); err != nil || !completed {
		t.Fatalf("resume the journal: completed=%v err=%v", completed, err)
	}
	if got := countRows(ctx, t, pool, `SELECT count(*) FROM elitea_storage.buckets WHERE project_id = $1`, projectID); got != 0 {
		t.Errorf("bucket rows after the retry = %d, want 0", got)
	}
	if store.count("docs") != 0 {
		t.Errorf("object store kept %d object(s) after the retry", store.count("docs"))
	}
	var completed bool
	if err := pool.QueryRow(ctx,
		`SELECT completed_at IS NOT NULL FROM centry.project_deletions WHERE project_id = $1`, projectID).Scan(&completed); err != nil || !completed {
		t.Errorf("the journal row is not complete after the resumed purge: %v, %v", completed, err)
	}
}

// Without an object store nothing can purge the bytes. The live bucket row
// stays and the delete does not report success.
func TestDeprovisionWithoutAnObjectStoreKeepsLiveBuckets(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	provisioner := newTestProvisioner(t, pool, migrate.New(pool, platformmigrations.Files))
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "No Object Store", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_storage.buckets (project_id, name, bucket_type) VALUES ($1, 'docs', 'local')`, projectID); err != nil {
		t.Fatal(err)
	}

	result, err := provisioner.Deprovision(ctx, projectID)
	if !errors.Is(err, projectprovisioning.ErrArtifactsNotRemoved) {
		t.Fatalf("deprovision without an object store = %v, want ErrArtifactsNotRemoved", err)
	}
	if !stepFailed(result.RollbackSteps, projectprovisioning.StepArtifactBuckets) {
		t.Errorf("artifact_buckets step is not reported failed: %+v", result.RollbackSteps)
	}
	if got := countRows(ctx, t, pool, `SELECT count(*) FROM elitea_storage.buckets WHERE project_id = $1 AND deleted_at IS NULL`, projectID); got != 1 {
		t.Errorf("live bucket rows = %d, want the 1 kept", got)
	}
}

// A legal hold wins over the project deletion (owner decision 2026-12-06,
// issue 2484): the approval rows a hold covers stay at Deprovision, the rest
// go in the decision transaction, and the retention sweep deletes the kept
// rows once the hold is released.
func TestDeprovisionKeepsHeldApprovalRowsUntilTheHoldIsReleased(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	provisioner := newPurgingProvisioner(t, pool, newPurgeStore())
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Held Approvals", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID
	for _, row := range []struct {
		execution string
		actor     int64
	}{{"exec-held-1", 4242}, {"exec-held-2", 4242}, {"exec-free", 4343}} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.approval_ledger (project_id, execution_id, interrupt_id, path, phase, outcome, actor_kind, actor_user_guid, audit_event_id)
VALUES ($1, $2, 'i-1', 'root', 'decision', 'approved', 'user', $3, gen_random_uuid())`, projectID, row.execution, objectids.UserIDFromTestNumber(uint64(row.actor))); err != nil {
			t.Fatal(err)
		}
	}
	var hold objectids.ObjectID
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000004242', 'case', '00000000-0000-0000-0000-000000000001') RETURNING id`).Scan(&hold); err != nil {
		t.Fatal(err)
	}

	if result, err := provisioner.Deprovision(ctx, projectID); err != nil {
		t.Fatalf("deprovision: %v (steps=%+v)", err, result.RollbackSteps)
	}
	const ledger = `SELECT count(*) FROM elitea_runtime.approval_ledger WHERE project_id = $1`
	if got := countRows(ctx, t, pool, ledger, projectID); got != 2 {
		t.Fatalf("approval rows after the delete = %d, want the 2 the hold covers", got)
	}
	if got := countRows(ctx, t, pool, ledger+` AND execution_id = 'exec-free'`, projectID); got != 0 {
		t.Fatalf("an unheld approval row outlived the project delete")
	}

	steps, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	if purged, err := steps.PurgeDeletedProjectApprovals(ctx, 100); err != nil || purged != 0 {
		t.Fatalf("purge under the hold = %d, %v; want 0", purged, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001' WHERE id = $1`, hold); err != nil {
		t.Fatal(err)
	}
	if purged, err := steps.PurgeDeletedProjectApprovals(ctx, 100); err != nil || purged != 2 {
		t.Fatalf("purge after the release = %d, %v; want 2", purged, err)
	}
	if got := countRows(ctx, t, pool, ledger, projectID); got != 0 {
		t.Fatalf("approval rows after the release = %d, want 0", got)
	}
}

// A project that used a workspace thread has a hidden workspace bucket (shared
// 0168) that every artifact read hides. Deleting the project must purge its
// objects and rows like any other bucket: before #3530 teardown never listed
// it while the "live buckets left" check counted it, so the step failed
// forever and the objects leaked.
func TestDeprovisionPurgesTheHiddenWorkspaceAndIndexBuckets(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	store := newPurgeStore()
	provisioner := newPurgingProvisioner(t, pool, store)
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Workspace Bucket", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID

	for _, bucket := range []struct{ name, kind string }{
		{"elitea-workspaces", "workspace"},
		{"index-artifacts", "system"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO elitea_storage.buckets (project_id, name, bucket_type) VALUES ($1, $2, $3)`,
			projectID, bucket.name, bucket.kind); err != nil {
			t.Fatalf("seed %s bucket: %v", bucket.name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO elitea_storage.objects (bucket_id, key, byte_length)
			SELECT id, 'segment.bundle', 1 FROM elitea_storage.buckets WHERE project_id = $1 AND name = $2`,
			projectID, bucket.name); err != nil {
			t.Fatalf("seed %s object: %v", bucket.name, err)
		}
		store.seed(bucket.name, "segment.bundle")
	}

	if result, err := provisioner.Deprovision(ctx, projectID); err != nil {
		t.Fatalf("deprovision: %v (steps=%+v)", err, result.RollbackSteps)
	}

	for _, bucket := range []string{"elitea-workspaces", "index-artifacts"} {
		if got := store.count(bucket); got != 0 {
			t.Errorf("the object store kept %d object(s) of the %s bucket", got, bucket)
		}
	}
	if got := countRows(ctx, t, pool, ownedRowTables["elitea_storage.objects"], projectID); got != 0 {
		t.Errorf("%d object row(s) survive the delete", got)
	}
	if got := countRows(ctx, t, pool, ownedRowTables["elitea_storage.buckets"], projectID); got != 0 {
		t.Errorf("%d bucket row(s) survive the delete", got)
	}
}

// A project is deleted while a run is storing results and the project's admin
// withdraws the consent. The three finish without a deadlock; the delete
// succeeds; the project's schema, consent rows and watch rows are gone; and no
// store after the delete keeps anything (the schema is not there to take it).
func TestDeprovisionWhileARunStoresResultsAndTheConsentIsWithdrawn(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	provisioner := newPurgingProvisioner(t, pool, newPurgeStore())
	for round := range 4 {
		created, err := provisioner.Provision(ctx, projectprovisioning.Request{
			Name: fmt.Sprintf("Race %d", round), OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
		})
		if err != nil {
			t.Fatalf("provision: %v", err)
		}
		projectID := created.ProjectID
		schema := projectSchemaName(projectID)
		var run objectids.ObjectID
		if err := pool.QueryRow(ctx, `INSERT INTO `+schema+`.monitoring_runs (application_id, application_version_id, mode, status)
VALUES ('00000000-0000-0000-0000-000000000005'::uuid, '00000000-0000-0000-0000-000000000009'::uuid, 'history', 'running') RETURNING id`).Scan(&run); err != nil {
			t.Fatalf("seed the run: %v", err)
		}
		watch, err := repos.NewMonitoringWatch(pool)
		if err != nil {
			t.Fatal(err)
		}
		runs := repos.NewMonitoringRuns(pool)

		var wg sync.WaitGroup
		start := make(chan struct{})
		stop := make(chan struct{})
		var deleteErr error
		wg.Add(3)
		go func() { // the run storing results until the project is gone
			defer wg.Done()
			<-start
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				score := 80.0
				_ = runs.RecordResults(ctx, fmt.Sprint(projectID), run, []agentmonitoring.TurnResult{{
					ConversationID: objectids.ConversationIDFromTestNumber(uint64(i + 1)), ConversationUUID: "00000000-0000-4000-8000-000000000001",
					QuestionGroupUUID: "00000000-0000-4000-8000-000000000002", ResponseGroupUUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
					AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Label: "User 1", Status: "ok", Score: &score, Rationale: "masked reading",
				}})
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _, _ = watch.AppendConsent(ctx, projectID, "revoked", objectids.UserIDFromTestNumber(1), "", time.Time{})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, deleteErr = provisioner.Deprovision(ctx, projectID)
			close(stop)
		}()
		close(start)
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("round %d: deadlock between the store, the withdrawal and the project delete", round)
		}
		if deleteErr != nil {
			t.Fatalf("round %d: deprovision: %v", round, deleteErr)
		}
		if countRows(ctx, t, pool, `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, schema) != 0 {
			t.Errorf("round %d: the schema of the deleted project is still there", round)
		}
		// A withdrawal that lost the race to the delete may leave its one row (a
		// revoked row can only withhold consent); a watch row or a grant never stays.
		if n := countRows(ctx, t, pool, `SELECT count(*) FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = $1`, projectID); n != 0 {
			t.Errorf("round %d: %d watch rows outlived the project", round, n)
		}
		if n := countRows(ctx, t, pool, `SELECT count(*) FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = $1 AND state = 'granted'`, projectID); n != 0 {
			t.Errorf("round %d: a grant outlived the project", round)
		}
	}
}

// The drop of the schema loses a deadlock against a writer of the project and
// is tried again. The writer holds one table of the schema; when the drop waits
// for it, the writer asks for a table the drop already holds. Its own deadlock
// check is set far away, so PostgreSQL ends the drop.
func TestDeprovisionTriesTheSchemaDropAgainAfterADeadlock(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	provisioner := newPurgingProvisioner(t, pool, newPurgeStore())
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Deadlock", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	schema := projectSchemaName(created.ProjectID)

	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `SET LOCAL deadlock_timeout = '50s'`); err != nil {
		t.Fatalf("set the deadlock timeout: %v", err)
	}
	if _, err := writer.Exec(ctx, `LOCK TABLE `+schema+`.monitoring_runs IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatalf("hold a table: %v", err)
	}
	deleted := make(chan error, 1)
	go func() {
		_, err := provisioner.Deprovision(ctx, created.ProjectID)
		deleted <- err
	}()

	// A table of the schema that the waiting drop already holds.
	var held string
	for held == "" {
		err := pool.QueryRow(ctx, `
SELECT c.relname FROM pg_locks l
JOIN pg_class c ON c.oid = l.relation AND c.relkind = 'r'
JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = $1
WHERE l.granted AND l.mode = 'AccessExclusiveLock'
  AND l.pid IN (SELECT pid FROM pg_locks WHERE NOT granted AND mode = 'AccessExclusiveLock'
                AND relation = $2::regclass)
LIMIT 1`, schema, schema+".monitoring_runs").Scan(&held)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("look for the waiting drop: %v", err)
		}
		if held == "" {
			select {
			case err := <-deleted:
				t.Fatalf("the delete ended before it met the writer: %v", err)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	if _, err := writer.Exec(ctx, `LOCK TABLE `+schema+`.`+pgx.Identifier{held}.Sanitize()+` IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatalf("the writer was ended instead of the drop: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := <-deleted; err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	if countRows(ctx, t, pool, `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, schema) != 0 {
		t.Error("the schema of the deleted project is still there")
	}
}

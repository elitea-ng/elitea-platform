package repos

// The run step records (ADR-0042 decisions 1, 2 and 4, issue #1499) against
// a REAL migrated database: a run's steps chained in arrival order, a retried
// report's step_ids skipped, a toolkit's evidence_fields applied, a rewritten
// row named by the verifier, the anchor written with the governed profile
// off, and the retention sweeps deleting content and runs past their maxima
// while a legal-held run survives. It SKIPS without ELITEA_TEST_DATABASE_URL;
// each case asserts rows a skip could not have produced.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// memEvidence is an in-memory runevidence.ContentStore.
type memEvidence struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (m *memEvidence) Put(_ context.Context, key string, body []byte, _ string, _ []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = append([]byte(nil), body...)
	return nil
}

func (m *memEvidence) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.objects[key], nil
}

func (m *memEvidence) Delete(_ context.Context, keys []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		delete(m.objects, key)
	}
	return nil
}

func (m *memEvidence) has(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[key]
	return ok
}

const (
	stepToolA     = "0192f0c1-7b6e-7c3a-8f00-0000000000a1"
	stepToolB     = "0192f0c1-7b6e-7c3a-8f00-0000000000a2"
	stepRetrieval = "0192f0c1-7b6e-7c3a-8f00-0000000000a3"
	stepOutput    = "0192f0c1-7b6e-7c3a-8f00-0000000000a4"
)

func reportedStep(id string, kind runevidence.Kind, offset time.Duration) runevidence.StepInput {
	at := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC).Add(offset)
	return runevidence.StepInput{StepID: id, Kind: kind, StartedAt: at, EndedAt: at.Add(250 * time.Millisecond)}
}

// twoToolsAndARetrieval is the reported run: two tool calls of toolkit 17
// (whose evidence_fields keeps "id") and one retrieval.
func twoToolsAndARetrieval() []runevidence.StepInput {
	a := reportedStep(stepToolA, runevidence.KindToolCall, 0)
	a.Name, a.ToolkitID, a.SummaryJSON = "search", "17", `{"status":"ok","latency_ms":1.5e2}`
	a.Inputs = &runevidence.ContentInput{Bytes: []byte(`{"query":"q"}`), MediaType: runevidence.MediaJSON}
	a.Outputs = &runevidence.ContentInput{Bytes: []byte(`{"id":7,"ssn":"123-45-6789"}`), MediaType: runevidence.MediaJSON}
	b := reportedStep(stepToolB, runevidence.KindToolCall, time.Second)
	b.Name, b.ToolkitID = "fetch", "17"
	b.Outputs = &runevidence.ContentInput{Bytes: []byte("plain text result"), MediaType: runevidence.MediaText}
	r := reportedStep(stepRetrieval, runevidence.KindRetrieval, 2*time.Second)
	r.Retrieval = &runevidence.Retrieval{IndexName: "docs", Query: "what", TopK: 2, FiltersJSON: `{"lang":"en"}`,
		Documents: []runevidence.Document{{DocumentID: "d1", Source: "s3://x", Score: 0.91, Rank: 1}, {DocumentID: "d2", Score: 0.5, Rank: 2}}}
	return []runevidence.StepInput{a, b, r}
}

func setUpRunSteps(t *testing.T) (*pgxpool.Pool, *RunSteps, *runevidence.Service, *memEvidence) {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	content := &memEvidence{objects: map[string][]byte{}}
	service, err := runevidence.NewService(store, content, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE SCHEMA IF NOT EXISTS p_00000000000000000000000000000003`,
		`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000003.elitea_tools (id integer PRIMARY KEY, settings jsonb)`,
		`INSERT INTO p_00000000000000000000000000000003.elitea_tools (id, settings, created_at) VALUES (17, '{"evidence_fields":["id"]}', (now() AT TIME ZONE 'utc')), (18, '{"evidence_fields":"id"}', (now() AT TIME ZONE 'utc'))
		     ON CONFLICT (id) DO UPDATE SET settings = EXCLUDED.settings`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed toolkits: %v", err)
		}
	}
	return pool, store, service, content
}

// asReplica runs statement with triggers off: how a tamperer with table
// access, or a test backdating a row, bypasses the append-only trigger.
func asReplica(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, `SET session_replication_role = DEFAULT`) }()
	if _, err := conn.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func verifyRun(t *testing.T, store *RunSteps, projectID objectids.ProjectID, runID string) *runevidence.Break {
	t.Helper()
	ctx := context.Background()
	head, err := store.Head(ctx, objectids.ProjectIDFromTestNumber(uint64(projectID)), runID)
	if err != nil {
		t.Fatal(err)
	}
	records, err := store.Steps(ctx, objectids.ProjectIDFromTestNumber(uint64(projectID)), runID)
	if err != nil {
		t.Fatal(err)
	}
	return runevidence.VerifyChain(records, head.LastSeq, head.LastHash)
}

func TestRunStepsPersistChainAndVerify(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-1", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))

	n, err := service.Report(ctx, "exec-rs-1", 1, twoToolsAndARetrieval())
	if err != nil || n != 3 {
		t.Fatalf("report: n=%d err=%v", n, err)
	}
	records, err := store.Steps(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-1")
	if err != nil || len(records) != 3 {
		t.Fatalf("steps: %d %v", len(records), err)
	}
	wantKinds := []runevidence.Kind{runevidence.KindToolCall, runevidence.KindToolCall, runevidence.KindRetrieval}
	for i, r := range records {
		if r.Seq != int64(i+1) || r.Kind != wantKinds[i] || r.ProjectID != objectids.ProjectIDFromTestNumber(3) || r.ApplicationID == nil || *r.ApplicationID != objectids.ApplicationIDFromTestNumber(31) ||
			r.Actor != "user:actor-1" || len(r.Hash) != 32 {
			t.Fatalf("record %d = %+v", i, r)
		}
	}
	if !bytes.Equal(records[0].PrevHash, runevidence.ZeroHash) || !bytes.Equal(records[1].PrevHash, records[0].Hash) {
		t.Fatal("the steps are not chained in arrival order")
	}

	// evidence_fields: toolkit 17 keeps "id" of a JSON result; its text
	// result cannot be filtered field by field and is not stored.
	first, second := records[0], records[1]
	kept := content.objects[first.Outputs.ObjectKey]
	if !first.Outputs.Filtered || string(kept) != `{"id":7}` || first.Outputs.OriginalSize != 28 {
		t.Fatalf("filtered outputs: %+v %s", first.Outputs, kept)
	}
	if digest := sha256.Sum256(kept); !bytes.Equal(first.Outputs.Digest, digest[:]) {
		t.Fatal("the digest is not the stored bytes'")
	}
	if !second.Outputs.Filtered || second.Outputs.Digest != nil || second.Outputs.ObjectKey != "" {
		t.Fatalf("an unfilterable result was stored: %+v", second.Outputs)
	}
	if first.Inputs.Filtered || string(content.objects[first.Inputs.ObjectKey]) != `{"query":"q"}` {
		t.Fatalf("inputs: %+v", first.Inputs)
	}
	if first.Inputs.ObjectKey != "3/runs/exec-rs-1/"+stepToolA+"/inputs" {
		t.Fatalf("object key %q", first.Inputs.ObjectKey)
	}
	if records[2].Retrieval == nil || !bytes.Contains(records[2].Retrieval, []byte(`"d2"`)) {
		t.Fatalf("retrieval = %s", records[2].Retrieval)
	}
	if b := verifyRun(t, store, pn(3), "exec-rs-1"); b != nil {
		t.Fatalf("a fresh run does not verify: %+v", b)
	}

	// A retried report: its stored step_ids are skipped, the new step lands
	// at seq 4 on the same chain.
	retry := append(twoToolsAndARetrieval(), reportedStep(stepOutput, runevidence.KindOutput, 3*time.Second))
	retry[3].CitedStepIDs, retry[3].CitedDocumentIDs = []string{stepRetrieval}, []string{"d1"}
	if n, err := service.Report(ctx, "exec-rs-1", 1, retry); err != nil || n != 1 {
		t.Fatalf("retry: n=%d err=%v", n, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.run_steps WHERE run_id = 'exec-rs-1'`).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("rows after retry: %d %v", rows, err)
	}
	if b := verifyRun(t, store, pn(3), "exec-rs-1"); b != nil {
		t.Fatalf("the run does not verify after a retry: %+v", b)
	}

	// The append-only trigger refuses a rewrite of a chained column.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_steps SET name = 'other' WHERE run_id = 'exec-rs-1' AND seq = 2`); err == nil {
		t.Fatal("a chained column was rewritten")
	}

	// Anchoring with the governed profile off (no admission profile row):
	// the head lands in the tenant's security audit chain.
	if err := store.Anchor(ctx, "exec-rs-1"); err != nil {
		t.Fatal(err)
	}
	var (
		eventType, partition string
		chainHead            string
		chainLength          int64
	)
	if err := pool.QueryRow(ctx, `
SELECT event_type, partition_key, event->'data'->>'chain_head', (event->'data'->>'chain_length')::bigint
  FROM elitea_runtime.security_audit_outbox ORDER BY seq DESC LIMIT 1`).Scan(&eventType, &partition, &chainHead, &chainLength); err != nil {
		t.Fatalf("anchor row: %v", err)
	}
	head, _ := store.Head(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-1")
	if eventType != string(securityaudit.TypeRunStepsAnchored) || partition != "3" || chainLength != 4 || head.AnchoredSeq != 4 {
		t.Fatalf("anchor: %s %s %d anchored=%d", eventType, partition, chainLength, head.AnchoredSeq)
	}
	if len(chainHead) != 64 {
		t.Fatalf("chain head %q", chainHead)
	}
	// Anchoring an unchanged head writes nothing more.
	if err := store.Anchor(ctx, "exec-rs-1"); err != nil {
		t.Fatal(err)
	}
	var anchors int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`, string(securityaudit.TypeRunStepsAnchored)).Scan(&anchors)
	if anchors != 1 {
		t.Fatalf("anchors = %d", anchors)
	}

	// A tamperer who bypasses the trigger is named by the verifier.
	asReplica(t, pool, `UPDATE elitea_runtime.run_steps SET name = 'rewritten' WHERE run_id = 'exec-rs-1' AND seq = 2`)
	if b := verifyRun(t, store, pn(3), "exec-rs-1"); b == nil || b.Seq != 2 {
		t.Fatalf("tampered seq 2: %+v", b)
	}
}

func TestRunStepsRefuseAStaleGeneration(t *testing.T) {
	pool, _, service, _ := setUpRunSteps(t)
	seedEgressExecution(t, pool, "exec-rs-stale", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(context.Background(), "exec-rs-stale", 2, twoToolsAndARetrieval()); err == nil {
		t.Fatal("a report for a generation the kernel does not hold was stored")
	}
}

func TestRunStepsRetentionRespectsLegalHolds(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-old", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	seedEgressExecution(t, pool, "exec-rs-held", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(32))
	for _, run := range []string{"exec-rs-old", "exec-rs-held"} {
		if _, err := service.Report(ctx, run, 1, twoToolsAndARetrieval()); err != nil {
			t.Fatal(err)
		}
		if err := store.Anchor(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	// Both runs are ten days old; agent 32 is under a legal hold. Of each
	// run only the first tool call has stored content (rows counted below).
	old := time.Now().Add(-10 * 24 * time.Hour)
	asReplica(t, pool, `UPDATE elitea_runtime.run_steps SET recorded_at = $1`, old)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) VALUES ('agent', 3, 32, 'litigation', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.retention_policy SET max_age_days = $2 WHERE scope = 'platform' AND data_class = $1`, "step_content", 1); err != nil {
		t.Fatal(err)
	}
	gate := func(context.Context) (bool, error) { return false, nil }
	sweeper, err := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content, gate, runevidence.RetentionConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.SweepContent(ctx)
	if err != nil || stats.Expired != 1 || stats.Purged != 1 || stats.SkippedHold != 1 {
		t.Fatalf("content sweep: %+v %v", stats, err)
	}
	expired, err := store.Step(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-old", stepToolA)
	if err != nil {
		t.Fatal(err)
	}
	if expired.Status(runevidence.SideInputs) != runevidence.ContentExpired || expired.ContentExpiredPolicy != "retention.step_content:1d" ||
		content.has("3/runs/exec-rs-old/"+stepToolA+"/inputs") {
		t.Fatalf("expired step: %+v", expired)
	}
	held, _ := store.Step(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-held", stepToolA)
	if held.Status(runevidence.SideInputs) != runevidence.ContentStored || !content.has(held.Inputs.ObjectKey) {
		t.Fatalf("a held run's content was expired: %+v", held)
	}
	// Expired content leaves a chain that still verifies.
	if b := verifyRun(t, store, pn(3), "exec-rs-old"); b != nil {
		t.Fatalf("expired content broke the chain: %+v", b)
	}

	// step_record: whole runs past the maximum go, the held one stays.
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.retention_policy SET max_age_days = $2 WHERE scope = 'platform' AND data_class = $1`, "step_record", 7); err != nil {
		t.Fatal(err)
	}
	records, err := sweeper.SweepRecords(ctx)
	if err != nil || records.DeletedRuns != 1 {
		t.Fatalf("record sweep: %+v %v", records, err)
	}
	if _, err := store.Head(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-old"); err != ErrRunNotFound {
		t.Fatalf("the expired run survived: %v", err)
	}
	if b := verifyRun(t, store, pn(3), "exec-rs-held"); b != nil {
		t.Fatalf("the held run does not verify: %+v", b)
	}
}

func TestConversationDeleteExpiresItsStepContent(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	const conversation = "0192f0c1-7b6e-7c3a-8f00-00000000c0c0"
	seedEgressExecution(t, pool, "exec-rs-conv", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = $1 WHERE execution_id = 'exec-rs-conv'`, conversation); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Report(ctx, "exec-rs-conv", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ConversationRuns(ctx, objectids.ProjectIDFromTestNumber(3), conversation)
	if err != nil || len(runs) != 1 || runs[0].RunID != "exec-rs-conv" || runs[0].Steps != 3 {
		t.Fatalf("conversation runs: %+v %v", runs, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := expireConversationStepContent(ctx, tx, "3", conversation); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	step, _ := store.Step(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-conv", stepToolA)
	if step.Status(runevidence.SideInputs) != runevidence.ContentExpired || step.ContentExpiredPolicy != runevidence.PolicyConversationDeleted {
		t.Fatalf("step after the conversation delete: %+v", step)
	}
}

// The verifier reads the head and every page from one snapshot: a step
// appended between the head read and the page reads is not seen, so a run
// still reporting does not read as broken.
func TestRunStepsVerifyReadsOneSnapshot(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-live", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-live", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	appended := false
	store.afterVerifyHead = func() {
		if appended {
			return
		}
		appended = true
		if n, err := service.Report(ctx, "exec-rs-live", 1, []runevidence.StepInput{reportedStep(stepOutput, runevidence.KindOutput, 3*time.Second)}); err != nil || n != 1 {
			t.Errorf("append during verify: n=%d err=%v", n, err)
		}
	}
	result, err := store.VerifyRun(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-live")
	if err != nil {
		t.Fatal(err)
	}
	if !appended || result.Break != nil || result.Verified != 3 || result.Head.LastSeq != 3 {
		t.Fatalf("verify during an append: %+v", result)
	}
	if result, err = store.VerifyRun(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-live"); err != nil || result.Break != nil || result.Verified != 4 {
		t.Fatalf("verify after the append: %+v %v", result, err)
	}
	if _, err := store.VerifyRun(ctx, objectids.ProjectIDFromTestNumber(4), "exec-rs-live"); err != ErrRunNotFound {
		t.Fatalf("another project's run: %v", err)
	}
}

// Settledness is the latest generation's state, terminal by the kernel's
// own set (QUARANTINED included): a run quarantined, or one whose older
// generation row was left non-terminal, is anchored; a running one is not.
func TestRunStepsAnchorPendingJudgesTheLatestGeneration(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	for _, run := range []string{"exec-rs-quarantined", "exec-rs-superseded", "exec-rs-running"} {
		seedEgressExecution(t, pool, run, objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
		if _, err := service.Report(ctx, run, 1, twoToolsAndARetrieval()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.execution_jobs SET state = 'QUARANTINED' WHERE execution_id = 'exec-rs-quarantined'`); err != nil {
		t.Fatal(err)
	}
	// Generation 1 left RUNNING, generation 2 settled.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state)
SELECT execution_id, 2, command_id || '-2', tenant_id, resource_project_id,
       projection_project_id, actor_id, principal_ref, capability_id,
       capability_version, input_bundle_id, request_digest, idempotency_scope || '-2',
       idempotency_key || '-2', 'SUCCEEDED', 'RUNNING'
  FROM elitea_runtime.execution_jobs WHERE execution_id = 'exec-rs-superseded' AND generation = 1`); err != nil {
		t.Fatalf("seed generation 2: %v", err)
	}
	n, err := store.AnchorPending(ctx, 10)
	if err != nil || n != 2 {
		t.Fatalf("anchored %d: %v", n, err)
	}
	for run, want := range map[string]int64{"exec-rs-quarantined": 3, "exec-rs-superseded": 3, "exec-rs-running": 0} {
		head, _ := store.Head(ctx, objectids.ProjectIDFromTestNumber(3), run)
		if head.AnchoredSeq != want {
			t.Fatalf("%s anchored_seq = %d, want %d", run, head.AnchoredSeq, want)
		}
	}
}

// Settlement only marks a run; main.run_step_anchor's pass anchors it.
func TestRunStepsAnchorRoutineAnchorsRequestedRuns(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-settled", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	seedEgressExecution(t, pool, "exec-rs-unmarked", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	for _, run := range []string{"exec-rs-settled", "exec-rs-unmarked"} {
		if _, err := service.Report(ctx, run, 1, twoToolsAndARetrieval()); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.RequestAnchor(ctx, "exec-rs-settled"); err != nil {
		t.Fatal(err)
	}
	var outbox int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox`).Scan(&outbox)
	if outbox != 0 {
		t.Fatal("requesting an anchor wrote to the security audit chain")
	}
	gate := func(context.Context) (bool, error) { return false, nil }
	sweeper, err := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content, gate, runevidence.RetentionConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := sweeper.AnchorPass(ctx); err != nil || outcome != "ok" {
		t.Fatalf("anchor pass: %s %v", outcome, err)
	}
	settled, _ := store.Head(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-settled")
	unmarked, _ := store.Head(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-unmarked")
	if settled.AnchoredSeq != 3 || unmarked.AnchoredSeq != 0 {
		t.Fatalf("anchored: settled=%d unmarked=%d", settled.AnchoredSeq, unmarked.AnchoredSeq)
	}
	paused, _ := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content,
		func(context.Context) (bool, error) { return true, nil }, runevidence.RetentionConfig{}, nil)
	if outcome, _ := paused.AnchorPass(ctx); outcome != "maintenance" {
		t.Fatalf("maintenance outcome %q", outcome)
	}
}

// Only the cursors of sinks that export run_steps now hold a run's
// deletion: a stale cursor of a removed sink or a disabled stream does not.
func TestRunStepsRecordRetentionIgnoresStaleExportCursors(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-exported", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-exported", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, old); err != nil {
		t.Fatal(err)
	}
	insertRunStepsCursor(t, pool, "webhook")
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.retention_policy SET max_age_days = 7 WHERE scope = 'platform' AND data_class = 'step_record'`); err != nil {
		t.Fatal(err)
	}
	gate := func(context.Context) (bool, error) { return false, nil }
	sweep := func(sinks []string) runevidence.RetentionStats {
		sweeper, err := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content, gate, runevidence.RetentionConfig{ExportSinks: sinks}, nil)
		if err != nil {
			t.Fatal(err)
		}
		stats, err := sweeper.SweepRecords(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return stats
	}
	if stats := sweep([]string{"webhook"}); stats.DeletedRuns != 0 {
		t.Fatalf("a configured sink's cursor behind the run did not hold it: %+v", stats)
	}
	if stats := sweep([]string{"otlp"}); stats.DeletedRuns != 1 {
		t.Fatalf("a removed sink's cursor held the run: %+v", stats)
	}
}

// insertRunStepsCursor gives an operator sink record (0305) a run_steps
// position at the start of the stream, behind every step.
func insertRunStepsCursor(t *testing.T, pool *pgxpool.Pool, sink string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
WITH k AS (
    INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ($1, $1, 'operator')
    ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
    RETURNING id
)
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id)
SELECT 'run_steps', k.id, 0, 0 FROM k`, sink); err != nil {
		t.Fatal(err)
	}
}

// Deleting a sink record removes its cursors (ON DELETE CASCADE), so neither
// the expired-run listing nor DeleteRun waits for that sink any more, even
// while its name is still passed as configured.
func TestRunStepsRecordRetentionStopsWaitingForADeletedSinkRecord(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-deleted-sink", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-deleted-sink", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, old); err != nil {
		t.Fatal(err)
	}
	// DeleteRun also waits for stored content; this test is about the cursor.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_steps SET inputs_object_key = NULL, outputs_object_key = NULL`); err != nil {
		t.Fatal(err)
	}
	insertRunStepsCursor(t, pool, "webhook")
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	sinks := []string{"webhook"}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, runevidence.ExportWait{Sinks: sinks}, 10); err != nil || len(runs) != 0 {
		t.Fatalf("expired runs with the sink behind = %v, %v; want none", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-deleted-sink", cutoff, runevidence.ExportWait{Sinks: sinks}); err != nil || deleted {
		t.Fatalf("DeleteRun with the sink behind = %v, %v; want held", deleted, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_export_sinks WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, runevidence.ExportWait{Sinks: sinks}, 10); err != nil || len(runs) != 1 {
		t.Fatalf("expired runs after deleting the sink record = %v, %v; want the run", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-deleted-sink", cutoff, runevidence.ExportWait{Sinks: sinks}); err != nil || !deleted {
		t.Fatalf("DeleteRun after deleting the sink record = %v, %v; want deleted", deleted, err)
	}
}

// A key journalled and written whose row never landed is deleted an hour
// later; a persisted step leaves no journal entry; a young entry stays.
func TestRunStepsContentRetentionDeletesOrphans(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-orphan", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-orphan", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	var pending int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.run_step_content_pending`).Scan(&pending)
	if pending != 0 {
		t.Fatalf("a persisted step left %d journal entries", pending)
	}
	run, err := store.RunContext(ctx, "exec-rs-orphan", 1)
	if err != nil {
		t.Fatal(err)
	}
	// A persist that failed after its writes: journalled and written, no row.
	const (
		lostStep  = "0192f0c1-7b6e-7c3a-8f00-0000000000f1"
		youngStep = "0192f0c1-7b6e-7c3a-8f00-0000000000f2"
	)
	lost := runevidence.ContentKey(objectids.ProjectIDFromTestNumber(3), "exec-rs-orphan", lostStep, runevidence.SideOutputs)
	young := runevidence.ContentKey(objectids.ProjectIDFromTestNumber(3), "exec-rs-orphan", youngStep, runevidence.SideOutputs)
	if err := store.JournalContent(ctx, run, []runevidence.PendingContent{{Key: lost, StepID: lostStep}, {Key: young, StepID: youngStep}}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{lost, young} {
		_ = content.Put(ctx, key, []byte("x"), runevidence.MediaText, nil)
	}
	// A journal entry whose step row names the key (a retry raced the purge).
	stored := runevidence.ContentKey(objectids.ProjectIDFromTestNumber(3), "exec-rs-orphan", stepToolA, runevidence.SideInputs)
	if err := store.JournalContent(ctx, run, []runevidence.PendingContent{{Key: stored, StepID: stepToolA}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_content_pending SET created_at = now() - interval '2 hours' WHERE object_key <> $1`, young); err != nil {
		t.Fatal(err)
	}
	gate := func(context.Context) (bool, error) { return false, nil }
	sweeper, err := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content, gate, runevidence.RetentionConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.SweepContent(ctx)
	if err != nil || stats.Orphans != 1 {
		t.Fatalf("content sweep: %+v %v", stats, err)
	}
	if content.has(lost) || !content.has(young) || !content.has(stored) {
		t.Fatalf("objects: lost=%v young=%v stored=%v", content.has(lost), content.has(young), content.has(stored))
	}
	var left []string
	rows, _ := pool.Query(ctx, `SELECT object_key FROM elitea_runtime.run_step_content_pending`)
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	rows.Close()
	if len(left) != 1 || left[0] != young {
		t.Fatalf("journal left %v", left)
	}
}

// Expiry before export (ADR-0058 E4.9, issue 2396): an enabled sink behind
// an expired run holds it only until the run has been expired for the
// grace; then DeleteRun deletes it and records, in the same transaction,
// one loss row for that sink with the exact number of steps it had not
// received. A disabled sink record never holds and records no loss.
func TestRunStepsExpiryGraceReleasesARunAndRecordsTheLoss(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-grace", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-grace", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	var steps int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.run_steps WHERE run_id = 'exec-rs-grace'`).Scan(&steps); err != nil || steps == 0 {
		t.Fatalf("steps %d %v", steps, err)
	}
	expiredAt := time.Now().Add(-10 * 24 * time.Hour)
	for _, sql := range []string{
		`UPDATE elitea_runtime.run_step_heads SET updated_at = $1`,
		`UPDATE elitea_runtime.run_steps SET inputs_object_key = NULL, outputs_object_key = NULL WHERE $1::timestamptz IS NOT NULL`,
	} {
		if _, err := pool.Exec(ctx, sql, expiredAt); err != nil {
			t.Fatal(err)
		}
	}
	insertRunStepsCursor(t, pool, "webhook")
	insertRunStepsCursor(t, pool, "otlp")
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET enabled = false WHERE name = 'otlp'`); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	sinks := []string{"webhook", "otlp"}
	// Within the grace (the run expired 3 days ago, the grace is 4 days).
	within := runevidence.ExportWait{Sinks: sinks, Until: cutoff.Add(-4 * 24 * time.Hour)}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, within, 10); err != nil || len(runs) != 0 {
		t.Fatalf("expired runs within the grace = %v, %v", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-grace", cutoff, within); err != nil || deleted {
		t.Fatalf("DeleteRun within the grace = %v, %v", deleted, err)
	}
	// Past the grace (2 days).
	past := runevidence.ExportWait{Sinks: sinks, Until: cutoff.Add(-2 * 24 * time.Hour)}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, past, 10); err != nil || len(runs) != 1 {
		t.Fatalf("expired runs past the grace = %v, %v", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-grace", cutoff, past); err != nil || !deleted {
		t.Fatalf("DeleteRun past the grace = %v, %v", deleted, err)
	}
	rows, err := pool.Query(ctx, `SELECT stream, sink_name, rows, signalled_at IS NULL FROM elitea_runtime.audit_export_expiry_losses`)
	if err != nil {
		t.Fatal(err)
	}
	type loss struct {
		stream, sink string
		rows         int64
		unsignalled  bool
	}
	losses, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (loss, error) {
		var l loss
		return l, r.Scan(&l.stream, &l.sink, &l.rows, &l.unsignalled)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(losses) != 1 || losses[0] != (loss{"run_steps", "webhook", steps, true}) {
		t.Fatalf("losses = %+v, want one unsignalled run_steps/webhook row of %d", losses, steps)
	}
}

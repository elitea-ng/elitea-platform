package guidswitch_test

// These tests run the audit steps of the switch on a database of the real
// migrations and read the result with the verifiers of the product.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// appendSecurity writes events of the security audit into the outbox, the way a
// server does, in one transaction.
func appendSecurity(t *testing.T, pool *pgxpool.Pool, projects ...int64) {
	t.Helper()
	ctx := context.Background()
	appender, err := securityaudit.NewPostgresAppender("test/audit")
	require.NoError(t, err)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	for _, project := range projects {
		require.NoError(t, appender.Append(ctx, tx, securityaudit.SecurityEvent{
			Type: securityaudit.TypeConfigChanged, TenantProjectID: project, Action: "config.test",
			Effect: securityaudit.EffectAllow, ResourceType: "section", ResourceID: "x",
		}))
	}
	require.NoError(t, tx.Commit(ctx))
}

// relay does what the relay and the exporter do: the rows go to the durable
// store and are marked as delivered.
func relay(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	exec(t, pool, `
INSERT INTO elitea_identity.security_audit_events (seq, partition_key, partition_seq, event_id, event_type, event, prev_hash, hash, created_at)
SELECT o.seq, o.partition_key, o.partition_seq, o.event_id, o.event_type, o.event, o.prev_hash, o.hash, o.created_at
  FROM elitea_runtime.security_audit_outbox o
 WHERE NOT EXISTS (SELECT 1 FROM elitea_identity.security_audit_events e WHERE e.seq = o.seq);
UPDATE elitea_runtime.security_audit_outbox SET stored_at = COALESCE(stored_at, now()), exported_at = COALESCE(exported_at, now())`)
}

func auditOptions(t *testing.T, pool *pgxpool.Pool) (guidswitch.Options, string) {
	t.Helper()
	o := runtimeOptions(pool, nil)
	file := filepath.Join(t.TempDir(), "mapping.csv")
	o.NoMappingFile, o.MappingFile = false, file
	o.After = guidswitch.AuditEvidenceSteps()
	o.Last = guidswitch.AuditClosingSteps()
	return o, file
}

func TestAuditOutboxMustBeDeliveredBeforeTheSwitch(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool), "an empty outbox is fine")

	appendSecurity(t, pool, 0, 1)
	err := guidswitch.CheckAuditOutbox(ctx, pool)
	require.ErrorIs(t, err, guidswitch.ErrAuditOutboxPending)
	require.Contains(t, err.Error(), "2 not stored yet")

	// Stored and not exported is pending too.
	exec(t, pool, `UPDATE elitea_runtime.security_audit_outbox SET stored_at = now()`)
	err = guidswitch.CheckAuditOutbox(ctx, pool)
	require.ErrorIs(t, err, guidswitch.ErrAuditOutboxPending)
	require.Contains(t, err.Error(), "2 not exported yet")

	relay(t, pool)
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool))
}

func TestTheKeptColumnsAreTheKeepNumberLinesOfTheList(t *testing.T) {
	var raw []map[string]any
	require.NoError(t, json.Unmarshal(platformmigrations.IDColumns, &raw))
	want := map[string]bool{}
	for _, e := range raw {
		if e["on_deleted"] != "keep-number" || (e["table"] == "centry.notifications" && e["column"] == "meta") {
			continue
		}
		key := e["scope"].(string) + " " + e["table"].(string) + "." + e["column"].(string)
		if path, _ := e["path"].(string); path != "" {
			key += " " + path
		}
		want[key] = true
	}
	got := map[string]bool{}
	for _, step := range guidswitch.AuditEvidenceSteps() {
		for _, key := range step.(guidswitch.Converter).Converts() {
			got[key] = true
		}
	}
	require.Equal(t, want, got, "a keep-number line of the list that no step claims keeps the helper tables for ever")
	require.Len(t, got, 17)
}

func TestTheSwitchClosesTheOldChainsAndTheyVerifyFromEndToEnd(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()

	// Old evidence: three rows of the admin chain, events of three partitions of
	// the security audit (the platform, a project, a project that is gone).
	for _, action := range []string{"GET /a", "GET /b", "GET /c"} {
		exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, project_id) VALUES ('api', $1, 1)`, action)
	}
	appendSecurity(t, pool, 0, 1, 1, 99)
	relay(t, pool)
	projectGUID := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)

	// Legal holds: a project, an agent of it, and a project that is gone.
	exec(t, pool, `
INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) VALUES
  ('project', 1, NULL, 'case a', 1), ('agent', 1, 2, 'case b', 1), ('project', 99, NULL, 'case c', 1)`)
	oldAdmin := scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events`)
	// A run of the held agent: evidence that the retention jobs read by project and agent.
	exec(t, pool, `INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, application_id, actor_user_id) VALUES ('run-held', 1, 2, 1)`)

	o, file := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	// The admin chain: the old rows and the closing row verify in the old
	// partition, the opening row starts the new one, and the verifier joins them.
	series, err := audit.VerifyChainSeries(ctx, pool, 0, nil)
	require.NoError(t, err)
	require.Nil(t, series.Break)
	require.True(t, series.Linked, "the first event of the new chain names the last event of the old one")
	require.Len(t, series.Reports, 2)
	require.EqualValues(t, oldAdmin+1, series.Reports[0].Checked)
	require.EqualValues(t, 1, series.Reports[1].Checked)
	require.Equal(t, guidswitch.NilGUID, series.Reports[1].Partition)
	require.Zero(t, series.Reports[0].Unchained)

	sum, err := os.ReadFile(guidswitch.SumPath(file))
	require.NoError(t, err)
	hash := strings.Fields(string(sum))[0]
	var action, code, reason, name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT action, reason_code, reason, entity_name FROM centry.audit_events WHERE action = $1`, guidswitch.ClosingAction).Scan(&action, &code, &reason, &name))
	require.Equal(t, guidswitch.ClosingReasonCode, code)
	require.Equal(t, "new_chain:"+guidswitch.NilGUID+" mapping_sha256:"+hash, reason, "the closing event names the new chain and holds the SHA-256 of the file")
	require.Equal(t, guidswitch.NilGUID, name)
	require.Equal(t, oldAdmin, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action NOT IN ($1, $2)`, guidswitch.ClosingAction, guidswitch.OpeningAction), "no old row was changed or removed")
	require.Equal(t, guidswitch.NilGUID, scalar[string](t, pool, `SELECT closed_to FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`))
	require.Equal(t, oldAdmin+1, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.audit_events_chain WHERE partition_key = '0'`))

	// The security audit: every partition ends with one closing event that names
	// its new chain, and the chain of the GUID starts with an event that names the
	// hash of the closing one.
	last := func(partition string) string {
		return scalar[string](t, pool, `SELECT event::text FROM elitea_runtime.security_audit_outbox WHERE partition_key = $1 ORDER BY partition_seq DESC LIMIT 1`, partition)
	}
	require.Contains(t, last("0"), "new_chain:"+guidswitch.NilGUID)
	require.Contains(t, last("1"), "new_chain:"+projectGUID)
	require.Contains(t, last("99"), "new_chain:none")
	require.Contains(t, last("1"), "mapping_sha256:"+hash)
	require.Contains(t, last(projectGUID), `"dataschema": "urn:elitea:security-audit:v2"`)
	require.Contains(t, last(projectGUID), `"project_guid": "`+projectGUID+`"`)
	require.NotContains(t, last(projectGUID), "tenant_project_id")
	closing := scalar[string](t, pool, `SELECT encode(hash, 'hex') FROM elitea_runtime.security_audit_outbox WHERE partition_key = '1' AND partition_seq = 3`)
	require.Contains(t, last(projectGUID), "closed_by:"+closing)
	// The real relay, not SQL, stores the new events after the switch.
	realRelay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{BacklogAlertThreshold: 100, BatchSize: 100})
	require.NoError(t, err)
	_, err = realRelay.Drain(ctx)
	require.NoError(t, err)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE stored_at IS NULL`), "the real relay took the closing and opening events")
	relay(t, pool)
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool))
	for partition, length := range map[string]int64{"0": 2, "1": 3, "99": 2, guidswitch.NilGUID: 1, projectGUID: 1} {
		for _, source := range []securityaudit.Source{securityaudit.SourceEvents, securityaudit.SourceOutbox} {
			r, err := securityaudit.VerifyPartitionAcknowledging(ctx, pool, source, partition, 1, nil)
			require.NoError(t, err)
			require.Nil(t, r.Break, "partition %s, %s", partition, source)
			require.Equal(t, length, r.Checked, "partition %s, %s", partition, source)
		}
	}

	// A writer that still names a number (until #4475) goes on the chain its
	// partition is closed to: the project's GUID, or the platform's. A project
	// that no longer exists has no chain, so its event is refused.
	appender, err := securityaudit.NewPostgresAppender("test/audit")
	require.NoError(t, err)
	appendOld := func(project int64) error {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		if err := appender.Append(ctx, tx, securityaudit.SecurityEvent{Type: securityaudit.TypeConfigChanged, TenantProjectID: project, Action: "config.test", Effect: securityaudit.EffectAllow}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	require.NoError(t, appendOld(1))
	require.NoError(t, appendOld(0))
	require.ErrorIs(t, appendOld(99), securityaudit.ErrChainClosed)
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT last_seq FROM elitea_runtime.security_audit_heads WHERE partition_key = $1`, projectGUID))
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT last_seq FROM elitea_runtime.security_audit_heads WHERE partition_key = $1`, guidswitch.NilGUID))
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT last_seq FROM elitea_runtime.security_audit_heads WHERE partition_key = '0'`), "the old chain did not move")
	for _, partition := range []string{projectGUID, guidswitch.NilGUID} {
		r, err := securityaudit.VerifyPartitionAcknowledging(ctx, pool, securityaudit.SourceOutbox, partition, 1, nil)
		require.NoError(t, err)
		require.Nil(t, r.Break)
		require.EqualValues(t, 2, r.Checked)
	}

	// The ledger of signals: one closure row for each head. Run chains: a count.
	require.Equal(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_heads`), scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_chain_closures`))

	// Legal holds: the numbers stay, so they still hold the old rows; the GUIDs
	// come beside them where the object exists.
	rows, err := pool.Query(ctx, `SELECT reason, project_id, agent_id, project_guid::text, agent_guid::text FROM elitea_runtime.legal_holds ORDER BY reason`)
	require.NoError(t, err)
	type hold struct {
		reason                 string
		project, agent         *int64
		projectGUID, agentGUID *string
	}
	holds, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hold, error) {
		var h hold
		err := r.Scan(&h.reason, &h.project, &h.agent, &h.projectGUID, &h.agentGUID)
		return h, err
	})
	require.NoError(t, err)
	require.Len(t, holds, 3)
	require.EqualValues(t, 1, *holds[0].project)
	require.Equal(t, projectGUID, *holds[0].projectGUID)
	require.Nil(t, holds[0].agentGUID)
	require.EqualValues(t, 2, *holds[1].agent)
	require.NotNil(t, holds[1].agentGUID)
	require.EqualValues(t, 99, *holds[2].project, "the number of a project that is gone is the evidence of the hold")
	require.Nil(t, holds[2].projectGUID)

	// The question the retention jobs ask of old evidence is still answered, by the
	// real reader of the run evidence, after the conversion: the hold of project 1
	// holds the run of its agent.
	steps, err := repos.ComposeRunSteps(pool)
	require.NoError(t, err)
	held, err := steps.RunHeld(ctx, "run-held")
	require.NoError(t, err)
	require.True(t, held, "an old hold still protects old evidence after the conversion")
	// And an old audit row, whose project number was not changed, is held by the number.
	require.Equal(t, 3, scalar[int](t, pool, `
SELECT count(*) FROM centry.audit_events e
 WHERE e.action LIKE 'GET %' AND EXISTS (SELECT 1 FROM elitea_runtime.legal_holds h WHERE h.released_at IS NULL AND h.scope = 'project' AND h.project_id::text = e.project_id::text)`))

	// A second run does nothing: no second closing event.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action = $1`, guidswitch.ClosingAction))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action = $1`, guidswitch.OpeningAction))
}

func TestRowsOfTheNewAdminChainAreHashedWithTheirProjectGUID(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, project_id) VALUES ('api', 'GET /old', 1)`)
	project := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	o, _ := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	// What the recorder writes after the switch: the GUID, no number.
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, project_guid) VALUES ('api', 'GET /new', $1::text::uuid)`, project)
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action) VALUES ('api', 'GET /platform')`)
	series, err := audit.VerifyChainSeries(ctx, pool, 0, nil)
	require.NoError(t, err)
	require.Nil(t, series.Break)
	require.True(t, series.Linked)
	require.EqualValues(t, 3, series.Reports[1].Checked, "the opening row and the two rows after the switch")
	require.Equal(t, "6", scalar[string](t, pool, `SELECT (centry.audit_event_canonical(e, c.partition_key, c.partition_seq)::jsonb ->> 0) FROM centry.audit_events e JOIN elitea_runtime.audit_events_chain c ON c.audit_id = e.id WHERE e.action = 'GET /new'`)[len("elitea.audit_events.v"):])

	// The GUID is part of the hash: a changed GUID is refused, and so is a number
	// that is written later.
	_, err = pool.Exec(ctx, `UPDATE centry.audit_events SET project_guid = gen_random_uuid() WHERE action = 'GET /new'`)
	require.Error(t, err)
	_, err = pool.Exec(ctx, `UPDATE centry.audit_events SET project_id = 5 WHERE action = 'GET /new'`)
	require.Error(t, err)
}

func TestTheNewAdminChainIsPrunedAfterTheOldOne(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, pool, `INSERT INTO centry.audit_events (timestamp, event_type, action, project_id) VALUES (now() - interval '40 days', 'api', 'GET /old', 1)`)
	o, _ := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	// The two rows of the switch were written now; age them for the test, with the
	// guard of the table off for the statement (a test database only).
	exec(t, pool, `ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`)
	exec(t, pool, `UPDATE centry.audit_events SET timestamp = now() - interval '30 days' WHERE action IN ($1, $2)`, guidswitch.ClosingAction, guidswitch.OpeningAction)
	exec(t, pool, `ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`)
	exec(t, pool, `INSERT INTO centry.audit_events (timestamp, event_type, action) VALUES (now() - interval '20 days', 'api', 'GET /new')`)

	retire := func() int64 {
		return scalar[int64](t, pool, `SELECT deleted FROM elitea_runtime.audit_events_retention_batch(now() - interval '10 days', 100, NULL, NULL, NULL)`)
	}
	// The first pass takes the old partition to its end (the old row and the
	// closing row) and not a row of the new one.
	require.EqualValues(t, 2, retire())
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT pruned_seq FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`))
	require.EqualValues(t, 0, scalar[int64](t, pool, `SELECT pruned_seq FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`, guidswitch.NilGUID))
	// The second one prunes the new partition the same way.
	require.EqualValues(t, 2, retire())
	require.EqualValues(t, 2, scalar[int64](t, pool, `SELECT pruned_seq FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`, guidswitch.NilGUID))

	series, err := audit.VerifyChainSeries(ctx, pool, 0, nil)
	require.NoError(t, err)
	require.Nil(t, series.Break, "both chains verify from their prune anchors")
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events`), "every row was past the cutoff")
	// A row written after the pruning goes on in the new chain and verifies.
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action) VALUES ('api', 'GET /later')`)
	series, err = audit.VerifyChainSeries(ctx, pool, 0, nil)
	require.NoError(t, err)
	require.Nil(t, series.Break)
	require.EqualValues(t, 1, series.Reports[1].Checked)
}

func TestARowThatAppearsInTheOutboxAfterTheStartRefusesTheClosing(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	appendSecurity(t, pool, 0, 1)
	relay(t, pool)
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool), "the start check passes")
	o, _ := auditOptions(t, pool)
	// A server that was not stopped writes after the start: the closing asks again.
	o.Last = append([]guidswitch.Step{lateWriter{pool: pool}}, o.Last...)
	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o)
	require.ErrorIs(t, err, guidswitch.ErrAuditOutboxPending)
	// The admin chain is its own unit and closes before the security chains are
	// asked; the security chains close in one transaction, so nothing of them was.
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%' || $1 || '%'`, guidswitch.ClosingAction),
		"no security chain was closed; the error of the run: %v; chain heads (partition, last_seq, closed_to): %v",
		err,
		column(t, pool, `SELECT partition_key || ' ' || last_seq::text || ' ' || coalesce(closed_to, '-') FROM elitea_runtime.audit_events_chain_heads ORDER BY partition_key`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_heads WHERE closed_to IS NOT NULL`))

	// The relay finishes, the run goes on and closes.
	relay(t, pool)
	o.Last = guidswitch.AuditClosingSteps()
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action = $1`, guidswitch.ClosingAction))
}

func TestTheClosingRefusesADatabaseWithoutTheStorageOfTheNewChains(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	appendSecurity(t, pool, 0, 1)
	relay(t, pool)
	exec(t, pool, `ALTER TABLE elitea_runtime.security_audit_heads DROP COLUMN closed_to`)
	o, _ := auditOptions(t, pool)
	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o)
	require.ErrorIs(t, err, guidswitch.ErrNewChainStorageMissing)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action = $1`, guidswitch.ClosingAction), "no old chain ends at a chain that nothing writes")
}

func TestAnExportBehindRefusesTheStart(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, project_id, export_txid) VALUES ('api', 'GET /a', 1, 5)`)
	exec(t, pool, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('siem', 'webhook', 'operator')`)
	exec(t, pool, `INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id) SELECT 'admin_audit', id, 0, 0 FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`)
	err := guidswitch.CheckAuditOutbox(ctx, pool)
	require.ErrorIs(t, err, guidswitch.ErrAuditExportBehind)
	exec(t, pool, `UPDATE elitea_runtime.audit_export_cursors SET last_txid = 5, last_id = (SELECT max(id) FROM centry.audit_events)`)
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool))
}

// lateWriter is a server that was not stopped: one event reaches the outbox
// after the start check passed.
type lateWriter struct{ pool *pgxpool.Pool }

func (lateWriter) Name() string { return "late-writer" }

func (lateWriter) Units(context.Context, *guidswitch.Env) ([]guidswitch.Unit, error) {
	return []guidswitch.Unit{{Key: "write", Group: 0, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		appender, err := securityaudit.NewPostgresAppender("test/late")
		if err != nil {
			return nil, err
		}
		return nil, appender.Append(ctx, tx, securityaudit.SecurityEvent{
			Type: securityaudit.TypeConfigChanged, TenantProjectID: 1, Action: "config.late", Effect: securityaudit.EffectAllow,
		})
	}}}, nil
}

// The route of the audit chain verification, over a database the switch has
// run on: it walks the old chain, then the one it is closed to, and names a
// change in either of them.
func TestTheVerifyRouteWalksBothAdminChainsAfterTheSwitch(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	for _, action := range []string{"GET /a", "GET /b"} {
		exec(t, pool, `INSERT INTO centry.audit_events (event_type, action, project_id) VALUES ('api', $1, 1)`, action)
	}
	oldRows := scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events`)
	o, _ := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	exec(t, pool, `INSERT INTO centry.audit_events (event_type, action) VALUES ('api', 'GET /later')`)

	router := chi.NewRouter()
	router.Get("/elitea_core/audit_chain_verify/administration", eliteacore.NewHandler(pool).AuditChainVerify)
	verify := func() (int, map[string]any) {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/elitea_core/audit_chain_verify/administration", nil))
		var body map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		return recorder.Code, body
	}

	code, body := verify()
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Equal(t, true, body["ok"], "%v", body)
	require.Equal(t, guidswitch.NilGUID, body["partition"], "the answer is for the chain the old one goes on in")
	// The old rows and their closing row, then the opening row and the later one.
	require.EqualValues(t, oldRows+1+2, body["checked"], "%v", body)

	// A change in the old chain is found although the walk goes on after it.
	exec(t, pool, `ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`)
	exec(t, pool, `UPDATE centry.audit_events SET action = 'GET /forged' WHERE action = 'GET /a'`)
	exec(t, pool, `ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`)
	code, body = verify()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, body["ok"], "%v", body)
	exec(t, pool, `ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`)
	exec(t, pool, `UPDATE centry.audit_events SET action = 'GET /a' WHERE action = 'GET /forged'`)
	exec(t, pool, `UPDATE centry.audit_events SET action = 'GET /changed' WHERE action = 'GET /later'`)
	exec(t, pool, `ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`)
	code, body = verify()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, false, body["ok"], "a change in the new chain: %v", body)
	require.Equal(t, guidswitch.NilGUID, body["partition"])
}

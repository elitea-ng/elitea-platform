package guidswitch_test

// These tests run the audit steps of the switch on a database of the real
// migrations and read the result with the verifiers of the product.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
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
		if e["on_deleted"] != "keep-number" {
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
	require.Len(t, got, 9)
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

	o, file := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	// The admin chain: the old rows and the closing row verify, with the real verifier.
	report, err := audit.VerifyChain(ctx, pool, 0, 0)
	require.NoError(t, err)
	require.Nil(t, report.Break)
	require.EqualValues(t, oldAdmin+1, report.Checked)
	require.Zero(t, report.Unchained)

	sum, err := os.ReadFile(guidswitch.SumPath(file))
	require.NoError(t, err)
	hash := strings.Fields(string(sum))[0]
	var action, code, reason, name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT action, reason_code, reason, entity_name FROM centry.audit_events ORDER BY id DESC LIMIT 1`).Scan(&action, &code, &reason, &name))
	require.Equal(t, guidswitch.ClosingAction, action)
	require.Equal(t, guidswitch.ClosingReasonCode, code)
	require.Equal(t, "new_chain:not_started mapping_sha256:"+hash, reason, "no storage of the new chain yet: no pointer, and the closing event holds the SHA-256 of the file")
	require.Equal(t, "not_started", name)
	require.Equal(t, oldAdmin, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action <> $1`, guidswitch.ClosingAction), "no old row was changed or removed")

	// The security audit: every partition ends with one closing event that names
	// its new chain, in the outbox and, once relayed, in the durable store.
	closing := func(partition string) (reasons string) {
		var event []byte
		require.NoError(t, pool.QueryRow(ctx, `SELECT event FROM elitea_runtime.security_audit_outbox WHERE partition_key = $1 ORDER BY partition_seq DESC LIMIT 1`, partition).Scan(&event))
		return string(event)
	}
	require.Contains(t, closing("0"), "new_chain:not_started")
	require.Contains(t, closing("1"), "new_chain:not_started")
	require.NotContains(t, closing("1"), projectGUID, "no pointer to a chain that nothing writes")
	require.Contains(t, closing("1"), "mapping_sha256:"+hash)
	// The real relay, not SQL, stores the closing events after the switch.
	realRelay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{BacklogAlertThreshold: 100, BatchSize: 100})
	require.NoError(t, err)
	_, err = realRelay.Drain(ctx)
	require.NoError(t, err)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE stored_at IS NULL`), "the real relay took the closing events")
	require.NoError(t, guidswitch.CheckAuditOutbox(ctx, pool))
	relay(t, pool)
	for partition, length := range map[int64]int64{0: 2, 1: 3, 99: 2} {
		for _, source := range []securityaudit.Source{securityaudit.SourceEvents, securityaudit.SourceOutbox} {
			r, err := securityaudit.Verify(ctx, pool, source, partition, 1)
			require.NoError(t, err)
			require.Nil(t, r.Break, "partition %d, %s", partition, source)
			require.Equal(t, length, r.Checked, "partition %d, %s: the old events and the closing one", partition, source)
		}
	}

	// Legal holds: the numbers stay, so they still hold the old rows; the GUIDs
	// come beside them where the object exists.
	rows, err := pool.Query(ctx, `SELECT reason, project_id, agent_id, project_guid::text, agent_guid::text FROM elitea_runtime.legal_holds ORDER BY id`)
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
	// The question the retention jobs ask of an old audit row is still answered.
	require.Equal(t, 3, scalar[int](t, pool, `
SELECT count(*) FROM centry.audit_events e
 WHERE e.action LIKE 'GET %' AND EXISTS (SELECT 1 FROM elitea_runtime.legal_holds h WHERE h.released_at IS NULL AND h.scope = 'project' AND h.project_id = e.project_id)`))

	// A second run does nothing: no second closing event.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.audit_events WHERE action = $1`, guidswitch.ClosingAction))
}

func TestTheClosingEventsPointAtTheNewChainOnceItIsStored(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	appendSecurity(t, pool, 0, 1, 99)
	relay(t, pool)
	exec(t, pool, `ALTER TABLE centry.audit_events ADD COLUMN project_guid uuid`)
	projectGUID := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	o, _ := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	last := func(partition string) string {
		return scalar[string](t, pool, `SELECT event::text FROM elitea_runtime.security_audit_outbox WHERE partition_key = $1 ORDER BY partition_seq DESC LIMIT 1`, partition)
	}
	require.Contains(t, last("0"), "new_chain:"+guidswitch.NilGUID)
	require.Contains(t, last("1"), "new_chain:"+projectGUID)
	require.Contains(t, last("99"), "new_chain:none")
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

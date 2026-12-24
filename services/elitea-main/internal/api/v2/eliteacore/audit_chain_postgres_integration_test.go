package eliteacore_test

// The audit chain verification route over a real centry.audit_events with
// shared migration 0206 applied on top of the bootstrap schema. Skipped
// without ELITEA_TEST_DATABASE_URL, like the audit-trail reads beside it.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

type auditChainBody struct {
	OK        bool   `json:"ok"`
	Partition string `json:"partition"`
	From      int64  `json:"from"`
	Checked   int64  `json:"checked"`
	HeadSeq   int64  `json:"head_seq"`
	Truncated bool   `json:"truncated"`
	NextFrom  *int64 `json:"next_from"`
	Unchained int64  `json:"unchained"`
	Break     *struct {
		PartitionSeq int64  `json:"partition_seq"`
		RowID        *int64 `json:"row_id"`
		Reason       string `json:"reason"`
	} `json:"break"`
	AcknowledgedBreaks []chainlink.AcknowledgedBreak `json:"acknowledged_breaks"`
}

// auditChainBase is the position of the head of the chain's partition "0"
// before a test writes: the converted catalogue holds rows already (the ones
// its own build wrote), so a test names its rows relative to it.
func auditChainBase(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var base int64
	if err := pool.QueryRow(context.Background(), `
SELECT coalesce(max(last_seq), 0) FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`).Scan(&base); err != nil {
		t.Fatalf("read the head of the chain: %v", err)
	}
	return base
}

func TestAuditChainVerifyAnswersHoldingAndBroken(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	router := auditChainRouter(eliteacore.NewHandler(pool))

	// Without the chain heads (a database before shared 0206) there is no chain
	// to verify: the verifier maps their absence to 503. The table is renamed
	// away and back, so every later step runs on the real one.
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.audit_events_chain_heads RENAME TO audit_events_chain_heads_away`); err != nil {
		t.Fatal(err)
	}
	got := auditGet(t, router, auditChainPath).Code
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.audit_events_chain_heads_away RENAME TO audit_events_chain_heads`); err != nil {
		t.Fatal(err)
	}
	if got != 503 {
		t.Fatalf("without the chain: status %d, want 503", got)
	}

	base := auditChainBase(t, pool)
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /a", statusCode: 200, durationMS: 1.5},
		{offset: time.Second, eventType: "api", action: "POST /b", statusCode: 403, durationMS: 2, isError: true},
		{offset: 2 * time.Second, eventType: "api", action: "POST /c", statusCode: 200, durationMS: 0.25},
	})

	held := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify")
	if !held.OK || held.Break != nil || held.Partition != "0" || held.From != 1 || held.Checked != base+3 || held.HeadSeq != base+3 || held.Truncated {
		t.Fatalf("intact chain: %+v", held)
	}
	paged := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath+"?limit="+strconv.FormatInt(base+2, 10)), "verify limited")
	if !paged.OK || !paged.Truncated || paged.NextFrom == nil || *paged.NextFrom != base+3 {
		t.Fatalf("paged: %+v", paged)
	}

	var rowID int64
	if err := pool.QueryRow(ctx, `SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = $1`, base+2).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET status_code = 200, is_error = false WHERE id = $1;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`, rowID); err != nil {
		t.Fatal(err)
	}
	broken := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify after tampering")
	if broken.OK || broken.Break == nil || broken.Break.PartitionSeq != base+2 || broken.Break.RowID == nil ||
		*broken.Break.RowID != rowID || broken.Checked != base+1 {
		t.Fatalf("tampered row %d: %+v (break %+v)", base+2, broken, broken.Break)
	}
}

// ADR-0058 E4.15b (issue 2665, client contract 1.119): a break an operator
// re-anchored with a valid signed link is answered ok, with the link in
// acknowledged_breaks; without one the field is absent.
func TestAuditChainVerifyListsAnAcknowledgedBreak(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	base := auditChainBase(t, pool)
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /a", statusCode: 200, durationMS: 1},
		{offset: time.Second, eventType: "api", action: "POST /b", statusCode: 403, durationMS: 2, isError: true},
		{offset: 2 * time.Second, eventType: "api", action: "POST /c", statusCode: 200, durationMS: 3},
		{offset: 3 * time.Second, eventType: "api", action: "POST /d", statusCode: 200, durationMS: 4},
	})
	keys := chainlinktest.NewKeys(t)
	router := auditChainRouter(eliteacore.NewHandler(pool, eliteacore.WithChainLinkKeys(keys)))

	raw := auditGet(t, router, auditChainPath)
	if strings.Contains(raw.Body.String(), "acknowledged_breaks") {
		t.Fatalf("an intact chain names acknowledged_breaks: %s", raw.Body)
	}
	tampered := base + 2
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET status_code = 200, is_error = false
 WHERE id = (SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = $1);
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`, tampered); err != nil {
		t.Fatal(err)
	}
	if broken := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify broken"); broken.OK || len(broken.AcknowledgedBreaks) != 0 {
		t.Fatalf("before the re-anchor: %+v", broken)
	}
	link := keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: tampered}, Ack: chainlink.Position{Sequence: tampered}})
	got := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify re-anchored")
	want := []chainlink.AcknowledgedBreak{{BreakSequence: tampered, AcknowledgedAtSequence: tampered, LinkID: link, KeyID: keys.ID}}
	if !got.OK || got.Break != nil || got.Checked != base+3 || len(got.AcknowledgedBreaks) != 1 || got.AcknowledgedBreaks[0] != want[0] {
		t.Fatalf("after the re-anchor: %+v", got)
	}
	// A page that starts after the acknowledged row skipped nothing.
	if after := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath+"?from="+strconv.FormatInt(tampered+1, 10)), "verify after the row"); !after.OK || len(after.AcknowledgedBreaks) != 0 {
		t.Fatalf("from after the range: %+v", after)
	}
}

// applySharedMigrations applies shared migration files in order, each twice:
// every one of them is idempotent.
func applySharedMigrations(t *testing.T, pool *pgxpool.Pool, files ...string) {
	t.Helper()
	for _, file := range files {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", file))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := pool.Exec(context.Background(), string(body)); err != nil {
				t.Fatalf("apply %s: %v", file, err)
			}
		}
	}
}

// ADR-0058 E11.1b (issue 2709): a chain written in forms v1 and v2, with the
// email stored on every row, crosses shared 0336. The migration records form
// v3 at the head's next position, widens the ids to 64 bits, and the chain
// verifies end to end with rows on both sides of the cut-over, including a
// row whose id is above 2^31.
func TestAuditChainVerifiesAcrossTheV3CutOverAnd64BitIDs(t *testing.T) {
	pool := newAuditHistoryPool(t)
	ctx := context.Background()
	router := auditChainRouter(eliteacore.NewHandler(pool))

	applySharedMigrations(t, pool, "0206_audit_events_chain.sql")
	seedHistoryAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /v1-a", userEmail: "ada@autotest.local", statusCode: 200, durationMS: 1},
		{offset: time.Second, eventType: "api", action: "POST /v1-b", userEmail: "bo@autotest.local", statusCode: 200, durationMS: 2},
	})
	applySharedMigrations(t, pool, "0268_admin_audit_role_use.sql", "0275_admin_audit_elevation_flag.sql",
		"0276_audit_events_chain_form_v2.sql")
	seedHistoryAuditEvents(t, pool, []seedSpan{
		{offset: 2 * time.Second, eventType: "api", action: "POST /v2", userEmail: "cy@autotest.local", statusCode: 200, durationMS: 3},
	})
	canonical := func(seq int) string {
		t.Helper()
		var c string
		if err := pool.QueryRow(ctx, `
SELECT centry.audit_event_canonical(e, l.partition_key, l.partition_seq)
  FROM elitea_runtime.audit_events_chain l JOIN centry.audit_events e ON e.id = l.audit_id
 WHERE l.partition_key = '0' AND l.partition_seq = $1`, seq).Scan(&c); err != nil {
			t.Fatalf("canonical of %d: %v", seq, err)
		}
		return c
	}
	v1Before, v2Before := canonical(1), canonical(3)
	if !strings.HasPrefix(v1Before, `["elitea.audit_events.v1"`) || !strings.HasPrefix(v2Before, `["elitea.audit_events.v2"`) {
		t.Fatalf("before 0336: %s / %s", v1Before, v2Before)
	}

	applySharedMigrations(t, pool, "0336_audit_events_chain_form_v3.sql")
	var from int64
	if err := pool.QueryRow(ctx, `
SELECT from_seq FROM elitea_runtime.audit_events_chain_forms WHERE partition_key = '0' AND form_version = 3`).Scan(&from); err != nil || from != 4 {
		t.Fatalf("form v3 cut-over: %d, %v; want the head's next position 4", from, err)
	}
	if c := canonical(1); c != v1Before {
		t.Fatalf("0336 changed a v1 text:\n%s\n%s", v1Before, c)
	}
	if c := canonical(3); c != v2Before {
		t.Fatalf("0336 changed a v2 text:\n%s\n%s", v2Before, c)
	}

	// The ids are 64-bit, and so is the sequence.
	for _, column := range []string{"id", "entity_id"} {
		var dataType string
		if err := pool.QueryRow(ctx, `
SELECT data_type FROM information_schema.columns
 WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = $1`, column).Scan(&dataType); err != nil {
			t.Fatal(err)
		}
		if dataType != "bigint" {
			t.Fatalf("centry.audit_events.%s is %s, want bigint", column, dataType)
		}
	}
	var seqType string
	if err := pool.QueryRow(ctx, `
SELECT q.data_type::text FROM pg_sequences q
 WHERE format('%I.%I', q.schemaname, q.sequencename) = pg_get_serial_sequence('centry.audit_events', 'id')`).Scan(&seqType); err != nil {
		t.Fatal(err)
	}
	if seqType != "bigint" {
		t.Fatalf("the id sequence is %s, want bigint", seqType)
	}

	// New rows: one under a 32-bit id, then one above 2^31 with a 64-bit
	// entity id. Neither stores an email.
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, actor_label, event_type, action, duration_ms, is_error)
VALUES (clock_timestamp() AT TIME ZONE 'UTC', 'scim:Entra ID', 'api', 'POST /v3-a', 1, false)`); err != nil {
		t.Fatal(err)
	}
	const above = int64(1)<<31 + 10
	if _, err := pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('centry.audit_events', 'id'), $1)`, above); err != nil {
		t.Fatal(err)
	}
	var bigID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, user_id, event_type, action, duration_ms, is_error, entity_type, entity_id)
VALUES (clock_timestamp() AT TIME ZONE 'UTC', 7, 'api', 'POST /v3-b', 1, false, 'thing', $1) RETURNING id`, above*2).Scan(&bigID); err != nil {
		t.Fatal(err)
	}
	if bigID <= above {
		t.Fatalf("id %d, want above 2^31", bigID)
	}
	if c := canonical(5); !strings.HasPrefix(c, `["elitea.audit_events.v3"`) || !strings.Contains(c, strconv.FormatInt(bigID, 10)) {
		t.Fatalf("v3 text of the 64-bit row: %s", c)
	}

	held := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify across the cut-over")
	if !held.OK || held.Break != nil || held.Checked != 5 || held.HeadSeq != 5 {
		t.Fatalf("chain across forms v1, v2 and v3: %+v (break %+v)", held, held.Break)
	}
}

// newAuditHistoryPool is the database this history test needs: the bootstrap
// schema of a deployment from before the chain, with the audit columns the
// shared migrations 0336 and 0399 add. It is not the converted catalogue, which
// has every migration applied and its own rows in the chain, so a test that
// replays 0206, 0268, 0275, 0276 and 0336 in order starts from here.
func newAuditHistoryPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf("elitea_audit_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		if _, dropErr := adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("drop database after pool open failure: %v", dropErr)
		}
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})

	initial, err := os.ReadFile(filepath.Join("..", "..", "..", "infra", "db", "migrations", "001_initial.sql"))
	if err != nil {
		t.Fatalf("read 001_initial.sql: %v", err)
	}
	if _, err := pool.Exec(ctx, string(initial)); err != nil {
		t.Fatalf("apply 001_initial.sql: %v", err)
	}
	// The readers take a row's actor label from actor_label (shared 0336,
	// ADR-0058 E11.1b); every migrated deployment has the column.
	if _, err := pool.Exec(ctx, `ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS actor_label varchar(256)`); err != nil {
		t.Fatalf("add actor_label: %v", err)
	}
	// Shared 0399 adds what an agent's step carries (ADR-0064 F.3).
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events
    ADD COLUMN via varchar(16), ADD COLUMN mcp_client varchar(128), ADD COLUMN tool varchar(128),
    ADD COLUMN plan_id varchar(64), ADD COLUMN approval_id varchar(64), ADD COLUMN critical_apply varchar(16)`); err != nil {
		t.Fatalf("add the agent columns as shared 0399 does: %v", err)
	}
	// Shared 0336 also widens id and entity_id to bigint, and the id
	// sequence with them: 001_initial.sql still creates id SERIAL, but every
	// migrated deployment pages ids above 2^31 (E11.6b's keyset cursor).
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events ALTER COLUMN id TYPE bigint, ALTER COLUMN entity_id TYPE bigint;
ALTER SEQUENCE centry.audit_events_id_seq AS bigint`); err != nil {
		t.Fatalf("widen the audit ids as shared 0336 does: %v", err)
	}
	// The naive-clock probe the dbtest template installs, after the last
	// schema statement: a writer that stores the session-local clock in a
	// `timestamp` WITHOUT time zone column fails instead of passing unread.
	if err := dbtest.InstallNaiveClockProbe(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// seedHistoryAuditEvents writes rows in the old column shape of the bootstrap
// schema (project_id, no project_guid), as a deployment before the switch did.
func seedHistoryAuditEvents(t *testing.T, pool *pgxpool.Pool, spans []seedSpan) {
	t.Helper()
	for _, span := range spans {
		userID := seedAccount(t, pool, span.userEmail)
		if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.audit_events
  (timestamp, user_id, user_email, event_type, action, http_method, status_code, duration_ms, is_error)
VALUES ($1, $2, $3, $4, $5, 'GET', $6, $7, $8)`,
			baseInstant.Add(span.offset), userID, span.userEmail, span.eventType, span.action,
			span.statusCode, span.durationMS, span.isError); err != nil {
			t.Fatalf("seed audit event: %v", err)
		}
	}
}

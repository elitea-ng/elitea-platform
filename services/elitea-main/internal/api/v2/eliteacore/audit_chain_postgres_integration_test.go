package eliteacore_test

// The audit chain verification route over a real centry.audit_events with
// shared migration 0206 applied on top of the bootstrap schema. Skipped
// without ELITEA_TEST_DATABASE_URL, like the audit-trail reads beside it.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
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

func TestAuditChainVerifyAnswersHoldingAndBroken(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	router := auditChainRouter(eliteacore.NewHandler(pool))

	// Before 0206 there is no chain to verify.
	if got := auditGet(t, router, auditChainPath).Code; got != 503 {
		t.Fatalf("before 0206: status %d, want 503", got)
	}
	migration, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", "shared", "0206_audit_events_chain.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("apply 0206: %v", err)
	}
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /a", statusCode: 200, durationMS: 1.5},
		{offset: time.Second, eventType: "api", action: "POST /b", statusCode: 403, durationMS: 2, isError: true},
		{offset: 2 * time.Second, eventType: "api", action: "POST /c", statusCode: 200, durationMS: 0.25},
	})

	held := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify")
	if !held.OK || held.Break != nil || held.Partition != "0" || held.From != 1 || held.Checked != 3 || held.HeadSeq != 3 || held.Truncated {
		t.Fatalf("intact chain: %+v", held)
	}
	paged := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath+"?limit=2"), "verify limit 2")
	if !paged.OK || !paged.Truncated || paged.NextFrom == nil || *paged.NextFrom != 3 {
		t.Fatalf("paged: %+v", paged)
	}

	var rowID int64
	if err := pool.QueryRow(ctx, `SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_seq = 2`).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET status_code = 200, is_error = false
 WHERE id = (SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_seq = 2);
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	broken := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify after tampering")
	if broken.OK || broken.Break == nil || broken.Break.PartitionSeq != 2 || broken.Break.RowID == nil ||
		*broken.Break.RowID != rowID || broken.Checked != 1 {
		t.Fatalf("tampered row 2: %+v (break %+v)", broken, broken.Break)
	}
}

// ADR-0058 E4.15b (issue 2665, client contract 1.119): a break an operator
// re-anchored with a valid signed link is answered ok, with the link in
// acknowledged_breaks; without one the field is absent.
func TestAuditChainVerifyListsAnAcknowledgedBreak(t *testing.T) {
	pool := newAuditPool(t)
	ctx := context.Background()
	applySharedMigrations(t, pool, "0206_audit_events_chain.sql", "0352_audit_chain_links.sql")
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
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET status_code = 200, is_error = false
 WHERE id = (SELECT audit_id FROM elitea_runtime.audit_events_chain WHERE partition_seq = 2);
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	if broken := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify broken"); broken.OK || len(broken.AcknowledgedBreaks) != 0 {
		t.Fatalf("before the re-anchor: %+v", broken)
	}
	link := keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: "0",
		Break: chainlink.Position{Sequence: 2}, Ack: chainlink.Position{Sequence: 2}})
	got := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath), "verify re-anchored")
	want := []chainlink.AcknowledgedBreak{{BreakSequence: 2, AcknowledgedAtSequence: 2, LinkID: link, KeyID: keys.ID}}
	if !got.OK || got.Break != nil || got.Checked != 3 || len(got.AcknowledgedBreaks) != 1 || got.AcknowledgedBreaks[0] != want[0] {
		t.Fatalf("after the re-anchor: %+v", got)
	}
	// A page that starts after the acknowledged row skipped nothing.
	if after := decodeOK[auditChainBody](t, auditGet(t, router, auditChainPath+"?from=3"), "verify from 3"); !after.OK || len(after.AcknowledgedBreaks) != 0 {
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
	pool := newAuditPool(t)
	ctx := context.Background()
	router := auditChainRouter(eliteacore.NewHandler(pool))

	applySharedMigrations(t, pool, "0206_audit_events_chain.sql")
	seedAuditEvents(t, pool, []seedSpan{
		{offset: 0, eventType: "api", action: "POST /v1-a", userEmail: "ada@autotest.local", statusCode: 200, durationMS: 1},
		{offset: time.Second, eventType: "api", action: "POST /v1-b", userEmail: "bo@autotest.local", statusCode: 200, durationMS: 2},
	})
	applySharedMigrations(t, pool, "0268_admin_audit_role_use.sql", "0275_admin_audit_elevation_flag.sql",
		"0276_audit_events_chain_form_v2.sql")
	seedAuditEvents(t, pool, []seedSpan{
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
VALUES (clock_timestamp(), 'scim:Entra ID', 'api', 'POST /v3-a', 1, false)`); err != nil {
		t.Fatal(err)
	}
	const above = int64(1)<<31 + 10
	if _, err := pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('centry.audit_events', 'id'), $1)`, above); err != nil {
		t.Fatal(err)
	}
	var bigID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, user_id, event_type, action, duration_ms, is_error, entity_type, entity_id)
VALUES (clock_timestamp(), 7, 'api', 'POST /v3-b', 1, false, 'thing', $1) RETURNING id`, above*2).Scan(&bigID); err != nil {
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

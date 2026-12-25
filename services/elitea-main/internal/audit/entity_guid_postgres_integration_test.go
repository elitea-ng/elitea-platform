package audit

// The entity GUID of an audit row (shared 0432, issue 4480) against a real
// PostgreSQL: it is hashed by the v5 chain form, a change of it breaks the
// chain, and a row of an older form verifies as before.

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const nilGUIDPartition = "00000000-0000-0000-0000-000000000000"

func TestTheEntityGUIDIsInTheHashOfTheV5ChainAndOldRowsVerify(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := range 4 {
		insertRow(t, pool, "POST /old", now.Add(time.Duration(i)*time.Second))
	}
	if series, err := VerifyChainSeries(ctx, pool, 0, nil); err != nil || series.Break != nil || series.Reports[0].Checked != 4 {
		t.Fatalf("the old chain: %+v, %v", series, err)
	}

	// The switch, as guidswitch closeAdminChain does it: '0' is closed to the
	// nil GUID, whose head starts at the hash of the last old row.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_events_chain_heads SET closed_to = $1 WHERE partition_key = '0'`, nilGUIDPartition); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key, last_hash, pruned_hash)
SELECT $1, last_hash, last_hash FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`, nilGUIDPartition); err != nil {
		t.Fatal(err)
	}

	project := objectids.ProjectIDFromTestNumber(11)
	agent := objectids.ApplicationIDFromTestNumber(21)
	link := int64(7)
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "PUT /agent", ProjectID: &project,
		EntityType: "application", EntityGUID: GUID(agent), EntityName: "Agent"})
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "chain link", ProjectID: &project,
		EntityType: "audit_chain_link", EntityID: ID(link)})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if recorder.Dropped() != 0 {
		t.Fatalf("the recorder dropped %d events", recorder.Dropped())
	}

	var guid, number *string
	if err := pool.QueryRow(ctx, `SELECT entity_guid::text, entity_id::text FROM centry.audit_events WHERE action = 'PUT /agent'`).Scan(&guid, &number); err != nil {
		t.Fatal(err)
	}
	if guid == nil || *guid != agent.String() || number != nil {
		t.Fatalf("stored entity_guid %v, entity_id %v; want the agent's GUID and no number", guid, number)
	}
	if err := pool.QueryRow(ctx, `SELECT entity_guid::text, entity_id::text FROM centry.audit_events WHERE action = 'chain link'`).Scan(&guid, &number); err != nil {
		t.Fatal(err)
	}
	if guid != nil || number == nil || *number != "7" {
		t.Fatalf("a row of a journal is named by its number: entity_guid %v, entity_id %v", guid, number)
	}

	var canonical string
	if err := pool.QueryRow(ctx, `
SELECT centry.audit_event_canonical(e, c.partition_key, c.partition_seq)
  FROM centry.audit_events e JOIN elitea_runtime.audit_events_chain c ON c.audit_id = e.id
 WHERE e.action = 'PUT /agent' AND c.partition_key = $1`, nilGUIDPartition).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(canonical, `["elitea.audit_events.v6"`) || !strings.Contains(canonical, `"`+agent.String()+`"`) {
		t.Fatalf("canonical = %s, want v6 holding the entity GUID", canonical)
	}
	series, err := VerifyChainSeries(ctx, pool, 0, nil)
	if err != nil || series.Break != nil || !series.Linked || len(series.Reports) != 2 || series.Reports[1].Checked != 2 {
		t.Fatalf("both chains: %+v, %v", series, err)
	}

	// The guard refuses a change of the hashed column.
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET entity_guid = gen_random_uuid() WHERE action = 'PUT /agent'`); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE of entity_guid: err = %v, want the append-only refusal", err)
	}
	// The owner gets past the guard; the chain shows it.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET entity_guid = gen_random_uuid() WHERE action = 'PUT /agent';
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	series, err = VerifyChainSeries(ctx, pool, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if series.Break == nil || series.Break.PartitionSeq != 1 || !strings.Contains(series.Break.Reason, "hash does not match") {
		t.Fatalf("a changed entity_guid: break %+v, want the first row of the new chain", series.Break)
	}
	if first := series.Reports[0]; first.Break != nil || first.Checked != 4 {
		t.Fatalf("the rows of the old forms must still verify: %+v", first)
	}
}

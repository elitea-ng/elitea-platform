package audit

// The admin audit chain on a database after the switch to GUIDs (ADR-0068,
// issue 4480): the old chain '0' ends with its closing event, and every new
// row, from the recorder and from raw SQL alike, goes to the chain of the nil
// GUID (a row of no project) or of its project. The tests of the old chain
// itself (its row forms, erasure, re-anchor) run on the database before the
// switch (chainTemplate) and close '0' by hand where they need the successor.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func TestAfterTheSwitchEveryNewRowIsInTheNilGUIDChainAndTheTwoChainsAreOne(t *testing.T) {
	pool := newConvertedChainPool(t, 16)
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	const (
		recorders       = 4
		eventsPerWriter = 50
		selectWriters   = 4
		rowsPerSelect   = 5
		selectsEach     = 10
	)
	var wg sync.WaitGroup
	for r := range recorders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder := NewPostgresRecorder(pool, quiet)
			for i := range eventsPerWriter {
				status, duration := int32(200), float64(i)/3
				recorder.Record(ctx, Event{EventType: "api", Action: fmt.Sprintf("POST /r%d/%d", r, i), StatusCode: &status, DurationMS: &duration})
			}
			if err := recorder.Close(ctx); err != nil {
				t.Errorf("recorder close: %v", err)
			}
			if recorder.Dropped() != 0 {
				t.Errorf("recorder dropped %d events", recorder.Dropped())
			}
		}()
	}
	for w := range selectWriters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range selectsEach {
				if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, entity_type, entity_name)
SELECT clock_timestamp() - make_interval(secs => n), 'session', 'session.start', false, 'browser_session', $1
  FROM generate_series(1, $2::int) AS n ORDER BY n`, fmt.Sprintf("writer=%d batch=%d", w, i), rowsPerSelect); err != nil {
					t.Errorf("insert select: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	// The switch wrote two events: the closing one in '0', the opening one at
	// the start of the nil GUID chain.
	want := int64(recorders*eventsPerWriter+selectWriters*selectsEach*rowsPerSelect) + 1
	var rows, distinct, lowest, highest int64
	if err := pool.QueryRow(ctx, `
SELECT count(*), count(DISTINCT l.partition_seq), min(l.partition_seq), max(l.partition_seq)
  FROM centry.audit_events e JOIN elitea_runtime.audit_events_chain l ON l.audit_id = e.id
 WHERE l.partition_key = $1`, nilGUIDPartition).Scan(&rows, &distinct, &lowest, &highest); err != nil {
		t.Fatal(err)
	}
	if rows != want || distinct != want || lowest != 1 || highest != want {
		t.Fatalf("chain positions: %d rows, %d distinct, %d..%d; want %d gap-free from 1", rows, distinct, lowest, highest, want)
	}
	var old int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_events_chain WHERE partition_key = '0'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old != 1 {
		t.Fatalf("the old chain holds %d events after the switch, want only its closing event", old)
	}
	series, err := VerifyChainSeries(ctx, pool, 0, nil)
	if err != nil || series.Break != nil || !series.Linked || len(series.Reports) != 2 ||
		series.Reports[0].Checked != 1 || series.Reports[1].Checked != want || series.Reports[1].HeadSeq != want {
		t.Fatalf("series %+v, %v; want the old chain (1) and the new one (%d) verified and linked", series, err, want)
	}
}

// The canonical form the trigger hashes is the same in every session, on the
// chain of the nil GUID too; its first row is chained to the hash of the closing
// event of '0'.
func TestTheNilGUIDChainHashesTheCanonicalFormInAnySessionAndStartsAtTheClosingHash(t *testing.T) {
	pool := newConvertedChainPool(t, 4)
	ctx := context.Background()
	at := time.Date(2026, 10, 29, 9, 30, 15, 123456000, time.UTC)
	insertRow(t, pool, "GET /one", at)
	insertRow(t, pool, "GET /two", at.Add(time.Second))

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET extra_float_digits = 3; SET TimeZone = 'Asia/Kolkata'`); err != nil {
		t.Fatal(err)
	}
	var closing []byte
	if err := conn.QueryRow(ctx, `SELECT hash FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = 1`).Scan(&closing); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `
SELECT centry.audit_event_canonical(e, l.partition_key, l.partition_seq), l.prev_hash, l.hash
  FROM elitea_runtime.audit_events_chain l JOIN centry.audit_events e ON e.id = l.audit_id
 WHERE l.partition_key = $1 ORDER BY l.partition_seq`, nilGUIDPartition)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	prev := closing
	n := 0
	for rows.Next() {
		var canonical string
		var prevHash, storedHash []byte
		if err := rows.Scan(&canonical, &prevHash, &storedHash); err != nil {
			t.Fatal(err)
		}
		if string(prevHash) != string(prev) {
			t.Fatalf("row %d prev_hash is not the previous row's hash (row 1: the closing hash of '0')", n+1)
		}
		var previous securityaudit.Hash
		copy(previous[:], prev)
		computed := securityaudit.ChainHash(previous, []byte(canonical))
		if string(computed[:]) != string(storedHash) {
			t.Fatalf("row %d: the stored hash is not ChainHash(prev, canonical); canonical %s", n+1, canonical)
		}
		if !strings.HasPrefix(canonical, `["elitea.audit_events.v6"`) {
			t.Fatalf("row %d is not of the v6 form (a row after the upgrade holds the GUID of the person): %s", n+1, canonical)
		}
		if strings.Contains(canonical, `GET /one`) && !strings.Contains(canonical, `"2026-10-29T09:30:15.123456Z"`) {
			t.Fatalf("canonical timestamp is not UTC with microseconds: %s", canonical)
		}
		prev = storedHash
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("%d rows in the nil GUID chain, want the opening event and 2", n)
	}
}

// A raw insert gets its trace identity from the trigger, and the rows that the
// switch wrote carry one too.
func TestAfterTheSwitchARawInsertGetsATraceIdentityAndTheSeriesVerifies(t *testing.T) {
	pool := newConvertedChainPool(t, 4)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events
    (timestamp, user_id, user_email, project_id, event_type, action,
     is_error, duration_ms, entity_type, entity_id, entity_name)
SELECT clock_timestamp() - make_interval(secs => n), 7, 'user@example.com', NULL, 'session', 'session.start',
       FALSE, 0, 'browser_session', n, 'provider=oidc'
  FROM generate_series(1, 3) AS n ORDER BY n`); err != nil {
		t.Fatalf("raw insert: %v", err)
	}
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "GET /kept", TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef"})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var untraced, filled, kept, total int64
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE trace_id IS NULL),
       count(*) FILTER (WHERE action = 'session.start' AND trace_id ~ '^[0-9a-f]{32}$' AND span_id ~ '^[0-9a-f]{16}$'),
       count(*) FILTER (WHERE action = 'GET /kept' AND trace_id = '0123456789abcdef0123456789abcdef' AND span_id = '0123456789abcdef'),
       count(DISTINCT trace_id)
  FROM centry.audit_events`).Scan(&untraced, &filled, &kept, &total); err != nil {
		t.Fatal(err)
	}
	// Two rows of the switch, three raw rows, one recorded row: six traces.
	if untraced != 0 || filled != 3 || kept != 1 || total != 6 {
		t.Fatalf("untraced %d (want 0), trigger-filled %d (want 3), kept %d (want 1), distinct traces %d (want 6)", untraced, filled, kept, total)
	}
	series, err := VerifyChainSeries(ctx, pool, 0, nil)
	if err != nil || series.Break != nil || !series.Linked || series.Reports[1].Checked != 5 {
		t.Fatalf("series %+v, %v; want the new chain of 5 events verified", series, err)
	}
}

// The admin audit chain is one chain for the whole platform after the switch:
// a project's row is in the nil GUID chain too, and names its project in its
// own column, which the v5 form hashes.
func TestAfterTheSwitchAProjectRowIsInTheNilGUIDChainAndNamesItsProject(t *testing.T) {
	pool := newConvertedChainPool(t, 4)
	ctx := context.Background()
	project := objectids.V4FromTestNumber[objectids.ProjectID](11)
	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "PUT /in-project", ProjectID: &project})
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "PUT /no-project"})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `
SELECT e.action, l.partition_key, e.project_guid::text
  FROM centry.audit_events e JOIN elitea_runtime.audit_events_chain l ON l.audit_id = e.id
 WHERE e.action IN ('PUT /in-project', 'PUT /no-project') ORDER BY e.action`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var action, partition string
		var guid *string
		if err := rows.Scan(&action, &partition, &guid); err != nil {
			t.Fatal(err)
		}
		if partition != nilGUIDPartition {
			t.Fatalf("%s is in chain %q, want the nil GUID chain", action, partition)
		}
		if guid != nil {
			got[action] = *guid
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["PUT /in-project"] != project.String() {
		t.Fatalf("project_guid of the rows = %v, want only the project row naming %s", got, project)
	}
	series, err := VerifyChainSeries(ctx, pool, 0, nil)
	if err != nil || series.Break != nil || !series.Linked {
		t.Fatalf("series %+v, %v", series, err)
	}
}

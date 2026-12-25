package securitysignal

// Legal holds pin ledger epochs (shared 0308, issue 2333, ADR-0058 E0.7c)
// against the real ledger. Runs when ELITEA_TEST_DATABASE_URL is set. No
// test sleeps: epochs are cut with the appender's injected clock, and old
// rows are made old by moving recorded_at back with the triggers off.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Further subjects of these tests (testSurrogate is user testSubjectUserID).
const (
	heldUserID     = 7101
	heldSurrogate  = "0b6a1f3e-58c2-4d71-9e4a-2f7c3d8b1a60"
	otherUserID    = 7102
	otherSurrogate = "c4e2a9d0-1b3f-4a6e-8d57-6f1e0a2b3c94"
)

func issueSubjects(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1, $2), ($3, $4)`,
		objectids.UserIDFromTestNumber(uint64(heldUserID)), heldSurrogate, objectids.UserIDFromTestNumber(uint64(otherUserID)), otherSurrogate); err != nil {
		t.Fatalf("issue subjects: %v", err)
	}
}

// appendEntry appends e with the epoch clock at now and the test link key.
func appendEntry(t *testing.T, pool *pgxpool.Pool, e Entry, now time.Time) Row {
	t.Helper()
	ctx := context.Background()
	appender := NewAppenderWith(AppenderConfig{Now: func() time.Time { return now }, Signer: linkKey})
	var row Row
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = appender.Append(ctx, tx, e)
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	return row
}

// fillEpochs writes one epoch per element of epochs (each a list of entry
// edits applied to testEntry), rotating with the injected clock, so the
// partition's head is at epoch len(epochs). It then backdates every closed
// epoch by 500 days, so each would be expired under the 400-day seed.
func fillEpochs(t *testing.T, pool *pgxpool.Pool, projectID int64, epochs [][]func(*Entry)) {
	t.Helper()
	partition := PartitionFor(objectids.ProjectIDFromTestNumber(uint64(projectID)))
	now := time.Now()
	n := 0
	for i, edits := range epochs {
		for j, edit := range edits {
			e := testEntry(projectID, n)
			n++
			if edit != nil {
				edit(&e)
			}
			row := appendEntry(t, pool, e, now)
			if j == 0 && row.Epoch != int64(i+1) {
				t.Fatalf("epoch %d's first entry landed in epoch %d", i+1, row.Epoch)
			}
		}
		var start time.Time
		if err := pool.QueryRow(context.Background(), `
SELECT recorded_at FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch = $2 AND partition_seq = 1`,
			partition, i+1).Scan(&start); err != nil {
			t.Fatal(err)
		}
		now = EpochBoundary(partition, start)
	}
	for epoch := 1; epoch < len(epochs); epoch++ {
		backdate(t, pool, partition, int64(epoch), 500)
	}
}

func placeHold(t *testing.T, pool *pgxpool.Pool, scope string, projectID, agentID, userID int64) objectids.ObjectID {
	t.Helper()
	// A hold names its project and agent by GUID, its person by GUID.
	var project, agent, user any
	if projectID != 0 {
		project = testProjectOf(projectID)
	}
	if agentID != 0 {
		agent = objectids.ApplicationIDFromTestNumber(uint64(agentID))
	}
	if userID != 0 {
		user = objectids.UserIDFromTestNumber(uint64(userID))
	}
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, agent_guid, user_guid, reason, created_by)
VALUES ($1, $2, $3, $4, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id`, scope, project, agent, user).Scan(&id); err != nil {
		t.Fatalf("place %s hold: %v", scope, err)
	}
	return id
}

func releaseHold(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001', release_reason = 'closed' WHERE id = $1`, id); err != nil {
		t.Fatalf("release hold: %v", err)
	}
}

func pinned(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) bool {
	t.Helper()
	return pinnedAt(t, pool, part(partition), epoch)
}

// pinnedAt asks for the partition exactly as written, a project number of an
// old closed chain too.
func pinnedAt(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) bool {
	t.Helper()
	var p bool
	if err := pool.QueryRow(context.Background(), `SELECT elitea_runtime.security_signal_epoch_pinned($1, $2)`, partition, epoch).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// pinnedEpochs lists which of epochs 1..n of partition are pinned.
func pinnedEpochs(t *testing.T, pool *pgxpool.Pool, partition string, n int64) []int64 {
	t.Helper()
	var out []int64
	for e := int64(1); e <= n; e++ {
		if pinned(t, pool, partition, e) {
			out = append(out, e)
		}
	}
	return out
}

func sameEpochs(a []int64, b ...int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A user hold pins the epochs holding a row that names the person's
// surrogate as actor, target or provenance author, and no other epoch, in a
// project partition and in the platform partition; a release unpins them,
// and the delete trigger refuses a row of a pinned epoch.
func TestUserHoldPinsTheEpochsOfItsSurrogate(t *testing.T) {
	pool := newLedgerPool(t, 4)
	issueSubjects(t, pool)
	asActor := func(e *Entry) { e.Actor = Actor{Type: "user", ID: heldSurrogate, Role: "subject"} }
	asTarget := func(e *Entry) { e.Target = &Target{Type: "user", ID: heldSurrogate} }
	asAuthor := func(e *Entry) {
		e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: heldSurrogate}
	}
	asOther := func(e *Entry) { e.Actor = Actor{Type: "user", ID: otherSurrogate, Role: "subject"} }
	// Project 31: the person is the actor in epoch 2 only. Project 32: the
	// target in epoch 1 only. Project 33: the author in epoch 3 only.
	fillEpochs(t, pool, 31, [][]func(*Entry){{nil, asOther}, {nil, asActor, nil}, {asOther}, {nil}})
	fillEpochs(t, pool, 32, [][]func(*Entry){{asTarget}, {nil}, {nil}})
	fillEpochs(t, pool, 33, [][]func(*Entry){{nil}, {nil}, {asAuthor}, {nil}})
	// The platform partition: the person signs in in weekly epoch 3 only;
	// the other epochs hold other people's signals.
	fillEpochs(t, pool, 0, [][]func(*Entry){{asOther}, {nil}, {asActor, asOther}, {asOther}})

	for _, c := range []struct {
		partition string
		epochs    int64
	}{{"31", 4}, {"32", 3}, {"33", 4}, {"0", 4}} {
		if got := pinnedEpochs(t, pool, c.partition, c.epochs); len(got) != 0 {
			t.Fatalf("partition %s pinned %v before any hold", c.partition, got)
		}
	}

	hold := placeHold(t, pool, "user", 0, 0, heldUserID)
	want := map[string][]int64{"31": {2}, "32": {1}, "33": {3}, "0": {3}}
	for partition, epochs := range want {
		if got := pinnedEpochs(t, pool, partition, 4); !sameEpochs(got, epochs...) {
			t.Fatalf("partition %s: pinned %v, want %v", partition, got, epochs)
		}
	}

	// The trigger refuses a row of the pinned, expired epoch; the expired
	// epochs around it are deleted.
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000031' AND epoch = 2`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23000" || !strings.Contains(pgErr.Message, "may not be deleted") {
		t.Fatalf("delete of a pinned epoch: %v", err)
	}
	if n := sweepDelete(t, pool, "31", 2, 1000); n != 0 {
		t.Fatalf("the sweeper's delete removed %d rows of a pinned epoch", n)
	}
	if n := sweepDelete(t, pool, "31", 1, 1000); n != 2 {
		t.Fatalf("epoch 1 swept %d rows, want 2", n)
	}
	// Epoch 3's signal goes; its link, the record of the held epoch's end,
	// stays while the held epoch does.
	if n := sweepDelete(t, pool, "31", 3, 1000); n != 1 {
		t.Fatalf("epoch 3 swept %d rows, want its signal only", n)
	}
	if n := sweepDelete(t, pool, "0", 1, 1000); n != 1 {
		t.Fatalf("platform epoch 1 swept %d rows, want 1", n)
	}
	if n := sweepDelete(t, pool, "0", 3, 1000); n != 0 {
		t.Fatalf("platform epoch 3, which the person shares with others, swept %d rows", n)
	}
	// The later epoch verifies from its signed link across the gap the hold
	// left.
	report := verifyPartition(t, pool, "31", linkKey)
	if !report.Verified() {
		t.Fatalf("partition 31 after the sweep around the hold: %+v", report)
	}

	// An erasure-pending mapping (E0.7d1) still serves the hold.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, objectids.UserIDFromTestNumber(uint64(heldUserID))); err != nil {
		t.Fatal(err)
	}
	if !pinned(t, pool, "31", 2) {
		t.Fatal("an erasure-pending mapping no longer pins the held epoch")
	}

	releaseHold(t, pool, hold)
	for partition := range want {
		if got := pinnedEpochs(t, pool, partition, 4); len(got) != 0 {
			t.Fatalf("partition %s still pinned %v after the release", partition, got)
		}
	}
	if n := sweepDelete(t, pool, "31", 2, 1000); n != 4 {
		t.Fatalf("the released epoch swept %d rows, want 4", n)
	}
	if n := sweepDelete(t, pool, "31", 3, 1000); n != 1 {
		t.Fatalf("the kept link swept %d rows after the release, want 1", n)
	}
	if report := verifyPartition(t, pool, "31", linkKey); !report.Verified() {
		t.Fatalf("partition 31 after the release: %+v", report)
	}
}

// A user hold placed after the person's mapping row was deleted (the person
// is already erased) resolves to nothing.
func TestUserHoldAfterErasurePinsNothing(t *testing.T) {
	pool := newLedgerPool(t, 4)
	issueSubjects(t, pool)
	asActor := func(e *Entry) { e.Actor = Actor{Type: "user", ID: heldSurrogate, Role: "subject"} }
	fillEpochs(t, pool, 34, [][]func(*Entry){{asActor}, {nil}})
	if _, err := pool.Exec(context.Background(), `DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, objectids.UserIDFromTestNumber(uint64(heldUserID))); err != nil {
		t.Fatal(err)
	}
	placeHold(t, pool, "user", 0, 0, heldUserID)
	if pinned(t, pool, "34", 1) {
		t.Fatal("a hold on an erased person pinned an epoch")
	}
}

// An agent hold pins only the epochs with a row of that project and agent,
// as the target application or as the acting agent.
func TestAgentHoldPinsOnlyItsAgentsEpochs(t *testing.T) {
	pool := newLedgerPool(t, 4)
	asApp := func(id string) func(*Entry) {
		return func(e *Entry) {
			e.Target = &Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(mustNumber(id)).String()}
		}
	}
	asAgentActor := func(e *Entry) {
		e.Actor = Actor{Type: "agent", ID: objectids.ApplicationIDFromTestNumber(44).String(), Role: "subject"}
		e.Target = nil
	}
	// testEntry's target is application 42.
	fillEpochs(t, pool, 41, [][]func(*Entry){{nil}, {asApp("43"), nil}, {asAgentActor}, {nil}})
	fillEpochs(t, pool, 42, [][]func(*Entry){{asApp("43")}, {nil}})

	placeHold(t, pool, "agent", 41, 43, 0)
	if got := pinnedEpochs(t, pool, "41", 4); !sameEpochs(got, 2) {
		t.Fatalf("agent 43 of project 41 pinned %v, want [2]", got)
	}
	// The same agent id in another project is another hold's business.
	if got := pinnedEpochs(t, pool, "42", 2); len(got) != 0 {
		t.Fatalf("a hold in project 41 pinned %v of project 42", got)
	}
	placeHold(t, pool, "agent", 41, 44, 0)
	if got := pinnedEpochs(t, pool, "41", 4); !sameEpochs(got, 2, 3) {
		t.Fatalf("agents 43 and 44 pinned %v, want [2 3]", got)
	}
	if got := pinnedEpochs(t, pool, "0", 1); len(got) != 0 {
		t.Fatalf("an agent hold pinned the platform partition: %v", got)
	}
}

// Append fills the hold columns from the entry; the verifier refuses a row
// whose hold columns no longer match its chained form; a link names nobody.
func TestHoldColumnsAgreeWithTheChainedForm(t *testing.T) {
	pool := newLedgerPool(t, 4)
	issueSubjects(t, pool)
	e := testEntry(51, 0)
	e.Target = &Target{Type: "user", ID: heldSurrogate}
	e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: otherSurrogate}
	row := appendEntry(t, pool, e, time.Now())
	var actor, target, author *string
	var agent, actorAgent *string
	if err := pool.QueryRow(context.Background(), `
SELECT actor_surrogate::text, target_surrogate::text, author_surrogate::text, agent_guid::text, actor_agent_guid::text
  FROM elitea_runtime.security_signals WHERE id = $1`, row.ID).Scan(&actor, &target, &author, &agent, &actorAgent); err != nil {
		t.Fatal(err)
	}
	if deref(actor) != testSurrogate || deref(target) != heldSurrogate || deref(author) != otherSurrogate || agent != nil || actorAgent != nil {
		t.Fatalf("hold columns %v %v %v %v %v", deref(actor), deref(target), deref(author), agent, actorAgent)
	}
	app := appendEntry(t, pool, testEntry(51, 1), time.Now())
	if err := pool.QueryRow(context.Background(), `SELECT agent_guid::text FROM elitea_runtime.security_signals WHERE id = $1`, app.ID).Scan(&agent); err != nil || agent == nil || *agent != objectids.ApplicationIDFromTestNumber(42).String() {
		t.Fatalf("agent_guid %v (%v), want the GUID of agent 42", agent, err)
	}

	// The columns cannot be changed: the append-only trigger covers them.
	_, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.security_signals SET actor_surrogate = NULL WHERE id = $1`, row.ID)
	if err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("update of a hold column: %v", err)
	}
	// With the triggers off, a row that hides from a hold is a break.
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET actor_surrogate = NULL WHERE id = $1`, row.ID)
	report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000051", 1)
	if report.Break == nil || !strings.Contains(report.Break.Reason, "legal hold columns") || report.Break.ID != row.ID {
		t.Fatalf("break %+v, want the legal hold columns of row %d", report.Break, row.ID)
	}

	// A link row with a hold column is a break too.
	fillEpochs(t, pool, 52, [][]func(*Entry){{nil}, {nil}})
	link := linkRowOf(t, pool, "52", 2)
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET agent_guid = $2 WHERE id = $1`, link.id, objectids.ApplicationIDFromTestNumber(42).String())
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000052", 2); report.Break == nil || !strings.Contains(report.Break.Reason, "names no person") {
		t.Fatalf("link with a hold column: %+v", report.Break)
	}
}

// Rows stored before shared 0308 get their hold columns from their chained
// form when it runs; a rerun changes nothing and a link stays empty.
func TestHoldColumnsBackfill(t *testing.T) {
	pool := newLedgerPool(t, 4)
	issueSubjects(t, pool)
	e := testEntry(61, 0)
	e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: heldSurrogate}
	fillEpochs(t, pool, 61, [][]func(*Entry){{func(x *Entry) { *x = e }}, {func(x *Entry) {
		x.Actor = Actor{Type: "agent", ID: objectids.ApplicationIDFromTestNumber(45).String()}
		x.Target = &Target{Type: "user", ID: otherSurrogate}
	}}})
	read := func() []string {
		rows, err := pool.Query(context.Background(), `
SELECT concat(partition_seq, '|', epoch, '|', actor_surrogate, '|', target_surrogate, '|',
              author_surrogate, '|', agent_guid, '|', actor_agent_guid)
  FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000061' ORDER BY epoch, partition_seq`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := read()
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals
   SET actor_surrogate = NULL, target_surrogate = NULL, author_surrogate = NULL, agent_id = NULL, actor_agent_id = NULL,
       agent_guid = NULL, actor_agent_guid = NULL
 WHERE partition = '00000000-0000-0000-0000-000000000061'`)
	apply := func(name string) {
		body, err := fs.ReadFile(platformmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), string(body))
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	// Before 0308 there is no trigger on the hold columns: the state 0308
	// first runs in. A rerun of 0294 restates its own append-only trigger
	// and must leave the hold columns' trigger alone.
	asSuperuser(t, pool, `DROP TRIGGER security_signals_hold_keys_immutable ON elitea_runtime.security_signals`)
	asSuperuser(t, pool, `DROP TRIGGER security_signals_hold_keys_fill ON elitea_runtime.security_signals`)
	for range 2 {
		// The rule of the form, as shared 0433 states it in SQL, run over the
		// rows: a rerun changes nothing, and a link stays empty.
		asSuperuser(t, pool, `
UPDATE elitea_runtime.security_signals AS s
   SET actor_surrogate = k.actor_surrogate, target_surrogate = k.target_surrogate, author_surrogate = k.author_surrogate,
       agent_guid = k.agent_guid, actor_agent_guid = k.actor_agent_guid
  FROM (SELECT t.id, f.* FROM elitea_runtime.security_signals AS t,
               LATERAL elitea_runtime.security_signal_hold_keys_v2(t.canonical) AS f) AS k
 WHERE s.id = k.id AND s.signal_type <> 'chain.epoch_link'`)
		if after := read(); strings.Join(after, "\n") != strings.Join(before, "\n") {
			t.Fatalf("backfill:\n%s\nwant\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
		}
	}
	want := []string{
		"1|1|" + testSurrogate + "||" + heldSurrogate + "|" + objectids.ApplicationIDFromTestNumber(42).String() + "|",
		"1|2|||||",
		"2|2||" + otherSurrogate + "|||" + objectids.ApplicationIDFromTestNumber(45).String(),
	}
	apply("shared/0294_security_signal_ledger.sql")
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.security_signals SET agent_guid = NULL WHERE partition = '00000000-0000-0000-0000-000000000061'`); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("a hold column changed after 0294 ran again: %v", err)
	}
	if strings.Join(before, "\n") != strings.Join(want, "\n") {
		t.Fatalf("hold columns:\n%s\nwant\n%s", strings.Join(before, "\n"), strings.Join(want, "\n"))
	}
	if report := verifyPartition(t, pool, "61", linkKey); !report.Verified() {
		t.Fatalf("after the backfill: %+v", report)
	}
}

// Around an epoch a hold pins, retention deletes the expired epochs on both
// sides; the partition verifies while the epoch after it is half swept
// (also once the hold is released), once only its link is left, and with
// a whole epoch gone above that kept link. The kept link still checks the
// held epoch's end.
func TestSweepAroundAHeldEpochVerifies(t *testing.T) {
	pool := newLedgerPool(t, 4)
	held := func(e *Entry) {
		e.Target = &Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(43).String()}
	}
	fillEpochs(t, pool, 71, [][]func(*Entry){{nil, nil}, {held, nil}, {nil, nil, nil}, {nil, nil}, {nil}})
	hold := placeHold(t, pool, "agent", 71, 43, 0)
	byEpoch := func(r PartitionReport, epoch int64) Report {
		for _, e := range r.Epochs {
			if e.Epoch == epoch {
				return e
			}
		}
		t.Fatalf("no report for epoch %d: %+v", epoch, r)
		return Report{}
	}
	if n := sweepDelete(t, pool, "71", 1, 1000); n != 2 {
		t.Fatalf("epoch 1 swept %d rows, want 2", n)
	}
	if n := sweepDelete(t, pool, "71", 3, 1); n != 1 {
		t.Fatalf("epoch 3's first batch swept %d rows, want 1", n)
	}
	report := verifyPartition(t, pool, "71", linkKey)
	if !report.Verified() || byEpoch(report, 4).PrevPruned != PrunedPartial {
		t.Fatalf("half swept after a held epoch: %+v", report)
	}
	// Released: the cut still has its explanation (a hold covered the epoch
	// below), so it is no break until the next pass finishes the work.
	releaseHold(t, pool, hold)
	if report := verifyPartition(t, pool, "71", linkKey); !report.Verified() {
		t.Fatalf("half swept after a released hold: %+v", report)
	}
	placeHold(t, pool, "agent", 71, 43, 0)
	// The rest of epoch 3 but its link, which records the held epoch's end;
	// then all of epoch 4, whose link vouches only for epoch 3's link.
	if n := sweepDelete(t, pool, "71", 3, 1000); n != 2 {
		t.Fatalf("epoch 3's rest swept %d rows, want 2", n)
	}
	if n := sweepDelete(t, pool, "71", 4, 1000); n != 3 {
		t.Fatalf("epoch 4 swept %d rows, want 3", n)
	}
	report = verifyPartition(t, pool, "71", linkKey)
	if !report.Verified() || report.Epochs[0].Epoch != 2 || byEpoch(report, 5).PrevPruned != PrunedWhole {
		t.Fatalf("swept around a held epoch: %+v", report)
	}
	// The held epoch is still checked to its end against the kept link.
	if h := report.Epochs[0]; !h.LinkedLength || h.Length != 3 || h.Pruned != PrunedNone || h.Checked != 3 {
		t.Fatalf("the held epoch: %+v", h)
	}
	// Its last row rewritten and the epoch rechained consistently: only the
	// kept link can tell.
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals
   SET canonical = convert_to(replace(convert_from(canonical, 'UTF8'), '"n:', '"m:'), 'UTF8')
 WHERE partition = '00000000-0000-0000-0000-000000000071' AND epoch = 2 AND partition_seq = 3`)
	rechain(t, pool, "71", 2)
	if report := verifyPartition(t, pool, "71", linkKey); report.Break == nil || report.Break.Epoch != 2 ||
		!strings.Contains(report.Break.Reason, "head hash differs") {
		t.Fatalf("a rewritten last row of the held epoch: %+v", report.Break)
	}
	if got := epochCount(t, pool, "71", 2); got != 3 {
		t.Fatalf("the held epoch kept %d rows, want 3", got)
	}
}

// A whole epoch removed between two epochs that hold signals is a break,
// with or without a hold on the epoch below: retention never leaves that.
func TestGapAboveAnEpochWithSignalsIsABreak(t *testing.T) {
	pool := newLedgerPool(t, 4)
	held := func(e *Entry) {
		e.Target = &Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(43).String()}
	}
	fillEpochs(t, pool, 72, [][]func(*Entry){{held}, {nil}, {nil}})
	placeHold(t, pool, "agent", 72, 43, 0)
	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000072' AND epoch = 2`)
	report := verifyPartition(t, pool, "72", linkKey)
	if report.Break == nil || !strings.Contains(report.Break.Reason, "missing while an earlier epoch with signals is stored") {
		t.Fatalf("a deleted epoch above a held one: %+v", report)
	}
}

// A row appended by an elitea-main older than shared 0308 (a rolling
// upgrade) writes no hold columns: the insert trigger derives them from its
// chained form, so a hold still finds the row and the verifier agrees.
func TestRowWithoutHoldKeysGetsThemAtInsert(t *testing.T) {
	pool := newLedgerPool(t, 4)
	issueSubjects(t, pool)
	e := testEntry(73, 0)
	e.Target = &Target{Type: "user", ID: heldSurrogate}
	e = e.normalized()
	canonical, err := e.canonical(part("73"), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	hash := securityaudit.ChainHash(securityaudit.ZeroHash, canonical)
	ctx := context.Background()
	// The old insert statement: no hold columns.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_heads (partition, epoch, last_seq, last_hash) VALUES ($1::text, 1, 0, decode(repeat('00', 32), 'hex'));
`, part("73")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
WITH appended AS (
    INSERT INTO elitea_runtime.security_signals
        (partition, epoch, partition_seq, event_id, project_guid, signal_type, category, severity,
         occurred_at, conversation_id, execution_id, canonical, prev_hash, hash, client_key)
    VALUES ($11::text, 1, 1, $1::text::uuid, $11::text::uuid, $2, $3, $4, $5, $6::text::uuid, $7, $8, $9, $10, NULL)
    RETURNING 1)
UPDATE elitea_runtime.security_signal_heads SET last_seq = 1, last_hash = $10 WHERE partition = $11::text`,
		e.EventID, e.Signal.Type, e.Signal.Category, string(e.Signal.Severity), e.Time,
		e.Correlation.ConversationID, e.Correlation.CorrelationID, canonical, securityaudit.ZeroHash[:], hash[:], part("73")); err != nil {
		t.Fatalf("old-style insert: %v", err)
	}
	var target *string
	var agent *string
	if err := pool.QueryRow(ctx, `SELECT target_surrogate::text, agent_guid::text FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000073'`).Scan(&target, &agent); err != nil {
		t.Fatal(err)
	}
	if deref(target) != heldSurrogate || agent != nil {
		t.Fatalf("derived hold columns: target %v agent %v", deref(target), agent)
	}
	placeHold(t, pool, "user", 0, 0, heldUserID)
	if !pinned(t, pool, "73", 1) {
		t.Fatal("a hold does not find a row written without hold columns")
	}
	if report := verifyEpoch(t, pool, "00000000-0000-0000-0000-000000000073", 1); report.Break != nil {
		t.Fatalf("the derived columns disagree with the form: %v", report.Break)
	}
}

// The SQL rule of shared 0308 and Go's holdKeysOf agree on forms at the
// edges: upper-case or short surrogates, other actor types, ids too long
// for the rule, zero ids, an author that is not a surrogate.
func TestHoldKeysRuleMatchesGo(t *testing.T) {
	pool := newLedgerPool(t, 2)
	upper := strings.ToUpper(heldSurrogate)
	cases := []Canonical{
		{Actor: Actor{Type: "user", ID: heldSurrogate}, Target: &Target{Type: "application", ID: "42"}},
		{Actor: Actor{Type: "principal", ID: upper}},
		{Actor: Actor{Type: "service", ID: heldSurrogate}, Target: &Target{Type: "principal", ID: heldSurrogate}},
		{Actor: Actor{Type: "agent", ID: "0"}, Target: &Target{Type: "application", ID: "1234567890123456789"}},
		{Actor: Actor{Type: "agent", ID: "123456789012345678"}, Target: &Target{Type: "application", ID: "042"}},
		{Actor: Actor{Type: "user", ID: heldSurrogate[:30]}, Signal: Signal{Provenance: &SignalProvenance{Author: "not-a-surrogate"}}},
		{Actor: Actor{Type: "system", ID: "scheduler"}, Signal: Signal{Provenance: &SignalProvenance{Author: otherSurrogate}}},
		{Actor: Actor{Type: "agent", ID: "-5"}, Target: &Target{Type: "user", ID: upper}},
	}
	for i, c := range cases {
		c.Form = CanonicalForm
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		var got HoldKeys
		var actor, target, author *string
		var agent, actorAgent *int64
		if err := pool.QueryRow(context.Background(), `
SELECT actor_surrogate::text, target_surrogate::text, author_surrogate::text, agent_id, actor_agent_id
  FROM elitea_runtime.security_signal_hold_keys($1)`, raw).Scan(&actor, &target, &author, &agent, &actorAgent); err != nil {
			t.Fatal(err)
		}
		got = HoldKeys{ActorSurrogate: deref(actor), TargetSurrogate: deref(target), AuthorSurrogate: deref(author)}
		if agent != nil {
			got.LegacyAgentID = *agent
		}
		if actorAgent != nil {
			got.LegacyActorAgentID = *actorAgent
		}
		// The SQL rule of 0308 is the rule of the form before the switch.
		if want := holdKeysOf(c.Actor, c.Target, c.Signal.Provenance).forForm(LegacyCanonicalForm); got != (HoldKeys{
			ActorSurrogate: want.ActorSurrogate, TargetSurrogate: want.TargetSurrogate, AuthorSurrogate: want.AuthorSurrogate,
			LegacyAgentID: want.LegacyAgentID, LegacyActorAgentID: want.LegacyActorAgentID,
		}) {
			t.Errorf("case %d: SQL %+v, Go %+v", i, got, want)
		}
	}
}

func epochCount(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) int {
	partition = part(partition)
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch = $2`, partition, epoch).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mustNumber is the number a test wrote as the text of an agent.
func mustNumber(id string) uint64 {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		panic("not a test agent number: " + id)
	}
	return n
}

package securitysignal

// Ingest (issue #2328) against a real PostgreSQL built from the ledgered
// migration corpus. Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise (newLedgerPool).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func ingestOne(t *testing.T, pool *pgxpool.Pool, ing *Ingester, in Input) (Row, Outcome) {
	t.Helper()
	ctx := context.Background()
	var (
		row Row
		out Outcome
	)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, out, err = ing.IngestWithOutcome(ctx, tx, in)
		return err
	}); err != nil {
		t.Fatalf("ingest %s: %v", in.Type, err)
	}
	return row, out
}

func canonicalOf(t *testing.T, row Row) Canonical {
	t.Helper()
	var c Canonical
	if err := json.Unmarshal(row.Canonical, &c); err != nil {
		t.Fatalf("canonical form: %v", err)
	}
	return c
}

func countSignals(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// seedRun writes the kernel rows of one execution: an input bundle, the
// execution job, the agent admission row with its release, and the run head
// with its agent and conversation.
func seedRun(t *testing.T, pool *pgxpool.Pool, executionID string, projectID, applicationID, releaseID int64, conversation string) {
	t.Helper()
	ctx := context.Background()
	bundle := "bundle-" + executionID
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO centry.project (id, name, owner_id) VALUES ($1::int, 'signals-'||$1::text, 1) ON CONFLICT DO NOTHING`, []any{projectID}},
		{`INSERT INTO elitea_runtime.input_bundles
    (input_bundle_id, immutable_version, resource_project_id, media_type,
     manifest_digest, manifest_size, manifest_bytes, created_by)
VALUES ($1, 'admission:'||$1, $2, 'application/x-protobuf',
        decode(repeat('61', 32), 'hex'), 1, decode('00', 'hex'), 'actor-1')`, []any{bundle, projectID}},
		{`INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state
) VALUES (
    $1, 1, 'cmd-'||$1, '1', $2, $2, 'actor-1', 'actor-1',
    'agent.execute.application.v1', 'v1', $3,
    decode(repeat('61', 32), 'hex'), 'scope-'||$1, 'key-'||$1, 'RUNNING', 'RUNNING'
)`, []any{executionID, projectID, bundle}},
		{`INSERT INTO elitea_runtime.input_bundle_entries (
    input_bundle_id, entry_id, entry_version, semantic_role, media_type,
    content_digest, content_size, content_reference, classification,
    required_grant_audience, content_bytes
) VALUES ($1, 'request', '1', 'request', 'application/json',
    decode(repeat('cd', 32), 'hex'), 2, 'inline://request', 'internal', 'worker', '{}'::bytea)`, []any{bundle}},
		{`INSERT INTO elitea_runtime.agent_execution_jobs (
    execution_id, generation, capability_id, input_bundle_id, request_entry_id,
    client_stream_id, client_message_id, client_execution_generation, sio_event, application_id, release_id
) VALUES ($1, 1, 'agent.execute.application.v1', $2, 'request', 'stream-'||$1, 'message-'||$1, '1', 'chat_predict', $3, $4)`,
			[]any{executionID, bundle, applicationID, releaseID}},
		{`INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, application_id, conversation_uuid)
VALUES ($1, $2, $3, $4::uuid)`, []any{executionID, projectID, applicationID, conversation}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed run: %v", err)
		}
	}
}

// newTestIngester is the ingester of the tests that are about ingest and
// not about coalescing: its clock moves past the longest window on every
// read, so each signal opens its own window and goes to the ledger.
func newTestIngester() *Ingester {
	return NewIngester(IngesterConfig{Keys: testKeys(), Now: steppingClock(MaxWindow + time.Second)})
}

func TestIngestDuplicateEventIDGivesOneRow(t *testing.T) {
	pool := newLedgerPool(t, 16)
	ing := newTestIngester()
	in := validInput()
	first, out := ingestOne(t, pool, ing, in)
	if out.Duplicate {
		t.Fatal("the first ingest reported a duplicate")
	}
	again, out := ingestOne(t, pool, ing, in)
	if !out.Duplicate || again.ID != first.ID || again.Hash != first.Hash {
		t.Fatalf("a redelivery did not return the first row: %+v %+v", out, again)
	}

	// Eight concurrent ingests of one new event id, each in its own
	// transaction: one row, and every caller gets it.
	in = validInput()
	ctx := context.Background()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		ids  = map[int64]int{}
		errs []error
	)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				row, err := ing.Ingest(ctx, tx, in)
				if err == nil {
					mu.Lock()
					ids[row.ID]++
					mu.Unlock()
				}
				return err
			})
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("concurrent ingest: %v", errs)
	}
	if len(ids) != 1 {
		t.Fatalf("concurrent ingests returned different rows: %v", ids)
	}
	if n := countSignals(t, pool, `event_id = $1::uuid`, in.EventID); n != 1 {
		t.Fatalf("%d rows for one event id", n)
	}
}

func TestIngestAttribution(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	conversation := uuid.NewString()
	seedRun(t, pool, "exec-known", 7, 42, 8, conversation)

	t.Run("unknown execution", func(t *testing.T) {
		in := validInput()
		in.ExecutionID = "exec-nobody-knows"
		row, _ := ingestOne(t, pool, ing, in)
		c := canonicalOf(t, row)
		if c.Signal.Attribution != AttributionUnresolved || c.Correlation.CorrelationID != "exec-nobody-knows" {
			t.Fatalf("attribution %q correlation %+v", c.Signal.Attribution, c.Correlation)
		}
	})
	t.Run("known execution", func(t *testing.T) {
		in := validInput()
		in.ExecutionID = "exec-known"
		row, _ := ingestOne(t, pool, ing, in)
		c := canonicalOf(t, row)
		if c.Signal.Attribution != AttributionResolved {
			t.Fatalf("attribution %q", c.Signal.Attribution)
		}
		if c.Target == nil || c.Target.ID != "42" || c.Target.ReleaseID != "8" {
			t.Fatalf("target %+v, want application 42 release 8", c.Target)
		}
		if c.Correlation == nil || c.Correlation.ConversationID != conversation {
			t.Fatalf("correlation %+v, want conversation %s", c.Correlation, conversation)
		}
		var stored string
		if err := pool.QueryRow(context.Background(), `SELECT conversation_id::text FROM elitea_runtime.security_signals WHERE id = $1`, row.ID).Scan(&stored); err != nil || stored != conversation {
			t.Fatalf("conversation column %q: %v", stored, err)
		}
	})
	t.Run("a run of another project is not attached", func(t *testing.T) {
		in := validInput()
		in.ProjectID, in.ExecutionID = 9, "exec-known"
		row, _ := ingestOne(t, pool, ing, in)
		c := canonicalOf(t, row)
		if c.Signal.Attribution != AttributionUnresolved || c.Target != nil || c.Correlation.ConversationID != "" {
			t.Fatalf("another project's run leaked into partition 9: %s", row.Canonical)
		}
	})
	t.Run("the caller's attribution is never upgraded", func(t *testing.T) {
		for _, a := range []string{AttributionStaleLease, AttributionReconciled} {
			in := validInput()
			in.ExecutionID, in.Attribution = "exec-known", a
			row, _ := ingestOne(t, pool, ing, in)
			if c := canonicalOf(t, row); c.Signal.Attribution != a || c.Target.ReleaseID != "8" {
				t.Fatalf("%s stored as %q target %+v", a, c.Signal.Attribution, c.Target)
			}
		}
	})
}

func TestIngestOwnership(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	const actorOfProjectA = int64(987654321)
	cases := []struct {
		name      string
		typ       string
		d         Disposition
		project   int64
		spans     bool
		partition string
	}{
		{"a control in project B for an actor of project A", "access.authz_denied", DispositionRejected, 31, false, "31"},
		{"no project (a failed sign-in)", "access.authn_failed", DispositionRejected, 0, false, PlatformPartition},
		{"a platform signal", "platform.signal_dropped", DispositionObserved, 31, false, PlatformPartition},
		{"a derived signal across projects", "access.authz_denied", DispositionRejected, 31, true, PlatformPartition},
	}
	surrogate := ""
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := validInput()
			in.Type, in.Disposition, in.ProjectID, in.SpansProjects = c.typ, c.d, c.project, c.spans
			in.Actor = InputActor{Type: "user", UserID: actorOfProjectA, Role: "subject"}
			row, _ := ingestOne(t, pool, ing, in)
			cf := canonicalOf(t, row)
			if row.Partition != c.partition || strconv.FormatInt(cf.ProjectID, 10) != c.partition {
				t.Fatalf("partition %s project %d, want %s", row.Partition, cf.ProjectID, c.partition)
			}
			if !surrogateForm(cf.Actor.ID) || cf.Actor.Type != "user" {
				t.Fatalf("actor %+v is not a pseudonym", cf.Actor)
			}
			if surrogate == "" {
				surrogate = cf.Actor.ID
			} else if cf.Actor.ID != surrogate {
				t.Fatalf("one person got two surrogates: %s %s", surrogate, cf.Actor.ID)
			}
			if strings.Contains(string(row.Canonical), strconv.FormatInt(actorOfProjectA, 10)) {
				t.Fatalf("the user id is in the chained form: %s", row.Canonical)
			}
		})
	}
	var userCols int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE canonical::text LIKE '%' || $1::text || '%'`, strconv.FormatInt(actorOfProjectA, 10)).Scan(&userCols); err != nil || userCols != 0 {
		t.Fatalf("%d rows hold the user id: %v", userCols, err)
	}
}

func TestIngestErasurePendingWithholdsThePerson(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ing := newTestIngester()
	const pendingUser = int64(876543219)
	held := surrogateFor(t, pool, pendingUser)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, pendingUser); err != nil {
		t.Fatal(err)
	}
	in := validInput()
	in.ProjectID, in.ClientKey = 12, "203.0.113.9"
	in.Actor = InputActor{Type: "user", UserID: pendingUser, Role: "affected"}
	in.Provenance = &InputProvenance{Kind: "attachment", AuthorUserID: pendingUser, Content: []byte("untrusted part")}
	row, out := ingestOne(t, pool, ing, in)
	if !out.Withheld || out.Duplicate {
		t.Fatalf("outcome %+v, want withheld", out)
	}
	c := canonicalOf(t, row)
	if c.Actor != (Actor{Type: "unknown", ID: WithheldActorID, Role: "affected"}) {
		t.Fatalf("actor %+v", c.Actor)
	}
	if c.Signal.Provenance == nil || c.Signal.Provenance.Author != "" || c.Signal.Provenance.Digest == "" {
		t.Fatalf("provenance %+v", c.Signal.Provenance)
	}
	want, err := DedupKey(testKeys(), DedupFields{
		Type: in.Type, ProjectID: 12, Disposition: in.Disposition, ClientKey: in.ClientKey,
	})
	if err != nil || c.Signal.DedupKey != want {
		t.Fatalf("dedup key %q, want the key with no subject %q (%v)", c.Signal.DedupKey, want, err)
	}
	// Nothing of the stored row names the person: neither the surrogate
	// nor the user id, in any column.
	var whole string
	if err := pool.QueryRow(ctx, `SELECT to_jsonb(s)::text FROM elitea_runtime.security_signals s WHERE id = $1`, row.ID).Scan(&whole); err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{held, strconv.FormatInt(pendingUser, 10)} {
		if strings.Contains(whole, needle) {
			t.Fatalf("the withheld row contains %q: %s", needle, whole)
		}
	}
	// The mapping row still serves only the hold: it is unchanged.
	var pending bool
	if err := pool.QueryRow(ctx, `SELECT erasure_pending FROM elitea_runtime.security_signal_subjects WHERE surrogate = $1::uuid`, held).Scan(&pending); err != nil || !pending {
		t.Fatalf("mapping row: pending %v %v", pending, err)
	}
}

func TestIngestInARolledBackTransactionLeavesNothing(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ing := newTestIngester()
	ingestOne(t, pool, ing, validInput())
	headOf := func() (int64, []byte) {
		var (
			seq  int64
			hash []byte
		)
		if err := pool.QueryRow(ctx, `SELECT last_seq, last_hash FROM elitea_runtime.security_signal_heads WHERE partition = '7'`).Scan(&seq, &hash); err != nil {
			t.Fatal(err)
		}
		return seq, hash
	}
	seq, hash := headOf()
	before := countSignals(t, pool, `true`)
	rolled := validInput()
	rolled.Actor.UserID = 4101 // a first use: its mapping row rolls back too
	errRollback := errors.New("the caller rolls back")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := ing.Ingest(ctx, tx, rolled); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("ingest: %v", err)
	}
	if countSignals(t, pool, `true`) != before || countSignals(t, pool, `event_id = $1::uuid`, rolled.EventID) != 0 {
		t.Fatal("a rolled-back ingest left a row")
	}
	if s, h := headOf(); s != seq || string(h) != string(hash) {
		t.Fatalf("the head moved: %d -> %d", seq, s)
	}
	var mapped int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = 4101`).Scan(&mapped); err != nil || mapped != 0 {
		t.Fatalf("a rolled-back ingest left a mapping row: %d %v", mapped, err)
	}
}

func TestIngestRefusalLeavesTheTransactionUsable(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ing := newTestIngester()
	tooBig := validInput()
	tooBig.Actor.UserID = 5101
	tooBig.Labels = []string{strings.Repeat("x", 128)}
	tooBig.Evidence = &InputEvidence{Ref: strings.Repeat("r", maxCanonicalBytes)}
	good := validInput()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := ing.Ingest(ctx, tx, tooBig); !errors.Is(err, ErrRejected) || !errors.Is(err, ErrInvalidEntry) {
			return fmt.Errorf("an oversized entry: %w", err)
		}
		_, err := ing.Ingest(ctx, tx, good)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if countSignals(t, pool, `event_id = $1::uuid`, good.EventID) != 1 || countSignals(t, pool, `event_id = $1::uuid`, tooBig.EventID) != 0 {
		t.Fatal("rows after a refusal in the same transaction")
	}
	var mapped int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = 5101`).Scan(&mapped); err != nil || mapped != 0 {
		t.Fatalf("a refused ingest kept its mapping row: %d %v", mapped, err)
	}
}

func TestIngestChainVerifiesAfterMixedIngests(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	ing := newTestIngester()
	projects := []int64{0, 51, 52}
	inputFor := func(n int) Input {
		in := validInput()
		in.ProjectID = projects[n%3]
		switch n % 5 {
		case 0:
			in.Type, in.Disposition = "access.authz_denied", DispositionRejected
		case 1:
			in.Type, in.Disposition = "content.secret", DispositionMasked
		case 2:
			in.Type, in.Disposition = "access.authn_failed", DispositionRejected
			in.Actor = InputActor{Type: "unknown"}
			in.ClientKey = fmt.Sprintf("198.51.100.%d", n%250)
		case 3:
			in.Type, in.Disposition = "platform.signal_dropped", DispositionObserved
			in.Actor = InputActor{Type: "system", ID: "elitea-main"}
		}
		in.Actor.UserID = map[bool]int64{true: int64(100 + n%7), false: 0}[personActor(in.Actor.Type)]
		in.Labels = []string{fmt.Sprintf("n:%d", n)}
		return in
	}
	const total, batch = 1000, 50
	stored := 0
	for start := 0; start < total; start += batch {
		inputs := make([]Input, 0, batch+2)
		for n := start; n < start+batch; n++ {
			inputs = append(inputs, inputFor(n))
		}
		// A redelivery inside the batch and of the batch before.
		inputs = append(inputs, inputs[0])
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if start%200 == 0 {
				// Every fourth batch goes one by one through Ingest.
				for _, in := range inputs {
					if _, err := ing.Ingest(ctx, tx, in); err != nil {
						return err
					}
				}
				return nil
			}
			results, err := ing.IngestBatch(ctx, tx, inputs)
			if err != nil {
				return err
			}
			if !results[len(results)-1].Outcome.Duplicate || results[len(results)-1].Row.ID != results[0].Row.ID {
				return fmt.Errorf("the repeated event id is not a duplicate of its first: %+v", results[len(results)-1])
			}
			for _, r := range results {
				if r.Err != nil {
					return r.Err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("batch at %d: %v", start, err)
		}
		stored += batch
	}
	if n := countSignals(t, pool, `true`); n != stored {
		t.Fatalf("%d rows, want %d", n, stored)
	}
	for _, p := range projects {
		partition := PartitionFor(p)
		report := verifyEpoch(t, pool, partition, 1)
		if report.Break != nil || report.Checked == 0 {
			t.Fatalf("partition %s: %+v", partition, report)
		}
	}
}

func TestIngestBatchFallsBackPerInputOnARefusal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ing := newTestIngester()
	tooBig := validInput()
	tooBig.Evidence = &InputEvidence{Ref: strings.Repeat("r", maxCanonicalBytes)}
	pendingUser := int64(765432198)
	surrogateFor(t, pool, pendingUser)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, pendingUser); err != nil {
		t.Fatal(err)
	}
	withheld := validInput()
	withheld.Actor.UserID = pendingUser
	already := validInput()
	ingestOne(t, pool, ing, already)
	inputs := []Input{validInput(), tooBig, withheld, already, validInput()}
	var results []BatchResult
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		results, err = ing.IngestBatch(ctx, tx, inputs)
		return err
	}); err != nil {
		t.Fatalf("batch: %v", err)
	}
	if !errors.Is(results[1].Err, ErrInvalidEntry) {
		t.Fatalf("the oversized input: %v", results[1].Err)
	}
	if !results[2].Outcome.Withheld || !results[3].Outcome.Duplicate {
		t.Fatalf("outcomes: %+v %+v", results[2].Outcome, results[3].Outcome)
	}
	for _, k := range []int{0, 2, 4} {
		if results[k].Err != nil || countSignals(t, pool, `event_id = $1::uuid`, inputs[k].EventID) != 1 {
			t.Fatalf("input %d was not stored: %v", k, results[k].Err)
		}
	}
	if countSignals(t, pool, `event_id = $1::uuid`, tooBig.EventID) != 0 {
		t.Fatal("the refused input was stored")
	}
}

// sqlFailingOverride fails with a database error inside its savepoint.
type sqlFailingOverride struct{}

func (sqlFailingOverride) SeverityOverride(ctx context.Context, tx pgx.Tx, _ int64, _ string, _ Disposition, _ string) (Severity, bool, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT 1/0`).Scan(&n)
	return "", false, err
}

func TestIngestFailuresLeaveTheTransactionUsable(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	failing := NewIngester(IngesterConfig{Keys: testKeys(), Overrides: sqlFailingOverride{}, Now: steppingClock(MaxWindow + time.Second)})
	ing := newTestIngester()
	// A urn-form event id: uuid.Parse accepts it, a ::uuid cast does not.
	urn := validInput()
	urn.EventID = "urn:uuid:" + uuid.NewString()
	good := validInput()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := failing.Ingest(ctx, tx, validInput()); err == nil || errors.Is(err, ErrRejected) {
			return fmt.Errorf("a failing override store: %v", err)
		}
		row, err := ing.Ingest(ctx, tx, urn)
		if err != nil {
			return fmt.Errorf("urn event id: %w", err)
		}
		if row.EventID != strings.TrimPrefix(urn.EventID, "urn:uuid:") {
			return fmt.Errorf("event id stored as %q", row.EventID)
		}
		_, err = ing.Ingest(ctx, tx, good)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if countSignals(t, pool, `event_id = $1::uuid`, good.EventID) != 1 {
		t.Fatal("the signal after a failure was not stored")
	}
	// The redelivery in canonical form is a duplicate of the urn-form one.
	again := urn
	again.EventID = strings.TrimPrefix(urn.EventID, "urn:uuid:")
	if _, out := ingestOne(t, pool, ing, again); !out.Duplicate {
		t.Fatal("the canonical form of a stored urn event id was not a duplicate")
	}
}

func TestIngestBatchOfRedeliveriesOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ing := newTestIngester()
	a, b := validInput(), validInput()
	rowA, _ := ingestOne(t, pool, ing, a)
	rowB, _ := ingestOne(t, pool, ing, b)
	var results []BatchResult
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		results, err = ing.IngestBatch(ctx, tx, []Input{a, b, a})
		return err
	}); err != nil {
		t.Fatalf("batch of redeliveries: %v", err)
	}
	for k, want := range []int64{rowA.ID, rowB.ID, rowA.ID} {
		if !results[k].Outcome.Duplicate || results[k].Row.ID != want {
			t.Fatalf("result %d: %+v", k, results[k])
		}
	}
}

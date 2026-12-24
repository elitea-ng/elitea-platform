package securitysignal

// The scheduled chain verifier (E3.12, issue 2386) against the real chains:
// a row changed behind the chain triggers, as a database superuser could,
// raises platform.chain_broken within one pass. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// newPoolChainVerifier is the verifier over pool with the test ingester; the
// pass at now verifies every partition outside its slice unless now's hour
// is its slice.
func newPoolChainVerifier(t *testing.T, pool *pgxpool.Pool, now time.Time) *ChainVerifier {
	t.Helper()
	v, err := NewChainVerifier(ChainVerifierConfig{
		DB: pool, Ingester: newTestIngester(), Now: func() time.Time { return now }, Logger: quietChainLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// chainBreakSignals counts the platform.chain_broken rows whose chained form
// holds every label of labels.
func chainBreakSignals(t *testing.T, pool *pgxpool.Pool, labels ...string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE signal_type = 'platform.chain_broken' AND partition = '00000000-0000-0000-0000-000000000000'
   AND (SELECT bool_and(position(l IN convert_from(canonical, 'UTF8')) > 0) FROM unnest($1::text[]) AS l)`,
		labels).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// passAt runs one pass with the clock at at, which fixes the slice.
func passAt(t *testing.T, pool *pgxpool.Pool, at time.Time) ChainPass {
	t.Helper()
	got, err := newPoolChainVerifier(t, pool, at).Pass(context.Background())
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if got.Errors != 0 {
		t.Fatalf("pass: %s, want no errors", got)
	}
	return got
}

// everyHour runs one pass in each hour of a day, so each partition is
// checked once in full and 23 times by its newest rows.
func everyHour(t *testing.T, pool *pgxpool.Pool) []ChainPass {
	t.Helper()
	day := time.Date(2026, 12, 9, 0, 5, 0, 0, time.UTC)
	out := make([]ChainPass, 0, ChainSliceCount)
	for hour := range ChainSliceCount {
		out = append(out, passAt(t, pool, day.Add(time.Duration(hour)*time.Hour)))
	}
	return out
}

func TestAChangedLedgerRowRaisesChainBrokenWithinOnePass(t *testing.T) {
	pool := newLedgerPool(t, 4)
	now := time.Now().UTC()
	var victim Row
	for n := 1; n <= 5; n++ {
		row := appendAt(t, pool, 9, n, now)
		if n == 3 {
			victim = row
		}
	}
	// Intact: no signal, whatever the hour.
	for _, p := range everyHour(t, pool) {
		if p.Broken != 0 {
			t.Fatalf("intact ledger: %s", p)
		}
	}
	if n := chainBreakSignals(t, pool); n != 0 {
		t.Fatalf("an intact ledger raised %d signals", n)
	}

	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, victim.ID)
	for hour, p := range everyHour(t, pool) {
		if p.Broken != 1 || p.Raised != 1 {
			t.Fatalf("pass at hour %d after the change: %s, want one break raised", hour, p)
		}
	}
	labels := []string{"chain:signal_ledger", "partition:9", "epoch:1", fmt.Sprintf("sequence:%d", victim.PartitionSeq)}
	if n := chainBreakSignals(t, pool, labels...); n == 0 {
		t.Fatalf("no platform.chain_broken with %v", labels)
	}
	// No row content in the signal: the changed row's labels stay out.
	var leaked int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE signal_type = 'platform.chain_broken' AND position('n:3' IN convert_from(canonical, 'UTF8')) > 0`).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatal("a chain break carries content of the broken row")
	}
}

// appendSecurityAudit appends n security audit events of tenant and stores
// them in the durable store, as the relay does.
func appendSecurityAudit(t *testing.T, pool *pgxpool.Pool, tenant int64, n int) {
	t.Helper()
	appendSecurityAuditOn(t, pool, n, func(e securityaudit.SecurityEvent) securityaudit.SecurityEvent {
		e.TenantProjectID = tenant
		return e
	})
}

// appendSecurityAuditOn is appendSecurityAudit with the chain of the event set
// by place: a number, or InProject(guid) for a chain that starts at the switch.
func appendSecurityAuditOn(t *testing.T, pool *pgxpool.Pool, n int, place func(securityaudit.SecurityEvent) securityaudit.SecurityEvent) {
	t.Helper()
	ctx := context.Background()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/integration")
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		// The fields of securityaudit's own sample event, without an id and
		// a time: the appender gives them.
		event := securityaudit.SecurityEvent{
			Type: securityaudit.TypeDecision, Source: "elitea-main/integration",
			Action: "credential.use", Effect: securityaudit.EffectDeny, Reasons: []string{"grant.missing"},
			PrincipalRef: "user:7", ActorChain: []string{"agent:binding-1", "user:7"},
			ActorFidelity: securityaudit.FidelityConfiguredAct, CallingApplicationID: "client-abc",
			AuthenticationRef: "pat:991", AgentBindingID: "binding-1", MandateRef: "mandate-3",
			GrantRef: "sha256:abcd", WorkloadID: "spiffe://elitea/ns/default/sa/worker",
			ExecutionID: "exec-1", InvocationID: "inv-1", DecisionID: "dec-1",
			ResourceType: "toolkit", ResourceID: fmt.Sprint(i + 1), PolicyRevisionID: "2026-10-r1",
			AuthorizationEpoch: 4, RevocationEpoch: 2, Arrangement: securityaudit.ArrangementC,
			CorrelationID: "trace-1",
		}
		event = place(event)
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return appender.Append(ctx, tx, event) }); err != nil {
			t.Fatalf("append security audit event: %v", err)
		}
	}
	relay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{BacklogAlertThreshold: 1000, Logger: quietChainLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relay.StoreBatch(ctx); err != nil {
		t.Fatalf("store the security audit events: %v", err)
	}
}

func TestAChangedSecurityAuditRowRaisesChainBroken(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appendSecurityAudit(t, pool, 5, 6)
	for _, p := range everyHour(t, pool) {
		if p.Broken != 0 {
			t.Fatalf("intact security audit chain: %s", p)
		}
	}

	// The durable store refuses UPDATE by trigger: the test session turns
	// the trigger off, as an owner of the table could.
	if _, err := pool.Exec(ctx, `
ALTER TABLE elitea_identity.security_audit_events DISABLE TRIGGER security_audit_events_append_only;
UPDATE elitea_identity.security_audit_events SET event = jsonb_set(event, '{data,effect}', '"allow"')
 WHERE partition_key = '5' AND partition_seq = 4;
ALTER TABLE elitea_identity.security_audit_events ENABLE TRIGGER security_audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	for hour, p := range everyHour(t, pool) {
		if p.Broken != 1 || p.Raised != 1 {
			t.Fatalf("pass at hour %d after the change: %s, want one break raised", hour, p)
		}
	}
	if n := chainBreakSignals(t, pool, "chain:security_audit", "partition:5", "sequence:4", "reason:verify_failed"); n == 0 {
		t.Fatal("no platform.chain_broken for the changed security audit row")
	}
}

// ADR-0068: the partitions the scheduled verifier lists after the switch
// include the GUID chains. A pass must verify them, and a change in one raises
// chain_broken; it must not fail for the form of the key.
func TestTheVerifierWalksGUIDPartitionsOfTheSecurityAudit(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	project := uuid.MustParse("7f1d3a52-2b6e-4c1a-9a58-0d3c5f6b7e21")
	appendSecurityAuditOn(t, pool, 5, func(e securityaudit.SecurityEvent) securityaudit.SecurityEvent { return e.InProject(project) })
	for _, p := range everyHour(t, pool) {
		if p.Broken != 0 || p.Errors != 0 {
			t.Fatalf("intact GUID chain: %s", p)
		}
	}
	tamper := pgx.Identifier{"elitea_identity", "security_audit_events"}.Sanitize()
	for _, statement := range []string{
		`ALTER TABLE ` + tamper + ` DISABLE TRIGGER security_audit_events_append_only`,
		`UPDATE ` + tamper + ` SET event = jsonb_set(event, '{data,effect}', '"allow"') WHERE partition_key = '` + project.String() + `' AND partition_seq = 3`,
		`ALTER TABLE ` + tamper + ` ENABLE TRIGGER security_audit_events_append_only`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for hour, p := range everyHour(t, pool) {
		if p.Broken != 1 || p.Raised != 1 {
			t.Fatalf("pass at hour %d after the change: %s, want one break raised", hour, p)
		}
	}
}

// ADR-0068: the audit trail has two partitions after the switch, and the
// verifier lists both and walks the new chain from its own head.
func TestTheVerifierListsAndWalksTheChainTheAuditTrailIsClosedTo(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	const nilGUID = "00000000-0000-0000-0000-000000000000"
	for i := range 2 {
		if _, err := pool.Exec(ctx, `INSERT INTO centry.audit_events (event_type, action) VALUES ('api', $1)`, fmt.Sprintf("POST /old/%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`UPDATE elitea_runtime.audit_events_chain_heads SET closed_to = '` + nilGUID + `' WHERE partition_key = '0'`,
		`INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key, last_hash, pruned_hash)
SELECT '` + nilGUID + `', last_hash, last_hash FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var ids []int64
	for i := range 3 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO centry.audit_events (event_type, action) VALUES ('api', $1) RETURNING id`, fmt.Sprintf("POST /new/%d", i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	parts, err := auditTrailPartitions(pool)(ctx)
	if err != nil || len(parts) != 2 || parts[0] != "0" || parts[1] != nilGUID {
		t.Fatalf("partitions %v, %v", parts, err)
	}
	for _, p := range everyHour(t, pool) {
		if p.Broken != 0 {
			t.Fatalf("intact chains: %s", p)
		}
	}
	for _, statement := range []string{
		`ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`,
		fmt.Sprintf(`UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = %d`, ids[2]),
		`ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if p := passAt(t, pool, time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)); p.Broken != 1 {
		t.Fatalf("pass after the change in the new chain: %s", p)
	}
}

func TestAChangedAuditTrailRowRaisesChainBroken(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	ids := make([]int64, 4)
	for i := range ids {
		if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error)
VALUES (now() AT TIME ZONE 'UTC', 'api', $1, 1.5, false) RETURNING id`, fmt.Sprintf("POST /x/%d", i+1)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range everyHour(t, pool) {
		if p.Broken != 0 {
			t.Fatalf("intact audit trail chain: %s", p)
		}
	}
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = `+fmt.Sprint(ids[1])+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	p := passAt(t, pool, time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC))
	if p.Broken != 1 || p.Raised != 1 {
		t.Fatalf("pass after the change: %s", p)
	}
	if n := chainBreakSignals(t, pool, "chain:audit_trail", "partition:0", "sequence:"); n != 1 {
		t.Fatalf("%d platform.chain_broken for the audit trail, want 1", n)
	}
	var canonical string
	if err := pool.QueryRow(ctx, `SELECT convert_from(canonical, 'UTF8') FROM elitea_runtime.security_signals
 WHERE signal_type = 'platform.chain_broken'`).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(canonical, "forged") || strings.Contains(canonical, "/x/") {
		t.Fatal("the chain break carries content of the broken row")
	}
}

// Two chains that break within one hour are two ledger rows; the second
// pass's repeat of each is folded into its own window.
func TestTwoChainsBrokenWithinTheHourAreTwoLedgerRows(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Now: func() time.Time { return clock }})
	breaks := map[string]*ChainFault{
		ChainSecurityAudit: {Sequence: 4, Reason: ReasonChainVerifyFailed},
		ChainAuditTrail:    {Sequence: 2, Reason: ReasonChainRowMissing},
	}
	v := &ChainVerifier{
		Checks: fakeChecks(func(chain, _ string, _ bool) (*ChainFault, error) { return breaks[chain], nil }),
		Raise: func(ctx context.Context, in Input) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := ing.Ingest(ctx, tx, in); return err })
		},
		Now:    func() time.Time { return clock },
		Logger: quietChainLogger(),
	}
	// Two passes 15 minutes apart, inside one window. fakeChecks gives the
	// security audit chain two partitions (0 and 7): three breaks per pass.
	for range 2 {
		if p, err := v.Pass(context.Background()); err != nil || p.Raised != 3 || p.Errors != 0 {
			t.Fatalf("pass: %s, %v", p, err)
		}
		clock = clock.Add(15 * time.Minute)
	}
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals
 WHERE signal_type = 'platform.chain_broken'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 3 {
		t.Fatalf("%d ledger rows for three breaks seen twice in one hour, want 3 (one per chain and partition)", rows)
	}
	for _, labels := range [][]string{
		{"chain:security_audit", "partition:0"}, {"chain:security_audit", "partition:7"}, {"chain:audit_trail", "partition:0"},
	} {
		if n := chainBreakSignals(t, pool, labels...); n != 1 {
			t.Fatalf("%d ledger rows with %v, want 1", n, labels)
		}
	}
}

// The record of full checks (shared 0364): a pass records the full checks
// it completed at its start, seeds a partition first seen outside its slice
// hour at that hour's start, and a later pass in the same day does not
// verify it in full again; a record older than the slice start makes it due.
func TestThePassRecordsItsFullChecks(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	appendAt(t, pool, 9, 1, time.Now().UTC())
	hour := chainSliceOf(ChainSignalLedger, "9")
	inSlice := time.Date(2026, 12, 9, hour, 5, 0, 0, time.UTC)
	if p := passAt(t, pool, inSlice); p.Full == 0 {
		t.Fatalf("pass in the slice hour: %s, want a full check", p)
	}
	state := dbChainVerificationState{db: pool}
	last, present, err := state.LastFull(ctx, ChainSignalLedger)
	if err != nil || !present {
		t.Fatalf("LastFull: present %v err %v", present, err)
	}
	if at := last["9"]; !at.Equal(inSlice) {
		t.Fatalf("recorded %s, want the pass start %s", at, inSlice)
	}
	// Later the same day: the partition is not due.
	v := newPoolChainVerifier(t, pool, inSlice.Add(3*time.Hour))
	if p, err := v.Pass(ctx); err != nil || p.Errors != 0 {
		t.Fatalf("later pass: %s %v", p, err)
	}
	last, _, _ = state.LastFull(ctx, ChainSignalLedger)
	if at := last["9"]; !at.Equal(inSlice) {
		t.Fatalf("a pass outside the slice changed the record to %s", at)
	}
	// An old record (a missed slice hour) makes it due on the next pass.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_chain_verifications
 SET verified_at = verified_at - interval '2 days' WHERE chain = 'signal_ledger' AND partition_key = '9'`); err != nil {
		t.Fatal(err)
	}
	catchUp := inSlice.Add(3 * time.Hour)
	if p := passAt(t, pool, catchUp); p.Full == 0 {
		t.Fatalf("pass after a missed slice hour: %s, want the full check made up", p)
	}
	last, _, _ = state.LastFull(ctx, ChainSignalLedger)
	if at := last["9"]; !at.Equal(catchUp) {
		t.Fatalf("made-up check recorded at %s, want %s", at, catchUp)
	}
	// Seeding keeps an existing record.
	if err := state.Seed(ctx, ChainSignalLedger, "9", inSlice.AddDate(0, 0, -5)); err != nil {
		t.Fatal(err)
	}
	last, _, _ = state.LastFull(ctx, ChainSignalLedger)
	if at := last["9"]; !at.Equal(catchUp) {
		t.Fatalf("a seed overwrote the record: %s", at)
	}
}

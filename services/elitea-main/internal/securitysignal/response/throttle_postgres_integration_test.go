package response_test

// The throttle (ADR-0058 E5.14a, issue 2416) against a real PostgreSQL with
// a fake clock: a rule that binds throttle_user starts a throttle for its
// person when the threshold is met by server-origin signals, and only then;
// the throttle writes the rate_limit governance entry and ends at its
// expiry with the entry gone; an early end happens once; every start and
// end is a resource.user_restricted signal and a user.restriction audit
// event; a person named as affected is never throttled, by the rule or by
// the manual route.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func TestThrottleStartsOnServerOriginAndEndsAtItsExpiry(t *testing.T) {
	f := newFixture(t)
	user := f.user("throttled@example.com")
	f.bind(`{"throttle_user": {"duration_seconds": 600, "requests_per_min": 4}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	if got := f.derivedIDs(); len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	started := f.clock.Now()
	if res := f.pass(); res.Started != 1 || res.Evaluated != 1 {
		t.Fatalf("pass = %+v, want one start; outcomes %v", res,
			f.strings(`SELECT outcome FROM elitea_runtime.security_signal_response_evaluations`))
	}
	views := f.responses()
	if len(views) != 1 || !views[0].Active() || views[0].Kind != response.KindThrottleUser || views[0].RequestsPerMin != 4 ||
		views[0].Cause != response.CauseRule || views[0].RuleID != fixtureRule {
		t.Fatalf("responses = %+v", views)
	}
	if !views[0].ExpiresAt.Equal(started.Add(10 * time.Minute)) {
		t.Fatalf("expires %s, want %s", views[0].ExpiresAt, started.Add(10*time.Minute))
	}
	if n := f.governanceRows(user); n != 1 {
		t.Fatalf("%d governance entries name the person, want 1", n)
	}
	var data string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT data::text FROM gateway.governance_config WHERE name = $1`, response.GovernanceName(views[0].ID)).Scan(&data); err != nil {
		t.Fatal(err)
	}
	if f.restrictionSignals("throttled") != 1 || f.restrictionAudits(response.AuditActionStarted) != 1 {
		t.Fatalf("start: %d signals, %d audits", f.restrictionSignals("throttled"), f.restrictionAudits(response.AuditActionStarted))
	}
	// A second pass evaluates nothing again and starts nothing.
	if res := f.pass(); res.Started != 0 || res.Evaluated != 0 {
		t.Fatalf("second pass = %+v", res)
	}
	// Before the expiry nothing ends.
	f.clock.Add(9 * time.Minute)
	if res := f.pass(); res.Ended != 0 {
		t.Fatalf("early sweep = %+v", res)
	}
	// After it the sweep ends it at its expires_at and deletes the entry.
	f.clock.Add(5 * time.Minute)
	if res := f.pass(); res.Ended != 1 || res.Overdue != 0 {
		t.Fatalf("sweep = %+v, want one end", res)
	}
	views = f.responses()
	if len(views) != 1 || views[0].Active() || views[0].EndedBy != response.EndedByExpiry ||
		!views[0].EndedAt.Equal(views[0].ExpiresAt) {
		t.Fatalf("ended = %+v", views)
	}
	if n := f.governanceRows(user); n != 0 {
		t.Fatalf("%d governance entries left after the expiry", n)
	}
	if f.restrictionSignals("observed") != 1 || f.restrictionAudits(response.AuditActionEnded) != 1 {
		t.Fatalf("end: %d signals, %d audits", f.restrictionSignals("observed"), f.restrictionAudits(response.AuditActionEnded))
	}
}

func TestClientOriginFiringNotifiesAndStartsNothing(t *testing.T) {
	f := newFixture(t)
	for name, origins := range map[string][]string{
		"client only":          {securitysignal.OriginClient, securitysignal.OriginClient, securitysignal.OriginClient},
		"client_attested only": {securitysignal.OriginClientAttested, securitysignal.OriginClientAttested, securitysignal.OriginClientAttested},
		"short of server":      {securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginClient},
	} {
		user := f.user(name + "@example.com")
		f.bind(`{"throttle_user": {}}`)
		before := len(f.derivedIDs())
		f.fire(user, origins...)
		if len(f.derivedIDs()) != before+1 {
			t.Fatalf("%s: the rule did not fire (the firing is what notifies)", name)
		}
		if res := f.pass(); res.Started != 0 || res.Evaluated != 1 {
			t.Fatalf("%s: pass = %+v, want an evaluation and no start", name, res)
		}
		if f.governanceRows(user) != 0 {
			t.Fatalf("%s: a governance entry was written", name)
		}
		f.clock.Add(2 * time.Hour)
	}
	if outcomes := f.strings(`SELECT DISTINCT outcome FROM elitea_runtime.security_signal_response_evaluations`); len(outcomes) != 1 ||
		outcomes[0] != response.OutcomeClientOrigin {
		t.Fatalf("outcomes = %v, want client_origin", outcomes)
	}
	if len(f.responses()) != 0 || f.restrictionSignals("throttled") != 0 {
		t.Fatal("a client-origin firing started a response")
	}
}

func TestNoBindingStartsNothing(t *testing.T) {
	f := newFixture(t)
	user := f.user("unbound@example.com")
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	if res := f.pass(); res.Started != 0 || res.Evaluated != 1 {
		t.Fatalf("pass = %+v", res)
	}
	if len(f.responses()) != 0 {
		t.Fatal("a rule with no binding started a response (responses are off by default)")
	}
}

func TestEarlyEndHappensOnce(t *testing.T) {
	f := newFixture(t)
	user := f.user("early@example.com")
	operator := f.user("operator@example.com")
	f.bind(`{"throttle_user": {}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.pass()
	views := f.responses()
	if len(views) != 1 {
		t.Fatalf("responses = %+v", views)
	}
	f.clock.Add(5 * time.Minute)
	ended, err := f.engine.End(context.Background(), views[0].ID, operator)
	if err != nil || ended.EndedBy != response.EndedByOperator || !ended.EndedAt.Equal(f.clock.Now()) {
		t.Fatalf("end = %+v, %v", ended, err)
	}
	if _, err := f.engine.End(context.Background(), views[0].ID, operator); !errors.Is(err, response.ErrEnded) {
		t.Fatalf("second end: %v, want ErrEnded", err)
	}
	if _, err := f.engine.End(context.Background(), objectids.V4FromTestNumber[objectids.ObjectID](1000), operator); !errors.Is(err, response.ErrNotFound) {
		t.Fatalf("unknown end: %v, want ErrNotFound", err)
	}
	if f.governanceRows(user) != 0 || f.restrictionSignals("observed") != 1 || f.restrictionAudits(response.AuditActionEnded) != 1 {
		t.Fatalf("after the early end: %d entries, %d end signals, %d end audits",
			f.governanceRows(user), f.restrictionSignals("observed"), f.restrictionAudits(response.AuditActionEnded))
	}
	// The sweep after the expiry finds nothing to end.
	f.clock.Add(2 * time.Hour)
	if res := f.pass(); res.Ended != 0 {
		t.Fatalf("sweep after the early end = %+v", res)
	}
}

func TestAffectedPersonIsNeverThrottled(t *testing.T) {
	f := newFixture(t)
	user := f.user("affected@example.com")
	operator := f.user("operator2@example.com")
	// A derived signal that names the person as affected (as
	// derived.local_injection does): written the way the evaluator writes
	// one, with server-origin contributors. The contributors themselves
	// fire the fixture rule before it is bound: that firing is evaluated
	// with no binding.
	surrogate := surrogate(t, f, user)
	contributors := []string{
		f.denied(user, securitysignal.OriginServer, "/a"), f.denied(user, securitysignal.OriginServer, "/b"),
		f.denied(user, securitysignal.OriginServer, "/c"),
	}
	f.pass()
	f.bind(`{"throttle_user": {}}`)
	f.clock.Add(2 * time.Hour) // past the fixture rule's own window
	affected := uuid.NewString()
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		_, _, err := f.ing.WriteDerived(context.Background(), tx, securitysignal.Derived{
			EventID: affected, Time: f.clock.Now(), Type: fixtureRule, ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](7),
			SubjectType: "user", Subject: surrogate, SubjectAffected: true,
			Count: 3, FirstSeen: f.clock.Now(), LastSeen: f.clock.Now(), Contributing: contributors,
		})
		if err != nil {
			return err
		}
		return recordFire(tx, f, affected, contributors, 3)
	}); err != nil {
		t.Fatal(err)
	}
	f.pass()
	var outcome string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT outcome FROM elitea_runtime.security_signal_response_evaluations WHERE derived_event_id = $1`, affected).
		Scan(&outcome); err != nil || outcome != response.OutcomeAffected {
		t.Fatalf("rule path outcome %q, %v; want affected", outcome, err)
	}
	// The manual route refuses it too.
	_, err := f.engine.StartManual(context.Background(), response.ManualStart{
		SignalEventID: affected, Kind: response.KindThrottleUser, OperatorID: operator,
	})
	if !errors.Is(err, response.ErrAffected) {
		t.Fatalf("manual start: %v, want ErrAffected", err)
	}
	if len(f.responses()) != 0 || f.governanceRows(user) != 0 {
		t.Fatal("an affected person was throttled")
	}
	// The same person as the subject of a contributor (a stored row; the
	// later ones of its window were folded into it) can be throttled by an
	// operator, with bounds.
	rpm, duration := int64(2), int64(120)
	started, err := f.engine.StartManual(context.Background(), response.ManualStart{
		SignalEventID: contributors[0], Kind: response.KindThrottleUser, OperatorID: operator,
		Binding: rules.ResponseBinding{RequestsPerMin: &rpm, DurationSeconds: &duration},
	})
	if err != nil || started.Cause != response.CauseManual || started.RequestsPerMin != 2 ||
		!started.ExpiresAt.Equal(started.StartedAt.Add(2*time.Minute)) {
		t.Fatalf("manual start = %+v, %v", started, err)
	}
	// The same operator's retry from the same signal (its review was not
	// stored) answers the active throttle, so the review can name it.
	var already *response.AlreadyStartedError
	if _, err := f.engine.StartManual(context.Background(), response.ManualStart{
		SignalEventID: contributors[0], Kind: response.KindThrottleUser, OperatorID: operator,
	}); !errors.As(err, &already) || already.Existing.ID != started.ID {
		t.Fatalf("the operator's retry: %v, want AlreadyStartedError naming %d", err, started.ID)
	}
	// Another operator, or another signal, is refused.
	other := f.user("operator3@example.com")
	if _, err := f.engine.StartManual(context.Background(), response.ManualStart{
		SignalEventID: contributors[0], Kind: response.KindThrottleUser, OperatorID: other,
	}); !errors.Is(err, response.ErrAlreadyActive) || errors.As(err, &already) {
		t.Fatalf("another operator's start: %v, want ErrAlreadyActive", err)
	}
	tooFast := int64(61)
	if _, err := f.engine.StartManual(context.Background(), response.ManualStart{
		SignalEventID: contributors[0], Kind: response.KindThrottleUser, OperatorID: operator,
		Binding: rules.ResponseBinding{RequestsPerMin: &tooFast},
	}); !errors.Is(err, response.ErrInvalid) {
		t.Fatalf("out of bounds: %v, want ErrInvalid", err)
	}
}

func TestErasedPersonIsNotThrottledAndTheEraseEndsTheThrottle(t *testing.T) {
	f := newFixture(t)
	user := f.user("erased@example.com")
	f.bind(`{"throttle_user": {}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.pass()
	if f.governanceRows(user) != 1 {
		t.Fatal("no throttle to erase")
	}
	eraser := securitysignal.NewEraser(securitysignal.ErasureConfig{})
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		out, err := eraser.EraseUsers(context.Background(), tx, []objectids.UserID{user})
		if err == nil && out.ResponsesEnded != 1 {
			t.Errorf("erasure ended %d responses, want 1", out.ResponsesEnded)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f.governanceRows(user) != 0 {
		t.Fatal("the erasure left the throttle's governance entry")
	}
	views := f.responses()
	if len(views) != 1 || views[0].Active() || views[0].EndedBy != response.EndedByErasure || views[0].TargetSubject != "" {
		t.Fatalf("after erasure = %+v", views)
	}
	if n := f.count(`SELECT count(*) FROM elitea_runtime.security_signal_responses WHERE target_user_id IS NOT NULL`); n != 0 {
		t.Fatalf("%d responses still name the erased user", n)
	}
	// A new firing of the erased person resolves to nobody: no start.
	f.clock.Add(2 * time.Hour)
	other := f.user("erased-later@example.com")
	f.fire(other, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		_, err := eraser.EraseUsers(context.Background(), tx, []objectids.UserID{other})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if n := f.count(`SELECT count(*) FROM elitea_runtime.security_signal_response_evaluations WHERE outcome = 'no_subject'`); n != 1 {
		t.Fatalf("%d no_subject evaluations, want 1", n)
	}
}

func TestUnboundKindEndsByRule(t *testing.T) {
	f := newFixture(t)
	user := f.user("unbound-later@example.com")
	f.bind(`{"throttle_user": {}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.pass()
	f.bind(`{}`)
	if res := f.pass(); res.Ended != 1 {
		t.Fatalf("pass after the unbind = %+v", res)
	}
	if views := f.responses(); len(views) != 1 || views[0].EndedBy != response.EndedByRule || f.governanceRows(user) != 0 {
		t.Fatalf("after the unbind = %+v", views)
	}
}

func TestFailedEndIsCountedAndRetried(t *testing.T) {
	f := newFixture(t)
	user := f.user("retried@example.com")
	f.bind(`{"throttle_user": {"duration_seconds": 60}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.pass()
	// A trigger that refuses the governance delete makes the end fail.
	if _, err := f.pool.Exec(context.Background(), `
CREATE FUNCTION pg_temp_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$;
CREATE TRIGGER refuse_delete BEFORE DELETE ON gateway.governance_config FOR EACH ROW EXECUTE FUNCTION pg_temp_refuse();`); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(2 * time.Minute)
	res, err := f.engine.RunOnce(context.Background())
	if err == nil || res.EndFailures != 1 || res.Overdue != 1 {
		t.Fatalf("failing sweep = %+v, %v", res, err)
	}
	if views := f.responses(); len(views) != 1 || !views[0].Active() || views[0].EndFailures != 1 {
		t.Fatalf("after the failure = %+v", views)
	}
	if _, err := f.pool.Exec(context.Background(), `DROP TRIGGER refuse_delete ON gateway.governance_config`); err != nil {
		t.Fatal(err)
	}
	if res := f.pass(); res.Ended != 1 || res.Overdue != 0 {
		t.Fatalf("retried sweep = %+v", res)
	}
	if f.governanceRows(user) != 0 {
		t.Fatal("the retried end left the entry")
	}
}

// writeDerived writes a derived signal of the fixture rule with userID as
// subject over contributors, the way the evaluator writes one.
func writeDerived(t *testing.T, f *fixture, userID objectids.UserID, contributors []string) string {
	t.Helper()
	id := uuid.NewString()
	s := surrogate(t, f, userID)
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		_, _, err := f.ing.WriteDerived(context.Background(), tx, securitysignal.Derived{
			EventID: id, Time: f.clock.Now(), Type: fixtureRule, ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](7), SubjectType: "user", Subject: s,
			Count: int64(len(contributors)), FirstSeen: f.clock.Now(), LastSeen: f.clock.Now(), Contributing: contributors,
		})
		if err != nil {
			return err
		}
		return recordFire(tx, f, id, contributors, len(contributors))
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// recordFire records the fire of a hand-written derived signal, the way
// the evaluator records one: server members of the threshold.
func recordFire(tx pgx.Tx, f *fixture, derivedID string, contributors []string, server int) error {
	_, err := tx.Exec(context.Background(), `
INSERT INTO elitea_runtime.security_signal_rule_fires
    (rule_id, group_key, window_start, fired_at, member_count, derived_event_id, contributing_event_ids,
     server_member_count, threshold)
VALUES ($1, encode(sha256(convert_to($2, 'UTF8')), 'hex'), $3, $3, $4, $2::uuid, $5::text[]::uuid[], $6, $7)`,
		fixtureRule, derivedID, f.clock.Now(), len(contributors), contributors, server, fixtureThreshold)
	return err
}

func surrogate(t *testing.T, f *fixture, userID objectids.UserID) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		var err error
		s, err = securitysignal.SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

// A derived signal evaluated long after it fired (a backlog after an
// outage) starts nothing: it is recorded stale.
func TestStaleDerivedSignalStartsNothing(t *testing.T) {
	f := newFixture(t)
	user := f.user("stale@example.com")
	f.bind(`{"throttle_user": {}}`)
	f.fire(user, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.clock.Add(response.StaleAfter + time.Minute)
	if res := f.pass(); res.Started != 0 || res.Evaluated != 1 {
		t.Fatalf("pass = %+v, want one evaluation and no start", res)
	}
	if outcomes := f.strings(`SELECT outcome FROM elitea_runtime.security_signal_response_evaluations`); len(outcomes) != 1 ||
		outcomes[0] != response.OutcomeStale {
		t.Fatalf("outcomes = %v, want stale", outcomes)
	}
	if f.governanceRows(user) != 0 || len(f.responses()) != 0 {
		t.Fatal("a stale firing restricted the person")
	}
}

// A derived signal whose start fails is recorded failed and rolled back
// alone: the derived signals after it are still evaluated and started.
func TestFailingStartDoesNotHoldBackTheNextSignals(t *testing.T) {
	f := newFixture(t)
	blocked := f.user("blocked@example.com")
	next := f.user("next@example.com")
	f.bind(`{"throttle_user": {}}`)
	if _, err := f.pool.Exec(context.Background(), `
CREATE FUNCTION pg_temp_refuse_one() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF NEW.target_user_id = '`+blocked.String()+`'::uuid THEN RAISE EXCEPTION 'refused'; END IF; RETURN NEW; END $$;
CREATE TRIGGER refuse_one BEFORE INSERT ON elitea_runtime.security_signal_responses
    FOR EACH ROW EXECUTE FUNCTION pg_temp_refuse_one();`); err != nil {
		t.Fatal(err)
	}
	f.fire(blocked, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	f.fire(next, securitysignal.OriginServer, securitysignal.OriginServer, securitysignal.OriginServer)
	res := f.pass()
	if res.Evaluated != 2 || res.Started != 1 {
		t.Fatalf("pass = %+v, want two evaluations and one start", res)
	}
	if f.governanceRows(blocked) != 0 || f.governanceRows(next) != 1 {
		t.Fatalf("entries: blocked %d, next %d; want 0 and 1", f.governanceRows(blocked), f.governanceRows(next))
	}
	if n := f.count(`SELECT count(*) FROM elitea_runtime.security_signal_response_evaluations WHERE outcome = 'failed'`); n != 1 {
		t.Fatalf("%d failed evaluations, want 1", n)
	}
	if f.restrictionAudits(response.AuditActionStarted) != 1 || f.restrictionSignals("throttled") != 1 {
		t.Fatal("the failed start left its audit event or signal")
	}
	// The failed signal is not evaluated again.
	if res := f.pass(); res.Evaluated != 0 {
		t.Fatalf("second pass = %+v", res)
	}
}

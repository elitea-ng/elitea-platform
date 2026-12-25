package securityaudit_test

// ADR-0058 E2.7 (issue #2366): the append hook derives one
// access.credential_denied from a denied credential decision, in the
// transaction of the event, and never fails the decision. The test lives in
// the external package: securityaudit does not import the signal package,
// and the hook is the process-wide append observer that cmd/elitea-main
// installs (securitysignal.InstallAuditSignals). Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func hookPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := securityaudit.NewIntegrationPool(t, 4)
	signaltest.ApplyLedger(t, pool)
	return pool
}

func hookAppender(t *testing.T) *securityaudit.PostgresAppender {
	t.Helper()
	a, err := securityaudit.NewPostgresAppender("elitea-main/signal-hook-test")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// credentialDecision is a decision event shaped as the credential broker
// writes it (credentialbroker.decisionEvent).
func credentialDecision(effect securityaudit.Effect) securityaudit.SecurityEvent {
	return securityaudit.SecurityEvent{
		ID: uuid.NewString(), Type: securityaudit.TypeDecision, Time: time.Now().UTC(), TenantProjectID: 42,
		Action: securitysignal.CredentialUseAction, Effect: effect, Reasons: []string{"grant_missing"},
		PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", ExecutionID: "execution-1", DecisionID: uuid.NewString(),
		ResourceType: "credential_reference", ResourceID: "ref-1",
	}
}

func appendIn(t *testing.T, pool *pgxpool.Pool, a *securityaudit.PostgresAppender, e securityaudit.SecurityEvent) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error { return a.Append(context.Background(), tx, e) }); err != nil {
		t.Fatalf("append: %v", err)
	}
}

func outboxCount(t *testing.T, pool *pgxpool.Pool, eventID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_id = $1::uuid`, eventID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func deniedSignals(t *testing.T, pool *pgxpool.Pool, auditEventID string) []signaltest.Signal {
	t.Helper()
	var out []signaltest.Signal
	for _, s := range signaltest.SignalsOf(t, pool, securitysignal.TypeCredentialDenied) {
		if id, _ := s.Label(securitysignal.LabelAuditEvent); id == auditEventID {
			out = append(out, s)
		}
	}
	return out
}

func TestSignalHookDerivesOneSignalPerCredentialDeny(t *testing.T) {
	pool := hookPool(t)
	signaltest.Install(t)
	a := hookAppender(t)

	deny := credentialDecision(securityaudit.EffectDeny)
	appendIn(t, pool, a, deny)
	signals := deniedSignals(t, pool, deny.ID)
	if outboxCount(t, pool, deny.ID) != 1 || len(signals) != 1 {
		t.Fatalf("events %d, signals %d: want one of each", outboxCount(t, pool, deny.ID), len(signals))
	}
	if d, _ := signals[0].Label(securitysignal.LabelDecision); d != deny.DecisionID {
		t.Fatalf("decision label %q, want %q", d, deny.DecisionID)
	}

	allow := credentialDecision(securityaudit.EffectAllow)
	appendIn(t, pool, a, allow)
	if n := len(deniedSignals(t, pool, allow.ID)); n != 0 {
		t.Fatalf("an allow gave %d signals", n)
	}

	// An agent.session deny is a credential decision too; its allow is not.
	session := securityaudit.SecurityEvent{
		ID: uuid.NewString(), Type: securityaudit.TypeAgentSession, Time: time.Now().UTC(), TenantProjectID: 42,
		Action: "agent_session.open", Effect: securityaudit.EffectDeny, Reasons: []string{"profile.autonomous", "binding_revoked"},
		PrincipalRef: "system:agent-identity-broker", ExecutionID: "execution-1", ResourceType: "agent_session",
	}
	appendIn(t, pool, a, session)
	got := deniedSignals(t, pool, session.ID)
	if len(got) != 1 || got[0].Actor.Type != "unknown" {
		t.Fatalf("agent.session deny: %+v (want one signal, no person actor)", got)
	}
}

// A deny decision that is not a credential decision (an agent lifecycle
// deny) gives no signal.
func TestSignalHookIgnoresOtherDenies(t *testing.T) {
	pool := hookPool(t)
	signaltest.Install(t)
	a := hookAppender(t)
	lifecycle := credentialDecision(securityaudit.EffectDeny)
	lifecycle.Action = "agent.lifecycle.transition"
	appendIn(t, pool, a, lifecycle)
	if outboxCount(t, pool, lifecycle.ID) != 1 {
		t.Fatal("the lifecycle decision was not written")
	}
	if n := len(signaltest.SignalsOf(t, pool, securitysignal.TypeCredentialDenied)); n != 0 {
		t.Fatalf("a lifecycle deny gave %d signals", n)
	}
}

// failingOverrides fails its read with a statement error inside the
// ingest's savepoint: the aborted statement must not abort the decision's
// transaction.
type failingOverrides struct{}

func (failingOverrides) SeverityOverride(ctx context.Context, tx pgx.Tx, _ objectids.ProjectID, _ string, _ securitysignal.Disposition, _ string) (securitysignal.Severity, bool, error) {
	_, err := tx.Exec(ctx, `SELECT 1/0`)
	if err == nil {
		err = errors.New("division by zero was not refused")
	}
	return "", false, err
}

func droppedIngestErrors(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != securitysignal.InstrumentDropped {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				if reason, _ := dp.Attributes.Value("reason"); reason.AsString() == securitysignal.DropIngestError {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// The signal never fails the decision: with an ingest that errors, the
// audit event is still written, the transaction commits and the failure is
// counted.
func TestSignalHookFailureNeverFailsTheDecision(t *testing.T) {
	pool := hookPool(t)
	reader := sdkmetric.NewManualReader()
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: signaltest.Keys(), Overrides: failingOverrides{},
		Meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"),
	})
	signaltest.InstallWith(t, ingester)
	a := hookAppender(t)

	deny := credentialDecision(securityaudit.EffectDeny)
	marker := uuid.NewString()
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if err := a.Append(context.Background(), tx, deny); err != nil {
			return err
		}
		// The transaction is still usable after the failed signal.
		_, err := tx.Exec(context.Background(), `SELECT $1::uuid`, marker)
		return err
	})
	if err != nil {
		t.Fatalf("the decision's transaction failed: %v", err)
	}
	if outboxCount(t, pool, deny.ID) != 1 {
		t.Fatal("the audit event was not written")
	}
	if n := len(deniedSignals(t, pool, deny.ID)); n != 0 {
		t.Fatalf("%d signals stored", n)
	}
	if n := droppedIngestErrors(t, reader); n != 1 {
		t.Fatalf("ingest_error counted %d times, want 1", n)
	}
}

// A retried transaction gives one signal: the first attempt rolls back
// (event and signal with it), the retry commits; a second derivation of the
// same event is a duplicate.
func TestSignalHookRetriedTransactionGivesOneSignal(t *testing.T) {
	pool := hookPool(t)
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	signaltest.InstallWith(t, ingester)
	a := hookAppender(t)
	deny := credentialDecision(securityaudit.EffectDeny)

	rolledBack := errors.New("the first attempt fails after the append")
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if err := a.Append(context.Background(), tx, deny); err != nil {
			return err
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatalf("first attempt: %v", err)
	}
	if n := len(deniedSignals(t, pool, deny.ID)); n != 0 {
		t.Fatalf("a rolled-back decision left %d signals", n)
	}
	appendIn(t, pool, a, deny)
	in, ok := securitysignal.DeriveCredentialDeniedSignal(deny)
	if !ok {
		t.Fatal("no signal derived")
	}
	// A redelivery of the derived signal (another replica's hook, a replay)
	// stores nothing.
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, out, err := ingester.IngestWithOutcome(context.Background(), tx, in)
		if err == nil && !out.Duplicate {
			return errors.New("the redelivery was not a duplicate")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if outboxCount(t, pool, deny.ID) != 1 || len(deniedSignals(t, pool, deny.ID)) != 1 {
		t.Fatalf("events %d, signals %d: want one of each", outboxCount(t, pool, deny.ID), len(deniedSignals(t, pool, deny.ID)))
	}
}

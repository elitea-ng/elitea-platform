package nats

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

// TestSecuredGatewayRunsOnTheChartsPermissions runs the gateway's real NATS
// client — Connect, the bind, every counter, KV and publish operation — as
// the elitea-llm-gateway identity against a nats-server started from the NATS
// chart's own rendered config, with the assets the real bootstrap.sh created
// (#1076). A grant missing from deploy/helm/elitea/values.yaml fails here.
func TestSecuredGatewayRunsOnTheChartsPermissions(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	m := s.Material(natsconn.IdentityGateway)
	ctx := context.Background()

	// The breaker is not under test here. Its threshold is raised far above
	// what retryOnDeadline can attempt, so a slow first write is retried
	// rather than tripping the breaker (the production threshold is 3).
	c, err := Connect(ctx, Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile, CBFailureThreshold: 1000})
	if err != nil {
		t.Fatalf("Connect as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	defer c.Close()

	// The first counter write on a fresh server creates the budget stream's
	// file store, which can outlast OpTimeout on a slow runner (seen in CI as
	// "IncrBudget = 0, nats: unavailable: context deadline exceeded"). Warm
	// that store on a separate subject with the idempotent increment: a retry
	// after a lost ack is then suppressed, not counted twice. Only a deadline
	// is retried; any other error fails at once.
	warm := BudgetSubject("project", "warmup", 1700000000)
	warmErr := retryOnDeadline(func() error {
		_, _, err := c.IncrBudgetIdempotent(ctx, warm, "warmup.1", 1)
		return err
	})
	if warmErr != nil {
		t.Fatalf("IncrBudgetIdempotent warm-up: %v\nserver log:\n%s", warmErr, s.Log())
	}

	// IncrBudget is a plain, non-idempotent increment, and a deadline on it
	// says nothing about whether it landed: see freshSubjectOnDeadline.
	var subject string
	var total int64
	subject, err = freshSubjectOnDeadline(func(attempt int) string {
		return BudgetSubject("project", fmt.Sprintf("42a%d", attempt), 1700000000)
	}, func(subj string) (err error) {
		total, err = c.IncrBudget(ctx, subj, 500)
		return err
	})
	if err != nil || total != 500 {
		t.Fatalf("IncrBudget = %d, %v", total, err)
	}
	if total, err := readOnDeadline(func() (int64, error) { return c.ReadBudget(ctx, subject) }); err != nil || total != 500 {
		t.Fatalf("ReadBudget = %d, %v", total, err)
	}
	// A deadline here (seen in CI on a loaded runner, unrelated to the change
	// under test) may follow a write that landed. The message id makes the retry
	// safe, but a retry after a landed write reports applied=false, so what is
	// asserted is the counter, not which attempt applied it.
	idemErr := retryOnDeadline(func() error {
		_, _, err := c.IncrBudgetIdempotent(ctx, subject, "recovery.1", 100)
		return err
	})
	if idemErr != nil {
		t.Fatalf("IncrBudgetIdempotent: %v\nserver log:\n%s", idemErr, s.Log())
	}
	if total, err := readOnDeadline(func() (int64, error) { return c.ReadBudget(ctx, subject) }); err != nil || total != 600 {
		t.Fatalf("ReadBudget after the idempotent increment = %d, %v; want 600 applied once", total, err)
	}
	// The replay is suppressed by the duplicate window whichever attempt
	// reaches the server, so retrying it on a deadline cannot apply it.
	var applied bool
	replayErr := retryOnDeadline(func() (err error) {
		_, applied, err = c.IncrBudgetIdempotent(ctx, subject, "recovery.1", 100)
		return err
	})
	if err := replayErr; err != nil || applied {
		t.Fatalf("IncrBudgetIdempotent replay: applied=%v err=%v; the bootstrap's duplicate window must suppress it", applied, err)
	}
	// The rate-limit counters live in their own stream, whose first write
	// creates another file store and can outlast OpTimeout the same way (seen
	// in CI as "IncrRateLimit = 0, nats: unavailable: context deadline
	// exceeded"). Warm it on a separate key: IncrRateLimit is not idempotent,
	// so a timed-out write may have landed and a retry on the asserted key
	// could count twice. Only a deadline is retried.
	rlWarm := RateLimitSubject(RateKindRequests, "warmup", WindowStart(time.Now()))
	rlWarmErr := retryOnDeadline(func() error {
		_, err := c.IncrRateLimit(ctx, rlWarm, 1)
		return err
	})
	if rlWarmErr != nil {
		t.Fatalf("IncrRateLimit warm-up: %v\nserver log:\n%s", rlWarmErr, s.Log())
	}
	// The warm-up does not make the asserted write fast: every write fsyncs
	// (see freshSubjectOnDeadline), and that write timed out after a
	// successful warm-up in CI too. So the asserted increment moves to a
	// fresh key on a deadline instead of repeating on the same one.
	window := WindowStart(time.Now())
	rl, err := freshSubjectOnDeadline(func(attempt int) string {
		return RateLimitSubject(RateKindRequests, fmt.Sprintf("rule1_p42_a%d", attempt), window)
	}, func(subj string) (err error) {
		total, err = c.IncrRateLimit(ctx, subj, 1)
		return err
	})
	if err != nil || total != 1 {
		t.Fatalf("IncrRateLimit = %d, %v", total, err)
	}
	if total, err := readOnDeadline(func() (int64, error) { return c.ReadRateLimit(ctx, rl) }); err != nil || total != 1 {
		t.Fatalf("ReadRateLimit = %d, %v", total, err)
	}
	// The first write to the cooldown KV bucket creates its file store and
	// can outlast OpTimeout on a slow runner, the same way the budget stream
	// does above (seen in CI as "TryAlertCooldown first = false, nats:
	// unavailable: context deadline exceeded"). Warm the bucket on its own
	// key: a Create that timed out may still have landed, so retrying the
	// asserted key could read back "exists". Only a deadline is retried.
	coolErr := retryOnDeadline(func() error {
		_, err := c.TryAlertCooldown(ctx, "warmup.cooldown")
		return err
	})
	if coolErr != nil {
		t.Fatalf("TryAlertCooldown warm-up: %v\nserver log:\n%s", coolErr, s.Log())
	}
	// The claim moves to a fresh key on a deadline (a timed-out Create may
	// have landed, and would then read back "exists"). The second claim on
	// the same key is safe to retry: the key exists by then, so no attempt
	// of it can create anything, and every attempt answers "suppress".
	var fire bool
	coolKey, err := freshSubjectOnDeadline(func(attempt int) string {
		return fmt.Sprintf("project.42a%d.soft", attempt)
	}, func(key string) (err error) {
		fire, err = c.TryAlertCooldown(ctx, key)
		return err
	})
	if err != nil || !fire {
		t.Fatalf("TryAlertCooldown first = %v, %v", fire, err)
	}
	secondErr := retryOnDeadline(func() (err error) {
		fire, err = c.TryAlertCooldown(ctx, coolKey)
		return err
	})
	if err := secondErr; err != nil || fire {
		t.Fatalf("TryAlertCooldown second = %v, %v", fire, err)
	}
	// The first JetStream publish to GATEWAY_BUDGET_DELTAS on a fresh server
	// creates its file store (a 1 GiB reservation), which can exceed the
	// production OpTimeout (150ms, pinned on purpose) on a slow runner: seen
	// in CI as "context deadline exceeded" with no permission violation. Only
	// a deadline is retried (retryOnDeadline, under the breaker threshold set
	// above); any other error fails at once.
	//
	// A publish the chart's permissions DENY also surfaces as a deadline (the
	// server drops it and the JetStream ack never comes), so a denial IS
	// retried here. It still fails the test: every attempt times out, so the
	// Fatalf below fires, and s.RequireNoViolations reads the server's own
	// permissions-violation log. Proven with the gateway's
	// gateway.budget.delta grant removed from the rendered nats.conf.
	publishErr := retryOnDeadline(func() error {
		return c.PublishDelta(ctx, "evt-1", []byte(`{"event_id":"evt-1"}`))
	})
	if publishErr != nil {
		t.Fatalf("PublishDelta: %v\nserver log:\n%s", publishErr, s.Log())
	}
	if err := c.PublishSoftAlertEvent(ctx, "42", []byte(`{}`)); err != nil {
		t.Fatalf("PublishSoftAlertEvent: %v", err)
	}
	if err := c.PublishOpsEvent(ctx, []byte(`{}`)); err != nil {
		t.Fatalf("PublishOpsEvent: %v", err)
	}
	s.RequireNoViolations(t, natsconn.IdentityGateway)

	// What the gateway's identity must NOT do, asserted against the server's
	// own log rather than inferred from a client error.
	nc := dialAs(t, s, natsconn.IdentityGateway)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	// A refused request gets no reply, so each one waits out its own timeout.
	op := func() context.Context {
		octx, cancel := context.WithTimeout(ctx, time.Second)
		t.Cleanup(cancel)
		return octx
	}
	if _, err := js.CreateOrUpdateStream(op(), jetstream.StreamConfig{Name: BudgetStream, Subjects: []string{budgetSubjectRoot + ".>"}, AllowMsgCounter: true}); err == nil {
		t.Error("the gateway updated a stream")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.STREAM.UPDATE."+BudgetStream)
	budgetStream, err := js.Stream(op(), BudgetStream)
	if err != nil {
		t.Fatalf("stream info on %s: %v", BudgetStream, err)
	}
	if err := budgetStream.Purge(op()); err == nil {
		t.Error("the gateway purged the budget counters")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.STREAM.PURGE."+BudgetStream)
	if err := js.DeleteStream(op(), DeltasStream); err == nil {
		t.Error("the gateway deleted the deltas stream")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.STREAM.DELETE."+DeltasStream)
	// No consumer of any kind: the gateway only publishes and reads counters,
	// so it cannot point a push consumer's deliver subject anywhere, nor
	// redefine the scheduler's write-back consumer.
	if _, err := js.CreateOrUpdateConsumer(op(), DeltasStream, jetstream.ConsumerConfig{Durable: "budget-writeback", FilterSubject: DeltaSubject}); err == nil {
		t.Error("the gateway created or redefined a consumer on the deltas stream")
	}
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$JS.API.CONSUMER.CREATE."+DeltasStream+".budget-writeback."+DeltaSubject)
	_ = nc.Publish("$KV.ELITEA_CANVAS_PRESENCE.x.y", []byte("{}"))
	// elitea-main's presence family: the gateway cannot forge a roster into
	// a project's stream (#1076 F2). It is not in the gateway's account
	// either; the permission refuses it before that matters.
	_ = nc.Publish("elitea.events.project.42.presence", []byte(`{"type":"canvas.editors"}`))
	_ = nc.Publish("elitea.rt.v1.agent.d.x", []byte("{}"))
	if _, err := nc.SubscribeSync("gateway.events.project.>"); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "$KV.ELITEA_CANVAS_PRESENCE.x.y")
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "elitea.events.project.42.presence")
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", "elitea.rt.v1.agent.d.x")
	s.RequireViolation(t, natsconn.IdentityGateway, "Subscription", "gateway.events.project.>")
}

// The client refuses what the server would refuse, and the server refuses a
// certificate that maps to no user.
func TestSecuredGatewayRefusals(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	ctx := context.Background()

	if _, err := Connect(ctx, Config{URL: s.URL()}); err == nil {
		t.Error("Connect to a tls:// URL with no client material succeeded")
	}
	m := s.Material(natsconn.IdentityGateway)
	if _, err := Connect(ctx, Config{URL: s.PlainURL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile}); err == nil {
		t.Error("Connect accepted a nats:// URL beside client material")
	}
	other := s.Material(natstest.IdentityNoSAN)
	_, err := Connect(ctx, Config{URL: s.URL(), TLSCAFile: other.CAFile, TLSCertFile: other.CertFile, TLSKeyFile: other.KeyFile})
	if err == nil {
		t.Fatal("a certificate with no URI SAN connected")
	}
	if !errors.Is(err, nats.ErrAuthorization) && !strings.Contains(strings.ToLower(err.Error()), "authorization") {
		t.Errorf("refusal is not an authorization error: %v", err)
	}
}

// A gateway started before the bootstrap ran fails with the fix named.
func TestSecuredGatewayWithoutBootstrapNamesTheJob(t *testing.T) {
	s := natstest.Start(t)
	m := s.Material(natsconn.IdentityGateway)
	_, err := Connect(context.Background(), Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile})
	if err == nil || !strings.Contains(err.Error(), "nats-bootstrap") {
		t.Fatalf("Connect before the bootstrap: %v; want an error naming nats-bootstrap", err)
	}
	s.RequireNoViolations(t, natsconn.IdentityGateway)
}

// warmUpBound is how long retryOnDeadline keeps retrying in total. The first
// write to each of the gateway's streams and its KV bucket on a fresh server
// creates that asset's file store; on a loaded runner that has outlasted the
// production OpTimeout (150ms, pinned on purpose) several times in a row,
// which a fixed count of short retries did not cover (CI: "IncrRateLimit
// warm-up: nats: unavailable: context deadline exceeded" with JetStream up).
// Connect has already read every asset's stream info, so each asset exists;
// its first write is the slowest, but any later write can outlast OpTimeout
// too (see freshSubjectOnDeadline).
const warmUpBound = 30 * time.Second

// retryOnDeadline runs op until it returns nil or an error that is not a
// deadline, or until warmUpBound has passed, and answers the last error.
// mapErr wraps the cause with %v, so the deadline is only in the text. Each
// attempt is bounded by the client's OpTimeout; the pause between attempts
// grows from 50ms to 1s so a slow file store gets room without the loop
// spinning.
func retryOnDeadline(op func() error) error {
	stop := time.Now().Add(warmUpBound)
	pause := 50 * time.Millisecond
	for {
		err := op()
		if !isDeadline(err) || time.Now().After(stop) {
			return err
		}
		time.Sleep(pause)
		if pause < time.Second {
			pause *= 2
		}
	}
}

func dialAs(t *testing.T, s *natstest.Server, identity string) *nats.Conn {
	t.Helper()
	m := s.Material(identity)
	nc, err := nats.Connect(s.URL(),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(identity)),
		nats.Secure(natsconn.BaseTLSConfig()),
		nats.ClientTLSConfig(m.ClientCertificate, m.RootCAs),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}),
	)
	if err != nil {
		t.Fatalf("dial as %s: %v", identity, err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// isDeadline reports whether err is (or wraps, through mapErr's %v) a
// context deadline.
func isDeadline(err error) bool {
	return err != nil && strings.Contains(err.Error(), context.DeadlineExceeded.Error())
}

// freshSubjectOnDeadline runs a non-idempotent op (a plain Nats-Incr, a KV
// Create) against subjectFor(0) and, while it answers a deadline, against
// subjectFor(1), subjectFor(2), ... It answers the subject of the attempt
// that returned, and that attempt's error.
//
// Why: the chart's JetStream runs with sync_interval: always, so every
// write is fsynced before it is acked. On a loaded CI runner (the whole
// module's -race suite in parallel on one disk) a single fsync has outlasted
// the production OpTimeout (150ms, pinned on purpose, not what is under test
// here) with every asset already warm: CI saw "IncrRateLimit = 0, nats:
// unavailable: context deadline exceeded" right after a successful warm-up.
// No warm-up or readiness signal removes that, because it is not a cold
// start; it is per-write latency.
//
// A deadline does not say whether the write landed: it may have been
// persisted with the ack lost, or still be in flight. Retrying it on the same
// subject could count it twice, and reading the counter back to decide races
// a write that lands after the read. A fresh subject per attempt makes the
// outcome exact: a late write lands on a subject nothing asserts on, and the
// returned subject has seen exactly one write, the one that answered. What
// the test proves is unchanged: the chart's permissions let the gateway's
// identity perform the operation, and it reports the exact value.
func freshSubjectOnDeadline(subjectFor func(attempt int) string, op func(subject string) error) (string, error) {
	stop := time.Now().Add(warmUpBound)
	for attempt := 0; ; attempt++ {
		subject := subjectFor(attempt)
		err := op(subject)
		if !isDeadline(err) || time.Now().After(stop) {
			return subject, err
		}
	}
}

// readOnDeadline retries an idempotent read on a deadline, exactly like
// retryOnDeadline.
func readOnDeadline(read func() (int64, error)) (int64, error) {
	var total int64
	err := retryOnDeadline(func() (err error) {
		total, err = read()
		return err
	})
	return total, err
}

package securitysignal

// The Main half of ADR-0058 E1.2 (#2343): elitea-main drains the gateway's
// security-signal stream through MAIN's service imports, and can do nothing
// else with it. Run against a nats-server started from the NATS chart's own
// rendered permission table after the real bootstrap.sh created the stream
// and the consumer (libs/go/natsconn/natstest). The consumer of E1.8 (#2349)
// is not built yet; this test plays its bind, pull and ack with plain nats.go
// as the elitea-main identity, so the grants it will need are proven now.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
)

func TestSecuredMainDrainsTheGatewaySignalStreamOnly(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	ctx := context.Background()
	op := func() context.Context {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		t.Cleanup(cancel)
		return c
	}

	// The gateway publishes two signals, each with its event id as Nats-Msg-Id.
	gw, err := jetstream.New(dialAs(t, s, natsconn.IdentityGateway))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := gw.Publish(op(), "gateway.security.signal.v1.content", []byte(`{}`),
			jetstream.WithMsgID(fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i))); err != nil {
			t.Fatalf("publish as the gateway: %v\nserver log:\n%s", err, s.Log())
		}
	}

	// elitea-main binds the consumer through its JS.GATEWAY.API prefix,
	// pulls and acks.
	main := dialAs(t, s, natsconn.IdentityMain)
	js, err := jetstream.NewWithAPIPrefix(main, natsconn.MainGatewayJSAPIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	cons, err := js.Consumer(op(), natsconn.SecuritySignalStream, natsconn.SecuritySignalConsumer)
	if err != nil {
		t.Fatalf("bind as elitea-main: %v\nserver log:\n%s", err, s.Log())
	}
	batch, err := cons.Fetch(2, jetstream.FetchMaxWait(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(op()); err != nil {
			t.Fatalf("ack as elitea-main: %v\nserver log:\n%s", err, s.Log())
		}
		got++
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("pulled %d signals, want 2", got)
	}
	info, err := cons.Info(op())
	if err != nil {
		t.Fatal(err)
	}
	if info.NumAckPending != 0 || info.NumPending != 0 {
		t.Fatalf("after the acks pending = %d, ack pending = %d; want both 0", info.NumPending, info.NumAckPending)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)

	// What elitea-main must NOT do: publish a signal (it would speak for the
	// gateway), create or redefine a consumer on the stream (a push consumer
	// could deliver every signal onto a subject of its choosing), or reach
	// any other GATEWAY consumer.
	_ = main.Publish("gateway.security.signal.v1.content", []byte(`{}`))
	_ = main.Flush()
	s.RequireViolation(t, natsconn.IdentityMain, "Publish", "gateway.security.signal.v1.content")

	filter := natsconn.SecuritySignalSubjects
	if _, err := js.CreateOrUpdateConsumer(op(), natsconn.SecuritySignalStream, jetstream.ConsumerConfig{Durable: "rogue", FilterSubject: filter}); err == nil {
		t.Error("elitea-main created a consumer on the signal stream")
	}
	s.RequireViolation(t, natsconn.IdentityMain, "Publish",
		natsconn.MainGatewayJSAPIPrefix+".CONSUMER.CREATE."+natsconn.SecuritySignalStream+".rogue."+filter)
	if _, err := js.CreateOrUpdatePushConsumer(op(), natsconn.SecuritySignalStream, jetstream.ConsumerConfig{
		Durable: natsconn.SecuritySignalConsumer, FilterSubject: filter, DeliverSubject: "elitea.events.project.1.presence",
		AckPolicy: jetstream.AckNonePolicy,
	}); err == nil {
		t.Error("elitea-main redefined security-signal-ingest as a push consumer")
	}
	s.RequireViolation(t, natsconn.IdentityMain, "Publish",
		natsconn.MainGatewayJSAPIPrefix+".CONSUMER.CREATE."+natsconn.SecuritySignalStream+"."+natsconn.SecuritySignalConsumer+"."+filter)
	if _, err := js.Consumer(op(), "GATEWAY_BUDGET_DELTAS", "budget-writeback"); err == nil {
		t.Error("elitea-main bound the scheduler's budget-writeback consumer")
	}
	s.RequireViolation(t, natsconn.IdentityMain, "Publish",
		natsconn.MainGatewayJSAPIPrefix+".CONSUMER.INFO.GATEWAY_BUDGET_DELTAS.budget-writeback")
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

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
)

// elitea-main's real credential change publisher, on its real events
// connection, publishes on the chart's permission table without a violation,
// and the gateway's identity receives the event through GATEWAY's import
// (issue #3515).
func TestSecuredCredentialChangeReachesTheGateway(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	env := s.Lookup(eventsNATSPrefix, natsconn.IdentityMain, map[string]string{eventsNATSURLEnv: s.URL()})
	conn, err := newEventsNATSConn(env, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)

	gw, err := nats.Connect(s.URL(),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(natsconn.IdentityGateway)),
		nats.Secure(natsconn.BaseTLSConfig()),
		nats.ClientTLSConfig(s.Material(natsconn.IdentityGateway).ClientCertificate, s.Material(natsconn.IdentityGateway).RootCAs),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	sub, err := gw.SubscribeSync(natsconn.CredentialChangeSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.Flush(); err != nil {
		t.Fatal(err)
	}

	notifier := newCredentialChangeNotifier(conn, nil)
	if notifier == nil {
		t.Fatal("no notifier on a live connection")
	}
	notifier.VaultChanged(context.Background(), objectids.ProjectIDFromTestNumber(42))
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("the credential change never reached GATEWAY: %v\nserver log:\n%s", err, s.Log())
	}
	if string(msg.Data) != `{"v":1,"owner_project_id":"`+objectids.ProjectIDFromTestNumber(42).String()+`"}` {
		t.Fatalf("received %s", msg.Data)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
}

// A publish the account may not make is refused by the server after
// Publish returned nil. The publisher counts that denial as refused, and the
// connection's own error handler still runs. The scheduler's identity stands
// in for a MAIN account without the publish grant.
func TestSecuredRefusedCredentialChangeIsObserved(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	material := s.Material(natsconn.IdentityScheduler)
	conn, err := nats.Connect(s.URL(),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(natsconn.IdentityScheduler)),
		nats.Secure(natsconn.BaseTLSConfig()),
		nats.ClientTLSConfig(material.ClientCertificate, material.RootCAs),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	seen := make(chan error, 4)
	conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { seen <- err })

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	publisher, err := credentialchange.NewPublisher(conn, nil, provider.Meter("t"))
	if err != nil {
		t.Fatal(err)
	}
	observeCredentialChangeErrors(conn, publisher)
	publisher.VaultChanged(context.Background(), objectids.ProjectIDFromTestNumber(42))
	_ = conn.Flush()
	select {
	case err := <-seen:
		if !strings.Contains(strings.ToLower(err.Error()), "permissions violation for publish") {
			t.Fatalf("async error = %v, want the publish violation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the connection's handler never saw the refusal\nserver log:\n%s", s.Log())
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, point := range sum.DataPoints {
					outcome, _ := point.Attributes.Value("outcome")
					outcomes[outcome.AsString()] += point.Value
				}
			}
		}
	}
	if outcomes[credentialchange.OutcomeRefused] != 1 {
		t.Fatalf("outcomes = %v, want one refused", outcomes)
	}
}

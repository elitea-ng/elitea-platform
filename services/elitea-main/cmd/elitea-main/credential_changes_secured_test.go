package main

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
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
	notifier.VaultChanged(context.Background(), 42)
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("the credential change never reached GATEWAY: %v\nserver log:\n%s", err, s.Log())
	}
	if string(msg.Data) != `{"v":1,"owner_project_id":42}` {
		t.Fatalf("received %s", msg.Data)
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
}

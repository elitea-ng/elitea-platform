package nats

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// TestSecuredCredentialChangesCrossFromMainToTheGateway runs the credential
// change flow (issue #3515) on the chart's rendered permission table:
// elitea-main publishes the subject in MAIN, the gateway's real client
// receives it through GATEWAY's import, and nobody else can read or write
// it.
func TestSecuredCredentialChangesCrossFromMainToTheGateway(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	m := s.Material(natsconn.IdentityGateway)
	c, err := Connect(context.Background(), Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile})
	if err != nil {
		t.Fatalf("Connect as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	defer c.Close()

	got := make(chan []byte, 4)
	if err := c.SubscribeCredentialChanges(func(data []byte) { got <- data }, func() {}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := c.nc.FlushTimeout(2 * time.Second); err != nil {
		t.Fatal(err)
	}

	payload, err := natsconn.EncodeCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(7), ConfigurationID: "00000000-0000-4000-8000-000000000042"})
	if err != nil {
		t.Fatal(err)
	}
	main := dialAs(t, s, natsconn.IdentityMain)
	if err := main.Publish(natsconn.CredentialChangeSubject, payload); err != nil {
		t.Fatal(err)
	}
	if err := main.FlushTimeout(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-got:
		if string(data) != string(payload) {
			t.Fatalf("received %s, want %s", data, payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("the gateway did not receive elitea-main's credential change\nserver log:\n%s", s.Log())
	}

	// The gateway cannot forge one: its publish is a violation, and nothing
	// arrives.
	gw := dialAs(t, s, natsconn.IdentityGateway)
	_ = gw.Publish(natsconn.CredentialChangeSubject, payload)
	_ = gw.FlushTimeout(2 * time.Second)
	s.RequireViolation(t, natsconn.IdentityGateway, "Publish", natsconn.CredentialChangeSubject)
	select {
	case data := <-got:
		t.Fatalf("the gateway's own publish was delivered: %s", data)
	case <-time.After(300 * time.Millisecond):
	}

	// elitea-main publishes and does not read it; no other plane reads it.
	for _, id := range []string{
		natsconn.IdentityMain, natsconn.IdentityScheduler, natsconn.IdentityMainRuntime,
		natsconn.IdentityWorker, natsconn.IdentitySubappDeepWiki, natsconn.IdentityBootstrapGateway,
	} {
		nc := dialAs(t, s, id)
		if _, err := nc.SubscribeSync(natsconn.CredentialChangeSubject); err != nil {
			t.Fatalf("%s subscribe: %v", id, err)
		}
		_ = nc.FlushTimeout(2 * time.Second)
		s.RequireViolation(t, id, "Subscription", natsconn.CredentialChangeSubject)
	}
}

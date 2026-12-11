package nats

// credential_changes.go — the gateway's subscription to elitea-main's
// credential change events (issue #3515). The subject is in the MAIN
// account; MAIN exports it to GATEWAY only, and GATEWAY imports it unmapped
// (deploy/helm/elitea/values.yaml). The gateway's identity may subscribe to
// it and may not publish it.

import (
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

// ErrNoSubscriber is a client whose connection cannot subscribe (a test
// fake).
var ErrNoSubscriber = errors.New("nats: the connection cannot subscribe")

// subscriber is the core-NATS subscribe surface of *nats.Conn.
type subscriber interface {
	Subscribe(subject string, cb nats.MsgHandler) (*nats.Subscription, error)
	SetReconnectHandler(cb nats.ConnHandler)
}

// SubscribeCredentialChanges delivers the payload of every event on
// natsconn.CredentialChangeSubject to onChange, and calls onReconnect each
// time the connection comes back after a loss. Events published while the
// connection was down are lost (core NATS), so onReconnect must drop what
// they could have named.
//
// It replaces the connection's reconnect handler; the client sets no other.
// The subscription ends when the client is closed.
func (c *Client) SubscribeCredentialChanges(onChange func(data []byte), onReconnect func()) error {
	sub, ok := c.nc.(subscriber)
	if !ok || onChange == nil {
		return ErrNoSubscriber
	}
	if onReconnect != nil {
		sub.SetReconnectHandler(func(*nats.Conn) { onReconnect() })
	}
	if _, err := sub.Subscribe(natsconn.CredentialChangeSubject, func(m *nats.Msg) { onChange(m.Data) }); err != nil {
		return fmt.Errorf("nats: subscribe to the credential change events: %w", err)
	}
	return nil
}

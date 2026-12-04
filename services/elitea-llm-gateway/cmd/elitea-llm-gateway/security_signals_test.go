package main

// ADR-0058 E1.4a (#2345): the composition of the security signal publisher.

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

func TestNoNATSBuildsNoPublisher(t *testing.T) {
	p := buildSignalPublisher(false, func() server.NATSClient { return nil }, signalpub.New(nil), nil, quietLogger())
	if p != nil {
		t.Fatal("a gateway without GATEWAY_NATS_URL built a signal publisher")
	}
	// The nil publisher is a no-op on the request path.
	p.Publish(signalpub.Signal{})
}

func TestNATSConfiguredBuildsAPublisherWithoutAKey(t *testing.T) {
	p := buildSignalPublisher(true, func() server.NATSClient { return nil }, signalpub.New(nil), nil, quietLogger())
	if p == nil {
		t.Fatal("no publisher with NATS configured: a key or a connection that comes later would never publish")
	}
	p.Stop(context.Background())
}

func TestCurrentSignalTransportHasNoTypedNil(t *testing.T) {
	if tr := currentSignalTransport(func() server.NATSClient { return nil })(); tr != nil {
		t.Fatalf("transport = %#v, want a nil interface while there is no NATS client", tr)
	}
}

type orderServers struct{ order *[]string }

func (o orderServers) ShutdownHTTP(context.Context) error { return nil }
func (o orderServers) Close()                             { *o.order = append(*o.order, "close") }

type recordingTransport struct{ order *[]string }

func (r recordingTransport) PublishSignal(context.Context, *nats.Msg) error {
	*r.order = append(*r.order, "publish")
	return nil
}

func TestQueuedSignalsArePublishedBeforeNATSCloses(t *testing.T) {
	var order []string
	keys := newSigningSet(t)
	p := signalpub.NewPublisher(signalpub.Config{
		Signer: signalpub.New(keys.Signer()), Logger: quietLogger(), Workers: 1,
		Transport: func() signalpub.Transport { return recordingTransport{order: &order} },
	})
	id, _ := signalpub.ParseEventID("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	typ, _ := signalpub.ParseType("content.prompt_injection")
	p.Publish(signalpub.NewSignal(id, typ, signalpub.Disposition("blocked"), testNow()))
	signalFlushingServers{httpShutdowner: orderServers{order: &order}, signals: p}.Close()
	if len(order) != 2 || order[0] != "publish" || order[1] != "close" {
		t.Fatalf("shutdown order = %v, want the queued signal published before NATS closes", order)
	}
}

func testNow() time.Time { return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC) }

// newSigningSet loads a fresh signing key file (signalKeyFiles).
func newSigningSet(t *testing.T) *signalkeys.Set {
	t.Helper()
	_, signing := signalKeyFiles(t)
	set := signalkeys.Load(signalkeys.Config{Logger: quietLogger(), Lookup: func(name string) (string, bool) {
		if name == signalkeys.SigningKeyFileEnv {
			return signing, true
		}
		return "", false
	}})
	if !signalpub.New(set.Signer()).On() {
		t.Fatal("the test signing key did not load")
	}
	return set
}

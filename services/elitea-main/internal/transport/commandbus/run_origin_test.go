package commandbus

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

type runOriginResolverStub struct {
	origin *runtimev1.WorkerRunOriginV1
	err    error
	calls  int
}

func (s *runOriginResolverStub) WorkerRunOrigin(context.Context, *runtimev1.WorkerCommandV1) (*runtimev1.WorkerRunOriginV1, error) {
	s.calls++
	return s.origin, s.err
}

func preparedRunOriginCommand(t *testing.T, resolver RunOriginResolver) (*runtimev1.WorkerCommandV1, error) {
	t.Helper()
	signer := &signerStub{}
	producer, err := NewAgentExecutionProducer(validAgentProducerConfig(), signer, &appenderStub{})
	if err != nil {
		t.Fatal(err)
	}
	if resolver != nil {
		producer.WithRunOrigin(resolver)
	}
	if _, err := producer.PrepareAgentExecution(context.Background(), validAgentTransportDispatch()); err != nil {
		return nil, err
	}
	command := &runtimev1.WorkerCommandV1{}
	if err := proto.Unmarshal(signer.exact, command); err != nil {
		t.Fatal(err)
	}
	return command, nil
}

// A run that no webhook started has no field 74, so its signed bytes are those
// of a producer without the resolver and a worker of an earlier release
// accepts it. A webhook run carries the origin in the signed bytes, and a
// resolver error signs nothing.
func TestProducerSignsTheRunOriginOnlyForAWebhookRun(t *testing.T) {
	legacy, err := preparedRunOriginCommand(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := preparedRunOriginCommand(t, &runOriginResolverStub{})
	if err != nil {
		t.Fatal(err)
	}
	legacy.DeadlineUnixMillis, other.DeadlineUnixMillis = 0, 0
	if !proto.Equal(legacy, other) || other.GetRunOrigin() != nil {
		t.Fatal("a run that no webhook started changed the command")
	}
	resolver := &runOriginResolverStub{origin: &runtimev1.WorkerRunOriginV1{TriggerOrigin: "webhook"}}
	webhook, err := preparedRunOriginCommand(t, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if webhook.GetRunOrigin().GetTriggerOrigin() != "webhook" || resolver.calls != 1 {
		t.Fatalf("signed origin = %v, calls = %d", webhook.GetRunOrigin(), resolver.calls)
	}
	webhook.DeadlineUnixMillis, webhook.RunOrigin = 0, nil
	if !proto.Equal(legacy, webhook) {
		t.Fatal("the origin changed more than field 74")
	}
	if _, err := preparedRunOriginCommand(t, &runOriginResolverStub{err: errors.New("down")}); err == nil {
		t.Fatal("a command was signed without the origin it should carry")
	}
}

// Only agent execution commands carry a run origin.
func TestTheRunOriginIsOnlyAskedForAgentCommands(t *testing.T) {
	signer := &signerStub{}
	producer, err := NewProducer(validProducerConfig(), signer, &appenderStub{})
	if err != nil {
		t.Fatal(err)
	}
	resolver := &runOriginResolverStub{origin: &runtimev1.WorkerRunOriginV1{TriggerOrigin: "webhook"}}
	producer.WithRunOrigin(resolver)
	if _, err := producer.PrepareValidation(context.Background(), validTransportDispatch()); err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 0 {
		t.Fatalf("calls = %d", resolver.calls)
	}
}

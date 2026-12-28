package workerrunorigin

import (
	"context"
	"errors"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

type readerStub struct {
	webhook bool
	err     error
	asked   [][2]string
}

func (s *readerStub) WebhookRun(_ context.Context, executionID, rootExecutionID string) (bool, error) {
	s.asked = append(s.asked, [2]string{executionID, rootExecutionID})
	return s.webhook, s.err
}

func agentCommand(execution, root string) *runtimev1.WorkerCommandV1 {
	return &runtimev1.WorkerCommandV1{
		ExecutionId: execution, RootExecutionId: root,
		CapabilityCommand: &runtimev1.WorkerCommandV1_AgentExecution{AgentExecution: &runtimev1.AgentExecutionCommandV1{}},
	}
}

func TestAWebhookRunCarriesTheOriginFromTheStoredRecord(t *testing.T) {
	t.Parallel()
	reader := &readerStub{webhook: true}
	resolver, err := NewResolver(reader)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := resolver.WorkerRunOrigin(context.Background(), agentCommand("exec-2", "exec-1"))
	if err != nil || origin.GetTriggerOrigin() != OriginWebhook {
		t.Fatalf("origin = %v, err = %v", origin, err)
	}
	// The record of the root counts, so a child and a continuation keep the flag.
	if len(reader.asked) != 1 || reader.asked[0] != [2]string{"exec-2", "exec-1"} {
		t.Fatalf("asked = %v", reader.asked)
	}
}

func TestAnotherRunCarriesNoOrigin(t *testing.T) {
	t.Parallel()
	resolver, _ := NewResolver(&readerStub{})
	if origin, err := resolver.WorkerRunOrigin(context.Background(), agentCommand("exec-1", "exec-1")); origin != nil || err != nil {
		t.Fatalf("origin = %v, err = %v", origin, err)
	}
	// A command that is not an agent execution is never asked about.
	reader := &readerStub{webhook: true}
	resolver, _ = NewResolver(reader)
	if origin, err := resolver.WorkerRunOrigin(context.Background(), &runtimev1.WorkerCommandV1{ExecutionId: "exec-1"}); origin != nil || err != nil || len(reader.asked) != 0 {
		t.Fatalf("origin = %v, err = %v, asked = %v", origin, err, reader.asked)
	}
}

func TestAReadFailureSignsNothing(t *testing.T) {
	t.Parallel()
	resolver, _ := NewResolver(&readerStub{err: errors.New("down")})
	if _, err := resolver.WorkerRunOrigin(context.Background(), agentCommand("exec-1", "")); err == nil {
		t.Fatal("a command would be signed without the origin it should carry")
	}
	if _, err := NewResolver(nil); err == nil {
		t.Fatal("want an error for a missing reader")
	}
}

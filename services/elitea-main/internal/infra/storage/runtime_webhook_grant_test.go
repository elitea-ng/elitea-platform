package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// fakeWebhookGrantSink records the asks and answers a fixed decision.
type fakeWebhookGrantSink struct {
	allowed bool
	reason  string
	err     error
	calls   []WebhookGrantUseCall
}

func (f *fakeWebhookGrantSink) UseWebhookGrant(_ context.Context, call WebhookGrantUseCall) (bool, string, error) {
	f.calls = append(f.calls, call)
	return f.allowed, f.reason, f.err
}

func webhookGrantUseService(t *testing.T, sink WebhookGrantUseSink, authErr error) *RuntimeWebhookGrantService {
	t.Helper()
	authorizer := agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		if authErr != nil {
			return RuntimeContextAuthorization{}, authErr
		}
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(7)}, nil
	})
	service, err := NewRuntimeWebhookGrantService(authorizer, sink)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

var webhookGrantUseRequest = RuntimeWebhookGrantUseRequest{
	InterruptID: "call-1", ToolkitName: "jira", ToolkitType: "jira", ToolName: "create_issue", Target: "ENG",
}

// The project and the execution are the claim's; the request cannot name them.
func TestUseWebhookGrantAsksForTheClaimedRunOnly(t *testing.T) {
	sink := &fakeWebhookGrantSink{allowed: true}
	result, err := webhookGrantUseService(t, sink, nil).Use(context.Background(), ContentClaim{ExecutionID: "e-1", Generation: 1}, webhookGrantUseRequest)
	if err != nil || !result.Allowed || result.Reason != "" || result.SchemaVersion != RuntimeWebhookGrantUseSchemaVersion {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if len(sink.calls) != 1 || sink.calls[0].ExecutionID != "e-1" ||
		sink.calls[0].ProjectID != objectids.ProjectIDFromTestNumber(7) || sink.calls[0].Target != "ENG" {
		t.Fatalf("calls = %+v", sink.calls)
	}
}

func TestUseWebhookGrantAnswersNoWithItsReason(t *testing.T) {
	sink := &fakeWebhookGrantSink{reason: "limit_reached"}
	result, err := webhookGrantUseService(t, sink, nil).Use(context.Background(), ContentClaim{ExecutionID: "e-1"}, webhookGrantUseRequest)
	if err != nil || result.Allowed || result.Reason != "limit_reached" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

// A reason never rides along with a yes.
func TestUseWebhookGrantDropsTheReasonOfAYes(t *testing.T) {
	sink := &fakeWebhookGrantSink{allowed: true, reason: "stale"}
	result, err := webhookGrantUseService(t, sink, nil).Use(context.Background(), ContentClaim{ExecutionID: "e-1"}, webhookGrantUseRequest)
	if err != nil || !result.Allowed || result.Reason != "" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

// A sink error is an error, never a yes: the worker reads it as "ask".
func TestUseWebhookGrantNeverTurnsAnErrorIntoYes(t *testing.T) {
	sink := &fakeWebhookGrantSink{allowed: true, err: errors.New("database down")}
	result, err := webhookGrantUseService(t, sink, nil).Use(context.Background(), ContentClaim{ExecutionID: "e-1"}, webhookGrantUseRequest)
	if err == nil || result.Allowed {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

// A claim the authorizer refuses reaches nothing.
func TestUseWebhookGrantRefusesAnUnauthorizedClaim(t *testing.T) {
	sink := &fakeWebhookGrantSink{allowed: true}
	_, err := webhookGrantUseService(t, sink, ErrContentUnauthorized).Use(context.Background(), ContentClaim{ExecutionID: "e-1"}, webhookGrantUseRequest)
	if !errors.Is(err, ErrContentUnauthorized) || len(sink.calls) != 0 {
		t.Fatalf("err = %v, calls = %d", err, len(sink.calls))
	}
}

func TestUseWebhookGrantRefusesAnIncompleteAsk(t *testing.T) {
	for name, request := range map[string]RuntimeWebhookGrantUseRequest{
		"no call id": {ToolkitName: "jira", ToolName: "create_issue"},
		"no toolkit": {InterruptID: "c", ToolName: "create_issue"},
		"no tool":    {InterruptID: "c", ToolkitName: "jira"},
	} {
		sink := &fakeWebhookGrantSink{allowed: true}
		_, err := webhookGrantUseService(t, sink, nil).Use(context.Background(), ContentClaim{ExecutionID: "e-1"}, request)
		if !errors.Is(err, ErrContentRejected) || len(sink.calls) != 0 {
			t.Errorf("%s: err = %v, calls = %d", name, err, len(sink.calls))
		}
	}
}

func TestUseWebhookGrantWithoutServiceIsUnavailable(t *testing.T) {
	var service *RuntimeWebhookGrantService
	if _, err := service.Use(context.Background(), ContentClaim{}, webhookGrantUseRequest); err == nil {
		t.Fatal("a missing service answered")
	}
	if _, err := NewRuntimeWebhookGrantService(nil, nil); err == nil {
		t.Fatal("a service without its dependencies was built")
	}
}

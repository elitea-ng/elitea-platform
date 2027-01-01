package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
)

type fakeDiscoveryJudge struct {
	answer discoveryclearance.Answer
	err    error
	calls  []DiscoveryClearanceCall
}

func (f *fakeDiscoveryJudge) JudgeDiscoveryCall(_ context.Context, call DiscoveryClearanceCall) (discoveryclearance.Answer, error) {
	f.calls = append(f.calls, call)
	return f.answer, f.err
}

func discoveryCheck(t *testing.T, judge DiscoveryClearanceJudge, authErr error) *RuntimeDiscoveryClearanceService {
	t.Helper()
	service, err := NewRuntimeDiscoveryClearanceService(
		agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			if authErr != nil {
				return RuntimeContextAuthorization{}, authErr
			}
			return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(7)}, nil
		}), judge)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func discoveryRequest() RuntimeDiscoveryClearanceRequest {
	return RuntimeDiscoveryClearanceRequest{
		Phase: DiscoveryPhaseJudge, CallID: "call-1", ToolkitName: "git", ToolkitType: "github",
		ToolName: "create_issue", CallName: "create_issue", ArgumentDigest: "sha256:" + strings.Repeat("a", 64),
	}
}

func TestTheDiscoveryCheckAsksForTheClaimedRunAndCarriesTheVerdict(t *testing.T) {
	for _, answer := range []discoveryclearance.Answer{
		{Verdict: discoveryclearance.Run},
		{Verdict: discoveryclearance.Ask, MayAllow: true},
		{Verdict: discoveryclearance.Refuse, Refusal: discoveryclearance.RefusedSuspended},
	} {
		judge := &fakeDiscoveryJudge{answer: answer}
		result, err := discoveryCheck(t, judge, nil).Check(context.Background(), ContentClaim{ExecutionID: "e-1", Generation: 3}, discoveryRequest())
		if err != nil || result.SchemaVersion != RuntimeDiscoveryClearanceSchemaVersion || result.Verdict != string(answer.Verdict) ||
			(result.Message != "") != (answer.Verdict == discoveryclearance.Refuse) {
			t.Errorf("%s: result = %+v, err = %v", answer.Verdict, result, err)
		}
		if len(judge.calls) != 1 || judge.calls[0].ExecutionID != "e-1" || judge.calls[0].Generation != 3 {
			t.Errorf("calls = %+v", judge.calls)
		}
	}
}

func TestTheDiscoveryCheckNeverTurnsAnErrorIntoAnAnswer(t *testing.T) {
	judge := &fakeDiscoveryJudge{answer: discoveryclearance.Answer{Verdict: discoveryclearance.Run}, err: errors.New("database down")}
	if result, err := discoveryCheck(t, judge, nil).Check(context.Background(), ContentClaim{ExecutionID: "e-1"}, discoveryRequest()); err == nil || result.Verdict != "" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestTheDiscoveryCheckRefusesAClaimAndARequestBeforeTheJudge(t *testing.T) {
	judge := &fakeDiscoveryJudge{}
	if _, err := discoveryCheck(t, judge, ErrContentUnauthorized).Check(context.Background(), ContentClaim{}, discoveryRequest()); !errors.Is(err, ErrContentUnauthorized) {
		t.Errorf("an unauthorized claim: err = %v", err)
	}
	for name, change := range map[string]func(*RuntimeDiscoveryClearanceRequest){
		"phase":        func(r *RuntimeDiscoveryClearanceRequest) { r.Phase = "run" },
		"call id":      func(r *RuntimeDiscoveryClearanceRequest) { r.CallID = " " },
		"tool":         func(r *RuntimeDiscoveryClearanceRequest) { r.ToolName = "" },
		"call name":    func(r *RuntimeDiscoveryClearanceRequest) { r.CallName = "" },
		"toolkit":      func(r *RuntimeDiscoveryClearanceRequest) { r.ToolkitName = strings.Repeat("x", 513) },
		"digest":       func(r *RuntimeDiscoveryClearanceRequest) { r.ArgumentDigest = "sha256:abc" },
		"zero byte":    func(r *RuntimeDiscoveryClearanceRequest) { r.ToolkitType = "a\x00" },
		"long version": func(r *RuntimeDiscoveryClearanceRequest) { r.AgentVersionID = strings.Repeat("1", 65) },
	} {
		request := discoveryRequest()
		change(&request)
		if _, err := discoveryCheck(t, judge, nil).Check(context.Background(), ContentClaim{}, request); !errors.Is(err, ErrContentRejected) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(judge.calls) != 0 {
		t.Fatalf("the judge was asked %d times", len(judge.calls))
	}
	var missing *RuntimeDiscoveryClearanceService
	if _, err := missing.Check(context.Background(), ContentClaim{}, discoveryRequest()); err == nil {
		t.Fatal("a missing service answered")
	}
}

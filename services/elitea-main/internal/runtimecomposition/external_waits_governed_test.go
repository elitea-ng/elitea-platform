package runtimecomposition

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker"
)

func TestGovernedAnswerSeparatesARefusalFromABrokerThatCannotAnswer(t *testing.T) {
	for _, code := range []credentialbroker.DenialCode{credentialbroker.CodeDenied, credentialbroker.CodeNotGoverned,
		credentialbroker.CodeContextMismatch, credentialbroker.CodeInvocationMismatch,
		credentialbroker.CodeClassNotSupported, credentialbroker.CodeAuthorizationRequired} {
		_, err := governedAnswer(credentialbroker.Result{Denial: &credentialbroker.Denial{Code: code}}, "github")
		if !errors.Is(err, conditionwait.ErrCredentialUseRefused) {
			t.Errorf("%s = %v, want a refusal", code, err)
		}
	}
	_, err := governedAnswer(credentialbroker.Result{Denial: &credentialbroker.Denial{Code: credentialbroker.CodeBackendUnavailable}}, "github")
	if !errors.Is(err, conditionwait.ErrCredentialUseUnavailable) {
		t.Errorf("a backend that is down = %v, want unavailable", err)
	}
	if _, err := governedAnswer(credentialbroker.Result{}, "github"); !errors.Is(err, conditionwait.ErrCredentialUseUnavailable) {
		t.Errorf("an empty result = %v, want unavailable", err)
	}
}

func TestGovernedAnswerTakesOnlyTheTokenAndDestroysTheEnvelope(t *testing.T) {
	envelope := &credentialbroker.Envelope{Kind: credentialbroker.KindOAuthAccess,
		Material: map[string][]byte{"token": []byte("tok"), "other": []byte("x")}}
	token, err := governedAnswer(credentialbroker.Result{Envelope: envelope}, "github_app")
	if err != nil || token.Value != "tok" || !token.Revoke {
		t.Fatalf("token %+v err %v", token, err)
	}
	if len(envelope.Material) != 0 {
		t.Fatal("the envelope was not destroyed")
	}
	if token, _ := governedAnswer(credentialbroker.Result{Envelope: &credentialbroker.Envelope{Material: map[string][]byte{"token": []byte("t")}}}, "github"); token.Revoke {
		t.Fatal("a plain token is revoked")
	}
	if _, err := governedAnswer(credentialbroker.Result{Envelope: &credentialbroker.Envelope{Material: map[string][]byte{}}}, "github"); !errors.Is(err, conditionwait.ErrCredentialUseRefused) {
		t.Fatalf("an envelope with no token = %v", err)
	}
}

func TestGovernedAnswerCarriesTheTargetTheTokenWasReleasedFor(t *testing.T) {
	token, err := governedAnswer(credentialbroker.Result{Envelope: &credentialbroker.Envelope{TargetIdentity: "https://api.github.com",
		Material: map[string][]byte{"token": []byte("t")}}}, "github")
	if err != nil || token.TargetIdentity != "https://api.github.com" {
		t.Fatalf("token %+v err %v", token, err)
	}
}

type failingRuns struct{ err error }

func (f failingRuns) run(context.Context, string, int64) (credentialbroker.ClaimedRun, error) {
	return credentialbroker.ClaimedRun{}, f.err
}

// A run or stored context that is gone ends the wait for good, as Source
// answers it; a database that failed is a poll to try again.
func TestRedeemSeparatesAGoneRunFromAReadThatFailed(t *testing.T) {
	broker := func(err error) *governedWaitBroker { return &governedWaitBroker{runs: failingRuns{err}} }
	if _, err := broker(conditionwait.ErrToolkitNotFound).Redeem(context.Background(), conditionwait.GovernedPoll{}); !errors.Is(err, conditionwait.ErrToolkitNotFound) {
		t.Fatalf("a gone run = %v", err)
	}
	if _, err := broker(errors.New("connection reset")).Redeem(context.Background(), conditionwait.GovernedPoll{}); !errors.Is(err, conditionwait.ErrCredentialUseUnavailable) {
		t.Fatalf("a failed read = %v", err)
	}
}

func TestTheToolCallIDTiesAdmissionToTheAgentsCallAndStaysInTheBrokersLimit(t *testing.T) {
	if id := toolCallID(conditionwait.GovernedPoll{WaitID: "call-1", Admission: true}); id != "wait_for_ci:call:call-1" {
		t.Fatalf("admission id %q", id)
	}
	if id := toolCallID(conditionwait.GovernedPoll{WaitID: "w1"}); id != "wait_for_ci:w1" {
		t.Fatalf("poll id %q", id)
	}
	if id := toolCallID(conditionwait.GovernedPoll{WaitID: strings.Repeat("c", 512), Admission: true}); len(id) > 256 {
		t.Fatalf("an id of %d bytes", len(id))
	}
}

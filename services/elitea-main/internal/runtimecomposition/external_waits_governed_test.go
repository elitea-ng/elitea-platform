package runtimecomposition

import (
	"errors"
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

package browserauth

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// A sealed sign-in refused for its source range raises one
// access.authn_failed (plane sealed, reason source_not_allowed), and still
// writes no audit event and answers the same page (issue 3341).
func TestSealedSourceRefusalRaisesAnAuthnFailedSignal(t *testing.T) {
	fixture := newSealedFixture(t, []string{"203.0.113.0/24"}, nil)
	recorder := &accesssignaltest.Recorder{}
	handler := accesssignaltest.Wrap(fixture.handler, recorder, "198.51.100.9")
	credential := testSealedCredential()
	response := serveSealed(handler, sealedPost(url.Values{"credential": {credential}, "reason": {"planted-reason"}}, "198.51.100.9", ""))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
	got := recorder.Refusals()
	if len(got) != 1 {
		t.Fatalf("refusals = %+v, want one", got)
	}
	r := got[0]
	if r.Kind != accesssignal.KindAuthnFailed || r.Reason != string(browserapp.SignInSourceNotAllowed) ||
		r.Plane != string(browserapp.SignInPlaneSealed) || r.ClientKey != "198.51.100.9" ||
		r.UserGUID != (objectids.UserID{}) || r.AccountIdentifier != "" || r.Authenticated {
		t.Fatalf("refusal = %+v", r)
	}
	if held := accesssignaltest.FieldsHolding(got, credential, testSealedSelector, testSealedVerifier, "planted-reason"); len(held) != 0 {
		t.Fatalf("the signal holds the submission: %v", held)
	}
	if len(fixture.store.refusals) != 0 {
		t.Fatalf("a range refusal wrote %d audit events, want none", len(fixture.store.refusals))
	}
}

// A client the attempt limit refuses raises one access.authn_throttled per
// refused attempt (stage sealed_credential, plane sealed) under the
// limiter's client key; the admitted attempts raise no limiter signal.
func TestSealedLimitedAttemptRaisesAnAuthnThrottledSignal(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	fixture.limiter.limit = 2
	recorder := &accesssignaltest.Recorder{}
	handler := accesssignaltest.Wrap(fixture.handler, recorder, "198.51.100.9")
	wrong := url.Values{"credential": {"not-a-credential"}}
	for range 5 {
		if response := serveSealed(handler, sealedPost(wrong, "198.51.100.9", "")); response.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", response.Code)
		}
	}
	throttled := 0
	for _, r := range recorder.Refusals() {
		switch r.Kind {
		case accesssignal.KindAuthnThrottled:
			throttled++
			if r.Stage != string(browserapp.BrowserAttemptSealedCredential) || r.Plane != string(browserapp.SignInPlaneSealed) ||
				r.ClientKey != "198.51.100.9" || r.UserGUID.Valid() {
				t.Fatalf("throttled refusal = %+v", r)
			}
		default:
			t.Fatalf("an admitted attempt raised %+v; its refusal is audited (access.break_glass_refused)", r)
		}
	}
	if throttled != 3 {
		t.Fatalf("throttled signals = %d, want 3 (five attempts, a limit of two)", throttled)
	}
	if got := len(fixture.store.refusals); got != 2 {
		t.Fatalf("audit events = %d, want 2 (the admitted attempts only)", got)
	}
}

// Without a sink on the request the refusals answer the same.
func TestSealedRefusalsWithoutASinkAnswerTheSame(t *testing.T) {
	fixture := newSealedFixture(t, []string{"203.0.113.0/24"}, nil)
	if response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestTheSealedLimiterStageIsTheSealedPlane(t *testing.T) {
	if browserapp.PlaneOf(browserapp.BrowserAttemptSealedCredential) != browserapp.SignInPlaneSealed {
		t.Fatal("the sealed stage has no sealed plane")
	}
}

// A client whose address cannot be resolved through the trusted proxy
// list is refused as outside the range and still signals, under the client
// key the request path resolved (none here: the signal is kept, the
// pre-authentication budget folds such refusals under one key, as on the
// other sign-in planes).
func TestSealedUnresolvableClientStillSignals(t *testing.T) {
	fixture := newSealedFixture(t, []string{"203.0.113.0/24"}, nil)
	recorder := &accesssignaltest.Recorder{}
	handler := accesssignaltest.Wrap(fixture.handler, recorder, "")
	request := sealedPost(url.Values{"credential": {testSealedCredential()}}, "203.0.113.9", "")
	request.RemoteAddr = "not-an-address"
	if response := serveSealed(handler, request); response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
	got := recorder.Refusals()
	if len(got) != 1 || got[0].Reason != string(browserapp.SignInSourceNotAllowed) || got[0].ClientKey != "" {
		t.Fatalf("refusals = %+v", got)
	}
}

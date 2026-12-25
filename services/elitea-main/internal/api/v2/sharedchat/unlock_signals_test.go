package sharedchat_test

// The shared-link unlock refusals become signals (ADR-0058 E2.3, #2359): one
// access.authn_failed per failed unlock (the link's project for a resolved
// link, the platform otherwise), one access.authn_throttled per attempt
// budget refusal, none without a password, nothing the caller sent in any
// field, and a refusal never waits for the buffer.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/sharedchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const unlockClientKey = "203.0.113.9"

// fastVerifier is a password verifier without the KDF: "correct horse" is
// the one right password.
func fastVerifier(password string, hash, _ []byte) bool {
	return len(hash) > 0 && password == "correct horse"
}

func unlockRouter(store *fakeStore) chi.Router {
	return newRouter(sharedchat.NewHandler(store, &fakeTranscript{name: "locked"}, []byte("secret")).
		WithPasswordVerifier(fastVerifier))
}

func unlockWithSink(router http.Handler, sink accesssignal.Sink, token, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"password": password})
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/elitea_core/shared_chat_view_unlock/prompt_lib/"+token+"/unlock", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(router, sink, unlockClientKey).ServeHTTP(recorder, request)
	return recorder
}

func TestEveryFailedUnlockGivesOneSignalInItsPartition(t *testing.T) {
	store := newFakeStore()
	router := unlockRouter(store)
	locked, _ := createLink(t, router, `{"expiry":"7d","password":"correct horse"}`)
	open, _ := createLink(t, router, `{"expiry":"7d"}`)
	for _, test := range []struct {
		name, token, password string
		reason                string // "" = no signal
		project               uint64
	}{
		{name: "wrong password", token: locked, password: "wrong horse", reason: sharedchat.SignalReasonPasswordInvalid, project: 7},
		{name: "a link without a password", token: open, password: "anything", reason: sharedchat.SignalReasonPasswordInvalid, project: 7},
		{name: "unknown link", token: "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC", password: "wrong horse",
			reason: sharedchat.SignalReasonLinkUnknown},
		{name: "malformed token", token: "bad.token", password: "wrong horse", reason: sharedchat.SignalReasonTokenMalformed},
		{name: "no password", token: locked, password: ""},
		{name: "the right password", token: locked, password: "correct horse"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sink := &accesssignaltest.Recorder{}
			unlockWithSink(router, sink, test.token, test.password)
			got := sink.Refusals()
			if test.reason == "" {
				if len(got) != 0 {
					t.Fatalf("signals = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("signals = %+v, want one", got)
			}
			r := got[0]
			if r.Kind != accesssignal.KindAuthnFailed || r.Reason != test.reason || r.Plane != sharedchat.SignalPlane ||
				r.ProjectID != objectids.ProjectIDFromTestNumber(test.project) || r.ClientKey != unlockClientKey || r.UserGUID != (objectids.UserID{}) {
				t.Fatalf("signal = %+v, want %s in project %d", r, test.reason, test.project)
			}
		})
	}
}

// The AC of #2359: 11 attempts from one client for one link are 10 failed
// unlocks and one attempt budget refusal.
func TestTheEleventhUnlockAttemptGivesOneThrottledSignal(t *testing.T) {
	store := newFakeStore()
	router := unlockRouter(store)
	token, _ := createLink(t, router, `{"expiry":"7d","password":"correct horse"}`)
	sink := &accesssignaltest.Recorder{}
	for attempt := 1; attempt <= 11; attempt++ {
		rec := unlockWithSink(router, sink, token, "wrong horse")
		want := http.StatusForbidden
		if attempt == 11 {
			want = http.StatusTooManyRequests
		}
		if rec.Code != want {
			t.Fatalf("attempt %d answered %d, want %d", attempt, rec.Code, want)
		}
	}
	got := sink.Refusals()
	if len(got) != 11 {
		t.Fatalf("got %d signals, want 11", len(got))
	}
	for _, r := range got[:10] {
		if r.Kind != accesssignal.KindAuthnFailed || r.Reason != sharedchat.SignalReasonPasswordInvalid {
			t.Fatalf("signal %+v, want a failed unlock", r)
		}
	}
	last := got[10]
	if last.Kind != accesssignal.KindAuthnThrottled || last.Stage != sharedchat.SignalStage ||
		last.Plane != sharedchat.SignalPlane || !last.ProjectID.IsZero() || last.ClientKey != unlockClientKey {
		t.Fatalf("the budget refusal gave %+v, want one throttled signal in the platform partition", last)
	}
}

func TestNoUnlockSignalHoldsTheTokenOrThePassword(t *testing.T) {
	store := newFakeStore()
	router := unlockRouter(store)
	token, _ := createLink(t, router, `{"expiry":"7d","password":"correct horse"}`)
	const hostile = "hostile-password-<script>-' OR 1=1"
	sink := &accesssignaltest.Recorder{}
	unlockWithSink(router, sink, token, hostile)
	unlockWithSink(router, sink, "DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD", hostile)
	unlockWithSink(router, sink, "x.hostile.token", hostile)
	got := sink.Refusals()
	if len(got) != 3 {
		t.Fatalf("got %d signals, want 3", len(got))
	}
	if held := accesssignaltest.FieldsHolding(got, token, "DDDDDDDDDDDD", "hostile", "correct horse"); len(held) != 0 {
		t.Fatalf("a signal holds caller text: %v", held)
	}
}

// With an ingest that never returns, 1000 refused unlocks each answer inside
// the handler deadline: no refusal waits for its signal.
func TestAFailedUnlockNeverWaitsForTheBuffer(t *testing.T) {
	store := newFakeStore()
	h := sharedchat.NewHandler(store, &fakeTranscript{name: "locked"}, []byte("secret")).
		WithPasswordVerifier(fastVerifier).WithAttemptBudget(100, time.Minute, 100)
	router := newRouter(h)
	token, _ := createLink(t, router, `{"expiry":"7d","password":"correct horse"}`)
	sink, stalled := signaltest.StalledRefusalSink(t)
	const deadline = 2 * time.Second
	for index := 0; index < 1000; index++ {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		done := make(chan int, 1)
		go func() { done <- unlockWithSink(router, sink, token, "wrong horse").Code }()
		select {
		case code := <-done:
			// The budget refuses after 100: both answers are refusals.
			if code != http.StatusForbidden && code != http.StatusTooManyRequests {
				t.Fatalf("unlock %d answered %d", index, code)
			}
		case <-ctx.Done():
			t.Fatalf("unlock %d did not answer inside %s", index, deadline)
		}
		cancel()
	}
	for wait := time.Now().Add(5 * time.Second); stalled.Begins.Load() == 0; {
		if time.Now().After(wait) {
			t.Fatal("the drain never tried to write: the stalled ingest was not exercised")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

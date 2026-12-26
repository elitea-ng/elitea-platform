package pipelinetriggers_test

// The inbound webhook refusals become signals (ADR-0058 E2.3, #2359), on the
// PostgreSQL harness: one access.authn_failed per 401 branch with its
// reason, in the project only when the webhook row resolved there; none for
// a request with no credential; the answer and the audit row unchanged;
// nothing the caller sent in any field; and a refusal never waits for the
// buffer.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const triggerClientKey = "203.0.113.9"

// post sends one inbound call through handler with sink on the request.
func post(handler http.Handler, sink accesssignal.Sink, target string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(""))
	request.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(handler, sink, triggerClientKey).ServeHTTP(recorder, request)
	return recorder
}

func bearer(secret string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + secret}
}

// expectOne checks the one signal of a refusal, or none when reason is "".
func expectOne(t *testing.T, sink *accesssignaltest.Recorder, reason string, project objectids.ProjectID) {
	t.Helper()
	got := sink.Refusals()
	sink.Reset()
	if reason == "" {
		if len(got) != 0 {
			t.Fatalf("signals = %+v, want none", got)
		}
		return
	}
	if len(got) != 1 {
		t.Fatalf("signals = %+v, want one %s", got, reason)
	}
	r := got[0]
	if r.Kind != accesssignal.KindAuthnFailed || r.Reason != reason || r.Plane != pipelinetriggers.SignalPlane ||
		r.ProjectID != project || r.UserGUID != (objectids.UserID{}) || r.ClientKey != triggerClientKey ||
		!slices.Contains(pipelinetriggers.SignalReasons, r.Reason) {
		t.Fatalf("signal = %+v, want %s in project %s", r, reason, project)
	}
	if r.Route != pipelinetriggers.WebhookPath && r.Route != pipelinetriggers.WebhookProviderPath {
		t.Fatalf("route = %q, want the webhook template", r.Route)
	}
}

func TestEveryWebhookRefusalGivesOneSignal(t *testing.T) {
	h := newHarness(t)
	home, _ := objectids.ParseProjectID(homeProject)
	hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
	other := h.seedWebhook(t, webhookSeed{name: "Weekly report"})
	paused := h.seedWebhook(t, webhookSeed{name: "Paused report"})
	h.setWebhookState(t, paused.id, "paused")
	sink := &accesssignaltest.Recorder{}
	for _, test := range []struct {
		name    string
		target  string
		headers map[string]string
		reason  string
		project objectids.ProjectID
	}{
		{name: "malformed webhook id", target: hookTarget("not-a-guid"), headers: bearer(hook.secret),
			reason: pipelinetriggers.SignalReasonWebhookIDMalformed},
		{name: "a number", target: hookTarget("0"), headers: bearer(hook.secret),
			reason: pipelinetriggers.SignalReasonWebhookIDMalformed},
		{name: "unknown webhook id", target: hookTarget(uuid.NewString()), headers: bearer(hook.secret),
			reason: pipelinetriggers.SignalReasonWebhookUnknown},
		{name: "wrong secret", target: hookTarget(other.id), headers: bearer(hook.secret),
			reason: pipelinetriggers.SignalReasonSecretInvalid, project: home},
		{name: "the secret on the dedicated header", target: hookTarget(other.id),
			headers: map[string]string{pipelinetriggers.TriggerTokenHeader: "wrong"},
			reason:  pipelinetriggers.SignalReasonSecretInvalid, project: home},
		{name: "a provider suffix the webhook does not have", target: hookTarget(other.id) + "/github",
			headers: bearer(other.secret), reason: pipelinetriggers.SignalReasonProviderMismatch, project: home},
		{name: "a paused webhook with its own secret", target: hookTarget(paused.id), headers: bearer(paused.secret),
			reason: pipelinetriggers.SignalReasonWebhookNotRunning, project: home},
		// No credential at all: no signal (owner decision on #3259).
		{name: "no credential on a known webhook", target: hookTarget(other.id)},
		{name: "no credential on an unknown webhook", target: hookTarget(uuid.NewString())},
		{name: "no credential and a malformed id", target: hookTarget("not-a-guid")},
		{name: "a provider suffix and no credential", target: hookTarget(other.id) + "/github"},
		{name: "accepted", target: hookTarget(other.id), headers: bearer(other.secret)},
	} {
		t.Run(test.name, func(t *testing.T) {
			post(h.router, sink, test.target, test.headers)
			expectOne(t, sink, test.reason, test.project)
		})
	}
}

func TestWebhookRefusalsAfterTheCredentialGiveOneSignal(t *testing.T) {
	home, _ := objectids.ParseProjectID(homeProject)
	sink := &accesssignaltest.Recorder{}

	t.Run("the owner lost the run permission", func(t *testing.T) {
		h := newHarness(t)
		hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
		stripped := pipelinetriggers.NewPlatformHandler(
			h.pool, h.start, h.vault,
			fixedPermissions{userID: ownerUserID, projectID: homeProject, permissions: nil},
			h.recorder, nil, nil, nil,
		)
		if rec := post(mountRoutes(stripped), sink, hookTarget(hook.id), bearer(hook.secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d", rec.Code)
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonOwnerAccessLost, home)
	})

	t.Run("the version changed kind", func(t *testing.T) {
		h := newHarness(t)
		hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
			`UPDATE %s.application_versions SET agent_type = 'react' WHERE id = $1`, homeSchema), hook.version); err != nil {
			t.Fatal(err)
		}
		if rec := post(h.router, sink, hookTarget(hook.id), bearer(hook.secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonKindChanged, home)
	})

	// The version is deleted between the credential check and the run (a
	// race a delete cascade otherwise closes): the row is removed with the
	// foreign keys switched off for the one statement.
	t.Run("the version is gone", func(t *testing.T) {
		h := newHarness(t)
		hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
		ctx := context.Background()
		conn, err := h.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `SET session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf(
			`DELETE FROM %s.application_versions WHERE id = $1`, homeSchema), hook.version); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `SET session_replication_role = origin`); err != nil {
			t.Fatal(err)
		}
		if rec := post(h.router, sink, hookTarget(hook.id), bearer(hook.secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonVersionGone, home)
	})
}

// The refusal answer and its audit row do not change with a sink: the same
// body for every cause, one audit row per call.
func TestAWebhookRefusalKeepsItsAnswerAndAuditRowWithASink(t *testing.T) {
	h := newHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
	plain := h.do(t, http.MethodPost, hookTarget(hook.id), "", bearer("wrong"))
	rows := len(h.recorder.all())
	signalled := post(h.router, &accesssignaltest.Recorder{}, hookTarget(hook.id), bearer("wrong"))
	if plain.Code != signalled.Code || plain.Body.String() != signalled.Body.String() {
		t.Fatalf("with a sink the answer changed: %d %q vs %d %q",
			plain.Code, plain.Body.String(), signalled.Code, signalled.Body.String())
	}
	if got := len(h.recorder.all()); got != rows+1 {
		t.Fatalf("audit rows %d, want %d: the refusal still writes its row", got, rows+1)
	}
}

func TestNoWebhookSignalHoldsTheSecretOrThePath(t *testing.T) {
	h := newHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
	sink := &accesssignaltest.Recorder{}
	const hostile = "hostile-secret-<script>"
	post(h.router, sink, hookTarget(hook.id), bearer(hostile))
	post(h.router, sink, hookTarget(hook.id)+"?"+pipelinetriggers.TriggerTokenQueryParam+"="+hostile, nil)
	post(h.router, sink, hookTarget("hostiletokenid"), bearer(hostile))
	post(h.router, sink, hookTarget(uuid.NewString()), bearer(hook.secret))
	got := sink.Refusals()
	if len(got) != 4 {
		t.Fatalf("got %d signals, want 4", len(got))
	}
	if held := accesssignaltest.FieldsHolding(got, hostile, "hostile", hook.secret, hook.id); len(held) != 0 {
		t.Fatalf("a signal holds caller text: %v", held)
	}
}

// With an ingest that never returns, 1000 refused calls each answer inside
// the handler deadline.
func TestAWebhookRefusalNeverWaitsForTheBuffer(t *testing.T) {
	h := newHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Nightly report"})
	sink, stalled := signaltest.StalledRefusalSink(t)
	const deadline = 2 * time.Second
	for index := 0; index < 1000; index++ {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		done := make(chan int, 1)
		go func() {
			request := httptest.NewRequest(http.MethodPost, hookTarget(hook.id), strings.NewReader(""))
			request.Header.Set("Authorization", "Bearer wrong")
			recorder := httptest.NewRecorder()
			accesssignaltest.Wrap(h.router, sink, triggerClientKey).ServeHTTP(recorder, request.WithContext(ctx))
			done <- recorder.Code
		}()
		select {
		case code := <-done:
			if code != http.StatusUnauthorized {
				t.Fatalf("call %d answered %d", index, code)
			}
		case <-ctx.Done():
			t.Fatalf("call %d did not answer inside %s", index, deadline)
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

package pipelinetriggers_test

// The inbound trigger refusals become signals (ADR-0058 E2.3, #2359), on the
// PostgreSQL harness: one access.authn_failed per 401 branch with its
// reason, in the project only when the trigger row resolved there; none for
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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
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
	if r.Route != pipelinetriggers.InboundPath && r.Route != pipelinetriggers.InboundProviderPath {
		t.Fatalf("route = %q, want the inbound template", r.Route)
	}
}

func TestEveryInboundTriggerRefusalGivesOneSignal(t *testing.T) {
	h := newHarness(t)
	home, _ := objectids.ParseProjectID(homeProject)
	versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	_, otherToken, otherSecret := h.mintTrigger(t, homeProject, homeSchema, "Weekly report", ownerUserID)
	sink := &accesssignaltest.Recorder{}
	for _, test := range []struct {
		name    string
		target  string
		headers map[string]string
		reason  string
		project objectids.ProjectID
	}{
		{name: "malformed project id", target: inboundTarget("not-a-project", tokenID), headers: bearer(secret),
			reason: pipelinetriggers.SignalReasonProjectIDMalformed},
		{name: "a project id that is no number", target: inboundTarget("0", tokenID), headers: bearer(secret),
			reason: pipelinetriggers.SignalReasonProjectIDMalformed},
		{name: "unknown token id", target: inboundTarget(homeProject, "deadbeef"), headers: bearer(secret),
			reason: pipelinetriggers.SignalReasonTriggerUnknown},
		{name: "a live credential aimed at another project", target: inboundTarget(otherProject, tokenID),
			headers: bearer(secret), reason: pipelinetriggers.SignalReasonTriggerUnknown},
		{name: "wrong secret", target: inboundTarget(homeProject, otherToken), headers: bearer(secret),
			reason: pipelinetriggers.SignalReasonSecretInvalid, project: home},
		{name: "the secret on the dedicated header", target: inboundTarget(homeProject, otherToken),
			headers: map[string]string{pipelinetriggers.TriggerTokenHeader: "wrong"},
			reason:  pipelinetriggers.SignalReasonSecretInvalid, project: home},
		{name: "a provider suffix the trigger does not have", target: inboundTarget(homeProject, otherToken) + "/github",
			headers: bearer(otherSecret), reason: pipelinetriggers.SignalReasonProviderMismatch, project: home},
		// No credential at all: no signal (owner decision on #3259).
		{name: "no credential on a known trigger", target: inboundTarget(homeProject, otherToken)},
		{name: "no credential on an unknown trigger", target: inboundTarget(homeProject, "deadbeef")},
		{name: "no credential and a malformed project", target: inboundTarget("not-a-project", tokenID)},
		{name: "a provider suffix and no credential", target: inboundTarget(homeProject, otherToken) + "/github"},
		{name: "accepted", target: inboundTarget(homeProject, otherToken), headers: bearer(otherSecret)},
	} {
		t.Run(test.name, func(t *testing.T) {
			post(h.router, sink, test.target, test.headers)
			expectOne(t, sink, test.reason, test.project)
		})
	}

	// Revoked: the right secret of a revoked trigger.
	if revoke := h.do(t, http.MethodDelete,
		fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, versionID), "", nil); revoke.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", revoke.Code, revoke.Body.String())
	}
	if rec := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked: %d", rec.Code)
	}
	expectOne(t, sink, pipelinetriggers.SignalReasonTriggerRevoked, home)
}

func TestInboundTriggerRefusalsAfterTheCredentialGiveOneSignal(t *testing.T) {
	home, _ := objectids.ParseProjectID(homeProject)
	sink := &accesssignaltest.Recorder{}

	t.Run("the creator lost the run permission", func(t *testing.T) {
		h := newHarness(t)
		_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
		stripped := pipelinetriggers.NewPlatformHandler(
			h.pool, h.start, h.vault,
			fixedPermissions{userID: ownerUserID, projectID: homeProject, permissions: nil},
			h.recorder, nil, nil, nil,
		)
		if rec := post(mountRoutes(stripped), sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d", rec.Code)
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonCreatorPermissionRevoked, home)
	})

	t.Run("the version changed kind", func(t *testing.T) {
		h := newHarness(t)
		versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
			`UPDATE %s.application_versions SET agent_type = 'react' WHERE id = $1`, homeSchema), versionID); err != nil {
			t.Fatal(err)
		}
		if rec := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonKindChanged, home)
	})

	// The version is deleted between the credential check and the run (a
	// race a delete cascade otherwise closes): the row is removed with the
	// foreign keys switched off for the one statement.
	t.Run("the version is gone", func(t *testing.T) {
		h := newHarness(t)
		versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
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
			`DELETE FROM %s.application_versions WHERE id = $1`, homeSchema), versionID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `SET session_replication_role = origin`); err != nil {
			t.Fatal(err)
		}
		if rec := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonVersionGone, home)
	})

	t.Run("the creator left the workspace thread", func(t *testing.T) {
		h, _ := newThreadHarness(t)
		versionID := seedPipeline(t, h.pool, homeSchema, "Thread anchor", ownerUserID)
		thread := seedThread(t, h, ownerUserID)
		tokenID, secret := mintThreadTrigger(t, h, versionID, thread, nil)
		removeFromThread(t, h, thread, ownerUserID)
		if rec := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonCreatorNotParticipant, home)
	})

	t.Run("the workspace thread is gone", func(t *testing.T) {
		h, threads := newThreadHarness(t)
		versionID := seedPipeline(t, h.pool, homeSchema, "Thread anchor", ownerUserID)
		thread := seedThread(t, h, ownerUserID)
		tokenID, secret := mintThreadTrigger(t, h, versionID, thread, nil)
		threads.set(workspacehandoff.ErrNotFound, false)
		if rec := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		expectOne(t, sink, pipelinetriggers.SignalReasonThreadGone, home)
	})
}

// The refusal answer and its audit row do not change with a sink: the same
// body for every cause, one audit row per call.
func TestAnInboundRefusalKeepsItsAnswerAndAuditRowWithASink(t *testing.T) {
	h := newHarness(t)
	_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	plain := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), "", bearer("wrong"))
	rows := len(h.recorder.all())
	signalled := post(h.router, &accesssignaltest.Recorder{}, inboundTarget(homeProject, tokenID), bearer("wrong"))
	if plain.Code != signalled.Code || plain.Body.String() != signalled.Body.String() {
		t.Fatalf("with a sink the answer changed: %d %q vs %d %q",
			plain.Code, plain.Body.String(), signalled.Code, signalled.Body.String())
	}
	if got := len(h.recorder.all()); got != rows+1 {
		t.Fatalf("audit rows %d, want %d: the refusal still writes its row", got, rows+1)
	}
	_ = secret
}

func TestNoInboundTriggerSignalHoldsTheSecretOrThePath(t *testing.T) {
	h := newHarness(t)
	_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	sink := &accesssignaltest.Recorder{}
	const hostile = "hostile-secret-<script>"
	post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(hostile))
	post(h.router, sink, inboundTarget(homeProject, tokenID)+"?"+pipelinetriggers.TriggerTokenQueryParam+"="+hostile, nil)
	post(h.router, sink, inboundTarget(homeProject, "hostiletokenid"), bearer(hostile))
	post(h.router, sink, inboundTarget("hostile-project", tokenID), bearer(secret))
	got := sink.Refusals()
	if len(got) != 4 {
		t.Fatalf("got %d signals, want 4", len(got))
	}
	if held := accesssignaltest.FieldsHolding(got, hostile, "hostile", secret, tokenID); len(held) != 0 {
		t.Fatalf("a signal holds caller text: %v", held)
	}
}

// With an ingest that never returns, 1000 refused calls each answer inside
// the handler deadline.
func TestAnInboundRefusalNeverWaitsForTheBuffer(t *testing.T) {
	h := newHarness(t)
	_, tokenID, _ := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	sink, stalled := signaltest.StalledRefusalSink(t)
	const deadline = 2 * time.Second
	for index := 0; index < 1000; index++ {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		done := make(chan int, 1)
		go func() {
			request := httptest.NewRequest(http.MethodPost, inboundTarget(homeProject, tokenID), strings.NewReader(""))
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

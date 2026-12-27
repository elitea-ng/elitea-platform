package pipelinetriggers_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

// The address of a legacy trigger after the GUID switch (ADR-0069, issue 4561):
// one fixed refusal for every shape of it, the same as the hooks route gives an
// address that does not exist, and no read of the old table.
//
// The router is the one the production router makes: the old address on the
// wildcard, the hooks route beside it.
func oldAddressRouter(handler *pipelinetriggers.Handler) http.Handler {
	router := chi.NewRouter()
	router.HandleFunc(pipelinetriggers.OldAddressRoot, handler.OldAddress)
	router.HandleFunc(pipelinetriggers.OldAddressPath, handler.OldAddress)
	router.Post(pipelinetriggers.WebhookPath, handler.Webhook)
	router.Post(pipelinetriggers.WebhookProviderPath, handler.Webhook)
	return router
}

func TestAnOldTriggerAddressGetsTheAnswerOfAnAddressThatNeverExisted(t *testing.T) {
	const unknownProject = "00000000-0000-0000-0000-000000987654"
	const unknownWebhook = "5b1f9f8e-3c5a-4d0e-9a53-6a3f2f6a8c11"
	h := newHarness(t)
	// A live legacy trigger of a real project: its row is there, its secret is
	// right, and the address still answers the refusal.
	_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	router := oldAddressRouter(h.handler)
	sink := &accesssignaltest.Recorder{}

	want := post(router, sink, "/api/v2/hooks/"+unknownWebhook, bearer(secret))
	if want.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown webhook: %d %s", want.Code, want.Body)
	}
	sink.Reset()
	for name, target := range map[string]string{
		"a live trigger of a real project":     inboundTarget(homeProject, tokenID),
		"the same with a provider suffix":      inboundTarget(homeProject, tokenID) + "/github",
		"a number for the project":             inboundTarget("7", tokenID),
		"an unknown GUID for the project":      inboundTarget(unknownProject, tokenID),
		"an unknown token":                     inboundTarget(homeProject, "deadbeef"),
		"a token that is no text":              inboundTarget(homeProject, "%00"),
		"a token that is no UTF-8":             inboundTarget(homeProject, "%ff"),
		"a shape that was never registered":    inboundTarget(homeProject, tokenID) + "/github/more",
		"the old route without any segment":    "/api/v2/pipeline_trigger",
		"the old route with only a project id": "/api/v2/pipeline_trigger/" + homeProject,
		"the hooks route with a number":        "/api/v2/hooks/12345",
		"the hooks route with an unknown GUID": "/api/v2/hooks/" + unknownWebhook,
	} {
		t.Run(name, func(t *testing.T) {
			got := post(router, sink, target, bearer(secret))
			sink.Reset()
			if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Fatalf("got %d %v %s, want %d %v %s", got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
		})
	}
	// An outage of the old table changes nothing: the table is not read.
	if _, err := h.pool.Exec(context.Background(), `ALTER TABLE `+homeSchema+`.pipeline_triggers RENAME TO pipeline_triggers_moved`); err != nil {
		t.Fatal(err)
	}
	if got := post(router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Fatalf("with the old table gone: %d %s, want %d %s", got.Code, got.Body, want.Code, want.Body)
	}
	// And so does an outage of the database: the old address does not look.
	h.pool.Close()
	if got := post(router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Fatalf("with no database: %d %s, want %d %s", got.Code, got.Body, want.Code, want.Body)
	}
}

// A call to an old address that carries a credential raises the one access
// signal of an unknown trigger, and a call that carries none raises nothing, as
// on every other refusal of the inbound routes. No audit row is written: the
// old address does not touch the database.
func TestAnOldTriggerAddressRaisesTheSignalOnlyForACredential(t *testing.T) {
	h := newHarness(t)
	router := oldAddressRouter(h.handler)
	sink := &accesssignaltest.Recorder{}
	if got := post(router, sink, inboundTarget(homeProject, "deadbeef"), bearer("some-secret")); got.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", got.Code)
	}
	refusals := sink.Refusals()
	if len(refusals) != 1 || refusals[0].Reason != pipelinetriggers.SignalReasonTriggerUnknown ||
		refusals[0].ProjectID != (objectids.ProjectID{}) || !strings.Contains(refusals[0].Route, "pipeline_trigger") {
		t.Fatalf("signals = %+v", refusals)
	}
	sink.Reset()
	if got := post(router, sink, inboundTarget(homeProject, "deadbeef"), nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", got.Code)
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v, want none without a credential", got)
	}
}

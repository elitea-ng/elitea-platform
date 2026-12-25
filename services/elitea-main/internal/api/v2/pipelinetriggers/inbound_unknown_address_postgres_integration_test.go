package pipelinetriggers_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

// The trigger route answers every unknown address in the same way.
func TestInboundTriggerAnswersEveryUnknownAddressInTheSameWay(t *testing.T) {
	const unknownProject = "00000000-0000-0000-0000-000000987654"
	h := newHarness(t)
	_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	sink := &accesssignaltest.Recorder{}
	want := post(h.router, sink, inboundTarget(homeProject, "deadbeef"), bearer(secret))
	if want.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown trigger: %d %s", want.Code, want.Body)
	}
	expectOne(t, sink, pipelinetriggers.SignalReasonTriggerUnknown, objectids.ProjectID{})
	for name, target := range map[string]string{
		"an unknown project":                               inboundTarget(unknownProject, tokenID),
		"an unknown project and trigger":                   inboundTarget(unknownProject, "deadbeef"),
		"an unknown project with a provider":               inboundTarget(unknownProject, tokenID) + "/github",
		"a trigger that is no text in a known project":     inboundTarget(homeProject, "%00"),
		"a trigger that is no text in an unknown project":  inboundTarget(unknownProject, "%00"),
		"a trigger that is no UTF-8 in a known project":    inboundTarget(homeProject, "%ff"),
		"a trigger that is no UTF-8 in an unknown project": inboundTarget(unknownProject, "%ff"),
	} {
		t.Run(name, func(t *testing.T) {
			got := post(h.router, sink, target, bearer(secret))
			if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
				t.Fatalf("got %d %v %s, want %d %v %s", got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
			expectOne(t, sink, pipelinetriggers.SignalReasonTriggerUnknown, objectids.ProjectID{})
		})
	}

	// An outage stays an outage: the project is there and its table is not.
	if _, err := h.pool.Exec(context.Background(), `ALTER TABLE `+homeSchema+`.pipeline_triggers RENAME TO pipeline_triggers_moved`); err != nil {
		t.Fatal(err)
	}
	if got := post(h.router, sink, inboundTarget(homeProject, tokenID), bearer(secret)); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("a missing table answered %d %s, want 503", got.Code, got.Body)
	}
	h.pool.Close()
	for _, project := range []string{homeProject, unknownProject} {
		if got := post(h.router, sink, inboundTarget(project, tokenID), bearer(secret)); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("no database, project %s: %d %s, want 503", project, got.Code, got.Body)
		}
	}
}

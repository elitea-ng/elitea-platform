package agentexecution

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func withAddressedTo(body, ids string) string {
	return strings.Replace(body, `"project_id":"00000000-0000-0000-0000-000000000007",`, `"project_id":"00000000-0000-0000-0000-000000000007","addressed_to":`+ids+`,`, 1)
}

// ADR-0050 decision 7c: addressed_to reaches the use case as sent.
func TestCurrentStartRouteCarriesAddressedTo(t *testing.T) {
	useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: "e", CommandID: "c"}}
	route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(withAddressedTo(validCurrentStartBody(), `["00000000-0000-0000-0000-000000000022","00000000-0000-0000-0000-000000000021"]`)))
	if response.Code != http.StatusOK || useCase.calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, useCase.calls, response.Body.String())
	}
	if got := useCase.request.AddressedTo; !reflect.DeepEqual(got, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22), objectids.ParticipantIDFromTestNumber(21)}) {
		t.Fatalf("addressed_to = %v", got)
	}
}

func TestCurrentStartRouteRefusesAMalformedAddress(t *testing.T) {
	for _, ids := range []string{`[0]`, `[21]`, `["00000000-0000-0000-0000-000000000000"]`, `["00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000003"]`, `["a"]`, `["00000000-0000-0000-0000-000000000001","00000000-0000-0000-0000-000000000002","00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000004","00000000-0000-0000-0000-000000000005","00000000-0000-0000-0000-000000000006","00000000-0000-0000-0000-000000000007","00000000-0000-0000-0000-000000000008","00000000-0000-0000-0000-000000000009","00000000-0000-0000-0000-000000000010","00000000-0000-0000-0000-000000000011","00000000-0000-0000-0000-000000000012","00000000-0000-0000-0000-000000000013","00000000-0000-0000-0000-000000000014","00000000-0000-0000-0000-000000000015","00000000-0000-0000-0000-000000000016","00000000-0000-0000-0000-000000000017"]`} {
		useCase := &currentStartUseCaseStub{}
		route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
		response := httptest.NewRecorder()
		route.ServeHTTP(response, currentStartRequest(withAddressedTo(validCurrentStartBody(), ids)))
		if response.Code != http.StatusBadRequest || useCase.calls != 0 {
			t.Fatalf("%s: status=%d calls=%d", ids, response.Code, useCase.calls)
		}
	}
}

func TestCurrentStartRouteNamesAnAddresseeOutsideTheConversation(t *testing.T) {
	useCase := &currentStartUseCaseStub{err: agentexecutionapp.ErrFloorAddressee}
	route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(withAddressedTo(validCurrentStartBody(), `["00000000-0000-0000-0000-000000000099"]`)))
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "addressee_not_in_conversation") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

// A model chat has no floor: addressing agents through it is refused, not
// dropped.
func TestCurrentAdhocStartRouteRefusesAddressedTo(t *testing.T) {
	useCase := &currentStartUseCaseStub{}
	route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentAdhocStartRequest(withAddressedTo(validCurrentAdhocStartBody(), `["00000000-0000-0000-0000-000000000022"]`)))
	if response.Code != http.StatusUnprocessableEntity || useCase.adhocCalls != 0 {
		t.Fatalf("status=%d adhoc_calls=%d body=%s", response.Code, useCase.adhocCalls, response.Body.String())
	}
}

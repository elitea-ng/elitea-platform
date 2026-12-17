package toolkitdiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"google.golang.org/protobuf/proto"
)

type mcpResolver struct{ settings string }

func (r mcpResolver) Resolve(context.Context, Request) (AuthoritativeInputs, error) {
	inputs := inputsFixture()
	inputs.ToolkitType = "mcp"
	inputs.Settings = json.RawMessage(r.settings)
	return inputs, nil
}

func discoveryService(t *testing.T, resolver Resolver, store *resultStore, admissions *admissionStub) *Service {
	t.Helper()
	service, err := NewService(resolver, verdictStub(true), admissions, &dispatcherStub{}, store, store,
		DispatchPolicy{CapabilityVersion: "1", ResourceClass: "index", IsolationClass: "isolated", Priority: 1, LimitsRevision: "limits"}, ids(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// Issue 3954: a failed discovery carries the worker's failure code, so the
// HTTP boundary can say what went wrong instead of answering 500.
func TestFailedDiscoveryCarriesTheWorkerFailureCode(t *testing.T) {
	payload, err := proto.Marshal(&runtimev1.RuntimeErrorV1{Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, SafeMessage: "A required runtime dependency is unavailable."})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		settlement Settlement
		code       runtimev1.RuntimeErrorCodeV1
	}{
		"runtime failure": {Settlement{PayloadType: "RUNTIME_FAILURE", Outcome: executionapp.SettlementFailed, Payload: payload},
			runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE},
		"unreadable failure": {Settlement{PayloadType: "RUNTIME_FAILURE", Outcome: executionapp.SettlementFailed, Payload: []byte{0xff}},
			runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSPECIFIED},
	} {
		t.Run(name, func(t *testing.T) {
			store := &resultStore{found: true, settlement: tc.settlement}
			admissions := &admissionStub{admitted: AdmittedRun{Outcome: executionapp.AdmissionOutcome{ExecutionID: "execution"}}}
			_, err := discoveryService(t, resolverStub{}, store, admissions).AvailableTools(context.Background(), Request{ProjectID: 7, ActorUserID: 42, ToolkitID: 19})
			var failure *RuntimeFailure
			if !errors.As(err, &failure) || failure.Code != tc.code || !errors.Is(err, ErrRuntimeFailure) || store.calls != 0 {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

// Issue 3954: a Remote MCP with no saved URL is refused before a worker job
// is admitted; one with a URL is admitted as before.
func TestDiscoveryOfAnMCPWithoutAURLAdmitsNothing(t *testing.T) {
	payload, _ := proto.Marshal(&runtimev1.ToolkitAvailableToolsResultV1{ResultArtifact: &runtimev1.ToolkitAvailableToolsArtifactReferenceV1{ArtifactId: "artifact"}})
	for settings, refused := range map[string]bool{
		`{}`:                                    true,
		`{"url":""}`:                            true,
		`{"url":"   "}`:                         true,
		`{"url":null}`:                          true,
		`{"url":"https://example.invalid/mcp"}`: false,
	} {
		t.Run(settings, func(t *testing.T) {
			store := &resultStore{found: true, settlement: Settlement{PayloadType: PayloadTypeToolkitAvailableToolsResult, Outcome: executionapp.SettlementSucceeded, Payload: payload}}
			admissions := &admissionStub{admitted: AdmittedRun{Outcome: executionapp.AdmissionOutcome{ExecutionID: "execution"}}}
			_, err := discoveryService(t, mcpResolver{settings}, store, admissions).AvailableTools(context.Background(), Request{ProjectID: 7, ActorUserID: 42, ToolkitID: 19})
			if refused != errors.Is(err, ErrMCPURLMissing) {
				t.Fatalf("refused=%v err=%v", refused, err)
			}
			if refused && admissions.calls != 0 {
				t.Fatal("an MCP without a URL was admitted")
			}
		})
	}
}

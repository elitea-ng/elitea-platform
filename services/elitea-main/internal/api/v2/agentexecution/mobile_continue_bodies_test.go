package agentexecution

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	specfiles "github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// mobileContinueBodies holds what the mobile app sends to answer each kind of
// pause. The app's continueBodies.test.ts fails when a builder differs from it.
const mobileContinueBodies = "../../../../../../apps/elitea-mobile/src/features/chat/__fixtures__/client-bodies/continue.json"

// TestMobileContinueBodiesAreAccepted sends every body through the v2.yaml
// schema and the real route. The schema alone is not enough: it cannot say
// which fields a contract requires or forbids, and the route answers 422.
func TestMobileContinueBodiesAreAccepted(t *testing.T) {
	raw, err := os.ReadFile(mobileContinueBodies)
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]struct {
		Contract string          `json:"contract"`
		Body     json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("no bodies: %v", err)
	}
	doc, err := openapi3.NewLoader().LoadFromData(specfiles.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Components.Schemas["ChatContinueRequest"].Value
	contracts := map[string]bool{}
	for name, item := range cases {
		contracts[item.Contract] = true
		t.Run(name, func(t *testing.T) {
			var value map[string]any
			if err := json.Unmarshal(item.Body, &value); err != nil {
				t.Fatal(err)
			}
			if err := schema.VisitJSON(value); err != nil {
				t.Errorf("the body does not match ChatContinueRequest: %v", err)
			}
			status, request := continueWith(t, item.Contract, string(item.Body))
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if err := request.Validate(); err != nil {
				t.Errorf("the use case refuses the request: %v", err)
			}
			if item.Contract != CurrentAuthorizationContinuationContract {
				return
			}
			// The worker refuses a skip that names no declined server.
			var declined []string
			if err := json.Unmarshal(request.DeclinedMCPServers, &declined); err != nil || len(declined) == 0 {
				t.Errorf("declined servers = %s, want the skipped ones", request.DeclinedMCPServers)
			}
			// What the app sent before: the three required fields were absent.
			for _, field := range []string{"mcp_tokens", "ignored_mcp_servers", "user_declined_mcp_servers"} {
				value := cloneWithout(value, field)
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if status, _ := continueWith(t, item.Contract, string(body)); status != http.StatusUnprocessableEntity {
					t.Errorf("without %s: status = %d, want 422", field, status)
				}
			}
		})
	}
	for _, contract := range []string{CurrentContinuationContract, CurrentAuthorizationContinuationContract, CurrentOutputLimitContinuationContract} {
		if !contracts[contract] {
			t.Errorf("no body for %s", contract)
		}
	}
}

func cloneWithout(value map[string]any, field string) map[string]any {
	clone := make(map[string]any, len(value))
	for key, item := range value {
		if key != field {
			clone[key] = item
		}
	}
	return clone
}

func continueWith(t *testing.T, contract, body string) (int, agentexecutionapp.CurrentContinuationRequest) {
	t.Helper()
	useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
		ExecutionID: "execution-continue", CommandID: "command-continue",
		ResponseMessageID: "30e0913e-10d4-43db-b8d0-c7b79480935a", Created: true,
	}}
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/elitea_core/continue_predict/prompt_lib/254d24d7-d582-43db-8eba-218657890e39/8bc66e50-46c4-4e2c-94ec-daec6c596ac0?execution_contract="+contract,
		strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	request.RemoteAddr = "10.0.0.8:43120"
	response := httptest.NewRecorder()
	newCurrentStartRoute(t, useCase, allowCurrentStartPermission()).ServeHTTP(response, request)
	return response.Code, useCase.continuationRequest
}

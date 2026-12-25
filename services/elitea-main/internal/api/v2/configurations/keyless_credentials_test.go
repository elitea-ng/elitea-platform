package configurations

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// keyless_credentials_test.go — the write-side rules for data.auth_mode.
//
// Every handler here has no pool. A body that passes every rule reaches the
// store and answers 503; that 503 is the control which proves a 400 came from
// the rule and not from an unrelated check.

func keylessVertexBody(data map[string]any) map[string]any {
	return map[string]any{
		"elitea_title": "platform_vertex", "label": "Platform Vertex", "type": "vertex_ai", "data": data,
	}
}

func keylessRequest(t *testing.T, method string, body map[string]any, platform bool, params map[string]string) *http.Request {
	t.Helper()
	raw, _ := json.Marshal(body)
	request := httptest.NewRequest(method, "/", strings.NewReader(string(raw)))
	routeContext := chi.NewRouteContext()
	for key, value := range params {
		routeContext.URLParams.Add(key, value)
	}
	ctx := context.WithValue(request.Context(), chi.RouteCtxKey, routeContext)
	if platform {
		ctx = withPlatformCredentialWrite(ctx)
	}
	return request.WithContext(ctx)
}

func keylessHandler(t *testing.T) *Handler {
	t.Helper()
	catalog, err := configurationapp.LoadPinnedCurrentAvailableCatalog()
	if err != nil {
		t.Fatalf("LoadPinnedCurrentAvailableCatalog() error = %v", err)
	}
	return &Handler{catalog: catalog}
}

func keylessCreate(t *testing.T, body map[string]any, platform bool) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	keylessHandler(t).Create(recorder, keylessRequest(t, http.MethodPost, body, platform, map[string]string{"projectID": "00000000-0000-0000-0000-000000000001"}))
	return recorder
}

// TestCreateKeylessCredentialMatrix: the project route refuses the mode, the
// platform surface accepts it for the two supported types only, and a keyless
// row never stores a new key.
func TestCreateKeylessCredentialMatrix(t *testing.T) {
	keyless := map[string]any{"vertex_project": "p", "vertex_location": "us-central1", "auth_mode": "workload_identity"}
	withKey := map[string]any{
		"vertex_project": "p", "vertex_location": "us-central1", "auth_mode": "workload_identity",
		"vertex_credentials": `{"type":"service_account"}`,
	}
	dial := map[string]any{
		"elitea_title": "platform_dial", "label": "Platform DIAL", "type": "ai_dial",
		"data": map[string]any{"api_base": "https://dial.example.com", "auth_mode": "workload_identity"},
	}
	openAI := map[string]any{
		"elitea_title": "platform_openai", "label": "Platform OpenAI", "type": "open_ai",
		"data": map[string]any{"api_base": "https://api.openai.com/v1", "auth_mode": "workload_identity"},
	}
	cases := []struct {
		name     string
		body     map[string]any
		platform bool
		status   int
		contains string
	}{
		{"project route refuses vertex", keylessVertexBody(keyless), false, http.StatusBadRequest, "platform provider"},
		{"project route refuses dial", dial, false, http.StatusBadRequest, "platform provider"},
		{"platform accepts vertex without a document", keylessVertexBody(keyless), true, http.StatusServiceUnavailable, ""},
		{"platform accepts dial without a key", dial, true, http.StatusServiceUnavailable, ""},
		{"platform refuses a new key", keylessVertexBody(withKey), true, http.StatusBadRequest, "data.vertex_credentials"},
		{"platform refuses another type", openAI, true, http.StatusBadRequest, "azure_open_ai and amazon_bedrock types"},
		{"unknown mode", keylessVertexBody(map[string]any{
			"vertex_project": "p", "vertex_location": "l", "vertex_credentials": "x", "auth_mode": "ambient",
		}), true, http.StatusBadRequest, "data.auth_mode"},
		// The key mode still requires the document (the snapshot's `else`).
		{"key mode still requires the document", keylessVertexBody(map[string]any{
			"vertex_project": "p", "vertex_location": "l",
		}), false, http.StatusBadRequest, "data.vertex_credentials"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := keylessCreate(t, tc.body, tc.platform)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.status, recorder.Body.String())
			}
			if tc.contains != "" && !strings.Contains(recorder.Body.String(), tc.contains) {
				t.Errorf("body %s does not name %q", recorder.Body.String(), tc.contains)
			}
		})
	}
}

// TestCreateFederatedCredentialMatrix (#3887): amazon_bedrock and
// azure_open_ai gain the keyless mode on the platform surface only, every
// keyless field is format-checked, and a keyless row never stores a new key.
func TestCreateFederatedCredentialMatrix(t *testing.T) {
	body := func(configType string, data map[string]any) map[string]any {
		return map[string]any{"elitea_title": "platform_" + configType, "label": "Platform", "type": configType, "data": data}
	}
	bedrock := func(extra map[string]any) map[string]any {
		data := map[string]any{
			"auth_mode": "workload_identity", "aws_region_name": "eu-west-1",
			"aws_role_arn": "arn:aws:iam::000000000000:role/elitea-bedrock",
		}
		for k, v := range extra {
			data[k] = v
		}
		return body("amazon_bedrock", data)
	}
	azureOpenAI := func(extra map[string]any) map[string]any {
		data := map[string]any{
			"auth_mode": "workload_identity", "api_base": "https://elitea.openai.azure.com",
			"azure_tenant_id": "00000000-0000-0000-0000-00000000000a",
			"azure_client_id": "00000000-0000-0000-0000-00000000000b",
		}
		for k, v := range extra {
			data[k] = v
		}
		return body("azure_open_ai", data)
	}
	vertex := func(extra map[string]any) map[string]any {
		data := map[string]any{"vertex_project": "p", "vertex_location": "us-central1", "auth_mode": "workload_identity",
			"vertex_workload_identity_provider": "projects/000000/locations/global/workloadIdentityPools/pool-1/providers/prov-1"}
		for k, v := range extra {
			data[k] = v
		}
		return keylessVertexBody(data)
	}
	cases := []struct {
		name     string
		body     map[string]any
		platform bool
		status   int
		contains string
	}{
		{"project route refuses bedrock", bedrock(nil), false, http.StatusBadRequest, "platform provider"},
		{"project route refuses azure_open_ai", azureOpenAI(nil), false, http.StatusBadRequest, "platform provider"},
		{"project route refuses federated vertex", vertex(nil), false, http.StatusBadRequest, "platform provider"},
		{"platform accepts bedrock", bedrock(nil), true, http.StatusServiceUnavailable, ""},
		{"platform accepts bedrock without a role", bedrock(map[string]any{"aws_role_arn": ""}), true, http.StatusServiceUnavailable, ""},
		{"platform accepts azure_open_ai", azureOpenAI(nil), true, http.StatusServiceUnavailable, ""},
		{"platform accepts federated vertex", vertex(map[string]any{
			"vertex_service_account": "caller@example-project.iam.gserviceaccount.com"}), true, http.StatusServiceUnavailable, ""},
		{"bedrock needs a region", bedrock(map[string]any{"aws_region_name": ""}), true, http.StatusBadRequest, "data.aws_region_name"},
		{"bedrock region is not a host", bedrock(map[string]any{"aws_region_name": "us-east-1.evil.example"}), true,
			http.StatusBadRequest, "data.aws_region_name"},
		{"bedrock role must be an ARN", bedrock(map[string]any{"aws_role_arn": "admin"}), true, http.StatusBadRequest, "data.aws_role_arn"},
		{"bedrock session name", bedrock(map[string]any{"aws_role_session_name": "a b"}), true, http.StatusBadRequest, "data.aws_role_session_name"},
		{"bedrock refuses a new secret", bedrock(map[string]any{"aws_secret_access_key": "s"}), true, http.StatusBadRequest,
			"data.aws_secret_access_key"},
		{"bedrock refuses a new access key id", bedrock(map[string]any{"aws_access_key_id": "AKIA"}), true, http.StatusBadRequest,
			"data.aws_access_key_id"},
		{"azure tenant is a GUID", azureOpenAI(map[string]any{"azure_tenant_id": "../common"}), true, http.StatusBadRequest,
			"data.azure_tenant_id"},
		{"azure refuses a new key", azureOpenAI(map[string]any{"api_key": "k"}), true, http.StatusBadRequest, "data.api_key"},
		{"vertex provider format", vertex(map[string]any{"vertex_workload_identity_provider": "pool"}), true,
			http.StatusBadRequest, "data.vertex_workload_identity_provider"},
		{"vertex service account format", vertex(map[string]any{"vertex_service_account": "a@evil.example.com"}), true,
			http.StatusBadRequest, "data.vertex_service_account"},
		{"a non-string field", bedrock(map[string]any{"aws_role_arn": 7}), true, http.StatusBadRequest, "data.aws_role_arn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := keylessCreate(t, tc.body, tc.platform)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.status, recorder.Body.String())
			}
			if tc.contains != "" && !strings.Contains(recorder.Body.String(), tc.contains) {
				t.Errorf("body %s does not name %q", recorder.Body.String(), tc.contains)
			}
		})
	}
}

// TestOtherTypesKeepTheirOwnAuthMode: `auth_mode` is the keyless field of
// vertex_ai and ai_dial only. Another type's own `auth_mode` ("basic",
// "oauth", even its own "workload_identity") passes every keyless rule on the
// project routes.
func TestOtherTypesKeepTheirOwnAuthMode(t *testing.T) {
	ctx := context.Background()
	for _, configType := range []string{"github", "jira", "mcp_custom"} {
		for _, mode := range []string{"basic", "oauth", "workload_identity"} {
			data := map[string]any{"auth_mode": mode, "token_audience": 1}
			if failure := refuseKeylessCredentialWrite(ctx, configType, data); failure != nil {
				t.Errorf("%s auth_mode %q: write refused: %+v", configType, mode, failure)
			}
			if failure := admitKeylessCredentialData(ctx, configType, data); failure != nil {
				t.Errorf("%s auth_mode %q: admit refused: %+v", configType, mode, failure)
			}
			if message, refused := refuseUnsavedKeylessCheck(configType, data); refused {
				t.Errorf("%s auth_mode %q: unsaved check refused: %s", configType, mode, message)
			}
		}
	}
	// The admin providers surface still refuses the mode on a non-keyless type.
	if failure := admitKeylessCredentialData(withPlatformCredentialWrite(ctx), "open_ai",
		map[string]any{"auth_mode": "workload_identity"}); failure == nil {
		t.Error("the admin surface accepted workload_identity on open_ai")
	}
	// End to end through Create: a github credential with auth_mode "oauth"
	// gets past the keyless rules (it reaches the store, which this pool-less
	// handler answers with a non-400).
	recorder := keylessCreate(t, map[string]any{
		"elitea_title": "gh", "label": "GH", "type": "github",
		"data": map[string]any{"auth_mode": "oauth", "base_url": "https://api.github.com", "access_token": "t"},
	}, false)
	if strings.Contains(recorder.Body.String(), "auth_mode") {
		t.Fatalf("status = %d, body = %s: a github auth_mode was judged by the keyless rule",
			recorder.Code, recorder.Body.String())
	}
}

// TestUpdateRefusesKeylessModeOnTheProjectRoute: the refusal answers before
// the database is read, so a project PUT cannot arm the mode on a row it owns.
func TestUpdateRefusesKeylessModeOnTheProjectRoute(t *testing.T) {
	recorder := httptest.NewRecorder()
	body := map[string]any{
		"type": "ai_dial",
		"data": map[string]any{"api_base": "https://dial.example.com", "auth_mode": "workload_identity"},
	}
	keylessHandler(t).Update(recorder, keylessRequest(t, http.MethodPut, body, false,
		map[string]string{"projectID": "00000000-0000-0000-0000-000000000001", "configID": "5"}))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "platform provider") {
		t.Fatalf("status = %d, body = %s, want the 400 platform-only refusal", recorder.Code, recorder.Body.String())
	}
}

// TestSwitchToKeylessClearsTheStoredKey: an edit can send back the stored
// reference of the old key. The switch removes it, so the row the gateway
// reads holds no key and is not ambiguous.
func TestSwitchToKeylessClearsTheStoredKey(t *testing.T) {
	data := map[string]any{
		"api_base": "https://dial.example.com", "auth_mode": "workload_identity",
		"api_key": "{{secret.platform_dial_key}}", "api_token": "",
	}
	if failure := admitKeylessCredentialData(context.Background(), "ai_dial", data); failure != nil {
		t.Fatalf("refused: %+v", failure)
	}
	for _, field := range []string{"api_key", "api_token"} {
		if _, present := data[field]; present {
			t.Errorf("%s survived the switch to the keyless mode: %v", field, data)
		}
	}
	// The key mode is untouched.
	keyed := map[string]any{"api_base": "https://dial.example.com", "api_key": "{{secret.k}}"}
	if failure := admitKeylessCredentialData(context.Background(), "ai_dial", keyed); failure != nil || keyed["api_key"] != "{{secret.k}}" {
		t.Fatalf("the key mode was changed: %+v, %v", failure, keyed)
	}
}

// TestUnsavedCheckRefusesKeylessPayload: the unsaved check takes api_base from
// the caller, so it must never ask the gateway to mint the platform token.
func TestUnsavedCheckRefusesKeylessPayload(t *testing.T) {
	body := map[string]any{"api_base": "https://attacker.example.com", "auth_mode": "workload_identity"}
	recorder := httptest.NewRecorder()
	h := keylessHandler(t)
	h.connectionChecker = &recordingConnectionChecker{}
	h.CheckConnection(recorder, keylessRequest(t, http.MethodPost, body, false,
		map[string]string{"projectID": "00000000-0000-0000-0000-000000000001", "configType": "ai_dial"}))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), unsavedKeylessCheckReason) {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if h.connectionChecker.(*recordingConnectionChecker).calls != 0 {
		t.Error("the gateway was asked to probe a keyless payload with a caller-chosen endpoint")
	}
	item := h.checkBatchItem(context.Background(), "00000000-0000-0000-0000-000000000001", map[string]any{"id": 1, "type": "ai_dial", "data": body})
	if item["success"] != false || item["reason"] != unsavedKeylessCheckReason {
		t.Fatalf("batch item = %v", item)
	}
}

type recordingConnectionChecker struct{ calls int }

func (c *recordingConnectionChecker) Check(context.Context, string, map[string]any) (ConnectionCheckResult, error) {
	c.calls++
	return ConnectionCheckResult{Success: true}, nil
}

// TestGlobalProviderListingReportsAuthMode: the mode and the audience are
// listed; a keyless row reports no secret, and a key row still hides its key.
func TestGlobalProviderListingReportsAuthMode(t *testing.T) {
	scan := func(data string) GlobalProvider {
		t.Helper()
		item, err := scanGlobalProvider(func(dest ...any) error {
			*dest[4].(*[]byte) = []byte(data)
			return nil
		})
		if err != nil {
			t.Fatalf("scan: %v", err)
		}
		return item
	}
	keyless := scan(`{"api_base":"https://dial.example.com","auth_mode":"workload_identity","token_audience":"client-id"}`)
	if keyless.AuthMode != "workload_identity" || keyless.TokenAudience != "client-id" || len(keyless.Secrets) != 0 {
		t.Fatalf("keyless row = %+v", keyless)
	}
	keyed := scan(`{"api_base":"https://dial.example.com","api_key":"literal-key"}`)
	if keyed.AuthMode != "key" || len(keyed.Secrets) != 1 || keyed.Secrets[0].Sealed {
		t.Fatalf("key row = %+v", keyed)
	}
	raw, _ := json.Marshal(keyed)
	if strings.Contains(string(raw), "literal-key") {
		t.Fatalf("the listing disclosed a key: %s", raw)
	}
	if got := scan(`{"auth_mode":"ambient"}`).AuthMode; got != "ambient" {
		t.Errorf("an unknown stored mode was reported as %q", got)
	}
}

// TestCatalogueDescribesTheKeylessMode pins the snapshot fields the Admin UI
// renders from.
func TestCatalogueDescribesTheKeylessMode(t *testing.T) {
	h := keylessHandler(t)
	for _, configType := range []string{"vertex_ai", "ai_dial"} {
		schema, ok := h.catalog.DataSchemaByType(configType)
		if !ok {
			t.Fatalf("%s has no data schema", configType)
		}
		properties, _ := schema["properties"].(map[string]any)
		mode, _ := properties["auth_mode"].(map[string]any)
		enum, _ := mode["enum"].([]any)
		if len(enum) != 2 || enum[0] != "key" || enum[1] != "workload_identity" || mode["default"] != "key" {
			t.Errorf("%s auth_mode = %v", configType, mode)
		}
	}
	dial, _ := h.catalog.DataSchemaByType("ai_dial")
	if _, ok := dial["properties"].(map[string]any)["token_audience"]; !ok {
		t.Error("ai_dial has no token_audience")
	}
	vertex, _ := h.catalog.DataSchemaByType("vertex_ai")
	for _, field := range stringsOf(vertex["required"]) {
		if field == "vertex_credentials" {
			t.Error("vertex_credentials is required unconditionally; the keyless mode cannot be saved")
		}
	}
}

// TestFederatedFieldsAreListedAndFollowTheMode (#3887): the listing publishes
// the keyless fields (the edit form prefills them), a switch to the keyless
// mode drops the stored Bedrock key id, and a switch back to the key mode
// drops every keyless field the body did not send.
func TestFederatedFieldsAreListedAndFollowTheMode(t *testing.T) {
	data, _ := json.Marshal(map[string]any{
		"auth_mode": "workload_identity", "aws_region_name": "eu-west-1",
		"aws_role_arn": "arn:aws:iam::000000000000:role/r", "aws_role_session_name": "s1",
	})
	item, err := scanGlobalProvider(func(dest ...any) error {
		*(dest[0].(*objectids.ConfigurationID)) = objectids.ConfigurationIDFromTestNumber(1)
		*dest[4].(*string) = "amazon_bedrock"
		*dest[4].(*[]byte) = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if item.Settings["aws_role_arn"] != "arn:aws:iam::000000000000:role/r" || item.Settings["aws_role_session_name"] != "s1" ||
		item.AuthMode != "workload_identity" {
		t.Errorf("listing = %+v", item)
	}

	toKeyless := map[string]any{
		"auth_mode": "workload_identity", "aws_access_key_id": "AKIA-STORED", "aws_secret_access_key": "{{secret.k}}",
		"aws_region_name": "eu-west-1",
	}
	dropMergedModeFields(toKeyless, map[string]struct{}{"auth_mode": {}})
	if _, kept := toKeyless["aws_access_key_id"]; kept {
		t.Error("a switch to the keyless mode kept the stored access key id")
	}
	if _, kept := toKeyless["aws_secret_access_key"]; kept {
		t.Error("a switch to the keyless mode kept the stored secret")
	}

	toKey := map[string]any{
		"auth_mode": "key", "aws_role_arn": "arn:aws:iam::000000000000:role/r", "azure_tenant_id": "x",
		"vertex_workload_identity_provider": "p", "vertex_service_account": "s", "aws_role_session_name": "n",
		"azure_client_id": "c", "token_audience": "a",
	}
	dropMergedModeFields(toKey, map[string]struct{}{"auth_mode": {}})
	if len(toKey) != 1 {
		t.Errorf("a switch to the key mode kept keyless fields: %v", toKey)
	}
}

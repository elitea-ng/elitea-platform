package desktopops

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// fakeProviderTools records the provider calls the route makes.
type fakeProviderTools struct {
	answer ProviderToolAnswer
	err    error
	calls  []ProviderToolCall
}

func (f *fakeProviderTools) IsProviderToolkitType(toolkitType string) bool {
	return toolkitType == "wikis_query" || toolkitType == "inventory_search"
}

func (f *fakeProviderTools) CallProviderTool(_ context.Context, call ProviderToolCall) (ProviderToolAnswer, error) {
	f.calls = append(f.calls, call)
	return f.answer, f.err
}

// withBearer serves h as a request whose Authorization header carries token,
// as the desktop sends it.
func withBearer(token string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
		h(w, r)
	}
}

// #4015: a desktop local turn's DeepWiki or Inventory tool runs through the
// provider bridge, as the desktop's own token, after the route's checks; it
// never reaches the cloud worker, whose single-tool run has no bridge and
// refused it before.
func TestRemoteToolkitRunsAProviderToolThroughTheBridge(t *testing.T) {
	runs := &fakeToolRuns{}
	h, _, authorizer, _ := remoteHandler(runs, "rust")
	authorizer.grant = storage.RemoteToolGrant{ToolkitType: "wikis_query", ToolkitName: "Team wiki"}
	providers := &fakeProviderTools{answer: ProviderToolAnswer{OK: true, Result: "See <wiki_page: overview#setup>."}}
	h.provider = providers
	response := serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"search_wiki","arguments":{"query":"setup"},"request_id":"r1"`), desktopToken(),
		withBearer("desktop-token", h.serve))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", response.Code, response.Body)
	}
	if runs.calls != 0 {
		t.Fatalf("the cloud worker ran %d provider calls", runs.calls)
	}
	if len(providers.calls) != 1 {
		t.Fatalf("provider calls = %d", len(providers.calls))
	}
	call := providers.calls[0]
	if call.ProjectID != objectids.ProjectIDFromTestNumber(3) || call.ToolkitID != objectids.ToolkitIDFromTestNumber(61) || call.Tool != "search_wiki" || call.Bearer != "desktop-token" ||
		string(call.Arguments) != `{"query":"setup"}` || call.RequestID != "r1" {
		t.Fatalf("call = %+v", call)
	}
	var body struct {
		OK     bool           `json:"ok"`
		Status string         `json:"status"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Status != "ok" || body.Result["output"] != "See <wiki_page: overview#setup>." ||
		body.Result["toolkit_type"] != "wikis_query" {
		t.Fatalf("body = %s", response.Body)
	}

	// A refusal reads as the tool being unusable, with the bridge's sentence.
	providers.err = &ProviderToolRefusal{HTTPStatus: http.StatusForbidden, Message: "the tool is not offered to the caller"}
	response = serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"search_wiki","arguments":{}`), desktopToken(), withBearer("desktop-token", h.serve))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("refusal status = %d, body %s", response.Code, response.Body)
	}

	// Arguments the bridge refused read as a call to fix, not an unusable tool.
	providers.err = &ProviderToolRefusal{HTTPStatus: http.StatusBadRequest, Message: "tool_params_json is not a JSON object"}
	response = serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"search_wiki","arguments":{}`), desktopToken(), withBearer("desktop-token", h.serve))
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_remote_toolkit_call") {
		t.Fatalf("invalid arguments: %d %s", response.Code, response.Body)
	}

	// Any other toolkit still goes to the cloud worker.
	authorizer.grant = storage.RemoteToolGrant{ToolkitType: "github", ToolkitName: "gh"}
	_ = serveWith(t, http.MethodPost, RemoteToolkitPath, remoteURL,
		remoteBody(`"tool_name":"read_file","arguments":{}`), desktopToken(), withBearer("desktop-token", h.serve))
	if runs.calls != 1 || len(providers.calls) != 3 {
		t.Fatalf("worker runs %d, provider calls %d", runs.calls, len(providers.calls))
	}
}

func TestProviderToolBridgeUnboundRoutesNothing(t *testing.T) {
	t.Parallel()
	bridge := NewProviderToolBridge()
	if bridge.IsProviderToolkitType("wikis_query") {
		t.Fatal("an unbound bridge must route nothing")
	}
	bridge.Bind(&fakeProviderTools{})
	if !bridge.IsProviderToolkitType("wikis_query") || bridge.IsProviderToolkitType("github") {
		t.Fatal("the bound caller decides")
	}
}

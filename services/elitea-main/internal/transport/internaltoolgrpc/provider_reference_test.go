package internaltoolgrpc_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

const (
	inventoryInvoke     = "/api/v2/inventory/tools/{project_id}/{toolkit_name}/{tool_name}/invoke"
	inventoryInvocation = "/api/v2/inventory/invocations/{project_id}/{toolkit_name}/{tool_name}/{invocation_id}"
)

// inventorySearchTools are the ten tools the inventory_search descriptor
// declares; every one is refused on a toolkit that points nowhere usable.
var inventorySearchTools = []string{
	"search_knowledge_graph", "get_entity_details", "get_related_entities", "query_graph", "list_entity_types",
	"investigate", "read_file", "search_code", "get_entity_content", "get_index_status",
}

// inventoryFake is a platform with inventory_search toolkits whose targets are
// set, unset, gone, forbidden, of another type, or readable.
type inventoryFake struct {
	mu      sync.Mutex
	invokes int
}

func (f *inventoryFake) invoked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.invokes
}

func (f *inventoryFake) handler() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token7 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	row := func(w http.ResponseWriter, body string) { _, _ = io.WriteString(w, body) }
	r.Get("/api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}", func(w http.ResponseWriter, r *http.Request) {
		switch chi.URLParam(r, "toolkitID") {
		case "00000000-0000-0000-0000-000000000051": // nothing chosen
			row(w, `{"id":"00000000-0000-0000-0000-000000000051","type":"inventory_search","settings":{}}`)
		case "00000000-0000-0000-0000-000000000052": // null
			row(w, `{"id":"00000000-0000-0000-0000-000000000052","type":"inventory_search","settings":{"inventory_toolkit":null}}`)
		case "00000000-0000-0000-0000-000000000053": // readable inventory toolkit
			row(w, `{"id":"00000000-0000-0000-0000-000000000053","type":"inventory_search","settings":{"inventory_toolkit":"00000000-0000-0000-0000-000000000060"}}`)
		case "00000000-0000-0000-0000-000000000054": // gone
			row(w, `{"id":"00000000-0000-0000-0000-000000000054","type":"inventory_search","settings":{"inventory_toolkit":"00000000-0000-0000-0000-000000000061"}}`)
		case "00000000-0000-0000-0000-000000000055": // exists, the caller may not read it
			row(w, `{"id":"00000000-0000-0000-0000-000000000055","type":"inventory_search","settings":{"inventory_toolkit":"00000000-0000-0000-0000-000000000062"}}`)
		case "00000000-0000-0000-0000-000000000056": // not an inventory toolkit
			row(w, `{"id":"00000000-0000-0000-0000-000000000056","type":"inventory_search","settings":{"inventory_toolkit":"00000000-0000-0000-0000-000000000063"}}`)
		case "00000000-0000-0000-0000-000000000057": // expanded object form, readable
			row(w, `{"id":"00000000-0000-0000-0000-000000000057","type":"inventory_search","settings":{"inventory_toolkit":{"id":"00000000-0000-0000-0000-000000000060"}}}`)
		case "00000000-0000-0000-0000-000000000058": // points at itself
			row(w, `{"id":"00000000-0000-0000-0000-000000000058","type":"inventory_search","settings":{"inventory_toolkit":"00000000-0000-0000-0000-000000000058"}}`)
		case "00000000-0000-0000-0000-000000000060":
			row(w, `{"id":"00000000-0000-0000-0000-000000000060","type":"inventory","settings":{}}`)
		case "00000000-0000-0000-0000-000000000062":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"no access"}`)
		case "00000000-0000-0000-0000-000000000063":
			row(w, `{"id":"00000000-0000-0000-0000-000000000063","type":"github","settings":{}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r.Get("/api/v2/elitea_core/toolkits/prompt_lib/{projectID}", func(w http.ResponseWriter, _ *http.Request) {
		schemas := map[string]any{}
		for _, tool := range inventorySearchTools {
			schemas[tool] = map[string]any{"type": "object", "description": tool}
		}
		catalogue := map[string]any{"inventory_search": map[string]any{"properties": map[string]any{"selected_tools": map[string]any{
			"items": map[string]any{"enum": inventorySearchTools}, "args_schemas": schemas}}}}
		_ = json.NewEncoder(w).Encode(catalogue)
	})
	r.Post(inventoryInvoke, func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.invokes++
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Running"}`)
	})
	r.Get(inventoryInvocation, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Completed","result":"{\"entities\":[]}"}`)
	})
	return r
}

func inventoryBridge(t *testing.T) (*internaltoolgrpc.Server, *inventoryFake) {
	t.Helper()
	fake := &inventoryFake{}
	server, err := internaltoolgrpc.NewServer(fake.handler(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server.WithProviderFacades(internaltoolgrpc.ProviderFacade{
		InvokePath: inventoryInvoke, InvocationPath: inventoryInvocation, Types: []string{"inventory_search"},
		ReadOnlyTools: map[string][]string{"inventory_search": inventorySearchTools},
	})
	return server, fake
}

func callInventory(server *internaltoolgrpc.Server, toolkit objectids.ToolkitID, tool string) error {
	_, err := server.CallProviderTool(context.Background(), token7, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: toolkit, Tool: tool, Arguments: json.RawMessage(`{"query":"x"}`),
	})
	return err
}

// #4217: every tool of an inventory_search toolkit with no Inventory toolkit
// chosen is refused with the registered code and the field to set, and the
// provider is never invoked (an empty success is what the agent used to get).
func TestInventorySearchWithoutAnInventoryToolkitRefusesEveryTool(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	server, fake := inventoryBridge(t)
	for _, toolkit := range []objectids.ToolkitID{objectids.ToolkitIDFromTestNumber(51), objectids.ToolkitIDFromTestNumber(52)} {
		for _, tool := range inventorySearchTools {
			err := callInventory(server, toolkit, tool)
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("toolkit %s %s: %v, want FailedPrecondition", toolkit, tool, err)
			}
			message := status.Convert(err).Message()
			if !strings.HasPrefix(message, faults.InventorySourceNotConfigured.String()+":") ||
				!strings.Contains(message, "inventory_toolkit") {
				t.Fatalf("toolkit %s %s: message %q names no registered code or field", toolkit, tool, message)
			}
		}
	}
	if fake.invoked() != 0 {
		t.Fatalf("the provider was invoked %d times for refused calls", fake.invoked())
	}
}

// #4217: an id that is gone, one the caller may not read, one that is not an
// Inventory toolkit and one that is the toolkit itself are refused with the
// SAME code, status and text, so the refusal cannot tell a caller whether a
// toolkit they cannot read exists.
func TestInventorySearchWithAnUnusableTargetRefusesAlike(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	server, fake := inventoryBridge(t)
	var first string
	for _, toolkit := range []objectids.ToolkitID{objectids.ToolkitIDFromTestNumber(54), objectids.ToolkitIDFromTestNumber(55), objectids.ToolkitIDFromTestNumber(56), objectids.ToolkitIDFromTestNumber(58)} {
		for _, tool := range inventorySearchTools {
			err := callInventory(server, toolkit, tool)
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("toolkit %s %s: %v", toolkit, tool, err)
			}
			message := status.Convert(err).Message()
			if !strings.HasPrefix(message, faults.InventorySourceUnavailable.String()+":") || !strings.Contains(message, "inventory_toolkit") {
				t.Fatalf("toolkit %s %s: message %q", toolkit, tool, message)
			}
			if first == "" {
				first = message
			}
			if message != first {
				t.Fatalf("toolkit %s answers differently:\n%q\n%q", toolkit, message, first)
			}
		}
	}
	if fake.invoked() != 0 {
		t.Fatalf("the provider was invoked %d times", fake.invoked())
	}
}

// A usable target, as an id or as the expanded object, still runs.
func TestInventorySearchWithAReadableTargetStillRuns(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	server, fake := inventoryBridge(t)
	for _, toolkit := range []objectids.ToolkitID{objectids.ToolkitIDFromTestNumber(53), objectids.ToolkitIDFromTestNumber(57)} {
		for _, tool := range inventorySearchTools {
			result, err := server.CallProviderTool(context.Background(), token7, internaltoolgrpc.ProviderToolCall{
				ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: toolkit, Tool: tool, Arguments: json.RawMessage(`{"query":"x"}`),
			})
			if err != nil || !result.GetOk() {
				t.Fatalf("toolkit %s %s: %v %+v", toolkit, tool, err, result)
			}
		}
	}
	if fake.invoked() != 2*len(inventorySearchTools) {
		t.Fatalf("invoked %d times", fake.invoked())
	}
}

// A governed run's token takes the same bridge and gets the same refusal.
func TestAGovernedInventorySearchGetsTheSameRefusal(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	fake := &inventoryFake{}
	server, err := internaltoolgrpc.NewServer(&countingHandler{next: fake.handler()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server.WithProviderFacades(internaltoolgrpc.ProviderFacade{
		InvokePath: inventoryInvoke, InvocationPath: inventoryInvocation, Types: []string{"inventory_search"},
		ReadOnlyTools: map[string][]string{"inventory_search": inventorySearchTools},
	})
	server.WithGovernedProviderHandler(&countingHandler{next: fake.handler(), swap: true})
	ctx := asCaller(governedToken)
	for _, tool := range []string{"search_knowledge_graph", "get_entity_details", "get_index_status"} {
		for toolkit, code := range map[objectids.ToolkitID]faults.Code{objectids.ToolkitIDFromTestNumber(51): faults.InventorySourceNotConfigured, objectids.ToolkitIDFromTestNumber(54): faults.InventorySourceUnavailable, objectids.ToolkitIDFromTestNumber(55): faults.InventorySourceUnavailable} {
			_, err := server.CallProviderToolAs(ctx, internaltoolgrpc.ProviderToolCall{
				ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: toolkit, Tool: tool, Arguments: json.RawMessage(`{}`),
			})
			if status.Code(err) != codes.FailedPrecondition || !strings.HasPrefix(status.Convert(err).Message(), code.String()+":") {
				t.Fatalf("governed toolkit %s %s: %v", toolkit, tool, err)
			}
		}
	}
	if fake.invoked() != 0 {
		t.Fatalf("the provider was invoked %d times", fake.invoked())
	}
}

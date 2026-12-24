package internaltoolgrpc_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

// governedToken is a governed run's token (the run-token prefix).
const governedToken = "elmrt_governed-run"

// countingHandler counts the requests a handler serves and, for the governed
// handler, stands the run token in for the fake facade's own bearer.
type countingHandler struct {
	mu    sync.Mutex
	count int
	next  http.Handler
	swap  bool
}

func (c *countingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.count++
	c.mu.Unlock()
	if c.swap && r.Header.Get("Authorization") == "Bearer "+governedToken {
		r.Header.Set("Authorization", "Bearer "+token7)
	}
	c.next.ServeHTTP(w, r)
}

func (c *countingHandler) served() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

func governedProviders(t *testing.T, withGoverned bool) (*internaltoolgrpc.Server, *countingHandler, *countingHandler) {
	t.Helper()
	public := &countingHandler{next: newFakeProvider().handler()}
	governed := &countingHandler{next: newFakeProvider().handler(), swap: true}
	server, err := internaltoolgrpc.NewServer(public, nil)
	if err != nil {
		t.Fatal(err)
	}
	server.WithProviderFacades(internaltoolgrpc.ProviderFacade{
		InvokePath: wikiInvoke, InvocationPath: wikiInvocation, Types: []string{"wikis_query"},
		ReadOnlyTools: map[string][]string{"wikis_query": {"ask", "search_code"}},
	})
	if withGoverned {
		server.WithGovernedProviderHandler(governed)
	}
	return server, public, governed
}

// #4015 (ADR-0039 A1.6): a governed run's token lists and calls only the
// governed allowlist, on the governed handler alone; any other tool is
// refused with the named code before the provider is invoked.
func TestAGovernedRunReachesOnlyTheAllowlistOnTheGovernedHandler(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	server, public, governed := governedProviders(t, true)
	ctx := asCaller(governedToken)
	listing, err := server.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listing.GetTools() {
		names = append(names, tool.GetName())
	}
	if !slices.Equal(names, []string{"search_code"}) {
		t.Fatalf("a governed run listed %v, want the allowlisted search_code only", names)
	}

	_, err = server.CallProviderToolAs(ctx, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(43), Tool: "ask", Arguments: json.RawMessage(`{"question":"?"}`),
	})
	if status.Code(err) != codes.PermissionDenied || !strings.HasPrefix(status.Convert(err).Message(), internaltoolgrpc.GovernedRefusalCode) {
		t.Fatalf("ask on a governed run: %v, want the named refusal", err)
	}
	result, err := server.CallProviderToolAs(ctx, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(43), Tool: "search_code", Arguments: json.RawMessage(`{"query":"setup"}`),
	})
	if err != nil || !result.GetOk() {
		t.Fatalf("an allowlisted tool on a governed run: %v %+v", err, result)
	}
	if public.served() != 0 {
		t.Fatalf("the public handler served %d governed requests", public.served())
	}
	if governed.served() == 0 {
		t.Fatal("the governed handler served nothing")
	}

	// Another project: the governed handler's routes refuse it (the fake's
	// project check stands in for the run-token scope), never served publicly.
	if _, err := server.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000008", ToolkitId: "00000000-0000-0000-0000-000000000043"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another project: %v", err)
	}
	if public.served() != 0 {
		t.Fatal("another project's call reached the public handler")
	}
}

// #3994: read_source reads the repository with the source credential, and
// generate_page writes a wiki: neither is in ADR-0039 A1.6's allowlist, so a
// governed run is refused both by name before any provider call.
func TestAGovernedRunIsRefusedReadSourceAndGeneratePage(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	server, public, _ := governedProviders(t, true)
	ctx := asCaller(governedToken)
	for _, tool := range []string{"read_source", "generate_page"} {
		_, err := server.CallProviderToolAs(ctx, internaltoolgrpc.ProviderToolCall{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(43), Tool: tool, Arguments: json.RawMessage(`{"path":"src/a.py"}`),
		})
		if status.Code(err) != codes.PermissionDenied || !strings.HasPrefix(status.Convert(err).Message(), internaltoolgrpc.GovernedRefusalCode) {
			t.Fatalf("%s on a governed run: %v, want the named refusal", tool, err)
		}
	}
	// The governed handler reads the toolkit's row and type to know the
	// tool is off the list; the public handler is never used.
	if public.served() != 0 {
		t.Fatalf("a refused call reached the public handler %d times", public.served())
	}
	for _, tools := range internaltoolgrpc.GovernedProviderTools() {
		if slices.Contains(tools, "read_source") || slices.Contains(tools, "generate_page") {
			t.Fatalf("the governed allowlist holds a #3994 tool: %v", tools)
		}
	}
}

// Without a governed handler composed, a governed run's calls are refused by
// name rather than tried on the public handler (which refuses the token).
func TestAGovernedRunWithoutTheGovernedHandlerIsRefused(t *testing.T) {
	t.Parallel()
	server, public, _ := governedProviders(t, false)
	_, err := server.ListProviderTools(asCaller(governedToken), &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043"})
	if status.Code(err) != codes.PermissionDenied || !strings.HasPrefix(status.Convert(err).Message(), internaltoolgrpc.GovernedRefusalCode) {
		t.Fatalf("got %v", err)
	}
	if public.served() != 0 {
		t.Fatal("the public handler served a governed call")
	}
}

// The allowlist is exactly ADR-0039 A1.6's: Inventory's five graph reads and its index status and
// DeepWiki's three index reads; nothing that reads a repository, resolves a
// source credential or calls a model.
func TestTheGovernedAllowlistIsTheAmendments(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		"inventory_search": {"get_entity_details", "get_index_status", "get_related_entities", "list_entity_types", "query_graph", "search_knowledge_graph"},
		"wikis_query":      {"read_wiki_page", "search_code", "search_wiki"},
	}
	got := internaltoolgrpc.GovernedProviderTools()
	if len(got) != len(want) {
		t.Fatalf("governed types %v", got)
	}
	for toolkitType, tools := range want {
		have := slices.Clone(got[toolkitType])
		slices.Sort(have)
		if !slices.Equal(have, tools) {
			t.Errorf("%s: %v, want %v", toolkitType, have, tools)
		}
	}
	// search_symbols (#3994 L4) is an index read too, but not one A1.6 lists.
	for _, refused := range []string{"ask", "deep_research", "investigate", "read_file", "get_entity_content", "read_source", "search_symbols"} {
		for toolkitType, tools := range got {
			if slices.Contains(tools, refused) {
				t.Errorf("%s.%s must stay refused on a governed run", toolkitType, refused)
			}
		}
	}
}

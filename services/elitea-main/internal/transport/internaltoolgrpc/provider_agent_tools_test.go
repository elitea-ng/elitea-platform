package internaltoolgrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

// directProviders is the bridge over fake facades, called in process (no
// listener): AgentTools narrows wikis_query to ask and deep_research, the way
// wiki_query keeps delete_wiki from agents (#4015).
func directProviders(t *testing.T, fake *fakeProvider, narrowed bool) *internaltoolgrpc.Server {
	t.Helper()
	server, err := internaltoolgrpc.NewServer(fake.handler(), nil)
	if err != nil {
		t.Fatal(err)
	}
	facade := internaltoolgrpc.ProviderFacade{
		InvokePath: wikiInvoke, InvocationPath: wikiInvocation, Types: []string{"wikis_query"},
		ReadOnlyTools: map[string][]string{"wikis_query": {"ask", "deep_research"}},
	}
	if narrowed {
		facade.AgentTools = map[string][]string{"wikis_query": {"ask", "deep_research"}}
	}
	server.WithProviderFacades(facade)
	return server
}

func asCaller(token string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+token))
}

// #4015 (#3994 L10): a type the facade narrows lists and runs only its agent
// tools, whatever the toolkit selects; the withheld tool is refused by name.
func TestANarrowedTypeListsAndRunsOnlyItsAgentTools(t *testing.T) {
	t.Parallel()
	server := directProviders(t, newFakeProvider(), true)
	listing, err := server.ListProviderTools(asCaller(token7), &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listing.GetTools() {
		names = append(names, tool.GetName())
	}
	if !slices.Equal(names, []string{"ask", "deep_research"}) {
		t.Fatalf("listed %v, want ask and deep_research only", names)
	}
	_, err = server.CallProviderTool(context.Background(), token7, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(43), Tool: "search_code", Arguments: json.RawMessage(`{"query":"x"}`),
	})
	if status.Code(err) != codes.PermissionDenied || !strings.Contains(status.Convert(err).Message(), "agents may run") {
		t.Fatalf("a withheld tool must be refused by name, got %v", err)
	}
	// Without the narrowing every catalogue tool is listed.
	wide := directProviders(t, newFakeProvider(), false)
	listing, err = wide.ListProviderTools(asCaller(token7), &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043"})
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.GetTools()) != 3 {
		t.Fatalf("unnarrowed listing %v", listing.GetTools())
	}
}

// #4015: the desktop's remote call runs the same checks and invocation as the
// worker's, as the bearer it is given, and refuses a tool not marked
// read-only (that path retries a call it got no answer for).
func TestCallProviderToolRunsAsTheGivenCallerAndOnlyReads(t *testing.T) {
	defer internaltoolgrpc.SetProviderPollInterval(time.Millisecond)()
	fake := newFakeProvider()
	server := directProviders(t, fake, false)
	result, err := server.CallProviderTool(context.Background(), token7, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(41), Tool: "ask", Arguments: json.RawMessage(`{"question":"how?"}`), RequestID: "call-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.GetOk() || !strings.Contains(result.GetResult(), "<wiki_page: overview#setup>") ||
		result.GetToolkitId() != "00000000-0000-0000-0000-000000000041" || result.GetToolkitType() != "wikis_query" {
		t.Fatalf("result %+v", result)
	}
	fake.mu.Lock()
	bearers := slices.Clone(fake.bearers)
	fake.mu.Unlock()
	for _, bearer := range bearers {
		if bearer != "Bearer "+token7 {
			t.Fatalf("a hop ran as %q, want the caller", bearer)
		}
	}

	_, err = server.CallProviderTool(context.Background(), token7, internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(41), Tool: "search_code", Arguments: json.RawMessage(`{}`),
	})
	if !errors.Is(err, internaltoolgrpc.ErrProviderToolNotReadOnly) {
		t.Fatalf("a tool not marked read-only must be refused, got %v", err)
	}
	signals := &refusalSink{}
	if _, err := server.CallProviderTool(accesssignal.WithSink(context.Background(), signals), "", internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(41), Tool: "ask",
	}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no bearer: %v", err)
	}
	if len(signals.got) != 1 || signals.got[0].Kind != accesssignal.KindAuthnFailed {
		t.Fatalf("the refusal raised %+v, want one authentication signal", signals.got)
	}
	if _, err := server.CallProviderTool(context.Background(), "someone-else", internaltoolgrpc.ProviderToolCall{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(41), Tool: "ask",
	}); err == nil {
		t.Fatal("another caller's call must be refused by the routes")
	}
}

// refusalSink records the access refusals a call raises.
type refusalSink struct{ got []accesssignal.Refusal }

func (r *refusalSink) AccessRefused(refusal accesssignal.Refusal) { r.got = append(r.got, refusal) }

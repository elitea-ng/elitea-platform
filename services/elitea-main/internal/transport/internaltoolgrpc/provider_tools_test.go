package internaltoolgrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// The facade's route patterns, as internal/api/v2/deepwiki spells them.
const (
	wikiInvoke     = "/api/v2/deepwiki/tools/{project_id}/{toolkit_name}/{tool_name}/invoke"
	wikiInvocation = "/api/v2/deepwiki/invocations/{project_id}/{toolkit_name}/{tool_name}/{invocation_id}"
)

// fakeProvider stands in for the public handler's toolkit route, type
// catalogue and one provider facade. Only token7, and only project 7.
type fakeProvider struct {
	mu        sync.Mutex
	bearers   []string
	invokes   []string
	paths     []string
	polls     int
	pollsLeft int
	terminal  string
	invokeErr int
	// pollFail answers every poll after the first with this status.
	pollFail int
	// emptyFirst answers this many polls with an empty `Completed` before
	// the terminal answer.
	emptyFirst int
	started    chan struct{}
	deleted    chan string
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{
		pollsLeft: 2,
		terminal:  `{"invocation_id":"inv-1","status":"Completed","result":"The wiki says: <wiki_page: overview#setup>"}`,
		started:   make(chan struct{}, 1),
		deleted:   make(chan string, 1),
	}
}

func (f *fakeProvider) handler() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.bearers = append(f.bearers, r.Header.Get("Authorization"))
			f.paths = append(f.paths, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+token7 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	projectSeven := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if chi.URLParam(r, "projectID") != "00000000-0000-0000-0000-000000000007" && chi.URLParam(r, "project_id") != "00000000-0000-0000-0000-000000000007" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":"no access to this project"}`)
				return
			}
			next(w, r)
		}
	}
	r.Get("/api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}", projectSeven(func(w http.ResponseWriter, r *http.Request) {
		switch chi.URLParam(r, "toolkitID") {
		case "00000000-0000-0000-0000-000000000041":
			_, _ = io.WriteString(w, `{"id":"00000000-0000-0000-0000-000000000041","type":"wikis_query","settings":{"wikis_toolkit":"00000000-0000-0000-0000-000000000009","llm_model":"m","selected_tools":["ask","search_code"]}}`)
		case "00000000-0000-0000-0000-000000000042":
			_, _ = io.WriteString(w, `{"id":"00000000-0000-0000-0000-000000000042","type":"github","settings":{}}`)
		case "00000000-0000-0000-0000-000000000043":
			// Settings stored as toolkit_config, and no selection: every tool
			// the catalogue offers.
			_, _ = io.WriteString(w, `{"id":"00000000-0000-0000-0000-000000000043","type":"wikis_query","settings":{},"toolkit_config":{"wikis_toolkit":"00000000-0000-0000-0000-000000000011"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	r.Get("/api/v2/elitea_core/toolkits/prompt_lib/{projectID}", projectSeven(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"wikis_query":{"properties":{"selected_tools":{"items":{"enum":["ask","deep_research","search_code"]},
			"args_schemas":{"ask":{"type":"object","description":"Ask the wiki","properties":{"question":{"type":"string"}}},
			"deep_research":{"type":"object","description":"Research"},"search_code":{"type":"object","description":"Search code"}}}}}}`)
	}))
	r.Post("/api/v2/deepwiki/tools/{project_id}/{toolkit_name}/{tool_name}/invoke", projectSeven(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.invokes = append(f.invokes, r.URL.Path+" "+string(body))
		refusal := f.invokeErr
		f.mu.Unlock()
		if refusal != 0 {
			w.WriteHeader(refusal)
			_, _ = io.WriteString(w, `{"error":"missing models.applications.deepwiki.generate"}`)
			return
		}
		_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Running"}`)
	}))
	r.Get(wikiInvocation, projectSeven(func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.polls++
		if f.polls == 1 {
			select {
			case f.started <- struct{}{}:
			default:
			}
		}
		if f.pollFail != 0 && f.polls > 1 {
			w.WriteHeader(f.pollFail)
			return
		}
		if f.pollsLeft < 0 || f.polls <= f.pollsLeft {
			_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Running"}`)
			return
		}
		if f.polls <= f.pollsLeft+f.emptyFirst {
			_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Completed","result":""}`)
			return
		}
		_, _ = io.WriteString(w, f.terminal)
	}))
	r.Delete(wikiInvocation, projectSeven(func(w http.ResponseWriter, r *http.Request) {
		f.deleted <- chi.URLParam(r, "invocation_id")
		_, _ = io.WriteString(w, `{"invocation_id":"inv-1","status":"Stopped"}`)
	}))
	return r
}

func startProviders(t *testing.T, pki *grpcauthtest.PKI, handler http.Handler) runtimev1.InternalToolServiceClient {
	t.Helper()
	service, err := internaltoolgrpc.NewServer(handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	service.WithProviderFacades(internaltoolgrpc.ProviderFacade{
		InvokePath: wikiInvoke, InvocationPath: wikiInvocation, Types: []string{"wikis_query"},
		ReadOnlyTools: map[string][]string{"wikis_query": {"ask"}},
	})
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + workerName})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(), TLS: pki.ServerTLS(t), Policy: runtimegrpc.DefaultPlatformGRPCPolicy(),
	}, service.PlatformService(clients))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return client(t, listener.Addr().String(), pki.ClientTLS(t, workerName))
}

func providerFrames(stream grpc.ServerStreamingClient[runtimev1.ProviderToolInvokeFrameV1]) ([]string, *runtimev1.ProviderToolResultV1, error) {
	var stages []string
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stages, nil, errors.New("the stream ended without a result")
		}
		if err != nil {
			return stages, nil, err
		}
		if progress := frame.GetProgress(); progress != nil {
			stages = append(stages, progress.GetStage())
			continue
		}
		return stages, frame.GetResult(), nil
	}
}

func TestListProviderToolsReadsTheCallersCatalogueAndSelection(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	tools := startProviders(t, pki, fake.handler())
	ctx := bearer(context.Background(), token7)

	listed, err := tools.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.GetTools() {
		names = append(names, tool.GetName())
	}
	// deep_research is in the catalogue but not in the toolkit's selection.
	if listed.GetToolkitType() != "wikis_query" || strings.Join(names, ",") != "ask,search_code" {
		t.Fatalf("listed %s %v", listed.GetToolkitType(), names)
	}
	// Only the tools the facade names read-only are marked so.
	if !listed.GetTools()[0].GetReadOnly() || listed.GetTools()[1].GetReadOnly() {
		t.Errorf("read_only ask=%v search_code=%v", listed.GetTools()[0].GetReadOnly(), listed.GetTools()[1].GetReadOnly())
	}
	if listed.GetTools()[0].GetDescription() != "Ask the wiki" ||
		!strings.Contains(string(listed.GetTools()[0].GetInputSchemaJson()), `"question"`) {
		t.Errorf("ask %v", listed.GetTools()[0])
	}

	// A toolkit that no facade serves to agents is refused.
	_, err = tools.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000042"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("github toolkit: %v", err)
	}
	// Another project's toolkit: the toolkit route refuses the caller.
	_, err = tools.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000008", ToolkitId: "00000000-0000-0000-0000-000000000041"})
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("project 8: %v", err)
	}
	// No caller identity: the route's own authentication answers.
	_, err = tools.ListProviderTools(context.Background(), &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041"})
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("no bearer: %v", err)
	}
}

func TestInvokeProviderToolRunsAsTheCallerInTheConversationProject(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(5 * time.Millisecond)
	defer restorePoll()
	restoreKeepalive := internaltoolgrpc.SetKeepaliveInterval(time.Millisecond)
	defer restoreKeepalive()
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	tools := startProviders(t, pki, fake.handler())

	stream, err := tools.InvokeProviderTool(bearer(context.Background(), token7), &runtimev1.ProviderToolInvokeRequestV1{
		ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask", ToolParamsJson: []byte(`{"question":"how to set up?"}`), RequestId: "call-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	stages, result, err := providerFrames(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) == 0 || stages[0] != internaltoolgrpc.StageAdmitted {
		t.Errorf("stages %v", stages)
	}
	if !result.GetOk() || !strings.Contains(result.GetResult(), "<wiki_page: overview#setup>") ||
		result.GetToolkitId() != "00000000-0000-0000-0000-000000000041" || result.GetToolkitType() != "wikis_query" || result.GetInvocationId() != "inv-1" {
		t.Errorf("result %v", result)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	// Every hop carried the caller's own bearer: no service identity.
	for _, seen := range fake.bearers {
		if seen != "Bearer "+token7 {
			t.Errorf("a hop carried %q", seen)
		}
	}
	if len(fake.invokes) != 1 {
		t.Fatalf("invokes %v", fake.invokes)
	}
	path, body, _ := strings.Cut(fake.invokes[0], " ")
	// The conversation's project is the URL's: the facade mints the callback
	// grant (and so bills model spend) for it.
	if path != "/api/v2/deepwiki/tools/00000000-0000-0000-0000-000000000007/wikis_query/ask/invoke" {
		t.Errorf("invoke path %s", path)
	}
	var envelope struct {
		Configuration struct {
			ApplicationID string         `json:"application_id"`
			Parameters    map[string]any `json:"parameters"`
		} `json:"configuration"`
		Parameters map[string]any `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Configuration.ApplicationID != "00000000-0000-0000-0000-000000000041" || envelope.Configuration.Parameters["wikis_toolkit"] != "00000000-0000-0000-0000-000000000009" ||
		envelope.Parameters["question"] != "how to set up?" {
		t.Errorf("envelope %s", body)
	}
}

func TestInvokeProviderToolRefusals(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	tools := startProviders(t, pki, fake.handler())
	ctx := bearer(context.Background(), token7)
	call := func(request *runtimev1.ProviderToolInvokeRequestV1) (*runtimev1.ProviderToolResultV1, metadata.MD, error) {
		var trailer metadata.MD
		stream, err := tools.InvokeProviderTool(ctx, request, grpc.Trailer(&trailer))
		if err != nil {
			return nil, trailer, err
		}
		_, result, err := providerFrames(stream)
		return result, trailer, err
	}

	// A tool the toolkit's selection does not admit.
	if _, _, err := call(&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "deep_research"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("unselected tool: %v", err)
	}
	// A tool the caller's catalogue does not offer, on a toolkit whose
	// empty selection admits everything.
	if _, _, err := call(&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043", ToolName: "drop_wiki"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("tool outside the catalogue: %v", err)
	}
	// Another project: refused before anything is invoked.
	if _, _, err := call(&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000008", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("project 8: %v", err)
	}
	if _, _, err := call(&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask", ToolParamsJson: []byte(`[1]`)}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("array params: %v", err)
	}
	// The facade's permission refusal reaches the caller with its body.
	fake.mu.Lock()
	fake.invokeErr = http.StatusForbidden
	fake.mu.Unlock()
	_, trailer, err := call(&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("facade refusal: %v", err)
	}
	values := trailer.Get(internaltoolgrpc.RefusalTrailer)
	if len(values) != 1 {
		t.Fatalf("trailer %v", trailer)
	}
	var refusal runtimev1.InternalToolRefusalV1
	if err := proto.Unmarshal([]byte(values[0]), &refusal); err != nil || refusal.GetHttpStatus() != http.StatusForbidden ||
		!strings.Contains(string(refusal.GetBody()), "deepwiki.generate") {
		t.Errorf("refusal %v %v", &refusal, err)
	}
	fake.mu.Lock()
	invoked := len(fake.invokes)
	fake.mu.Unlock()
	if invoked != 1 {
		t.Errorf("the refused calls reached the facade %d times, want 1", invoked)
	}
}

func TestInvokeProviderToolEndsOnAFailedOrEmptyInvocation(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(time.Millisecond)
	defer restorePoll()
	pki := grpcauthtest.NewPKI(t)
	for _, test := range []struct{ terminal, want string }{
		{`{"invocation_id":"inv-1","status":"Error","message":"wiki not generated"}`, "wiki not generated"},
		{`{"invocation_id":"inv-1","status":"Completed","result":""}`, ""},
	} {
		fake := newFakeProvider()
		fake.terminal = test.terminal
		tools := startProviders(t, pki, fake.handler())
		stream, err := tools.InvokeProviderTool(bearer(context.Background(), token7),
			&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"})
		if err != nil {
			t.Fatal(err)
		}
		_, result, err := providerFrames(stream)
		if err != nil {
			t.Fatal(err)
		}
		if result.GetOk() != (test.want == "") || result.GetResult() != test.want {
			t.Errorf("%s: %v", test.terminal, result)
		}
	}
}

func TestCancellingTheCallCancelsTheProviderInvocation(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(5 * time.Millisecond)
	defer restorePoll()
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	fake.pollsLeft = -1 // runs for ever
	tools := startProviders(t, pki, fake.handler())

	ctx, cancel := context.WithCancel(bearer(context.Background(), token7))
	defer cancel()
	stream, err := tools.InvokeProviderTool(ctx, &runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil { // admitted
		t.Fatal(err)
	}
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the invocation was never polled")
	}
	cancel()
	select {
	case invocation := <-fake.deleted:
		if invocation != "inv-1" {
			t.Errorf("cancelled %q", invocation)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the provider invocation was not cancelled")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if last := fake.bearers[len(fake.bearers)-1]; last != "Bearer "+token7 {
		t.Errorf("the cancel carried %q, want the caller's bearer", last)
	}
}

func TestInvokeProviderToolReadsSettingsFromToolkitConfig(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(time.Millisecond)
	defer restorePoll()
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	tools := startProviders(t, pki, fake.handler())
	stream, err := tools.InvokeProviderTool(bearer(context.Background(), token7),
		&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043", ToolName: "deep_research"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := providerFrames(stream); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.invokes) != 1 || !strings.Contains(fake.invokes[0], `"wikis_toolkit":"00000000-0000-0000-0000-000000000011"`) {
		t.Errorf("invokes %v", fake.invokes)
	}
}

func TestAnEmptyCompletedResultIsPolledAgainBeforeItEnds(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(time.Millisecond)
	defer restorePoll()
	pki := grpcauthtest.NewPKI(t)
	fake := newFakeProvider()
	fake.emptyFirst = 2
	tools := startProviders(t, pki, fake.handler())
	stream, err := tools.InvokeProviderTool(bearer(context.Background(), token7),
		&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	_, result, err := providerFrames(stream)
	if err != nil {
		t.Fatal(err)
	}
	if !result.GetOk() || !strings.Contains(result.GetResult(), "overview#setup") {
		t.Errorf("result %v", result)
	}
}

func TestEveryWayTheBridgeStopsWaitingCancelsTheInvocation(t *testing.T) {
	restorePoll := internaltoolgrpc.SetProviderPollInterval(time.Millisecond)
	defer restorePoll()
	pki := grpcauthtest.NewPKI(t)
	for _, test := range []struct {
		name string
		set  func(*fakeProvider) (restore func())
		// deadline is whether the call must answer DeadlineExceeded.
		deadline bool
	}{
		{"a failed poll", func(f *fakeProvider) func() {
			f.pollsLeft, f.pollFail = -1, http.StatusBadGateway
			return func() {}
		}, false},
		{"the deadline", func(f *fakeProvider) func() {
			f.pollsLeft = -1
			return internaltoolgrpc.SetProviderMaxWait(20 * time.Millisecond)
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeProvider()
			restore := test.set(fake)
			defer restore()
			tools := startProviders(t, pki, fake.handler())
			stream, err := tools.InvokeProviderTool(bearer(context.Background(), token7),
				&runtimev1.ProviderToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000041", ToolName: "ask"})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := providerFrames(stream); status.Code(err) == codes.OK {
				t.Fatal("the call ended without an error")
			} else if test.deadline && status.Code(err) != codes.DeadlineExceeded {
				t.Errorf("code %v", err)
			}
			select {
			case invocation := <-fake.deleted:
				if invocation != "inv-1" {
					t.Errorf("cancelled %q", invocation)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the provider invocation was not cancelled")
			}
		})
	}
}

package internaltoolgrpc_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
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
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

const (
	workerName = "elitea-worker"
	otherName  = "elitea-intruder"
	token7     = "actor-token-of-project-7"
)

// fakePlatform stands in for the public handler's MCP endpoint and the
// toolkit test_tool route: a bearer of project 7 only, the endpoint's JSON
// and event-stream answers, and the route's synchronous JSON.
type fakePlatform struct {
	mu       sync.Mutex
	bodies   []string
	scopes   []string
	started  chan struct{}
	canceled chan struct{}
}

func newFake() *fakePlatform {
	return &fakePlatform{started: make(chan struct{}, 1), canceled: make(chan struct{}, 1)}
}

func (f *fakePlatform) handler() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token7 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"authentication required"}`)
				return
			}
			if chi.URLParam(r, "projectID") != "" && chi.URLParam(r, "projectID") != "00000000-0000-0000-0000-000000000007" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	project := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if chi.URLParam(r, "projectID") != "00000000-0000-0000-0000-000000000007" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"ok":false,"error":"no access to this project"}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.bodies = append(f.bodies, string(body))
			f.scopes = append(f.scopes, chi.URLParam(r, "*"))
			f.mu.Unlock()
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			next(w, r)
		}
	}
	r.Post("/app/{projectID}/mcp/*", project(f.mcp))
	r.Post("/api/v2/elitea_core/test_tool/prompt_lib/{projectID}/{toolID}", project(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ok":true,"result":"rows of toolkit %s","truncated":false}`, chi.URLParam(r, "toolID"))
	}))
	r.Post("/api/v2/elitea_core/orchestrator/capabilities/{projectID}/admit_launch", project(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ClaimID        string `json:"claim_id"`
			FenceToken     []byte `json:"fence_token"`
			ParentLaunchID string `json:"parent_launch_id"`
			CallID         string `json:"call_id"`
			BatchEventID   string `json:"batch_event_id"`
			Ordinal        uint32 `json:"ordinal"`
			ArgumentsSHA   string `json:"arguments_sha256"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if body.ClaimID != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"admitted":                 true,
				"application_id":           "00000000-0000-0000-0000-000000000010",
				"version_id":               "00000000-0000-0000-0000-000000000002",
				"kind":                     "agent",
				"name":                     "DeployBot",
				"frozen_application_json":  map[string]any{"tools": []any{}},
				"grant_json":               nil,
				"required_toolkit_types":   []string{},
				"required_data_classes":    []string{},
				"launch_id":                strings.Repeat("a", 64),
				"launch_digest_sha256":     strings.Repeat("b", 64),
				"definition_sha256":        strings.Repeat("c", 64),
				"admitted_depth":           2,
				"durable_thread_supported": true,
			})
			return
		}
		_, _ = io.WriteString(w, `{"admitted":true,"application_id":"00000000-0000-0000-0000-000000000010","version_id":"00000000-0000-0000-0000-000000000002","kind":"agent","name":"DeployBot","frozen_application_json":{"tools":[]},"grant_json":null,"required_toolkit_types":[],"required_data_classes":[]}`)
	}))
	return r
}

func (f *fakePlatform) mcp(w http.ResponseWriter, r *http.Request) {
	var message struct {
		Method string `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&message)
	writeJSON := func(body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
	switch {
	case message.Method == "tools/list":
		writeJSON(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"list_agents","inputSchema":{"type":"object"}}]}}`)
	case message.Params.Name == "quick":
		writeJSON(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":%q}],"isError":false}}`, string(message.Params.Arguments)))
	case message.Params.Name == "unknown":
		writeJSON(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"unknown tool"}}`)
	case message.Params.Name == "run" && strings.Contains(r.Header.Get("Accept"), "text/event-stream"):
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "id: cursor-1\ndata:\nretry: 1000\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(w, "id: cursor-2\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n")
	case message.Params.Name == "hang":
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "id: cursor-1\ndata:\nretry: 1000\n\n")
		w.(http.Flusher).Flush()
		f.started <- struct{}{}
		<-r.Context().Done()
		f.canceled <- struct{}{}
	default:
		writeJSON(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method not found"}}`)
	}
}

func start(t *testing.T, pki *grpcauthtest.PKI, handler http.Handler) string {
	t.Helper()
	return startConfigured(t, pki, handler, nil)
}

// startConfigured is start with a hook to configure the service before it
// serves (the skill file, admit-launch and provider handlers).
func startConfigured(t *testing.T, pki *grpcauthtest.PKI, handler http.Handler, configure func(*internaltoolgrpc.Server)) string {
	t.Helper()
	service, err := internaltoolgrpc.NewServer(handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	if configure != nil {
		configure(service)
	}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + workerName})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(),
		TLS:     pki.ServerTLS(t),
		Policy:  runtimegrpc.DefaultPlatformGRPCPolicy(),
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
	return listener.Addr().String()
}

func client(t *testing.T, address string, tlsConfig *tls.Config) runtimev1.InternalToolServiceClient {
	t.Helper()
	connection, err := grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return runtimev1.NewInternalToolServiceClient(connection)
}

func bearer(ctx context.Context, token string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
}

var scope = &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "applications"}

// frames reads a CallTool stream: the progress stages, then the final frame.
func frames(stream grpc.ServerStreamingClient[runtimev1.InternalToolCallFrameV1]) ([]string, *runtimev1.InternalToolCallFrameV1, error) {
	var stages []string
	var last *runtimev1.InternalToolCallFrameV1
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return stages, last, nil
		}
		if err != nil {
			return stages, last, err
		}
		if progress := frame.GetProgress(); progress != nil {
			if last != nil {
				return stages, last, errors.New("progress after the result")
			}
			stages = append(stages, progress.GetStage())
			continue
		}
		if last != nil {
			return stages, last, errors.New("two final frames")
		}
		last = frame
	}
}

func TestListAndCallTools(t *testing.T) {
	restore := internaltoolgrpc.SetKeepaliveInterval(10 * time.Millisecond)
	defer restore()
	pki := grpcauthtest.NewPKI(t)
	fake := newFake()
	tools := client(t, start(t, pki, fake.handler()), pki.ClientTLS(t, workerName))
	ctx := bearer(context.Background(), token7)

	listed, err := tools.ListTools(ctx, &runtimev1.InternalToolListRequestV1{Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(listed.GetResultJson()), `"list_agents"`) {
		t.Errorf("listing %s", listed.GetResultJson())
	}

	quick, err := tools.CallTool(ctx, &runtimev1.InternalToolCallRequestV1{Scope: scope, Name: "quick", ArgumentsJson: []byte(`{"a":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	stages, final, err := frames(quick)
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) != 0 || !strings.Contains(string(final.GetResultJson()), `{\"a\":1}`) {
		t.Errorf("quick: stages %v, final %v", stages, final)
	}

	// A run: the stream is primed (admitted), keeps reporting, then answers.
	run, err := tools.CallTool(ctx, &runtimev1.InternalToolCallRequestV1{Scope: scope, Name: "run"})
	if err != nil {
		t.Fatal(err)
	}
	stages, final, err = frames(run)
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) < 2 || stages[0] != internaltoolgrpc.StageAdmitted || stages[1] != internaltoolgrpc.StageRunning {
		t.Errorf("run stages %v", stages)
	}
	if !strings.Contains(string(final.GetResultJson()), `"done"`) {
		t.Errorf("run final %v", final)
	}

	unknown, err := tools.CallTool(ctx, &runtimev1.InternalToolCallRequestV1{Scope: scope, Name: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	_, final, err = frames(unknown)
	if err != nil || final.GetError().GetCode() != -32602 {
		t.Errorf("a JSON-RPC error is in band: %v, %v", final, err)
	}

	fake.mu.Lock()
	scopes := append([]string(nil), fake.scopes...)
	fake.mu.Unlock()
	for _, seen := range scopes {
		if seen != "applications" {
			t.Errorf("the endpoint saw scope %q", seen)
		}
	}
}

func TestInvokeToolkitStreamsProgressThenTheAnswer(t *testing.T) {
	restore := internaltoolgrpc.SetKeepaliveInterval(5 * time.Millisecond)
	defer restore()
	pki := grpcauthtest.NewPKI(t)
	fake := newFake()
	tools := client(t, start(t, pki, fake.handler()), pki.ClientTLS(t, workerName))

	stream, err := tools.InvokeToolkit(bearer(context.Background(), token7), &runtimev1.InternalToolInvokeRequestV1{
		ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000042", ToolName: "read_file", ToolParamsJson: []byte(`{"path":"a.go"}`), RequestId: "investigate-42-read_file",
	})
	if err != nil {
		t.Fatal(err)
	}
	var stages []string
	var result []byte
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if progress := frame.GetProgress(); progress != nil {
			stages = append(stages, progress.GetStage())
			continue
		}
		result = frame.GetResultJson()
	}
	if len(stages) == 0 || stages[0] != internaltoolgrpc.StageAdmitted {
		t.Errorf("stages %v", stages)
	}
	if string(result) != `{"ok":true,"result":"rows of toolkit 00000000-0000-0000-0000-000000000042","truncated":false}` {
		t.Errorf("result %s", result)
	}
	fake.mu.Lock()
	body := fake.bodies[len(fake.bodies)-1]
	fake.mu.Unlock()
	var sent map[string]any
	_ = json.Unmarshal([]byte(body), &sent)
	if len(sent) != 4 || sent["tool_name"] != "read_file" || sent["toolkit_config"].(map[string]any)["toolkit_id"] != "00000000-0000-0000-0000-000000000042" {
		t.Errorf("the route got %s", body)
	}
}

func TestRefusals(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	fake := newFake()
	address := start(t, pki, fake.handler())

	t.Run("wrong identity", func(t *testing.T) {
		tools := client(t, address, pki.ClientTLS(t, otherName))
		_, err := tools.ListTools(bearer(context.Background(), token7), &runtimev1.InternalToolListRequestV1{Scope: scope})
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("an unlisted workload: %v", err)
		}
	})
	t.Run("no certificate", func(t *testing.T) {
		tools := client(t, address, pki.AnonymousTLS())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := tools.ListTools(bearer(ctx, token7), &runtimev1.InternalToolListRequestV1{Scope: scope})
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("no client certificate: %v", err)
		}
	})
	t.Run("bad token", func(t *testing.T) {
		tools := client(t, address, pki.ClientTLS(t, workerName))
		var trailer metadata.MD
		_, err := tools.ListTools(bearer(context.Background(), "forged"), &runtimev1.InternalToolListRequestV1{Scope: scope}, grpc.Trailer(&trailer))
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("a bad bearer: %v", err)
		}
		values := trailer.Get(internaltoolgrpc.RefusalTrailer)
		refusal := &runtimev1.InternalToolRefusalV1{}
		if len(values) != 1 || proto.Unmarshal([]byte(values[0]), refusal) != nil || refusal.GetHttpStatus() != http.StatusUnauthorized {
			t.Fatalf("refusal trailer %v", values)
		}
	})
	t.Run("cross-project toolkit", func(t *testing.T) {
		tools := client(t, address, pki.ClientTLS(t, workerName))
		stream, err := tools.InvokeToolkit(bearer(context.Background(), token7), &runtimev1.InternalToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000008", ToolkitId: "00000000-0000-0000-0000-000000000042", ToolName: "read_file"})
		if err != nil {
			t.Fatal(err)
		}
		for {
			_, err = stream.Recv()
			if err != nil {
				break
			}
		}
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("project 7's bearer invoked project 8's toolkit: %v", err)
		}
		values := stream.Trailer().Get(internaltoolgrpc.RefusalTrailer)
		refusal := &runtimev1.InternalToolRefusalV1{}
		if len(values) != 1 || proto.Unmarshal([]byte(values[0]), refusal) != nil || !strings.Contains(string(refusal.GetBody()), "no access") {
			t.Fatalf("refusal trailer %v", values)
		}
	})
	t.Run("a scope that would change the route", func(t *testing.T) {
		tools := client(t, address, pki.ClientTLS(t, workerName))
		for _, bad := range []string{"../../api/v2/x", "a//b", "a?b"} {
			_, err := tools.ListTools(bearer(context.Background(), token7), &runtimev1.InternalToolListRequestV1{Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: bad}})
			if status.Code(err) != codes.InvalidArgument {
				t.Errorf("scope %q: %v", bad, err)
			}
		}
	})
}

func TestCancellingCallToolCancelsTheHandler(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	fake := newFake()
	tools := client(t, start(t, pki, fake.handler()), pki.ClientTLS(t, workerName))
	ctx, cancel := context.WithCancel(bearer(context.Background(), token7))
	defer cancel()
	stream, err := tools.CallTool(ctx, &runtimev1.InternalToolCallRequestV1{Scope: scope, Name: "hang"})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := stream.Recv()
	if err != nil || frame.GetProgress().GetStage() != internaltoolgrpc.StageAdmitted {
		t.Fatalf("first frame %v, %v", frame, err)
	}
	<-fake.started
	cancel()
	select {
	case <-fake.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the call did not cancel the handler")
	}
}

func TestAdmitDelegatedLaunchNormalizesNullJSONPayloads(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	fake := newFake()
	handler := fake.handler()
	service, err := internaltoolgrpc.NewServer(handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	service.WithAdmitLaunchHandler(handler)
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + workerName})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(),
		TLS:     pki.ServerTLS(t),
		Policy:  runtimegrpc.DefaultPlatformGRPCPolicy(),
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
	tools := client(t, listener.Addr().String(), pki.ClientTLS(t, workerName))
	resp, err := tools.AdmitDelegatedLaunch(bearer(context.Background(), token7), &runtimev1.AdmitDelegatedLaunchRequestV1{
		ProjectId: "00000000-0000-0000-0000-000000000007",
		Kind:      "agent",
		Id:        "00000000-0000-0000-0000-000000000010",
	})
	if err != nil {
		t.Fatalf("AdmitDelegatedLaunch returned error: %v", err)
	}
	if !resp.GetAdmitted() {
		t.Fatalf("expected admitted=true, got %+v", resp)
	}
	if len(resp.GetGrantJson()) != 0 {
		t.Fatalf("expected empty GrantJson for JSON null payload, got %q", string(resp.GetGrantJson()))
	}
	if string(resp.GetFrozenApplicationJson()) != `{"tools":[]}` {
		t.Fatalf("unexpected FrozenApplicationJson: %q", string(resp.GetFrozenApplicationJson()))
	}
	if resp.GetLaunchId() != "" || resp.GetAdmittedDepth() != 0 {
		t.Fatalf("legacy call unexpectedly returned receipt metadata: %+v", resp)
	}

	receiptResp, err := tools.AdmitDelegatedLaunch(bearer(context.Background(), token7), &runtimev1.AdmitDelegatedLaunchRequestV1{
		ProjectId:       "00000000-0000-0000-0000-000000000007",
		Kind:            "agent",
		Id:              "00000000-0000-0000-0000-000000000010",
		ClaimId:         "claim-1",
		FenceToken:      []byte(strings.Repeat("x", 32)),
		ParentLaunchId:  strings.Repeat("d", 64),
		CallId:          "call-1",
		BatchEventId:    "batch-1",
		Ordinal:         1,
		ArgumentsSha256: strings.Repeat("e", 64),

		DiscoveryFloorSupported: proto.Bool(true),
	})
	if err != nil {
		t.Fatalf("AdmitDelegatedLaunch receipt call returned error: %v", err)
	}
	if receiptResp.GetLaunchId() != strings.Repeat("a", 64) ||
		receiptResp.GetLaunchDigestSha256() != strings.Repeat("b", 64) ||
		receiptResp.GetDefinitionSha256() != strings.Repeat("c", 64) ||
		receiptResp.GetAdmittedDepth() != 2 ||
		!receiptResp.GetDurableThreadSupported() {
		t.Fatalf("unexpected receipt bridge response: %+v", receiptResp)
	}
	// What the worker says about the discovery floor reaches the admission,
	// and a worker that says nothing adds nothing.
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.bodies) != 2 || strings.Contains(fake.bodies[0], "discovery_floor_supported") ||
		!strings.Contains(fake.bodies[1], `"discovery_floor_supported":true`) {
		t.Fatalf("admission bodies = %q", fake.bodies)
	}
}

// #4391: a handler that breaks (a panic) is an action that failed, not an
// outage. Every RPC that serves a handler in process answers it Internal, so
// the worker does not report the service as unavailable, and the panic text
// does not travel. A run whose stream ends without its answer is the same: the
// service answered and the call may have run.
func TestAHandlerThatBreaksIsInternalNotUnavailable(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	broken := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret internal detail") })
	address := startConfigured(t, pki, broken, func(service *internaltoolgrpc.Server) {
		service.WithSkillFileHandler(broken)
		service.WithAdmitLaunchHandler(broken)
		service.WithProviderFacades(internaltoolgrpc.ProviderFacade{
			InvokePath: "/p/invoke", InvocationPath: "/p/invocation", Types: []string{"wikis_query"},
		})
	})
	tools := client(t, address, pki.ClientTLS(t, workerName))
	ctx := bearer(context.Background(), token7)
	manifest := strings.Repeat("a", 64)
	drain := func(stream interface {
		Recv() (*runtimev1.InternalToolCallFrameV1, error)
	}, err error) error {
		for err == nil {
			_, err = stream.Recv()
		}
		return err
	}
	for name, call := range map[string]func() error{
		"ListTools": func() error {
			_, err := tools.ListTools(ctx, &runtimev1.InternalToolListRequestV1{Scope: scope})
			return err
		},
		"CallTool": func() error {
			stream, err := tools.CallTool(ctx, &runtimev1.InternalToolCallRequestV1{Scope: scope, Name: "builder_apply"})
			if err != nil {
				return err
			}
			return drain(stream, nil)
		},
		"InvokeToolkit": func() error {
			stream, err := tools.InvokeToolkit(ctx, &runtimev1.InternalToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000042", ToolName: "read_file"})
			if err != nil {
				return err
			}
			for {
				if _, err = stream.Recv(); err != nil {
					return err
				}
			}
		},
		"SearchCapabilities": func() error {
			_, err := tools.SearchCapabilities(ctx, &runtimev1.SearchCapabilitiesRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007"})
			return err
		},
		"DescribeCapability": func() error {
			_, err := tools.DescribeCapability(ctx, &runtimev1.DescribeCapabilityRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", Kind: "agent", Id: "00000000-0000-0000-0000-000000000001"})
			return err
		},
		"AdmitDelegatedLaunch": func() error {
			_, err := tools.AdmitDelegatedLaunch(ctx, &runtimev1.AdmitDelegatedLaunchRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", Kind: "agent", Id: "00000000-0000-0000-0000-000000000001"})
			return err
		},
		"ReadSkillFile": func() error {
			_, err := tools.ReadSkillFile(ctx, &runtimev1.ReadSkillFileRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", SkillId: "00000000-0000-0000-0000-000000000001", SkillVersionId: "00000000-0000-0000-0000-000000000001", ManifestSha256: manifest, Path: "references/guide.md", MaxBytes: 10})
			return err
		},
		"ListProviderTools": func() error {
			_, err := tools.ListProviderTools(ctx, &runtimev1.ProviderToolListRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000043"})
			return err
		},
	} {
		err := call()
		if status.Code(err) != codes.Internal {
			t.Errorf("%s: a panicking handler: %v", name, err)
		} else if strings.Contains(err.Error(), "secret internal detail") {
			t.Errorf("%s: the panic text travelled: %v", name, err)
		}
	}
}

package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// blockingHTTPSource holds every admission until released, so the action
// keeps its pool slot the way a 30 s remote call would.
type blockingHTTPSource struct {
	entered chan struct{}
	release chan struct{}
}

func (s *blockingHTTPSource) ReadHTTPActionInput(ctx context.Context, _ ContentClaim) (HTTPActionInput, error) {
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return HTTPActionInput{}, errors.New("released")
}

type nopHTTPDeps struct{}

func (nopHTTPDeps) Rule(context.Context, objectids.ProjectID, string) (app.Rule, error) {
	return app.Rule{}, app.ErrUnauthorized
}
func (nopHTTPDeps) Lookup(context.Context, app.Admission, app.Invocation) (app.Receipt, bool, error) {
	return app.Receipt{}, false, nil
}
func (nopHTTPDeps) Begin(context.Context, app.Admission, app.Invocation, app.Intent) (app.Receipt, bool, error) {
	return app.Receipt{}, false, app.ErrUnauthorized
}
func (nopHTTPDeps) Commit(context.Context, app.Admission, app.Receipt) error { return nil }
func (nopHTTPDeps) Resolve(context.Context, app.Admission, objectids.ConfigurationID) (app.Credential, error) {
	return app.Credential{}, app.ErrUnauthorized
}

func newPoolServer(t *testing.T, source HTTPActionSource) *ContentServer {
	t.Helper()
	data := []byte{0x0a, 0x00}
	digest := sha256.Sum256(data)
	server, err := NewContentServer(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			return ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000042", ActorID: "00000000-0000-0000-0000-000000000017", InputBundleID: "bundle-1", CapabilityID: executiondomain.AgentApplicationCapability, SemanticRole: executiondomain.AgentExecutionRequestRole, ExpectedMediaType: executiondomain.AgentExecutionInputMediaType, ExpectedDigest: digest, ExpectedLength: int64(len(data))}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}),
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := NewRuntimeHTTPActionService(source, nopHTTPDeps{}, nopHTTPDeps{}, nopHTTPDeps{}, nil, http.DefaultTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	return server.WithRuntimeHTTPActions(actions)
}

func validHTTPInvocationBody() []byte {
	inputs := []byte(`{"path":{"item":"i"}}`)
	binding := strings.Repeat("d", 64)
	inv := app.Invocation{SchemaVersion: app.Schema, NodeID: "fetch", ThreadID: "graph", BindingDigest: binding, InputsB64: base64.StdEncoding.EncodeToString(inputs), InputsDigest: app.Digest(inputs)}
	inv.ActivationID = app.VisitID(inv.ThreadID, inv.NodeID, 0, app.BindingBytes(binding))
	return []byte(`{"schema_version":"` + inv.SchemaVersion + `","node_id":"fetch","thread_id":"graph","step":0,"attempt":0,"activation_id":"` + inv.ActivationID + `","binding_digest":"` + binding + `","inputs_b64":"` + inv.InputsB64 + `","inputs_digest":"` + inv.InputsDigest + `"}`)
}

func callAction(server *ContentServer, execution string, body []byte) error {
	_, err := server.ExecuteHTTPAction(validContentContext(), &runtimev1.ExecuteHTTPActionRequestV1{
		Scope:          contentScope(execution, 1),
		InvocationJson: body,
	})
	return err
}

// Pool boundaries (D5): 8 in flight per execution, the 9th Unavailable;
// 32 in flight per replica, the 33rd Unavailable.
func TestHTTPActionPoolBoundaries(t *testing.T) {
	source := &blockingHTTPSource{entered: make(chan struct{}, 64), release: make(chan struct{})}
	server := newPoolServer(t, source)
	var wg sync.WaitGroup
	start := func(execution string) {
		wg.Add(1)
		go func() { defer wg.Done(); _ = callAction(server, execution, validHTTPInvocationBody()) }()
		<-source.entered
	}
	for range MaxHTTPActionsPerExecution {
		start("exec-a")
	}
	if err := callAction(server, "exec-a", validHTTPInvocationBody()); grpcstatus.Code(err) != codes.Unavailable {
		t.Fatalf("9th in one execution: %v", err)
	}
	for _, execution := range []string{"exec-b", "exec-c", "exec-d"} {
		for range MaxHTTPActionsPerExecution {
			start(execution)
		}
	}
	if err := callAction(server, "exec-e", validHTTPInvocationBody()); grpcstatus.Code(err) != codes.Unavailable {
		t.Fatalf("33rd on the replica: %v", err)
	}
	close(source.release)
	wg.Wait()
	// Slots are returned: a new action is admitted (and refused by authority, not capacity).
	source.release = make(chan struct{})
	close(source.release)
	go func() { <-source.entered }()
	if err := callAction(server, "exec-a", validHTTPInvocationBody()); grpcstatus.Code(err) == codes.Unavailable {
		t.Fatalf("slots leaked: %v", err)
	}
}

// Budget: 16 concurrent long HTTP actions hold none of the shared content
// slots; token/version/input reads keep their latency (≤ 50 ms p95 added).
func TestHTTPActionPoolIsolationFromContentReads(t *testing.T) {
	source := &blockingHTTPSource{entered: make(chan struct{}, 64), release: make(chan struct{})}
	server := newPoolServer(t, source)
	measure := func() time.Duration {
		durations := make([]time.Duration, 0, 200)
		for range 200 {
			started := time.Now()
			_, _, err := collectInput(server, validContentContext(), validInputRequest())
			durations = append(durations, time.Since(started))
			if err != nil {
				t.Fatalf("content read refused while HTTP actions run: %v", err)
			}
		}
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		return durations[190]
	}
	baseline := measure()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = callAction(server, "exec-"+strconv.Itoa(i%4), validHTTPInvocationBody()) }()
		<-source.entered
	}
	loaded := measure()
	close(source.release)
	wg.Wait()
	t.Logf("content read p95: baseline %s, with 16 HTTP actions in flight %s", baseline, loaded)
	if loaded-baseline > 50*time.Millisecond {
		t.Fatalf("HTTP actions added %s to content reads", loaded-baseline)
	}
}

type failingHTTPSource struct{ err error }

func (s failingHTTPSource) ReadHTTPActionInput(context.Context, ContentClaim) (HTTPActionInput, error) {
	return HTTPActionInput{}, s.err
}

func TestHTTPActionRouteStatusMapping(t *testing.T) {
	server := newPoolServer(t, failingHTTPSource{err: errors.New("no claim")})
	for name, tc := range map[string]struct {
		body []byte
		want codes.Code
	}{
		"unknown field":       {[]byte(strings.Replace(string(validHTTPInvocationBody()), `"attempt":0`, `"attempt":0,"url":"https://x"`, 1)), codes.InvalidArgument},
		"missing attempt":     {[]byte(strings.Replace(string(validHTTPInvocationBody()), `"attempt":0,`, ``, 1)), codes.InvalidArgument},
		"over invocation cap": {append(validHTTPInvocationBody(), bytes.Repeat([]byte(" "), app.MaxInvocation)...), codes.ResourceExhausted},
		"claim refused":       {validHTTPInvocationBody(), codes.PermissionDenied},
	} {
		t.Run(name, func(t *testing.T) {
			err := callAction(server, "exec", tc.body)
			if got := grpcstatus.Code(err); got != tc.want {
				t.Fatalf("got %v, want %v (%v)", got, tc.want, err)
			}
		})
	}
	if _, err := server.ExecuteHTTPAction(context.Background(), &runtimev1.ExecuteHTTPActionRequestV1{
		Scope:          contentScope("exec", 1),
		InvocationJson: validHTTPInvocationBody(),
	}); grpcstatus.Code(err) != codes.Unauthenticated {
		t.Fatalf("no mTLS claim answered %v", err)
	}
	for err, want := range map[error]codes.Code{
		&app.Failure{Code: app.CodeInputsTooBig}:  codes.ResourceExhausted,
		&app.Failure{Code: app.CodeNonDetermined}: codes.Aborted,
		&app.Failure{Code: app.CodeInvalidInput}:  codes.InvalidArgument,
		&app.Failure{Code: app.CodePolicyDenied}:  codes.PermissionDenied,
		app.ErrDispatchInFlight:                   codes.Unavailable,
		app.ErrUnavailable:                        codes.Unavailable,
		errors.New("anything else"):               codes.Internal,
	} {
		if code, _ := httpActionStatus(err); code != want {
			t.Errorf("%v → %v, want %v", err, code, want)
		}
	}
}

type flipResolver struct {
	mu      sync.Mutex
	answers map[string][][]net.IP
	calls   map[string]int
}

func (r *flipResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers := r.answers[host]
	if len(answers) == 0 {
		return nil, errors.New("no such host")
	}
	index := r.calls[host]
	if index >= len(answers) {
		index = len(answers) - 1
	}
	r.calls[host]++
	out := []net.IPAddr{}
	for _, ip := range answers[index] {
		out = append(out, net.IPAddr{IP: ip})
	}
	return out, nil
}

func countingTLSServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func httpActionTransportFor(t *testing.T, allowlist string, resolver egress.Resolver, server *httptest.Server) app.Transport {
	t.Helper()
	guard, err := egress.NewHTTPActionGuard(allowlist, egress.WithResolver(resolver))
	if err != nil {
		t.Fatal(err)
	}
	transport := guard.Transport()
	if server != nil {
		transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	}
	return transport
}

// Egress (gate §3a): every forbidden and private class, including the
// IPv4-mapped and NAT64 forms, is refused at rule write (Validate) and at
// dial, with an empty operator allowlist.
func TestHTTPActionEgressRefusesForbiddenAndPrivateClasses(t *testing.T) {
	addresses := map[string]string{
		"rfc1918": "10.0.0.5", "loopback": "127.0.0.1", "link-local metadata": "169.254.169.254", "alibaba metadata": "100.100.100.200",
		"cgnat": "100.64.0.1", "this network": "0.0.0.1", "ietf": "192.0.0.1", "benchmarking": "198.18.0.1", "reserved": "240.0.0.1",
		"multicast": "224.0.0.1", "broadcast": "255.255.255.255", "ipv6 loopback": "::1", "ula": "fd00::1", "aws ipv6 metadata": "fd00:ec2::254",
		"ipv4-mapped private": "::ffff:10.0.0.5", "ipv4-mapped metadata": "::ffff:169.254.169.254", "nat64 private": "64:ff9b::a00:5",
		"nat64 metadata": "64:ff9b::a9fe:a9fe", "nat64 loopback": "64:ff9b::7f00:1", "6to4 private": "2002:a00:5::1", "link-local v6": "fe80::1",
	}
	resolver := &flipResolver{answers: map[string][][]net.IP{}, calls: map[string]int{}}
	for name, address := range addresses {
		resolver.answers[strings.ReplaceAll(name, " ", "-")+".example"] = [][]net.IP{{net.ParseIP(address)}}
	}
	guard, err := egress.NewHTTPActionGuard("", egress.WithResolver(resolver))
	if err != nil {
		t.Fatal(err)
	}
	transport := guard.RoundTripper()
	for name := range addresses {
		host := strings.ReplaceAll(name, " ", "-") + ".example"
		if err := guard.Validate(t.Context(), "https://"+host); !errors.Is(err, egress.ErrDestinationRefused) {
			t.Errorf("%s: rule write accepted (%v)", name, err)
		}
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+"/", nil)
		if response, err := transport.RoundTrip(request); err == nil {
			_ = response.Body.Close()
			t.Errorf("%s: dialled", name)
		}
	}
	if err := guard.Validate(t.Context(), "http://public.example"); !errors.Is(err, egress.ErrDestinationRefused) {
		t.Fatal("http origin accepted")
	}
}

// The operator allowlist is the outer bound: a named private address (port
// pinned) becomes reachable, nothing else does.
func TestHTTPActionEgressAllowlistEntryIsTheOuterBound(t *testing.T) {
	server, hits := countingTLSServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	target, _ := url.Parse(server.URL)
	_, port, _ := net.SplitHostPort(target.Host)
	resolver := &flipResolver{answers: map[string][][]net.IP{}, calls: map[string]int{}}
	transport := httpActionTransportFor(t, "127.0.0.1:"+port, resolver, server)
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("allowlisted private target refused: %v", err)
	}
	_ = response.Body.Close()
	other := httpActionTransportFor(t, "127.0.0.1:1", resolver, server)
	request, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/", nil)
	if response, err := other.RoundTrip(request); err == nil {
		_ = response.Body.Close()
		t.Fatal("an entry pinned to another port admitted the target")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits %d", hits.Load())
	}
	if _, err := egress.NewHTTPActionGuard("10.0.0.0/33"); err == nil {
		t.Fatal("malformed allowlist accepted (startup must fail closed)")
	}
}

// A 3xx is returned to the caller and never followed (counting server).
func TestHTTPActionEgressNeverFollowsRedirects(t *testing.T) {
	followed, followHits := countingTLSServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	redirect, redirectHits := countingTLSServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, followed.URL+"/stolen", http.StatusFound)
	})
	transport := httpActionTransportFor(t, "127.0.0.1", &flipResolver{answers: map[string][][]net.IP{}, calls: map[string]int{}}, redirect)
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, redirect.URL+"/", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusFound || redirectHits.Load() != 1 || followHits.Load() != 0 {
		t.Fatalf("status %d redirect=%d followed=%d", response.StatusCode, redirectHits.Load(), followHits.Load())
	}
}

// HTTPS_PROXY set: the target is dialled directly, the proxy sees nothing.
func TestHTTPActionEgressIgnoresProxyEnvironment(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	target, hits := countingTLSServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	transport := httpActionTransportFor(t, "127.0.0.1", &flipResolver{answers: map[string][][]net.IP{}, calls: map[string]int{}}, target)
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, target.URL+"/", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if hits.Load() != 1 || proxyHits.Load() != 0 {
		t.Fatalf("target=%d proxy=%d", hits.Load(), proxyHits.Load())
	}
}

// DNS rebinding between rule write and dial: the write-time answer was
// public, the dial-time answer is loopback; the dial is refused.
func TestHTTPActionEgressRefusesDNSRebinding(t *testing.T) {
	resolver := &flipResolver{answers: map[string][][]net.IP{"rebind.example": {{net.ParseIP("93.184.216.34")}, {net.ParseIP("127.0.0.1")}}}, calls: map[string]int{}}
	guard, err := egress.NewHTTPActionGuard("", egress.WithResolver(resolver))
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Validate(t.Context(), "https://rebind.example"); err != nil {
		t.Fatalf("write-time validation: %v", err)
	}
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://rebind.example/", nil)
	if response, err := guard.RoundTripper().RoundTrip(request); err == nil || !errors.Is(err, egress.ErrDestinationRefused) {
		if response != nil {
			_ = response.Body.Close()
		}
		t.Fatalf("rebound dial not refused: %v", err)
	}
}

type captureHeaderStream struct {
	grpc.ServerTransportStream
	mu      sync.Mutex
	header  metadata.MD
	trailer metadata.MD
}

func (s *captureHeaderStream) Method() string {
	return "/elitea.runtime.v1.RuntimeContentService/ExecuteHTTPAction"
}
func (s *captureHeaderStream) SetHeader(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.header = metadata.Join(s.header, md)
	return nil
}
func (s *captureHeaderStream) SendHeader(md metadata.MD) error { return s.SetHeader(md) }
func (s *captureHeaderStream) SetTrailer(md metadata.MD) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trailer = metadata.Join(s.trailer, md)
	return nil
}

// 5d-3: Pool cap 8/9 under Map concurrency 8 returns Unavailable (503) + Retry-After header and trailer.
func TestHTTPActionPoolSaturationEmitsRetryAfterHeader(t *testing.T) {
	source := &blockingHTTPSource{entered: make(chan struct{}, 64), release: make(chan struct{})}
	server := newPoolServer(t, source)
	var wg sync.WaitGroup
	for range MaxHTTPActionsPerExecution {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = callAction(server, "exec-map", validHTTPInvocationBody())
		}()
		<-source.entered
	}
	stream := &captureHeaderStream{}
	ctx := grpc.NewContextWithServerTransportStream(validContentContext(), stream)
	_, err := server.ExecuteHTTPAction(ctx, &runtimev1.ExecuteHTTPActionRequestV1{
		Scope:          contentScope("exec-map", 1),
		InvocationJson: validHTTPInvocationBody(),
	})
	close(source.release)
	wg.Wait()
	if grpcstatus.Code(err) != codes.Unavailable {
		t.Fatalf("9th concurrent HTTP action got %v, want Unavailable", err)
	}
	if vals := stream.header.Get(HTTPActionRetryAfterHeader); len(vals) != 1 || vals[0] != "1" {
		t.Fatalf("expected retry-after=1 header on saturation, got %v", vals)
	}
	if vals := stream.trailer.Get(HTTPActionRetryAfterHeader); len(vals) != 1 || vals[0] != "1" {
		t.Fatalf("expected retry-after=1 trailer on saturation, got %v", vals)
	}
}

type fakeSavedChildRegistry struct {
	wire scope.Wire
	err  error
}

func (f fakeSavedChildRegistry) RegisterSavedChild(context.Context, ContentClaim, scope.Registration) (scope.Wire, error) {
	return f.wire, f.err
}

type fakeSavedChildReader struct {
	owner scope.OwningDefinition
	err   error
	calls int
}

func (f *fakeSavedChildReader) ReadRegisteredSavedChildScope(context.Context, ContentClaim, scope.Reference, scope.Purpose, string) (scope.OwningDefinition, error) {
	f.calls++
	return f.owner, f.err
}

type staticHTTPSource struct {
	input HTTPActionInput
	err   error
}

func (s staticHTTPSource) ReadHTTPActionInput(context.Context, ContentClaim) (HTTPActionInput, error) {
	return s.input, s.err
}

func TestRegisterSavedChildScopeRPC(t *testing.T) {
	parent := childParentFixture(t, "nodes: []", []any{childToolFixture("alias", 31, 41)})
	_, full := childVersionFixture(t, 31, 41, savedChildHTTPYAML, nil)
	reg := childRegistrationFixture(parent, 31, 41, full)
	regJSON, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	wantWire := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         "0123456789abcdef0123456789abcdef",
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   objectids.ProjectIDFromTestNumber(7),
		ProjectionProjectID: objectids.ProjectIDFromTestNumber(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		RootInputSHA256:     scope.Digest([]byte("input")),
		Family:              reg.Family,
		Selected:            reg.Selected,
		Purposes:            []scope.Purpose{scope.NestedHTTP},
		RequestedPurposes:   []scope.Purpose{scope.NestedHTTP},
		Members:             []scope.Member{{ThreadID: "actual/child", ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41), FrozenDefinitionSHA256: full, YAMLSHA256: scope.Digest([]byte(savedChildHTTPYAML)), AllowedNodeIDs: []string{"send"}}},
	}
	wantWire.ScopeID = wantWire.OccurrenceID()
	wantWire.Canonicalize()

	server := newPoolServer(t, failingHTTPSource{err: errors.New("unused")}).WithSavedChildScopes(fakeSavedChildRegistry{wire: wantWire})
	resp, err := server.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{
		Scope:            contentScope("exec-1", 1),
		RegistrationJson: regJSON,
	})
	if err != nil {
		t.Fatalf("RegisterSavedChildScope: %v", err)
	}
	var gotRef scope.Reference
	if err := json.Unmarshal(resp.GetScopeRefJson(), &gotRef); err != nil || gotRef != wantWire.Reference() {
		t.Fatalf("unexpected scope_ref: %+v (err=%v)", gotRef, err)
	}

	// Unauthenticated, unknown field, oversized, denied, unavailable
	if _, err := server.RegisterSavedChildScope(context.Background(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: regJSON}); grpcstatus.Code(err) != codes.Unauthenticated {
		t.Fatalf("unauthenticated got %v", err)
	}
	if _, err := server.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: []byte(`{"unknown":1}`)}); grpcstatus.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown field got %v", err)
	}
	if _, err := server.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: bytes.Repeat([]byte("a"), scope.MaxWireBytes+1)}); grpcstatus.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized got %v", err)
	}
	deniedBuf := &bytes.Buffer{}
	deniedServer := newPoolServer(t, failingHTTPSource{err: errors.New("unused")}).WithSavedChildScopes(fakeSavedChildRegistry{err: scope.ErrDenied})
	deniedServer.logger = slog.New(slog.NewJSONHandler(deniedBuf, nil))
	if _, err := deniedServer.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: regJSON}); grpcstatus.Code(err) != codes.PermissionDenied {
		t.Fatalf("denied got %v", err)
	}
	if !strings.Contains(deniedBuf.String(), `"saved child scope registration refused"`) ||
		!strings.Contains(deniedBuf.String(), `"exec-1"`) ||
		!strings.Contains(deniedBuf.String(), `"reason":"denied"`) ||
		strings.Contains(deniedBuf.String(), "items.create") {
		t.Fatalf("unexpected denied log line: %s", deniedBuf.String())
	}
	unavailBuf := &bytes.Buffer{}
	unavailServer := newPoolServer(t, failingHTTPSource{err: errors.New("unused")}).WithSavedChildScopes(fakeSavedChildRegistry{err: scope.ErrUnavailable})
	unavailServer.logger = slog.New(slog.NewJSONHandler(unavailBuf, nil))
	if _, err := unavailServer.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: regJSON}); grpcstatus.Code(err) != codes.Unavailable {
		t.Fatalf("unavailable got %v", err)
	}
	if !strings.Contains(unavailBuf.String(), `"saved child scope registration refused"`) ||
		!strings.Contains(unavailBuf.String(), `"reason":"unavailable"`) {
		t.Fatalf("unexpected unavailable log line: %s", unavailBuf.String())
	}
	// ContentServer concurrency slot saturation must reject RegisterSavedChildScope before DB access (SEC-5D3-03).
	for i := 0; i < cap(server.requests); i++ {
		server.requests <- struct{}{}
	}
	if _, err := server.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{Scope: contentScope("exec-1", 1), RegistrationJson: regJSON}); grpcstatus.Code(err) != codes.Unavailable {
		t.Fatalf("saturated content slots got %v, want Unavailable", err)
	}
	for i := 0; i < cap(server.requests); i++ {
		<-server.requests
	}

	// SEC-5E4-01: RegisterSavedChildScope must refuse with PermissionDenied
	// whenever NestedDB is requested and the returned canonical wire does not
	// explicitly grant NestedDB (e.g., disabled operator policy or parent narrowing).
	dbReg := reg
	dbReg.Purposes = []scope.Purpose{scope.NestedDB}
	dbRegJSON, err := json.Marshal(dbReg)
	if err != nil {
		t.Fatal(err)
	}
	narrowedWire := wantWire
	narrowedWire.RequestedPurposes = []scope.Purpose{scope.NestedDB}
	narrowedWire.Purposes = []scope.Purpose{scope.NestedHTTP}
	narrowedWire.Canonicalize()
	narrowedServer := newPoolServer(t, failingHTTPSource{err: errors.New("unused")}).WithSavedChildScopes(fakeSavedChildRegistry{wire: narrowedWire})
	if resp, err := narrowedServer.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{
		Scope:            contentScope("exec-1", 1),
		RegistrationJson: dbRegJSON,
	}); grpcstatus.Code(err) != codes.PermissionDenied || resp != nil {
		t.Fatalf("RegisterSavedChildScope(NestedDB stripped) got resp=%v err=%v, want PermissionDenied", resp, err)
	}
	grantedWire := wantWire
	grantedWire.RequestedPurposes = []scope.Purpose{scope.NestedDB}
	grantedWire.Purposes = []scope.Purpose{scope.NestedDB}
	grantedWire.Canonicalize()
	grantedServer := newPoolServer(t, failingHTTPSource{err: errors.New("unused")}).WithSavedChildScopes(fakeSavedChildRegistry{wire: grantedWire})
	if resp, err := grantedServer.RegisterSavedChildScope(validContentContext(), &runtimev1.RegisterSavedChildScopeRequestV1{
		Scope:            contentScope("exec-1", 1),
		RegistrationJson: dbRegJSON,
	}); err != nil || len(resp.GetScopeRefJson()) == 0 {
		t.Fatalf("RegisterSavedChildScope(NestedDB granted) got resp=%v err=%v", resp, err)
	}
}

func TestHTTPAdmitterScopeRefVerification(t *testing.T) {
	const rootParallelYAML = `state:
  items: list
  webhook_res: dict
  results: list
entry_point: publish
nodes:
  - id: publish
    type: parallel
    branches:
      - {id: hook, node: send_webhook}
    max_concurrency: 2
    wait: all
    output: [results]
    transition: END
  - id: send_webhook
    type: http
    revision: 2
    operation: webhooks.notify
    request: {}
    response: {mode: json}
    output: [webhook_res]
`
	rootSnap, err := app.FreezeSnapshot(objectids.ApplicationIDFromTestNumber(11), objectids.ApplicationVersionIDFromTestNumber(12), rootParallelYAML)
	if err != nil {
		t.Fatal(err)
	}
	rootVersionDetails, err := json.Marshal(map[string]any{
		"agent_type":           "pipeline",
		"instructions":         rootParallelYAML,
		"http_action_snapshot": rootSnap,
	})
	if err != nil {
		t.Fatal(err)
	}
	rootAppJSON, err := json.Marshal(map[string]any{
		"id":              "00000000-0000-0000-0000-000000000011",
		"version_id":      "00000000-0000-0000-0000-000000000012",
		"version_details": json.RawMessage(rootVersionDetails),
	})
	if err != nil {
		t.Fatal(err)
	}
	threadID := "conv-thread"
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:          &threadID,
		Application:       rootAppJSON,
		ToolkitGuardrails: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	input := HTTPActionInput{
		Payload:             payload,
		ProjectID:           objectids.ProjectIDFromTestNumber(7),
		ActorID:             objectids.UserIDFromTestNumber(9),
		TenantID:            "tenant-a",
		ProjectionProjectID: objectids.ProjectIDFromTestNumber(7),
		ClaimID:             "claim-1",
		LeaseEpoch:          1,
		Deadline:            time.Now().Add(time.Minute),
	}
	rootThread := app.RootGraphThread(input.TenantID, input.ProjectID, input.ProjectionProjectID, threadID)
	childThread := rootThread + "/p1:hook"
	inputs := []byte(`{}`)
	nodeSnap := rootSnap.Nodes[0]
	scopeRef := &app.ScopeRef{ScopeID: strings.Repeat("a", 64), Revision: 1, DigestSHA256: strings.Repeat("b", 64)}
	scopeDomainRef := scope.Reference{ScopeID: scopeRef.ScopeID, Revision: scopeRef.Revision, DigestSHA256: scopeRef.DigestSHA256}
	claim := ContentClaim{ExecutionID: "exec-1", Generation: 1}

	makeInv := func(threadID, nodeID, binding string, ref *app.ScopeRef) app.Invocation {
		inv := app.Invocation{
			SchemaVersion: app.Schema,
			NodeID:        nodeID,
			ThreadID:      threadID,
			Step:          0,
			Attempt:       0,
			BindingDigest: binding,
			InputsB64:     base64.StdEncoding.EncodeToString(inputs),
			InputsDigest:  app.Digest(inputs),
			ScopeRef:      ref,
		}
		inv.ActivationID = app.VisitID(inv.ThreadID, inv.NodeID, inv.Step, app.BindingBytes(binding))
		return inv
	}

	// 1. Direct Parallel/Map HTTP child with valid scope_ref -> admitted!
	directOwner := scope.OwningDefinition{
		Reference:            scopeDomainRef,
		ExecutionID:          claim.ExecutionID,
		Generation:           claim.Generation,
		TenantID:             input.TenantID,
		ProjectionProjectID:  input.ProjectionProjectID,
		RootInputSHA256:      scope.Digest(input.Payload),
		ThreadID:             childThread,
		ResourceProjectID:    objectids.ProjectIDFromTestNumber(7),
		ActorID:              objectids.UserIDFromTestNumber(9),
		ApplicationID:        objectids.ApplicationIDFromTestNumber(11),
		VersionID:            objectids.ApplicationVersionIDFromTestNumber(12),
		Instructions:         rootParallelYAML,
		AllowedNodeIDs:       []string{"send_webhook"},
		PreRedemptionVersion: rootVersionDetails,
	}
	reader := &fakeSavedChildReader{owner: directOwner}
	admitter := httpAdmitter{source: staticHTTPSource{input: input}, scopes: reader, claim: claim}
	admitted, err := admitter.Admit(context.Background(), makeInv(childThread, "send_webhook", nodeSnap.BindingDigest, scopeRef))
	if err != nil {
		t.Fatalf("direct parallel HTTP child refused: %v", err)
	}
	if admitted.SavedChildScope == nil || *admitted.SavedChildScope != *scopeRef || admitted.SavedChildThread != childThread {
		t.Fatalf("unexpected saved child admission: %+v", admitted)
	}

	// 2. Root thread calling Parallel/Map-owned HTTP node without scope_ref -> policy_denied!
	if _, err := admitter.Admit(context.Background(), makeInv(rootThread, "send_webhook", nodeSnap.BindingDigest, nil)); err == nil {
		t.Fatal("root thread admitted Parallel-owned HTTP node without scope_ref")
	}

	// 3. Child thread without scope_ref -> policy_denied!
	if _, err := admitter.Admit(context.Background(), makeInv(childThread, "send_webhook", nodeSnap.BindingDigest, nil)); err == nil {
		t.Fatal("child thread admitted without scope_ref")
	}

	// 4. Forged/mismatched/retired scope_ref (reader returns ErrDenied) -> policy_denied!
	deniedAdmitter := httpAdmitter{source: staticHTTPSource{input: input}, scopes: &fakeSavedChildReader{err: scope.ErrDenied}, claim: claim}
	if _, err := deniedAdmitter.Admit(context.Background(), makeInv(childThread, "send_webhook", nodeSnap.BindingDigest, scopeRef)); err == nil {
		t.Fatal("forged/revoked scope_ref admitted")
	}

	// 5. Foreign actor, foreign project, wrong thread, disallowed node -> policy_denied!
	for name, badOwner := range map[string]scope.OwningDefinition{
		"foreign actor": func() scope.OwningDefinition {
			o := directOwner
			o.ActorID = objectids.UserIDFromTestNumber(999)
			return o
		}(),
		"foreign project": func() scope.OwningDefinition {
			o := directOwner
			o.ResourceProjectID = objectids.ProjectIDFromTestNumber(888)
			return o
		}(),
		"wrong thread":    func() scope.OwningDefinition { o := directOwner; o.ThreadID = rootThread + "/p1:other"; return o }(),
		"disallowed node": func() scope.OwningDefinition { o := directOwner; o.AllowedNodeIDs = []string{"other_node"}; return o }(),
		"wrong ref": func() scope.OwningDefinition {
			o := directOwner
			o.Reference.ScopeID = strings.Repeat("c", 64)
			return o
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			badAdmitter := httpAdmitter{source: staticHTTPSource{input: input}, scopes: &fakeSavedChildReader{owner: badOwner}, claim: claim}
			if _, err := badAdmitter.Admit(context.Background(), makeInv(childThread, "send_webhook", nodeSnap.BindingDigest, scopeRef)); err == nil {
				t.Fatalf("%s admitted", name)
			}
		})
	}

	// 6. Saved child pipeline (silver_batch shape) HTTP node with valid scope_ref -> admitted!
	childRaw, _ := childVersionFixture(t, 31, 41, savedChildHTTPYAML, nil)
	childSnap, err := app.FreezeSnapshot(objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), savedChildHTTPYAML)
	if err != nil {
		t.Fatal(err)
	}
	savedChildThread := rootThread + "/m1:0/clean_batch"
	savedOwner := scope.OwningDefinition{
		Reference:            scopeDomainRef,
		ExecutionID:          claim.ExecutionID,
		Generation:           claim.Generation,
		TenantID:             input.TenantID,
		ProjectionProjectID:  input.ProjectionProjectID,
		RootInputSHA256:      scope.Digest(input.Payload),
		ThreadID:             savedChildThread,
		ResourceProjectID:    objectids.ProjectIDFromTestNumber(7),
		ActorID:              objectids.UserIDFromTestNumber(9),
		ApplicationID:        objectids.ApplicationIDFromTestNumber(31),
		VersionID:            objectids.ApplicationVersionIDFromTestNumber(41),
		Instructions:         savedChildHTTPYAML,
		AllowedNodeIDs:       []string{"send"},
		PreRedemptionVersion: childRaw,
	}
	savedAdmitter := httpAdmitter{source: staticHTTPSource{input: input}, scopes: &fakeSavedChildReader{owner: savedOwner}, claim: claim}
	savedAdmitted, err := savedAdmitter.Admit(context.Background(), makeInv(savedChildThread, "send", childSnap.Nodes[0].BindingDigest, scopeRef))
	if err != nil {
		t.Fatalf("saved child pipeline HTTP node refused: %v", err)
	}
	if savedAdmitted.Template.Operation != "items.create" {
		t.Fatalf("unexpected operation: %s", savedAdmitted.Template.Operation)
	}
}

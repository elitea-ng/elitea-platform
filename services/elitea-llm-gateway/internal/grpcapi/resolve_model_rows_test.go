package grpcapi

// resolve_model_rows_test.go — GatewayService/ResolveModelRows (ADR-0075 S6b,
// #4905): which of the named model rows the gateway never uses because another
// row carries the same name and wins it.

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const (
	resolveProject = "00000000-0000-0000-0000-000000000007"
	resolveWinner  = "11111111-1111-1111-1111-111111111111"
	resolveLoser   = "22222222-2222-2222-2222-222222222222"
	resolveOther   = "33333333-3333-3333-3333-333333333333"
)

// fakeModelRows answers from a fixed map and records what it was asked.
type fakeModelRows struct {
	shadowed map[string]string
	known    bool
	project  string
	asked    []string
	calls    int
}

func (f *fakeModelRows) Shadowed(_ context.Context, projectID string, rowIDs []string) (map[string]string, bool) {
	f.calls++
	f.project = projectID
	f.asked = slices.Clone(rowIDs)
	out := map[string]string{}
	for _, id := range rowIDs {
		if winner, ok := f.shadowed[id]; ok {
			out[id] = winner
		}
	}
	return out, f.known
}

func startModelRowsServer(t *testing.T, pki *testPKI, models ModelRows, allow Allowlist) gatewayv1.GatewayServiceClient {
	t.Helper()
	service, err := NewService(Config{LLM: http.NotFoundHandler(), Status: http.NotFoundHandler(), Models: models})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(lis.Addr().String(), pki.serverTLS(t), allow, service)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	srv.addr = lis.Addr().String()
	return dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))
}

func mainOnly(t *testing.T) Allowlist {
	t.Helper()
	allow, err := ParseAllowlist("dns:elitea-main")
	if err != nil {
		t.Fatal(err)
	}
	return allow
}

// The answer names the rows that lose, in the order they were asked, with the
// row that wins each; a winner and an unknown row are not in it.
func TestResolveModelRowsNamesTheLosersAndTheirWinners(t *testing.T) {
	pki := newTestPKI(t)
	models := &fakeModelRows{known: true, shadowed: map[string]string{resolveLoser: resolveWinner}}
	client := startModelRowsServer(t, pki, models, mainOnly(t))

	resp, err := client.ResolveModelRows(testContext(t), &gatewayv1.ResolveModelRowsRequest{
		ProjectId: resolveProject,
		RowIds:    []string{resolveWinner, resolveLoser, resolveOther, resolveLoser},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.GetKnown() {
		t.Fatal("known = false, want true")
	}
	if len(resp.GetShadowed()) != 1 || resp.GetShadowed()[0].GetRowId() != resolveLoser || resp.GetShadowed()[0].GetResolvesTo() != resolveWinner {
		t.Fatalf("shadowed = %v, want only %s -> %s once", resp.GetShadowed(), resolveLoser, resolveWinner)
	}
	if models.project != resolveProject {
		t.Fatalf("the resolver was asked about %q, want %q", models.project, resolveProject)
	}
}

// A gateway that could not read the rows says so and names nothing.
func TestResolveModelRowsSaysWhenTheRowsCouldNotBeRead(t *testing.T) {
	pki := newTestPKI(t)
	unreadable := startModelRowsServer(t, pki, &fakeModelRows{known: false, shadowed: map[string]string{resolveLoser: resolveWinner}}, mainOnly(t))
	resp, err := unreadable.ResolveModelRows(testContext(t), &gatewayv1.ResolveModelRowsRequest{ProjectId: resolveProject, RowIds: []string{resolveLoser}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetKnown() || len(resp.GetShadowed()) != 0 {
		t.Fatalf("an unread project answered known=%v shadowed=%v", resp.GetKnown(), resp.GetShadowed())
	}

	// No resolver at all (a gateway with no database): not known either.
	none := startModelRowsServer(t, pki, nil, mainOnly(t))
	resp, err = none.ResolveModelRows(testContext(t), &gatewayv1.ResolveModelRowsRequest{ProjectId: resolveProject, RowIds: []string{resolveLoser}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetKnown() || len(resp.GetShadowed()) != 0 {
		t.Fatalf("a gateway with no resolver answered known=%v shadowed=%v", resp.GetKnown(), resp.GetShadowed())
	}
}

// A call with no rows reads nothing.
func TestResolveModelRowsWithNoRowsAsksNothing(t *testing.T) {
	pki := newTestPKI(t)
	models := &fakeModelRows{known: true}
	client := startModelRowsServer(t, pki, models, mainOnly(t))
	resp, err := client.ResolveModelRows(testContext(t), &gatewayv1.ResolveModelRowsRequest{ProjectId: resolveProject})
	if err != nil || !resp.GetKnown() || len(resp.GetShadowed()) != 0 {
		t.Fatalf("resp = %v, err = %v", resp, err)
	}
	if models.calls != 0 {
		t.Fatalf("the resolver was read %d times for a call with no rows", models.calls)
	}
}

// What is not a project id or a row id never reaches the resolver, and too many
// rows are refused.
func TestResolveModelRowsRefusesWhatIsNotAnIDAndTooManyRows(t *testing.T) {
	pki := newTestPKI(t)
	models := &fakeModelRows{known: true}
	client := startModelRowsServer(t, pki, models, mainOnly(t))
	tooMany := make([]string, maxResolveRows+1)
	for i := range tooMany {
		tooMany[i] = resolveWinner
	}
	cases := map[string]*gatewayv1.ResolveModelRowsRequest{
		"no project":                  {RowIds: []string{resolveLoser}},
		"a project that is not an id": {ProjectId: `p_7"; DROP SCHEMA x; --`, RowIds: []string{resolveLoser}},
		"a row that is not an id":     {ProjectId: resolveProject, RowIds: []string{resolveLoser, "../etc"}},
		"a very long row id":          {ProjectId: resolveProject, RowIds: []string{strings.Repeat("a", maxResolveIDBytes+1)}},
		"too many rows":               {ProjectId: resolveProject, RowIds: tooMany},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := client.ResolveModelRows(testContext(t), request)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("code = %v (%v), want InvalidArgument", status.Code(err), err)
			}
		})
	}
	if models.calls != 0 {
		t.Fatalf("the resolver was read %d times for refused calls", models.calls)
	}
}

// A client the allowlist does not admit is refused before the handler, and the
// refusal is published as a security signal that names this method.
func TestResolveModelRowsRefusalsPublishASignal(t *testing.T) {
	const method = "/elitea.gateway.v1.GatewayService/ResolveModelRows"
	pki := newTestPKI(t)
	capture := &authCapture{}
	pub := authPublisher(capture)
	models := &fakeModelRows{known: true, shadowed: map[string]string{resolveLoser: resolveWinner}}
	service, err := NewService(Config{LLM: http.NotFoundHandler(), Status: http.NotFoundHandler(), Models: models})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(lis.Addr().String(), pki.serverTLS(t), mainOnly(t).WithSignals(pub), service)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	srv.addr = lis.Addr().String()
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-worker"))

	_, err = client.ResolveModelRows(testContext(t), &gatewayv1.ResolveModelRowsRequest{ProjectId: resolveProject, RowIds: []string{resolveLoser}})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if models.calls != 0 {
		t.Fatal("a refused client reached the resolver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)
	sigs := capture.signals(t)
	if len(sigs) != 1 || sigs[0].Type != signalpub.TypeAuthnFailed || string(sigs[0].Route) != method {
		t.Fatalf("signals = %+v, want one authn_failed for %s", sigs, method)
	}
}

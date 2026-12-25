package control

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"strings"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"google.golang.org/protobuf/proto"
)

type workerEgressMinterStub struct {
	calls *[]string
	err   error
}

func (m workerEgressMinterStub) Mint(executionID string, projectID objectids.ProjectID, allowlist []string, ttl time.Duration) (string, error) {
	*m.calls = append(*m.calls, fmt.Sprintf("mint %s %s %v %s", executionID, projectID, allowlist, ttl))
	return "ert1.allow", m.err
}

func (m workerEgressMinterStub) MintOpen(executionID string, projectID objectids.ProjectID, ttl time.Duration) (string, error) {
	*m.calls = append(*m.calls, fmt.Sprintf("open %s %s %s", executionID, projectID, ttl))
	return "ert1.open", m.err
}

func egressCommand(policy *runtimev1.WorkerEgressPolicyV1) *runtimev1.WorkerCommandV1 {
	return &runtimev1.WorkerCommandV1{ExecutionId: "exec-1", ResourceProjectId: "00000000-0000-0000-0000-000000000007", EgressPolicy: policy}
}

func fixedProxy(calls *[]string, err error) *WorkerEgressProxy {
	now := time.Unix(1_700_000_000, 0)
	return &WorkerEgressProxy{
		ProxyURL: "http://elitea-egress-proxy:3128",
		Minter:   workerEgressMinterStub{calls: calls, err: err},
		now:      func() time.Time { return now },
	}
}

// The token carries the command's signed policy: an open policy (absent,
// unspecified or open) gets an open token; an allowlist gets its public
// entries, normalised, without CIDR blocks or private literals.
func TestWorkerEgressRouteCarriesTheSignedPolicy(t *testing.T) {
	lease := time.Unix(1_700_000_000, 0).Add(2 * time.Minute)
	for name, tc := range map[string]struct {
		policy *runtimev1.WorkerEgressPolicyV1
		want   string
	}{
		"absent": {nil, "open exec-1 00000000-0000-0000-0000-000000000007 1h0m0s"},
		"open": {&runtimev1.WorkerEgressPolicyV1{
			Mode: runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_OPEN, PrivateAllow: []string{"10.0.0.0/8"},
		}, "open exec-1 00000000-0000-0000-0000-000000000007 1h0m0s"},
		"allowlist": {&runtimev1.WorkerEgressPolicyV1{
			Mode:  runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_ALLOWLIST,
			Allow: []string{"API.github.com", "10.0.0.0/8", "*.atlassian.net:8443", "api.github.com", "192.168.1.1"},
		}, "mint exec-1 00000000-0000-0000-0000-000000000007 [api.github.com *.atlassian.net:8443] 1h0m0s"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := []string{}
			route, err := fixedProxy(&calls, nil).route(egressCommand(tc.policy), lease)
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0] != tc.want {
				t.Fatalf("calls = %v, want %q", calls, tc.want)
			}
			if route.GetProxyUrl() != "http://elitea-egress-proxy:3128" || route.GetToken() == "" ||
				route.GetExpiresAtUnixMillis() != time.Unix(1_700_000_000, 0).Add(time.Hour).UnixMilli() {
				t.Fatalf("route = %v", route)
			}
		})
	}
}

// An allowlist with no public entry admits no public host: no token is
// minted and the receipt carries no route. More entries than a run token
// carries gets an open token (the worker still checks every host).
func TestWorkerEgressRouteEdgesOfTheAllowlist(t *testing.T) {
	calls := []string{}
	route, err := fixedProxy(&calls, nil).route(egressCommand(&runtimev1.WorkerEgressPolicyV1{
		Mode: runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_ALLOWLIST, Allow: []string{"10.0.0.0/8"},
	}), time.Time{})
	if err != nil || route != nil || len(calls) != 0 {
		t.Fatalf("route=%v err=%v calls=%v, want nothing", route, err, calls)
	}
	many := make([]string, 0, 200)
	for i := range 200 {
		many = append(many, fmt.Sprintf("h%d.example.com", i))
	}
	route, err = fixedProxy(&calls, nil).route(egressCommand(&runtimev1.WorkerEgressPolicyV1{
		Mode: runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_ALLOWLIST, Allow: many,
	}), time.Time{})
	if err != nil || route.GetToken() != "ert1.open" || !strings.HasPrefix(calls[0], "open ") {
		t.Fatalf("route=%v err=%v calls=%v, want an open token", route, err, calls)
	}
}

// The token lives to the command's deadline, never less than the lease and
// never more than the verifier's 24 hours.
func TestWorkerEgressTokenLifetime(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	proxy := &WorkerEgressProxy{DefaultTTL: 30 * time.Minute}
	for name, tc := range map[string]struct {
		deadline time.Time
		lease    time.Time
		want     time.Duration
	}{
		"no deadline":      {time.Time{}, issued.Add(time.Minute), 30 * time.Minute},
		"deadline":         {issued.Add(3 * time.Hour), issued.Add(time.Minute), 3 * time.Hour},
		"past deadline":    {issued.Add(-time.Hour), issued.Add(time.Minute), 30 * time.Minute},
		"lease is longer":  {issued.Add(time.Minute), issued.Add(time.Hour), time.Hour},
		"capped at 24 hrs": {issued.Add(72 * time.Hour), issued, 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			command := &runtimev1.WorkerCommandV1{}
			if !tc.deadline.IsZero() {
				command.DeadlineUnixMillis = tc.deadline.UnixMilli()
			}
			if got := proxy.tokenTTL(command, issued, tc.lease); got != tc.want {
				t.Fatalf("ttl = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestWorkerEgressRouteRefusesAnIncompleteConfiguration(t *testing.T) {
	if err := (&WorkerEgressProxy{ProxyURL: "http://p:3128"}).Validate(); err == nil {
		t.Fatal("a proxy without a minter must not validate")
	}
	if err := (*WorkerEgressProxy)(nil).Validate(); err != nil {
		t.Fatalf("no proxy is valid: %v", err)
	}
	calls := []string{}
	if _, err := fixedProxy(&calls, nil).route(&runtimev1.WorkerCommandV1{ExecutionId: "e", ResourceProjectId: "x"}, time.Time{}); err == nil {
		t.Fatal("a command without a project must not get a token")
	}
}

func workerEgressServer(t *testing.T, calls *[]string, proxy *WorkerEgressProxy, aborted *executionapp.ClaimAbortDisposition) *Server {
	t.Helper()
	config := testControlServerConfig()
	config.WorkerEgressProxy = proxy
	server, err := NewServer(
		config,
		workloadAuthorizerStub{calls: calls},
		verifierSpy{calls: calls, verifier: newTestVerifier(t)},
		claimControllerStub{calls: calls, lease: validLease(), abortDisposition: aborted},
		inputResolverStub{calls: calls, manifest: validManifest()},
		&settlementControllerStub{calls: calls},
	)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func withWorkerEgressCapability(request *runtimev1.ClaimCommandRequestV1) *runtimev1.ClaimCommandRequestV1 {
	request.WorkerCapabilities = append(request.WorkerCapabilities, runtimedomain.CapabilityWorkerEgressProxy)
	return request
}

// numericProjectClaimRequest is claimRequestForManifest with the numeric
// project id a real command carries (the shared fixture names "project-1").
func numericProjectClaimRequest(t *testing.T) *runtimev1.ClaimCommandRequestV1 {
	t.Helper()
	request := claimRequestForManifest(t, validManifest())
	command := &runtimev1.WorkerCommandV1{}
	if err := proto.Unmarshal(request.GetSignedCommand().GetWorkerCommandBytes(), command); err != nil {
		t.Fatal(err)
	}
	command.ResourceProjectId = "00000000-0000-0000-0000-000000000002"
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	request.SignedCommand = signedEnvelope(raw)
	return request
}

// A worker that advertises the capability gets the route in its receipt,
// minted after every check that can abort the claim. A worker that does
// not, or a Main without the proxy, gets none.
func TestClaimCommandDeliversTheWorkerEgressRoute(t *testing.T) {
	calls := []string{}
	server := workerEgressServer(t, &calls, fixedProxy(&calls, nil), nil)
	response, err := server.ClaimCommand(context.Background(), withWorkerEgressCapability(numericProjectClaimRequest(t)))
	if err != nil {
		t.Fatal(err)
	}
	route := response.GetReceipt().GetEgressProxy()
	if response.GetRejection() != nil || route.GetToken() == "" || route.GetProxyUrl() == "" {
		t.Fatalf("unexpected response %v", response)
	}
	want := []string{"authorize-peer", "verify-command", "claim", "resolve-reference-manifest"}
	if !reflect.DeepEqual(calls[:len(want)], want) || !strings.HasPrefix(calls[len(calls)-1], "open ") {
		t.Fatalf("order: %v", calls)
	}

	for name, server := range map[string]*Server{
		"no capability": workerEgressServer(t, &[]string{}, fixedProxy(&[]string{}, nil), nil),
		"no proxy":      workerEgressServer(t, &[]string{}, nil, nil),
	} {
		t.Run(name, func(t *testing.T) {
			request := claimRequestForManifest(t, validManifest())
			if name == "no proxy" {
				request = withWorkerEgressCapability(request)
			}
			response, err := server.ClaimCommand(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if response.GetRejection() != nil || response.GetReceipt().GetEgressProxy() != nil {
				t.Fatalf("unexpected response %v", response)
			}
		})
	}
}

// A mint that fails aborts the claim for a retry: the worker is never
// handed a claim whose public egress cannot work.
func TestClaimCommandAbortsWhenTheWorkerEgressTokenCannotBeMinted(t *testing.T) {
	calls := []string{}
	var aborted executionapp.ClaimAbortDisposition
	server := workerEgressServer(t, &calls, fixedProxy(&calls, errors.New("signer down")), &aborted)
	response, err := server.ClaimCommand(context.Background(), withWorkerEgressCapability(numericProjectClaimRequest(t)))
	if err != nil {
		t.Fatal(err)
	}
	rejection := response.GetRejection()
	if rejection.GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE || !rejection.GetRetryable() {
		t.Fatalf("rejection = %v", rejection)
	}
	if aborted != executionapp.ClaimAbortInputResolutionRetry {
		t.Fatalf("aborted = %q", aborted)
	}
	if strings.Contains(rejection.GetSafeMessage(), "signer") {
		t.Fatalf("the refusal leaks the cause: %q", rejection.GetSafeMessage())
	}
}

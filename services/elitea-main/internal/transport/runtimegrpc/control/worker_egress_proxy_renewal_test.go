package control

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

// claimedCommandsStub answers the claim's signed envelope for its exact
// fence, as the repository does for a live claim.
type claimedCommandsStub struct {
	calls    *[]string
	envelope []byte
	err      error
}

func (s claimedCommandsStub) ReadClaimedCommandEnvelope(_ context.Context, executionID string, generation uint64, commandID string) ([]byte, error) {
	*s.calls = append(*s.calls, "read-claimed-command")
	if s.err != nil {
		return nil, s.err
	}
	fence := validLease().Fence
	if executionID != fence.ExecutionID || generation != fence.Generation || commandID != fence.CommandID {
		return nil, errors.New("not live")
	}
	return s.envelope, nil
}

// movingClaims renews the lease to one minute past the test clock, as a
// live claim does on every renewal.
type movingClaims struct {
	claimControllerStub
	clock *time.Time
}

func (c movingClaims) Renew(ctx context.Context, fence runtimedomain.Fence) (runtimedomain.ActiveLease, error) {
	lease, err := c.claimControllerStub.Renew(ctx, fence)
	if err != nil {
		return lease, err
	}
	lease.ExpiresAt = c.clock.Add(time.Minute)
	return lease, nil
}

// renewalFixture is a Main whose proxy re-issues tokens with a short
// lifetime (10 minutes) under a lease of one minute.
type renewalFixture struct {
	server *Server
	calls  *[]string
	clock  *time.Time
	lease  runtimedomain.ActiveLease
}

func newRenewalFixture(t *testing.T, policy *runtimev1.WorkerEgressPolicyV1, desired runtimedomain.DesiredState, readErr error) renewalFixture {
	t.Helper()
	calls := []string{}
	clock := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)
	lease := validLease()
	lease.DesiredState = desired
	request := numericProjectClaimRequest(t)
	if policy != nil {
		command := &runtimev1.WorkerCommandV1{}
		if err := proto.Unmarshal(request.GetSignedCommand().GetWorkerCommandBytes(), command); err != nil {
			t.Fatal(err)
		}
		command.EgressPolicy = policy
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		request.SignedCommand = signedEnvelope(raw)
	}
	envelope, err := proto.MarshalOptions{Deterministic: true}.Marshal(request.GetSignedCommand())
	if err != nil {
		t.Fatal(err)
	}
	proxy := &WorkerEgressProxy{
		ProxyURL:   "http://elitea-egress-proxy:3128",
		Minter:     workerEgressMinterStub{calls: &calls},
		DefaultTTL: 10 * time.Minute,
		Commands:   claimedCommandsStub{calls: &calls, envelope: envelope, err: readErr},
		now:        func() time.Time { return clock },
	}
	config := testControlServerConfig()
	config.WorkerEgressProxy = proxy
	server, err := NewServer(
		config,
		workloadAuthorizerStub{calls: &calls},
		verifierSpy{calls: &calls, verifier: newTestVerifier(t)},
		movingClaims{claimControllerStub: claimControllerStub{calls: &calls, lease: lease}, clock: &clock},
		inputResolverStub{calls: &calls, manifest: validManifest()},
		&settlementControllerStub{calls: &calls},
	)
	if err != nil {
		t.Fatal(err)
	}
	return renewalFixture{server: server, calls: &calls, clock: &clock, lease: lease}
}

func (f renewalFixture) renew(t *testing.T, held int64) *runtimev1.RenewLeaseResponseV1 {
	t.Helper()
	response, err := f.server.RenewLease(context.Background(), &runtimev1.RenewLeaseRequestV1{
		Identity:                       identityForFence(f.lease.Fence),
		Fence:                          fenceProto(f.lease.Fence),
		IdempotencyKey:                 "renew-1",
		EgressProxyExpiresAtUnixMillis: held,
	})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func (f renewalFixture) mints() []string {
	out := []string{}
	for _, call := range *f.calls {
		if strings.HasPrefix(call, "mint ") || strings.HasPrefix(call, "open ") {
			out = append(out, call)
		}
	}
	return out
}

// A run longer than its first token keeps a valid token across lease
// renewals: the worker names its token's expiry, and Main re-issues the
// token when it is close to expiring, with a lifetime that follows the
// lease rather than the first deadline. With a 10-minute token and a
// 1-minute lease, 45 minutes of renewals never leave the worker holding an
// expired token, and a token is re-issued only when it is due.
func TestRenewLeaseKeepsTheEgressTokenValidPastItsFirstLifetime(t *testing.T) {
	f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
	start := *f.clock
	held := start.Add(2 * time.Minute) // the claim's first token
	renewals := 0
	for step := range 45 {
		*f.clock = start.Add(time.Duration(step) * time.Minute)
		if !f.clock.Before(held) {
			t.Fatalf("at +%dm the held token expired at %s", step, held)
		}
		response := f.renew(t, held.UnixMilli())
		if response.GetRejection() != nil {
			t.Fatalf("renewal rejected: %v", response)
		}
		if route := response.GetEgressProxy(); route != nil {
			renewals++
			if route.GetToken() == "" || route.GetProxyUrl() != "http://elitea-egress-proxy:3128" {
				t.Fatalf("route = %v", route)
			}
			next := time.UnixMilli(route.GetExpiresAtUnixMillis())
			if !next.After(held) || next.Sub(*f.clock) > 10*time.Minute {
				t.Fatalf("re-issued token expires %s (held %s, now %s)", next, held, *f.clock)
			}
			held = next
		}
	}
	if renewals < 4 || renewals > 10 {
		t.Fatalf("%d tokens re-issued in 45 minutes, want one per ~7 minutes", renewals)
	}
}

// The re-issued token has the claim's own scope: the same execution,
// project and allowlist the claim's first token carried, read from the
// claim's signed command and never from the request.
func TestRenewedEgressTokenKeepsTheClaimsPolicy(t *testing.T) {
	policy := &runtimev1.WorkerEgressPolicyV1{
		Mode:  runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_ALLOWLIST,
		Allow: []string{"api.github.com", "10.0.0.0/8"},
	}
	f := newRenewalFixture(t, policy, runtimedomain.DesiredRunning, nil)
	response := f.renew(t, f.clock.Add(30*time.Second).UnixMilli())
	if response.GetEgressProxy() == nil {
		t.Fatalf("no token re-issued: %v", response)
	}
	want := "mint " + validLease().Fence.ExecutionID + " 00000000-0000-0000-0000-000000000002 [api.github.com] 10m0s"
	if mints := f.mints(); len(mints) != 1 || mints[0] != want {
		t.Fatalf("mints = %v, want [%q]", mints, want)
	}
	if !slices.Contains(*f.calls, "verify-command") {
		t.Fatalf("the claimed command was not verified: %v", *f.calls)
	}
}

// A token that is not yet due is not re-issued, and the claimed command is
// not even read: the lease poll stays cheap. A worker that names no token
// (no route, or an older worker) gets none.
func TestRenewLeaseReissuesOnlyWhenDue(t *testing.T) {
	f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
	for name, held := range map[string]int64{
		"not due":  f.clock.Add(30 * time.Minute).UnixMilli(),
		"no token": 0,
	} {
		t.Run(name, func(t *testing.T) {
			*f.calls = (*f.calls)[:0]
			response := f.renew(t, held)
			if response.GetRejection() != nil || response.GetEgressProxy() != nil {
				t.Fatalf("response = %v", response)
			}
			if slices.Contains(*f.calls, "read-claimed-command") || len(f.mints()) != 0 {
				t.Fatalf("calls = %v", *f.calls)
			}
		})
	}
}

// A run that is stopped (cancelled, draining, suspended) gets no token; a
// run that is gone (stale fence) gets a rejection and no token; a claim the
// store no longer holds live gets none either, and its renewal still
// succeeds.
func TestRenewLeaseGivesAStoppedOrGoneRunNoToken(t *testing.T) {
	due := func(f renewalFixture) int64 { return f.clock.Add(10 * time.Second).UnixMilli() }
	for _, desired := range []runtimedomain.DesiredState{
		runtimedomain.DesiredCancelled, runtimedomain.DesiredDraining, runtimedomain.DesiredSuspended,
	} {
		t.Run(string(desired), func(t *testing.T) {
			f := newRenewalFixture(t, nil, desired, nil)
			response := f.renew(t, due(f))
			if response.GetEgressProxy() != nil || len(f.mints()) != 0 {
				t.Fatalf("a %s run got a token: %v", desired, response)
			}
		})
	}
	t.Run("gone", func(t *testing.T) {
		f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
		stale := proto.Clone(fenceProto(f.lease.Fence)).(*runtimev1.ExecutionFenceV1)
		stale.FenceToken[0] ^= 0xff
		response, err := f.server.RenewLease(context.Background(), &runtimev1.RenewLeaseRequestV1{
			Identity: identityForFence(f.lease.Fence), Fence: stale, IdempotencyKey: "renew-1",
			EgressProxyExpiresAtUnixMillis: due(f),
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.GetRejection() == nil || response.GetEgressProxy() != nil || len(f.mints()) != 0 {
			t.Fatalf("a gone run got a token: %v", response)
		}
	})
	t.Run("not live in the store", func(t *testing.T) {
		f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, errors.New("the claimed command is not live"))
		response := f.renew(t, due(f))
		if response.GetRejection() != nil || response.GetEgressProxy() != nil || len(f.mints()) != 0 {
			t.Fatalf("response = %v", response)
		}
	})
}

// A failed mint leaves the renewal successful and the worker with the
// token it holds; the next renewal tries again.
func TestRenewLeaseSurvivesAFailedReissue(t *testing.T) {
	f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
	proxy := f.server.config.WorkerEgressProxy
	proxy.Minter = workerEgressMinterStub{calls: f.calls, err: errors.New("signer down")}
	response := f.renew(t, f.clock.Add(10*time.Second).UnixMilli())
	if response.GetRejection() != nil || response.GetEgressProxy() != nil {
		t.Fatalf("response = %v", response)
	}
	if response.GetLeaseExpiresAtUnixMillis() == 0 {
		t.Fatalf("the lease was not renewed: %v", response)
	}
}

// A stored command that names another fence is never used, even if it
// verifies.
func TestClaimedCommandMustMatchTheFence(t *testing.T) {
	f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
	fence := f.lease.Fence
	fence.CommandID = "command-2"
	if _, err := f.server.claimedCommand(context.Background(), fence); err == nil {
		t.Fatal("a command for another fence was accepted")
	}
}

// Main advertises the renewal on a claim's receipt only when it can
// re-issue tokens, so a worker never sends the expiry to a Main that would
// refuse the unknown field.
func TestReceiptAdvertisesEgressTokenRenewal(t *testing.T) {
	for name, tc := range map[string]struct {
		commands ClaimedCommands
		want     bool
	}{
		"renews":          {claimedCommandsStub{calls: &[]string{}}, true},
		"no command read": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			calls := []string{}
			proxy := fixedProxy(&calls, nil)
			proxy.Commands = tc.commands
			server := workerEgressServer(t, &calls, proxy, nil)
			response, err := server.ClaimCommand(context.Background(), withWorkerEgressCapability(numericProjectClaimRequest(t)))
			if err != nil || response.GetRejection() != nil {
				t.Fatalf("claim: %v %v", response, err)
			}
			got := slices.Contains(response.GetReceipt().GetServerCapabilities(), runtimedomain.CapabilityWorkerEgressProxyRenewal)
			if got != tc.want {
				t.Fatalf("advertised = %v, want %v", got, tc.want)
			}
		})
	}
}

// The renewal window and the re-issued lifetime.
func TestEgressTokenRenewalWindowAndLifetime(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	lease := issued.Add(time.Minute)
	if !renewalDue(issued.Add(3*time.Minute), issued, lease) || renewalDue(issued.Add(3*time.Minute+time.Second), issued, lease) {
		t.Fatal("the window is three leases")
	}
	if !renewalDue(issued.Add(time.Minute), issued, issued.Add(time.Second)) {
		t.Fatal("the window is at least a minute")
	}
	if !renewalDue(issued.Add(-time.Hour), issued, lease) {
		t.Fatal("an expired token is due")
	}
	proxy := &WorkerEgressProxy{DefaultTTL: 10 * time.Minute}
	if got := proxy.renewedTTL(issued, lease); got != 10*time.Minute {
		t.Fatalf("ttl = %s", got)
	}
	if got := proxy.renewedTTL(issued, issued.Add(time.Hour)); got != time.Hour {
		t.Fatalf("ttl under a long lease = %s, want the lease", got)
	}
	if got := (&WorkerEgressProxy{DefaultTTL: 48 * time.Hour}).renewedTTL(issued, lease); got != 24*time.Hour {
		t.Fatalf("ttl = %s, want the 24 h cap", got)
	}
}

// Review: a held token that is due but would outlive the token a renewal
// can issue (a first token living to a far deadline under a long lease)
// gets nothing, and the claimed command is not read: the worker would
// ignore the shorter token.
func TestRenewLeaseMintsNoTokenShorterThanTheHeldOne(t *testing.T) {
	issued := time.Unix(1_700_000_000, 0)
	proxy := &WorkerEgressProxy{DefaultTTL: time.Hour}
	lease := issued.Add(30 * time.Minute) // window 90 m, renewed TTL 60 m
	if proxy.renewalWanted(issued.Add(80*time.Minute), issued, lease) {
		t.Fatal("a token due in 80 m was replaced by a 60 m one")
	}
	if !proxy.renewalWanted(issued.Add(59*time.Minute), issued, lease) {
		t.Fatal("a token due in 59 m was not replaced by a 60 m one")
	}

	f := newRenewalFixture(t, nil, runtimedomain.DesiredRunning, nil)
	f.server.config.WorkerEgressProxy.DefaultTTL = time.Minute
	// Lease 1 m, window 3 m; a 2-minute token outlives a 1-minute renewal.
	response := f.renew(t, f.clock.Add(2*time.Minute).UnixMilli())
	if response.GetEgressProxy() != nil || slices.Contains(*f.calls, "read-claimed-command") || len(f.mints()) != 0 {
		t.Fatalf("response = %v, calls = %v", response, *f.calls)
	}
}

package control

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strconv"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/runtoken"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

// WorkerEgressMinter signs egress proxy run tokens (egresstoken.Minter).
type WorkerEgressMinter interface {
	Mint(executionID string, projectID objectids.ProjectID, allowlist []string, ttl time.Duration) (string, error)
	MintOpen(executionID string, projectID objectids.ProjectID, ttl time.Duration) (string, error)
}

// WorkerEgressProxy routes a worker's toolkit traffic through the egress
// proxy (issue 2989, worker.networkPolicy.mode proxy). In that mode the
// worker pod has no route to the public internet: the NetworkPolicy admits
// only the proxy. The claim receipt therefore carries the proxy URL and a
// run token for the claim's execution.
//
// The token carries the command's SIGNED egress policy, never anything the
// worker chose: the public allowlist entries of an ALLOWLIST policy, or an
// open token for an OPEN one (the proxy still refuses every private,
// link-local and metadata address). The worker checks the same policy
// in-process before it sends, so the proxy is a second, network-level check.
//
// Two policy shapes cannot be carried in full by a run token:
//
//   - CIDR blocks and private IP literals. The proxy never admits a private
//     address, so they are left out; private destinations do not go through
//     the proxy (the worker connects to them directly, under the private
//     permit and privateEgress).
//   - More than runtoken.MaxEntries public entries. The token is then open,
//     and the worker's in-process check is the only host check.
type WorkerEgressProxy struct {
	// ProxyURL is the proxy as the worker reaches it, http://host:port.
	ProxyURL string
	Minter   WorkerEgressMinter
	// DefaultTTL is the token lifetime of a command without a deadline, and
	// of every token re-issued on lease renewal. Zero means one hour.
	DefaultTTL time.Duration
	// Commands reads the signed command of a live claim, so a lease renewal
	// can re-issue the claim's token from the same command (issue 3507).
	// Nil re-issues nothing: the claim's first token is its only one.
	Commands ClaimedCommands
	now      func() time.Time
}

// ClaimedCommands reads the signed command envelope a live claim was
// admitted under (*repos.ClaimsRepository): nothing for a generation that
// is gone, settled or settling, or no longer desired RUNNING.
type ClaimedCommands interface {
	ReadClaimedCommandEnvelope(ctx context.Context, executionID string, generation uint64, commandID string) ([]byte, error)
}

// errWorkerEgressProxyUnconfigured is a worker that asked for a route from a
// Main composed with an incomplete WorkerEgressProxy.
var errWorkerEgressProxyUnconfigured = errors.New("the worker egress proxy has no URL or no signing key")

// Validate refuses a half configuration at start.
func (p *WorkerEgressProxy) Validate() error {
	if p == nil {
		return nil
	}
	if p.ProxyURL == "" || p.Minter == nil {
		return errWorkerEgressProxyUnconfigured
	}
	if p.DefaultTTL < 0 || p.DefaultTTL > runtoken.MaxLifetime {
		return fmt.Errorf("the worker egress proxy token lifetime %s is outside 0..%s", p.DefaultTTL, runtoken.MaxLifetime)
	}
	return nil
}

// route mints the receipt's route. It returns nil and no error when this
// Main runs no worker egress proxy, and when the command's policy admits no
// public host at all (the worker then refuses every public host itself).
func (p *WorkerEgressProxy) route(command *runtimev1.WorkerCommandV1, leaseExpiresAt time.Time) (*runtimev1.WorkerEgressProxyV1, error) {
	if p == nil {
		return nil, nil
	}
	if p.ProxyURL == "" || p.Minter == nil {
		return nil, errWorkerEgressProxyUnconfigured
	}
	issued := p.clock()
	return p.mint(command, issued, p.tokenTTL(command, issued, leaseExpiresAt))
}

// mint signs a token of the command's own scope that lives ttl from issued.
// It returns nil and no error when the policy admits no public host.
func (p *WorkerEgressProxy) mint(command *runtimev1.WorkerCommandV1, issued time.Time, ttl time.Duration) (*runtimev1.WorkerEgressProxyV1, error) {
	projectID, err := commandProjectID(command)
	if err != nil {
		return nil, err
	}
	open, allowlist := workerEgressTokenScope(command.GetEgressPolicy())
	var token string
	switch {
	case open:
		token, err = p.Minter.MintOpen(command.GetExecutionId(), projectID, ttl)
	case len(allowlist) == 0:
		return nil, nil
	default:
		token, err = p.Minter.Mint(command.GetExecutionId(), projectID, allowlist, ttl)
	}
	if err != nil {
		// The mint error names no token material.
		return nil, fmt.Errorf("mint the worker egress token: %w", err)
	}
	return &runtimev1.WorkerEgressProxyV1{
		ProxyUrl:            p.ProxyURL,
		Token:               token,
		ExpiresAtUnixMillis: issued.Truncate(time.Second).Add(ttl.Truncate(time.Second)).UnixMilli(),
	}, nil
}

func (p *WorkerEgressProxy) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// renews: this Main re-issues a claim's token on lease renewal.
func (p *WorkerEgressProxy) renews() bool {
	return p != nil && p.ProxyURL != "" && p.Minter != nil && p.Commands != nil
}

func (p *WorkerEgressProxy) defaultTTL() time.Duration {
	if p.DefaultTTL <= 0 {
		return time.Hour
	}
	return p.DefaultTTL
}

// renewalDue: the token the worker holds expires within the renewal
// window, three leases and never less than a minute, so a lease poll that
// fails or a slow mint still leaves a later renewal before it expires. A
// token that has already expired is due too: the run is live, so it gets a
// new one.
func renewalDue(held, issued, leaseExpiresAt time.Time) bool {
	window := max(3*leaseExpiresAt.Sub(issued), time.Minute)
	return held.Sub(issued) <= window
}

// renewalWanted: the held token is due (renewalDue) AND a token issued now
// would outlive it. A held token that is due but still outlives the
// renewed lifetime (a first token that lives to a far deadline, under a
// long lease or a short DefaultTTL) gets nothing: the worker would ignore
// a shorter token, and minting it would cost a read and a signature on
// every renewal.
func (p *WorkerEgressProxy) renewalWanted(held, issued, leaseExpiresAt time.Time) bool {
	return renewalDue(held, issued, leaseExpiresAt) &&
		issued.Truncate(time.Second).Add(p.renewedTTL(issued, leaseExpiresAt).Truncate(time.Second)).After(held)
}

// renewedTTL is the lifetime of a token re-issued on lease renewal:
// DefaultTTL, never less than the renewed lease and never more than
// runtoken.MaxLifetime. It no longer follows the command's first deadline,
// so the token lives as long as the lease keeps renewing.
func (p *WorkerEgressProxy) renewedTTL(issued, leaseExpiresAt time.Time) time.Duration {
	ttl := max(p.defaultTTL(), leaseExpiresAt.Sub(issued))
	return min(max(ttl, time.Second), runtoken.MaxLifetime)
}

// renewedRoute re-issues the token of a live claim at lease renewal (issue
// 3507). command is the claim's own signed command, read back and verified
// by the caller, so the new token has the first token's execution, project
// and policy: a renewal can never widen it. Nil and no error when no token
// is due or the policy admits no public host.
func (p *WorkerEgressProxy) renewedRoute(command *runtimev1.WorkerCommandV1, heldExpiresAtUnixMillis int64, leaseExpiresAt time.Time) (*runtimev1.WorkerEgressProxyV1, error) {
	if !p.renews() || heldExpiresAtUnixMillis <= 0 {
		return nil, nil
	}
	issued := p.clock()
	if !p.renewalWanted(time.UnixMilli(heldExpiresAtUnixMillis), issued, leaseExpiresAt) {
		return nil, nil
	}
	return p.mint(command, issued, p.renewedTTL(issued, leaseExpiresAt))
}

// tokenTTL is the time to the command's deadline, at least the lease and at
// most runtoken.MaxLifetime. A command without a usable deadline gets
// DefaultTTL.
func (p *WorkerEgressProxy) tokenTTL(command *runtimev1.WorkerCommandV1, issued, leaseExpiresAt time.Time) time.Duration {
	ttl := p.defaultTTL()
	if deadline := command.GetDeadlineUnixMillis(); deadline > 0 {
		if remaining := time.UnixMilli(deadline).Sub(issued); remaining > 0 {
			ttl = remaining
		}
	}
	if lease := leaseExpiresAt.Sub(issued); lease > ttl {
		ttl = lease
	}
	return min(max(ttl, time.Second), runtoken.MaxLifetime)
}

// workerEgressTokenScope reads the command's signed policy: open, or the
// public allowlist entries a run token can carry, normalised. An absent,
// UNSPECIFIED or OPEN policy is open, as the worker reads it.
func workerEgressTokenScope(policy *runtimev1.WorkerEgressPolicyV1) (bool, []string) {
	if policy == nil || policy.GetMode() != runtimev1.WorkerEgressModeV1_WORKER_EGRESS_MODE_V1_ALLOWLIST {
		return true, nil
	}
	seen := map[string]bool{}
	entries := []string{}
	for _, raw := range policy.GetAllow() {
		rule, err := runtoken.ParseRule(raw)
		if err != nil {
			// A CIDR block or a private literal: never admitted by the
			// proxy, so leaving it out only narrows.
			continue
		}
		entry := rule.String()
		if seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	if len(entries) > runtoken.MaxEntries {
		return true, nil
	}
	return false, entries
}

func commandProjectID(command *runtimev1.WorkerCommandV1) (objectids.ProjectID, error) {
	projectID, err := strconv.ParseInt(command.GetResourceProjectId(), 10, 64)
	if err != nil || projectID <= 0 {
		return 0, errors.New("the command names no project")
	}
	return objectids.ProjectIDFromInt64(projectID), nil
}

// renewEgressProxy re-issues a live claim's egress proxy run token on lease
// renewal (issue 3507). heldExpiresAtUnixMillis is the expiry of the token
// the worker holds; zero (a worker without a route, or one that predates
// this) asks for none. The caller has renewed fence and seen the run still
// desired RUNNING.
//
// The token's scope comes from the claim's own signed command, read back
// for exactly this fence's execution, generation and command and verified
// as the claim verified it, never from anything in the request. Every
// failure leaves the renewal itself successful and the worker with the
// token it holds: the next renewal tries again, and a token that expires
// in between makes the worker refuse public requests with
// egress_proxy_expired, as before.
func (s *Server) renewEgressProxy(ctx context.Context, fence runtimedomain.Fence, heldExpiresAtUnixMillis int64, leaseExpiresAt time.Time) *runtimev1.WorkerEgressProxyV1 {
	proxy := s.config.WorkerEgressProxy
	if heldExpiresAtUnixMillis <= 0 || !proxy.renews() {
		return nil
	}
	if !proxy.renewalWanted(time.UnixMilli(heldExpiresAtUnixMillis), proxy.clock(), leaseExpiresAt) {
		return nil
	}
	command, err := s.claimedCommand(ctx, fence)
	if err != nil {
		slog.WarnContext(ctx, "worker egress proxy token not re-issued on lease renewal",
			slog.String("execution_id", fence.ExecutionID), slog.Any("error", err))
		return nil
	}
	route, err := proxy.renewedRoute(command, heldExpiresAtUnixMillis, leaseExpiresAt)
	if err != nil {
		slog.WarnContext(ctx, "worker egress proxy token not re-issued on lease renewal",
			slog.String("execution_id", fence.ExecutionID), slog.Any("error", err))
		return nil
	}
	return route
}

// errClaimedCommandMismatch is a stored command that does not name the
// fence it was read for.
var errClaimedCommandMismatch = errors.New("the claimed command does not match the renewed fence")

// claimedCommand reads and verifies the signed command fence was claimed
// under.
func (s *Server) claimedCommand(ctx context.Context, fence runtimedomain.Fence) (*runtimev1.WorkerCommandV1, error) {
	raw, err := s.config.WorkerEgressProxy.Commands.ReadClaimedCommandEnvelope(ctx, fence.ExecutionID, fence.Generation, fence.CommandID)
	if err != nil {
		return nil, err
	}
	var envelope runtimev1.SignedWorkerCommandEnvelopeV1
	if err := proto.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode the claimed command: %w", err)
	}
	command, err := s.verifier.Verify(ctx, &envelope)
	if err != nil {
		return nil, fmt.Errorf("verify the claimed command: %w", err)
	}
	if command.GetExecutionId() != fence.ExecutionID ||
		command.GetGeneration() != fence.Generation ||
		command.GetCommandId() != fence.CommandID {
		return nil, errClaimedCommandMismatch
	}
	return command, nil
}

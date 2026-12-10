package control

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/runtoken"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// WorkerEgressMinter signs egress proxy run tokens (egresstoken.Minter).
type WorkerEgressMinter interface {
	Mint(executionID string, projectID int64, allowlist []string, ttl time.Duration) (string, error)
	MintOpen(executionID string, projectID int64, ttl time.Duration) (string, error)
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
	// DefaultTTL is the token lifetime of a command without a deadline.
	// Zero means one hour.
	DefaultTTL time.Duration
	now        func() time.Time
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
	now := time.Now
	if p.now != nil {
		now = p.now
	}
	issued := now()
	ttl := p.tokenTTL(command, issued, leaseExpiresAt)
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

// tokenTTL is the time to the command's deadline, at least the lease and at
// most runtoken.MaxLifetime. A command without a usable deadline gets
// DefaultTTL.
func (p *WorkerEgressProxy) tokenTTL(command *runtimev1.WorkerCommandV1, issued, leaseExpiresAt time.Time) time.Duration {
	ttl := p.DefaultTTL
	if ttl <= 0 {
		ttl = time.Hour
	}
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

func commandProjectID(command *runtimev1.WorkerCommandV1) (int64, error) {
	projectID, err := strconv.ParseInt(command.GetResourceProjectId(), 10, 64)
	if err != nil || projectID <= 0 {
		return 0, errors.New("the command names no project")
	}
	return projectID, nil
}

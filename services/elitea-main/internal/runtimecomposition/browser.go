package runtimecomposition

import (
	"errors"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/egresstoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/control"
)

// newBrowserContextResolver builds the runtime-context `browser` field
// (ADR-0049, #1596). It reuses the workspace runtime's egress proxy URL and
// run-token minter: the browser reaches the network only through that
// proxy. It returns a nil interface (never a typed nil) without a content
// pool.
func newBrowserContextResolver(dependencies Dependencies) (storage.BrowserContextResolver, error) {
	if dependencies.ContentPool == nil {
		return nil, nil
	}
	sources, err := repos.NewBrowserRuntimeSources(dependencies.ContentPool)
	if err != nil {
		return nil, err
	}
	egress := browserruntime.Egress{ProxyURL: dependencies.Workspace.Egress.ProxyURL}
	// egresstoken.Minter signs both token kinds; a minter that cannot sign
	// an open token is left out, so every browser run reads "no signing key".
	// A typed nil *egresstoken.Minter is no minter.
	if minter, ok := dependencies.Workspace.Egress.Minter.(browserruntime.Minter); ok && !isTypedNilMinter(minter) {
		egress.Minter = minter
	}
	logger := dependencies.Logger
	if logger == nil {
		logger = slog.Default()
	}
	resolver := browserruntime.NewResolver(sources, sources, sources, sources, egress, logger)
	if resolver == nil {
		return nil, nil
	}
	return resolver, nil
}

func isTypedNilMinter(minter browserruntime.Minter) bool {
	typed, ok := minter.(*egresstoken.Minter)
	return minter == nil || (ok && typed == nil)
}

// errWorkerEgressProxyIncomplete is ELITEA_WORKER_EGRESS_PROXY on a
// deployment whose egress proxy URL or run-token signing key is missing.
var errWorkerEgressProxyIncomplete = errors.New("the worker egress proxy needs ELITEA_EGRESS_PROXY_URL and ELITEA_EGRESS_TOKEN_SIGNING_KEY_FILE")

// newWorkerEgressProxy builds the claim receipt's egress route (issue 2989).
// It reuses the workspace runtime's proxy URL and minter. Nil when the
// deployment does not route the worker through the proxy; an error when it
// asks to and cannot, so a worker is never left without a route its
// NetworkPolicy requires.
func newWorkerEgressProxy(workspace WorkspaceDependencies) (*control.WorkerEgressProxy, error) {
	if !workspace.WorkerEgressProxy {
		return nil, nil
	}
	minter, ok := workspace.Egress.Minter.(control.WorkerEgressMinter)
	if workspace.Egress.ProxyURL == "" || !ok || minter == nil {
		return nil, errWorkerEgressProxyIncomplete
	}
	if typed, isMinter := minter.(*egresstoken.Minter); isMinter && typed == nil {
		return nil, errWorkerEgressProxyIncomplete
	}
	return &control.WorkerEgressProxy{
		ProxyURL:   workspaceruntime.CanonicalProxyURL(workspace.Egress.ProxyURL),
		Minter:     minter,
		DefaultTTL: workspace.Egress.DefaultTurnWall,
	}, nil
}

package main

import (
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

// sealedSourceCIDRsEnv is the optional source network range of the sealed
// break-glass sign-in page (ADR-0059 R2.7b; the chart fills it from
// main.breakGlass.sealedSourceCidrs, R2.7c). A comma-separated list; empty
// admits every address (owner decision 4).
const sealedSourceCIDRsEnv = "ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS"

// sealedClientDigestLabel is the consumer label of the refusal events'
// client digest key under the signin_limiter purpose (internal/keys).
const sealedClientDigestLabel = "elitea-sealed-signin-client-digest-v1"

// sealedSignInComposition composes the sealed sign-in page (ADR-0059 R2.7b):
// the per-client attempt limiter, the client address resolver over the
// deployment's trusted proxy list, and the optional source range. The router
// adds the store and mounts the page only when every control of an elevation
// is composed (internal/api/sealed_signin.go).
//
// It answers nil, with a log line, where no sealed session could be read:
// without a pool or without server-side browser sessions (sessions is false;
// a deployment with no single sign-on plane has no identity provider to
// lose, and its Form sign-in is the way in). An invalid CIDR stops the boot.
func sealedSignInComposition(
	getenv func(string) string, pool *pgxpool.Pool, sessions bool, limiterKeys *keys.Purpose,
	authDocumentCIDRs []string, logger *slog.Logger,
) (*api.SealedSignInComposition, error) {
	ranges := splitEnvList(getenv(sealedSourceCIDRsEnv))
	// A typo in the range stops the boot rather than hiding the page.
	if _, err := browserauth.ParseSealedSourceCIDRs(ranges); err != nil {
		return nil, fmt.Errorf("%s: %w", sealedSourceCIDRsEnv, err)
	}
	proxies := append(splitEnvList(getenv(trustedProxyCIDRsEnv)), authDocumentCIDRs...)
	clients, err := browserauth.NewClientAddressResolver(proxies)
	if err != nil {
		return nil, fmt.Errorf("%s / trusted_proxy_cidrs: %w", trustedProxyCIDRsEnv, err)
	}
	if pool == nil || !sessions || !limiterKeys.Configured() {
		logger.Info("break-glass: the sealed sign-in page is not mounted; it needs server-side browser sessions " +
			"(a single sign-on plane) and a database")
		return nil, nil
	}
	attempts, err := authcomposition.NewSingleSignOnAttemptAdmitter(pool,
		limiterKeys.Key(authcomposition.SingleSignOnAttemptKeyLabel), authcomposition.DefaultSingleSignOnAttemptsPerMinute)
	if err != nil {
		return nil, fmt.Errorf("compose the sealed sign-in attempt limiter: %w", err)
	}
	config := browserauth.SealedConfig{SourceCIDRs: ranges,
		ClientDigestKey: limiterKeys.Key(sealedClientDigestLabel), Logger: logger}
	if len(ranges) > 0 && len(proxies) == 0 {
		logger.Warn("break-glass: a sealed source range is set but no trusted proxy is; behind an ingress every "+
			"request has the ingress's address, so the range admits or refuses everyone",
			"range_env", sealedSourceCIDRsEnv, "proxy_env", trustedProxyCIDRsEnv)
	}
	logger.Info("break-glass: the sealed sign-in page is composed", "path", browserauth.SealedSignInPath,
		"source_range", len(ranges) > 0)
	return &api.SealedSignInComposition{Attempts: attempts, Clients: clients, Config: config}, nil
}

// sealedSourceRangeConfigured reports whether the sealed sign-in page has a
// source network range (ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS), for the
// access posture list (ADR-0059 R2.14b: a sealed path without a range is
// information, not a failure).
func sealedSourceRangeConfigured(getenv func(string) string) bool {
	return len(splitEnvList(getenv(sealedSourceCIDRsEnv))) > 0
}

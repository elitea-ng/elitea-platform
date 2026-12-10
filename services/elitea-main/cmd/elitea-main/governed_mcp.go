package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/governedmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	identityoidc "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/oidc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
)

// The governed MCP variables (#1123), one constant each so a search for a
// variable finds where it is read.
const (
	governedMCPInboundIssuerEnv    = "ELITEA_GOVERNED_MCP_INBOUND_ISSUER"
	governedMCPInboundJWKSURLEnv   = "ELITEA_GOVERNED_MCP_INBOUND_JWKS_URL"
	governedMCPInboundScopesEnv    = "ELITEA_GOVERNED_MCP_INBOUND_SCOPES"
	governedMCPInboundUserClaimEnv = "ELITEA_GOVERNED_MCP_INBOUND_USER_CLAIM"
	governedMCPInboundOAuthOnlyEnv = "ELITEA_GOVERNED_MCP_INBOUND_OAUTH_ONLY"
	governedMCPOAuthEnabledEnv     = "ELITEA_GOVERNED_MCP_OAUTH_ENABLED"
	governedMCPAllowDCREnv         = "ELITEA_GOVERNED_MCP_ALLOW_DYNAMIC_REGISTRATION"
)

// governedMCP is the governed MCP composition (ADR-0039, issue #1123):
// the inbound resource server and the outbound MCP OAuth service with its
// authorization references. Every field is nil with the flag off.
type governedMCP struct {
	Inbound    *v2mcp.GovernedInbound
	Outbound   *governedmcp.Service
	References *governedmcp.References
}

// authorizations is the broker's reference minter: a real nil when
// outbound MCP OAuth is not composed, never a nil pointer in the interface.
func (g governedMCP) authorizations() provideroauth.AuthorizationReferences {
	if g.References == nil {
		return nil
	}
	return g.References
}

// governedMCPAtBoot builds governed MCP. Flag off: nothing is read or
// built, so MCP authentication, routes and responses are unchanged and no
// metadata route mounts. Flag on:
//
//   - inbound, with ELITEA_GOVERNED_MCP_INBOUND_ISSUER set: the RFC 9728
//     metadata, the resource_metadata challenge and audience-checked tokens.
//     ELITEA_GOVERNED_MCP_INBOUND_JWKS_URL is then required, as is an https
//     DEPLOYMENT_URL (the resource URI cannot follow Host).
//   - outbound, with ELITEA_GOVERNED_MCP_OAUTH_ENABLED=true: remote MCP
//     OAuth held in provider OAuth custody and released by the broker. It
//     needs DEPLOYMENT_URL and the vault master key, and reaches every
//     server through egressGuard.
//
// A partial or malformed configuration refuses boot.
func governedMCPAtBoot(
	admission profile.Admission,
	lookup func(string) (string, bool),
	pool *pgxpool.Pool,
	masterKey func() (*vaultkey.Ring, error),
	publicOrigin string,
	egressGuard *egress.Guard,
	logger *slog.Logger,
) (governedMCP, error) {
	if !admission.Governed() {
		return governedMCP{}, nil
	}
	get := func(name string) string {
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	flag := func(name string) (bool, error) {
		raw := get(name)
		if raw == "" {
			return false, nil
		}
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return false, fmt.Errorf("%s must be true or false", name)
		}
		return value, nil
	}
	var out governedMCP
	origin := strings.TrimSuffix(publicOrigin, "/")

	if issuer := get(governedMCPInboundIssuerEnv); issuer != "" {
		jwksURL := get(governedMCPInboundJWKSURLEnv)
		if jwksURL == "" {
			return governedMCP{}, fmt.Errorf("%s needs %s", governedMCPInboundIssuerEnv, governedMCPInboundJWKSURLEnv)
		}
		oauthOnly, err := flag(governedMCPInboundOAuthOnlyEnv)
		if err != nil {
			return governedMCP{}, err
		}
		keys, err := identityoidc.NewRemoteKeySet(identityoidc.RemoteKeySetConfig{
			JWKSURL: jwksURL, SupportedSigningAlgorithms: []string{"RS256", "ES256", "PS256"},
		}, nil)
		if err != nil {
			return governedMCP{}, fmt.Errorf("%s: %w", governedMCPInboundJWKSURLEnv, err)
		}
		verifier, err := v2mcp.NewOAuthVerifier(v2mcp.OAuthVerifierConfig{
			Issuers:        map[string]coreoidc.KeySet{issuer: keys},
			RequiredScopes: strings.Fields(get(governedMCPInboundScopesEnv)),
			UserClaim:      get(governedMCPInboundUserClaimEnv),
		})
		if err != nil {
			return governedMCP{}, err
		}
		users, err := v2mcp.NewPostgresInboundUsers(pool)
		if err != nil {
			return governedMCP{}, err
		}
		out.Inbound, err = v2mcp.NewGovernedInbound(v2mcp.GovernedInboundConfig{
			PublicOrigin: origin, Verifier: verifier, Users: users, OAuthOnly: oauthOnly, Logger: logger,
		})
		if err != nil {
			return governedMCP{}, err
		}
		logger.Info("governed MCP inbound OAuth enabled", "issuer", issuer, "oauth_only", oauthOnly)
	}

	enabled, err := flag(governedMCPOAuthEnabledEnv)
	if err != nil || !enabled {
		return out, err
	}
	if !strings.HasPrefix(origin, "https://") {
		return governedMCP{}, errors.New("governed MCP OAuth needs an https DEPLOYMENT_URL for its redirect URI and client metadata")
	}
	allowDCR, err := flag(governedMCPAllowDCREnv)
	if err != nil {
		return governedMCP{}, err
	}
	out.Outbound, err = governedmcp.New(governedmcp.Config{
		RedirectURI:              origin + provideroauth.CallbackPathPrefix + governedmcp.ProviderType + provideroauth.CallbackPathSuffix,
		ClientMetadataURL:        origin + governedmcp.ClientMetadataPath,
		AllowDynamicRegistration: allowDCR,
		// The MCP OAuth proxies' guard (ELITEA_MCP_OAUTH_EGRESS_ALLOWLIST):
		// the tenant's server names the authorization server Main calls.
		// Its refusals are reported as the governed MCP surface.
		Guard: egressGuard.WithSurface(egress.SurfaceGovernedMCP),
	})
	if err != nil {
		return governedMCP{}, err
	}
	if masterKey == nil {
		return governedMCP{}, errors.New("governed MCP OAuth needs the vault master key")
	}
	ring, err := masterKey()
	if err != nil || ring == nil {
		return governedMCP{}, errors.New("governed MCP OAuth needs the vault master key (ELITEA_VAULT_KEYRING_FILE or SECRETS_MASTER_KEY)")
	}
	if out.References, err = governedmcp.NewReferences(ring, 0); err != nil {
		return governedMCP{}, err
	}
	logger.Info("governed MCP outbound OAuth enabled", "dynamic_registration", allowDCR)
	return out, nil
}

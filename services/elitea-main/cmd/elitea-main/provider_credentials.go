package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/credentialgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

// ProviderCredentialServiceClientsEnv lists the workload identities admitted
// to elitea.gateway.v1.ProviderCredentialService on the platform listener
// (issue #2973): the LLM gateway's. Empty serves no such service.
const ProviderCredentialServiceClientsEnv = credentialgrpc.ClientsEnv

// credentialGrantMinter is the minter of the credential grant every
// GatewayService call carries, or nil when the deployment has no vault key
// ring (the development opt-out): with no key there is no secret to resolve,
// and a nil minter attaches no grant. Returned as the interface, never a
// typed nil.
func credentialGrantMinter(ring *vaultkey.Ring, logger *slog.Logger) (llmproxy.CredentialGrantMinter, error) {
	if ring == nil {
		if logger != nil {
			logger.Warn("no vault key ring: gateway calls carry no credential grant, so the provider credential service resolves nothing",
				"service", "elitea.gateway.v1.ProviderCredentialService")
		}
		return nil, nil
	}
	minter, err := gatewaygrant.NewMinter(ring)
	if err != nil {
		return nil, fmt.Errorf("compose the credential grant minter: %w", err)
	}
	return minter, nil
}

// withProviderCredentials appends the provider credential service when
// ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS names someone; otherwise
// services are returned unchanged. A list that names someone without the
// database is a configuration error rather than a service that refuses every
// call. Without the vault key ring (the development opt-out) nothing is
// served: there is no grant key.
//
// The vault loader is built here and owned by the returned cleanup: it holds
// its own copy of the ring.
func withProviderCredentials(
	services []runtimegrpc.PlatformService,
	raw string,
	pool *pgxpool.Pool,
	ring *vaultkey.Ring,
	publicProjectID objectids.ProjectID,
	logger *slog.Logger,
) ([]runtimegrpc.PlatformService, func(), error) {
	noop := func() {}
	clients, ok, err := optionalAllowlist(ProviderCredentialServiceClientsEnv, raw)
	if err != nil || !ok {
		return services, noop, err
	}
	if pool == nil {
		return nil, noop, fmt.Errorf("%s names clients but elitea-main has no database", ProviderCredentialServiceClientsEnv)
	}
	if ring == nil {
		// The development opt-out (ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS): no key,
		// so no grant is minted and none could verify. The service stays
		// unregistered rather than refusing the boot of an install the chart
		// renders with its default identity.
		if logger != nil {
			logger.Warn("provider credential service not served: elitea-main has no vault key ring",
				"setting", ProviderCredentialServiceClientsEnv)
		}
		return services, noop, nil
	}
	if !publicProjectID.Valid() {
		return nil, noop, errors.New("the provider credential service needs the public project id")
	}
	rows, err := credentialgrpc.NewPostgresRows(pool)
	if err != nil {
		return nil, noop, err
	}
	vaults, err := storage.NewPostgresSecretVaultLoader(pool, ring)
	if err != nil {
		return nil, noop, fmt.Errorf("compose the provider credential vault loader: %w", err)
	}
	verifier, err := gatewaygrant.NewVerifier(ring)
	if err != nil {
		vaults.Destroy()
		return nil, noop, fmt.Errorf("compose the credential grant verifier: %w", err)
	}
	server, err := credentialgrpc.NewServer(credentialgrpc.Config{
		Rows: rows, Vaults: vaults, Grants: verifier, Clients: clients,
		PublicProjectID: publicProjectID, Logger: logger,
		HostsRequirement: func(ctx context.Context) (bool, error) {
			return platformconfig.LoadRequireSecretHosts(ctx, pool)
		},
		PublicProjectFor: func(ctx context.Context, value string) (objectids.ProjectID, string, error) {
			stored, err := upgradesettings.Load(ctx, pool)
			if err != nil {
				return objectids.ProjectID{}, "", err
			}
			numbers, err := upgradesettings.LoadProjectNumbers(ctx, pool)
			if err != nil {
				return objectids.ProjectID{}, "", err
			}
			return upgradesettings.PublicProjectFor(value, publicProjectID, stored, numbers)
		},
	})
	if err != nil {
		vaults.Destroy()
		return nil, noop, err
	}
	return append(services, server.PlatformService()), vaults.Destroy, nil
}

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/nativepolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicorigin"
)

// nativeAuthComposition is the native authorization server's boot-time state
// (ADR-0025 WP2). Every field is nil without a pool.
type nativeAuthComposition struct {
	registry  *nativeauth.Registry
	store     *nativeauth.Store
	validator *nativeauth.AccessValidator
}

// apiTokens is the validator for the API group as a nil INTERFACE when absent:
// a typed nil pointer boxed into apimw.TokenValidator would read as configured
// (#86).
func (n nativeAuthComposition) apiTokens() apimw.TokenValidator {
	if n.validator == nil {
		return nil
	}
	return n.validator
}

// policy is the ONE cached native client policy (ADR-0025 WP4) the router
// shares between discovery, the token response, the 426 gate and the admin
// save that invalidates it. Built here, once, like the brand resolver. The
// registry is passed as a nil INTERFACE when absent (#86).
func (n nativeAuthComposition) policy(pool *pgxpool.Pool) *nativepolicy.Service {
	var clients nativepolicy.Clients
	if n.registry != nil {
		clients = n.registry
	}
	return nativepolicy.New(pool, clients)
}

// revokeAdminMCPOnSwitchOff revokes every session of the administration MCP
// endpoint when agentic administration is switched off (ADR-0064 section 9).
// The endpoint and the token endpoint read the setting on every request, so
// they are closed whether or not this ran. It can fail after the save has
// committed; revokeAdminMCPBeforeSwitchOn then removes what is left. The boot flag
// runs no hook: the sessions stay refused while it is set.
func revokeAdminMCPOnSwitchOff(store *nativeauth.Store, logger *slog.Logger) agenticadmin.Hook {
	return func(ctx context.Context, narrowing agenticadmin.Narrowing) error {
		if store == nil || !narrowing.EnabledOff {
			return nil
		}
		revoked, err := store.RevokeAudience(ctx, nativeauth.AdminMCPPath)
		if err != nil {
			return fmt.Errorf("revoke the administration MCP sessions: %w", err)
		}
		logger.InfoContext(ctx, "agentic administration was switched off; its sessions are revoked", "sessions", revoked)
		return nil
	}
}

// revokeAdminMCPBeforeSwitchOn revokes every session that a failed switch-off
// left, inside the save that turns the setting on: no session from before a
// switch-off ever works again. An error keeps the setting off.
func revokeAdminMCPBeforeSwitchOn(store *nativeauth.Store) agenticadmin.EnableHook {
	return func(ctx context.Context, tx pgx.Tx) error {
		if store == nil {
			return nil
		}
		_, err := store.RevokeAudienceTx(ctx, tx, nativeauth.AdminMCPPath)
		return err
	}
}

// revokeCodingOnSwitchOff revokes every session of a coding resource that the
// coding_clients section just closed (ADR-0064 A2.11): the project MCP
// sessions of every project, or the model endpoint's. Administration sessions
// and the other resource are untouched. The resources read the section on every
// call, so they are closed whether or not this ran; it can fail after the save
// has committed, and revokeCodingBeforeSwitchOn then removes what is left.
func revokeCodingOnSwitchOff(store *nativeauth.Store, logger *slog.Logger) codingclients.Hook {
	return func(ctx context.Context, narrowing codingclients.Narrowing) error {
		if store == nil {
			return nil
		}
		var errs []error
		for _, kind := range narrowing.Kinds() {
			revoked, err := store.RevokeKind(ctx, kind)
			if err != nil {
				errs = append(errs, fmt.Errorf("revoke the %s sessions: %w", kind, err))
				continue
			}
			logger.InfoContext(ctx, "a coding resource was switched off; its sessions are revoked",
				"resource", string(kind), "sessions", revoked)
		}
		return errors.Join(errs...)
	}
}

// revokeCodingBeforeSwitchOn revokes every session of a resource that a save is
// about to open, inside that save: no session from before a switch-off ever
// works again. An error keeps the resource closed.
func revokeCodingBeforeSwitchOn(store *nativeauth.Store) codingclients.EnableHook {
	return func(ctx context.Context, tx pgx.Tx, opening codingclients.Opening) error {
		if store == nil {
			return nil
		}
		for _, kind := range opening.Kinds() {
			if _, err := store.RevokeKindTx(ctx, tx, kind); err != nil {
				return err
			}
		}
		return nil
	}
}

// errNativeNeedsPublicOrigin is coordinator decision 9: once any native client
// is registered, the issuer must be the configured public origin, never one
// derived from a request.
var errNativeNeedsPublicOrigin = errors.New(
	"a native client is registered but " + publicorigin.Env + " is not set: " +
		"set it to this deployment's public origin (the issuer every native sign-in carries)")

// nativeAuthFromEnv reads the token lifetimes (ELITEA_NATIVE_*), the file layer
// (NATIVE_CLIENTS_PATH) and, when a client is registered in either layer,
// requires DEPLOYMENT_URL. Any unparsable value refuses boot and names its
// variable.
func nativeAuthFromEnv(
	ctx context.Context,
	getenv func(string) string,
	pool *pgxpool.Pool,
	publicOrigin string,
	admission nativeauth.ResourceAdmission,
	logger *slog.Logger,
) (nativeAuthComposition, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cfg, err := nativeauth.ConfigFromEnv(getenv)
	if err != nil {
		return nativeAuthComposition{}, err
	}
	// The audiences of the `mcp`-kind clients (ADR-0064): none without a
	// public origin.
	cfg.Resources = nativeauth.NewResources(publicOrigin)
	cfg.Admission = admission
	// The idle time and the cap of a coding session are the section's, at
	// the moment the session is made.
	cfg.Lifetimes = codingclients.LifetimeSource{}
	fileClients, err := nativeauth.LoadClientsFile(getenv(nativeauth.NativeClientsPathEnv))
	if err != nil {
		return nativeAuthComposition{}, err
	}
	if pool == nil {
		if len(fileClients) > 0 {
			logger.Warn("NATIVE_CLIENTS_PATH is set but no database is configured; native sign-in is not served")
		}
		return nativeAuthComposition{}, nil
	}
	store := nativeauth.NewStore(pool, cfg)
	if publicOrigin == "" {
		registered := len(fileClients) > 0
		if !registered {
			hasRows, probeErr := store.HasDBClients(ctx)
			if probeErr != nil {
				// A database that cannot answer this at boot cannot serve
				// the token endpoint either; say so and keep booting, the
				// authorize route refuses with 503 while the origin is unset.
				logger.Warn("could not check for registered native clients at boot", "err", probeErr)
			}
			registered = hasRows
		}
		if registered {
			return nativeAuthComposition{}, fmt.Errorf("%w", errNativeNeedsPublicOrigin)
		}
	}
	if len(fileClients) > 0 {
		logger.Info("native clients file layer loaded", "clients", len(fileClients))
	}
	return nativeAuthComposition{
		registry:  nativeauth.NewRegistry(fileClients, pool),
		store:     store,
		validator: nativeauth.NewAccessValidator(pool),
	}, nil
}

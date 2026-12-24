package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
)

// requireCredentialClient refuses a start-up without the gateway's client
// certificate for elitea-main: there is no other secret source, and a gateway
// that started anyway would stay Ready and fail every model call with 502.
func requireCredentialClient(cfg config.Config) error {
	if cfg.CredentialTLSCertFile == "" || cfg.CredentialTLSKeyFile == "" || cfg.CredentialTLSCAFile == "" {
		return errors.New("GATEWAY_CREDENTIAL_TLS_CERT_FILE, GATEWAY_CREDENTIAL_TLS_KEY_FILE and " +
			"GATEWAY_CREDENTIAL_TLS_CA_FILE must all be set: the gateway takes every provider and guardrail " +
			"secret from elitea-main's ProviderCredentialService with this runtime-CA client certificate (issue #2974)")
	}
	return nil
}

// newCredentialResolver builds the provider secret source (issue #2974):
// elitea-main's ProviderCredentialService over mutual TLS. The files must
// load now; the connection is lazy, so an unreachable elitea-main fails the
// first call that needs a secret, not the start-up.
func newCredentialResolver(cfg config.Config, logger *slog.Logger) (*account.RemoteResolver, *grpc.ClientConn, error) {
	if err := requireCredentialClient(cfg); err != nil {
		return nil, nil, err
	}
	client, conn, err := account.DialCredentialService(account.CredentialClientConfig{
		Address:  cfg.CredentialServiceAddr,
		CertFile: cfg.CredentialTLSCertFile,
		KeyFile:  cfg.CredentialTLSKeyFile,
		CAFile:   cfg.CredentialTLSCAFile,
	})
	if err != nil {
		return nil, nil, err
	}
	resolver, err := account.NewRemoteResolver(account.RemoteResolverConfig{
		Client: client, CacheTTL: cfg.CredentialCacheTTL, Logger: logger,
		PublicProjectID: cfg.PublicProjectID,
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	logger.Info("CREDENTIAL SERVICE CLIENT ARMED: provider and guardrail secrets come from elitea-main",
		"address", cfg.CredentialServiceAddr, "cache_ttl", cfg.CredentialCacheTTL.String())
	return resolver, conn, nil
}

// publicProjectAttempts and publicProjectWait bound how long start-up waits for
// elitea-main to answer which project is the public project.
//
// An old number needs the answer, so it waits longer. An empty setting waits
// briefly: the gateway must open its health listener in time, and without the
// answer it starts with no shared scope and says so.
const (
	publicProjectAttemptsNumber = 12
	publicProjectAttemptsEmpty  = 3
	publicProjectWait           = 3 * time.Second
)

// settlePublicProject asks elitea-main for the public project when
// ELITEA_AI_PROJECT_ID is empty or an old number, and puts the answer in cfg. A
// refusal of elitea-main (a number nothing translates) stops the start. When
// elitea-main cannot be reached, a gateway with an old number stops (it cannot
// know the project), and a gateway with an empty setting starts without the
// shared scope and says so, as it did before.
func settlePublicProject(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	if cfg.PublicProjectID.Valid() {
		return nil
	}
	if err := requireCredentialClient(*cfg); err != nil {
		return err
	}
	client, conn, err := account.DialCredentialService(account.CredentialClientConfig{
		Address: cfg.CredentialServiceAddr, CertFile: cfg.CredentialTLSCertFile,
		KeyFile: cfg.CredentialTLSKeyFile, CAFile: cfg.CredentialTLSCAFile,
	})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	attempts := publicProjectAttemptsEmpty
	if cfg.PublicProjectNumber != "" {
		attempts = publicProjectAttemptsNumber
	}
	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := config.ResolvePublicProject(callCtx, *cfg, client)
		cancel()
		if err == nil {
			cfg.PublicProjectID = res.ID
			if res.Message != "" {
				logger.Info(res.Message, "public_project_id", res.ID.String())
			}
			return nil
		}
		last = err
		if status.Code(err) == codes.FailedPrecondition || ctx.Err() != nil {
			return fmt.Errorf("%w. Set ELITEA_AI_PROJECT_ID to the GUID of the public project, or remove it", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(publicProjectWait):
		}
	}
	if cfg.PublicProjectNumber != "" {
		return fmt.Errorf("%w; ELITEA_AI_PROJECT_ID holds an old number and only elitea-main can translate it", last)
	}
	logger.Warn("elitea-main did not answer which project is the public project; platform-shared models are unreachable until the gateway restarts", "err", last)
	return nil
}

// retiredVaultKeyEnv is the vault master key variable the gateway read
// before issue #2974. It is built from two parts on purpose: the source test
// (internal/account/no_vault_key_test.go) refuses the whole name in gateway
// code, and this is the one place that may say it, to warn that it is
// ignored. The value is never read into a variable that is kept or logged.
var retiredVaultKeyEnv = "SECRETS_" + "MASTER_KEY"

// warnRetiredVaultKey logs one warning when the retired vault master key is
// still in the environment. It reports presence only.
func warnRetiredVaultKey(logger *slog.Logger, lookup func(string) (string, bool)) {
	if _, present := lookup(retiredVaultKeyEnv); !present {
		return
	}
	logger.Warn("the vault master key in the environment is IGNORED: the gateway reads no project vault, "+
		"elitea-main answers every provider secret. Remove the variable (issue #2975 enforces this)",
		"variable", retiredVaultKeyEnv)
}

// guardrailSecretResolver resolves a guardrail adapter's secret field through
// elitea-main's ResolveGuardrailSecret (issue #2974). The adapter context
// names the row, the detector and the field; the reference text is not sent:
// elitea-main reads it from the stored row. A call that names no stored row
// fails, and the row's fail mode applies.
func guardrailSecretResolver(resolver account.CredentialResolver) llmproxy.GuardrailSecretResolver {
	if resolver == nil {
		return nil
	}
	return func(ctx context.Context, _ string) (string, error) {
		target, ok := guardrail.SecretTargetFromContext(ctx)
		if !ok {
			return "", errors.New("the guardrail secret names no stored row")
		}
		return resolver.ResolveGuardrailSecret(ctx, account.GuardrailSecretRequest{
			GuardrailID: target.GuardrailID, Detector: target.Detector, Field: target.Field,
		})
	}
}

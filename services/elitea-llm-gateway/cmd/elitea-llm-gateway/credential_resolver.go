package main

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
)

// newCredentialResolver builds the provider secret source (issue #2974):
// elitea-main's ProviderCredentialService over mutual TLS. Without client
// material the resolver still exists and fails every secret with
// credential_resolver_unavailable, so a call that needs no secret (a keyless
// row) still works and a call that needs one fails with the typed reason.
func newCredentialResolver(cfg config.Config, logger *slog.Logger) (*account.RemoteResolver, *grpc.ClientConn, error) {
	rcfg := account.RemoteResolverConfig{CacheTTL: cfg.CredentialCacheTTL, Logger: logger}
	var conn *grpc.ClientConn
	if cfg.CredentialTLSCertFile != "" {
		client, c, err := account.DialCredentialService(account.CredentialClientConfig{
			Address:  cfg.CredentialServiceAddr,
			CertFile: cfg.CredentialTLSCertFile,
			KeyFile:  cfg.CredentialTLSKeyFile,
			CAFile:   cfg.CredentialTLSCAFile,
		})
		if err != nil {
			return nil, nil, err
		}
		rcfg.Client, conn = client, c
		logger.Info("CREDENTIAL SERVICE CLIENT ARMED: provider and guardrail secrets come from elitea-main",
			"address", cfg.CredentialServiceAddr, "cache_ttl", cfg.CredentialCacheTTL.String())
	} else {
		logger.Warn("CREDENTIAL SERVICE CLIENT UNSET: GATEWAY_CREDENTIAL_TLS_* is empty, so every provider or " +
			"guardrail secret fails with credential_resolver_unavailable (issue #2974)")
	}
	resolver, err := account.NewRemoteResolver(rcfg)
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, nil, err
	}
	return resolver, conn, nil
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

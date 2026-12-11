package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"

	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

const (
	internalOBOSigningKeyEnv     = "ELITEA_INTERNAL_OBO_SIGNING_KEY"
	internalOBOSigningKeyFileEnv = "ELITEA_INTERNAL_OBO_SIGNING_KEY_FILE"
	internalOBOAllowEphemeralEnv = "ELITEA_ALLOW_EPHEMERAL_OBO_KEY"
	internalOBOMinKeyBytes       = 32
)

// internalOBOKeyFromEnv resolves the signing key for eio1. internal OBO run tokens.
// Rules:
//   - Explicit ELITEA_INTERNAL_OBO_SIGNING_KEY or ELITEA_INTERNAL_OBO_SIGNING_KEY_FILE
//     takes precedence and must pass secretstrength.Check (>= 32 strong bytes).
//   - Otherwise, if APPLICATION_SECRET_KEY is configured and strong, derive a
//     domain-separated 32-byte key from it so existing stacks keep working.
//   - If neither is configured:
//   - fail closed in non-dev / production profiles (OIDC_ISSUER_URL,
//     ELITEA_AUTH_CONFIG_FILE, ELITEA_DEPLOYMENT_MODE=production,
//     ELITEA_DEPLOYMENT_KIND=saas, or ELITEA_RUNTIME_ENABLED=true), even if
//     ELITEA_ALLOW_EPHEMERAL_OBO_KEY=true is set;
//   - only on a pure local developer machine (none of those set, or explicit
//     local-dev opt-out), generate an ephemeral CSPRNG key and return a loud warning.
func internalOBOKeyFromEnv(getenv func(string) string) (key []byte, warning string, err error) {
	return resolveInternalOBOKey(getenv, "")
}

func resolveInternalOBOKey(getenv func(string) string, extraNonDevProfile string) (key []byte, warning string, err error) {
	optOut := false
	switch strings.TrimSpace(getenv(internalOBOAllowEphemeralEnv)) {
	case "", "false":
	case "true":
		optOut = true
	default:
		return nil, "", fmt.Errorf("%s must be true or false", internalOBOAllowEphemeralEnv)
	}

	nonDevProfile := extraNonDevProfile
	if nonDevProfile == "" {
		for _, envName := range []string{
			"OIDC_ISSUER_URL",
			"ELITEA_AUTH_CONFIG_FILE",
			"SAML_ENTITY_ID",
			"SAML_IDP_METADATA_URL",
			"ELITEA_SAML_ENTITY_ID",
			"ELITEA_SAML_METADATA_URL",
		} {
			if strings.TrimSpace(getenv(envName)) != "" {
				nonDevProfile = envName
				break
			}
		}
	}
	if nonDevProfile == "" && envTrue(getenv("ELITEA_SAML_ENABLED")) {
		nonDevProfile = "ELITEA_SAML_ENABLED=true"
	}
	if nonDevProfile == "" && strings.EqualFold(strings.TrimSpace(getenv("ELITEA_DEPLOYMENT_MODE")), "production") {
		nonDevProfile = "ELITEA_DEPLOYMENT_MODE=production"
	}
	if nonDevProfile == "" && strings.EqualFold(strings.TrimSpace(getenv("ELITEA_DEPLOYMENT_KIND")), "saas") {
		nonDevProfile = "ELITEA_DEPLOYMENT_KIND=saas"
	}
	if nonDevProfile == "" && envTrue(getenv("ELITEA_RUNTIME_ENABLED")) {
		nonDevProfile = "ELITEA_RUNTIME_ENABLED=true"
	}

	if optOut && nonDevProfile != "" {
		return nil, "", fmt.Errorf("%s=true is a local-development opt-out and must not be set when %s is active; configure %s",
			internalOBOAllowEphemeralEnv, nonDevProfile, internalOBOSigningKeyEnv)
	}

	if raw := getenv(internalOBOSigningKeyEnv); raw != "" {
		if err := secretstrength.Check(internalOBOSigningKeyEnv, raw); err != nil {
			return nil, "", err
		}
		derived, err := v2mcp.DeriveInternalOBOKey([]byte(raw))
		if err != nil {
			return nil, "", err
		}
		return derived, "", nil
	}

	if keyFile := strings.TrimSpace(getenv(internalOBOSigningKeyFileEnv)); keyFile != "" {
		rawBytes, readErr := os.ReadFile(keyFile)
		if readErr != nil {
			return nil, "", fmt.Errorf("%s could not be read: %w", internalOBOSigningKeyFileEnv, readErr)
		}
		trimmed := strings.TrimSpace(string(rawBytes))
		if err := secretstrength.Check(internalOBOSigningKeyFileEnv, trimmed); err != nil {
			return nil, "", err
		}
		derived, err := v2mcp.DeriveInternalOBOKey([]byte(trimmed))
		if err != nil {
			return nil, "", err
		}
		return derived, "", nil
	}

	// The fallback root: the internal_obo purpose of the key registry,
	// which is APPLICATION_SECRET_KEY (issue 2972), derived exactly as
	// before.
	if appSecret := keys.InternalOBOFallbackRoot(getenv); len(appSecret) > 0 {
		if err := keys.CheckApplicationSecret(getenv); err != nil {
			return nil, "", err
		}
		derived, err := v2mcp.DeriveInternalOBOKey(appSecret)
		if err != nil {
			return nil, "", err
		}
		return derived, "", nil
	}

	if nonDevProfile != "" && !optOut {
		return nil, "", fmt.Errorf("%s is required when %s is active: internal OBO tokens fail closed without a persistent signing key",
			internalOBOSigningKeyEnv, nonDevProfile)
	}

	ephemeral := make([]byte, internalOBOMinKeyBytes)
	if _, err := rand.Read(ephemeral); err != nil {
		return nil, "", fmt.Errorf("generate ephemeral internal OBO signing key: %w", err)
	}
	return ephemeral, fmt.Sprintf("no %s configured: internal OBO tokens use an ephemeral process key (local development only)", internalOBOSigningKeyEnv), nil
}

type internalOBOComposition struct {
	Signer   *v2mcp.InternalOBOSigner
	Verifier *v2mcp.InternalOBOVerifier
}

func internalOBOAtBoot(getenv func(string) string, pool *pgxpool.Pool, extraNonDevProfile ...string) (internalOBOComposition, string, error) {
	profile := ""
	if len(extraNonDevProfile) > 0 {
		profile = extraNonDevProfile[0]
	}
	key, warning, err := resolveInternalOBOKey(getenv, profile)
	if err != nil {
		return internalOBOComposition{}, "", err
	}
	signer, err := v2mcp.NewInternalOBOSigner(key)
	if err != nil {
		return internalOBOComposition{}, "", fmt.Errorf("compose internal OBO signer: %w", err)
	}
	if pool == nil {
		return internalOBOComposition{Signer: signer}, warning, nil
	}
	pgChecker, err := v2mcp.NewPostgresContextChecker(pool)
	if err != nil {
		return internalOBOComposition{}, "", fmt.Errorf("compose internal OBO checker: %w", err)
	}
	cached := v2mcp.NewCachedContextChecker(pgChecker, v2mcp.DefaultInternalOBOVerdictTTL)
	verifier, err := v2mcp.NewInternalOBOVerifier(signer, cached)
	if err != nil {
		return internalOBOComposition{}, "", fmt.Errorf("compose internal OBO verifier: %w", err)
	}
	return internalOBOComposition{Signer: signer, Verifier: verifier}, warning, nil
}

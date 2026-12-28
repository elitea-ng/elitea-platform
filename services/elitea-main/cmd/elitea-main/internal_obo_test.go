package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func strongTestOBOSecret(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func TestInternalOBOKeyFromEnvFailClosedInNonDevProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"oidc_missing_key", map[string]string{"OIDC_ISSUER_URL": "https://idp.example.com"}},
		{"auth_file_missing_key", map[string]string{"ELITEA_AUTH_CONFIG_FILE": "/etc/elitea/auth.yml"}},
		{"production_mode_missing_key", map[string]string{"ELITEA_DEPLOYMENT_MODE": "production"}},
		{"saas_kind_missing_key", map[string]string{"ELITEA_DEPLOYMENT_KIND": "saas"}},
		{"runtime_enabled_missing_key", map[string]string{"ELITEA_RUNTIME_ENABLED": "true"}},
		{"saml_entity_missing_key", map[string]string{"SAML_ENTITY_ID": "https://sp.example.com/saml"}},
		{"saml_enabled_missing_key", map[string]string{"ELITEA_SAML_ENABLED": "true"}},
		{"ephemeral_opt_out_refused_in_production", map[string]string{
			"ELITEA_DEPLOYMENT_MODE":         "production",
			"ELITEA_ALLOW_EPHEMERAL_OBO_KEY": "true",
		}},
		{"weak_explicit_key_refused", map[string]string{
			"ELITEA_INTERNAL_OBO_SIGNING_KEY": "changeme-too-short",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := internalOBOKeyFromEnv(envMap(tc.env)); err == nil {
				t.Fatalf("expected fail-closed startup error for %s, got nil", tc.name)
			}
		})
	}
}

func TestInternalOBOKeyFromEnvAcceptsStrongExplicitKeyAndFile(t *testing.T) {
	secret := strongTestOBOSecret(t)
	key, warn, err := internalOBOKeyFromEnv(envMap(map[string]string{
		"OIDC_ISSUER_URL":                 "https://idp.example.com",
		"ELITEA_INTERNAL_OBO_SIGNING_KEY": secret,
	}))
	if err != nil || warn != "" || len(key) < internalOBOMinKeyBytes {
		t.Fatalf("explicit key: len=%d warn=%q err=%v", len(key), warn, err)
	}

	keyPath := filepath.Join(t.TempDir(), "obo.key")
	if err := os.WriteFile(keyPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFromFile, warnFile, err := internalOBOKeyFromEnv(envMap(map[string]string{
		"ELITEA_DEPLOYMENT_MODE":               "production",
		"ELITEA_INTERNAL_OBO_SIGNING_KEY_FILE": keyPath,
	}))
	if err != nil || warnFile != "" || string(keyFromFile) != string(key) {
		t.Fatalf("key file: match=%v warn=%q err=%v", string(keyFromFile) == string(key), warnFile, err)
	}

	// Local dev without flags emits a warning and generates an ephemeral 32-byte key.
	ephemeralKey, devWarn, err := internalOBOKeyFromEnv(envMap(map[string]string{}))
	if err != nil || len(ephemeralKey) < internalOBOMinKeyBytes || !strings.Contains(devWarn, "ephemeral") {
		t.Fatalf("dev fallback: len=%d warn=%q err=%v", len(ephemeralKey), devWarn, err)
	}
}

type bootRuntimeAuthorizer struct {
	auth storage.RuntimeContextAuthorization
}

func (a bootRuntimeAuthorizer) AuthorizeRuntimeContext(context.Context, storage.ContentClaim) (storage.RuntimeContextAuthorization, error) {
	return a.auth, nil
}

type bootActorIssuer struct{}

func (bootActorIssuer) MintActorToken(context.Context, objectids.UserID) (string, error) {
	return "pat_boot_41", nil
}

type bootTokenValidator struct{}

func (bootTokenValidator) ValidateToken(context.Context, string) (auth.User, error) {
	return auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041", TokenID: "00000000-0000-0000-0000-000000000009", AuthType: "token"}, nil
}

type bootSecretsReader struct{}

func (bootSecretsReader) ResolveProjectSecretsHeaderValue(context.Context, objectids.ProjectID) (string, error) {
	return "", nil
}

func TestInternalOBOAtBootSignerWiresIntoEliteaClientTokenService(t *testing.T) {
	secret := strongTestOBOSecret(t)
	comp, _, err := internalOBOAtBoot(envMap(map[string]string{
		"ELITEA_DEPLOYMENT_MODE":          "production",
		"ELITEA_INTERNAL_OBO_SIGNING_KEY": secret,
	}), nil)
	if err != nil || comp.Signer == nil {
		t.Fatalf("internalOBOAtBoot failed: %v", err)
	}
	svc, err := storage.NewEliteaClientTokenService(
		bootRuntimeAuthorizer{auth: storage.RuntimeContextAuthorization{
			ResourceProjectID: objectids.ProjectIDFromTestNumber(7),
			ActorID:           "00000000-0000-0000-0000-000000000041",
			Initiator:         "user",
			LeaseExpiresAt:    time.Now().UTC().Add(5 * time.Minute),
		}},
		bootActorIssuer{},
		bootTokenValidator{},
		bootSecretsReader{},
	)
	if err != nil {
		t.Fatal(err)
	}
	svc.WithInternalOBO(comp.Signer)

	ctxOut, err := svc.ResolveAccepting(context.Background(), storage.ContentClaim{
		ClaimID:     "claim-boot-1",
		ExecutionID: "exec-boot-1",
		Generation:  2,
		FenceToken:  []byte("1"),
	}, storage.RuntimeContextAccept{InternalRunToken: true})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := comp.Signer.Verify(ctxOut.InternalRunToken)
	if err != nil {
		t.Fatalf("minted boot token verify failed: %v", err)
	}
	if claims.ActorUserID != objectids.UserIDFromTestNumber(41) || claims.ProjectID != objectids.ProjectIDFromTestNumber(7) || claims.Ctx != "exec-boot-1" || claims.Epoch != 2 {
		t.Fatalf("unexpected minted claims: %+v", claims)
	}
	if !claims.AllowsOperation(v2mcp.OBOOpBuild) || !claims.AllowsOperation(v2mcp.OBOOpRead) || !claims.AllowsOperation(v2mcp.OBOOpRun) {
		t.Fatalf("expected standard claim OBO ops, got %v", claims.AllowedOperations)
	}
}

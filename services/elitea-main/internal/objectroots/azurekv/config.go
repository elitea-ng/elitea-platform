// Package azurekv is the root of the project keys in an Azure Key Vault key
// (ADR-0063, decision 3): the wrapKey and unwrapKey operations of the Key Vault
// REST API on one RSA key, with RSA-OAEP-256.
//
// An RSA key has no context or additional authenticated data, so the project
// and the key version are bound in another way: what the vault wraps is the
// project key followed by the 32 byte SHA-256 digest of the binding. The digest
// is not a secret and no key is involved: it catches a wrapped key that was
// copied to another project or version, which opens in the vault and is then
// refused here, before anything is returned. It does not protect against
// somebody who can write to the database and has the public key, who can wrap a
// key of their own with the right digest; AES in a Managed HSM or another
// provider binds the context in the service.
//
// This is a small client of the documented API, and not the azkeys client
// module. The request shapes are those of the Key Vault REST reference for
// wrapKey and unwrapKey: POST {vault}/keys/{name}/{version}/wrapkey with
// alg and a base64url value.
//
// Credentials are those of the workload: Microsoft Entra Workload Identity on
// AKS (the service account token that the webhook projects, with
// AZURE_CLIENT_ID, AZURE_TENANT_ID and AZURE_FEDERATED_TOKEN_FILE). A client
// secret or certificate is not read.
package azurekv

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// The environment of the provider.
const (
	EnvKeyID = "ELITEA_OBJECT_ENCRYPTION_AZUREKV_KEY_ID"
	EnvScope = "ELITEA_OBJECT_ENCRYPTION_AZUREKV_SCOPE"
)

// EnvNames lists every variable of the provider.
var EnvNames = []string{EnvKeyID, EnvScope}

// DefaultScope is the token scope of Key Vault in the public cloud.
const DefaultScope = "https://vault.azure.net/.default"

// ErrInvalidConfig refuses the start. Its text names the variable, never a value.
var ErrInvalidConfig = errors.New("object encryption azurekv configuration is invalid")

var keyPath = regexp.MustCompile(`^/keys/([A-Za-z0-9-]{1,127})/([0-9a-f]{32})$`)

// Config is the validated configuration.
type Config struct {
	// KeyID is the identifier of the key version: https://<vault>/keys/<name>/<version>.
	KeyID string
	// Vault is the base URL of the vault.
	Vault *url.URL
	Scope string
	// Allow is ELITEA_OBJECT_ENCRYPTION_EGRESS_ALLOWLIST.
	Allow []string
}

// Configured reports whether any variable of the provider is set.
func Configured(lookup func(string) (string, bool)) bool {
	for _, name := range EnvNames {
		if value, ok := lookup(name); ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

// ConfigFromEnv reads and validates the configuration. The key is named with
// its version: a new version is a change of this value, and the rows that the
// old version wrapped keep opening, because each names the version it used.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	if lookup == nil {
		return Config{}, errors.New("object encryption azurekv: an environment lookup is required")
	}
	get := func(name string) string {
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	id, err := url.Parse(get(EnvKeyID))
	if get(EnvKeyID) == "" || err != nil || id.Scheme != "https" || id.Host == "" || id.User != nil ||
		id.RawQuery != "" || id.Fragment != "" || !keyPath.MatchString(id.Path) {
		return Config{}, fmt.Errorf("%w: %s must be https://<vault host>/keys/<name>/<version>", ErrInvalidConfig, EnvKeyID)
	}
	allow, err := objectroots.AllowlistFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}
	// Host names are case-insensitive: compare and send them in lower case.
	id.Host = strings.ToLower(id.Host)
	cfg := Config{KeyID: id.String(), Vault: &url.URL{Scheme: "https", Host: id.Host}, Scope: get(EnvScope), Allow: allow}
	if cfg.Scope == "" {
		cfg.Scope = DefaultScope
	}
	if !strings.HasPrefix(cfg.Scope, "https://") || !strings.HasSuffix(cfg.Scope, "/.default") {
		return Config{}, fmt.Errorf("%w: %s must look like https://vault.azure.net/.default", ErrInvalidConfig, EnvScope)
	}
	return cfg, nil
}

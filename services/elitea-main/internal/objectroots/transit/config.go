// Package transit is the root of the project keys in an OpenBao or Vault Transit
// engine (ADR-0063, decision 3). Every project key is encrypted by one named
// Transit key, which was made with derived=true, and the project and the key
// version are the context of the call, so a wrapped key that is copied to
// another project or version does not open.
//
// The request shapes are those of the OpenBao Transit API documentation:
// POST /v1/<mount>/encrypt/<name> with plaintext and context (both base64),
// and POST /v1/<mount>/decrypt/<name> with ciphertext and context. associated_data
// is not used: the rewrap endpoint takes a context but no associated data, so a
// ciphertext made with it could not be moved to a new key version by Transit itself.
//
// Elitea needs the capability "update" on encrypt/<name> and decrypt/<name> and
// nothing else: no create (encrypt with create would make a missing key), no
// export, backup, config, rotate or delete. See the chart's values.yaml.
package transit

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore/vault"
)

// The environment of the provider. The connection (address, CA, login, token
// file, namespace) falls back to the ELITEA_SECRETSTORE_VAULT_* variables of the
// credential store when the variable here is empty, so one OpenBao connection
// can serve both. The role has no fallback: this root has its own role and its
// own policy.
const (
	EnvAddr       = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_ADDR"
	EnvCAFile     = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_CA_FILE"
	EnvAuthMethod = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_AUTH_METHOD"
	EnvAuthMount  = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_AUTH_MOUNT"
	EnvTokenFile  = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_TOKEN_FILE"
	EnvNamespace  = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_NAMESPACE"
	EnvRole       = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_ROLE"
	EnvMount      = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_MOUNT"
	EnvKey        = "ELITEA_OBJECT_ENCRYPTION_TRANSIT_KEY"
)

// EnvNames lists every variable of the provider.
var EnvNames = []string{EnvAddr, EnvCAFile, EnvAuthMethod, EnvAuthMount, EnvTokenFile, EnvNamespace, EnvRole, EnvMount, EnvKey}

// The fallbacks.
var fallback = map[string]string{
	EnvAddr: vault.EnvAddr, EnvCAFile: vault.EnvCAFile, EnvAuthMethod: vault.EnvAuthMethod,
	EnvAuthMount: vault.EnvAuthMount, EnvTokenFile: vault.EnvTokenFile, EnvNamespace: vault.EnvNamespace,
}

// The defaults of the two names that the ADR fixes.
const (
	DefaultMount = "transit"
	DefaultKey   = "elitea-object-store"
)

var (
	mountPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}(/[A-Za-z0-9][A-Za-z0-9_-]{0,63}){0,3}$`)
	namePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// ErrInvalidConfig refuses the start. Its text names the variable, never a value.
var ErrInvalidConfig = errors.New("object encryption transit configuration is invalid")

// Config is the validated configuration.
type Config struct {
	Vault vault.Config
	Role  string
	Mount string
	Key   string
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

// ConfigFromEnv reads and validates the configuration. There is no default for
// the address, the CA, the login and the role: a half configuration is refused.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	if lookup == nil {
		return Config{}, errors.New("object encryption transit: an environment lookup is required")
	}
	get := func(name string) string {
		if value, _ := lookup(name); strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
		if other := fallback[name]; other != "" {
			value, _ := lookup(other)
			return strings.TrimSpace(value)
		}
		return ""
	}
	bad := func(name, why string) (Config, error) {
		return Config{}, fmt.Errorf("%w: %s %s", ErrInvalidConfig, name, why)
	}
	var cfg Config
	addr, err := url.Parse(get(EnvAddr))
	if get(EnvAddr) == "" || err != nil || addr.Host == "" || addr.User != nil || addr.RawQuery != "" ||
		addr.Fragment != "" || (addr.Path != "" && addr.Path != "/") {
		return bad(EnvAddr, "must be an https://host[:port] URL")
	}
	if addr.Scheme != "https" {
		return bad(EnvAddr, "must use https; TLS is mandatory")
	}
	addr.Path = ""
	cfg.Vault.Addr = addr
	caFile := get(EnvCAFile)
	if caFile == "" {
		return bad(EnvCAFile, "is required")
	}
	if cfg.Vault.CAPEM, err = os.ReadFile(caFile); err != nil || len(cfg.Vault.CAPEM) == 0 { // #nosec G304 -- operator-configured path.
		return bad(EnvCAFile, "is not a readable file")
	}
	switch method := vault.AuthMethod(get(EnvAuthMethod)); method {
	case vault.AuthJWT, vault.AuthKubernetes:
		cfg.Vault.AuthMethod = method
	default:
		return bad(EnvAuthMethod, `must be "jwt" or "kubernetes"`)
	}
	if cfg.Vault.AuthMount = get(EnvAuthMount); !mountPattern.MatchString(cfg.Vault.AuthMount) {
		return bad(EnvAuthMount, "is required and must be a mount path")
	}
	if cfg.Vault.TokenFile = get(EnvTokenFile); cfg.Vault.TokenFile == "" {
		return bad(EnvTokenFile, "is required")
	}
	if info, statErr := os.Stat(cfg.Vault.TokenFile); statErr != nil || info.IsDir() {
		return bad(EnvTokenFile, "is not a readable file")
	}
	if cfg.Vault.Namespace = get(EnvNamespace); cfg.Vault.Namespace != "" && !mountPattern.MatchString(cfg.Vault.Namespace) {
		return bad(EnvNamespace, "must be a namespace path")
	}
	if cfg.Role = get(EnvRole); !namePattern.MatchString(cfg.Role) {
		return bad(EnvRole, "is required (letters, digits, _ and -)")
	}
	if cfg.Mount = get(EnvMount); cfg.Mount == "" {
		cfg.Mount = DefaultMount
	}
	if !mountPattern.MatchString(cfg.Mount) {
		return bad(EnvMount, "must be a mount path")
	}
	if cfg.Key = get(EnvKey); cfg.Key == "" {
		cfg.Key = DefaultKey
	}
	if !namePattern.MatchString(cfg.Key) {
		return bad(EnvKey, "must be a key name (letters, digits, _ and -)")
	}
	if cfg.Allow, err = objectroots.AllowlistFromEnv(lookup); err != nil {
		return Config{}, err
	}
	guard, err := objectroots.Guard(addr, cfg.Allow)
	if err != nil {
		return bad(EnvAddr, "has no usable host")
	}
	cfg.Vault.DialContext = guard.DialContext
	return cfg, nil
}

// Package gcpkms is the root of the project keys in a Google Cloud KMS key
// (ADR-0063, decision 3): the encrypt and decrypt methods of the Cloud KMS REST
// API on one symmetric key. The project, the key version and the purpose are the
// additionalAuthenticatedData, so a wrapped key that is copied to another project
// or version does not open. The CRC32C checksums that the API offers are sent
// and checked in both directions.
//
// This is a small client of the documented API, and not the Cloud KMS client
// library, which would add a module with the whole gRPC stack. The request
// shapes are those of the Cloud KMS REST reference for
// projects.locations.keyRings.cryptoKeys.encrypt and .decrypt.
//
// Credentials are those of the workload: GKE Workload Identity (the metadata
// server of the node) or a workload identity federation file. A service account
// key file is refused.
package gcpkms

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
	EnvKey      = "ELITEA_OBJECT_ENCRYPTION_GCPKMS_KEY"
	EnvEndpoint = "ELITEA_OBJECT_ENCRYPTION_GCPKMS_ENDPOINT"
)

// EnvNames lists every variable of the provider.
var EnvNames = []string{EnvKey, EnvEndpoint}

// DefaultEndpoint is the global API host.
const DefaultEndpoint = "https://cloudkms.googleapis.com"

// ErrInvalidConfig refuses the start. Its text names the variable, never a value.
var ErrInvalidConfig = errors.New("object encryption gcpkms configuration is invalid")

// keyName is the resource name of a crypto key. A crypto key version is not
// accepted as the configured key: encrypt on the key uses the primary version,
// and the response names the version that was used.
var keyName = regexp.MustCompile(`^projects/[A-Za-z0-9:._-]{1,100}/locations/[a-z0-9-]{1,40}/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63}$`)

// Config is the validated configuration.
type Config struct {
	// Key is projects/*/locations/*/keyRings/*/cryptoKeys/*.
	Key      string
	Endpoint *url.URL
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

// ConfigFromEnv reads and validates the configuration.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	if lookup == nil {
		return Config{}, errors.New("object encryption gcpkms: an environment lookup is required")
	}
	get := func(name string) string {
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	allow, err := objectroots.AllowlistFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Key: get(EnvKey), Allow: allow}
	if !keyName.MatchString(cfg.Key) {
		return Config{}, fmt.Errorf("%w: %s must be projects/<project>/locations/<location>/keyRings/<ring>/cryptoKeys/<key>", ErrInvalidConfig, EnvKey)
	}
	raw := get(EnvEndpoint)
	if raw == "" {
		raw = DefaultEndpoint
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return Config{}, fmt.Errorf("%w: %s must be an https://host[:port] URL", ErrInvalidConfig, EnvEndpoint)
	}
	endpoint.Path = ""
	cfg.Endpoint = endpoint
	return cfg, nil
}

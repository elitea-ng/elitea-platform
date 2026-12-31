// Package awskms is the root of the project keys in an AWS KMS key (ADR-0063,
// decision 3): the Encrypt and Decrypt operations of the KMS JSON API on one
// symmetric key. The project, the key version and the purpose are the encryption
// context, so a wrapped key that is copied to another project or version does
// not open (InvalidCiphertextException).
//
// This is a small client of the documented API, and not the AWS SDK's KMS
// package: the platform already holds the SDK core, which gives the credential
// chain and the SigV4 signer, and a client for two operations is smaller than a
// new module with its own endpoint rules. The request shapes are those of the
// AWS KMS API Reference for Encrypt and Decrypt: POST / with X-Amz-Target
// TrentService.Encrypt or TrentService.Decrypt and content type
// application/x-amz-json-1.1.
//
// Credentials are those of the workload: IRSA (a web identity token),
// EKS Pod Identity (the container credentials endpoint) or an EC2 instance role.
// A static access key in the environment or a profile is refused.
package awskms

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
	EnvKeyID    = "ELITEA_OBJECT_ENCRYPTION_AWSKMS_KEY_ID"
	EnvEndpoint = "ELITEA_OBJECT_ENCRYPTION_AWSKMS_ENDPOINT"
)

// EnvNames lists every variable of the provider.
var EnvNames = []string{EnvKeyID, EnvEndpoint}

// ErrInvalidConfig refuses the start. Its text names the variable, never a value.
var ErrInvalidConfig = errors.New("object encryption awskms configuration is invalid")

var keyARN = regexp.MustCompile(`^arn:(aws|aws-cn|aws-us-gov):kms:([a-z0-9-]{4,30}):[0-9]{12}:(key/[A-Za-z0-9-]{1,64}|alias/[A-Za-z0-9/_-]{1,256})$`)

// Config is the validated configuration.
type Config struct {
	// KeyID is the ARN of the KMS key, or of an alias of it.
	KeyID string
	// Region is the region of the key, read from its ARN.
	Region string
	// Endpoint is the URL of the KMS API.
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

// ConfigFromEnv reads and validates the configuration. The key must be given as
// an ARN: it names the partition, the region and the account, so a name that
// is an alias in another account can not be meant by mistake.
func ConfigFromEnv(lookup func(string) (string, bool)) (Config, error) {
	if lookup == nil {
		return Config{}, errors.New("object encryption awskms: an environment lookup is required")
	}
	get := func(name string) string {
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	match := keyARN.FindStringSubmatch(get(EnvKeyID))
	if match == nil {
		return Config{}, fmt.Errorf("%w: %s must be the ARN of the KMS key or of its alias", ErrInvalidConfig, EnvKeyID)
	}
	allow, err := objectroots.AllowlistFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{KeyID: match[0], Region: match[2], Allow: allow}
	if raw := get(EnvEndpoint); raw != "" {
		endpoint, err := url.Parse(raw)
		if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil ||
			endpoint.RawQuery != "" || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
			return Config{}, fmt.Errorf("%w: %s must be an https://host[:port] URL", ErrInvalidConfig, EnvEndpoint)
		}
		endpoint.Path = ""
		cfg.Endpoint = endpoint
		return cfg, nil
	}
	suffix := "amazonaws.com"
	if match[1] == "aws-cn" {
		suffix = "amazonaws.com.cn"
	}
	cfg.Endpoint = &url.URL{Scheme: "https", Host: "kms." + cfg.Region + "." + suffix}
	return cfg, nil
}

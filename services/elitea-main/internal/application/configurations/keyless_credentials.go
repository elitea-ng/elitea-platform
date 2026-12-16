package configurations

import (
	"regexp"
	"strings"
)

// keyless_credentials.go — the `auth_mode` field of a provider credential.
//
// A credential in "workload_identity" mode holds NO key. The LLM gateway signs
// in to the provider with its own Google identity (GKE Workload Identity)
// instead. That identity belongs to the PLATFORM, so only a platform provider
// may use it: a row in the public project, shared, written through the admin
// providers surface. The gateway enforces the same rule on every read
// (services/elitea-llm-gateway/internal/account/workload_identity.go); the
// write side refuses early so that an operator sees the reason on save and not
// as a refused chat later.

const (
	// CredentialAuthModeField is the `data` key that selects the mode.
	CredentialAuthModeField = "auth_mode"
	// CredentialTokenAudienceField is the optional AI DIAL ID-token audience.
	CredentialTokenAudienceField = "token_audience"
	// CredentialAuthModeKey is the default: the row holds a key.
	CredentialAuthModeKey = "key"
	// CredentialAuthModeWorkloadIdentity uses the gateway's Google identity.
	CredentialAuthModeWorkloadIdentity = "workload_identity"
)

// The keyless fields of issue #3887. The gateway exchanges its own identity
// with the model's cloud using them; none is a secret.
const (
	CredentialAWSRoleARNField           = "aws_role_arn"
	CredentialAWSRoleSessionNameField   = "aws_role_session_name"
	CredentialAzureTenantIDField        = "azure_tenant_id"
	CredentialAzureClientIDField        = "azure_client_id"
	CredentialVertexWIFProviderField    = "vertex_workload_identity_provider"
	CredentialVertexServiceAccountField = "vertex_service_account"
)

// KeylessOnlyFields are the `data` keys that mean something only in the
// keyless mode.
var KeylessOnlyFields = []string{
	CredentialTokenAudienceField,
	CredentialAWSRoleARNField, CredentialAWSRoleSessionNameField,
	CredentialAzureTenantIDField, CredentialAzureClientIDField,
	CredentialVertexWIFProviderField, CredentialVertexServiceAccountField,
}

// keylessCredentialKeyFields maps each type that supports the keyless mode to
// the key field that the mode replaces. vertex_ai and ai_dial use the
// gateway's Google identity (#1340); amazon_bedrock and azure_open_ai
// exchange the gateway's identity for short-lived credentials (#3887).
var keylessCredentialKeyFields = map[string]string{
	"vertex_ai":      "vertex_credentials",
	"ai_dial":        "api_key",
	"amazon_bedrock": "aws_secret_access_key",
	"azure_open_ai":  "api_key",
}

// The formats of the keyless fields. Each value goes into a URL or a signed
// request the gateway builds, so each is a strict pattern; the gateway
// (internal/workloadidentity/validate.go) checks the same patterns again.
var keylessFieldPatterns = map[string]*regexp.Regexp{
	CredentialAWSRoleARNField:         regexp.MustCompile(`^arn:aws(-us-gov)?:iam::\d{12}:role/[\w+=,.@/-]{1,512}$`),
	CredentialAWSRoleSessionNameField: regexp.MustCompile(`^[\w+=,.@-]{2,64}$`),
	CredentialAzureTenantIDField:      guidPattern,
	CredentialAzureClientIDField:      guidPattern,
	CredentialVertexWIFProviderField: regexp.MustCompile(
		`^(//iam\.googleapis\.com/)?projects/\d{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$`),
	CredentialVertexServiceAccountField: regexp.MustCompile(`^[a-z0-9-]{1,63}@[a-z0-9-]{1,63}\.iam\.gserviceaccount\.com$`),
	"aws_region_name":                   regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d{1,2}$`),
}

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// keylessFieldsByType are the keyless fields each type reads; required lists
// the ones the keyless mode cannot work without on any gateway source.
var keylessFieldsByType = map[string]struct{ optional, required []string }{
	"amazon_bedrock": {
		optional: []string{CredentialAWSRoleARNField, CredentialAWSRoleSessionNameField},
		required: []string{"aws_region_name"},
	},
	"azure_open_ai": {optional: []string{CredentialAzureTenantIDField, CredentialAzureClientIDField}},
	"vertex_ai":     {optional: []string{CredentialVertexWIFProviderField, CredentialVertexServiceAccountField}},
}

// InvalidKeylessField returns the first keyless field of `data` that is
// missing (when required) or malformed for configType, and "" when all are
// valid. An empty string or the "-" no-value marker counts as absent. Which
// optional fields a deployment needs depends on the gateway's source, which
// only the gateway knows; it refuses a missing one by name.
func InvalidKeylessField(configType string, data map[string]any) string {
	fields := keylessFieldsByType[configType]
	check := func(field string, required bool) bool {
		raw, present := data[field]
		value, isString := raw.(string)
		if present && raw != nil && !isString {
			return false
		}
		value = strings.TrimSpace(value)
		if value == "" || value == "-" {
			return !required
		}
		if field == "aws_region_name" && strings.HasPrefix(value, "cn-") {
			return false
		}
		return keylessFieldPatterns[field].MatchString(value)
	}
	for _, f := range fields.required {
		if !check(f, true) {
			return f
		}
	}
	for _, f := range fields.optional {
		if !check(f, false) {
			return f
		}
	}
	return ""
}

// KeylessCredentialKeyField returns the key field the keyless mode replaces
// for configType, and false for a type that has no keyless mode.
func KeylessCredentialKeyField(configType string) (string, bool) {
	field, ok := keylessCredentialKeyFields[configType]
	return field, ok
}

// CredentialAuthMode reads `data.auth_mode`. An absent, null or empty value is
// the key mode. ok is false for any other value, and the caller must refuse
// it: an unknown mode read as "key" would be a silent fallback.
func CredentialAuthMode(data map[string]any) (mode string, ok bool) {
	raw, present := data[CredentialAuthModeField]
	if !present || raw == nil {
		return CredentialAuthModeKey, true
	}
	value, isString := raw.(string)
	if !isString {
		return "", false
	}
	switch strings.TrimSpace(value) {
	case "", CredentialAuthModeKey:
		return CredentialAuthModeKey, true
	case CredentialAuthModeWorkloadIdentity:
		return CredentialAuthModeWorkloadIdentity, true
	default:
		return "", false
	}
}

// refuseCurrentKeylessCredential is the project-scope rule of the mutation
// service. This service serves the PROJECT routes only, so a keyless mode is
// always refused here. The admin providers surface writes through the
// compatibility handler, which has the platform-write marker.
//
// It reads `auth_mode` of the two keyless types only: a toolkit or MCP
// configuration may carry an `auth_mode` of its own with another meaning.
func refuseCurrentKeylessCredential(typeName string, data map[string]any) error {
	if _, keyless := KeylessCredentialKeyField(typeName); !keyless {
		return nil
	}
	mode, ok := CredentialAuthMode(data)
	if !ok {
		return currentMutationFieldError(CurrentConfigurationMutationInvalid, "data."+CredentialAuthModeField)
	}
	if mode == CredentialAuthModeWorkloadIdentity {
		return currentMutationFieldError(CurrentConfigurationMutationPlatformOnly, "data."+CredentialAuthModeField)
	}
	return nil
}

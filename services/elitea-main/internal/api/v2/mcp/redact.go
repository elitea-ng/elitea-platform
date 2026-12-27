package mcp

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialscan"

// The credential scan lives in internal/domain/credentialscan, so the MCP
// builder and the AI draft routes share one copy.

// maxSecretScanDepth is the depth past which the scan fails closed.
const maxSecretScanDepth = credentialscan.MaxScanDepth

// RedactSecretFields masks every secret-looking field of value.
func RedactSecretFields(value any) any { return credentialscan.RedactSecretFields(value) }

// RedactCredentialString masks credential material inside one text.
func RedactCredentialString(text string) string { return credentialscan.RedactCredentialString(text) }

// ContainsCredentialMaterial returns the dotted path of the first credential
// material found in value.
func ContainsCredentialMaterial(value any) (string, bool) {
	return credentialscan.ContainsCredentialMaterial(value)
}

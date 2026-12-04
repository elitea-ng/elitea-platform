package mcp

import (
	"strings"
	"unicode"
)

const (
	// redactedSecretMask replaces sensitive values returned in trace steps,
	// read snapshots, and builder summaries.
	redactedSecretMask = "****"

	// maxSecretScanDepth prevents stack blowups or quadratic amplification when
	// scanning deeply nested JSON values.
	maxSecretScanDepth = 16
)

var secretKeyWords = map[string]struct{}{
	"apikey":        {},
	"authorization": {},
	"bearer":        {},
	"cookie":        {},
	"credential":    {},
	"credentials":   {},
	"passphrase":    {},
	"passwd":        {},
	"password":      {},
	"secret":        {},
	"token":         {},
}

var secretKeyPairs = map[string]struct{}{
	"access:key":        {},
	"api:key":           {},
	"auth:token":        {},
	"client:secret":     {},
	"connection:string": {},
	"id:token":          {},
	"private:key":       {},
	"refresh:token":     {},
	"secret:key":        {},
	"webhook:secret":    {},
}

var secretHeaderNames = map[string]struct{}{
	"authorization":       {},
	"cookie":              {},
	"proxy-authorization": {},
	"set-cookie":          {},
	"x-api-key":           {},
	"x-auth-token":        {},
	"x-csrf-token":        {},
	"x-secret":            {},
}

var rawCredentialValuePrefixes = []string{
	"bearer ",
	"basic ",
	"eio1.",
	"er1.",
	"sk-",
	"ghp_",
	"gho_",
	"ghu_",
	"ghs_",
	"glpat-",
	"xoxb-",
	"xoxp-",
	"akia",
	"aiza",
	"-----begin ",
}

// isSecretReferenceValue returns true for vault placeholders like "{{secret.FOO}}".
func isSecretReferenceValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	return strings.HasPrefix(trimmed, "{{secret.") && strings.HasSuffix(trimmed, "}}")
}

// isSecretFieldName checks whether a field or map key carries credential semantics
// while avoiding false positives on neutral names such as primary_key or max_tokens.
func isSecretFieldName(key string) bool {
	if key == "" {
		return false
	}
	lowerKey := strings.ToLower(strings.TrimSpace(key))
	if _, ok := secretHeaderNames[lowerKey]; ok {
		return true
	}
	words := splitIdentifierWords(key)
	for i := range words {
		if _, ok := secretKeyWords[words[i]]; ok {
			return true
		}
		if i > 0 {
			if _, ok := secretKeyPairs[words[i-1]+":"+words[i]]; ok {
				return true
			}
		}
	}
	return false
}

// splitIdentifierWords tokenizes snake_case, kebab-case, camelCase, and ACRONYMCase
// keys into lowercase words without lookahead regexps.
func splitIdentifierWords(s string) []string {
	var words []string
	var cur []rune
	runes := []rune(s)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// looksLikeRawCredentialValue detects bearer/basic/token-prefixed strings that must
// never be smuggled in model tool calls or emitted unredacted in trace outputs.
func looksLikeRawCredentialValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || isSecretReferenceValue(trimmed) {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range rawCredentialValuePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// RedactSecretFields returns a deep copy of value with every secret-named field
// and raw credential string replaced by redactedSecretMask. Vault references
// ("{{secret.*}}") are preserved.
func RedactSecretFields(value any) any {
	return redactSecretValue(value, "", 0)
}

func redactSecretValue(value any, key string, depth int) any {
	if value == nil || depth > maxSecretScanDepth {
		return value
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			if (k == "name" || k == "secret_name") && isSecretKeyContext(k, v) {
				out[k] = v
				continue
			}
			out[k] = redactSecretValue(v, k, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = redactSecretValue(item, key, depth+1)
		}
		return out
	case string:
		if typed == "" || isSecretReferenceValue(typed) {
			return typed
		}
		if key != "" && isSecretFieldName(key) {
			return redactedSecretMask
		}
		if looksLikeRawCredentialValue(typed) {
			return redactedSecretMask
		}
		return typed
	default:
		return value
	}
}

func isSecretKeyContext(key string, value any) bool {
	if str, ok := value.(string); ok {
		return !looksLikeRawCredentialValue(str)
	}
	return false
}

// RedactCredentialString masks raw token prefixes inside arbitrary error or text strings.
func RedactCredentialString(text string) string {
	if text == "" {
		return ""
	}
	// Redact any inline eio1./er1. run tokens completely before returning to callers/LLM.
	parts := strings.Fields(text)
	changed := false
	for i, part := range parts {
		clean := strings.Trim(part, "\"'`,;()[]{}")
		lower := strings.ToLower(clean)
		if strings.HasPrefix(lower, "eio1.") || strings.HasPrefix(lower, "er1.") || strings.HasPrefix(lower, "sk-") || strings.HasPrefix(lower, "ghp_") {
			parts[i] = strings.Replace(part, clean, redactedSecretMask, 1)
			changed = true
		}
	}
	if !changed {
		return text
	}
	return strings.Join(parts, " ")
}

// ContainsCredentialMaterial walks value and returns the dotted field path of the
// first non-reference secret field value or raw credential prefix found.
func ContainsCredentialMaterial(value any) (string, bool) {
	return findCredentialMaterial(value, "", 0)
}

func findCredentialMaterial(value any, path string, depth int) (string, bool) {
	if value == nil || depth > maxSecretScanDepth {
		return "", false
	}
	switch typed := value.(type) {
	case map[string]any:
		for k, v := range typed {
			nextPath := k
			if path != "" {
				nextPath = path + "." + k
			}
			// Allow benign metadata/reference names like secret_name = "my_secret" unless it looks like a raw credential.
			if k == "secret_name" || k == "credential_name" {
				if str, ok := v.(string); ok && !looksLikeRawCredentialValue(str) {
					continue
				}
			}
			if foundPath, ok := findCredentialMaterial(v, nextPath, depth+1); ok {
				return foundPath, true
			}
		}
		return "", false
	case []any:
		for _, item := range typed {
			if foundPath, ok := findCredentialMaterial(item, path, depth+1); ok {
				return foundPath, true
			}
		}
		return "", false
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" || isSecretReferenceValue(trimmed) {
			return "", false
		}
		leafKey := path
		if idx := strings.LastIndex(path, "."); idx >= 0 {
			leafKey = path[idx+1:]
		}
		if leafKey != "" && isSecretFieldName(leafKey) {
			return path, true
		}
		if looksLikeRawCredentialValue(trimmed) {
			if path == "" {
				return "value", true
			}
			return path, true
		}
		return "", false
	default:
		return "", false
	}
}

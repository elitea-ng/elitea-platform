// Package credentialscan finds credential material in JSON-shaped values and
// masks it. It is the one check the MCP builder and the AI draft routes both
// use, so a draft and a builder write refuse the same text.
package credentialscan

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
)

const (
	// redactedSecretMask replaces sensitive values returned in trace steps,
	// read snapshots, and builder summaries.
	redactedSecretMask = "****"

	// MaxScanDepth prevents stack blowups or quadratic amplification when
	// scanning deeply nested JSON values.
	MaxScanDepth = 16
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
	"eio1.",
	"er1.",
	"elmrt_",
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

var (
	pemPrivateKeyRe    = regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 _-]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 _-]*PRIVATE KEY-----|\z)`)
	urlUserInfoRe      = regexp.MustCompile(`(?i)\b(https?|wss?|ftp|postgres(?:ql)?|mysql|redis|amqps?)://([^\s/"'@:]+):([^\s/@"']+)@`)
	authHeaderSchemeRe = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*:\s*(?:bearer|basic)\s+)(\{\{[^{}]+\}\}|[^\s"'` + "`" + `,;)}\]\\]+)`)
	authSchemeRe       = regexp.MustCompile(`(?i)\b(bearer|basic)\s+(\{\{[^{}]+\}\}|[^\s"'` + "`" + `,;)}\]\\]+)`)
	rawTokenInlineRe   = regexp.MustCompile(`(?i)\b(?:eio1\.|er1\.|elmrt_|sk-|ghp_|gho_|ghu_|ghs_|glpat-|xoxb-|xoxp-|akia|aiza)[A-Za-z0-9._+/=-]{3,}`)
)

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

// looksLikeCredentialPayloadForScheme requires free-text Bearer/Basic matches
// to look like real credential payloads so normal prose ("Basic usage", "bearer token flow")
// does not trigger false positives.
func looksLikeCredentialPayloadForScheme(scheme, candidate string) bool {
	trimmed := strings.TrimSpace(candidate)
	if trimmed == "" || trimmed == redactedSecretMask || isSecretReferenceValue(trimmed) {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range rawCredentialValuePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	switch strings.ToLower(scheme) {
	case "bearer":
		if strings.HasPrefix(trimmed, "eyJ") && strings.Contains(trimmed, ".") && len(trimmed) >= 16 {
			return true
		}
		if len(trimmed) < 20 {
			return false
		}
		var hasUpper, hasLower, hasDigit bool
		for _, r := range trimmed {
			switch {
			case r >= 'A' && r <= 'Z':
				hasUpper = true
			case r >= 'a' && r <= 'z':
				hasLower = true
			case r >= '0' && r <= '9':
				hasDigit = true
			}
		}
		return hasDigit || (hasUpper && hasLower) || strings.ContainsAny(trimmed, "+/=_")
	case "basic":
		if len(trimmed) < 8 {
			return false
		}
		for _, enc := range []*base64.Encoding{
			base64.StdEncoding,
			base64.RawStdEncoding,
			base64.URLEncoding,
			base64.RawURLEncoding,
		} {
			decoded, err := enc.DecodeString(trimmed)
			if err != nil || !bytesContainsPrintableColonPair(decoded) {
				continue
			}
			return true
		}
		return false
	default:
		return false
	}
}

func bytesContainsPrintableColonPair(decoded []byte) bool {
	colon := -1
	for i, b := range decoded {
		if b < 0x20 || b > 0x7e {
			return false
		}
		if b == ':' && colon < 0 {
			colon = i
		}
	}
	return colon > 0 && len(decoded) > colon+1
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
	for _, m := range authHeaderSchemeRe.FindAllStringSubmatch(trimmed, -1) {
		if len(m) == 3 && m[2] != redactedSecretMask && !isSecretReferenceValue(m[2]) {
			return true
		}
	}
	for _, m := range authSchemeRe.FindAllStringSubmatch(trimmed, -1) {
		if len(m) == 3 && looksLikeCredentialPayloadForScheme(m[1], m[2]) {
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
	if value == nil {
		return nil
	}
	// Fail closed beyond MaxScanDepth so deeply nested payloads never leak unredacted strings.
	if depth > MaxScanDepth {
		return redactedSecretMask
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
		return RedactCredentialString(typed)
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

// RedactCredentialString masks PEM private keys, HTTP/URL userinfo credentials,
// Bearer/Basic auth headers, and raw token prefixes anywhere inside arbitrary strings.
func RedactCredentialString(text string) string {
	if text == "" || isSecretReferenceValue(text) {
		return text
	}
	out := pemPrivateKeyRe.ReplaceAllString(text, redactedSecretMask)
	out = urlUserInfoRe.ReplaceAllString(out, "${1}://"+redactedSecretMask+"@")
	out = authHeaderSchemeRe.ReplaceAllStringFunc(out, func(match string) string {
		parts := authHeaderSchemeRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return redactedSecretMask
		}
		if isSecretReferenceValue(parts[2]) || parts[2] == redactedSecretMask {
			return match
		}
		return parts[1] + redactedSecretMask
	})
	out = authSchemeRe.ReplaceAllStringFunc(out, func(match string) string {
		parts := authSchemeRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return redactedSecretMask
		}
		if !looksLikeCredentialPayloadForScheme(parts[1], parts[2]) {
			return match
		}
		return parts[1] + " " + redactedSecretMask
	})
	out = rawTokenInlineRe.ReplaceAllString(out, redactedSecretMask)
	return out
}

// ContainsCredentialMaterial walks value and returns the dotted field path of the
// first non-reference secret field value or raw credential prefix found.
func ContainsCredentialMaterial(value any) (string, bool) {
	return findCredentialMaterial(value, "", 0)
}

func findCredentialMaterial(value any, path string, depth int) (string, bool) {
	if value == nil {
		return "", false
	}
	// Fail closed if nesting exceeds MaxScanDepth so smuggled secrets cannot hide past the bound.
	if depth > MaxScanDepth {
		if path == "" {
			return "max_depth_exceeded", true
		}
		return path, true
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
		if looksLikeRawCredentialValue(trimmed) || RedactCredentialString(trimmed) != trimmed {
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

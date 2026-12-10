package credentialshape

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// referencePattern matches one `{{secret.NAME}}` reference.
var referencePattern = regexp.MustCompile(`\{\{secret\.[A-Za-z0-9_]+\}\}`)

// schemeResidue is what may stand around a reference: an HTTP auth scheme
// word and spaces (`Bearer {{secret.token}}`).
var schemeResidue = regexp.MustCompile(`(?i)^\s*(bearer|basic|token|bot|apikey)?\s*$`)

// credentialPrefixes are the starts of common credentials that the platform
// secret rule set does not match on their own (its rules need a fixed length
// or an assignment). Each is followed by at least minPrefixTail characters
// of the token alphabet.
var credentialPrefixes = regexp.MustCompile(
	`^(?:sk-|sk_live_|sk_test_|rk_live_|pk_live_|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-|xox[abposr]-|` +
		`AKIA|ASIA|AIza|ya29\.|eyJ|hf_|npm_|pypi-|dop_v1_|SG\.|shpat_|ATATT|elnat_|elnrt_|elnac_)` +
		`[A-Za-z0-9_.+/=-]{12,}$`)

// IsSecretReference reports whether value holds only `{{secret.NAME}}`
// references, with at most an HTTP auth scheme word around them.
func IsSecretReference(value string) bool {
	if !referencePattern.MatchString(value) {
		return false
	}
	return schemeResidue.MatchString(referencePattern.ReplaceAllString(value, ""))
}

// CredentialValue reports whether a string value looks like a credential in
// plaintext: a finding of the platform secret rules, or a common credential
// prefix. An empty string and a vault reference are not.
func CredentialValue(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || IsSecretReference(trimmed) {
		return false
	}
	// A scheme word before a token (`Bearer ghp_...`) is read as the token.
	if fields := strings.Fields(trimmed); len(fields) == 2 && schemeResidue.MatchString(fields[0]) {
		trimmed = fields[1]
	}
	if credentialPrefixes.MatchString(trimmed) {
		return true
	}
	// ContainsSecret fails closed (true) on a value over its size bound or
	// not valid UTF-8. That holds for one token (a key or a key file) under a
	// secret key, which is not safe to store unread; text with spaces over
	// the bound is prose (notes, a description), judged on its bounded head
	// only, so a long description under `credential_notes` is kept.
	if len(trimmed) > mask.MaxInputBytes && strings.ContainsAny(trimmed, " \t\n") {
		return mask.ContainsSecret(boundedHead(trimmed))
	}
	return mask.ContainsSecret(trimmed)
}

// boundedHead is the longest valid UTF-8 prefix of text within the mask's
// bound.
func boundedHead(text string) string {
	head := text[:mask.MaxInputBytes]
	for !utf8.ValidString(head) && head != "" {
		head = head[:len(head)-1]
	}
	return head
}

// CredentialShaped reports whether key and value together look like a
// plaintext credential: a secret key holding a credential value. A nested
// object or array under a secret key is credential-shaped when any string in
// it is a credential value.
func CredentialShaped(key string, value any) bool {
	if !IsSecretKey(key) {
		return false
	}
	return anyCredentialValue(value)
}

func anyCredentialValue(value any) bool {
	switch v := value.(type) {
	case string:
		return CredentialValue(v)
	case map[string]any:
		for _, nested := range v {
			if anyCredentialValue(nested) {
				return true
			}
		}
	case []any:
		for _, nested := range v {
			if anyCredentialValue(nested) {
				return true
			}
		}
	}
	return false
}

// Finds returns, sorted, the dotted paths of every credential-shaped value
// in value, where prefix is the path of value itself. A key is judged with
// CredentialShaped; a key that is not a secret key is walked into, so a
// credential nested under an ordinary key (`extra.api_token`) is found. An
// array element is named by its index (`headers.0.token`).
func Finds(prefix string, value any) []string {
	var found []string
	walk(prefix, value, &found)
	sort.Strings(found)
	return found
}

func walk(path string, value any, found *[]string) {
	switch v := value.(type) {
	case map[string]any:
		for key, nested := range v {
			child := join(path, key)
			if CredentialShaped(key, nested) {
				*found = append(*found, child)
				continue
			}
			walk(child, nested, found)
		}
	case []any:
		for index, nested := range v {
			walk(join(path, strconv.Itoa(index)), nested, found)
		}
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

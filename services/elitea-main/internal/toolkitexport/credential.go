package toolkitexport

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// secretNames are names of values that carry a credential and that
// credentialshape.IsSecretKey does not list. That rule also decides what a
// settings form shows, so it stays narrow; an export can be stricter.
var secretNames = map[string]bool{
	"accesskeyid": true, "connectionstring": true, "connectionuri": true, "connectionurl": true,
	"connstring": true, "cookie": true, "cookies": true, "databaseurl": true, "dsn": true,
	"privatepem": true, "sas": true, "sasurl": true, "sessionid": true, "setcookie": true,
	"signature": true, "tokens": true, "webhook": true, "webhookurl": true,
}

// secretNameEndings are the same names written as one word or in the plural.
// `tokens` alone is no ending: `max_tokens` is a budget.
var secretNameEndings = []string{
	"accesskey", "accesstoken", "apikey", "apitoken", "authtoken", "bearertoken", "clientsecret",
	"encryptionkey", "passphrase", "password", "privatekey", "refreshtoken", "secret", "secretkey",
	"signingkey",
}

func isSecretName(key string) bool {
	if key == "" {
		return false
	}
	if credentialshape.IsSecretKey(key) {
		return true
	}
	joined := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, key)
	if secretNames[joined] {
		return true
	}
	singular := strings.TrimSuffix(joined, "s")
	for _, ending := range secretNameEndings {
		if strings.HasSuffix(singular, ending) {
			return true
		}
	}
	return false
}

var (
	// urlUserPart matches a URL with a user part. The user name of an ssh
	// remote (`ssh://git@host`) is no credential; anywhere else the user part
	// can be a token.
	urlUserPart = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*)://([^\s/"'?#@]+)@`)
	basicAuth   = regexp.MustCompile(`(?i)\bbasic\s+([A-Za-z0-9+/_-]{4,}={0,2})`)
	bearerAuth  = regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9+/=._~-]{8,})`)
	// assignment matches `NAME = value` and `"name": "value"`.
	assignment = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_.-]*)["']?\s*([:=])\s*["']?([^\s"',;&]+)`)
	// assignmentLine is a line that is one assignment, as in an env file.
	assignmentLine = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z][A-Za-z0-9_.-]*)\s*=\s*\S`)
	botToken       = regexp.MustCompile(`\b\d{6,}:[A-Za-z0-9_-]{20,}`)
	hookPath       = regexp.MustCompile(`(?i)/(?:web)?hooks?/[^/]`)
	letterRun      = regexp.MustCompile(`[A-Za-z0-9]{16,}`)
	wordPiece      = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+|[0-9]+`)
)

// scanWindow and scanOverlap cut a long text for the platform secret rules,
// which refuse a longer input. The overlap keeps a value at a cut whole.
const (
	scanWindow  = mask.MaxInputBytes
	scanOverlap = 4096
)

// holdsCredential reports whether a text holds a credential anywhere in it.
// It reads the whole text, however long.
func holdsCredential(text string) bool {
	return holdsCredentialOutsidePath(text) ||
		!strings.ContainsAny(strings.TrimSpace(text), "\r\n") && urlHoldsCredential(strings.TrimSpace(text))
}

// holdsCredentialOutsidePath is holdsCredential without the judgement of a
// URL's path and parameters.
func holdsCredentialOutsidePath(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if !utf8.ValidString(trimmed) || urlUserHoldsCredential(trimmed) || botToken.MatchString(trimmed) ||
		authHoldsCredential(trimmed) {
		return true
	}
	if len(trimmed) <= scanWindow {
		if credentialshape.CredentialValue(trimmed) {
			return true
		}
	} else if longTextHoldsSecret(trimmed) {
		return true
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return documentAssignsCredential(trimmed)
	}
	for _, match := range assignment.FindAllStringSubmatch(trimmed, -1) {
		if isSecretName(match[1]) && !isReferenceStart(match[3]) {
			return true
		}
	}
	return false
}

func urlUserHoldsCredential(text string) bool {
	for _, match := range urlUserPart.FindAllStringSubmatch(text, -1) {
		scheme := strings.ToLower(match[1])
		userOnlyScheme := strings.HasSuffix(scheme, "ssh") || scheme == "sftp"
		if strings.Contains(match[2], ":") || !userOnlyScheme {
			return true
		}
	}
	return false
}

func authHoldsCredential(text string) bool {
	for _, match := range basicAuth.FindAllStringSubmatch(text, -1) {
		decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(match[1], "="))
		if err == nil && utf8.Valid(decoded) && strings.Contains(string(decoded), ":") || looksGenerated(match[1]) {
			return true
		}
	}
	for _, match := range bearerAuth.FindAllStringSubmatch(text, -1) {
		if looksTyped(match[1]) {
			return true
		}
	}
	return false
}

// documentAssignsCredential judges a text of several lines. It can be an env
// file, where every assignment counts, or an API specification, which names
// its authentication fields and describes them in words; there only a value
// that is no word counts.
func documentAssignsCredential(text string) bool {
	for line := range strings.Lines(text) {
		if match := assignmentLine.FindStringSubmatch(line); match != nil && isSecretName(match[1]) &&
			!strings.Contains(line, "{{secret.") {
			return true
		}
		for _, match := range assignment.FindAllStringSubmatch(line, -1) {
			if isSecretName(match[1]) && !isReferenceStart(match[3]) && looksTyped(match[3]) {
				return true
			}
		}
	}
	return false
}

func isReferenceStart(value string) bool { return strings.HasPrefix(value, "{{secret.") }

func longTextHoldsSecret(text string) bool {
	for start := 0; start < len(text); start += scanWindow - scanOverlap {
		end := min(start+scanWindow, len(text))
		from, to := start, end
		for from < to && !utf8.RuneStart(text[from]) {
			from++
		}
		for to < len(text) && to > from && !utf8.RuneStart(text[to]) {
			to--
		}
		if mask.ContainsSecret(text[from:to]) {
			return true
		}
		if end == len(text) {
			break
		}
	}
	return false
}

// urlHoldsCredential judges one URL: a secret query or fragment parameter, or
// a path that carries a generated key.
func urlHoldsCredential(text string) bool {
	if !strings.Contains(text, "://") {
		return false
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return true
	}
	fragment, _ := url.ParseQuery(parsed.Fragment)
	for _, values := range []url.Values{parsed.Query(), fragment} {
		for name, given := range values {
			for _, value := range given {
				if value != "" && parameterHoldsCredential(name, value) {
					return true
				}
			}
		}
	}
	return hookPath.MatchString(parsed.Path) || looksGenerated(parsed.Path)
}

func parameterHoldsCredential(name, value string) bool {
	if isSecretName(name) || looksGenerated(value) {
		return true
	}
	switch strings.ToLower(name) {
	case "sig", "pass", "pw", "auth":
		return true
	case "key", "code", "session", "pin":
		// Also the names of ordinary parameters: `?key=ENG`.
		return looksTyped(value)
	}
	return false
}

// looksTyped reports a value that is no word: six or more characters that
// mix letters and digits.
func looksTyped(value string) bool {
	return len(value) >= 6 && strings.ContainsAny(value, "0123456789") &&
		strings.ContainsFunc(value, unicode.IsLetter)
}

// looksGenerated reports a run of 16 or more letters and digits that is not
// made of words and numbers: its pieces (a word, an acronym, a number) are
// short. `ProjectAlpha2024Documents` has pieces of six characters, a random
// key has pieces of two.
func looksGenerated(text string) bool {
	const longestAveragePiece = 3.5
	for _, run := range letterRun.FindAllString(text, -1) {
		pieces := len(wordPiece.FindAllString(run, -1))
		if pieces > 1 && float64(len(run))/float64(pieces) < longestAveragePiece {
			return true
		}
	}
	return false
}

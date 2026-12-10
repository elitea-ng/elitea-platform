package guardrail

// The declared confidence of a secrets finding (ADR-0058 decision 1 and
// section 3, story E1.4b, issue 2646).
//
// A validated credential format is high confidence; a bare pattern is low.
// The rule set itself is a byte copy of the Rust file (secrets.go), so the
// validation lives here, in Go, beside the rule ids. The decision per rule:
//
//	rule                        validation                                confidence
//	github-token                vendor prefix and the CRC32 checksum in   high when the
//	                            the last 6 characters (base62)            checksum holds
//	github-fine-grained-token   vendor prefix and entropy                 high when entropy holds
//	aws-access-key-id           vendor prefix and entropy                 high when entropy holds
//	gitlab-token                vendor prefix and entropy                 high when entropy holds
//	slack-token                 vendor prefix and entropy                 high when entropy holds
//	slack-webhook               vendor host and entropy of the path       high when entropy holds
//	llm-provider-key            vendor prefix (sk-ant-, sk-proj-,         high when entropy holds;
//	                            sk-svcacct-, sk-admin-) and entropy       a bare sk- key is low
//	private-key                 a PEM private key header is deterministic high
//	aws-secret-access-key       none: 40 characters after a key name      low
//	connection-string-password  none: any password in a URL               low
//	password-assignment         none: any value after "password="         low
//	elitea-personal-access-token none: the elitea_pat_ shape             low
//	jwt                         none: the shape of any signed token       low
//
// A vendor-prefix match that fails its check (a placeholder such as
// AKIAXXXXXXXXXXXXXXXX, a published example key such as the AWS
// documentation key, a token with a wrong checksum) is low. Entropy is the
// Shannon entropy, in bits per character, of the secret after its vendor
// prefix; the floors keep a repeated or a sequential placeholder out while a
// random key of that alphabet clears them with room.

import (
	"hash/crc32"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// secretValidator decides whether one matched secret is validated.
type secretValidator func(secret string) bool

// secretValidators are the rules whose match can be validated; a rule not
// listed is a bare pattern (low).
var secretValidators = map[string]secretValidator{
	"github-token":              githubTokenChecksumValid,
	"github-fine-grained-token": prefixEntropy("github_pat_", 4.0),
	"aws-access-key-id":         prefixEntropy("", 3.0, "AKIA", "ASIA", "ABIA", "ACCA", "A3T"),
	"gitlab-token":              prefixEntropy("", 3.5, "glpat-", "gldt-", "glptt-", "glrt-"),
	"slack-token":               prefixEntropy("", 3.0, "xoxa-", "xoxb-", "xoxp-", "xoxo-", "xoxs-", "xoxr-"),
	"slack-webhook":             prefixEntropy("", 3.5, "https://hooks.slack.com/services/", "https://hooks.slack.com/workflows/"),
	"llm-provider-key":          prefixEntropy("", 4.0, "sk-ant-", "sk-proj-", "sk-svcacct-", "sk-admin-"),
	"private-key":               func(string) bool { return true },
}

// secretConfidence is the confidence of a match of rule.
func secretConfidence(rule, secret string) string {
	if v, ok := secretValidators[rule]; ok && v(secret) {
		return guardrailoutcome.ConfidenceHigh
	}
	return guardrailoutcome.ConfidenceLow
}

// prefixEntropy validates a secret that starts with one of the prefixes (or
// with first, when set) by the entropy of the rest.
func prefixEntropy(first string, floor float64, prefixes ...string) secretValidator {
	if first != "" {
		prefixes = append(prefixes, first)
	}
	return func(secret string) bool {
		for _, p := range prefixes {
			if rest, ok := strings.CutPrefix(secret, p); ok {
				return shannonEntropy(rest) >= floor && !isPlaceholderSecret(rest)
			}
		}
		return false
	}
}

// placeholderMarkers are words that published example keys carry (the AWS
// documentation key AKIAIOSFODNN7EXAMPLE clears the entropy floor). A
// secret that holds one, in any case, is a placeholder and stays low.
var placeholderMarkers = []string{"EXAMPLE", "SAMPLE", "DUMMY", "PLACEHOLDER"}

func isPlaceholderSecret(s string) bool {
	upper := strings.ToUpper(s)
	for _, m := range placeholderMarkers {
		if strings.Contains(upper, m) {
			return true
		}
	}
	return false
}

// shannonEntropy is the Shannon entropy of s in bits per byte.
func shannonEntropy(s string) float64 {
	if s == "" {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	h := 0.0
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

// base62Alphabet is the alphabet of the GitHub token checksum.
const base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// githubTokenChecksumValid checks a GitHub token of the form
// <prefix>_<30 random characters><6 checksum characters>: the checksum is
// the CRC32 (IEEE) of the 30 random characters in base62, left-padded with
// zeros to 6 characters.
func githubTokenChecksumValid(token string) bool {
	_, body, ok := strings.Cut(token, "_")
	if !ok || len(body) != 36 {
		return false
	}
	return githubChecksum(body[:30]) == body[30:]
}

// githubChecksum is the 6-character base62 CRC32 of s.
func githubChecksum(s string) string {
	n := crc32.ChecksumIEEE([]byte(s))
	var out [6]byte
	for i := 5; i >= 0; i-- {
		out[i] = base62Alphabet[n%62]
		n /= 62
	}
	return string(out[:])
}

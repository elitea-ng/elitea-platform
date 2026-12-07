package gateway

// governance_guardrail.go — the `guardrail` entry (ADR-0043 decision 1,
// issue #1500).
//
// A guardrail entry is a content control the LLM gateway runs on the /llm
// path: a stage (input or output), an ordered list of detectors with an
// action each (block, mask, flag, warn), a timeout and a fail mode. The gateway
// compiles the entry on load (elitea-llm-gateway internal/guardrail ParseRow)
// and rejects one it cannot use. This file refuses the same entries on write,
// so the operator sees the reason at once.
//
// The gateway is a separate Go module that elitea-main does not import, so
// the two checks are separate source. governance_guardrail_test.go runs this
// check over the gateway's own case file
// (elitea-llm-gateway/internal/guardrail/testdata/rows.json), and the gateway
// runs ParseRow over the same file: a case the two disagree on fails one of
// the two suites.

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// guardrailType is the governance entry type of a guardrail.
const guardrailType = "guardrail"

// The bounds the gateway applies (internal/guardrail/spec.go).
const (
	guardrailMaxDetectors     = 16
	guardrailMaxPatterns      = 64
	guardrailMaxPatternBytes  = 1024
	guardrailMaxTerms         = 1000
	guardrailMaxTermBytes     = 256
	guardrailMaxTermsTotal    = 64 << 10
	guardrailMaxLabels        = 32
	guardrailMinTimeoutMS     = 50
	guardrailMaxTimeoutMS     = 30000
	guardrailMinStreamWindow  = 64
	guardrailMaxStreamWindow  = 8192
	guardrailMaxSecretNameLen = 128
	// The allowed_hosts bounds of the exfil_url detector (the gateway's
	// MaxExfilAllowedHosts and MaxExfilAllowedHostsBytes, exfil_url.go).
	guardrailMaxExfilHosts      = 64
	guardrailMaxExfilHostsBytes = 64 << 10
)

var (
	guardrailLabelPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,63}$`)
	guardrailHeaderPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	guardrailSecretPattern = regexp.MustCompile(`^\{\{secret\.[A-Za-z0-9_.-]{1,128}\}\}$`)
)

// guardrailSecretRuleIDs are the rule ids of the gateway's secrets detector
// (libs/rust/local-tools/src/handoff/secret_rules.json). The test pins the
// list to that file.
var guardrailSecretRuleIDs = []string{
	"aws-access-key-id", "aws-secret-access-key", "private-key", "github-token",
	"github-fine-grained-token", "gitlab-token", "slack-token", "slack-webhook",
	"llm-provider-key", "connection-string-password", "password-assignment", "jwt",
}

// validateGuardrailData refuses a guardrail entry the gateway would reject.
// The entry must sit under data.guardrail: that is the one shape the admin
// form writes and the gateway reads. Stage or detectors at the top level of
// data are refused with a 400 that names the right place.
func validateGuardrailData(data map[string]any) error {
	rawGuard, present := data["guardrail"]
	if !present || rawGuard == nil {
		for _, key := range []string{"stage", "detectors"} {
			if _, top := data[key]; top {
				return fmt.Errorf("%s must sit under data.guardrail, not at the top level of data", key)
			}
		}
		return errors.New("data.guardrail must be an object with stage and detectors")
	}
	g, ok := rawGuard.(map[string]any)
	if !ok {
		return errors.New("data.guardrail must be an object with stage and detectors")
	}
	stage, _ := g["stage"].(string)
	if stage != "input" && stage != "output" {
		return errors.New(`guardrail.stage must be "input" or "output"`)
	}
	raw, ok := g["detectors"].([]any)
	if !ok || len(raw) == 0 {
		return errors.New("guardrail.detectors must list at least one detector")
	}
	if len(raw) > guardrailMaxDetectors {
		return fmt.Errorf("guardrail.detectors lists %d detectors; the limit is %d", len(raw), guardrailMaxDetectors)
	}
	names := map[string]bool{}
	for i, item := range raw {
		obj, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("guardrail.detectors[%d] must be an object", i)
		}
		name, err := validateGuardrailDetector(obj)
		if err == nil {
			typ, _ := obj["type"].(string)
			action, _ := obj["action"].(string)
			err = validateGuardrailScope(stage, typ, action, obj)
		}
		if err != nil {
			return fmt.Errorf("guardrail.detectors[%d]: %w", i, err)
		}
		if names[name] {
			return fmt.Errorf("guardrail.detectors[%d]: the name %q is used twice", i, name)
		}
		names[name] = true
	}
	if v, present := g["timeout_ms"]; present && v != nil {
		ms, ok := guardrailWhole(v)
		if !ok {
			return errors.New("guardrail.timeout_ms must be a whole number")
		}
		if ms < guardrailMinTimeoutMS || ms > guardrailMaxTimeoutMS {
			return fmt.Errorf("guardrail.timeout_ms must be between %d and %d", guardrailMinTimeoutMS, guardrailMaxTimeoutMS)
		}
	}
	switch mode, _ := g["fail_mode"].(string); mode {
	case "", "open", "closed":
	default:
		return errors.New(`guardrail.fail_mode must be "open" or "closed"`)
	}
	if v, present := g["fail_mode"]; present && v != nil {
		if _, ok := v.(string); !ok {
			return errors.New(`guardrail.fail_mode must be "open" or "closed"`)
		}
	}
	if v, present := g["apply_to_embeddings"]; present && v != nil {
		b, ok := v.(bool)
		if !ok {
			return errors.New("guardrail.apply_to_embeddings must be a boolean")
		}
		if b && stage != "input" {
			return errors.New("guardrail.apply_to_embeddings applies to input rows only: embeddings have no text output")
		}
	}
	if v, present := g["stream_window_bytes"]; present && v != nil {
		n, ok := guardrailWhole(v)
		if !ok || n < guardrailMinStreamWindow || n > guardrailMaxStreamWindow {
			return fmt.Errorf("guardrail.stream_window_bytes must be a whole number between %d and %d",
				guardrailMinStreamWindow, guardrailMaxStreamWindow)
		}
	}
	return nil
}

func validateGuardrailDetector(obj map[string]any) (string, error) {
	typ, _ := obj["type"].(string)
	action, _ := obj["action"].(string)
	name, _ := obj["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name = typ
	}
	if !guardrailLabelPattern.MatchString(name) {
		return "", fmt.Errorf("name %q must match %s", name, guardrailLabelPattern.String())
	}
	switch action {
	case "block", "mask", "flag", "warn":
	default:
		return "", errors.New(`action must be "block", "mask", "flag" or "warn"`)
	}
	switch typ {
	case "regex":
		return name, validateGuardrailRegex(obj)
	case "secrets":
		rules, err := guardrailStrings(obj, "rules")
		if err != nil {
			return "", err
		}
		for _, id := range rules {
			if !containsString(guardrailSecretRuleIDs, id) {
				return "", fmt.Errorf("rules names %q, which is not a secret rule id", id)
			}
		}
		return name, nil
	case "personal_data":
		return name, validateGuardrailPersonalData(obj)
	case "exfil_url":
		return name, validateGuardrailExfilURL(obj)
	case "injection_heuristic":
		// The built-in prompt-attack heuristic (ADR-0058 E1.11): the pack is
		// its whole configuration, so it takes no option.
		return name, nil
	case "http":
		return name, validateGuardrailHTTP(obj)
	case "llama_guard":
		return name, validateGuardrailLlamaGuard(obj)
	case "presidio":
		return name, validateGuardrailPresidio(obj)
	}
	if handled, err := validateGuardrailCloudDetector(typ, obj); handled {
		return name, err
	}
	return "", errors.New(`type must be one of regex, secrets, personal_data, injection_heuristic, exfil_url, http, azure_content_safety, bedrock_guardrails, model_armor, llama_guard, presidio`)
}

// guardrailPersonalDataRuleIDs are the rule ids of the gateway's personal_data
// detector (elitea-llm-gateway internal/guardrail/personal_data.go).
var guardrailPersonalDataRuleIDs = []string{"email", "phone", "payment-card", "iban"}

func validateGuardrailPersonalData(obj map[string]any) error {
	rules, err := guardrailStrings(obj, "rules")
	if err != nil {
		return err
	}
	for _, id := range rules {
		if !containsString(guardrailPersonalDataRuleIDs, id) {
			return fmt.Errorf("rules names %q, which is not a personal data rule id (%s)", id, strings.Join(guardrailPersonalDataRuleIDs, ", "))
		}
	}
	return nil
}

func validateGuardrailRegex(obj map[string]any) error {
	if label, present := obj["label"]; present && label != nil && label != "" {
		s, ok := label.(string)
		if !ok || !guardrailLabelPattern.MatchString(s) {
			return fmt.Errorf("label %v must match %s", label, guardrailLabelPattern.String())
		}
	}
	patterns, err := guardrailStrings(obj, "patterns")
	if err != nil {
		return err
	}
	terms, err := guardrailStrings(obj, "terms")
	if err != nil {
		return err
	}
	if len(patterns) == 0 && len(terms) == 0 {
		return errors.New("a regex detector needs at least one pattern or term")
	}
	if len(patterns) > guardrailMaxPatterns {
		return fmt.Errorf("patterns lists %d entries; the limit is %d", len(patterns), guardrailMaxPatterns)
	}
	for i, p := range patterns {
		if len(p) > guardrailMaxPatternBytes {
			return fmt.Errorf("patterns[%d] is %d bytes; the limit is %d", i, len(p), guardrailMaxPatternBytes)
		}
		// Go's regexp is RE2, the engine the gateway compiles with.
		re, cerr := regexp.Compile(p)
		if cerr != nil {
			return fmt.Errorf("patterns[%d] is not a valid RE2 expression: %w", i, cerr)
		}
		if re.MatchString("") {
			return fmt.Errorf("patterns[%d] matches the empty string, so it would match everywhere", i)
		}
	}
	if len(terms) > guardrailMaxTerms {
		return fmt.Errorf("terms lists %d entries; the limit is %d", len(terms), guardrailMaxTerms)
	}
	total := 0
	for i, t := range terms {
		t = strings.TrimSpace(t)
		if t == "" {
			return fmt.Errorf("terms[%d] is blank", i)
		}
		if len(t) > guardrailMaxTermBytes {
			return fmt.Errorf("terms[%d] is %d bytes; the limit is %d", i, len(t), guardrailMaxTermBytes)
		}
		total += len(t)
	}
	if total > guardrailMaxTermsTotal {
		return fmt.Errorf("terms total %d bytes; the limit is %d", total, guardrailMaxTermsTotal)
	}
	return nil
}

// validateGuardrailExfilURL checks the allowed_hosts of an exfil_url
// detector as the gateway does (internal/guardrail/exfil_url.go,
// ParseExfilAllowedHosts): at most 64 entries and 64 KiB, each an exact
// host or "*.domain" in the egresslib grammar (no CIDR block) whose host is
// ASCII letters, digits, "-" and "." or an IP address. An output row only
// (validateGuardrailScope).
func validateGuardrailExfilURL(obj map[string]any) error {
	hosts, err := guardrailStrings(obj, "allowed_hosts")
	if err != nil {
		return err
	}
	if len(hosts) > guardrailMaxExfilHosts {
		return fmt.Errorf("allowed_hosts lists %d entries; the limit is %d", len(hosts), guardrailMaxExfilHosts)
	}
	total := 0
	for i, raw := range hosts {
		total += len(raw)
		if total > guardrailMaxExfilHostsBytes {
			return fmt.Errorf("allowed_hosts totals more than %d bytes", guardrailMaxExfilHostsBytes)
		}
		entry, err := egresslib.ParseEntry(raw)
		if err != nil {
			return fmt.Errorf("allowed_hosts[%d]: %w", i, err)
		}
		text := entry.String()
		switch entry.Kind() {
		case egresslib.KindExact:
		case egresslib.KindWildcard:
			text = strings.TrimPrefix(text, "*")
		default:
			return fmt.Errorf("allowed_hosts[%d]: want an exact host or *.domain, not a CIDR block", i)
		}
		host := text
		if h, _, err := net.SplitHostPort(text); err == nil {
			host = h
		}
		if !guardrailExfilHostName(host) {
			return fmt.Errorf(`allowed_hosts[%d]: a host is ASCII letters, digits, "-" and "." (an internationalised name in its xn-- form) or an IP address`, i)
		}
	}
	return nil
}

// guardrailExfilHostName is the gateway's ExfilHostEntryName.
func guardrailExfilHostName(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if strings.Trim(host, ".") == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		if !guardrailIsHostByte(host[i]) {
			return false
		}
	}
	return true
}

// guardrailIsHostByte is the gateway's isHostByte: a lower-case ASCII
// letter, a digit, "-" or ".".
func guardrailIsHostByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.'
}

func validateGuardrailHTTP(obj map[string]any) error {
	raw, _ := obj["url"].(string)
	u, err := url.Parse(raw)
	if err != nil || raw == "" || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("url must be an absolute http or https URL")
	}
	if u.User != nil {
		return errors.New("url must not carry credentials; use auth_secret")
	}
	if h, ok := obj["auth_header"].(string); ok && h != "" && !guardrailHeaderPattern.MatchString(h) {
		return fmt.Errorf("auth_header %q is not a valid header name", h)
	}
	if s, present := obj["auth_secret"]; present && s != nil {
		ref, ok := s.(string)
		if !ok || !guardrailSecretPattern.MatchString(ref) {
			return errors.New("auth_secret must be a {{secret.NAME}} reference to the secrets vault, never a raw value")
		}
	}
	labels, err := guardrailStrings(obj, "labels")
	if err != nil {
		return err
	}
	if len(labels) > guardrailMaxLabels {
		return fmt.Errorf("labels lists %d entries; the limit is %d", len(labels), guardrailMaxLabels)
	}
	for _, l := range labels {
		if !guardrailLabelPattern.MatchString(l) {
			return fmt.Errorf("label %q must match %s", l, guardrailLabelPattern.String())
		}
	}
	if v, present := obj["min_score"]; present && v != nil {
		f, ok := v.(float64)
		if !ok || f < 0 || f > 1 {
			return errors.New("min_score must be a number between 0 and 1")
		}
	}
	return nil
}

func guardrailStrings(obj map[string]any, key string) ([]string, error) {
	raw, present := obj[key]
	if !present || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of strings", key)
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("every %s entry must be a string", key)
		}
		if s == "" {
			return nil, fmt.Errorf("a %s entry must not be empty", key)
		}
		out = append(out, s)
	}
	return out, nil
}

func guardrailWhole(v any) (int64, bool) {
	f, ok := toFloat(v)
	if !ok || f != float64(int64(f)) {
		return 0, false
	}
	return int64(f), true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

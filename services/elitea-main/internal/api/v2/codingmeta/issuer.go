package codingmeta

import (
	"fmt"
	"strings"
	"time"
)

// IssuerEnv is the boot choice of the authorization server the project MCP
// metadata names (ADR-0064 Amendment 2, A2.2: coding_clients.project_mcp_issuer).
// The Configuration section that will hold it as a setting comes with the
// settings story; until then this variable is the one place it is read.
const IssuerEnv = "ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER"

// Issuer says whose tokens the project MCP route is meant for.
type Issuer string

// The two choices.
const (
	// IssuerNative names this deployment's own authorization server.
	IssuerNative Issuer = "native"
	// IssuerGovernedInbound names the external issuer of governed inbound MCP
	// (ADR-0039), exactly as before this setting existed.
	IssuerGovernedInbound Issuer = "governed_inbound"
)

// ResolveIssuer reads the choice. Empty is the default: governed_inbound when
// the governed inbound issuer is configured, native otherwise, so a deployment
// that uses governed inbound changes nothing by upgrading. An explicit value
// wins; one that is not a choice, or governed_inbound with no issuer
// configured, is an error the process reports at start.
func ResolveIssuer(raw string, governedConfigured bool) (Issuer, error) {
	switch raw {
	case "":
		if governedConfigured {
			return IssuerGovernedInbound, nil
		}
		return IssuerNative, nil
	case string(IssuerNative):
		return IssuerNative, nil
	case string(IssuerGovernedInbound):
		if !governedConfigured {
			return "", fmt.Errorf("%s=%s needs the governed inbound MCP issuer to be configured; leave it empty or use %s",
				IssuerEnv, IssuerGovernedInbound, IssuerNative)
		}
		return IssuerGovernedInbound, nil
	}
	return "", fmt.Errorf("%s: %.40q is not a choice; use %s or %s (empty picks %s when the governed inbound issuer is configured, otherwise %s)",
		IssuerEnv, raw, IssuerNative, IssuerGovernedInbound, IssuerGovernedInbound, IssuerNative)
}

// EnabledEnv is the boot switch of the coding resources (ADR-0064 Amendment 2,
// A2.11): the project MCP server and the model endpoint accept the tokens of
// an `mcp` sign-in only while it is on. It is one switch for both, and it is
// OFF unless it is set to a true value. The Configuration section that will
// hold the two settings comes with the settings story (#4275); until then this
// variable is the one place that opens them, and when that section exists this
// variable stays as the boot flag that can only keep them closed.
const EnabledEnv = "ELITEA_CODING_CLIENTS_ENABLED"

// ResolveEnabled reads the switch. Empty is off. A value that is not a boolean
// is an error the process reports at start, so a typo never reads as "off" or
// "on" by chance.
func ResolveEnabled(raw string) (bool, error) {
	switch strings.ToLower(raw) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("%s: %.40q is not a boolean; use true or false (empty is false)", EnabledEnv, raw)
}

// ConsentMaxAgeEnv is the boot choice of how old the browser sign-in can be
// that approves a client of the project MCP server or the model endpoint
// (ADR-0064 Amendment 2, A2.4: coding_clients.consent_max_age). Like the other
// coding settings it is read from here until the settings story brings the
// Configuration section.
const ConsentMaxAgeEnv = "ELITEA_CODING_CLIENTS_CONSENT_MAX_AGE"

// The default and the limits of the window. The floor is the administration
// endpoint's own rule; the ceiling is what the amendment never exceeds.
const (
	DefaultConsentMaxAge = 8 * time.Hour
	MinConsentMaxAge     = 15 * time.Minute
	MaxConsentMaxAge     = 24 * time.Hour
)

// ResolveConsentMaxAge reads the window as a Go duration ("8h", "90m"). Empty
// is the default, 8 hours. A value that is not a duration, or lies outside 15
// minutes to 24 hours, is an error the process reports at start: it is never
// clamped, so a typo cannot quietly widen the window.
func ResolveConsentMaxAge(raw string) (time.Duration, error) {
	if raw == "" {
		return DefaultConsentMaxAge, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %.40q is not a duration; use a value such as 8h or 90m (empty is %s)",
			ConsentMaxAgeEnv, raw, DefaultConsentMaxAge)
	}
	if d < MinConsentMaxAge || d > MaxConsentMaxAge {
		return 0, fmt.Errorf("%s: %s is outside the allowed range of %s to %s",
			ConsentMaxAgeEnv, d, MinConsentMaxAge, MaxConsentMaxAge)
	}
	return d, nil
}

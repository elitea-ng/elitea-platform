package codingmeta

import (
	"fmt"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
)

// IssuerEnv is the boot choice of the authorization server the project MCP
// metadata names (ADR-0064 Amendment 2, A2.2: coding_clients.project_mcp_issuer).
// It is the default of that setting: an issuer saved in the Configuration
// section wins.
const IssuerEnv = "ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER"

// Issuer says whose tokens the project MCP route is meant for. It is defined
// with the settings that choose it (codingclients), so that the settings do not
// import this package and its handlers.
type Issuer = codingclients.Issuer

const (
	// IssuerNative names this deployment's own authorization server.
	IssuerNative = codingclients.IssuerNative
	// IssuerGovernedInbound names the external issuer of governed inbound MCP
	// servers.
	IssuerGovernedInbound = codingclients.IssuerGovernedInbound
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

// EnabledEnv is the boot flag of the coding resources (ADR-0064 Amendment 2,
// A2.11). The project MCP server and the model endpoint are switched by the
// coding_clients Configuration section, one switch each; this variable can
// only keep them closed or give their default:
//
//   - a false word (false, 0, no, off) closes both whatever the section says;
//   - a true word (true, 1, yes, on) makes both switches read as on until the
//     section saves a value, which is how a deployment that already set it
//     keeps its resources open;
//   - empty has no opinion: the section decides and its switches default to
//     off.
const EnabledEnv = "ELITEA_CODING_CLIENTS_ENABLED"

// EnabledMode is what EnabledEnv says.
type EnabledMode int

// The three readings of the boot flag.
const (
	// EnabledNoOpinion: the variable is empty.
	EnabledNoOpinion EnabledMode = iota
	// EnabledByDefault: a true word.
	EnabledByDefault
	// EnabledForcedOff: a false word.
	EnabledForcedOff
)

// ResolveEnabled reads the flag. A value that is not a boolean is an error the
// process reports at start, so a typo never reads as "off" or "on" by chance.
func ResolveEnabled(raw string) (EnabledMode, error) {
	switch strings.ToLower(raw) {
	case "":
		return EnabledNoOpinion, nil
	case "0", "false", "no", "off":
		return EnabledForcedOff, nil
	case "1", "true", "yes", "on":
		return EnabledByDefault, nil
	}
	return EnabledNoOpinion, fmt.Errorf("%s: %.40q is not a boolean; use true or false (empty leaves the settings in charge)", EnabledEnv, raw)
}

// ConsentMaxAgeEnv is the boot choice of how old the browser sign-in can be
// that approves a client of the project MCP server or the model endpoint
// (ADR-0064 Amendment 2, A2.4: coding_clients.consent_max_age). It is the
// default of that setting: a window saved in the Configuration section wins.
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

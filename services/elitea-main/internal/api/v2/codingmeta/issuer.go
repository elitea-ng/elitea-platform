package codingmeta

import "fmt"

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

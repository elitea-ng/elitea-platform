package egress

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// ExternalConditionAllowlistEnv is the operator's host allowlist of the
// external-condition poller (ADR-0045 Amendment 1, A1.4), the GitHub hosts a
// run's wait for CI may poll. Empty keeps the default: api.github.com and
// the GitHub Enterprise Server host of the toolkit's own saved base URL,
// public addresses only. A value replaces the default: only the hosts it
// names (egresslib grammar; an entry naming a private address or block
// permits it). It is independent of the Code workspace allowlist.
const ExternalConditionAllowlistEnv = "ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST"

// ParseExternalConditionAllowlist parses the value: nil for empty (the
// default), else the operator's list. A malformed entry is an error, and
// Main refuses to start rather than poll with a bound the operator did not
// write.
func ParseExternalConditionAllowlist(raw string) (*egresslib.Allowlist, error) {
	entries := splitAllowlist(raw)
	if len(entries) == 0 {
		return nil, nil
	}
	allowlist, err := ParseAllowlist(entries)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", ExternalConditionAllowlistEnv, err)
	}
	return allowlist, nil
}

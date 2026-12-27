package main

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/githubmint"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// githubAppMinterAtBoot builds the broker's GitHub App minter on the same
// outbound allowlist as the CI poller
// (ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST).
func githubAppMinterAtBoot(lookup func(string) (string, bool)) (credentialbroker.GitHubMinter, error) {
	raw, _ := lookup(egress.ExternalConditionAllowlistEnv)
	allowed, err := egress.ParseExternalConditionAllowlist(raw)
	if err != nil {
		return nil, fmt.Errorf("github app minter: %w", err)
	}
	client, err := githubci.NewClient(allowed)
	if err != nil {
		return nil, fmt.Errorf("github app minter: %w", err)
	}
	return githubmint.New(client), nil
}

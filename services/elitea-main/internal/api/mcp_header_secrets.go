package api

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2core "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
)

// projectVaultHeaderSecrets reads the `{{secret.NAME}}` references of the
// headers Load Tools sends (#4088) from the project's own vault: its regular
// secrets, then the hidden ones a toolkit save sealed. It never falls back to
// the admin vault (v2core.MCPHeaderSecretReader).
type projectVaultHeaderSecrets struct {
	vault *v2secrets.Handler
}

func (s projectVaultHeaderSecrets) ReadMCPHeaderSecret(ctx context.Context, projectID objectids.ProjectID, name string) (string, bool, error) {
	// Load Tools sends the headers to one server URL (in ctx): a secret with a
	// list of allowed hosts resolves only for a URL on the list.
	value, err := s.vault.ResolveSecretValueFor(ctx, projectID.String(), "{{secret."+name+"}}", secrethosts.DestinationsFrom(ctx)...)
	if errors.Is(err, v2secrets.ErrSecretNotFound) || errors.Is(err, v2secrets.ErrVaultAbsent) ||
		errors.Is(err, v2secrets.ErrSecretNotString) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// mcpHeaderSecrets is the Load Tools header reader over vault; nil without
// a vault, which the handler answers with a refusal, never the placeholder.
func mcpHeaderSecrets(vault *v2secrets.Handler, hasPool bool) v2core.MCPHeaderSecretReader {
	if vault == nil || !hasPool {
		return nil
	}
	return projectVaultHeaderSecrets{vault: vault}
}

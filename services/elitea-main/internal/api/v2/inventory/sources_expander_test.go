package inventory_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2inventory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

type sealedSettings struct{ claimed bool }

func (s *sealedSettings) Resolve(_ context.Context, request configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error) {
	if request.Mode == configurationapp.CurrentToolkitSettingsClaimMode {
		s.claimed = true
	}
	return map[string]any{"github_configuration": map[string]any{"base_url": "https://api.github.com"}}, nil
}

// The expander the facade expands a source with is the one the Inventory
// auto-refresh poller asks before it reads a credential: with no
// ELITEA_INVENTORY_GIT_ALLOWLIST it refuses every host, before the vault.
func TestTheFacadeExpanderIsFailClosedBeforeTheVault(t *testing.T) {
	settings := &sealedSettings{}
	row := repos.CurrentToolkit{Type: "github", Settings: map[string]any{}}
	for name, tc := range map[string]struct {
		env     map[string]string
		refused bool
	}{
		"unset allowlist":  {env: map[string]string{}, refused: true},
		"listed host":      {env: map[string]string{v2inventory.GitAllowlistEnv: "api.github.com"}},
		"another host":     {env: map[string]string{v2inventory.GitAllowlistEnv: "github.example"}, refused: true},
		"another type set": {env: map[string]string{v2inventory.GitAllowlistEnv: "*", v2inventory.SourceTypesEnv: "ado_repos"}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := v2inventory.SourcesFromEnv(func(key string) (string, bool) { v, ok := tc.env[key]; return v, ok })
			if err != nil {
				t.Fatal(err)
			}
			err = cfg.Expander(nil, settings).Admit(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(2), objectids.ToolkitIDFromTestNumber(3), row)
			if tc.refused != (errors.Is(err, material.ErrEgressRefused) || errors.Is(err, material.ErrSourceRefused)) {
				t.Fatalf("Admit = %v, refused want %v", err, tc.refused)
			}
			if settings.claimed {
				t.Fatal("the credential was decrypted")
			}
		})
	}
}

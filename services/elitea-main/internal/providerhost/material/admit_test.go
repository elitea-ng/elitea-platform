package material_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// modeRecorder answers every read with a github configuration on the host it
// is given, and records the modes it was asked in.
type modeRecorder struct {
	modes []configurationapp.CurrentToolkitSettingsMode
	host  string
}

func (m *modeRecorder) Resolve(_ context.Context, request configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error) {
	m.modes = append(m.modes, request.Mode)
	return map[string]any{"github_configuration": map[string]any{"base_url": m.host}}, nil
}

func githubKinds() map[string]material.Kind {
	return map[string]material.Kind{"github": {Configuration: "github_configuration", HostField: "base_url",
		DefaultHost: "https://api.github.com"}}
}

// An unconfigured Inventory git allowlist refuses every host, and it does so
// before the vault is opened: the claim-mode read, which decrypts, is never
// made (ADR-0022 decision 6).
func TestAdmitRefusesBeforeTheCredentialIsDecrypted(t *testing.T) {
	cases := map[string]struct {
		policy  string
		host    string
		allowed []string
		want    error
	}{
		"empty allowlist refuses":   {policy: "", host: "https://api.github.com", allowed: []string{"github"}, want: material.ErrEgressRefused},
		"unlisted host refuses":     {policy: "github.com", host: "https://evil.example", allowed: []string{"github"}, want: material.ErrEgressRefused},
		"type not allowed refuses":  {policy: "*", host: "https://api.github.com", allowed: []string{"ado_repos"}, want: material.ErrSourceRefused},
		"listed host is admitted":   {policy: "api.github.com", host: "https://api.github.com", allowed: []string{"github"}},
		"star disables the control": {policy: "*", host: "https://anything.example", allowed: []string{"github"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			settings := &modeRecorder{host: tc.host}
			expander := material.Expander{Settings: settings, Egress: material.ParseGitEgress(tc.policy, "ELITEA_INVENTORY_GIT_ALLOWLIST"),
				Kinds: githubKinds(), Allowed: tc.allowed, AllowlistEnv: "ELITEA_INVENTORY_SOURCE_TYPES"}
			err := expander.Admit(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(2), objectids.ToolkitIDFromTestNumber(3), repos.CurrentToolkit{Type: "github", Settings: map[string]any{}})
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("Admit = %v, want %v", err, tc.want)
			}
			for _, mode := range settings.modes {
				if mode == configurationapp.CurrentToolkitSettingsClaimMode {
					t.Fatalf("the credential was decrypted (claim mode read) during Admit")
				}
			}
		})
	}
}

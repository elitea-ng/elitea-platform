package main

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2inventory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type oneToolkit struct{ row dbrepos.CurrentToolkit }

func (o oneToolkit) GetMCPVisible(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (dbrepos.CurrentToolkit, error) {
	return o.row, nil
}

// vault counts what each mode of the settings resolver is asked.
type vault struct{ reference, claim int }

func (v *vault) Resolve(_ context.Context, request configurations.CurrentToolkitSettingsRequest) (map[string]any, error) {
	if request.Mode == configurations.CurrentToolkitSettingsClaimMode {
		v.claim++
	} else {
		v.reference++
	}
	return map[string]any{"repository": "acme/widgets", "github_configuration": map[string]any{
		"base_url": "https://api.github.com", "access_token": "x"}}, nil
}

func toolkitsWith(t *testing.T, allowlist string, v *vault, row dbrepos.CurrentToolkit) refreshToolkits {
	t.Helper()
	cfg, err := v2inventory.SourcesFromEnv(func(key string) (string, bool) {
		if key == v2inventory.GitAllowlistEnv && allowlist != "" {
			return allowlist, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	return refreshToolkits{reader: oneToolkit{row}, settings: v, expander: cfg.Expander(nil, v)}
}

// The order the poller promises: the fingerprint of what the person confirmed,
// then Inventory's own fail-closed git allowlist, then (and only then) the
// credential. Every refusal before the claim leaves the vault unopened.
func TestRefreshToolkitsChecksTheFingerprintAndTheAllowlistBeforeTheVault(t *testing.T) {
	settings := map[string]any{"repository": "acme/widgets",
		"github_configuration": map[string]any{"elitea_title": "gh"}}
	row := dbrepos.CurrentToolkit{Type: "github", Settings: settings}
	print := refreshapp.Fingerprint("github", settings)
	key := refreshapp.Key{ProjectID: objectids.ProjectIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(2), SourceID: objectids.ToolkitIDFromTestNumber(3)}
	for name, tc := range map[string]struct {
		allowlist, fingerprint string
		want                   error
		claims                 int
	}{
		"the toolkit reads from somewhere else": {"api.github.com", "stale", refreshapp.ErrSourceChanged, 0},
		"an empty allowlist refuses everything": {"", print, refreshapp.ErrHostNotAllowed, 0},
		"a host that is not listed":             {"github.example", print, refreshapp.ErrHostNotAllowed, 0},
		"a listed host":                         {"api.github.com", print, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			v := &vault{}
			_, err := toolkitsWith(t, tc.allowlist, v, row).Toolkit(t.Context(), key, objectids.UserIDFromTestNumber(9), tc.fingerprint)
			if !errors.Is(err, tc.want) && (tc.want != nil || err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if v.claim != tc.claims {
				t.Fatalf("THE ORDER IS BROKEN: the vault was opened %d time(s), want %d", v.claim, tc.claims)
			}
		})
	}
}

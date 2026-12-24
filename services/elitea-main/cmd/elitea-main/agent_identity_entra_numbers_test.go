package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

const (
	sponsorProject = "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60"
	sponsorGroup   = "dddddddd-0000-4000-8000-000000000004"
	sponsorOther   = "eeeeeeee-0000-4000-8000-000000000005"
)

func storedNumbers(numbers map[int64]string) projectNumbersFunc {
	return func(context.Context) (map[int64]string, error) { return numbers, nil }
}

// A number key is translated with what the upgrade stored, whichever source it came from.
func TestSponsorGroupNumbersAreTranslatedWithTheStoredMap(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	block := entraAgentIDBlock{SponsorGroups: map[string]string{
		"default": sponsorGroup, "7": sponsorOther, "99": sponsorOther, sponsorProject: sponsorGroup,
	}}
	if err := block.translateSponsorKeys(context.Background(), storedNumbers(map[int64]string{7: "11111111-2222-4333-8444-555555555555"}), logger); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"default": sponsorGroup, sponsorProject: sponsorGroup, "11111111-2222-4333-8444-555555555555": sponsorOther}
	if len(block.SponsorGroups) != len(want) {
		t.Fatalf("groups %v, want %v", block.SponsorGroups, want)
	}
	for k, v := range want {
		if block.SponsorGroups[k] != v {
			t.Fatalf("groups %v, want %v", block.SponsorGroups, want)
		}
	}
	if !strings.Contains(log.String(), "11111111-2222-4333-8444-555555555555") || !strings.Contains(log.String(), "no project") {
		t.Fatalf("the log names neither the GUID nor the dropped number: %s", log.String())
	}
	if _, err := block.config(); err != nil {
		t.Fatalf("the translated block is refused: %v", err)
	}
}

func TestSponsorGroupsWithoutNumbersNeverReadTheStoredMap(t *testing.T) {
	block := entraAgentIDBlock{SponsorGroups: map[string]string{"default": sponsorGroup, sponsorProject: sponsorGroup}}
	read := func(context.Context) (map[int64]string, error) { t.Fatal("the map was read"); return nil, nil }
	if err := block.translateSponsorKeys(context.Background(), read, slog.Default()); err != nil {
		t.Fatal(err)
	}
}

func TestAMapThatCannotBeReadStopsBoot(t *testing.T) {
	block := entraAgentIDBlock{SponsorGroups: map[string]string{"7": sponsorGroup}}
	err := block.translateSponsorKeys(context.Background(), func(context.Context) (map[int64]string, error) { return nil, errors.New("down") }, slog.Default())
	if err == nil {
		t.Fatal("a number was dropped as 'no project' because the map could not be read")
	}
}

// The file block boots with a number key, and a key that is no number is still refused.
func TestEntraAgentIDFileWithANumberKeyBoots(t *testing.T) {
	revision := dedicatedAgentRevision()
	governed := profile.GovernedAdmission(revision)
	sessions := repos.NewAgentSessions(nil, nil)
	body := `{"entra":{"agentid":{"tenant_id":"aaaaaaaa-0000-4000-8000-000000000001",
		"blueprint_app_id":"22222222-2222-2222-2222-222222222222",
		"federated_token_file":"/var/run/secrets/azure/tokens/azure-identity-token",
		"allowed_resource_scopes":["https://graph.microsoft.com/.default"],
		"sponsor_groups":{"default":"` + sponsorGroup + `","7":"` + sponsorOther + `","99":"` + sponsorOther + `"}}}}`
	path := filepath.Join(t.TempDir(), "agentid.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := providerOAuthEnv(map[string]string{"ELITEA_ENTRA_AGENT_ID_CONFIG_FILE": path})
	numbers := storedNumbers(map[int64]string{7: sponsorProject})
	provider, _, err := entraAgentIdentityAtBoot(governed, revision, lookup, numbers, sessions, nil, slog.Default())
	if err != nil || provider == nil {
		t.Fatalf("built %v err=%v", provider, err)
	}
	// With no stored map (a platform that was never upgraded) both numbers name no project; the block still boots.
	if _, _, err := entraAgentIdentityAtBoot(governed, revision, lookup, nil, sessions, nil, slog.Default()); err != nil {
		t.Fatalf("no stored map: %v", err)
	}
}

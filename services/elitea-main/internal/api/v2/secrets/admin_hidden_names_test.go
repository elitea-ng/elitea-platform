package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Removing the shape rule, or building a name of another shape, makes a platform
// name look like a user's: this test fails then.
func TestEveryNameMadeByAdminHiddenSecretNameIsPlatformOwned(t *testing.T) {
	for _, parts := range [][3]string{
		{"webhook", "0f8fad5b-d9cb-469f-a165-70867728950e", "secret"},
		{"webhook", "0f8fad5b-d9cb-469f-a165-70867728950e", "previous_secret"},
		{"email", "smtp", "password"},
		{"mcp-prebuilt", "Some/Key", "client_secret"},
		{"idp", "", "secret"},
		{"A", "B", "C"},
	} {
		name := AdminHiddenSecretName(parts[0], parts[1], parts[2])
		if !IsAdminHiddenName(name) {
			t.Errorf("%q is not recognised as a platform name", name)
		}
	}
	for _, own := range []string{"api_key", "0123456789abcdef0123456789abcdef", "my__secret", "x__y__z"} {
		if IsAdminHiddenName(own) {
			t.Errorf("%q, a name of a user or a credential, is taken for a platform name", own)
		}
	}
}

// completeness: a new place that makes platform hidden names must be listed
// here and its names must pass IsAdminHiddenName. The test names every
// production file that calls AdminHiddenSecretName.
func TestTheMakersOfPlatformHiddenNamesAreAllKnown(t *testing.T) {
	known := map[string]bool{
		"api/v2/eliteacore/backup_sink_automation.go": true,
		"api/v2/admin/mcp_prebuilt.go":                true,
		"api/v2/admin/identity_providers.go":          true,
		"api/v2/pipelinetriggers/store.go":            true,
		"api/v2/pipelinetriggers/webhook_ids.go":      true,
		"emailsettings/emailsettings.go":              true,
		"api/v2/secrets/admin_hidden.go":              true,
	}
	root := filepath.Join("..", "..", "..")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), "AdminHiddenSecretName(") {
			rel, _ := filepath.Rel(root, path)
			found[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file := range found {
		if !known[file] {
			t.Errorf("%s makes platform hidden names and is not listed: check that a backup never carries them, then list it", file)
		}
	}
	for file := range known {
		if !found[file] {
			t.Errorf("%s is listed but no longer makes platform hidden names: remove it", file)
		}
	}
}

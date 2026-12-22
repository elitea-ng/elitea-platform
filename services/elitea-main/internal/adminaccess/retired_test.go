package adminaccess_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The SQL of shared 0397 writes the narrow set per retired name out; this
// test holds it to adminaccess.LegacyReplacement so the two cannot drift.
func TestRemovalMigrationSetsEqualTheRetiredTable(t *testing.T) {
	t.Parallel()
	sql, err := os.ReadFile(filepath.Join("..", "..", "migrations", "shared", "0397_legacy_permission_names_removal.sql"))
	if err != nil {
		t.Fatal(err)
	}
	pair := regexp.MustCompile(`(?m)^\s+\('([a-z_.]+)', '([a-z_.]+)'\)`)
	got := map[string][]string{}
	for _, m := range pair.FindAllStringSubmatch(string(sql), -1) {
		if adminaccess.IsLegacy(m[1]) {
			got[m[1]] = append(got[m[1]], m[2])
		}
	}
	for _, legacy := range adminaccess.LegacyNames() {
		slices.Sort(got[legacy])
		if !slices.Equal(got[legacy], adminaccess.LegacyReplacement(legacy)) {
			t.Errorf("%s: SQL %v, table %v", legacy, got[legacy], adminaccess.LegacyReplacement(legacy))
		}
	}
	if len(got) != len(adminaccess.LegacyNames()) {
		t.Errorf("SQL replaces %d names, table has %d", len(got), len(adminaccess.LegacyNames()))
	}
}

// No identity or other gate may name a retired name: no action entry does.
func TestNoActionEntryNamesARetiredName(t *testing.T) {
	t.Parallel()
	for _, entry := range adminaccess.ActionTable().Entries() {
		if adminaccess.IsLegacy(entry.Permission) {
			t.Errorf("%s %s is gated on the retired %s", entry.Method, entry.Pattern, entry.Permission)
		}
	}
}

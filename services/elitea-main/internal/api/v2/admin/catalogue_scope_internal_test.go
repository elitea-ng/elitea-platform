package admin

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestTheCatalogueSectionOffersTheToolkitTargetScope(t *testing.T) {
	var found map[string]any
	for _, field := range catalogueSection()["fields"].([]map[string]any) {
		if field["key"] == platformconfig.KeyToolkitTargetScope {
			found = field
		}
	}
	if found == nil {
		t.Fatal("the catalogue section has no toolkit_target_scope field")
	}
	if found["default"] != "open" {
		t.Fatalf("default = %v, want open", found["default"])
	}
}

func TestOnlyOpenOrRequiredSaveAsTheToolkitTargetScope(t *testing.T) {
	for _, value := range []any{"open", "required"} {
		if reason := validateCatalogueValues(map[string]any{platformconfig.KeyToolkitTargetScope: value}); reason != "" {
			t.Errorf("%v refused: %s", value, reason)
		}
	}
	// A misspelling would read as required; it is refused at save instead.
	for _, value := range []any{"requird", "", 1, nil, "Open"} {
		if reason := validateCatalogueValues(map[string]any{platformconfig.KeyToolkitTargetScope: value}); reason == "" {
			t.Errorf("%v was accepted", value)
		}
	}
}

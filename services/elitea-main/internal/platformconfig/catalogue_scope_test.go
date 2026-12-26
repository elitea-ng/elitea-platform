package platformconfig

import "testing"

func TestTheToolkitTargetScopeDefaultsToOpen(t *testing.T) {
	if got := DefaultCatalogueSettings().ToolkitTargetScope; got != ToolkitTargetScopeOpen {
		t.Fatalf("default = %q, want open", got)
	}
	// A deployment that saved the section before the key existed keeps open.
	if got := CatalogueSettingsFromValues(Values{KeyCatalogueMode: "open"}).ToolkitTargetScope; got != ToolkitTargetScopeOpen {
		t.Fatalf("an old section reads as %q, want open", got)
	}
}

func TestTheToolkitTargetScopeReadsTheStoredValue(t *testing.T) {
	cases := map[string]ToolkitTargetScope{
		"open": ToolkitTargetScopeOpen, "required": ToolkitTargetScopeRequired,
		" required ": ToolkitTargetScopeRequired, "reqired": ToolkitTargetScopeRequired, "": ToolkitTargetScopeRequired,
	}
	for stored, want := range cases {
		if got := CatalogueSettingsFromValues(Values{KeyToolkitTargetScope: stored}).ToolkitTargetScope; got != want {
			t.Errorf("%q reads as %q, want %q", stored, got, want)
		}
	}
	if got := CatalogueSettingsFromValues(Values{KeyToolkitTargetScope: 5}).ToolkitTargetScope; got != ToolkitTargetScopeRequired {
		t.Errorf("a number reads as %q, want required", got)
	}
}

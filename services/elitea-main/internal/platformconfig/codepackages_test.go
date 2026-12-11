package platformconfig

import "testing"

func TestCanonicalCodePackageEntry(t *testing.T) {
	for raw, want := range map[string]string{
		"npm:lodash":             "npm:lodash",
		"npm:@types/node@20.1.0": "npm:@types/node@20.1.0",
		"jsr:@std/path":          "jsr:@std/path",
		"pypi:Scikit_Learn":      "pypi:scikit-learn",
		"pypi:numpy@==2.1.0":     "pypi:numpy@==2.1.0",
		"crates:Serde-Derive@1":  "crates:serde_derive@1",
	} {
		got, err := CanonicalCodePackageEntry(raw)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "lodash", "maven:junit", "npm:", "npm:lodash@", " npm:lodash", "jsr:std/path", "npm:../x", "npm:a@\x01"} {
		if _, err := CanonicalCodePackageEntry(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

func TestCodePackageSettingsFromValues(t *testing.T) {
	if got := CodePackageSettingsFromValues(Values{}); got.Stored || got.Mode != CodePackagesOpen {
		t.Fatalf("empty = %+v", got)
	}
	got := CodePackageSettingsFromValues(Values{"mode": "alowlist", "allow": []any{"npm:b", "npm:a", "npm:b", "nonsense"}})
	if !got.Stored || got.Mode != CodePackagesAllowlist || len(got.Allow) != 2 || got.Allow[0] != "npm:a" {
		t.Fatalf("misspelt mode must narrow and entries must be canonical: %+v", got)
	}
}

func TestValidateCodePackageValues(t *testing.T) {
	if reason := ValidateCodePackageValues(map[string]any{"mode": "allowlist", "allow": []any{"npm:lodash"}}); reason != "" {
		t.Fatalf("valid save refused: %s", reason)
	}
	for _, values := range []map[string]any{
		{"mode": "mirror"},
		{"allow": "npm:lodash"},
		{"allow": []any{1}},
		{"allow": []any{"lodash"}},
		{"allow": make([]any, MaxCodePackageEntries+1)},
	} {
		if ValidateCodePackageValues(values) == "" {
			t.Errorf("%v was accepted", values)
		}
	}
}

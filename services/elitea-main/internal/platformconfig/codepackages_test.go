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
		{"mode": "mirrors"},
		{"mode": "mirror", "npm_registry": "", "jsr_registry": "", "crates_registry": "", "pyodide_registry": "", "pypi_registry": ""},
		{"pyodide_registry": "http://pyodide.mirror.example/"},
		{"pypi_registry": "sparse+https://pypi.mirror.example/simple/"},
		{"pypi_registry": "https://pypi.mirror.example/simple"},
		{"pyodide_registry": 7},
		{"npm_registry": "http://npm.mirror.example/"},
		{"npm_registry": "https://npm.mirror.example"},
		{"npm_registry": "https://npm.mirror.example:8443/"},
		{"npm_registry": "https://user:secret@npm.mirror.example/"},
		{"npm_registry": "https://10.0.0.1/"},
		{"jsr_registry": "sparse+https://jsr.mirror.example/"},
		{"crates_registry": "https://crates.mirror.example/"},
		{"crates_registry": 7},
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

// #3490, #3491: mirror mode and its registries.
func TestCodePackageMirrorSettings(t *testing.T) {
	for _, values := range []map[string]any{
		{"mode": "mirror", "npm_registry": "https://npm.mirror.example/repository/npm/"},
		{"mode": "mirror", "crates_registry": "sparse+https://crates.mirror.example/index/", "allow": []any{"crates:serde"}},
		// A per-key save of the mode alone keeps the stored registries.
		{"mode": "mirror"},
		{"npm_registry": ""},
	} {
		if reason := ValidateCodePackageValues(values); reason != "" {
			t.Errorf("%v refused: %s", values, reason)
		}
	}
	got := CodePackageSettingsFromValues(Values{
		"mode":            "mirror",
		"npm_registry":    "https://npm.mirror.example/",
		"jsr_registry":    "https://jsr.mirror.example/",
		"crates_registry": "not a url",
	})
	if got.Mode != CodePackagesMirror || got.NpmRegistry != "https://npm.mirror.example/" ||
		got.JsrRegistry != "https://jsr.mirror.example/" || got.CratesRegistry != "" {
		t.Fatalf("mirror settings = %+v", got)
	}
	// Mirror mode with no usable registry narrows to the allowlist.
	if got := CodePackageSettingsFromValues(Values{"mode": "mirror", "npm_registry": "http://x.example/"}); got.Mode != CodePackagesAllowlist {
		t.Fatalf("mirror without a registry = %+v", got)
	}
	if host := CodePackageRegistryHost("sparse+https://crates.mirror.example/index/", true); host != "crates.mirror.example" {
		t.Fatalf("crates host = %q", host)
	}
}

// #3666: the Python mirrors are a pair; half a pair serves no Python.
func TestCodePackagePythonMirrorSettings(t *testing.T) {
	python := Values{
		"mode":             "mirror",
		"pyodide_registry": "https://pyodide.mirror.example/pyodide/v0.29.0/full/",
		"pypi_registry":    "https://pypi.mirror.example/simple/",
	}
	if reason := ValidateCodePackageValues(python); reason != "" {
		t.Fatalf("Python mirrors refused: %s", reason)
	}
	got := CodePackageSettingsFromValues(python)
	if got.Mode != CodePackagesMirror || !got.HasRegistry() ||
		got.PyodideRegistry != "https://pyodide.mirror.example/pyodide/v0.29.0/full/" ||
		got.PypiRegistry != "https://pypi.mirror.example/simple/" {
		t.Fatalf("Python mirror settings = %+v", got)
	}
	// `pyodide_registry` without valid `pypi_registry` cannot serve either
	// runtime and narrows to the allowlist.
	for _, values := range []Values{
		{"mode": "mirror", "pyodide_registry": "https://pyodide.mirror.example/"},
		{"mode": "mirror", "pyodide_registry": "https://pyodide.mirror.example/", "pypi_registry": "http://pypi.mirror.example/"},
	} {
		got := CodePackageSettingsFromValues(values)
		if got.Mode != CodePackagesAllowlist || got.PyodideRegistry != "" || got.PypiRegistry != "" {
			t.Errorf("%v = %+v", values, got)
		}
	}
	// `pypi_registry` alone serves native CPython mirror mode.
	pypiOnly := CodePackageSettingsFromValues(Values{
		"mode":          "mirror",
		"pypi_registry": "https://pypi.mirror.example/simple/",
	})
	if pypiOnly.Mode != CodePackagesMirror || !pypiOnly.HasRegistry() ||
		pypiOnly.PyodideRegistry != "" || pypiOnly.PypiRegistry != "https://pypi.mirror.example/simple/" {
		t.Fatalf("pypi-only mirror settings = %+v", pypiOnly)
	}
	// A save whose result leaves `pyodide_registry` without `pypi_registry` is refused.
	for _, refused := range []struct{ stored, save map[string]any }{
		{map[string]any{}, map[string]any{"pyodide_registry": "https://pyodide.mirror.example/"}},
		{python, map[string]any{"pypi_registry": ""}},
		{map[string]any{}, map[string]any{"mode": "mirror", "npm_registry": "", "pyodide_registry": "", "pypi_registry": ""}},
	} {
		if ValidateCodePackageMirrorResult(refused.stored, refused.save) == "" {
			t.Errorf("%v over %v was accepted", refused.save, refused.stored)
		}
	}
	// `pypi_registry` alone is accepted for native CPython mirror mode.
	if reason := ValidateCodePackageMirrorResult(map[string]any{"mode": "allowlist"}, map[string]any{"pypi_registry": "https://pypi.mirror.example/simple/"}); reason != "" {
		t.Fatalf("pypi-only save refused: %s", reason)
	}
	if reason := ValidateCodePackageMirrorResult(map[string]any{}, python); reason != "" {
		t.Fatalf("a complete Python pair was refused: %s", reason)
	}
	if reason := ValidateCodePackageMirrorResult(python, map[string]any{"pyodide_registry": "", "pypi_registry": "", "npm_registry": "https://npm.mirror.example/"}); reason != "" {
		t.Fatalf("clearing the pair beside another mirror was refused: %s", reason)
	}
	// A half pair already stored does not block an unrelated save.
	half := map[string]any{"mode": "allowlist", "pyodide_registry": "https://pyodide.mirror.example/"}
	if reason := ValidateCodePackageMirrorResult(half, map[string]any{"allow": []any{"pypi:humanize"}}); reason != "" {
		t.Fatalf("an unrelated save over a stored half pair was refused: %s", reason)
	}
	if ValidateCodePackageMirrorResult(half, map[string]any{"pyodide_registry": "https://pyodide2.mirror.example/"}) == "" {
		t.Fatal("a save that writes pyodide_registry without pypi_registry was accepted")
	}
}

// #3490: a save is judged with the stored values it leaves in place.
func TestValidateCodePackageMirrorResult(t *testing.T) {
	stored := map[string]any{"mode": "mirror", "npm_registry": "https://npm.mirror.example/"}
	if reason := ValidateCodePackageMirrorResult(stored, map[string]any{"jsr_registry": "https://jsr.mirror.example/"}); reason != "" {
		t.Fatalf("a save that keeps a registry was refused: %s", reason)
	}
	if reason := ValidateCodePackageMirrorResult(map[string]any{"npm_registry": "https://npm.mirror.example/"}, map[string]any{"mode": "mirror"}); reason != "" {
		t.Fatalf("mirror over a stored registry was refused: %s", reason)
	}
	for _, refused := range []struct{ stored, save map[string]any }{
		{stored, map[string]any{"npm_registry": ""}},
		{map[string]any{}, map[string]any{"mode": "mirror"}},
	} {
		if ValidateCodePackageMirrorResult(refused.stored, refused.save) == "" {
			t.Errorf("%v over %v was accepted", refused.save, refused.stored)
		}
	}
	if reason := ValidateCodePackageMirrorResult(stored, map[string]any{"mode": "allowlist", "npm_registry": ""}); reason != "" {
		t.Fatalf("leaving mirror mode was refused: %s", reason)
	}
}

package vaultkey

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// key returns a distinct, recognisable Fernet key for seed. The seed is part
// of the material, so a no-leak assertion can search for it.
func key(seed string) string {
	raw := []byte(strings.Repeat(seed, 32)[:32])
	return base64.URLEncoding.EncodeToString(raw)
}

func ringJSON(active string, keys map[string]string) string {
	parts := make([]string, 0, len(keys))
	for kid, value := range keys {
		parts = append(parts, fmt.Sprintf("%q:%q", kid, value))
	}
	return fmt.Sprintf(`{"active":%q,"keys":{%s}}`, active, strings.Join(parts, ","))
}

func assertNoMaterial(t *testing.T, text string, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if k != "" && strings.Contains(text, k) {
			t.Fatalf("output carries key material: %q", text)
		}
	}
}

func TestParseReadsTheFileRing(t *testing.T) {
	t.Parallel()
	a, b := key("A"), key("B")
	ring, err := Parse([]byte(ringJSON("b2026", map[string]string{"legacy": a, "b2026": b})))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if ring.Active() != "b2026" {
		t.Fatalf("Active() = %q, want b2026", ring.Active())
	}
	if got := strings.Join(ring.KeyIDs(), ","); got != "b2026,legacy" {
		t.Fatalf("KeyIDs() = %q", got)
	}
	got, err := ring.Key("legacy")
	if err != nil || string(got) != a {
		t.Fatalf("Key(legacy) = %v, %v; want the legacy key", got != nil, err)
	}
	raw, err := ring.Raw("b2026")
	if err != nil || len(raw) != 32 || string(raw) != strings.Repeat("B", 32) {
		t.Fatalf("Raw(b2026) = %d bytes, %v", len(raw), err)
	}
	if !ring.HoldsKey("legacy", []byte(a)) || ring.HoldsKey("legacy", []byte(b)) {
		t.Fatal("HoldsKey does not compare by key")
	}
	assertNoMaterial(t, ring.String()+fmt.Sprintf("%v %#v %+v", ring, ring, ring), a, b)
}

// The SECRETS_MASTER_KEY fallback: one key under the fixed kid legacy, which
// is also the kid of every row stored before the ring existed.
func TestSingleGivesTheLegacyKeyID(t *testing.T) {
	t.Parallel()
	a := key("L")
	ring, err := Single(LegacyKeyID, []byte(a))
	if err != nil {
		t.Fatalf("Single: %v", err)
	}
	if ring.Active() != LegacyKeyID || !ring.Has(LegacyKeyID) || len(ring.KeyIDs()) != 1 {
		t.Fatalf("Single(legacy) = %s", ring)
	}
	if RowKeyID(nil) != LegacyKeyID {
		t.Fatal("a NULL key id must resolve to legacy")
	}
	empty := ""
	if RowKeyID(&empty) != LegacyKeyID {
		t.Fatal("an empty key id must resolve to legacy")
	}
	other := "b2026"
	if RowKeyID(&other) != "b2026" {
		t.Fatal("a stored key id must be kept")
	}
}

func TestUnknownKeyIDIsATypedErrorNamingTheKid(t *testing.T) {
	t.Parallel()
	ring, err := Single(LegacyKeyID, []byte(key("L")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ring.Key("gone-2025")
	var unknown *UnknownKeyIDError
	if !errors.As(err, &unknown) || unknown.KeyID != "gone-2025" || !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("Key(unknown) = %v; want an UnknownKeyIDError naming gone-2025", err)
	}
	if !strings.Contains(err.Error(), "gone-2025") {
		t.Fatalf("error %q does not name the kid", err)
	}
	if _, err := ring.Raw("gone-2025"); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("Raw(unknown) = %v", err)
	}
}

func TestParseRefusesMalformedRings(t *testing.T) {
	t.Parallel()
	a, b := key("A"), key("B")
	short := base64.URLEncoding.EncodeToString([]byte("SHORT-KEY-MATERIAL-0123456789!!"))
	cases := []struct {
		name    string
		data    string
		message string
	}{
		{"empty", "", "1 to"},
		{"not json", "active=legacy", "not a JSON object"},
		{"trailing data", ringJSON("legacy", map[string]string{"legacy": a}) + "{}", "after its JSON object"},
		{"unknown field", `{"active":"legacy","keys":{"legacy":"` + a + `"},"extra":1}`, "not a JSON object"},
		{"no active", `{"keys":{"legacy":"` + a + `"}}`, "no active key id"},
		{"missing active kid", ringJSON("b2026", map[string]string{"legacy": a}), `active key id "b2026" has no key`},
		{"invalid active kid", ringJSON("B 2026", map[string]string{"legacy": a}), "active key id is not a valid"},
		{"no keys object", `{"active":"legacy"}`, "no keys object"},
		{"keys not an object", `{"active":"legacy","keys":["` + a + `"]}`, "JSON object of key id"},
		{"no keys", `{"active":"legacy","keys":{}}`, "holds no keys"},
		{"duplicate kid", `{"active":"legacy","keys":{"legacy":"` + a + `","legacy":"` + b + `"}}`, "listed twice"},
		{"invalid kid", ringJSON("legacy", map[string]string{"legacy": a, "Upper": b}), "not a valid key id"},
		{"kid too long", ringJSON("legacy", map[string]string{"legacy": a, strings.Repeat("k", 33): b}), "not a valid key id"},
		{"non-string key", `{"active":"legacy","keys":{"legacy":42}}`, "not a JSON string"},
		{"malformed key", ringJSON("legacy", map[string]string{"legacy": "not-a-key"}), "not a base64url-encoded 32-byte"},
		{"short key", ringJSON("legacy", map[string]string{"legacy": short}), "not a base64url-encoded 32-byte"},
		{"key with a space", ringJSON("legacy", map[string]string{"legacy": a[:43] + " "}), "not a base64url-encoded 32-byte"},
		{"duplicate keys", ringJSON("legacy", map[string]string{"legacy": a, "b2026": a}), `"b2026" and "legacy" hold the same key`},
		{"standard base64 of the same key", ringJSON("legacy", map[string]string{"legacy": a, "copy": strings.NewReplacer("-", "+", "_", "/").Replace(a)}), "hold the same key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ring, err := Parse([]byte(tc.data))
			if err == nil {
				t.Fatalf("Parse accepted %s: %s", tc.name, ring)
			}
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("error %v is not ErrMalformed", err)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error %q does not say %q", err, tc.message)
			}
			assertNoMaterial(t, err.Error(), a, b, short, "SHORT-KEY")
		})
	}
}

func TestNewRefusesTooManyKeys(t *testing.T) {
	t.Parallel()
	keys := map[string][]byte{}
	for i := 0; i <= MaxKeys; i++ {
		keys[fmt.Sprintf("k%02d", i)] = []byte(key(fmt.Sprintf("%c", 'A'+i)))
	}
	if _, err := New("k00", keys); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("New with %d keys = %v; want a refusal", len(keys), err)
	}
}

func TestDestroyClearsTheKeys(t *testing.T) {
	t.Parallel()
	ring, err := Single(LegacyKeyID, []byte(key("D")))
	if err != nil {
		t.Fatal(err)
	}
	clone := ring.Clone()
	ring.Destroy()
	if ring.Has(LegacyKeyID) {
		t.Fatal("a destroyed ring still holds its key")
	}
	if !clone.Has(LegacyKeyID) {
		t.Fatal("Destroy reached a clone")
	}
}

func writeRingFile(t *testing.T, data string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "keyring.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFileSourceLoadsAMountedRing(t *testing.T) {
	t.Parallel()
	a := key("F")
	for _, mode := range []os.FileMode{0o400, 0o444, 0o600} {
		path := writeRingFile(t, ringJSON("legacy", map[string]string{"legacy": a})+"\n", mode)
		ring, err := FileSource{Path: path}.Load(context.Background())
		if err != nil {
			t.Fatalf("mode %#o: Load: %v", mode, err)
		}
		if ring.Active() != LegacyKeyID {
			t.Fatalf("mode %#o: Active() = %q", mode, ring.Active())
		}
	}
}

// The layout a Kubernetes Secret volume creates: the file name is a link
// into a ..data directory in the same mount.
func TestFileSourceFollowsTheSecretVolumeLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := filepath.Join(dir, "..2026_12_10")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "keyring.json"), []byte(ringJSON("legacy", map[string]string{"legacy": key("S")})), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..2026_12_10", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "keyring.json"), filepath.Join(dir, "keyring.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := (FileSource{Path: filepath.Join(dir, "keyring.json")}).Load(context.Background()); err != nil {
		t.Fatalf("Load through the Secret volume links: %v", err)
	}
}

func TestFileSourceFailsClosed(t *testing.T) {
	t.Parallel()
	a := key("X")
	valid := ringJSON("legacy", map[string]string{"legacy": a})
	outside := writeRingFile(t, valid, 0o400)
	linkDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linkDir, "keyring.json")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		path    string
		message string
	}{
		{"missing file", filepath.Join(t.TempDir(), "keyring.json"), "no such file"},
		{"relative path", "keyring.json", "absolute, clean path"},
		{"unclean path", t.TempDir() + "/x/../keyring.json", "absolute, clean path"},
		{"directory", t.TempDir(), "not a regular file"},
		{"writable by group", writeRingFile(t, valid, 0o620), "writable by group or others"},
		{"writable by others", writeRingFile(t, valid, 0o446), "writable by group or others"},
		{"executable", writeRingFile(t, valid, 0o500), "executable"},
		{"link out of its directory", filepath.Join(linkDir, "keyring.json"), "outside its mount directory"},
		{"malformed content", writeRingFile(t, `{"active":"legacy","keys":{"legacy":"nope"}}`, 0o400), "not a base64url-encoded"},
		{"oversized", writeRingFile(t, strings.Repeat(" ", MaxFileBytes+1), 0o400), "1 to"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := FileSource{Path: tc.path}.Load(context.Background())
			if err == nil {
				t.Fatalf("Load accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("error %q does not say %q", err, tc.message)
			}
			assertNoMaterial(t, err.Error(), a)
		})
	}
}

func TestFileSourceHonoursACancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (FileSource{Path: "/nonexistent"}).Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load(cancelled) = %v", err)
	}
}

var _ KeySource = FileSource{}

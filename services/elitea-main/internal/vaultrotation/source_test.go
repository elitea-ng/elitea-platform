package vaultrotation

// Issue 2957: every HKDF derivation over the vault master key goes through
// internal/vaultseal, so every derived store names the key id of its rows and
// the rotation sees it. A new store that calls hkdf.Key itself would seal
// rows no rotation re-seals, which become unreadable once their key id leaves
// the ring.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// hkdfOutsideTheRing are the files that call hkdf.Key over something that is
// not the vault master key, with the reason.
var hkdfOutsideTheRing = map[string]string{
	// RFC 8291 message encryption: an ECDH shared secret and the
	// subscription's auth secret, per message.
	"internal/application/webpush/crypto.go": "Web Push content encryption (RFC 8291)",
	// The one derivation over the ring.
	"internal/vaultseal/seal.go": "the versioned helper itself",
	// Test support: writes the pre-#2957 bare envelope a test seeds.
	"internal/vaultseal/vaultsealtest/ring.go": "test fixture for legacy envelopes",
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func goSources(t *testing.T, root string, visit func(rel, text string)) {
	t.Helper()
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			visit(filepath.ToSlash(rel), string(body))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestEveryMasterKeyDerivationGoesThroughVaultseal(t *testing.T) {
	root := moduleRoot(t)
	call := regexp.MustCompile(`\bhkdf\.(Key|Extract|Expand)\(`)
	var offenders []string
	goSources(t, root, func(rel, text string) {
		if !call.MatchString(text) {
			return
		}
		if _, ok := hkdfOutsideTheRing[rel]; !ok {
			offenders = append(offenders, rel)
		}
	})
	if len(offenders) > 0 {
		t.Fatalf("these files derive a key with crypto/hkdf directly; derive from the vault key ring with "+
			"vaultseal.New (and declare the store's table in vaultrotation.Tables), or list the file in "+
			"hkdfOutsideTheRing with the reason its root is not the vault master key: %v", offenders)
	}
	// The allowlist must not outlive its reasons.
	for rel := range hkdfOutsideTheRing {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil || !call.Match(body) {
			t.Errorf("%s is in hkdfOutsideTheRing but no longer calls crypto/hkdf; remove it", rel)
		}
	}
}

// Every label a store seals under is a table the rotation re-seals, or one of
// the two stateless values that expire instead.
func TestEveryVaultsealLabelIsRotatedOrStateless(t *testing.T) {
	labels := map[string]bool{}
	for _, table := range Tables() {
		if err := table.Validate(); err != nil {
			t.Fatal(err)
		}
		labels[table.Label] = true
	}
	for _, label := range StatelessLabels {
		labels[label] = true
	}
	root := moduleRoot(t)
	newCall := regexp.MustCompile(`vaultseal\.New\([^,]+,\s*([A-Za-z_]+)\)`)
	stringConst := regexp.MustCompile(`(?m)^\s*(?:const\s+)?([A-Za-z]+)\s*=\s*"(elitea/[^"]+)"`)
	aliasConst := regexp.MustCompile(`(?m)^\s*(?:const\s+)?([a-z][A-Za-z]*)\s*=\s*([A-Z][A-Za-z]*)\s*$`)
	calls := 0
	goSources(t, root, func(rel, text string) {
		if rel == "internal/vaultseal/seal.go" || rel == "internal/vaultrotation/rotate.go" ||
			rel == "cmd/elitea-migrate/switch_secrets.go" {
			// the helper itself, the rotation's loop over Tables, and the
			// switch step that opens a sealer for the label of each store it
			// seals again (the label is an argument there, not a constant)
			return
		}
		consts := map[string]string{}
		for _, m := range stringConst.FindAllStringSubmatch(text, -1) {
			consts[m[1]] = m[2]
		}
		for _, m := range aliasConst.FindAllStringSubmatch(text, -1) {
			if v, ok := consts[m[2]]; ok {
				consts[m[1]] = v
			}
		}
		for _, m := range newCall.FindAllStringSubmatch(text, -1) {
			calls++
			value, ok := consts[m[1]]
			if !ok {
				t.Errorf("%s: vaultseal.New with label %s, which is not a string constant of the file", rel, m[1])
				continue
			}
			if !labels[value] {
				t.Errorf("%s seals under %q, which is neither a vaultrotation table nor a stateless label", rel, value)
			}
		}
	})
	if calls < 8 {
		t.Fatalf("found only %d vaultseal.New calls; the scan is broken", calls)
	}
	if !slices.Contains(StatelessLabels, "elitea/mcp-response-cursor/v1") {
		t.Error("the MCP response cursor must stay stateless")
	}
}

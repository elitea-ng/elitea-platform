package account

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #2974: the gateway binary can decrypt no project's vault. elitea-main
// answers every provider and guardrail secret; the gateway holds no vault key
// and has no code that unwraps one. This source test keeps it that way.

// forbiddenVaultNames are the names no non-test Go file of the gateway module
// may contain: the vault key variables and the vault tables.
var forbiddenVaultNames = []string{
	"SECRETS_" + "MASTER_KEY",
	"ELITEA_VAULT_" + "KEYRING_FILE",
	"ELITEA_DEV_ALLOW_" + "UNWRAPPED_SECRETS",
	"centry.secrets" + "_key",
	"centry.secrets" + "_data",
}

// forbiddenVaultImports are import path fragments of a Fernet or vault
// package.
var forbiddenVaultImports = []string{"fernet", "/vault", "secretbox"}

// vaultViolations returns the forbidden names and imports in one Go source.
func vaultViolations(src string) []string {
	var out []string
	for _, name := range forbiddenVaultNames {
		if strings.Contains(src, name) {
			out = append(out, name)
		}
	}
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		importLine := strings.HasPrefix(line, "import") || strings.HasPrefix(line, `"`) || strings.HasPrefix(line, "_ ")
		if !importLine || !strings.Contains(line, `"`) {
			continue
		}
		lower := strings.ToLower(line)
		for _, frag := range forbiddenVaultImports {
			if strings.Contains(lower, frag) {
				out = append(out, "import "+frag)
			}
		}
	}
	return out
}

// The one exception: cmd/elitea-llm-gateway/credential_resolver.go names the
// retired key in two parts to warn that it is ignored. It must never read
// it into a value that is kept.
func TestGatewayHoldsNoVaultKey(t *testing.T) {
	root := filepath.Join("..", "..")
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if v := vaultViolations(string(data)); len(v) > 0 {
			t.Errorf("%s names the project vault (%s): the gateway must take every secret from elitea-main (issue #2974)",
				path, strings.Join(v, ", "))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A walk that finds nothing proves nothing.
	if scanned < 100 {
		t.Fatalf("scanned %d Go files; the walk did not reach the module", scanned)
	}
}

// The fixtures prove the scan fails on each kind of violation.
func TestGatewayHoldsNoVaultKey_FixturesFail(t *testing.T) {
	for _, name := range []string{"reads_master_key.go.txt", "imports_fernet.go.txt"} {
		data, err := os.ReadFile(filepath.Join("testdata", "no_vault_key", name))
		if err != nil {
			t.Fatal(err)
		}
		if len(vaultViolations(string(data))) == 0 {
			t.Errorf("fixture %s passed the scan; the scan is blind", name)
		}
	}
	for _, name := range forbiddenVaultNames {
		if len(vaultViolations("var x = \""+name+"\"")) == 0 {
			t.Errorf("the scan does not refuse %s", name)
		}
	}
}

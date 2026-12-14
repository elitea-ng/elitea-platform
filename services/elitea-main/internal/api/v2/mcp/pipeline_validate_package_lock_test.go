package mcp

import (
	"context"
	"strings"
	"testing"
)

// #3493: a Code node's package_lock is bounded in Main as in the worker.
func TestValidatePipelineYAMLBoundsTheCodePackageLock(t *testing.T) {
	pipeline := func(lock string) string {
		return `
state:
  input: str
entry_point: run
nodes:
  - id: run
    type: code
    language: typescript
    code:
      type: fixed
      value: "export default 1;"
` + lock + `
    input: [input]
    output: [input]
    transition: END
`
	}
	hasLockError := func(lock string) bool {
		report := ValidatePipelineYAML(context.Background(), nil, 7, nil, nil, "lock", "chat", pipeline(lock))
		for _, issue := range report.Errors {
			if issue.Rule == "R_CODE_PACKAGE_LOCK" {
				return true
			}
		}
		return false
	}
	for _, valid := range []string{
		"",
		"    package_lock:\n      is-number@7.0.0: sha512-abc\n",
		"    package_lock:\n      '@std/path@1.0.8': sha256-abc\n      'https://jsr.io/@std/path/1.0.8/mod.ts': " + strings.Repeat("a", 64) + "\n",
	} {
		if hasLockError(valid) {
			t.Fatalf("valid lock refused: %q", valid)
		}
	}
	for _, invalid := range []string{
		"    package_lock: {}\n",
		"    package_lock: [a]\n",
		"    package_lock:\n      left-pad: sha512-abc\n",
		"    package_lock:\n      left-pad@1.0.0: ''\n",
		"    package_lock:\n      left-pad@1.0.0: 'two words'\n",
		"    package_lock:\n      left-pad@1.0.0: 7\n",
		"    package_lock:\n      left-pad@1.0.0: " + strings.Repeat("a", 257) + "\n",
	} {
		if !hasLockError(invalid) {
			t.Fatalf("invalid lock admitted: %q", invalid)
		}
	}
}

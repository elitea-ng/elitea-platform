package credentialscan

import "testing"

func TestAReferenceToASecretIsNotCredentialMaterial(t *testing.T) {
	if path, found := ContainsCredentialMaterial(map[string]any{"token": "{{secret.GITHUB_TOKEN}}"}); found {
		t.Fatalf("a named reference was flagged at %s", path)
	}
}

func TestACredentialFieldWithALiteralIsFound(t *testing.T) {
	path, found := ContainsCredentialMaterial(map[string]any{"nodes": []any{map[string]any{"password": "hunter2hunter2"}}})
	if !found || path != "nodes.password" {
		t.Fatalf("found=%v path=%q", found, path)
	}
}

func TestARawKeyInProseIsFound(t *testing.T) {
	if _, found := ContainsCredentialMaterial(map[string]any{"task": "use sk-abcdefghijklmnopqrstuvwxyz0123456789 to call"}); !found {
		t.Fatal("a raw key in a prompt was not found")
	}
}

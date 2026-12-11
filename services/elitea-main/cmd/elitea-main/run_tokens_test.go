package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

// Issue 2972: the run_token key is the keys file's purpose, else derived from
// the Form graph's PAT signing key. Without either the composition refuses,
// rather than derive a key from APPLICATION_SECRET_KEY that no earlier run
// token was signed under.
func TestRunTokenRegistryNeverFallsBackToTheApplicationSecret(t *testing.T) {
	const secret = "an-application-secret-key-of-32-bytes-or-more"
	registry, err := keys.New(keys.Options{ApplicationSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTokenRegistry(registry, nil); err == nil ||
		!strings.Contains(err.Error(), "run_token") || !strings.Contains(err.Error(), keys.FileEnv) {
		t.Fatalf("no Form root and no file purpose = %v, want a refusal naming run_token and %s", err, keys.FileEnv)
	}

	formRoot := []byte("the-form-graph-pat-signing-key-0123456789")
	rooted, err := runTokenRegistry(registry, formRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := rooted.Purpose(keys.RunToken).Key(runtoken.KeyDerivationLabel)
	if bytes.Equal(got, registry.Purpose(keys.RunToken).Key(runtoken.KeyDerivationLabel)) {
		t.Fatal("the Form root did not replace the application secret root")
	}

	file := []byte(`{"purposes":{"run_token":{"active":"k2","keys":{` +
		`"k2":{"key":"` + strings.Repeat("A", 42) + `w"}}}}}`)
	fromFile, err := keys.New(keys.Options{ApplicationSecret: secret, File: file})
	if err != nil {
		t.Fatal(err)
	}
	filed, err := runTokenRegistry(fromFile, nil)
	if err != nil || filed.Purpose(keys.RunToken).ActiveKeyID() != "k2" {
		t.Fatalf("a file purpose without a Form root = %v, want the file's k2", err)
	}
}

package secrets

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
)

// A secret with a list of allowed hosts is handed to no caller that names no
// destination, and to a caller only for a destination on the list. Without the
// change every caller got the value.
func TestResolveSecretValueRefusesABoundSecretWithoutADestination(t *testing.T) {
	pool := newSecretsPool(t)
	seedProjectVault(t, pool, "7")
	h := NewHandler(pool)
	keyRow, _ := rawVaultBlobs(t, pool, dbKey("7"))
	key, err := h.decryptKey(keyRow, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	sealed, err := fernetEncrypt(key, []byte(`{"secrets":{"bound":"v-bound","plain":"v-plain"},"hidden_secrets":{},"allowed_hosts":{"bound":["api.example.com"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(context.Background(), `UPDATE centry.secrets_data SET data=$1 WHERE id=$2`, sealed, dbKey("7")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	refusal := func(err error, kind secrethosts.Kind) {
		t.Helper()
		var r *secrethosts.Refusal
		if !errors.As(err, &r) || r.Kind != kind || r.Secret != "bound" {
			t.Fatalf("want a %s refusal naming the secret, got %v", kind, err)
		}
	}

	if value, err := h.ResolveSecretValue(ctx, "7", "{{secret.plain}}"); err != nil || value != "v-plain" {
		t.Fatalf("an unbound secret is unchanged: %q %v", value, err)
	}
	_, err = h.ResolveSecretValue(ctx, "7", "{{secret.bound}}")
	refusal(err, secrethosts.KindNoDestination)

	value, err := h.ResolveSecretValueFor(ctx, "7", "{{secret.bound}}", "https://api.example.com/v1")
	if err != nil || value != "v-bound" {
		t.Fatalf("a listed destination: %q %v", value, err)
	}
	_, err = h.ResolveSecretValueFor(ctx, "7", "{{secret.bound}}", "https://evil.example.org/")
	refusal(err, secrethosts.KindNotListed)
	// Every destination must be on the list, not one of them.
	_, err = h.ResolveSecretValueFor(ctx, "7", "{{secret.bound}}", "https://api.example.com/", "https://evil.example.org/")
	refusal(err, secrethosts.KindNotListed)
	// The same host on another port is another destination only when the entry names a port.
	if _, err = h.ResolveSecretValueFor(ctx, "7", "{{secret.bound}}", "https://api.example.com:8443/"); err != nil {
		t.Fatalf("an entry without a port allows any port: %v", err)
	}
}

// The stored list survives a write of the secret and a write of another secret
// through the routes' own document type.
func TestHandlerDocumentKeepsTheListWhenAnotherSecretIsWritten(t *testing.T) {
	v := decodeVault(t, `{"secrets":{"bound":"b"},"hidden_secrets":{},"allowed_hosts":{"bound":["api.example.com"]}}`)
	v.Secrets["other"] = "o"
	if got := encodedStored(t, v).AllowedHosts["bound"]; len(got) != 1 || got[0] != "api.example.com" {
		t.Fatalf("a write of another secret drops the list: %v", got)
	}
}

// Issue 4105: with the administrator setting on, a reader that sends the value
// refuses a secret that has no list, and a reader that does not send it keeps
// reading. Fails without the change: every reader returned the value.
func TestRequiringAListRefusesAnUnlistedSecretForTheReadersThatSendIt(t *testing.T) {
	pool := newSecretsPool(t)
	seedProjectVault(t, pool, "7")
	h := NewHandler(pool)
	keyRow, _ := rawVaultBlobs(t, pool, dbKey("7"))
	key, err := h.decryptKey(keyRow, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	sealed, err := fernetEncrypt(key, []byte(`{"secrets":{"bound":"v-bound","plain":"v-plain"},"hidden_secrets":{},"allowed_hosts":{"bound":["api.example.com"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(context.Background(), `UPDATE centry.secrets_data SET data=$1 WHERE id=$2`, sealed, dbKey("7")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wantKind := func(err error, kind secrethosts.Kind) {
		t.Helper()
		var r *secrethosts.Refusal
		if !errors.As(err, &r) || r.Kind != kind || r.Secret != "plain" {
			t.Fatalf("want a %s refusal naming the secret, got %v", kind, err)
		}
	}
	h.requireHosts = func(context.Context) (bool, error) { return true, nil }
	_, err = h.ResolveSecretValueFor(ctx, "7", "{{secret.plain}}", "https://api.example.com/")
	wantKind(err, secrethosts.KindListRequired)
	_, err = h.ResolveSecretValueReturned(ctx, "7", "{{secret.plain}}")
	wantKind(err, secrethosts.KindListRequired)
	// A value that no host receives is read as before.
	if value, err := h.ResolveSecretValue(ctx, "7", "{{secret.plain}}"); err != nil || value != "v-plain" {
		t.Fatalf("a reader that sends nothing: %q %v", value, err)
	}
	// A listed secret passes the setting.
	if value, err := h.ResolveSecretValueFor(ctx, "7", "{{secret.bound}}", "https://api.example.com/"); err != nil || value != "v-bound" {
		t.Fatalf("a listed secret: %q %v", value, err)
	}
	// An unreadable setting refuses, never passes.
	h.requireHosts = func(context.Context) (bool, error) { return false, errors.New("down") }
	_, err = h.ResolveSecretValueFor(ctx, "7", "{{secret.plain}}", "https://api.example.com/")
	wantKind(err, secrethosts.KindUnreadable)
	h.requireHosts = func(context.Context) (bool, error) { return false, nil }
	if value, err := h.ResolveSecretValueFor(ctx, "7", "{{secret.plain}}", "https://api.example.com/"); err != nil || value != "v-plain" {
		t.Fatalf("the setting off: %q %v", value, err)
	}
}

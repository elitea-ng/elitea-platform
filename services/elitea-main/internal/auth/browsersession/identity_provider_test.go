package browsersession

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A session stores only a provider key in the form the idp_id column admits
// (shared 0314): anything else could forge a field of the lifecycle audit
// row's entity name, so it is dropped.
func TestIdentityProviderKeyAdmitsOnlyTheKeyForm(t *testing.T) {
	long := make([]byte, maxIdentityProviderKey+1)
	for i := range long {
		long[i] = 'a'
	}
	for key, want := range map[string]string{
		"corporate_sso":      "corporate_sso",
		"okta2":              "okta2",
		"":                   "",
		"@environment":       "",
		"Corporate":          "",
		"x reason=absolute":  "",
		"a=b":                "",
		"_leading":           "",
		"trailing_":          "",
		"double__underscore": "",
		string(long[:128]):   string(long[:128]),
		string(long):         "",
	} {
		if got := IdentityProviderKey(key); got != want {
			t.Errorf("IdentityProviderKey(%q) = %q, want %q", key, got, want)
		}
		if got := identityProviderParameter(key); (want == "") != (got == nil) {
			t.Errorf("identityProviderParameter(%q) = %v", key, got)
		}
	}
}

// A key outside the form is dropped at sign-in with a warning that names
// the plane and not the key; a key in the form is kept.
func TestCreateDropsAnIdentityProviderKeyOutsideTheFormAndSaysSo(t *testing.T) {
	var logs bytes.Buffer
	store := newMemoryStore()
	manager, err := NewManager(store, Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour},
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, key := range []string{"Corp-SSO", "corporate_sso"} {
		if _, err := manager.Create(ctx, NewSession{UserID: objectids.UserIDFromTestNumber(4), Provider: ProviderOIDC, IdentityProvider: key}); err != nil {
			t.Fatal(err)
		}
	}
	kept := map[string]int{}
	for _, row := range store.rows {
		kept[row.IdentityProvider]++
	}
	if kept[""] != 1 || kept["corporate_sso"] != 1 {
		t.Fatalf("stored identity providers = %v, want one dropped and corporate_sso", kept)
	}
	if !strings.Contains(logs.String(), "records no identity provider") || strings.Contains(logs.String(), "Corp-SSO") {
		t.Fatalf("log = %q, want one warning that does not quote the key", logs.String())
	}
	if strings.Count(logs.String(), "records no identity provider") != 1 {
		t.Fatalf("log = %q, want exactly one warning", logs.String())
	}
}

package pipelinetriggers

import (
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// An address has one form: the canonical text of a version 4 uuid, in either
// case. Every other spelling uuid.Parse takes, and every other version, is a
// malformed id and gets the single refusal.
func TestParseWebhookIDAcceptsOnlyTheCanonicalVersion4Text(t *testing.T) {
	good := uuid.New()
	for name, text := range map[string]string{
		"lower case": good.String(),
		"upper case": strings.ToUpper(good.String()),
	} {
		got, ok := parseWebhookID(text)
		if !ok || got != good {
			t.Errorf("%s: parseWebhookID(%q) = %v, %v; want %v", name, text, got, ok, good)
		}
	}
	for name, text := range map[string]string{
		"empty":             "",
		"a number":          "7",
		"a legacy token id": "0123456789abcdef0123456789abcdef",
		"no hyphens":        strings.ReplaceAll(good.String(), "-", ""),
		"braces":            "{" + good.String() + "}",
		"urn":               "urn:uuid:" + good.String(),
		"too long":          good.String() + "0",
		"not hex":           "zzzzzzzz-zzzz-4zzz-8zzz-zzzzzzzzzzzz",
		"version 1":         "6ba7b810-9dad-11d1-80b4-00c04fd430c8",
		"version 7":         "01890a5d-ac96-774b-bcb9-0a0e1b2c3d4e",
		"nil uuid":          uuid.Nil.String(),
		"a NUL":             good.String()[:35] + "\x00",
		"padded":            " " + good.String()[:35],
	} {
		if got, ok := parseWebhookID(text); ok {
			t.Errorf("%s: parseWebhookID(%q) = %v, want a refusal", name, text, got)
		}
	}
}

// The vault names are built from the webhook id: stable, different for the
// current and the previous secret, different per webhook, and a name the
// vault takes.
func TestWebhookVaultNamesComeFromTheWebhookID(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	valid := regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	names := map[string]string{
		"first current":   webhookSecretName(first),
		"first previous":  webhookPreviousSecretName(first),
		"second current":  webhookSecretName(second),
		"second previous": webhookPreviousSecretName(second),
	}
	seen := map[string]string{}
	for label, name := range names {
		if !valid.MatchString(name) || len(name) > 255 {
			t.Errorf("%s: %q is not a name the vault takes", label, name)
		}
		if other, dup := seen[name]; dup {
			t.Errorf("%s and %s share the vault name %q", label, other, name)
		}
		seen[name] = label
	}
	if webhookSecretName(first) != names["first current"] {
		t.Error("the vault name of a webhook is not stable")
	}
	// A legacy trigger and a webhook never share an entry.
	if name := vaultSecretName(first.String()); name == names["first current"] {
		t.Errorf("a webhook and a legacy trigger share the vault name %q", name)
	}
}

func TestWebhookAddressNamesNoProject(t *testing.T) {
	id := uuid.New()
	if got, want := webhookAddress(id), "/api/v2/hooks/"+id.String(); got != want {
		t.Fatalf("address = %q, want %q", got, want)
	}
}

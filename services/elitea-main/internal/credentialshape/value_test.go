package credentialshape

import (
	"reflect"
	"strings"
	"testing"
)

const (
	githubToken = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	openAIKey   = "sk-" + "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	jwtValue    = "eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0" + ".c2lnbmF0dXJlLXZhbHVlLWhlcmU"
)

func TestCredentialShaped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		key   string
		value any
		want  bool
	}{
		{"github token under api_token", "api_token", githubToken, true},
		{"provider key under api_key", "api_key", openAIKey, true},
		{"jwt under access_token", "access_token", jwtValue, true},
		{"bearer scheme before a token", "authorization", "Bearer " + githubToken, true},
		{"nested credential under a secret key", "credentials", map[string]any{"value": openAIKey}, true},
		{"token budget is not a secret key", "max_tokens", openAIKey, false},
		{"sort key is not a secret key", "sort_key", githubToken, false},
		{"a URL under a secret key", "api_key", "https://api.example.test/v1", false},
		{"a reference", "api_token", "{{secret.0123456789abcdef0123456789abcdef}}", false},
		{"a reference after a scheme word", "authorization", "Bearer {{secret.token}}", false},
		{"an empty value", "api_token", "", false},
		{"a short ordinary word", "password", "x", false},
		{"a number", "api_token", 42.0, false},
		{"a placeholder prefix alone", "api_key", "sk-", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := CredentialShaped(testCase.key, testCase.value); got != testCase.want {
				t.Fatalf("CredentialShaped(%q) = %t, want %t", testCase.key, got, testCase.want)
			}
		})
	}
}

func TestFindsNamesPathsAndNeverValues(t *testing.T) {
	t.Parallel()
	value := map[string]any{
		"api_token": githubToken,
		"url":       "https://example.test",
		"extra": map[string]any{
			"client_secret": openAIKey,
			"max_tokens":    4096.0,
		},
		"headers": []any{map[string]any{"token": jwtValue}},
		"kept":    "{{secret.abc}}",
	}
	got := Finds("settings", value)
	want := []string{"settings.api_token", "settings.extra.client_secret", "settings.headers.0.token"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Finds = %v, want %v", got, want)
	}
	for _, path := range got {
		for _, secret := range []string{githubToken, openAIKey, jwtValue} {
			if strings.Contains(path, secret) {
				t.Fatal("a path holds a value")
			}
		}
	}
}

func TestIsSecretReference(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"{{secret.a_b}}":          true,
		"Bearer {{secret.a}}":     true,
		"{{secret.a}} extra-text": false,
		"plain":                   false,
	} {
		if got := IsSecretReference(value); got != want {
			t.Fatalf("IsSecretReference(%q) = %t, want %t", value, got, want)
		}
	}
}

// Review: prose over the mask's size bound under a credential-ish key is not
// a credential; one long token still fails closed, and a credential in the
// prose's head is still found.
func TestLongProseIsNotACredential(t *testing.T) {
	prose := strings.Repeat("the rotation policy is reviewed every quarter. ", 2_000)
	if CredentialShaped("credential_notes", prose) {
		t.Fatal("long prose was read as a credential")
	}
	if !CredentialShaped("credential_notes", strings.Repeat("A", 70_000)) {
		t.Fatal("one oversize token must fail closed")
	}
	if !CredentialShaped("credential_notes", "token ghp_abcdefghijklmnopqrstuvwxyz0123456789 "+prose) {
		t.Fatal("a credential at the head of long prose was missed")
	}
}

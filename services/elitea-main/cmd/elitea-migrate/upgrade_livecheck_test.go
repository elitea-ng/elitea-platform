package main

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func envOf(pairs ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return func(name string) string { return m[name] }
}

func TestSettingsRefusals(t *testing.T) {
	key := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))
	full := []string{"SECRETS_MASTER_KEY", key, "DEPLOYMENT_URL", "https://example.test", "APPLICATION_SECRET_KEY", "k", "ELITEA_AI_PROJECT_ID", "1", "ELITEA_CONFIGURATIONS_ENABLED", "true"}
	for _, tc := range []struct {
		name  string
		facts selfCheckFacts
		env   []string
		want  string // a part of the one refusal, or "" for none
	}{
		{"everything set", selfCheckFacts{nativeClients: true, signIn: true}, full, ""},
		{"nothing to ask of", selfCheckFacts{}, []string{"SECRETS_MASTER_KEY", key}, ""},
		{"native client, no public address", selfCheckFacts{nativeClients: true}, []string{"SECRETS_MASTER_KEY", key}, "DEPLOYMENT_URL"},
		{"sign-in, no session key", selfCheckFacts{signIn: true}, []string{"SECRETS_MASTER_KEY", key}, "APPLICATION_SECRET_KEY"},
		{"sign-in, key file instead", selfCheckFacts{signIn: true}, []string{"SECRETS_MASTER_KEY", key, "ELITEA_KEYS_FILE", "/f"}, ""},
		{"no vault key", selfCheckFacts{}, nil, "SECRETS_MASTER_KEY"},
		{"vault key that is not a key", selfCheckFacts{}, []string{"SECRETS_MASTER_KEY", "short"}, "not valid"},
		{"development opt-out alone", selfCheckFacts{}, []string{"ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS", "true"}, ""},
		{"development opt-out next to sign-in", selfCheckFacts{}, []string{"ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS", "true", "OIDC_ISSUER_URL", "https://i.test", "APPLICATION_SECRET_KEY", "k"}, "development setting"},
		{"public project without the plane", selfCheckFacts{}, []string{"SECRETS_MASTER_KEY", key, "ELITEA_AI_PROJECT_ID", "1"}, "ELITEA_CONFIGURATIONS_ENABLED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := settingsRefusals(tc.facts, envOf(tc.env...))
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("want no refusal, got %v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("want one refusal about %q, got %v", tc.want, got)
			}
			if strings.Contains(strings.Join(got, " "), key) {
				t.Fatal("a refusal never holds a key")
			}
		})
	}
}

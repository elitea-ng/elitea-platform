package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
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

// The ring belongs to the process: the check can run twice with the same answer,
// and a vault can still be opened with the ring after it.
func TestVaultKeySettingsDoesNotDestroyTheCachedRing(t *testing.T) {
	key := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{6}, 32))
	get := envOf("SECRETS_MASTER_KEY", key)
	for i := 0; i < 2; i++ {
		if got := vaultKeySettings(get); len(got) != 0 {
			t.Fatalf("run %d: %v", i, got)
		}
	}
	lookup := func(name string) (string, bool) { v := get(name); return v, v != "" }
	ring, err := v2secrets.RingFromEnv(lookup)
	if err != nil || ring == nil {
		t.Fatalf("ring: %v %v", ring, err)
	}
	if _, err := ring.Raw(ring.Active()); err != nil {
		t.Fatalf("the ring was destroyed by the check: %v", err)
	}
}

func TestAnnounceNotProvenIsABlockAndALogRecord(t *testing.T) {
	var out, logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	announceNotProven(context.Background(), log, &out, nil)
	if out.Len() != 0 || logs.Len() != 0 {
		t.Fatal("nothing to say, nothing printed")
	}
	announceNotProven(context.Background(), log, &out, []string{"a column: time limit"})
	if !strings.Contains(out.String(), "NOT PROVEN BEFORE THE STOP") || !strings.Contains(out.String(), "a column: time limit") {
		t.Fatalf("the block: %q", out.String())
	}
	if !strings.Contains(logs.String(), "NOT PROVEN BEFORE THE STOP") || !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Fatalf("the record: %q", logs.String())
	}
}

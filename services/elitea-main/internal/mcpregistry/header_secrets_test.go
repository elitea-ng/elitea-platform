package mcpregistry

import (
	"errors"
	"testing"
)

func TestHeaderValueToSealTakesTypedTextOnly(t *testing.T) {
	t.Parallel()
	for value, want := range map[any]bool{
		"Bearer typed":                true,
		"plain":                       true,
		"":                            false,
		"   ":                         false,
		"{{secret.token}}":            false,
		"Bearer {{secret.token}}":     false,
		"prefix-{{secret.token}}-end": false,
		42:                            false,
		nil:                           false,
	} {
		if got := HeaderValueToSeal(value); got != want {
			t.Errorf("HeaderValueToSeal(%v) = %v, want %v", value, got, want)
		}
	}
}

func TestHeaderSealingSchemaListsTheHeadersToSeal(t *testing.T) {
	t.Parallel()
	settings := map[string]any{"headers": map[string]any{"A": "typed", "B": "{{secret.b}}", "C": ""}}
	schema, ok := HeaderSealingSchema(settings)
	properties, _ := schema["properties"].(map[string]any)
	if !ok || len(properties) != 1 || properties["A"] == nil {
		t.Fatalf("schema = %v, want A only", schema)
	}
	for _, settings := range []map[string]any{nil, {}, {"headers": nil}, {"headers": "text"}, {"headers": map[string]any{"B": "{{secret.b}}"}}} {
		if _, ok := HeaderSealingSchema(settings); ok {
			t.Fatalf("settings %v: want nothing to seal", settings)
		}
	}
}

func TestResolveHeaderSecretsReplacesEveryReference(t *testing.T) {
	t.Parallel()
	headers := map[string]string{"Authorization": "Bearer {{secret.a}}", "X-Both": "{{secret.a}}:{{secret.b}}", "X-Plain": "p"}
	resolved, err := ResolveHeaderSecrets(headers, func(name string) (string, error) { return "v-" + name, nil })
	if err != nil {
		t.Fatal(err)
	}
	if resolved["Authorization"] != "Bearer v-a" || resolved["X-Both"] != "v-a:v-b" || resolved["X-Plain"] != "p" {
		t.Fatalf("resolved = %v", resolved)
	}
	if headers["Authorization"] != "Bearer {{secret.a}}" {
		t.Fatal("the caller's map was written to")
	}
	missing := errors.New("missing")
	_, err = ResolveHeaderSecrets(map[string]string{"H": "{{secret.gone}}"}, func(string) (string, error) { return "", missing })
	var named *HeaderSecretError
	if !errors.As(err, &named) || named.Header != "H" || named.Secret != "gone" || !errors.Is(err, missing) {
		t.Fatalf("err = %v, want the header and the secret named", err)
	}
}

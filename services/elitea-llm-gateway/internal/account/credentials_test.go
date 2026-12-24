package account

import (
	"context"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestValidateProjectID(t *testing.T) {
	valid := []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000042", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"}
	for _, id := range valid {
		if err := validateProjectID(id); err != nil {
			t.Errorf("validateProjectID(%q) = %v, want nil", id, err)
		}
	}
	invalid := []string{"", "1", "42", "0abc", "1; DROP TABLE", "p_1", "-1", "1.0", " 1", "00000000-0000-0000-0000-000000000000", "0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B", "0193a1b2c3d47e5f8a9b0c1d2e3f4a5b", "00000000-0000-0000-0000-000000000001 "}
	for _, id := range invalid {
		if err := validateProjectID(id); err == nil {
			t.Errorf("validateProjectID(%q) = nil, want error", id)
		}
	}
}

func TestCredentialData_KeyRef(t *testing.T) {
	cases := []struct {
		name string
		d    credentialData
		want string
	}{
		{"prefers api_key", credentialData{APIKey: "k", APIToken: "t"}, "k"},
		{"falls back to api_token", credentialData{APIToken: "t"}, "t"},
		{"empty", credentialData{}, ""},
	}
	for _, tc := range cases {
		if got := tc.d.credentialKeyRef(); got != tc.want {
			t.Errorf("%s: credentialKeyRef() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLoadCredentials_UnmappedProvider(t *testing.T) {
	a := newTestAccount(t, &fakeDB{}, &fakeResolver{})
	creds, err := a.loadCredentials(context.Background(), "00000000-0000-0000-0000-000000000001", schemas.Cohere)
	if err != nil {
		t.Fatalf("loadCredentials: %v", err)
	}
	if creds != nil {
		t.Fatalf("expected nil creds for unmapped provider, got %+v", creds)
	}
}

func TestLoadCredentials_InvalidProjectID(t *testing.T) {
	a := newTestAccount(t, &fakeDB{}, &fakeResolver{})
	if _, err := a.loadCredentials(context.Background(), "bad", schemas.OpenAI); err == nil {
		t.Fatal("expected error for a project id that is not a GUID")
	}
}

func TestLoadCredentials_DecodesRows(t *testing.T) {
	db := &fakeDB{rows: [][]any{
		{"id-1", "prod", []byte(`{"api_base":"https://api.openai.com/v1","api_key":"sk"}`)},
		{"id-2", "", []byte(``)}, // empty data → zero-value credential, still returned
	}}
	a := newTestAccount(t, db, &fakeResolver{})
	creds, err := a.loadCredentials(context.Background(), "00000000-0000-0000-0000-000000000005", schemas.OpenAI)
	if err != nil {
		t.Fatalf("loadCredentials: %v", err)
	}
	if len(creds) != 2 {
		t.Fatalf("got %d creds, want 2", len(creds))
	}
	if creds[0].configID != "id-1" || creds[0].apiBase != "https://api.openai.com/v1" || creds[0].apiKeyRef != "sk" {
		t.Fatalf("unexpected first credential: %+v", creds[0])
	}
	if creds[1].configID != "id-2" || creds[1].apiKeyRef != "" {
		t.Fatalf("unexpected second credential: %+v", creds[1])
	}
}

func TestProviderConfigTypes_CoverSupportedProviders(t *testing.T) {
	// Every supported provider except those routed without configuration rows
	// should have at least one config type. Bedrock/Vertex/Anthropic/OpenAI/
	// Azure/Ollama all map; assert the whole supported set is covered.
	for _, p := range supportedProviders {
		if len(providerConfigTypes[p]) == 0 {
			t.Errorf("provider %s has no config types mapped", p)
		}
	}
}

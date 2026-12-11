package account

// The cache keeps the grant's binding (issue #3501): elitea-main admits a row
// for the model a grant binds, so an entry fetched for one model is never
// served to a call of another model of the same project.

import (
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"
)

// testModelGrant builds a version 2 grant of project bound to model. The MAC
// is random: the gateway never checks it.
func testModelGrant(t *testing.T, project int64, notAfter time.Time, model string) string {
	t.Helper()
	raw := make([]byte, 43+len(model)+32)
	raw[0] = 2
	put := func(at int, v int64) {
		for i := 7; i >= 0; i-- {
			raw[at+i] = byte(v)
			v >>= 8
		}
	}
	put(1, notAfter.UnixMilli())
	put(9, project)
	put(17, 5)
	raw[41] = 2
	raw[42] = byte(len(model))
	copy(raw[43:], model)
	if _, err := rand.Read(raw[43+len(model):]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(raw[25:41]); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestRemoteResolver_CacheIsScopedToTheGrantBinding(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	ref := CredentialRef{OwnerProjectID: "7", ConfigurationID: "cfg-a"}
	until := time.Now().Add(time.Minute)
	resolve := func(grant string) {
		t.Helper()
		if _, err := r.ResolveCredentials(callCtx("7", grant), []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
	}

	resolve(testModelGrant(t, 7, until, "gpt-4o"))
	resolve(testModelGrant(t, 7, until, "gpt-4o"))
	if got := len(svc.calls()); got != 1 {
		t.Fatalf("calls = %d after a hit of the same model, want 1", got)
	}
	// Another model of the same project asks elitea-main itself: Main may
	// refuse this row for that model.
	resolve(testModelGrant(t, 7, until, "claude"))
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want another model to call again", got)
	}
	// A project-scoped (version 1) grant does not share a model's entry.
	resolve(testGrant(t, 7, until))
	if got := len(svc.calls()); got != 3 {
		t.Fatalf("calls = %d, want a project-scoped grant to call again", got)
	}

	// A provider 401 on the key drops the row for every binding of the
	// project.
	r.Invalidate(callCtx("7", ""), ref)
	resolve(testModelGrant(t, 7, until, "gpt-4o"))
	resolve(testModelGrant(t, 7, until, "claude"))
	if got := len(svc.calls()); got != 5 {
		t.Fatalf("calls = %d after Invalidate, want every binding to call again", got)
	}
}

func TestFlightKeySeparatesBindings(t *testing.T) {
	batch := []CredentialRef{{OwnerProjectID: "7", ConfigurationID: "cfg-a"}}
	a := flightKey(credentialgrant.Scope{ProjectID: "7", Binding: "model:a"}, batch)
	b := flightKey(credentialgrant.Scope{ProjectID: "7", Binding: "model:b"}, batch)
	if a == b {
		t.Fatal("two bindings share one coalesced call")
	}
}

// A guardrail secret resolves for every binding but "none", so two models
// share one entry.
func TestGuardrailEntryIsSharedAcrossModels(t *testing.T) {
	svc := &credentialService{}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	until := time.Now().Add(time.Minute)
	req := GuardrailSecretRequest{GuardrailID: "g", Detector: "d", Field: "auth_secret"}
	for _, model := range []string{"gpt-4o", "claude"} {
		if _, err := r.ResolveGuardrailSecret(callCtx("7", testModelGrant(t, 7, until, model)), req); err != nil {
			t.Fatal(err)
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.guardrail) != 1 {
		t.Fatalf("guardrail calls = %d, want 1 shared entry", len(svc.guardrail))
	}
}

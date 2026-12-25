package account

// The cache keeps the binding of the grant's scope token (issue #3501):
// elitea-main admits a row for the model a token binds, so an entry fetched
// for one model is never served to a call of another model of the same
// project. A call without a token (an elitea-main of the release before) has
// the project binding.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"
)

// Scope kinds of the token (gatewaygrant scope.go).
const (
	tokenProject byte = 1
	tokenModel   byte = 2
	tokenNone    byte = 3
)

// testScopeToken builds a scope token for grant. The MAC is random: the
// gateway never checks it.
func testScopeToken(t *testing.T, grant string, kind byte, model string) string {
	t.Helper()
	g, err := base64.RawURLEncoding.DecodeString(grant)
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 0, 35+len(model)+32)
	raw = append(raw, 2)
	raw = append(raw, g[9:25]...)
	raw = append(raw, g[33:49]...)
	raw = append(raw, kind, byte(len(model)))
	raw = append(raw, model...)
	mac := make([]byte, 32)
	if _, err := rand.Read(mac); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(append(raw, mac...))
}

// scopedCtx is callCtx with a scope token beside the grant.
func scopedCtx(project, grant, token string) *schemas.BifrostContext {
	parent := credentialgrant.WithScopeToken(credentialgrant.WithGrant(context.Background(), grant), token)
	bc := schemas.NewBifrostContext(parent, schemas.NoDeadline)
	bc.SetValue(schemas.BifrostContextKeyVirtualKey, project)
	return bc
}

// modelCall is the context of one call of project bound to model.
func modelCall(t *testing.T, project int64, until time.Time, model string) *schemas.BifrostContext {
	t.Helper()
	grant := testGrant(t, project, until)
	return scopedCtx(guid(project), grant, testScopeToken(t, grant, tokenModel, model))
}

func TestRemoteResolver_CacheIsScopedToTheTokenBinding(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}
	until := time.Now().Add(time.Minute)
	resolve := func(ctx *schemas.BifrostContext) {
		t.Helper()
		if _, err := r.ResolveCredentials(ctx, []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
	}

	resolve(modelCall(t, 7, until, "gpt-4o"))
	resolve(modelCall(t, 7, until, "gpt-4o"))
	if got := len(svc.calls()); got != 1 {
		t.Fatalf("calls = %d after a hit of the same model, want 1", got)
	}
	// Another model of the same project asks elitea-main itself: Main may
	// refuse this row for that model.
	resolve(modelCall(t, 7, until, "claude"))
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want another model to call again", got)
	}
	// A call without a token does not share a model's entry.
	resolve(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)))
	if got := len(svc.calls()); got != 3 {
		t.Fatalf("calls = %d, want a project-scoped call to call again", got)
	}

	// A provider 401 on the key drops the row for every binding of the
	// project.
	r.Invalidate(callCtx("00000000-0000-0000-0000-000000000007", ""), ref)
	resolve(modelCall(t, 7, until, "gpt-4o"))
	resolve(modelCall(t, 7, until, "claude"))
	if got := len(svc.calls()); got != 5 {
		t.Fatalf("calls = %d after Invalidate, want every binding to call again", got)
	}
}

// The gateway forwards the token byte for byte; elitea-main verifies it.
func TestRemoteResolver_ForwardsTheScopeToken(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	token := testScopeToken(t, grant, tokenModel, "gpt-4o")
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}
	if _, err := r.ResolveCredentials(scopedCtx("00000000-0000-0000-0000-000000000007", grant, token), []CredentialRef{ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveGuardrailSecret(scopedCtx("00000000-0000-0000-0000-000000000007", grant, token), GuardrailSecretRequest{GuardrailID: "g", Detector: "d", Field: "auth_secret"}); err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if got := svc.requests[0].GetGrantScope(); got != token {
		t.Fatalf("ResolveProviderCredentials grant_scope = %q, want the token", got)
	}
	if got := svc.guardrail[0].GetGrantScope(); got != token {
		t.Fatalf("ResolveGuardrailSecret grant_scope = %q, want the token", got)
	}
}

// Rollout pairing: a new gateway with an elitea-main of the release before.
// The old Main sends no token; the gateway sends an empty grant_scope (an
// old Main skips the unknown field), and caches under the project binding.
func TestRemoteResolver_OldMainSendsNoScopeToken(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}
	for range 2 {
		got, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), []CredentialRef{ref})
		if err != nil {
			t.Fatal(err)
		}
		if got[ref].Material[materialAPIKey] != "sk-a" {
			t.Fatalf("resolution = %+v, want the key", got[ref])
		}
	}
	calls := svc.calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want the second call served from the cache", len(calls))
	}
	if calls[0].GetGrantScope() != "" || calls[0].GetGrant() != grant {
		t.Fatalf("request = %+v, want the grant and no scope", calls[0])
	}
}

// A token of another grant, or of a bad shape, is refused at the gateway:
// it never keys the cache.
func TestRemoteResolver_RefusesAForeignScopeToken(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	until := time.Now().Add(time.Minute)
	grant := testGrant(t, 7, until)
	other := testScopeToken(t, testGrant(t, 7, until), tokenModel, "gpt-4o")
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}
	for _, token := range []string{other, "not-a-token", grant} {
		if _, err := r.ResolveCredentials(scopedCtx("00000000-0000-0000-0000-000000000007", grant, token), []CredentialRef{ref}); err == nil {
			t.Fatalf("token %q resolved, want a refusal", token)
		}
	}
	if got := len(svc.calls()); got != 0 {
		t.Fatalf("calls = %d, want no call to elitea-main", got)
	}
}

func TestFlightKeySeparatesBindings(t *testing.T) {
	batch := []CredentialRef{{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}}
	a := flightKey(credentialgrant.Scope{ProjectID: "00000000-0000-0000-0000-000000000007", Binding: "model:a"}, batch)
	b := flightKey(credentialgrant.Scope{ProjectID: "00000000-0000-0000-0000-000000000007", Binding: "model:b"}, batch)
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
		if _, err := r.ResolveGuardrailSecret(modelCall(t, 7, until, model), req); err != nil {
			t.Fatal(err)
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.guardrail) != 1 {
		t.Fatalf("guardrail calls = %d, want 1 shared entry", len(svc.guardrail))
	}
}

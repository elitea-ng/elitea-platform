package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// recordingResolver is a CredentialResolver that records the guardrail
// secrets asked for.
type recordingResolver struct {
	mu   sync.Mutex
	asks []account.GuardrailSecretRequest
}

func (r *recordingResolver) ResolveCredentials(context.Context, []account.CredentialRef) (map[account.CredentialRef]account.Resolution, error) {
	return nil, errors.New("not used")
}

func (r *recordingResolver) ResolveGuardrailSecret(_ context.Context, req account.GuardrailSecretRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asks = append(r.asks, req)
	return "Bearer from-main", nil
}

func (r *recordingResolver) Invalidate(context.Context, account.CredentialRef) {}

// TestGuardrailAuthSecretGoesThroughResolveGuardrailSecret: an http adapter's
// auth_secret is resolved by elitea-main's ResolveGuardrailSecret, named by
// the stored row id, the detector and the field (issue #2974). The gateway
// reads no vault for it.
func TestGuardrailAuthSecretGoesThroughResolveGuardrailSecret(t *testing.T) {
	var gotAuth string
	var authMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		gotAuth = r.Header.Get("Authorization")
		authMu.Unlock()
		_ = json.NewEncoder(w).Encode(guardrail.AdapterResponse{})
	}))
	defer srv.Close()

	row, err := guardrail.ParseRow("pii-row", map[string]any{"guardrail": map[string]any{
		"stage": "output", "timeout_ms": 1000.0,
		"detectors": []any{map[string]any{
			"name": "classifier", "type": "http", "action": "block", "url": srv.URL, "auth_secret": "{{secret.CLS}}",
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	row.ID = "6f1c2d4e-0000-4000-8000-000000000001"

	resolver := &recordingResolver{}
	pipe := &guardrail.Pipeline{
		Stage: guardrail.StageOutput,
		Rows:  []*guardrail.Row{row},
		Env: guardrail.Env{
			HTTPClient:    srv.Client(),
			EgressAllows:  func(u string) bool { return strings.HasPrefix(u, srv.URL) },
			ResolveSecret: guardrailSecretResolver(resolver),
		},
		Collector: guardrail.NewCollector(),
	}
	if _, blocked := pipe.Check(context.Background(), "some output"); blocked != nil {
		t.Fatalf("the adapter call failed: %+v", blocked)
	}

	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	want := account.GuardrailSecretRequest{GuardrailID: row.ID, Detector: "classifier", Field: "auth_secret"}
	if len(resolver.asks) != 1 || resolver.asks[0] != want {
		t.Fatalf("ResolveGuardrailSecret asks = %+v, want [%+v]", resolver.asks, want)
	}
	authMu.Lock()
	defer authMu.Unlock()
	if gotAuth != "Bearer from-main" {
		t.Fatalf("the adapter received Authorization %q, want the secret elitea-main answered", gotAuth)
	}
}

// A call that names no stored row fails, and the row's fail mode applies:
// there is no other secret source.
func TestGuardrailSecretWithoutARowFails(t *testing.T) {
	resolve := guardrailSecretResolver(&recordingResolver{})
	if _, err := resolve(context.Background(), "{{secret.CLS}}"); err == nil {
		t.Fatal("a guardrail secret with no stored row resolved")
	}
	if guardrailSecretResolver(nil) != nil {
		t.Fatal("a nil resolver gave a resolve function")
	}
}

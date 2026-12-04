package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
)

// With governance on and the stored provider unreadable at boot, a repaired
// row marked `entra` is refused until a restart builds its custody: it never
// signs in ungoverned (ADR-0059 R2.7b review). A row without the marker is
// built as before.
func TestUnsettledEntraGovernanceRefusesAnEntraProvider(t *testing.T) {
	handler := (&OIDCHandler{}).WithEntraUnsettled()
	provider := identityproviders.Provider{Key: "entra", Kind: identityproviders.KindOIDC, Enabled: true,
		OIDC: &identityproviders.OIDCDocument{Issuer: "https://127.0.0.1:1", ClientID: "elitea", Entra: true}}
	if _, err := handler.buildRuntime(context.Background(), provider); !errors.Is(err, ErrEntraUnsettled) {
		t.Fatalf("buildRuntime = %v, want ErrEntraUnsettled", err)
	}
	provider.OIDC.Entra = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := handler.buildRuntime(ctx, provider); errors.Is(err, ErrEntraUnsettled) {
		t.Fatal("a provider without the entra marker was refused as unsettled")
	}
}

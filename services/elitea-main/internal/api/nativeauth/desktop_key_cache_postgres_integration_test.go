package nativeauth_test

// The /llm edge's desktop key cache (ADR-0058 E9.11a #2573) over the real key
// store: it serves a registered key, and after the device is revoked no
// request can reach a key it cached, because the revoked device's access
// token no longer authenticates and a lookup finds no key.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// storeKeys is the lookup cmd/elitea-main composes (desktopAssemblerKeys).
func storeKeys(store *domain.Store) *llmproxy.DesktopKeys {
	return llmproxy.NewDesktopKeys(func(ctx context.Context, tokenID string) (llmproxy.DesktopKey, bool, error) {
		key, err := store.AssemblerKeyByAnchor(ctx, tokenID)
		if errors.Is(err, domain.ErrAssemblerKeyNotRegistered) {
			return llmproxy.DesktopKey{}, false, nil
		}
		if err != nil {
			return llmproxy.DesktopKey{}, false, err
		}
		return llmproxy.DesktopKey{DeviceID: key.SessionID, PublicKey: key.PublicKey}, true, nil
	})
}

func TestTheDesktopKeyCacheNeverServesARevokedDevice(t *testing.T) {
	s := newStack(t)
	alice := s.seedUser("alice.keycache@example.test")
	laptop := s.desktop(alice, "alice.keycache@example.test")
	s.mustRegister(laptop, 9)
	public, _ := assemblerKeyPair(9)
	ctx := context.Background()

	user, err := s.validator.ValidateToken(ctx, laptop.AccessToken)
	if err != nil || user.TokenID == "" || user.NativeClientID == "" {
		t.Fatalf("the device's token = %+v, %v", user, err)
	}
	keys := storeKeys(s.store)
	key, found, err := keys.Key(ctx, user.TokenID)
	if err != nil || !found || key.DeviceID != laptop.DeviceID || !key.PublicKey.Equal(public) {
		t.Fatalf("key = %+v found %v, %v", key, found, err)
	}

	revoke := s.do(http.MethodPost, nativeapi.RevokePath, url.Values{"token": {laptop.RefreshToken}, "client_id": {testClientID}})
	if revoke.Code != http.StatusOK {
		t.Fatalf("sign-out = %d %s", revoke.Code, revoke.Body.String())
	}
	// The request fails authentication before the edge reads any key.
	if _, err := s.validator.ValidateToken(ctx, laptop.AccessToken); !errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatal("a revoked device's access token still authenticates")
	}
	// And a fresh read finds no key for the old anchor.
	if _, found, err := storeKeys(s.store).Key(ctx, user.TokenID); err != nil || found {
		t.Fatalf("after revocation: found %v, %v", found, err)
	}
	// Signing in again is a new device with a new anchor: nothing cached
	// under the old token id serves it.
	again := s.desktop(alice, "alice.keycache@example.test")
	next, err := s.validator.ValidateToken(ctx, again.AccessToken)
	if err != nil || next.TokenID == user.TokenID {
		t.Fatalf("the new device's anchor = %q, the old %q (%v)", next.TokenID, user.TokenID, err)
	}
	if _, found, err := keys.Key(ctx, next.TokenID); err != nil || found {
		t.Fatalf("the new, unregistered device got a key: %v, %v", found, err)
	}
}

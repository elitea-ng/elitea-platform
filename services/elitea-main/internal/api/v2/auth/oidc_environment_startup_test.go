package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

type failingDial struct{ calls *int }

func (f failingDial) RoundTrip(*http.Request) (*http.Response, error) {
	*f.calls++
	return nil, errors.New("the identity provider is down")
}

// An environment-configured provider that cannot be discovered at startup
// does not stop Main (ADR-0059 R2.7b: the sealed sign-in is the way in during
// that outage). Its sign-in entry stays, and discovery is retried on the next
// sign-in.
func TestEnvironmentProviderDownAtStartupDoesNotStopMain(t *testing.T) {
	calls := 0
	previous := http.DefaultTransport
	http.DefaultTransport = failingDial{calls: &calls}
	t.Cleanup(func() { http.DefaultTransport = previous })

	handler, err := NewOIDCHandler(context.Background(), &OIDCConfig{
		IssuerURL: "https://idp.example.com", ClientID: "elitea", RedirectURI: "https://elitea.example.com/auth/oidc/callback",
	}, nil, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatalf("NewOIDCHandler stopped on a provider that is down: %v", err)
	}
	if _, ok := handler.LoginOption(context.Background()); !ok {
		t.Fatal("the environment provider lost its sign-in entry")
	}
	if _, err := handler.runtime(context.Background()); err == nil {
		t.Fatal("a sign-in against a provider that is still down succeeded")
	}
	if _, err := handler.runtime(context.Background()); err == nil {
		t.Fatal("the retry succeeded against a provider that is still down")
	}
}

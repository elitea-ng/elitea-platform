package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The protocol versions of the endpoint (internal/api/v2/adminmcp/version.go).
// The conformance run holds two of them: the newest, which is stateless, and
// the oldest, which opens with `initialize`.
const (
	Version20260728 = "2026-07-28"
	Version20250618 = "2025-06-18"
)

// Session is one signed-in client: the tokens of one device session and the
// protocol version it speaks. Its String never shows a token.
type Session struct {
	agent *Agent
	// Version is the protocol version of every request of the session.
	Version string
	// DeviceID is the session's id in the person's device list.
	DeviceID string
	// Scopes are what the person granted.
	Scopes []string
	// Capabilities are what the client declares of itself: in every request
	// of 2026-07-28 and in `initialize` of 2025-06-18. The default declares
	// nothing, so the endpoint answers every person step with the console
	// link; a client that shows forms or opens pages says so here.
	Capabilities map[string]any
	access       string
	refresh      string
	nextID       int
	// Found is the discovery the session was made from.
	Found Discovery
}

func (s *Session) String() string {
	return fmt.Sprintf("session %s (%s, %d scopes)", s.DeviceID, s.Version, len(s.Scopes))
}

// Exchange redeems the code of an authorization for the tokens of a session:
// the token endpoint, the PKCE verifier, the redirect URI and `resource`.
func (a *Agent) Exchange(ctx context.Context, found Discovery, done Authorization, version string) (*Session, error) {
	if done.Code == "" {
		return nil, ErrNoCode
	}
	tokens, err := a.token(ctx, found, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {done.Code},
		"redirect_uri":  {done.RedirectURI},
		"client_id":     {a.ClientID},
		"code_verifier": {done.Verifier},
		"resource":      {a.Resource()},
	})
	if err != nil {
		return nil, err
	}
	session := &Session{agent: a, Version: version, Found: found}
	session.adopt(a, tokens)
	return session, nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	DeviceID     string `json:"device_id"`
	ExpiresIn    int64  `json:"expires_in"`
}

// TokenRefused is a token request the endpoint refused.
type TokenRefused struct {
	Status int
	Code   string
}

func (e *TokenRefused) Error() string {
	return fmt.Sprintf("the token endpoint refused the request: HTTP %d, error %q", e.Status, e.Code)
}

func (a *Agent) token(ctx context.Context, found Discovery, form url.Values) (tokenResponse, error) {
	var tokens tokenResponse
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, found.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokens, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := a.send(request)
	if err != nil {
		return tokens, err
	}
	if response.Status != http.StatusOK {
		var refused struct {
			Error any `json:"error"`
		}
		_ = json.Unmarshal(response.Body, &refused)
		code, _ := refused.Error.(string)
		return tokens, &TokenRefused{Status: response.Status, Code: code}
	}
	if err := json.Unmarshal(response.Body, &tokens); err != nil {
		return tokens, errors.New("the token response is not JSON")
	}
	a.Secrets.Add(tokens.AccessToken)
	a.Secrets.Add(tokens.RefreshToken)
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || !strings.EqualFold(tokens.TokenType, "Bearer") || tokens.DeviceID == "" {
		return tokens, errors.New("the token response is incomplete")
	}
	return tokens, nil
}

func (s *Session) adopt(a *Agent, tokens tokenResponse) {
	s.agent = a
	s.access, s.refresh = tokens.AccessToken, tokens.RefreshToken
	s.DeviceID = tokens.DeviceID
	s.Scopes = strings.Fields(tokens.Scope)
	slices.Sort(s.Scopes)
}

// Refresh rotates the refresh token and replaces both tokens of the session.
func (s *Session) Refresh(ctx context.Context) error {
	previous := s.refresh
	tokens, err := s.agent.token(ctx, s.Found, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {s.refresh},
		"client_id":     {s.agent.ClientID},
		"resource":      {s.agent.Resource()},
	})
	if err != nil {
		return err
	}
	if tokens.RefreshToken == previous {
		return errors.New("the refresh did not rotate the refresh token")
	}
	if tokens.DeviceID != s.DeviceID {
		return errors.New("the refresh answered another device session")
	}
	scopes := slices.Sorted(slices.Values(strings.Fields(tokens.Scope)))
	if !slices.Equal(scopes, s.Scopes) {
		return fmt.Errorf("the refresh changed the scopes of the session: %v became %v", s.Scopes, scopes)
	}
	s.adopt(s.agent, tokens)
	return nil
}

// Revoke ends the session through the revocation endpoint (RFC 7009), with
// the refresh token.
func (s *Session) Revoke(ctx context.Context) (*Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Found.RevocationEndpoint,
		strings.NewReader(url.Values{"token": {s.refresh}, "client_id": {s.agent.ClientID}}.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	return s.agent.send(request)
}

// RefreshWith redeems a refresh token the session no longer holds, as a
// client that kept an old one would. It is for the checks of a revoked
// session; it does not change the session.
func (s *Session) RefreshWith(ctx context.Context, snapshot Snapshot) error {
	_, err := s.agent.token(ctx, s.Found, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {snapshot.refresh},
		"client_id":     {s.agent.ClientID},
		"resource":      {s.agent.Resource()},
	})
	return err
}

// Snapshot is the credentials of a session at one moment.
type Snapshot struct{ access, refresh string }

// Snapshot copies the credentials the session holds now.
func (s *Session) Snapshot() Snapshot { return Snapshot{access: s.access, refresh: s.refresh} }

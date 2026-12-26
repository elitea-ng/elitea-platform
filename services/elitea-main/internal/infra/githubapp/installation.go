package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The failures of a mint. None carries GitHub's answer, the token or the key.
var (
	// ErrNotInstalled: the App is not installed on the repository (the
	// installation lookup answered 404), or its installation does not
	// include it (the mint answered 422).
	ErrNotInstalled = errors.New("the GitHub App is not installed on the repository")
	// ErrLacksPermission: GitHub refused to mint a token (403).
	ErrLacksPermission = errors.New("the GitHub App lacks permission for the repository")
	// ErrAuthentication: GitHub refused the App's JWT (401): a wrong App id
	// or key.
	ErrAuthentication = errors.New("GitHub refused the GitHub App credential")
	// ErrUnavailable: GitHub could not be reached or answered a server error.
	ErrUnavailable = errors.New("GitHub is unavailable")
	// ErrInvalid: the credential could not sign a JWT, the repository is not
	// owner/name, or GitHub's answer could not be read.
	ErrInvalid = errors.New("the GitHub App token could not be minted")
)

const (
	maxAnswerBytes = 64 << 10
	maxTokenBytes  = 4 << 10
	acceptValue    = "application/vnd.github+json"
	apiVersion     = "2022-11-28"
	userAgent      = "elitea-main"
)

// redacted is what a Token prints as.
const redacted = "[redacted]"

// Token is an installation access token narrowed to one repository. It
// prints as "[redacted]" in every fmt verb and in JSON, so a log line or an
// error that formats it never carries the value. Hold it for the request it
// was minted for and drop it.
type Token struct {
	value     string
	expiresAt time.Time
}

// Authorization is the Authorization header value for a request with the
// token.
func (t Token) Authorization() string { return "Bearer " + t.value }

// ExpiresAt is when GitHub stops accepting the token.
func (t Token) ExpiresAt() time.Time { return t.expiresAt }

// String never returns the token.
func (Token) String() string { return redacted }

// GoString never returns the token.
func (Token) GoString() string { return redacted }

// Format never writes the token, whatever the verb.
func (Token) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, redacted) }

// MarshalJSON never writes the token.
func (Token) MarshalJSON() ([]byte, error) { return json.Marshal(redacted) }

// MintInstallationToken looks up the installation of the App that covers
// owner/repository and mints a token narrowed to that repository:
//
//  1. GET {base}/repos/{owner}/{repository}/installation (App JWT);
//  2. POST {base}/app/installations/{id}/access_tokens with
//     {"repositories": [repository]} (App JWT).
//
// base is the credential's API base (https://api.github.com, or a GitHub
// Enterprise Server's https://host/api/v3). client is the caller's own
// egress-guarded client: the mint goes where the caller's reads go and
// nowhere else. Every failure is one of the errors above.
//
// permissions, when not nil, narrows the token to those permissions as well
// (GitHub's `permissions` body member, e.g. {"checks": "read"}); nil keeps
// every permission the installation has, narrowed to the repository only.
// GitHub refuses a permission the installation was not granted, which
// answers ErrLacksPermission.
func MintInstallationToken(ctx context.Context, client *http.Client, base *url.URL, appID, privateKeyPEM, owner, repository string, permissions map[string]string, now time.Time) (Token, error) {
	if client == nil || base == nil || !validSegment(owner) || !validSegment(repository) || !validPermissions(permissions) {
		return Token{}, ErrInvalid
	}
	appJWT, err := JWT(appID, privateKeyPEM, now)
	if err != nil {
		return Token{}, ErrInvalid
	}
	var installation struct {
		ID json.Number `json:"id"`
	}
	if err := call(ctx, client, base, http.MethodGet, []string{"repos", owner, repository, "installation"}, nil, appJWT, http.StatusOK, false, &installation); err != nil {
		return Token{}, err
	}
	id, err := strconv.ParseUint(installation.ID.String(), 10, 63)
	if err != nil || id == 0 {
		return Token{}, ErrInvalid
	}
	request := struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions,omitempty"`
	}{Repositories: []string{repository}, Permissions: permissions}
	body, err := json.Marshal(request)
	if err != nil {
		return Token{}, ErrInvalid
	}
	var minted struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := call(ctx, client, base, http.MethodPost, []string{"app", "installations", strconv.FormatUint(id, 10), "access_tokens"}, body, appJWT, http.StatusCreated, true, &minted); err != nil {
		return Token{}, err
	}
	expires, err := time.Parse(time.RFC3339, minted.ExpiresAt)
	if err != nil || minted.Token == "" || len(minted.Token) > maxTokenBytes || !graphic(minted.Token) {
		return Token{}, ErrInvalid
	}
	return Token{value: minted.Token, expiresAt: expires}, nil
}

// ReadChecksPermissions are the read permissions of the external-condition
// poller (ADR-0045 Amendment 1, A1.4): checks, commit statuses, pull
// requests and metadata, and nothing else (least privilege, ADR-0044). The
// classic branch-protection endpoint, which needs Administration read, is
// never called.
func ReadChecksPermissions() map[string]string {
	return map[string]string{"checks": "read", "statuses": "read", "pull_requests": "read", "metadata": "read"}
}

// validPermissions admits nil, or 1-16 GitHub permission names with the
// level read or write.
func validPermissions(permissions map[string]string) bool {
	if permissions == nil {
		return true
	}
	if len(permissions) == 0 || len(permissions) > 16 {
		return false
	}
	for name, level := range permissions {
		if (level != "read" && level != "write") || name == "" || len(name) > 64 {
			return false
		}
		for _, r := range name {
			if (r < 'a' || r > 'z') && r != '_' {
				return false
			}
		}
	}
	return true
}

func call(ctx context.Context, client *http.Client, base *url.URL, method string, segments []string, body []byte, appJWT string, want int, mint bool, output any) (err error) {
	endpoint := *base
	endpoint.RawQuery, endpoint.Fragment = "", ""
	endpoint.Path = strings.TrimSuffix(base.Path, "/") + "/" + strings.Join(segments, "/")
	endpoint.RawPath = ""
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return ErrInvalid
	}
	request.Header.Set("Accept", acceptValue)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Authorization", "Bearer "+appJWT)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return ErrUnavailable
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil && err == nil {
			err = ErrUnavailable
		}
	}()
	if response.StatusCode != want {
		return statusError(response.StatusCode, rateLimited(response.Header), mint)
	}
	if response.ContentLength > maxAnswerBytes {
		return ErrInvalid
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes+1))
	if err != nil {
		return ErrUnavailable
	}
	if len(answer) > maxAnswerBytes || json.Unmarshal(answer, output) != nil {
		return ErrInvalid
	}
	return nil
}

// rateLimited is GitHub's primary limit (no requests left) or a secondary
// limit (a Retry-After): a wait, not a missing permission.
func rateLimited(header http.Header) bool {
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != ""
}

// Revoke ends an installation token before it expires
// (DELETE {base}/installation/token, authorized by the token itself). A
// caller that is done with a token revokes it so it does not stay valid
// for the rest of its hour; a failure only means GitHub expires it later.
func Revoke(ctx context.Context, client *http.Client, base *url.URL, token Token) error {
	if client == nil || base == nil || token.value == "" {
		return ErrInvalid
	}
	endpoint := *base
	endpoint.RawQuery, endpoint.Fragment, endpoint.RawPath = "", "", ""
	endpoint.Path = strings.TrimSuffix(base.Path, "/") + "/installation/token"
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint.String(), nil)
	if err != nil {
		return ErrInvalid
	}
	request.Header.Set("Accept", acceptValue)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Authorization", token.Authorization())
	response, err := client.Do(request)
	if err != nil {
		return ErrUnavailable
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return statusError(response.StatusCode, rateLimited(response.Header), false)
	}
	return nil
}

// statusError maps a refusal; GitHub's body is never read for it.
func statusError(status int, rateLimited, mint bool) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrAuthentication
	case status == http.StatusForbidden && rateLimited:
		return ErrUnavailable
	case status == http.StatusForbidden:
		return ErrLacksPermission
	case status == http.StatusNotFound:
		return ErrNotInstalled
	case status == http.StatusUnprocessableEntity && mint:
		// The mint names a repository the installation does not include.
		return ErrNotInstalled
	case status == http.StatusTooManyRequests || status >= 500:
		return ErrUnavailable
	default:
		return ErrInvalid
	}
}

func validSegment(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > 256 {
		return false
	}
	for _, b := range []byte(value) {
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '.' && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

func graphic(value string) bool {
	for _, b := range []byte(value) {
		if b <= ' ' || b > '~' {
			return false
		}
	}
	return true
}

// TokenFromValue wraps an installation token minted elsewhere (by the
// credential broker) so the caller that used it can revoke it with Revoke.
// It prints as "[redacted]" like every Token.
func TokenFromValue(value string, expiresAt time.Time) Token {
	return Token{value: value, expiresAt: expiresAt}
}

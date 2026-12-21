package githubapp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const canary = "ghs_CANARY_must_not_leak"

func testKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

type seen struct {
	method, path, authorization string
	body                        []byte
}

type fakeGitHub struct {
	reply func(*http.Request) (int, http.Header, any)
	seen  []seen
}

func (f *fakeGitHub) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		body, _ = io.ReadAll(request.Body)
	}
	f.seen = append(f.seen, seen{request.Method, request.URL.Path, request.Header.Get("Authorization"), body})
	status, header, value := f.reply(request)
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if header == nil {
		header = make(http.Header)
	}
	return &http.Response{StatusCode: status, Header: header, ContentLength: int64(len(encoded)), Body: io.NopCloser(bytes.NewReader(encoded)), Request: request}, nil
}

func happy(*http.Request) (int, http.Header, any) { return 0, nil, nil }

func mintFixture(lookup, mint int, header http.Header) func(*http.Request) (int, http.Header, any) {
	return func(request *http.Request) (int, http.Header, any) {
		secret := map[string]any{"message": "GITHUB-BODY-MUST-NOT-LEAK " + canary}
		switch {
		case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/installation"):
			if lookup != http.StatusOK {
				return lookup, header, secret
			}
			return http.StatusOK, nil, map[string]any{"id": 5}
		case request.Method == http.MethodPost && request.URL.Path == "/api/v3/app/installations/5/access_tokens":
			if mint != http.StatusCreated {
				return mint, header, secret
			}
			return http.StatusCreated, nil, map[string]any{"token": canary, "expires_at": "2099-01-01T00:00:00Z"}
		}
		return http.StatusTeapot, nil, map[string]any{}
	}
}

func TestMintNarrowsTheTokenToTheNamedRepositoryWithTheAppJWT(t *testing.T) {
	fake := &fakeGitHub{reply: mintFixture(http.StatusOK, http.StatusCreated, nil)}
	base, _ := url.Parse("https://ghe.example/api/v3")
	token, err := MintInstallationToken(context.Background(), &http.Client{Transport: fake}, base, "7001", testKey(t), "owner", "repository", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if token.Authorization() != "Bearer "+canary || !token.ExpiresAt().Equal(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("the minted token is not the one GitHub answered")
	}
	if len(fake.seen) != 2 || fake.seen[0].method != http.MethodGet || fake.seen[0].path != "/api/v3/repos/owner/repository/installation" ||
		fake.seen[1].method != http.MethodPost || fake.seen[1].path != "/api/v3/app/installations/5/access_tokens" {
		t.Fatalf("unexpected requests: %+v", fake.seen)
	}
	for _, request := range fake.seen {
		jwt := strings.TrimPrefix(request.authorization, "Bearer ")
		if jwt == request.authorization || strings.Count(jwt, ".") != 2 {
			t.Fatal("the lookup and the mint must carry the App JWT")
		}
	}
	var body map[string][]string
	if err := json.Unmarshal(fake.seen[1].body, &body); err != nil || len(body["repositories"]) != 1 || body["repositories"][0] != "repository" {
		t.Fatalf("the token is not narrowed to the repository: %s", fake.seen[1].body)
	}
}

// TestMintNarrowsTheTokenToReadPermissions: the external-condition poller's
// token (ADR-0045 Amendment 1, A1.4) asks for checks, statuses, pull
// requests and metadata read, and nothing else.
func TestMintNarrowsTheTokenToReadPermissions(t *testing.T) {
	fake := &fakeGitHub{reply: mintFixture(http.StatusOK, http.StatusCreated, nil)}
	base, _ := url.Parse("https://ghe.example/api/v3")
	if _, err := MintInstallationToken(context.Background(), &http.Client{Transport: fake}, base, "7001", testKey(t),
		"owner", "repository", ReadChecksPermissions(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(fake.seen[1].body, &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"checks": "read", "statuses": "read", "pull_requests": "read", "metadata": "read"}
	if len(body.Permissions) != len(want) || len(body.Repositories) != 1 {
		t.Fatalf("mint body = %s", fake.seen[1].body)
	}
	for name, level := range want {
		if body.Permissions[name] != level {
			t.Fatalf("mint body = %s", fake.seen[1].body)
		}
	}
	for _, bad := range []map[string]string{{}, {"checks": "admin"}, {"Checks": "read"}} {
		if _, err := MintInstallationToken(context.Background(), &http.Client{Transport: fake}, base, "7001", testKey(t),
			"owner", "repository", bad, time.Now()); !errors.Is(err, ErrInvalid) {
			t.Fatalf("permissions %v: %v", bad, err)
		}
	}
}

func TestMintFailuresAreTypedAndEchoNothing(t *testing.T) {
	limited := http.Header{"X-Ratelimit-Remaining": []string{"0"}}
	for _, tc := range []struct {
		name         string
		lookup, mint int
		header       http.Header
		want         error
	}{
		{"not installed", http.StatusNotFound, http.StatusCreated, nil, ErrNotInstalled},
		{"not selected", http.StatusOK, http.StatusUnprocessableEntity, nil, ErrNotInstalled},
		{"permission", http.StatusOK, http.StatusForbidden, nil, ErrLacksPermission},
		{"rate limited", http.StatusForbidden, http.StatusCreated, limited, ErrUnavailable},
		{"secondary rate limit", http.StatusForbidden, http.StatusCreated, http.Header{"Retry-After": []string{"60"}}, ErrUnavailable},
		{"bad key", http.StatusUnauthorized, http.StatusCreated, nil, ErrAuthentication},
		{"down", http.StatusOK, http.StatusServiceUnavailable, nil, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHub{reply: mintFixture(tc.lookup, tc.mint, tc.header)}
			base, _ := url.Parse("https://ghe.example/api/v3/")
			_, err := MintInstallationToken(context.Background(), &http.Client{Transport: fake}, base, "7001", testKey(t), "owner", "repository", nil, time.Now())
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), "GITHUB-BODY") || strings.Contains(err.Error(), canary) {
				t.Fatal("the error echoes GitHub's answer")
			}
		})
	}
}

func TestMintRefusesBeforeAnyRequest(t *testing.T) {
	fake := &fakeGitHub{reply: happy}
	base, _ := url.Parse("https://api.github.example")
	for _, tc := range []struct{ appID, key, owner, repository string }{
		{"7001", "not a key", "owner", "repository"},
		{"", testKey(t), "owner", "repository"},
		{"7001", testKey(t), "..", "repository"},
		{"7001", testKey(t), "owner", "a/b"},
	} {
		if _, err := MintInstallationToken(context.Background(), &http.Client{Transport: fake}, base, tc.appID, tc.key, tc.owner, tc.repository, nil, time.Now()); !errors.Is(err, ErrInvalid) {
			t.Fatalf("got %v", err)
		}
	}
	if len(fake.seen) != 0 {
		t.Fatal("a refused mint reached GitHub")
	}
}

func TestTokenNeverPrintsItsValue(t *testing.T) {
	token := Token{value: canary}
	encoded, err := json.Marshal(map[string]any{"token": token})
	if err != nil {
		t.Fatal(err)
	}
	printed := fmt.Sprintf("%v %s %+v %#v %q %x", token, token, token, token, token, token) + string(encoded) +
		fmt.Sprint(struct{ T Token }{token}) + fmt.Sprintf("%+v", &struct{ T Token }{token})
	if strings.Contains(printed, canary) {
		t.Fatalf("the token was printed: %s", printed)
	}
}

func TestRevokeDeletesTheTokenWithItself(t *testing.T) {
	fake := &fakeGitHub{reply: func(*http.Request) (int, http.Header, any) { return http.StatusNoContent, nil, nil }}
	base, _ := url.Parse("https://ghe.example/api/v3/")
	if err := Revoke(context.Background(), &http.Client{Transport: fake}, base, Token{value: canary}); err != nil {
		t.Fatal(err)
	}
	if len(fake.seen) != 1 || fake.seen[0].method != http.MethodDelete || fake.seen[0].path != "/api/v3/installation/token" || fake.seen[0].authorization != "Bearer "+canary {
		t.Fatalf("unexpected revoke: %+v", fake.seen)
	}
	if err := Revoke(context.Background(), &http.Client{Transport: fake}, base, Token{}); !errors.Is(err, ErrInvalid) || len(fake.seen) != 1 {
		t.Fatal("an empty token must not be sent")
	}
}

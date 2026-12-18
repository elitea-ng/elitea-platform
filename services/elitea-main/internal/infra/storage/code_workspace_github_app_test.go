package storage

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// The token the fake GitHub mints: a canary, so a leak into an error shows.
const workspaceAppToken = "ghs_workspace_CANARY"

func workspaceAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// workspaceAppFixture is the token fixture's repository behind a GitHub App
// credential: the lookup and mint answer first, then every repository read
// must carry the minted installation token (the n-th mint answers
// ghs_workspace_CANARY, then ..._2, ...), and the end revokes it.
func workspaceAppFixture(t *testing.T, lookup int) (*CodeWorkspaceGitHub, map[string]any, *workspaceGithubTransport) {
	t.Helper()
	adapter, settings, transport := workspaceGithubFixture(t)
	repository := transport.reply
	mints := 0
	current := func() string {
		if mints <= 1 {
			return workspaceAppToken
		}
		return workspaceAppToken + "_" + strconv.Itoa(mints)
	}
	transport.reply = func(request *http.Request) (any, int) {
		switch request.URL.Path {
		case "/repos/owner/repository/installation":
			if request.Method != http.MethodGet || strings.Count(strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "), ".") != 2 {
				t.Fatal("the installation lookup must carry the App JWT")
			}
			if lookup != http.StatusOK {
				return map[string]any{"message": "GITHUB-BODY-MUST-NOT-LEAK"}, lookup
			}
			return map[string]any{"id": 5}, http.StatusOK
		case "/app/installations/5/access_tokens":
			if request.Method != http.MethodPost {
				t.Fatal("the mint is a POST")
			}
			mints++
			return map[string]any{"token": current(), "expires_at": "2099-01-01T00:00:00Z"}, http.StatusCreated
		case "/installation/token":
			if request.Method != http.MethodDelete || !strings.HasPrefix(request.Header.Get("Authorization"), "Bearer "+workspaceAppToken) {
				t.Fatal("a revoke is a DELETE with the token it ends")
			}
			return nil, http.StatusNoContent
		}
		if request.Header.Get("Authorization") != "Bearer "+current() {
			t.Fatal("a repository read did not carry the installation token")
		}
		// The token fixture checks for its own header; answer as it would.
		request.Header.Set("Authorization", "token synthetic-secret")
		return repository(request)
	}
	settings["github_configuration"] = map[string]any{"base_url": "https://github.example", "app_id": "7001", "app_private_key": workspaceAppKey(t)}
	return adapter, settings, transport
}

// #3886: an App-only credential acquires the saved repository through an
// installation token minted for it. The old code refused the credential.
func TestCodeWorkspaceGitHubAppCredentialAcquiresThroughAnInstallationToken(t *testing.T) {
	adapter, settings, transport := workspaceAppFixture(t, http.StatusOK)
	files, err := adapter.Acquire(context.Background(), settings, workspaceSelectionFixture(), DefaultCodeWorkspacePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || string(files[0].Content) != "hello" {
		t.Fatal("the App credential did not acquire the snapshot")
	}
	want := []string{"/repos/owner/repository/installation", "/app/installations/5/access_tokens", "/repos/owner/repository"}
	if len(transport.paths) != 7 || strings.Join(transport.paths[:3], " ") != strings.Join(want, " ") || transport.paths[6] != "/installation/token" {
		t.Fatalf("unexpected requests: %v", transport.paths)
	}
}

// An App that is not installed on the saved repository is refused before any
// repository read, and neither the token nor GitHub's answer is in the error.
func TestCodeWorkspaceGitHubAppNotInstalledIsRefusedWithoutLeaking(t *testing.T) {
	adapter, settings, transport := workspaceAppFixture(t, http.StatusNotFound)
	_, err := adapter.Acquire(context.Background(), settings, workspaceSelectionFixture(), DefaultCodeWorkspacePolicy())
	if !errors.Is(err, ErrCodeWorkspaceGitHubApp) {
		t.Fatalf("got %v", err)
	}
	if status := codeWorkspaceStatus(err).Error(); !strings.Contains(status, "install the App on the repository") || strings.Contains(status, workspaceAppToken) {
		t.Fatalf("the refusal does not say what to fix: %s", status)
	}
	if strings.Contains(err.Error(), "GITHUB-BODY") || strings.Contains(err.Error(), workspaceAppToken) {
		t.Fatal("unsafe acquisition diagnostic")
	}
	if len(transport.paths) != 1 {
		t.Fatalf("a refused App read the repository: %v", transport.paths)
	}
}

// Half an App credential is refused before any request.
func TestCodeWorkspaceGitHubHalfAnAppCredentialIsRefused(t *testing.T) {
	adapter, settings, transport := workspaceAppFixture(t, http.StatusOK)
	settings["github_configuration"] = map[string]any{"base_url": "https://github.example", "app_id": "7001"}
	if _, err := adapter.Acquire(context.Background(), settings, workspaceSelectionFixture(), DefaultCodeWorkspacePolicy()); !errors.Is(err, ErrCodeWorkspaceCapability) {
		t.Fatalf("got %v", err)
	}
	if len(transport.paths) != 0 {
		t.Fatal("half a credential reached GitHub")
	}
}

// A token GitHub stops accepting mid-copy (401) is replaced once: the copy
// mints a new one, revokes the old one, reads again and finishes; the end
// revokes the new one.
func TestCodeWorkspaceGitHubAppRemintsOnceOnA401(t *testing.T) {
	adapter, settings, transport := workspaceAppFixture(t, http.StatusOK)
	app := transport.reply
	refused := false
	transport.reply = func(request *http.Request) (any, int) {
		if !refused && strings.Contains(request.URL.Path, "/git/blobs/") {
			refused = true
			return map[string]any{}, http.StatusUnauthorized
		}
		return app(request)
	}
	files, err := adapter.Acquire(context.Background(), settings, workspaceSelectionFixture(), DefaultCodeWorkspacePolicy())
	if err != nil || len(files) != 1 {
		t.Fatalf("the copy did not recover from one 401: %v", err)
	}
	mints, revokes := 0, 0
	for _, path := range transport.paths {
		switch path {
		case "/app/installations/5/access_tokens":
			mints++
		case "/installation/token":
			revokes++
		}
	}
	if mints != 2 || revokes != 2 {
		t.Fatalf("want 2 mints and 2 revokes, got %d and %d: %v", mints, revokes, transport.paths)
	}
}

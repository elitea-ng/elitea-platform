package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
)

// POST /api/v2/auth/token issues the v2 format (issue 2960): the response
// shows elitea_pat_<id>_<secret> once, and every later read shows the id
// only.
func TestTokenCreateReturnsTheV2Format(t *testing.T) {
	const tokenUUID = "8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"
	secret, err := authsvc.NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	var asked bool
	handler := &Handler{
		tokenSigningKey: []byte("test-secret"),
		tokens: tokenRepositoryStub{
			createFunc: func(_ context.Context, input tokenCreateInput) (tokenRecord, error) {
				asked = input.V2
				return tokenRecord{
					ID: 11, UUID: stringAddress(tokenUUID), UserID: input.OwnerID, Name: input.Name,
					Hashed: true, Bearer: secret.Bearer(11),
				}, nil
			},
		},
	}
	rec := httptest.NewRecorder()
	handler.Routes().ServeHTTP(rec, browserSessionTokenRequest("/token/", `{"name":"ci-token"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !asked {
		t.Fatal("the route created a token without asking for the v2 format")
	}
	var response Token
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(response.Token, "elitea_pat_") || response.Token != secret.Bearer(11) {
		t.Fatalf("token = %q, want the v2 bearer", response.Token)
	}
	if response.UUID == nil || *response.UUID != tokenUUID {
		t.Fatalf("uuid = %v, want the row key", response.UUID)
	}
}

// A listed or fetched v2 token shows its prefix and id, and no part of the
// secret: the row holds only the hash.
func TestTokenListShowsAV2TokenWithoutItsSecret(t *testing.T) {
	handler := &Handler{
		tokenSigningKey: []byte("test-secret"),
		tokens: tokenRepositoryStub{
			listFunc: func(_ context.Context, ownerID int64) ([]tokenRecord, error) {
				return []tokenRecord{
					{ID: 11, UUID: stringAddress("8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"), UserID: ownerID, Hashed: true},
					{ID: 12, UUID: stringAddress("9ce4be49-0d10-4f05-a63f-d6d46f99a3f0"), UserID: ownerID},
				}, nil
			},
		},
	}
	rec := httptest.NewRecorder()
	handler.Routes().ServeHTTP(rec, authenticatedTokenRequest(http.MethodGet, "/token/", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response []Token
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if len(response) != 2 || response[0].Token != "elitea_pat_11_…" {
		t.Fatalf("v2 list entry = %+v", response)
	}
	if len(response[1].Token) != 10 || !strings.HasPrefix(response[1].Token, "...") {
		t.Fatalf("legacy list entry = %q, want today's mask", response[1].Token)
	}
}

// A v2 record without its plaintext can never be revealed: a read path that
// asked for it would otherwise answer an empty or a rebuilt value.
func TestAV2TokenIsRevealedOnlyFromItsCreateResult(t *testing.T) {
	handler := &Handler{tokenSigningKey: []byte("test-secret")}
	if _, err := handler.presentToken(tokenRecord{ID: 11, UserID: 7, Hashed: true}, true); err == nil {
		t.Fatal("a stored v2 token was revealed")
	}
}

// The callback minter keeps the legacy row until issue 2961 moves it: its
// bearer is still a re-signed JWT, so it must not ask for a hashed row.
func TestTheCallbackMinterDoesNotAskForTheV2Format(t *testing.T) {
	repository := &fakeTokenRepository{record: tokenRecord{
		ID: 11, UUID: stringAddress("8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"), UserID: 7,
	}}
	minter := minterOver(repository, nil, []byte("test-secret"))
	if _, err := minter.Mint(context.Background(), 7, 5, "callback", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(repository.created) != 1 || repository.created[0].V2 {
		t.Fatal("the callback minter asked for a v2 row it cannot sign")
	}
}

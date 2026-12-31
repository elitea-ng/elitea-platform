package azurekv

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
)

const (
	version1 = "0698c2156c1a4e1da5b6bab6f6422fd6"
	version2 = "7f0e0d0c0b0a49088706050403020100"
)

// fakeVault answers wrapkey and unwrapkey as the Key Vault REST reference
// describes: POST {vault}/keys/{name}/{version}/wrapkey?api-version=..., a
// bearer token, {"alg","value"} with a base64url value, the answer {"kid","value"},
// and errors as {"error":{"code","message"}}. Each version is an RSA key, and
// the operation is RSA-OAEP with SHA-256.
type fakeVault struct {
	*conformance.Switches
	mu       sync.Mutex
	keys     map[string]*rsa.PrivateKey
	baseURL  string
	lastPath string
	last     map[string]string
	failWith string
	status   int
}

func newFakeVault(t *testing.T) (*fakeVault, *httptest.Server) {
	t.Helper()
	f := &fakeVault{Switches: &conformance.Switches{}, keys: map[string]*rsa.PrivateKey{}}
	for _, v := range []string{version1, version2} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		f.keys[v] = key
	}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.baseURL = server.URL
	return f, server
}

func (f *fakeVault) answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeVault) fail(w http.ResponseWriter, status int, code string) {
	f.answer(w, status, map[string]any{"error": map[string]string{"code": code, "message": "text that must never be kept"}})
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	down, refuse := f.Enter()
	raw, _ := io.ReadAll(r.Body)
	body := map[string]string{}
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.lastPath, f.last = r.URL.Path, body
	failWith, status := f.failWith, f.status
	f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // keys, name, version, verb
	switch {
	case r.Method != http.MethodPost || len(parts) != 4 || parts[0] != "keys" || r.URL.Query().Get("api-version") != apiVersion:
		f.fail(w, 400, "BadParameter")
	case r.Header.Get("Authorization") != "Bearer tok":
		f.fail(w, 401, "Unauthorized")
	case down:
		f.fail(w, 503, "ServiceUnavailable")
	case refuse:
		f.fail(w, 403, "Forbidden")
	case failWith != "":
		f.fail(w, status, failWith)
	case body["alg"] != algorithm:
		f.fail(w, 400, "BadParameter")
	case f.keys[parts[2]] == nil:
		f.fail(w, 404, "KeyNotFound")
	default:
		f.operate(w, parts, body)
	}
}

func (f *fakeVault) operate(w http.ResponseWriter, parts []string, body map[string]string) {
	key := f.keys[parts[2]]
	in, err := base64.RawURLEncoding.DecodeString(body["value"])
	if err != nil {
		f.fail(w, 400, "BadParameter")
		return
	}
	var out []byte
	switch parts[3] {
	case "wrapkey":
		out, err = rsa.EncryptOAEP(sha256.New(), rand.Reader, &key.PublicKey, in, nil)
	case "unwrapkey":
		out, err = rsa.DecryptOAEP(sha256.New(), nil, key, in, nil)
	default:
		err = errors.New("unknown")
	}
	if err != nil {
		f.fail(w, 400, "BadParameter")
		return
	}
	f.answer(w, 200, map[string]string{"kid": f.baseURL + "/keys/" + parts[1] + "/" + parts[2], "value": base64.RawURLEncoding.EncodeToString(out)})
}

type token struct{ err error }

func (c token) GetToken(_ context.Context, options policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if c.err != nil {
		return azcore.AccessToken{}, c.err
	}
	if len(options.Scopes) != 1 || options.Scopes[0] != DefaultScope {
		return azcore.AccessToken{}, errors.New("wrong scope")
	}
	return azcore.AccessToken{Token: "tok", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func newTestRoot(t *testing.T, server *httptest.Server, version string, cred azcore.TokenCredential) *Root {
	t.Helper()
	vault, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := objectroots.PinTransport(http.DefaultTransport, vault.Host)
	return NewWithClient(Config{KeyID: server.URL + "/keys/elitea/" + version, Vault: vault, Scope: DefaultScope},
		cred, client, objectroots.Policy{Sleep: conformance.NoSleep})
}

// A key version of Key Vault is a setting of ours, not something the vault moves
// under us: the rotation case is TestARowOfAnOlderKeyVersionStillOpens.
func TestConformance(t *testing.T) {
	conformance.RunWith(t, conformance.Capabilities{Remote: true, Faults: true}, func(t *testing.T) conformance.Subject {
		f, server := newFakeVault(t)
		return conformance.Subject{Root: newTestRoot(t, server, version1, token{}), Faults: f, MaxAttempts: objectroots.DefaultAttempts}
	})
}

func ref(t *testing.T, version uint32) objcrypt.KeyRef {
	t.Helper()
	p, err := objectids.ParseProjectID("0f0e0d0c-0b0a-4908-8706-050403020100")
	require.NoError(t, err)
	return objcrypt.KeyRef{Project: p, Version: version}
}

// An RSA key has no context, so the vault opens a wrapped key for anybody who
// holds it. The tag inside it is what ties it to the project and the version.
func TestAWrappedKeyThatIsMovedToAnotherProjectOpensInTheVaultAndIsRefusedHere(t *testing.T) {
	f, server := newFakeVault(t)
	root := newTestRoot(t, server, version1, token{})
	key := bytes.Repeat([]byte{7}, 32)
	wrapped, err := root.Wrap(context.Background(), ref(t, 1), key)
	require.NoError(t, err)

	other := objcrypt.KeyRef{Project: ref(t, 1).Project, Version: 2}
	opened, err := root.Unwrap(context.Background(), other, wrapped)
	require.Nil(t, opened)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Contains(t, err.Error(), "another project or version")
	require.Equal(t, 2, f.Calls(), "the vault did open it: the refusal is ours")

	opened, err = root.Unwrap(context.Background(), ref(t, 1), wrapped)
	require.NoError(t, err)
	require.Equal(t, key, opened)
}

func TestTheWrappedPayloadIsTheKeyAndTheTagAndTheVersionOfTheKeyIsNamed(t *testing.T) {
	f, server := newFakeVault(t)
	root := newTestRoot(t, server, version1, token{})
	wrapped, err := root.Wrap(context.Background(), ref(t, 1), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Equal(t, server.URL+"/keys/elitea/"+version1, wrapped.RootKeyID)
	require.Equal(t, "/keys/elitea/"+version1+"/wrapkey", f.lastPath)
	require.Len(t, wrapped.Ciphertext, 256, "RSA-2048")
	in, err := base64.RawURLEncoding.DecodeString(f.last["value"])
	require.NoError(t, err)
	require.Len(t, in, 64)
	require.Equal(t, algorithm, f.last["alg"])
}

// A new key version is a new configuration; rows of the old version still open
// because each row names its version.
func TestARowOfAnOlderKeyVersionStillOpens(t *testing.T) {
	f, server := newFakeVault(t)
	old := newTestRoot(t, server, version1, token{})
	key := bytes.Repeat([]byte{7}, 32)
	wrapped, err := old.Wrap(context.Background(), ref(t, 1), key)
	require.NoError(t, err)

	current := newTestRoot(t, server, version2, token{})
	opened, err := current.Unwrap(context.Background(), ref(t, 1), wrapped)
	require.NoError(t, err)
	require.Equal(t, key, opened)
	require.Equal(t, "/keys/elitea/"+version1+"/unwrapkey", f.lastPath)
	fresh, err := current.Wrap(context.Background(), ref(t, 1), key)
	require.NoError(t, err)
	require.NotEqual(t, wrapped.RootKeyID, fresh.RootKeyID)
}

func TestAStoredKeyIdOfAnotherHostIsRefusedBeforeAnyRequest(t *testing.T) {
	f, server := newFakeVault(t)
	root := newTestRoot(t, server, version1, token{})
	for _, id := range []string{"", "https://evil.example.test/keys/elitea/" + version1, server.URL + "/keys/elitea/short", server.URL + "/secrets/x/" + version1} {
		_, err := root.Unwrap(context.Background(), ref(t, 1), objcrypt.WrappedKey{RootKeyID: id, Ciphertext: []byte("x")})
		require.ErrorIs(t, err, objectroots.ErrRefused, id)
	}
	require.Zero(t, f.Calls())
}

func TestStatusesDecideWhetherToTryAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		unreach bool
		calls   int
	}{
		"TooManyRequests":     {429, true, 3},
		"ServiceUnavailable":  {503, true, 3},
		"InternalServerError": {500, true, 3},
		"Forbidden":           {403, false, 1},
		"Unauthorized":        {401, false, 1},
		"KeyNotFound":         {404, false, 1},
		"KeyDisabled":         {400, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, server := newFakeVault(t)
			f.failWith, f.status = name, tc.status
			root := newTestRoot(t, server, version1, token{})
			_, err := root.Wrap(context.Background(), ref(t, 1), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.unreach, errors.Is(err, objectroots.ErrUnreachable))
			require.Equal(t, !tc.unreach, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, tc.calls, f.Calls())
			require.NotContains(t, err.Error(), "must never be kept")
		})
	}
}

func TestNoTokenIsNotReachable(t *testing.T) {
	f, server := newFakeVault(t)
	root := newTestRoot(t, server, version1, token{err: errors.New("federated token file /var/run/secrets/x unreadable")})
	_, err := root.Wrap(context.Background(), ref(t, 1), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotContains(t, err.Error(), "/var/run")
	require.Zero(t, f.Calls())
}

func TestConfig(t *testing.T) {
	look := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	id := "https://elitea-kv.vault.azure.net/keys/object-store/" + version1
	cfg, err := ConfigFromEnv(look(map[string]string{EnvKeyID: id}))
	require.NoError(t, err)
	require.Equal(t, "https://elitea-kv.vault.azure.net", cfg.Vault.String())
	require.Equal(t, DefaultScope, cfg.Scope)
	cfg, err = ConfigFromEnv(look(map[string]string{EnvKeyID: id, EnvScope: "https://vault.azure.cn/.default"}))
	require.NoError(t, err)
	require.Equal(t, "https://vault.azure.cn/.default", cfg.Scope)
	for name, env := range map[string]map[string]string{
		"none":       {},
		"no version": {EnvKeyID: "https://elitea-kv.vault.azure.net/keys/object-store"},
		"http":       {EnvKeyID: strings.Replace(id, "https", "http", 1)},
		"a secret":   {EnvKeyID: "https://elitea-kv.vault.azure.net/secrets/x/" + version1},
		"a query":    {EnvKeyID: id + "?x=1"},
		"user":       {EnvKeyID: "https://a:b@elitea-kv.vault.azure.net/keys/object-store/" + version1},
		"scope":      {EnvKeyID: id, EnvScope: "vault.azure.net"},
	} {
		_, err := ConfigFromEnv(look(env))
		require.ErrorIs(t, err, ErrInvalidConfig, name)
	}
}

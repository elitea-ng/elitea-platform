package transit

// The Transit root against a real OpenBao (deploy/docker-compose.secretstore.yml,
// and the secretstore-openbao job of ci-go.yml). The test provisions everything
// through the root token as an operator would: a Transit mount, a derived key
// that cannot be exported, a policy that grants encrypt and decrypt on that one
// key, and a JWT role. The root then logs in with a JWT, as a workload does.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore/vault"
)

const (
	envOpenBaoAddr      = "ELITEA_TEST_OPENBAO_ADDR"
	envOpenBaoCAFile    = "ELITEA_TEST_OPENBAO_CA_FILE"
	envOpenBaoRootToken = "ELITEA_TEST_OPENBAO_ROOT_TOKEN"
)

// notDerivedKey is a second key on the test mount, made without derived=true.
const notDerivedKey = "elitea-not-derived"

type admin struct {
	t     *testing.T
	addr  string
	token string
	http  *http.Client
}

// call returns the body. want is the status that the caller expects; 0 is any 2xx.
func (a admin) call(method, path string, body any, want int) []byte {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(a.t, err)
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequest(method, a.addr+path, reader)
	require.NoError(a.t, err)
	request.Header.Set("X-Vault-Token", a.token)
	response, err := a.http.Do(request)
	require.NoError(a.t, err)
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	if want == 0 {
		require.True(a.t, response.StatusCode >= 200 && response.StatusCode < 300, "%s %s = %d: %s", method, path, response.StatusCode, raw)
	} else {
		require.Equal(a.t, want, response.StatusCode, "%s %s: %s", method, path, raw)
	}
	return raw
}

func signJWT(t *testing.T, key *ecdsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	encode := func(value any) string {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	unsigned := encode(map[string]string{"alg": "ES256", "typ": "JWT"}) + "." + encode(claims)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	require.NoError(t, err)
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)
}

type openBao struct {
	admin admin
	cfg   Config
	mount string
	conn  *vault.Conn
}

func newOpenBao(t *testing.T) openBao {
	t.Helper()
	addr := strings.TrimSpace(os.Getenv(envOpenBaoAddr))
	if addr == "" {
		if os.Getenv("ELITEA_REQUIRE_OPENBAO_TEST") == "true" {
			t.Fatalf("ELITEA_REQUIRE_OPENBAO_TEST=true but %s is unset", envOpenBaoAddr)
		}
		t.Skipf("set %s, %s and %s (deploy/docker-compose.secretstore.yml) to run the OpenBao integration test",
			envOpenBaoAddr, envOpenBaoCAFile, envOpenBaoRootToken)
	}
	caPEM, err := os.ReadFile(os.Getenv(envOpenBaoCAFile))
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(caPEM))
	a := admin{t: t, addr: addr, token: os.Getenv(envOpenBaoRootToken), http: &http.Client{
		Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	authMount, mount, policy := "jwt-tr-"+suffix, "transit-"+suffix, "object-store-it-"+suffix
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))

	a.call(http.MethodPost, "/v1/sys/mounts/"+mount, map[string]any{"type": "transit"}, 0)
	// aes256-gcm96, derived, not exportable; deletion is not allowed (the default).
	a.call(http.MethodPost, "/v1/"+mount+"/keys/"+DefaultKey, map[string]any{
		"type": "aes256-gcm96", "derived": true, "exportable": false,
	}, 0)
	rules := fmt.Sprintf(`path "%[1]s/encrypt/%[2]s" { capabilities = ["update"] }
path "%[1]s/decrypt/%[2]s" { capabilities = ["update"] }
path "%[1]s/encrypt/%[3]s" { capabilities = ["update"] }
path "%[1]s/decrypt/%[3]s" { capabilities = ["update"] }
`, mount, DefaultKey, notDerivedKey)
	a.call(http.MethodPut, "/v1/sys/policies/acl/"+policy, map[string]string{"policy": rules}, 0)
	a.call(http.MethodPost, "/v1/sys/auth/"+authMount, map[string]string{"type": "jwt"}, 0)
	a.call(http.MethodPost, "/v1/auth/"+authMount+"/config", map[string]any{
		"jwt_validation_pubkeys": []string{publicPEM}, "bound_issuer": "elitea-it"}, 0)
	a.call(http.MethodPost, "/v1/auth/"+authMount+"/role/elitea-object-store", map[string]any{
		"role_type": "jwt", "bound_audiences": []string{"elitea-object-store"}, "user_claim": "sub",
		"bound_subject": "system:serviceaccount:elitea:elitea-main", "token_policies": []string{policy}, "token_ttl": "10m",
	}, 0)
	t.Cleanup(func() {
		for _, path := range []string{"/v1/sys/mounts/" + mount, "/v1/sys/auth/" + authMount, "/v1/sys/policies/acl/" + policy} {
			request, _ := http.NewRequest(http.MethodDelete, a.addr+path, nil)
			request.Header.Set("X-Vault-Token", a.token)
			if response, err := a.http.Do(request); err == nil {
				_ = response.Body.Close()
			}
		}
	})

	now := time.Now()
	jwt := signJWT(t, key, map[string]any{
		"iss": "elitea-it", "sub": "system:serviceaccount:elitea:elitea-main", "aud": "elitea-object-store",
		"iat": now.Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
	})
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(jwt), 0o600))
	parsed, err := url.Parse(addr)
	require.NoError(t, err)
	// The test server is on loopback, so the guard must be told: the same
	// setting that an operator uses for a server on a private address.
	allow := []string{"127.0.0.1"}
	guard, err := objectroots.Guard(parsed, allow)
	require.NoError(t, err)
	cfg := Config{
		Vault: vault.Config{Addr: parsed, CAPEM: caPEM, AuthMethod: vault.AuthJWT, AuthMount: authMount, TokenFile: tokenFile,
			DialContext: guard.DialContext},
		Role: "elitea-object-store", Mount: mount, Key: DefaultKey, Allow: allow,
	}
	conn, err := vault.Open(cfg.Vault)
	require.NoError(t, err)
	return openBao{admin: a, cfg: cfg, mount: mount, conn: conn}
}

func TestOpenBaoPassesTheConformanceSuite(t *testing.T) {
	f := newOpenBao(t)
	conformance.RunWith(t, conformance.Capabilities{Remote: true}, func(t *testing.T) conformance.Subject {
		root, err := New(f.cfg)
		require.NoError(t, err)
		return conformance.Subject{Root: root, MaxAttempts: objectroots.DefaultAttempts}
	})
}

func TestOpenBaoKeysMoveWithTheKeyVersion(t *testing.T) {
	f := newOpenBao(t)
	root, err := New(f.cfg)
	require.NoError(t, err)
	r := ref(t)
	key := bytes.Repeat([]byte{7}, 32)
	old, err := root.Wrap(context.Background(), r, key)
	require.NoError(t, err)
	require.Equal(t, DefaultKey+":v1", old.RootKeyID)

	f.admin.call(http.MethodPost, "/v1/"+f.mount+"/keys/"+DefaultKey+"/rotate", nil, 0)
	fresh, err := root.Wrap(context.Background(), r, key)
	require.NoError(t, err)
	require.Equal(t, DefaultKey+":v2", fresh.RootKeyID)
	for _, w := range []objcrypt.WrappedKey{old, fresh} {
		opened, err := root.Unwrap(context.Background(), r, w)
		require.NoError(t, err)
		require.Equal(t, key, opened)
	}
}

// What the policy does not grant is refused, and refused by the server: the
// root has no right to export, rotate or delete the key, and a name that is not
// the key is not made (encrypt on a missing key would make it with "create").
func TestOpenBaoThePolicyGrantsEncryptAndDecryptOnOneKeyOnly(t *testing.T) {
	f := newOpenBao(t)
	ctx := context.Background()
	for name, request := range map[string][3]string{
		"export":      {http.MethodGet, "/v1/" + f.mount + "/export/encryption-key/" + DefaultKey, ""},
		"rotate":      {http.MethodPost, "/v1/" + f.mount + "/keys/" + DefaultKey + "/rotate", "{}"},
		"configure":   {http.MethodPost, "/v1/" + f.mount + "/keys/" + DefaultKey + "/config", `{"deletion_allowed":true}`},
		"delete":      {http.MethodDelete, "/v1/" + f.mount + "/keys/" + DefaultKey, ""},
		"backup":      {http.MethodGet, "/v1/" + f.mount + "/backup/" + DefaultKey, ""},
		"read":        {http.MethodGet, "/v1/" + f.mount + "/keys/" + DefaultKey, ""},
		"another key": {http.MethodPost, "/v1/" + f.mount + "/encrypt/another", `{"plaintext":"AA==","context":"AA=="}`},
	} {
		var body []byte
		if request[2] != "" {
			body = []byte(request[2])
		}
		status, _, err := f.conn.Do(ctx, f.cfg.Role, request[0], request[1], body)
		require.NoError(t, err, name)
		require.Equal(t, http.StatusForbidden, status, name)
	}
	f.admin.call(http.MethodGet, "/v1/"+f.mount+"/keys/another", nil, http.StatusNotFound)
	// The key is still there and is what the ADR says.
	var read struct {
		Data struct {
			Type            string `json:"type"`
			Exportable      bool   `json:"exportable"`
			Derived         bool   `json:"derived"`
			DeletionAllowed bool   `json:"deletion_allowed"`
			LatestVersion   int    `json:"latest_version"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(f.admin.call(http.MethodGet, "/v1/"+f.mount+"/keys/"+DefaultKey, nil, 0), &read))
	require.Equal(t, "aes256-gcm96", read.Data.Type)
	require.True(t, read.Data.Derived)
	require.False(t, read.Data.Exportable)
	require.False(t, read.Data.DeletionAllowed)
	require.Equal(t, 1, read.Data.LatestVersion)
}

func TestOpenBaoAServerThatIsNotThereIsNotReachable(t *testing.T) {
	f := newOpenBao(t)
	cfg := f.cfg
	closed := *cfg.Vault.Addr
	closed.Host = "127.0.0.1:1"
	cfg.Vault.Addr = &closed
	root, err := New(cfg)
	require.NoError(t, err)
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotErrorIs(t, err, objectroots.ErrRefused)
}

func TestOpenBaoALoginThatIsRefusedIsRefused(t *testing.T) {
	f := newOpenBao(t)
	cfg := f.cfg
	cfg.Role = "no-such-role"
	root, err := New(cfg)
	require.NoError(t, err)
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)
}

// The same server, the same login, and no allowlist: the guard refuses the
// loopback address, and the refusal is a setting and not an outage.
func TestOpenBaoIsRefusedByTheGuardWithoutTheAllowlist(t *testing.T) {
	f := newOpenBao(t)
	cfg := f.cfg
	guard, err := objectroots.Guard(cfg.Vault.Addr, nil)
	require.NoError(t, err)
	cfg.Vault.DialContext = guard.DialContext
	root, err := New(cfg)
	require.NoError(t, err)
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)
}

// A key made without derived=true ignores the context, so a wrapping would open
// for any project. The probe of the root finds that, and finds a derived key good.
func TestOpenBaoAKeyWithoutDerivedFailsTheBindingProbe(t *testing.T) {
	f := newOpenBao(t)
	f.admin.call(http.MethodPost, "/v1/"+f.mount+"/keys/"+notDerivedKey, map[string]any{
		"type": "aes256-gcm96", "derived": false, "exportable": false,
	}, 0)

	good, err := New(f.cfg)
	require.NoError(t, err)
	_, err = objectkeys.ProbeTarget(context.Background(), good)
	require.NoError(t, err, "a derived key binds the wrapping to the project")

	cfg := f.cfg
	cfg.Key = notDerivedKey
	bad, err := New(cfg)
	require.NoError(t, err)
	_, err = objectkeys.ProbeTarget(context.Background(), bad)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.Contains(t, err.Error(), "derived=true")
}

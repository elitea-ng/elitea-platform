package transit

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore/vault"
)

// fakeTransit is a Transit engine as the OpenBao API documentation describes
// it, for a key made with derived=true: POST /v1/<mount>/encrypt/<name> with a
// base64 plaintext and a base64 context (required), answer
// {"data":{"ciphertext":"vault:v<N>:..."}}; POST /v1/<mount>/decrypt/<name>
// with ciphertext and context, answer {"data":{"plaintext":"<base64>"}}.
// Errors are {"errors":[...]} with 400 for a bad request, 403 for a missing
// capability, 404 for a missing key and 503 for a sealed server. The key of
// each version is derived from a master and the context, as a derived key is.
// Only the capabilities "update" on encrypt and decrypt are granted.
type fakeTransit struct {
	*conformance.Switches
	mu        sync.Mutex
	masters   [][]byte
	last      map[string]string
	lastPath  string
	lastRole  string
	loginDown bool
	// nonDerived is a key made without derived=true: the context is ignored.
	nonDerived bool
}

func newFakeTransit() *fakeTransit {
	f := &fakeTransit{Switches: &conformance.Switches{}}
	f.Rotate()
	return f
}

func (f *fakeTransit) Rotate() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	master := make([]byte, 32)
	_, _ = rand.Read(master)
	f.masters = append(f.masters, master)
	return true
}

func (f *fakeTransit) aead(version int, derivation []byte) cipher.AEAD {
	sum := sha256.Sum256(append(append([]byte{}, f.masters[version-1]...), derivation...))
	block, _ := aes.NewCipher(sum[:])
	a, _ := cipher.NewGCM(block)
	return a
}

func reply(status int, body any) (int, []byte, error) {
	raw, _ := json.Marshal(body)
	return status, raw, nil
}

func refusal(status int, text string) (int, []byte, error) {
	return reply(status, map[string]any{"errors": []string{text}})
}

// Do is the vault.Conn of the root: the request goes through the fake.
func (f *fakeTransit) Do(ctx context.Context, role, method, path string, body []byte) (int, []byte, error) {
	down, refuse := f.Enter()
	var in map[string]string
	_ = json.Unmarshal(body, &in)
	f.mu.Lock()
	f.last, f.lastPath, f.lastRole = in, path, role
	loginDown := f.loginDown
	f.mu.Unlock()
	switch {
	case ctx.Err() != nil || loginDown:
		return 0, nil, vault.ErrConnUnavailable
	case down:
		return refusal(http.StatusServiceUnavailable, "Vault is sealed")
	case refuse:
		return refusal(http.StatusForbidden, "1 error occurred:\n\t* permission denied\n\n")
	case method != http.MethodPost:
		return refusal(http.StatusMethodNotAllowed, "unsupported operation")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/") // v1 transit encrypt name
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != "transit" || parts[3] != DefaultKey {
		return refusal(http.StatusForbidden, "permission denied") // the policy names one key
	}
	derivation, err := base64.StdEncoding.DecodeString(in["context"])
	if f.nonDerived {
		derivation = nil
	} else if err != nil || len(derivation) == 0 {
		return refusal(http.StatusBadRequest, "missing 'context' for key derivation; the key was marked as derived")
	}
	switch parts[2] {
	case "encrypt":
		plain, err := base64.StdEncoding.DecodeString(in["plaintext"])
		if err != nil {
			return refusal(http.StatusBadRequest, "failed to base64-decode plaintext")
		}
		f.mu.Lock()
		version := len(f.masters)
		a := f.aead(version, derivation)
		f.mu.Unlock()
		nonce := make([]byte, a.NonceSize())
		_, _ = rand.Read(nonce)
		sealed := a.Seal(nonce, nonce, plain, nil)
		return reply(200, map[string]any{"data": map[string]any{
			"ciphertext": fmt.Sprintf("vault:v%d:%s", version, base64.StdEncoding.EncodeToString(sealed)), "key_version": version}})
	case "decrypt":
		segments := strings.SplitN(in["ciphertext"], ":", 3)
		if len(segments) != 3 || segments[0] != "vault" || !strings.HasPrefix(segments[1], "v") {
			return refusal(http.StatusBadRequest, "invalid ciphertext: no prefix")
		}
		version, err := strconv.Atoi(segments[1][1:])
		raw, decodeErr := base64.StdEncoding.DecodeString(segments[2])
		f.mu.Lock()
		defer f.mu.Unlock()
		if err != nil || decodeErr != nil || version < 1 || version > len(f.masters) {
			return refusal(http.StatusBadRequest, "invalid ciphertext: unable to decode")
		}
		a := f.aead(version, derivation)
		if len(raw) < a.NonceSize() {
			return refusal(http.StatusBadRequest, "invalid ciphertext: too short")
		}
		plain, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], nil)
		if err != nil {
			return refusal(http.StatusBadRequest, "cipher: message authentication failed")
		}
		return reply(200, map[string]any{"data": map[string]any{"plaintext": base64.StdEncoding.EncodeToString(plain)}})
	}
	return refusal(http.StatusForbidden, "permission denied")
}

func newTestRoot(f *fakeTransit) *Root {
	return NewWithConn(f, Config{Role: "elitea-object-store", Mount: DefaultMount, Key: DefaultKey},
		objectroots.Policy{Sleep: conformance.NoSleep})
}

func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Subject {
		f := newFakeTransit()
		return conformance.Subject{Root: newTestRoot(f), Faults: f, MaxAttempts: objectroots.DefaultAttempts}
	})
}

func ref(t *testing.T) objcrypt.KeyRef {
	t.Helper()
	p, err := objectids.ParseProjectID("0f0e0d0c-0b0a-4908-8706-050403020100")
	require.NoError(t, err)
	return objcrypt.KeyRef{Project: p, Version: 4}
}

func TestTheContextIsTheProjectAndTheVersionAndNothingElseIsSent(t *testing.T) {
	f := newFakeTransit()
	root := newTestRoot(f)
	key := bytes.Repeat([]byte{7}, 32)
	wrapped, err := root.Wrap(context.Background(), ref(t), key)
	require.NoError(t, err)
	require.Equal(t, "/v1/transit/encrypt/"+DefaultKey, f.lastPath)
	require.Equal(t, "elitea-object-store", f.lastRole)
	require.ElementsMatch(t, []string{"plaintext", "context"}, keys(f.last), "no associated_data: rewrap has none")
	decoded, err := base64.StdEncoding.DecodeString(f.last["context"])
	require.NoError(t, err)
	require.Equal(t, objectroots.Binding(ref(t)), string(decoded))
	require.Equal(t, DefaultKey+":v1", wrapped.RootKeyID)
	require.True(t, strings.HasPrefix(string(wrapped.Ciphertext), "vault:v1:"))

	_, err = root.Unwrap(context.Background(), ref(t), wrapped)
	require.NoError(t, err)
	require.Equal(t, "/v1/transit/decrypt/"+DefaultKey, f.lastPath)
	require.ElementsMatch(t, []string{"ciphertext", "context"}, keys(f.last))
}

func keys(m map[string]string) (out []string) {
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestTheAnswersOfTheServerDecideWhetherToTryAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		unreach bool
		calls   int
	}{
		"sealed":      {503, true, 3},
		"busy":        {429, true, 3},
		"error":       {500, true, 3},
		"standby":     {307, true, 3},
		"permission":  {403, false, 1},
		"missing key": {404, false, 1},
		"bad request": {400, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var calls int
			conn := connFunc(func(context.Context, string, string, string, []byte) (int, []byte, error) {
				calls++
				return refusal(tc.status, "text that must never be kept")
			})
			root := NewWithConn(conn, Config{Role: "r", Mount: DefaultMount, Key: DefaultKey}, objectroots.Policy{Sleep: conformance.NoSleep})
			_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.unreach, errors.Is(err, objectroots.ErrUnreachable))
			require.Equal(t, !tc.unreach, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, tc.calls, calls)
			require.NotContains(t, err.Error(), "must never be kept")
		})
	}
}

type connFunc func(ctx context.Context, role, method, path string, body []byte) (int, []byte, error)

func (c connFunc) Do(ctx context.Context, role, method, path string, body []byte) (int, []byte, error) {
	return c(ctx, role, method, path, body)
}

func TestALoginThatIsRefusedStopsAndOneThatCannotBeTriedIsRetried(t *testing.T) {
	var calls int
	refused := connFunc(func(context.Context, string, string, string, []byte) (int, []byte, error) {
		calls++
		return 0, nil, vault.ErrConnRefused
	})
	root := NewWithConn(refused, Config{Role: "r", Mount: DefaultMount, Key: DefaultKey}, objectroots.Policy{Sleep: conformance.NoSleep})
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, 1, calls)

	f := newFakeTransit()
	f.loginDown = true
	_, err = newTestRoot(f).Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, 3, f.Calls())
}

// The key name comes from the row, so keys that were wrapped under another
// name keep opening; a name that is not a name is refused without a request.
func TestTheKeyNameComesFromTheRow(t *testing.T) {
	f := newFakeTransit()
	root := newTestRoot(f)
	wrapped, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	before := f.Calls()
	for _, id := range []string{"", "../sys/seal:v1", "a/b:v1", "x y:v1"} {
		_, err := root.Unwrap(context.Background(), ref(t), objcrypt.WrappedKey{RootKeyID: id, Ciphertext: wrapped.Ciphertext})
		require.ErrorIs(t, err, objectroots.ErrRefused, id)
	}
	require.Equal(t, before, f.Calls())
}

func TestAKeyVersionIsNamedByTheCiphertext(t *testing.T) {
	f := newFakeTransit()
	root := newTestRoot(f)
	f.Rotate()
	wrapped, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Equal(t, DefaultKey+":v2", wrapped.RootKeyID)
}

func TestAnUnknownCiphertextShapeIsRefused(t *testing.T) {
	conn := connFunc(func(context.Context, string, string, string, []byte) (int, []byte, error) {
		return reply(200, map[string]any{"data": map[string]any{"ciphertext": "not-vault-shaped"}})
	})
	root := NewWithConn(conn, Config{Role: "r", Mount: DefaultMount, Key: DefaultKey}, objectroots.Policy{Sleep: conformance.NoSleep})
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrRefused)
}

// A ciphertext that does not open with this context is about the one row.
func TestADecryptThatTheServerRefusesIsARowRefusalAndAMissingRightIsNot(t *testing.T) {
	f := newFakeTransit()
	root := newTestRoot(f)
	wrapped, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	other := objcrypt.KeyRef{Project: ref(t).Project, Version: 9}
	_, err = root.Unwrap(context.Background(), other, wrapped)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
	require.ErrorIs(t, err, objectroots.ErrRefused)

	f.Refuse(true)
	_, err = root.Unwrap(context.Background(), ref(t), wrapped)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.NotErrorIs(t, err, objectroots.ErrRowRefused)
}

func TestAPageOfAProxyIsTriedOnceMoreAndThenNotUnderstood(t *testing.T) {
	var calls int
	conn := connFunc(func(context.Context, string, string, string, []byte) (int, []byte, error) {
		calls++
		return 200, []byte("<html><body>Sign in to the network</body></html>"), nil
	})
	root := NewWithConn(conn, Config{Role: "r", Mount: DefaultMount, Key: DefaultKey}, objectroots.Policy{Sleep: conformance.NoSleep})
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrNotUnderstood)
	require.Equal(t, 2, calls)
}

func TestAnAddressTheGuardRefusesIsASettingAndNotAnOutage(t *testing.T) {
	conn := connFunc(func(context.Context, string, string, string, []byte) (int, []byte, error) {
		return 0, nil, vault.ErrConnEgress
	})
	root := NewWithConn(conn, Config{Role: "r", Mount: DefaultMount, Key: DefaultKey}, objectroots.Policy{Sleep: conformance.NoSleep})
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)
	require.Contains(t, err.Error(), objectroots.EnvEgressAllowlist, "the refusal names the setting that fixes it")
}

func selfSignedPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// The real client, the real guard: an OpenBao on a private address is refused
// until the operator names its range, and the refusal is a configuration error.
func TestAPrivateServerIsRefusedByTheGuardUntilItsRangeIsNamed(t *testing.T) {
	env := map[string]string{
		EnvAddr: "https://10.0.0.5:8200", EnvCAFile: writeFile(t, "ca.pem", selfSignedPEM(t)), EnvAuthMethod: "jwt", EnvAuthMount: "jwt",
		EnvTokenFile: writeFile(t, "token", "jwt"), EnvRole: "elitea-object-store",
	}
	look := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cfg, err := ConfigFromEnv(look)
	require.NoError(t, err)
	root, err := New(cfg)
	require.NoError(t, err)
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)

	env[objectroots.EnvEgressAllowlist] = "10.0.0.0/8"
	cfg, err = ConfigFromEnv(look)
	require.NoError(t, err)
	require.Equal(t, []string{"10.0.0.0/8"}, cfg.Allow)
	env[objectroots.EnvEgressAllowlist] = "not an entry!"
	_, err = ConfigFromEnv(look)
	require.ErrorIs(t, err, objectroots.ErrInvalidAllowlist)
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestConfig(t *testing.T) {
	ca, token := writeFile(t, "ca.pem", "pem"), writeFile(t, "token", "jwt")
	full := map[string]string{
		EnvAddr: "https://openbao.example.test:8200/", EnvCAFile: ca, EnvAuthMethod: "kubernetes", EnvAuthMount: "kubernetes",
		EnvTokenFile: token, EnvRole: "elitea-object-store",
	}
	look := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	with := func(changes map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range full {
			out[k] = v
		}
		for k, v := range changes {
			if v == "-" {
				delete(out, k)
			} else {
				out[k] = v
			}
		}
		return out
	}
	cfg, err := ConfigFromEnv(look(full))
	require.NoError(t, err)
	require.Equal(t, DefaultMount, cfg.Mount)
	require.Equal(t, DefaultKey, cfg.Key)
	require.Equal(t, "https://openbao.example.test:8200", cfg.Vault.Addr.String())
	require.NotNil(t, cfg.Vault.DialContext, "the connection goes through the egress guard")

	// The credential store's connection serves when nothing is set here.
	shared := map[string]string{
		vault.EnvAddr: full[EnvAddr], vault.EnvCAFile: ca, vault.EnvAuthMethod: "jwt", vault.EnvAuthMount: "jwt",
		vault.EnvTokenFile: token, EnvRole: "elitea-object-store", EnvMount: "transit-2", EnvKey: "other-key",
	}
	cfg, err = ConfigFromEnv(look(shared))
	require.NoError(t, err)
	require.Equal(t, vault.AuthJWT, cfg.Vault.AuthMethod)
	require.Equal(t, "transit-2", cfg.Mount)
	require.Equal(t, "other-key", cfg.Key)

	for name, env := range map[string]map[string]string{
		"no address":   with(map[string]string{EnvAddr: "-"}),
		"http":         with(map[string]string{EnvAddr: "http://openbao.example.test:8200"}),
		"a path":       with(map[string]string{EnvAddr: "https://openbao.example.test:8200/v1"}),
		"no CA":        with(map[string]string{EnvCAFile: "-"}),
		"missing CA":   with(map[string]string{EnvCAFile: "/nonexistent/ca.pem"}),
		"auth method":  with(map[string]string{EnvAuthMethod: "token"}),
		"auth mount":   with(map[string]string{EnvAuthMount: "-"}),
		"no token":     with(map[string]string{EnvTokenFile: "-"}),
		"no role":      with(map[string]string{EnvRole: "-"}),
		"bad role":     with(map[string]string{EnvRole: "a/b"}),
		"bad mount":    with(map[string]string{EnvMount: "../sys"}),
		"bad key name": with(map[string]string{EnvKey: "a/b"}),
	} {
		_, err := ConfigFromEnv(look(env))
		require.ErrorIs(t, err, ErrInvalidConfig, name)
		require.NotContains(t, err.Error(), "openbao.example.test", name)
	}
	require.False(t, Configured(look(nil)))
	require.False(t, Configured(look(map[string]string{vault.EnvAddr: "https://x"})), "the credential store alone does not turn this root on")
	require.True(t, Configured(look(map[string]string{EnvRole: "x"})))
}

// A key without derived=true ignores the context: the wrapping is not bound to the
// project, and the probe of the root says so by the setting to fix.
func TestAKeyWithoutDerivedFailsTheBindingProbe(t *testing.T) {
	f := newFakeTransit()
	root := newTestRoot(f)
	_, err := objectkeys.ProbeTarget(context.Background(), root)
	require.NoError(t, err)

	f.nonDerived = true
	_, err = objectkeys.ProbeTarget(context.Background(), root)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.Contains(t, err.Error(), "derived=true")
}

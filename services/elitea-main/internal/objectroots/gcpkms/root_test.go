package gcpkms

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
)

const testKey = "projects/p-1/locations/europe-west3/keyRings/ring/cryptoKeys/elitea"

// fakeKMS answers encrypt and decrypt as the Cloud KMS REST reference
// describes: POST /v1/{name}:encrypt and :decrypt, base64 fields, CRC32C as
// decimal strings, additionalAuthenticatedData bound into the ciphertext, errors
// as {"error":{"code","message","status"}}. The key has versions: Rotate makes
// the next one the primary, and a ciphertext names the version that made it.
type fakeKMS struct {
	*conformance.Switches
	mu       sync.Mutex
	versions []cipher.AEAD
	last     map[string]string
	lastPath string
	token    string
	failWith string
	status   int
	badCRC   bool // answer a wrong ciphertext checksum
	html     bool // answer 200 with a page of a proxy
}

func aeadOf() cipher.AEAD {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	block, _ := aes.NewCipher(key)
	a, _ := cipher.NewGCM(block)
	return a
}

func newFakeKMS(t *testing.T) (*fakeKMS, *httptest.Server) {
	t.Helper()
	f := &fakeKMS{Switches: &conformance.Switches{}, versions: []cipher.AEAD{aeadOf()}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, server
}

func (f *fakeKMS) Rotate() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions = append(f.versions, aeadOf())
	return true
}

func (f *fakeKMS) answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeKMS) fail(w http.ResponseWriter, status int, name string) {
	f.answer(w, status, map[string]any{"error": map[string]any{
		"code": status, "status": name, "message": "text that must never be kept: " + testKey}})
}

func (f *fakeKMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	down, refuse := f.Enter()
	raw, _ := io.ReadAll(r.Body)
	body := map[string]string{}
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.last, f.lastPath = body, r.URL.Path
	failWith, status, bad := f.failWith, f.status, f.badCRC
	f.mu.Unlock()
	name, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/"), ":")
	switch {
	case r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/") || r.Header.Get("Content-Type") != "application/json":
		f.fail(w, 400, "INVALID_ARGUMENT")
	case r.Header.Get("Authorization") != "Bearer "+f.currentToken():
		f.fail(w, 401, "UNAUTHENTICATED")
	case f.html:
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Sign in to the network to continue</body></html>"))
	case down:
		f.fail(w, 503, "UNAVAILABLE")
	case refuse:
		f.fail(w, 403, "PERMISSION_DENIED")
	case failWith != "":
		f.fail(w, status, failWith)
	case name != testKey:
		f.fail(w, 404, "NOT_FOUND")
	case method == "encrypt":
		f.encrypt(w, body, bad)
	case method == "decrypt":
		f.decrypt(w, body, bad)
	default:
		f.fail(w, 404, "NOT_FOUND")
	}
}

func (f *fakeKMS) currentToken() string { f.mu.Lock(); defer f.mu.Unlock(); return f.token }

func crcOK(data []byte, claimed string) bool {
	return claimed == "" || claimed == crc(data)
}

func (f *fakeKMS) encrypt(w http.ResponseWriter, body map[string]string, bad bool) {
	plain, _ := base64.StdEncoding.DecodeString(body["plaintext"])
	aad, _ := base64.StdEncoding.DecodeString(body["additionalAuthenticatedData"])
	if !crcOK(plain, body["plaintextCrc32c"]) || !crcOK(aad, body["additionalAuthenticatedDataCrc32c"]) {
		f.fail(w, 400, "INVALID_ARGUMENT")
		return
	}
	f.mu.Lock()
	version := len(f.versions)
	a := f.versions[version-1]
	f.mu.Unlock()
	nonce := make([]byte, a.NonceSize())
	_, _ = rand.Read(nonce)
	ciphertext := a.Seal(nonce, nonce, plain, aad)
	sum := crc(ciphertext)
	if bad {
		sum = "1"
	}
	f.answer(w, 200, map[string]any{
		"name":                    fmt.Sprintf("%s/cryptoKeyVersions/%d", testKey, version),
		"ciphertext":              base64.StdEncoding.EncodeToString(ciphertext),
		"ciphertextCrc32c":        sum,
		"verifiedPlaintextCrc32c": body["plaintextCrc32c"] != "",
		"verifiedAdditionalAuthenticatedDataCrc32c": body["additionalAuthenticatedDataCrc32c"] != "",
		"protectionLevel": "SOFTWARE",
	})
}

// decrypt tries the versions, as Cloud KMS does for a ciphertext it made.
func (f *fakeKMS) decrypt(w http.ResponseWriter, body map[string]string, bad bool) {
	ciphertext, err := base64.StdEncoding.DecodeString(body["ciphertext"])
	aad, _ := base64.StdEncoding.DecodeString(body["additionalAuthenticatedData"])
	if err != nil || !crcOK(ciphertext, body["ciphertextCrc32c"]) || !crcOK(aad, body["additionalAuthenticatedDataCrc32c"]) {
		f.fail(w, 400, "INVALID_ARGUMENT")
		return
	}
	f.mu.Lock()
	versions := append([]cipher.AEAD(nil), f.versions...)
	f.mu.Unlock()
	for i := len(versions) - 1; i >= 0; i-- {
		n := versions[i].NonceSize()
		if len(ciphertext) < n {
			break
		}
		if plain, err := versions[i].Open(nil, ciphertext[:n], ciphertext[n:], aad); err == nil {
			sum := crc(plain)
			if bad {
				sum = "1"
			}
			f.answer(w, 200, map[string]any{"plaintext": base64.StdEncoding.EncodeToString(plain), "plaintextCrc32c": sum, "usedPrimary": i == len(versions)-1})
			return
		}
	}
	f.fail(w, 400, "INVALID_ARGUMENT")
}

type staticToken string

func (s staticToken) Token() (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: string(s)}, nil
}

type failingToken struct{ err error }

func (f failingToken) Token() (*oauth2.Token, error) { return nil, f.err }

func newTestRoot(t *testing.T, server *httptest.Server, f *fakeKMS, tokens oauth2.TokenSource) *Root {
	t.Helper()
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	if f != nil {
		f.token = "ya29.test"
	}
	client := objectroots.PinTransport(http.DefaultTransport, endpoint.Host)
	return NewWithClient(Config{Key: testKey, Endpoint: endpoint}, tokens, client, objectroots.Policy{Sleep: conformance.NoSleep})
}

func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Subject {
		f, server := newFakeKMS(t)
		return conformance.Subject{
			Root: newTestRoot(t, server, f, staticToken("ya29.test")), Faults: f, MaxAttempts: objectroots.DefaultAttempts,
		}
	})
}

func ref(t *testing.T) objcrypt.KeyRef {
	t.Helper()
	p, err := objectids.ParseProjectID("0f0e0d0c-0b0a-4908-8706-050403020100")
	require.NoError(t, err)
	return objcrypt.KeyRef{Project: p, Version: 2}
}

func TestTheBindingIsTheAdditionalAuthenticatedData(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	r := ref(t)
	wrapped, err := root.Wrap(context.Background(), r, bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Equal(t, "/v1/"+testKey+":encrypt", f.lastPath)
	aad, err := base64.StdEncoding.DecodeString(f.last["additionalAuthenticatedData"])
	require.NoError(t, err)
	require.Equal(t, objectroots.Binding(r), string(aad))
	require.Equal(t, testKey+"/cryptoKeyVersions/1", wrapped.RootKeyID)
	require.Equal(t, crc(aad), f.last["additionalAuthenticatedDataCrc32c"])

	_, err = root.Unwrap(context.Background(), r, wrapped)
	require.NoError(t, err)
	require.Equal(t, "/v1/"+testKey+":decrypt", f.lastPath, "decrypt is called on the crypto key, not on a version")
}

func TestAChecksumThatDoesNotAgreeIsNotAnAnswer(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	f.badCRC = true
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	f.badCRC = false
	wrapped, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	f.badCRC = true
	plain, err := root.Unwrap(context.Background(), ref(t), wrapped)
	require.Nil(t, plain)
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
}

func TestTheStatusNamesDecideWhetherToTryAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		unreach bool
		calls   int
	}{
		"UNAVAILABLE":         {503, true, 3},
		"DEADLINE_EXCEEDED":   {504, true, 3},
		"RESOURCE_EXHAUSTED":  {429, true, 3},
		"INTERNAL":            {500, true, 3},
		"PERMISSION_DENIED":   {403, false, 1},
		"NOT_FOUND":           {404, false, 1},
		"FAILED_PRECONDITION": {400, false, 1},
		"INVALID_ARGUMENT":    {400, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, server := newFakeKMS(t)
			root := newTestRoot(t, server, f, staticToken("ya29.test"))
			f.failWith, f.status = name, tc.status
			_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.unreach, errors.Is(err, objectroots.ErrUnreachable))
			require.Equal(t, !tc.unreach, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, tc.calls, f.Calls())
			require.NotContains(t, err.Error(), "must never be kept")
			require.NotContains(t, err.Error(), testKey)
		})
	}
}

func TestTheTokenServer(t *testing.T) {
	_, server := newFakeKMS(t)
	// Not there: try again, and then not reachable.
	root := newTestRoot(t, server, nil, failingToken{errors.New("dial tcp 169.254.169.254:80: i/o timeout")})
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotContains(t, err.Error(), "169.254")
	// Answers no: refused.
	denied := &oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}}
	root = newTestRoot(t, server, nil, failingToken{denied})
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	// A token that the API does not accept is a refusal too, and not retried.
	f, server2 := newFakeKMS(t)
	root = newTestRoot(t, server2, f, staticToken("another"))
	_, err = root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, 1, f.Calls())
}

func TestTheTokenServerAnswersByWhoIsAtFault(t *testing.T) {
	cases := map[string]struct {
		err     error
		refused bool
	}{
		"the metadata server has no such account": {&metadata.Error{Code: 404, Message: "no service account"}, true},
		"the metadata server is failing":          {&metadata.Error{Code: 503}, false},
		"the federation does not trust the pod":   {&oauth2.RetrieveError{Response: &http.Response{StatusCode: 403}}, true},
		"the federation is busy":                  {&oauth2.RetrieveError{Response: &http.Response{StatusCode: 429}}, false},
		"the federation answers 500":              {&oauth2.RetrieveError{Response: &http.Response{StatusCode: 500}}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, server := newFakeKMS(t)
			root := newTestRoot(t, server, nil, failingToken{tc.err})
			_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.refused, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, !tc.refused, errors.Is(err, objectroots.ErrUnreachable))
			require.NotContains(t, err.Error(), "no service account")
		})
	}
}

type slowToken struct{ release chan struct{} }

func (s slowToken) Token() (*oauth2.Token, error) {
	<-s.release
	return &oauth2.Token{AccessToken: "ya29.test"}, nil
}

// The token call takes no context. It must not keep a read waiting for longer than the attempt.
func TestTheTokenCallRespectsTheTimeOfTheAttempt(t *testing.T) {
	_, server := newFakeKMS(t)
	endpoint, _ := url.Parse(server.URL)
	release := make(chan struct{})
	defer close(release)
	root := NewWithClient(Config{Key: testKey, Endpoint: endpoint}, slowToken{release}, objectroots.PinTransport(http.DefaultTransport, endpoint.Host),
		objectroots.Policy{Attempts: 2, AttemptTimeout: 40 * time.Millisecond, Sleep: conformance.NoSleep})
	start := time.Now()
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestAnUnwrapThatGoogleDoesNotAcceptIsARowRefusal(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	wrapped, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	other := objcrypt.KeyRef{Project: ref(t).Project, Version: 9} // other additional data
	_, err = root.Unwrap(context.Background(), other, wrapped)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
	require.ErrorIs(t, err, objectroots.ErrRefused)

	// A right that is missing is about the root, not the row.
	f.failWith, f.status = "PERMISSION_DENIED", 403
	_, err = root.Unwrap(context.Background(), ref(t), wrapped)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.NotErrorIs(t, err, objectroots.ErrRowRefused)
}

func TestAPageOfAProxyIsTriedOnceMoreAndThenNotUnderstood(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	f.html = true
	_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrNotUnderstood)
	require.Equal(t, 2, f.Calls())
}

func TestAnImpersonatedAccountIsAcceptedOnlyWhenItStartsFromAFederation(t *testing.T) {
	good := `{"type":"impersonated_service_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/x","source_credentials":{"type":"external_account"}}`
	require.NoError(t, checkCredentialType([]byte(good)))
	for name, raw := range map[string]string{
		"from a key":   `{"type":"impersonated_service_account","source_credentials":{"type":"service_account","private_key":"x"}}`,
		"from a user":  `{"type":"impersonated_service_account","source_credentials":{"type":"authorized_user","refresh_token":"x"}}`,
		"from nothing": `{"type":"impersonated_service_account"}`,
	} {
		err := checkCredentialType([]byte(raw))
		require.ErrorIs(t, err, objectroots.ErrMisconfigured, name)
		require.Contains(t, err.Error(), "external_account", "the refusal says what to use")
		require.NotContains(t, err.Error(), "private_key")
		require.NotContains(t, err.Error(), "refresh_token")
	}
}

// The federation of the library answers as text: only the status number is read.
func TestTheFederationAnswersByTheStatusItNames(t *testing.T) {
	const canary = "answer-text-that-must-never-be-kept"
	cases := map[string]struct {
		err     error
		refused bool
	}{
		"the pod is not trusted":       {fmt.Errorf("oauth2/google: status code 403: %s", canary), true},
		"the token is not valid":       {fmt.Errorf("oauth2/google: status code 400: %s", canary), true},
		"the subject token is refused": {fmt.Errorf("oauth2/google/externalaccount: status code 401: %s", canary), true},
		"the federation is failing":    {fmt.Errorf("oauth2/google: status code 503: %s", canary), false},
		"the federation throttles":     {fmt.Errorf("oauth2/google: status code 429: %s", canary), false},
		"a text without a status":      {errors.New("oauth2/google: failed to unmarshal response body from Secure Token Server"), false},
		"another text with a status":   {errors.New("something else: status code 403: " + canary), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, server := newFakeKMS(t)
			root := newTestRoot(t, server, nil, failingToken{tc.err})
			_, err := root.Wrap(context.Background(), ref(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.refused, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, !tc.refused, errors.Is(err, objectroots.ErrUnreachable))
			require.NotContains(t, err.Error(), canary)
		})
	}
}

func TestAKeyFileIsRefused(t *testing.T) {
	for name, raw := range map[string]string{
		"service account": `{"type":"service_account","private_key":"x"}`,
		"user":            `{"type":"authorized_user"}`,
		"unknown":         `{}`,
	} {
		err := checkCredentialType([]byte(raw))
		require.ErrorIs(t, err, objectroots.ErrMisconfigured, name)
		require.NotContains(t, err.Error(), "private_key")
	}
	require.NoError(t, checkCredentialType(nil), "the metadata server has no file")
	require.NoError(t, checkCredentialType([]byte(`{"type":"external_account"}`)), "workload identity federation")
}

func TestAStoredRootKeyIdThatIsNotAKeyVersionIsRefused(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	for _, id := range []string{"", "projects/p/locations/l/keyRings/r/cryptoKeys/k", "../../etc", testKey + "/cryptoKeyVersions/1/../x"} {
		_, err := root.Unwrap(context.Background(), ref(t), objcrypt.WrappedKey{RootKeyID: id, Ciphertext: []byte("x")})
		require.ErrorIs(t, err, objectroots.ErrRefused, id)
	}
	require.Zero(t, f.Calls())
}

func TestAWrappedKeyOfAnOlderKeyOnlyNeedsTheCryptoKey(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, f, staticToken("ya29.test"))
	key := bytes.Repeat([]byte{9}, 32)
	wrapped, err := root.Wrap(context.Background(), ref(t), key)
	require.NoError(t, err)
	f.Rotate()
	opened, err := root.Unwrap(context.Background(), ref(t), wrapped)
	require.NoError(t, err)
	require.Equal(t, key, opened)
}

func TestConfig(t *testing.T) {
	look := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	cfg, err := ConfigFromEnv(look(map[string]string{EnvKey: testKey}))
	require.NoError(t, err)
	require.Equal(t, DefaultEndpoint, cfg.Endpoint.String())
	cfg, err = ConfigFromEnv(look(map[string]string{EnvKey: testKey, EnvEndpoint: "https://cloudkms.europe-west3.rep.googleapis.com/"}))
	require.NoError(t, err)
	require.Equal(t, "https://cloudkms.europe-west3.rep.googleapis.com", cfg.Endpoint.String())
	for name, env := range map[string]map[string]string{
		"none":    {},
		"version": {EnvKey: testKey + "/cryptoKeyVersions/1"},
		"ring":    {EnvKey: "projects/p/locations/l/keyRings/r"},
		"http":    {EnvKey: testKey, EnvEndpoint: "http://cloudkms.googleapis.com"},
		"path":    {EnvKey: testKey, EnvEndpoint: "https://cloudkms.googleapis.com/v1"},
	} {
		_, err := ConfigFromEnv(look(env))
		require.ErrorIs(t, err, ErrInvalidConfig, name)
	}
}

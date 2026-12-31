package awskms

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
)

const testKeyARN = "arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"

// fakeKMS answers the two operations as the AWS KMS API Reference describes
// them: POST / with X-Amz-Target, a SigV4 Authorization header, JSON in and
// out, errors as {"__type": name} with the documented status. The blob is
// AES-GCM under a key of the fake, and the encryption context is its
// additional data, as KMS binds it.
type fakeKMS struct {
	*conformance.Switches
	aead cipher.AEAD

	mu       sync.Mutex
	last     map[string]any // the last request body
	lastAuth string
	failWith string // an error name to answer instead, with status failStatus
	status   int
}

func newFakeKMS(t *testing.T) (*fakeKMS, *httptest.Server) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	block, err := aes.NewCipher(key)
	require.NoError(t, err)
	aead, err := cipher.NewGCM(block)
	require.NoError(t, err)
	f := &fakeKMS{Switches: &conformance.Switches{}, aead: aead}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, server
}

func (f *fakeKMS) answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeKMS) fail(w http.ResponseWriter, status int, name string) {
	f.answer(w, status, map[string]string{"__type": name, "message": "text that must never be kept: " + testKeyARN})
}

func contextBytes(c map[string]any) []byte {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for _, k := range keys {
		b.WriteString(k + "=" + c[k].(string) + ";")
	}
	return b.Bytes()
}

func (f *fakeKMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	down, refuse := f.Enter()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.last, f.lastAuth = body, r.Header.Get("Authorization")
	failWith, status := f.failWith, f.status
	f.mu.Unlock()
	switch {
	case r.Method != http.MethodPost || r.URL.Path != "/" || r.Header.Get("Content-Type") != "application/x-amz-json-1.1":
		f.fail(w, 400, "InvalidRequest")
	case !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKID/") ||
		!strings.Contains(r.Header.Get("Authorization"), "/eu-west-1/kms/aws4_request") ||
		!strings.Contains(r.Header.Get("Authorization"), "x-amz-target") || r.Header.Get("X-Amz-Date") == "":
		f.fail(w, 400, "InvalidSignatureException")
	case down:
		f.fail(w, 500, "KMSInternalException")
	case refuse:
		f.fail(w, 400, "AccessDeniedException")
	case failWith != "":
		f.fail(w, status, failWith)
	case r.Header.Get("X-Amz-Target") == "TrentService.Encrypt":
		f.encrypt(w, body)
	case r.Header.Get("X-Amz-Target") == "TrentService.Decrypt":
		f.decrypt(w, body)
	default:
		f.fail(w, 400, "UnknownOperationException")
	}
}

func (f *fakeKMS) encrypt(w http.ResponseWriter, body map[string]any) {
	plain, err := base64.StdEncoding.DecodeString(body["Plaintext"].(string))
	if err != nil || body["KeyId"] != testKeyARN {
		f.fail(w, 400, "NotFoundException")
		return
	}
	ctx, _ := body["EncryptionContext"].(map[string]any)
	nonce := make([]byte, f.aead.NonceSize())
	_, _ = rand.Read(nonce)
	blob := f.aead.Seal(nonce, nonce, plain, contextBytes(ctx))
	f.answer(w, 200, map[string]string{
		"CiphertextBlob": base64.StdEncoding.EncodeToString(blob), "KeyId": testKeyARN, "EncryptionAlgorithm": "SYMMETRIC_DEFAULT",
	})
}

func (f *fakeKMS) decrypt(w http.ResponseWriter, body map[string]any) {
	blob, err := base64.StdEncoding.DecodeString(body["CiphertextBlob"].(string))
	if id, ok := body["KeyId"].(string); ok && id != testKeyARN {
		f.fail(w, 400, "IncorrectKeyException")
		return
	}
	n := f.aead.NonceSize()
	if err != nil || len(blob) < n {
		f.fail(w, 400, "InvalidCiphertextException")
		return
	}
	ctx, _ := body["EncryptionContext"].(map[string]any)
	plain, err := f.aead.Open(nil, blob[:n], blob[n:], contextBytes(ctx))
	if err != nil {
		f.fail(w, 400, "InvalidCiphertextException")
		return
	}
	f.answer(w, 200, map[string]string{"Plaintext": base64.StdEncoding.EncodeToString(plain), "KeyId": testKeyARN})
}

func workloadCredentials(source string) aws.CredentialsProvider {
	return aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "secret", SessionToken: "token", Source: source}, nil
	})
}

func newTestRoot(t *testing.T, server *httptest.Server, creds aws.CredentialsProvider) *Root {
	t.Helper()
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := objectroots.PinTransport(http.DefaultTransport, endpoint.Host)
	return NewWithClient(Config{KeyID: testKeyARN, Region: "eu-west-1", Endpoint: endpoint}, creds, client,
		objectroots.Policy{Sleep: conformance.NoSleep})
}

// AWS KMS rotates inside one key id, so the fake has no key versions to move.
func TestConformance(t *testing.T) {
	conformance.RunWith(t, conformance.Capabilities{Remote: true, Faults: true}, func(t *testing.T) conformance.Subject {
		f, server := newFakeKMS(t)
		return conformance.Subject{
			Root: newTestRoot(t, server, workloadCredentials("WebIdentityCredentials")), Faults: f, MaxAttempts: objectroots.DefaultAttempts,
		}
	})
}

func projectRef(t *testing.T) objcrypt.KeyRef {
	t.Helper()
	p, err := objectids.ParseProjectID("0f0e0d0c-0b0a-4908-8706-050403020100")
	require.NoError(t, err)
	return objcrypt.KeyRef{Project: p, Version: 3}
}

// The encryption context names the project, the version and the purpose.
func TestTheProjectAndTheVersionAreTheEncryptionContext(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, workloadCredentials("CredentialsEndpointProvider"))
	ref := projectRef(t)
	_, err := root.Wrap(context.Background(), ref, bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"elitea:purpose": objectroots.Purpose, "elitea:project": ref.Project.String(), "elitea:key_version": "3",
	}, f.last["EncryptionContext"])
	require.Equal(t, testKeyARN, f.last["KeyId"])
}

// Unwrap names the key of the row, so a blob that another key made is refused by KMS.
func TestUnwrapNamesTheKeyOfTheRow(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, workloadCredentials("EC2RoleProvider"))
	ref := projectRef(t)
	wrapped, err := root.Wrap(context.Background(), ref, bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Equal(t, testKeyARN, wrapped.RootKeyID)
	_, err = root.Unwrap(context.Background(), ref, wrapped)
	require.NoError(t, err)
	require.Equal(t, testKeyARN, f.last["KeyId"])

	wrapped.RootKeyID = strings.Replace(testKeyARN, "1234abcd", "99999999", 1)
	_, err = root.Unwrap(context.Background(), ref, wrapped)
	var failure *objectroots.Error
	require.ErrorAs(t, err, &failure)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, "IncorrectKeyException", failure.Code)
}

func TestStaticCredentialsAreRefusedBeforeAnyRequest(t *testing.T) {
	for _, source := range []string{"EnvConfigCredentials", "SharedConfigCredentials", "StaticCredentials", "SSOProvider", ""} {
		f, server := newFakeKMS(t)
		root := newTestRoot(t, server, workloadCredentials(source))
		_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
		require.ErrorIs(t, err, objectroots.ErrMisconfigured, source)
		require.ErrorIs(t, err, objectroots.ErrRefused, source)
		require.Zero(t, f.Calls(), "nothing was sent with a static key: %q", source)
	}
}

func TestTheRequestIsSignedForKMS(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, workloadCredentials("WebIdentityCredentials"))
	_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	require.Contains(t, f.lastAuth, "SignedHeaders=")
	require.Contains(t, f.lastAuth, "x-amz-target")
}

// The documented transient errors are tried again, also when KMS says 400 for
// throttling; every other error is final.
func TestTransientErrorsAreRetriedAndTheOthersAreNot(t *testing.T) {
	for name, tc := range map[string]struct {
		status    int
		unreach   bool
		wantCalls int
	}{
		"KMSInternalException":       {500, true, 3},
		"DependencyTimeoutException": {500, true, 3},
		"KeyUnavailableException":    {500, true, 3},
		"ThrottlingException":        {400, true, 3},
		"RequestLimitExceeded":       {400, true, 3},
		"DisabledException":          {400, false, 1},
		"KMSInvalidStateException":   {400, false, 1},
		"NotFoundException":          {400, false, 1},
		"AccessDeniedException":      {400, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f, server := newFakeKMS(t)
			f.failWith, f.status = name, tc.status
			root := newTestRoot(t, server, workloadCredentials("WebIdentityCredentials"))
			_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.unreach, errors.Is(err, objectroots.ErrUnreachable))
			require.Equal(t, !tc.unreach, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, tc.wantCalls, f.Calls())
			// Only the documented name, the status and our words: not the text of the answer.
			require.NotContains(t, err.Error(), "must never be kept")
			require.NotContains(t, err.Error(), testKeyARN)
		})
	}
}

func TestAnAnswerThatNeverComesIsNotReachable(t *testing.T) {
	_, server := newFakeKMS(t)
	root := newTestRoot(t, server, workloadCredentials("WebIdentityCredentials"))
	server.Close()
	_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
}

func TestConfig(t *testing.T) {
	look := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	cfg, err := ConfigFromEnv(look(map[string]string{EnvKeyID: testKeyARN}))
	require.NoError(t, err)
	require.Equal(t, "eu-west-1", cfg.Region)
	require.Equal(t, "https://kms.eu-west-1.amazonaws.com", cfg.Endpoint.String())

	cfg, err = ConfigFromEnv(look(map[string]string{
		EnvKeyID: "arn:aws-cn:kms:cn-north-1:111122223333:alias/elitea", EnvEndpoint: "https://kms-fips.example.test:8443/"}))
	require.NoError(t, err)
	require.Equal(t, "https://kms-fips.example.test:8443", cfg.Endpoint.String())
	cfg, err = ConfigFromEnv(look(map[string]string{EnvKeyID: "arn:aws-cn:kms:cn-north-1:111122223333:alias/elitea"}))
	require.NoError(t, err)
	require.Equal(t, "https://kms.cn-north-1.amazonaws.com.cn", cfg.Endpoint.String())

	for name, env := range map[string]map[string]string{
		"none":       {},
		"a key id":   {EnvKeyID: "1234abcd-12ab-34cd-56ef-1234567890ab"},
		"an alias":   {EnvKeyID: "alias/elitea"},
		"http":       {EnvKeyID: testKeyARN, EnvEndpoint: "http://kms.example.test"},
		"a path":     {EnvKeyID: testKeyARN, EnvEndpoint: "https://kms.example.test/x"},
		"user info":  {EnvKeyID: testKeyARN, EnvEndpoint: "https://a:b@kms.example.test"},
		"a query":    {EnvKeyID: testKeyARN, EnvEndpoint: "https://kms.example.test?x=1"},
		"other cmpt": {EnvKeyID: "arn:aws:s3:::bucket"},
	} {
		_, err := ConfigFromEnv(look(env))
		require.ErrorIs(t, err, ErrInvalidConfig, name)
	}
	require.False(t, Configured(look(nil)))
	require.True(t, Configured(look(map[string]string{EnvEndpoint: "x"})))
}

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
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"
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
	// retryAfter, when set, is sent as a Retry-After header of the error answers.
	retryAfter string
	// html answers 200 with a page of a proxy, in place of the operation.
	html bool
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
	if f.retryAfter != "" {
		w.Header().Set("Retry-After", f.retryAfter)
	}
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
	case f.html:
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Sign in to the network to continue</body></html>"))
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

// workloadCredentials are short-lived, as every workload identity gives them.
func workloadCredentials(source string) aws.CredentialsProvider {
	return aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "secret", SessionToken: "token", Source: source,
			CanExpire: true, Expires: time.Now().Add(time.Hour)}, nil
	})
}

// staticCredentials are a key that never expires, wherever it was read from.
func staticCredentials(source string) aws.CredentialsProvider {
	return aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "AKID", SecretAccessKey: "secret", Source: source}, nil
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

// A key that cannot expire is refused, whatever its source is called; the
// credentials of an assumed role, a web identity and Pod Identity can expire.
func TestKeysThatNeverExpireAreRefusedBeforeAnyRequest(t *testing.T) {
	for _, source := range []string{"EnvConfigCredentials", "SharedConfigCredentials", "StaticCredentials", "ProcessProvider", ""} {
		f, server := newFakeKMS(t)
		root := newTestRoot(t, server, staticCredentials(source))
		_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
		require.ErrorIs(t, err, objectroots.ErrMisconfigured, source)
		require.ErrorIs(t, err, objectroots.ErrRefused, source)
		require.Zero(t, f.Calls(), "nothing was sent with a static key: %q", source)
	}
	for _, source := range []string{"AssumeRoleProvider", "WebIdentityCredentials", "CredentialsEndpointProvider", "EC2RoleProvider", "SomethingNew"} {
		_, server := newFakeKMS(t)
		root := newTestRoot(t, server, workloadCredentials(source))
		_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
		require.NoError(t, err, source)
	}
}

// Who the identity is decides whether to try again. A trust policy that does
// not name the pod is a refusal that no retry changes; an STS that is not there is an outage.
func TestIdentityErrorsAreRefusedOrUnreachableByWhoIsAtFault(t *testing.T) {
	cases := map[string]struct {
		err     error
		refused bool
	}{
		"a client fault of the identity service": {&smithy.GenericAPIError{Code: "AccessDenied", Message: "Not authorized to perform sts:AssumeRoleWithWebIdentity", Fault: smithy.FaultClient}, true},
		"an invalid identity token":              {&smithy.GenericAPIError{Code: "InvalidIdentityToken", Fault: smithy.FaultClient}, true},
		"a fault of the server":                  {&smithy.GenericAPIError{Code: "ServiceUnavailable", Fault: smithy.FaultServer}, false},
		"the identity provider was not reached":  {&smithy.GenericAPIError{Code: "IDPCommunicationError", Fault: smithy.FaultClient}, false},
		"the identity service throttles":         {&smithy.GenericAPIError{Code: "Throttling", Fault: smithy.FaultClient}, false},
		"the identity service limits the rate":   {&smithy.GenericAPIError{Code: "ThrottlingException", Fault: smithy.FaultClient}, false},
		"the request limit of the identity":      {&smithy.GenericAPIError{Code: "RequestLimitExceeded", Fault: smithy.FaultClient}, false},
		"a network error":                        {errors.New("dial tcp 10.0.0.1:443: i/o timeout"), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, server := newFakeKMS(t)
			calls := 0
			root := newTestRoot(t, server, aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				calls++
				return aws.Credentials{}, tc.err
			}))
			_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
			require.Equal(t, tc.refused, errors.Is(err, objectroots.ErrRefused))
			require.Equal(t, !tc.refused, errors.Is(err, objectroots.ErrUnreachable))
			require.Zero(t, f.Calls())
			if tc.refused {
				require.Equal(t, 1, calls, "a refusal is not tried again")
			} else {
				require.Equal(t, objectroots.DefaultAttempts, calls)
			}
			require.NotContains(t, err.Error(), "10.0.0.1")
			require.NotContains(t, err.Error(), "sts:AssumeRole")
		})
	}
}

// InvalidCiphertextException and IncorrectKeyException are about the one
// wrapped key: a move between roots counts the row and goes on.
func TestTheErrorsAboutOneWrappedKeyAreRowRefusals(t *testing.T) {
	f, server := newFakeKMS(t)
	root := newTestRoot(t, server, workloadCredentials("WebIdentityCredentials"))
	wrapped, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)

	other := objcrypt.KeyRef{Project: projectRef(t).Project, Version: 9}
	_, err = root.Unwrap(context.Background(), other, wrapped) // the encryption context differs
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
	require.ErrorIs(t, err, objectroots.ErrRefused)

	wrapped.RootKeyID = strings.Replace(testKeyARN, "1234abcd", "99999999", 1)
	_, err = root.Unwrap(context.Background(), projectRef(t), wrapped)
	require.ErrorIs(t, err, objectroots.ErrRowRefused)

	// AccessDenied and a disabled key are about the root, for every row.
	for _, name := range []string{"AccessDeniedException", "DisabledException", "KMSInvalidStateException"} {
		f.failWith, f.status = name, 400
		_, err = root.Unwrap(context.Background(), projectRef(t), wrapped)
		require.ErrorIs(t, err, objectroots.ErrRefused, name)
		require.NotErrorIs(t, err, objectroots.ErrRowRefused, name)
	}
}

func TestAThrottleWithRetryAfterIsWaitedForWithinTheBound(t *testing.T) {
	f, server := newFakeKMS(t)
	f.failWith, f.status, f.retryAfter = "ThrottlingException", 400, "2"
	endpoint, _ := url.Parse(server.URL)
	var waits []time.Duration
	root := NewWithClient(Config{KeyID: testKeyARN, Region: "eu-west-1", Endpoint: endpoint}, workloadCredentials("WebIdentityCredentials"),
		objectroots.PinTransport(http.DefaultTransport, endpoint.Host),
		objectroots.Policy{Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }})
	_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, waits)

	f.retryAfter, waits = "600", nil
	before := f.Calls()
	_, err = root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, before+1, f.Calls(), "a pause that is longer than the bound is not waited for")
	require.Empty(t, waits)
}

func TestAPageOfAProxyIsTriedOnceMoreAndThenNotUnderstood(t *testing.T) {
	f, server := newFakeKMS(t)
	f.html = true
	root := newTestRoot(t, server, workloadCredentials("WebIdentityCredentials"))
	_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrNotUnderstood)
	require.Equal(t, 2, f.Calls())
	require.NotContains(t, err.Error(), "Sign in")
}

func TestAnOutageIsMarkedDownForAShortTime(t *testing.T) {
	f, server := newFakeKMS(t)
	endpoint, _ := url.Parse(server.URL)
	root := NewWithClient(Config{KeyID: testKeyARN, Region: "eu-west-1", Endpoint: endpoint}, workloadCredentials("WebIdentityCredentials"),
		objectroots.PinTransport(http.DefaultTransport, endpoint.Host),
		objectroots.Policy{Sleep: conformance.NoSleep, Breaker: objectroots.NewBreaker()})
	f.Down(true)
	for range 2 {
		_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
		require.ErrorIs(t, err, objectroots.ErrUnreachable)
	}
	calls := f.Calls()
	_, err := root.Wrap(context.Background(), projectRef(t), bytes.Repeat([]byte{7}, 32))
	require.ErrorIs(t, err, objectroots.ErrDown)
	require.Equal(t, calls, f.Calls(), "no request while it is marked down")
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
		"ThrottledException":         {400, true, 3},
		"IDPCommunicationError":      {400, true, 3},
		"TooManyRequestsException":   {400, true, 3},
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

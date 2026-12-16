package workloadidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// federation_test.go — the exchanges against fake STS, Entra, IMDS, Pod
// Identity and Google STS servers (issue #3887). Each test asserts the
// request the target receives, the credential the gateway builds, and that
// no token, key or response body reaches an error or a log line.

const (
	rowRole      = "arn:aws:iam::000000000000:role/elitea-bedrock"
	irsaRole     = "arn:aws:iam::000000000000:role/elitea-gateway"
	testTenant   = "00000000-0000-0000-0000-00000000000a"
	testClient   = "00000000-0000-0000-0000-00000000000b"
	wifProvider  = "projects/000000/locations/global/workloadIdentityPools/elitea-pool/providers/elitea-k8s"
	impersonated = "vertex-caller@example-project.iam.gserviceaccount.com"
	// The secret values a leak check looks for.
	sourceToken  = "SOURCE-OIDC-TOKEN-a1b2c3"
	stsSecret    = "STS-SECRET-KEY-d4e5f6"
	stsSession   = "STS-SESSION-TOKEN-g7h8"
	accessSecret = "ACCESS-TOKEN-i9j0"
	errorBody    = "SECRET-IN-ERROR-BODY"
)

// recorder is one fake endpoint: it records every request and answers with
// the next scripted reply.
type recorder struct {
	mu       sync.Mutex
	requests []recorded
	reply    func(n int, r recorded) (int, string)
}

type recorded struct {
	method, path, query string
	header              http.Header
	form                url.Values
	body                string
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	got := recorded{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: string(raw)}
	got.form, _ = url.ParseQuery(string(raw))
	rec.mu.Lock()
	rec.requests = append(rec.requests, got)
	n := len(rec.requests)
	rec.mu.Unlock()
	status, body := rec.reply(n, got)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (rec *recorder) calls() []recorded {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]recorded(nil), rec.requests...)
}

func stsXML(action, akid string, expiry time.Time) string {
	return fmt.Sprintf(`<%[1]sResponse><%[1]sResult><Credentials><AccessKeyId>%[2]s</AccessKeyId>`+
		`<SecretAccessKey>%[3]s</SecretAccessKey><SessionToken>%[4]s</SessionToken>`+
		`<Expiration>%[5]s</Expiration></Credentials></%[1]sResult></%[1]sResponse>`,
		action, akid, stsSecret, stsSession, expiry.UTC().Format(time.RFC3339))
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type harness struct {
	fed    *Federation
	server *httptest.Server
	clock  *clock
	logs   *bytes.Buffer
	dir    string
	sts    *recorder
	entra  *recorder
	imds   *recorder
	pod    *recorder
	gsts   *recorder
	iam    *recorder
	denied atomic.Value // string: a substring of a URL the allowlist refuses
}

// newHarness builds a federation for source whose every endpoint is a path on
// one fake server.
func newHarness(t *testing.T, source SourceConfig) *harness {
	t.Helper()
	h := &harness{clock: &clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}, logs: &bytes.Buffer{}, dir: t.TempDir()}
	h.denied.Store("")
	h.sts = &recorder{reply: func(int, recorded) (int, string) { return 500, "" }}
	h.entra, h.imds, h.pod, h.gsts, h.iam = &recorder{}, &recorder{}, &recorder{}, &recorder{}, &recorder{}
	mux := http.NewServeMux()
	mux.Handle("/sts/", h.sts)
	mux.Handle("/entra/", h.entra)
	mux.Handle("/imds", h.imds)
	mux.Handle("/pod", h.pod)
	mux.Handle("/gsts", h.gsts)
	mux.Handle("/iam/", h.iam)
	h.server = httptest.NewServer(mux)
	t.Cleanup(h.server.Close)
	base := h.server.URL
	if source.Kind == SourceKubernetes && source.TokenDir == "" {
		source.TokenDir = h.dir
	}
	if source.Kind == SourceAWSPodIdentity {
		source.PodIdentityURI = base + "/pod"
	}
	h.fed = NewFederation(FederationConfig{
		Source: source,
		Endpoints: &Endpoints{
			AWSSTS:          func(region string) string { return base + "/sts/" + region },
			EntraToken:      func(tenant string) string { return base + "/entra/" + tenant },
			AzureIMDS:       base + "/imds",
			GoogleSTS:       base + "/gsts",
			IAMCredentials:  func(sa string) string { return base + "/iam/" + sa },
			PodIdentityHTTP: true,
		},
		HTTPClient: h.server.Client(),
		Now:        h.clock.now,
		Logger:     slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	h.fed.BindEgress(func(raw string) bool {
		d := h.denied.Load().(string)
		return d == "" || !strings.Contains(raw, d)
	})
	return h
}

func (h *harness) writeToken(t *testing.T, name, value string) string {
	t.Helper()
	p := filepath.Join(h.dir, name)
	if err := os.WriteFile(p, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// assertNoLeak fails when a secret value reached the error or the logs.
func (h *harness) assertNoLeak(t *testing.T, err error) {
	t.Helper()
	for _, secret := range []string{sourceToken, stsSecret, stsSession, accessSecret, errorBody} {
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("error %q carries a secret", err)
		}
		if strings.Contains(h.logs.String(), secret) {
			t.Errorf("logs carry a secret: %s", h.logs.String())
		}
	}
}

func TestBedrockKubernetesExchangeShapeCacheAndRefresh(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "aws", sourceToken)
	h.sts.reply = func(n int, _ recorded) (int, string) {
		return 200, stsXML("AssumeRoleWithWebIdentity", fmt.Sprintf("ASIA%d", n), h.clock.now().Add(time.Hour))
	}
	req := BedrockRequest{CacheKey: "1/shared:7", RoleARN: rowRole, Region: "eu-central-1"}
	ctx := context.Background()

	creds, err := h.fed.Bedrock(ctx, req)
	if err != nil {
		t.Fatalf("Bedrock: %v", err)
	}
	if creds.AccessKeyID != "ASIA1" || creds.SecretAccessKey != stsSecret || creds.SessionToken != stsSession {
		t.Fatalf("creds = %+v", creds)
	}
	calls := h.sts.calls()
	if len(calls) != 1 {
		t.Fatalf("STS calls = %d, want 1", len(calls))
	}
	got := calls[0]
	if got.method != http.MethodPost || got.path != "/sts/eu-central-1" {
		t.Errorf("request = %s %s, want POST to the regional STS host", got.method, got.path)
	}
	want := map[string]string{
		"Action": "AssumeRoleWithWebIdentity", "Version": "2011-06-15", "RoleArn": rowRole,
		"RoleSessionName": DefaultSessionName, "DurationSeconds": "3600", "WebIdentityToken": sourceToken,
	}
	for k, v := range want {
		if got.form.Get(k) != v {
			t.Errorf("form %s = %q, want %q", k, got.form.Get(k), v)
		}
	}
	if got.header.Get("Authorization") != "" {
		t.Error("AssumeRoleWithWebIdentity must be unsigned")
	}

	// Cached: a second call 50 minutes later (10 minutes before expiry) does
	// not exchange again.
	h.clock.add(50 * time.Minute)
	if _, err := h.fed.Bedrock(ctx, req); err != nil || len(h.sts.calls()) != 1 {
		t.Fatalf("cached call: err=%v calls=%d, want 1", err, len(h.sts.calls()))
	}
	// Inside the 5-minute refresh window the token file is read again (the
	// kubelet rotated it) and the exchange runs again.
	h.writeToken(t, "aws", sourceToken+"-rotated")
	h.clock.add(6 * time.Minute)
	creds, err = h.fed.Bedrock(ctx, req)
	if err != nil || creds.AccessKeyID != "ASIA2" {
		t.Fatalf("refresh: creds=%+v err=%v, want the second exchange", creds, err)
	}
	if tok := h.sts.calls()[1].form.Get("WebIdentityToken"); tok != sourceToken+"-rotated" {
		t.Errorf("refresh used %q, want the rotated file content", tok)
	}
	// An edited row (another role) is never served the old row's credentials.
	req.RoleARN = "arn:aws:iam::000000000000:role/other"
	if _, err := h.fed.Bedrock(ctx, req); err != nil || len(h.sts.calls()) != 3 {
		t.Fatalf("edited row: err=%v calls=%d, want a new exchange", err, len(h.sts.calls()))
	}
	h.assertNoLeak(t, nil)
}

func TestBedrockRefusalIsNamedNotCachedAndLeaksNothing(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "aws", sourceToken)
	fail := atomic.Bool{}
	fail.Store(true)
	h.sts.reply = func(int, recorded) (int, string) {
		if fail.Load() {
			return 403, `<ErrorResponse><Error><Type>Sender</Type><Code>InvalidIdentityToken</Code>` +
				`<Message>` + errorBody + ` ` + sourceToken + `</Message></Error></ErrorResponse>`
		}
		return 200, stsXML("AssumeRoleWithWebIdentity", "ASIA", h.clock.now().Add(time.Hour))
	}
	req := BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"}
	_, err := h.fed.Bedrock(context.Background(), req)
	if !errors.Is(err, ErrExchange) {
		t.Fatalf("err = %v, want ErrExchange", err)
	}
	if !strings.Contains(h.logs.String(), "code=InvalidIdentityToken") || !strings.Contains(h.logs.String(), "status=403") {
		t.Errorf("the log line must name the status and the target's code: %s", h.logs.String())
	}
	h.assertNoLeak(t, err)
	// Not cached: the next call exchanges again and succeeds.
	fail.Store(false)
	if _, err := h.fed.Bedrock(context.Background(), req); err != nil {
		t.Fatalf("retry after a refusal: %v", err)
	}
}

func TestBedrockIncompleteAnswerIsRefused(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "aws", sourceToken)
	h.sts.reply = func(int, recorded) (int, string) {
		// No SessionToken: a credential bifrost would complete from the pod's
		// ambient chain (issue #454).
		return 200, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>` +
			`<AccessKeyId>ASIA</AccessKeyId><SecretAccessKey>` + stsSecret + `</SecretAccessKey>` +
			`<Expiration>2026-12-15T13:00:00Z</Expiration></Credentials></AssumeRoleWithWebIdentityResult>` +
			`</AssumeRoleWithWebIdentityResponse>`
	}
	_, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"})
	if !errors.Is(err, ErrExchange) {
		t.Fatalf("err = %v, want ErrExchange for an incomplete answer", err)
	}
	h.assertNoLeak(t, err)
}

func TestBedrockEgressRefusalContactsNothing(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "aws", sourceToken)
	h.denied.Store("/sts/")
	_, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"})
	if !errors.Is(err, ErrEgress) || len(h.sts.calls()) != 0 {
		t.Fatalf("err=%v calls=%d, want ErrEgress and no STS call", err, len(h.sts.calls()))
	}
	// An unbound gate is not an open one.
	h.fed.BindEgress(nil)
	if _, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"}); !errors.Is(err, ErrEgress) {
		t.Fatalf("unbound gate: err = %v, want ErrEgress", err)
	}
}

func TestBedrockMissingTokenFileIsTokenUnavailable(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	_, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"})
	if !errors.Is(err, ErrSourceToken) || len(h.sts.calls()) != 0 {
		t.Fatalf("err=%v calls=%d, want ErrSourceToken", err, len(h.sts.calls()))
	}
}

func TestBedrockConcurrentCallersShareOneExchange(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "aws", sourceToken)
	release := make(chan struct{})
	h.sts.reply = func(int, recorded) (int, string) {
		<-release
		return 200, stsXML("AssumeRoleWithWebIdentity", "ASIA", h.clock.now().Add(time.Hour))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"})
			errs <- err
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := len(h.sts.calls()); n != 1 {
		t.Errorf("STS calls = %d, want 1 for 8 concurrent callers", n)
	}
}

func TestBedrockIRSAChainsIntoTheProviderRole(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceAWSIRSA, AWSRoleARN: irsaRole})
	h.fed.source.AWSWebIdentityTokenFile = h.writeToken(t, "irsa", sourceToken)
	h.sts.reply = func(n int, r recorded) (int, string) {
		action := r.form.Get("Action")
		return 200, stsXML(action, "ASIA"+action, h.clock.now().Add(time.Hour))
	}
	creds, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	calls := h.sts.calls()
	if len(calls) != 2 || calls[0].form.Get("RoleArn") != irsaRole || calls[0].form.Get("WebIdentityToken") != sourceToken {
		t.Fatalf("first call must assume the IRSA role with the web identity token: %+v", calls)
	}
	second := calls[1]
	if second.form.Get("Action") != "AssumeRole" || second.form.Get("RoleArn") != rowRole ||
		second.form.Get("WebIdentityToken") != "" {
		t.Fatalf("second call = %v, want sts:AssumeRole into the provider role", second.form)
	}
	auth := second.header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=ASIAAssumeRoleWithWebIdentity/") ||
		!strings.Contains(auth, "/us-west-2/sts/aws4_request") {
		t.Errorf("AssumeRole Authorization = %q, want SigV4 with the IRSA session", auth)
	}
	if second.header.Get("X-Amz-Security-Token") != stsSession {
		t.Error("AssumeRole must carry the IRSA session token")
	}
	if creds.AccessKeyID != "ASIAAssumeRole" {
		t.Errorf("creds = %+v, want the chained role's", creds)
	}

	// The IRSA role itself (or no role) is served directly.
	for _, role := range []string{irsaRole, ""} {
		h.sts.requests = nil
		if _, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k2" + role, RoleARN: role, Region: "us-west-2"}); err != nil {
			t.Fatal(err)
		}
		if n := len(h.sts.calls()); n != 1 {
			t.Errorf("role %q: STS calls = %d, want 1 (no chaining)", role, n)
		}
	}
	h.assertNoLeak(t, nil)
}

func TestBedrockPodIdentityReadsTheAgentAndChains(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceAWSPodIdentity})
	h.fed.source.PodIdentityTokenFile = h.writeToken(t, "pod", sourceToken)
	h.pod.reply = func(int, recorded) (int, string) {
		body, _ := json.Marshal(map[string]string{
			"AccessKeyId": "ASIAPOD", "SecretAccessKey": stsSecret, "Token": stsSession,
			"Expiration": h.clock.now().Add(6 * time.Hour).Format(time.RFC3339),
		})
		return 200, string(body)
	}
	h.sts.reply = func(int, recorded) (int, string) {
		return 200, stsXML("AssumeRole", "ASIAROLE", h.clock.now().Add(time.Hour))
	}
	// No role: the agent's credentials.
	creds, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "a", Region: "us-east-1"})
	if err != nil || creds.AccessKeyID != "ASIAPOD" {
		t.Fatalf("creds=%+v err=%v", creds, err)
	}
	if got := h.pod.calls()[0].header.Get("Authorization"); got != sourceToken {
		t.Errorf("agent Authorization = %q, want the token file content", got)
	}
	if len(h.sts.calls()) != 0 {
		t.Error("no role must not call STS")
	}
	// A role: chained.
	creds, err = h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "b", RoleARN: rowRole, Region: "us-east-1"})
	if err != nil || creds.AccessKeyID != "ASIAROLE" {
		t.Fatalf("creds=%+v err=%v", creds, err)
	}
	if !strings.Contains(h.sts.calls()[0].header.Get("Authorization"), "Credential=ASIAPOD/") {
		t.Error("AssumeRole must be signed with the agent's credentials")
	}
	h.assertNoLeak(t, nil)
}

func TestPodIdentityURIMustBeTheAgent(t *testing.T) {
	for _, ok := range []string{"http://169.254.170.23/v1/credentials", "http://[fd00:ec2::23]/v1/credentials", "http://169.254.170.23:80/x"} {
		if err := checkPodIdentityURI(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://169.254.169.254/latest", "https://169.254.170.23/v1", "http://169.254.170.23:8080/v1",
		"http://agent.example.com/v1", "http://user:pw@169.254.170.23/v1", "http://127.0.0.1/v1", "",
	} {
		if err := checkPodIdentityURI(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// The runtime path re-checks even a SourceConfig built another way.
	f := NewFederation(FederationConfig{Source: SourceConfig{
		Kind: SourceAWSPodIdentity, PodIdentityURI: "http://attacker.example.com/", PodIdentityTokenFile: "/nonexistent",
	}})
	f.BindEgress(func(string) bool { return true })
	if _, err := f.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", Region: "us-east-1"}); !errors.Is(err, ErrSourceToken) {
		t.Errorf("err = %v, want ErrSourceToken for a non-agent URI", err)
	}
}

func TestEntraFederatedAssertion(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "azure", sourceToken)
	h.entra.reply = func(int, recorded) (int, string) {
		return 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"` + accessSecret + `"}`
	}
	tok, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k", TenantID: testTenant, ClientID: testClient})
	if err != nil || tok != accessSecret {
		t.Fatalf("token=%q err=%v", tok, err)
	}
	got := h.entra.calls()[0]
	if got.path != "/entra/"+testTenant {
		t.Errorf("path = %s, want the tenant's token endpoint", got.path)
	}
	want := map[string]string{
		"grant_type": "client_credentials", "client_id": testClient, "scope": AzureCognitiveServicesScope,
		"client_assertion_type": "urn:ietf:params:oauth:client-assertion-type:jwt-bearer", "client_assertion": sourceToken,
	}
	for k, v := range want {
		if got.form.Get(k) != v {
			t.Errorf("form %s = %q, want %q", k, got.form.Get(k), v)
		}
	}
	if _, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k", TenantID: testTenant, ClientID: testClient}); err != nil || len(h.entra.calls()) != 1 {
		t.Fatalf("second call must be cached: err=%v calls=%d", err, len(h.entra.calls()))
	}
	h.assertNoLeak(t, nil)
}

func TestEntraRefusalLogsTheCodeOnly(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "azure", sourceToken)
	h.entra.reply = func(int, recorded) (int, string) {
		return 400, `{"error":"invalid_client","error_description":"` + errorBody + `","error_codes":[700213]}`
	}
	_, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k", TenantID: testTenant, ClientID: testClient})
	if !errors.Is(err, ErrExchange) {
		t.Fatalf("err = %v, want ErrExchange", err)
	}
	if !strings.Contains(h.logs.String(), "invalid_client:AADSTS700213") {
		t.Errorf("log line must carry the Entra code: %s", h.logs.String())
	}
	h.assertNoLeak(t, err)
}

func TestEntraNeedsTenantAndClientOffAKS(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	for _, r := range []AzureRequest{{TenantID: testTenant}, {ClientID: testClient}, {TenantID: "not-a-guid", ClientID: testClient}} {
		if _, err := h.fed.AzureToken(context.Background(), r); !errors.Is(err, ErrInvalidField) {
			t.Errorf("%+v: err = %v, want ErrInvalidField", r, err)
		}
	}
	if len(h.entra.calls()) != 0 {
		t.Error("a refused request contacted Entra")
	}
}

func TestAzureWorkloadIdentityDefaultsToTheWebhookIdentity(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceAzureWorkloadIdentity, AzureTenantID: testTenant, AzureClientID: testClient})
	h.fed.source.AzureFederatedTokenFile = h.writeToken(t, "aks", sourceToken)
	h.entra.reply = func(int, recorded) (int, string) {
		return 200, `{"expires_in":"3599","access_token":"` + accessSecret + `"}`
	}
	if _, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k"}); err != nil {
		t.Fatal(err)
	}
	got := h.entra.calls()[0]
	if got.path != "/entra/"+testTenant || got.form.Get("client_id") != testClient || got.form.Get("client_assertion") != sourceToken {
		t.Errorf("request = %s %v, want the webhook's tenant, client and token", got.path, got.form)
	}
}

func TestAzureManagedIdentityIMDS(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceAzureManagedIdentity, ManagedIdentityClientID: testClient})
	expiresOn := h.clock.now().Add(time.Hour).Unix()
	h.imds.reply = func(int, recorded) (int, string) {
		return 200, fmt.Sprintf(`{"access_token":"%s","expires_on":"%d","resource":"x"}`, accessSecret, expiresOn)
	}
	tok, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k"})
	if err != nil || tok != accessSecret {
		t.Fatalf("token=%q err=%v", tok, err)
	}
	got := h.imds.calls()[0]
	q, _ := url.ParseQuery(got.query)
	if got.method != http.MethodGet || got.header.Get("Metadata") != "true" ||
		q.Get("resource") != "https://cognitiveservices.azure.com" || q.Get("client_id") != testClient || q.Get("api-version") == "" {
		t.Errorf("IMDS request = %s %s %v", got.method, got.query, got.header)
	}
	// The row's client id wins over the chart's.
	other := "00000000-0000-0000-0000-00000000000c"
	if _, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k", ClientID: other}); err != nil {
		t.Fatal(err)
	}
	if q, _ := url.ParseQuery(h.imds.calls()[1].query); q.Get("client_id") != other {
		t.Errorf("client_id = %q, want the row's", q.Get("client_id"))
	}
}

func TestGoogleSTSAndImpersonation(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "gcp", sourceToken)
	h.gsts.reply = func(int, recorded) (int, string) {
		return 200, `{"access_token":"FEDERATED-TOKEN","issued_token_type":"x","token_type":"Bearer","expires_in":3600}`
	}
	h.iam.reply = func(int, recorded) (int, string) {
		return 200, `{"accessToken":"` + accessSecret + `","expireTime":"` + h.clock.now().Add(time.Hour).Format(time.RFC3339) + `"}`
	}
	tok, err := h.fed.VertexToken(context.Background(), VertexRequest{CacheKey: "k", Provider: "//iam.googleapis.com/" + wifProvider, ServiceAccount: impersonated})
	if err != nil || tok != accessSecret {
		t.Fatalf("token=%q err=%v", tok, err)
	}
	sts := h.gsts.calls()[0]
	want := map[string]string{
		"grant_type": googleTokenExchangeGrant, "audience": "//iam.googleapis.com/" + wifProvider,
		"scope": VertexScope, "requested_token_type": googleAccessTokenType,
		"subject_token_type": googleJWTTokenType, "subject_token": sourceToken,
	}
	for k, v := range want {
		if sts.form.Get(k) != v {
			t.Errorf("STS form %s = %q, want %q", k, sts.form.Get(k), v)
		}
	}
	iam := h.iam.calls()[0]
	if iam.path != "/iam/"+impersonated || iam.header.Get("Authorization") != "Bearer FEDERATED-TOKEN" ||
		!strings.Contains(iam.body, VertexScope) {
		t.Errorf("impersonation request = %s %v %s", iam.path, iam.header, iam.body)
	}

	// Without a service account the federated token itself is served.
	tok, err = h.fed.VertexToken(context.Background(), VertexRequest{CacheKey: "k2", Provider: wifProvider})
	if err != nil || tok != "FEDERATED-TOKEN" || len(h.iam.calls()) != 1 {
		t.Fatalf("token=%q err=%v iam=%d", tok, err, len(h.iam.calls()))
	}
	h.assertNoLeak(t, nil)
}

func TestGoogleEgressCheckedForBothHostsFirst(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "gcp", sourceToken)
	h.denied.Store("/iam/")
	_, err := h.fed.VertexToken(context.Background(), VertexRequest{CacheKey: "k", Provider: wifProvider, ServiceAccount: impersonated})
	if !errors.Is(err, ErrEgress) || len(h.gsts.calls()) != 0 {
		t.Fatalf("err=%v sts calls=%d, want ErrEgress before any exchange", err, len(h.gsts.calls()))
	}
}

func TestGoogleRefusal(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	h.writeToken(t, "gcp", sourceToken)
	h.gsts.reply = func(int, recorded) (int, string) {
		return 400, `{"error":"invalid_grant","error_description":"` + errorBody + `"}`
	}
	_, err := h.fed.VertexToken(context.Background(), VertexRequest{CacheKey: "k", Provider: wifProvider})
	if !errors.Is(err, ErrExchange) || !strings.Contains(h.logs.String(), "code=invalid_grant") {
		t.Fatalf("err=%v logs=%s", err, h.logs.String())
	}
	h.assertNoLeak(t, err)
}

func TestGCPSourceMintsGoogleIDTokensPerTarget(t *testing.T) {
	ids := &recordingIDs{}
	h := newHarness(t, SourceConfig{Kind: SourceGCP, AWSAudience: DefaultAWSAudience, AzureAudience: DefaultAzureAudience})
	h.fed.ids = ids
	h.sts.reply = func(int, recorded) (int, string) {
		return 200, stsXML("AssumeRoleWithWebIdentity", "ASIA", h.clock.now().Add(time.Hour))
	}
	h.entra.reply = func(int, recorded) (int, string) {
		return 200, `{"expires_in":3599,"access_token":"` + accessSecret + `"}`
	}
	if _, err := h.fed.Bedrock(context.Background(), BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fed.AzureToken(context.Background(), AzureRequest{CacheKey: "k", TenantID: testTenant, ClientID: testClient}); err != nil {
		t.Fatal(err)
	}
	if got := ids.asked(); len(got) != 2 || got[0] != DefaultAWSAudience || got[1] != DefaultAzureAudience {
		t.Errorf("ID token audiences = %v", got)
	}
	if h.sts.calls()[0].form.Get("WebIdentityToken") != "google-id-token" {
		t.Error("STS must receive the Google ID token")
	}
	// The gcp source has no federation for Vertex: it uses the pod identity.
	if err := h.fed.CheckVertex(VertexRequest{Provider: wifProvider}); !errors.Is(err, ErrSourceUnsupported) {
		t.Errorf("gcp + WIF provider: err = %v, want ErrSourceUnsupported", err)
	}
	if !h.fed.VertexUsesPodIdentity() || !h.fed.DialSupported() {
		t.Error("the gcp source serves vertex_ai and ai_dial through the pod's Google identity")
	}
}

type recordingIDs struct {
	mu  sync.Mutex
	aud []string
}

func (r *recordingIDs) IDToken(_ context.Context, aud string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aud = append(r.aud, aud)
	return "google-id-token", nil
}
func (r *recordingIDs) AccessToken(context.Context) (string, error) { return "", errors.New("unused") }
func (r *recordingIDs) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.aud...)
}

func TestSourceTargetMatrix(t *testing.T) {
	cases := map[SourceKind][3]bool{ // aws, azure, gcp
		SourceGCP:                   {true, true, true},
		SourceKubernetes:            {true, true, true},
		SourceAWSIRSA:               {true, false, false},
		SourceAWSPodIdentity:        {true, false, false},
		SourceAzureWorkloadIdentity: {false, true, false},
		SourceAzureManagedIdentity:  {false, true, false},
	}
	for kind, want := range cases {
		f := NewFederation(FederationConfig{Source: SourceConfig{Kind: kind, AzureTenantID: testTenant, AzureClientID: testClient}})
		got := [3]bool{
			!errors.Is(f.CheckBedrock(BedrockRequest{RoleARN: rowRole, Region: "us-east-1"}), ErrSourceUnsupported),
			!errors.Is(f.CheckAzure(AzureRequest{TenantID: testTenant, ClientID: testClient}), ErrSourceUnsupported),
			!errors.Is(f.CheckVertex(VertexRequest{Provider: wifProvider}), ErrSourceUnsupported) || kind == SourceGCP,
		}
		if got != want {
			t.Errorf("%s: supports %v, want %v", kind, got, want)
		}
		if f.DialSupported() != (kind == SourceGCP) {
			t.Errorf("%s: DialSupported = %v", kind, f.DialSupported())
		}
	}
}

func TestFieldValidationGuardsTheURLs(t *testing.T) {
	f := NewFederation(FederationConfig{Source: SourceConfig{Kind: SourceKubernetes}})
	bad := []BedrockRequest{
		{RoleARN: rowRole, Region: "us-east-1.evil.example.com/"},
		{RoleARN: rowRole, Region: "cn-north-1"},
		{RoleARN: "arn:aws:iam::0000:role/x", Region: "us-east-1"},
		{RoleARN: rowRole, Region: "us-east-1", SessionName: "bad name"},
		{Region: "us-east-1"}, // no role on a non-EKS source
	}
	for _, r := range bad {
		if err := f.CheckBedrock(r); !errors.Is(err, ErrInvalidField) {
			t.Errorf("%+v accepted (%v)", r, err)
		}
	}
	if err := f.CheckAzure(AzureRequest{TenantID: "../common", ClientID: testClient}); !errors.Is(err, ErrInvalidField) {
		t.Error("a tenant path segment was accepted")
	}
	for _, r := range []VertexRequest{{Provider: "projects/x/../y"}, {Provider: wifProvider, ServiceAccount: "a@evil.example.com"}, {}} {
		if err := f.CheckVertex(r); !errors.Is(err, ErrInvalidField) {
			t.Errorf("%+v accepted (%v)", r, err)
		}
	}
	if err := f.CheckBedrock(BedrockRequest{RoleARN: "arn:aws-us-gov:iam::000000000000:role/r", Region: "us-gov-west-1"}); err != nil {
		t.Errorf("GovCloud refused: %v", err)
	}
}

func TestSourceConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, err := SourceConfigFromEnv(env(nil)); err != nil || c.Kind != SourceGCP || c.AWSAudience != DefaultAWSAudience {
		t.Fatalf("default = %+v, %v", c, err)
	}
	refused := []map[string]string{
		{EnvSource: "ambient"},
		{EnvSource: "aws-irsa"},
		{EnvSource: "aws-irsa", EnvAWSRoleARN: "not-an-arn", EnvAWSWebIdentityTokenFile: "/t"},
		{EnvSource: "aws-pod-identity", EnvAWSContainerURI: "http://evil.example.com/", EnvAWSContainerTokenFile: "/t"},
		{EnvSource: "azure-workload-identity"},
		{EnvSource: "azure-managed-identity", EnvManagedIdentityClientID: "x"},
		{EnvSource: "kubernetes", EnvTokenDir: "relative"},
	}
	for _, m := range refused {
		if _, err := SourceConfigFromEnv(env(m)); err == nil {
			t.Errorf("%v accepted", m)
		}
	}
	c, err := SourceConfigFromEnv(env(map[string]string{
		EnvSource: "aws-pod-identity", EnvAWSContainerURI: "http://169.254.170.23/v1/credentials", EnvAWSContainerTokenFile: "/t",
	}))
	if err != nil || c.PodIdentityURI == "" {
		t.Fatalf("pod identity = %+v, %v", c, err)
	}
	if c, _ := SourceConfigFromEnv(env(map[string]string{EnvSource: "kubernetes"})); c.TokenDir != DefaultTokenDir {
		t.Errorf("kubernetes token dir = %q", c.TokenDir)
	}
}

func TestVertexExternalAccountIsExplicit(t *testing.T) {
	f := NewFederation(FederationConfig{Source: SourceConfig{Kind: SourceKubernetes, TokenDir: "/var/run/x"}})
	var asked []string
	f.BindEgress(func(u string) bool { asked = append(asked, u); return true })
	raw, err := f.VertexExternalAccount(context.Background(), VertexRequest{Provider: wifProvider, ServiceAccount: impersonated})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	src, _ := doc["credential_source"].(map[string]any)
	if doc["type"] != "external_account" || doc["audience"] != "//iam.googleapis.com/"+wifProvider ||
		doc["token_url"] != "https://sts.googleapis.com/v1/token" || src["file"] != "/var/run/x/gcp" ||
		!strings.HasSuffix(fmt.Sprint(doc["service_account_impersonation_url"]), impersonated+":generateAccessToken") {
		t.Errorf("external account = %s", raw)
	}
	// Both URLs handed to bifrost passed the egress allowlist on this build.
	if len(asked) != 2 || asked[0] != doc["token_url"] || asked[1] != doc["service_account_impersonation_url"] {
		t.Errorf("egress checked %v, want the token_url and the impersonation URL", asked)
	}
	g := NewFederation(FederationConfig{Source: SourceConfig{Kind: SourceGCP}})
	if _, err := g.VertexExternalAccount(context.Background(), VertexRequest{}); !errors.Is(err, ErrSourceUnsupported) {
		t.Errorf("gcp source: err = %v, want ErrSourceUnsupported", err)
	}
}

// TestVertexExternalAccountRefusedOffTheAllowlist: bifrost refreshes from
// the document with its own client, so the document is not built when its
// hosts are off the allowlist (an unbound gate refuses too).
func TestVertexExternalAccountRefusedOffTheAllowlist(t *testing.T) {
	f := NewFederation(FederationConfig{Source: SourceConfig{Kind: SourceKubernetes, TokenDir: "/var/run/x"}})
	if _, err := f.VertexExternalAccount(context.Background(), VertexRequest{Provider: wifProvider}); !errors.Is(err, ErrEgress) {
		t.Fatalf("unbound gate: err = %v, want ErrEgress", err)
	}
	f.BindEgress(func(u string) bool { return !strings.Contains(u, "iamcredentials") })
	if _, err := f.VertexExternalAccount(context.Background(), VertexRequest{Provider: wifProvider}); err != nil {
		t.Fatalf("no impersonation: err = %v", err)
	}
	if _, err := f.VertexExternalAccount(context.Background(),
		VertexRequest{Provider: wifProvider, ServiceAccount: impersonated}); !errors.Is(err, ErrEgress) {
		t.Fatalf("impersonation host refused: err = %v, want ErrEgress", err)
	}
}

// TestCachedCredentialsStopWhenTheHostLeavesTheAllowlist: the allowlist is
// checked on every call, so a cached credential is not served once its
// token endpoint is removed from the allowlist.
func TestCachedCredentialsStopWhenTheHostLeavesTheAllowlist(t *testing.T) {
	h := newHarness(t, SourceConfig{Kind: SourceKubernetes})
	for _, target := range []string{"aws", "azure", "gcp"} {
		h.writeToken(t, target, sourceToken)
	}
	h.sts.reply = func(int, recorded) (int, string) {
		return 200, stsXML("AssumeRoleWithWebIdentity", "ASIA", h.clock.now().Add(time.Hour))
	}
	h.entra.reply = func(int, recorded) (int, string) {
		return 200, `{"expires_in":3599,"access_token":"` + accessSecret + `"}`
	}
	h.gsts.reply = func(int, recorded) (int, string) {
		return 200, `{"access_token":"` + accessSecret + `","token_type":"Bearer","expires_in":3600}`
	}
	ctx := context.Background()
	bedrock := BedrockRequest{CacheKey: "k", RoleARN: rowRole, Region: "us-east-1"}
	azure := AzureRequest{CacheKey: "k", TenantID: testTenant, ClientID: testClient}
	vertex := VertexRequest{CacheKey: "k", Provider: wifProvider}
	if _, err := h.fed.Bedrock(ctx, bedrock); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fed.AzureToken(ctx, azure); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fed.VertexToken(ctx, vertex); err != nil {
		t.Fatal(err)
	}
	h.denied.Store("/")
	if _, err := h.fed.Bedrock(ctx, bedrock); !errors.Is(err, ErrEgress) {
		t.Errorf("bedrock: err = %v, want ErrEgress for a cached credential", err)
	}
	if _, err := h.fed.AzureToken(ctx, azure); !errors.Is(err, ErrEgress) {
		t.Errorf("azure: err = %v, want ErrEgress for a cached token", err)
	}
	if _, err := h.fed.VertexToken(ctx, vertex); !errors.Is(err, ErrEgress) {
		t.Errorf("vertex: err = %v, want ErrEgress for a cached token", err)
	}
}

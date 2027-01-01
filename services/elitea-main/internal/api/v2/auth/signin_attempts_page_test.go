package auth

// #5012: what a person sees when the single-sign-on limiter refuses, and the
// count of refusals.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

func fixedJitter(t *testing.T, seconds int) {
	t.Helper()
	previous := signInRetryJitter
	signInRetryJitter = func() int { return seconds }
	t.Cleanup(func() { signInRetryJitter = previous })
}

func limitedOIDC(t *testing.T) *OIDCHandler {
	t.Helper()
	admitter := &countingAdmitter{limit: 0, retry: 29200 * time.Millisecond}
	return envOnlyOIDCHandler().WithAttemptLimiter(admitter, peerAddresses{})
}

func browserRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.RemoteAddr = "192.0.2.7:4000"
	request.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	if body != "" {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return request
}

func TestARefusedBrowserBeginSeesAPageThatTriesAgainAfterRetryAfter(t *testing.T) {
	fixedJitter(t, 4)
	recorder := httptest.NewRecorder()
	limitedOIDC(t).Login(recorder, browserRequest(http.MethodGet, "/auth/oidc/login?return_to=%2Fchat", ""))

	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After = %q, want 30", got)
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("Content-Type = %q, want a page", got)
	}
	body := recorder.Body.String()
	// 30 seconds of Retry-After and the 4 of jitter, in the refresh and in the words.
	for _, want := range []string{
		`<meta http-equiv="refresh" content="34">`, "Many people are signing in", "in about 34 seconds",
		`href="/auth/oidc/login?return_to=%2fchat"`, "You do not need to do anything",
	} {
		if !strings.Contains(strings.ToLower(body), strings.ToLower(want)) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script") {
		t.Errorf("a GET page runs no script:\n%s", body)
	}
	if cookies := recorder.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("a refused begin set %d cookies", len(cookies))
	}
}

// The callback is refused before its code and state are read, so the page
// comes back to the same address.
func TestARefusedCallbackPageComesBackToTheSameAddress(t *testing.T) {
	fixedJitter(t, 0)
	recorder := httptest.NewRecorder()
	limitedOIDC(t).Callback(recorder, browserRequest(http.MethodGet, "/auth/oidc/callback?code=a&state=b", ""))

	if recorder.Code != http.StatusTooManyRequests || !strings.Contains(recorder.Body.String(), `href="/auth/oidc/callback?code=a&amp;state=b"`) {
		t.Fatalf("status %d, body:\n%s", recorder.Code, recorder.Body.String())
	}
}

func TestARefusedAPIClientKeepsTheJSONAnswer(t *testing.T) {
	for _, accept := range []string{"", "application/json", "*/*"} {
		request := browserRequest(http.MethodGet, "/auth/oidc/login", "")
		request.Header.Del("Accept")
		if accept != "" {
			request.Header.Set("Accept", accept)
		}
		recorder := httptest.NewRecorder()
		limitedOIDC(t).Login(recorder, request)
		if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "30" {
			t.Fatalf("Accept %q: status %d, Retry-After %q", accept, recorder.Code, recorder.Header().Get("Retry-After"))
		}
		if got := recorder.Header().Get("Content-Type"); strings.HasPrefix(got, "text/html") {
			t.Fatalf("Accept %q got a page", accept)
		}
	}
}

// The assertion consumer service is a POST: the page holds what the identity
// provider posted and sends it again from this origin.
func TestARefusedAssertionPostIsHeldAndSentAgain(t *testing.T) {
	fixedJitter(t, 2)
	handler := (&SAMLHandler{}).WithAttemptLimiter(&countingAdmitter{limit: 0, retry: 20 * time.Second}, peerAddresses{})
	form := url.Values{"SAMLResponse": {`PHNhbWw+"><script>alert(1)</script>`}, "RelayState": {"state-1"}}
	recorder := httptest.NewRecorder()
	handler.ACS(recorder, browserRequest(http.MethodPost, "/auth/saml/acs", form.Encode()))

	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "20" {
		t.Fatalf("status %d, Retry-After %q", recorder.Code, recorder.Header().Get("Retry-After"))
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`name="SAMLResponse"`, `name="RelayState" value="state-1"`, `name="` + samlHopField + `" value="1"`,
		"in about 22 seconds", `data-wait="22"`, `f.dataset.wait)*1000`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>alert(1)") || strings.Count(body, "<script") != 1 {
		t.Errorf("the posted value is not escaped, or the page has another script:\n%s", body)
	}
	if strings.Contains(body, "action=") {
		t.Errorf("the form names an address; it must post to the page's own:\n%s", body)
	}
}

func TestARefusedAssertionPostWithNoAssertionKeepsTheJSONAnswer(t *testing.T) {
	handler := (&SAMLHandler{}).WithAttemptLimiter(&countingAdmitter{limit: 0, retry: time.Second}, peerAddresses{})
	recorder := httptest.NewRecorder()
	handler.ACS(recorder, browserRequest(http.MethodPost, "/auth/saml/acs", "RelayState=x"))
	if recorder.Code != http.StatusTooManyRequests || strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("status %d, Content-Type %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
}

func TestTheWaitIsRetryAfterRoundedUpPlusJitterAndNeverZero(t *testing.T) {
	for _, tc := range []struct {
		retry  time.Duration
		jitter int
		want   int
	}{{0, 0, 1}, {time.Millisecond, 0, 1}, {1500 * time.Millisecond, 0, 2}, {60 * time.Second, 5, 65}} {
		fixedJitter(t, tc.jitter)
		if got := signInRetryWait(tc.retry); got != tc.want {
			t.Errorf("retry %v jitter %d: wait %d, want %d", tc.retry, tc.jitter, got, tc.want)
		}
	}
}

// A refusal is counted by plane and stage; an admitted attempt is not.
func TestRefusalsAreCountedByPlaneAndStage(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	counter, err := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test").Int64Counter(metricSignInRefusals)
	if err != nil {
		t.Fatal(err)
	}
	previous := signInRefusalCounter
	signInRefusalCounter = func() metric.Int64Counter { return counter }
	t.Cleanup(func() { signInRefusalCounter = previous })

	limited := limitedOIDC(t)
	limited.Login(httptest.NewRecorder(), browserRequest(http.MethodGet, "/auth/oidc/login", ""))
	limited.Login(httptest.NewRecorder(), browserRequest(http.MethodGet, "/auth/oidc/login", ""))
	limited.Callback(httptest.NewRecorder(), browserRequest(http.MethodGet, "/auth/oidc/callback", ""))
	admitting := envOnlyOIDCHandler().WithAttemptLimiter(&countingAdmitter{limit: 10}, peerAddresses{})
	admitting.Login(httptest.NewRecorder(), browserRequest(http.MethodGet, "/auth/oidc/login", ""))

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[[2]string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != metricSignInRefusals {
				continue
			}
			for _, point := range sum.DataPoints {
				plane, _ := point.Attributes.Value("plane")
				stage, _ := point.Attributes.Value("stage")
				got[[2]string{plane.AsString(), stage.AsString()}] += point.Value
			}
		}
	}
	want := map[[2]string]int64{
		{string(browserapp.SignInPlaneOIDC), string(browserapp.BrowserAttemptOIDCBegin)}:    2,
		{string(browserapp.SignInPlaneOIDC), string(browserapp.BrowserAttemptOIDCCallback)}: 1,
	}
	if len(got) != len(want) {
		t.Fatalf("counted %v, want %v", got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Errorf("counted %v, want %v", got, want)
		}
	}
}

package browserauth

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

const (
	testSealedSelector = "0123456789abcdef01234567"
	testSealedVerifier = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testOtherVerifier  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var testSealedNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func testSealedCredential() string {
	return adminaccess.FormatSealedCredential(testSealedSelector, testSealedVerifier)
}

// fakeSealedStore knows one credential. failReads makes any read fail the test.
type fakeSealedStore struct {
	t         *testing.T
	failReads bool
	reserved  bool
	split     bool
	mu        sync.Mutex
	lookups   int
	signIns   []SealedSignIn
	refusals  []adminaccess.SealedSignInRefusal
	signInErr error
}

func (s *fakeSealedStore) LookupSealed(_ context.Context, selector string) (adminaccess.SealedCandidate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failReads {
		s.t.Errorf("the store was read (selector %q) before the source range refused", selector)
	}
	s.lookups++
	if selector != testSealedSelector {
		return adminaccess.SealedCandidate{}, adminaccess.NewSealedRefusal(adminaccess.SealedRefusalUnknown)
	}
	return adminaccess.NewSealedCandidate(adminaccess.SealedCredential{
		ID: uuid.MustParse("11111111-1111-4111-8111-111111111111"), Selector: testSealedSelector,
		Level: adminaccess.ElevationLevelAdmin, UserID: objectids.UserIDFromTestNumber(7), Split: s.split,
		IssuedAt: testSealedNow.Add(-time.Hour), ExpiresAt: testSealedNow.Add(24 * time.Hour),
	}, s.reserved, "digest:"+testSealedVerifier), nil
}

func (s *fakeSealedStore) SignInSealed(_ context.Context, signIn SealedSignIn) (browsersession.SealedSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signIns = append(s.signIns, signIn)
	if s.signInErr != nil {
		return browsersession.SealedSession{}, s.signInErr
	}
	return browsersession.SealedSession{
		CookieValue: "sealed-cookie",
		Elevation:   adminaccess.ElevationRecord{ID: uuid.New(), UserID: objectids.UserIDFromTestNumber(7), ExpiresAt: signIn.At.Add(time.Hour)},
	}, nil
}

func (s *fakeSealedStore) RecordRefusal(_ context.Context, refusal adminaccess.SealedSignInRefusal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, refusal)
	return nil
}

// countingHasher counts the comparisons; a digest is "digest:<verifier>".
type countingHasher struct {
	calls atomic.Int64
	block chan struct{}
}

func (h *countingHasher) Matches(digest, verifier string) (bool, error) {
	h.calls.Add(1)
	if h.block != nil {
		<-h.block
	}
	return digest == "digest:"+verifier, nil
}

// clientLimiter is a per-client fixed limit with no global row, like
// PostgresAdmitter's sealed stage.
type clientLimiter struct {
	limit int
	mu    sync.Mutex
	seen  map[string]int
	keys  []string
}

func (l *clientLimiter) Admit(_ context.Context, attempt BrowserAttempt) (time.Duration, error) {
	if err := attempt.Validate(); err != nil {
		return 0, err
	}
	if attempt.Stage != browserapp.BrowserAttemptSealedCredential {
		return 0, errors.New("wrong stage")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys = append(l.keys, attempt.ClientKey)
	if l.seen == nil {
		l.seen = map[string]int{}
	}
	if l.seen[attempt.ClientKey] >= l.limit {
		return time.Minute, browserapp.ErrAttemptLimited
	}
	l.seen[attempt.ClientKey]++
	return 0, nil
}

type sealedFixture struct {
	ready   *atomic.Bool
	handler *SealedHandler
	store   *fakeSealedStore
	hasher  *countingHasher
	limiter *clientLimiter
}

func newSealedFixture(t *testing.T, ranges, proxies []string) sealedFixture {
	t.Helper()
	resolver, err := NewClientAddressResolver(proxies)
	if err != nil {
		t.Fatal(err)
	}
	fixture := sealedFixture{
		store: &fakeSealedStore{t: t}, hasher: &countingHasher{}, limiter: &clientLimiter{limit: 10},
		ready: &atomic.Bool{},
	}
	fixture.ready.Store(true)
	fixture.handler, err = NewSealedHandler(fixture.store, fixture.hasher, fixture.limiter, resolver, SealedConfig{
		SourceCIDRs: ranges, ClientDigestKey: []byte(strings.Repeat("k", 32)), Ready: fixture.ready.Load,
		Clock:  func() time.Time { return testSealedNow },
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func sealedPost(form url.Values, peer, forwarded string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, SealedSignInPath, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = net.JoinHostPort(peer, "40000")
	if forwarded != "" {
		request.Header.Set("X-Forwarded-For", forwarded)
	}
	return request
}

func serveSealed(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// The page's route is the sunset check's replacement marker
// (adminaccess.SealedSignInRoute) and stays under the browser auth base path.
func TestSealedSignInPathIsUnderBasePath(t *testing.T) {
	t.Parallel()
	if SealedSignInPath != BasePath+"/break-glass" {
		t.Fatalf("SealedSignInPath = %q, want %q", SealedSignInPath, BasePath+"/break-glass")
	}
}

func TestSealedSourceRangeRefusesBeforeTheSelectorLookup(t *testing.T) {
	fixture := newSealedFixture(t, []string{"203.0.113.0/24"}, nil)
	fixture.store.failReads = true
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", ""))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
	if len(fixture.limiter.keys) != 0 || fixture.hasher.calls.Load() != 0 {
		t.Fatalf("a refused source reached the limiter (%v) or the hasher (%d)", fixture.limiter.keys, fixture.hasher.calls.Load())
	}
	if len(fixture.store.refusals) != 0 {
		t.Fatalf("a range refusal wrote %d audit events, want none", len(fixture.store.refusals))
	}
}

func TestSealedWithoutARangeEveryAddressReachesTheLimiter(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	for _, peer := range []string{"198.51.100.9", "203.0.113.4", "2001:db8::1"} {
		serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, peer, ""))
	}
	if len(fixture.limiter.keys) != 3 {
		t.Fatalf("limiter saw %v, want three clients", fixture.limiter.keys)
	}
}

func TestSealedFailuresOfOneClientDoNotStopAnother(t *testing.T) {
	// Behind a proxy in the trusted list, with a range.
	fixture := newSealedFixture(t, []string{"203.0.113.0/24"}, []string{"10.0.0.0/8"})
	wrong := adminaccess.FormatSealedCredential(testSealedSelector, testOtherVerifier)
	for index := 0; index < 1000; index++ {
		response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {wrong}}, "10.0.0.5", "203.0.113.66"))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", index, response.Code)
		}
	}
	// The limiter admitted ten, each cost one comparison and one event; the
	// other 990 cost neither (a flood adds no events beyond the limit).
	if calls := fixture.hasher.calls.Load(); calls != 10 {
		t.Fatalf("comparisons = %d, want 10", calls)
	}
	if got := len(fixture.store.refusals); got != 10 {
		t.Fatalf("refusal events = %d, want 10 (one per admitted attempt)", got)
	}
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "10.0.0.5", "203.0.113.67"))
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != SealedLandingPath {
		t.Fatalf("a valid attempt from another address: status = %d location %q", response.Code, response.Header().Get("Location"))
	}
	cookie := response.Result().Cookies()
	if len(cookie) != 1 || cookie[0].Name != browsersession.SealedCookieName || !cookie[0].Secure || !cookie[0].HttpOnly {
		t.Fatalf("cookies = %+v, want the sealed cookie", cookie)
	}
}

func TestSealedUnknownSelectorRunsNoComparison(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	unknown := adminaccess.FormatSealedCredential("fedcba9876543210fedcba98", testSealedVerifier)
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {unknown}}, "198.51.100.9", ""))
	if response.Code != http.StatusUnauthorized || fixture.hasher.calls.Load() != 0 {
		t.Fatalf("status = %d, comparisons = %d; want 401 and none", response.Code, fixture.hasher.calls.Load())
	}
	if len(fixture.store.refusals) != 1 || fixture.store.refusals[0].Cause != adminaccess.SealedRefusalUnknown {
		t.Fatalf("refusals = %+v, want one unknown_selector", fixture.store.refusals)
	}
}

func TestSealedSplitCredentialNeedsBothHalves(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	fixture.store.split = true
	half1, half2 := testSealedVerifier[:32], testSealedVerifier[32:]
	for name, form := range map[string]url.Values{
		"first half only":     {"selector": {"bg_" + testSealedSelector}, "half1": {half1}},
		"second half only":    {"selector": {"bg_" + testSealedSelector}, "half2": {half2}},
		"halves, no selector": {"half1": {half1}, "half2": {half2}},
	} {
		response := serveSealed(fixture.handler, sealedPost(form, "198.51.100.9", ""))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, response.Code)
		}
	}
	if fixture.hasher.calls.Load() != 0 || fixture.store.lookups != 0 {
		t.Fatalf("one half cost %d comparisons and %d lookups, want none", fixture.hasher.calls.Load(), fixture.store.lookups)
	}
	response := serveSealed(fixture.handler, sealedPost(url.Values{
		"selector": {"bg_" + testSealedSelector}, "half1": {half1}, "half2": {half2},
	}, "198.51.100.9", ""))
	if response.Code != http.StatusSeeOther {
		t.Fatalf("both halves: status = %d, want 303", response.Code)
	}
}

func TestSealedUnboundCredentialNeedsAReason(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	fixture.store.reserved = true
	response := serveSealed(fixture.handler, sealedPost(url.Values{
		"credential": {testSealedCredential()}, "reason": {"   "},
	}, "198.51.100.9", ""))
	if response.Code != http.StatusUnauthorized || len(fixture.store.signIns) != 0 {
		t.Fatalf("empty reason: status = %d, sign-ins %d; want 401 and none", response.Code, len(fixture.store.signIns))
	}
	if len(fixture.store.refusals) != 1 || fixture.store.refusals[0].Cause != adminaccess.SealedRefusalReason {
		t.Fatalf("refusals = %+v, want one reason refusal", fixture.store.refusals)
	}
	reason := "Jane Example, on call: identity provider outage INC-4711"
	response = serveSealed(fixture.handler, sealedPost(url.Values{
		"credential": {testSealedCredential()}, "reason": {reason},
	}, "198.51.100.9", ""))
	if response.Code != http.StatusSeeOther || len(fixture.store.signIns) != 1 || fixture.store.signIns[0].Reason != reason {
		t.Fatalf("named reason: status = %d, sign-ins %+v", response.Code, fixture.store.signIns)
	}
	for _, refusal := range fixture.store.refusals {
		for _, value := range []string{refusal.ClientDigest, string(refusal.Cause)} {
			if strings.Contains(value, "Jane") {
				t.Fatalf("a refusal record carries caller text: %+v", refusal)
			}
		}
	}
}

func TestSealedBoundCredentialTakesTheDefaultReason(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", ""))
	if response.Code != http.StatusSeeOther || fixture.store.signIns[0].Reason != sealedDefaultReason {
		t.Fatalf("status = %d sign-ins %+v", response.Code, fixture.store.signIns)
	}
}

func TestSealedEveryRefusalHasTheSamePageAndStatus(t *testing.T) {
	bodies := map[string]string{}
	run := func(name string, configure func(*sealedFixture), form url.Values) {
		fixture := newSealedFixture(t, []string{"198.51.100.0/24"}, nil)
		if configure != nil {
			configure(&fixture)
		}
		response := serveSealed(fixture.handler, sealedPost(form, "198.51.100.9", ""))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, response.Code)
		}
		bodies[name] = response.Body.String()
	}
	good := url.Values{"credential": {testSealedCredential()}}
	run("malformed", nil, url.Values{"credential": {"bg_nothing"}})
	run("mismatch", nil, url.Values{"credential": {adminaccess.FormatSealedCredential(testSealedSelector, testOtherVerifier)}})
	run("inactive", func(f *sealedFixture) {
		f.store.signInErr = adminaccess.NewSealedRefusal(adminaccess.SealedRefusalInactive)
	}, good)
	run("limited", func(f *sealedFixture) { f.limiter.limit = 0 }, good)
	outside := newSealedFixture(t, []string{"203.0.113.0/24"}, nil)
	bodies["range"] = serveSealed(outside.handler, sealedPost(good, "198.51.100.9", "")).Body.String()
	for name, body := range bodies {
		if body != bodies["malformed"] {
			t.Fatalf("the %s refusal answers another page", name)
		}
	}
}

func TestSealedFullConcurrencyLimitAnswers429WithoutQueueing(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	fixture.hasher.block = make(chan struct{})
	var wg sync.WaitGroup
	for index := 0; index < DefaultSealedConcurrentChecks; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", ""))
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for fixture.hasher.calls.Load() < DefaultSealedConcurrentChecks && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.10", ""))
	close(fixture.hasher.block)
	wg.Wait()
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", response.Code)
	}
}

// failingTransport fails the test on any outbound request.
type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	f.t.Errorf("the sealed page made an outbound call to %s", request.URL)
	return nil, errors.New("no outbound call")
}

func TestSealedPageLoadsNoScriptAndCallsNothingOutside(t *testing.T) {
	previous := http.DefaultTransport
	http.DefaultTransport = failingTransport{t: t}
	t.Cleanup(func() { http.DefaultTransport = previous })

	fixture := newSealedFixture(t, nil, nil)
	page := serveSealed(fixture.handler, httptest.NewRequest(http.MethodGet, SealedSignInPath, nil))
	if page.Code != http.StatusOK {
		t.Fatalf("GET status = %d", page.Code)
	}
	body := strings.ToLower(page.Body.String())
	for _, forbidden := range []string{"<script", "src=", "<link", "/app/", "window.admin_ui_config", "@import", "url("} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("the page holds %q", forbidden)
		}
	}
	csp := page.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'none'", "frame-ancestors 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP %q admits inline code", csp)
	}
	// The report endpoint (ADR-0058 E9.9b), and nothing else added to the policy.
	if want := SealedCSP + "; report-uri /api/v2/telemetry/csp; report-to csp"; csp != want {
		t.Fatalf("CSP = %q, want %q", csp, want)
	}
	if got := page.Header().Get("Reporting-Endpoints"); got != `csp="/api/v2/telemetry/csp"` {
		t.Fatalf("Reporting-Endpoints = %q", got)
	}
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", ""))
	if response.Code != http.StatusSeeOther {
		t.Fatalf("sign-in status = %d", response.Code)
	}
}

func TestSealedRefusesACrossOriginSubmission(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	request := sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", "")
	request.Header.Set("Origin", "https://elsewhere.example")
	if response := serveSealed(fixture.handler, request); response.Code != http.StatusForbidden || len(fixture.limiter.keys) != 0 {
		t.Fatalf("status = %d, limiter %v", response.Code, fixture.limiter.keys)
	}
}

func TestNewSealedHandlerRefusesAnIncompleteConfiguration(t *testing.T) {
	resolver, _ := NewClientAddressResolver(nil)
	key := []byte(strings.Repeat("k", 32))
	store, hasher, limiter := &fakeSealedStore{t: t}, &countingHasher{}, &clientLimiter{}
	for name, build := range map[string]func() (*SealedHandler, error){
		"no store": func() (*SealedHandler, error) {
			return NewSealedHandler(nil, hasher, limiter, resolver, SealedConfig{ClientDigestKey: key, Ready: func() bool { return true }})
		},
		"no limiter": func() (*SealedHandler, error) {
			return NewSealedHandler(store, hasher, nil, resolver, SealedConfig{ClientDigestKey: key, Ready: func() bool { return true }})
		},
		"short key": func() (*SealedHandler, error) {
			return NewSealedHandler(store, hasher, limiter, resolver, SealedConfig{Ready: func() bool { return true }})
		},
		"no ready switch": func() (*SealedHandler, error) {
			return NewSealedHandler(store, hasher, limiter, resolver, SealedConfig{ClientDigestKey: key})
		},
		"bad range": func() (*SealedHandler, error) {
			return NewSealedHandler(store, hasher, limiter, resolver, SealedConfig{ClientDigestKey: key, SourceCIDRs: []string{"nope"}, Ready: func() bool { return true }})
		},
	} {
		if _, err := build(); !errors.Is(err, ErrInvalidSealedConfiguration) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

// The page sends its own Origin: under the Form page's no-referrer policy a
// browser sends `Origin: null` with the form's POST (Fetch, "serializing a
// request origin"), and the cross-origin check refused every real sign-in.
func TestSealedPageSendsItsOriginWithItsOwnSubmission(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	page := serveSealed(fixture.handler, httptest.NewRequest(http.MethodGet, SealedSignInPath, nil))
	if got := page.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin", got)
	}
	if strings.Contains(page.Body.String(), "no-referrer") || !strings.Contains(page.Body.String(), `content="same-origin"`) {
		t.Fatal("the page's referrer meta tag is not same-origin")
	}
	request := sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", "")
	request.Header.Set("Origin", "http://"+request.Host)
	if response := serveSealed(fixture.handler, request); response.Code != http.StatusSeeOther {
		t.Fatalf("a same-origin submission answered %d, want 303", response.Code)
	}
	request = sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", "")
	request.Header.Set("Origin", "null")
	if response := serveSealed(fixture.handler, request); response.Code != http.StatusForbidden {
		t.Fatalf("an opaque origin answered %d, want 403", response.Code)
	}
}

// With the provisional grant switch off, a verified credential is not
// consumed and the page answers 503 (ElevationStartControls.ProvisionalGrants).
func TestSealedSignInWaitsForTheProvisionalGrantSwitch(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	fixture.ready.Store(false)
	response := serveSealed(fixture.handler, sealedPost(url.Values{"credential": {testSealedCredential()}}, "198.51.100.9", ""))
	if response.Code != http.StatusServiceUnavailable || len(fixture.store.signIns) != 0 {
		t.Fatalf("status = %d, sign-ins %d; want 503 and none", response.Code, len(fixture.store.signIns))
	}
}

// The reason's limit is the elevation's, in characters, with a browser's
// CRLF line breaks counted once: a 2000-character non-Latin reason with line
// breaks is accepted, one character more is refused.
func TestSealedReasonLimitCountsCharacters(t *testing.T) {
	fixture := newSealedFixture(t, nil, nil)
	line := strings.Repeat("ж", 99) + "\r\n"
	reason := strings.Repeat(line, 20) // 20 * 100 characters with LF line breaks
	response := serveSealed(fixture.handler, sealedPost(url.Values{
		"credential": {testSealedCredential()}, "reason": {reason},
	}, "198.51.100.9", ""))
	if response.Code != http.StatusSeeOther {
		t.Fatalf("a 2000-character reason answered %d, want 303", response.Code)
	}
	if got := fixture.store.signIns[0].Reason; strings.Contains(got, "\r") {
		t.Fatal("the stored reason keeps CRLF line breaks")
	}
	response = serveSealed(fixture.handler, sealedPost(url.Values{
		"credential": {testSealedCredential()}, "reason": {reason + "ж"},
	}, "198.51.100.10", ""))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("a 2001-character reason answered %d, want 401", response.Code)
	}
}

package githubci

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// fakeGitHub is GitHub as recorded JSON, served in process: no socket is
// opened and nothing reaches Elitea from outside. It records every path.
type fakeGitHub struct {
	mu      sync.Mutex
	paths   []string
	headers []http.Header
	bodies  [][]byte
	reply   func(*http.Request) (int, http.Header, any)
}

func (f *fakeGitHub) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		body, _ = io.ReadAll(request.Body)
	}
	f.mu.Lock()
	f.paths = append(f.paths, request.Method+" "+request.URL.RequestURI())
	f.headers = append(f.headers, request.Header.Clone())
	f.bodies = append(f.bodies, body)
	f.mu.Unlock()
	status, header, payload := f.reply(request)
	encoded, _ := json.Marshal(payload)
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(encoded)),
		Request: request}, nil
}

func (f *fakeGitHub) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func testClient(t *testing.T, fake *fakeGitHub) *Client {
	t.Helper()
	allowed, err := egresslib.Parse([]string{"ghe.example"})
	if err != nil {
		t.Fatal(err)
	}
	return newClient(allowed, nil, fake)
}

func tokenSource(t *testing.T) Source {
	t.Helper()
	source, err := SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"base_url": "https://ghe.example/api/v3", "access_token": "secret-token"}})
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func TestSourceRefusesAnonymousAndBasicCredentials(t *testing.T) {
	for name, configuration := range map[string]map[string]any{
		"anonymous": {"base_url": "https://api.github.com"},
		"basic":     {"base_url": "https://api.github.com", "username": "u", "password": "p"},
		"half app":  {"base_url": "https://api.github.com", "app_id": "1"},
	} {
		if _, err := SourceFromSettings(map[string]any{"repository": "o/n", "github_configuration": configuration}); !errors.Is(err, ErrCredentialUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := SourceFromSettings(map[string]any{"github_configuration": map[string]any{
		"base_url": "http://plain.example", "access_token": "t"}}); !errors.Is(err, ErrInvalid) {
		t.Error("plain http base accepted")
	}
}

func TestHostOutsideTheAllowlistIsRefused(t *testing.T) {
	fake := &fakeGitHub{reply: func(*http.Request) (int, http.Header, any) { return 200, nil, map[string]any{} }}
	client := testClient(t, fake)
	source, err := SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"base_url": "https://elsewhere.example/api/v3", "access_token": "t"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Open(context.Background(), objectids.ProjectIDFromTestNumber(1), source, "owner/name"); !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("open = %v", err)
	}
	if len(fake.seen()) != 0 {
		t.Fatal("a refused host was called")
	}
}

func TestSnapshotPagesSendsETagsAndReusesNotModified(t *testing.T) {
	var calls int
	fake := &fakeGitHub{}
	fake.reply = func(request *http.Request) (int, http.Header, any) {
		calls++
		if request.Header.Get("If-None-Match") != "" {
			return http.StatusNotModified, http.Header{"Etag": {request.Header.Get("If-None-Match")}}, nil
		}
		if strings.HasSuffix(request.URL.Path, "/status") {
			return 200, http.Header{"Etag": {`"s1"`}, "X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"4990"}},
				map[string]any{"state": "pending", "statuses": []any{map[string]any{"context": "legacy", "state": "success",
					"target_url": "https://ghe.example/legacy", "description": "OUTPUT-TEXT-MUST-NOT-LEAK"}}}
		}
		page := request.URL.Query().Get("page")
		var runs []any
		n := 100
		if page == "3" {
			n = 7
		}
		for i := 0; i < n; i++ {
			runs = append(runs, map[string]any{"id": i, "name": fmt.Sprintf("p%s-%d", page, i), "status": "completed",
				"conclusion": "success", "html_url": "https://ghe.example/run", "output": map[string]any{"text": "OUTPUT-TEXT-MUST-NOT-LEAK"}})
		}
		return 200, http.Header{"Etag": {`"c` + page + `"`}}, map[string]any{"total_count": 207, "check_runs": runs}
	}
	client := testClient(t, fake)
	session, err := client.Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	snapshot, etags, answer, err := session.Snapshot(context.Background(), testSHA, nil, nil)
	if err != nil || len(snapshot.CheckRuns) != 207 || len(snapshot.Statuses) != 1 || !answer.Rate.Known {
		t.Fatalf("snapshot = %d runs %v %v", len(snapshot.CheckRuns), answer, err)
	}
	encoded, _ := json.Marshal(snapshot)
	if strings.Contains(string(encoded), "OUTPUT-TEXT") {
		t.Fatal("check output text was kept")
	}
	for _, path := range fake.seen() {
		if !strings.Contains(path, "filter=latest") && strings.Contains(path, "check-runs") {
			t.Fatalf("check runs read without filter=latest: %s", path)
		}
	}
	before := calls
	again, _, answer, err := session.Snapshot(context.Background(), testSHA, etags, &snapshot)
	// A multi-page list is read in full (no stale page mixes in); the
	// status revalidates with its ETag.
	if err != nil || !answer.NotModified || len(again.CheckRuns) != 207 || calls-before != 4 {
		t.Fatalf("304 reuse: %d runs, %d calls, %+v, %v", len(again.CheckRuns), calls-before, answer, err)
	}
	if got := fake.headers[len(fake.headers)-1].Get("Authorization"); got != "token secret-token" {
		t.Fatalf("authorization = %q", got)
	}
}

func TestSnapshotStopsAtFivePages(t *testing.T) {
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		if strings.HasSuffix(request.URL.Path, "/status") {
			return 200, nil, map[string]any{"statuses": []any{}}
		}
		var runs []any
		for i := 0; i < 100; i++ {
			runs = append(runs, map[string]any{"id": i, "name": request.URL.Query().Get("page") + fmt.Sprint(i), "status": "queued"})
		}
		return 200, nil, map[string]any{"total_count": 10000, "check_runs": runs}
	}}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, _, err := session.Snapshot(context.Background(), testSHA, nil, nil)
	if err != nil || len(snapshot.CheckRuns) != 500 || !snapshot.Truncated || len(fake.seen()) != 6 {
		t.Fatalf("runs %d truncated %v calls %d err %v", len(snapshot.CheckRuns), snapshot.Truncated, len(fake.seen()), err)
	}
}

func TestErrorsAreTypedAndRateLimitsWait(t *testing.T) {
	now := time.Now()
	reset := fmt.Sprint(now.Add(10 * time.Minute).Unix())
	for _, tc := range []struct {
		name   string
		status int
		header http.Header
		check  func(error) bool
	}{
		{"primary limit", 403, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, func(err error) bool {
			var limited *RateLimitError
			return errors.As(err, &limited) && limited.Until.Unix() == now.Add(10*time.Minute).Unix()
		}},
		{"secondary 429", 429, http.Header{"Retry-After": {"120"}}, func(err error) bool {
			var limited *RateLimitError
			return errors.As(err, &limited) && limited.Until.Sub(now) >= 119*time.Second && limited.Until.Sub(now) < 130*time.Second
		}},
		{"401", 401, nil, func(err error) bool { var e *HTTPError; return errors.As(err, &e) && e.Reason == "not_installed" }},
		{"403", 403, nil, func(err error) bool { var e *HTTPError; return errors.As(err, &e) && e.Reason == "lacks_permission" }},
		{"404", 404, nil, func(err error) bool { var e *HTTPError; return errors.As(err, &e) && e.Reason == "not_found" }},
		{"502", 502, nil, func(err error) bool { return errors.Is(err, ErrTransient) }},
	} {
		fake := &fakeGitHub{reply: func(*http.Request) (int, http.Header, any) {
			return tc.status, tc.header, map[string]any{"message": "BODY-MUST-NOT-LEAK"}
		}}
		session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = session.Snapshot(context.Background(), testSHA, nil, nil)
		if !tc.check(err) || strings.Contains(fmt.Sprint(err), "BODY-MUST-NOT-LEAK") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// TestRequiredChecksReadRulesetsOnly: the rulesets endpoint, never the
// classic protection endpoint (it needs Administration read).
func TestRequiredChecksReadRulesetsOnly(t *testing.T) {
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		if strings.Contains(request.URL.Path, "/protection") {
			return 200, nil, map[string]any{}
		}
		return 200, nil, []any{
			map[string]any{"type": "pull_request"},
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{
				"required_status_checks": []any{map[string]any{"context": "go-test"}, map[string]any{"context": "lint"}}}},
		}
	}}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	names, _, err := session.RequiredChecks(context.Background(), "main")
	if err != nil || strings.Join(names, ",") != "go-test,lint" {
		t.Fatalf("names = %v %v", names, err)
	}
	for _, path := range fake.seen() {
		if strings.Contains(path, "protection") || !strings.Contains(path, "/repos/owner/name/rules/branches/main") {
			t.Fatalf("unexpected call %s", path)
		}
	}
}

func testAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// TestAppPollMintsANarrowedTokenAndRevokesIt: per poll, a token narrowed to
// the repository and the four read permissions, revoked on Close.
func TestAppPollMintsANarrowedTokenAndRevokesIt(t *testing.T) {
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		switch {
		case strings.HasSuffix(request.URL.Path, "/installation") && request.Method == http.MethodGet:
			return 200, nil, map[string]any{"id": 5}
		case strings.HasSuffix(request.URL.Path, "/access_tokens"):
			return 201, nil, map[string]any{"token": "minted", "expires_at": "2099-01-01T00:00:00Z"}
		case request.Method == http.MethodDelete:
			return 204, nil, nil
		}
		return 200, nil, map[string]any{"state": "open", "head": map[string]any{"sha": testSHA}, "base": map[string]any{"ref": "main"}}
	}}
	source, err := SourceFromSettings(map[string]any{"repository": "owner/name", "github_configuration": map[string]any{
		"base_url": "https://ghe.example/api/v3", "app_id": "42", "app_private_key": testAppKey(t)}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), source, "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	head, _, err := session.PullRequest(context.Background(), 7, "")
	if err != nil || head.SHA != testSHA || head.BaseBranch != "main" {
		t.Fatalf("head = %+v %v", head, err)
	}
	session.Close()
	seen := fake.seen()
	var mintBody struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(fake.bodies[1], &mintBody); err != nil {
		t.Fatal(err)
	}
	if len(mintBody.Permissions) != 4 || mintBody.Permissions["checks"] != "read" || mintBody.Permissions["statuses"] != "read" ||
		mintBody.Permissions["pull_requests"] != "read" || mintBody.Permissions["metadata"] != "read" ||
		len(mintBody.Repositories) != 1 || mintBody.Repositories[0] != "name" {
		t.Fatalf("mint body = %s", fake.bodies[1])
	}
	if seen[len(seen)-1] != "DELETE /api/v3/installation/token" {
		t.Fatalf("the token was not revoked: %v", seen)
	}
	if fake.headers[2].Get("Authorization") != "token minted" && fake.headers[2].Get("Authorization") != "Bearer minted" {
		t.Fatalf("poll authorization = %q", fake.headers[2].Get("Authorization"))
	}
}

// TestDefaultAllowlistPollsGitHubWithNoCodeWorkspace: a deployment that sets
// no ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST (and has no Code workspace)
// admits api.github.com and polls it.
func TestDefaultAllowlistPollsGitHubWithNoCodeWorkspace(t *testing.T) {
	allowed, err := egress.ParseExternalConditionAllowlist("")
	if err != nil || allowed != nil {
		t.Fatalf("default allowlist = %v %v", allowed, err)
	}
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		if strings.HasSuffix(request.URL.Path, "/status") {
			return 200, nil, map[string]any{"statuses": []any{}}
		}
		return 200, nil, map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 1, "name": "ci", "status": "queued"}}}
	}}
	client := newClient(allowed, nil, fake)
	source, err := SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "t"}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.Open(context.Background(), objectids.ProjectIDFromTestNumber(1), source, "owner/name")
	if err != nil {
		t.Fatalf("api.github.com refused by default: %v", err)
	}
	if _, _, _, err := session.Snapshot(context.Background(), testSHA, nil, nil); err != nil {
		t.Fatal(err)
	}
	if seen := fake.seen(); len(seen) != 2 || !strings.Contains(seen[0], "/repos/owner/name/commits/"+testSHA+"/check-runs") {
		t.Fatalf("calls = %v", seen)
	}
	// An operator's list replaces the default: a host it does not name is refused.
	narrowed, err := egress.ParseExternalConditionAllowlist("ghe.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newClient(narrowed, nil, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), source, "owner/name"); !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("api.github.com outside the operator's list = %v", err)
	}
	if _, err := egress.ParseExternalConditionAllowlist("not a host!"); err == nil {
		t.Fatal("a malformed allowlist was accepted")
	}
}

// TestSinglePageNotModifiedReusesTheLastState: a one-page list revalidates
// with its ETag and a 304 reuses it.
func TestSinglePageNotModifiedReusesTheLastState(t *testing.T) {
	fake := &fakeGitHub{}
	fake.reply = func(request *http.Request) (int, http.Header, any) {
		if request.Header.Get("If-None-Match") != "" {
			return http.StatusNotModified, http.Header{"Etag": {request.Header.Get("If-None-Match")}}, nil
		}
		if strings.HasSuffix(request.URL.Path, "/status") {
			return 200, http.Header{"Etag": {`"s"`}}, map[string]any{"statuses": []any{}}
		}
		return 200, http.Header{"Etag": {`"c"`}}, map[string]any{"total_count": 1,
			"check_runs": []any{map[string]any{"id": 1, "name": "ci", "status": "queued"}}}
	}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	first, etags, _, err := session.Snapshot(context.Background(), testSHA, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, _, answer, err := session.Snapshot(context.Background(), testSHA, etags, &first)
	if err != nil || !answer.NotModified || len(again.CheckRuns) != 1 || len(fake.seen()) != 4 {
		t.Fatalf("again = %+v %v calls %d", again, err, len(fake.seen()))
	}
}

// TestRefWithASlashIsEscapedOnce: feat/x is requested as feat%2Fx, never
// feat%252Fx (code review on #4126).
func TestRefWithASlashIsEscapedOnce(t *testing.T) {
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		if strings.Contains(request.URL.Path, "/rules/branches/") {
			return 200, nil, []any{}
		}
		return 200, nil, map[string]any{"sha": testSHA}
	}}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	if sha, _, err := session.Commit(context.Background(), "feat/x"); err != nil || sha != testSHA {
		t.Fatalf("commit = %s %v", sha, err)
	}
	if _, _, err := session.RequiredChecks(context.Background(), "release/1.0"); err != nil {
		t.Fatal(err)
	}
	seen := fake.seen()
	if seen[0] != "GET /api/v3/repos/owner/name/commits/feat%2Fx" || seen[1] != "GET /api/v3/repos/owner/name/rules/branches/release%2F1.0" {
		t.Fatalf("paths = %v", seen)
	}
}

// TestHeadSendsTheETagAndAnswers304WithoutASHA: the Inventory refresh poller
// asks for a branch head with If-None-Match; a 304 is "unchanged" and carries
// no SHA (#4213).
func TestHeadSendsTheETagAndAnswers304WithoutASHA(t *testing.T) {
	fake := &fakeGitHub{reply: func(request *http.Request) (int, http.Header, any) {
		if request.Header.Get("If-None-Match") == `"v1"` {
			return 304, http.Header{"Etag": {`"v1"`}}, nil
		}
		return 200, http.Header{"Etag": {`"v1"`}}, map[string]any{"sha": testSHA}
	}}
	session, err := testClient(t, fake).Open(context.Background(), objectids.ProjectIDFromTestNumber(1), tokenSource(t), "owner/name")
	if err != nil {
		t.Fatal(err)
	}
	sha, answer, err := session.Head(context.Background(), "main", "")
	if err != nil || sha != testSHA || answer.ETag != `"v1"` || answer.NotModified {
		t.Fatalf("first read = %q %+v %v", sha, answer, err)
	}
	sha, answer, err = session.Head(context.Background(), "main", `"v1"`)
	if err != nil || sha != "" || !answer.NotModified || answer.ETag != `"v1"` {
		t.Fatalf("conditional read = %q %+v %v", sha, answer, err)
	}
	if got := fake.headers[1].Get("If-None-Match"); got != `"v1"` {
		t.Fatalf("If-None-Match = %q", got)
	}
	fake.reply = func(*http.Request) (int, http.Header, any) { return 200, nil, map[string]any{"sha": "not-a-sha"} }
	if _, _, err := session.Head(context.Background(), "main", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a body without a commit SHA = %v", err)
	}
}

// A minted token no session will own is revoked with the token itself, on the
// host it was minted on, and a host the allowlist refuses is not called.
func TestRevokeTokenEndsAnUnusedAppToken(t *testing.T) {
	fake := &fakeGitHub{reply: func(*http.Request) (int, http.Header, any) { return 204, nil, nil }}
	client := testClient(t, fake)
	base, err := ParseBase("https://ghe.example/api/v3")
	if err != nil {
		t.Fatal(err)
	}
	client.RevokeToken(context.Background(), base, "minted")
	seen := fake.seen()
	if len(seen) != 1 || seen[0] != "DELETE /api/v3/installation/token" || fake.headers[0].Get("Authorization") != "Bearer minted" {
		t.Fatalf("calls %v", seen)
	}
	other, _ := ParseBase("https://elsewhere.example")
	client.RevokeToken(context.Background(), other, "minted")
	client.RevokeReadToken(context.Background(), "https://elsewhere.example", "minted")
	if len(fake.seen()) != 1 {
		t.Fatalf("a host outside the allowlist was called: %v", fake.seen())
	}
}

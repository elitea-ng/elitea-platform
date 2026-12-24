// Package githubci is the external-condition poller's GitHub reader
// (ADR-0045 Amendment 1, A1.3 and A1.4): outbound, read-only calls for one
// commit's check runs and combined status, a pull request's head, a ref's
// commit, and the required checks of a branch's rulesets. Nothing else.
//
//   - Every call goes through the egress guard of the surface
//     external_condition, on the host allowlist the Code workspace copy uses.
//   - Every call sends If-None-Match with the last ETag; an authorized 304
//     does not count against GitHub's primary rate limit.
//   - A GitHub App reads with an installation token minted for each poll,
//     narrowed to the repository and to the read permissions checks,
//     statuses, pull_requests and metadata, held in memory and revoked after
//     the poll. A token credential is used as is, for these reads only.
//   - The classic branch-protection endpoint is never called: it needs the
//     App's Administration read permission (least privilege, ADR-0044).
//   - No answer body is ever logged or returned in an error; only names,
//     states, conclusions and links are kept, never check output text.
package githubci

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubapp"
)

// Typed failures. A caller maps them; none carries GitHub's body.
var (
	// ErrInvalid is a malformed source, path or answer.
	ErrInvalid = errors.New("github ci read is invalid")
	// ErrCredentialUnsupported is a credential the poller cannot use:
	// anonymous, a user and password pair, or anything not a token or an App.
	ErrCredentialUnsupported = errors.New("github ci credential is unsupported")
	// ErrEgressRefused is a base the host allowlist refuses.
	ErrEgressRefused = errors.New("github ci host is not allowed")
	// ErrTransient is a network error or a 5xx: back off and keep waiting.
	ErrTransient = errors.New("github ci read is unavailable")
)

// HTTPError is a definite answer: 401, 403 (not a rate limit) or 404 (0
// when the App token mint answered it).
type HTTPError struct {
	Status int
	// Reason is not_installed (401), lacks_permission (403) or not_found (404).
	Reason string
}

func (e *HTTPError) Error() string { return "github ci read refused: " + e.Reason }

// RateLimitError is a 403 or 429 for a primary or secondary limit: wait
// until Until; never a failure of the wait.
type RateLimitError struct{ Until time.Time }

func (e *RateLimitError) Error() string { return "github ci read rate limited" }

// Rate is GitHub's rate-limit headers of one answer.
type Rate struct {
	Limit     int
	Remaining int
	Reset     time.Time
	Known     bool
}

// Credential is the toolkit's own credential (never a person's).
type Credential struct {
	token         string
	appID         string
	appPrivateKey string
}

// IsApp reports a GitHub App credential.
func (c Credential) IsApp() bool { return c.appID != "" }

// AppID is the App's id ("" for a token).
func (c Credential) AppID() string { return c.appID }

// Source is one toolkit configuration's GitHub: its API base, saved
// repository and credential.
type Source struct {
	Base       *url.URL
	Repository string
	Credential Credential
}

// Host is the API host[:port] of the source, lower case.
func (s Source) Host() string { return strings.ToLower(s.Base.Host) }

// APIPath is ” for github.com or /api/v3 for GitHub Enterprise Server.
func (s Source) APIPath() string { return strings.TrimSuffix(s.Base.Path, "/") }

// SourceFromSettings reads a GitHub toolkit's resolved settings (claim mode:
// secrets resolved) into a Source. It refuses an anonymous or basic
// credential with ErrCredentialUnsupported.
func SourceFromSettings(settings map[string]any) (Source, error) {
	configuration, ok := settings["github_configuration"].(map[string]any)
	if !ok {
		return Source{}, ErrInvalid
	}
	base, err := parseBase(configuration["base_url"])
	if err != nil {
		return Source{}, err
	}
	repository := ""
	if raw, ok := settings["repository"].(string); ok && raw != "" {
		if repository, err = normalizeRepository(raw); err != nil {
			return Source{}, err
		}
	}
	text := func(key string) (string, error) {
		value, present := configuration[key]
		if !present || value == nil {
			return "", nil
		}
		v, ok := value.(string)
		breaks := "\r\n\x00"
		if key == "app_private_key" {
			breaks = "\x00"
		}
		if !ok || len(v) > 64<<10 || strings.ContainsAny(v, breaks) {
			return "", ErrInvalid
		}
		return v, nil
	}
	var credential Credential
	if credential.token, err = text("access_token"); err != nil {
		return Source{}, err
	}
	if credential.appID, err = text("app_id"); err != nil {
		return Source{}, err
	}
	if credential.appPrivateKey, err = text("app_private_key"); err != nil {
		return Source{}, err
	}
	switch {
	case credential.token != "":
		credential.appID, credential.appPrivateKey = "", ""
	case credential.appID != "" && credential.appPrivateKey != "":
	default:
		// Anonymous, a user and password pair, or half an App.
		return Source{}, ErrCredentialUnsupported
	}
	return Source{Base: base, Repository: repository, Credential: credential}, nil
}

func parseBase(raw any) (*url.URL, error) {
	text, ok := raw.(string)
	if !ok || text == "" {
		text = "https://api.github.com"
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" ||
		(parsed.Path != "" && parsed.Path != "/" && parsed.Path != "/api/v3" && parsed.Path != "/api/v3/") {
		return nil, ErrInvalid
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	parsed.Host = strings.ToLower(parsed.Host)
	return parsed, nil
}

// normalizeRepository reads the saved value: owner/name, an https URL or a
// git@ address of one repository.
func normalizeRepository(value string) (string, error) {
	if len(value) > 512 || strings.ContainsAny(value, "\x00\r\n") {
		return "", ErrInvalid
	}
	repository := value
	if strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return "", ErrInvalid
		}
		repository = strings.Trim(parsed.Path, "/")
	} else if strings.HasPrefix(value, "git@") {
		_, path, ok := strings.Cut(strings.TrimPrefix(value, "git@"), ":")
		if !ok {
			return "", ErrInvalid
		}
		repository = path
	}
	repository = strings.TrimSuffix(repository, ".git")
	if !externalwait.ValidRepository(repository) {
		return "", ErrInvalid
	}
	return repository, nil
}

// DefaultAPIHost is GitHub's API host, on the poller's default allowlist.
const DefaultAPIHost = "api.github.com"

// Client dials GitHub through the external_condition egress guard.
type Client struct {
	// allowed is the operator's list (ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST);
	// nil keeps the default: api.github.com and the toolkit's own saved base
	// URL host, public addresses only.
	allowed *egresslib.Allowlist
	guard   *egress.Guard
	http    *http.Client
}

// NewClient builds the guarded client. allowed nil is the default
// allowlist; the guard then admits public addresses only.
func NewClient(allowed *egresslib.Allowlist) (*Client, error) {
	dial := allowed
	if dial == nil {
		var err error
		if dial, err = egress.ParseAllowlist(nil); err != nil {
			return nil, err
		}
	}
	guard := egress.NewForSurface(egress.SurfaceExternalCondition, dial)
	return newClient(allowed, guard, guard.Transport()), nil
}

func newClient(allowed *egresslib.Allowlist, guard *egress.Guard, transport http.RoundTripper) *Client {
	return &Client{allowed: allowed, guard: guard, http: &http.Client{Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrTransient }}}
}

// Allows reports whether the source's base is on the poller's allowlist:
// the operator's list when set, else api.github.com or the toolkit's own
// saved GitHub Enterprise Server base. A refusal raises the guard's egress
// signal for project.
func (c *Client) Allows(ctx context.Context, projectID objectids.ProjectID, source Source) bool {
	if c == nil || source.Base == nil || source.Base.Scheme != "https" {
		return false
	}
	if c.allowed == nil {
		// The default: GitHub's API host, or the GitHub Enterprise Server
		// host the toolkit itself saved. Only the toolkit's own base is ever
		// dialled, and the guard refuses private addresses.
		return true
	}
	if c.allowed.Allows(source.Base.String()) {
		return true
	}
	if c.guard != nil {
		c.guard.HostNotAllowed(egress.WithProject(ctx, projectID), source.Base.String())
	}
	return false
}

// Session is one poll's authority: a token, or an App installation token
// minted for this poll and revoked by Close.
type Session struct {
	client     *Client
	source     Source
	authorize  func(*http.Request)
	appToken   githubapp.Token
	repository string
}

// Open authorizes one poll of repository ("owner/name") with source's
// credential. A GitHub App mints a token narrowed to the repository and to
// githubapp.ReadChecksPermissions.
func (c *Client) Open(ctx context.Context, projectID objectids.ProjectID, source Source, repository string) (*Session, error) {
	if c == nil || source.Base == nil || !externalwait.ValidRepository(repository) {
		return nil, ErrInvalid
	}
	if !c.Allows(ctx, projectID, source) {
		return nil, ErrEgressRefused
	}
	session := &Session{client: c, source: source, repository: repository}
	if !source.Credential.IsApp() {
		if source.Credential.token == "" {
			return nil, ErrCredentialUnsupported
		}
		token := source.Credential.token
		session.authorize = func(request *http.Request) { request.Header.Set("Authorization", "token "+token) }
		return session, nil
	}
	owner, name, _ := strings.Cut(repository, "/")
	minted, err := githubapp.MintInstallationToken(ctx, c.http, source.Base, source.Credential.appID,
		source.Credential.appPrivateKey, owner, name, githubapp.ReadChecksPermissions(), time.Now())
	switch {
	case err == nil:
	case errors.Is(err, githubapp.ErrNotInstalled):
		return nil, &HTTPError{Reason: externalwait.ReasonNotInstalled}
	case errors.Is(err, githubapp.ErrLacksPermission):
		return nil, &HTTPError{Reason: externalwait.ReasonLacksPermission}
	case errors.Is(err, githubapp.ErrAuthentication):
		return nil, &HTTPError{Reason: externalwait.ReasonNotInstalled}
	case errors.Is(err, githubapp.ErrUnavailable):
		return nil, ErrTransient
	default:
		return nil, ErrInvalid
	}
	session.appToken = minted
	session.authorize = func(request *http.Request) { request.Header.Set("Authorization", minted.Authorization()) }
	return session, nil
}

// Close revokes an App token, best effort and bounded, even when the poll's
// context was cancelled.
func (s *Session) Close() {
	if s == nil || s.appToken.ExpiresAt().IsZero() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = githubapp.Revoke(ctx, s.client.http, s.source.Base, s.appToken)
	s.appToken = githubapp.Token{}
}

// Answer is the transport facts of one call.
type Answer struct {
	NotModified bool
	ETag        string
	Rate        Rate
}

const (
	acceptJSON   = "application/vnd.github+json"
	apiVersion   = "2022-11-28"
	userAgent    = "elitea-external-condition"
	maxPageBytes = 4 << 20
	// MaxCheckRunPages bounds one commit's check runs: 5 pages of 100.
	MaxCheckRunPages = 5
	checkRunsPerPage = 100
)

// get reads one path under /repos/{repository}/ with If-None-Match etag.
func (s *Session) get(ctx context.Context, path string, query url.Values, etag string, output any) (Answer, error) {
	endpoint := *s.source.Base
	// path is already escaped (a ref segment is url.PathEscape'd): the
	// decoded form goes to Path and the escaped one to RawPath, so a branch
	// such as feat/x is sent once-escaped (feat%2Fx), never twice.
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return Answer{}, ErrInvalid
	}
	prefix := s.source.APIPath() + "/repos/" + s.repository + "/"
	endpoint.Path = prefix + decoded
	endpoint.RawPath = prefix + path
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return Answer{}, ErrInvalid
	}
	request.Header.Set("Accept", acceptJSON)
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	request.Header.Set("User-Agent", userAgent)
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	s.authorize(request)
	response, err := s.client.http.Do(request)
	if err != nil {
		if errors.Is(err, egress.ErrDestinationRefused) {
			return Answer{}, ErrEgressRefused
		}
		return Answer{}, ErrTransient
	}
	defer func() { _ = response.Body.Close() }()
	answer := Answer{ETag: boundedETag(response.Header.Get("ETag")), Rate: readRate(response.Header)}
	switch {
	case response.StatusCode == http.StatusNotModified:
		answer.NotModified = true
		if answer.ETag == "" {
			answer.ETag = etag
		}
		return answer, nil
	case response.StatusCode == http.StatusOK:
	case response.StatusCode == http.StatusTooManyRequests ||
		(response.StatusCode == http.StatusForbidden && rateLimited(response.Header)):
		return answer, &RateLimitError{Until: rateLimitUntil(response.Header, time.Now())}
	case response.StatusCode == http.StatusUnauthorized:
		return answer, &HTTPError{Status: response.StatusCode, Reason: externalwait.ReasonNotInstalled}
	case response.StatusCode == http.StatusForbidden:
		return answer, &HTTPError{Status: response.StatusCode, Reason: externalwait.ReasonLacksPermission}
	case response.StatusCode == http.StatusNotFound:
		return answer, &HTTPError{Status: response.StatusCode, Reason: externalwait.ReasonNotFound}
	case response.StatusCode >= 500:
		return answer, ErrTransient
	default:
		return answer, ErrInvalid
	}
	if response.ContentLength > maxPageBytes {
		return answer, ErrInvalid
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPageBytes+1))
	if err != nil {
		return answer, ErrTransient
	}
	if len(body) > maxPageBytes || json.Unmarshal(body, output) != nil {
		return answer, ErrInvalid
	}
	return answer, nil
}

func boundedETag(etag string) string {
	if len(etag) > 256 || strings.ContainsAny(etag, "\r\n\x00") {
		return ""
	}
	return etag
}

func readRate(header http.Header) Rate {
	limit, errLimit := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	remaining, errRemaining := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	reset, errReset := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if errLimit != nil || errRemaining != nil || limit <= 0 {
		return Rate{}
	}
	rate := Rate{Limit: limit, Remaining: max(remaining, 0), Known: true}
	if errReset == nil && reset > 0 {
		rate.Reset = time.Unix(reset, 0).UTC()
	}
	return rate
}

// rateLimited is GitHub's primary limit (no requests left) or a secondary
// limit (a Retry-After): a wait, not a missing permission.
func rateLimited(header http.Header) bool {
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != ""
}

// rateLimitUntil is Retry-After, else the reset, else one minute.
func rateLimitUntil(header http.Header, now time.Time) time.Time {
	if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds >= 0 && seconds <= 24*3600 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > now.Unix() &&
		reset < now.Add(24*time.Hour).Unix() {
		return time.Unix(reset, 0).UTC()
	}
	return now.Add(time.Minute)
}

// PullHead is a pull request's head commit and base branch.
type PullHead struct {
	SHA        string
	BaseBranch string
	State      string
}

// PullRequest reads a pull request (GET /repos/{o}/{r}/pulls/{n}).
func (s *Session) PullRequest(ctx context.Context, number int64, etag string) (PullHead, Answer, error) {
	var body struct {
		State string `json:"state"`
		Head  struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	answer, err := s.get(ctx, "pulls/"+strconv.FormatInt(number, 10), nil, etag, &body)
	if err != nil || answer.NotModified {
		return PullHead{}, answer, err
	}
	if !externalwait.ValidSHA(body.Head.SHA) || body.Base.Ref == "" || len(body.Base.Ref) > 255 {
		return PullHead{}, answer, ErrInvalid
	}
	return PullHead{SHA: body.Head.SHA, BaseBranch: body.Base.Ref, State: body.State}, answer, nil
}

// Commit resolves a branch, a tag or a SHA to a commit SHA
// (GET /repos/{o}/{r}/commits/{ref}).
func (s *Session) Commit(ctx context.Context, ref string) (string, Answer, error) {
	var body struct {
		SHA string `json:"sha"`
	}
	answer, err := s.get(ctx, "commits/"+url.PathEscape(ref), nil, "", &body)
	if err != nil {
		return "", answer, err
	}
	if !externalwait.ValidSHA(body.SHA) {
		return "", answer, ErrInvalid
	}
	return body.SHA, answer, nil
}

// Head reads the head commit of a branch with a conditional request
// (GET /repos/{o}/{r}/commits/{ref}, If-None-Match: etag). A 304 answers an
// empty SHA with Answer.NotModified: the head is the one the etag was taken
// at, and the answer costs none of the credential's rate limit.
func (s *Session) Head(ctx context.Context, ref, etag string) (string, Answer, error) {
	var body struct {
		SHA string `json:"sha"`
	}
	answer, err := s.get(ctx, "commits/"+url.PathEscape(ref), nil, etag, &body)
	if err != nil || answer.NotModified {
		return "", answer, err
	}
	if !externalwait.ValidSHA(body.SHA) {
		return "", answer, ErrInvalid
	}
	return body.SHA, answer, nil
}

// RequiredChecks reads the checks the rulesets of branch require
// (GET /repos/{o}/{r}/rules/branches/{branch}). Classic branch protection
// is never read.
func (s *Session) RequiredChecks(ctx context.Context, branch string) ([]string, Answer, error) {
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredStatusChecks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	answer, err := s.get(ctx, "rules/branches/"+url.PathEscape(branch), nil, "", &rules)
	if err != nil {
		return nil, answer, err
	}
	seen := map[string]struct{}{}
	var names []string
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, check := range rule.Parameters.RequiredStatusChecks {
			if check.Context == "" || len(check.Context) > 1024 {
				continue
			}
			if _, dup := seen[check.Context]; !dup {
				seen[check.Context] = struct{}{}
				names = append(names, check.Context)
			}
		}
	}
	if len(names) > externalwait.MaxCheckNames*5 {
		names = names[:externalwait.MaxCheckNames*5]
	}
	return names, answer, nil
}

// ETags are the last ETag per call of one target.
type ETags map[string]string

// Snapshot reads one commit's check runs (filter=latest, at most 5 pages of
// 100) and its combined status. A 304 on a call reuses that part of last.
// It returns the answers' last rate facts.
func (s *Session) Snapshot(ctx context.Context, sha string, etags ETags, last *externalwait.Snapshot) (externalwait.Snapshot, ETags, Answer, error) {
	if !externalwait.ValidSHA(sha) {
		return externalwait.Snapshot{}, etags, Answer{}, ErrInvalid
	}
	next := ETags{}
	snapshot := externalwait.Snapshot{SHA: sha}
	var lastAnswer Answer
	// Only a one-page answer is revalidated with its ETag: a 304 on page 1
	// then stands for the whole list. A longer list is read in full, so a
	// stale page never mixes with fresh ones.
	singlePage := last != nil && !last.Truncated && len(last.CheckRuns) < checkRunsPerPage
	for page := 1; page <= MaxCheckRunPages; page++ {
		var body struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				HTMLURL    string `json:"html_url"`
			} `json:"check_runs"`
		}
		etag := ""
		if page == 1 && singlePage {
			etag = etags["check_runs"]
		}
		query := url.Values{"filter": {"latest"}, "per_page": {strconv.Itoa(checkRunsPerPage)}, "page": {strconv.Itoa(page)}}
		answer, err := s.get(ctx, "commits/"+sha+"/check-runs", query, etag, &body)
		lastAnswer = mergeRate(lastAnswer, answer)
		if err != nil {
			return externalwait.Snapshot{}, etags, answer, err
		}
		if page == 1 {
			next["check_runs"] = answer.ETag
		}
		if answer.NotModified {
			snapshot.CheckRuns = last.CheckRuns
			break
		}
		for _, run := range body.CheckRuns {
			snapshot.CheckRuns = append(snapshot.CheckRuns, externalwait.CheckRun{
				ID: run.ID, Name: run.Name, Status: run.Status, Conclusion: run.Conclusion, URL: run.HTMLURL})
		}
		if len(body.CheckRuns) < checkRunsPerPage || page*checkRunsPerPage >= body.TotalCount {
			break
		}
		if page == MaxCheckRunPages {
			snapshot.Truncated = true
		}
	}
	var status struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
		} `json:"statuses"`
	}
	answer, err := s.get(ctx, "commits/"+sha+"/status", url.Values{"per_page": {"100"}}, etags["status"], &status)
	if err != nil {
		return externalwait.Snapshot{}, etags, answer, err
	}
	lastAnswer = mergeRate(lastAnswer, answer)
	next["status"] = answer.ETag
	if answer.NotModified {
		if last == nil {
			return s.Snapshot(ctx, sha, nil, nil)
		}
		snapshot.Statuses = last.Statuses
	} else {
		for _, entry := range status.Statuses {
			snapshot.Statuses = append(snapshot.Statuses, externalwait.StatusContext{
				Context: entry.Context, State: entry.State, URL: entry.TargetURL})
		}
	}
	return snapshot, next, lastAnswer, nil
}

func mergeRate(earlier, later Answer) Answer {
	if !later.Rate.Known {
		later.Rate = earlier.Rate
	}
	return later
}

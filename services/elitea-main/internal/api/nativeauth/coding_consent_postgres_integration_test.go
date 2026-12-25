package nativeauth_test

// The consent of the project MCP server and of the model endpoint (ADR-0064
// Amendment 2, A2.1, A2.3, A2.4 and A2.8; issue 4274), with the real routes,
// the real store, the real consent of the coding resources and, at the end, the
// real /llm project edge over the real tables. The page of the administration
// endpoint is checked beside them: it keeps its text and its rules.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/codingconsent"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

var hiddenCSRF = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// codingConsentOf is the consent as the composition root builds it, over the
// pool of the stack that exists only after newStack.
type codingConsentOf struct{ f *codingFixture }

func (c codingConsentOf) real() domain.ResourceConsent {
	return codingconsent.New(adminmcp.Consent{Permissions: givenPermissions{&c.f.held}}, c.f.pool)
}
func (c codingConsentOf) KnownScope(scope string) bool { return c.real().KnownScope(scope) }
func (c codingConsentOf) Class(scopes []string) string { return c.real().Class(scopes) }
func (c codingConsentOf) Offer(ctx context.Context, resource domain.Resource, person auth.User) (domain.ResourceOffer, error) {
	return c.real().Offer(ctx, resource, person)
}

type codingFixture struct {
	*stack
	person auth.User
	held   []string
	// maxAge is Config.CodingConsentMaxAge.
	maxAge time.Duration
}

func newCodingFixture(t *testing.T, maxAge time.Duration) *codingFixture {
	t.Helper()
	f := &codingFixture{held: []string{tokenPermission(adminaccess.AreaPeopleAccess)}, maxAge: maxAge}
	f.stack = newStack(t, withFileClients(fileClient(), agentClient()),
		func(cfg *nativeapi.Config, store *domain.Config, _ *stackSetup) {
			store.Resources = domain.NewResources(testOrigin)
			store.Admission = domain.ResourceAdmissionFunc(func(context.Context, domain.Querier, domain.Resource, domain.ResourcePerson) error {
				return nil
			})
			cfg.Consent = codingConsentOf{f}
			cfg.CodingConsentMaxAge = func(context.Context) time.Duration { return maxAge }
			cfg.Authenticate = func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					next.ServeHTTP(w, r.WithContext(auth.ContextWithAuthenticatedUser(r.Context(), f.person, auth.AuthenticationSourceSession)))
				})
			}
		})
	id := strconvFormat(f.seedUser("coding@autotest.local"))
	f.person = auth.User{ID: id, UserID: id, Email: "coding@autotest.local", AuthType: "session",
		CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 1, BrowserSessionProvider: browsersession.ProviderOIDC,
		BrowserSessionAuthenticatedAt: time.Now().Add(-time.Minute), BrowserSessionAuthenticationProven: true}
	return f
}

func (f *codingFixture) userID() objectids.UserID {
	n, _ := objectids.Param[objectids.UserID](f.person.UserID)
	return n
}

// personalProject makes the person's own project, named as the platform names
// it, with the person as its member.
func (f *codingFixture) personalProject(id int64) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
		VALUES ($1::uuid, 'project_user_' || $3::text, $2::uuid, '{}', true)`, gid(id), f.userID(), f.person.UserID); err != nil {
		f.t.Fatalf("seed the personal project: %v", err)
	}
	f.role(id, f.userID(), "admin")
}

type codingConsentPage struct {
	page    *httptest.ResponseRecorder
	binder  *http.Cookie
	request string
	csrf    string
}

// open starts a sign-in for resource and opens its consent page.
func (f *codingFixture) open(resource string, overrides map[string]string) codingConsentPage {
	f.t.Helper()
	values := map[string]string{"client_id": agentClientID, "redirect_uri": agentRedirect, "resource": resource,
		"device_name": "", "platform": "", "client_version": ""}
	for name, value := range overrides {
		values[name] = value
	}
	start := f.do(http.MethodGet, authorizeQuery(values), nil, withHeader("User-Agent", "Mozilla/5.0 (X11; Linux x86_64)"))
	if start.Code != http.StatusFound || !strings.HasPrefix(start.Header().Get("Location"), nativeapi.ContinuePath) {
		f.t.Fatalf("authorize = %d %s", start.Code, start.Body.String())
	}
	c := codingConsentPage{binder: binderFrom(f.t, start)}
	c.page = f.do(http.MethodGet, start.Header().Get("Location"), nil, withCookies(c.binder))
	location, _ := url.Parse(start.Header().Get("Location"))
	c.request = location.Query().Get("request")
	if match := hiddenCSRF.FindStringSubmatch(c.page.Body.String()); match != nil {
		c.csrf = match[1]
	}
	return c
}

// answer posts the page's own form, with the fields in over written.
func (f *codingFixture) answer(c codingConsentPage, fields url.Values, options ...requestOption) *httptest.ResponseRecorder {
	f.t.Helper()
	form := url.Values{"request": {c.request}, "uid": {f.person.UserID}, "decision": {"allow"}, "device_name": {"My laptop"}}
	if c.csrf != "" {
		form.Set("csrf", c.csrf)
	}
	for name, values := range fields {
		form[name] = values
	}
	options = append([]requestOption{withCookies(c.binder), withHeader("Origin", testOrigin)}, options...)
	return f.do(http.MethodPost, nativeapi.DecisionPath, form, options...)
}

func (f *codingFixture) codes() int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_auth.native_authorizations WHERE code_hash IS NOT NULL`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *codingFixture) sessions() int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_auth.native_sessions`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// Each resource has its own paragraph, its scope lines (the two preselected
// ones and not the agents), the lifetime and an editable session name; the
// administration endpoint keeps its own words and takes no token.
func TestTheConsentPageSaysWhatEachResourceReaches(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.project(projectOne)
	f.role(projectOne, f.userID(), "editor")
	f.personalProject(3001)
	f.project(3002)
	f.role(3002, f.userID(), "editor")
	f.project(3003) // a project of someone else
	if _, err := f.pool.Exec(context.Background(), `UPDATE centry.project SET name = 'Hidden <b>' WHERE id = '`+gid(3003)+`'`); err != nil {
		t.Fatal(err)
	}

	project := f.open(projectOneResource, map[string]string{"scope": "project.mcp.tools"}).page.Body.String()
	for _, want := range []string{
		"the tools and agents of project project_1001", "list and call what your role in that project allows",
		`value="project.mcp.tools" checked>`, `value="project.mcp.agents">`,
		"up to 30 days of use", "14 days without use", "Settings, under Devices", `name="device_name"`, `value="Agent on Linux"`,
		"You will not see or copy a token", `name="csrf"`,
	} {
		if !strings.Contains(project, want) {
			t.Errorf("the project MCP page has no %q:\n%s", want, project)
		}
	}
	if strings.Contains(project, `value="project.mcp.agents" checked`) || strings.Contains(project, `name="project_id"`) ||
		strings.Contains(project, "administration of this deployment") {
		t.Errorf("the project MCP page preselects the agents, asks for a project or speaks of administration:\n%s", project)
	}

	model := f.open(modelResource, nil).page.Body.String()
	for _, want := range []string{"the model endpoint in your name", "billed to the project you choose", `value="llm.invoke" checked>`,
		"up to 30 days of use", `name="project_id"`, `<option value="00000000-0000-0000-0000-000000003001" selected>Your personal project</option>`,
		`<option value="00000000-0000-0000-0000-000000003002">project_3002</option>`, `<option value="00000000-0000-0000-0000-000000001001">project_1001</option>`, `name="csrf"`} {
		if !strings.Contains(model, want) {
			t.Errorf("the model page has no %q:\n%s", want, model)
		}
	}
	if strings.Contains(model, "Hidden") || strings.Contains(model, `value="project.mcp`) {
		t.Errorf("the model page offers a project of somebody else or a project scope:\n%s", model)
	}
	if strings.Index(model, `value="00000000-0000-0000-0000-000000003001"`) > strings.Index(model, `value="00000000-0000-0000-0000-000000001001"`) {
		t.Error("the personal project is not offered first")
	}

	admin := f.open(agentResource, nil).page.Body.String()
	if !strings.Contains(admin, "It asks to use the administration of this deployment in your name, with the permissions you choose below and never more than you hold.") ||
		strings.Contains(admin, `name="csrf"`) || strings.Contains(admin, `name="project_id"`) {
		t.Errorf("the administration page changed:\n%s", admin)
	}
	f.held = nil
	if body := f.open(agentResource, nil).page.Body.String(); !strings.Contains(body, "Your roles hold no administration area that a client can use, so there is nothing to approve.") ||
		strings.Contains(body, "native-consent-allow") {
		t.Errorf("the administration page with nothing to approve changed:\n%s", body)
	}
}

// A project that somebody else made with the name of the person's personal
// project, and added them to, is not shown as their personal project.
func TestAProjectWithThePersonalNameThatTheyDoNotOwnIsNotPersonal(t *testing.T) {
	f := newCodingFixture(t, 0)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
		VALUES ($2::uuid, 'project_user_' || $1::text, '00000000-0000-0000-0000-000000000001', '{}', true)`, f.person.UserID, gid(3501)); err != nil {
		t.Fatal(err)
	}
	f.role(3501, f.userID(), "editor")
	body := f.open(modelResource, nil).page.Body.String()
	if strings.Contains(body, "Your personal project") || !strings.Contains(body, `project_user_`+f.person.UserID+`</option>`) {
		t.Errorf("the page = %s", body)
	}
}

// A person who belongs to no project that can be billed cannot approve the
// model endpoint, and the page says why in its own words.
func TestTheModelEndpointNeedsAProjectToBill(t *testing.T) {
	f := newCodingFixture(t, 0)
	body := f.open(modelResource, nil).page.Body.String()
	if strings.Contains(body, "native-consent-allow") || !strings.Contains(body, "You do not belong to a project that can be billed") {
		t.Errorf("the page = %s", body)
	}
}

// The administration endpoint keeps its 15 minutes. The two coding resources use
// the deployment's window: 8 hours by default, never above 24, and never below
// the 15 minutes of the administration endpoint.
func TestTheRecentSignInWindowOfEachResource(t *testing.T) {
	for name, c := range map[string]struct {
		maxAge   time.Duration
		age      time.Duration
		resource string
		refused  bool
	}{
		"administration 20 minutes":               {0, 20 * time.Minute, agentResource, true},
		"administration 10 minutes":               {0, 10 * time.Minute, agentResource, false},
		"administration is not the coding window": {24 * time.Hour, 20 * time.Minute, agentResource, true},
		"project 20 minutes":                      {0, 20 * time.Minute, projectOneResource, false},
		"project 7 hours":                         {0, 7 * time.Hour, projectOneResource, false},
		"project 9 hours":                         {0, 9 * time.Hour, projectOneResource, true},
		"model 7 hours":                           {0, 7 * time.Hour, modelResource, false},
		"model 9 hours":                           {0, 9 * time.Hour, modelResource, true},
		"model lowered to 30 minutes, at 20":      {30 * time.Minute, 20 * time.Minute, modelResource, false},
		"model lowered to 30 minutes, at 45":      {30 * time.Minute, 45 * time.Minute, modelResource, true},
		"model raised past 24 hours, at 23":       {72 * time.Hour, 23 * time.Hour, modelResource, false},
		"model raised past 24 hours, at 25":       {72 * time.Hour, 25 * time.Hour, modelResource, true},
		"model lowered under 15 minutes, at 10":   {time.Minute, 10 * time.Minute, modelResource, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCodingFixture(t, c.maxAge)
			f.project(projectOne)
			f.role(projectOne, f.userID(), "editor")
			f.personalProject(3001)
			f.person.BrowserSessionAuthenticatedAt = time.Now().Add(-c.age)
			page := f.open(c.resource, nil).page
			refused := page.Code == http.StatusForbidden && strings.Contains(page.Body.String(), "native_auth.recent_sign_in_required")
			if refused != c.refused || (!refused && page.Code != http.StatusOK) {
				t.Errorf("page = %d (refused %v, want %v): %s", page.Code, refused, c.refused, page.Body.String())
			}
			if refused && !strings.Contains(page.Body.String(), "max_age="+strconv.Itoa(int(f.maxWindow(c.resource).Seconds()))) {
				t.Errorf("the way back does not ask for the window of the resource: %s", page.Body.String())
			}
		})
	}
}

func (f *codingFixture) maxWindow(resource string) time.Duration {
	switch {
	case resource == agentResource:
		return 15 * time.Minute
	case f.maxAge <= 0:
		return 8 * time.Hour
	}
	return min(max(f.maxAge, 15*time.Minute), 24*time.Hour)
}

// A session of the wrong kind is refused for the coding resources as for the
// administration endpoint, however recent the sign-in.
func TestACodingResourceRefusesASealedSession(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.person.CredentialKind = auth.CredentialKindSealed
	if page := f.open(modelResource, nil).page; page.Code != http.StatusForbidden || !strings.Contains(page.Body.String(), "native_auth.browser_session_refused") {
		t.Errorf("page = %d %s", page.Code, page.Body.String())
	}
	f.project(projectOne)
	f.role(projectOne, f.userID(), "editor")
	f.open(projectOneResource, nil)
	f.open(agentResource, nil)
	got := f.audit.actions()
	for _, want := range []string{"Model endpoint sign-in refused: browser_session_refused",
		"Project MCP server sign-in refused: browser_session_refused", "Administration MCP sign-in refused: browser_session_refused"} {
		if !slices.Contains(got, want) {
			t.Errorf("audit %v has no %q", got, want)
		}
	}
}

// The whole sign-in for the model endpoint: the chosen project is stored on the
// session, the person's own session name too, and the validator hands it to the
// edge.
func TestTheModelEndpointSignInStoresTheChosenProject(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.project(3002)
	f.role(3002, f.userID(), "editor")
	c := f.open(modelResource, nil)
	answer := f.answer(c, url.Values{"project_id": {"00000000-0000-0000-0000-000000003002"}, "scope": {"llm.invoke"}, "device_name": {"Work laptop"}})
	code := redirectValues(t, answer, agentRedirect).Get("code")
	status, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": modelResource})
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %+v", status, grant)
	}
	var name string
	var stored *string
	if err := f.pool.QueryRow(t.Context(), `SELECT device_name, default_project_id::text FROM elitea_auth.native_sessions WHERE id = $1::uuid`,
		grant.DeviceID).Scan(&name, &stored); err != nil {
		t.Fatal(err)
	}
	if name != "Work laptop" || stored == nil || *stored != gid(3002) {
		t.Fatalf("the session is %q with the default project %v", name, stored)
	}
	user, err := f.validatorOf(modelResource).Authenticate(t.Context(), grant.AccessToken)
	if err != nil || user.DefaultProjectID != objectids.ProjectIDFromTestNumber(3002) {
		t.Fatalf("the validator gave project %s, %v", user.DefaultProjectID, err)
	}

	// The project MCP server and the administration endpoint store none.
	f.project(projectOne)
	f.role(projectOne, f.userID(), "editor")
	p := f.open(projectOneResource, nil)
	code = redirectValues(t, f.answer(p, url.Values{"scope": {"project.mcp.tools"}}), agentRedirect).Get("code")
	if _, projectGrant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": projectOneResource}); projectGrant.DeviceID == "" {
		t.Fatal("the project MCP sign-in failed")
	} else if err := f.pool.QueryRow(t.Context(), `SELECT default_project_id::text FROM elitea_auth.native_sessions WHERE id = $1::uuid`,
		projectGrant.DeviceID).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("a project MCP session carries the default project %v, %v", stored, err)
	}
}

// What is posted is held to what the person holds: a project they do not belong
// to, a missing, repeated or made-up project, a scope that is not offered for
// the resource, and a chooser for a resource that has none. Nothing is issued
// and the request stays open for a right answer.
func TestAnAnswerIsHeldToWhatThePersonHolds(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.project(3003) // somebody else's
	f.project(3004)
	f.role(3004, f.userID(), "editor")
	if _, err := f.pool.Exec(t.Context(), `UPDATE centry.project SET suspended = true WHERE id = '`+gid(3004)+`'`); err != nil {
		t.Fatal(err)
	}
	f.project(projectOne)
	f.role(projectOne, f.userID(), "editor")
	for name, c := range map[string]struct {
		resource string
		fields   url.Values
		code     string
	}{
		"a project of somebody else":    {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000003003"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"a suspended project":           {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000003004"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"a project that does not exist": {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000098765"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"no project":                    {modelResource, url.Values{"project_id": nil, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"two projects":                  {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001", "00000000-0000-0000-0000-000000003003"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"a project that is no number":   {modelResource, url.Values{"project_id": {"3001 OR 1=1"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"a project too large":           {modelResource, url.Values{"project_id": {"99999999999999999999"}, "scope": {"llm.invoke"}}, "native_auth.invalid_target"},
		"a tampered scope":              {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke", "project.mcp.agents"}}, "native_auth.scope_refused"},
		"an administration scope":       {modelResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"admin:access:read"}}, "native_auth.scope_refused"},
		"a model scope on a project":    {projectOneResource, url.Values{"scope": {"llm.invoke"}}, "native_auth.scope_refused"},
		"a chooser on a project":        {projectOneResource, url.Values{"project_id": {"00000000-0000-0000-0000-000000001001"}, "scope": {"project.mcp.tools"}}, "native_auth.invalid_target"},
	} {
		t.Run(name, func(t *testing.T) {
			page := f.open(c.resource, nil)
			if page.csrf == "" {
				t.Fatalf("the page carries no token: %s", page.page.Body.String())
			}
			response := f.answer(page, c.fields)
			if response.Code != http.StatusForbidden || response.Header().Get("Location") != "" || !strings.Contains(response.Body.String(), c.code) {
				t.Errorf("answer = %d %q %s", response.Code, response.Header().Get("Location"), response.Body.String())
			}
			if f.codes() != 0 || f.sessions() != 0 {
				t.Errorf("something was issued: %d codes, %d sessions", f.codes(), f.sessions())
			}
		})
	}
	// The request stays open: a right answer is still accepted.
	page := f.open(modelResource, nil)
	f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003003"}, "scope": {"llm.invoke"}})
	redirectValues(t, f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke"}}), agentRedirect)
}

// An answer that is not the page's own is refused for the coding resources and
// issues nothing: no token, a token of another page, of another browser session
// or of nobody, a missing or foreign Origin. The administration endpoint keeps
// the rules it had.
func TestTheAnswerToACodingConsentMustBeThePages(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	fields := url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke"}}
	refused := func(name string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusForbidden || response.Header().Get("Location") != "" {
			t.Errorf("%s: %d %q %s", name, response.Code, response.Header().Get("Location"), response.Body.String())
		}
	}

	page := f.open(modelResource, nil)
	other := f.open(modelResource, nil)
	if page.csrf == "" || page.csrf == other.csrf {
		t.Fatal("two pages carry the same token, or none")
	}
	noToken := page
	noToken.csrf = ""
	refused("no token", f.answer(noToken, fields))
	refused("an empty token", f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke"}, "csrf": {""}}))
	refused("a made-up token", f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke"}, "csrf": {strings.Repeat("a", 64)}}))
	foreign := page
	foreign.csrf = other.csrf
	refused("the token of another page", f.answer(foreign, fields))
	refused("two tokens", f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003001"}, "scope": {"llm.invoke"}, "csrf": {page.csrf, page.csrf}}))
	refused("a refused cancel", f.answer(foreign, url.Values{"decision": {"deny"}}))
	// The token of another browser: its binder cookie is another.
	elsewhere := f.open(modelResource, nil)
	mixed := page
	mixed.binder = elsewhere.binder
	// The binder is the first rule: another browser's cookie is not this
	// request's, so the answer is turned away before the token is looked at.
	if response := f.answer(mixed, fields); response.Code != http.StatusBadRequest || response.Header().Get("Location") != "" {
		t.Errorf("a binder of another browser: %d %q", response.Code, response.Header().Get("Location"))
	}

	f.person.BrowserSessionRef = 2
	refused("another browser session", f.answer(page, fields))
	f.person.BrowserSessionRef = 1

	refused("no Origin", f.answer(page, fields, func(r *http.Request) { r.Header.Del("Origin") }))
	refused("a foreign Origin", f.answer(page, fields, withHeader("Origin", "https://evil.example.test")))
	refused("a null Origin", f.answer(page, fields, withHeader("Origin", "null")))
	if f.codes() != 0 || f.sessions() != 0 {
		t.Fatalf("something was issued: %d codes, %d sessions", f.codes(), f.sessions())
	}
	redirectValues(t, f.answer(page, fields), agentRedirect)

	// The administration endpoint is held to its own rules: the page carries no
	// token, and an answer without one is still accepted.
	admin := f.open(agentResource, nil)
	if admin.csrf != "" {
		t.Fatal("the administration page carries a coding token")
	}
	redirectValues(t, f.answer(admin, url.Values{"scope": {adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)}}), agentRedirect)
}

// An answer that has to be corrected is shown again with what the person chose,
// the project included, and with a new token that works.
func TestACorrectedAnswerKeepsTheChosenProject(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.project(3002)
	f.role(3002, f.userID(), "editor")
	page := f.open(modelResource, nil)
	response := f.answer(page, url.Values{"project_id": {"00000000-0000-0000-0000-000000003002"}, "scope": {"llm.invoke"}, "device_name": {""}})
	body := response.Body.String()
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter a session name") ||
		!strings.Contains(body, `<option value="00000000-0000-0000-0000-000000003002" selected>`) || strings.Contains(body, `<option value="00000000-0000-0000-0000-000000003001" selected>`) {
		t.Fatalf("answer = %d %s", response.Code, body)
	}
	again := page
	again.csrf = hiddenCSRF.FindStringSubmatch(body)[1]
	redirectValues(t, f.answer(again, url.Values{"project_id": {"00000000-0000-0000-0000-000000003002"}, "scope": {"llm.invoke"}}), agentRedirect)
}

// The person leaves the project between consent and the exchange of the code:
// no session is made.
func TestAProjectLeftBeforeTheExchangeMakesNoSession(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.project(3002)
	f.role(3002, f.userID(), "editor")
	code := redirectValues(t, f.answer(f.open(modelResource, nil), url.Values{"project_id": {"00000000-0000-0000-0000-000000003002"}, "scope": {"llm.invoke"}}), agentRedirect).Get("code")
	f.role(3002, f.userID(), "")
	status, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": modelResource})
	if status != http.StatusBadRequest || grant.Error != "invalid_target" || f.sessions() != 0 {
		t.Fatalf("exchange = %d %+v, %d sessions", status, grant, f.sessions())
	}
}

// The default project is read again on every call, over the real tables. A
// header wins for a project the person belongs to; a project the person left, or
// that was suspended, or that was deleted after sign-in refuses the call with the
// registered code and is never replaced by the personal project.
func TestTheDefaultProjectIsCheckedAgainOnEveryCall(t *testing.T) {
	f := newCodingFixture(t, 0)
	f.personalProject(3001)
	f.project(3002)
	f.role(3002, f.userID(), "editor")
	f.project(3003)
	f.role(3003, f.userID(), "editor")
	code := redirectValues(t, f.answer(f.open(modelResource, nil), url.Values{"project_id": {"00000000-0000-0000-0000-000000003002"}, "scope": {"llm.invoke"}}), agentRedirect).Get("code")
	_, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": modelResource})

	personal := &countingPersonal{id: objectids.ProjectIDFromTestNumber(3001)}
	edge := apimw.Project(apimw.ProjectConfig{Resolver: personal, PublicProjectID: objectids.ProjectIDFromTestNumber(1), Membership: apimw.NewProjectMembership(f.pool)})
	call := func(header string) (status int, billed string, refusal string) {
		user, err := f.validatorOf(modelResource).Authenticate(t.Context(), grant.AccessToken)
		if err != nil {
			t.Fatalf("the token is refused: %v", err)
		}
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		if header != "" {
			request.Header.Set(apimw.HeaderProjectSelector, header)
		}
		request = request.WithContext(auth.ContextWithAuthenticatedUser(request.Context(), user, auth.AuthenticationSourceToken))
		recorder := httptest.NewRecorder()
		edge(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project, _ := apimw.ProjectFromContext(r.Context())
			billed = project.ProjectID.String()
		})).ServeHTTP(recorder, request)
		return recorder.Code, billed, recorder.Body.String()
	}

	if status, billed, _ := call(""); status != http.StatusOK || billed != gid(3002) {
		t.Fatalf("no header: %d billed %s; want the chosen project 3002, not the personal 3001", status, billed)
	}
	if status, billed, _ := call(gid(3003)); status != http.StatusOK || billed != gid(3003) {
		t.Fatalf("a header of a member project: %d billed %s", status, billed)
	}
	f.project(3009) // not a member
	if status, billed, _ := call(gid(3009)); status != http.StatusOK || billed != gid(3002) {
		t.Fatalf("a header of a foreign project: %d billed %s; want the default 3002", status, billed)
	}
	if personal.called {
		t.Fatal("the personal project was asked for while a default project was usable")
	}

	unavailable := func(step string) {
		t.Helper()
		for _, header := range []string{"", gid(3003)} {
			status, billed, body := call(header)
			if status != http.StatusForbidden || billed != "" || !strings.Contains(body, string(faults.NativeAuthDefaultProjectUnavailable)) || personal.called {
				t.Errorf("%s (header %q): status %d billed %s personal lookup %v: %s", step, header, status, billed, personal.called, body)
			}
		}
	}
	f.role(3002, f.userID(), "")
	unavailable("the person left the project")
	f.role(3002, f.userID(), "editor")
	if status, billed, _ := call(""); status != http.StatusOK || billed != gid(3002) {
		t.Fatalf("a person who joined again: %d billed %s", status, billed)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE centry.project SET suspended = true WHERE id = '`+gid(3002)+`'`); err != nil {
		t.Fatal(err)
	}
	unavailable("the project was suspended")
	if _, err := f.pool.Exec(t.Context(), `UPDATE centry.project SET suspended = false, create_success = false WHERE id = '`+gid(3002)+`'`); err != nil {
		t.Fatal(err)
	}
	unavailable("the project is not provisioned")
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM public.auth_core__project_user_role WHERE project_id = '`+gid(3002)+`'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM centry.project WHERE id = '`+gid(3002)+`'`); err != nil {
		t.Fatal(err)
	}
	unavailable("the project was deleted")
}

type countingPersonal struct {
	id     objectids.ProjectID
	called bool
}

func (c *countingPersonal) PersonalProjectID(context.Context, string) (objectids.ProjectID, error) {
	c.called = true
	return c.id, nil
}

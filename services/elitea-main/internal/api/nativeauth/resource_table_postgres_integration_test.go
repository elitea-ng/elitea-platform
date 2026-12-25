package nativeauth_test

// The resource table (ADR-0064 Amendment 2, A2.1 and A2.5; issue 4270): three
// audiences with their own lifetimes, a token that is accepted only at the
// resource it names, and a project MCP session that stays in its project.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	projectOne = 1001
	projectTwo = 1002

	projectOneResource = testOrigin + "/app/00000000-0000-0000-0000-000000001001/mcp"
	projectTwoResource = testOrigin + "/app/00000000-0000-0000-0000-000000001002/mcp"
	// missingProjectResource names a project that does not exist.
	missingProjectResource = testOrigin + "/app/00000000-0000-0000-0000-000000001999/mcp"
	modelResource          = testOrigin + "/llm"
)

// codingStack is the stack with every resource of the table admitted by the
// composed admission, so that what these tests refuse is refused by the table
// and the project rules alone.
func codingStack(t *testing.T, options ...func(*domain.Config)) *stack {
	return newStack(t, withFileClients(fileClient(), agentClient()),
		func(_ *nativeapi.Config, cfg *domain.Config, _ *stackSetup) {
			cfg.Resources = domain.NewResources(testOrigin)
			cfg.Admission = domain.ResourceAdmissionFunc(func(context.Context, domain.Querier, domain.Resource, domain.ResourcePerson) error {
				return nil
			})
			for _, option := range options {
				option(cfg)
			}
		})
}

func (s *stack) project(id int64) {
	s.t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
		VALUES ($1::uuid, 'project_' || ($2::bigint)::text, '00000000-0000-0000-0000-000000000001', '{}', true)`, gid(id), id); err != nil {
		s.t.Fatalf("seed project %d: %v", id, err)
	}
}

// role gives the person the role (by name) in the project, as its only one.
func (s *stack) role(projectID int64, userID objectids.UserID, name string) {
	s.t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`,
		gid(projectID), userID); err != nil {
		s.t.Fatalf("clear roles: %v", err)
	}
	if name == "" {
		return
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO public.auth_core__project_role (project_id, name)
		SELECT $1::uuid, $2::text WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__project_role WHERE project_id = $1::uuid AND name = $2::text)`,
		gid(projectID), name); err != nil {
		s.t.Fatalf("seed role: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT $1::uuid, $2::uuid, id FROM public.auth_core__project_role WHERE project_id = $1::uuid AND name = $3::text`,
		gid(projectID), userID, name); err != nil {
		s.t.Fatalf("seed membership: %v", err)
	}
}

func (s *stack) validatorOf(uri string) *domain.ResourceValidator {
	resource, ok := domain.NewResources(testOrigin).Lookup(uri)
	if !ok {
		s.t.Fatalf("%q is no resource", uri)
	}
	validator := domain.NewResourceValidator(s.pool, s.registry, resource)
	validator.SetClock(s.clock)
	return validator
}

// signInFor approves and exchanges a sign-in for a resource.
func (s *stack) signInFor(userID objectids.UserID, resource string) agentTokens {
	s.t.Helper()
	status, grant := s.agentToken(map[string]string{"grant_type": "authorization_code",
		"code": s.approve(userID, agentClientID, agentRedirect, resource, agentScope), "resource": resource})
	if status != http.StatusOK {
		s.t.Fatalf("sign-in for %s = %d %+v", resource, status, grant)
	}
	return grant
}

type sessionRow struct {
	resource     string
	scopes       []string
	idleSeconds  int64
	createdAt    time.Time
	expiresAt    *time.Time
	revokeReason *string
}

func (s *stack) sessionRow(deviceID string) sessionRow {
	s.t.Helper()
	var row sessionRow
	if err := s.pool.QueryRow(context.Background(), `
		SELECT COALESCE(resource, ''), scopes, idle_timeout_seconds, created_at, expires_at, revoke_reason
		FROM elitea_auth.native_sessions WHERE id = $1`, deviceID).Scan(
		&row.resource, &row.scopes, &row.idleSeconds, &row.createdAt, &row.expiresAt, &row.revokeReason); err != nil {
		s.t.Fatalf("read session: %v", err)
	}
	return row
}

func TestEachResourceHasItsOwnLifetimesAndTheApplicationsAreUntouched(t *testing.T) {
	s := codingStack(t)
	userID := s.seedUser("lifetimes@autotest.local")
	s.project(projectOne)
	s.role(projectOne, userID, "editor")

	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		resource string
		access   time.Duration
		idle     time.Duration
		cap      time.Duration
	}{
		// Unchanged since the administration endpoint was the only resource.
		"administration": {agentResource, 10 * time.Minute, 8 * time.Hour, 8 * time.Hour},
		"project":        {projectOneResource, 15 * time.Minute, 14 * day, 30 * day},
		"model":          {modelResource, 15 * time.Minute, 14 * day, 30 * day},
	} {
		grant := s.signInFor(userID, c.resource)
		row := s.sessionRow(grant.DeviceID)
		if time.Duration(grant.ExpiresIn)*time.Second != c.access || time.Duration(grant.RefreshIn)*time.Second != c.idle {
			t.Errorf("%s: the answer says %ds and %ds", name, grant.ExpiresIn, grant.RefreshIn)
		}
		if row.resource != c.resource || time.Duration(row.idleSeconds)*time.Second != c.idle ||
			row.expiresAt == nil || row.expiresAt.Sub(row.createdAt) != c.cap {
			t.Errorf("%s: the session row is %+v, want %s idle and %s cap", name, row, c.idle, c.cap)
		}
	}

	// An application session does not change at all: the configured access
	// token and idle time, no cap and no audience.
	recorder, app := s.token(map[string][]string{"grant_type": {"authorization_code"}, "redirect_uri": {testRedirect},
		"client_id": {testClientID}, "code_verifier": {testVerifier}, "code": {s.signIn(userID, "lifetimes@autotest.local")}})
	if recorder.Code != http.StatusOK || app.ExpiresIn != 900 {
		t.Fatalf("an app sign-in = %d %s", recorder.Code, recorder.Body.String())
	}
	row := s.sessionRow(app.DeviceID)
	if row.resource != "" || len(row.scopes) != 0 || row.expiresAt != nil || time.Duration(row.idleSeconds)*time.Second != 720*time.Hour {
		t.Fatalf("the app session row is %+v", row)
	}
}

func TestAnAdministrationSessionKeepsItsTenMinutesAndEightHoursWhateverIsConfigured(t *testing.T) {
	resources, err := domain.NewResourcesWithLifetimes(testOrigin, map[domain.ResourceKind]domain.ResourceLifetimes{
		domain.ResourceProjectMCP: {Access: 30 * time.Minute, Session: 90 * 24 * time.Hour},
		domain.ResourceModel:      {Access: 30 * time.Minute, Session: 90 * 24 * time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := codingStack(t, func(cfg *domain.Config) { cfg.Resources = resources })
	userID := s.seedUser("admin-lifetimes@autotest.local")
	grant := s.signInFor(userID, agentResource)
	row := s.sessionRow(grant.DeviceID)
	if grant.ExpiresIn != 600 || grant.RefreshIn != 8*3600 || row.idleSeconds != 8*3600 ||
		row.expiresAt == nil || row.expiresAt.Sub(row.createdAt) != 8*time.Hour {
		t.Fatalf("an administration session = %+v %+v", grant, row)
	}
	model := s.signInFor(userID, modelResource)
	if model.ExpiresIn != 1800 || s.sessionRow(model.DeviceID).expiresAt.Sub(s.sessionRow(model.DeviceID).createdAt) != 90*24*time.Hour {
		t.Fatalf("a configured model session = %+v", model)
	}
}

func TestATokenIsAcceptedOnlyAtTheResourceItNames(t *testing.T) {
	s := codingStack(t)
	userID := s.seedUser("audience@autotest.local")
	s.project(projectOne)
	s.project(projectTwo)
	s.role(projectOne, userID, "editor")
	s.role(projectTwo, userID, "editor")

	tokens := map[string]string{
		agentResource:      s.signInFor(userID, agentResource).AccessToken,
		projectOneResource: s.signInFor(userID, projectOneResource).AccessToken,
		projectTwoResource: s.signInFor(userID, projectTwoResource).AccessToken,
		modelResource:      s.signInFor(userID, modelResource).AccessToken,
	}
	for owner, token := range tokens {
		for resource := range tokens {
			_, err := s.validatorOf(resource).Authenticate(t.Context(), token)
			switch {
			case resource == owner && err != nil:
				t.Errorf("the token of %s at its own resource: %v", owner, err)
			case resource != owner && !errors.Is(err, domain.ErrWrongAudience):
				t.Errorf("the token of %s at %s: %v, want the wrong audience", owner, resource, err)
			}
		}
		// A resource of the table that nobody signed in for, and one that is no
		// resource, never accept it either.
		if _, err := s.validatorOf(testOrigin+"/app/00000000-0000-0000-0000-000000001003/mcp").Authenticate(t.Context(), token); !errors.Is(err, domain.ErrWrongAudience) {
			t.Errorf("the token of %s at another project: %v", owner, err)
		}
		if _, err := domain.NewResourceValidator(s.pool, s.registry, domain.Resource{}).Authenticate(t.Context(), token); err == nil {
			t.Errorf("a validator with no resource accepted the token of %s", owner)
		}
		// None of them is the token of an application.
		for _, path := range []string{"/api/v2/whoami", "/api/v2/gated", nativeapi.DevicesPath, "/api/v2/admin/native_devices/administration"} {
			response := s.do(http.MethodGet, path, nil, withHeader("Authorization", "Bearer "+token))
			if response.Code != http.StatusForbidden {
				t.Errorf("the token of %s on %s = %d %s", owner, path, response.Code, response.Body.String())
			}
		}
	}
	// A token of an application is not accepted at any of them either.
	app := s.exchange(s.signIn(userID, "audience@autotest.local"))
	for resource := range tokens {
		if _, err := s.validatorOf(resource).Authenticate(t.Context(), app.AccessToken); !errors.Is(err, domain.ErrWrongAudience) {
			t.Errorf("the token of an app at %s: %v", resource, err)
		}
	}
}

func TestAProjectSessionIsBoundToThePersonsProjectAndTheRoleIsReadAtEachCall(t *testing.T) {
	s := codingStack(t)
	userID := s.seedUser("member@autotest.local")
	s.project(projectOne)
	s.project(projectTwo)
	s.role(projectOne, userID, "editor")

	// A project the person does not belong to, and one that does not exist,
	// are refused the same way, and the code is not spent.
	var answers []agentTokens
	for _, resource := range []string{projectTwoResource, missingProjectResource} {
		code := s.approve(userID, agentClientID, agentRedirect, resource, agentScope)
		status, body := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": resource})
		if status != http.StatusBadRequest || body.Error != "invalid_target" || body.Code != "native_auth.invalid_target" || body.AccessToken != "" {
			t.Fatalf("%s = %d %+v", resource, status, body)
		}
		answers = append(answers, body)
	}
	if answers[0].Error != answers[1].Error || answers[0].Code != answers[1].Code {
		t.Errorf("a project of another person and a missing one answer differently: %+v and %+v", answers[0], answers[1])
	}

	grant := s.signInFor(userID, projectOneResource)
	validator := s.validatorOf(projectOneResource)
	user, err := validator.Authenticate(t.Context(), grant.AccessToken)
	if err != nil || user.ProjectID != gid(projectOne) || !slices.Equal(user.Roles, []string{"editor"}) ||
		user.CredentialKind != auth.CredentialKindMCP || !slices.Equal(user.CredentialScopes, []string{agentScope}) {
		t.Fatalf("principal = %+v, %v", user, err)
	}

	// The role is read at the call: a change is seen by the very next one.
	s.role(projectOne, userID, "viewer")
	if user, err := validator.Authenticate(t.Context(), grant.AccessToken); err != nil || !slices.Equal(user.Roles, []string{"viewer"}) {
		t.Fatalf("after the role changed: %+v, %v", user, err)
	}
	// A person who left the project reaches nothing with the same token, and
	// the answer is the one that makes the client refresh, not a wipe.
	s.role(projectOne, userID, "")
	if _, err := validator.Authenticate(t.Context(), grant.AccessToken); !errors.Is(err, domain.ErrProjectAccessLost) ||
		errors.Is(err, auth.ErrDeviceRevoked) || !errors.Is(err, auth.ErrCredentialRejected) {
		t.Fatalf("after the person left: %v", err)
	}
	if status, body := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken,
		"resource": projectOneResource}); status != http.StatusBadRequest || body.Error != "invalid_target" {
		t.Fatalf("a refresh after the person left = %d %+v", status, body)
	}
	// The refusal neither spent the token nor ended the session: the person
	// comes back, and the session works again.
	s.role(projectOne, userID, "editor")
	status, again := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken,
		"resource": projectOneResource})
	if status != http.StatusOK {
		t.Fatalf("a refresh after the person came back = %d %+v", status, again)
	}
	if _, err := validator.Authenticate(t.Context(), again.AccessToken); err != nil {
		t.Fatalf("after the person came back: %v", err)
	}

	// A project that is suspended is no access either.
	if _, err := s.pool.Exec(t.Context(), `UPDATE centry.project SET suspended = true WHERE id = $1::uuid`, gid(projectOne)); err != nil {
		t.Fatal(err)
	}
	if _, err := validator.Authenticate(t.Context(), again.AccessToken); !errors.Is(err, domain.ErrProjectAccessLost) {
		t.Fatalf("a suspended project: %v", err)
	}
}

func TestARefreshKeepsTheResourceTheProjectAndTheCapAndNeverWidensThem(t *testing.T) {
	s := codingStack(t)
	userID := s.seedUser("refresh@autotest.local")
	s.project(projectOne)
	s.project(projectTwo)
	s.role(projectOne, userID, "editor")
	s.role(projectTwo, userID, "editor")

	grant := s.signInFor(userID, projectOneResource)
	before := s.sessionRow(grant.DeviceID)

	// The session cannot be moved to another resource or another project, by
	// leaving the resource out or by naming another one: even a project the
	// person belongs to. A refusal spends nothing.
	for _, resource := range []string{"-", "", projectTwoResource, modelResource, agentResource, testOrigin + "/app/00000000-0000-0000-0000-000000001003/mcp"} {
		status, body := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken, "resource": resource})
		if status != http.StatusBadRequest || body.Error != "invalid_target" || body.AccessToken != "" {
			t.Errorf("a refresh naming %q = %d %+v", resource, status, body)
		}
	}
	if after := s.sessionRow(grant.DeviceID); !sameSession(before, after) {
		t.Fatalf("a refused refresh changed the session: %+v -> %+v", before, after)
	}

	// Another spelling of the same resource is the same resource.
	status, second := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken,
		"resource": "HTTPS://ELITEA.example.test:443/app/00000000-0000-0000-0000-000000001001/mcp/"})
	if status != http.StatusOK || second.Scope != agentScope {
		t.Fatalf("a refresh with another spelling = %d %+v", status, second)
	}
	if after := s.sessionRow(grant.DeviceID); !sameSession(before, after) {
		t.Fatalf("a refresh changed the session: %+v -> %+v", before, after)
	}

	// A deployment that later allows longer sessions does not lengthen one
	// that exists: the cap and the idle time were stamped at the sign-in.
	wider, err := domain.NewResourcesWithLifetimes(testOrigin, map[domain.ResourceKind]domain.ResourceLifetimes{
		domain.ResourceProjectMCP: {Session: 90 * 24 * time.Hour, Idle: 90 * 24 * time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	widerConfig := s.store.Config()
	widerConfig.Resources = wider
	widerStore := domain.NewStore(s.pool, widerConfig)
	widerStore.SetClock(s.clock)
	s.advance(24 * time.Hour)
	refreshed, _, err := widerStore.Refresh(t.Context(), domain.RefreshRequest{
		RefreshToken: second.RefreshToken, ClientID: agentClientID, ClientActive: true, ClientKind: domain.KindMCP,
		Resource: projectOneResource,
	})
	if err != nil {
		t.Fatal(err)
	}
	if after := s.sessionRow(grant.DeviceID); !sameSession(before, after) {
		t.Fatalf("a deployment with longer lifetimes widened the session: %+v -> %+v", before, after)
	}
	if want := before.expiresAt.Sub(s.clock()); refreshed.RefreshExpiresIn > 14*24*time.Hour || refreshed.RefreshExpiresIn > want {
		t.Fatalf("the refresh promises %s of a session with %s left", refreshed.RefreshExpiresIn, want)
	}
	if refreshed.Resource != projectOneResource {
		t.Fatalf("the refresh answers for %q", refreshed.Resource)
	}
}

func sameSession(a, b sessionRow) bool {
	return a.resource == b.resource && slices.Equal(a.scopes, b.scopes) && a.idleSeconds == b.idleSeconds &&
		a.createdAt.Equal(b.createdAt) && ((a.expiresAt == nil) == (b.expiresAt == nil)) &&
		(a.expiresAt == nil || a.expiresAt.Equal(*b.expiresAt)) && (a.revokeReason == nil) == (b.revokeReason == nil)
}

func TestTheCapAndTheIdleTimeOfAProjectSessionEndIt(t *testing.T) {
	const day = 24 * time.Hour
	s := codingStack(t)
	userID := s.seedUser("cap@autotest.local")
	s.project(projectOne)
	s.role(projectOne, userID, "editor")

	// Kept alive by a refresh every ten days, the session ends at its cap.
	grant := s.signInFor(userID, projectOneResource)
	last := grant
	for range 2 {
		s.advance(10 * day)
		status, next := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": last.RefreshToken, "resource": projectOneResource})
		if status != http.StatusOK || next.ExpiresIn != 900 {
			t.Fatalf("refresh = %d %+v", status, next)
		}
		last = next
	}
	s.advance(10*day - 5*time.Minute)
	status, final := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": last.RefreshToken, "resource": projectOneResource})
	if status != http.StatusOK || final.ExpiresIn != 300 || final.RefreshIn != 300 {
		t.Fatalf("five minutes before the cap = %d %+v", status, final)
	}
	s.advance(5 * time.Minute)
	if _, err := s.validatorOf(projectOneResource).Authenticate(t.Context(), final.AccessToken); !errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatalf("at the cap: %v", err)
	}
	if status, _ := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": final.RefreshToken, "resource": projectOneResource}); status != http.StatusUnauthorized {
		t.Fatalf("a refresh at the cap = %d", status)
	}

	// Left alone for 14 days, the model session ends at its idle time.
	model := s.signInFor(userID, modelResource)
	s.advance(14*day - time.Second)
	if _, err := s.validatorOf(modelResource).Authenticate(t.Context(), model.AccessToken); !errors.Is(err, auth.ErrCredentialRejected) {
		t.Fatalf("an expired access token: %v", err)
	}
	s.advance(time.Second)
	if status, _ := s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": model.RefreshToken, "resource": modelResource}); status != http.StatusUnauthorized {
		t.Fatalf("a refresh after the idle time = %d", status)
	}
	if got := reason(s.family(model.DeviceID)); got != domain.ReasonExpired {
		t.Fatalf("revoke reason = %q", got)
	}
}

func TestTheEndpointsAcceptAnySpellingOfOneResourceAndNothingElse(t *testing.T) {
	s := codingStack(t)
	userID := s.seedUser("spelling@autotest.local")
	s.project(projectOne)
	s.role(projectOne, userID, "editor")

	approved := projectOneResource
	for _, spelling := range []string{approved, approved + "/", "HTTPS://Elitea.Example.Test/app/00000000-0000-0000-0000-000000001001/mcp", testOrigin + ":443/app/%300000000-0000-0000-0000-000000001001/mcp"} {
		code := s.approve(userID, agentClientID, agentRedirect, approved, agentScope)
		status, body := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": spelling})
		if status != http.StatusOK || body.Scope != agentScope {
			t.Errorf("spelling %q = %d %+v", spelling, status, body)
		}
		if row := s.sessionRow(body.DeviceID); row.resource != approved {
			t.Errorf("spelling %q stored %q, want the canonical %q", spelling, row.resource, approved)
		}
	}
	code := s.approve(userID, agentClientID, agentRedirect, approved, agentScope)
	for _, other := range []string{
		testOrigin + "/app/00000000-0000-0000-0000-000000001001/./mcp", testOrigin + "/app/00000000-0000-0000-0000-000000001002/../00000000-0000-0000-0000-000000001001/mcp", testOrigin + "/app/00000000-0000-0000-0000-000000001001%2Fmcp",
		testOrigin + "/app/000000000-0000-0000-0000-000000001001/mcp", testOrigin + "/APP/00000000-0000-0000-0000-000000001001/mcp", testOrigin + "/app/00000000-0000-0000-0000-000000001001/mcp?x=1", testOrigin + "/app/00000000-0000-0000-0000-000000001001/mcp#x",
		"http://elitea.example.test/app/00000000-0000-0000-0000-000000001001/mcp", "https://elitea.example.test.evil.test/app/00000000-0000-0000-0000-000000001001/mcp",
	} {
		status, body := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": other})
		if status != http.StatusBadRequest || body.Error != "invalid_target" {
			t.Errorf("%q = %d %+v", other, status, body)
		}
	}
	if status, _ := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": approved}); status != http.StatusOK {
		t.Fatalf("a refused spelling spent the code: %d", status)
	}
}

func TestTheTableOpensNoResourceByItself(t *testing.T) {
	// The administration endpoint is admitted, the others are not: as the
	// composition root composes it. A person who is a member of the project
	// gets no token for it.
	s := agentStack(t, nil)
	userID := s.seedUser("closed@autotest.local")
	s.project(projectOne)
	s.role(projectOne, userID, "admin")
	for _, resource := range []string{projectOneResource, modelResource} {
		code := s.approve(userID, agentClientID, agentRedirect, resource, agentScope)
		status, body := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": resource})
		if status != http.StatusBadRequest || body.Code != "native_auth.resource_disabled" || body.AccessToken != "" {
			t.Errorf("%s = %d %+v", resource, status, body)
		}
	}
	var sessions int
	if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM elitea_auth.native_sessions WHERE resource IS NOT NULL`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("sessions of a closed resource = %d, %v", sessions, err)
	}
	// With no admission composed at all, nothing is admitted.
	bare := newStack(t, withFileClients(agentClient()), func(_ *nativeapi.Config, cfg *domain.Config, _ *stackSetup) {
		cfg.Resources = domain.NewResources(testOrigin)
	})
	bareUser := bare.seedUser("closed-bare@autotest.local")
	bare.project(projectOne)
	bare.role(projectOne, bareUser, "admin")
	if status, body := bare.agentToken(map[string]string{"grant_type": "authorization_code", "resource": projectOneResource,
		"code": bare.approve(bareUser, agentClientID, agentRedirect, projectOneResource, agentScope)}); status != http.StatusBadRequest ||
		body.Code != "native_auth.resource_disabled" {
		t.Fatalf("without an admission = %d %+v", status, body)
	}
}

// The idle time and the cap of a new coding session are the coding_clients
// section's at the moment it is made (A2.5, A2.11): a session made before a
// change keeps what it was made with, and the administration endpoint keeps its
// own.
func TestANewCodingSessionCarriesTheLifetimesOfTheSection(t *testing.T) {
	rows := platformconfig.Values{
		codingclients.KeyProjectMCPIdleDays: 3.0, codingclients.KeyProjectMCPSessionDays: 10.0,
		codingclients.KeyModelIdleDays: 5.0, codingclients.KeyModelSessionDays: 20.0,
	}
	codingclients.Wire(func(context.Context, codingclients.Querier) (platformconfig.Values, error) { return rows, nil },
		codingclients.Boot{}, nil)
	t.Cleanup(func() { codingclients.Wire(nil, codingclients.Boot{}, nil) })
	s := codingStack(t, func(cfg *domain.Config) { cfg.Lifetimes = codingclients.LifetimeSource{} })
	userID := s.seedUser("section-lifetimes@autotest.local")
	s.project(projectOne)
	s.role(projectOne, userID, "editor")

	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		resource  string
		idle, cap time.Duration
	}{
		"project":        {projectOneResource, 3 * day, 10 * day},
		"model":          {modelResource, 5 * day, 20 * day},
		"administration": {agentResource, 8 * time.Hour, 8 * time.Hour},
	} {
		grant := s.signInFor(userID, c.resource)
		row := s.sessionRow(grant.DeviceID)
		if time.Duration(row.idleSeconds)*time.Second != c.idle || row.expiresAt == nil || row.expiresAt.Sub(row.createdAt) != c.cap {
			t.Errorf("%s: the session row is %+v, want %s idle and %s cap", name, row, c.idle, c.cap)
		}
	}
	// A later change does not touch the session already made.
	before := s.signInFor(userID, modelResource)
	rows = platformconfig.Values{codingclients.KeyModelIdleDays: 1.0, codingclients.KeyModelSessionDays: 2.0}
	if row := s.sessionRow(before.DeviceID); time.Duration(row.idleSeconds)*time.Second != 5*day {
		t.Errorf("an earlier session changed with the section: %+v", row)
	}
	after := s.sessionRow(s.signInFor(userID, modelResource).DeviceID)
	if time.Duration(after.idleSeconds)*time.Second != day || after.expiresAt.Sub(after.createdAt) != 2*day {
		t.Errorf("a later session: %+v", after)
	}
}

// gid is the GUID text of the project with test number n.
func gid(n int64) string { return objectids.ProjectIDFromTestNumber(uint64(n)).String() }

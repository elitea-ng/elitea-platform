package api

// A fork writes into the target project, so it needs the create permission
// of what it writes, not fork.post alone (#4975). The permissions for the
// skills and toolkits that a body carries are checked in the handler and
// tested in internal/api/v2/eliteacore/fork_create_permissions_test.go. The default Viewer role
// holds fork.post and none of the create permissions (migration 0068).
//
// Each case runs the route that NewRouter builds. A refusal comes from a gate
// above the handler: the handlers here have no pool, so a request that passes
// the gates ends in the handler's own non-403 answer, and a request that
// does not pass never reaches it, so nothing is written.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	forkTargetProject    = "00000000-0000-0000-0000-000000000007"
	forkOtherProject     = "00000000-0000-0000-0000-000000000008"
	forkRoutePath        = "/api/v2/elitea_core/fork/prompt_lib/"
	forkToolkitRoutePath = "/api/v2/elitea_core/fork_toolkit/prompt_lib/"
	forkSkillRoutePath   = "/api/v2/elitea_core/attach_public_skill/prompt_lib/"
)

const forkAgentsOnlyBody = `{"applications":[{"name":"a"}]}`

// The permissions that each role holds in the target project. The viewer is
// the default Viewer role: reads, and fork.post, no create (0068).
var (
	forkViewerPermissions = []string{
		"models.applications.fork.post",
		"models.applications.applications.list",
		"models.applications.applications.details",
		"models.applications.skills.list",
		"models.applications.tools.list",
		"models.applications.export_import.export",
	}
	forkEditorPermissions = append(append([]string{}, forkViewerPermissions...),
		"models.applications.applications.create",
		"models.applications.skills.create",
		"models.applications.tools.create",
	)
	// A token scoped to the fork and to agents only.
	forkAgentTokenPermissions = []string{
		"models.applications.fork.post",
		"models.applications.applications.create",
	}
)

func forkRouteStatus(t *testing.T, granted []string, memberOf, method, path, body string) (int, string) {
	t.Helper()
	router := newEliteaCoreProjectScopeRouter(&memberOfProject{project: memberOf},
		fakePermissionResolver{granted: granted, forProject: memberOf})
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, testAuthHeader(request))
	return recorder.Code, recorder.Body.String()
}

func TestForkRouteNeedsTheCreatePermissionOfWhatItWrites(t *testing.T) {
	cases := []struct {
		name    string
		granted []string
		refused bool
	}{
		{"viewer", forkViewerPermissions, true},
		{"editor", forkEditorPermissions, false},
		{"agent token", forkAgentTokenPermissions, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := forkRouteStatus(t, tc.granted, forkTargetProject, http.MethodPost, forkRoutePath+forkTargetProject, forkAgentsOnlyBody)
			if tc.refused {
				if code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 before the handler; body=%s", code, body)
				}
				return
			}
			if code == http.StatusForbidden {
				t.Fatalf("status = 403, want the request to reach the handler; body=%s", body)
			}
		})
	}
}

func TestForkRouteRefusesAProjectTheCallerIsNotAMemberOf(t *testing.T) {
	code, body := forkRouteStatus(t, forkEditorPermissions, forkOtherProject, http.MethodPost, forkRoutePath+forkTargetProject, forkAgentsOnlyBody)
	if code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a non-member; body=%s", code, body)
	}
}

func TestForkRouteWithoutForkPermissionStaysRefused(t *testing.T) {
	granted := []string{"models.applications.applications.create"}
	code, body := forkRouteStatus(t, granted, forkTargetProject, http.MethodPost, forkRoutePath+forkTargetProject, forkAgentsOnlyBody)
	if code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 without fork.post; body=%s", code, body)
	}
}

func TestForkToolkitAndAttachSkillNeedTheCreatePermission(t *testing.T) {
	routes := []struct {
		name   string
		path   string
		create string
	}{
		{"fork_toolkit", forkToolkitRoutePath, "models.applications.tools.create"},
		{"attach_public_skill", forkSkillRoutePath, "models.applications.skills.create"},
	}
	for _, route := range routes {
		t.Run(route.name+" viewer", func(t *testing.T) {
			code, body := forkRouteStatus(t, forkViewerPermissions, forkTargetProject, http.MethodPost, route.path+forkTargetProject, `{}`)
			if code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 for a viewer; body=%s", code, body)
			}
		})
		t.Run(route.name+" agent token", func(t *testing.T) {
			code, body := forkRouteStatus(t, forkAgentTokenPermissions, forkTargetProject, http.MethodPost, route.path+forkTargetProject, `{}`)
			if code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 for a token without %s; body=%s", code, route.create, body)
			}
		})
		t.Run(route.name+" non-member", func(t *testing.T) {
			code, body := forkRouteStatus(t, forkEditorPermissions, forkOtherProject, http.MethodPost, route.path+forkTargetProject, `{}`)
			if code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 for a non-member; body=%s", code, body)
			}
		})
	}
}

// An editor passes both gates, so the route reaches its handler. fork_toolkit
// reads a body field first, so an empty body gives its own 400, not 403.
func TestForkToolkitAndAttachSkillLetAnEditorReachTheHandler(t *testing.T) {
	for _, path := range []string{forkToolkitRoutePath, forkSkillRoutePath} {
		code, body := forkRouteStatus(t, forkEditorPermissions, forkTargetProject, http.MethodPost, path+forkTargetProject, `{}`)
		if code == http.StatusForbidden {
			t.Fatalf("%s: status = 403 for an editor; body=%s", path, body)
		}
	}
}

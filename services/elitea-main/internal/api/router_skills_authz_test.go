package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

type skillsAuthzTokenValidator struct {
	tokens map[string]auth.User
}

func (v skillsAuthzTokenValidator) ValidateToken(_ context.Context, token string) (auth.User, error) {
	if u, ok := v.tokens[token]; ok {
		return u, nil
	}
	return auth.User{}, errors.New("unauthenticated")
}

var _ apimw.TokenValidator = skillsAuthzTokenValidator{}

type skillsAuthzPermissionResolver struct {
	// perms maps userID -> projectID -> granted permission list
	perms map[string]map[string][]string
}

func (r skillsAuthzPermissionResolver) ResolvePermissions(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
	byProject := r.perms[user.ID]
	if byProject == nil {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1)}, nil
	}
	return auth.PermissionResolution{
		UserID:      objectids.UserIDFromTestNumber(1),
		Permissions: byProject[projectID],
	}, nil
}

type authzSkillStubRepo struct {
	v2skills.Repository
}

func (authzSkillStubRepo) Get(_ context.Context, projectID, skillID string) (v2skills.Skill, error) {
	return v2skills.Skill{ID: skillID, ProjectID: projectID, Name: "demo-skill", Instructions: "hello"}, nil
}

func (authzSkillStubRepo) GetVersion(_ context.Context, projectID, skillID, versionID string) (v2skills.Skill, error) {
	return v2skills.Skill{
		ID: skillID, ProjectID: projectID, Name: "demo-skill", Instructions: "hello",
		VersionDetails: &v2skills.SkillVersion{ID: versionID, Name: "v1", Instructions: "hello"},
	}, nil
}

func (authzSkillStubRepo) GetByName(_ context.Context, _, _ string) (v2skills.Skill, bool, error) {
	return v2skills.Skill{}, false, nil
}

func (authzSkillStubRepo) Create(_ context.Context, projectID string, skill v2skills.Skill) (v2skills.Skill, error) {
	skill.ID = "42"
	skill.ProjectID = projectID
	return skill, nil
}

func (authzSkillStubRepo) ListVersionFiles(_ context.Context, _, _, _ string) ([]v2skills.SkillFileEntry, error) {
	return []v2skills.SkillFileEntry{}, nil
}

func (authzSkillStubRepo) GetVersionFile(_ context.Context, _, _, _, path string) (v2skills.SkillFileEntry, []byte, error) {
	item, err := v2skills.BuildSkillFileEntry(path, []byte("# ok\n"))
	return item.Entry, item.Data, err
}

func (authzSkillStubRepo) PutVersionFile(_ context.Context, _, _, _, path string, data []byte) (v2skills.SkillFileEntry, error) {
	item, err := v2skills.BuildSkillFileEntry(path, data)
	return item.Entry, err
}

func (authzSkillStubRepo) RenameVersionFile(_ context.Context, _, _, _, _, newPath string) (v2skills.SkillFileEntry, error) {
	item, err := v2skills.BuildSkillFileEntry(newPath, []byte("# ok\n"))
	return item.Entry, err
}

func (authzSkillStubRepo) DeleteVersionFile(_ context.Context, _, _, _, _ string) error {
	return nil
}

func (authzSkillStubRepo) ImportSkillPackage(_ context.Context, projectID string, _ objectids.UserID, pkg v2skills.SkillPackageImport) (v2skills.Skill, error) {
	return v2skills.Skill{
		ID:          "42",
		ProjectID:   projectID,
		Name:        pkg.Name,
		Description: pkg.Description,
		VersionDetails: &v2skills.SkillVersion{
			ID:           "142",
			Name:         "base",
			Instructions: pkg.Instructions,
		},
	}, nil
}

func (authzSkillStubRepo) ImportPluginPackages(_ context.Context, projectID string, _ objectids.UserID, pkgs []v2skills.SkillPackageImport) ([]v2skills.Skill, error) {
	out := make([]v2skills.Skill, len(pkgs))
	for i, p := range pkgs {
		out[i] = v2skills.Skill{ID: "50", ProjectID: projectID, Name: p.Name}
	}
	return out, nil
}

func (authzSkillStubRepo) ExportVersionPackage(_ context.Context, projectID, skillID, versionID string) (v2skills.SkillExportPackage, error) {
	return v2skills.SkillExportPackage{
		Skill: v2skills.Skill{
			ID:           skillID,
			ProjectID:    projectID,
			Name:         "demo-skill",
			Description:  "desc",
			Instructions: "# Hi\n",
			VersionDetails: &v2skills.SkillVersion{
				ID:           versionID,
				Name:         "base",
				Instructions: "# Hi\n",
			},
		},
	}, nil
}

var _ v2skills.PackageFileRepository = authzSkillStubRepo{}

func TestSkillsPackageRoutes_AuthorizationMatrix(t *testing.T) {
	allPerms := []string{
		"models.applications.skills.list",
		"models.applications.skills.details",
		"models.applications.skills.create",
		"models.applications.skills.update",
		"models.applications.skills.delete",
		"models.applications.skills.export",
	}

	sessionStore := &routeTestSessions{rows: map[string]browsersession.Session{}}
	sessionManager, err := browsersession.NewManager(sessionStore, browsersession.Policy{
		IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ownerSession, err := sessionManager.Create(context.Background(), browsersession.NewSession{
		UserID: objectids.UserIDFromTestNumber(101), Email: "owner@example.test", Provider: browsersession.ProviderOIDC,
	})
	if err != nil {
		t.Fatalf("session Create: %v", err)
	}
	foreignSession, err := sessionManager.Create(context.Background(), browsersession.NewSession{
		UserID: objectids.UserIDFromTestNumber(103), Email: "foreign@example.test", Provider: browsersession.ProviderOIDC,
	})
	if err != nil {
		t.Fatalf("foreign session Create: %v", err)
	}

	router := NewRouter(RouterConfig{
		SessionSecret: "session-secret",
		SkillsRepo:    authzSkillStubRepo{},
		AuthValidator: skillsAuthzTokenValidator{
			tokens: map[string]auth.User{
				"owner-token":   {ID: "00000000-0000-0000-0000-000000000101", UserID: "00000000-0000-0000-0000-000000000101", Email: "owner@example.test", AuthType: "token"},
				"viewer-token":  {ID: "00000000-0000-0000-0000-000000000102", UserID: "00000000-0000-0000-0000-000000000102", Email: "viewer@example.test", AuthType: "token"},
				"foreign-token": {ID: "00000000-0000-0000-0000-000000000103", UserID: "00000000-0000-0000-0000-000000000103", Email: "foreign@example.test", AuthType: "token"},
				"outsider-tok":  {ID: "00000000-0000-0000-0000-000000000104", UserID: "00000000-0000-0000-0000-000000000104", Email: "outsider@example.test", AuthType: "token"},
			},
		},
		PrincipalValidator: activeRoutePrincipals{},
		Auth:               AuthDeps{SessionStore: sessionManager},
		ProjectPermissionResolver: skillsAuthzPermissionResolver{
			perms: map[string]map[string][]string{
				"00000000-0000-0000-0000-000000000101": {projectOf(7).String(): allPerms},
				"00000000-0000-0000-0000-000000000102": {projectOf(7).String(): {"models.applications.skills.details"}},
				"00000000-0000-0000-0000-000000000103": {projectOf(8).String(): allPerms},
				"00000000-0000-0000-0000-000000000104": {},
			},
		},
	})

	type endpointCase struct {
		name          string
		method        string
		path          string
		body          string
		ownerStatus   int
		viewerAllowed bool
	}

	endpoints := []endpointCase{
		{
			name:          "listFiles",
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/skill_files/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003",
			ownerStatus:   http.StatusOK,
			viewerAllowed: true,
		},
		{
			name:          "getFile",
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md",
			ownerStatus:   http.StatusOK,
			viewerAllowed: true,
		},
		{
			name:          "putFile",
			method:        http.MethodPut,
			path:          "/api/v2/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md",
			body:          `{"content":"# Updated"}`,
			ownerStatus:   http.StatusOK,
			viewerAllowed: false,
		},
		{
			name:          "renameFile",
			method:        http.MethodPatch,
			path:          "/api/v2/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md",
			body:          `{"new_path":"references/guide-v2.md"}`,
			ownerStatus:   http.StatusOK,
			viewerAllowed: false,
		},
		{
			name:          "deleteFile",
			method:        http.MethodDelete,
			path:          "/api/v2/elitea_core/skill_file/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003/references/guide.md",
			ownerStatus:   http.StatusOK,
			viewerAllowed: false,
		},
		{
			name:          "importSkill",
			method:        http.MethodPost,
			path:          "/api/v2/elitea_core/skill_import/prompt_lib/00000000-0000-0000-0000-000000000007",
			body:          `{"filename":"spec.md","content":"---\nname: authz-skill\ndescription: test\n---\nBody\n"}`,
			ownerStatus:   http.StatusCreated,
			viewerAllowed: false,
		},
		{
			name:          "exportSkill",
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/skill_export/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002",
			ownerStatus:   http.StatusOK,
			viewerAllowed: false,
		},
		{
			name:          "exportSkillVersion",
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/skill_export/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003",
			ownerStatus:   http.StatusOK,
			viewerAllowed: false,
		},
	}

	makeReq := func(ep endpointCase, token, cookieVal string, forgedHeaders bool) *http.Request {
		var bodyReader *bytes.Reader
		if ep.body != "" {
			bodyReader = bytes.NewReader([]byte(ep.body))
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(ep.method, ep.path, bodyReader)
		if ep.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: cookieVal})
		}
		if forgedHeaders {
			req.Header.Set("X-Auth-User-Id", "00000000-0000-0000-0000-000000000101")
			req.Header.Set("X-Auth-Email", "owner@example.test")
		}
		return req
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			actors := []struct {
				name       string
				token      string
				cookie     string
				forged     bool
				wantStatus int
			}{
				{name: "owner_token", token: "owner-token", wantStatus: ep.ownerStatus},
				{name: "owner_session", cookie: ownerSession, wantStatus: ep.ownerStatus},
				{name: "member_viewer_token", token: "viewer-token", wantStatus: func() int {
					if ep.viewerAllowed {
						return ep.ownerStatus
					}
					return http.StatusForbidden
				}()},
				{name: "foreign_project_token", token: "foreign-token", wantStatus: http.StatusForbidden},
				{name: "foreign_project_session", cookie: foreignSession, wantStatus: http.StatusForbidden},
				{name: "other_user_token", token: "outsider-tok", wantStatus: http.StatusForbidden},
				{name: "unauthenticated", wantStatus: http.StatusUnauthorized},
				{name: "forged_identity_headers", forged: true, wantStatus: http.StatusUnauthorized},
			}

			for _, actor := range actors {
				t.Run(actor.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, makeReq(ep, actor.token, actor.cookie, actor.forged))
					if rec.Code != actor.wantStatus {
						t.Fatalf("%s %s as %s: status = %d, want %d (body=%s)",
							ep.method, ep.path, actor.name, rec.Code, actor.wantStatus, strings.TrimSpace(rec.Body.String()))
					}
				})
			}
		})
	}
}

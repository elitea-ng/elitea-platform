package skills_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The ids of these tests are test-number GUIDs: project 7, skill 77, version 901.
var (
	skillTestProject7   = objectids.ProjectIDFromTestNumber(7).String()
	skillTestProject8   = objectids.ProjectIDFromTestNumber(8).String()
	skillTestSkill77    = objectids.SkillIDFromTestNumber(77).String()
	skillTestVersion901 = objectids.SkillVersionIDFromTestNumber(901).String()
)

type stubVerifiedFileReader struct {
	manifestSHA string
	files       map[string]struct {
		contentType string
		isText      bool
		body        []byte
	}
}

func (s *stubVerifiedFileReader) GetVersionFileVerified(
	_ context.Context,
	projectID, skillID, versionID, path, expectedManifestSHA256 string,
	offsetBytes uint64,
	maxBytes uint32,
	allowBinary bool,
) (handler.VerifiedSkillFileSlice, error) {
	if projectID != skillTestProject7 || skillID != skillTestSkill77 || versionID != skillTestVersion901 {
		return handler.VerifiedSkillFileSlice{}, apierr.NotFound("skill version not found")
	}
	if expectedManifestSHA256 == "" || expectedManifestSHA256 != s.manifestSHA {
		return handler.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusConflict,
			Code:    "manifest_drift",
			Message: "manifest_sha256 mismatch",
		}
	}
	file, ok := s.files[path]
	if !ok {
		return handler.VerifiedSkillFileSlice{}, apierr.NotFound("file not found")
	}
	if !file.isText && !allowBinary {
		return handler.VerifiedSkillFileSlice{}, &apierr.APIError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "non_text_file",
			Message: "file is binary",
		}
	}
	sum := sha256.Sum256(file.body)
	start := int(offsetBytes)
	if start > len(file.body) {
		start = len(file.body)
	}
	limit := int(maxBytes)
	if limit <= 0 || limit > handler.MaxSkillFileSliceTextBytes {
		limit = handler.MaxSkillFileSliceTextBytes
	}
	end := start + limit
	if end > len(file.body) {
		end = len(file.body)
	}
	return handler.VerifiedSkillFileSlice{
		Entry: handler.SkillFileEntry{
			Path:        path,
			Size:        int64(len(file.body)),
			ContentType: file.contentType,
			IsText:      file.isText,
			SHA256:      hex.EncodeToString(sum[:]),
		},
		ManifestSHA256: s.manifestSHA,
		Content:        file.body[start:end],
		OffsetBytes:    offsetBytes,
		EOF:            end >= len(file.body),
		Truncated:      end < len(file.body),
	}, nil
}

type permResolverFunc func(context.Context, auth.User, string, string) (auth.PermissionResolution, error)

func (f permResolverFunc) ResolvePermissions(ctx context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
	return f(ctx, user, mode, projectID)
}

type principalValFunc func(context.Context, auth.User) (auth.User, error)

func (f principalValFunc) ValidatePrincipal(ctx context.Context, user auth.User) (auth.User, error) {
	return f(ctx, user)
}

type runTokValFunc func(context.Context, string, string) (auth.User, runtoken.Binding, error)

func (f runTokValFunc) ValidateRunToken(ctx context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
	return f(ctx, token, audience)
}

func TestInternalSkillFileReadRoute_AuthzMatrixAndManifestVerification(t *testing.T) {
	manifestSHA := strings.Repeat("a", 64)
	reader := &stubVerifiedFileReader{
		manifestSHA: manifestSHA,
		files: map[string]struct {
			contentType string
			isText      bool
			body        []byte
		}{
			"references/guide.md": {
				contentType: "text/markdown",
				isText:      true,
				body:        []byte("# Guide\nHello world!"),
			},
			"assets/logo.png": {
				contentType: "image/png",
				isText:      false,
				body:        []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
			},
		},
	}

	permissions := permResolverFunc(func(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
		if projectID != skillTestProject7 {
			// Actor in project 8 has no access in project 7, or foreign actor in project 7 denied.
			if projectID == skillTestProject8 && user.UserID == "00000000-0000-0000-0000-000000000088" {
				return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(88), Permissions: []string{"models.applications.skills.details"}}, nil
			}
			return auth.PermissionResolution{}, nil
		}
		switch user.UserID {
		case "00000000-0000-0000-0000-000000000011", "00000000-0000-0000-0000-000000000012":
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{"models.applications.skills.details"}}, nil
		case "00000000-0000-0000-0000-000000000013":
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(13), Permissions: []string{"models.chat.conversations.list"}}, nil
		default:
			return auth.PermissionResolution{}, nil
		}
	})

	runTokens := runTokValFunc(func(_ context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
		if audience != runtoken.AudienceArtifacts {
			return auth.User{}, runtoken.Binding{}, errors.New("wrong audience")
		}
		switch token {
		case "elmrt_p7":
			return auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011"}, runtoken.Binding{ProjectID: objectids.ProjectIDFromTestNumber(7), ExecutionID: "exec-7"}, nil
		case "elmrt_p8":
			return auth.User{ID: "00000000-0000-0000-0000-000000000088", UserID: "00000000-0000-0000-0000-000000000088"}, runtoken.Binding{ProjectID: objectids.ProjectIDFromTestNumber(8), ExecutionID: "exec-8"}, nil
		default:
			return auth.User{}, runtoken.Binding{}, errors.New("bad run token")
		}
	})

	authCfg := apimw.AuthConfig{
		PrincipalValidator: principalValFunc(func(_ context.Context, u auth.User) (auth.User, error) {
			if u.ID == "" {
				return auth.User{}, errors.New("unauthenticated")
			}
			return u, nil
		}),
		FormSessions: authtest.FormSessions{},
		Validator:    authtest.Tokens{},
	}

	router, err := handler.NewInternalSkillFileReadRoute(reader, authCfg, runTokens, permissions)
	if err != nil {
		t.Fatal(err)
	}

	target := "/api/v2/elitea_core/skill_file_internal/prompt_lib/" + skillTestProject7 + "/" + skillTestSkill77 + "/" + skillTestVersion901 + "/references/guide.md?manifest_sha256=" + manifestSHA

	doReq := func(authSetup func(*http.Request), path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if authSetup != nil {
			authSetup(req)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// §3a Authorization Matrix + Forged Identity:
	cases := []struct {
		name      string
		authSetup func(*http.Request)
		want      int
	}{
		{"owner_session", func(r *http.Request) { authtest.SignIn(r, "00000000-0000-0000-0000-000000000011") }, http.StatusOK},
		{"member_session", func(r *http.Request) { authtest.SignIn(r, "00000000-0000-0000-0000-000000000012") }, http.StatusOK},
		{"owner_token", func(r *http.Request) { authtest.BearerToken(r, "pat-owner", "00000000-0000-0000-0000-000000000011") }, http.StatusOK},
		{"run_token_matching_project", func(r *http.Request) { r.Header.Set("Authorization", "Bearer elmrt_p7") }, http.StatusOK},
		{"foreign_project_token", func(r *http.Request) { authtest.BearerToken(r, "pat-foreign", "00000000-0000-0000-0000-000000000088") }, http.StatusForbidden},
		{"foreign_project_session", func(r *http.Request) { authtest.SignIn(r, "00000000-0000-0000-0000-000000000088") }, http.StatusForbidden},
		{"run_token_wrong_project", func(r *http.Request) { r.Header.Set("Authorization", "Bearer elmrt_p8") }, http.StatusForbidden},
		{"other_user_missing_permission", func(r *http.Request) { authtest.SignIn(r, "00000000-0000-0000-0000-000000000013") }, http.StatusForbidden},
		{"forged_x_auth_headers_rejected", func(r *http.Request) { authtest.ForgeXAuth(r, "00000000-0000-0000-0000-000000000011") }, http.StatusUnauthorized},
		{"unauthenticated", nil, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(tc.authSetup, target)
			if rec.Code != tc.want {
				t.Fatalf("%s: got status %d, want %d; body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	runP7 := func(r *http.Request) { r.Header.Set("Authorization", "Bearer elmrt_p7") }

	// Manifest drift returns 409 Conflict.
	driftRec := doReq(runP7, "/api/v2/elitea_core/skill_file_internal/prompt_lib/"+skillTestProject7+"/"+skillTestSkill77+"/"+skillTestVersion901+"/references/guide.md?manifest_sha256="+strings.Repeat("b", 64))
	if driftRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on manifest drift, got %d (%s)", driftRec.Code, driftRec.Body.String())
	}

	// Path traversal refused with 400 BadRequest.
	travRec := doReq(runP7, "/api/v2/elitea_core/skill_file_internal/prompt_lib/"+skillTestProject7+"/"+skillTestSkill77+"/"+skillTestVersion901+"/../secret.txt?manifest_sha256="+manifestSHA)
	if travRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on path traversal, got %d (%s)", travRec.Code, travRec.Body.String())
	}

	// Non-text file without allow_binary is refused (422); with allow_binary=true succeeds.
	binDenied := doReq(runP7, "/api/v2/elitea_core/skill_file_internal/prompt_lib/"+skillTestProject7+"/"+skillTestSkill77+"/"+skillTestVersion901+"/assets/logo.png?manifest_sha256="+manifestSHA)
	if binDenied.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on binary file without allow_binary, got %d", binDenied.Code)
	}
	binOK := doReq(runP7, "/api/v2/elitea_core/skill_file_internal/prompt_lib/"+skillTestProject7+"/"+skillTestSkill77+"/"+skillTestVersion901+"/assets/logo.png?manifest_sha256="+manifestSHA+"&allow_binary=true")
	if binOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with allow_binary=true, got %d: %s", binOK.Code, binOK.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(binOK.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(payload["content_base64"].(string))
	if err != nil || len(decoded) != 8 {
		t.Fatalf("unexpected decoded binary payload: %v len=%d", err, len(decoded))
	}
}

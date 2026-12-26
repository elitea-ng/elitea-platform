package skills

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	// InternalSkillFileReadPath is served exclusively by internaltoolgrpc over
	// mTLS using platformcall (never mounted on the public HTTP router).
	InternalSkillFileReadPath = "/api/v2/elitea_core/skill_file_internal/prompt_lib/{projectID}/{skillID}/{versionID}/*"

	MaxSkillFileSliceTextBytes   = 65_536
	MaxSkillFileSliceBinaryBytes = 524_288
)

// VerifiedSkillFileSlice is a bounded verified read from a frozen skill version.
type VerifiedSkillFileSlice struct {
	Entry          SkillFileEntry
	ManifestSHA256 string
	Content        []byte
	OffsetBytes    uint64
	EOF            bool
	Truncated      bool
}

// VerifiedSkillFileReader serves manifest-verified bounded reads of frozen
// skill version files. Never reads mutable head.
type VerifiedSkillFileReader interface {
	GetVersionFileVerified(
		ctx context.Context,
		projectID, skillID, versionID, path string,
		expectedManifestSHA256 string,
		offsetBytes uint64,
		maxBytes uint32,
		allowBinary bool,
	) (VerifiedSkillFileSlice, error)
}

// NewInternalSkillFileReadRoute wires auth (including RunToken AudienceArtifacts
// locked to {projectID}) and models.applications.skills.details RBAC around
// internal ReadSkillFile gRPC calls.
//
// The same router also serves the catalogue search of InternalToolService
// .SearchSkills when WithInternalSkillSearch gives it a searcher.
func NewInternalSkillFileReadRoute(
	reader VerifiedSkillFileReader,
	authConfig apimw.AuthConfig,
	runTokens apimw.RunTokenValidator,
	permissions auth.PermissionResolver,
	options ...InternalRouteOption,
) (http.Handler, error) {
	if reader == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, errors.New("skills: invalid internal skill-file read route dependencies")
	}
	scopedAuth := authConfig
	if runTokens != nil {
		scopedAuth.RunTokens = &apimw.RunTokenScope{
			Audience:  runtoken.AudienceArtifacts,
			Validator: runTokens,
			Project:   func(r *http.Request) string { return chi.URLParam(r, "projectID") },
		}
	}
	h := &Handler{verifiedFiles: reader}
	ep := http.HandlerFunc(h.GetFileSliceInternal)
	guarded := apimw.RequireResolvedPermissionsForProject(
		permissions,
		auth.PermissionModeDefault,
		func(request *http.Request) (string, bool) {
			projectID := strings.TrimSpace(chi.URLParam(request, "projectID"))
			_, ok := objectids.Param[objectids.ProjectID](projectID)
			return projectID, ok
		},
		"models.applications.skills.details",
	)(ep)
	router := chi.NewRouter()
	router.Method(http.MethodGet, InternalSkillFileReadPath, apimw.Auth(scopedAuth)(guarded))
	var settings internalRouteSettings
	for _, option := range options {
		option(&settings)
	}
	if settings.searcher != nil {
		router.Method(http.MethodGet, InternalSkillSearchPath,
			apimw.Auth(scopedAuth)(newInternalSkillSearchHandler(settings.searcher, permissions)))
	}
	return router, nil
}

// GetFileSliceInternal serves verified bounded file reads for InternalToolService.ReadSkillFile.
func (h *Handler) GetFileSliceInternal(w http.ResponseWriter, r *http.Request) {
	reader := h.verifiedFiles
	if reader == nil {
		if rdr, ok := h.files.(VerifiedSkillFileReader); ok {
			reader = rdr
		}
	}
	if reader == nil {
		apierr.Write(w, &apierr.APIError{
			Status:  http.StatusServiceUnavailable,
			Code:    "service_unavailable",
			Message: "verified skill file reader is not configured",
		})
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := pathID(chi.URLParam(r, "skillID"), "skill")
	if err != nil {
		apierr.Write(w, err)
		return
	}
	versionID, err := pathID(chi.URLParam(r, "versionID"), "skill version")
	if err != nil {
		apierr.Write(w, err)
		return
	}
	filePath, err := h.extractPackageFilePath(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	query := r.URL.Query()
	manifestSHA := strings.TrimSpace(query.Get("manifest_sha256"))
	var offsetBytes uint64
	if rawOffset := strings.TrimSpace(query.Get("offset_bytes")); rawOffset != "" {
		parsed, parseErr := strconv.ParseUint(rawOffset, 10, 64)
		if parseErr != nil {
			apierr.Write(w, apierr.BadRequest("invalid offset_bytes"))
			return
		}
		offsetBytes = parsed
	}
	var maxBytes uint32
	if rawMax := strings.TrimSpace(query.Get("max_bytes")); rawMax != "" {
		parsed, parseErr := strconv.ParseUint(rawMax, 10, 32)
		if parseErr != nil {
			apierr.Write(w, apierr.BadRequest("invalid max_bytes"))
			return
		}
		maxBytes = uint32(parsed)
	}
	allowBinary := query.Get("allow_binary") == "1" || strings.EqualFold(query.Get("allow_binary"), "true")

	slice, err := reader.GetVersionFileVerified(
		r.Context(),
		projectID,
		skillID,
		versionID,
		filePath,
		manifestSHA,
		offsetBytes,
		maxBytes,
		allowBinary,
	)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		apierr.Write(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"path":             slice.Entry.Path,
		"manifest_sha256":  slice.ManifestSHA256,
		"file_sha256":      slice.Entry.SHA256,
		"content_type":     slice.Entry.ContentType,
		"is_text":          slice.Entry.IsText,
		"total_size_bytes": slice.Entry.Size,
		"offset_bytes":     slice.OffsetBytes,
		"content_base64":   base64.StdEncoding.EncodeToString(slice.Content),
		"eof":              slice.EOF,
		"truncated":        slice.Truncated,
	})
}

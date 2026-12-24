package eliteacore

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// maxToolkitImportChecks bounds one check (the contract's maxItems).
const maxToolkitImportChecks = 100

// maxToolkitCheckBody bounds the request body of the check: names, settings
// and tool names of at most 100 toolkits.
const maxToolkitCheckBody = 4 << 20

type toolkitCheckItem struct {
	ImportUUID string         `json:"import_uuid"`
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Settings   map[string]any `json:"settings"`
	Tools      []string       `json:"tools"`
}

type toolkitCheckRequest struct {
	Toolkits []toolkitCheckItem `json:"toolkits"`
}

type toolkitCheckMatch struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Type         string    `json:"type"`
	CreatedAt    time.Time `json:"created_at"`
	Connected    bool      `json:"connected"`
	Differences  []string  `json:"differences"`
	MissingTools []string  `json:"missing_tools"`
	CanUse       bool      `json:"can_use"`
}

type toolkitCheckResult struct {
	ImportUUID string              `json:"import_uuid"`
	Matches    []toolkitCheckMatch `json:"matches"`
}

// CheckToolkitImport answers checkToolkitImport (client contract 1.151): which
// existing toolkits of the project an import preview could use instead of
// creating new ones. A read; the route needs the import permission, and each
// match carries `can_use` for the permission that attaches a toolkit by hand.
//
// A match is a toolkit of the file's type with the file's exact name that the
// caller may see (the folder rule of the toolkit list). A toolkit of type
// `application` never matches. The answer never carries a setting value, and
// the comparison of settings and tools runs only for a caller who may use the
// toolkit: for anyone else the answer would let a guess at a value be checked.
// A caller who may not use a toolkit gets the match with `can_use` false and
// nothing else, so the preview offers no choice and a new toolkit is created.
func (h *Handler) CheckToolkitImport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.pool == nil {
		apierr.Write(w, apierr.Internal("the toolkit check could not be answered"))
		return
	}
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	var request toolkitCheckRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxToolkitCheckBody))
	if err := decoder.Decode(&request); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	if len(request.Toolkits) > maxToolkitImportChecks {
		apierr.Write(w, apierr.BadRequest("a check names at most 100 toolkits"))
		return
	}
	for _, item := range request.Toolkits {
		if strings.TrimSpace(item.ImportUUID) == "" || strings.TrimSpace(item.Type) == "" {
			apierr.Write(w, apierr.BadRequest("every toolkit needs an import_uuid and a type"))
			return
		}
	}
	access, err := foldervisibility.Resolve(ctx, h.pool, s)
	if err != nil {
		slog.ErrorContext(ctx, "toolkit import check: folder visibility", "project_id", projectID, "error", err)
		apierr.Write(w, apierr.Internal("the toolkit check could not be answered"))
		return
	}
	// The import permission the route holds is not a read permission: a caller
	// who may not list the project's toolkits learns of none of them.
	mayList := h.callerHolds(ctx, projectID, toolkitListPermission)
	mayUse := mayList && h.callerMayAttachToolkits(ctx, projectID)

	results := make([]toolkitCheckResult, 0, len(request.Toolkits))
	for _, item := range request.Toolkits {
		var matches []toolkitMatch
		var err error
		if mayList {
			matches, err = findToolkitMatches(ctx, h.pool, s, access, item.Type, item.Name)
		}
		if err != nil {
			slog.ErrorContext(ctx, "toolkit import check: read the matches", "project_id", projectID, "error", err)
			apierr.Write(w, apierr.Internal("the toolkit check could not be answered"))
			return
		}
		answer := toolkitCheckResult{ImportUUID: item.ImportUUID, Matches: make([]toolkitCheckMatch, 0, len(matches))}
		for _, match := range matches {
			entry := toolkitCheckMatch{
				ID: strconv.Itoa(match.id), Name: match.name, Type: match.toolkitType, CreatedAt: match.createdAt,
				Differences: []string{}, MissingTools: []string{}, CanUse: mayUse,
			}
			if mayUse {
				entry.Connected = holdsCredential(match.settings)
				entry.Differences = differingSettingKeys(item.Settings, match.settings)
				entry.MissingTools = missingToolNames(item.Tools, match.settings)
			}
			answer.Matches = append(answer.Matches, entry)
		}
		results = append(results, answer)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

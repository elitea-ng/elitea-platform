package eliteacore

// version_toolkit_errors.go fills `toolkit_errors` on the version validator
// (issue 3721).
//
// The agent page's toolkit card warns from this answer: the first platform
// read `toolkit_errors` from it, and this one answered only {valid}, so a
// toolkit whose credential failed looked healthy on the agent page while its
// own page warned. Each entry keeps the first platform's shape, which the
// card's reader keys on: `loc` is ["tools", <tool id>, "__root__"] and `msg`
// is the sentence to show.
//
// Two conditions are reported, per credential reference of each attached
// toolkit:
//
//   - value_error: the reference does not resolve (the credential is gone, or
//     a secret it names does not redeem);
//   - connection_error: the provider rejected the credential (auth_failed).
//
// The check is the toolkit page's own (configurations.CheckToolkitCredentialReference)
// and it is bounded: at most maxValidatedToolkitReferences references, at most
// validatedToolkitWorkers probes at a time, one deadline for all of them. A
// reference past the cap, a check that times out and a check this deployment
// cannot run report nothing: absence of a verdict is not a failure.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

// ToolkitCredentialChecker answers for ONE credential reference of a toolkit.
// *configurations.Handler implements it.
type ToolkitCredentialChecker interface {
	CheckToolkitCredentialReference(
		ctx context.Context,
		projectID int32,
		userID *int32,
		credentialType string,
		reference map[string]any,
	) configurations.ToolkitCredentialVerdict
}

// WithToolkitCredentialChecker wires the credential check the version
// validator reports through. Without it `toolkit_errors` is always empty.
func WithToolkitCredentialChecker(checker ToolkitCredentialChecker) Option {
	return func(handler *Handler) {
		handler.toolkitCredentials = checker
	}
}

const (
	// maxValidatedToolkitReferences caps the references one validation
	// checks; each may cost one provider round trip.
	maxValidatedToolkitReferences = 20
	// validatedToolkitWorkers is how many references are checked at a time.
	validatedToolkitWorkers = 4
)

// validatedToolkitBudget bounds the whole check, so the card's read cannot
// hang on a slow provider. A var so a test can shorten it.
var validatedToolkitBudget = 12 * time.Second

// credentialPickerTitles are the placeholder titles the toolkit form's
// credential picker stores while nothing is chosen. They name no credential.
var credentialPickerTitles = map[string]struct{}{
	"Manual_Title": {}, "Create_Personal_Title": {}, "Create_Project_Title": {},
}

// versionToolkit is one toolkit attached to a version.
type versionToolkit struct {
	id       int
	toolType string
	settings map[string]any
	meta     map[string]any
}

// toolkitCredentialReference is one credential reference a toolkit holds.
type toolkitCredentialReference struct {
	toolID         objectids.ToolkitID
	credentialType string
	reference      map[string]any
}

// loadVersionToolkits reads the toolkits attached to one version. A sub-agent
// (type application) is not a toolkit and holds no credential.
func (h *Handler) loadVersionToolkits(ctx context.Context, schema, versionID string) ([]versionToolkit, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT t.id, t.type, COALESCE(t.settings::text, '{}'), COALESCE(t.meta::text, '{}')
		FROM %s.entity_tool_mapping etm
		JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1
		  AND t.type <> 'application'
		ORDER BY t.id`, schema, schema), versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	toolkits := make([]versionToolkit, 0)
	for rows.Next() {
		var toolkit versionToolkit
		var settings, meta string
		if err := rows.Scan(&toolkit.id, &toolkit.toolType, &settings, &meta); err != nil {
			return nil, err
		}
		// A toolkit whose stored JSON does not decode holds no reference this
		// check can read; it is skipped rather than failing the whole answer.
		_ = json.Unmarshal([]byte(settings), &toolkit.settings) // DB jsonb column
		_ = json.Unmarshal([]byte(meta), &toolkit.meta)         // DB jsonb column
		toolkits = append(toolkits, toolkit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return toolkits, nil
}

// isMCPToolkit mirrors the first platform: an MCP toolkit's connection is
// checked by its own sign-in, not by a credential probe.
func isMCPToolkit(toolkit versionToolkit) bool {
	if toolkit.toolType == "mcp" || strings.HasPrefix(toolkit.toolType, "mcp_") {
		return true
	}
	mcp, _ := toolkit.meta["mcp"].(bool)
	return mcp
}

// credentialReferences lists every credential reference of the toolkits, in
// a stable order: by tool, then by key.
func credentialReferences(toolkits []versionToolkit) []toolkitCredentialReference {
	references := make([]toolkitCredentialReference, 0)
	for _, toolkit := range toolkits {
		if isMCPToolkit(toolkit) {
			continue
		}
		keys := make([]string, 0, len(toolkit.settings))
		for key := range toolkit.settings {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			credentialType, isReference := strings.CutSuffix(key, "_configuration")
			if !isReference || credentialType == "" {
				continue
			}
			reference, ok := toolkit.settings[key].(map[string]any)
			if !ok {
				continue
			}
			title, _ := reference["elitea_title"].(string)
			if strings.TrimSpace(title) == "" {
				continue
			}
			if _, placeholder := credentialPickerTitles[title]; placeholder {
				continue
			}
			references = append(references, toolkitCredentialReference{
				toolID: objectids.ToolkitIDFromInt64(int64(toolkit.id)), credentialType: credentialType, reference: reference,
			})
		}
	}
	return references
}

// toolkitCredentialErrors checks every reference and returns one entry per
// toolkit that has something to report (the first reported reference wins).
func toolkitCredentialErrors(
	ctx context.Context,
	checker ToolkitCredentialChecker,
	projectID objectids.ProjectID,
	userID *int32,
	toolkits []versionToolkit,
) []map[string]any {
	errorsOut := make([]map[string]any, 0)
	if checker == nil {
		return errorsOut
	}
	references := credentialReferences(toolkits)
	if len(references) > maxValidatedToolkitReferences {
		slog.WarnContext(ctx, "version_validator: credential references above the cap",
			"project_id", projectID, "references", len(references), "cap", maxValidatedToolkitReferences)
		references = references[:maxValidatedToolkitReferences]
	}

	ctx, cancel := context.WithTimeout(ctx, validatedToolkitBudget)
	defer cancel()

	verdicts := make([]configurations.ToolkitCredentialVerdict, len(references))
	positions := make(chan int)
	var workers sync.WaitGroup
	for worker := 0; worker < validatedToolkitWorkers; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range positions {
				if ctx.Err() != nil {
					continue
				}
				reference := references[index]
				verdicts[index] = checker.CheckToolkitCredentialReference(
					ctx, int32(projectID.Int64()), userID, reference.credentialType, reference.reference)
			}
		}()
	}
	for index := range references {
		positions <- index
	}
	close(positions)
	workers.Wait()

	reported := make(map[objectids.ToolkitID]struct{})
	for index, verdict := range verdicts {
		if !verdict.Reported() {
			continue
		}
		toolID := references[index].toolID
		if _, seen := reported[toolID]; seen {
			continue
		}
		reported[toolID] = struct{}{}
		errorsOut = append(errorsOut, toolkitErrorEntry(toolID, verdict))
	}
	return errorsOut
}

// toolkitErrorEntry is one `toolkit_errors` entry in the first platform's shape.
func toolkitErrorEntry(toolID objectids.ToolkitID, verdict configurations.ToolkitCredentialVerdict) map[string]any {
	entry := map[string]any{
		"type": "value_error",
		"loc":  []any{"tools", int(toolID.Int64()), "__root__"},
		"msg":  verdict.Message,
	}
	if verdict.Failed {
		entry["type"] = "connection_error"
		entry["reason"] = verdict.Reason
	}
	return entry
}

// validatorProjectID is the {projectID} as the int32 the resolver takes;
// tenantSchema already refused a non-decimal one.
func validatorProjectID(projectID string) (int32, bool) {
	parsed, err := strconv.Atoi(projectID)
	if err != nil || parsed <= 0 || parsed > math.MaxInt32 {
		return 0, false
	}
	return int32(parsed), true
}

// validatorUserID is the caller as the int32 a private reference resolves
// against, or nil for a principal with no user id.
func validatorUserID(ctx context.Context) *int32 {
	id := callerUserID(ctx)
	if id <= 0 || id > math.MaxInt32 {
		return nil
	}
	user := int32(id)
	return &user
}

// versionToolkitErrors is the validator's whole toolkit check for one version.
// A failed read reports nothing and is logged: the card then shows what it
// showed before, rather than a warning about a credential nobody checked.
func (h *Handler) versionToolkitErrors(ctx context.Context, schema, projectID, versionID string) []map[string]any {
	if h.toolkitCredentials == nil || h.pool == nil {
		return []map[string]any{}
	}
	project, ok := validatorProjectID(projectID)
	if !ok {
		return []map[string]any{}
	}
	toolkits, err := h.loadVersionToolkits(ctx, schema, versionID)
	if err != nil {
		slog.ErrorContext(ctx, "version_validator: read the version's toolkits failed",
			"project_id", projectID, "version_id", versionID, "err", err)
		return []map[string]any{}
	}
	return toolkitCredentialErrors(ctx, h.toolkitCredentials, objectids.ProjectIDFromInt64(int64(project)), validatorUserID(ctx), toolkits)
}

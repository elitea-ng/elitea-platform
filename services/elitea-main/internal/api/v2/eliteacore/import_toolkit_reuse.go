package eliteacore

// Reusing a toolkit that already exists when a file is imported (#4509).
//
// The preview asks the person first (checkToolkitImport). The import then
// carries the answer as `use_existing_toolkit_id` on the file's toolkit entry.
// Four rules hold on every path that runs runImport (the import route, the
// team import, a pipeline, a blueprint):
//
//   - The existing row is NEVER written. The import does not merge the file's
//     `selected_tools` into it and does not touch its settings, so every other
//     agent that uses it, and every pinned release that froze it, runs as
//     before.
//   - The server checks the choice again, before anything is written: the row
//     exists, has the file's type and name, is visible to the caller, and the
//     caller may attach a toolkit by hand. Otherwise 409, never a fallback to
//     a new toolkit the person did not ask for.
//   - The agent's link carries the tools the FILE selects, so reuse never
//     hands an agent more tools than the file did.
//   - Only rows that existed before the import can be chosen. Two entries of
//     one file never match each other.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

const (
	// toolkitReuseUnavailable and toolkitReuseForbidden are the wire codes of
	// the two refusals (ToolkitReuseRefusal, TeamImportRefusal).
	toolkitReuseUnavailable = "toolkit_reuse_unavailable"
	toolkitReuseForbidden   = "toolkit_reuse_forbidden"

	// toolkitAttachPermission is what attaching an existing toolkit by hand
	// needs (PATCH /elitea_core/tool/...), and so what reusing one needs. The
	// import route itself only needs the agents permission.
	toolkitAttachPermission = "models.applications.tool.patch"

	// toolkitListPermission is what reading the toolkits of a project needs
	// (GET /tools/prompt_lib/...). The import check answers about existing
	// toolkits only to a caller who may list them: the import permission the
	// route holds is not a read permission.
	toolkitListPermission = "models.applications.tools.list"
)

// toolkitReuse is one reused toolkit, as the pre-check read it.
type toolkitReuse struct {
	id          objectids.ToolkitID
	name        string
	toolkitType string
	// connected is whether the row holds a credential of its own.
	connected bool
	// settings are the row's own settings: the setup step shows the tools and
	// the targets of the toolkit that exists, not those of the file.
	settings map[string]any
}

// toolkitReuseRefusal is a choice the server refused before writing.
type toolkitReuseRefusal struct {
	code       string
	message    string
	importUUID string
	toolkitID  string
}

// toolkitMatch is an existing toolkit that has the type and name of a file's.
type toolkitMatch struct {
	id          objectids.ToolkitID
	name        string
	toolkitType string
	createdAt   time.Time
	settings    map[string]any
}

// callerMayAttachToolkits reports whether the caller holds the permission that
// attaches an existing toolkit by hand, in this project. An unreadable
// permission answers no: the choice is withheld, never granted by a fault.
func (h *Handler) callerMayAttachToolkits(ctx context.Context, projectID string) bool {
	return h.callerHolds(ctx, projectID, toolkitAttachPermission)
}

// callerHolds reports whether the caller holds one permission in the project.
// A permission that cannot be read answers no.
func (h *Handler) callerHolds(ctx context.Context, projectID, permission string) bool {
	if h.permissionResolver == nil {
		return false
	}
	principal, ok := auth.UserFromContext(ctx)
	if !ok {
		return false
	}
	resolution, err := h.permissionResolver.ResolvePermissions(ctx, principal, auth.PermissionModeDefault, projectID)
	if err != nil {
		slog.WarnContext(ctx, "toolkit reuse: the caller's permissions could not be read; the answer is withheld",
			"project_id", projectID, "permission", permission, "error", err)
		return false
	}
	for _, granted := range resolution.Permissions {
		if granted == permission {
			return true
		}
	}
	return false
}

// findToolkitMatches reads the toolkits of the project with this type and
// this exact name that the caller may see (the folder rule the toolkit list
// applies), oldest first. A toolkit of type `application` is a link to an
// agent and never matches. The name is compared as the import stores it, cut
// to the name limit.
func findToolkitMatches(
	ctx context.Context, q relationQuerier, s string, access foldervisibility.Access, toolkitType, name string,
) ([]toolkitMatch, error) {
	name = entitylimits.Truncate(name, entitylimits.MaxNameLength)
	if name == "" || toolkitType == "" || toolkitType == "application" {
		return nil, nil
	}
	query := fmt.Sprintf(`
		SELECT t.id, t.name, t.type, t.created_at, COALESCE(t.settings::jsonb, '{}'::jsonb)
		FROM %s.elitea_tools t
		WHERE t.type = $1 AND t.name = $2`, s)
	args := []any{toolkitType, name}
	if access.FolderRestrictions {
		query += " AND " + foldervisibility.ExclusionSQL(s, "t.id", "$3", "$4")
		args = append(args, []string{"toolkit", "mcp"}, access.ActorID)
	}
	query += " ORDER BY t.created_at, t.id"
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []toolkitMatch
	for rows.Next() {
		var m toolkitMatch
		if err := rows.Scan(&m.id, &m.name, &m.toolkitType, &m.createdAt, &m.settings); err != nil {
			return nil, err
		}
		matches = append(matches, m)
	}
	return matches, rows.Err()
}

// settingsBookkeeping are the settings keys that hold the tool list or a
// cache, not an identity: the file and the row may differ there freely.
func settingsBookkeeping(key string) bool {
	return key == "selected_tools" || key == "available_tools" || key == mcpToolSchemasSetting || settingsExcludeKeys[key]
}

// opaqueSettingValue is a value the comparison never reads: a credential, a
// reference to a saved configuration, a withheld marker or a sealed value.
func opaqueSettingValue(value any) bool {
	return isConfigurationReference(value) || savedvalue.IsSealed(value) || toolkitexport.IsWithheld(value)
}

// differingSettingKeys lists the keys the file carries whose value differs
// from the row's. Keys only: a value of the row never leaves. A secret key,
// the tool lists and the cached schemas are not compared, and a key the row
// holds as a secret is reported as equal, so the answer is no oracle for a
// credential.
func differingSettingKeys(file, row map[string]any) []string {
	keys := make([]string, 0)
	for key, fileValue := range file {
		if settingsBookkeeping(key) || toolkits.IsSecretSettingKey(key) || opaqueSettingValue(fileValue) {
			continue
		}
		rowValue, present := row[key]
		if present && opaqueSettingValue(rowValue) {
			continue
		}
		if !present || !jsonEqual(fileValue, rowValue) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// jsonEqual compares two decoded JSON values, whatever Go types a driver or a
// decoder gave the numbers.
func jsonEqual(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	if errLeft != nil || errRight != nil {
		return false
	}
	var decodedLeft, decodedRight any
	if json.Unmarshal(left, &decodedLeft) != nil || json.Unmarshal(right, &decodedRight) != nil {
		return false
	}
	return reflect.DeepEqual(decodedLeft, decodedRight)
}

// toolNames reads a tool list: an array of names, or the legacy object whose
// true keys are the names. Anything else holds none. Order kept, no repeats.
func toolNames(value any) []string {
	var names []string
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if name, ok := item.(string); ok && name != "" {
				names = append(names, name)
			}
		}
	case map[string]any:
		for name, on := range typed {
			if flag, isBool := on.(bool); name != "" && (!isBool || flag) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
	}
	return uniqueNames(names)
}

func uniqueNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// missingToolNames are the tools a file selects that the row's own tool list
// leaves out. A row with no tool list offers every tool. The tool list is what
// the run reads as the ceiling (agent_chat.sql), so it is the offer.
func missingToolNames(fileTools []string, row map[string]any) []string {
	offered := toolNames(row["selected_tools"])
	missing := make([]string, 0)
	if len(offered) == 0 {
		return missing
	}
	have := make(map[string]bool, len(offered))
	for _, name := range offered {
		have[name] = true
	}
	for _, name := range uniqueNames(fileTools) {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// holdsCredential reports whether stored settings carry a credential of their
// own: a typed secret, a reference to a saved configuration or a sealed value.
func holdsCredential(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		if isConfigurationReference(typed) {
			return true
		}
		for key, nested := range typed {
			if key == mcpToolSchemasSetting {
				continue
			}
			if text, isText := nested.(string); isText && text != "" && toolkits.IsSecretSettingKey(key) {
				return true
			}
			if holdsCredential(nested) {
				return true
			}
		}
	case []any:
		for _, item := range typed {
			if holdsCredential(item) {
				return true
			}
		}
	case string:
		return savedvalue.IsSealed(typed)
	}
	return false
}

// toolkitReuseChoices reads the `use_existing_toolkit_id` of every toolkit
// entry of an import document, checks each against the project and answers
// the choices to honour, by entity index. Nothing is written. A refusal names
// the entry; an error is a read that failed.
//
// The permission is checked first, so a caller who may not attach a toolkit
// learns nothing about whether the id exists.
func (h *Handler) toolkitReuseChoices(
	ctx context.Context, projectID, s string, entities []any,
) (map[int]toolkitReuse, *toolkitReuseRefusal, error) {
	var choices map[int]toolkitReuse
	var mayAttach, permissionRead bool
	var access foldervisibility.Access
	var accessRead bool
	for index, raw := range entities {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		wanted, asked := entry["use_existing_toolkit_id"]
		if !asked || wanted == nil {
			continue
		}
		importUUID, _ := entry["import_uuid"].(string)
		wantedText, _ := wanted.(string)
		refuse := func(code, message string) (map[int]toolkitReuse, *toolkitReuseRefusal, error) {
			return nil, &toolkitReuseRefusal{code: code, message: message, importUUID: importUUID, toolkitID: wantedText}, nil
		}
		if entity, _ := entry["entity"].(string); entity != "toolkits" {
			return refuse(toolkitReuseUnavailable, "use_existing_toolkit_id belongs on a toolkit entry only")
		}
		if !permissionRead {
			mayAttach, permissionRead = h.callerMayAttachToolkits(ctx, projectID), true
		}
		if !mayAttach {
			return refuse(toolkitReuseForbidden, "Using an existing toolkit needs the permission to edit toolkits.")
		}
		// A text that is not a GUID names no toolkit of this project.
		id, known := objectids.Param[objectids.ToolkitID](strings.TrimSpace(wantedText))
		if !known {
			return refuse(toolkitReuseUnavailable, "That toolkit does not exist in this project.")
		}
		toolkitType, _ := entry["type"].(string)
		if toolkitType == "" {
			toolkitType = "custom"
		}
		name, _ := entry["name"].(string)
		var err error
		if !accessRead {
			if access, err = foldervisibility.Resolve(ctx, h.pool, s); err != nil {
				return nil, nil, fmt.Errorf("toolkit reuse: folder visibility: %w", err)
			}
			accessRead = true
		}
		matches, err := findToolkitMatches(ctx, h.pool, s, access, toolkitType, name)
		if err != nil {
			return nil, nil, fmt.Errorf("toolkit reuse: read the matches: %w", err)
		}
		var chosen *toolkitMatch
		for i := range matches {
			if matches[i].id == id {
				chosen = &matches[i]
			}
		}
		if chosen == nil {
			return refuse(toolkitReuseUnavailable, "That toolkit does not exist in this project, or it is not named "+strconv.Quote(entitylimits.Truncate(name, entitylimits.MaxNameLength))+" of type "+toolkitType+".")
		}
		if choices == nil {
			choices = map[int]toolkitReuse{}
		}
		// The file may not give the agent a tool the toolkit does not list: the
		// run keeps the link's own list when it shares no tool with the
		// toolkit's, so the ceiling would be bypassed.
		if missing := reuseMissingTools(entities, importUUID, chosen.settings); len(missing) > 0 {
			return refuse(toolkitReuseUnavailable, "The existing toolkit does not offer these tools: "+strings.Join(missing, ", ")+".")
		}
		choices[index] = toolkitReuse{
			id: chosen.id, name: chosen.name, toolkitType: chosen.toolkitType, connected: holdsCredential(chosen.settings), settings: chosen.settings,
		}
	}
	return choices, nil, nil
}

// effectiveToolNames is the tool list one link of a reused toolkit carries:
// the version's own list for the toolkit, or the file's toolkit entry's
// `settings.selected_tools` when the link names none. Empty means the file
// selected every tool.
func effectiveToolNames(linkSelected any, toolkitSettings map[string]any) []string {
	if names := toolNames(linkSelected); len(names) > 0 {
		return names
	}
	if toolkitSettings == nil {
		return nil
	}
	return toolNames(toolkitSettings["selected_tools"])
}

// reusedLink is what one version links to one reused toolkit: the tools of
// every entry of the file that named it, merged into one row.
type reusedLink struct {
	names []string
	all   bool
	// keepReady: one entry of the file keeps the toolkit ready (ADR-0073).
	keepReady bool
}

// add merges one entry's effective tools. One entry that selects every tool
// makes the link select every tool, which the run still bounds by the
// toolkit's own list.
func (l *reusedLink) add(names []string) {
	if len(names) == 0 {
		l.all = true
		return
	}
	l.names = uniqueNames(append(l.names, names...))
}

// selectedJSON is the `selected_tools` value of the link row.
func (l *reusedLink) selectedJSON() string {
	if l.all || len(l.names) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(l.names)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// reuseMissingTools are the tools the agents of the file select from the
// toolkit entry importUUID that the existing toolkit's own tool list leaves
// out. A toolkit with no list offers every tool, and a link that selects every
// tool is bounded by the toolkit's list at run time, so neither is a refusal.
func reuseMissingTools(entities []any, importUUID string, row map[string]any) []string {
	offered := toolNames(row["selected_tools"])
	if importUUID == "" || len(offered) == 0 {
		return nil
	}
	var fileSettings map[string]any
	for _, raw := range entities {
		if entity, ok := raw.(map[string]any); ok {
			if kind, _ := entity["entity"].(string); kind == "toolkits" {
				if uuid, _ := entity["import_uuid"].(string); uuid == importUUID {
					fileSettings, _ = entity["settings"].(map[string]any)
				}
			}
		}
	}
	var wanted []string
	for _, raw := range entities {
		entity, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if kind, _ := entity["entity"].(string); kind == "toolkits" {
			continue
		}
		for _, rawVersion := range toAnySlice(entity["versions"]) {
			version, ok := rawVersion.(map[string]any)
			if !ok {
				continue
			}
			for _, rawTool := range toAnySlice(version["tools"]) {
				if ref, ok := rawTool.(map[string]any); ok {
					if uuid, _ := ref["import_uuid"].(string); uuid == importUUID {
						wanted = append(wanted, effectiveToolNames(ref["selected_tools"], fileSettings)...)
					}
				}
			}
		}
	}
	return missingToolNames(wanted, row)
}

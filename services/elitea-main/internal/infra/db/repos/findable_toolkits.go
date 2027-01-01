package repos

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
)

// findableToolkits is the rule for the toolkits of a project (ADR-0080): the
// toolkits that the person may see, which chatdiscovery.ToolkitRule finds and
// which offer a tool. The list, the search, the description and the probe all
// read list, so none of them can show a toolkit that another one hides.
type findableToolkits struct {
	schema string
	access foldervisibility.Access // empty for the probe, which asks for no person
	rule   chatdiscoveryapp.ToolkitRule
}

// foundToolkit is one of them.
type foundToolkit struct {
	id objectids.ToolkitID
	agentexecutionapp.FindableToolkit
}

// findToolkits is the rule for one person; it finds nothing in the modes
// without toolkits.
func findToolkits(
	ctx context.Context, rules *chatdiscoveryapp.ToolkitRules, schema string, projectID objectids.ProjectID,
	access foldervisibility.Access, mode chatdiscovery.Mode,
) findableToolkits {
	find := findableToolkits{schema: schema, access: access}
	if mode.Toolkits() {
		find.rule = rules.ForProject(ctx, projectID)
	}
	return find
}

// list reads the toolkits, in the order of their names. Of the settings it
// reads the selected tools, and the server address for the connector rule only.
func (f findableToolkits) list(ctx context.Context, tx sqlExecutor) ([]foundToolkit, error) {
	if !f.rule.Active() {
		return nil, nil
	}
	folders := ""
	var args []any
	if f.access.FolderRestrictions {
		args = append(args, f.access.ActorID)
		folders = fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('toolkit', 'mcp')
        AND item.entity_id = tool.id
        AND access.user_id = $1
        AND access.access_level = 'no_access')`, f.schema)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT tool.id, COALESCE(tool.name, ''), tool.type, COALESCE(tool.description, ''), COALESCE(tool.meta, '{}'::jsonb),
       COALESCE(tool.settings -> 'selected_tools', '[]'::jsonb), COALESCE(tool.settings ->> 'url', '')
FROM %s.elitea_tools AS tool
WHERE tool.type <> 'application'%s
ORDER BY tool.name, tool.id`, f.schema, folders), args...)
	if err != nil {
		return nil, fmt.Errorf("list findable toolkits: %w", err)
	}
	defer rows.Close()
	var found []foundToolkit
	for rows.Next() {
		var (
			toolkit               foundToolkit
			rawMeta, rawSelection []byte
			serverURL             string
			meta                  map[string]any
			selection             []any
		)
		if err := rows.Scan(&toolkit.id, &toolkit.Name, &toolkit.Type, &toolkit.Description, &rawMeta, &rawSelection, &serverURL); err != nil {
			return nil, fmt.Errorf("list findable toolkits: %w", err)
		}
		// A meta or a selection of another shape reads as none.
		_ = json.Unmarshal(rawMeta, &meta)
		_ = json.Unmarshal(rawSelection, &selection)
		if !f.rule.Finds(toolkit.Type, meta, serverURL) {
			continue
		}
		selected := make([]string, 0, len(selection))
		for _, entry := range selection {
			if name, ok := entry.(string); ok && name != "" {
				selected = append(selected, name)
			}
		}
		selected, offers := chatdiscovery.SelectedTools(toolkit.Type, selected)
		if !offers {
			continue
		}
		toolkit.MCP = discoveryoff.IsMCPToolkit(toolkit.Type, meta)
		toolkit.AllTools = len(selected) == 0
		toolkit.Tools = f.rule.Offered(toolkit.Type, selected)
		if !toolkit.AllTools && len(toolkit.Tools) == 0 {
			continue // every selected tool is blocked
		}
		found = append(found, toolkit)
	}
	return found, rows.Err()
}

// entry is the toolkit in the list and in a search. The type is its tag.
func (t foundToolkit) entry() agentexecutionapp.CapabilityEntry {
	return agentexecutionapp.CapabilityEntry{
		ID: objectids.ObjectID(t.id), Kind: "toolkit", Name: t.Name, Tags: []string{t.Type}, Summary: t.Line(), Trust: "not_required",
	}
}

func toolkitEntries(found []foundToolkit) []agentexecutionapp.CapabilityEntry {
	entries := make([]agentexecutionapp.CapabilityEntry, 0, len(found))
	for _, toolkit := range found {
		entries = append(entries, toolkit.entry())
	}
	return entries
}

// describe answers one toolkit, or the uniform "not found". A toolkit has no
// version, so a request that names one names something else.
func (f findableToolkits) describe(
	ctx context.Context, tx sqlExecutor, req agentexecutionapp.DescribeCapabilityRequest,
) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	found, err := f.list(ctx, tx)
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	for _, toolkit := range found {
		if objectids.ObjectID(toolkit.id) != req.ID || req.VersionID.Valid() {
			continue
		}
		spec, cut := toolkit.Spec()
		return agentexecutionapp.DescribeCapabilityOutcome{
			ID: req.ID, Kind: "toolkit", Name: toolkit.Name, Trust: "not_required", SpecJSON: spec, Truncated: cut,
		}, nil
	}
	return agentexecutionapp.DescribeCapabilityOutcome{}, agentexecutionapp.ErrCapabilityNotFound
}

// withToolkitRows adds the toolkits to the findable items of a search
// statement, in the same columns. The search reads the words of the whole
// description; an MCP toolkit has none here.
func withToolkitRows(items string, args []any, found []foundToolkit) (string, []any) {
	if len(found) == 0 {
		return items, args
	}
	ids, names, types, descriptions := make([]string, len(found)), make([]string, len(found)), make([]string, len(found)), make([]string, len(found))
	for i, toolkit := range found {
		ids[i], names[i], types[i] = toolkit.id.String(), toolkit.Name, toolkit.Type
		if !toolkit.MCP {
			descriptions[i] = toolkit.Description
		}
	}
	bound := statementArgs{args: append([]any{}, args...)}
	return items + fmt.Sprintf(`
UNION ALL
SELECT toolkit.id, '00000000-0000-0000-0000-000000000000'::uuid, 'toolkit', toolkit.name, toolkit.description, ARRAY[toolkit.type], false
FROM unnest(%s::uuid[], %s::text[], %s::text[], %s::text[]) AS toolkit(id, name, type, description)`,
		bound.bind(ids), bound.bind(names), bound.bind(types), bound.bind(descriptions)), bound.args
}

// useToolkitLines gives the toolkits among the rows of a search the line of the
// list.
func useToolkitLines(items []agentexecutionapp.CapabilityEntry, found []foundToolkit) {
	lines := make(map[objectids.ObjectID]string, len(found))
	for _, toolkit := range found {
		lines[objectids.ObjectID(toolkit.id)] = toolkit.Line()
	}
	for i := range items {
		if items[i].Kind == "toolkit" {
			items[i].Summary = lines[items[i].ID]
			items[i].Trust = "not_required"
		}
	}
}

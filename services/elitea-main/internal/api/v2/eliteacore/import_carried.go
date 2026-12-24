package eliteacore

// What an imported agent file carries beside its versions (issue 3137, the
// blueprint format's section 1): evaluation datasets with their cases, memory
// seeds, and toolkits whose credentials never travel.
//
// All three are written through q, the querier runImport writes the agent
// through: the pool for the import route, the one transaction of the team
// import, so a refused team keeps none of them.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// importCarriedDefinitions writes an agent entry's `evaluation.datasets` and
// `memory_seeds` for the agent just created as appID, and answers one message
// for each that could not be written. The entry passed validateAgentEntry, so
// a shape fault here is impossible; each read still reports one rather than
// dropping it.
func (h *Handler) importCarriedDefinitions(
	ctx context.Context, q relationQuerier, s, projectID string, appID int, userID ownership.UserID, entry map[string]any,
) []string {
	var messages []string
	datasets, failure := importedEvaluationDatasets("evaluation", entry["evaluation"])
	if failure != nil {
		messages = append(messages, "unable to import the evaluation datasets: "+failure.Error())
	}
	for _, dataset := range datasets {
		if err := importEvaluationDataset(ctx, q, s, appID, dataset); err != nil {
			messages = append(messages, fmt.Sprintf("unable to import evaluation dataset %q: %s", dataset.name, err.Error()))
		}
	}
	seeds, failure := importedMemorySeeds("memory_seeds", entry["memory_seeds"])
	if failure != nil {
		messages = append(messages, "unable to import the memory seeds: "+failure.Error())
	}
	project, _ := strconv.ParseInt(projectID, 10, 64)
	for position, seed := range seeds {
		if _, err := repos.InsertAgentMemorySeed(ctx, q, objectids.ProjectIDFromInt64(project), objectids.ApplicationIDFromInt64(int64(appID)), userID.Int64(), repos.AgentMemorySeed{
			Kind: seed.kind, Content: seed.content, Pinned: seed.pinned,
		}); err != nil {
			messages = append(messages, fmt.Sprintf("unable to import memory seed %d: %s", position, err.Error()))
		}
	}
	return messages
}

// importEvaluationDataset writes one dataset linked to the new agent
// (application_id) and its cases in file order, with source_type `import`:
// the provenance the case vocabulary reserves for exactly this
// (evaluation.CaseSourceImport). It writes the rows the dataset and case
// routes write, under the same rules (validateImportedEvaluation ran them),
// and not through evaluation's repository: that one owns its pool and its own
// transactions, and the team import must keep all of a team or none.
func importEvaluationDataset(ctx context.Context, q relationQuerier, s string, appID int, dataset importedDataset) error {
	application := appID
	input := evaluation.DatasetWriteInput{Name: dataset.name, Description: dataset.description, ApplicationID: new(objectids.ApplicationIDFromInt64(int64(application)))}
	input.Normalize()
	var datasetID int
	if err := q.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.eval_datasets (name, description, application_id, is_shared)
		VALUES ($1, NULLIF($2, ''), $3, false) RETURNING id`, s),
		input.Name, input.Description, appID).Scan(&datasetID); err != nil {
		return err
	}
	for order, item := range dataset.cases {
		caseInput := item.input
		caseInput.Normalize()
		variables, err := json.Marshal(caseInput.Variables)
		if err != nil {
			dropPartialDataset(ctx, q, s, datasetID)
			return err
		}
		excluded := caseInput.Excluded != nil && *caseInput.Excluded
		if _, err := q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.eval_dataset_cases
				(dataset_id, input, variables, expected_output, source_type, order_index, excluded)
			VALUES ($1, $2, $3::jsonb, $4, $5, $6, $7)`, s),
			datasetID, caseInput.Input, string(variables), caseInput.ExpectedOutput,
			evaluation.CaseSourceImport, order, excluded); err != nil {
			dropPartialDataset(ctx, q, s, datasetID)
			return err
		}
	}
	return nil
}

// dropPartialDataset deletes a dataset whose case could not be written, so the
// import route (which writes through the pool) never leaves a dataset with
// fewer cases than the file; its cases go with it (ON DELETE CASCADE). In the
// team import's transaction the failed insert already aborted the transaction,
// which rolls back everything, so the delete's own error is not a fault.
func dropPartialDataset(ctx context.Context, q relationQuerier, s string, datasetID int) {
	_, _ = q.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.eval_datasets WHERE id = $1`, s), datasetID)
}

// unboundToolkitSettings is a toolkit's settings with everything that names a
// credential removed, and the sorted names of the keys it removed.
//
// A file never carries a credential to its destination (the blueprint
// format's section 3): the toolkit lands unbound and the person connects it.
// Removed, at any depth:
//
//   - every key the toolkit plane classifies as a secret
//     (toolkits.IsSecretSettingKey, the word rule the read redaction and the
//     credential form share), whatever its value: a `{{secret.NAME}}`
//     reference names a secret of the SOURCE project and cannot resolve here;
//   - every configuration reference: an object that names a saved
//     configuration (`elitea_title`, `configuration_uuid`,
//     `configuration_project_id`, or the frozen-configuration marker), which
//     points at a credential of the source project;
//   - every value an export withheld (toolkitexport.Withheld), under any key:
//     the person enters it here, and the returned names say where;
//   - the project-local ids settingsExcludeKeys names (export_markdown.go)
//     and the retired pgvector block.
//
// `selected_tools`, `available_tools` and the cached tool schemas of an MCP
// server are kept at the top level: tool and argument names are not
// credentials.
func unboundToolkitSettings(settings map[string]any) (map[string]any, []string) {
	dropped := map[string]bool{}
	kept := stripCredentials(withoutWithheldSchemas(settings), "", dropped)
	names := make([]string, 0, len(dropped))
	for name := range dropped {
		names = append(names, name)
	}
	sort.Strings(names)
	return kept, names
}

// mcpToolSchemasSetting holds each discovered MCP tool's input schema. Its
// keys are argument names, so no name rule applies inside it.
const mcpToolSchemasSetting = "available_mcp_tool_schemas"

func stripCredentials(settings map[string]any, prefix string, dropped map[string]bool) map[string]any {
	out := make(map[string]any, len(settings))
	for key, value := range settings {
		path := prefix + key
		topLevelSelection := prefix == "" &&
			(key == "selected_tools" || key == "available_tools" || key == mcpToolSchemasSetting)
		switch {
		case topLevelSelection:
			out[key] = toolkitexport.DropWithheld(value, path, dropped)
		case key == configurationapp.RetiredPgvectorToolkitSetting,
			toolkits.IsSecretSettingKey(key),
			settingsExcludeKeys[key],
			isConfigurationReference(value),
			toolkitexport.IsWithheld(value),
			savedvalue.IsSealed(value):
			dropped[path] = true
		default:
			out[key] = stripCredentialValue(value, path, dropped)
		}
	}
	return out
}

// stripCredentialValue walks into an object or a list. A withheld list entry
// is left out, and the list is named once.
func stripCredentialValue(value any, path string, dropped map[string]bool) any {
	switch typed := value.(type) {
	case map[string]any:
		return stripCredentials(typed, path+".", dropped)
	case []any:
		kept := make([]any, 0, len(typed))
		for _, item := range typed {
			if toolkitexport.IsWithheld(item) || isConfigurationReference(item) || savedvalue.IsSealed(item) {
				dropped[path] = true
				continue
			}
			kept = append(kept, stripCredentialValue(item, path, dropped))
		}
		return kept
	default:
		return value
	}
}

// forkedToolkitSettings is a forked toolkit's settings without the values the
// fork document withheld, without a typed value under a secret name and
// without a value sealed for the source toolkit, and the sorted names of what
// it left out. References to named secrets are kept.
func forkedToolkitSettings(settings map[string]any) (map[string]any, []string) {
	dropped := map[string]bool{}
	settings = withoutWithheldSchemas(settings)
	kept, _ := withoutTypedSecrets(toolkitexport.DropWithheld(settings, "", dropped), "", dropped).(map[string]any)
	return kept, slices.Sorted(maps.Keys(dropped))
}

// withoutWithheldSchemas returns settings with the withheld texts taken out of
// the cached MCP tool schemas. They are no field a person fills in: the next
// load of the server's tools writes them again.
func withoutWithheldSchemas(settings map[string]any) map[string]any {
	schemas, ok := settings[mcpToolSchemasSetting]
	if !ok {
		return settings
	}
	out := maps.Clone(settings)
	out[mcpToolSchemasSetting] = toolkitexport.DropWithheld(schemas, "", map[string]bool{})
	return out
}

func withoutTypedSecrets(value any, path string, dropped map[string]bool) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, nested := range typed {
			child := key
			if path != "" {
				child = path + "." + key
			}
			if key == mcpToolSchemasSetting {
				out[key] = nested
				continue
			}
			text, isText := nested.(string)
			typedSecret := isText && text != "" && toolkits.IsSecretSettingKey(key) && !credentialshape.IsSecretReference(text)
			if typedSecret || savedvalue.IsSealed(nested) {
				dropped[child] = true
				continue
			}
			out[key] = withoutTypedSecrets(nested, child, dropped)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			if savedvalue.IsSealed(item) {
				dropped[path] = true
				continue
			}
			out = append(out, withoutTypedSecrets(item, path, dropped))
		}
		return out
	default:
		return value
	}
}

// isConfigurationReference reports whether a settings value is an object that
// names a saved configuration of the source project.
func isConfigurationReference(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"elitea_title", "configuration_uuid", "configuration_project_id", configurationapp.CurrentFrozenConfigurationMarker} {
		if _, present := object[key]; present {
			return true
		}
	}
	return false
}

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	toolkitsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
)

type refreshRecord struct {
	project  objectids.ProjectID
	toolkit  objectids.ToolkitID
	actor    objectids.UserID
	settings map[string]any
}

type recordingRefresh struct{ calls []refreshRecord }

func (r *recordingRefresh) Record(_ context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, actor objectids.UserID, settings map[string]any) error {
	r.calls = append(r.calls, refreshRecord{project, toolkit, actor, settings})
	return nil
}

type inventoryTypeSchemas struct{}

func (inventoryTypeSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return map[string]map[string]any{"inventory": {"properties": map[string]any{
		"sources": map[string]any{"type": "array"}, "source_configs": map[string]any{"type": "object"}}}}, nil
}

// The administration MCP shares the toolkit handler, and it serves the
// request as the person the call is for: a create or an update of an
// Inventory toolkit through it records that person, never a value in the
// arguments.
func TestTheAdministrationMCPRecordsTheCallerOfAnInventoryToolkitWrite(t *testing.T) {
	settings := map[string]any{"sources": []any{json.Number("41")},
		"source_configs": map[string]any{"41": map[string]any{"auto_refresh": true, "actor_user_id": json.Number("1")}}}
	for name, operation := range map[string]internalToolkitOperation{"create": internalCreateToolkit, "update": internalUpdateToolkit} {
		t.Run(name, func(t *testing.T) {
			repo := &fakeInternalToolkitRepo{
				created: map[string]any{"id": guidText(40), "type": "inventory", "name": "kg", "settings": settings},
				updated: map[string]any{"id": guidText(40), "type": "inventory", "name": "kg", "settings": settings},
			}
			recorder := &recordingRefresh{}
			executor := newHandlerInternalToolkitExecutor(toolkitsapi.NewHandlerWithRepo(repo,
				toolkitsapi.WithDynamicTypeSchemas(inventoryTypeSchemas{}), toolkitsapi.WithInventoryRefreshGrants(recorder)))
			arguments := map[string]any{"name": "kg", "type": "inventory", "settings": settings,
				"_author_id": "00000000-0000-0000-0000-000000000999", "author_id": json.Number("999")}
			if operation == internalUpdateToolkit {
				arguments["toolkit_id"] = guidText(40)
			}
			result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(9), objectids.UserIDFromTestNumber(41), operation, arguments)
			if err != nil || result.status >= http.StatusMultipleChoices {
				t.Fatalf("status %d err %v body %s", result.status, err, result.body)
			}
			if len(recorder.calls) != 1 || recorder.calls[0].actor != objectids.UserIDFromTestNumber(41) || recorder.calls[0].project != objectids.ProjectIDFromTestNumber(9) || recorder.calls[0].toolkit != objectids.ToolkitIDFromTestNumber(40) {
				t.Fatalf("recorded %+v, want the caller 41", recorder.calls)
			}
		})
	}
}

package toolkits

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

type countingSchemas struct {
	reads int
	err   error
}

func (s *countingSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	s.reads++
	return map[string]map[string]any{"mcp_docs": {"properties": map[string]any{"region": map[string]any{"type": "string"}}}}, s.err
}

func TestSettingsExporterReadsTheSchemasOnce(t *testing.T) {
	source := &countingSchemas{}
	export := NewHandlerWithRepo(nil, WithDynamicTypeSchemas(source)).SettingsExporter()
	for range 3 {
		got, err := export(t.Context(), "mcp_docs", map[string]any{"region": "eu", "url": "https://mcp.example.test/mcp"})
		if err != nil || got["region"] != "eu" || got["url"] != "https://mcp.example.test/mcp" {
			t.Fatalf("export = %v, %v", got, err)
		}
	}
	if source.reads != 1 {
		t.Errorf("the schemas were read %d times, want once", source.reads)
	}
}

func TestSettingsExporterReportsAnUnreadableSchema(t *testing.T) {
	export := NewHandlerWithRepo(nil, WithDynamicTypeSchemas(&countingSchemas{err: errors.New("down")})).SettingsExporter()
	got, err := export(t.Context(), "mcp_docs", map[string]any{"region": "eu"})
	if err == nil || got["region"] != toolkitexport.Withheld {
		t.Fatalf("export = %v, %v; want an error and no typed value", got, err)
	}
}

// The mark of an export is no value: a save refuses it and names the field.
func TestSaveRefusesTheMarkOfAnExport(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	for field, settings := range map[string]map[string]any{
		"url":     {"url": toolkitexport.Withheld},
		"headers": {"url": "https://mcp.example.test/mcp", "headers": map[string]any{"X-Any": "Bearer " + toolkitexport.Withheld}},
	} {
		_, _, failure := handler.sealToolkitSettings(t.Context(), "mcp", settings)
		if failure == nil || failure.status != http.StatusBadRequest {
			t.Fatalf("%s: failure = %v, want a 400", field, failure)
		}
		recorder := httptest.NewRecorder()
		failure.write(recorder)
		var body struct {
			Errors []struct {
				Loc  []string `json:"loc"`
				Code string   `json:"code"`
			} `json:"settings_errors"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 ||
			strings.Join(body.Errors[0].Loc, ".") != "settings."+field || body.Errors[0].Code != withheldValueCode {
			t.Errorf("%s: answer = %s", field, recorder.Body.String())
		}
	}
}

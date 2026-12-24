package eliteacore_test

// #3787: a pipeline's layout (node positions, edges, orientation) lives in the
// pipeline_settings column. The export used to leave it out and the import used
// to write '{}', so a round trip rebuilt the canvas from the YAML.

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

func TestExportImportRoundTripKeepsThePipelineLayout(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seeded := seedRoundTripAgent(t, pool)
	layout := map[string]any{
		"orientation": "vertical",
		"edges":       []any{map[string]any{"source": "router", "target": "llm"}},
		"nodes":       []any{map[string]any{"id": "router", "position": map[string]any{"x": float64(12), "y": float64(34)}}},
	}
	encoded, err := json.Marshal(layout)
	if err != nil {
		t.Fatal(err)
	}
	roundTripExec(t, pool, `UPDATE p_00000000000000000000000000000001.application_versions SET pipeline_settings = $2::jsonb WHERE id = $1`, seeded.versionID, string(encoded))

	document := exportRoundTrip(t, handler, seeded.applicationID, http.StatusOK)
	applications, _ := document["applications"].([]any)
	application, _ := applications[0].(map[string]any)
	versions, _ := application["versions"].([]any)
	version, _ := versions[0].(map[string]any)
	if got := version["pipeline_settings"]; !reflect.DeepEqual(got, any(layout)) {
		t.Fatalf("the export carried pipeline_settings %v, want %v", got, layout)
	}

	recorder := importLinkDo(t, importLinkRouter(handler), roundTripImportBody(t, document))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stored string
	if err := pool.QueryRow(ctx, `SELECT pipeline_settings::text FROM p_00000000000000000000000000000001.application_versions WHERE id <> $1`, seeded.versionID).Scan(&stored); err != nil {
		t.Fatalf("the import wrote no version: %v", err)
	}
	var imported map[string]any
	if err := json.Unmarshal([]byte(stored), &imported); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(imported, layout) {
		t.Errorf("the imported layout is %v, want the exported %v", imported, layout)
	}
}

// An agent without a layout keeps the file it always had: no key.
func TestExportLeavesOutAnEmptyPipelineLayout(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seeded := seedRoundTripAgent(t, pool)
	document := exportRoundTrip(t, handler, seeded.applicationID, http.StatusOK)
	applications, _ := document["applications"].([]any)
	application, _ := applications[0].(map[string]any)
	versions, _ := application["versions"].([]any)
	version, _ := versions[0].(map[string]any)
	if _, present := version["pipeline_settings"]; present {
		t.Errorf("an empty layout was exported: %v", version["pipeline_settings"])
	}
}

// #4078: an editor save stores max_tokens -1 (Auto). The export leaves the
// marker out, because an absent key means Auto to every reader, and the file
// imports; a file of an earlier release that holds -1 imports too.
func TestExportImportRoundTripOfAutoMaxTokens(t *testing.T) {
	pool := newImportLinkPool(t)
	handler := eliteacore.NewHandler(pool)
	seeded := seedRoundTripAgent(t, pool)
	roundTripExec(t, pool, `UPDATE p_00000000000000000000000000000001.application_versions SET llm_settings = llm_settings::jsonb || '{"max_tokens": -1}'::jsonb WHERE id = $1`, seeded.versionID)

	document := exportRoundTrip(t, handler, seeded.applicationID, http.StatusOK)
	applications, _ := document["applications"].([]any)
	application, _ := applications[0].(map[string]any)
	versions, _ := application["versions"].([]any)
	version, _ := versions[0].(map[string]any)
	settings, _ := version["llm_settings"].(map[string]any)
	if value, present := settings["max_tokens"]; present {
		t.Fatalf("the export carried max_tokens %v, want no key for Auto", value)
	}
	if recorder := importLinkDo(t, importLinkRouter(handler), roundTripImportBody(t, document)); recorder.Code != http.StatusCreated {
		t.Fatalf("import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	settings["max_tokens"] = float64(-1)
	if recorder := importLinkDo(t, importLinkRouter(handler), roundTripImportBody(t, document)); recorder.Code != http.StatusCreated {
		t.Fatalf("import of an earlier release's file: status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

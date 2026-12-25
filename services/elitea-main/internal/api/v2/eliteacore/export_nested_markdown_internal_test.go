package eliteacore

// #3464: an agent with an attached pipeline exported as one `.agent.md` with
// no `nested_*` key and no second file. These cases run the renderer over the
// document the export now builds: the agent, the pipeline it uses, and the
// application toolkit that names the pipeline by import key.

import (
	"archive/zip"
	"bytes"
	"gopkg.in/yaml.v3"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func nestedDocument() map[string]any {
	agent := agentVersion()
	agent["tools"] = []map[string]any{{"import_uuid": "tk-1"}, {"import_uuid": "tool-9"}}
	agent["import_version_uuid"] = "agent-v1"
	pipeline := map[string]any{
		"name": "base", "agent_type": "pipeline", "import_version_uuid": "pipe-v1",
		"instructions": "entry_point: start\nnodes:\n  - id: start\n",
		"tools":        []map[string]any{},
	}
	document := agentDocument(agent)
	document["applications"] = []map[string]any{
		{"name": "Support Bot", "description": "Answers.", "import_uuid": "agent-app", "type": "agent", "versions": []any{agent}},
		{"name": "Porter Pipe", "description": "Moves.", "import_uuid": "pipe-app", "type": "pipeline", "versions": []any{pipeline}},
	}
	toolkits := toAnySlice(document["toolkits"])
	document["toolkits"] = append(toolkits, map[string]any{
		"name": "stale toolkit name", "type": "application", "import_uuid": "tool-9",
		"settings": map[string]any{"import_uuid": "pipe-app", "import_version_uuid": "pipe-v1"},
	})
	return document
}

func frontOf(t *testing.T, content string) map[string]any {
	t.Helper()
	parts := strings.SplitN(content, "---\n", 3)
	if len(parts) < 3 {
		t.Fatalf("no frontmatter in:\n%s", content)
	}
	var front map[string]any
	if err := yaml.Unmarshal([]byte(parts[1]), &front); err != nil {
		t.Fatalf("frontmatter is not YAML: %v", err)
	}
	return front
}

func TestMarkdownExportNamesTheAttachedPipelineAndCarriesItsFile(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeMarkdownExport(recorder, "7", nestedDocument())

	if got := recorder.Header().Get("Content-Type"); got != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip: the agent and its pipeline are two files", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); got != `attachment; filename="support-bot.agent.zip"` {
		t.Errorf("Content-Disposition = %q, want the agent's own name", got)
	}
	archive, err := zip.NewReader(bytes.NewReader(recorder.Body.Bytes()), int64(recorder.Body.Len()))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	files := map[string]string{}
	order := make([]string, 0, len(archive.File))
	for _, entry := range archive.File {
		reader, err := entry.Open()
		if err != nil {
			t.Fatalf("open %s: %v", entry.Name, err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name, err)
		}
		files[entry.Name] = string(data)
		order = append(order, entry.Name)
	}
	if len(order) != 2 || order[0] != "support-bot.agent.md" || order[1] != "porter-pipe.pipeline.md" {
		t.Fatalf("zip entries = %v, want the agent first, then its pipeline", order)
	}

	front := frontOf(t, files["support-bot.agent.md"])
	nested, _ := front["nested_pipelines"].([]any)
	if len(nested) != 1 {
		t.Fatalf("nested_pipelines = %v, want the one attached pipeline", front["nested_pipelines"])
	}
	if block, _ := nested[0].(map[string]any); block["name"] != "Porter Pipe" {
		t.Errorf("nested_pipelines[0] = %v, want the pipeline's own name, not the stale toolkit row name", nested[0])
	}
	if _, present := front["nested_agents"]; present {
		t.Errorf("nested_agents = %v, want it absent: the only child is a pipeline", front["nested_agents"])
	}
	toolkits, _ := front["toolkits"].([]any)
	for _, raw := range toolkits {
		if block, _ := raw.(map[string]any); block["type"] == "application" {
			t.Errorf("an application tool leaked into toolkits: %v", block)
		}
	}
	if len(toolkits) != 1 {
		t.Errorf("toolkits = %v, want the agent's real toolkit kept", toolkits)
	}
}

func TestMarkdownExportOfAnAgentWithoutAttachmentsIsStillOneFile(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeMarkdownExport(recorder, "7", agentDocument(agentVersion()))
	if got := recorder.Header().Get("Content-Type"); got != "text/markdown; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want one markdown file", got)
	}
	if strings.Contains(recorder.Body.String(), "nested_") {
		t.Errorf("a nested_* key was written for an agent with no attachment:\n%s", recorder.Body.String())
	}
}

// A reference whose application the document does not carry is not named:
// the file would point at something the ZIP does not hold.
func TestMarkdownExportLeavesOutANestedReferenceTheDocumentDoesNotCarry(t *testing.T) {
	document := nestedDocument()
	apps, _ := document["applications"].([]map[string]any)
	document["applications"] = apps[:1]
	files, _, err := markdownFilesFor(document)
	if err != nil {
		t.Fatalf("markdownFilesFor: %v", err)
	}
	if strings.Contains(files[0].content, "nested_") {
		t.Errorf("a reference to an application outside the document was named:\n%s", files[0].content)
	}
}

// An export with nested files the web import would refuse (more than 50
// agent files) is refused; a single agent's many versions are not.
func TestNestedExportTooLargeMatchesTheImportLimit(t *testing.T) {
	many := make([]exportedFile, maxImportableMarkdownFiles+1)
	if !nestedExportTooLarge(nestedDocument(), many) {
		t.Error("a nested export of 51 files was admitted; the import refuses it")
	}
	if nestedExportTooLarge(agentDocument(agentVersion()), many) {
		t.Error("a single application's export was refused; only a nested one is bounded here")
	}
	if nestedExportTooLarge(nestedDocument(), many[:2]) {
		t.Error("a small nested export was refused")
	}
}

func TestPinnedVersionsKeepsTheReferencedVersion(t *testing.T) {
	versions := []map[string]any{{"id": forkVersion(1)}, {"id": forkVersion(2)}, {"id": forkVersion(3)}}
	if got := pinnedVersions(versions, objectids.ApplicationVersionIDFromTestNumber(2), true); len(got) != 1 || got[0]["id"] != forkVersion(2) {
		t.Errorf("pinned = %v, want version 2", got)
	}
	if got := pinnedVersions(versions, objectids.ApplicationVersionIDFromTestNumber(99), true); len(got) != 1 || got[0]["id"] != forkVersion(3) {
		t.Errorf("pinned to a gone version = %v, want the newest", got)
	}
	if got := pinnedVersions(versions, objectids.ApplicationVersionIDFromTestNumber(2), false); len(got) != 3 {
		t.Errorf("unpinned = %v, want every version", got)
	}
}

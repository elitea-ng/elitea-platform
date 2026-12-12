package eliteacore

// `nested_agents` / `nested_pipelines` of the markdown export (#3464):
// `_extract_nested_agents_pipelines` (legacy/plugins/elitea_core/utils/
// export_import.py:765). The document now carries the applications an
// exported version uses as tools (export_nested.go), so each reference
// resolves to an entry of the same export, and the ZIP holds that entry's own
// file. The import reads the keys back against the other files of the ZIP
// (apps/elitea-web/src/features/agent-lifecycle/lib/importNested.ts).
//
// Each block names the child by its APPLICATION name, the name its own file
// carries, rather than by the toolkit row's name, which an older save may
// have left stale; `version` is written for a version other than `base`.
// A child that is a pipeline is listed under `nested_pipelines`, every other
// child under `nested_agents`. The legacy importer reads both keys alike.

// nestedIndex resolves the import keys an application toolkit's settings
// carry to the entries of the document.
type nestedIndex struct {
	apps         map[string]map[string]any
	versionNames map[string]string
}

func newNestedIndex(applications []map[string]any) nestedIndex {
	index := nestedIndex{apps: map[string]map[string]any{}, versionNames: map[string]string{}}
	for _, app := range applications {
		if uuid, _ := app["import_uuid"].(string); uuid != "" {
			index.apps[uuid] = app
		}
		for _, version := range toAnyMaps(app["versions"]) {
			key, _ := version["import_version_uuid"].(string)
			name, _ := version["name"].(string)
			if key != "" {
				index.versionNames[key] = name
			}
		}
	}
	return index
}

// blocks answers the version's nested agents and nested pipelines. A
// reference that resolves to no entry of the document is left out: the file
// would name something the ZIP does not hold.
func (index nestedIndex) blocks(tools []any, toolkits []any) ([]any, []any) {
	byUUID := map[string]map[string]any{}
	for _, entry := range toolkits {
		if toolkit, ok := entry.(map[string]any); ok {
			if uuid, _ := toolkit["import_uuid"].(string); uuid != "" {
				byUUID[uuid] = toolkit
			}
		}
	}
	agents, pipelines := []any{}, []any{}
	seen := map[string]bool{}
	for _, entry := range tools {
		tool, _ := entry.(map[string]any)
		ref, _ := tool["import_uuid"].(string)
		toolkit := byUUID[ref]
		if kind, _ := toolkit["type"].(string); kind != "application" {
			continue
		}
		settings, _ := toolkit["settings"].(map[string]any)
		appUUID, _ := settings["import_uuid"].(string)
		app, found := index.apps[appUUID]
		if !found {
			continue
		}
		name, _ := app["name"].(string)
		versionKey, _ := settings["import_version_uuid"].(string)
		versionName := index.versionNames[versionKey]
		if name == "" || seen[name+"\x00"+versionName] {
			continue
		}
		seen[name+"\x00"+versionName] = true
		block := newOrderedMap()
		block.setAlways("name", name)
		if versionName != "" && versionName != "base" {
			block.set("version", versionName)
		}
		if kind, _ := app["type"].(string); kind == "pipeline" {
			pipelines = append(pipelines, block)
		} else {
			agents = append(agents, block)
		}
	}
	return agents, pipelines
}

// The web import's own limits on a zip of agent files
// (apps/elitea-web/src/features/agent-lifecycle/lib/importZip.ts,
// MAX_ZIP_ENTRIES and MAX_ZIP_TOTAL_BYTES). An export with nested agents
// that the import would refuse is refused here instead, so the person learns
// it when exporting rather than when restoring the backup.
const (
	maxImportableMarkdownFiles = 50
	maxImportableMarkdownBytes = 10 * 1024 * 1024
)

// nestedExportTooLarge reports whether a markdown export that carries nested
// applications holds more agent files, or more bytes of them, than one
// import reads. An export of one application is never refused: it answered
// before nesting was exported, and its versions are its own.
func nestedExportTooLarge(result map[string]any, files []exportedFile) bool {
	if applications, _ := result["applications"].([]map[string]any); len(applications) < 2 {
		return false
	}
	total := 0
	for _, file := range files {
		total += len(file.content)
	}
	return len(files) > maxImportableMarkdownFiles || total > maxImportableMarkdownBytes
}

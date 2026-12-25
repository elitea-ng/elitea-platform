package eliteacore

// The agents and pipelines an exported application uses as tools (#3464).
//
// An agent with an attached pipeline exported as the agent alone, and its
// import came back without the pipeline under Tools. The legacy export walks
// every `type: application` tool of the exported versions and exports the
// application it names too, recursively
// (legacy/plugins/elitea_core/utils/export_import.py:29-104,
// `_export_compound_application_tools`), then rewrites each application
// toolkit's settings from the project-local id pair to the
// `import_uuid`/`import_version_uuid` of the exported entries
// (`_post_export`, :385-420). This is that walk.
//
// The rules it keeps:
//
//   - Same project only. An application tool names a row of the SAME tenant
//     schema (repos.ListApplicationToolReferences), and every read below
//     runs against that schema, so nothing of another project is exported.
//   - Each application once. A cycle (A uses B, B uses A) or a shared child
//     is exported once; a second reference to it reuses the entry.
//   - Version-pinned when the export is. An export that names versions
//     (`follow_version_ids`, the Export button's own request) carries of each
//     child only the version its parent references, the legacy
//     `follow_version_ids` rule. An export of every version carries every
//     version of each child, as the legacy does.
//   - Bounded. At most maxExportedApplications applications go into one
//     document; a larger closure is refused rather than cut, because a cut
//     backup would import with a sub-agent silently missing.
//
// The fork document (`?fork=true`) is not walked: the client forks each
// nested agent from its own fork document (lifecycleApi.ts,
// forkEntityWithNested), which needs the source id pair this rewrite drops.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// maxExportedApplications caps one export document. The composition limits
// (applicationcomposition) already bound how deep attachments nest, so a
// saved agent stays well under it; the cap guards the export itself.
const maxExportedApplications = 64

// errExportClosureTooLarge is answered 422: the request is fine, the agent
// nests more applications than one export carries.
var errExportClosureTooLarge = errors.New("the agent uses more nested agents and pipelines than one export can carry")

// childRead is one application's versions and toolkits, read once.
type childRead struct {
	versions []map[string]any
	toolkits []map[string]any
}

// exportClosure collects the applications of one export document.
type exportClosure struct {
	h         *Handler
	projectID string
	schema    string
	pinned    bool
	rootID    objectids.ApplicationID

	apps     []map[string]any
	byID     map[objectids.ApplicationID]map[string]any
	included map[objectids.ApplicationID]map[string]bool // application id -> version ids in the document
	reads    map[objectids.ApplicationID]childRead
	toolkits []map[string]any
	seenTool map[string]bool
}

// exportedApplicationClosure returns every application of the document (the
// root first) and every toolkit their exported versions use. root is the
// entry the handler built; rootToolkits are its toolkits.
func (h *Handler) exportedApplicationClosure(
	ctx context.Context, projectID, schema string, rootID objectids.ApplicationID,
	root map[string]any, rootToolkits []map[string]any, pinned bool,
) ([]map[string]any, []map[string]any, error) {
	c := &exportClosure{
		h: h, projectID: projectID, schema: schema, pinned: pinned, rootID: rootID,
		byID: map[objectids.ApplicationID]map[string]any{}, included: map[objectids.ApplicationID]map[string]bool{},
		reads: map[objectids.ApplicationID]childRead{}, seenTool: map[string]bool{},
	}
	c.apps = append(c.apps, root)
	c.byID[rootID] = root
	c.included[rootID] = versionIDSet(toAnyMaps(root["versions"]))
	c.addToolkits(rootToolkits)

	// Passes over the toolkits list, which grows as children add theirs, until
	// one adds nothing: a version added late can use a toolkit an earlier pass
	// skipped as unused.
	followed := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for position := 0; position < len(c.toolkits); position++ {
			toolkit := c.toolkits[position]
			uuid, _ := toolkit["import_uuid"].(string)
			if kind, _ := toolkit["type"].(string); kind != "application" || followed[uuid] || !c.usedByAnExportedVersion(uuid) {
				continue
			}
			followed[uuid] = true
			changed = true
			if err := c.follow(ctx, toolkit); err != nil {
				return nil, nil, err
			}
		}
	}
	c.rewriteApplicationToolkits(ctx)
	return c.apps, c.toolkits, nil
}

func (c *exportClosure) addToolkits(toolkits []map[string]any) {
	for _, toolkit := range toolkits {
		uuid, _ := toolkit["import_uuid"].(string)
		if uuid == "" || c.seenTool[uuid] {
			continue
		}
		c.seenTool[uuid] = true
		c.toolkits = append(c.toolkits, toolkit)
	}
}

// usedByAnExportedVersion is true when a version the document carries
// references the toolkit. exportedToolkits reads the toolkits of EVERY
// version, and a child only an unexported version uses is not part of what
// the person exported.
func (c *exportClosure) usedByAnExportedVersion(uuid string) bool {
	for _, app := range c.apps {
		for _, version := range toAnyMaps(app["versions"]) {
			for _, tool := range toAnyMaps(version["tools"]) {
				if ref, _ := tool["import_uuid"].(string); ref == uuid {
					return true
				}
			}
		}
	}
	return false
}

// applicationToolTarget reads the child id pair out of an application
// toolkit's settings. The version is the zero id when the settings name none.
func applicationToolTarget(toolkit map[string]any) (objectids.ApplicationID, objectids.ApplicationVersionID, bool) {
	settings, _ := toolkit["settings"].(map[string]any)
	appID, ok := settingsGUID[objectids.ApplicationID](settings["application_id"])
	if !ok {
		return objectids.ApplicationID{}, objectids.ApplicationVersionID{}, false
	}
	versionID, found := settingsGUID[objectids.ApplicationVersionID](settings["application_version_id"])
	if !found {
		versionID, _ = settingsGUID[objectids.ApplicationVersionID](settings["version_id"])
	}
	return appID, versionID, true
}

// settingsGUID reads an id a settings object holds as canonical GUID text. A
// number, other text and the nil GUID name nothing.
func settingsGUID[T ~[16]byte](value any) (T, bool) {
	text, isText := value.(string)
	if !isText {
		var zero T
		return zero, false
	}
	return objectids.Param[T](text)
}

// follow adds the application an application toolkit names, or the version
// of it the document does not carry yet.
func (c *exportClosure) follow(ctx context.Context, toolkit map[string]any) error {
	appID, versionID, ok := applicationToolTarget(toolkit)
	if !ok {
		return nil // dropped by rewriteApplicationToolkits
	}
	read, err := c.read(ctx, appID)
	if err != nil || len(read.versions) == 0 {
		return err
	}
	entry, known := c.byID[appID]
	// The root of a pinned export keeps exactly the versions the request
	// named: a child that uses another version of it (a cycle) is pointed at
	// the exported one (importKeysOf) rather than adding a version the person
	// did not choose.
	if known && appID == c.rootID && c.pinned {
		return nil
	}
	if !known {
		if len(c.apps) >= maxExportedApplications {
			return errExportClosureTooLarge
		}
		entry, err = c.childEntry(ctx, appID, read.versions)
		if err != nil || entry == nil {
			return err
		}
		c.apps = append(c.apps, entry)
		c.byID[appID] = entry
		c.included[appID] = map[string]bool{}
		c.addToolkits(read.toolkits)
	}
	added := toAnyMaps(entry["versions"])
	for _, version := range pinnedVersions(read.versions, versionID, c.pinned) {
		id, _ := version["id"].(string)
		if c.included[appID][id] {
			continue
		}
		c.included[appID][id] = true
		added = append(added, version)
	}
	entry["versions"] = added
	return nil
}

// read reads (once) every version and toolkit of an application. No versions
// means the schema holds no such application.
func (c *exportClosure) read(ctx context.Context, appID objectids.ApplicationID) (childRead, error) {
	if cached, done := c.reads[appID]; done {
		return cached, nil
	}
	// exportedToolkits names a toolkit `tool-<id>` and ids are unique in the
	// schema, so the references of every application agree.
	toolkits, toolkitMap, err := c.h.exportedToolkits(ctx, c.schema, appID)
	if err != nil {
		return childRead{}, err
	}
	versions, err := c.h.exportedVersions(ctx, c.projectID, c.schema, appID, toolkitMap)
	if err != nil {
		return childRead{}, err
	}
	read := childRead{versions: versions, toolkits: toolkits}
	c.reads[appID] = read
	return read, nil
}

// pinnedVersions is what of a child the document carries: every version for
// an export of every version; else the version the parent references, or the
// newest when the reference names none the child still has.
func pinnedVersions(versions []map[string]any, versionID objectids.ApplicationVersionID, pinned bool) []map[string]any {
	if !pinned || len(versions) == 0 {
		return versions
	}
	for _, version := range versions {
		if version["id"] == versionID.String() {
			return []map[string]any{version}
		}
	}
	return versions[len(versions)-1:]
}

// childEntry reads the application row of a child. nil for a row the schema
// does not hold (a reference left behind by a delete).
func (c *exportClosure) childEntry(ctx context.Context, appID objectids.ApplicationID, versions []map[string]any) (map[string]any, error) {
	var name, description string
	err := c.h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(description, '')
		FROM %s.applications WHERE id = $1`, c.schema), appID).Scan(&name, &description)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read nested application %s in %q: %w", appID, c.schema, err)
	}
	kind := "agent"
	for _, version := range versions {
		if agentType, _ := version["agent_type"].(string); agentType == "pipeline" {
			kind = "pipeline"
		}
	}
	return map[string]any{
		"id": appID.String(), "name": name, "description": description,
		"type": kind, "import_uuid": appID.String(), "versions": []map[string]any{},
	}, nil
}

// rewriteApplicationToolkits replaces each application toolkit's project-local
// id pair with the import keys of the entries the document carries, which is
// what the import resolves (handler.go, phase 2). A toolkit whose application
// is not in the document (a reference a delete left behind, or one no
// exported version uses) is dropped with the version references to it: the
// import could only refuse it.
func (c *exportClosure) rewriteApplicationToolkits(ctx context.Context) {
	kept := make([]map[string]any, 0, len(c.toolkits))
	dropped := map[string]bool{}
	for _, toolkit := range c.toolkits {
		if kind, _ := toolkit["type"].(string); kind != "application" {
			kept = append(kept, toolkit)
			continue
		}
		uuid, _ := toolkit["import_uuid"].(string)
		appUUID, versionUUID, ok := c.importKeysOf(toolkit)
		if !ok {
			if c.usedByAnExportedVersion(uuid) {
				slog.WarnContext(ctx, "export: an application tool names no exported application; left out",
					"schema", c.schema, "toolkit", uuid)
			}
			dropped[uuid] = true
			continue
		}
		toolkit["settings"] = map[string]any{"import_uuid": appUUID, "import_version_uuid": versionUUID}
		kept = append(kept, toolkit)
	}
	c.toolkits = kept
	if len(dropped) == 0 {
		return
	}
	for _, app := range c.apps {
		for _, version := range toAnyMaps(app["versions"]) {
			tools := toAnyMaps(version["tools"])
			filtered := make([]map[string]any, 0, len(tools))
			for _, tool := range tools {
				if ref, _ := tool["import_uuid"].(string); !dropped[ref] {
					filtered = append(filtered, tool)
				}
			}
			version["tools"] = filtered
		}
	}
}

// importKeysOf answers the child's import_uuid and the import_version_uuid of
// the version the toolkit names (else the child's newest exported version).
func (c *exportClosure) importKeysOf(toolkit map[string]any) (string, string, bool) {
	appID, versionID, ok := applicationToolTarget(toolkit)
	if !ok {
		return "", "", false
	}
	entry, known := c.byID[appID]
	if !known {
		return "", "", false
	}
	appUUID, _ := entry["import_uuid"].(string)
	versions := toAnyMaps(entry["versions"])
	if appUUID == "" || len(versions) == 0 {
		return "", "", false
	}
	chosen := pinnedVersions(versions, versionID, true)[0]
	return appUUID, versionImportKey(chosen), true
}

// versionImportKey is the version's import_version_uuid, set on the entry when
// the row held none (`application_versions.uuid` has a default, but a row
// written before it may lack one), so a reference always has a key.
func versionImportKey(version map[string]any) string {
	if key, _ := version["import_version_uuid"].(string); key != "" {
		return key
	}
	id, _ := version["id"].(string)
	key := "version-" + id
	version["import_version_uuid"] = key
	return key
}

func versionIDSet(versions []map[string]any) map[string]bool {
	set := map[string]bool{}
	for _, version := range versions {
		if id, _ := version["id"].(string); id != "" {
			set[id] = true
		}
	}
	return set
}

// toAnyMaps normalises a list of objects held as either slice shape.
func toAnyMaps(value any) []map[string]any {
	switch typed := value.(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if entry, ok := item.(map[string]any); ok {
				out = append(out, entry)
			}
		}
		return out
	default:
		return nil
	}
}

// allExportedVersions is every version of every application of the document,
// for the skills read, which rewrites each version's skill references.
func allExportedVersions(apps []map[string]any) []map[string]any {
	var versions []map[string]any
	for _, app := range apps {
		versions = append(versions, toAnyMaps(app["versions"])...)
	}
	return versions
}

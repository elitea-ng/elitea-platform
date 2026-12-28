package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// BackupSource reads a project for a backup (issue 3920). It reads through the
// same helpers as the agent export, so a backup holds what an export holds:
// toolkit settings go through the toolkit export rule, which withholds every
// credential. It never selects *: each statement names its columns.
type BackupSource struct{ h *Handler }

// NewBackupSource builds the reader on the handler that owns the export code.
func NewBackupSource(h *Handler) *BackupSource { return &BackupSource{h: h} }

var _ projectbackup.Source = (*BackupSource)(nil)

// Definitions reads every agent, pipeline, toolkit and skill of the project.
// The platform's own system applications are not read.
func (b *BackupSource) Definitions(ctx context.Context, project objectids.ProjectID) (projectbackup.Definitions, error) {
	h := b.h
	var out projectbackup.Definitions
	if h.pool == nil {
		return out, errors.New("backup: no database pool")
	}
	projectID := project.String()
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return out, err
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT a.id, a.name, COALESCE(a.description, '')
		FROM %s.applications a WHERE `+repos.NotSystemApplicationSQL("a")+`
		ORDER BY a.created_at, a.id`, s))
	if err != nil {
		return out, fmt.Errorf("backup: list the applications: %w", err)
	}
	type root struct {
		id          objectids.ApplicationID
		name, descr string
	}
	var roots []root
	for rows.Next() {
		var r root
		if err := rows.Scan(&r.id, &r.name, &r.descr); err != nil {
			rows.Close()
			return out, fmt.Errorf("backup: scan an application: %w", err)
		}
		roots = append(roots, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("backup: read the applications: %w", err)
	}

	seenApp := map[string]bool{}
	seenToolkit := map[string]bool{}
	for _, r := range roots {
		if seenApp[r.id.String()] {
			continue
		}
		toolkits, toolkitMap, err := h.exportedToolkits(ctx, s, r.id)
		if err != nil {
			return out, err
		}
		versions, err := h.exportedVersions(ctx, projectID, s, r.id, toolkitMap)
		if err != nil {
			return out, err
		}
		toolkits = toolkitsOfVersions(toolkits, versions)
		var hasPipeline bool
		for _, version := range versions {
			if kind, _ := version["agent_type"].(string); kind == "pipeline" {
				hasPipeline = true
			}
		}
		kind := "agent"
		if hasPipeline {
			kind = "pipeline"
		}
		app := map[string]any{
			"entity": "applications", "name": r.name, "description": r.descr, "type": kind,
			"import_uuid": r.id.String(), "versions": versions,
		}
		if evaluation, err := h.exportedEvaluation(ctx, s, r.id); err != nil {
			return out, err
		} else if evaluation != nil {
			app["evaluation"] = evaluation
		}
		applications, closure, err := h.exportedApplicationClosure(ctx, projectID, s, r.id, app, toolkits, false)
		if err != nil {
			return out, err
		}
		for _, entry := range applications {
			uuid, _ := entry["import_uuid"].(string)
			if uuid == "" || seenApp[uuid] {
				continue
			}
			seenApp[uuid] = true
			entry["entity"] = "applications"
			out.Applications = append(out.Applications, entry)
		}
		for _, entry := range closure {
			uuid, _ := entry["import_uuid"].(string)
			if uuid == "" || seenToolkit[uuid] {
				continue
			}
			seenToolkit[uuid] = true
			entry["entity"] = "toolkits"
			out.Toolkits = append(out.Toolkits, entry)
		}
	}

	// Toolkits that no agent uses: a backup holds every toolkit of the project,
	// attached or not. The ones an agent uses were read above with the agent.
	standalone, err := b.standaloneToolkits(ctx, s, seenToolkit)
	if err != nil {
		return out, err
	}
	out.Toolkits = append(out.Toolkits, standalone...)

	// Skills: every skill of the project, with its whole history, and the
	// references of the agent versions named by import_uuid.
	references, selected := collectedSkillReferences(allExportedVersions(out.Applications))
	skillIDs, err := b.skillIDs(ctx, s)
	if err != nil {
		return out, err
	}
	if len(skillIDs) > 0 {
		documents, uuidByID, err := h.exportedSkillDocuments(ctx, s, skillIDs, selected)
		if err != nil {
			return out, err
		}
		for skillID, entries := range references {
			uuid, found := uuidByID[skillID]
			if !found {
				return out, fmt.Errorf("backup: skill %s is attached and has no row", skillID)
			}
			for _, reference := range entries {
				delete(reference, exportedSkillReference)
				reference["import_uuid"] = uuid
			}
		}
		out.Skills = documents
	}
	if err := b.readAutomation(ctx, s, &out); err != nil {
		return out, err
	}
	if err := b.readEvaluation(ctx, s, &out); err != nil {
		return out, err
	}
	return out, nil
}

func (b *BackupSource) skillIDs(ctx context.Context, s string) ([]objectids.SkillID, error) {
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`SELECT id FROM %s.skills ORDER BY created_at, id`, s))
	if err != nil {
		return nil, fmt.Errorf("backup: list the skills: %w", err)
	}
	defer rows.Close()
	var ids []objectids.SkillID
	for rows.Next() {
		var id objectids.SkillID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SkillFiles lists the package files of the skill versions that the definitions
// carry (a frozen copy that an agent publish made is not carried).
func (b *BackupSource) SkillFiles(ctx context.Context, project objectids.ProjectID) ([]projectbackup.SkillFile, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return nil, err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT v.skill_id, v.name, f.path, f.size_bytes, f.sha256, f.content_type, f.is_text
		FROM %[1]s.skill_version_files f
		JOIN %[1]s.skill_versions v ON v.id = f.skill_version_id
		WHERE COALESCE(v.status, '') <> 'embedded'
		ORDER BY v.skill_id, v.created_at, f.path`, s))
	if err != nil {
		return nil, fmt.Errorf("backup: list the skill files: %w", err)
	}
	defer rows.Close()
	var out []projectbackup.SkillFile
	for rows.Next() {
		var skillID objectids.SkillID
		var file projectbackup.SkillFile
		if err := rows.Scan(&skillID, &file.Version, &file.Path, &file.Size, &file.SHA256, &file.ContentType, &file.IsText); err != nil {
			return nil, err
		}
		file.Skill = skillID.String()
		out = append(out, file)
	}
	return out, rows.Err()
}

// OpenSkillFile streams one file from the object store.
func (b *BackupSource) OpenSkillFile(ctx context.Context, project objectids.ProjectID, file projectbackup.SkillFile) (io.ReadCloser, error) {
	if b.h.store == nil {
		return nil, errors.New("backup: no object store")
	}
	ref, err := storage.NewObjectRef(project.String(), skills.SkillFilesBucket, file.SHA256)
	if err != nil {
		return nil, err
	}
	body, _, err := b.h.store.Get(ctx, ref, nil)
	return body, err
}

// AgentMemory reads what each agent remembers for everyone: active entries with
// no subject person. Memory about one person is a different category.
func (b *BackupSource) AgentMemory(ctx context.Context, project objectids.ProjectID, yield func(projectbackup.MemoryEntry) error) error {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT e.application_id, e.kind, e.content, e.pinned, e.status, e.written_by_kind, e.created_at, e.updated_at
		FROM %s.agent_memory_entries e
		WHERE e.subject_user_id IS NULL AND e.status = 'active' AND e.kind <> 'cursor'
		ORDER BY e.application_id, e.id`, s))
	if err != nil {
		return fmt.Errorf("backup: read the agent memory: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var app objectids.ApplicationID
		var entry projectbackup.MemoryEntry
		if err := rows.Scan(&app, &entry.Kind, &entry.Content, &entry.Pinned, &entry.Status, &entry.WrittenByKind, &entry.CreatedAt, &entry.UpdatedAt); err != nil {
			return err
		}
		entry.Agent = app.String()
		if err := yield(entry); err != nil {
			return err
		}
	}
	return rows.Err()
}

// LeftOut counts what a backup never holds in this version. Only types that are
// cheap and certain are counted; a type that is not counted is not listed.
func (b *BackupSource) LeftOut(ctx context.Context, project objectids.ProjectID) (excluded, notIncluded []projectbackup.CountRecord, err error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return nil, nil, err
	}
	count := func(label, reason, query string, args ...any) error {
		var n int
		if err := b.h.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			return fmt.Errorf("backup: count %s: %w", label, err)
		}
		if n > 0 {
			excluded = append(excluded, projectbackup.CountRecord{Type: label, Count: n, Reason: reason, Code: "left_out_" + strings.ReplaceAll(label, ".", "_")})
		}
		return nil
	}
	// Trigger tokens are credentials with no setting of their own: never carried.
	if err := count("pipeline_triggers", "Trigger tokens are credentials. Make new triggers after the restore.", fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_triggers WHERE revoked_at IS NULL`, s)); err != nil {
		return nil, nil, err
	}
	// A schedule or a webhook that targets a chat thread belongs to the chats.
	if err := count("thread_schedules", "A schedule of a chat thread belongs to the chat.", fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_schedules WHERE target_kind <> 'pipeline'`, s)); err != nil {
		return nil, nil, err
	}
	if err := count("thread_webhooks", "A webhook of a chat thread belongs to the chat.", fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE revoked_at IS NULL AND target_kind NOT IN ('pipeline', 'agent')`, s)); err != nil {
		return nil, nil, err
	}
	// Every table that the reviewed list leaves out on purpose, counted for this
	// project, in a fixed order.
	names := make([]string, 0, len(projectbackup.LeftOut))
	for name := range projectbackup.LeftOut {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		left := projectbackup.LeftOut[name]
		query := fmt.Sprintf(`SELECT count(*) FROM %s.%s`, s, pgx.Identifier{name}.Sanitize())
		if left.Where != "" {
			query += " WHERE " + left.Where
		}
		if err := count(name, left.Reason, query); err != nil {
			return nil, nil, err
		}
	}
	// Tables that a backup carries in part: the line says what is not carried.
	// The credentials are carried only with passwords and keys, and the service
	// takes the line out when they travel.
	if err := count("configuration", projectbackup.ReasonCredentialNames,
		fmt.Sprintf(`SELECT count(*) FROM %s.configuration WHERE section = ANY($1::text[])`, s), projectbackup.CredentialSections); err != nil {
		return nil, nil, err
	}
	partly := []struct{ name, query string }{
		{"configuration_settings", fmt.Sprintf(`SELECT count(*) FROM %s.configuration WHERE NOT (COALESCE(section, '') = ANY($1::text[]))`, s)},
		{"eval_dimensions_not_project", fmt.Sprintf(`SELECT count(*) FROM %s.eval_dimensions WHERE tier <> 'project'`, s)},
		{"eval_suite_excluded_cases", fmt.Sprintf(`SELECT count(*) FROM %s.eval_suites WHERE jsonb_array_length(excluded_case_ids) > 0`, s)},
	}
	for _, line := range partly {
		var args []any
		if line.name == "configuration_settings" {
			args = []any{projectbackup.CredentialSections}
		}
		if err := count(line.name, projectbackup.PartlyLeftOut[line.name], line.query, args...); err != nil {
			return nil, nil, err
		}
	}
	shared := make([]string, 0, len(projectbackup.SharedLeftOut))
	for name := range projectbackup.SharedLeftOut {
		shared = append(shared, name)
	}
	sort.Strings(shared)
	for _, name := range shared {
		left := projectbackup.SharedLeftOut[name]
		schema, table, _ := strings.Cut(name, ".")
		// The column that names the project is project_guid or project_id; the
		// compare is on text, so an old integer column cannot fail the count.
		var column string
		if err := b.h.pool.QueryRow(ctx, `SELECT column_name FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = $2 AND column_name IN ('project_guid', 'project_id')
			ORDER BY column_name LIMIT 1`, schema, table).Scan(&column); err != nil {
			return nil, nil, fmt.Errorf("backup: find the project column of %s: %w", name, err)
		}
		query := fmt.Sprintf(`SELECT count(*) FROM %s.%s WHERE %s::text = $1`, pgx.Identifier{schema}.Sanitize(), pgx.Identifier{table}.Sanitize(), pgx.Identifier{column}.Sanitize())
		if err := count(name, left.Reason, query, project.String()); err != nil {
			return nil, nil, err
		}
	}
	return excluded, nil, nil
}

// standaloneToolkits reads every toolkit of the project whose import_uuid is not
// in seen, through the same export rule as the toolkits of an agent: the
// credentials are withheld. A toolkit is never left out because no agent uses it.
func (b *BackupSource) standaloneToolkits(ctx context.Context, s string, seen map[string]bool) ([]map[string]any, error) {
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT t.id, t.name, t.type, COALESCE(t.settings::text, '{}')
		FROM %s.elitea_tools t ORDER BY t.created_at, t.id`, s))
	if err != nil {
		return nil, fmt.Errorf("backup: list the toolkits: %w", err)
	}
	var toolkits []map[string]any
	for rows.Next() {
		var toolID objectids.ToolkitID
		var name, toolType, settingsText string
		if err := rows.Scan(&toolID, &name, &toolType, &settingsText); err != nil {
			rows.Close()
			return nil, fmt.Errorf("backup: scan a toolkit: %w", err)
		}
		importUUID := "tool-" + toolID.String()
		if seen[importUUID] {
			continue
		}
		var stored map[string]any
		if err := json.Unmarshal([]byte(settingsText), &stored); err != nil {
			rows.Close()
			return nil, fmt.Errorf("backup: decode the settings of toolkit %s: %w", toolID, err)
		}
		if stored == nil {
			stored = map[string]any{}
		}
		seen[importUUID] = true
		toolkits = append(toolkits, map[string]any{
			"entity": "toolkits", "id": toolID, "name": name, "type": toolType, "import_uuid": importUUID, "settings": stored,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backup: read the toolkits: %w", err)
	}
	export := b.h.toolkitSettingsExporter()
	for _, toolkit := range toolkits {
		toolkitType, _ := toolkit["type"].(string)
		settings, _ := toolkit["settings"].(map[string]any)
		exported, err := export(ctx, toolkitType, settings)
		if err != nil {
			return nil, fmt.Errorf("backup: export toolkit %v: %w", toolkit["id"], err)
		}
		toolkit["settings"] = exported
	}
	return toolkits, nil
}

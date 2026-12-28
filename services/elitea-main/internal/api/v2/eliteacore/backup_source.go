package eliteacore

import (
	"context"
	"errors"
	"fmt"
	"io"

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
	count := func(label, query string) error {
		var n int
		if err := b.h.pool.QueryRow(ctx, query).Scan(&n); err != nil {
			return fmt.Errorf("backup: count %s: %w", label, err)
		}
		if n > 0 {
			excluded = append(excluded, projectbackup.CountRecord{Type: label, Count: n})
		}
		return nil
	}
	// Trigger tokens are credentials with no setting of their own: never carried.
	if err := count("pipeline_triggers", fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_triggers WHERE revoked_at IS NULL`, s)); err != nil {
		return nil, nil, err
	}
	// A schedule or a webhook that targets a chat thread belongs to the chats.
	if err := count("thread_schedules", fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_schedules WHERE target_kind <> 'pipeline'`, s)); err != nil {
		return nil, nil, err
	}
	if err := count("thread_webhooks", fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE revoked_at IS NULL AND target_kind NOT IN ('pipeline', 'agent')`, s)); err != nil {
		return nil, nil, err
	}
	return excluded, nil, nil
}

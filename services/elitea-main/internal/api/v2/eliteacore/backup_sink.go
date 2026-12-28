package eliteacore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// ProjectLifecycle removes the project of a restore into a new project when the
// restore fails. The product code composes it from the provisioner.
type ProjectLifecycle interface {
	Remove(ctx context.Context, project objectids.ProjectID) error
}

// BackupSink writes a restore (issue 3920). It does not write a second import:
// the definitions go through the same validators and the same runImport as the
// import routes, in one transaction.
type BackupSink struct {
	h        *Handler
	projects ProjectLifecycle
	// attachments is the store of the attachment records of restored chats.
	attachments conversations.AttachmentStore
}

// NewBackupSink builds the writer on the handler that owns the import code.
func NewBackupSink(h *Handler, projects ProjectLifecycle) *BackupSink {
	return &BackupSink{h: h, projects: projects}
}

var _ projectbackup.Sink = (*BackupSink)(nil)

// RemoveProject removes a project that a failed restore made.
func (k *BackupSink) RemoveProject(ctx context.Context, project objectids.ProjectID) error {
	if k.projects == nil {
		return nil
	}
	return k.projects.Remove(ctx, project)
}

// TakenNames lists the names in use, by type, in lower case.
func (k *BackupSink) TakenNames(ctx context.Context, target objectids.ProjectID) (map[string]map[string]bool, error) {
	s, err := tenantschema.Quote(target.String())
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	queries := []struct{ key, sql string }{
		{projectbackup.TypeApplication, fmt.Sprintf(`SELECT lower(a.name) FROM %s.applications a WHERE `+repos.NotSystemApplicationSQL("a"), s)},
		{projectbackup.TypeToolkit, fmt.Sprintf(`SELECT lower(name) FROM %s.elitea_tools`, s)},
		{projectbackup.TypeSkill, fmt.Sprintf(`SELECT lower(name) FROM %s.skills`, s)},
		{projectbackup.TypeDimension, fmt.Sprintf(`SELECT lower(name) FROM %s.eval_dimensions`, s)},
		{projectbackup.TypeSuite, fmt.Sprintf(`SELECT lower(name) FROM %s.eval_suites`, s)},
	}
	for _, kind := range []string{"agent", "pipeline", "skill", "toolkit", "mcp"} {
		queries = append(queries, struct{ key, sql string }{
			projectbackup.TypeFolderPrefix + kind,
			fmt.Sprintf(`SELECT lower(name) FROM %s.project_folders WHERE entity_kind = '%s'`, s, kind),
		})
	}
	for _, q := range queries {
		rows, err := k.h.pool.Query(ctx, q.sql)
		if err != nil {
			return nil, fmt.Errorf("restore: read the names in use: %w", err)
		}
		set := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return nil, err
			}
			set[name] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out[q.key] = set
	}
	return out, nil
}

func flatten(defs projectbackup.Definitions) []any {
	entities := make([]any, 0, len(defs.Applications)+len(defs.Toolkits)+len(defs.Skills))
	for _, entry := range defs.Applications {
		entry["entity"] = "applications"
		entities = append(entities, entry)
	}
	for _, entry := range defs.Toolkits {
		entry["entity"] = "toolkits"
		entities = append(entities, entry)
	}
	for _, entry := range defs.Skills {
		entry["entity"] = "skills"
		entities = append(entities, entry)
	}
	return entities
}

// ErrRestoreRefused is a refusal of the import validators. Its text names a
// field and a rule, never a value of the archive.
var ErrRestoreRefused = errors.New("restore: the archive was refused by the import rules")

// Validate runs the validators of the import and writes nothing.
func (k *BackupSink) Validate(ctx context.Context, target objectids.ProjectID, person objectids.UserID, defs projectbackup.Definitions) error {
	if !target.Valid() {
		// A new project has no run caps yet; the validators run again against
		// the project once it exists.
		return nil
	}
	refusal, err := k.h.validateImportEntities(ctx, target.String(), flatten(defs))
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("%w: %s (%s)", ErrRestoreRefused, refusal.Field, refusal.Rule)
	}
	return nil
}

// Apply writes everything in one transaction: the definitions through runImport,
// the skill file rows, and the agent memory. The bytes of the skill files are
// stored first, content addressed; if the transaction fails they are orphans
// that the sweep removes.
func (k *BackupSink) Apply(ctx context.Context, in projectbackup.ApplyInput) (projectbackup.ApplyResult, error) {
	var result projectbackup.ApplyResult
	user, err := ownership.NewUserID(in.Person)
	if err != nil {
		return result, err
	}
	projectID := in.Target.String()
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return result, err
	}
	// A suspended project takes no new work. A restore only adds; it never
	// removes or changes what a legal hold keeps, so the hold needs no more.
	var suspended bool
	if err := k.h.pool.QueryRow(ctx, `SELECT suspended FROM centry.project WHERE id = $1`, in.Target).Scan(&suspended); err != nil {
		return result, fmt.Errorf("restore: read the state of the project: %w", err)
	}
	if suspended {
		return result, projectbackup.ErrTargetSuspended
	}
	if len(in.KeptTitles) > 0 || len(in.KeptSecrets) > 0 {
		ctx = withKeptBindings(ctx, in.KeptTitles, in.KeptSecrets)
	}
	entities := flatten(in.Definitions)
	if refusal, err := k.h.validateImportEntities(ctx, projectID, entities); err != nil {
		return result, err
	} else if refusal != nil {
		return result, fmt.Errorf("%w: %s (%s)", ErrRestoreRefused, refusal.Field, refusal.Rule)
	}
	for _, file := range in.Files {
		entry := skills.SkillFileEntry{Path: file.Path, Size: file.Size, SHA256: file.SHA256, ContentType: file.ContentType, IsText: file.IsText}
		body, err := in.OpenFile(file.SHA256)
		if err != nil {
			return result, err
		}
		stageErr := repos.StageSkillFileBlob(ctx, k.h.store, projectID, entry, body)
		_, drain := io.Copy(io.Discard, body) // reaching the end makes the archive reader check the hash
		_ = body.Close()
		if stageErr != nil {
			return result, fmt.Errorf("restore: store a skill file: %w", stageErr)
		}
		if drain != nil {
			return result, projectbackup.ErrUnreadable
		}
	}

	// Chats and personal memory (step D). What a person may restore is decided
	// first and writes nothing; the attachment bytes are stored before the
	// transaction and taken back when it fails.
	var chats *chatAnalysis
	var storedChats []storedAttachment
	committed := false
	if in.Chats != nil {
		chats, err = k.analyzeChats(ctx, in.Target, in.Person, *in.Chats)
		if err != nil {
			return result, err
		}
		defer func() {
			if !committed {
				k.removeStoredAttachments(ctx, in.Target, storedChats)
			}
		}()
		if in.Chats.WithChats && in.Chats.Chats != nil {
			if storedChats, err = k.storeChatAttachments(ctx, in.Target, *in.Chats, chats); err != nil {
				return result, err
			}
		}
	}

	tx, err := k.h.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once Commit has run
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "elitea.project_restore:"+projectID); err != nil {
		return result, err
	}
	outcome := k.h.runImport(ctx, tx, s, projectID, user, entities, nil)
	if outcome.failed() {
		return result, fmt.Errorf("restore: the import rules refused an object: %s", firstImportError(outcome))
	}
	if err := attachRestoredSkillFiles(ctx, tx, projectID, outcome, in.Files); err != nil {
		return result, err
	}
	pendingMemory := 0
	if in.WithMemory && in.Memory != nil {
		var err error
		if pendingMemory, err = restoreAgentMemory(ctx, tx, in.Target, in.Person, outcome, in.Memory); err != nil {
			return result, err
		}
	}
	historyWritten := 0
	if in.WithHistory && in.History != nil {
		var err error
		if historyWritten, err = restoreRunHistory(ctx, tx, in.Target, outcome, in.History); err != nil {
			return result, err
		}
	}
	skipped, written, err := restoreAutomation(ctx, tx, s, projectID, in.Person, outcome, in.Definitions)
	if err != nil {
		return result, err
	}
	evalSkipped, evalWritten, err := restoreEvaluation(ctx, tx, s, in.Person, in.Definitions, in.NewProject)
	if err != nil {
		return result, err
	}
	skipped, written = append(skipped, evalSkipped...), append(written, evalWritten...)
	if chats != nil {
		if err := k.writeChats(ctx, tx, s, in.Target, in.Person, outcome, *in.Chats, chats); err != nil {
			return result, err
		}
	}
	result.Objects = append([]projectbackup.ObjectPlan{
		{Type: "application", Create: len(outcome.resultAgents)},
		{Type: "toolkit", Create: len(outcome.resultToolkits)},
		{Type: "skill", Create: len(outcome.resultSkills)},
	}, written...)
	if historyWritten > 0 {
		result.Objects = append(result.Objects, projectbackup.ObjectPlan{Type: "run", Create: historyWritten})
	}
	if pendingMemory > 0 {
		result.Objects = append(result.Objects, projectbackup.ObjectPlan{Type: "memory", Create: pendingMemory})
	}
	result.Skipped = append(result.Skipped, skipped...)
	result.ModelsMissing = modelsMissing(outcome.resultAgents)
	if chats != nil {
		done := chats.finish()
		result.Objects = append(result.Objects,
			projectbackup.ObjectPlan{Type: "chat", Create: done.Chats},
			projectbackup.ObjectPlan{Type: "attachment", Create: done.Attachments},
			projectbackup.ObjectPlan{Type: "personal_memory", Create: done.PersonalMemory})
		for _, cannot := range done.Cannot {
			result.Skipped = append(result.Skipped, projectbackup.Skipped(cannot))
		}
	}
	// The marker that this restore was applied is written in the SAME transaction
	// as the objects: a worker that is taken over after a crash finds it and
	// never applies a second time.
	if in.JobID != "" {
		query, args := projectbackup.MarkAppliedArgs(in.JobID, result)
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return result, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	committed = true
	return result, nil
}

func attachRestoredSkillFiles(ctx context.Context, tx pgx.Tx, projectID string, outcome importOutcome, files []projectbackup.SkillFile) error {
	type key struct{ skill, version string }
	grouped := map[key][]skills.SkillFileEntry{}
	for _, file := range files {
		k := key{file.Skill, file.Version}
		grouped[k] = append(grouped[k], skills.SkillFileEntry{
			Path: file.Path, PathLower: strings.ToLower(file.Path), Size: file.Size, SHA256: file.SHA256,
			ContentType: file.ContentType, IsText: file.IsText,
		})
	}
	for k, entries := range grouped {
		created, ok := outcome.skills[k.skill]
		if !ok {
			return fmt.Errorf("restore: a file names a skill that the archive does not hold")
		}
		versionID, ok := created.versionID(k.version)
		if !ok {
			return fmt.Errorf("restore: a file names a skill version that was not written")
		}
		if err := repos.AttachSkillVersionFiles(ctx, tx, projectID, versionID.String(), entries); err != nil {
			return err
		}
	}
	return nil
}

// restoreAgentMemory writes the memory of the agents as PENDING entries, written
// by the person who restores, through the one write that an import uses. The
// owner of the agent reviews them, as for the memory seeds of an agent file: a
// memory is text that a model reads later, so it is not trusted on arrival.
// backupBatch is how many rows of history or memory go in one round trip.
const backupBatch = 500

func restoreAgentMemory(ctx context.Context, tx pgx.Tx, target objectids.ProjectID, person objectids.UserID, outcome importOutcome, memory func(func(projectbackup.MemoryEntry) error) error) (int, error) {
	written := 0
	// Entries go in batches of backupBatch, one round trip each: a project with
	// many entries is not one round trip per entry.
	pending := make([]repos.AgentMemorySeedFor, 0, backupBatch)
	flush := func() error {
		if err := repos.InsertAgentMemorySeedBatch(ctx, tx, target, person, pending); err != nil {
			return err
		}
		written += len(pending)
		pending = pending[:0]
		return nil
	}
	err := memory(func(entry projectbackup.MemoryEntry) error {
		agent, ok := outcome.agents[entry.Agent]
		if !ok {
			return nil // the agent is not in this archive
		}
		kind := agentmemory.Kind(entry.Kind)
		if !kind.AgentWritable() {
			return nil
		}
		pending = append(pending, repos.AgentMemorySeedFor{
			Application: agent.appID, Seed: repos.AgentMemorySeed{Kind: kind, Content: entry.Content, Pinned: entry.Pinned},
		})
		if len(pending) >= backupBatch {
			return flush()
		}
		return nil
	})
	if err != nil {
		return written, err
	}
	return written, flush()
}

// modelsMissing lists, by name and without repeats, the models that the agents
// of an import named and this installation does not hold: each such agent was
// given the default model, and the person is told which model it was meant for.
func modelsMissing(agents []map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	for _, agent := range agents {
		model, ok := agent["model"].(*importModelResolution)
		if !ok || model == nil || !model.Defaulted || model.Requested == "" || seen[model.Requested] {
			continue
		}
		seen[model.Requested] = true
		out = append(out, model.Requested)
	}
	sort.Strings(out)
	return out
}

// ModelsMissing names the models that the agents of the archive request and the
// catalogue of the project does not hold. It reads the catalogue as an import
// does, and writes nothing.
func (k *BackupSink) ModelsMissing(ctx context.Context, target objectids.ProjectID, defs projectbackup.Definitions) ([]string, error) {
	resolver := k.h.importModelResolverFor(ctx, target.String())
	if !resolver.ready {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, application := range defs.Applications {
		versions, _ := application["versions"].([]any)
		for _, raw := range versions {
			version, _ := raw.(map[string]any)
			settings, _ := version["llm_settings"].(map[string]any)
			name, _ := settings["model_name"].(string)
			name = strings.TrimSpace(name)
			if name == "" || seen[name] || resolver.find(name, settings) != nil {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

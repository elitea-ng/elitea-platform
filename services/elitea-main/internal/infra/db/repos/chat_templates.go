package repos

// Chat templates (issue 4237): the store over shared/0408's
// elitea_chat.chat_templates and chat_template_participants.
//
// The limit of five and the single default are the database's, not this
// file's: slot is 1..5 under a unique key, and a partial unique index allows
// one default per project. This code only picks the lowest free slot and, when
// a concurrent save took it (or the default) first, tries again.
//
// A participant lives in a tenant schema, so the table holds no foreign key. A
// read resolves each id to its current name there; an id that is not found
// (deleted) drops out of the answer, and the next save of the template no
// longer stores it. This store never checks who may USE a participant: the web
// adds them through the participant routes, which do.

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

const (
	chatTemplateNameKey    = "chat_templates_project_name_key"
	chatTemplateSlotKey    = "chat_templates_project_slot_key"
	chatTemplateDefaultKey = "chat_templates_one_default_key"
	// chatTemplateSaveAttempts is how often a save is tried when a concurrent
	// save took its slot or the default first.
	chatTemplateSaveAttempts = 5
)

// ChatTemplates is the template store.
type ChatTemplates struct {
	pool *pgxpool.Pool
}

// NewChatTemplates builds the store. A nil pool answers nil.
func NewChatTemplates(pool *pgxpool.Pool) *ChatTemplates {
	if pool == nil {
		return nil
	}
	return &ChatTemplates{pool: pool}
}

// List answers the project's templates by slot, each with the participants
// that still exist, under the name they have now. It is the server's view: it
// names every participant. A request reads with ListFor.
func (s *ChatTemplates) List(ctx context.Context, projectID int64) ([]chattemplates.Stored, error) {
	return s.list(ctx, projectID, 0)
}

// ListFor is List for a person. A participant that sits in a folder which denies
// that person access drops out of the answer with its name, as it drops out of
// their agent, toolkit and skill lists: a template must not tell a name the
// person could not find by hand.
func (s *ChatTemplates) ListFor(ctx context.Context, projectID, viewer int64) ([]chattemplates.Stored, error) {
	if viewer <= 0 {
		return nil, errors.New("chat templates: the list for a person names no person")
	}
	return s.list(ctx, projectID, viewer)
}

func (s *ChatTemplates) list(ctx context.Context, projectID, viewer int64) ([]chattemplates.Stored, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, project_id, name, is_default, created_by, created_at, updated_at
FROM elitea_chat.chat_templates WHERE project_id = $1 ORDER BY slot`, projectID)
	if err != nil {
		return nil, fmt.Errorf("chat templates: list: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (chattemplates.Stored, error) {
		var template chattemplates.Stored
		err := row.Scan(&template.ID, &template.ProjectID, &template.Name, &template.Default,
			&template.CreatedBy, &template.CreatedAt, &template.UpdatedAt)
		return template, err
	})
	if err != nil {
		return nil, fmt.Errorf("chat templates: list: %w", err)
	}
	if err := s.loadParticipants(ctx, stored, viewer); err != nil {
		return nil, err
	}
	return stored, nil
}

// Get answers one template of the project (the server's view, as List).
func (s *ChatTemplates) Get(ctx context.Context, projectID, templateID int64) (chattemplates.Stored, error) {
	return s.get(ctx, projectID, templateID, 0)
}

func (s *ChatTemplates) get(ctx context.Context, projectID, templateID, viewer int64) (chattemplates.Stored, error) {
	all, err := s.list(ctx, projectID, viewer)
	if err != nil {
		return chattemplates.Stored{}, err
	}
	for _, template := range all {
		if template.ID == templateID {
			return template, nil
		}
	}
	return chattemplates.Stored{}, chattemplates.ErrNotFound
}

func (s *ChatTemplates) loadParticipants(ctx context.Context, templates []chattemplates.Stored, viewer int64) error {
	if len(templates) == 0 {
		return nil
	}
	ids := make([]int64, len(templates))
	index := make(map[int64]int, len(templates))
	for i, template := range templates {
		ids[i] = template.ID
		index[template.ID] = i
	}
	rows, err := s.pool.Query(ctx, `
SELECT template_id, kind, entity_id, entity_project_id
FROM elitea_chat.chat_template_participants WHERE template_id = ANY($1) ORDER BY template_id, position`, ids)
	if err != nil {
		return fmt.Errorf("chat templates: read the participants: %w", err)
	}
	type entry struct {
		template int64
		chattemplates.Participant
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var item entry
		var kind string
		err := row.Scan(&item.template, &kind, &item.ID, &item.ProjectID)
		item.Kind = chattemplates.Kind(kind)
		return item, err
	})
	if err != nil {
		return fmt.Errorf("chat templates: read the participants: %w", err)
	}
	all := make([]chattemplates.Participant, len(entries))
	for i, item := range entries {
		all[i] = item.Participant
	}
	names, err := s.names(ctx, templates[0].ProjectID, all, viewer)
	if err != nil {
		return err
	}
	for _, item := range entries {
		name, found := names[item.Participant]
		if !found {
			continue
		}
		position := index[item.template]
		templates[position].Participants = append(templates[position].Participants,
			chattemplates.Resolved{Participant: item.Participant, Name: name})
	}
	return nil
}

// names resolves participants to their current names in their tenant schemas.
// A participant that is not found is absent from the answer. own is the
// template's project: an agent or a pipeline of another project (the public
// one) is found only once it is published, as the catalogue lists it, so a
// template never tells a draft's name.
func (s *ChatTemplates) names(ctx context.Context, own int64, participants []chattemplates.Participant, viewer int64) (map[chattemplates.Participant]string, error) {
	type group struct {
		project int64
		kind    chattemplates.Kind
	}
	grouped := map[group][]int64{}
	for _, participant := range participants {
		key := group{participant.ProjectID, participant.Kind}
		grouped[key] = append(grouped[key], participant.ID)
	}
	found := make(map[chattemplates.Participant]string, len(participants))
	keys := make([]group, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].project != keys[j].project {
			return keys[i].project < keys[j].project
		}
		return keys[i].kind < keys[j].kind
	})
	for _, key := range keys {
		schema, err := tenantschema.QuoteInt(key.project)
		if err != nil {
			continue
		}
		query, args, err := s.visibleNameQuery(ctx, schema, key.kind, key.project != own, grouped[key], viewer)
		if err != nil {
			return nil, err
		}
		rows, err := s.pool.Query(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("chat templates: read the %s names: %w", key.kind, err)
		}
		var id int64
		var name string
		if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
			found[chattemplates.Participant{Kind: key.kind, ID: id, ProjectID: key.project}] = name
			return nil
		}); err != nil {
			return nil, fmt.Errorf("chat templates: read the %s names: %w", key.kind, err)
		}
	}
	return found, nil
}

// visibleNameQuery is chatTemplateNameQuery for a person: where the schema holds
// the optional folder access projection, an entity in a folder that denies the
// person access is left out (foldervisibility, as every list applies it). A
// viewer of 0 is the server's view and filters nothing.
func (s *ChatTemplates) visibleNameQuery(ctx context.Context, schema string, kind chattemplates.Kind, foreign bool, ids []int64, viewer int64) (string, []any, error) {
	query, args := chatTemplateNameQuery(schema, kind, foreign), []any{ids}
	if viewer <= 0 {
		return query, args, nil
	}
	access, err := foldervisibility.ResolveFor(ctx, s.pool, schema, viewer)
	if err != nil {
		return "", nil, fmt.Errorf("chat templates: folder access: %w", err)
	}
	if !access.FolderRestrictions {
		return query, args, nil
	}
	folderKind := "toolkit"
	switch kind {
	case chattemplates.KindAgent:
		folderKind = "agent"
	case chattemplates.KindPipeline:
		folderKind = "pipeline"
	case chattemplates.KindSkill:
		folderKind = "skill"
	}
	return query + " AND " + foldervisibility.ExclusionSQL(schema, "e.id", "$2", "$3"), append(args, []string{folderKind}, viewer), nil
}

// chatTemplateMCPToolkit is the server form of the web `isMcpToolkit` rule,
// as toolkits' mcpToolkitPredicate: type 'mcp', a 'mcp_*' type, or meta.mcp
// true. It holds a literal %, so it is joined, never passed as a format.
const chatTemplateMCPToolkit = `(type = 'mcp' OR type LIKE 'mcp\_%' ESCAPE '\' OR COALESCE(meta->'mcp' = 'true'::jsonb, false))`

// chatTemplateNameQuery answers (id, name) of the entities of one kind among
// $1 in one tenant schema. A pipeline is an application with a pipeline
// version (applicationHasPipelineVersionSQL, the rule the agent and pipeline
// lists share); a toolkit and an MCP are the two halves of elitea_tools, and a
// sub-agent entry (type application) is neither.
func chatTemplateNameQuery(schema string, kind chattemplates.Kind, foreign bool) string {
	published := ""
	if foreign {
		published = " AND EXISTS (SELECT 1 FROM " + schema + ".application_versions pv WHERE pv.application_id = e.id AND pv.status = 'published')"
	}
	switch kind {
	case chattemplates.KindAgent:
		return "SELECT e.id::bigint, e.name FROM " + schema + ".applications e WHERE e.id = ANY($1) AND NOT " + applicationIsPipelineSQL(schema, "e") + published
	case chattemplates.KindPipeline:
		return "SELECT e.id::bigint, e.name FROM " + schema + ".applications e WHERE e.id = ANY($1) AND " + applicationIsPipelineSQL(schema, "e") + published
	case chattemplates.KindToolkit:
		return "SELECT e.id::bigint, e.name FROM " + schema + ".elitea_tools e WHERE e.id = ANY($1) AND type <> 'application' AND NOT " + chatTemplateMCPToolkit
	case chattemplates.KindMCP:
		return "SELECT e.id::bigint, e.name FROM " + schema + ".elitea_tools e WHERE e.id = ANY($1) AND type <> 'application' AND " + chatTemplateMCPToolkit
	default:
		return "SELECT e.id::bigint, e.name FROM " + schema + ".skills e WHERE e.id = ANY($1)"
	}
}

// requireExisting refuses a template that names a participant the project does
// not hold, or that the person saving may not see (a folder that denies them
// access), by position. The two answers are the same, so a save tells nothing
// about what the person cannot see.
func (s *ChatTemplates) requireExisting(ctx context.Context, own int64, participants []chattemplates.Participant, viewer int64) error {
	names, err := s.names(ctx, own, participants, viewer)
	if err != nil {
		return err
	}
	for index, participant := range participants {
		if _, found := names[participant]; !found {
			return &chattemplates.ParticipantUnavailable{Position: index + 1, Kind: participant.Kind}
		}
	}
	return nil
}

// Create saves a template in the lowest free slot of the project.
func (s *ChatTemplates) Create(ctx context.Context, projectID, actorID int64, template chattemplates.Template) (chattemplates.Stored, error) {
	if err := s.requireExisting(ctx, projectID, template.Participants, actorID); err != nil {
		return chattemplates.Stored{}, err
	}
	var id int64
	err := retryChatTemplateSave(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			var slot *int
			if err := tx.QueryRow(ctx, `
SELECT min(candidate) FROM generate_series(1, $2::int) AS candidate
WHERE NOT EXISTS (SELECT 1 FROM elitea_chat.chat_templates WHERE project_id = $1 AND slot = candidate)`,
				projectID, chattemplates.MaxTemplates).Scan(&slot); err != nil {
				return err
			}
			if slot == nil {
				return chattemplates.ErrLimit
			}
			if template.Default {
				if err := clearChatTemplateDefault(ctx, tx, projectID); err != nil {
					return err
				}
			}
			if err := tx.QueryRow(ctx, `
INSERT INTO elitea_chat.chat_templates (project_id, slot, name, is_default, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING id`,
				projectID, *slot, template.Name, template.Default, actorID).Scan(&id); err != nil {
				return err
			}
			return writeChatTemplateParticipants(ctx, tx, id, template.Participants)
		})
	})
	if err != nil {
		return chattemplates.Stored{}, err
	}
	return s.get(ctx, projectID, id, actorID)
}

// Update replaces a template's name, default flag and participants, as the
// server (no folder access is applied). A request saves with UpdateFor.
func (s *ChatTemplates) Update(ctx context.Context, projectID, templateID int64, template chattemplates.Template) (chattemplates.Stored, error) {
	return s.update(ctx, projectID, templateID, 0, template)
}

// UpdateFor is Update for a person: a participant they may not see is refused
// like one that does not exist, and the answer lists what they may see.
func (s *ChatTemplates) UpdateFor(ctx context.Context, projectID, templateID, actorID int64, template chattemplates.Template) (chattemplates.Stored, error) {
	if actorID <= 0 {
		return chattemplates.Stored{}, errors.New("chat templates: the save names no person")
	}
	return s.update(ctx, projectID, templateID, actorID, template)
}

func (s *ChatTemplates) update(ctx context.Context, projectID, templateID, actorID int64, template chattemplates.Template) (chattemplates.Stored, error) {
	if err := s.requireExisting(ctx, projectID, template.Participants, actorID); err != nil {
		return chattemplates.Stored{}, err
	}
	err := retryChatTemplateSave(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			var locked int64
			if err := tx.QueryRow(ctx, `
SELECT id FROM elitea_chat.chat_templates WHERE project_id = $1 AND id = $2 FOR UPDATE`,
				projectID, templateID).Scan(&locked); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return chattemplates.ErrNotFound
				}
				return err
			}
			if template.Default {
				if err := clearChatTemplateDefault(ctx, tx, projectID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `
UPDATE elitea_chat.chat_templates
SET name = $3, is_default = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND id = $2`, projectID, templateID, template.Name, template.Default); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM elitea_chat.chat_template_participants WHERE template_id = $1`, templateID); err != nil {
				return err
			}
			return writeChatTemplateParticipants(ctx, tx, templateID, template.Participants)
		})
	})
	if err != nil {
		return chattemplates.Stored{}, err
	}
	return s.get(ctx, projectID, templateID, actorID)
}

// Delete deletes a template of the project. Chats that started from it are
// not touched: they hold their own participants.
func (s *ChatTemplates) Delete(ctx context.Context, projectID, templateID int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM elitea_chat.chat_templates WHERE project_id = $1 AND id = $2`, projectID, templateID)
	if err != nil {
		return fmt.Errorf("chat templates: delete: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return chattemplates.ErrNotFound
	}
	return nil
}

func clearChatTemplateDefault(ctx context.Context, tx pgx.Tx, projectID int64) error {
	_, err := tx.Exec(ctx, `UPDATE elitea_chat.chat_templates SET is_default = false WHERE project_id = $1 AND is_default`, projectID)
	return err
}

func writeChatTemplateParticipants(ctx context.Context, tx pgx.Tx, templateID int64, participants []chattemplates.Participant) error {
	for index, participant := range participants {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_chat.chat_template_participants (template_id, position, kind, entity_id, entity_project_id)
VALUES ($1, $2, $3, $4, $5)`, templateID, index+1, string(participant.Kind), participant.ID, participant.ProjectID); err != nil {
			return err
		}
	}
	return nil
}

// retryChatTemplateSave runs one save, again when it lost a race for the slot
// or for the default (the unique keys decide who won), and maps the keys'
// refusals to the domain's. A taken name is never retried.
func retryChatTemplateSave(save func() error) error {
	var err error
	for attempt := 0; attempt < chatTemplateSaveAttempts; attempt++ {
		err = save()
		switch {
		case err == nil:
			return nil
		case isUniqueViolation(err, chatTemplateNameKey):
			return chattemplates.ErrNameTaken
		case isUniqueViolation(err, chatTemplateSlotKey), isUniqueViolation(err, chatTemplateDefaultKey):
			continue
		case errors.Is(err, chattemplates.ErrLimit), errors.Is(err, chattemplates.ErrNotFound):
			return err
		default:
			return fmt.Errorf("chat templates: save: %w", err)
		}
	}
	// The slot or the default stayed contested through every attempt.
	return chattemplates.ErrConflict
}

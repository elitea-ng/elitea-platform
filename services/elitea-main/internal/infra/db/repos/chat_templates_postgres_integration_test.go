package repos

// Chat templates against a real PostgreSQL (issue 4237): the CRUD of
// shared/0408, names read at list time (a rename shows, a deletion drops the
// participant), the limit of five and the single default held by the database
// itself, and a refusal for a participant the project does not hold. Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
)

const templateActor = 7

func newChatTemplatesPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	for _, statement := range []string{
		`INSERT INTO p_1.applications (id, name, description, owner_id) VALUES
		 (231, 'Mira', 'agent', 7), (232, 'Nightly', 'pipeline', 7)`,
		`INSERT INTO p_1.application_versions (id, application_id, name, status, author_id, uuid, llm_settings, instructions,
		 conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
		 (241, 231, 'base', 'draft', 7, '90000000-0000-4000-8000-000000000241', '{}'::jsonb, '', '[]'::json, '', 'agent',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		 (242, 232, 'base', 'draft', 7, '90000000-0000-4000-8000-000000000242', '{}'::jsonb, '', '[]'::json, '', 'pipeline',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_1.elitea_tools (id, type, name, description, settings, author_id, meta, created_at) VALUES
		 (251, 'github', 'GitHub', 'toolkit', '{}'::jsonb, 7, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		 (252, 'mcp', 'Context7', 'mcp', '{}'::jsonb, 7, '{"mcp": true}'::jsonb, now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_1.skills (id, name, description, owner_id, author_id) VALUES (261, 'Release notes', 'skill', 1, 7)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	return pool, ctx
}

func everyKind() []chattemplates.Participant {
	return []chattemplates.Participant{
		{Kind: chattemplates.KindAgent, ID: 231, ProjectID: 1},
		{Kind: chattemplates.KindPipeline, ID: 232, ProjectID: 1},
		{Kind: chattemplates.KindToolkit, ID: 251, ProjectID: 1},
		{Kind: chattemplates.KindMCP, ID: 252, ProjectID: 1},
		{Kind: chattemplates.KindSkill, ID: 261, ProjectID: 1},
	}
}

func TestChatTemplatesStoreIdsAndReadCurrentNames(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	created, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Everything", Default: true, Participants: everyKind()})
	if err != nil || created.ID == 0 || !created.Default || created.CreatedBy != 0 && created.CreatedBy != templateActor {
		t.Fatalf("created = %+v, err = %v", created, err)
	}
	names := make([]string, 0, len(created.Participants))
	for _, participant := range created.Participants {
		names = append(names, string(participant.Kind)+":"+participant.Name)
	}
	want := []string{"agent:Mira", "pipeline:Nightly", "toolkit:GitHub", "mcp:Context7", "skill:Release notes"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("participants = %v, want %v", names, want)
	}

	// A rename shows at once: the name is read, never stored.
	if _, err := pool.Exec(ctx, `UPDATE p_1.skills SET name = 'Release notes v2' WHERE id = 261`); err != nil {
		t.Fatal(err)
	}
	// A deleted participant drops out of the template.
	if _, err := pool.Exec(ctx, `DELETE FROM p_1.applications WHERE id = 231`); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, 1, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Participants) != 4 || got.Participants[3].Name != "Release notes v2" {
		t.Fatalf("after a rename and a delete = %+v", got.Participants)
	}
	for _, participant := range got.Participants {
		if participant.Kind == chattemplates.KindAgent {
			t.Fatalf("the deleted agent is still listed: %+v", got.Participants)
		}
	}

	// The next save of the template no longer stores the deleted row.
	if _, err := store.Update(ctx, 1, created.ID, chattemplates.Template{Name: "Everything", Default: true, Participants: everyKind()[1:]}); err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.chat_template_participants WHERE template_id = $1`, created.ID).Scan(&stored); err != nil || stored != 4 {
		t.Fatalf("stored participants = %d, err = %v", stored, err)
	}
}

func TestChatTemplatesRefuseWhatTheProjectDoesNotHold(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	// A skill id read as an agent is not an agent: the kind decides where the id is looked up.
	_, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Wrong kind", Participants: []chattemplates.Participant{
		{Kind: chattemplates.KindAgent, ID: 231, ProjectID: 1}, {Kind: chattemplates.KindAgent, ID: 261, ProjectID: 1},
	}})
	var unavailable *chattemplates.ParticipantUnavailable
	if !errors.As(err, &unavailable) || unavailable.Position != 2 {
		t.Fatalf("err = %v, want the second participant refused", err)
	}
	if _, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "A", Participants: everyKind()[:1]}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "a"}); !errors.Is(err, chattemplates.ErrNameTaken) {
		t.Fatalf("a name used in another case: err = %v", err)
	}
	if _, err := store.Update(ctx, 2, 1, chattemplates.Template{Name: "Elsewhere"}); !errors.Is(err, chattemplates.ErrNotFound) {
		t.Fatalf("update through another project: err = %v", err)
	}
	if err := store.Delete(ctx, 2, 1); !errors.Is(err, chattemplates.ErrNotFound) {
		t.Fatalf("delete through another project: err = %v", err)
	}
}

// The limit of five and the single default are the database's: neither a
// sixth row nor a second default can be written, by any writer.
func TestChatTemplatesLimitAndDefaultAreDatabaseConstraints(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	for index := 1; index <= chattemplates.MaxTemplates; index++ {
		if _, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: fmt.Sprintf("T%d", index), Default: index == 2}); err != nil {
			t.Fatalf("template %d: %v", index, err)
		}
	}
	if _, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Sixth"}); !errors.Is(err, chattemplates.ErrLimit) {
		t.Fatalf("the sixth template: err = %v, want ErrLimit", err)
	}
	// Past the store: a raw write of a sixth slot and of a second default.
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_chat.chat_templates (project_id, slot, name, created_by) VALUES (1, 6, 'raw', 7)`); err == nil {
		t.Fatal("the database accepted a sixth slot")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_chat.chat_templates SET is_default = true WHERE name = 'T3'`); err == nil {
		t.Fatal("the database accepted a second default")
	}

	// Making another template the default clears the first in the same step.
	all, err := store.List(ctx, 1)
	if err != nil || len(all) != 5 {
		t.Fatalf("list = %d, err = %v", len(all), err)
	}
	var third chattemplates.Stored
	for _, template := range all {
		if template.Name == "T3" {
			third = template
		}
	}
	if _, err := store.Update(ctx, 1, third.ID, chattemplates.Template{Name: "T3", Default: true}); err != nil {
		t.Fatal(err)
	}
	var defaults int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.chat_templates WHERE project_id = 1 AND is_default`).Scan(&defaults); err != nil || defaults != 1 {
		t.Fatalf("defaults = %d, err = %v", defaults, err)
	}

	// A deleted template frees its slot.
	if err := store.Delete(ctx, 1, third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Again"}); err != nil {
		t.Fatalf("a freed slot was not reused: %v", err)
	}
}

// Two people saving at the same time cannot make six templates or two
// defaults: of eight concurrent saves that each ask to be the default, at most
// five are stored and exactly one is the default.
func TestChatTemplatesConcurrentSavesCannotExceedTheLimitOrDefault(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	start := make(chan struct{})
	for index := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[index] = store.Create(ctx, 1, templateActor, chattemplates.Template{Name: fmt.Sprintf("Racer %d", index), Default: true})
		}()
	}
	close(start)
	wg.Wait()

	stored := 0
	for _, err := range errs {
		switch {
		case err == nil:
			stored++
		case errors.Is(err, chattemplates.ErrLimit), errors.Is(err, chattemplates.ErrConflict):
		default:
			t.Fatalf("a concurrent save failed with %v", err)
		}
	}
	var rows, defaults int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE is_default) FROM elitea_chat.chat_templates WHERE project_id = 1`).Scan(&rows, &defaults); err != nil {
		t.Fatal(err)
	}
	if rows != stored || rows > chattemplates.MaxTemplates || defaults != 1 {
		t.Fatalf("rows = %d (saves that succeeded: %d), defaults = %d; want at most %d rows and exactly one default", rows, stored, defaults, chattemplates.MaxTemplates)
	}
}

// A template of project 2 may name an agent of the catalogue project (here 1) only once it is published: a draft's
// name is not told to a person who can write templates in their own project, and the refusal is the same as for an id
// that does not exist.
func TestChatTemplatesNameAnotherProjectsAgentOnlyOncePublished(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO centry.project (id, create_success, suspended) VALUES (2, TRUE, FALSE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	store := NewChatTemplates(pool)
	draft := []chattemplates.Participant{{Kind: chattemplates.KindAgent, ID: 231, ProjectID: 1}}
	var unavailable *chattemplates.ParticipantUnavailable
	if _, err := store.Create(ctx, 2, templateActor, chattemplates.Template{Name: "Catalogue", Participants: draft}); !errors.As(err, &unavailable) {
		t.Fatalf("a draft agent of another project: err = %v, want it refused", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_1.application_versions SET status = 'published' WHERE id = 241`); err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(ctx, 2, templateActor, chattemplates.Template{Name: "Catalogue", Participants: draft})
	if err != nil || len(created.Participants) != 1 || created.Participants[0].Name != "Mira" {
		t.Fatalf("a published agent of another project: %+v, err = %v", created, err)
	}
	// Withdrawn after the save: the read drops it, as it drops a deleted one.
	if _, err := pool.Exec(ctx, `UPDATE p_1.application_versions SET status = 'draft' WHERE id = 241`); err != nil {
		t.Fatal(err)
	}
	listed, err := store.List(ctx, 2)
	if err != nil || len(listed) != 1 || len(listed[0].Participants) != 0 {
		t.Fatalf("after withdrawal: %+v, err = %v", listed, err)
	}
}

// A template names its participants to anyone who reads the project. A
// participant in a folder that denies a member access must not be named to that
// member (they cannot find it in their own lists), and that member cannot put
// it in a template: the refusal is the one for an id that does not exist.
func TestChatTemplatesDoNotNameWhatAFolderHidesFromAPerson(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)
	const hiddenFrom = 8
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS p_1.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS p_1.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS p_1.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id INTEGER NOT NULL, access_level VARCHAR(16) NOT NULL)`,
		`INSERT INTO p_1.entity_folders (id, entity_type) VALUES (91, 'mixed')`,
		`INSERT INTO p_1.social_folder_items (id, folder_id, entity, entity_id) VALUES
		 (91, 91, 'agent', 231), (92, 91, 'pipeline', 232), (93, 91, 'toolkit', 251), (94, 91, 'toolkit', 252), (95, 91, 'skill', 261)`,
		`INSERT INTO p_1.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (91, 91, 8, 'no_access')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed a folder: %v", err)
		}
	}
	// The administrator (7) sees everything and saves a template of every kind.
	created, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Everything", Default: true, Participants: everyKind()})
	if err != nil || len(created.Participants) != 5 {
		t.Fatalf("the administrator's save: %+v, err = %v", created.Participants, err)
	}
	// A member the folder denies reads the template with none of the five named.
	seen, err := store.ListFor(ctx, 1, hiddenFrom)
	if err != nil || len(seen) != 1 || len(seen[0].Participants) != 0 {
		t.Fatalf("the denied member reads %+v, err = %v", seen, err)
	}
	// Another member reads all five.
	if all, err := store.ListFor(ctx, 1, 9); err != nil || len(all) != 1 || len(all[0].Participants) != 5 {
		t.Fatalf("a member with no denial reads %+v, err = %v", all, err)
	}
	// The denied member cannot put one of them in a template, whatever the kind.
	for index, participant := range everyKind() {
		_, err := store.UpdateFor(ctx, 1, created.ID, hiddenFrom, chattemplates.Template{Name: "Everything", Participants: []chattemplates.Participant{participant}})
		var unavailable *chattemplates.ParticipantUnavailable
		if !errors.As(err, &unavailable) || unavailable.Position != 1 {
			t.Fatalf("participant %d (%s): err = %v, want it refused as not existing", index, participant.Kind, err)
		}
	}
}

// An edit of a template another administrator deleted a moment ago says "not
// found" and writes nothing, and a project delete takes its templates with it.
func TestChatTemplatesUpdateOfADeletedTemplateAndProjectDeletion(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)
	created, err := store.Create(ctx, 1, templateActor, chattemplates.Template{Name: "Gone soon", Default: true, Participants: everyKind()[:2]})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, 1, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateFor(ctx, 1, created.ID, templateActor, chattemplates.Template{Name: "Gone soon", Default: true, Participants: everyKind()[:1]}); !errors.Is(err, chattemplates.ErrNotFound) {
		t.Fatalf("update of a deleted template: err = %v, want not found", err)
	}
	var rows, participants int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM elitea_chat.chat_templates), (SELECT count(*) FROM elitea_chat.chat_template_participants)`).Scan(&rows, &participants); err != nil || rows != 0 || participants != 0 {
		t.Fatalf("rows = %d, participants = %d after the delete and the late update, err = %v", rows, participants, err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO centry.project (id, create_success, suspended) VALUES (3, TRUE, FALSE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, 3, templateActor, chattemplates.Template{Name: "Doomed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM centry.project WHERE id = 3`); err != nil {
		t.Fatalf("a project with templates could not be deleted: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.chat_templates WHERE project_id = 3`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("templates of the deleted project = %d, err = %v", rows, err)
	}
}

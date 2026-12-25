package repos

// Chat templates against a real PostgreSQL (issue 4237): the CRUD of
// shared/0417, names read at list time (a rename shows, a deletion drops the
// participant), the limit of five and the single default held by the database
// itself, and a refusal for a participant the project does not hold. Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
)

var templateActor = objectids.UserIDFromTestNumber(7)

func newChatTemplatesPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	for _, statement := range []string{
		`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES
		 ('00000000-0000-0000-0000-000000000231', 'Mira', 'agent', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'), ('00000000-0000-0000-0000-000000000232', 'Nightly', 'pipeline', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
		 conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES
		 ('00000000-0000-0000-0000-000000000241', '00000000-0000-0000-0000-000000000231', 'base', 'draft', '00000000-0000-0000-0000-000000000007', '{}'::jsonb, '', '[]'::jsonb, '', 'agent',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		 ('00000000-0000-0000-0000-000000000242', '00000000-0000-0000-0000-000000000232', 'base', 'draft', '00000000-0000-0000-0000-000000000007', '{}'::jsonb, '', '[]'::jsonb, '', 'pipeline',
		  '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at) VALUES
		 ('00000000-0000-0000-0000-000000000251', 'github', 'GitHub', 'toolkit', '{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		 ('00000000-0000-0000-0000-000000000252', 'mcp', 'Context7', 'mcp', '{"mcp": true}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', '{"mcp": true}'::jsonb, now() AT TIME ZONE 'UTC')`,
		`INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, owner_id, author_id, created_at) VALUES ('00000000-0000-0000-0000-000000000261', 'Release notes', 'skill', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	return pool, ctx
}

func everyKind() []chattemplates.Participant {
	return []chattemplates.Participant{
		{Kind: chattemplates.KindAgent, ID: objectids.ObjectIDFromTestNumber(231), ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Kind: chattemplates.KindPipeline, ID: objectids.ObjectIDFromTestNumber(232), ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Kind: chattemplates.KindToolkit, ID: objectids.ObjectIDFromTestNumber(251), ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Kind: chattemplates.KindMCP, ID: objectids.ObjectIDFromTestNumber(252), ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Kind: chattemplates.KindSkill, ID: objectids.ObjectIDFromTestNumber(261), ProjectID: objectids.ProjectIDFromTestNumber(1)},
	}
}

func TestChatTemplatesStoreIdsAndReadCurrentNames(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	created, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "Everything", Default: true, Participants: everyKind()})
	if err != nil || !created.ID.Valid() || !created.Default || !created.CreatedBy.IsZero() && created.CreatedBy != templateActor {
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
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skills SET name = 'Release notes v2' WHERE id = '00000000-0000-0000-0000-000000000261'`); err != nil {
		t.Fatal(err)
	}
	// A deleted participant drops out of the template.
	if _, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.applications WHERE id = '00000000-0000-0000-0000-000000000231'`); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, objectids.ProjectIDFromTestNumber(1), created.ID)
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
	if _, err := store.Update(ctx, objectids.ProjectIDFromTestNumber(1), created.ID, chattemplates.Template{Name: "Everything", Default: true, Participants: everyKind()[1:]}); err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.chat_template_participants WHERE template_id = (SELECT id FROM elitea_chat.chat_templates WHERE uuid = $1)`, created.ID).Scan(&stored); err != nil || stored != 4 {
		t.Fatalf("stored participants = %d, err = %v", stored, err)
	}
}

func TestChatTemplatesRefuseWhatTheProjectDoesNotHold(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	// A skill id read as an agent is not an agent: the kind decides where the id is looked up.
	_, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "Wrong kind", Participants: []chattemplates.Participant{
		{Kind: chattemplates.KindAgent, ID: objectids.ObjectIDFromTestNumber(231), ProjectID: objectids.ProjectIDFromTestNumber(1)}, {Kind: chattemplates.KindAgent, ID: objectids.ObjectIDFromTestNumber(261), ProjectID: objectids.ProjectIDFromTestNumber(1)},
	}})
	var unavailable *chattemplates.ParticipantUnavailable
	if !errors.As(err, &unavailable) || unavailable.Position != 2 {
		t.Fatalf("err = %v, want the second participant refused", err)
	}
	created, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "A", Participants: everyKind()[:1]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "a"}); !errors.Is(err, chattemplates.ErrNameTaken) {
		t.Fatalf("a name used in another case: err = %v", err)
	}
	if _, err := store.Update(ctx, objectids.ProjectIDFromTestNumber(2), created.ID, chattemplates.Template{Name: "Elsewhere"}); !errors.Is(err, chattemplates.ErrNotFound) {
		t.Fatalf("update through another project: err = %v", err)
	}
	if err := store.Delete(ctx, objectids.ProjectIDFromTestNumber(2), created.ID); !errors.Is(err, chattemplates.ErrNotFound) {
		t.Fatalf("delete through another project: err = %v", err)
	}
}

// The limit of five and the single default are the database's: neither a
// sixth row nor a second default can be written, by any writer.
func TestChatTemplatesLimitAndDefaultAreDatabaseConstraints(t *testing.T) {
	pool, ctx := newChatTemplatesPool(t)
	store := NewChatTemplates(pool)

	for index := 1; index <= chattemplates.MaxTemplates; index++ {
		if _, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: fmt.Sprintf("T%d", index), Default: index == 2}); err != nil {
			t.Fatalf("template %d: %v", index, err)
		}
	}
	if _, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "Sixth"}); !errors.Is(err, chattemplates.ErrLimit) {
		t.Fatalf("the sixth template: err = %v, want ErrLimit", err)
	}
	// Past the store: a raw write of a sixth slot and of a second default.
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_chat.chat_templates (project_id, slot, name, created_by) VALUES (1, 6, 'raw', '00000000-0000-0000-0000-000000000007')`); err == nil {
		t.Fatal("the database accepted a sixth slot")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_chat.chat_templates SET is_default = true WHERE name = 'T3'`); err == nil {
		t.Fatal("the database accepted a second default")
	}

	// Making another template the default clears the first in the same step.
	all, err := store.List(ctx, objectids.ProjectIDFromTestNumber(1))
	if err != nil || len(all) != 5 {
		t.Fatalf("list = %d, err = %v", len(all), err)
	}
	var third chattemplates.Stored
	for _, template := range all {
		if template.Name == "T3" {
			third = template
		}
	}
	if _, err := store.Update(ctx, objectids.ProjectIDFromTestNumber(1), third.ID, chattemplates.Template{Name: "T3", Default: true}); err != nil {
		t.Fatal(err)
	}
	var defaults int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_chat.chat_templates WHERE project_id = '00000000-0000-0000-0000-000000000001' AND is_default`).Scan(&defaults); err != nil || defaults != 1 {
		t.Fatalf("defaults = %d, err = %v", defaults, err)
	}

	// A deleted template frees its slot.
	if err := store.Delete(ctx, objectids.ProjectIDFromTestNumber(1), third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: "Again"}); err != nil {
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
			_, errs[index] = store.Create(ctx, objectids.ProjectIDFromTestNumber(1), templateActor, chattemplates.Template{Name: fmt.Sprintf("Racer %d", index), Default: true})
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
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE is_default) FROM elitea_chat.chat_templates WHERE project_id = '00000000-0000-0000-0000-000000000001'`).Scan(&rows, &defaults); err != nil {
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
	seedBareProject(t, pool, objectids.ProjectIDFromTestNumber(2))
	store := NewChatTemplates(pool)
	draft := []chattemplates.Participant{{Kind: chattemplates.KindAgent, ID: objectids.ObjectIDFromTestNumber(231), ProjectID: objectids.ProjectIDFromTestNumber(1)}}
	var unavailable *chattemplates.ParticipantUnavailable
	if _, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(2), templateActor, chattemplates.Template{Name: "Catalogue", Participants: draft}); !errors.As(err, &unavailable) {
		t.Fatalf("a draft agent of another project: err = %v, want it refused", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET status = 'published' WHERE id = '00000000-0000-0000-0000-000000000241'`); err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(ctx, objectids.ProjectIDFromTestNumber(2), templateActor, chattemplates.Template{Name: "Catalogue", Participants: draft})
	if err != nil || len(created.Participants) != 1 || created.Participants[0].Name != "Mira" {
		t.Fatalf("a published agent of another project: %+v, err = %v", created, err)
	}
	// Withdrawn after the save: the read drops it, as it drops a deleted one.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET status = 'draft' WHERE id = '00000000-0000-0000-0000-000000000241'`); err != nil {
		t.Fatal(err)
	}
	listed, err := store.List(ctx, objectids.ProjectIDFromTestNumber(2))
	if err != nil || len(listed) != 1 || len(listed[0].Participants) != 0 {
		t.Fatalf("after withdrawal: %+v, err = %v", listed, err)
	}
}

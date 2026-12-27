package repos

// The skill catalogue's storage (ADR-0050 amendment 3; issue 3642) against a
// REAL migrated database: the conversation setting (tenant 0260) and the
// catalogue read under the access of the person a turn runs for (decision 4).
// It SKIPS without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"testing"
)

func TestTheConversationSkillSettingIsOnUntilTurnedOff(t *testing.T) {
	f := newPinFixture(t)
	on, err := f.repo.ModelSkills(f.ctx, pinProject, f.conversation)
	if err != nil || !on {
		t.Fatalf("a conversation that never changed it: on=%v err=%v", on, err)
	}
	resolved, err := f.repo.ResolveConversationSkills(f.ctx, objectids.ProjectIDFromTestNumber(1), f.uuid)
	if err != nil || resolved.CatalogueOff {
		t.Fatalf("resolve: %+v err=%v", resolved, err)
	}
	if _, err := f.repo.SetModelSkills(f.ctx, pinProject, f.uuid, false); err != nil {
		t.Fatalf("turn off: %v", err)
	}
	if on, _ := f.repo.ModelSkills(f.ctx, pinProject, f.conversation); on {
		t.Fatal("still on after turning off")
	}
	if resolved, err := f.repo.ResolveConversationSkills(f.ctx, objectids.ProjectIDFromTestNumber(1), f.uuid); err != nil || !resolved.CatalogueOff {
		t.Fatalf("a turn of the conversation: %+v err=%v", resolved, err)
	}
	var updatedBy objectids.UserID
	if err := f.pool.QueryRow(context.Background(), `SELECT updated_by FROM p_00000000000000000000000000000001.conversation_skill_settings`).Scan(&updatedBy); err != nil || updatedBy != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("updated_by = %s err=%v", updatedBy, err)
	}
	if _, err := f.repo.SetModelSkills(f.ctx, pinProject, f.conversation, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := f.repo.ModelSkills(f.ctx, pinProject, f.uuid); !on {
		t.Fatal("not on after turning back on")
	}
	// Without a caller nothing is stored.
	if _, err := f.repo.SetModelSkills(context.Background(), pinProject, f.conversation, false); err == nil {
		t.Fatal("an anonymous write must fail")
	}
	// The row goes with its conversation.
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`, f.conversation); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.conversation_skill_settings`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows after delete = %d err=%v", rows, err)
	}
}

// Decision 4 and 5: the catalogue lists what the named person can read,
// never a skill marked disable_model_invocation.
func TestTheCatalogueListsWhatTheNamedPersonCanRead(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	seedTrustSkill(t, pool, 951, "Open", "open steps", `{}`)
	seedTrustSkill(t, pool, 952, "Foldered", "foldered steps", `{}`)
	seedTrustSkill(t, pool, 953, "PeopleOnly", "people steps", `{"disable_model_invocation": true}`)
	if _, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (91, 'skill');
INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES (91, 91, 'skill', '00000000-0000-0000-0000-000000000952');
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (91, 91, '00000000-0000-0000-0000-000000000055', 'no_access');`); err != nil {
		t.Fatalf("seed a folder: %v", err)
	}
	repo := NewProjectSkillsRepo(pool)
	names := func(person objectids.UserID) map[string]bool {
		t.Helper()
		listed, err := repo.ListActorVisibleProjectSkills(ctx, objectids.ProjectIDFromTestNumber(1), person, 64)
		if err != nil {
			t.Fatalf("list for %s: %v", person, err)
		}
		out := map[string]bool{}
		for _, skill := range listed {
			out[skill.Name] = true
		}
		return out
	}
	owner := names(objectids.UserIDFromTestNumber(7))
	if !owner["Open"] || !owner["Foldered"] || owner["PeopleOnly"] {
		t.Fatalf("person 7 = %v", owner)
	}
	holder := names(objectids.UserIDFromTestNumber(55))
	if !holder["Open"] || holder["Foldered"] || holder["PeopleOnly"] {
		t.Fatalf("person 55 (no access to the folder) = %v", holder)
	}
	if none := names(objectids.UserID{}); len(none) != 0 {
		t.Fatalf("nobody = %v", none)
	}
}

// #3656: the search reaches every skill the person can read, past the 64 the
// catalogue loads, and keeps the catalogue's exclusions: a skill the model may
// not load, one folder access hides and one the project has not trusted are
// never answered.
func TestSearchFindsASkillPastTheCatalogueWindowUnderTheCataloguesExclusions(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	for i := range 70 {
		seedTrustSkill(t, pool, 3000+i, "Filler "+string(rune('A'+i%26))+string(rune('a'+i/26)), "filler steps", `{}`)
	}
	seedTrustSkill(t, pool, 3100, "Quarterly Report", "report steps", `{}`)
	seedTrustSkill(t, pool, 3101, "Hidden Finance", "hidden steps", `{"disable_model_invocation": true}`)
	seedTrustSkill(t, pool, 3102, "Foreign Finance", "foreign steps", `{"parent_project_id": 2, "parent_entity_id": 5}`)
	seedTrustSkill(t, pool, 3103, "Foldered Finance", "foldered steps", `{}`)
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.skills SET description = 'Builds the quarterly finance report' WHERE name = 'Quarterly Report';
UPDATE p_00000000000000000000000000000001.skills SET description = 'Finance, for people only' WHERE name = 'Hidden Finance';
UPDATE p_00000000000000000000000000000001.skills SET description = 'Finance, from another project' WHERE name = 'Foreign Finance';
UPDATE p_00000000000000000000000000000001.skills SET description = 'Finance, in a folder' WHERE name = 'Foldered Finance';
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (92, 'skill');
INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) SELECT 92, 92, 'skill', id FROM p_00000000000000000000000000000001.skills WHERE name = 'Foldered Finance';
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (92, 92, '00000000-0000-0000-0000-000000000055', 'no_access');`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repo := NewProjectSkillsRepo(pool)
	project := objectids.ProjectIDFromTestNumber(1)

	// The catalogue's window of 64 cannot hold the skill created after 70 others.
	window, err := repo.ListActorVisibleProjectSkills(ctx, project, objectids.UserIDFromTestNumber(7), 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range window {
		if skill.Name == "Quarterly Report" {
			t.Fatal("the skill is inside the window; the test proves nothing")
		}
	}

	found := func(person objectids.UserID, query string) (map[string]bool, projectskills.SearchResult) {
		t.Helper()
		result, err := repo.SearchActorVisibleProjectSkills(ctx, project, person, query)
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		names := map[string]bool{}
		for _, hit := range result.Hits {
			names[hit.Name] = true
		}
		return names, result
	}
	owner, result := found(objectids.UserIDFromTestNumber(7), "finance report")
	if !owner["Quarterly Report"] || !owner["Foldered Finance"] || owner["Hidden Finance"] || owner["Foreign Finance"] || result.Total != 2 || result.Capped {
		t.Fatalf("person 7 = %v total %d capped %v", owner, result.Total, result.Capped)
	}
	if holder, _ := found(objectids.UserIDFromTestNumber(55), "finance report"); !holder["Quarterly Report"] || holder["Foldered Finance"] {
		t.Fatalf("person 55 (no access to the folder) = %v", holder)
	}
	// The name alone matches, as the worker's ranking does when the whole name
	// is inside the query.
	if byName, _ := found(objectids.UserIDFromTestNumber(7), "please run the quarterly report now"); !byName["Quarterly Report"] {
		t.Fatalf("by name = %v", byName)
	}
	if none, result := found(objectids.UserIDFromTestNumber(7), "zebra"); len(none) != 0 || result.Total != 0 {
		t.Fatalf("a query nothing matches = %v total %d", none, result.Total)
	}
	// No query counts every readable skill and answers the bounded first ones.
	all, result := found(objectids.UserIDFromTestNumber(7), "")
	if result.Total != 72 || len(result.Hits) != 72 || !all["Quarterly Report"] || all["Hidden Finance"] || all["Foreign Finance"] {
		t.Fatalf("empty query: total %d hits %d", result.Total, len(result.Hits))
	}
}

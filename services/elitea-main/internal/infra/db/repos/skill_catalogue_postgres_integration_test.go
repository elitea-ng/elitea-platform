package repos

// The skill catalogue's storage (ADR-0050 amendment 3; issue 3642) against a
// REAL migrated database: the conversation setting (tenant 0260) and the
// catalogue read under the access of the person a turn runs for (decision 4).
// It SKIPS without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

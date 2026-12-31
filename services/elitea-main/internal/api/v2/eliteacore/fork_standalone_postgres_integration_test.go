package eliteacore_test

// The Fork action of a skill page and of a toolkit page: a body with no agent
// that holds one skill or one toolkit. The target project gets a copy of it,
// and the toolkit copy holds no credential.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

const (
	standaloneSkillSourceProject = "00000000-0000-0000-0000-000000000009"
	standaloneSecretValue        = "sk-live-do-not-copy-0123456789"
)

func TestForkOfOneSkillWritesTheSkillAndNoAgent(t *testing.T) {
	pool := newImportLinkPool(t)
	router := forkRouter(eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true)), true)
	before := forkRowCounts(t, pool)

	recorder := forkDo(t, router, map[string]any{
		"applications": []any{},
		"skills": []any{map[string]any{
			"name": "Review helper", "description": "Reviews a change.", "import_uuid": "11111111-1111-4111-8111-111111111111",
			"project_id": standaloneSkillSourceProject, "owner_id": standaloneSkillSourceProject,
			"versions": []any{map[string]any{"name": "base", "instructions": "Read the change and say what is wrong."}},
		}},
	})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
	after := forkRowCounts(t, pool)
	if after["skills"] != before["skills"]+1 || after["applications"] != before["applications"] {
		t.Fatalf("rows after the fork = %v, before = %v: want one new skill and no agent", after, before)
	}
}

func TestForkOfOneToolkitKeepsNoCredential(t *testing.T) {
	pool := newImportLinkPool(t)
	router := forkRouter(eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(allowForkCreates, true)), true)

	recorder := forkDo(t, router, map[string]any{
		"applications": []any{},
		"toolkits": []any{map[string]any{
			"name": "Tracker", "type": "github", "description": "Issues.",
			"settings": map[string]any{"base_url": "https://example.test", "api_key": standaloneSecretValue, "nested": map[string]any{"password": standaloneSecretValue}},
		}},
	})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), standaloneSecretValue) {
		t.Fatalf("the answer holds the credential: %s", recorder.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var settings string
	if err := pool.QueryRow(ctx, `SELECT settings::text FROM p_00000000000000000000000000000001.elitea_tools WHERE name = 'Tracker'`).Scan(&settings); err != nil {
		t.Fatalf("read the copy: %v", err)
	}
	if strings.Contains(settings, standaloneSecretValue) {
		t.Fatalf("the copy stores the credential: %s", settings)
	}
	if !strings.Contains(settings, "https://example.test") {
		t.Fatalf("the copy lost its plain settings: %s", settings)
	}
}

// A caller without skills.create or tools.create gets no copy, and the tables stay as they were.
func TestForkOfOneSkillOrToolkitWithoutTheCreatePermissionWritesNothing(t *testing.T) {
	pool := newImportLinkPool(t)
	router := forkRouter(eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(
		func(*http.Request, string) (bool, error) { return false, nil }, true)), true)
	before := forkRowCounts(t, pool)

	for _, body := range []map[string]any{
		{"applications": []any{}, "skills": []any{map[string]any{"name": "s", "import_uuid": "u1", "versions": []any{map[string]any{"name": "base", "instructions": "x"}}}}},
		{"applications": []any{}, "toolkits": []any{map[string]any{"name": "t", "type": "github"}}},
	} {
		if recorder := forkDo(t, router, body); recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
		}
	}
	after := forkRowCounts(t, pool)
	for _, table := range forkWrittenTables {
		if after[table] != before[table] {
			t.Errorf("%s has %d rows after the refusals, had %d before", table, after[table], before[table])
		}
	}
}

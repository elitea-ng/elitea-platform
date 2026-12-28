package repos

// The pickers of the governance pages over a real migrated database (issue
// 4133). Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func choiceNames(rows []string) string { return strings.Join(rows, ",") }

func TestGovernanceChoicesSearchPageAndStayInTheirProject(t *testing.T) {
	pool := newMonitoringPool(t) // projects 1 and 2 exist and are migrated
	choices, err := NewGovernanceChoices(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	one, two := objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.V4FromTestNumber[objectids.ProjectID](2)
	schemaOne, schemaTwo := "p_00000000000040008000000000000001", "p_00000000000040008000000000000002"
	dbtest.On(pool).CreateProject(t, objectids.V4FromTestNumber[objectids.ProjectID](3), "Project 50%")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	agent := func(schema, name, meta string) objectids.ApplicationID {
		var id objectids.ApplicationID
		if err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.applications (name, owner_id, meta, created_at, updated_at) VALUES ($1, '00000000-0000-0000-0000-000000000001', $2::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, schema), name, meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	writerOne := agent(schemaOne, "Writer", `{}`)
	systemOne := agent(schemaOne, "System agent with versions", `{"system": "support"}`)
	agent(schemaOne, "Reader", `{}`)
	agent(schemaOne, "Hidden system agent", `{"system": "support"}`)
	agent(schemaTwo, "Other project writer", `{}`)
	for _, name := range []string{"v1", "v2", "v3"} {
		exec(fmt.Sprintf(`INSERT INTO %s.application_versions (application_id, name, status, author_id, llm_settings, instructions, conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES ($1, $2::varchar, 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, '', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC' + $3::int * interval '1 minute')`, schemaOne), writerOne, name, int(name[1]-'0'))
	}
	exec(fmt.Sprintf(`INSERT INTO %s.application_versions (application_id, name, status, author_id, llm_settings, instructions, conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES ($1, 'system v1', 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, '', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`, schemaOne), systemOne)
	// A project whose creation did not finish: a row and no tenant schema.
	exec(`INSERT INTO centry.project (id, name, owner_id, create_success) VALUES ($1, 'Half made project', '00000000-0000-0000-0000-000000000001', false)`, objectids.V4FromTestNumber[objectids.ProjectID](77))
	exec(fmt.Sprintf(`INSERT INTO %s.elitea_tools (type, name, settings, author_id, owner_id, meta, created_at) VALUES ('jira', 'Jira prod', '{"token":"SECRET-TOKEN"}', gen_random_uuid(), gen_random_uuid(), '{}', now() AT TIME ZONE 'UTC')`, schemaOne))
	exec(fmt.Sprintf(`INSERT INTO %s.elitea_tools (type, name, settings, author_id, owner_id, meta, created_at) VALUES ('github', 'Other project tool', '{}', gen_random_uuid(), gen_random_uuid(), '{}', now() AT TIME ZONE 'UTC')`, schemaTwo))

	// Projects: searched by a part of the name, a % in the text is not a wildcard.
	got, err := choices.Projects(ctx, "50%", 25, 0)
	if err != nil || len(got.Rows) != 1 || got.Rows[0].Name != "Project 50%" {
		t.Fatalf("a percent sign is searched as itself: %+v %v", got, err)
	}
	var total int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.project WHERE create_success IS TRUE`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for offset := 0; ; offset += 2 {
		page, err := choices.Projects(ctx, "", 2, offset)
		if err != nil || len(page.Rows) > 2 {
			t.Fatalf("a page of 2: %+v %v", page, err)
		}
		seen += len(page.Rows)
		if page.HasMore != (offset+2 < total) {
			t.Fatalf("has_more at offset %d of %d: %+v", offset, total, page)
		}
		if !page.HasMore {
			break
		}
	}
	if seen != total {
		t.Fatalf("paging saw %d of %d projects", seen, total)
	}
	if got, _ = choices.Projects(ctx, "", 1000, 0); len(got.Rows) > 50 {
		t.Fatalf("a page is never over the bound: %d", len(got.Rows))
	}

	if got, _ = choices.Projects(ctx, "Half made", 25, 0); len(got.Rows) != 0 {
		t.Fatalf("a project that was whose creation did not finish is not offered: %+v", got)
	}
	// Agents: this project's, never a system agent, never another project's.
	got, err = choices.Agents(ctx, one, "", 25, 0)
	names := []string{}
	for _, row := range got.Rows {
		names = append(names, row.Name)
	}
	if err != nil || choiceNames(names) != "Reader,Writer" {
		t.Fatalf("agents of project one: %v %v", names, err)
	}
	if got, _ = choices.Agents(ctx, one, "wri", 25, 0); len(got.Rows) != 1 || got.Rows[0].ID != writerOne.String() {
		t.Fatalf("search by a part of the name: %+v", got)
	}
	if got, _ = choices.Agents(ctx, two, "writer", 25, 0); len(got.Rows) != 1 || got.Rows[0].Name != "Other project writer" {
		t.Fatalf("project two sees its own agent only: %+v", got)
	}
	if got, err = choices.Agents(ctx, objectids.V4FromTestNumber[objectids.ProjectID](99), "", 25, 0); err != nil || len(got.Rows) != 0 {
		t.Fatalf("a project with no schema has no agents: %+v %v", got, err)
	}

	// Versions: of that agent, in that project only, newest first, with the status.
	got, err = choices.Versions(ctx, one, writerOne, "", 2, 0)
	if err != nil || len(got.Rows) != 2 || !got.HasMore || got.Rows[0].Name != "v3" || got.Rows[0].Detail != "draft" {
		t.Fatalf("versions: %+v %v", got, err)
	}
	if got, _ = choices.Versions(ctx, one, systemOne, "", 25, 0); len(got.Rows) != 0 {
		t.Fatalf("a system agent has no versions among the choices, as it is not among the agents: %+v", got)
	}
	if got, _ = choices.Versions(ctx, two, writerOne, "", 25, 0); len(got.Rows) != 0 {
		t.Fatalf("an agent of project one has no versions in project two: %+v", got)
	}

	// Toolkits: names and types of this project only, and no setting is read.
	got, err = choices.Toolkits(ctx, one, "", 25, 0)
	if err != nil || len(got.Rows) != 1 || got.Rows[0].Name != "Jira prod" || got.Rows[0].Detail != "jira" {
		t.Fatalf("toolkits of project one: %+v %v", got, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", got), "SECRET-TOKEN") {
		t.Fatal("a toolkit's settings reached a choice")
	}
	if got, _ = choices.Toolkits(ctx, two, "", 25, 0); len(got.Rows) != 1 || got.Rows[0].Name != "Other project tool" {
		t.Fatalf("toolkits of project two: %+v", got)
	}
}

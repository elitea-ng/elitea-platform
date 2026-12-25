package dbtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestConvertedDatabaseHasGUIDsAndOneProject(t *testing.T) {
	started := time.Now()
	db := New(t)
	t.Logf("New: %s", time.Since(started))
	ctx := context.Background()

	var projects []objectids.ProjectID
	rows, err := db.Pool.Query(ctx, `SELECT id FROM centry.project ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id objectids.ProjectID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		projects = append(projects, id)
	}
	rows.Close()
	if len(projects) != 1 || projects[0] != DefaultProject {
		t.Fatalf("projects = %v, want only %s", projects, DefaultProject)
	}

	var schemas []string
	rows, err = db.Pool.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		schemas = append(schemas, name)
	}
	rows.Close()
	if len(schemas) != 1 || schemas[0] != "p_00000000000000000000000000000001" {
		t.Fatalf("project schemas = %v", schemas)
	}

	for _, column := range []string{"applications.id", "application_versions.id", "elitea_tools.id", "skills.id", "skill_versions.id", "chat_conversations.id"} {
		table, name, _ := strings.Cut(column, ".")
		var kind string
		if err := db.Pool.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`,
			schemas[0], table, name).Scan(&kind); err != nil {
			t.Fatalf("%s: %v", column, err)
		}
		if kind != "uuid" {
			t.Errorf("%s is %s, want uuid", column, kind)
		}
	}
	// The conversion finished: its helper tables are gone and its record stays.
	var finished bool
	if err := db.Pool.QueryRow(ctx, `SELECT to_regclass('elitea_switch.guid_map') IS NULL AND to_regclass('elitea_switch.run') IS NOT NULL`).Scan(&finished); err != nil || !finished {
		t.Fatalf("the conversion did not finish: %v %v", finished, err)
	}
}

func TestEachNewGetsItsOwnCopy(t *testing.T) {
	first, second := New(t), New(t)
	first.Exec(t, `INSERT INTO centry.project_group (id, name) VALUES ('00000000-0000-0000-0000-000000000900', 'only in the first')`)
	var n int
	if err := second.Pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.project_group WHERE id = '00000000-0000-0000-0000-000000000900'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("the second database sees a row of the first")
	}
}

// tenantSignature lists what a tenant schema is made of, with its own name
// replaced, so that two schemas compare. A CHECK is compared by name only: the
// copy prints the same condition in an equal but not identical form.
const tenantSignature = `
SELECT 'col ' || c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) || ' ' || a.attnotnull
       || ' ' || replace(COALESCE(pg_get_expr(d.adbin, d.adrelid), ''), $1, 'S')
  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
  LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
 WHERE n.nspname = $1 AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped
UNION ALL
SELECT 'con ' || c.relname || ' ' || k.conname || ' ' || k.contype::text || CASE WHEN k.contype::text = 'c' THEN '' ELSE ' ' || replace(pg_get_constraintdef(k.oid), $1, 'S') END
  FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1
UNION ALL
SELECT 'idx ' || replace(pg_get_indexdef(i.indexrelid), $1, 'S')
  FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1
UNION ALL
SELECT 'fn ' || replace(pg_get_functiondef(p.oid), $1, 'S')
  FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1
UNION ALL
SELECT 'trg ' || replace(pg_get_triggerdef(t.oid), $1, 'S')
  FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND NOT t.tgisinternal
UNION ALL
SELECT 'seq ' || c.relname || ' ' || format_type(q.seqtypid, NULL)
  FROM pg_sequence q JOIN pg_class c ON c.oid = q.seqrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1`

func signature(t *testing.T, db *Database, schema string) map[string]bool {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), tenantSignature, schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out[line] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCreateProjectGivesTheTenantOfTheDefaultProject(t *testing.T) {
	db := New(t)
	second := objectids.ProjectIDFromTestNumber(2)
	if got := db.CreateProject(t, second, "two"); got != second {
		t.Fatalf("CreateProject = %s", got)
	}
	// A second call changes nothing.
	db.CreateProject(t, second, "two")
	want := signature(t, db, "p_00000000000000000000000000000001")
	have := signature(t, db, "p_00000000000000000000000000000002")
	if len(want) < 1000 {
		t.Fatalf("the signature of the default tenant has only %d lines", len(want))
	}
	for line := range want {
		if !have[line] {
			t.Errorf("missing in the new tenant: %.200s", line)
		}
	}
	for line := range have {
		if !want[line] {
			t.Errorf("extra in the new tenant: %.200s", line)
		}
	}
	var ledger, done int
	if err := db.Pool.QueryRow(context.Background(), `
SELECT count(*) FILTER (WHERE target_id = $1), count(*) FILTER (WHERE target_id = $2)
  FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant'`, DefaultProject.String(), second.String()).Scan(&ledger, &done); err != nil {
		t.Fatal(err)
	}
	if ledger == 0 || ledger != done {
		t.Fatalf("tenant ledger rows: default %d, new %d", ledger, done)
	}
}

func TestSeedHelpersReturnTypedIDs(t *testing.T) {
	db := New(t)
	other := db.CreateProject(t, objectids.ProjectIDFromTestNumber(2), "two")

	agent := db.SeedAgent(t, DefaultProject, AgentSeed{Name: "a", Instructions: "hi"})
	named := db.SeedAgent(t, other, AgentSeed{ID: objectids.ApplicationIDFromTestNumber(7), VersionID: objectids.ApplicationVersionIDFromTestNumber(8), Type: "pipeline"})
	if named.ID != objectids.ApplicationIDFromTestNumber(7) || named.VersionID != objectids.ApplicationVersionIDFromTestNumber(8) {
		t.Fatalf("named ids were not kept: %+v", named)
	}
	if !agent.ID.Valid() || !agent.VersionID.Valid() {
		t.Fatalf("the database did not choose ids: %+v", agent)
	}
	toolkit := db.SeedToolkit(t, DefaultProject, ToolkitSeed{Name: "t"})
	skill := db.SeedSkill(t, DefaultProject, SkillSeed{})
	chat := db.SeedChat(t, other, ChatSeed{Name: "c"})
	configuration := db.SeedConfiguration(t, DefaultProject, ConfigurationSeed{})
	user := db.SeedUser(t, "seed@example.com", "Seed")
	if !toolkit.Valid() || !skill.ID.Valid() || !skill.VersionID.Valid() || !chat.Valid() || configuration.ID == 0 || !configuration.UUID.Valid() || !user.Valid() || user == DefaultUserID {
		t.Fatalf("seed results: %s %+v %s %+v %s", toolkit, skill, chat, configuration, user)
	}
	var n int
	if err := db.Pool.QueryRow(context.Background(), `
SELECT (SELECT count(*) FROM `+db.Schema(DefaultProject)+`.application_versions v JOIN `+db.Schema(DefaultProject)+`.applications a ON a.id = v.application_id WHERE a.owner_id = $1)
     + (SELECT count(*) FROM `+db.Schema(other)+`.chat_conversations WHERE id = $2)`, DefaultProject, chat).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rows found = %d, want 2", n)
	}
}

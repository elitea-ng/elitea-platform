package guidswitch_test

// These tests run the switch on made-up tables of kinds that the real list does
// not move yet (ADR-0068, epic #4672): a global kind (people), a global kind that
// keeps its old number in seq (badges), a kind of a project (folders) with a
// payload table that shares its key (folder_notes), and a kind that is not in
// the map (traces). They add what the engine needs for the users and the other
// kinds: arrays of ids, ids inside text, a JSON id that is converted only when a
// sibling column has a value, and the old number in seq.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

const kindsSharedDDL = `
CREATE TABLE public.people (id bigserial PRIMARY KEY, name text, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.badges (id serial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.memberships (id serial PRIMARY KEY, person_ids bigint[], badge_id integer REFERENCES public.badges (id));
CREATE TABLE public.reviews (id serial PRIMARY KEY, reviewer text);
`

const kindsProjectDDL = `
CREATE TABLE p_%[1]d.folders (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE p_%[1]d.folder_notes (id bigint PRIMARY KEY REFERENCES p_%[1]d.folders (id), note text);
CREATE TABLE p_%[1]d.traces (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE, folder_id bigint);
CREATE TABLE p_%[1]d.posts (id serial PRIMARY KEY, name text, author_id bigint, folder_id bigint REFERENCES p_%[1]d.folders (id),
  watcher_ids integer[], folder_ids bigint[]);
CREATE TABLE p_%[1]d.parts (id serial PRIMARY KEY, entity_name text, entity_meta jsonb);
`

const kindsRows = `
INSERT INTO public.people (name) VALUES ('ann'), ('bob'), ('cid');
INSERT INTO public.badges DEFAULT VALUES; INSERT INTO public.badges DEFAULT VALUES; INSERT INTO public.badges DEFAULT VALUES;
DELETE FROM public.badges WHERE id = 2;
INSERT INTO public.memberships (person_ids, badge_id) VALUES ('{1,3,99}', 3), ('{2}', 1), (NULL, NULL), ('{}', NULL);
INSERT INTO public.reviews (reviewer) VALUES ('person:2'), ('system'), ('person:99'), (NULL), ('person:1');
INSERT INTO p_1.folders DEFAULT VALUES; INSERT INTO p_1.folders DEFAULT VALUES;
INSERT INTO p_2.folders DEFAULT VALUES; INSERT INTO p_2.folders DEFAULT VALUES;
INSERT INTO p_1.folder_notes VALUES (1, 'one of p1'), (2, 'two of p1');
INSERT INTO p_2.folder_notes VALUES (1, 'one of p2');
INSERT INTO p_1.traces (folder_id) VALUES (1), (2);
INSERT INTO p_1.posts (name, author_id, folder_id, watcher_ids, folder_ids) VALUES
  ('p', 2, 1, '{1,3,77}', '{1,2}'), ('q', 77, NULL, '{}', '{2}'), ('r', NULL, 2, NULL, NULL);
INSERT INTO p_2.posts (name, author_id, folder_id, watcher_ids, folder_ids) VALUES ('s', 2, 1, '{2}', '{1}');
INSERT INTO p_1.parts (entity_name, entity_meta) VALUES
  ('person', '{"id": 3, "keep": 1}'), ('application', '{"id": 3}'), ('person', '{"id": 55}'), ('person', '{"x": 1}');
INSERT INTO p_2.parts (entity_name, entity_meta) VALUES ('person', '{"id": 3}');
`

const kindsListLines = `
 {"scope":"shared","table":"public.people","column":"id","type":"bigint","object":"person","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.badges","column":"id","type":"integer","object":"badge","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.memberships","column":"person_ids","type":"bigint[]","object":"person","decision":"moves","on_deleted":"remove-element"},
 {"scope":"shared","table":"public.memberships","column":"badge_id","type":"integer","object":"badge","decision":"moves","on_deleted":"set-empty"},
 {"scope":"shared","table":"public.reviews","column":"reviewer","type":"text","object":"person","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"folders","column":"id","type":"bigint","object":"folder","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"folder_notes","column":"id","type":"bigint","object":"folder_note","decision":"moves","on_deleted":"remove-row"},
 {"scope":"project","table":"traces","column":"id","type":"bigint","object":"trace","decision":"moves","on_deleted":"none"},
 {"scope":"project","table":"traces","column":"folder_id","type":"bigint","object":"folder","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"posts","column":"author_id","type":"bigint","object":"person","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"posts","column":"folder_id","type":"bigint","object":"folder","decision":"moves","on_deleted":"set-empty"},
 {"scope":"project","table":"posts","column":"watcher_ids","type":"integer[]","object":"person","decision":"moves","on_deleted":"remove-element"},
 {"scope":"project","table":"posts","column":"folder_ids","type":"bigint[]","object":"folder","decision":"moves","on_deleted":"remove-element"},
 {"scope":"project","table":"parts","column":"entity_meta","path":"$.id","type":"jsonb","object":"person","decision":"moves","on_deleted":"set-empty"}`

func kindsList() []byte {
	return []byte(strings.TrimSuffix(strings.TrimSpace(list), "]") + "," + kindsListLines + "\n]")
}

func kindsRules() guidswitch.Rules {
	return guidswitch.Rules{
		// A part of a chat names a person or an agent in the same path, and entity_name says which.
		Kind: map[string]string{"project parts.entity_meta $.id": guidswitch.KindWhen("entity_name", "person", "person")},
		Text: map[string]guidswitch.TextRewriter{"shared public.reviews.reviewer": guidswitch.PrefixedIDRewriter("person:", "person")},
	}
}

func kindsDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	guidswitch.AddKindsForTest(t,
		guidswitch.KindSpec{Name: "person", Global: true, Shared: true, Table: "public.people", InMap: true},
		guidswitch.KindSpec{Name: "badge", Global: true, Shared: true, Table: "public.badges", InMap: true, KeepSeq: true},
		guidswitch.KindSpec{Name: "folder", Table: "folders", InMap: true},
		guidswitch.KindSpec{Name: "folder_note", Table: "folder_notes", Parent: "folder"},
		guidswitch.KindSpec{Name: "trace", Table: "traces"},
	)
	pool, _ := newDatabase(t, true)
	exec(t, pool, kindsSharedDDL)
	for _, n := range []int{1, 2} {
		exec(t, pool, fmt.Sprintf(kindsProjectDDL, n))
	}
	exec(t, pool, kindsRows)
	return pool
}

func kindsOptions() guidswitch.Options {
	o := options()
	o.Rules = kindsRules()
	// The map is dropped at the end of the run; the table of the old numbers stays.
	o.MappingTable = true
	o.RunID = "run-kinds"
	return o
}

func TestTheCheckKnowsTheNewShapes(t *testing.T) {
	pool := kindsDatabase(t)
	report, err := guidswitch.Check(context.Background(), pool, kindsList(), kindsRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	found := map[string]int64{}
	for _, o := range report.Orphans {
		found[o.Column] = o.Count
	}
	// Person 99 in an array, an author and a watcher that do not exist, a folder that does not exist.
	require.EqualValues(t, 1, found["shared public.memberships.person_ids"])
	require.EqualValues(t, 1, found["project posts.author_id"])
	require.EqualValues(t, 1, found["project posts.watcher_ids"])
	// The id of a payload table is checked against the table of its parent.
	require.NotContains(t, found, "project folder_notes.id")
	// A column with a rule for its kind is not counted by the check; the run settles it.
	require.NotContains(t, found, "project parts.entity_meta")
}

func TestTheNewShapesAreConverted(t *testing.T) {
	pool := kindsDatabase(t)
	ctx := context.Background()
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	ann, bob, cid := guid(`SELECT uuid::text FROM public.people WHERE id = 1`), guid(`SELECT uuid::text FROM public.people WHERE id = 2`), guid(`SELECT uuid::text FROM public.people WHERE id = 3`)
	badge1, badge3 := guid(`SELECT uuid::text FROM public.badges WHERE id = 1`), guid(`SELECT uuid::text FROM public.badges WHERE id = 3`)
	folder1p1, folder2p1 := guid(`SELECT uuid::text FROM p_1.folders WHERE id = 1`), guid(`SELECT uuid::text FROM p_1.folders WHERE id = 2`)
	folder1p2 := guid(`SELECT uuid::text FROM p_2.folders WHERE id = 1`)
	project1, project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	require.NotEqual(t, folder1p1, folder1p2, "the same number is two folders")

	require.NoError(t, guidswitch.Run(ctx, pool, kindsList(), kindsOptions()))

	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	p2, err := tenantschema.GUIDName(project2)
	require.NoError(t, err)
	q := func(schema, sql string) string {
		return strings.ReplaceAll(sql, "$S", pgx.Identifier{schema}.Sanitize())
	}
	col := func(sql string) []string { return column(t, pool, sql) }

	// The own id of a global kind is its uuid, and the uuid column is gone.
	require.ElementsMatch(t, []string{ann, bob, cid}, col(`SELECT id::text FROM public.people`))
	require.False(t, scalar[bool](t, pool, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'public.people'::regclass AND attname = 'uuid' AND NOT attisdropped)`))

	// An array of ids of a global kind: the missing person leaves the array, the order stays.
	require.Equal(t, []string{ann, cid}, col(`SELECT unnest(person_ids)::text FROM public.memberships WHERE person_ids IS NOT NULL AND cardinality(person_ids) = 2`))
	require.Equal(t, []string{bob}, col(`SELECT unnest(person_ids)::text FROM public.memberships WHERE person_ids IS NOT NULL AND cardinality(person_ids) = 1`))
	require.EqualValues(t, 1, scalar[int](t, pool, `SELECT count(*) FROM public.memberships WHERE person_ids = '{}'`), "an empty array stays empty")
	require.EqualValues(t, 1, scalar[int](t, pool, `SELECT count(*) FROM public.memberships WHERE person_ids IS NULL`))
	require.Equal(t, "uuid[]", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'public.memberships'::regclass AND attname = 'person_ids'`))

	// A global kind has the project 0 in the table of the old numbers, a project is its own project.
	require.EqualValues(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind = 'person' AND old_project_number = 0`))
	require.EqualValues(t, 2, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_project_number = old_number`))
	require.EqualValues(t, 4, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind = 'folder'`))

	// Ids inside text: "person:<n>" becomes "person:<guid>", other words stay, a missing person empties the value.
	require.ElementsMatch(t, []string{"person:" + bob, "system", "null", "null", "person:" + ann},
		col(`SELECT COALESCE(reviewer, 'null') FROM public.reviews`))

	// A global kind in a project table: the same person in two projects is one GUID.
	require.Equal(t, bob, guid(q(p1, `SELECT author_id::text FROM $S.posts WHERE name = 'p'`)))
	require.Equal(t, bob, guid(q(p2, `SELECT author_id::text FROM $S.posts WHERE name = 's'`)))
	require.Equal(t, "null", guid(q(p1, `SELECT COALESCE(author_id::text, 'null') FROM $S.posts WHERE name = 'q'`)))
	require.Equal(t, []string{ann, cid}, col(q(p1, `SELECT unnest(watcher_ids)::text FROM $S.posts WHERE name = 'p'`)))

	// A kind of a project: the number is read in the project of the row.
	require.Equal(t, folder1p1, guid(q(p1, `SELECT folder_id::text FROM $S.posts WHERE name = 'p'`)))
	require.Equal(t, folder1p2, guid(q(p2, `SELECT folder_id::text FROM $S.posts WHERE name = 's'`)))
	require.Equal(t, []string{folder1p1, folder2p1}, col(q(p1, `SELECT unnest(folder_ids)::text FROM $S.posts WHERE name = 'p'`)))
	require.Equal(t, []string{folder1p2}, col(q(p2, `SELECT unnest(folder_ids)::text FROM $S.posts WHERE name = 's'`)))

	// A JSON id is converted only when the sibling column says "person".
	require.JSONEq(t, fmt.Sprintf(`{"id": %q, "keep": 1}`, cid), guid(q(p1, `SELECT entity_meta::text FROM $S.parts WHERE entity_name = 'person' AND entity_meta ? 'keep'`)))
	require.JSONEq(t, `{"id": 3}`, guid(q(p1, `SELECT entity_meta::text FROM $S.parts WHERE entity_name = 'application'`)), "the id of an agent is left as it is")
	require.JSONEq(t, `{"id": null}`, guid(q(p1, `SELECT entity_meta::text FROM $S.parts WHERE entity_name = 'person' AND entity_meta ? 'id' AND entity_meta->>'id' IS NULL`)))
	require.JSONEq(t, `{"x": 1}`, guid(q(p1, `SELECT entity_meta::text FROM $S.parts WHERE entity_meta ? 'x'`)))
	require.JSONEq(t, fmt.Sprintf(`{"id": %q}`, cid), guid(q(p2, `SELECT entity_meta::text FROM $S.parts`)))

	// A payload table has the id of its parent. It is found through the map rows of the
	// parent: the payload kind has none, and the payload of a project is not mixed with another.
	require.ElementsMatch(t, []string{folder1p1, folder2p1}, col(q(p1, `SELECT id::text FROM $S.folder_notes`)))
	require.Equal(t, []string{folder1p2}, col(q(p2, `SELECT id::text FROM $S.folder_notes`)))
	require.EqualValues(t, 0, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind IN ('folder_note', 'trace')`), "payload and unmapped kinds are not in the map")
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND conrelid = $1::regclass`, pgx.Identifier{p1, "folder_notes"}.Sanitize()), "the foreign key to the parent came back")

	// A kind that is not in the map still has its own id as the GUID, and what points to it moves.
	require.ElementsMatch(t, []string{folder1p1, folder2p1}, col(q(p1, `SELECT folder_id::text FROM $S.traces`)))
	require.Equal(t, "uuid", scalar[string](t, pool, q(p1, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = '$S.traces'::regclass AND attname = 'id'`)))

	// The old number stays in seq: badges 1 and 3 (2 was deleted), and a new row goes after them.
	require.Equal(t, []string{"1", "3"}, col(`SELECT seq::text FROM public.badges ORDER BY seq`))
	require.Equal(t, "1", guid(`SELECT seq::text FROM public.badges WHERE id = $1::uuid`, badge1))
	require.Equal(t, "3", guid(`SELECT seq::text FROM public.badges WHERE id = $1::uuid`, badge3))
	exec(t, pool, `INSERT INTO public.badges DEFAULT VALUES`)
	require.Equal(t, "4", guid(`SELECT max(seq)::text FROM public.badges`))
	require.Equal(t, "uuid", scalar[string](t, pool, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'public.badges'::regclass AND attname = 'id'`))
	require.Equal(t, badge3, guid(`SELECT badge_id::text FROM public.memberships WHERE person_ids IS NOT NULL AND cardinality(person_ids) = 2`))
	require.Equal(t, badge1, guid(`SELECT badge_id::text FROM public.memberships WHERE person_ids = ARRAY[$1::uuid]`, bob))
}

package guidswitch_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// The record of a run names the stored definition of the agent that it used. When
// the agent is gone, the definition goes, and with it what belongs to it: the
// record, and the note on the record. A row that only mentions the definition
// stays, without the mention. The columns that tie these rows hold no id of the
// list, so the keys on them stay in place during the whole run.
func TestRowsThatBelongToARemovedRowGoWithIt(t *testing.T) {
	pool, _ := newDatabase(t, true)
	ctx := context.Background()
	exec(t, pool, `
CREATE TABLE public.definitions (project_id bigint NOT NULL, application_id bigint NOT NULL, sha text NOT NULL, PRIMARY KEY (project_id, application_id, sha));
CREATE TABLE public.definition_refs (source text PRIMARY KEY, project_id bigint NOT NULL, application_id bigint NOT NULL, sha text NOT NULL,
  FOREIGN KEY (project_id, application_id, sha) REFERENCES public.definitions (project_id, application_id, sha));
CREATE TABLE public.captures (run text PRIMARY KEY, source text NOT NULL REFERENCES public.definition_refs (source));
CREATE TABLE public.capture_notes (note text PRIMARY KEY, run text NOT NULL REFERENCES public.captures (run) ON DELETE RESTRICT);
CREATE TABLE public.mentions (mention text PRIMARY KEY, source text REFERENCES public.definition_refs (source));
INSERT INTO public.definitions VALUES (1, 1, 'kept'), (1, 77, 'gone');
INSERT INTO public.definition_refs VALUES ('s-kept', 1, 1, 'kept'), ('s-gone', 1, 77, 'gone');
INSERT INTO public.captures VALUES ('r-kept', 's-kept'), ('r-gone', 's-gone'), ('r-gone-2', 's-gone');
INSERT INTO public.capture_notes VALUES ('n-kept', 'r-kept'), ('n-gone', 'r-gone');
INSERT INTO public.mentions VALUES ('m-kept', 's-kept'), ('m-gone', 's-gone');`)
	own := strings.TrimSuffix(strings.TrimSpace(list), "]") + `,
 {"scope":"shared","table":"public.definitions","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.definitions","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.definition_refs","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.definition_refs","column":"application_id","type":"bigint","object":"agent","decision":"moves","on_deleted":"remove-row"}
]`
	before, err := guidswitch.CountRows(ctx, pool)
	require.NoError(t, err)
	may, err := guidswitch.RowsThatMayShrink(ctx, pool, []byte(own))
	require.NoError(t, err)
	require.True(t, may["public.captures"], "a record belongs to its definition")
	require.True(t, may["public.capture_notes"], "a note belongs to its record")
	require.False(t, may["public.mentions"], "a mention stays")

	require.NoError(t, guidswitch.Run(ctx, pool, []byte(own), options()))

	for table, want := range map[string]string{
		"definitions": "kept", "definition_refs": "s-kept", "captures": "r-kept", "capture_notes": "n-kept",
	} {
		column := map[string]string{"definitions": "sha", "definition_refs": "source", "captures": "run", "capture_notes": "note"}[table]
		require.Equal(t, want, scalar[string](t, pool, `SELECT string_agg(`+column+`, ',') FROM public.`+table), table)
	}
	require.Equal(t, "m-gone:-,m-kept:s-kept", scalar[string](t, pool, `SELECT string_agg(mention || ':' || COALESCE(source, '-'), ',' ORDER BY mention) FROM public.mentions`))
	after, err := guidswitch.CountRows(ctx, pool)
	require.NoError(t, err)
	require.Empty(t, guidswitch.CompareRowCounts(before, after, may))
}

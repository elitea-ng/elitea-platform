package dbtest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// snapshotDeadline bounds the read of every probe of one database.
const snapshotDeadline = 2 * time.Minute

// The catalog snapshot: what two databases are compared by. It lives here, and
// not in a test file, so that the tests of different packages compare with the
// same probes.

// SchemaProbe is one catalog aspect that two databases are compared by.
type SchemaProbe struct {
	Name  string
	Query string
	// MustFind marks the aspects that this schema is known to populate. An
	// empty result there means the probe itself broke, not that the aspect is
	// absent. Views, routines and triggers are absent on purpose today, so
	// they stay comparable without a floor.
	MustFind bool
}

// SchemaProbes read one catalog aspect each. Every probe must return one text
// column and must order its rows, so two runs give the same line order.
var SchemaProbes = []SchemaProbe{
	{
		Name:     "schemas",
		MustFind: true,
		Query: `
SELECT nspname
FROM pg_catalog.pg_namespace
WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "columns",
		MustFind: true,
		Query: `
SELECT format('%s.%s | %s | %s | %s | notnull=%s | default=%s | identity=%s | generated=%s',
              n.nspname, c.relname, a.attnum, a.attname,
              pg_catalog.format_type(a.atttypid, a.atttypmod),
              a.attnotnull,
              coalesce(pg_catalog.pg_get_expr(d.adbin, d.adrelid), ''),
              a.attidentity, a.attgenerated)
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attnum > 0
  AND NOT a.attisdropped
  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "relations",
		MustFind: true,
		Query: `
SELECT format('%s.%s | relkind=%s | persistence=%s | rowsecurity=%s',
              n.nspname, c.relname, c.relkind, c.relpersistence, c.relrowsecurity)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
  AND n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "constraints",
		MustFind: true,
		Query: `
SELECT format('%s | %s | %s',
              con.conrelid::regclass::text, con.conname,
              pg_catalog.pg_get_constraintdef(con.oid))
FROM pg_catalog.pg_constraint con
JOIN pg_catalog.pg_namespace n ON n.oid = con.connamespace
WHERE n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "indexes",
		MustFind: true,
		Query: `
SELECT format('%s.%s | %s | %s', schemaname, tablename, indexname, indexdef)
FROM pg_catalog.pg_indexes
WHERE schemaname NOT LIKE 'pg\_%' AND schemaname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "sequences",
		MustFind: true,
		Query: `
SELECT format('%s.%s | start=%s | min=%s | max=%s | increment=%s | cycle=%s | last=%s',
              schemaname, sequencename, start_value, min_value, max_value,
              increment_by, cycle, coalesce(last_value::text, 'unset'))
FROM pg_catalog.pg_sequences
WHERE schemaname NOT LIKE 'pg\_%' AND schemaname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name: "views",
		Query: `
SELECT format('%s.%s | %s', schemaname, viewname, definition)
FROM pg_catalog.pg_views
WHERE schemaname NOT LIKE 'pg\_%' AND schemaname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name: "routines",
		Query: `
SELECT format('%s.%s | %s', n.nspname, p.proname, pg_catalog.pg_get_functiondef(p.oid))
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
WHERE p.prokind IN ('f', 'p')
  AND n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
  AND NOT EXISTS (
      SELECT 1 FROM pg_catalog.pg_depend dep
      WHERE dep.objid = p.oid AND dep.deptype = 'e')
ORDER BY 1`,
	},
	{
		Name: "triggers",
		Query: `
SELECT format('%s | %s | %s',
              t.tgrelid::regclass::text, t.tgname,
              pg_catalog.pg_get_triggerdef(t.oid))
FROM pg_catalog.pg_trigger t
JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE NOT t.tgisinternal
  AND n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
ORDER BY 1`,
	},
	{
		Name:     "types",
		MustFind: true,
		Query: `
SELECT format('%s.%s | typtype=%s | labels=%s',
              n.nspname, t.typname, t.typtype,
              coalesce((SELECT string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder)
                        FROM pg_catalog.pg_enum e WHERE e.enumtypid = t.oid), ''))
FROM pg_catalog.pg_type t
JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
WHERE n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
  AND t.typtype IN ('e', 'd', 'c', 'r')
ORDER BY 1`,
	},
	{
		Name:     "extensions",
		MustFind: true,
		Query: `
SELECT format('%s | %s | %s', extname, extversion, extnamespace::regnamespace::text)
FROM pg_catalog.pg_extension
ORDER BY 1`,
	},
	{
		Name:     "ledger",
		MustFind: true,
		Query: `
SELECT format('%s | %s | %04s | %s | %s',
              target_kind, target_id, version, name, encode(checksum, 'hex'))
FROM elitea_runtime.schema_migrations
ORDER BY target_kind, target_id, version`,
	},
	{
		Name:     "row counts",
		MustFind: true,
		Query: `
SELECT format('%s.%s | rows=%s', n.nspname, c.relname,
              (xpath('/row/c/text()',
                     query_to_xml(format('SELECT count(*) AS c FROM %I.%I',
                                         n.nspname, c.relname),
                                  false, true, '')))[1]::text::bigint)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'r'
  AND n.nspname NOT LIKE 'pg\_%'
  AND n.nspname <> 'information_schema'
ORDER BY 1`,
	},
}

func ReadSchemaSnapshot(t testing.TB, pool *pgxpool.Pool) map[string][]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), snapshotDeadline)
	defer cancel()

	snapshot := make(map[string][]string, len(SchemaProbes))
	for _, probe := range SchemaProbes {
		rows, err := pool.Query(ctx, probe.Query)
		if err != nil {
			t.Fatalf("run probe %q: %v", probe.Name, err)
		}
		var lines []string
		for rows.Next() {
			var line *string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan probe %q: %v", probe.Name, err)
			}
			if line == nil {
				lines = append(lines, "<null>")
				continue
			}
			lines = append(lines, *line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read probe %q: %v", probe.Name, err)
		}
		snapshot[probe.Name] = lines
	}
	return snapshot
}

// FirstDifference returns a readable report of the first divergence, or an
// empty string when the two line lists are identical.
func FirstDifference(replayed, copied []string) string {
	limit := len(replayed)
	if len(copied) < limit {
		limit = len(copied)
	}
	for index := 0; index < limit; index++ {
		if replayed[index] != copied[index] {
			return fmt.Sprintf("line %d\n  replayed: %s\n  copied:   %s",
				index+1, replayed[index], copied[index])
		}
	}
	if len(replayed) == len(copied) {
		return ""
	}
	if len(replayed) > len(copied) {
		return fmt.Sprintf("the template copy is missing %d line(s), first missing:\n  %s",
			len(replayed)-len(copied), strings.Join(replayed[limit:min(limit+3, len(replayed))], "\n  "))
	}
	return fmt.Sprintf("the template copy has %d extra line(s), first extra:\n  %s",
		len(copied)-len(replayed), strings.Join(copied[limit:min(limit+3, len(copied))], "\n  "))
}

// WithoutRowState drops what a snapshot says about rows, not about the schema:
// the row counts and the current value of each sequence. Two databases with the
// same schema and different data then compare equal. The input is not changed.
func WithoutRowState(snapshot map[string][]string) map[string][]string {
	out := make(map[string][]string, len(snapshot))
	for name, lines := range snapshot {
		switch name {
		case "row counts":
			out[name] = nil
		case "sequences":
			trimmed := make([]string, len(lines))
			for i, line := range lines {
				if cut := strings.LastIndex(line, " | last="); cut >= 0 {
					line = line[:cut]
				}
				trimmed[i] = line
			}
			out[name] = trimmed
		default:
			out[name] = lines
		}
	}
	return out
}

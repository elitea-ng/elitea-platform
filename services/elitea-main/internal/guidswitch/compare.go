package guidswitch

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// Signature is what the comparison reads of a catalog. The keys name an object
// ("column p_*.chat_participants.entity_id"); the values hold what must be equal.
// Project schemas, whether named by number or by GUID, are one schema, "p_*".
type Signature map[string]string

var signatureSQL = `
WITH rel AS (
  SELECT c.oid, c.relkind, c.relname,
         CASE WHEN ` + tenantschema.SQLIsAnySchema("n.nspname") + ` THEN 'p_*' ELSE n.nspname END AS schema_name
    FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace
   WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname NOT IN ('information_schema', 'elitea_switch', '` + BaselineSchema + `')
     AND c.relkind IN ('r', 'p', 'v', 'm')
     AND NOT (n.nspname = '` + MappingSchema + `' AND c.relname = '` + MappingTable + `')
)
SELECT 'table ' || schema_name || '.' || relname, relkind::text FROM rel
UNION ALL
SELECT 'column ' || rel.schema_name || '.' || rel.relname || '.' || a.attname,
       CASE WHEN rel.relkind IN ('v', 'm') THEN 'view column'
            ELSE format_type(a.atttypid, a.atttypmod) || ' notnull=' || a.attnotnull || ' default=' ||
                 COALESCE(regexp_replace(pg_get_expr(d.adbin, d.adrelid), 'p_([0-9]+|[0-9a-f]{32})', 'p_*', 'g'), '') END
  FROM rel JOIN pg_attribute AS a ON a.attrelid = rel.oid AND a.attnum > 0 AND NOT a.attisdropped
  LEFT JOIN pg_attrdef AS d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
UNION ALL
SELECT 'constraint ' || rel.schema_name || '.' || rel.relname || '.' || k.conname,
       k.contype::text || ' columns=' || COALESCE((SELECT string_agg(a.attname, ',' ORDER BY a.attname) FROM pg_attribute a WHERE a.attrelid = k.conrelid AND a.attnum = ANY (k.conkey)), '')
  FROM rel JOIN pg_constraint AS k ON k.conrelid = rel.oid
UNION ALL
SELECT 'checkdef ' || rel.schema_name || '.' || rel.relname || '.' || k.conname, pg_get_constraintdef(k.oid)
  FROM rel JOIN pg_constraint AS k ON k.conrelid = rel.oid AND k.contype = 'c'
UNION ALL
SELECT 'index ' || rel.schema_name || '.' || rel.relname || '.' || ic.relname,
       'unique=' || i.indisunique || ' columns=' || COALESCE((SELECT string_agg(a.attname, ',' ORDER BY a.attname) FROM pg_attribute a WHERE a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey::int2[])), '')
  FROM rel JOIN pg_index AS i ON i.indrelid = rel.oid JOIN pg_class AS ic ON ic.oid = i.indexrelid
UNION ALL
SELECT 'trigger ' || rel.schema_name || '.' || rel.relname || '.' || t.tgname, 'enabled=' || t.tgenabled::text
  FROM rel JOIN pg_trigger AS t ON t.tgrelid = rel.oid AND NOT t.tgisinternal
UNION ALL
SELECT 'function ' || CASE WHEN ` + tenantschema.SQLIsAnySchema("n.nspname") + ` THEN 'p_*' ELSE n.nspname END || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')', ''
  FROM pg_proc AS p JOIN pg_namespace AS n ON n.oid = p.pronamespace
 WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname NOT IN ('information_schema', 'elitea_switch', '` + BaselineSchema + `')
   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')`

// ReadSignature reads the catalog of one database.
func ReadSignature(ctx context.Context, pool *pgxpool.Pool) (Signature, error) {
	rows, err := pool.Query(ctx, signatureSQL)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the catalog: %w", err)
	}
	seen := map[string]map[string]bool{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if seen[key] == nil {
			seen[key] = map[string]bool{}
		}
		seen[key][value] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	signature := Signature{}
	for key, values := range seen {
		list := make([]string, 0, len(values))
		for v := range values {
			list = append(list, v)
		}
		sort.Strings(list)
		signature[key] = strings.Join(list, " || ")
	}
	return signature, nil
}

// deadLegacyTenantTables are the two tenant tables that Main never reads or
// writes (it keeps pins and feedback in centry) and that the legacy runtime
// never built. A fresh install still declares them in create_tenant_schema, and
// migration 0164 leaves them out on purpose, so a database that came from the
// legacy runtime does not have them and must not be refused for it.
var deadLegacyTenantTables = map[string]bool{"p_*.social_pins": true, "p_*.social_feedbacks": true}

// deadLegacyTenantTable says whether a signature key (kind and the rest of it)
// belongs to one of those tables or to a column, key, index or trigger on them.
func deadLegacyTenantTable(kind, rest string) bool {
	if kind == "table" {
		return deadLegacyTenantTables[rest]
	}
	switch kind {
	case "column", "constraint", "index", "trigger":
		table, _, _ := cutLast(rest, ".")
		return deadLegacyTenantTables[table]
	}
	return false
}

// Compare says how the converted database differs from a fresh install, after
// the differences that the list allows. An empty result means they are equal.
//
// The list allows: a column that moves has the type uuid (uuid[]) in the
// converted database, and in the fresh one either that type or the old integer
// type; its default is not compared. The uuid column of an object table, with
// the keys and checks on it, is gone from the converted database and may still
// be in the fresh one.
func Compare(converted, fresh Signature, rawList []byte) ([]string, error) {
	converted, fresh = withoutEquivalentCheckNames(converted, fresh)
	converted, fresh = withoutRetypedFunctions(converted), withoutRetypedFunctions(fresh)
	entries, err := LoadList(rawList)
	if err != nil {
		return nil, err
	}
	moving := map[string]Entry{}
	ownTables := map[string]string{} // table -> the column that held the GUID
	providerTables := map[string]bool{}
	for _, e := range entries {
		if e.FromProvider() {
			providerTables[e.Table] = true
		}
		// A column left to a plug-in step keeps its type until that step runs. The
		// agent-state columns are not left to one: the upgrade converts them in the
		// same run, on an empty database too, so a fresh install that has them as
		// numbers (the history of the agent-state database has not changed yet) is
		// as good as one that has them as GUIDs.
		if !e.Moves() || e.OnDeleted == OnKeepNumber {
			continue
		}
		table := e.Table
		if e.Scope == ScopeProject {
			table = "p_*." + table
		}
		if e.Path == "" && e.Type != "text" && !strings.HasPrefix(e.Type, "character varying") {
			moving[table+"."+e.Column] = e
		}
		if kind := ownKindOf(e); e.Column == "id" && kind != "" {
			ownTables[table] = guidColumnOf(kind)
		}
	}
	var diffs []string
	check := func(key, a, b string) {
		if a != b {
			diffs = append(diffs, fmt.Sprintf("%s: converted %q, fresh %q", key, a, b))
		}
	}
	allowedGone := func(key string) bool {
		kind, rest, _ := strings.Cut(key, " ")
		if deadLegacyTenantTable(kind, rest) {
			return true
		}
		switch kind {
		case "column":
			table, column, _ := cutLast(rest, ".")
			return ownTables[table] != "" && column == ownTables[table]
		case "constraint", "index":
			table, _, _ := cutLast(rest, ".")
			value := fresh[key]
			return ownTables[table] != "" && strings.HasSuffix(value, " columns="+ownTables[table])
		}
		return false
	}
	for key, want := range fresh {
		have, ok := converted[key]
		if !ok {
			if replacement, replaced := replacedBySwitch[key]; replaced {
				if _, there := converted[replacement]; !there {
					diffs = append(diffs, fmt.Sprintf("%s: replaced by %s, which is missing in the converted database", key, replacement))
				}
				continue
			}
			if !allowedGone(key) {
				diffs = append(diffs, fmt.Sprintf("%s: missing in the converted database", key))
			}
			continue
		}
		if kind, rest, _ := strings.Cut(key, " "); kind == "column" {
			if e, isMoving := moving[rest]; isMoving {
				typ, _, _ := strings.Cut(have, " notnull")
				wantType, _, _ := strings.Cut(want, " notnull")
				if typ != convertedType(e.Type) || (wantType != e.Type && wantType != convertedType(e.Type)) {
					diffs = append(diffs, fmt.Sprintf("%s: converted %q, fresh %q, the list says %s", key, typ, wantType, e.Type))
				}
				if nn(have) != nn(want) {
					diffs = append(diffs, fmt.Sprintf("%s: converted %q, fresh %q", key, nn(have), nn(want)))
				}
				continue
			}
		}
		if kind, _, _ := strings.Cut(key, " "); (kind == "constraint" || kind == "index") && strings.Contains(want, "columns=") {
			// A key on a moving column has the same name and the same kind of key.
			wantKind, _, _ := strings.Cut(want, " columns=")
			haveKind, _, _ := strings.Cut(have, " columns=")
			check(key, haveKind, wantKind)
			continue
		}
		check(key, have, want)
	}
	// The tables of a service that shares the database are made by the migrations of
	// that service, which run after the upgrade. A fresh install of this database has
	// none of them yet.
	ofProvider := func(key string) bool {
		kind, rest, _ := strings.Cut(key, " ")
		table := rest
		if kind != "table" {
			if kind != "column" && kind != "constraint" && kind != "index" && kind != "trigger" {
				return false
			}
			table, _, _ = cutLast(rest, ".")
		}
		return providerTables[table] || providerOwnTable(table)
	}
	for key, value := range converted {
		if _, ok := fresh[key]; !ok && !addedBySwitch[key] && !addedSeq(key, value) && !ofProvider(key) {
			diffs = append(diffs, key+onlyInConverted)
		}
	}
	sort.Strings(diffs)
	return diffs, nil
}

func nn(s string) string {
	_, after, _ := strings.Cut(s, " notnull=")
	value, _, _ := strings.Cut(after, " ")
	return value
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// addedBySwitch are the columns that the switch adds and a fresh install has
// not (yet): the counter of a team version, which people keep seeing as the
// version number. When a fresh install has the column, it is compared like any
// other.
var addedBySwitch = map[string]bool{
	"column " + listingVersionsTable + "." + VersionNumberColumn: true,
	// The helper that create_tenant_schema calls (tenant_baseline.go). The template
	// schema itself is left out of the catalog read above.
	"function " + CloneFunction + "(src text, dst text)": true,
	// The functions that replace the two of the approval ledger (replacedBySwitch).
	"function " + approvalLedgerHeldName + "(p_project uuid, p_execution text, p_actor bigint)": true,
	"function " + approvalLedgerDeletedName + "(p_project uuid)":                                true,
}

// addedSeq says whether a signature key is the internal column seq of a kind that
// keeps its old number there. The switch adds it when no migration has made it, so
// a database that has not run the switch does not have it. PostgreSQL 18 keeps
// "seq is not null" as a constraint, which comes with the column.
func addedSeq(key, value string) bool {
	kind, name, _ := strings.Cut(key, " ")
	table, _, _ := cutLast(name, ".")
	if kind != "column" && (kind != "constraint" || value != "n columns=seq") {
		return false
	}
	for _, k := range kindTable {
		own := k.Table
		if !k.Shared {
			own = "p_*." + own
		}
		if k.KeepSeq && table == own && (kind == "constraint" || strings.HasSuffix(name, ".seq")) {
			return true
		}
	}
	return false
}

// replacedBySwitch are the functions that the switch drops on purpose and
// replaces with one of another parameter type (approval_ledger_functions.go). The
// key is the function of a fresh install, the value the one the converted database
// must have; a database that has lost the function still differs.
var replacedBySwitch = map[string]string{
	"function " + approvalLedgerHeldName + "(p_project bigint, p_execution text, p_actor bigint)": "function " + approvalLedgerHeldName + "(p_project uuid, p_execution text, p_actor bigint)",
	"function " + approvalLedgerDeletedName + "(p_project bigint)":                                "function " + approvalLedgerDeletedName + "(p_project uuid)",
}

// withoutRetypedFunctions gives the functions whose parameter type the switch
// changes (retypedFunctions) one key whatever the type, so a fresh install that
// still has the number type and one that has the uuid are both equal to the
// converted database.
func withoutRetypedFunctions(s Signature) Signature {
	out := make(Signature, len(s))
	for key, value := range s {
		for name := range retypedFunctions {
			if rest, ok := strings.CutPrefix(key, "function "+name+"("); ok {
				argument, _, _ := strings.Cut(rest, " ")
				key = "function " + name + "(" + argument + " <id>)"
				break
			}
		}
		out[key] = value
	}
	return out
}

// providerOwnTables are the tables of the services that hold no id and so have no line
// in the list: the ledger of the migrations, the table of runs and the fleet of
// hosts. The schemas that only a service uses are named by providerSchemas.
var providerOwnTables = map[string]bool{
	"public.schema_migrations": true,
	"public.invocations":       true,
	"public.invocation_events": true,
	"public.host_replicas":     true,
	"public.host_stop_fences":  true,
}

// providerSchemas are the schemas that only a service uses.
var providerSchemas = []string{"deepwiki_build.", "inventory_graph."}

// providerOwnTable says that the table belongs to a service whose migrations make it.
func providerOwnTable(table string) bool {
	if providerOwnTables[table] {
		return true
	}
	for _, prefix := range providerSchemas {
		if strings.HasPrefix(table, prefix) {
			return true
		}
	}
	return false
}

// checkdefPrefix is the signature key of the definition of a check constraint.
const checkdefPrefix = "checkdef "

// withoutEquivalentCheckNames treats two check constraints as the same when only
// their names differ. A table that a migration made with a name of its own for a
// check (chk_...), and the same table made by an earlier text of the baseline
// with the name that PostgreSQL gives (..._check), hold the same rule: a database
// that took either path is as good as the other. Only a check that is in one
// database, whose definition is also the definition of a check in the other, is
// dropped from the comparison; a check whose definition is in neither stays a
// difference. The definition keys are removed from both signatures.
func withoutEquivalentCheckNames(converted, fresh Signature) (Signature, Signature) {
	defs := func(s Signature) map[string]map[string]string { // table -> name -> definition
		out := map[string]map[string]string{}
		for key, value := range s {
			rest, ok := strings.CutPrefix(key, checkdefPrefix)
			if !ok {
				continue
			}
			table, name, _ := cutLast(rest, ".")
			if out[table] == nil {
				out[table] = map[string]string{}
			}
			out[table][name] = value
		}
		return out
	}
	haveDefs, wantDefs := defs(converted), defs(fresh)
	strip := func(s Signature) Signature {
		out := make(Signature, len(s))
		for key, value := range s {
			if !strings.HasPrefix(key, checkdefPrefix) {
				out[key] = value
			}
		}
		return out
	}
	dropOnly := func(own Signature, ownDefs, otherDefs map[string]map[string]string, other Signature) {
		for table, names := range ownDefs {
			for name, def := range names {
				key := "constraint " + table + "." + name
				if _, there := other[key]; there {
					continue
				}
				for _, otherDef := range otherDefs[table] {
					if otherDef == def {
						delete(own, key)
						break
					}
				}
			}
		}
	}
	// Both sides are decided on the signatures as they were read.
	cc, ff := strip(converted), strip(fresh)
	cOrig, fOrig := converted, fresh
	dropOnly(cc, haveDefs, wantDefs, fOrig)
	dropOnly(ff, wantDefs, haveDefs, cOrig)
	return cc, ff
}

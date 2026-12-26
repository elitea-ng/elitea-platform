package guidswitch

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// The tenant baseline: how a project that is made after the switch gets the
// schema that a converted project has (ADR-0068).
//
// The problem. create_tenant_schema(text) is the function that project
// provisioning calls (project_schema step). Before the switch it builds the
// tables of a project with number keys. The switch converts the schemas that
// exist, but not that function, so every project made afterwards would get
// tables with integer ids, a separate uuid column and the sequences that the
// switch removed from the converted ones.
//
// The decision. The switch ends with one more step, "tenant-baseline":
//
//   - It copies the structure of one converted project (no rows) to the schema
//     elitea_tenant_baseline. That schema is a template. It is NOT a project: its
//     name does not match ^p_[0-9a-f]{32}$, so nothing that lists projects, runs
//     tenant migrations or grants per project sees it. The copy is made by
//     elitea_runtime.clone_tenant_structure(src, dst), which reads the catalog
//     (tables, columns, defaults, checks, keys, indexes, sequences, functions with
//     their settings, triggers, comments), so no table is written out again in
//     Go or SQL text, and nothing can drift from the converted shape.
//   - It replaces create_tenant_schema(text). The new body makes the schema by
//     clone_tenant_structure(elitea_tenant_baseline, schema), writes the one seed
//     row that a new project needs (chat_conversation_read_settings, a time), and
//     records the tenant migrations that the baseline already holds in the ledger
//     of the new project. The list of those migrations (version, name, checksum)
//     is written into the body, taken from the ledger of the project that was
//     copied. A later tenant migration is not in the list, so provisioning
//     (migrate.Runner.ApplyTenant) applies it to the new project like to any
//     other: later migrations need nothing from this step, and the baseline never
//     changes after the switch.
//
// Why not the other designs.
//
//   - A template schema that the tenant migrations keep up to date. It would need
//     a pseudo project in every list of tenant targets, a ledger of its own and a
//     rule in every place that enumerates schemas, and a migration that fails on
//     it fails every later project creation.
//   - The converter on the new empty schema at provisioning time. The converter
//     needs the mapping tables and the number schema, which are gone once the
//     switch is finished, and it is a long, locked, many-transaction program.
//   - A generated function body of CREATE TABLE text. It is the same copy of the
//     catalog, but written as text that nobody can read back or test against the
//     real thing. The template schema can be compared with a project object by
//     object.
//
// Properties.
//
//   - One statement, one transaction: a failed call leaves nothing (no schema, no
//     ledger row). Two calls for one name wait for each other (advisory lock) and
//     the second finds the schema built. Two calls for two names do not touch each
//     other: the template is only read.
//   - Privileges are the ones of the caller (SECURITY INVOKER), as before: the
//     owner role runs it, and the default privileges of shared 0374 give the app
//     role its rights on the new tables.
//   - The step runs in the same run as the conversion, after the functions step, in
//     one unit with the progress record. A stop runs the unit again from its start
//     (it drops the template and builds it again). The copy of the database that
//     the upgrade converts holds the template, so the return before the swap needs
//     nothing, and pg_dump and restore carry the schema and the function.
//   - What the copy cannot carry is refused, not skipped: a view, a policy, a
//     rule, a partition, a type, extended statistics, a privilege on a function
//     and a few others stop clone_tenant_structure with a message. A tenant
//     migration that adds one of them is therefore found by the dry run below (and
//     by a test), not by a project made months later.
//   - The step builds a project in a savepoint and compares it with the template
//     and the template with the converted project object by object
//     (TenantFingerprint). CheckNewProject does the first half on any converted
//     database and runs in the verify of the upgrade; the check of a finished
//     database (Check) reads the template and the function without changing
//     anything.
//
// Not covered, on purpose: the grants of the app role on the template (default
// privileges give it DML on the empty tables; the rows of the template are never
// copied), and a project whose schema was changed by hand after the switch (the
// template is the shape of the project that the step copied).

// BaselineSchema is the template schema. It is not a project schema.
const BaselineSchema = "elitea_tenant_baseline"

// CloneFunction is the function that copies the structure of one tenant schema.
const CloneFunction = "elitea_runtime.clone_tenant_structure"

// ScratchSchema is the schema of the project that the dry run builds and rolls
// back. A project GUID has the version digit 4, so no project is named like it.
const ScratchSchema = "p_ffffffffffffffffffffffffffffffff"

// ErrNoTenantToCopy stops the step: there is no converted project schema to take
// the shape from.
var ErrNoTenantToCopy = errors.New("guidswitch: no converted project schema to copy the tenant baseline from")

// ErrTenantLedgersDiffer stops the step: the projects do not all hold the same
// tenant migrations, so no one list is the baseline.
var ErrTenantLedgersDiffer = errors.New("guidswitch: the projects hold different tenant migrations")

// ErrNewProjectDiffers says that a project made by create_tenant_schema is not the
// project that the baseline was copied from.
var ErrNewProjectDiffers = errors.New("guidswitch: a new project does not have the catalog of a converted project")

// cloneTenantStructureSQL is the function that copies a tenant schema without its
// rows. It is general (any source and target), so the step uses it for the
// template and create_tenant_schema uses it for every project.
const cloneTenantStructureSQL = `
CREATE OR REPLACE FUNCTION ` + CloneFunction + `(src text, dst text) RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $clone$
DECLARE
    src_oid oid := to_regnamespace(quote_ident(src));
    r record;
    checks text := current_setting('check_function_bodies');
BEGIN
    IF src_oid IS NULL THEN
        RAISE EXCEPTION 'clone_tenant_structure: the schema % does not exist', src USING ERRCODE = '3F000';
    END IF;
    IF dst IS NULL OR dst = src THEN
        RAISE EXCEPTION 'clone_tenant_structure: % is not a target schema', dst USING ERRCODE = '22023';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(dst))) THEN
        RAISE EXCEPTION 'clone_tenant_structure: the schema % is not empty', dst USING ERRCODE = '42P06';
    END IF;
    -- What this function cannot copy is refused, so a later migration that adds
    -- such an object stops here and does not leave it out of new projects.
    FOR r IN
        SELECT 'an object of the kind ' || c.relkind::text || ': ' || c.relname AS what
          FROM pg_class c
         WHERE c.relnamespace = src_oid AND c.relkind NOT IN ('r', 'S', 'i')
        UNION ALL
        SELECT 'a table with options, row security, a replica identity, a parent or partitions: ' || c.relname
          FROM pg_class c
         WHERE c.relnamespace = src_oid AND c.relkind = 'r'
           AND (c.reloptions IS NOT NULL OR c.relrowsecurity OR c.relreplident <> 'd' OR c.relispartition
                OR EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid OR i.inhparent = c.oid))
        UNION ALL
        SELECT 'a policy on ' || c.relname FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid WHERE c.relnamespace = src_oid
        UNION ALL
        SELECT 'a rule on ' || c.relname FROM pg_rewrite w JOIN pg_class c ON c.oid = w.ev_class WHERE c.relnamespace = src_oid
        UNION ALL
        SELECT 'extended statistics ' || e.stxname FROM pg_statistic_ext e WHERE e.stxnamespace = src_oid
        UNION ALL
        SELECT 'the type ' || t.typname FROM pg_type t
         WHERE t.typnamespace = src_oid AND t.typtype <> 'c' AND NOT (t.typtype = 'b' AND t.typcategory = 'A')
        UNION ALL
        SELECT 'a function that is not a plain function or procedure: ' || p.proname FROM pg_proc p
         WHERE p.pronamespace = src_oid AND p.prokind NOT IN ('f', 'p')
        UNION ALL
        SELECT 'a privilege on the function ' || p.proname FROM pg_proc p WHERE p.pronamespace = src_oid AND p.proacl IS NOT NULL
        UNION ALL
        SELECT 'an index that is not valid: ' || c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
         WHERE c.relnamespace = src_oid AND NOT i.indisvalid
        UNION ALL
        SELECT 'a constraint of the kind ' || k.contype::text || ': ' || k.conname FROM pg_constraint k
         WHERE k.connamespace = src_oid AND k.contype NOT IN ('p', 'u', 'x', 'c', 'f', 'n')
        ORDER BY 1
    LOOP
        RAISE EXCEPTION 'clone_tenant_structure: % has %, which this function does not copy', src, r.what USING ERRCODE = '0A000';
    END LOOP;

    EXECUTE format('CREATE SCHEMA IF NOT EXISTS %I', dst);
    PERFORM set_config('check_function_bodies', 'off', true);

    -- Tables, with columns, comments, checks, NOT NULL constraints, defaults,
    -- identity, storage and generated columns, copied as they are (not as text).
    FOR r IN SELECT c.relname, c.relpersistence FROM pg_class c
              WHERE c.relnamespace = src_oid AND c.relkind = 'r' ORDER BY c.relname LOOP
        EXECUTE format('CREATE %s TABLE %I.%I (LIKE %I.%I INCLUDING COMMENTS INCLUDING CONSTRAINTS INCLUDING DEFAULTS INCLUDING GENERATED INCLUDING IDENTITY INCLUDING STORAGE INCLUDING COMPRESSION)',
                       CASE r.relpersistence WHEN 'u' THEN 'UNLOGGED' ELSE '' END, dst, r.relname, src, r.relname);
    END LOOP;

    -- The sequences of the columns that keep a number (the sequence of an identity
    -- column was made with its table).
    FOR r IN
        SELECT c.relname, s.seqtypid::regtype AS typ, s.seqstart, s.seqincrement, s.seqmin, s.seqmax, s.seqcache, s.seqcycle,
               o.tbl, o.col
          FROM pg_class c
          JOIN pg_sequence s ON s.seqrelid = c.oid
          LEFT JOIN LATERAL (SELECT t.relname AS tbl, a.attname AS col, d.deptype
                               FROM pg_depend d
                               JOIN pg_class t ON t.oid = d.refobjid
                               JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
                              WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
                                AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')) o ON true
         WHERE c.relnamespace = src_oid AND c.relkind = 'S' AND o.deptype IS DISTINCT FROM 'i'
         ORDER BY c.relname
    LOOP
        EXECUTE format('CREATE SEQUENCE %I.%I AS %s INCREMENT BY %s MINVALUE %s MAXVALUE %s START WITH %s CACHE %s %s%s',
                       dst, r.relname, r.typ, r.seqincrement, r.seqmin, r.seqmax, r.seqstart, r.seqcache,
                       CASE WHEN r.seqcycle THEN 'CYCLE' ELSE 'NO CYCLE' END,
                       CASE WHEN r.tbl IS NULL THEN '' ELSE format(' OWNED BY %I.%I.%I', dst, r.tbl, r.col) END);
    END LOOP;

    -- LIKE copied every default as it is (gen_random_uuid() and constants stay
    -- exact); the ones that call nextval of a sequence still point at the source.
    FOR r IN SELECT c.relname AS tbl, a.attname AS col, pg_get_expr(d.adbin, d.adrelid) AS expr
               FROM pg_attrdef d
               JOIN pg_class c ON c.oid = d.adrelid
               JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
              WHERE c.relnamespace = src_oid AND a.attgenerated = ''
                AND EXISTS (SELECT 1 FROM pg_depend dep JOIN pg_class sq ON sq.oid = dep.refobjid AND sq.relkind = 'S'
                             WHERE dep.classid = 'pg_attrdef'::regclass AND dep.objid = d.oid AND dep.refclassid = 'pg_class'::regclass)
              ORDER BY c.relname, a.attnum LOOP
        EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN %I SET DEFAULT %s', dst, r.tbl, r.col, replace(r.expr, src, dst));
    END LOOP;

    -- Keys first, then the foreign keys that point at them (the checks and the
    -- NOT NULL constraints came with LIKE, as the same expression). The names stay.
    FOR r IN SELECT c.relname AS tbl, k.conname, pg_get_constraintdef(k.oid) AS def
               FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
              WHERE c.relnamespace = src_oid AND k.contype IN ('p', 'u', 'x', 'f')
              ORDER BY CASE k.contype WHEN 'f' THEN 1 ELSE 0 END, c.relname, k.conname LOOP
        EXECUTE format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s', dst, r.tbl, r.conname, replace(r.def, src, dst));
    END LOOP;

    -- LIKE copies a check as a valid one. One that the source holds as NOT VALID
    -- (it guards new rows only) is made again from its definition.
    FOR r IN SELECT c.relname AS tbl, k.conname, pg_get_constraintdef(k.oid) AS def
               FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
              WHERE c.relnamespace = src_oid AND k.contype = 'c' AND NOT k.convalidated ORDER BY c.relname, k.conname LOOP
        EXECUTE format('ALTER TABLE %I.%I DROP CONSTRAINT %I', dst, r.tbl, r.conname);
        EXECUTE format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s', dst, r.tbl, r.conname, replace(r.def, src, dst));
    END LOOP;

    FOR r IN SELECT pg_get_indexdef(i.indexrelid) AS def
               FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid
              WHERE c.relnamespace = src_oid
                AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid AND k.contype IN ('p', 'u', 'x'))
              ORDER BY 1 LOOP
        EXECUTE replace(r.def, src, dst);
    END LOOP;

    FOR r IN SELECT p.oid FROM pg_proc p
              WHERE p.pronamespace = src_oid
                AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
              ORDER BY p.proname, pg_get_function_identity_arguments(p.oid) LOOP
        EXECUTE replace(pg_get_functiondef(r.oid), src, dst);
    END LOOP;

    FOR r IN SELECT t.oid, t.tgname, t.tgenabled, c.relname AS tbl
               FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
              WHERE c.relnamespace = src_oid AND NOT t.tgisinternal ORDER BY c.relname, t.tgname LOOP
        -- A trigger that an event trigger of the database put on the new table is there already.
        IF NOT EXISTS (SELECT 1 FROM pg_trigger x WHERE x.tgrelid = to_regclass(format('%I.%I', dst, r.tbl)) AND x.tgname = r.tgname) THEN
            EXECUTE replace(pg_get_triggerdef(r.oid), src, dst);
        END IF;
        IF r.tgenabled <> 'O' THEN
            EXECUTE format('ALTER TABLE %I.%I %s TRIGGER %I', dst, r.tbl,
                           CASE r.tgenabled WHEN 'D' THEN 'DISABLE' WHEN 'R' THEN 'ENABLE REPLICA' WHEN 'A' THEN 'ENABLE ALWAYS' ELSE 'ENABLE' END, r.tgname);
        END IF;
    END LOOP;

    -- Comments on the objects that LIKE does not carry (the comments on columns came with it).
    FOR r IN SELECT format('COMMENT ON %s %I.%I IS %L',
                           CASE c.relkind WHEN 'r' THEN 'TABLE' WHEN 'S' THEN 'SEQUENCE' ELSE 'INDEX' END, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_class c ON c.oid = d.objoid
              WHERE d.classoid = 'pg_class'::regclass AND d.objsubid = 0 AND c.relnamespace = src_oid
              ORDER BY c.relname LOOP
        EXECUTE r.stmt;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON CONSTRAINT %I ON %I.%I IS %L', k.conname, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_constraint k ON k.oid = d.objoid JOIN pg_class c ON c.oid = k.conrelid
              WHERE d.classoid = 'pg_constraint'::regclass AND c.relnamespace = src_oid ORDER BY c.relname, k.conname LOOP
        EXECUTE r.stmt;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON TRIGGER %I ON %I.%I IS %L', t.tgname, dst, c.relname, d.description) AS stmt
               FROM pg_description d JOIN pg_trigger t ON t.oid = d.objoid JOIN pg_class c ON c.oid = t.tgrelid
              WHERE d.classoid = 'pg_trigger'::regclass AND c.relnamespace = src_oid ORDER BY c.relname, t.tgname LOOP
        EXECUTE r.stmt;
    END LOOP;
    FOR r IN SELECT format('COMMENT ON %s %I.%I(%s) IS %L', CASE p.prokind WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END,
                           dst, p.proname, pg_get_function_identity_arguments(p.oid), d.description) AS stmt
               FROM pg_description d JOIN pg_proc p ON p.oid = d.objoid
              WHERE d.classoid = 'pg_proc'::regclass AND p.pronamespace = src_oid ORDER BY p.proname LOOP
        EXECUTE r.stmt;
    END LOOP;

    PERFORM set_config('check_function_bodies', checks, true);
END
$clone$`

// tenantMigration is one tenant migration of the ledger.
type tenantMigration struct {
	Version  int64
	Name     string
	Checksum []byte
}

// createTenantSchemaSQL is the body of create_tenant_schema(text) after the switch.
// ledger is what the baseline already holds of the tenant history.
func createTenantSchemaSQL(ledger []tenantMigration) string {
	var values []string
	for _, row := range ledger {
		values = append(values, fmt.Sprintf("(%d, %s, decode('%s', 'hex'))", row.Version, quoteLiteral(row.Name), hex.EncodeToString(row.Checksum)))
	}
	return `
CREATE OR REPLACE FUNCTION public.create_tenant_schema(schema_name text) RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $tenant$
BEGIN
    IF schema_name IS NULL OR schema_name !~ '^p_[0-9a-f]{32}$' OR schema_name = 'p_00000000000000000000000000000000' THEN
        RAISE EXCEPTION 'create_tenant_schema: % is not the schema of a project: p_ and the 32 hexadecimal digits of its GUID are expected', schema_name
            USING ERRCODE = '22023';
    END IF;
    -- A second call for the same project waits here, and then finds the schema built.
    PERFORM pg_advisory_xact_lock(hashtextextended('create_tenant_schema:' || schema_name, 0));
    IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(schema_name)) AND c.relkind = 'r') THEN
        RETURN;
    END IF;

    PERFORM ` + CloneFunction + `('` + BaselineSchema + `', schema_name);

    -- The one row that a new project starts with: the time before which no chat counts as unread.
    IF to_regclass(format('%I.chat_conversation_read_settings', schema_name)) IS NOT NULL THEN
        EXECUTE format('INSERT INTO %I.chat_conversation_read_settings (singleton, baseline) VALUES (TRUE, clock_timestamp() AT TIME ZONE ''UTC'') ON CONFLICT (singleton) DO NOTHING', schema_name);
    END IF;

    -- The tenant migrations that the baseline holds. A later one is applied by the
    -- tenant migrator, as for every other project.
    INSERT INTO elitea_runtime.schema_migrations (target_kind, target_id, version, name, checksum)
    SELECT 'tenant', substr(schema_name, 3)::uuid::text, v.version, v.name, v.checksum
      FROM (VALUES
        ` + strings.Join(values, ",\n        ") + `
      ) AS v (version, name, checksum)
    ON CONFLICT (target_kind, target_id, version) DO NOTHING;
END
$tenant$`
}

// quoteLiteral is a SQL string literal.
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

type tenantBaselineStep struct{}

func (tenantBaselineStep) Name() string { return "tenant-baseline" }

func (tenantBaselineStep) Units(_ context.Context, env *Env) ([]Unit, error) {
	canon := env.Options.TenantRow
	return []Unit{{Key: "baseline", Group: groupProject + 2, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return buildTenantBaseline(ctx, tx, canon)
	}}}, nil
}

// CanonicalRow gives the form of a ledger row that the running binary writes, or
// says that the row is none of the texts the binary knows (migrate.CanonicalRow).
type CanonicalRow func(version int64, name string, checksum []byte) (name2 string, checksum2 []byte, ok bool)

// ErrTenantLedgerUnknown stops the step: a tenant migration of a project is
// neither the current nor a released text of its migration.
var ErrTenantLedgerUnknown = errors.New("guidswitch: a project holds a tenant migration that is not a text this binary knows")

// canonicalLedger gives every row its canonical form, and fails on a row that has none.
func canonicalLedger(ledger []tenantMigration, canon CanonicalRow, schema string) ([]tenantMigration, error) {
	if canon == nil {
		return ledger, nil
	}
	out := make([]tenantMigration, len(ledger))
	for i, row := range ledger {
		name, sum, ok := canon(row.Version, row.Name, row.Checksum)
		if !ok {
			return nil, fmt.Errorf("%w: migration %04d of %s", ErrTenantLedgerUnknown, row.Version, schema)
		}
		out[i] = tenantMigration{Version: row.Version, Name: name, Checksum: sum}
	}
	return out, nil
}

// CheckTenantLedgers reads the tenant migrations of every project and names the
// versions whose recorded text is neither the current nor a released text of the
// migration, with the number of projects that hold each. It changes nothing and
// needs no other table, so it runs on the database that serves.
func CheckTenantLedgers(ctx context.Context, q queryer, canon CanonicalRow) ([]string, error) {
	if canon == nil {
		return nil, nil
	}
	rows, err := q.Query(ctx, `SELECT version, name, checksum, count(*) FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' GROUP BY version, name, checksum ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("read the tenant migrations: %w", err)
	}
	type group struct {
		version  int64
		name     string
		checksum []byte
		n        int64
	}
	groups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (group, error) {
		var g group
		err := r.Scan(&g.version, &g.name, &g.checksum, &g.n)
		return g, err
	})
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, g := range groups {
		if _, _, ok := canon(g.version, g.name, g.checksum); !ok {
			problems = append(problems, fmt.Sprintf("tenant migration %04d is recorded in %d project(s) with a text that is neither the current one nor a released one: a person must find out what changed it", g.version, g.n))
		}
	}
	return problems, nil
}

// queryer is what the reads below need of a pool or a transaction.
type queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// tenantLedger reads the tenant migrations that a project has recorded.
func tenantLedger(ctx context.Context, q queryer, project string) ([]tenantMigration, error) {
	rows, err := q.Query(ctx, `SELECT version, name, checksum FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1 ORDER BY version`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (tenantMigration, error) {
		var l tenantMigration
		err := r.Scan(&l.Version, &l.Name, &l.Checksum)
		return l, err
	})
}

func sameLedger(a, b []tenantMigration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Version != b[i].Version || a[i].Name != b[i].Name || string(a[i].Checksum) != string(b[i].Checksum) {
			return false
		}
	}
	return true
}

func buildTenantBaseline(ctx context.Context, tx pgx.Tx, canon CanonicalRow) (map[string]any, error) {
	// A database that never had the function (a rehearsal on hand-made tables) has
	// no project creation to repair. Every database of the platform has it: the
	// legacy-era schema makes it.
	var has bool
	if err := tx.QueryRow(ctx, `SELECT to_regprocedure('public.create_tenant_schema(text)') IS NOT NULL`).Scan(&has); err != nil {
		return nil, err
	}
	if !has {
		return map[string]any{"skipped": "the database has no create_tenant_schema"}, nil
	}
	projects, err := renamedProjects(ctx, tx)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return nil, ErrNoTenantToCopy
	}
	// The baseline is the shape, and the tenant history, of the project with the
	// lowest number. Every other project must hold the same history: a project
	// that is behind would make a new project that claims migrations it does not
	// have.
	var reference []tenantMigration
	referenceSchema := projects[0].schema
	for i, p := range projects {
		guid, ok := tenantschema.ProjectID(p.schema)
		if !ok {
			return nil, fmt.Errorf("guidswitch: %s is not the schema of a project", p.schema)
		}
		ledger, err := tenantLedger(ctx, tx, guid)
		if err != nil {
			return nil, fmt.Errorf("read the tenant migrations of %s: %w", p.schema, err)
		}
		if ledger, err = canonicalLedger(ledger, canon, p.schema); err != nil {
			return nil, err
		}
		if i == 0 {
			reference = ledger
			if len(reference) == 0 {
				return nil, fmt.Errorf("%w: %s has recorded none", ErrTenantLedgersDiffer, p.schema)
			}
			continue
		}
		if !sameLedger(reference, ledger) {
			return nil, fmt.Errorf("%w: %s has %d, %s has %d", ErrTenantLedgersDiffer, referenceSchema, len(reference), p.schema, len(ledger))
		}
	}

	for _, statement := range []string{
		cloneTenantStructureSQL,
		`DROP SCHEMA IF EXISTS ` + BaselineSchema + ` CASCADE`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("prepare the tenant baseline: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT `+CloneFunction+`($1, $2)`, referenceSchema, BaselineSchema); err != nil {
		return nil, fmt.Errorf("copy %s to %s: %w", referenceSchema, BaselineSchema, err)
	}
	if _, err := tx.Exec(ctx, createTenantSchemaSQL(reference)); err != nil {
		return nil, fmt.Errorf("replace create_tenant_schema: %w", err)
	}
	if _, err := tx.Exec(ctx, `COMMENT ON SCHEMA `+BaselineSchema+` IS 'The empty shape of a converted project. create_tenant_schema copies it. Not a project: nothing is stored here.'`); err != nil {
		return nil, err
	}

	// The dry run: the template is the project that it was copied from, and a new
	// project is the template. Both in a savepoint, so nothing stays.
	if err := dryRunNewProject(ctx, tx, referenceSchema); err != nil {
		return nil, err
	}
	return map[string]any{"copied from": referenceSchema, "tenant migrations": len(reference)}, nil
}

// dryRunNewProject builds a project with create_tenant_schema inside a savepoint
// and rolls it back. It returns an error when the new project differs from the
// template, or, with reference not empty, when the template differs from that
// converted project.
func dryRunNewProject(ctx context.Context, tx pgx.Tx, reference string) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = sp.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := sp.Exec(ctx, `SELECT public.create_tenant_schema($1)`, ScratchSchema); err != nil {
		return fmt.Errorf("%w: create_tenant_schema(%s): %v", ErrNewProjectDiffers, ScratchSchema, err)
	}
	built, err := TenantFingerprint(ctx, sp, ScratchSchema)
	if err != nil {
		return err
	}
	template, err := TenantFingerprint(ctx, sp, BaselineSchema)
	if err != nil {
		return err
	}
	if diff := diffLines(template, built); len(diff) > 0 {
		return fmt.Errorf("%w: from the template: %s", ErrNewProjectDiffers, strings.Join(first(diff), "; "))
	}
	if reference != "" {
		converted, err := TenantFingerprint(ctx, sp, reference)
		if err != nil {
			return err
		}
		if diff := diffLines(converted, template); len(diff) > 0 {
			return fmt.Errorf("%w: from %s: %s", ErrNewProjectDiffers, reference, strings.Join(first(diff), "; "))
		}
	}
	var seeded, ledger int
	if err := sp.QueryRow(ctx, `SELECT (SELECT count(*) FROM `+pgx.Identifier{ScratchSchema, "chat_conversation_read_settings"}.Sanitize()+`),
       (SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1)`, scratchProjectGUID).Scan(&seeded, &ledger); err != nil {
		return err
	}
	if seeded != 1 || ledger == 0 {
		return fmt.Errorf("%w: it has %d seed rows of the read settings and %d recorded tenant migrations", ErrNewProjectDiffers, seeded, ledger)
	}
	return nil
}

const scratchProjectGUID = "ffffffff-ffff-ffff-ffff-ffffffffffff"

// CheckNewProject proves, on a converted database, that create_tenant_schema makes
// a project with the catalog of the template, and that the template is not
// empty of a ledger. It builds a project in a transaction and rolls it back.
func CheckNewProject(ctx context.Context, pool interface {
	Begin(context.Context) (pgx.Tx, error)
}) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, BaselineSchema).Scan(&present); err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("%w: the schema %s is missing", ErrNewProjectDiffers, BaselineSchema)
	}
	return dryRunNewProject(ctx, tx, "")
}

// baselineProblems is what a read-only check of a finished database can say about
// the template and the function.
func baselineProblems(ctx context.Context, q queryer) ([]Finding, error) {
	var present, functionOK bool
	var tables int
	err := q.QueryRow(ctx, `
SELECT to_regnamespace($1) IS NOT NULL,
       COALESCE((SELECT count(*) FROM pg_class c WHERE c.relnamespace = to_regnamespace($1) AND c.relkind = 'r'), 0),
       COALESCE((SELECT position($2 IN pg_get_functiondef(p.oid)) > 0 FROM pg_proc p WHERE p.oid = to_regprocedure('public.create_tenant_schema(text)')), false)`,
		BaselineSchema, CloneFunction).Scan(&present, &tables, &functionOK)
	if err != nil {
		return nil, fmt.Errorf("read the tenant baseline: %w", err)
	}
	var problems []Finding
	if !present || tables == 0 {
		problems = append(problems, Finding{Column: "schema " + BaselineSchema, Problem: "the template of a new project is missing or empty"})
	}
	if !functionOK {
		problems = append(problems, Finding{Column: "function create_tenant_schema(text)", Problem: "it does not copy the template: a new project would get the tables of the old numbers"})
	}
	return problems, nil
}

// TenantFingerprint reads the catalog of one tenant schema as sorted lines, with
// the name of the schema written as <S>: tables, columns (position, type, NOT
// NULL, default, identity, storage, comment), constraints, indexes, triggers,
// sequences with their options and owner column, functions with their settings
// and comments. Two schemas with equal lines have the same catalog. Row data
// is not in it, and neither are the privileges of other roles.
func TenantFingerprint(ctx context.Context, q queryer, schema string) ([]string, error) {
	rows, err := q.Query(ctx, tenantFingerprintSQL, schema)
	if err != nil {
		return nil, fmt.Errorf("read the catalog of %s: %w", schema, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// diffLines lists the lines that only one side has.
func diffLines(a, b []string) []string {
	have := map[string]int{}
	for _, l := range a {
		have[l]++
	}
	var out []string
	for _, l := range b {
		if have[l] > 0 {
			have[l]--
			continue
		}
		out = append(out, "only in the second: "+l)
	}
	for _, l := range a {
		if have[l] > 0 {
			have[l]--
			out = append(out, "only in the first: "+l)
		}
	}
	return out
}

const tenantFingerprintSQL = `
WITH ns AS (SELECT oid FROM pg_namespace WHERE nspname = $1::text),
rel AS (
  SELECT c.oid, c.relname, c.relkind, c.relpersistence, pg_get_userbyid(c.relowner) AS owner
    FROM pg_class c JOIN ns ON c.relnamespace = ns.oid WHERE c.relkind IN ('r', 'S', 'i')
),
lines AS (
  SELECT 'table ' || relname || ' persistence=' || relpersistence::text || ' owner=' || owner AS l FROM rel WHERE relkind = 'r'
  UNION ALL
  SELECT 'column ' || r.relname || '.' || a.attname || ' pos=' || row_number() OVER (PARTITION BY r.oid ORDER BY a.attnum) ||
         ' type=' || format_type(a.atttypid, a.atttypmod) || ' notnull=' || a.attnotnull ||
         ' default=' || COALESCE(pg_get_expr(d.adbin, d.adrelid), '') || ' identity=' || a.attidentity::text ||
         ' generated=' || a.attgenerated::text || ' storage=' || a.attstorage::text || ' compression=' || a.attcompression::text ||
         ' collation=' || a.attcollation::regcollation::text || ' comment=' || COALESCE(col_description(r.oid, a.attnum), '')
    FROM rel r JOIN pg_attribute a ON a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped
    LEFT JOIN pg_attrdef d ON d.adrelid = r.oid AND d.adnum = a.attnum
   WHERE r.relkind = 'r'
  UNION ALL
  SELECT 'relcomment ' || relkind::text || ' ' || relname || ' ' || obj_description(oid, 'pg_class') FROM rel WHERE obj_description(oid, 'pg_class') IS NOT NULL
  UNION ALL
  SELECT 'constraint ' || r.relname || '.' || k.conname || ' ' || k.contype::text || ' ' || pg_get_constraintdef(k.oid) ||
         ' validated=' || k.convalidated || ' comment=' || COALESCE(obj_description(k.oid, 'pg_constraint'), '')
    FROM rel r JOIN pg_constraint k ON k.conrelid = r.oid
  UNION ALL
  SELECT 'index ' || r.relname || ' ' || pg_get_indexdef(i.indexrelid) || ' valid=' || i.indisvalid
    FROM rel r JOIN pg_index i ON i.indrelid = r.oid
  UNION ALL
  SELECT 'trigger ' || r.relname || '.' || t.tgname || ' enabled=' || t.tgenabled::text || ' ' || pg_get_triggerdef(t.oid) ||
         ' comment=' || COALESCE(obj_description(t.oid, 'pg_trigger'), '')
    FROM rel r JOIN pg_trigger t ON t.tgrelid = r.oid AND NOT t.tgisinternal
  UNION ALL
  SELECT 'sequence ' || r.relname || ' type=' || s.seqtypid::regtype || ' start=' || s.seqstart || ' inc=' || s.seqincrement ||
         ' min=' || s.seqmin || ' max=' || s.seqmax || ' cache=' || s.seqcache || ' cycle=' || s.seqcycle ||
         ' owner=' || r.owner || ' ownedby=' || COALESCE((SELECT t.relname || '.' || a.attname || ':' || d.deptype::text FROM pg_depend d
              JOIN pg_class t ON t.oid = d.refobjid JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
             WHERE d.classid = 'pg_class'::regclass AND d.objid = r.oid AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')), '')
    FROM rel r JOIN pg_sequence s ON s.seqrelid = r.oid WHERE r.relkind = 'S'
  UNION ALL
  SELECT 'function ' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ') owner=' || pg_get_userbyid(p.proowner) ||
         ' acl=' || COALESCE(p.proacl::text, '') || ' comment=' || COALESCE(obj_description(p.oid, 'pg_proc'), '') || E'\n' || pg_get_functiondef(p.oid)
    FROM pg_proc p JOIN ns ON p.pronamespace = ns.oid
)
SELECT replace(l, $1::text, '<S>') FROM lines ORDER BY 1`

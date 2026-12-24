package dbtest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// CreateProject adds a project with the GUID id and its tenant schema to the
// database, and returns the id. The rows are the ones the provisioner of
// projects writes (internal/application/projectprovisioning, steps.go): the
// project, its quota and its statistic, with create_success set last, then the
// tenant schema and the tenant migration ledger.
//
// The tenant schema is a copy of the converted schema of DefaultProject. The
// provisioner's own way, create_tenant_schema and the tenant migrations, still
// builds the tables of the legacy era with number keys (the baseline function is
// not converted by the switch), so it cannot give a converted project. When the
// baseline makes converted tables, tenantSchemaSQL is the one place to change.
//
// A project that exists already (DefaultProject, for one) is returned as it is.
func (d *Database) CreateProject(t testing.TB, id objectids.ProjectID, name string) objectids.ProjectID {
	t.Helper()
	if !id.Valid() {
		t.Fatalf("dbtest: CreateProject needs a real project GUID, not %s", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var exists bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("dbtest: look up project %s: %v", id, err)
	}
	if exists {
		return id
	}
	if name == "" {
		name = "project " + id.String()
	}
	source, err := tenantschema.Name(DefaultProject.String())
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	target, err := tenantschema.Name(id.String())
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO centry.project (id, name, owner_id, plugins, create_success, keycloak_groups)
VALUES ($1, $2, $3, '{}', false, '{}')`, id, name, DefaultUserID); err != nil {
			return fmt.Errorf("insert project: %w", err)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO centry.project_quota (
    project_id, data_retention_limit, test_duration_limit, cpu_limit,
    memory_limit, vcu_hard_limit, vcu_soft_limit, vcu_limit_total_block,
    storage_hard_limit, storage_soft_limit, storage_limit_total_block
) VALUES ($1, 1000000000, -1, -1, -1, 5000, 4700, false, 10, 9, false)`, id); err != nil {
			return fmt.Errorf("insert project quota: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO centry.statistic (project_id, start_time) VALUES ($1, (now() AT TIME ZONE 'utc'))`, id); err != nil {
			return fmt.Errorf("insert project statistic: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('dbtest.src', $1, true), set_config('dbtest.dst', $2, true)`, source, target); err != nil {
			return fmt.Errorf("name the tenant schemas: %w", err)
		}
		if _, err := tx.Exec(ctx, tenantSchemaSQL); err != nil {
			return fmt.Errorf("create tenant schema %s: %w", target, err)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.schema_migrations (target_kind, target_id, version, name, checksum, applied_at)
SELECT target_kind, $2, version, name, checksum, applied_at
  FROM elitea_runtime.schema_migrations
 WHERE target_kind = 'tenant' AND target_id = $1`, DefaultProject.String(), id.String()); err != nil {
			return fmt.Errorf("copy the tenant migration ledger: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE centry.project SET create_success = true WHERE id = $1`, id); err != nil {
			return fmt.Errorf("finish the project: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("dbtest: create project %s: %v", id, err)
	}
	return id
}

// tenantSchemaSQL copies the tenant schema named by the setting dbtest.src to a
// new schema named by dbtest.dst, empty: tables with their defaults, keys,
// checks, indexes, foreign keys, sequences, functions and triggers, with the
// names of the objects kept. The source schema name inside a function body
// becomes the new one, as the conversion does when it renames a schema.
const tenantSchemaSQL = `DO $clone$
DECLARE
    src text := current_setting('dbtest.src');
    dst text := current_setting('dbtest.dst');
    r record;
BEGIN
    PERFORM set_config('search_path', 'pg_catalog', true);
    PERFORM set_config('check_function_bodies', 'off', true);
    EXECUTE format('CREATE SCHEMA %I', dst);
    FOR r IN SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
              WHERE n.nspname = src AND c.relkind = 'r' ORDER BY c.relname LOOP
        EXECUTE format('CREATE TABLE %I.%I (LIKE %I.%I INCLUDING DEFAULTS INCLUDING GENERATED INCLUDING IDENTITY INCLUDING COMMENTS INCLUDING STORAGE INCLUDING COMPRESSION)', dst, r.relname, src, r.relname);
    END LOOP;
    -- LIKE keeps a serial default pointing at the sequence of the source.
    FOR r IN SELECT c.relname AS tbl, a.attname AS col, q.seqtypid::regtype AS seqtype
               FROM pg_attrdef d
               JOIN pg_class c ON c.oid = d.adrelid JOIN pg_namespace n ON n.oid = c.relnamespace
               JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
               JOIN pg_depend dep ON dep.classid = 'pg_attrdef'::regclass AND dep.objid = d.oid AND dep.refclassid = 'pg_class'::regclass AND dep.deptype = 'n'
               JOIN pg_sequence q ON q.seqrelid = dep.refobjid
              WHERE n.nspname = dst ORDER BY 1, 2 LOOP
        EXECUTE format('CREATE SEQUENCE %I.%I AS %s OWNED BY %I.%I.%I', dst, r.tbl || '_' || r.col || '_seq', r.seqtype, dst, r.tbl, r.col);
        EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN %I SET DEFAULT nextval(%L)', dst, r.tbl, r.col, format('%I.%I', dst, r.tbl || '_' || r.col || '_seq'));
    END LOOP;
    -- Keys and checks first, then the foreign keys that may point at them, then the
    -- other indexes. Names are kept: a constraint name is part of the catalog.
    FOR r IN SELECT c.relname AS tbl, k.conname, pg_get_constraintdef(k.oid) AS def
               FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
              WHERE n.nspname = src AND k.contype IN ('p', 'u', 'x', 'c', 'f')
              ORDER BY CASE k.contype WHEN 'f' THEN 1 ELSE 0 END, c.relname, k.conname LOOP
        EXECUTE format('ALTER TABLE %I.%I ADD CONSTRAINT %I %s', dst, r.tbl, r.conname, replace(r.def, quote_ident(src) || '.', quote_ident(dst) || '.'));
    END LOOP;
    FOR r IN SELECT pg_get_indexdef(i.indexrelid) AS def
               FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace
              WHERE n.nspname = src AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid)
              ORDER BY 1 LOOP
        EXECUTE replace(r.def, quote_ident(src) || '.', quote_ident(dst) || '.');
    END LOOP;
    FOR r IN SELECT p.oid FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
              WHERE n.nspname = src AND p.prokind = 'f'
                AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
              ORDER BY p.proname, p.oid LOOP
        EXECUTE replace(pg_get_functiondef(r.oid), src, dst);
    END LOOP;
    FOR r IN SELECT t.oid, t.tgname, c.relname AS tbl FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace
              WHERE n.nspname = src AND NOT t.tgisinternal ORDER BY c.relname, t.tgname LOOP
        -- A trigger that an event trigger of the database (the naive clock probe) put
        -- on the new table is there already.
        IF NOT EXISTS (SELECT 1 FROM pg_trigger x WHERE x.tgrelid = to_regclass(format('%I.%I', dst, r.tbl)) AND x.tgname = r.tgname) THEN
            EXECUTE replace(pg_get_triggerdef(r.oid), src, dst);
        END IF;
    END LOOP;
END
$clone$;
`

package dbtest

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CreateOwnedBy creates databaseName as a copy of the converted template and
// hands everything in it to ownerRole: the database, its schemas, tables, views,
// sequences, functions and types. The tests of the database roles need that:
// they prove what the app role may do on objects that another role owns, as a
// deployment has them after elitea-migrate ran as the owner role.
//
// A copy of the template is owned by the role that built it, which is the
// bootstrap superuser of the server, and REASSIGN OWNED refuses that role. So the
// objects are handed over one by one, except the ones that belong to an
// extension, to a column (a serial's sequence) or to an identity.
//
// ownerRole must exist. The copy has the schema, the data and the GUID of the
// default project (DefaultProject) of New.
func CreateOwnedBy(ctx context.Context, admin *pgxpool.Pool, databaseName, ownerRole string) error {
	template, err := convertedTemplateName(ctx, admin)
	if err != nil {
		return err
	}
	if err := CreateFromTemplate(ctx, admin, template, databaseName); err != nil {
		return err
	}
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	quotedRole := pgx.Identifier{ownerRole}.Sanitize()
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+quotedDatabase+" OWNER TO "+quotedRole); err != nil {
		return fmt.Errorf("dbtest: give the database to %s: %w", ownerRole, err)
	}
	config := admin.Config().Copy()
	config.ConnConfig.Database = databaseName
	config.MinConns, config.MaxConns = 0, 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("dbtest: open %s: %w", databaseName, err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, strings.Replace(handOverSQL, "__OWNER__", "'"+strings.ReplaceAll(ownerRole, "'", "''")+"'", 1)); err != nil {
		return fmt.Errorf("dbtest: give the objects of %s to %s: %w", databaseName, ownerRole, err)
	}
	return nil
}

// handOverSQL changes the owner of every object that the current user owns
// outside the system schemas. __OWNER__ is the new owner, as a text literal (a DO
// block takes no parameters).
const handOverSQL = `
DO $handover$
DECLARE
  new_owner text := __OWNER__;
  old_owner oid := (SELECT oid FROM pg_roles WHERE rolname = current_user);
  r record;
BEGIN
  FOR r IN SELECT nspname FROM pg_namespace
            WHERE nspowner = old_owner AND nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'
  LOOP
    EXECUTE format('ALTER SCHEMA %I OWNER TO %I', r.nspname, new_owner);
  END LOOP;

  FOR r IN SELECT c.oid, n.nspname, c.relname, c.relkind
             FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE c.relowner = old_owner
              AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
              AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
              AND NOT EXISTS (SELECT 1 FROM pg_depend d
                               WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
                                 AND d.deptype IN ('e', 'a', 'i'))
  LOOP
    EXECUTE format('ALTER %s %I.%I OWNER TO %I',
      CASE r.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'S' THEN 'SEQUENCE'
                     WHEN 'f' THEN 'FOREIGN TABLE' ELSE 'TABLE' END,
      r.nspname, r.relname, new_owner);
  END LOOP;

  FOR r IN SELECT p.oid, p.prokind
             FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
            WHERE p.proowner = old_owner
              AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
              AND NOT EXISTS (SELECT 1 FROM pg_depend d
                               WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
  LOOP
    EXECUTE format('ALTER %s %s OWNER TO %I',
      CASE r.prokind WHEN 'p' THEN 'PROCEDURE' WHEN 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END,
      r.oid::regprocedure, new_owner);
  END LOOP;

  FOR r IN SELECT t.oid, n.nspname, t.typname, t.typtype
             FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
            WHERE t.typowner = old_owner
              AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
              AND t.typtype IN ('e', 'd', 'r', 'm')
              AND t.typcategory <> 'A'
              AND NOT EXISTS (SELECT 1 FROM pg_depend d
                               WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
  LOOP
    EXECUTE format('ALTER %s %I.%I OWNER TO %I',
      CASE r.typtype WHEN 'd' THEN 'DOMAIN' ELSE 'TYPE' END, r.nspname, r.typname, new_owner);
  END LOOP;
END
$handover$`

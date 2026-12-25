-- The head of every SQL block that a seed runs on a converted (GUID) database
-- (ADR-0068). The shell puts it in front of the block: `cat e2e-seed-prelude.sql block.sql | psql`.
--
--   pg_temp.e2e_guid(n)   the GUID of seeded object number n; the same formula as
--                         testGuid in test-guids.mjs and test_guid in test-guids.sh
--   :'default_project'    the id of the project that the installation created
--                         (a fresh install gives it a random GUID); NULL-safe use:
--                         `:'default_project'::uuid`
--
--   pg_temp.e2e_personal_project(u)   the GUID of the personal project that a seed
--                         makes for the user with GUID u; the same formula as
--                         personalProjectGuid in test-guids.mjs and
--                         test_personal_project in test-guids.sh
--   :'first_user'         the id of the account that the installation created
--
-- The block names its objects by number (99, 90001): it is the id the object had in
-- the seed before the conversion to GUIDs, and the number that the tests and the
-- compose files use for it.
CREATE OR REPLACE FUNCTION pg_temp.e2e_guid(n bigint) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT AS
$$ SELECT ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid $$;

CREATE OR REPLACE FUNCTION pg_temp.e2e_personal_project(u uuid) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT AS
$$ SELECT ('90100000' || substr(u::text, 9))::uuid $$;

-- the project number 1 of the installation, as the upgrade recorded it (a name is no key)
SELECT guid AS default_project
FROM elitea_audit.guid_number_map
WHERE kind = 'project' AND old_number = 1
LIMIT 1
\gset

-- the account number 1 of the installation, found in the same way
SELECT guid AS first_user
FROM elitea_audit.guid_number_map
WHERE kind = 'user' AND old_number = 1
LIMIT 1
\gset

-- the tenant schema of that project: p_ and the 32 digits of its GUID
SELECT 'p_' || replace(:'default_project', '-', '') AS default_schema
\gset

-- the tenant schema of a seeded project, for the places that cannot read a psql
-- variable (the body of a DO block): pg_temp.e2e_schema(90200)
CREATE OR REPLACE FUNCTION pg_temp.e2e_schema(n bigint) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT AS
$$ SELECT 'p_' || replace(pg_temp.e2e_guid(n)::text, '-', '') $$;

-- and as psql variables, for the statements that name the schema (`:"schema_90200".elitea_tools`)
SELECT pg_temp.e2e_schema(99)    AS schema_99,
       pg_temp.e2e_schema(90200) AS schema_90200,
       pg_temp.e2e_schema(90300) AS schema_90300,
       pg_temp.e2e_schema(90500) AS schema_90500
\gset

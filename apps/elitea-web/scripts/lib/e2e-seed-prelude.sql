-- The head of every SQL block that a seed runs on a converted (GUID) database
-- (ADR-0068). The shell puts it in front of the block: `cat e2e-seed-prelude.sql block.sql | psql`.
--
--   pg_temp.e2e_guid(n)   the GUID of seeded object number n; the same formula as
--                         testGuid in test-guids.mjs and test_guid in test-guids.sh
--   :'default_project'    the id of the project that the installation created
--                         (a fresh install gives it a random GUID); NULL-safe use:
--                         `:'default_project'::uuid`
--
-- The block names its projects by number (99, 90001, 90100 + a user id): it is the
-- id the project had in the seed before the conversion to GUIDs, and the number that
-- the tests and the compose files use for it.
CREATE OR REPLACE FUNCTION pg_temp.e2e_guid(n bigint) RETURNS uuid
    LANGUAGE sql IMMUTABLE STRICT AS
$$ SELECT ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid $$;

SELECT id AS default_project
FROM centry.project
WHERE name = 'Default Project'
ORDER BY create_success DESC, id
LIMIT 1
\gset

-- the tenant schema of that project: p_ and the 32 digits of its GUID
SELECT 'p_' || replace(:'default_project', '-', '') AS default_schema
\gset

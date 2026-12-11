-- The database app role of the E2E stack (issue 3488), created on the first
-- start of its postgres: the compose service mounts this file into
-- /docker-entrypoint-initdb.d, and deploy/native/e2e-standalone.mjs runs it in
-- the postgres setup.
--
-- `elitea` (POSTGRES_USER) is the OWNER: elitea-migrate, the seed and
-- elitea-main's tenant provisioning pool (DATABASE_OWNER_URL). `elitea_app`
-- is the APP role elitea-main serves as: DML only, granted by elitea-migrate
-- (shared 0374 and 0381) when ELITEA_APP_ROLE is set. This is the layout a
-- production install runs (docs: deployment, database roles). The
-- credentials are development values, like the rest of this stack.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'elitea_app') THEN
        CREATE ROLE elitea_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD 'elitea_app';
    END IF;
END
$$;
GRANT CONNECT ON DATABASE elitea TO elitea_app;

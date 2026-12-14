-- The database app role of the E2E stack (issue 3488), created on the first
-- start of its postgres: the compose service mounts this file into
-- /docker-entrypoint-initdb.d, and deploy/native/e2e-standalone.mjs runs it in
-- the postgres setup. The full standalone stack's db-init runs it too.
--
-- `elitea` (POSTGRES_USER) is the OWNER: elitea-migrate, the seed and
-- elitea-main's owner pool (DATABASE_OWNER_URL). `elitea_app` is the APP
-- role elitea-main serves as: DML only, granted by elitea-migrate (shared
-- 0374 and 0381) when ELITEA_APP_ROLE is set. `elitea_scheduler` is
-- elitea-scheduler's role (issue 3579): the app role's rights and, alone, the
-- audit retention sweep, granted by elitea-migrate (shared 0389) when
-- ELITEA_SCHEDULER_ROLE is set; the E2E stack runs no scheduler and does not
-- set it. This is the layout a production install runs (docs: deployment,
-- database roles). The credentials are development values, like the rest of
-- this stack.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'elitea_app') THEN
        CREATE ROLE elitea_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD 'elitea_app';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'elitea_scheduler') THEN
        CREATE ROLE elitea_scheduler LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD 'elitea_scheduler';
    END IF;
END
$$;
GRANT CONNECT ON DATABASE elitea TO elitea_app;
GRANT CONNECT ON DATABASE elitea TO elitea_scheduler;

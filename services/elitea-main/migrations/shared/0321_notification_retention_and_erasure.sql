-- 0321_notification_retention_and_erasure.sql — seen notifications expire
-- by age, and a deleted person's notifications go with the account
-- (ADR-0058 decision 7 "centry.notifications", story E11.5b, issue 2712).
--
-- Before this file centry.notifications rows left only when their user
-- deleted them: nothing removed an old row, and once the account was gone
-- nothing could. Three paths now delete or rewrite rows, and each one skips
-- a row an active legal hold covers, as the approval ledger's paths do
-- (0315, owner decision 2026-12-06):
--
--   1. The account delete (internal/api/v2/admin users.go), in its own
--      transaction: the deleted people's notifications, seen or not; and
--      in every other person's notifications, meta.sender_user_id and
--      meta.sender when they name a deleted person (chat mentions).
--   2. elitea-scheduler's notification retention routine
--      (internal/syncretention, NOTIFICATION_RETENTION_DAYS): seen
--      notifications older than the window. Unseen ones are kept.
--   3. The same routine finishes what a hold deferred: once no hold covers
--      them, it deletes the notifications of people whose account is gone
--      and removes a gone person from other people's mention meta.
--
-- Every delete fires 0144's AFTER DELETE trigger, so the clients learn of
-- it through the sync tombstones.
--
-- centry.notification_held(project, user): true when an active `project`
-- hold names the row's project or an active `user` hold names its person.
-- A platform row (project NULL, 0316) is held by a user hold only. An
-- `agent` hold does not apply: a notification names no agent. A database
-- without legal_holds holds nothing.
--
-- centry.notification_user_held(user): true when an active `user` hold
-- names the person. A user hold on a deleted sender defers the removal of
-- that sender from other people's notifications, as it defers the approval
-- ledger's erasure (0315): the hold is on the person.
--
-- Two partial indexes keep the sweeps off a full scan: seen rows by age,
-- and rows whose meta names a sender.
--
-- Rolling upgrade: a release that does not know these functions never
-- calls them; the new scheduler checks that they exist and skips its pass
-- until this file has run. Building the indexes takes a SHARE lock on
-- centry.notifications (writes wait) for as long as the build; the upgrade
-- note says so.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS centry;

CREATE OR REPLACE FUNCTION centry.notification_user_held(p_user bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF p_user IS NULL OR to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh
                    WHERE lh.released_at IS NULL AND lh.scope = 'user' AND lh.user_id = p_user);
END
$fn$;

CREATE OR REPLACE FUNCTION centry.notification_held(p_project bigint, p_user bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds lh
         WHERE lh.released_at IS NULL
           AND (   (lh.scope = 'project' AND p_project IS NOT NULL AND lh.project_id = p_project)
                OR (lh.scope = 'user' AND p_user IS NOT NULL AND lh.user_id = p_user)));
END
$fn$;

DO $$
BEGIN
    IF to_regclass('centry.notifications') IS NULL THEN
        RAISE NOTICE 'centry.notifications is absent; notification retention indexes skipped';
        RETURN;
    END IF;
    CREATE INDEX IF NOT EXISTS notifications_seen_created_idx
        ON centry.notifications (created_at, id) WHERE is_seen;
    CREATE INDEX IF NOT EXISTS notifications_sender_idx
        ON centry.notifications ((meta->>'sender_user_id')) WHERE meta ? 'sender_user_id';
END
$$;

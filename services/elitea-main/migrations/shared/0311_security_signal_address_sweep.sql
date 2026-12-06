-- 0311_security_signal_address_sweep.sql — the index of the security signal
-- address sweeper (ADR-0058 decision 7, story E7.4, issue 2432).
--
-- The clear client key of an access.* signal (the side column client_key of
-- 0294, outside the chained form) is truncated by elitea-main after the
-- longest rule window: an address to its /24 (IPv4) or /48 (IPv6), a /64 to
-- its /48 (internal/securitysignal/address_sweep.go). A key that is already
-- in that form is never selected again, so the sweep is idempotent and
-- never reads the whole ledger: it reads this partial index, which holds
-- only the rows still in clear, by recorded_at, with the partition and the
-- epoch the legal hold test needs. Rows of an epoch a legal hold pins stay
-- in the index until the hold is released.
--
-- The predicate is the sweeper's, character for character
-- (addressPendingPredicate), so the planner can use the index.
--
-- No table, no column, no permission, no trigger change: the append-only
-- trigger of 0294 already admits an UPDATE of client_key only and refuses
-- one of any chained column. A corpus without the ledger (0294) skips the
-- index. Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.
-- Plain, not CONCURRENTLY: the runner applies the file in a transaction.
-- The build reads the ledger and holds back signal inserts meanwhile (the
-- request-path buffers absorb a short stall; a long one drops signals and
-- counts them). The ledger is young, so the build is short; an operator with
-- a very large ledger can create the index CONCURRENTLY under the same name,
-- with this predicate, before the upgrade (the upgrade note
-- docs/upgrading/2026-12-05-2432-address-truncation.md has the statement),
-- and this file then finds it.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RAISE NOTICE '0311: security_signals absent, no address sweep index to add';
        RETURN;
    END IF;

    CREATE INDEX IF NOT EXISTS security_signals_address_pending
        ON elitea_runtime.security_signals (recorded_at) INCLUDE (partition, epoch)
        WHERE client_key IS NOT NULL
          AND client_key !~ '^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.0/24|(([1-9a-f][0-9a-f]{0,3}|0)(:([1-9a-f][0-9a-f]{0,3}|0)){0,2})?::/48)$';
END
$$;

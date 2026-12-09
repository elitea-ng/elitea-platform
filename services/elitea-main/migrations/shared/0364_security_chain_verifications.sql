-- 0364_security_chain_verifications.sql — when each tamper-evident chain
-- partition was last verified in full by the scheduled chain verifier
-- (ADR-0058 decision 6, story E3.12, issue 2386).
--
--   elitea_runtime.security_chain_verifications
--       One row per chain (signal_ledger, security_audit or audit_trail) and
--       partition: verified_at (naive UTC) is the start of the pass that
--       last completed a full check of the partition (internal/securitysignal,
--       chain_verifier_state.go). A partition is due for a full check from
--       the start of its slice hour (the UTC hour its name hashes to) until
--       a full check of it completes, so an hour missed to maintenance, an
--       error or a longer schedule is made up by the next pass. A partition
--       seen for the first time is seeded: outside its slice hour at the
--       start of that hour, so the first pass after the upgrade does not
--       verify everything in full at once; in its slice hour just before
--       it, so it stays due until a full check completes. No column holds
--       a user id or row content.
--
-- Without this table the verifier keeps the stateless rule. No permission,
-- no grant. Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_chain_verifications (
    chain          text      NOT NULL CHECK (chain IN ('signal_ledger', 'security_audit', 'audit_trail')),
    partition_key  text      NOT NULL CHECK (partition_key <> ''),
    verified_at    timestamp NOT NULL,
    PRIMARY KEY (chain, partition_key)
);

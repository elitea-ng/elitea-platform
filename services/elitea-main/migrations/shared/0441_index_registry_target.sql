-- 0441_index_registry_target.sql — the target of an index run is stored with
-- the index (ADR-0044 amendment 2, A2.2 rule 5; issue 4593).
--
-- WHY. An index run is unattended and no model chooses its target at run time.
-- Its repository or project comes from the settings of the toolkit when the
-- run starts. If the owner later changes that default, a scheduled run would
-- quietly read another repository into the same index. So the registry row
-- keeps the target and the branch the last run read, and a scheduled run reads
-- that target again. If the toolkit's allowed list no longer holds it, the run
-- fails with `target_not_allowed` before it starts.
--
-- target is the repository or project in the form of the list of allowed
-- targets (`owner/name`, `project/repository`, a project name, a qTest project
-- number as text). They are names and numbers of the provider, not ids of this
-- platform: the GUID switch leaves them as they are, so they are not in
-- id_columns.json. A NULL means that no run has stored one: an index of a family
-- with no targets, or one written before this file. The next run stores it.
--
-- Nothing is migrated and no permission is added. Idempotent. No BEGIN/COMMIT:
-- the ledgered runner wraps the file.

ALTER TABLE elitea_runtime.index_registry
    ADD COLUMN IF NOT EXISTS target text
        CHECK (target IS NULL OR (target <> '' AND octet_length(target) <= 512)),
    ADD COLUMN IF NOT EXISTS target_branch text
        CHECK (target_branch IS NULL OR (target_branch <> '' AND octet_length(target_branch) <= 512));

COMMENT ON COLUMN elitea_runtime.index_registry.target IS
    'The repository or project the last run read, in the form of the toolkit''s allowed-targets list (ADR-0044 amendment 2). A scheduled run reads it again; it fails with target_not_allowed when the list no longer holds it.';
COMMENT ON COLUMN elitea_runtime.index_registry.target_branch IS
    'The branch the last run read, for a code family; NULL for a family with no branch.';

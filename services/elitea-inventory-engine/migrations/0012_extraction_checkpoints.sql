-- Per-file extraction checkpoints (#3907).
--
-- A run commits its graph in one transaction at the end, so a run that is
-- stopped, killed or fails keeps the previous graph readable, but it used to
-- lose every model answer it had paid for. These tables keep each file's
-- model results as soon as they exist, so the next run of the source calls
-- the model only for the files that were not finished.
--
--   extraction_checkpoints  one row per file of a source, for one file
--                           version, one extraction model and one prompt
--                           version. `extraction` is the file's entities and
--                           facts (NULL until its extraction finished; a file
--                           whose extraction had failed chunks never gets
--                           one). `relations` is the model's raw answer to
--                           the relation prompt whose SHA-256 is
--                           `relations_prompt`; it is resolved against the
--                           graph again when reused. Each part has its own
--                           write time.
--   extraction_rebuilds     one row per source whose `full_rebuild` has not
--                           completed yet: when its first attempt began. A
--                           rebuild reuses only checkpoints written since.
--
-- The rows are never read as graph. A completed run deletes its source's
-- rows in the commit's transaction; removing the source or deleting the
-- graph deletes them too. Rows older than the retention (14 days, in the
-- engine) are deleted when a run starts. Neither table references
-- inventory_graph.graphs: a first ingestion has no graph yet.
--
-- 0001 to 0010 are applied and checksummed; they are not edited.

CREATE TABLE IF NOT EXISTS inventory_graph.extraction_checkpoints (
    project_id           bigint      NOT NULL,
    application_id       bigint      NOT NULL,
    source_name          text        NOT NULL,
    document_key         text        NOT NULL,
    version              text        NOT NULL,
    model_key            text        NOT NULL,
    prompt_version       text        NOT NULL,
    extraction           jsonb,
    extraction_at        timestamptz,
    relations_prompt     text,
    relations            jsonb,
    relations_at         timestamptz,
    written_at           timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id, application_id, source_name, document_key, version,
                 model_key, prompt_version)
);

CREATE INDEX IF NOT EXISTS idx_extraction_checkpoints_written
    ON inventory_graph.extraction_checkpoints (written_at);

CREATE TABLE IF NOT EXISTS inventory_graph.extraction_rebuilds (
    project_id      bigint      NOT NULL,
    application_id  bigint      NOT NULL,
    source_name     text        NOT NULL,
    started_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id, application_id, source_name)
);

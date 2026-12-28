-- REWRITTEN (ADR-0068, GUIDs). The released text of this file has the
-- checksum 31388b25309c56d2b0b102f35735e4154b37f498fd4fc75917859713681a6801;
-- the engine's migration runner accepts it for a database that applied it
-- (`storage::migrate::REWRITTEN`). The released text gave `project_id` the
-- number type. A database that comes from a release without this table gets
-- its GUIDs in the upgrade BEFORE this file runs, so `wikis.project_id` is a
-- uuid by then, and a number cannot reference it. The column now takes the
-- type that `wikis.project_id` has. Where that is still a number, the table
-- is the same as before, and 0013 changes both.
--
-- What the section index last read of each wiki page (#4013).
--
-- Migration 0011 indexes a wiki's page sections when a generation
-- publishes. Two things change a page after that without a generation: a
-- reader edits it (the page is rewritten in the artifact bucket), and a
-- wiki generated before 0011 has pages but no sections at all. Neither
-- reaches the engine: the bucket is the platform's, and only the host can
-- read it, inside an invocation.
--
-- So the host compares, on each question about a wiki: it lists the newest
-- version's pages and sends each page's fingerprint (the bucket's
-- modification time and size). A page whose fingerprint is not the one
-- recorded here is read and re-indexed, in one transaction under the
-- wiki's publish lock (the lock a publish and a deletion take), and its
-- old section vectors are dropped; a page whose sections did not change
-- only has its fingerprint recorded. A wiki with no sections yet is the
-- same case for every page: the backfill. Running it twice changes
-- nothing the second time.
--
-- A publish and a wiki deletion remove a wiki's rows here with its
-- sections (and the cascade from `wikis` does too).
--
-- 0001 to 0011 are applied and checksummed; they are not edited.

DO $$
BEGIN
    EXECUTE format($ddl$
CREATE TABLE IF NOT EXISTS wiki_section_pages (
    project_id      %s     NOT NULL,
    wiki_id         TEXT        NOT NULL,
    page_key        TEXT        NOT NULL,
    wiki_version_id TEXT        NOT NULL DEFAULT '',
    fingerprint     TEXT        NOT NULL,
    synced_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, wiki_id, page_key),
    FOREIGN KEY (project_id, wiki_id)
        REFERENCES wikis (project_id, wiki_id) ON DELETE CASCADE
)
$ddl$, (
        SELECT format_type(atttypid, atttypmod)
        FROM pg_attribute
        WHERE attrelid = 'wikis'::regclass AND attname = 'project_id'
    ));
END
$$;

-- REWRITTEN (ADR-0068, GUIDs). The released text of this file has the
-- checksum da81f71a41622d48af32cfdf99e1a01e055ba6d070bf3863d0133358589a66eb;
-- the engine's migration runner accepts it for a database that applied it
-- (`storage::migrate::REWRITTEN`). The released text gave `project_id` the
-- number type. A database that comes from a release without this table gets
-- its GUIDs in the upgrade BEFORE this file runs, so `wikis.project_id` is a
-- uuid by then, and a number cannot reference it. The column now takes the
-- type that `wikis.project_id` has. Where that is still a number, the table
-- is the same as before, and 0013 changes both.
--
-- Wiki page sections: the index the grounded ask searches (#3991).
--
-- Before this table the index held the code graph only, and "ask about
-- this wiki" never read the wiki. A generation now splits every page it
-- publishes into heading sections (H1-H3; fenced code never splits) and
-- stages them with its graph; the publish replaces a wiki's sections
-- together with its nodes, in the same transaction, so a reader sees the
-- sections of the index it reads and never a mix. Only the newest version
-- of a wiki is indexed: a publish replaces the rows, a wiki deletion
-- removes them (explicitly, and by the cascade from `wikis`).
--
--   wiki_sections                 the live rows, one project's wiki at a
--                                 time (scoped as migration 0005 scopes
--                                 the other tables).
--   deepwiki_build.wiki_sections  the rows a build staged; removed with
--                                 the build.
--
-- `section_id` is `page_key#slug` (`page_key` alone for the text before the
-- first heading): the body of the citation marker `<wiki_page: ...>` the
-- answers carry. `fts` folds every non-alphanumeric character to a space
-- before `to_tsvector`, the rule of `wiki_nodes.fts` (migration 0001); the
-- query side folds the same way.
--
-- The section vectors are in elitea-vector, in the wiki's namespace and
-- generation, with `chunk_type` `wiki_section`; this database holds no
-- vector.
--
-- 0001 to 0010 are applied and checksummed; they are not edited.

DO $$
BEGIN
    EXECUTE format($ddl$
CREATE TABLE IF NOT EXISTS wiki_sections (
    project_id      %s  NOT NULL,
    wiki_id         TEXT     NOT NULL,
    section_id      TEXT     NOT NULL,
    wiki_version_id TEXT     NOT NULL DEFAULT '',
    page_key        TEXT     NOT NULL,
    page_title      TEXT     NOT NULL DEFAULT '',
    ordinal         INTEGER  NOT NULL,
    slug            TEXT     NOT NULL DEFAULT '',
    heading         TEXT     NOT NULL DEFAULT '',
    heading_path    TEXT[]   NOT NULL DEFAULT '{}',
    level           SMALLINT NOT NULL DEFAULT 0,
    markdown        TEXT     NOT NULL DEFAULT '',
    fts             TSVECTOR GENERATED ALWAYS AS (
        to_tsvector(
            'deepwiki_porter',
            regexp_replace(
                page_title || ' ' || heading || ' ' || markdown,
                '[^[:alnum:]]+', ' ', 'g'
            )
        )
    ) STORED,
    PRIMARY KEY (project_id, wiki_id, section_id),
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

CREATE INDEX IF NOT EXISTS idx_wiki_sections_fts ON wiki_sections USING GIN (fts);
CREATE INDEX IF NOT EXISTS idx_wiki_sections_page
    ON wiki_sections (project_id, wiki_id, page_key, ordinal);

CREATE UNLOGGED TABLE IF NOT EXISTS deepwiki_build.wiki_sections (
    build_id        TEXT     NOT NULL
        REFERENCES deepwiki_build.builds (build_id) ON DELETE CASCADE,
    section_id      TEXT     NOT NULL,
    wiki_version_id TEXT     NOT NULL DEFAULT '',
    page_key        TEXT     NOT NULL,
    page_title      TEXT     NOT NULL DEFAULT '',
    ordinal         INTEGER  NOT NULL,
    slug            TEXT     NOT NULL DEFAULT '',
    heading         TEXT     NOT NULL DEFAULT '',
    heading_path    TEXT[]   NOT NULL DEFAULT '{}',
    level           SMALLINT NOT NULL DEFAULT 0,
    markdown        TEXT     NOT NULL DEFAULT '',
    PRIMARY KEY (build_id, section_id)
);

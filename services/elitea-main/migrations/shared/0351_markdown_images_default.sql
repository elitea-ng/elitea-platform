-- 0351: the image host list of a new install (ADR-0058 section 3, story
-- E3.13, issue 2658).
--
-- `markdown_images` in centry.platform_config says which hosts a client may
-- load a markdown image from (platformconfig.SectionMarkdownImages). Main's
-- default, for a deployment with no row, is `open`: images load from any
-- host, the behaviour before the setting existed. A FRESH install starts
-- closed instead: `mode` `allowlist` with an empty `hosts` list, so a client
-- loads images only from the deployment's own origin and the artifact hosts
-- the server adds.
--
-- The condition is the load-bearing line, the one shared 0318 uses: the rows
-- are written only when elitea_runtime.is_fresh_install() holds (every
-- account is the untouched bootstrap seed, or there is none; shared 0305) AND
-- the section has no row yet. Without the function (a database built
-- without 0305) nothing is written: never guess a fresh install. An upgrade
-- has real users, a backup restored into a new database has users, and
-- neither gets the control switched on. The ledgered runner applies this
-- file once, so an administrator who later saves `open` keeps it.
--
-- The values pass the write check (platformconfig.ValidateMarkdownImageValues).
-- ON CONFLICT DO NOTHING keeps any value already stored. updated_at is the
-- UTC wall clock, like every naive column of this schema. No permission: the
-- section is saved with platform.config.manage, which exists.
--
-- GUARD. The shared corpus also runs on databases without
-- centry.platform_config; there the file returns. No BEGIN/COMMIT: the
-- ledgered runner executes each file inside one transaction with its ledger
-- row.
DO $$
BEGIN
    IF to_regclass('centry.platform_config') IS NULL THEN
        RETURN;
    END IF;
    IF to_regprocedure('elitea_runtime.is_fresh_install()') IS NULL THEN
        RETURN;
    END IF;
    IF NOT elitea_runtime.is_fresh_install() THEN
        RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM centry.platform_config WHERE section = 'markdown_images') THEN
        RETURN;
    END IF;
    INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
    VALUES
        ('markdown_images', 'mode', '"allowlist"'::jsonb, now() AT TIME ZONE 'UTC', 'migration 0351'),
        ('markdown_images', 'hosts', '[]'::jsonb, now() AT TIME ZONE 'UTC', 'migration 0351')
    ON CONFLICT (section, key) DO NOTHING;
END
$$;

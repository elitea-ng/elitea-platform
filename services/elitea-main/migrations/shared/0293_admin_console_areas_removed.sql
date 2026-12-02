-- 0293_admin_console_areas_removed.sql — the console's six-area navigation
-- switch is gone (ADR-0059 decision 6, story R4.9, issue 2623).
--
-- Shared 0273 wrote `admin_console.admin_console_areas` off on an upgraded
-- database so that the old two-group navigation stayed for one release. That
-- release has shipped (v7.10.0), and R4.9 removes the switch, the old
-- navigation and the Features section that edited it: the six areas are the
-- only navigation. Nothing reads the row any more, so this file deletes it,
-- whether 0273 or an operator wrote it, rather than leave a setting that no
-- page shows and no code honours.
--
-- Applied migrations are immutable: 0273 stays as it was, and this file
-- undoes what it wrote. Deleting nothing is not an error, so applying it
-- twice, or on a new install that never held the row, changes nothing.
--
-- GUARD. The shared corpus also runs on databases without
-- centry.platform_config; there the file raises a notice and returns. No
-- BEGIN/COMMIT: the ledgered runner executes each file inside one transaction
-- with its ledger row (migrate/runner.go apply).

DO $$
BEGIN
    IF to_regclass('centry.platform_config') IS NULL THEN
        RAISE NOTICE '0293: centry.platform_config absent, no console switch to remove';
        RETURN;
    END IF;

    DELETE FROM centry.platform_config
    WHERE section = 'admin_console' AND key = 'admin_console_areas';
END
$$;

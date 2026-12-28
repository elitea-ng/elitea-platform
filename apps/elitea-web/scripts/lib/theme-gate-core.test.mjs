import { describe, expect, it } from 'vitest';

import {
  checkExternalOrigins,
  checkFontFamilyLiterals,
  checkForkedAssets,
  checkModeBranches,
  checkMuiSelectors,
  checkPrimaryAsText,
  checkSubAppStrings,
  checkThemePalette,
} from './theme-gate-core.mjs';

const file = (path, text) => ({ path, text });

describe('check 9 — fontFamily literals (ADR-0024 WP3)', () => {
  it('flags a string literal fontFamily in ts/tsx outside shared/brand', () => {
    const hits = checkFontFamilyLiterals([
      file('src/widgets/x/A.tsx', "  fontFamily: 'Montserrat, sans-serif',"),
      file('src/features/y/b.ts', '  fontFamily: "Georgia",'),
      file('src/features/y/c.tsx', '  fontFamily: `Roboto Mono, monospace`,'),
      file('src/features/y/d.test.tsx', "  fontFamily: 'Georgia',"),
    ]);
    expect(hits).toHaveLength(4);
    expect(hits[0]).toMatchObject({ path: 'src/widgets/x/A.tsx', line: 1 });
  });

  it('passes generic families and keywords, theme-derived values, css files and shared/brand', () => {
    expect(
      checkFontFamilyLiterals([
        file('src/widgets/x/A.tsx', "  fontFamily: 'inherit',"),
        file('src/widgets/x/A2.tsx', "  sx={{ fontFamily: 'monospace' }}"),
        file('src/widgets/x/A3.tsx', '  fontFamily: "sans-serif",'),
        file('src/widgets/x/B.tsx', '  fontFamily: theme.typography.fontFamily,'),
        file('src/widgets/x/C.tsx', '  fontFamily: theme.vars.font.mono,'),
        file('src/widgets/x/d.css', "  font-family: 'Montserrat';"),
        file('src/shared/brand/typography.ts', "  fontFamily: 'Montserrat, sans-serif',"),
      ]),
    ).toEqual([]);
  });

  it('passes the Branding editor, where a family is the operator’s data', () => {
    expect(
      checkFontFamilyLiterals([
        file('src/pages/admin/brandingValues.test.ts', "  fontFamily: 'Inter, sans-serif',"),
        file('src/pages/admin/BrandingStyleFields.tsx', "  const draft = { fontFamily: 'Inter, sans-serif' };"),
      ]),
    ).toEqual([]);
    // The exemption is the editor's path prefix, not the whole admin area.
    expect(checkFontFamilyLiterals([file('src/pages/admin/Users.tsx', "  fontFamily: 'Georgia',")])).toHaveLength(1);
  });

  it('does not flag a doc comment that mentions the pattern', () => {
    expect(
      checkFontFamilyLiterals([
        file('src/widgets/x/A.tsx', "/** used to carry fontFamily: 'Montserrat' */\nconst a = 1;"),
      ]),
    ).toEqual([]);
  });
});

describe('§4.6 check 2 — mode branches', () => {
  it('flags palette.mode === and isDarkMode ? in ts/tsx', () => {
    const hits = checkModeBranches([
      file('src/a.ts', "const x = theme.palette.mode === 'dark' ? 1 : 2;"),
      file('src/b.tsx', 'const y = isDarkMode ? a : b;'),
    ]);
    expect(hits).toHaveLength(2);
    expect(hits[0]).toMatchObject({ path: 'src/a.ts', line: 1 });
  });

  it('has no exemptions — shared/brand is flagged too', () => {
    expect(
      checkModeBranches([file('src/shared/brand/buildTheme.ts', "x.palette.mode === 'dark'")]),
    ).toHaveLength(1);
  });

  it('ignores non-ts files and clean code', () => {
    expect(
      checkModeBranches([
        file('src/a.css', 'palette.mode === dark'),
        file('src/b.ts', 'const scheme = readSchemeToken();'),
      ]),
    ).toEqual([]);
  });

  it('does not flag a doc comment that merely mentions the banned pattern', () => {
    // Real bug found post-hoc: several shared/ui components document, in a
    // JSDoc block, that they deliberately avoid `palette.mode === 'dark'` —
    // the naive line-by-line grep flagged its own explanatory prose.
    expect(
      checkModeBranches([
        file(
          'src/a.ts',
          [
            '/**',
            " * Banned outright: `palette.mode === 'dark' ? a : b` (elitea/no-mode-branch).",
            ' * Ported via theme.applyStyles instead.',
            ' */',
            'const x = 1;',
          ].join('\n'),
        ),
      ]),
    ).toEqual([]);
  });

  it('still flags real code on the line right after a clean block comment', () => {
    expect(
      checkModeBranches([
        file(
          'src/a.ts',
          ['/** a clean comment, no mention */', "const x = theme.palette.mode === 'dark';"].join('\n'),
        ),
      ]),
    ).toHaveLength(1);
  });
});

describe('§4.6 check 3 — theme.palette outside shared/brand', () => {
  it('flags theme.palette. in tsx outside shared/brand', () => {
    expect(checkThemePalette([file('src/features/x/ui/A.tsx', 'theme.palette.primary.main')])).toHaveLength(1);
  });

  it('exempts shared/brand and ignores .ts (the spec grep is tsx-only)', () => {
    expect(
      checkThemePalette([
        file('src/shared/brand/buildTheme.tsx', 'theme.palette.primary.main'),
        file('src/features/x/lib/a.ts', 'theme.palette.primary.main'),
      ]),
    ).toEqual([]);
  });

  it('exempts the Wave 2 prefixes, and only those', () => {
    expect(
      checkThemePalette([
        file('src/features/onboarding/ui/A.tsx', 'theme.palette.primary.main'),
        file('src/features/onboarding/ui/B.tsx', 'theme.palette.primary.main'),
      ]),
    ).toEqual([]);
    expect(
      checkThemePalette([file('src/features/onboarding-next/ui/A.tsx', 'theme.palette.primary.main')]),
    ).toHaveLength(1);
  });

  it('flags the units whose exemption was lifted once they had no findings', () => {
    const lifted = [
      'src/features/interactive-tours/ui/A.tsx',
      'src/pages/onboarding/A.tsx',
      'src/pages/mode-switch/A.tsx',
      'src/pages/help-center/ui/A.tsx',
      'src/entities/application/ui/A.tsx',
    ];
    expect(checkThemePalette(lifted.map((path) => file(path, 'theme.palette.primary.main')))).toHaveLength(5);
  });
});

describe('§4.6 check 4 — MUI internal selectors', () => {
  it('flags .Mui*-* and .css-hash selectors outside mui-overrides', () => {
    const hits = checkMuiSelectors([
      file('src/features/x/ui/A.tsx', "const s = { '& .MuiButton-root': {} };"),
      file('src/features/x/ui/B.tsx', "const s = { '& .css-tgsonj': {} };"),
    ]);
    expect(hits).toHaveLength(2);
  });

  it('exempts shared/brand/mui-overrides', () => {
    expect(
      checkMuiSelectors([
        file('src/shared/brand/mui-overrides/button.tsx', "'& .MuiButton-root'"),
        file('src/features/x/lib/a.ts', "'& .MuiButton-root'"), // tsx-only, like check 3
      ]),
    ).toEqual([]);
  });

  it('exempts the Wave 2 prefixes, and only those', () => {
    expect(
      checkMuiSelectors([
        file('src/features/chat-messages/ui/A.tsx', "'& .MuiButton-root'"),
        file('src/pages/onboarding/B.tsx', "'& .MuiButton-root'"),
      ]),
    ).toEqual([]);
    expect(
      checkMuiSelectors([file('src/features/chat-messages-next/ui/A.tsx', "'& .MuiButton-root'")]),
    ).toHaveLength(1);
  });

  it('flags the units whose exemption was lifted once they had no findings', () => {
    const lifted = [
      'src/features/interactive-tours/ui/A.tsx',
      'src/features/onboarding/ui/A.tsx',
      'src/pages/mode-switch/A.tsx',
      'src/pages/help-center/ui/A.tsx',
      'src/entities/application/ui/A.tsx',
    ];
    expect(checkMuiSelectors(lifted.map((path) => file(path, "'& .MuiButton-root'")))).toHaveLength(5);
  });

  it('does not flag a doc comment explaining why a MUI selector is avoided', () => {
    // Real bug found post-hoc: multiple shared/ui components document, in a
    // JSDoc block, exactly which `.Mui*-*` selector R-T6 bans and why they
    // don't use it — the naive grep flagged the explanation itself.
    expect(
      checkMuiSelectors([
        file(
          'src/features/x/ui/A.tsx',
          [
            '/**',
            " * R-T6 (`elitea/no-mui-internal-selector`) confines `.MuiSlider-*`",
            ' * overrides to shared/brand/mui-overrides/, so this uses the real prop.',
            ' */',
            'const x = 1;',
          ].join('\n'),
        ),
      ]),
    ).toEqual([]);
  });
});

describe('§4.6 check 5 — forked assets', () => {
  it('flags -light/-dark svg and png pairs', () => {
    const hits = checkForkedAssets([
      'src/shared/assets/svg/ai-magic-light.svg',
      'src/shared/assets/svg/ai-magic-dark.svg',
      'src/shared/assets/img/Credentials_Light.png',
      'src/shared/assets/svg/logo.svg',
    ]);
    // Credentials_Light.png does not match the §4.6 regex (case-sensitive,
    // dash-separated) — exactly the spec's check; R-T8 review catches renames.
    expect(hits.map((h) => h.path)).toEqual([
      'src/shared/assets/svg/ai-magic-light.svg',
      'src/shared/assets/svg/ai-magic-dark.svg',
    ]);
  });
});

describe('§4.6 check 6 — external origins', () => {
  it('flags Google Fonts and GitHub avatar origins anywhere, including index.html', () => {
    const hits = checkExternalOrigins([
      file('index.html', '<link href="https://fonts.googleapis.com/css2?family=Inter">'),
      file('src/a.ts', "const u = 'https://fonts.gstatic.com/x.woff2';"),
      file('src/b.ts', "const a = 'https://avatars.githubusercontent.com/u/1';"),
      file('src/c.ts', "const ok = '/app/assets/inter.woff2';"),
    ]);
    expect(hits).toHaveLength(3);
  });

  it('still flags a URL in real code even though block-comment stripping runs first', () => {
    // Guards the fix for the check-2/3/4 comment false-positive: block
    // comments are stripped before matching, but `//` line comments are
    // deliberately left untouched (this check's own targets are `https://`
    // URLs, which contain `//`) — this proves that decision didn't also
    // blind this check to a real violation sitting right after one.
    const hits = checkExternalOrigins([
      file(
        'src/a.ts',
        [
          '/** unrelated clean comment */',
          "const u = 'https://fonts.gstatic.com/x.woff2';",
        ].join('\n'),
      ),
    ]);
    expect(hits).toHaveLength(1);
  });
});

describe('check 8 — sub-application screens carry no engine name or vendor docs origin', () => {
  it('flags a string literal with DeepWiki or docs.elitea.ai in every scoped path, any quote style', () => {
    const hits = checkSubAppStrings([
      file('src/features/apps/lib/constants.ts', "  description: 'DeepWiki turns a repository into docs.',"),
      file('src/pages/deepwiki/DeepWiki.tsx', 'const title = t("wiki.title", "DeepWiki");'),
      file('src/widgets/deepwiki/ui/Panel.tsx', 'const href = `https://docs.elitea.ai/integrations/apps/wikis`;'),
      file('src/features/wiki-generation/lib/copy.ts', "export const hint = 'See docs.elitea.ai';"),
      file('src/entities/wiki/lib/x.ts', "const engine = 'DeepWiki';"),
      file('src/routes/_shell/deepwiki.index.tsx', "const crumb = 'DeepWiki';"),
    ]);
    expect(hits).toHaveLength(6);
    expect(hits[0]).toMatchObject({ path: 'src/features/apps/lib/constants.ts', line: 1 });
  });

  it('ignores the same strings outside the scope, in test/story files, and in non-ts files', () => {
    expect(
      checkSubAppStrings([
        file('src/shared/brand/brandLinks.ts', "export const FALLBACK_DOCS_URL = 'https://docs.elitea.ai';"),
        file('src/features/apps/lib/constants.test.ts', "expect(x).not.toMatch('DeepWiki');"),
        file('src/pages/deepwiki/DeepWiki.stories.tsx', "const s = 'DeepWiki';"),
        file('src/pages/deepwiki/x.css', "content: 'DeepWiki';"),
      ]),
    ).toEqual([]);
  });

  it('ignores identifiers, module specifiers and comment lines', () => {
    expect(
      checkSubAppStrings([
        file(
          'src/pages/deepwiki/DeepWikiToolkit.tsx',
          [
            "import { DeepWiki } from '@/pages/deepwiki/DeepWiki';",
            "export { DeepWiki } from '@/pages/deepwiki/DeepWiki';",
            '// the DeepWiki engine, see "DeepWiki" in the ADR',
            ' * a JSDoc-style continuation line: "DeepWiki"',
            '/** block: "DeepWiki" */',
            'const body = await invokeDeepWikiTool(projectId, name);',
            "const label = t('wiki.label', 'Wikis');",
          ].join('\n'),
        ),
      ]),
    ).toEqual([]);
  });

  it('still flags a real string on the line after an exempt one', () => {
    const hits = checkSubAppStrings([
      file(
        'src/pages/deepwiki/DeepWiki.tsx',
        ["import { t } from '@/shared/i18n';", "const title = t('wiki.title', 'DeepWiki');"].join('\n'),
      ),
    ]);
    expect(hits).toEqual([{ path: 'src/pages/deepwiki/DeepWiki.tsx', line: 2, text: "const title = t('wiki.title', 'DeepWiki');" }]);
  });
});

describe('check 11 — a text colour is role.primaryText, not the fill of a button (#4753)', () => {
  it('flags role.primary and primary.main as a color, in every spelling the app uses', () => {
    const hits = checkPrimaryAsText([
      file('src/a/A.tsx', '  color: theme.vars.palette.role.primary,'),
      file('src/a/B.tsx', "  sx={{ color: 'primary.main' }}"),
      file('src/a/C.tsx', "  '&:hover': { color: theme.vars.palette.primary.main, textDecoration: 'underline' },"),
      file('src/a/D.tsx', "  <Icon sx={{ color: 'role.primary' }} />"),
      file('src/a/E.ts', '  color: ${theme.palette.primary.main};'),
    ]);
    expect(hits.map((hit) => hit.path)).toEqual(['src/a/A.tsx', 'src/a/B.tsx', 'src/a/C.tsx', 'src/a/D.tsx', 'src/a/E.ts']);
    expect(hits[0]).toMatchObject({ line: 1 });
  });

  it('finds any variable name, a ternary, the value on the next line, and the Typography and icon colour props', () => {
    const hits = checkPrimaryAsText([
      file('src/a/A.tsx', '  color: t.palette.primary.main,'),
      file('src/a/B.tsx', '  color: isActive ? theme.vars.palette.primary.main : theme.vars.palette.text.primary,'),
      file('src/a/C.tsx', '  color:\n    theme.vars.palette.role.primary,'),
      file('src/a/D.tsx', '  <Typography variant="body2" color="primary">x</Typography>'),
      file('src/a/E.tsx', '  <StarIcon fontSize="small" color="primary" />'),
      file('src/a/F.tsx', "  sx={{ color: 'primary' }}"),
    ]);
    expect(hits.map((hit) => hit.path)).toEqual(['src/a/A.tsx', 'src/a/B.tsx', 'src/a/C.tsx', 'src/a/D.tsx', 'src/a/E.tsx', 'src/a/F.tsx']);
  });

  it('passes a component default prop, fill and stroke (icons need 3 to 1), and a Button colour prop', () => {
    expect(
      checkPrimaryAsText([
        file('src/shared/brand/mui-overrides/X.ts', "  props: { color: 'primary' },"),
        file('src/a/A.tsx', '  fill: theme.vars.palette.role.primary,'),
        file('src/a/B.tsx', '  stroke: theme.vars.palette.primary.main,'),
        file('src/a/C.tsx', '  <Button color="primary">x</Button>'),
      ]),
    ).toEqual([]);
  });

  it('passes role.primaryText, other keys, color-mix, other roles, comments, tests and stories', () => {
    expect(
      checkPrimaryAsText([
        file('src/a/A.tsx', '  color: theme.vars.palette.role.primaryText,'),
        file('src/a/B.tsx', '  borderColor: theme.vars.palette.role.primary,'),
        file('src/a/C.tsx', '  backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.primary} 16%, transparent)`,'),
        file('src/a/D.tsx', "  sx={{ backgroundColor: 'role.primary' }}"),
        file('src/a/E.tsx', "  color: 'primary.dark',"),
        file('src/a/F.tsx', '  color: theme.vars.palette.role.signal,'),
        file('src/a/G.tsx', '/** was color: theme.vars.palette.role.primary, before #4753 */\nconst a = 1;'),
        file('src/a/H.test.tsx', "  color: 'primary.main',"),
        file('src/a/I.stories.tsx', "  color: 'primary.main',"),
        file('src/a/j.css', '  color: primary.main;'),
      ]),
    ).toEqual([]);
  });

  it('holds a file to the count it is allowed, and a count above what the file holds is stale', () => {
    const one = file('src/a/A.tsx', '  color: theme.vars.palette.role.primary,');
    const two = file('src/a/B.tsx', "  color: 'primary.main',\n  '&:hover': { color: 'primary.main' },");
    // At the allowance: passes.
    expect(checkPrimaryAsText([one, two], { 'src/a/A.tsx': 1, 'src/a/B.tsx': 2 })).toEqual([]);
    // A file not in the list, and a file over its count: its uses are flagged.
    const flagged = checkPrimaryAsText([one, two], { 'src/a/B.tsx': 1 });
    expect(flagged.map((hit) => `${hit.path}:${hit.line}`)).toEqual(['src/a/A.tsx:1', 'src/a/B.tsx:1', 'src/a/B.tsx:2']);
    expect(flagged[0].text).toContain('role.primaryText');
    // Fewer than allowed, a file that no longer has any, and a file that is gone.
    const stale = checkPrimaryAsText([one, file('src/a/C.tsx', 'const a = 1;')], {
      'src/a/A.tsx': 2,
      'src/a/C.tsx': 1,
      'src/a/Gone.tsx': 1,
    });
    expect(stale.map((hit) => hit.path)).toEqual(['src/a/A.tsx', 'src/a/C.tsx', 'src/a/Gone.tsx']);
    expect(stale.every((hit) => hit.line === 0)).toBe(true);
  });

  it('allows every use that is there today and not one more (the list is the tree)', async () => {
    const { readFileSync, readdirSync, statSync } = await import('node:fs');
    const { join, relative } = await import('node:path');
    const appDir = join(import.meta.dirname, '..', '..');
    const files = [];
    const walk = (dir) => {
      for (const entry of readdirSync(dir)) {
        const full = join(dir, entry);
        if (statSync(full).isDirectory()) walk(full);
        else if (/\.(ts|tsx)$/.test(entry)) {
          files.push({ path: relative(appDir, full).split('\\').join('/'), text: readFileSync(full, 'utf8') });
        }
      }
    };
    walk(join(appDir, 'src'));
    const allowed = JSON.parse(readFileSync(join(appDir, 'scripts', 'lib', 'primary-text-uses.json'), 'utf8'));
    expect(checkPrimaryAsText(files, allowed)).toEqual([]);
  });
});

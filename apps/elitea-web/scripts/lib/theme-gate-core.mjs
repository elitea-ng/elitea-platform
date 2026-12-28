/**
 * Decision logic for scripts/theme-gate.mjs — spec §4.6 checks 2–6 as pure
 * text/path functions (the §4.6 greps, linter-independent per D2), so they
 * are table-testable without a filesystem. Check 1 (raw colours) runs the
 * elitea/no-raw-color lint rule via oxlint and lives in the CLI; check 7
 * (brand-pack round trip) is unit T1's vitest contract test, invoked by the
 * CLI when the file exists. Check 8 (ADR-0024 WP8) is a grep too: no
 * sub-application screen names the vendor's engine or docs origin itself.
 */

/** A file for the text checks: { path, text } with path relative to root. */

const MODE_BRANCH_RE = /palette\.mode\s*===|isDarkMode\s*\?/;
const THEME_PALETTE_RE = /theme\.palette\./;
const MUI_SELECTOR_RE = /\.Mui[A-Za-z]+-|\.css-[a-z0-9]{5,}/;
const FORKED_ASSET_RE = /-(light|dark)\.(svg|png)$/;
const EXTERNAL_ORIGIN_RE = /fonts\.googleapis\.com|fonts\.gstatic\.com|avatars\.githubusercontent\.com/;

/**
 * Check 8 — a STRING LITERAL (any quote style) that carries the engine's
 * product name or the vendor's docs origin. Identifiers such as
 * `invokeDeepWikiTool(` sit outside quotes and never match; a module
 * specifier (`from '@/pages/deepwiki/DeepWiki'`) is excluded by line below.
 */
const SUBAPP_STRING_RE = /(['"`])[^'"`\n]*(?:DeepWiki|docs\.elitea\.ai)[^'"`\n]*\1/;
/** Where check 8 looks: the catalogue file and every sub-application screen. */
const SUBAPP_SCOPE = [
  'src/features/apps/lib/constants.ts',
  'src/pages/deepwiki/',
  'src/widgets/deepwiki/',
  'src/features/wiki-',
  'src/entities/wiki/',
  'src/routes/_shell/deepwiki',
];
const TEST_OR_STORY_RE = /\.(test|spec|stories)\.tsx?$/;
/** A line that names a module, or a `//` / ` * ` comment line: never user-visible. */
const NON_COPY_LINE_RE = /^\s*(?:import|export)\b.*\bfrom\s+['"]|^\s*(?:\/\/|\*)/;

/**
 * Strips `/* ... *\/` block comments (including JSDoc), replacing each with
 * an equal-length run of newlines so every remaining line keeps its real
 * line number. Doc comments routinely MENTION a banned pattern to explain
 * why a file avoids it (e.g. "banned by elitea/no-mode-branch") — without
 * this, the checks below flag their own explanatory prose as a violation.
 * Deliberately does NOT touch `//` line comments: check 6 matches literal
 * URLs (`https://fonts.googleapis.com/...`), which contain `//` themselves —
 * stripping from `//` onward would silently blind that check to real
 * violations instead of just ignoring documentation.
 */
function stripBlockComments(text) {
  return text.replace(/\/\*[\s\S]*?\*\//g, (match) => match.replace(/[^\n]/g, ''));
}

function grep(files, re, filterFile, filterLine) {
  const hits = [];
  for (const file of files) {
    if (filterFile && !filterFile(file.path)) continue;
    const lines = stripBlockComments(file.text).split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (filterLine && !filterLine(lines[i])) continue;
      if (re.test(lines[i])) {
        hits.push({ path: file.path, line: i + 1, text: file.text.split('\n')[i].trim() });
      }
    }
  }
  return hits;
}

const isTs = (path) => path.endsWith('.ts') || path.endsWith('.tsx');
const isTsx = (path) => path.endsWith('.tsx');

/** §4.6 check 2 — no scheme branches, anywhere in src (no exemptions). */
export function checkModeBranches(files) {
  return grep(files, MODE_BRANCH_RE, isTs);
}

/** §4.6 check 3 — no theme.palette outside shared/brand (tsx, per the spec grep). */
export function checkThemePalette(files) {
  const WAVE2_EXEMPT = ['src/features/onboarding/'];
  return grep(files, THEME_PALETTE_RE, (path) => {
    if (!isTsx(path)) return false;
    if (path.startsWith('src/shared/brand/')) return false;
    if (WAVE2_EXEMPT.some((prefix) => path.startsWith(prefix))) return false;
    return true;
  });
}

/** §4.6 check 4 — no MUI internal selectors outside the override package. */
export function checkMuiSelectors(files) {
  const WAVE2_EXEMPT = ['src/features/chat-messages/', 'src/pages/onboarding/'];
  return grep(files, MUI_SELECTOR_RE, (path) => {
    if (!isTsx(path)) return false;
    if (path.startsWith('src/shared/brand/mui-overrides/')) return false;
    if (WAVE2_EXEMPT.some((prefix) => path.startsWith(prefix))) return false;
    return true;
  });
}

/** §4.6 check 5 — no forked light/dark assets (R-T8's CI check). */
export function checkForkedAssets(assetPaths) {
  return assetPaths
    .filter((path) => FORKED_ASSET_RE.test(path))
    .map((path) => ({ path, line: 0, text: 'light/dark-forked asset (author once with currentColor, §3.7)' }));
}

/** §4.6 check 6 — no external font/image origins in index.html or src. */
export function checkExternalOrigins(files) {
  return grep(files, EXTERNAL_ORIGIN_RE);
}

/**
 * Check 8 (ADR-0024 decision 8, WP8) — a sub-application screen never names
 * the engine behind it ("DeepWiki") or the vendor's docs origin
 * (`docs.elitea.ai`) in a string. Copy comes from `t()` + `en.json`; links
 * come from `shared/brand`'s `docsLink()`, which is outside this scope and is
 * the one place the fallback origin may live.
 */
export function checkSubAppStrings(files) {
  return grep(
    files,
    SUBAPP_STRING_RE,
    (path) => isTs(path) && !TEST_OR_STORY_RE.test(path) && SUBAPP_SCOPE.some((prefix) => path.startsWith(prefix)),
    (line) => !NON_COPY_LINE_RE.test(line),
  );
}

/**
 * Check 9 (ADR-0024 WP3) — no `fontFamily:` string literal outside
 * shared/brand. The family comes from the pack (`typography.fontFamily`)
 * through the theme; a literal such as `fontFamily: 'Montserrat, sans-serif'`
 * pins one deployment's font into a component and survives a tenant pack
 * swap. Six such literals existed when this check landed. A literal that is
 * exactly one CSS generic family or keyword (`'monospace'`, `'inherit'`, …)
 * passes: it names no font, only a class the browser resolves. Check 10 counts
 * those as `font-family`, so a new `'monospace'` fails there and the ones that
 * exist stay legal (ADR-0062 Amendment 6, item 5). Any non-literal value
 * (`theme.typography.fontFamily`, `theme.vars.…`) passes too. Test files are
 * scanned as well: a fixture that states a family is the same drift.
 *
 * One exemption beside shared/brand: the admin Branding editor
 * (`src/pages/admin/branding*`, ADR-0024 WP4) and its tests. There a family
 * is the operator's DATA — the value of the "Font family" field a draft
 * carries and a test types into it — not a component pinning a font, and
 * the editor is the one place the product may spell a family out.
 */
const FONT_FAMILY_GENERIC = 'inherit|initial|unset|revert|monospace|sans-serif|serif|system-ui|ui-monospace|ui-sans-serif';
const FONT_FAMILY_LITERAL_RE = new RegExp(`\\bfontFamily\\s*:\\s*(['"\`])(?!(?:${FONT_FAMILY_GENERIC})\\1)`);
export function checkFontFamilyLiterals(files) {
  return grep(files, FONT_FAMILY_LITERAL_RE, (path) => {
    if (!isTs(path)) return false;
    if (path.startsWith('src/shared/brand/')) return false;
    if (/^src\/pages\/admin\/branding/i.test(path)) return false; // Branding*.tsx and branding*.ts alike
    return true;
  });
}

/**
 * Check 11 (#4753) — `role.primary` and MUI's `primary.main` are the fill of
 * a button, not a text colour: on the dark theme they read 2.2 to 2.7 to 1
 * on the surfaces text sits on, and text needs 4.5 to 1. A text takes
 * `role.primaryText`, which the floor of `toMuiPalette` holds to 4.5 to 1 on
 * the base surfaces and the hover and selected washes in every scheme.
 *
 * The check finds, in ts and tsx files that are not tests or stories:
 *  - a `color:` whose value (up to the next `,`, `;` or `}`, so a ternary and
 *    a value on the next line are read) names `<any variable>.palette.role.primary`,
 *    `<any variable>.palette.primary.main`, or the strings `'role.primary'`,
 *    `'primary.main'` or `'primary'`;
 *  - `color="primary"` on a `Typography`, a `Link` or an icon component.
 * A key such as `borderColor` or `backgroundColor`, and `color-mix(...)`, are
 * other things and pass.
 *
 * NOT covered, on purpose: the `fill` and `stroke` of an icon or a graphic
 * need 3 to 1 (WCAG non-text contrast), which the fill of a button misses
 * only on a raised dark surface; they are left to review. A text colour set
 * through a `className`, a CSS file or a component's own `color` prop (a
 * Button, a Chip) is out of the check's reach too.
 *
 * The uses that were there when the check landed are the allowance
 * (`primary-text-uses.json`, a count per file). A file may not hold more than
 * its count, and a count above what the file holds is stale and fails too, so
 * the list can only get shorter. Test and story files are not scanned. A brand
 * pack that pins `role.primaryText` itself is responsible for its contrast.
 */
const PRIMARY_COLOR_KEY_RE = /(?<![\w-])color\s*:([^,;}]*)/g;
const PRIMARY_VALUE_RE = /palette\.(?:role\.primary|primary\.main)(?!\w)|['"`](?:role\.primary|primary\.main|primary)['"`]/;
const PRIMARY_PROP_RE = /<(?:Typography|Link|[A-Z]\w*Icon\w*|SvgIcon)\b[^>]*?\scolor=(?:"primary"|'primary'|\{['"`]primary['"`]\})/g;

function primaryAsTextHits(files) {
  const hits = [];
  for (const file of files) {
    if (!isTs(file.path) || TEST_OR_STORY_RE.test(file.path)) continue;
    const text = stripBlockComments(file.text);
    const lines = file.text.split('\n');
    const at = (index) => text.slice(0, index).split('\n').length;
    const add = (index) => {
      const line = at(index);
      hits.push({ path: file.path, line, text: lines[line - 1].trim() });
    };
    for (const match of text.matchAll(PRIMARY_COLOR_KEY_RE)) {
      // `props: { color: 'primary' }` is a component's default prop, not a text colour.
      const line = lines[at(match.index) - 1];
      if (PRIMARY_VALUE_RE.test(match[1]) && !/\bprops\s*:/.test(line)) add(match.index);
    }
    for (const match of text.matchAll(PRIMARY_PROP_RE)) add(match.index);
  }
  return hits;
}

export function checkPrimaryAsText(files, allowed = null) {
  const hits = primaryAsTextHits(files);
  if (allowed === null) return hits;
  const byPath = new Map();
  for (const hit of hits) byPath.set(hit.path, [...(byPath.get(hit.path) ?? []), hit]);
  const findings = [];
  for (const [path, found] of byPath) {
    const room = allowed[path] ?? 0;
    if (found.length > room) {
      findings.push(
        ...found.map((hit) => ({
          ...hit,
          text: `${hit.text}  <- a text takes role.primaryText, not the fill of a button (${room} allowed in this file)`,
        })),
      );
    } else if (found.length < room) {
      findings.push({
        path,
        line: 0,
        text: `primary-text-uses.json allows ${room}, the file has ${found.length}: lower the count (remove the entry at 0)`,
      });
    }
  }
  const scanned = new Set(files.map((file) => file.path));
  for (const [path, room] of Object.entries(allowed)) {
    if (!byPath.has(path) && room > 0 && !scanned.has(path)) {
      findings.push({ path, line: 0, text: 'primary-text-uses.json names a file that is gone: remove the entry' });
    } else if (!byPath.has(path) && room > 0 && scanned.has(path)) {
      findings.push({ path, line: 0, text: `primary-text-uses.json allows ${room}, the file has 0: remove the entry` });
    }
  }
  return findings;
}

/**
 * Table test for the four style rules that the style ratchet counts since
 * ADR-0062 Amendment 2: elitea/no-raw-color, ad-hoc-radius,
 * no-mui-internal-selector and no-theme-palette. Each case is a file linted by
 * the real oxlint, once with scripts/style-ratchet.oxlintrc.json and once with
 * the four rules and no options, as the main lint runs them.
 *
 *   FINDINGS — [name, file, source, messages]: each message with its kind tag;
 *              without options the same messages come with no tag.
 *   EXEMPT   — neither run gives a finding.
 *   LISTED   — a legal exception (item 6): the ratchet does not count it, the
 *              rule with no options still reports it.
 */
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

const APP = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const OXLINT = join(APP, 'node_modules', '.bin', 'oxlint');
const RATCHET_CONFIG = join(APP, 'scripts', 'style-ratchet.oxlintrc.json');
const RULES = ['no-raw-color', 'ad-hoc-radius', 'no-mui-internal-selector', 'no-theme-palette'];

const FOO = 'features/foo/ui/a.ts';
/** `value` as a background inside a theme callback. */
const inTheme = (value) => `export const a = (theme, t, isOver, accent, tone) => ({ background: ${value} });`;
const RAW_MIX = '[raw-color] R-T1: raw colour literal "color-mix()…"';
const radius = (value) => `[ad-hoc-radius] R-T10: borderRadius: ${JSON.stringify(value)} — radii come from`;

const FINDINGS = [
  ['a hex colour', FOO, "export const a = { color: '#c428dd' };", ['[raw-color] R-T1: raw colour literal "#c428dd"']],
  ['a named colour', FOO, "export const a = { color: 'red' };", ['[raw-color] R-T1: raw colour literal "red"']],
  ['a hex colour in a template', FOO, 'export const a = (w) => `${w}px solid #c428dd`;', ['[raw-color] R-T1: raw colour literal "#c428dd"']],
  ['a mix with a colour from a local variable', FOO, inTheme('`color-mix(in srgb, ${accent} 14%, transparent)`'), [RAW_MIX]],
  ['a mix with a colour from a call', FOO, inTheme('`color-mix(in srgb, ${tone(theme)} 14%, transparent)`'), [RAW_MIX]],
  ['a mix with a hex colour', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role.ai} 14%, #fafafa)`'), [RAW_MIX, '[raw-color] R-T1: raw colour literal "#fafafa"']],
  ['a mix with a named colour', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role.ai} 14%, white)`'), [RAW_MIX]],
  ['a mix with theme.palette', FOO, inTheme('`color-mix(in srgb, ${t.palette.primary.main} 14%, transparent)`'), [RAW_MIX]],
  ['a mix with a percentage from a variable', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role.ai} ${tone}, transparent)`'), [RAW_MIX]],
  ['a mix with a conditional colour', FOO, inTheme("`color-mix(in srgb, ${isOver ? 'red' : 'blue'} 10%, transparent)`"), [RAW_MIX]],
  ['a mix with a var() that is not ours', FOO, "export const a = 'color-mix(in srgb, var(--brand) 10%, transparent)';", [RAW_MIX]],
  ['a mix with a var() fallback', FOO, "export const a = 'color-mix(in srgb, var(--el-x, white) 10%, transparent)';", [RAW_MIX]],
  ['a mix with one colour', FOO, "export const a = 'color-mix(in srgb, transparent)';", [RAW_MIX]],
  ['a mix with no colour space', FOO, "export const a = 'color-mix(transparent, var(--el-x))';", [RAW_MIX]],
  ['a mix that is cut', FOO, "export const a = 'color-mix(in srgb, transparent, ' + b;", [RAW_MIX]],
  ['a raw colour next to a theme mix', FOO, inTheme('`0 0 1px color-mix(in srgb, ${theme.vars.palette.role.ai} 14%, transparent), 0 0 2px #fafafa`'), ['[raw-color] R-T1: raw colour literal "#fafafa"']],
  ['a raw mix around a theme mix', FOO, "export const a = 'color-mix(in srgb, color-mix(in srgb, var(--el-x) 5%, transparent), white)';", [RAW_MIX]],
  ['another colour in a mask', FOO, "export const a = { mask: 'linear-gradient(#fff 0 0), linear-gradient(#c428dd 0 0)' };", ['[raw-color] R-T1: raw colour literal "#c428dd"']],
  ['#fff outside a mask', FOO, "export const a = { background: 'linear-gradient(#fff 0 0)' };", ['[raw-color] R-T1: raw colour literal "#fff"']],
  ['a number radius', FOO, 'export const a = { borderRadius: 8 };', [radius(8)]],
  ['a percent radius', FOO, "export const a = { borderRadius: '50%' };", [radius('50%')]],
  ['a radius that starts with inherit', FOO, "export const a = { borderRadius: 'inherit 8px' };", [radius('inherit 8px')]],
  ['a radius variable the app does not emit', FOO, "export const a = { borderRadius: 'var(--el-radius-md)' };", [radius('var(--el-radius-md)')]],
  ['a radius in a css template', FOO, 'export const a = `border-radius: 6px;`;', ['[ad-hoc-radius] R-T10: ad-hoc border-radius inside a css template']],
  ['a radius variable the app does not emit, in a css template', FOO, 'export const a = `border-radius: var(--el-radius-md);`;', ['[ad-hoc-radius] R-T10: ad-hoc border-radius inside a css template']],
  ['an internal MUI selector', FOO, "export const a = { '& .MuiDataGrid-cell': {} };", ['[mui-internal-selector] R-T6: internal MUI/Emotion selector ".MuiDataGrid-c"']],
  ['an internal selector given to another call', FOO, "export const a = (x) => x.push('.MuiDataGrid-cell');", ['[mui-internal-selector] R-T6: internal MUI/Emotion selector']],
  ['theme.palette', FOO, 'export const a = (theme) => theme.palette.primary.main;', ['[theme-palette] R-T7: read theme.vars.palette.*']],
  ['useTheme().palette', FOO, 'export const a = () => useTheme().palette.primary.main;', ['[theme-palette] R-T7: read theme.vars.palette.*']],
  ['a raw colour in the desktop shell', 'widgets/desktop-shell/ui/a.ts', "export const a = { color: '#c428dd' };", ['[raw-color] R-T1: raw colour literal "#c428dd"']],
  ['a raw colour in shared/brand outside the tokens', 'shared/brand/a.ts', "export const a = { color: '#c428dd' };", ['[raw-color] R-T1: raw colour literal "#c428dd"']],
  ['another file next to the avatar colours', 'features/settings/lib/other.ts', 'export const a = (h) => `hsl(${h}, 50%, 40%)`;', ['[raw-color] R-T1: raw colour literal "hsl()…"']],
];

const EXEMPT = [
  ['a mix of a theme colour and transparent', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role.ai} 14%, transparent)`')],
  ['a mix of two theme colours', FOO, inTheme('`2px solid color-mix(in srgb, ${theme.vars.palette.role.ai} 45%, ${theme.vars.palette.role.border})`')],
  ['a mix through a callback parameter', FOO, inTheme('`color-mix(in srgb, ${t.vars.palette.role.text} 4%, transparent)`')],
  ['a mix with a computed theme key', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role[tone]} 4%, transparent)`')],
  ['a mix with a conditional percentage', FOO, inTheme("`color-mix(in srgb, ${theme.vars.palette.role.ai} ${isOver ? '14%' : '6%'}, transparent)`")],
  ['a mix with a conditional number of percent', FOO, inTheme('`color-mix(in srgb, ${theme.vars.palette.role.ai} ${isOver ? 14 : 6}%, transparent)`')],
  ['a mix with the percentage first', FOO, inTheme('`color-mix(in oklch longer hue, 14% ${theme.vars.palette.role.ai}, transparent)`')],
  ['a mix of variables in a string', FOO, "export const a = 'color-mix(in srgb, var(--el-palette-role-ai) 16%, transparent)';"],
  ['two mixes in one template', FOO, inTheme('`0 0 1px color-mix(in srgb, ${t.vars.a.b} 24%, transparent), 0 1px 2px color-mix(in srgb, ${t.vars.a.b} 18%, transparent)`')],
  ['a mix in a mix', FOO, "export const a = 'color-mix(in srgb, color-mix(in srgb, var(--el-x) 5%, transparent), var(--el-y))';"],
  ['#fff in a mask', FOO, "export const a = { mask: 'linear-gradient(#fff 0 0)', WebkitMask: `linear-gradient(#fff 0 0) content-box` };"],
  ['an inherited radius', FOO, "export const a = { borderRadius: 'inherit' };"],
  ['a radius token and an inherited radius in a css template', FOO, 'export const a = `border-radius: var(--el-shape-radiusMd, 8px); border-top-left-radius: inherit;`;'],
  ['a radius token', FOO, "export const a = (theme) => ({ borderRadius: theme.vars.shape.radiusMd, borderTopLeftRadius: 'var(--el-shape-radiusPill, 9999px)' });"],
  ['a class name in closest', FOO, "export const a = (node) => node.closest('.MuiDataGrid-cell--editing') !== null;"],
  ['a class name in querySelector', FOO, "export const a = (node) => node?.querySelector('.MuiModal-root');"],
  ['a class name in a querySelectorAll template', FOO, 'export const a = (node, id) => node.querySelectorAll(`.MuiModal-root #${id}`);'],
  ['theme.vars.palette', FOO, 'export const a = (theme) => theme.vars.palette.role.primary;'],
];

const LISTED = [
  ['a colour in the token package', 'shared/brand/tokens/a.ts', "export const a = { color: '#c428dd' };"],
  ['theme.palette in shared/brand', 'shared/brand/a.ts', 'export const a = (theme) => theme.palette.primary.main;'],
  ['an internal selector in mui-overrides', 'shared/brand/mui-overrides/a.ts', "export const a = { '& .MuiDataGrid-cell': {} };"],
  ['the project avatar colours', 'widgets/sidebar/lib/projectAvatar.ts', "export const a = ['#3A4466'];"],
  ['the profile avatar colour', 'features/settings/lib/avatarColor.ts', 'export const a = (h) => `hsl(${h}, 50%, 40%)`;'],
];

const CASES = [...FINDINGS, ...EXEMPT, ...LISTED];
let root;
let tagged;
let plain;

/** The messages of each case, by its folder `src/c<i>/`. */
function lint(config) {
  const run = spawnSync(OXLINT, ['-c', config, '-f', 'json', '--no-ignore', 'src'], { cwd: root, encoding: 'utf8' });
  const messages = CASES.map(() => []);
  for (const { filename, message } of JSON.parse(run.stdout).diagnostics) {
    messages[Number(/^src\/c(\d+)\//.exec(filename)[1])].push(message);
  }
  return messages;
}

beforeAll(() => {
  root = mkdtempSync(join(tmpdir(), 'style-kinds-'));
  CASES.forEach(([, path, source], i) => {
    const file = join(root, 'src', `c${i}`, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `${source}\n`);
  });
  const config = join(root, 'plain.json');
  const rules = Object.fromEntries(RULES.map((rule) => [`elitea/${rule}`, 'error']));
  writeFileSync(
    config,
    JSON.stringify({ plugins: [], jsPlugins: [join(APP, 'tools/lint-rules/index.mjs')], categories: { correctness: 'off' }, rules }),
  );
  tagged = lint(RATCHET_CONFIG);
  plain = lint(config);
}, 60_000);
afterAll(() => rmSync(root, { recursive: true, force: true }));

describe('findings', () => {
  FINDINGS.forEach(([name, , , expected], i) => {
    it(`${name}: tagged for the ratchet, untagged without options`, () => {
      expect(tagged[i]).toEqual(expected.map((message) => expect.stringContaining(message)));
      expect(tagged[i].every((message) => message.startsWith('['))).toBe(true);
      expect(plain[i]).toEqual(tagged[i].map((message) => message.replace(/^\[[a-z-]+\] /, '')));
    });
  });
});

describe('exempt', () => {
  EXEMPT.forEach(([name], i) => {
    it(name, () => {
      expect(tagged[FINDINGS.length + i]).toEqual([]);
      expect(plain[FINDINGS.length + i]).toEqual([]);
    });
  });
});

describe('legal exceptions of the ratchet', () => {
  LISTED.forEach(([name], i) => {
    const at = FINDINGS.length + EXEMPT.length + i;
    it(`${name}: not counted, still a finding of the rule`, () => {
      expect(tagged[at]).toEqual([]);
      expect(plain[at].length).toBeGreaterThan(0);
    });
  });
});

/**
 * Table test for elitea/theme-value (ADR-0062 Amendment 6, items 3 and 4). Each
 * case is a file linted by the real oxlint with scripts/style-ratchet.oxlintrc.json,
 * so the AST and the overrides are oxlint's own.
 */
import { spawnSync } from 'node:child_process';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { beforeAll, describe, expect, it } from 'vitest';

import { STYLES_BY_WEIGHT } from '../lib/theme-values.mjs';

const APP = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const OXLINT = join(APP, 'node_modules', '.bin', 'oxlint');
const RATCHET_CONFIG = join(APP, 'scripts', 'style-ratchet.oxlintrc.json');
const FOO = 'src/features/foo/ui';

const sx = (body) => `export const a = (theme, open, x) => ({ ${body} });`;
const weight = (value, fix) => `[font-weight] R-T18: fontWeight: ${value} — ${fix}`;
const has = (...styles) => `use the text style that has it: ${styles.join(', ')}`;
const HAS_600 = `${has('labelStrong')} (14 px); for a 12 px text, labelSmall (500)`;
const W600 = weight(600, HAS_600);
const line = (value) => `[line-height] R-T18: lineHeight: ${value} — use the line height of the text style`;
const spacing = (key, value) => `[letter-spacing] R-T18: ${key}: ${value} — use the letter spacing of the text style`;
const textCase = (value, fix) => `[text-case] R-T18: textTransform: "${value}" — ${fix}`;
const mono = (value) => `[font-family] R-T18: fontFamily: "${value}" — use monoFontFamily from shared/brand/typeScale`;
const time = (key, value, name) => `[transition-duration] R-T18: ${key}: ${value} — use theme.vars.brandMotion.${name}`;
const created = (key, value, name) => `${time(key, value, name)}; in sx, write it in a plain transition, not in theme.transitions.create()`;
const shadow = (key, value) => `[raw-shadow] R-T18: ${key}: ${value} — use theme.vars.palette.boxShadow.default`;
const elevation = (value) => `[raw-shadow] R-T18: elevation: ${value} — use elevation={0}, and theme.vars.palette.boxShadow.default for a shadow`;
const ring = (key, value) => `[focus-ring] R-T18: ${key}: ${value} — use focusRingSx from shared/brand/focusRing, with { inset: true } for a ring inside`;
const width = (value) => `[raw-breakpoint] R-T18: a width: "${value}" — use theme.breakpoints`;

/** [name, source, messages, folder] */
const CASES = [
  // font-weight
  ['a weight as a number', sx('fontWeight: 600'), [W600]],
  ['a weight as text', sx("fontWeight: '500'"), [weight('"500"', has('labelMedium', 'labelSmall'))]],
  ['a weight as a word', sx("fontWeight: 'bold'"), [weight('"bold"', has('headingSmall', 'headingMedium', 'headingLarge'))]],
  ['the normal weight', sx("fontWeight: 'normal'"), [weight('"normal"', has('bodyMedium', 'bodySmall'))]],
  ['a weight that no style has', sx('fontWeight: 800'), [weight(800, 'no text style has it: use the nearest one, such as labelStrong (600)')]],
  ['both branches of a condition', sx('fontWeight: open ? 600 : 400'), [W600, weight(400, has('bodyMedium', 'bodySmall'))]],
  ['a default after ??', sx('fontWeight: x ?? 600'), [W600]],
  ['a callback', sx('fontWeight: () => 600'), [W600]],
  ['a value by breakpoint', sx('fontWeight: { xs: 400, md: 600 }'), [weight(400, has('bodyMedium', 'bodySmall')), W600]],
  ['an array of values', sx('fontWeight: [600]'), [W600]],
  ['a value with a type', sx('fontWeight: 600 as const'), [W600]],
  ['a JSX prop', 'export const A = () => <Typography fontWeight={600} />;', [W600]],
  ['a key in quotes', sx("'font-weight': 600"), [`[font-weight] R-T18: font-weight: 600 — ${HAS_600}`]],
  ['a value with !important', sx("fontWeight: '600 !important', lineHeight: '1 !important'"), [weight('"600 !important"', HAS_600)]],
  ['a weight of the theme', sx("fontWeight: theme.typography.labelStrong.fontWeight, '& b': { fontWeight: 'inherit' }"), []],
  ['a computed key is not a style key', 'export const a = (fontWeight) => ({ [fontWeight]: 600 });', []],
  // line-height, letter-spacing, text-case, font-family
  ['a line height', sx("lineHeight: 1.5, '& b': { lineHeight: '1.5rem' }"), [line(1.5), line('"1.5rem"')]],
  ['the line heights 1 and normal', sx("lineHeight: 1, '& b': { lineHeight: '1' }, '& i': { lineHeight: 'normal' }"), []],
  ['a letter spacing', sx("letterSpacing: '0.04em', '& b': { letterSpacing: -2 }"), [spacing('letterSpacing', '"0.04em"'), spacing('letterSpacing', -2)]],
  ['the letter spacings 0 and normal', sx("letterSpacing: 0, '& b': { letterSpacing: '0em' }, '& i': { letterSpacing: 'normal' }"), []],
  ['the case none', sx("textTransform: 'none'"), [textCase('none', 'remove it, buttons and tabs have it from the theme; on an uppercase style, use another style')]],
  ['the case uppercase', sx("textTransform: 'uppercase'"), [textCase('uppercase', 'use the text style subtitle')]],
  ['another case', sx("textTransform: 'capitalize'"), [textCase('capitalize', 'write the text in its case')]],
  ['a generic family', sx("fontFamily: 'monospace'"), [mono('monospace')]],
  ['a code family with no mono in its name', sx("fontFamily: 'Menlo, Consolas'"), [mono('Menlo, Consolas')]],
  ['a family that is not mono', sx("fontFamily: 'system-ui'"), ['[font-family] R-T18: fontFamily: "system-ui" — remove it, the text style has the family of the brand']],
  ['a family after a read', sx('fontFamily: `${x}, monospace`'), [mono('…, monospace')]],
  ['the mono family of the pack', sx('fontFamily: monoFontFamily, "& b": { fontFamily: `${x}` }, "& i": { fontFamily: "var(--el-font-mono, monospace)" }'), []],
  ['null and false are not values', sx('fontFamily: open ? null : x, textTransform: open || false, fontWeight: null'), []],
  // transition-duration
  ['a time near fast', sx("transition: 'opacity 150ms ease'"), [time('transition', '"opacity 150ms ease"', 'fast')]],
  ['a time near base', sx("transition: 'opacity .2s'"), [time('transition', '"opacity .2s"', 'base')]],
  ['a time in the middle', sx("transition: 'opacity 160ms'"), [time('transition', '"opacity 160ms"', 'fast')]],
  ['a time next to a read', sx('transition: `opacity ${x} ease, color 0.3s`'), [time('transition', '"opacity … ease, color 0.3s"', 'base')]],
  ['a time next to a variable with a fallback', sx("transition: 'opacity var(--el-brandMotion-fast, 120ms), color 500ms'"), [time('transition', '"opacity var(--el-brandMotion-fast, 120ms), color 500ms"', 'base')]],
  ['a duration and a delay', sx("transitionDuration: '120ms', transitionDelay: '0.3s'"), [time('transitionDuration', '"120ms"', 'fast'), time('transitionDelay', '"0.3s"', 'base')]],
  ['a number in transitions.create', sx("transition: theme.transitions.create('width', { duration: 200, delay: 0 })"), [created('duration', 200, 'base')]],
  ['a time in transitions.create', sx("transition: theme.transitions.create('width', { duration: '120ms' })"), [created('duration', '"120ms"', 'fast')]],
  ['a number in transitions.create with no theme before it', 'export const a = ({ transitions }) => transitions.create("width", { duration: open ? 200 : 100 });', [created('duration', 200, 'base'), created('duration', 100, 'fast')]],
  ['a time of the theme', sx("transition: `opacity ${theme.vars.brandMotion.fast}`, '& b': { transition: theme.transitions.create('width', { duration: theme.transitions.duration.short }) }"), []],
  ['no time', sx("transition: 'none', '& b': { transition: 'opacity 0s' }, '& i': { transitionDuration: '0ms' }"), []],
  ['a name with a number is not a time', sx("transition: 'var(--x-2s)'"), []],
  ['another create', 'export const a = (store) => store.create("x", { duration: 200 });', []],
  ['autofill', sx("'& input:-webkit-autofill': { transition: 'background-color 5000s ease-in-out 0s' }"), []],
  ['a style named after autofill is not a selector', "export const a = { autofillHint: { transition: 'opacity 200ms' } };", [time('transition', '"opacity 200ms"', 'base')]],
  ['a long time outside autofill', sx("transition: 'background-color 5000s'"), [time('transition', '"background-color 5000s"', 'base')]],
  // raw-shadow
  ['a shadow with a blur', sx("boxShadow: '0 8px 28px rgba(0, 0, 0, 0.3)'"), [shadow('boxShadow', '"0 8px 28px rgba(0, 0, 0, 0.3)"')]],
  ['a blur in the second layer', sx('boxShadow: `0 0 0 1px ${x}, 0 1px 2px color-mix(in srgb, ${x} 18%, transparent)`'), [shadow('boxShadow', '"0 0 0 1px …, 0 1px 2px color-mix(in srgb, … 18%, transparent)"')]],
  ['a blur after the colour', sx("boxShadow: 'inset #000 0 .25rem .5rem'"), [shadow('boxShadow', '"inset #000 0 .25rem .5rem"')]],
  ['a blur after offsets that are reads', sx('boxShadow: `0 ${theme.spacing(0.5)} 16px ${x}`, "& b": { boxShadow: `0 ${x}px 12px ${x}` }'), [shadow('boxShadow', '"0 … 16px …"'), shadow('boxShadow', '"0 …px 12px …"')]],
  ['a blur after two reads', sx('boxShadow: `${x} ${x} 8px ${x}`, "& b": { boxShadow: `${x} 0 0 4px` }'), [shadow('boxShadow', '"… … 8px …"'), shadow('boxShadow', '"… 0 0 4px"')]],
  ['an edge whose width is a read', sx('boxShadow: `inset ${x} 0 0 ${x}`, "& b": { boxShadow: `0 ${x} 0 2px ${x}` }'), []],
  ['a blur that is a read, and a spread', sx('boxShadow: `0 0 ${x}px ${x}`, "& b": { boxShadow: `0 0 0 ${x}px ${x}` }'), []],
  ['a shadow with a prefix', sx("WebkitBoxShadow: '0 4px 12px'"), [shadow('WebkitBoxShadow', '"0 4px 12px"')]],
  ['a step of the MUI shadows', sx('boxShadow: 3'), [shadow('boxShadow', 3)]],
  ['a text shadow', sx('textShadow: `0 1px 2px ${x}`'), ['[raw-shadow] R-T18: textShadow: "0 1px 2px …" — remove it']],
  ['a text shadow in a CSS template', 'export const A = styled.div`text-shadow: 0 1px 2px #000;`;', ['[raw-shadow] R-T18: text-shadow: "0 1px 2px #000" — remove it']],
  ['an edge', sx("boxShadow: `inset 0 0 0 2px ${x}`, '& b': { boxShadow: `2px 0 0 0 color-mix(in srgb, var(--x) 14%, rgb(1, 2, 3))` }"), []],
  ['no shadow and the shadow of the theme', sx("boxShadow: 'none', '& b': { boxShadow: 0 }, '& i': { boxShadow: theme.vars.palette.boxShadow.default }"), []],
  ['an elevation', 'export const A = ({ up }) => <Paper elevation={up ? 8 : 0} />;', [elevation(8)]],
  ['the elevation 0', 'export const A = () => <Paper elevation={0} />;', []],
  ['an elevation that is not a prop', 'export const a = { elevation: 3 };', []],
  // focus-ring
  ['a ring in a focus selector', sx("'&:focus-visible': { outline: `2px solid ${x}`, outlineOffset: '-2px' }"), [ring('outline', '"2px solid …"'), ring('outlineOffset', '"-2px"')]],
  ['a ring in a nested focus selector', sx("'&:has(:focus-visible)': { '& td': { outlineWidth: 2 } }"), [ring('outlineWidth', 2)]],
  ['an outline outside a focus selector', sx("outline: '2px solid', '&[data-over]': { outline: '1px dashed' }"), []],
  ['an outline of what has no focus', sx("'&:not(:focus-visible)': { outline: '1px dashed' }, '&:not(:has(:focus))': { outline: '1px dashed' }"), []],
  ['a style named after focus is not a selector', "export const a = { unfocusedRow: { outline: '1px dashed' } };", []],
  ['a ring in a state class or attribute', sx("'&.Mui-focusVisible': { outline: '2px solid' }, '&.Mui-focused': { outline: '1px solid' }, '&[data-focus-visible]': { outline: '3px solid' }"), [ring('outline', '"2px solid"'), ring('outline', '"1px solid"'), ring('outline', '"3px solid"')]],
  ['a class that only has the word', sx("'& .unfocused-row': { outline: '1px dashed' }, '&.focusable': { outline: '1px dashed' }, '&[data-nofocus]': { outline: '1px dashed' }"), []],
  ['no outline', sx("'&:focus-visible': { outline: 'none', outlineOffset: 0 }"), []],
  ['the ring of the theme', sx("'&:focus-visible': focusRingSx(theme)"), []],
  // raw-breakpoint
  ['a width in a media query', sx("'@media (max-width: 900px)': { gap: 1 }"), [width('@media (max-width: 900px)')]],
  ['a width in a computed key', sx('[`@media (min-width: 64rem)`]: { gap: 1 }'), [width('@media (min-width: 64rem)')]],
  ['a width range', sx("'@media (width >= 900px)': {}, '@media (600px <= width)': {}"), [width('@media (width >= 900px)'), width('@media (600px <= width)')]],
  ['a width in useMediaQuery', "export const useA = () => useMediaQuery('(min-width:600px)');", [width('(min-width:600px)')]],
  ['a width in matchMedia', "export const a = () => window.matchMedia('(max-width: 48em)');", [width('(max-width: 48em)')]],
  ['another media query', sx("'@media (prefers-reduced-motion: reduce)': {}, [theme.breakpoints.down('md')]: {}"), []],
  ['a breakpoint of the theme', "export const useA = (theme) => useMediaQuery(theme.breakpoints.down('md'));", []],
  // a CSS template
  [
    'a CSS template',
    'export const A = styled.div`font-weight: 600; transition: opacity 120ms; &:focus-visible { outline: 2px solid ${(p) => p.c}; } @media (max-width: 900px) { line-height: 1.5; }`;',
    [
      `[font-weight] R-T18: font-weight: "600" — ${HAS_600}`,
      time('transition', '"opacity 120ms"', 'fast'),
      ring('outline', '"2px solid …"'),
      width('@media (max-width: 900px)'),
      '[line-height] R-T18: line-height: "1.5" — use the line height of the text style',
    ],
  ],
  [
    'what a CSS template may have',
    'export const A = styled.div`/* font-weight: 600; */ --x-line-height: 2; outline: 2px solid; font-weight: ${(p) => p.w}; &:focus { color: ${(p) => p.c}; } outline-offset: 2px; input:-webkit-autofill { transition: color 5000s; }`;',
    [],
  ],
  ['a line comment in a CSS template', 'export const A = styled.div`\n  // color: red; font-weight: 600;\n  background: url(https://x.y/a.png);\n  // the label\n  font-weight: 500;\n`;', ['[font-weight] R-T18: font-weight: "500" — use the text style that has it: labelMedium, labelSmall']],
  ['a template that is not CSS', 'export const a = (n) => `transition took ${n} 120ms`;', []],
  // where it counts
  ['shared/ui is counted', sx('fontWeight: 600'), [W600], 'src/shared/ui/foo'],
  ['the desktop shell is counted', sx('fontWeight: 600'), [W600], 'src/widgets/desktop-shell/ui'],
  ['shared/brand is the exception', sx("fontWeight: 600, transition: 'opacity 120ms'"), [], 'src/shared/brand'],
  // Known limits (the header of the rule).
  ['a value behind a name is not seen', 'const W = 600;\nexport const a = { fontWeight: W };', []],
  ['a value that a call makes is not seen', sx("transition: ['top 0.35s', 'left 0.35s'].join(', ')"), []],
  ['a value inside a read is not seen', sx("transition: `opacity ${open ? '120ms' : '0s'}`"), []],
  ['a block body is not seen', sx('fontWeight: () => { return 600; }'), []],
  ['a number in the prop of a MUI part is not seen', 'export const A = () => <Popover transitionDuration={250} />;', []],
  ['a ring drawn with a shadow is not seen', sx("'&:focus-visible': { boxShadow: `0 0 0 2px ${x}` }"), []],
];

let results;

beforeAll(() => {
  const root = mkdtempSync(join(tmpdir(), 'theme-value-'));
  CASES.forEach(([, source, , folder = FOO], i) => {
    const file = join(root, folder, `Case${i}.tsx`);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `${source}\n`);
  });
  const run = spawnSync(OXLINT, ['-c', RATCHET_CONFIG, '-f', 'json', '--no-ignore', 'src'], { cwd: root, encoding: 'utf8' });
  rmSync(root, { recursive: true, force: true });
  // A run that oxlint ended without its report must not read as zero findings.
  if (run.error) throw run.error;
  if (run.status !== 0 && run.status !== 1) throw new Error(`oxlint exited ${run.status}: ${run.stderr}`);
  const report = JSON.parse(run.stdout || 'null');
  if (!Array.isArray(report?.diagnostics)) throw new Error(`oxlint gave no report: ${run.stderr}`);
  results = CASES.map(() => []);
  // The other rules of the ratchet see some cases too: this test holds R-T18.
  for (const { filename, message } of report.diagnostics) {
    if (message.includes('] R-T18: ')) results[Number(/Case(\d+)/.exec(filename)[1])].push(message);
  }
}, 120_000);

describe('theme value', () => {
  CASES.forEach(([name, , messages], i) => {
    it(name, () => expect(results[i].toSorted()).toEqual(messages.toSorted()));
  });

  it('loads without the tokens of client-core, which only its message reads', () => {
    const root = mkdtempSync(join(tmpdir(), 'theme-value-load-'));
    cpSync(join(APP, 'tools/lint-rules/lib'), join(root, 'lib'), { recursive: true });
    const run = spawnSync(process.execPath, ['--input-type=module', '-e', `await import(${JSON.stringify(pathToFileURL(join(root, 'lib/theme-values.mjs')).href)})`], { encoding: 'utf8' });
    rmSync(root, { recursive: true, force: true });
    expect(run.stderr).toBe('');
    expect(run.status).toBe(0);
  });

  it('names the text styles that have the weight in typography.ts', () => {
    const source = readFileSync(join(APP, 'src/shared/brand/typography.ts'), 'utf8');
    const table = /const VARIANTS = \{([\s\S]*?)\n\} as const/.exec(source)[1];
    // `subtitle` is left out: its text is uppercase.
    const styles = [...table.matchAll(/^ {2}(\w+): \{([^}]*)\}/gm)].filter(([, , spec]) => !spec.includes('textTransform'));
    const names = {};
    for (const [, name, spec] of styles) (names[/fontWeight: (\d+)/.exec(spec)[1]] ??= []).push(name);
    const sorted = (map) => Object.fromEntries(Object.entries(map).map(([w, list]) => [w, list.toSorted()]));
    expect(sorted(STYLES_BY_WEIGHT)).toEqual(sorted(names));
  });
});

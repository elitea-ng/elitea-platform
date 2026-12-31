/**
 * Table test for elitea/raw-size (ADR-0062 Amendment 7, items 3 and 4). Each
 * case is a file linted by the real oxlint with scripts/style-ratchet.oxlintrc.json,
 * so the AST and the overrides are oxlint's own.
 */
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { beforeAll, describe, expect, it } from 'vitest';

import { STEPS } from '../lib/sizes.mjs';

const APP = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const OXLINT = join(APP, 'node_modules', '.bin', 'oxlint');
const RATCHET_CONFIG = join(APP, 'scripts', 'style-ratchet.oxlintrc.json');
const FOO = 'src/features/foo/ui';

/** An object of unknown use, an `sx` value and a `styled()` object. */
const object = (body) => `export const a = (theme, open, x) => ({ ${body} });`;
const sx = (body) => `export const aSx = (theme, open, x) => ({ ${body} });`;
const styledObject = (body) => `export const A = styled('div')(({ theme, open, x }) => ({ ${body} }));`;

const FROM = 'from shared/brand/sizes';
const size = (key, value, fix) => `[raw-size] R-T19: ${key}: ${value} — ${fix} ${FROM}`;
const step = (key, value, n) => size(key, value, `use sizeRem(${n})`);
const near = (key, value, px, ...steps) => `${size(key, value, `${px}px is not a step, use the nearest: ${steps.map((n) => `sizeRem(${n})`).join(' or ')}`)}; if none fits, see ADR-0062 Amendment 7, item 10`;
const line = (key, value, name) => size(key, value, `this is a line, use BORDER_WIDTH.${name}`);
const border = (key, value, name) => `[border-width] R-T19: ${key}: ${value} — use BORDER_WIDTH.${name} ${FROM}`;
const wholeBorder = (key, value, name, rest = 'solid') => `[border-width] R-T19: ${key}: ${value} — use \`\${BORDER_WIDTH.${name}} ${rest}\`, BORDER_WIDTH is ${FROM}`;

/** [name, source, messages, folder] */
const CASES = [
  // raw-size: which value
  ['a size in rem', object("height: '1.75rem'"), [step('height', '"1.75rem"', 28)]],
  ['a size in px', object("width: '16px'"), [step('width', '"16px"', 16)]],
  ['each limit', object("minHeight: '2rem', maxHeight: '3rem', minWidth: '10rem', maxWidth: '20rem'"), [step('minHeight', '"2rem"', 32), step('maxHeight', '"3rem"', 48), step('minWidth', '"10rem"', 160), step('maxWidth', '"20rem"', 320)]],
  ['the logical keys', object("blockSize: '1rem', inlineSize: '1rem', minBlockSize: '1rem', maxInlineSize: '1rem'"), ['blockSize', 'inlineSize', 'minBlockSize', 'maxInlineSize'].map((key) => step(key, '"1rem"', 16))],
  ['a key in quotes', object("'min-width': '1rem'"), [step('min-width', '"1rem"', 16)]],
  ['a size between two steps', object("width: '3.5rem'"), [near('width', '"3.5rem"', 56, 48, 60)]],
  ['a size under the first step', object("width: '6px'"), [near('width', '"6px"', 6, 8)]],
  ['a size over the last step', object("width: '640px'"), [near('width', '"640px"', 640, 500)]],
  ['a size with a long fraction', object("width: '1.0313rem'"), [near('width', '"1.0313rem"', 16.5, 16, 20)]],
  ['a size with !important', object("width: '1rem !important'"), [step('width', '"1rem !important"', 16)]],
  ['a line drawn as a block', object("height: '1px', width: '0.125rem'"), [line('height', '"1px"', 'thin'), line('width', '"0.125rem"', 'thick')]],
  ['both branches of a condition', object("height: open ? '2rem' : '1rem'"), [step('height', '"2rem"', 32), step('height', '"1rem"', 16)]],
  ['a default after ??', object("height: x ?? '2rem'"), [step('height', '"2rem"', 32)]],
  ['a callback', object("height: () => '2rem'"), [step('height', '"2rem"', 32)]],
  ['a value by breakpoint', object("width: { xs: '100%', md: '20rem' }"), [step('width', '"20rem"', 320)]],
  // raw-size: a bare number is a length only where the use is known
  ['a number in sx', sx('height: 28'), [step('height', 28, 28)]],
  ['a number in a named sx prop', 'export const A = () => <Card headerSx={{ height: 28 }} />;', [step('height', 28, 28)]],
  ['a number in an object typed as sx', 'const a: SxProps<Theme> = { height: 28 };\nexport const b = { height: 28 } satisfies SystemStyleObject;', [step('height', 28, 28), step('height', 28, 28)]],
  ['a number in a style prop', 'export const A = () => <div style={{ height: 28 }} />;', [step('height', 28, 28)]],
  ['a number in styled()', styledObject('height: 28, width: 1'), [step('height', 28, 28), line('width', 1, 'thin')]],
  ['a fraction in sx', sx("width: 1, height: 0.5, '& b': { width: 1 / 2 }"), []],
  ['a fraction in sx under a key in quotes', sx("'min-width': 1, 'max-height': 0.5"), []],
  ['a logical size of 1 in sx is no fraction', sx('inlineSize: 1'), [line('inlineSize', 1, 'thin')]],
  ['a key of data with a capital letter', object("Width: '640px'"), []],
  ['a number in an object of unknown use', object('height: 28, width: 200'), []],
  // raw-size: what is a relation or no size (item 4)
  ['zero, auto, percent and other units', sx("height: 0, width: 'auto', minWidth: '0px', maxWidth: '100%', minHeight: '100vh', maxHeight: '60ch', '& b': { width: '1em' }"), []],
  ['a CSS function', object("width: 'calc(100% - 16px)', height: 'min(20rem, 100%)', minWidth: 'var(--x, 240px)', maxWidth: `clamp(10rem, ${x}, 20rem)`"), []],
  ['null and false are not values', sx('height: open ? null : x, width: open && false'), []],
  ['the set', sx('height: sizeRem(28), width: open ? sizeRem(16) : sizeRem(20)'), []],
  ['a read glued to a unit', object('width: `${x}px`, height: `${x}0px`'), []],
  ['a name with a number', object("width: 'w-16px', height: 'var-1rem'"), []],
  ['a position, a track and flexBasis', object("top: '1rem', inset: '1rem', gridTemplateColumns: '16rem 1fr', flexBasis: '16rem'"), []],
  ['a table column', "export const columns = [{ field: 'name', width: '7rem' }, { headerName: 'Size', minWidth: '7rem' }];", []],
  ['a table column with a key in quotes', "export const columns = [{ field: 'name', 'min-width': '7rem' }];", []],
  ['a height and a border of an object with a field', "export const columns = [{ field: 'name', width: '7rem', height: '1rem', border: '1px solid' }];", [step('height', '"1rem"', 16), wholeBorder('border', '"1px solid"', 'thin')]],
  ['a text hidden from the eye', object("clip: 'rect(0 0 0 0)', overflow: 'hidden', width: '1px', height: '1px'"), []],
  ['a clipped picture with a size', object("clipPath: 'circle(50%)', overflow: 'hidden', width: '3rem', border: '1px solid'"), [step('width', '"3rem"', 48), wholeBorder('border', '"1px solid"', 'thin')]],
  ['a clipped part that is not hidden', object("clipPath: 'inset(0)', width: '1rem'"), [step('width', '"1rem"', 16)]],
  // raw-size: a JSX prop
  ['a size prop of a MUI part', "import { Skeleton } from '@mui/material';\nexport const A = () => <Skeleton width={200} height=\"1rem\" />;", [near('width', 200, 200, 192, 256), step('height', '"1rem"', 16)]],
  ['a size prop of a MUI part from its own path', "import Skeleton from '@mui/material/Skeleton';\nexport const A = () => <Skeleton height={28} />;", [step('height', 28, 28)]],
  ['a size prop of a MUI part from a namespace import', "import * as M from '@mui/material';\nexport const A = () => <M.Skeleton height={28} />;", [step('height', 28, 28)]],
  ['a size prop that is a fraction', "import { Box } from '@mui/material';\nexport const A = () => <Box width={1} height={0.5} />;", []],
  ['a fraction of a MUI part with another name', "import { Box as MuiBox } from '@mui/material';\nimport Frame from '@mui/material/Stack';\nimport { default as Cell } from '@mui/material/Grid';\nexport const A = () => <MuiBox width={1}><Frame height={0.5} /><Cell width={1} /></MuiBox>;", []],
  ['a size prop of 1 of a part that writes px', "import { Skeleton } from '@mui/material';\nexport const A = () => <Skeleton height={1} />;", [line('height', 1, 'thin')]],
  ['a size prop of a part from @mui/system', "import { Box } from '@mui/system';\nexport const A = () => <Box height={28} />;", [step('height', 28, 28)]],
  ['a size prop with no value', "import { Skeleton } from '@mui/material';\nexport const A = () => <Skeleton width={undefined} height={null} />;", []],
  ['a size prop of another part and of a tag', "import { Drawer } from '@/shared/ui/drawer';\nexport const A = () => <Drawer width={480}><svg width={16} height={16} /></Drawer>;", []],
  // border-width
  ['a border in rem', object("border: '0.0625rem solid'"), [wholeBorder('border', '"0.0625rem solid"', 'thin')]],
  ['a border in px with a read', object('borderBottom: `1px solid ${x}`'), [wholeBorder('borderBottom', '"1px solid …"', 'thin', 'solid …')]],
  ['a border whose colour is a function', object('border: `2px solid rgb(1 2 3 / 4px)`'), [wholeBorder('border', '"2px solid rgb(1 2 3 / 4px)"', 'thick', 'solid rgb(1 2 3 / 4px)')]],
  ['a hairline and a wide border', object("borderTop: '0.5px solid', borderLeft: '3px solid'"), [wholeBorder('borderTop', '"0.5px solid"', 'thin'), wholeBorder('borderLeft', '"3px solid"', 'thick')]],
  ['a border that is only a width', object("border: '1px', borderInlineStart: '1px dashed'"), [border('border', '"1px"', 'thin'), wholeBorder('borderInlineStart', '"1px dashed"', 'thin', 'dashed')]],
  ['a width key', object("borderWidth: '1px', borderTopWidth: '2px', borderInlineStartWidth: '1px'"), [border('borderWidth', '"1px"', 'thin'), border('borderTopWidth', '"2px"', 'thick'), border('borderInlineStartWidth', '"1px"', 'thin')]],
  ['the first side that has a width', object("borderWidth: '0 0 1px 2px'"), [border('borderWidth', '"0 0 1px 2px"', 'thin')]],
  ['a number that is a whole border in sx under a key in quotes', sx("'border-top': 1"), [wholeBorder('border-top', 1, 'thin')]],
  ['a number that is a whole border in sx', sx('borderTop: 1, borderLeft: 2'), [wholeBorder('borderTop', 1, 'thin'), wholeBorder('borderLeft', 2, 'thick')]],
  ['a number of a logical border in sx has no style', sx('borderInlineStart: 1'), [border('borderInlineStart', 1, 'thin')]],
  ['a number of a border in styled() has no style', styledObject('borderTop: 1'), [border('borderTop', 1, 'thin')]],
  ['a number that is a width in sx', sx('borderWidth: 1'), [border('borderWidth', 1, 'thin')]],
  ['no border and the border of the set', sx("border: 0, borderTop: 'none', borderBottom: `${BORDER_WIDTH.thin} solid ${x}`, borderWidth: BORDER_WIDTH.thick"), []],
  ['other border keys', sx("borderRadius: '4px', borderColor: 'divider', borderSpacing: '2px', borderImageWidth: '2px'"), []],
  // a CSS template
  [
    'a CSS template',
    'export const A = styled.div`height: 28px; min-width: ${(p) => p.w}; border-bottom: 1px solid ${(p) => p.c}; &::-webkit-scrollbar { width: 0.5rem; }`;',
    [step('height', '"28px"', 28), wholeBorder('border-bottom', '"1px solid …"', 'thin', 'solid …'), step('width', '"0.5rem"', 8)],
  ],
  ['what a CSS template may have', 'export const A = styled.div`/* color: red; height: 28px; */ --row-height: 28px; line-height: 20px; width: calc(100% - 16px); @media (max-width: 900px) { width: 100%; }`;', []],
  ['a line comment in a CSS template', 'export const A = styled.div`\n  // color: red; height: 28px;\n  width: 1rem;\n`;', [step('width', '"1rem"', 16)]],
  ['a template that is not CSS', 'export const a = (n) => `the height took ${n} 16px`;', []],
  // where it counts
  ['shared/ui is counted', object("height: '1rem'"), [step('height', '"1rem"', 16)], 'src/shared/ui/foo'],
  ['the desktop shell is counted', object("height: '1rem'"), [step('height', '"1rem"', 16)], 'src/widgets/desktop-shell/ui'],
  ['shared/brand is the exception', object("height: '1rem', border: '1px solid'"), [], 'src/shared/brand'],
  // Known limits (the header of the rule).
  ['a value behind a name is not seen', "const SIZE = '2rem';\nexport const a = { height: SIZE };", []],
  ['theme.spacing() in a size is not seen', sx('width: theme.spacing(40)'), []],
  ['a value inside a read is not seen', object("border: `${open ? '1px' : '2px'} solid`"), []],
  ['a hidden text in a CSS template is counted', 'export const A = styled.span`clip-path: inset(50%); overflow: hidden; width: 1px;`;', [line('width', '"1px"', 'thin')]],
  ['a block body is not seen', object("height: () => { return '1rem'; }"), []],
];

let results;

beforeAll(() => {
  const root = mkdtempSync(join(tmpdir(), 'raw-size-'));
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
  // The other rules of the ratchet see some cases too: this test holds R-T19.
  for (const { filename, message } of report.diagnostics) {
    if (message.includes('] R-T19: ')) results[Number(/Case(\d+)/.exec(filename)[1])].push(message);
  }
}, 120_000);

describe('raw size', () => {
  CASES.forEach(([name, , messages], i) => {
    it(name, () => expect(results[i].toSorted()).toEqual(messages.toSorted()));
  });

  it('names the steps that shared/brand/sizes.ts has', () => {
    const source = readFileSync(join(APP, 'src/shared/brand/sizes.ts'), 'utf8');
    expect(/SIZE_STEPS = \[([^\]]*)\]/.exec(source)[1].split(',').map(Number)).toEqual(STEPS);
  });
});

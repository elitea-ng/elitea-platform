/**
 * Table test for elitea/search-input (ADR-0062 decision 4). Each case is a file
 * linted by the real oxlint with scripts/style-ratchet.oxlintrc.json, so the
 * AST and the shared/ui override are oxlint's own.
 */
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { beforeAll, describe, expect, it } from 'vitest';

const APP = resolve(dirname(fileURLToPath(import.meta.url)), '../../..');
const OXLINT = join(APP, 'node_modules', '.bin', 'oxlint');
const RATCHET_CONFIG = join(APP, 'scripts', 'style-ratchet.oxlintrc.json');
const FOLDER = 'src/features/foo/ui';
const COMPONENTS = ['TextField', 'InputBase', 'Input', 'OutlinedInput', 'FilledInput'];
const FORMS = [
  'type="search"',
  "type={'search'}",
  "inputProps={{ type: 'search' }}",
  "InputProps={{ type: 'search' }}",
  "slotProps={{ htmlInput: { type: 'search' } }}",
  "slotProps={{ input: { type: 'search' } }}",
];
const CASES = [];
const add = (name, source, count = 1, folder = FOLDER) => CASES.push([name, source, folder, count]);

for (const part of COMPONENTS) {
  for (const props of FORMS) {
    add(`${part}: ${props}`, `import { ${part} } from '@mui/material'; export const A = () => <${part} ${props} />;`);
  }
  const imports = [
    [`import { ${part} as Field } from '@mui/material'`, 'Field'],
    [`import Field from '@mui/material/${part}'`, 'Field'],
    [`import { ${part} as Field } from '@mui/material/${part}'`, 'Field'],
    [`import { default as Field } from '@mui/material/${part}'`, 'Field'],
    ["import * as Mui from '@mui/material'", `Mui.${part}`],
    [`import * as Mui from '@mui/material/${part}'`, 'Mui.default'],
    [`import * as Mui from '@mui/material/${part}'`, `Mui.${part}`],
  ];
  for (const [statement, tag] of imports) {
    add(`${part}: ${statement}`, `${statement}; export const A = () => <${tag} type="search" />;`);
  }
  add(
    `${part}: type-only declaration`,
    `import type { ${part} } from '@mui/material'; declare const ${part}: (p: { type: string }) => null; export const A = () => <${part} type="search" />;`,
    0,
  );
  add(
    `${part}: type-only specifier`,
    `import { type ${part} } from '@mui/material'; declare const ${part}: (p: { type: string }) => null; export const A = () => <${part} type="search" />;`,
    0,
  );
}
for (const props of FORMS) add(`intrinsic input: ${props}`, `export const A = () => <input ${props} />;`);

const NAMED = "import { TextField } from '@mui/material';";
const field = (props) => `${NAMED} export const A = (p) => <TextField ${props} />;`;
add('a static template', field('type={`search`}'));
for (const props of [
  "type={cond ? 'search' : 'text'}",
  "type={cond ? 'text' : 'search'}",
  "type={cond ? 'search' : 'search'}",
  "type={cond ? 'search' as const : 'text' as const}",
  "type={cond ? 'text' as const : 'search' as const}",
  "type={cond ? 'search' satisfies string : 'text' satisfies string}",
  "type={cond ? 'text' satisfies string : 'search' satisfies string}",
  "type={cond ? 'search'! : 'text'!}",
  "type={cond ? 'text'! : 'search'!}",
  "inputProps={{ type: cond ? 'search' : 'text' }}",
  "inputProps={{ type: cond ? 'text' : 'search' }}",
  "inputProps={{ type: cond ? 'search' : 'search' }}",
  "inputProps={{ type: cond ? 'search' as const : 'text' as const }}",
  "inputProps={{ type: cond ? 'text' as const : 'search' as const }}",
  "inputProps={{ type: cond ? 'search' satisfies string : 'text' satisfies string }}",
  "inputProps={{ type: cond ? 'text' satisfies string : 'search' satisfies string }}",
  "inputProps={{ type: cond ? 'search'! : 'text'! }}",
  "inputProps={{ type: cond ? 'text'! : 'search'! }}",
  "InputProps={{ type: cond ? 'search' : 'text' }}",
  "InputProps={{ type: cond ? 'text' : 'search' }}",
  "slotProps={{ htmlInput: { type: cond ? 'search' : 'text' } }}",
  "slotProps={{ htmlInput: { type: cond ? 'text' : 'search' } }}",
  "slotProps={{ input: { type: cond ? 'search' : 'text' } }}",
  "slotProps={{ input: { type: cond ? 'text' : 'search' } }}",
])
  add(`conditional: ${props}`, field(props));
add('intrinsic search in consequent', "export const A = () => <input type={cond ? 'search' : 'text'} />;");
add('intrinsic search in alternate', "export const A = () => <input type={cond ? 'text' : 'search'} />;");
for (const props of [
  "type={cond && 'search'}",
  "type={p.type ?? 'search'}",
  "type={p.type || 'search'}",
  "inputProps={{ type: cond && 'search' }}",
])
  add(`logical: ${props}`, field(props));
for (const props of ['type="Search"', 'type="SEARCH"', 'type={`Search`}', "inputProps={{ type: 'Search' }}"])
  add(`any case: ${props}`, field(props));
for (const props of [
  "type={'search' as const}",
  "type={'search' satisfies string}",
  "type={'search'!}",
  "type={('search' as const)! satisfies string}",
  "inputProps={{ type: 'search' } as const}",
  "inputProps={{ type: 'search' } satisfies X}",
  "inputProps={{ type: 'search' }!}",
  "InputProps={{ type: 'search' } as const}",
  "InputProps={{ type: 'search' } satisfies X}",
  "InputProps={{ type: 'search' }!}",
  "slotProps={{ htmlInput: { type: 'search' } } as const}",
  "slotProps={{ htmlInput: { type: 'search' } } satisfies X}",
  "slotProps={{ htmlInput: { type: 'search' } }!}",
  "slotProps={{ input: ({ type: 'search' as const } as const)! satisfies X }}",
])
  add(`TypeScript wrapper: ${props}`, field(props));
add('quoted object keys', field("slotProps={{ 'htmlInput': { 'type': 'search' } }}"));
add('literal computed keys', field("slotProps={{ ['htmlInput']: { ['type']: 'search' } }}"));
add(
  'one finding per field',
  field(`type="search" inputProps={{ type: 'search' }} InputProps={{ type: 'search' }} slotProps={{ input: { type: 'search' } }}`),
);
add(
  'two separate fields',
  `${NAMED} export const A = () => <><TextField type="search" /><input type="search" /></>;`,
  2,
);
for (const props of [
  '',
  'type="text"',
  "type={'text' as const}",
  "type={cond ? 'text' : 'email'}",
  'type',
  'type={undefined}',
  'type={null}',
  'type={false}',
  'type={p.type}',
  'type={`search${p.suffix}`}',
  '{...p}',
  "{...{ type: 'search' }}",
  'inputProps={p}',
  'inputProps={undefined}',
  'inputProps={{ ...p }}',
  'inputProps={{ type: p.type }}',
  "inputProps={{ type: 'text' }}",
  "inputProps={{ type: cond ? 'text' : 'email' }}",
  "inputProps={{ [p.key]: 'search' }}",
  'InputProps={p}',
  'InputProps={{ ...p }}',
  'InputProps={{ type: p.type }}',
  "InputProps={{ type: 'text' }}",
  'slotProps={p}',
  'slotProps={{ ...p }}',
  'slotProps={{ htmlInput: p }}',
  'slotProps={{ input: p }}',
  'slotProps={{ htmlInput: { ...p } }}',
  'slotProps={{ input: { type: p.type } }}',
  "slotProps={{ root: { type: 'search' } }}",
  "slotProps={{ htmlInput: () => ({ type: 'search' }) }}",
])
  add(`not counted: ${props || 'no type'}`, field(props), 0);
add('intrinsic spread', 'export const A = (p) => <input {...p} />;', 0);
add('intrinsic variable', 'export const A = (p) => <input type={p.type} />;', 0);
add(
  'another component named TextField',
  'import { TextField } from \'@/shared/ui/field\'; export const A = () => <TextField type="search" />;',
  0,
);
add(
  'another MUI component',
  'import { Button } from \'@mui/material\'; export const A = () => <Button type="search" />;',
  0,
);
add(
  'another namespace member',
  'import * as Mui from \'@mui/material\'; export const A = () => <Mui.Button type="search" />;',
  0,
);
add('another intrinsic element', 'export const A = () => <div type="search" />;', 0);
add('FilterBar itself in shared/ui', field('type="search"'), 0, 'src/shared/ui/filter-bar');

let results;

beforeAll(() => {
  const root = mkdtempSync(join(tmpdir(), 'search-input-'));
  CASES.forEach(([, source, folder], i) => {
    const file = join(root, folder, `Case${i}.tsx`);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `${source}\n`);
  });
  const run = spawnSync(OXLINT, ['-c', RATCHET_CONFIG, '-f', 'json', '--no-ignore', 'src'], {
    cwd: root,
    encoding: 'utf8',
  });
  rmSync(root, { recursive: true, force: true });
  // A run that did not happen, or that oxlint ended without its report (a
  // plugin that does not load), fails here with oxlint's own words, not as
  // a JSON error or as zero diagnostics that every 0-case would accept.
  if (run.error) throw run.error;
  if (run.status !== 0 && run.status !== 1) throw new Error(`oxlint exited ${run.status}: ${run.stderr}`);
  const report = JSON.parse(run.stdout || 'null');
  if (!Array.isArray(report?.diagnostics)) throw new Error(`oxlint gave no report: ${run.stderr}`);
  expect(report.diagnostics.length).toBeGreaterThan(0);
  results = CASES.map(() => []);
  for (const d of report.diagnostics) {
    if (d.message.includes('[search-input]')) results[Number(/Case(\d+)/.exec(d.filename)[1])].push(d.message);
  }
  expect(results.flat().length).toBeGreaterThan(0);
  // One real oxlint run over every case; under a loaded machine it takes longer than vitest's 10 s hook default.
}, 120_000);

describe('search input', () => {
  CASES.forEach(([name, , , count], i) => {
    it(name, () => expect(results[i], results[i].join('\n')).toHaveLength(count));
  });
});

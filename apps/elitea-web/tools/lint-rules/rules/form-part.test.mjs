/**
 * Table test for elitea/form-part (R-T17, ADR-0062 Amendment 5). Each case is a
 * file linted by the real oxlint with scripts/style-ratchet.oxlintrc.json, so the
 * AST and the shared/ui override are oxlint's own. A case lists the kinds it gives.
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
const KINDS = ['mui-field', 'mui-select', 'mui-radio', 'raw-field', 'form-section-copy'];
const CASES = [];
const add = (name, source, kinds = [], folder = FOLDER) => CASES.push([name, source, folder, kinds]);
const draw = (imports, jsx) => `${imports} export const A = (p) => ${jsx};`;
const mui = (names, jsx) => draw(`import { ${names} } from '@mui/material';`, jsx);

const PARTS = {
  TextField: 'mui-field',
  InputBase: 'mui-field',
  OutlinedInput: 'mui-field',
  FilledInput: 'mui-field',
  Input: 'mui-field',
  Select: 'mui-select',
  NativeSelect: 'mui-select',
  RadioGroup: 'mui-radio',
};
for (const [part, kind] of Object.entries(PARTS)) {
  add(`${part}: named`, mui(part, `<${part} />`), [kind]);
  add(`${part}: renamed`, mui(`${part} as Part`, '<Part />'), [kind]);
  add(`${part}: default of its path`, draw(`import Part from '@mui/material/${part}';`, '<Part />'), [kind]);
  add(`${part}: namespace`, draw("import * as Mui from '@mui/material';", `<Mui.${part} />`), [kind]);
  add(
    `${part}: type-only import`,
    draw(`import type { ${part} } from '@mui/material'; declare const ${part}: () => null;`, `<${part} />`),
  );
  add(`${part}: in shared/ui`, mui(part, `<${part} />`), [], 'src/shared/ui/part');
  add(`${part}: in a desktop folder`, mui(part, `<${part} />`), [kind], 'src/widgets/desktop-shell/ui');
}
add('each element is counted', mui('TextField', '<><TextField /><TextField /></>'), ['mui-field', 'mui-field']);
add('an import with no element', "import { TextField } from '@mui/material'; export const A = TextField;");
add('a radio button alone', mui('Radio', '<Radio />'));

for (const props of ['select', 'select={true}', 'select={p.many}', 'select={p.many ? true : false}']) {
  add(`TextField ${props}`, mui('TextField', `<TextField ${props} />`), ['mui-select']);
}
for (const off of ['false', 'undefined', 'null', 'p.many ? false : undefined'])
  add(`TextField select={${off}}`, mui('TextField', `<TextField select={${off}} />`), ['mui-field']);
add(
  'a field in renderInput',
  mui('Autocomplete, TextField', '<Autocomplete renderInput={(q) => <TextField {...q} />} />'),
  ['mui-field'],
);
add('a search field is for search-input', mui('TextField', '<TextField type="search" />'));
add('a search field that is a list too', mui('TextField', '<TextField select type="search" />'));
add('a search field in slotProps', mui('TextField', "<TextField slotProps={{ htmlInput: { type: 'search' } }} />"));

for (const jsx of [
  '<select />',
  '<textarea />',
  '<input />',
  '<input type="text" />',
  '<input type="password" />',
  '<input type={p.type} />',
  "<input type={p.many ? 'checkbox' : 'text'} />",
  '<input {...p} />',
]) {
  add(`raw: ${jsx}`, draw('', jsx), ['raw-field']);
}
for (const tag of ['select', 'textarea', 'input'])
  add(`raw: component="${tag}"`, mui('Box', `<Box component="${tag}" />`), ['raw-field']);
add("raw: component={'select'}", mui('Box', "<Box component={'select' as const} />"), ['raw-field']);
add('raw: a search field by component', mui('Box', '<Box component="input" type="search" />'), ['raw-field']);
for (const type of [
  'file',
  'checkbox',
  'radio',
  'hidden',
  'range',
  'color',
  'button',
  'submit',
  'reset',
  'image',
  'search',
]) {
  add(`not a text field: type="${type}"`, draw('', `<input type="${type}" />`));
}
add('not a text field in capitals', draw('', '<input type="Checkbox" />'));
add('not a text field in a template', draw('', '<input type={`checkbox`} />'));
add('an input with no type', draw('', '<input type={undefined} />'), ['raw-field']);
add('not a text field on both sides', draw('', "<input type={p.many ? 'checkbox' : 'radio'} />"));
add('a component from a variable', mui('Box', '<Box component={p.tag} />'));
add('a component from a condition', mui('Box', "<Box component={p.many ? 'select' : 'input'} />"));
add('raw: in shared/ui', draw('', '<select />'), [], 'src/shared/ui/part');

const SECTION =
  "import { Autocomplete, Box, Paper, Stack, Typography } from '@mui/material'; import { InputBase } from '@/shared/ui/InputBase'; import { MultiSelect as Many } from '@/shared/ui/MultiSelect'; import { FormSection as Section } from '@/shared/ui/form-section'; import * as UI from '@/shared/ui';";
const HEADING = '<Typography component="h3">Owner</Typography>';
const section = (open, inside, close = open) => draw(SECTION, `<${open}>${inside}</${close}>`);
const TWO = '<InputBase /><Many />';
for (const block of ['Box', 'Stack', 'Paper', 'section'])
  add(`a section of ${block}`, section(block, HEADING + TWO), ['form-section-copy']);
for (const level of ['h2', 'h4']) {
  add(`a heading ${level}`, section('Box', HEADING.replace('h3', level) + TWO), ['form-section-copy']);
}
add(
  'fields in a condition and a callback',
  section('Box', `${HEADING}{p.open && <InputBase />}{p.rows.map((row) => <Autocomplete key={row} />)}`),
  ['form-section-copy'],
);
add(
  'MUI fields count for themselves too',
  mui('Box, TextField, Typography', `<Box>${HEADING}<TextField /><TextField /></Box>`),
  ['mui-field', 'mui-field', 'form-section-copy'],
);
add('a comment before the heading', section('Box', `{/* the owner */}${HEADING}${TWO}`), ['form-section-copy']);
add('a heading in a template', section('Box', HEADING.replace('"h3"', '{`h3`}') + TWO), ['form-section-copy']);
add('shared fields of a namespace', section('Box', `${HEADING}<UI.InputBase /><UI.SingleSelect />`), [
  'form-section-copy',
]);
for (const part of ['Section', 'UI.FormSection'])
  add(`fields in ${part}`, section('Paper', `${HEADING}<${part} title="A">${TWO}</${part}>`));
add('one field beside a FormSection', section('Box', `${HEADING}<InputBase /><Section>${TWO}</Section>`));
add('two fields beside a FormSection', section('Box', `${HEADING}${TWO}<Section>${TWO}</Section>`), [
  'form-section-copy',
]);
add('a section in a block with a heading', section('Box', `${HEADING}<Box>${HEADING}${TWO}</Box>`), [
  'form-section-copy',
]);
add('two sections in a block', section('Box', HEADING + `<Box>${HEADING}${TWO}</Box>`.repeat(2)), [
  'form-section-copy',
  'form-section-copy',
]);
add('inner blocks with one field each', section('Box', HEADING + `<Box>${HEADING}<InputBase /></Box>`.repeat(2)), [
  'form-section-copy',
]);
add('one field is not a section', section('Box', `${HEADING}<InputBase />`));
add('a list item is not a section', section('Box component="li"', HEADING + TWO, 'Box'));
add('a page title is not a section heading', section('Box', HEADING.replace('h3', 'h1') + TWO));
add('a heading that is not first', section('Box', `<InputBase />${HEADING}<Many />`));
add('a heading in a condition', section('Box', `{p.open && ${HEADING}}${TWO}`));
add('no heading', section('Box', TWO));
add(
  'a type-only shared import',
  draw(
    "import { Box, Typography } from '@mui/material'; import type { InputBase } from '@/shared/ui/InputBase';",
    `<Box>${HEADING}<InputBase /><InputBase /></Box>`,
  ),
);
add(
  'a type in a shared import',
  draw(
    "import { Box, Typography } from '@mui/material'; import { type InputBase } from '@/shared/ui/InputBase';",
    `<Box>${HEADING}<InputBase /><InputBase /></Box>`,
  ),
);
add('a section in shared/ui', section('Box', HEADING + TWO), [], 'src/shared/ui/form-section');

let results;

beforeAll(() => {
  const root = mkdtempSync(join(tmpdir(), 'form-part-'));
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
  if (run.error) throw run.error;
  if (run.status !== 0 && run.status !== 1) throw new Error(`oxlint exited ${run.status}: ${run.stderr}`);
  const report = JSON.parse(run.stdout || 'null');
  if (!Array.isArray(report?.diagnostics)) throw new Error(`oxlint gave no report: ${run.stderr}`);
  results = CASES.map(() => []);
  for (const { message, filename } of report.diagnostics) {
    const kind = KINDS.find((name) => message.startsWith(`[${name}] R-T17: `));
    if (kind) results[Number(/Case(\d+)/.exec(filename)[1])].push(kind);
  }
  // One oxlint run over every case; under load it takes longer than vitest's 10 s hook default.
}, 120_000);

describe('elitea/form-part', () => {
  it.each(CASES.map(([name, , , kinds], i) => ({ name, kinds, i })))('$name', ({ kinds, i }) => {
    expect(results[i].toSorted()).toEqual(kinds.toSorted());
  });
});

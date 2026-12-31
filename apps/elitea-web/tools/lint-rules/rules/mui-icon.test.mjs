/**
 * Table test for elitea/mui-icon (ADR-0062 Amendment 4, item 3). Each case is a
 * file linted by the real oxlint with scripts/style-ratchet.oxlintrc.json, so
 * the AST and the overrides are oxlint's own.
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
const FOO = 'src/features/foo/ui';

const CLOSE = '[mui-icon] Close → CloseIcon from shared/ui/icons/close-icon';
const DELETE = '[mui-icon] Delete → DeleteIcon from shared/ui/icons/delete-icon';
const noPair = (name) => `[mui-icon] ${name} has no pair in shared/ui/icons: add the icon to shared/ui/icons and its row to mui-pairs.json there`;
const WHOLE = '[mui-icon] all of @mui/icons-material at once: take each icon from shared/ui/icons';

/** [name, source, folder, messages] */
const CASES = [
  ['a pair', "import CloseIcon from '@mui/icons-material/Close';", FOO, [CLOSE]],
  ['a pair turned right', "import A from '@mui/icons-material/ExpandMore';", FOO, ['[mui-icon] ExpandMore → ArrowRightIcon from shared/ui/icons/arrow-right-icon, turned 90°']],
  ['a pair turned left', "import A from '@mui/icons-material/ArrowUpward';", FOO, ['[mui-icon] ArrowUpward → ArrowForwardIcon from shared/ui/icons/arrow-forward-icon, turned -90°']],
  ['no pair', "import A from '@mui/icons-material/MoreVert';", FOO, [noPair('MoreVert')]],
  ['two icons', "import A from '@mui/icons-material/Close';\nimport B from '@mui/icons-material/MoreVert';", FOO, [CLOSE, noPair('MoreVert')]],
  ['the barrel, each icon', "import { Close, Delete as Bin, type MoreVert } from '@mui/icons-material';", FOO, [CLOSE, DELETE]],
  ['the whole barrel', "import * as Icons from '@mui/icons-material';", FOO, [WHOLE]],
  ['a namespace of one icon', "import * as Close from '@mui/icons-material/Close';", FOO, [CLOSE]],
  ['a re-export of one icon', "export { default as CloseIcon } from '@mui/icons-material/Close';", FOO, [CLOSE]],
  ['a re-export through the barrel', "export { Close as Cross, Delete } from '@mui/icons-material';", FOO, [CLOSE, DELETE]],
  ['a re-export of the whole barrel', "export * from '@mui/icons-material';", FOO, [WHOLE]],
  ['a re-export of all of one icon', "export * from '@mui/icons-material/Close';", FOO, [CLOSE]],
  ['shared/ui is counted', "import A from '@mui/icons-material/Close';", 'src/shared/ui/foo', [CLOSE]],
  ['the desktop shell is counted', "import A from '@mui/icons-material/Close';", 'src/widgets/desktop-shell/ui', [CLOSE]],
  ['a type-only import', "import type A from '@mui/icons-material/Close';\nexport type T = typeof A;", FOO, []],
  ['type-only names of the barrel', "import { type Close } from '@mui/icons-material';\nexport type T = typeof Close;", FOO, []],
  ['a type-only re-export', "export type { Close } from '@mui/icons-material';\nexport type * from '@mui/icons-material/Delete';", FOO, []],
  ['an icon of the set', "import { CloseIcon } from '@/shared/ui/icons/close-icon';\nexport { CloseIcon };", FOO, []],
  ['a helper of the package is not an icon', "import createSvgIcon from '@mui/icons-material/utils/createSvgIcon';\nexport { createSvgIcon };", FOO, []],
  ['the type of an icon, with no type keyword', "import { SvgIconComponent } from '@mui/icons-material';\nexport const a = {} as { icon: SvgIconComponent };", FOO, []],
  ['a default beside named icons of the barrel', "import Every, { Close, Delete } from '@mui/icons-material';\nexport { Every, Close, Delete };", FOO, [CLOSE, DELETE]],
  ['an import with no name', "import '@mui/icons-material/Close';", FOO, []],
  ['another package with the same start', "import A from '@mui/icons-material-extra/Close';\nexport { A };", FOO, []],
  // Known limit: a dynamic import is not seen.
  ['a dynamic import is not seen', "export const load = () => import('@mui/icons-material/Close');", FOO, []],
];

let results;

beforeAll(() => {
  const root = mkdtempSync(join(tmpdir(), 'mui-icon-'));
  CASES.forEach(([, source, folder], i) => {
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
  for (const { filename, message } of report.diagnostics) results[Number(/Case(\d+)/.exec(filename)[1])].push(message);
}, 120_000);

describe('mui icon', () => {
  CASES.forEach(([name, , , messages], i) => {
    it(name, () => expect(results[i].toSorted()).toEqual(messages.toSorted()));
  });
});

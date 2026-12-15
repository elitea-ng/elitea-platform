/**
 * No e2e spec opens a MUI `Select` with `.click()` (#3158, #3156).
 *
 * ## The defect this keeps out
 *
 * MUI 9's `Select` opens on the trigger's mousedown and arms an "opening
 * mouseup" selection: a mouseup that arrives later than 200 ms clicks whichever
 * option sits under the pointer and closes the menu. Playwright's `click()`
 * sends the mouseup only after the page has processed the mousedown, so on a
 * loaded runner the gap passes 200 ms and the test's next option click has
 * nothing to land on. `openMuiSelect` in `e2e/fixtures/muiSelect.ts` opens the
 * Select from the keyboard instead (focus, Enter, wait for the listbox).
 *
 * ## The rule
 *
 * Under `e2e/` (every folder; `.ts`, `.tsx`, `.js`, `.mjs`), a click on a locator that carries the
 * `combobox` role is a failure. That covers a chained
 * `getByRole('combobox', ...).click()` (or `locator('[role=combobox]')`), a
 * variable declared from one, a helper function that returns one, and a `Locator` parameter named like a select (`select`,
 * `picker`, `dropdown`, `combobox`) in a file that uses the role. A click on a Select reached any other way (a test id on the root) is out of the rule's sight. A `Select` and an `Autocomplete` both
 * expose that role and only the `Select` has the race, so a click that is
 * right (an `Autocomplete` opens by click and has no opening-mouseup path; a
 * spec may pin the mouse path on purpose) says so with
 * `// mui-select-click-ok: <why>` on the click's line, the line above it, or the line above its statement.
 * Cases below run the rule against the shapes the specs had before the
 * conversion, so it cannot pass by finding nothing.
 */
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, relative, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

const E2E_DIR = join(dirname(fileURLToPath(import.meta.url)), '..', 'e2e');

const MARKER = 'mui-select-click-ok:';

const COMBOBOX = String.raw`(?:getByRole\(\s*['"]combobox['"]|locator\(\s*['"][^'"]*role=['"]?combobox)`;

/** Every `.ts`, `.tsx`, `.js` and `.mjs` file under `dir`, as paths relative to `base`, with `/` separators. */
function filesUnder(dir, base = dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return filesUnder(path, base);
    return /\.(?:tsx?|m?js)$/.test(entry.name) ? [relative(base, path).split(sep).join('/')] : [];
  });
}

/**
 * `source` with every comment blanked (same length, newlines kept). Strings and template literals are skipped, so a
 * glob such as `'**\/*.png'` does not open a comment, and a trailing `// ...` on a code line is blanked too.
 */
function blankComments(source) {
  const out = source.split('');
  const blank = (from, to) => {
    for (let k = from; k < to; k += 1) if (out[k] !== '\n') out[k] = ' ';
  };
  let i = 0;
  while (i < source.length) {
    const ch = source[i];
    const next = source[i + 1];
    if (ch === '/' && next === '/') {
      const end = source.indexOf('\n', i);
      const stop = end === -1 ? source.length : end;
      blank(i, stop);
      i = stop;
    } else if (ch === '/' && next === '*') {
      const end = source.indexOf('*/', i + 2);
      const stop = end === -1 ? source.length : end + 2;
      blank(i, stop);
      i = stop;
    } else if (ch === '"' || ch === "'" || ch === '`') {
      let j = i + 1;
      while (j < source.length && source[j] !== ch && (ch === '`' || source[j] !== '\n')) j += source[j] === '\\' ? 2 : 1;
      i = j + 1;
    } else {
      i += 1;
    }
  }
  return out.join('');
}

const lineOf = (text, index) => text.slice(0, index).split('\n').length;

/** The line where the statement holding `index` starts: after the last `;`, `{` or `}` before it. */
function statementStartLine(code, index) {
  let start = Math.max(code.lastIndexOf(';', index), code.lastIndexOf('{', index), code.lastIndexOf('}', index)) + 1;
  while (start < index && /\s/.test(code[start])) start += 1;
  return lineOf(code, start);
}

/**
 * The 1-based lines of every click on a combobox locator in `source` that has no `mui-select-click-ok:` marker on its
 * own line, the line above it, or the line above the statement it ends.
 */
export function comboboxClicks(source) {
  const code = blankComments(source);
  const lines = source.split('\n');
  const hits = new Map();
  const consider = (index) => hits.set(lineOf(code, index), statementStartLine(code, index));

  // A chained click: `...getByRole('combobox', ...)....click(` in one statement.
  for (const m of code.matchAll(new RegExp(`${COMBOBOX}[^;]*?\\.click\\(`, 'g'))) {
    consider(m.index + m[0].lastIndexOf('.click('));
  }

  // Names that stand for a combobox locator: a variable declared from one, a function returning one, or (in a file
  // that uses the role) a parameter typed `Locator`. Names are matched file-wide, not per scope: a name reused for
  // something else in another test takes the marker.
  const names = new Set();
  for (const m of code.matchAll(new RegExp(`(?:const|let)\\s+(\\w+)\\s*=\\s*[^;]*?${COMBOBOX}`, 'g'))) names.add(m[1]);
  for (const m of code.matchAll(new RegExp(`function\\s+(\\w+)\\([^)]*\\)[^{]*\\{\\s*return[^;]*?${COMBOBOX}`, 'g'))) names.add(m[1]);
  if (new RegExp(COMBOBOX).test(code)) for (const m of code.matchAll(/\b(\w*(?:select|combobox|picker|dropdown)\w*)\s*:\s*Locator\b/gi)) names.add(m[1]);
  for (const name of names) {
    for (const m of code.matchAll(new RegExp(`\\b${name}(?:\\([^)]*\\))?(?:\\.\\w+\\([^)]*\\))*\\.click\\(`, 'g'))) {
      consider(m.index + m[0].lastIndexOf('.click('));
    }
  }

  const marked = (n) => (lines[n - 1] ?? '').includes(MARKER);
  return [...hits]
    .filter(([line, start]) => !marked(line) && !marked(line - 1) && !marked(start - 1))
    .map(([line]) => line)
    .sort((x, y) => x - y);
}

describe('e2e specs never open a MUI Select with .click() (#3158)', () => {
  it('flags the shapes the specs had before openMuiSelect', () => {
    expect(comboboxClicks(`await dialog.getByRole('combobox', { name: /roles/i }).click();`)).toEqual([1]);
    expect(comboboxClicks(`await page.getByTestId('x')\n  .getByRole('combobox')\n  .click();`)).toEqual([3]);
    expect(comboboxClicks(`const picker = pane.getByRole('combobox').first();\nawait expect(picker).toBeVisible();\nawait picker.click();`)).toEqual([3]);
    expect(comboboxClicks(`function typeSelect(card) {\n  return card.getByRole('combobox', { name: 'Type' }).nth(1);\n}\nawait typeSelect(card).click();`)).toEqual([4]);
  });

  it('accepts openMuiSelect, other roles, comments, and a marked click', () => {
    expect(comboboxClicks(`await openMuiSelect(dialog.getByRole('combobox'));`)).toEqual([]);
    expect(comboboxClicks(`await dialog.getByRole('button').click();`)).toEqual([]);
    expect(comboboxClicks(`// await dialog.getByRole('combobox').click();`)).toEqual([]);
    expect(comboboxClicks(`const box = page.getByRole('combobox', { name: 'Tags' });\nawait box.fill('a');`)).toEqual([]);
    expect(comboboxClicks(`// ${MARKER} Autocomplete\nawait page.getByTestId('x')\n  .getByRole('combobox')\n  .click();`)).toEqual([]);
    expect(comboboxClicks(`await page.route('**/*.png', r);\nawait a.getByRole('combobox').click();`)).toEqual([2]);
    expect(comboboxClicks(`async function pick(select: Locator) {\n  await select.click();\n}\nawait pick(page.getByRole('combobox'));`)).toEqual([2]);
    expect(comboboxClicks(`// ${MARKER} Autocomplete\nawait box2.getByRole('combobox').click();`)).toEqual([]);
    expect(comboboxClicks(`await a.getByRole('combobox').click(); // ${MARKER} Autocomplete`)).toEqual([]);
  });

  it('finds no unmarked combobox click under e2e/', () => {
    const offenders = filesUnder(E2E_DIR).flatMap((file) => {
      if (file === 'fixtures/muiSelect.ts') return [];
      return comboboxClicks(readFileSync(join(E2E_DIR, file), 'utf8')).map((line) => `${file}:${line}`);
    });
    expect(
      offenders,
      'open a MUI Select with openMuiSelect (e2e/fixtures/muiSelect.ts); if the combobox is an Autocomplete, or the spec pins the mouse path, add `// mui-select-click-ok: <why>`',
    ).toEqual([]);
  });
});

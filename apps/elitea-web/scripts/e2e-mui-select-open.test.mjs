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
 * Under `e2e/` (every folder, `.ts`), a click on a locator that carries the
 * `combobox` role is a failure. That covers a chained
 * `getByRole('combobox', ...).click()`, a variable declared from one, and a
 * helper function that returns one. A `Select` and an `Autocomplete` both
 * expose that role and only the `Select` has the race, so a click that is
 * right (an `Autocomplete` opens by click and has no opening-mouseup path; a
 * spec may pin the mouse path on purpose) says so with
 * `// mui-select-click-ok: <why>` on the click's line or the line above.
 * Cases below run the rule against the shapes the specs had before the
 * conversion, so it cannot pass by finding nothing.
 */
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, relative, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

const E2E_DIR = join(dirname(fileURLToPath(import.meta.url)), '..', 'e2e');

const MARKER = 'mui-select-click-ok:';

const COMBOBOX = String.raw`getByRole\(\s*['"]combobox['"]`;

/** Every `.ts` file under `dir`, as paths relative to `base`, with `/` separators. */
function filesUnder(dir, base = dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return filesUnder(path, base);
    return entry.name.endsWith('.ts') ? [relative(base, path).split(sep).join('/')] : [];
  });
}

/** `source` with whole-line `//` comments and `/* *\/` blocks blanked (same length, newlines kept). */
function blankComments(source) {
  const blank = (text) => text.replace(/[^\n]/g, ' ');
  return source
    .replace(/\/\*[\s\S]*?\*\//g, blank)
    .replace(/^[ \t]*\/\/.*$/gm, blank);
}

const lineOf = (text, index) => text.slice(0, index).split('\n').length;

/**
 * The 1-based lines of every click on a combobox locator in `source` that
 * has no `mui-select-click-ok:` marker on its own line or the line above.
 */
export function comboboxClicks(source) {
  const code = blankComments(source);
  const lines = source.split('\n');
  const hits = new Set();
  const consider = (index) => hits.add(lineOf(code, index));

  // A chained click: `...getByRole('combobox', ...)....click(` in one statement.
  for (const m of code.matchAll(new RegExp(`${COMBOBOX}[^;]*?\\.click\\(`, 'g'))) {
    consider(m.index + m[0].lastIndexOf('.click('));
  }

  // Names that stand for a combobox locator: a variable declared from one, or a function returning one.
  const names = new Set();
  for (const m of code.matchAll(new RegExp(`(?:const|let)\\s+(\\w+)\\s*=\\s*[^;]*?${COMBOBOX}`, 'g'))) names.add(m[1]);
  for (const m of code.matchAll(new RegExp(`function\\s+(\\w+)\\([^)]*\\)[^{]*\\{\\s*return[^;]*?${COMBOBOX}`, 'g'))) names.add(m[1]);
  for (const name of names) {
    for (const m of code.matchAll(new RegExp(`\\b${name}(?:\\([^)]*\\))?(?:\\.\\w+\\([^)]*\\))*\\.click\\(`, 'g'))) {
      consider(m.index + m[0].lastIndexOf('.click('));
    }
  }

  return [...hits]
    .filter((line) => !lines[line - 1].includes(MARKER) && !(lines[line - 2] ?? '').includes(MARKER))
    .sort((a, b) => a - b);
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

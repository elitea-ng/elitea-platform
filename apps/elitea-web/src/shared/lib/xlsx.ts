/**
 * The smallest `.xlsx` that Excel, Numbers and LibreOffice all open, written on
 * `jszip`, which the app already ships. The table canvas export
 * (`features/chat-messages`) and the evaluation run export use it, so there is
 * one workbook writer and no spreadsheet dependency.
 *
 * A text cell is an inline string: a version number stays text. A cell that is
 * a `number` is a number, so a reader can sum it. There is no style, no shared
 * string table and no formula.
 *
 * This module writes what it is given. A caller with text that is not its own
 * passes it through `guardFormula` first (`guardedWorkbookBlob` does).
 */
import JSZip from 'jszip';

import { guardFormula } from './formulaGuard';

export type SheetCell = string | number | undefined;

export interface Sheet {
  /** What the tab says. The writer makes it a name that Excel accepts. */
  readonly name: string;
  readonly rows: readonly (readonly SheetCell[])[];
}

/** Excel refuses a file with a longer cell. */
const MAX_CELL_LENGTH = 32_767;
const CUT_MARK = ' […]';

/** `0 → A`, `25 → Z`, `26 → AA` — a spreadsheet column name. */
export function columnName(index: number): string {
  let name = '';
  let n = index;
  while (n >= 0) {
    name = String.fromCharCode(65 + (n % 26)) + name;
    n = Math.floor(n / 26) - 1;
  }
  return name;
}

const MAX_SHEET_NAME = 31;

/** Excel refuses a file with a name that is long, repeated (in any case), or has `[ ] : * ? / \`: a translation can be. */
function sheetNames(sheets: readonly Sheet[]): readonly string[] {
  const taken = new Set<string>();
  return sheets.map((sheet, index) => {
    const clean = sheet.name.replaceAll(/[[\]:*?/\\]/g, ' ').replaceAll(/^'+|'+$/g, '').trim();
    let name = clean.slice(0, MAX_SHEET_NAME);
    if (name === '' || taken.has(name.toLowerCase())) {
      const suffix = ` ${String(index + 1)}`;
      name = `${clean.slice(0, MAX_SHEET_NAME - suffix.length)}${suffix}`.trim();
    }
    taken.add(name.toLowerCase());
    return name;
  });
}

/** A code point that XML 1.0 allows. One other character makes the whole file unreadable. */
function isXmlChar(char: string): boolean {
  const code = char.codePointAt(0) ?? 0;
  if (code < 0x20) return code === 0x09 || code === 0x0a || code === 0x0d;
  return !(code >= 0xd800 && code <= 0xdfff) && code !== 0xfffe && code !== 0xffff;
}

/** XML text escaping. `&` first, or it would escape the escapes. */
function xml(value: string): string {
  return Array.from(value)
    .filter(isXmlChar)
    .join('')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&apos;')
    .replaceAll('\r', '&#13;');
}

function cellXml(cell: SheetCell, ref: string): string {
  if (cell === undefined) return '';
  if (typeof cell === 'number' && Number.isFinite(cell)) return `<c r="${ref}"><v>${String(cell)}</v></c>`;
  return `<c r="${ref}" t="inlineStr"><is><t xml:space="preserve">${xml(String(cell))}</t></is></c>`;
}

/** The part of the workbook that carries one sheet's data. */
export function sheetXml(rows: Sheet['rows']): string {
  const body = rows
    .map((row, index) => {
      const number = String(index + 1);
      return `<row r="${number}">${row.map((cell, column) => cellXml(cell, `${columnName(column)}${number}`)).join('')}</row>`;
    })
    .join('');
  return (
    `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
    `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>${body}</sheetData></worksheet>`
  );
}

const HEAD = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`;
const OFFICE = 'http://schemas.openxmlformats.org/officeDocument/2006/relationships';
const PACKAGE = 'http://schemas.openxmlformats.org/package/2006';
const SPREADSHEET = 'application/vnd.openxmlformats-officedocument.spreadsheetml';

export const XLSX_MIME = `${SPREADSHEET}.sheet`;

/** The whole `.xlsx`, as a blob ready to save. The cells are written verbatim. */
export async function workbookBlob(sheets: readonly Sheet[]): Promise<Blob> {
  const names = sheetNames(sheets);
  const parts = sheets.map((sheet, index) => ({ sheet, name: names[index] ?? '', number: String(index + 1) }));
  const zip = new JSZip();
  zip.file(
    '[Content_Types].xml',
    `${HEAD}<Types xmlns="${PACKAGE}/content-types">` +
      `<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
      `<Default Extension="xml" ContentType="application/xml"/>` +
      `<Override PartName="/xl/workbook.xml" ContentType="${SPREADSHEET}.sheet.main+xml"/>` +
      parts
        .map(({ number }) => `<Override PartName="/xl/worksheets/sheet${number}.xml" ContentType="${SPREADSHEET}.worksheet+xml"/>`)
        .join('') +
      `</Types>`,
  );
  zip.file(
    '_rels/.rels',
    `${HEAD}<Relationships xmlns="${PACKAGE}/relationships"><Relationship Id="rId1" Type="${OFFICE}/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
  );
  zip.file(
    'xl/workbook.xml',
    `${HEAD}<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="${OFFICE}"><sheets>` +
      parts.map(({ name, number }) => `<sheet name="${xml(name)}" sheetId="${number}" r:id="rId${number}"/>`).join('') +
      `</sheets></workbook>`,
  );
  zip.file(
    'xl/_rels/workbook.xml.rels',
    `${HEAD}<Relationships xmlns="${PACKAGE}/relationships">` +
      parts
        .map(({ number }) => `<Relationship Id="rId${number}" Type="${OFFICE}/worksheet" Target="worksheets/sheet${number}.xml"/>`)
        .join('') +
      `</Relationships>`,
  );
  for (const { sheet, number } of parts) zip.file(`xl/worksheets/sheet${number}.xml`, sheetXml(sheet.rows));
  return zip.generateAsync({ type: 'blob', mimeType: XLSX_MIME });
}

/** A text that is safe in a cell: no formula, and not longer than Excel reads. */
function safeCell(cell: SheetCell): SheetCell {
  if (typeof cell !== 'string') return cell;
  const guarded = guardFormula(cell);
  return guarded.length <= MAX_CELL_LENGTH ? guarded : `${guarded.slice(0, MAX_CELL_LENGTH - CUT_MARK.length)}${CUT_MARK}`;
}

/** The workbook of data the app did not write itself: every text cell is guarded. */
export async function guardedWorkbookBlob(sheets: readonly Sheet[]): Promise<Blob> {
  return workbookBlob(sheets.map((sheet) => ({ name: sheet.name, rows: sheet.rows.map((row) => row.map(safeCell)) })));
}

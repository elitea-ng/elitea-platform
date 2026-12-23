/**
 * Taking a table canvas out of the app as a file — CSV and XLSX.
 *
 * ── WHY THIS IS HAND-BUILT AND NOT A LIBRARY ──────────────────────────────
 * The reference's export footer ran on `excellentexport`, which reads a
 * RENDERED `<table>` out of the DOM and hands it to the browser. Neither that
 * package nor any other spreadsheet writer is a dependency here, and adding
 * one is a decision with a gate attached (`scripts/check-budgets.mjs` for the
 * source budgets, `scripts/check-bundle-budget.mjs` for what ships). It is
 * also not needed: `jszip` is ALREADY a direct dependency of this app (the
 * artifact download path uses it), and an `.xlsx` file is a zip of XML parts.
 * So the workbook is written by hand (`shared/lib/xlsx`, which the evaluation
 * run export uses too), from the table's own model rather than from a DOM node — which is the better source anyway, since a virtualised grid
 * does not have every row in the DOM to read.
 *
 * The workbook is deliberately the SMALLEST one Excel, Numbers and LibreOffice
 * all open: five parts, one sheet, every cell an inline string. No shared
 * string table (its only benefit is size on a table with heavy repetition),
 * no styles part (a canvas table carries no formatting), no calc chain (there
 * are no formulas). Every cell is written as `t="inlineStr"` — including one
 * that looks like a number, because the table model holds text and a writer
 * that guessed at types would silently reformat a part number or a version
 * string.
 *
 * ── WHAT IS NOT DONE, STATED ──────────────────────────────────────────────
 * A cell whose text begins `=`, `+`, `-` or `@` is written verbatim, and a
 * spreadsheet may treat it as a formula. It is left verbatim on purpose: the
 * app's own CSV/TSV import reads these files back, and a client-side escape
 * would make the export stop round-tripping through it. The same is true of
 * the reference's exporter.
 */
import { triggerBlobDownload } from '@/shared/lib/download';
import { workbookBlob } from '@/shared/lib/xlsx';

import type { MarkdownTableData } from './markdownTable';

/** The two formats the export control offers. */
export type TableExportFormat = 'csv' | 'xlsx';

/** One CSV field, quoted only when it has to be (RFC 4180). */
function csvField(value: string): string {
  return /[",\r\n]/.test(value) ? `"${value.replaceAll('"', '""')}"` : value;
}

/** The whole table as CSV, header row first, CRLF line endings (RFC 4180). */
export function tableToCsv({ headers, rows }: MarkdownTableData): string {
  const lines = [headers.map(csvField).join(',')];
  for (const row of rows) lines.push(headers.map((_, index) => csvField(row[index] ?? '')).join(','));
  return lines.join('\r\n');
}

/** The header row, then the rows padded to its width. */
function tableRows({ headers, rows }: MarkdownTableData): readonly (readonly string[])[] {
  return [headers, ...rows.map((row) => headers.map((_, column) => row[column] ?? ''))];
}

/** The whole `.xlsx`, as a blob ready to save. */
export async function tableToXlsxBlob(data: MarkdownTableData): Promise<Blob> {
  return workbookBlob([{ name: 'Table', rows: tableRows(data) }]);
}

/**
 * Saves the table under `filename`.`format`.
 *
 * The file leaves through `shared/lib/download`'s `triggerBlobDownload`, the
 * one sanctioned blob→anchor primitive in this app, for the reason that module
 * documents: a `window.location` navigation can raise the SPA's own
 * `beforeunload` prompt, and the detached-anchor click never navigates.
 * The conversation export takes the same path.
 */
export async function exportTable(data: MarkdownTableData, format: TableExportFormat, filename = 'table'): Promise<void> {
  const blob =
    format === 'csv'
      ? new Blob([tableToCsv(data)], { type: 'text/csv;charset=utf-8' })
      : await tableToXlsxBlob(data);
  triggerBlobDownload(blob, `${filename}.${format}`);
}

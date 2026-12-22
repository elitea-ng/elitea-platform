import JSZip from 'jszip';
import { describe, expect, it } from 'vitest';

import { columnName, guardedWorkbookBlob, sheetXml, workbookBlob } from './xlsx';

async function partsOf(blob: Blob): Promise<JSZip> {
  return JSZip.loadAsync(await blob.arrayBuffer());
}

describe('columnName', () => {
  it('runs past Z the way a spreadsheet does', () => {
    expect([0, 1, 25, 26, 27, 51, 52].map(columnName)).toEqual(['A', 'B', 'Z', 'AA', 'AB', 'AZ', 'BA']);
  });
});

describe('sheetXml', () => {
  it('escapes the five XML characters instead of writing a broken part', () => {
    const xml = sheetXml([['a & b'], ['<tag>']]);
    expect(xml).toContain('a &amp; b');
    expect(xml).toContain('&lt;tag&gt;');
    expect(xml).not.toContain('<tag>');
  });

  it('writes text as an inline string and a number as a number', () => {
    const xml = sheetXml([['1.10', 1.5, undefined, 'last']]);
    expect(xml).toContain('<t xml:space="preserve">1.10</t>');
    expect(xml).toContain('<c r="B1"><v>1.5</v></c>');
    expect(xml).not.toContain('r="C1"');
    expect(xml).toContain('r="D1"');
  });

  it('drops the control characters that make the whole file unreadable', () => {
    expect(sheetXml([['a\u0000b\u001Bc\nd']])).toContain('>abc\nd<');
  });
});

describe('guardedWorkbookBlob', () => {
  it.each(['=HYPERLINK("http://x")', '+1', '-1', '@SUM(A1)', '\t=1', '\r=1'])('makes %j text and not a formula', async (text) => {
    const zip = await partsOf(await guardedWorkbookBlob([{ name: 'Results', rows: [[text]] }]));
    const sheet = await zip.file('xl/worksheets/sheet1.xml')?.async('string');
    expect(sheet).toContain('<t xml:space="preserve">&apos;');
  });

  it('leaves a negative number a number', async () => {
    const zip = await partsOf(await guardedWorkbookBlob([{ name: 'Results', rows: [[-1]] }]));
    expect(await zip.file('xl/worksheets/sheet1.xml')?.async('string')).toContain('<v>-1</v>');
  });

  it('cuts a text that is longer than a cell can hold, and says so', async () => {
    const zip = await partsOf(await guardedWorkbookBlob([{ name: 'Results', rows: [['x'.repeat(40_000)]] }]));
    const text = /preserve">([^<]*)</.exec((await zip.file('xl/worksheets/sheet1.xml')?.async('string')) ?? '')?.[1] ?? '';
    expect(text).toHaveLength(32_767);
    expect(text.endsWith('[…]')).toBe(true);
  });
});

describe('workbookBlob', () => {
  it('names every sheet in the parts a reader needs', async () => {
    const zip = await partsOf(await workbookBlob([{ name: 'One', rows: [] }, { name: 'Two & more', rows: [] }]));
    expect(zip.file('xl/worksheets/sheet2.xml')).not.toBeNull();
    expect(await zip.file('xl/workbook.xml')?.async('string')).toContain('name="Two &amp; more"');
    expect(await zip.file('[Content_Types].xml')?.async('string')).toContain('/xl/worksheets/sheet2.xml');
    expect(await zip.file('xl/_rels/workbook.xml.rels')?.async('string')).toContain('worksheets/sheet2.xml');
  });

  it('makes a translated name one that Excel accepts', async () => {
    const long = 'Verbrauch nach Modell und Anbieter';
    const zip = await partsOf(await workbookBlob([long, long, 'a/b [c]', 'A b  c'].map((name) => ({ name, rows: [] }))));
    const names = [...((await zip.file('xl/workbook.xml')?.async('string')) ?? '').matchAll(/sheet name="([^"]*)"/g)].map((match) => match[1] ?? '');
    expect(names).toHaveLength(4);
    expect(new Set(names.map((name) => name.toLowerCase())).size).toBe(4);
    expect(names.every((name) => name !== '' && name.length <= 31 && !/[[\]:*?/\\]/.test(name))).toBe(true);
  });
});

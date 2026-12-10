import { describe, expect, it } from 'vitest';

import {
  artifactImageBlob,
  artifactKindHasRenderedMode,
  artifactPreviewKind,
  canPreviewArtifact,
  isArtifactPreviewableSize,
  parseDataFile,
} from './artifactParsers';

describe('artifact parsers', () => {
  it('parses quoted CSV values, escaped quotes, and line endings', () => {
    expect(parseDataFile('name,note\r\nAlice,"hello, world"\r\nBob,"said ""yes"""', 'csv')).toEqual({
      headers: ['name', 'note'],
      rows: [
        ['Alice', 'hello, world'],
        ['Bob', 'said "yes"'],
      ],
    });
  });

  it('parses TSV and empty content', () => {
    expect(parseDataFile('name\tage\nAda\t36', 'tsv')).toEqual({
      headers: ['name', 'age'],
      rows: [['Ada', '36']],
    });
    expect(parseDataFile('  ', 'csv')).toEqual({ headers: [], rows: [] });
  });

  it.each([
    ['README.md', 'markdown'],
    ['table.csv', 'csv'],
    ['table.tsv', 'tsv'],
    ['flow.mmd', 'mermaid'],
    ['photo.PNG', 'image'],
    ['data.json', 'text'],
    ['report.docx', 'docx'],
    // issue 3386: binary Word 97-2003 has no browser parser, so it is its own download-only kind.
    ['legacy.doc', 'doc'],
    // issue 3377: HTML is a rendered kind, shown in the sandboxed frame.
    ['page.html', 'html'],
    ['site/INDEX.HTM', 'html'],
    // issue 3379: MDX renders as Markdown (never run).
    ['guide.mdx', 'mdx'],
    // issue 3387: extensionless documentation names are Markdown, as in the legacy UI.
    ['README', 'markdown'],
    ['docs/readme', 'markdown'],
    ['CHANGELOG', 'markdown'],
    ['Changes', 'markdown'],
    ['HISTORY', 'markdown'],
    ['NEWS', 'markdown'],
    ['TODO', 'markdown'],
    ['readme.txt', 'text'],
    ['release.changelog', 'text'],
    ['NOTICE', 'text'],
    ['report.pdf', 'pdf'],
    ['scans/REPORT.PDF', 'pdf'],
    ['diagram.SVG', 'image'],
    ['archive.zip', 'unsupported'],
    ['LICENSE', 'text'],
    ['Dockerfile', 'text'],
    ['.gitignore', 'text'],
    ['worker.rb', 'text'],
    ['server.rs', 'text'],
    ['index.php', 'text'],
    ['main.cpp', 'text'],
    ['app.toml', 'text'],
    ['config.ini', 'text'],
    ['deploy.log', 'text'],
    ['setup.ps1', 'text'],
  ] as const)('classifies %s as %s', (filename, expected) => {
    expect(artifactPreviewKind(filename)).toBe(expected);
  });

  describe('artifactImageBlob', () => {
    it('types an untyped SVG so an <img> shows it, and keeps a typed image as it is', () => {
      const untyped = new Blob(['<svg/>'], { type: 'application/octet-stream' });
      expect(artifactImageBlob(untyped, 'icons/Logo.SVG').type).toBe('image/svg+xml');
      expect(artifactImageBlob(new Blob(['x']), 'photo.jpg').type).toBe('image/jpeg');
      const typed = new Blob(['x'], { type: 'image/png' });
      expect(artifactImageBlob(typed, 'photo.svg')).toBe(typed);
      expect(artifactImageBlob(untyped, 'notes.txt')).toBe(untyped);
    });
  });

  describe('isArtifactPreviewableSize', () => {
    it('lets a docx over the 2MB text limit preview, up to its own 10MB cap', () => {
      expect(isArtifactPreviewableSize(5 * 1024 * 1024, 'docx')).toBe(true);
      expect(isArtifactPreviewableSize(10 * 1024 * 1024, 'docx')).toBe(true);
      expect(isArtifactPreviewableSize(10 * 1024 * 1024 + 1, 'docx')).toBe(false);
    });
    it('allows an unknown size to be permissive', () => {
      expect(isArtifactPreviewableSize(undefined, 'text')).toBe(true);
    });
    it('rejects files over the 2MB preview limit', () => {
      expect(isArtifactPreviewableSize(2 * 1024 * 1024 + 1, 'text')).toBe(false);
      expect(isArtifactPreviewableSize(2 * 1024 * 1024, 'text')).toBe(true);
    });
  });

  describe('artifactKindHasRenderedMode', () => {
    it.each(['markdown', 'mdx', 'csv', 'tsv', 'mermaid', 'html'] as const)('gives %s a Rendered view', (kind) => {
      expect(artifactKindHasRenderedMode(kind)).toBe(true);
    });
    it.each(['text', 'image', 'pdf', 'docx', 'doc', 'unsupported'] as const)('gives %s no Rendered toggle', (kind) => {
      expect(artifactKindHasRenderedMode(kind)).toBe(false);
    });
  });

  describe('canPreviewArtifact', () => {
    it.each([
      ['notes.txt', 10, true],
      ['README', 10, true],
      ['page.html', 10, true],
      ['guide.mdx', 10, true],
      ['flow.mmd', 10, true],
      ['photo.png', 10, true],
      ['report.pdf', 10, true],
      ['report.docx', 5 * 1024 * 1024, true],
      ['report.docx', 11 * 1024 * 1024, false],
      ['legacy.doc', 10, false],
      ['archive.zip', 10, false],
      ['big.txt', 3 * 1024 * 1024, false],
      ['unknown-size.md', undefined, true],
    ] as const)('%s (%s bytes) previews: %s', (filename, size, expected) => {
      expect(canPreviewArtifact(filename, size)).toBe(expected);
    });
  });
});

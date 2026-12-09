import { describe, expect, it } from 'vitest';

import { getFileTypeName } from './fileTypeName';

/* issue 3388 — a name that starts with a dot read "Unknown": the leading dot
 * was treated as "no extension". The baseline treats only "no dot" and a
 * trailing dot that way. */
describe('getFileTypeName', () => {
  it.each([
    ['.gitignore', 'Git Ignore'],
    ['.env', 'Environment'],
    ['.dockerignore', 'Docker Ignore'],
    ['.editorconfig', 'Editor Config'],
    ['.npmrc', 'NPM Config'],
  ])('names the dotfile %s as %s', (name, expected) => {
    expect(getFileTypeName(name)).toBe(expected);
  });

  it('names a compound dotfile by its first part, not its last', () => {
    expect(getFileTypeName('.env.local')).toBe('Environment');
    expect(getFileTypeName('.env.production')).toBe('Environment');
    expect(getFileTypeName('.eslintrc.json')).toBe('ESLint Config');
    expect(getFileTypeName('.DS_Store')).toBe('Unknown');
    expect(getFileTypeName('.settings.json')).toBe('JSON');
    expect(getFileTypeName('folder/.gitignore')).toBe('Git Ignore');
  });

  it('keeps the other names as the baseline reads them', () => {
    expect(getFileTypeName('a.txt')).toBe('Text');
    expect(getFileTypeName('Dockerfile')).toBe('Unknown');
    expect(getFileTypeName('README')).toBe('Unknown');
    expect(getFileTypeName('notes.')).toBe('Unknown');
    expect(getFileTypeName('archive.weird')).toBe('WEIRD');
  });
});

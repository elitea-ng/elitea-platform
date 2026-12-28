import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { LEGACY_ROLES } from '../tokens';

/**
 * The component overrides read a role, not the legacy id that the role
 * replaces (ADR-0062 stage 4). Check 10 of the theme gate does not count the
 * brand layer, so this test holds the folder. It also sees a read behind
 * `const { palette } = theme.vars`.
 */
const OVERRIDES = join(import.meta.dirname, '..', 'mui-overrides');
const LEGACY_IDS = Object.values(LEGACY_ROLES).flat();
const LEGACY_READ = new RegExp(`\\bpalette\\.(?:${LEGACY_IDS.map((id) => id.replaceAll('.', '\\.')).join('|')})(?![\\w.])`, 'g');

const legacyReads = (source: string): string[] => source.replace(/\/\*[\s\S]*?\*\/|\/\/.*$/gm, '').match(LEGACY_READ) ?? [];

describe('the component overrides and the legacy ids', () => {
  const files = readdirSync(OVERRIDES).filter((name) => /\.tsx?$/.test(name) && !name.includes('.test.'));

  it.each(files)('%s reads no legacy id that has a role', (name) => {
    expect(legacyReads(readFileSync(join(OVERRIDES, name), 'utf8'))).toEqual([]);
  });

  it('sees a direct read and a destructured one, and leaves comments and longer ids alone', () => {
    expect(legacyReads('color: theme.vars.palette.text.secondary,')).toEqual(['palette.text.secondary']);
    expect(legacyReads('color: palette.border.lines,')).toEqual(['palette.border.lines']);
    expect(legacyReads('// palette.text.secondary')).toEqual([]);
    expect(legacyReads('/* palette.error.main */ palette.text.primaryish')).toEqual([]);
  });
});

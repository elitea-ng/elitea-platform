import { existsSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, resolve } from 'node:path';

import { describe, expect, it } from 'vitest';

import pairs from '../mui-pairs.json';

/**
 * The map that names the icon of this set for a MUI icon (ADR-0062 Amendment 4,
 * item 2). `elitea/mui-icon` puts its rows into the message of theme-gate check
 * 10, so a row with a wrong name sends an author to an icon that is not there.
 */
const rows = Object.entries(pairs as Record<string, { icon: string; rotate?: number }>);
const iconModules = new Set(
  Object.keys(import.meta.glob('../*.tsx')).map((path) => path.slice('../'.length, -'.tsx'.length)),
);
const MUI_ICONS = dirname(createRequire(import.meta.url).resolve('@mui/icons-material/package.json'));

describe('mui-pairs.json', () => {
  it('names an icon that the set has, in each row', () => {
    expect(rows.length).toBeGreaterThan(0);
    expect(rows.filter(([, { icon }]) => !iconModules.has(icon))).toEqual([]);
  });

  it('has a MUI icon as the key of each row', () => {
    expect(rows.filter(([name]) => !existsSync(resolve(MUI_ICONS, `${name}.mjs`)))).toEqual([]);
  });

  it('gives an angle to turned arrows only', () => {
    const turned = rows.filter(([, row]) => 'rotate' in row);
    expect(turned.filter(([, { icon }]) => !['arrow-right-icon', 'arrow-forward-icon'].includes(icon))).toEqual([]);
    expect(turned.filter(([, { rotate }]) => ![-90, 90, 180].includes(rotate ?? 0))).toEqual([]);
  });

  it('is sorted by the name of the MUI icon', () => {
    const names = rows.map(([name]) => name);
    expect(names).toEqual([...names].sort());
  });
});

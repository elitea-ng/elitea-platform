import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiChip } from '../mui-overrides/MuiChip';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';

const SCHEMES = ['light', 'dark'] as const;

/** Each colour, with the ids of its fill and of the label on it. A colour with a role reads the role. */
const COLORS = [
  ['primary', 'role.primary', 'primary.contrastText'],
  ['secondary', 'secondary.main', 'secondary.contrastText'],
  ['error', 'role.dangerFill', 'role.onDangerFill'],
  ['warning', 'role.warning', 'warning.contrastText'],
  ['success', 'role.success', 'success.contrastText'],
  ['info', 'info.main', 'info.contrastText'],
] as const;

const colourAt = (palette: unknown, id: string): string =>
  id.split('.').reduce<unknown>((node, key) => (node as Record<string, unknown>)[key], palette) as string;
const variableOf = (id: string): RegExp => new RegExp(`-palette-${id.replace('.', '-')}\\b`);

describe('the label of a filled chip with a colour', () => {
  it.each(COLORS)('%s: the fill is %s and the label is readable on it, in both schemes', (color, fill, label) => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const entry = (MuiChip?.variants ?? []).find(
      (candidate) => JSON.stringify(candidate.props) === JSON.stringify({ variant: 'filled', color }),
    );
    if (typeof entry?.style !== 'function') throw new Error(`no chip variant for ${color}`);
    const style = (entry.style as (arg: unknown) => Record<string, unknown>)({ theme, ownerState: {} });
    // The names of the variables, not a computed read of the theme: the reference scan of the brand pack reads only static paths.
    expect(style['background']).toMatch(variableOf(fill));
    expect(style['color']).toMatch(variableOf(label));
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette;
      expect(contrastRatio(colourAt(palette, label), colourAt(palette, fill)), `${scheme} ${color}`).toBeGreaterThanOrEqual(
        WCAG_AA_NORMAL_TEXT,
      );
    }
  });
});

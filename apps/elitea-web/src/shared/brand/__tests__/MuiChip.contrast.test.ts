import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiChip } from '../mui-overrides/MuiChip';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';

const SCHEMES = ['light', 'dark'] as const;
const COLORS = ['primary', 'secondary', 'error', 'warning', 'success', 'info'] as const;

describe('the label of a filled chip with a colour', () => {
  it.each(COLORS)('%s: the fill is that colour and the label is readable on it, in both schemes', (color) => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const entry = (MuiChip?.variants ?? []).find(
      (candidate) => JSON.stringify(candidate.props) === JSON.stringify({ variant: 'filled', color }),
    );
    if (typeof entry?.style !== 'function') throw new Error(`no chip variant for ${color}`);
    const style = (entry.style as (arg: unknown) => Record<string, unknown>)({ theme, ownerState: {} });
    // The names of the variables, not a computed read of the theme: the reference scan of the brand pack reads only static paths.
    expect(style['background']).toMatch(new RegExp(`-palette-${color}-main\\b`));
    expect(style['color']).toMatch(new RegExp(`-palette-${color}-contrastText\\b`));
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette[color];
      expect(contrastRatio(palette?.contrastText as string, palette?.main as string), `${scheme} ${color}`).toBeGreaterThanOrEqual(
        WCAG_AA_NORMAL_TEXT,
      );
    }
  });
});

import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { formatHex, hslaToRgba } from '../color';
import { washOver } from '../contrast';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import type { BrandInput } from '../schema';
import type { SchemeName } from '../toMuiPalette';
import { resolveScheme } from '../toMuiPalette';
import { DEFAULT_BRAND_PACK, ROLE_GROUP } from '../tokens';

const SCHEMES = ['light', 'dark'] as const;
const HUES = [0, 40, 80, 120, 160, 200, 240, 280, 320];
const HOVERED_ROW = `${ROLE_GROUP}.hover`;
/** Stronger fills, on which no error text stands today: the selected row and the hover of an outlined button. */
const STRONGER = [`${ROLE_GROUP}.selected`, 'background.button.secondary.default'];

/** The contrast of `role.danger` on each base surface, bare and under each of `fills`. */
function ratios(brand: BrandInput, scheme: SchemeName, fills: readonly string[]): [string, number][] {
  const resolved = resolveScheme({}, brand, scheme);
  const danger = resolved[`${ROLE_GROUP}.danger`] as string;
  return ['bg', 'surface', 'elevated'].flatMap((surface) => {
    const ground = resolved[`${ROLE_GROUP}.${surface}`] as string;
    const grounds: [string, string][] = [[surface, ground], ...fills.map((fill): [string, string] => [`${fill} on ${surface}`, washOver(resolved[fill] as string, ground)])];
    return grounds.map(([name, behind]): [string, number] => [name, contrastRatio(danger, behind) as number]);
  });
}

describe('an error text', () => {
  it('is the red of a text, not the red of a fill, also in a link', () => {
    renderWithTheme(
      <>
        <Typography color="error">Not saved</Typography>
        <Link color="error" href="#trace">
          Failed trace
        </Link>
      </>,
    );
    for (const text of ['Not saved', 'Failed trace']) {
      expect(getComputedStyle(screen.getByText(text)).color, text).toBe('var(--el-palette-role-danger)');
    }
    expect(getComputedStyle(screen.getByText('Failed trace')).textDecorationColor).toBe('var(--el-palette-role-danger)');
  });

  it.each(SCHEMES)('reads on each base surface, bare and under each fill, in %s', (scheme) => {
    for (const [ground, ratio] of ratios(DEFAULT_BRAND_PACK.brand, scheme, [HOVERED_ROW, ...STRONGER])) {
      expect(ratio, `${scheme} ${ground}`).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
    }
  });

  /*
   * The floor of `role.danger` (contrastFloors.ts) holds the bare surfaces. A row on `elevated` is not in it: with
   * the hue 200 its hover gives 4.19 to 1 in dark. The tables with an error text stand on the page.
   */
  it.each(SCHEMES)('reads on each base surface and in a hovered row of the page for a pack that states only a hue, in %s', (scheme) => {
    const low = HUES.flatMap((h) =>
      ratios({ hue: formatHex(hslaToRgba({ h, s: 0.7, l: 0.5, a: 1 })) }, scheme, [HOVERED_ROW])
        .filter(([ground, ratio]) => ground !== `${HOVERED_ROW} on elevated` && ratio < WCAG_AA_NORMAL_TEXT)
        .map(([ground, ratio]) => `hue ${h}, ${ground}: ${ratio.toFixed(2)}`),
    );
    expect(low).toEqual([]);
  });
});

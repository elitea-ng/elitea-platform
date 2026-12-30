import { describe, expect, it } from 'vitest';

import { formatHex, hslaToRgba, parseColor, type Rgba } from '../color';
import { compositeOver } from '../contrast';
import { contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';
import { resolveScheme, type SchemeName } from '../toMuiPalette';

/**
 * The soft fills of `shared/ui` are mixes of two roles, so no pair of `tokens.json` holds them: a status word on the
 * fill of its tone (`status-chip/tone.ts`) and the fill of a chosen row (`lib/rowFill.ts`). The shares here are the
 * ones written there.
 */
const FILL = 0.14;
const INK = 0.8;
const TONES = ['success', 'warning', 'danger', 'signal'] as const;
const SCHEMES: readonly SchemeName[] = ['light', 'dark'];

const color = (value: string): Rgba => parseColor(value) as Rgba;
/** What `color-mix(in srgb, top share, under)` paints. */
const mix = (top: string, share: number, under: string): string =>
  formatHex(compositeOver({ ...color(top), a: share }, { ...color(under), a: 1 }));

describe('soft tones', () => {
  it.each(SCHEMES)('a status word reads 4.5:1 on its own fill, for every brand hue, in the %s scheme', (scheme) => {
    const low: string[] = [];
    for (let hue = 0; hue < 360; hue += 5) {
      const ids = resolveScheme({}, { hue: formatHex(hslaToRgba({ h: hue, s: 0.7, l: 0.5, a: 1 })) }, scheme);
      const role = (name: string): string => ids[`role.${name}`] as string;
      for (const panel of [role('bg'), role('surface'), ids['background.secondary'] as string]) {
        for (const tone of TONES) {
          const ratio = contrastRatio(mix(role(tone), INK, role('text')), mix(role(tone), FILL, panel)) as number;
          if (ratio < 4.5) low.push(`${tone} on ${panel} at hue ${hue}: ${ratio.toFixed(2)}`);
        }
      }
    }
    expect(low).toEqual([]);
  });

  it.each(SCHEMES)('a chosen row is stronger than a hovered one, and its text stays readable, in the %s scheme', (scheme) => {
    const ids = DEFAULT_BRAND_PACK.schemes[scheme];
    const role = (name: string): string => ids[`role.${name}`] as string;
    const panel = ids['background.secondary'] as string;
    const chosen = mix(role('textMuted'), FILL, panel);
    const hovered = mix(role('hover'), color(role('hover')).a, panel);
    expect(contrastRatio(chosen, panel) as number).toBeGreaterThan(contrastRatio(hovered, panel) as number);
    for (const text of ['text', 'textMuted']) expect(contrastRatio(role(text), chosen) as number, text).toBeGreaterThanOrEqual(4.5);
  });
});

import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiLink } from '../mui-overrides/MuiLink';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK, ROLE_GROUP } from '../tokens';

const SCHEMES = ['light', 'dark'] as const;

describe('a link in the default colour', () => {
  it('is the brand colour as text, and reads on the page and on a card in both schemes', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const entry = (MuiLink?.variants ?? []).find((candidate) => JSON.stringify(candidate.props) === JSON.stringify({ color: 'primary' }));
    if (typeof entry?.style !== 'function') throw new Error('no link variant for the default colour');
    const style = (entry.style as (arg: unknown) => Record<string, unknown>)({ theme, ownerState: {} });
    expect(style['color']).toBe(theme.vars.palette.role.primaryText);
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, Record<string, string>>;
      const text = palette[ROLE_GROUP]?.['primaryText'] as string;
      for (const surface of ['default', 'paper']) {
        const behind = (palette['background'] as Record<string, string>)[surface] as string;
        expect(contrastRatio(text, behind), `${scheme} ${surface}`).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
      }
    }
  });
});

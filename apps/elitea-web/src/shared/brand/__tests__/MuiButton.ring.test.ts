import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiButtonStyleOverrides } from '../mui-overrides/MuiButton.root';
import { washOver } from '../contrast';
import { contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';

/** WCAG 1.4.11: a graphic that carries information. */
const NON_TEXT_CONTRAST = 3;

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

/** The colour of the ring under the rule whose key starts with `prefix`; the lint bans MUI's class names here. */
function ringColour(prefix: '& ' | '&.'): unknown {
  const root = MuiButtonStyleOverrides?.root;
  if (typeof root !== 'function') throw new Error('MuiButton has no root style');
  const style = (root as (arg: unknown) => Record<string, unknown>)({ theme, ownerState: {} });
  const rule = Object.entries(style).find(([key]) => key.startsWith(prefix) && key.includes('CircularProgress'))?.[1];
  return (rule as Record<string, unknown> | undefined)?.['color'];
}

describe('the progress ring inside a button', () => {
  it('takes the colour of the label, so it shows on a filled button and on dark', () => {
    expect(ringColour('& ')).toBe('currentColor');
  });

  it('is the strong text role while the button is disabled, as it is while it loads', () => {
    expect(ringColour('&.')).toBe(theme.vars.palette.role.text);
  });

  it.each(['light', 'dark'] as const)('%s: reads 3:1 on the page and on each disabled fill', (scheme) => {
    const palette = theme.colorSchemes[scheme]?.palette;
    if (!palette) throw new Error(`no ${scheme} scheme`);
    const { button, default: page, paper } = palette.background;
    const grounds = { page, paper, plain: washOver(button.default, page), primary: button.primary.disabled, alarm: button.alarm.disabled, neutral: button.neutral.disabled, positive: button.positive.disabled };
    for (const [name, ground] of Object.entries(grounds)) {
      expect(contrastRatio(palette.role.text, ground), name).toBeGreaterThanOrEqual(NON_TEXT_CONTRAST);
    }
  });
});

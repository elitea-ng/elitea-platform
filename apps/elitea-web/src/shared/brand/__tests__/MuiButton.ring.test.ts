import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiButtonStyleOverrides } from '../mui-overrides/MuiButton.root';
import { DEFAULT_BRAND_PACK } from '../tokens';

describe('the progress ring inside a button', () => {
  it('takes the colour of the label, so it shows on a filled button and on dark', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const root = MuiButtonStyleOverrides?.root;
    if (typeof root !== 'function') throw new Error('MuiButton has no root style');
    const style = (root as (arg: unknown) => Record<string, unknown>)({ theme, ownerState: {} });
    // The rule's key names MUI's ring class; the lint bans that selector outside mui-overrides.
    const ring = Object.entries(style).find(([key]) => key.includes('CircularProgress'))?.[1] as Record<string, unknown> | undefined;
    expect(ring?.['color']).toBe('currentColor');
    expect(ring?.['color']).not.toBe(theme.vars.palette.role.primary);
  });
});

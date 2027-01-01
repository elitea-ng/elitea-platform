import { describe, expect, it } from 'vitest';

import { muiOverrides } from '.';
import { buildEliteaTheme } from '../buildTheme';
import { DEFAULT_BRAND_PACK } from '../tokens';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const { palette } = theme.vars;
const colours = palette.background.switch.default;

type Style = Record<string, Record<string, unknown>>;
type Slot = 'root' | 'sizeSmall' | 'sizeMedium';

function styleOf(slot: Slot): Style {
  const style = muiOverrides().MuiSwitch?.styleOverrides?.[slot] as unknown;
  return (typeof style === 'function' ? (style as (arg: { theme: typeof theme }) => unknown)({ theme }) : style) as Style;
}

/**
 * The look of a switch without a browser. Where the knob lies on the track is
 * measured in the story `Foundation/Fields and selection`, `Switch`.
 */
describe('MuiSwitch styleOverrides', () => {
  it.each([
    ['sizeSmall', { width: 30, height: 18 }, 14, 12],
    ['sizeMedium', { width: 38, height: 22 }, 18, 16],
  ] as const)('%s: a knob 4px lower than its track, which moves by the free length of the track', (slot, track, knob, travel) => {
    const style = styleOf(slot);

    expect(style['& .MuiSwitch-track']).toMatchObject(track);
    expect(style['& .MuiSwitch-thumb']).toEqual({ width: knob, height: knob });
    expect(style['& .MuiSwitch-switchBase']).toMatchObject({
      left: 2,
      '&.Mui-checked': { transform: `translateX(${travel}px)` },
    });
  });

  it('has no shadow under the knob, and a track with the pill radius of the brand', () => {
    const root = styleOf('root');

    expect(root['& .MuiSwitch-thumb']).toEqual({ boxShadow: 'none' });
    expect(root['& .MuiSwitch-track']?.['borderRadius']).toBe(theme.vars.shape.radiusPill);
  });

  it('keeps the colour of the knob when the switch is disabled, and fades only the track', () => {
    const root = styleOf('root');

    expect(root['& .MuiSwitch-switchBase.Mui-disabled']).toEqual({
      color: colours.off.thumb,
      '&.Mui-checked': { color: colours.on.thumb },
    });
    expect(root['& .MuiSwitch-switchBase.Mui-disabled + .MuiSwitch-track']).toEqual({
      backgroundColor: colours.off.track,
      opacity: 0.45,
    });
    expect(root['& .MuiSwitch-switchBase.Mui-disabled.Mui-checked + .MuiSwitch-track']).toEqual({
      backgroundColor: colours.on.track,
      opacity: 0.45,
    });
  });
});

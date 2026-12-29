import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { washOver } from '../contrast';
import { MuiButtonBusyVariants } from '../mui-overrides/MuiButton.busy';
import { contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';

/** WCAG 1.4.11: a graphic that carries information. */
const NON_TEXT_CONTRAST = 3;

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

type Rule = Record<string, unknown>;

/** The entry of a variant: its ring, and the button while it works; the lint bans MUI's class names here. */
function entryOf(name: string): { ring: Rule; busy: Rule | undefined; centre: Rule | undefined } {
  const entry = MuiButtonBusyVariants.find(({ props }) => Object.values(props).join(' ') === name);
  if (!entry) throw new Error(`no entry for ${name}`);
  const style: unknown = typeof entry.style === 'function' ? (entry.style as (arg: unknown) => unknown)({ theme }) : entry.style;
  const rules = Object.entries(style as Record<string, Rule>);
  const rule = (match: (key: string) => boolean): Rule | undefined => rules.find(([key]) => match(key))?.[1];
  const ring = rule((key) => key.startsWith('& ') && key.includes('CircularProgress'));
  if (!ring) throw new Error(`no ring for ${name}`);
  return { ring, busy: rule((key) => key.includes(':has(')), centre: rule((key) => key.includes('loadingPositionCenter')) };
}

const FILLED = [
  ['contained', theme.vars.palette.background.button.primary.default, theme.vars.palette.role.onPrimary],
  ['elitea primary', theme.vars.palette.background.button.primary.default, theme.vars.palette.role.onPrimary],
  ['special', theme.vars.palette.background.button.special.default, theme.vars.palette.text.button.specialDefault],
  ['maxi', theme.vars.palette.background.button.maxi.default, theme.vars.palette.role.onPrimary],
  ['neutral', theme.vars.palette.background.button.neutral.default, theme.vars.palette.role.onPrimary],
  ['positive', theme.vars.palette.background.button.positive.default, theme.vars.palette.role.onPrimary],
  ['alarm', theme.vars.palette.background.button.alarm.default, theme.vars.palette.text.button.primary],
  ['elitea alarm', theme.vars.palette.background.button.alarm.default, theme.vars.palette.text.button.primary],
] as const;

describe('the progress ring inside a button', () => {
  it('is the brand colour of a thin line', () => {
    expect(entryOf('').ring).toEqual({ color: theme.vars.palette.role.primaryText });
  });

  it('hides the label and its icons below a ring in the centre', () => {
    const { color, ...icons } = entryOf('').centre ?? {};
    expect(color).toBe('transparent');
    expect(Object.keys(icons).join()).toMatch(/startIcon.*endIcon/);
    expect(Object.values(icons)).toEqual([{ visibility: 'hidden' }]);
  });

  it('keeps the colour of the alert that the button stands on', () => {
    expect(entryOf('text inherit')).toMatchObject({
      busy: { color: 'inherit' },
      ring: { color: 'inherit' },
      centre: { color: 'inherit', WebkitTextFillColor: 'transparent', '& > svg': { visibility: 'hidden' } },
    });
  });

  it('comes before the entries of the filled buttons, which win over it', () => {
    expect(MuiButtonBusyVariants.map(({ props }) => Object.values(props).join(' '))).toEqual(['', ...FILLED.map(([name]) => name), 'text inherit']);
  });

  it.each(FILLED)('%s keeps its fill and its label while it works, and the ring has the colour of the label', (name, fill, label) => {
    const { ring, busy } = entryOf(name);
    expect(busy).toMatchObject({ backgroundColor: fill, color: label });
    expect(ring).toEqual({ color: label });
  });

  it.each(['light', 'dark'] as const)('%s: reads 3:1 on each ground', (scheme) => {
    const palette = theme.colorSchemes[scheme]?.palette;
    if (!palette) throw new Error(`no ${scheme} scheme`);
    const { button: fills, default: page, paper } = palette.background;
    for (const [name, ground] of Object.entries({ page, paper, plain: washOver(fills.default, page), plainOnPaper: washOver(fills.default, paper), secondary: washOver(fills.secondary.default, page), secondaryOnPaper: washOver(fills.secondary.default, paper) })) {
      expect(contrastRatio(palette.role.primaryText, ground), name).toBeGreaterThanOrEqual(NON_TEXT_CONTRAST);
    }
    for (const [name, ground] of Object.entries({ primary: fills.primary.default, maxi: fills.maxi.default, neutral: fills.neutral.default, positive: fills.positive.default })) {
      expect(contrastRatio(palette.role.onPrimary, ground), name).toBeGreaterThanOrEqual(NON_TEXT_CONTRAST);
    }
    for (const ground of [page, paper]) {
      expect(contrastRatio(palette.text.button.specialDefault, washOver(fills.special.default, ground)), 'special').toBeGreaterThanOrEqual(NON_TEXT_CONTRAST);
    }
    expect(contrastRatio(palette.text.button.primary, fills.alarm.default), 'alarm').toBeGreaterThanOrEqual(NON_TEXT_CONTRAST);
  });
});

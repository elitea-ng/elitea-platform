import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { muiOverrides } from '../mui-overrides';
import { DEFAULT_BRAND_PACK } from '../tokens';

/**
 * The component overrides take their spacing from the scale (ADR-0062 stage
 * 4). Check 10 of the theme gate counts the lengths that the source writes.
 * This test reads the styles that the theme emits, so a length behind a
 * variable or a template string is seen too.
 */
const TOKENS = join(import.meta.dirname, '../../../../../../libs/ts/client-core/src/brand/tokens.json');
const COMFORTABLE_PX = 8;
const SCALE = (JSON.parse(readFileSync(TOKENS, 'utf8')) as { space: { steps: number[] } }).space.steps.map(
  (step) => step / COMFORTABLE_PX,
);

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const SPACING_KEY = /^(?:margin|padding|gap|rowGap|columnGap)/;
/** `calc(1.5 * var(--el-spacing, 0.5rem))`, or the variable alone for one step. */
const STEP = /calc\((-?[\d.]+) \* var\(--el-spacing[^)]*\)\)|var\(--el-spacing[^)]*\)/g;

/** The steps of a spacing value, or what is left of it when a part is not a step. */
function stepsOf(value: unknown): number[] | string {
  const text = String(value);
  const steps = [...text.matchAll(STEP)].map(([, n]) => (n === undefined ? 1 : Number(n)));
  const rest = text.replace(STEP, '').split(/\s+/).filter((part) => !['', '0', '0px', 'auto', 'inherit'].includes(part));
  return rest.length > 0 ? rest.join(' ') : steps;
}

function spacings(node: unknown, place: string[]): [string, unknown][] {
  if (typeof node !== 'object' || node === null) return [];
  return Object.entries(node).flatMap(([key, value]) => {
    const here = [...place, key.replaceAll('.Mui', '.')];
    if (typeof value === 'object') return spacings(value, here);
    return SPACING_KEY.test(key) ? [[here.join(' | '), value] as [string, unknown]] : [];
  });
}

const emitted = (style: unknown): unknown =>
  typeof style === 'function' ? (style as (arg: unknown) => unknown)({ theme, ownerState: {} }) : style;

const all = Object.entries(muiOverrides()).flatMap(([name, entry]) => {
  const { styleOverrides = {}, variants = [] } = entry as {
    styleOverrides?: Record<string, unknown>;
    variants?: { props: Record<string, string>; style: unknown }[];
  };
  return [
    ...Object.entries(styleOverrides).flatMap(([slot, style]) => spacings(emitted(style), [name, slot])),
    ...variants.flatMap(({ props, style }) => spacings(emitted(style), [name, Object.values(props).join(' ')])),
  ];
});
const at = (place: string): unknown => all.find(([name]) => name === place)?.[1];

describe('the component overrides and the spacing scale', () => {
  it('takes each padding, margin and gap from a step of the scale', () => {
    expect(all.length).toBeGreaterThan(30);
    const off = all.filter(([, value]) => {
      const steps = stepsOf(value);
      return typeof steps === 'string' || steps.some((step) => !SCALE.includes(Math.abs(step)));
    });
    expect(off).toEqual([]);
  });

  it('sees a rem length, a px length and a step off the scale', () => {
    expect(stepsOf('0.375rem 1rem')).toBe('0.375rem 1rem');
    expect(stepsOf(`0 ${theme.spacing(1)} 12px`)).toBe('12px');
    expect(stepsOf(theme.spacing(0.75, 2))).toEqual([0.75, 2]);
    expect(SCALE).not.toContain(0.75);
    expect(stepsOf(theme.spacing(0, 0.5))).toEqual([0.5]);
  });

  it.each([
    ['MuiButton | root | padding', theme.spacing(0.5, 2)],
    ['MuiButton | iconLabel | gap', theme.spacing(1)],
    ['MuiButton | iconLabel | paddingLeft', theme.spacing(1.5)],
    ['MuiButton | iconLabel | paddingRight', theme.spacing(1.5)],
    ['MuiButton | tertiary | gap', theme.spacing(1)],
    ['MuiButton | tertiary | padding', theme.spacing(0.5, 2)],
    ['MuiButton | alarm | gap', theme.spacing(1)],
    ['MuiButton | elitea | padding', theme.spacing(0.5, 2)],
    ['MuiButton | elitea tertiary | gap', theme.spacing(1)],
    ['MuiButton | elitea tertiary | padding', theme.spacing(0.5, 1.5)],
    ['MuiButton | elitea alarm | gap', theme.spacing(1)],
    ['MuiButton | text | gap', theme.spacing(1)],
    ['MuiButton | text | padding', theme.spacing(0.5, 1)],
    ['MuiButton | neutral | gap', theme.spacing(1)],
    ['MuiButton | positive | gap', theme.spacing(1)],
    ['MuiIconButton | root | padding', theme.spacing(0.5)],
    ['MuiIconButton | tertiary | padding', theme.spacing(0.5)],
    ['MuiIconButton | alarm | padding', theme.spacing(0.5)],
    ['MuiIconButton | alarm | gap', theme.spacing(1)],
    ['MuiCheckbox | xs | padding', theme.spacing(0.5)],
    ['MuiCheckbox | small | padding', theme.spacing(1)],
    ['MuiCheckbox | medium | padding', theme.spacing(1)],
    ['MuiCheckbox | large | padding', theme.spacing(1)],
    ['MuiCheckbox | xl | padding', theme.spacing(1.5)],
    ['MuiToggleButton | root | padding', theme.spacing(0.5, 1)],
    ['MuiBadge | badge | padding', theme.spacing(0, 0.5)],
    ['MuiDataGrid | root | & .DataGrid-editInputCell input | padding', theme.spacing(0, 1)],
  ])('%s is %s', (place, value) => {
    expect(at(place)).toBe(value);
  });

  it('keeps a toggle as high as a button beside it', () => {
    const { MuiButton, MuiToggleButton } = muiOverrides();
    const button = emitted(MuiButton?.styleOverrides?.root) as { height: string };
    const toggle = emitted(MuiToggleButton?.styleOverrides?.root) as { minHeight: string };
    expect(toggle.minHeight).toBe(button.height);
  });
});

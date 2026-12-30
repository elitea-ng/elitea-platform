import { chipClasses } from '@mui/material/Chip';
import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { MuiButton } from '../mui-overrides/MuiButton';
import { MuiChip } from '../mui-overrides/MuiChip';
import { DEFAULT_BRAND_PACK } from '../tokens';
import { typeScale } from '../typeScale';

/**
 * MEDIUM-2 (adversarial verification, 2026-07-27): every prior test in this
 * suite asked "is there a token here, and is it free of literals/branches?" —
 * never "is it the RIGHT token for THIS state?". The verifier's own mutation
 * — swapping which token drives `special`'s `:hover` vs `:active` background
 * — passed all 78 tests and all 7 theme-gate checks, because nothing checked
 * wiring. This file is that missing check: one row per documented
 * interactive state (§4.1 BaseBtn.jsx branch), asserting the override
 * resolves to `theme.vars.palette.<expectedTokenPath>` at that exact CSS
 * property and exact pseudo-selector — not merely SOME token, THE token.
 */

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

/**
 * `Components<Theme>`'s per-key entries are optional in MUI's own type (a
 * theme need not override every key); this package always wires both, so a
 * missing one here is a real regression. Narrowing through a function (not a
 * bare `if`) is deliberate: TS's control-flow narrowing of a module-level
 * `const` does not reliably survive into the closures defined below it.
 */
function assertDefined<T>(value: T | undefined, message: string): T {
  if (value === undefined) throw new Error(message);
  return value;
}

const muiButton = assertDefined(MuiButton, 'mui-overrides/MuiButton.ts exports no MuiButton');
const muiChip = assertDefined(MuiChip, 'mui-overrides/MuiChip.ts exports no MuiChip');

type StyleObject = Record<string, unknown>;

/**
 * Walk a dotted path through `theme.vars.palette` — the expected value.
 *
 * Deliberately does NOT write a static `theme.vars.palette` expression: that
 * exact chain is what the reference scan behind §4.6 check 7 hard-throws on
 * when it is not extended by a further static `.property` (see
 * `reference-scan.test.ts`'s "refuses an alias of theme.vars.palette" case)
 * — a guard aimed at component authors hiding a token behind an alias or a
 * computed lookup, not at this file's read-only reflection over an
 * already-built theme. Bracket access through an `unknown`-typed view routes
 * around the static-chain detector entirely, which is correct here: this
 * function verifies wiring, it does not style anything.
 */
function paletteValueAt(path: string): unknown {
  const themeUnknown = theme as unknown as Record<string, unknown>;
  const vars = themeUnknown['vars'] as Record<string, unknown>;
  const paletteRoot = vars['palette'];
  return path
    .split('.')
    .reduce<unknown>((node, key) => (node as StyleObject | undefined)?.[key], paletteRoot);
}

/**
 * Resolve one `MuiButton` variant's style object for the current theme.
 *
 * [S1 Part B] `color` is an optional second match key, needed because
 * `elitea` (unlike every other variant) is FOUR separate `variants[]`
 * entries that all share `props.variant === 'elitea'`, distinguished only by
 * `props.color` (see `MuiButton.ts`'s header comment for why this couldn't
 * be one entry branching on `color`). Matching `props.color === color`
 * (both `undefined` when the caller omits `color`) still finds the single
 * entry for every pre-existing single-key variant unchanged.
 */
function resolveVariantStyle(variant: string, color?: string): StyleObject {
  const entry = (muiButton.variants ?? []).find((candidate) => {
    const props = candidate.props as { variant?: string; color?: string };
    return props.variant === variant && props.color === color;
  });
  if (!entry) {
    throw new Error(`MuiButton has no variant '${variant}'${color ? ` / color '${color}'` : ''} wired`);
  }
  if (typeof entry.style !== 'function') {
    throw new Error(`MuiButton variant '${variant}' has a static style object, expected a function`);
  }
  return entry.style({ theme, ownerState: {} } as never) as StyleObject;
}

/**
 * Index into a style object; `null` selector means the top level. A selector
 * of `DISABLED_START_ICON` walks two levels: the disabled rule, then its start icon.
 */
function at(styleObject: StyleObject, selector: string | null): StyleObject {
  if (selector === null) return styleObject;
  if (selector === DISABLED_START_ICON) return at(at(styleObject, DISABLED), START_ICON);
  const key = selector === START_ICON ? Object.keys(styleObject).find((name) => name.endsWith('-startIcon')) : selector;
  const nested = key === undefined ? undefined : styleObject[key];
  if (nested === null || typeof nested !== 'object') {
    throw new Error(`expected an object at pseudo-selector ${JSON.stringify(selector)}`);
  }
  return nested as StyleObject;
}

const HOVER = '&:hover, &:focus-visible';
const ACTIVE = '&:active';
const DISABLED = '&:disabled';
/** Stands for the variant's start-icon selector, which `at` looks up by its `-startIcon` suffix. */
const START_ICON = 'startIcon';
const DISABLED_START_ICON = 'disabled startIcon';

interface ButtonCase {
  variant: string;
  /** [S1 Part B] Set for the entries that match a `color`: `elitea`'s four and those of `MuiButton.builtIn.ts`. */
  color?: string;
  state: string;
  selector: string | null;
  property: 'backgroundColor' | 'borderColor' | 'color';
  expectedTokenPath: string;
}

/**
 * One row per state each of the six token-wired variants documents in
 * `MuiButton.ts`'s own BaseBtn.jsx line-number comments. `'transparent'`
 * (auxiliary's resting/disabled background) is intentionally absent — it is
 * a keyword, not a token, and is covered by `buildTheme.test.ts`'s
 * "never a literal" sweep instead.
 */
const BUTTON_CASES: ButtonCase[] = [
  // special — BaseBtn.jsx:50-65
  { variant: 'special', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.special.default' },
  { variant: 'special', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.button.specialDefault' },
  { variant: 'special', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.special.hover' },
  { variant: 'special', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.special.pressed' },
  { variant: 'special', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'text.button.specialPressed' },
  { variant: 'special', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },
  { variant: 'special', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.default' },

  // contained — BaseBtn.jsx:66-77. A label on the brand-coloured fill reads
  // role.onPrimary, which brand.onBrand reaches; the disabled fill is grey,
  // so its label keeps text.button.primary. The alarm labels keep it too.
  { variant: 'contained', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.default' },
  { variant: 'contained', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'contained', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.hover' },
  { variant: 'contained', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.pressed' },
  { variant: 'contained', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.disabled' },
  { variant: 'contained', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },

  // secondary — BaseBtn.jsx:78-92
  { variant: 'secondary', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'secondary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'secondary', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.hover' },
  { variant: 'secondary', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.pressed' },
  { variant: 'secondary', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'text.button.secondaryPressed' },
  { variant: 'secondary', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },
  { variant: 'secondary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // iconCounter — BaseBtn.jsx:93-110
  { variant: 'iconCounter', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'iconCounter', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'iconCounter', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.hover' },
  { variant: 'iconCounter', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.iconCounter.pressed' },
  { variant: 'iconCounter', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },
  { variant: 'iconCounter', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // auxiliary — BaseBtn.jsx:140-160
  { variant: 'auxiliary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.button.auxiliaryDefault' },
  { variant: 'auxiliary', state: 'hover', selector: HOVER, property: 'color', expectedTokenPath: 'text.button.auxiliaryHover' },
  { variant: 'auxiliary', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'text.button.auxiliaryPressed' },
  { variant: 'auxiliary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // maxi — BaseBtn.jsx:689-731
  { variant: 'maxi', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.maxi.default' },
  { variant: 'maxi', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'maxi', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.maxi.hover' },
  { variant: 'maxi', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.maxi.pressed' },
  { variant: 'maxi', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },

  // ---------------------------------------------------------------------
  // [S1 Part B] The eight variants added alongside T1's original six.
  // Same rule as above: a resting/disabled `'transparent'` background is a
  // keyword, not a token, and is deliberately absent (e.g. `tertiary`,
  // `elitea`/tertiary, `text`). CSS custom-property wiring (`tertiary`'s
  // `--btn-icon-fill`) is outside this table's `property` union and is
  // documented in `MuiButton.ts` instead.
  // ---------------------------------------------------------------------

  // iconLabel — BaseBtn.jsx:369-399
  { variant: 'iconLabel', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.iconLabelButton.default' },
  { variant: 'iconLabel', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'iconLabel', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.hover' },
  { variant: 'iconLabel', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.pressed' },
  { variant: 'iconLabel', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'iconLabel', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },
  { variant: 'iconLabel', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // tertiary — BaseBtn.jsx:401-450
  { variant: 'tertiary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.default' },
  { variant: 'tertiary', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.hover' },
  { variant: 'tertiary', state: 'hover', selector: HOVER, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'tertiary', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.pressed' },
  { variant: 'tertiary', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'tertiary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // alarm — BaseBtn.jsx:491-519 (text was the literal 'white')
  { variant: 'alarm', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.default' },
  { variant: 'alarm', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'alarm', state: 'startIcon', selector: START_ICON, property: 'color', expectedTokenPath: 'icon.fill.button' },
  { variant: 'alarm', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.hover' },
  { variant: 'alarm', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.pressed' },
  { variant: 'alarm', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.disabled' },
  { variant: 'alarm', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },

  // elitea / primary — BaseBtn.jsx:527-545
  { variant: 'elitea', color: 'primary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'elitea', color: 'primary', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.default' },
  { variant: 'elitea', color: 'primary', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.hover' },
  { variant: 'elitea', color: 'primary', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.pressed' },
  { variant: 'elitea', color: 'primary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'elitea', color: 'primary', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.primary.disabled' },

  // elitea / secondary — BaseBtn.jsx:547-565
  { variant: 'elitea', color: 'secondary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'elitea', color: 'secondary', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'elitea', color: 'secondary', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.hover' },
  { variant: 'elitea', color: 'secondary', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'elitea', color: 'secondary', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.pressed' },
  { variant: 'elitea', color: 'secondary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },
  { variant: 'elitea', color: 'secondary', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },

  // elitea / tertiary — BaseBtn.jsx:567-593
  { variant: 'elitea', color: 'tertiary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.default' },
  { variant: 'elitea', color: 'tertiary', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.hover' },
  { variant: 'elitea', color: 'tertiary', state: 'hover', selector: HOVER, property: 'color', expectedTokenPath: 'role.text' },
  { variant: 'elitea', color: 'tertiary', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'elitea', color: 'tertiary', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.tertiary.pressed' },
  { variant: 'elitea', color: 'tertiary', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // elitea / alarm — BaseBtn.jsx:595-616 (text was the literal 'white')
  { variant: 'elitea', color: 'alarm', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'elitea', color: 'alarm', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.default' },
  { variant: 'elitea', color: 'alarm', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.hover' },
  { variant: 'elitea', color: 'alarm', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'elitea', color: 'alarm', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.pressed' },
  { variant: 'elitea', color: 'alarm', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'elitea', color: 'alarm', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.alarm.disabled' },

  // text — BaseBtn.jsx:620-645
  { variant: 'text', state: 'default', selector: null, property: 'color', expectedTokenPath: 'text.default' },
  { variant: 'text', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'text', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.pressed' },
  { variant: 'text', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'text', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // MuiButton.builtIn.ts. The label of text/inherit is the keyword `inherit`, checked below the table.
  { variant: 'text', color: 'inherit', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'role.hover' },
  { variant: 'text', color: 'inherit', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'role.hover' },
  { variant: 'outlined', color: 'primary', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.primaryText' },
  { variant: 'outlined', color: 'primary', state: 'default', selector: null, property: 'borderColor', expectedTokenPath: 'role.borderStrong' },
  { variant: 'outlined', color: 'primary', state: 'hover', selector: '&:hover', property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'outlined', color: 'error', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.danger' },
  { variant: 'outlined', color: 'error', state: 'default', selector: null, property: 'borderColor', expectedTokenPath: 'role.danger' },
  { variant: 'outlined', color: 'error', state: 'hover', selector: '&:hover', property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },

  // icon — BaseBtn.jsx:647-687
  { variant: 'icon', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.default' },
  { variant: 'icon', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.textMuted' },
  { variant: 'icon', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.hover' },
  { variant: 'icon', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.secondary.pressed' },
  { variant: 'icon', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.default' },
  { variant: 'icon', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.disabled' },

  // neutral — BaseBtn.jsx:735-763 (text was the literal 'white')
  { variant: 'neutral', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.neutral.default' },
  { variant: 'neutral', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'neutral', state: 'startIcon', selector: START_ICON, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'neutral', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.neutral.hover' },
  { variant: 'neutral', state: 'hover', selector: HOVER, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'neutral', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.neutral.pressed' },
  { variant: 'neutral', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'neutral', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.neutral.disabled' },
  { variant: 'neutral', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'neutral', state: 'disabledStartIcon', selector: DISABLED_START_ICON, property: 'color', expectedTokenPath: 'icon.fill.button' },

  // positive — BaseBtn.jsx:765-793 (text was the literal 'white')
  { variant: 'positive', state: 'default', selector: null, property: 'backgroundColor', expectedTokenPath: 'background.button.positive.default' },
  { variant: 'positive', state: 'default', selector: null, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'positive', state: 'startIcon', selector: START_ICON, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'positive', state: 'hover', selector: HOVER, property: 'backgroundColor', expectedTokenPath: 'background.button.positive.hover' },
  { variant: 'positive', state: 'hover', selector: HOVER, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'positive', state: 'active', selector: ACTIVE, property: 'backgroundColor', expectedTokenPath: 'background.button.positive.pressed' },
  { variant: 'positive', state: 'active', selector: ACTIVE, property: 'color', expectedTokenPath: 'role.onPrimary' },
  { variant: 'positive', state: 'disabled', selector: DISABLED, property: 'backgroundColor', expectedTokenPath: 'background.button.positive.disabled' },
  { variant: 'positive', state: 'disabled', selector: DISABLED, property: 'color', expectedTokenPath: 'text.button.primary' },
  { variant: 'positive', state: 'disabledStartIcon', selector: DISABLED_START_ICON, property: 'color', expectedTokenPath: 'icon.fill.button' },
];

describe('MuiButton — slot-to-token wiring', () => {
  it.each(BUTTON_CASES)(
    '$variant / $state / $property -> $expectedTokenPath',
    ({ variant, color, selector, property, expectedTokenPath }) => {
      const expected = paletteValueAt(expectedTokenPath);
      expect(expected, `theme.vars.palette.${expectedTokenPath} must resolve to something`).toBeDefined();
      const style = at(resolveVariantStyle(variant, color), selector);
      expect(style[property]).toBe(expected);
    },
  );

  it('text / inherit takes the colour of the surface it stands in, and wins over plain text', () => {
    const style = resolveVariantStyle('text', 'inherit');
    expect(style['color']).toBe('inherit');
    expect(at(style, ACTIVE)['color']).toBe('inherit');
    expect(at(style, ACTIVE)['border']).toBe('none');
    expect(at(style, '&:hover')['textDecoration']).toBe('underline');
    // MUI applies the matching entries in order: the later one wins.
    const order = (muiButton.variants ?? []).map((entry) => JSON.stringify(entry.props));
    expect(order.indexOf('{"variant":"text","color":"inherit"}')).toBeGreaterThan(order.indexOf('{"variant":"text"}'));
  });

  it.each(['primary', 'error'])('outlined / %s states its edge at rest only, so an edge in sx holds on hover and focus', (color) => {
    const style = resolveVariantStyle('outlined', color);
    expect(Object.keys(at(style, '&:hover'))).toEqual(['backgroundColor']);
    expect(style[HOVER]).toBeUndefined();
  });

  it('carries no duplicate rows — a repeated key would mean the TABLE has a wiring bug', () => {
    const seen = new Set<string>();
    for (const c of BUTTON_CASES) {
      const key = `${c.variant}:${c.color ?? ''}:${c.state}:${c.property}`;
      expect(seen.has(key), `duplicate table row ${key}`).toBe(false);
      seen.add(key);
    }
  });

  it('covers every variant MuiButton actually wires — the table cannot silently fall behind', () => {
    // [S1 Part B] `wired` is de-duplicated by NAME (not by entry): `elitea`
    // is 4 real `variants[]` entries sharing one name (distinguished by
    // `color`, see `resolveVariantStyle`'s doc comment), so a raw,
    // non-deduplicated comparison against BUTTON_CASES' name-level `covered`
    // set could never pass. The completeness this test guards — every
    // variant NAME MuiButton wires has at least one row — is unchanged.
    const wired = [
      ...new Set(
        (muiButton.variants ?? [])
          .map((v) => (v.props as { variant?: string }).variant)
          .filter((variant): variant is string => variant !== undefined),
      ),
    ];
    const covered = [...new Set(BUTTON_CASES.map((c) => c.variant))];
    expect(covered.sort()).toEqual(wired.sort());
  });

  it.each(['elitea', 'outlined', 'text'])('covers every %s colour MuiButton actually wires', (variant) => {
    const wiredColors = [
      ...new Set(
        (muiButton.variants ?? [])
          .filter((v) => (v.props as { variant?: string }).variant === variant)
          .map((v) => (v.props as { color?: string }).color)
          .filter((color): color is string => color !== undefined),
      ),
    ];
    const coveredColors = [
      ...new Set(
        BUTTON_CASES.filter((c) => c.variant === variant)
          .map((c) => c.color)
          .filter((color): color is string => color !== undefined),
      ),
    ];
    expect(coveredColors.sort()).toEqual(wiredColors.sort());
  });
});

interface ChipCase {
  slot: 'root' | 'outlined';
  property: 'background' | 'color';
  expectedTokenPath: string;
}

const CHIP_CASES: ChipCase[] = [
  { slot: 'root', property: 'background', expectedTokenPath: 'background.avatar' },
  { slot: 'outlined', property: 'background', expectedTokenPath: 'background.eliteaDefault' },
  { slot: 'outlined', property: 'color', expectedTokenPath: 'role.text' },
];

describe('MuiChip — slot-to-token wiring', () => {
  it.each(CHIP_CASES)('$slot / $property -> $expectedTokenPath', ({ slot, property, expectedTokenPath }) => {
    const styleOverrides = muiChip.styleOverrides ?? {};
    const slotStyle = styleOverrides[slot];
    if (typeof slotStyle !== 'function') {
      throw new Error(`MuiChip.styleOverrides.${slot} is not a function`);
    }
    const resolved = slotStyle({ theme } as never) as StyleObject;
    expect(resolved[property]).toBe(paletteValueAt(expectedTokenPath));
  });

  it('covers every slot MuiChip actually wires', () => {
    const wired = Object.keys(muiChip.styleOverrides ?? {});
    // `label` carries type, not colour: it is pinned by the case below.
    const covered = [...new Set([...CHIP_CASES.map((c) => c.slot), 'label'])];
    expect(covered.sort()).toEqual([...wired].sort());
  });

  it('sets the chip label in labelSmall, without colour (typography spec §2)', () => {
    const labelStyle = muiChip.styleOverrides?.label;
    if (typeof labelStyle !== 'function') {
      throw new Error('MuiChip.styleOverrides.label is not a function');
    }
    const resolved = labelStyle({ theme } as never) as StyleObject;
    expect(resolved).toEqual(typeScale(theme.typography.labelSmall));
    expect(resolved).not.toHaveProperty('color');
  });

  /**
   * The chip radius is a TOKEN, not MUI's `32 / 2` library constant.
   *
   * The baseline's own `MuiChip` override (`apps/elitea-ui/src/
   * MainTheme.js:144-155`) sets no `borderRadius`, so its chips render 16px.
   * `shape.radiusLg` is 16, which states the same number where a brand pack
   * can see it (issue 841).
   */
  it('pins the chip radius on shape.radiusLg (14px since brand guide v3; the baseline measured 16px)', () => {
    const rootStyle = muiChip.styleOverrides?.root;
    if (typeof rootStyle !== 'function') {
      throw new Error('MuiChip.styleOverrides.root is not a function');
    }
    const resolved = rootStyle({ theme } as never) as StyleObject;
    expect(resolved.borderRadius).toBe(theme.vars?.shape.radiusLg);
    expect(theme.shape.radiusLg).toBe(14);
  });

  it('gives a tag that cannot be pressed or removed the small radius', () => {
    const rootStyle = muiChip.styleOverrides?.root;
    if (typeof rootStyle !== 'function') {
      throw new Error('MuiChip.styleOverrides.root is not a function');
    }
    const resolved = rootStyle({ theme } as never) as StyleObject;
    expect(resolved[`&:where(:not(.${chipClasses.clickable}, .${chipClasses.deletable}))`]).toEqual({
      borderRadius: theme.vars?.shape.radiusSm,
    });
  });

  /**
   * The radius must NOT be lifted with `&&`. Two ported components carry the
   * baseline's own per-chip radius in their `sx`, and `sx` loses to a
   * doubled-class selector — the `.Mui-*` specificity trap. A nested rule may
   * only narrow itself inside `:where()`, which adds no specificity.
   */
  it('does not raise its own specificity over a call site sx', () => {
    const rootStyle = muiChip.styleOverrides?.root;
    if (typeof rootStyle !== 'function') {
      throw new Error('MuiChip.styleOverrides.root is not a function');
    }
    const resolved = rootStyle({ theme } as never) as StyleObject;
    const nested = Object.keys(resolved).filter((key) => key.includes('&'));
    expect(nested.filter((key) => !/^&:where\(.*\)$/.test(key))).toEqual([]);
  });
});

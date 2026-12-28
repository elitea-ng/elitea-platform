import { describe, expect, it } from 'vitest';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import { buildEliteaTheme } from '../buildTheme';
import { formatHex, hslaToRgba } from '../color';
import { MuiButton } from '../mui-overrides/MuiButton';
import { MuiIconButton } from '../mui-overrides/MuiIconButton';
import type { BrandInput, SchemeRecord } from '../schema';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK, LEGACY_ROLES, ROLE_GROUP } from '../tokens';
import { resolveScheme } from '../toMuiPalette';

/**
 * ADR-0062 decision 1 and Verification → Roles: the 28 brand-guide roles are
 * ids `role.<name>` of the pack, equal to `tokens.json` in both schemes in the
 * default pack; a hand-tuned pack keeps its colours in the roles through
 * `tokens/legacy-roles.json` with a fixed precedence (decision 1.4); a role
 * follows the brand hue like every legacy id (decision 1.6).
 */

const SCHEMES = ['light', 'dark'] as const;
const brand = DEFAULT_BRAND_PACK.brand;
/** A colour no default id carries, the way toMuiPalette.test.ts builds one. */
const colour = (h: number) => formatHex(hslaToRgba({ h, s: 0.5, l: 0.4, a: 1 }));
const TUNED = colour(17);
const OTHER = colour(211);
/** A brand hue other than the default pack's (Base Indigo, ~239°). */
const HUE_ONLY: BrandInput = { hue: formatHex(hslaToRgba({ h: 90, s: 0.7, l: 0.5, a: 1 })) };

const roleId = (role: string) => `${ROLE_GROUP}.${role}`;
const brandRoles = (scheme: (typeof SCHEMES)[number]) => BRAND_TOKENS.schemes[scheme] as Record<string, string>;
const MAPPED = Object.entries(LEGACY_ROLES).flatMap(([role, ids]) => ids.map((id) => [role, id] as const));

describe('role ids in the default pack', () => {
  it('states the 28 roles of tokens.json, with its values, in both schemes', () => {
    for (const scheme of SCHEMES) {
      const roles = brandRoles(scheme);
      expect(Object.keys(roles)).toHaveLength(28);
      const record = DEFAULT_BRAND_PACK.schemes[scheme];
      const packRoles = Object.keys(record).filter((id) => id.startsWith(`${ROLE_GROUP}.`));
      expect(packRoles.sort()).toEqual(Object.keys(roles).map(roleId).sort());
      for (const [role, value] of Object.entries(roles)) {
        expect(record[roleId(role)], `${scheme}.${role}`).toBe(value);
      }
    }
  });

  it('resolves every role on the theme in both schemes', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, unknown>;
      expect(palette[ROLE_GROUP]).toEqual(brandRoles(scheme));
    }
    expect(theme.vars.palette.role.textMuted).toBe(
      `var(--el-palette-role-textMuted, ${BRAND_TOKENS.schemes.dark.textMuted})`,
    );
  });
});

describe('legacy-roles.json, the map rule (decision 1.4, Risks)', () => {
  it('lists brand-guide roles, each with exactly one id', () => {
    // A role cannot hold two tuned colours, so a second id would lose one.
    for (const [role, ids] of Object.entries(LEGACY_ROLES)) {
      expect(brandRoles('dark')[role], `${role} is a brand-guide role`).toBeDefined();
      expect(ids, role).toHaveLength(1);
    }
  });

  it('lists ids that exist in the pack and are not role ids', () => {
    for (const [, id] of MAPPED) {
      expect(id.startsWith(`${ROLE_GROUP}.`), id).toBe(false);
      for (const scheme of SCHEMES) expect(DEFAULT_BRAND_PACK.schemes[scheme][id], `${scheme}.${id}`).toBeDefined();
    }
  });

  it('puts each id on one list only', () => {
    const ids = MAPPED.map(([, id]) => id);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it('gives each id its role’s default colour in both schemes', () => {
    for (const scheme of SCHEMES) {
      const record = DEFAULT_BRAND_PACK.schemes[scheme];
      for (const [role, id] of MAPPED) {
        expect(record[id], `${scheme}.${id} → ${role}`).toBe(record[roleId(role)]);
      }
    }
  });
});

describe('a hand-tuned pack keeps its colours in the roles (decision 1.4)', () => {
  it.each(MAPPED)('%s takes %s when a tuned deployment states only that id', (role, id) => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({ [id]: TUNED }, brand, scheme);
      expect(resolved[roleId(role)], scheme).toBe(TUNED);
      expect(resolved[id], scheme).toBe(TUNED);
    }
  });

  it.each(MAPPED)(
    '%s takes %s when the file layer states the product default with only that id changed',
    (role, id) => {
      for (const scheme of SCHEMES) {
        const record: SchemeRecord = { ...DEFAULT_BRAND_PACK.schemes[scheme], [id]: TUNED };
        expect(resolveScheme(record, brand, scheme)[roleId(role)], scheme).toBe(TUNED);
      }
    },
  );

  it.each(MAPPED)('%s takes %s when a tuned deployment states only that id under another hue', (role, id) => {
    for (const scheme of SCHEMES) {
      expect(resolveScheme({ [id]: TUNED }, HUE_ONLY, scheme)[roleId(role)], scheme).toBe(TUNED);
    }
  });

  it('keeps a role the pack tunes over a tuned legacy id', () => {
    for (const scheme of SCHEMES) {
      for (const [role, id] of MAPPED) {
        const resolved = resolveScheme({ [id]: TUNED, [roleId(role)]: OTHER }, brand, scheme);
        expect(resolved[roleId(role)], `${scheme}.${role}`).toBe(OTHER);
      }
    }
  });

  it('treats a role stated at its default in another hex case as the default', () => {
    const record: SchemeRecord = {
      'text.secondary': TUNED,
      'role.text': (DEFAULT_BRAND_PACK.schemes.dark['role.text'] as string).toLowerCase(),
    };
    expect(resolveScheme(record, brand, 'dark')['role.text']).toBe(TUNED);
  });

  it('keeps a legacy id pinned at its default under another hue in the role', () => {
    // Under another hue an unstated id re-hues, so stating its default is a
    // pin: the role keeps the pinned colour, not the hue-only one.
    for (const scheme of SCHEMES) {
      const hueOnly = resolveScheme({}, HUE_ONLY, scheme);
      for (const [role, id] of MAPPED) {
        const atDefault = DEFAULT_BRAND_PACK.schemes[scheme][id] as string;
        const resolved = resolveScheme({ [id]: atDefault }, HUE_ONLY, scheme);
        expect(resolved[roleId(role)], `${scheme}.${id}`).toBe(atDefault);
        expect(resolved[roleId(role)], `${scheme}.${id}`).not.toBe(hueOnly[roleId(role)]);
      }
    }
  });

  it('gives each mapped role the colour of its id when a file layer of the 408-id default sets another hue', () => {
    // A file layer written before the role ids states every legacy id at its
    // default: each is a pin under another hue, and the role follows it.
    for (const scheme of SCHEMES) {
      const before = Object.entries(DEFAULT_BRAND_PACK.schemes[scheme]).filter(
        ([id]) => !id.startsWith(`${ROLE_GROUP}.`),
      );
      const resolved = resolveScheme(Object.fromEntries(before), HUE_ONLY, scheme);
      for (const [role, id] of MAPPED) {
        expect(resolved[roleId(role)], `${scheme}.${role}`).toBe(resolved[id]);
      }
    }
  });

  it('keeps a role stated at its default under another hue over its changed legacy id', () => {
    // Under another hue a role stated at its default is a pin, so it tunes the
    // role and wins: a file layer of the 435-id default keeps its roles.
    for (const scheme of SCHEMES) {
      const record: SchemeRecord = { ...DEFAULT_BRAND_PACK.schemes[scheme], 'primary.main': TUNED };
      const resolved = resolveScheme(record, HUE_ONLY, scheme);
      expect(resolved['role.primary'], scheme).toBe(brandRoles(scheme)['primary']);
      expect(resolved['primary.main'], scheme).toBe(TUNED);
    }
  });

  it('resolves an export of the product default to tokens.json', () => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({ ...DEFAULT_BRAND_PACK.schemes[scheme] }, brand, scheme);
      for (const [role, value] of Object.entries(brandRoles(scheme))) {
        expect(resolved[roleId(role)], `${scheme}.${role}`).toBe(value);
      }
      expect(resolved).toEqual(DEFAULT_BRAND_PACK.schemes[scheme]);
    }
  });

  it('still paints a hand-tuned component id on its own component, and leaves the roles alone', () => {
    const resolved = resolveScheme({ 'background.tab.hover': TUNED }, brand, 'light');
    expect(resolved['background.tab.hover']).toBe(TUNED);
    const roles = Object.entries(resolved).filter(([id]) => id.startsWith(`${ROLE_GROUP}.`));
    expect(roles.every(([, value]) => value !== TUNED)).toBe(true);
  });

  it('derives a role with no legacy id as before', () => {
    const resolved = resolveScheme({ 'text.primary': TUNED }, brand, 'dark');
    expect(resolved['role.surface']).toBe(DEFAULT_BRAND_PACK.schemes.dark['role.surface']);
  });

  it('builds a theme whose role carries the tuned colour', () => {
    const pack = {
      ...DEFAULT_BRAND_PACK,
      schemes: { light: { 'text.primary': TUNED }, dark: { 'text.primary': TUNED } },
    };
    const theme = buildEliteaTheme(pack);
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, unknown>;
      expect((palette[ROLE_GROUP] as Record<string, string>)['textMuted']).toBe(TUNED);
    }
  });
});

describe('a role follows the brand hue (decision 1.6)', () => {
  it('re-hues role.primary from its default: off tokens.json, equal to the resolved primary.main', () => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({}, HUE_ONLY, scheme);
      expect(resolved['role.primary'], scheme).not.toBe(brandRoles(scheme)['primary']);
      expect(resolved['role.primary'], scheme).toBe(resolved['primary.main']);
    }
  });

  it('gives every role on the map the colour of its legacy id', () => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({}, HUE_ONLY, scheme);
      for (const [role, ids] of Object.entries(LEGACY_ROLES)) {
        expect(resolved[roleId(role)], `${scheme}.${role}`).toBe(resolved[ids[0] as string]);
      }
    }
  });

  it('re-hues every role from its own default value', () => {
    // The same rehue as every legacy id; at the default hue it is the identity.
    for (const scheme of SCHEMES) {
      const atDefaultHue = resolveScheme({}, brand, scheme);
      for (const [role, value] of Object.entries(brandRoles(scheme))) {
        expect(atDefaultHue[roleId(role)], `${scheme}.${role}`).toBe(value);
      }
    }
  });
});

/** The `MuiButton` variants whose fill is the brand colour, and the alarm (red) ones. */
const BRAND_FILLED_BUTTONS = [
  { variant: 'contained' },
  { variant: 'elitea', color: 'primary' },
  { variant: 'neutral' },
  { variant: 'positive' },
  { variant: 'maxi' },
];
const ALARM_BUTTONS = [{ variant: 'alarm' }, { variant: 'elitea', color: 'alarm' }];

/** The value at `path` in an object, or `undefined` where a step is missing. */
function leaf(root: unknown, path: readonly string[]): unknown {
  let node = root;
  for (const key of path) {
    if (node === null || typeof node !== 'object') return undefined;
    node = (node as Record<string, unknown>)[key];
  }
  return node;
}

/**
 * The resting label colour of the variant that matches `props` exactly: a CSS
 * variable of `theme.vars.palette`. The scheme palette holds the colour it takes.
 */
function labelOf(
  theme: unknown,
  variants: readonly { props?: unknown; style?: unknown }[] | undefined,
  props: object,
): unknown {
  const entry = (variants ?? []).find((candidate) => JSON.stringify(candidate.props) === JSON.stringify(props));
  if (typeof entry?.style !== 'function') throw new Error(`no style function for ${JSON.stringify(props)}`);
  const style: unknown = (entry.style as (arg: unknown) => unknown)({ theme, ownerState: {} });
  return leaf(style, ['color']);
}

describe('the label of an outlined button', () => {
  it.each([
    ['primary', 'primaryText'],
    ['error', 'danger'],
  ])('%s: is a text role with enough contrast on the page and on a card, in both schemes', (color, role) => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    const label = labelOf(theme, MuiButton?.variants, { variant: 'outlined', color });
    expect(label).toBe(leaf(theme, ['vars', 'palette', ROLE_GROUP, role]));
    for (const scheme of SCHEMES) {
      const palette = ['colorSchemes', scheme, 'palette'];
      const value = leaf(theme, [...palette, ROLE_GROUP, role]) as string;
      for (const surface of ['default', 'paper']) {
        const behind = leaf(theme, [...palette, 'background', surface]) as string;
        expect(contrastRatio(value, behind), `${scheme} ${surface}`).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
      }
    }
  });
});

describe('brand.onBrand reaches the labels of brand-coloured roles', () => {
  /** A light yellow brand hue (50°), where the default white label fails the contrast of tokens.json. */
  const ON_BRAND = brandRoles('dark')['onSignal'] as string;
  const LIGHT_HUE: BrandInput = { hue: formatHex(hslaToRgba({ h: 50, s: 1, l: 0.5, a: 1 })), onBrand: ON_BRAND };

  it('gives role.onPrimary the onBrand value, as primary.contrastText gets it', () => {
    const theme = buildEliteaTheme({ ...DEFAULT_BRAND_PACK, brand: LIGHT_HUE, schemes: { light: {}, dark: {} } });
    for (const scheme of SCHEMES) {
      expect(resolveScheme({}, LIGHT_HUE, scheme)['role.onPrimary'], scheme).toBe(ON_BRAND);
      const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, Record<string, string>>;
      expect(palette[ROLE_GROUP]?.['onPrimary'], scheme).toBe(palette['primary']?.['contrastText']);
    }
  });

  it('gives the label of each brand-coloured button the onBrand value, and keeps the alarm label', () => {
    const theme = buildEliteaTheme({ ...DEFAULT_BRAND_PACK, brand: LIGHT_HUE, schemes: { light: {}, dark: {} } });
    const hueOnly = buildEliteaTheme({
      ...DEFAULT_BRAND_PACK,
      brand: { hue: LIGHT_HUE.hue },
      schemes: { light: {}, dark: {} },
    });
    const onPrimaryVar = leaf(theme, ['vars', 'palette', ROLE_GROUP, 'onPrimary']);
    const buttonPrimaryVar = leaf(theme, ['vars', 'palette', 'text', 'button', 'primary']);
    for (const props of BRAND_FILLED_BUTTONS)
      expect(labelOf(theme, MuiButton?.variants, props), JSON.stringify(props)).toBe(onPrimaryVar);
    expect(labelOf(theme, MuiIconButton?.variants, { color: 'primary' })).toBe(onPrimaryVar);
    for (const props of ALARM_BUTTONS)
      expect(labelOf(theme, MuiButton?.variants, props), JSON.stringify(props)).toBe(buttonPrimaryVar);
    for (const scheme of SCHEMES) {
      const palette = ['colorSchemes', scheme, 'palette'];
      expect(leaf(theme, [...palette, ROLE_GROUP, 'onPrimary']), scheme).toBe(ON_BRAND);
      const alarmLabel = leaf(theme, [...palette, 'text', 'button', 'primary']);
      expect(alarmLabel, scheme).not.toBe(ON_BRAND);
      expect(alarmLabel, scheme).toBe(leaf(hueOnly, [...palette, 'text', 'button', 'primary']));
    }
  });

  it('gives the brand-coloured buttons of the default pack the same label as before', () => {
    for (const scheme of SCHEMES) {
      const record = DEFAULT_BRAND_PACK.schemes[scheme];
      expect(record['role.onPrimary'], scheme).toBe(record['text.button.primary']);
      expect(record['role.onPrimary'], scheme).toBe(record['icon.fill.button']);
      expect(record['role.onPrimary'], scheme).toBe(record['text.button.maxiDefault']);
      expect(record['role.onPrimary'], scheme).toBe(record['icon.fill.send']);
    }
  });

  it('keeps the label readable on each brand fill: rest, hover and pressed, in both schemes', () => {
    // HUE_ONLY has the hue of the foreign pack of brandPack.contract.test.ts.
    const packs: Record<string, BrandInput> = {
      default: brand,
      foreign: { ...HUE_ONLY, onBrand: ON_BRAND },
      lightHue: LIGHT_HUE,
    };
    for (const [name, input] of Object.entries(packs)) {
      for (const scheme of SCHEMES) {
        const resolved = resolveScheme({}, input, scheme);
        const label = resolved['role.onPrimary'] as string;
        for (const button of ['primary', 'neutral', 'positive', 'maxi']) {
          for (const state of ['default', 'hover', 'pressed']) {
            const id = `background.button.${button}.${state}`;
            expect(contrastRatio(label, resolved[id] as string), `${name} ${scheme} ${id}`).toBeGreaterThanOrEqual(
              WCAG_AA_NORMAL_TEXT,
            );
          }
        }
      }
    }
  });

  it('keeps a tuned role.onPrimary over onBrand', () => {
    for (const scheme of SCHEMES) {
      expect(resolveScheme({ 'role.onPrimary': TUNED }, LIGHT_HUE, scheme)['role.onPrimary'], scheme).toBe(TUNED);
    }
  });

  it('gives role.onPrimary the onBrand value when the deployment tunes primary.main', () => {
    for (const scheme of SCHEMES) {
      expect(resolveScheme({ 'primary.main': TUNED }, LIGHT_HUE, scheme)['role.onPrimary'], scheme).toBe(ON_BRAND);
    }
  });

  it('keeps the derived role.onSignal when a tuned text.link gives Signal another colour (light)', () => {
    // A dark link on a light yellow brand: the dark onBrand label would fail on it.
    const record: SchemeRecord = { 'text.link': TUNED };
    const resolved = resolveScheme(record, LIGHT_HUE, 'light');
    expect(resolved['role.signal']).toBe(TUNED);
    expect(resolved['role.onSignal']).not.toBe(ON_BRAND);
    expect(resolved['role.onSignal']).toBe(resolveScheme(record, { hue: LIGHT_HUE.hue }, 'light')['role.onSignal']);
  });

  it('gives role.onSignal the onBrand value only where Signal resolves to the anchor colour (light)', () => {
    // At hue 242 the brand colour is readable as it is, so the floor leaves Signal on the anchor.
    const INDIGO_HUE: BrandInput = { hue: formatHex(hslaToRgba({ h: 242, s: 1, l: 0.5, a: 1 })), onBrand: ON_BRAND };
    const indigo = resolveScheme({}, INDIGO_HUE, 'light');
    expect(indigo['role.signal']).toBe(indigo['primary.main']);
    expect(indigo['role.onSignal']).toBe(ON_BRAND);
    // At hue 50 the floor moves Signal off the anchor (ADR-0062 Amendment 3), so its label is derived.
    const yellow = resolveScheme({}, LIGHT_HUE, 'light');
    expect(yellow['role.signal']).not.toBe(yellow['primary.main']);
    expect(yellow['role.onSignal']).not.toBe(ON_BRAND);
    expect(yellow['role.onSignal']).toBe(resolveScheme({}, { hue: LIGHT_HUE.hue }, 'light')['role.onSignal']);
    expect(resolveScheme({ 'role.onSignal': TUNED }, LIGHT_HUE, 'light')['role.onSignal']).toBe(TUNED);
    const darkHueOnly = resolveScheme({}, { hue: LIGHT_HUE.hue }, 'dark')['role.onSignal'];
    expect(resolveScheme({}, LIGHT_HUE, 'dark')['role.onSignal']).toBe(darkHueOnly);
    for (const scheme of SCHEMES) {
      expect(resolveScheme({}, LIGHT_HUE, scheme)['role.onDangerFill'], scheme).toBe(
        resolveScheme({}, { hue: LIGHT_HUE.hue }, scheme)['role.onDangerFill'],
      );
    }
  });

  it('gives role.onDangerFill the onBrand value when the error fill has the brand colour, unless it is tuned', () => {
    for (const scheme of SCHEMES) {
      const at = DEFAULT_BRAND_PACK.schemes[scheme];
      const record: SchemeRecord = { 'primary.main': at['error.main'] as string };
      const input: BrandInput = { ...brand, onBrand: ON_BRAND };
      const label = (extra: SchemeRecord) => resolveScheme({ ...record, ...extra }, input, scheme)['role.onDangerFill'];
      expect(label({}), scheme).toBe(ON_BRAND);
      expect(label({ 'role.onDangerFill': at['role.onDangerFill'] as string }), scheme).toBe(ON_BRAND);
      expect(label({ 'role.onDangerFill': TUNED }), scheme).toBe(TUNED);
      expect(resolveScheme(record, input, scheme)['error.contrastText'], scheme).toBe(at['error.contrastText']);
    }
  });

  it('leaves role.onPrimary alone when the pack has no onBrand', () => {
    for (const scheme of SCHEMES) {
      const atDefaultHue = resolveScheme({}, brand, scheme)['role.onPrimary'];
      expect(atDefaultHue, scheme).toBe(brandRoles(scheme)['onPrimary']);
    }
  });
});

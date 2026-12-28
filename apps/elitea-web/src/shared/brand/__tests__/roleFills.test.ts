import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { buildEliteaTheme } from '../buildTheme';
import { formatHex, hslaToRgba } from '../color';
import { MuiChip } from '../mui-overrides/MuiChip';
import { WCAG_AA_NORMAL_TEXT, contrastRatio } from '../preview';
import { DEFAULT_BRAND_PACK } from '../tokens';
import { resolveScheme } from '../toMuiPalette';

/**
 * A chip and an alert paint their fill from a role and read their label from
 * the legacy layer. A pack that states only the role must still get a label
 * that reads on the painted colour (ADR-0062 stage 4).
 */
const SCHEMES = ['light', 'dark'] as const;
/** A colour no default id carries, the way roles.test.ts builds one. */
const colour = (h: number, l: number): string => formatHex(hslaToRgba({ h, s: 0.7, l, a: 1 }));
/** Fills that the default label of their scheme cannot be read on: light fills in light, dark fills in dark. */
const FILLS = {
  light: { 'role.primary': colour(50, 0.6), 'role.success': colour(140, 0.8), 'role.warning': colour(45, 0.8), 'role.dangerFill': colour(0, 0.8) },
  dark: { 'role.primary': colour(240, 0.2), 'role.success': colour(140, 0.15), 'role.warning': colour(30, 0.15), 'role.dangerFill': colour(0, 0.15) },
} as const;
const STATED = colour(200, 0.3);
const INK = colour(0, 0.1);

const colourAt = (palette: unknown, id: string): string =>
  id.split('.').reduce<unknown>((node, key) => (node as Record<string, unknown>)[key], palette) as string;
const roleOnly = () =>
  buildEliteaTheme({ ...DEFAULT_BRAND_PACK, brand: { hue: DEFAULT_BRAND_PACK.brand.hue }, schemes: { light: FILLS.light, dark: FILLS.dark } });

/** The ids that a filled chip or alert paints: the fill and the label on it. */
const PAIRS: readonly (readonly [string, keyof (typeof FILLS)['light'], string])[] = [
  ['chip primary', 'role.primary', 'primary.contrastText'],
  ['lead badge', 'role.primary', 'role.onPrimary'],
  ['chip success', 'role.success', 'success.contrastText'],
  ['chip warning', 'role.warning', 'warning.contrastText'],
  ['chip error', 'role.dangerFill', 'role.onDangerFill'],
  ['alert success', 'role.success', 'success.contrastText'],
  ['alert warning', 'role.warning', 'warning.contrastText'],
  ['alert error', 'role.dangerFill', 'role.onDangerFill'],
];

const ROLE_MAINS = [['primary', 'primary.main'], ['success', 'success.main'], ['warning', 'warning.main'], ['dangerFill', 'error.main']] as const;

describe('a pack that states only the fill roles', () => {
  it.each(PAIRS)('%s: the label reads on the painted fill, in both schemes', (_name, fill, label) => {
    const theme = roleOnly();
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette;
      expect(colourAt(palette, fill), `${scheme} ${fill}`).toBe(FILLS[scheme][fill]);
      expect(contrastRatio(colourAt(palette, label), colourAt(palette, fill)), `${scheme} ${label}`).toBeGreaterThanOrEqual(
        WCAG_AA_NORMAL_TEXT,
      );
    }
  });

  it('paints the filled chips from those ids', () => {
    const theme = roleOnly();
    const CHIPS = [
      ['primary', 'role-primary', 'primary-contrastText'],
      ['success', 'role-success', 'success-contrastText'],
      ['warning', 'role-warning', 'warning-contrastText'],
      ['error', 'role-dangerFill', 'role-onDangerFill'],
    ] as const;
    for (const [color, fill, label] of CHIPS) {
      const entry = (MuiChip?.variants ?? []).find((v) => JSON.stringify(v.props) === JSON.stringify({ variant: 'filled', color }));
      if (typeof entry?.style !== 'function') throw new Error(`no chip variant for ${color}`);
      const style = (entry.style as (arg: unknown) => Record<string, string>)({ theme, ownerState: {} });
      expect(style['background']).toContain(`-palette-${fill}`);
      expect(style['color']).toContain(`-palette-${label}`);
    }
  });

  it('keeps the brand-coloured button as it is: its fill and label are not roles', () => {
    const theme = roleOnly();
    const reference = buildEliteaTheme(DEFAULT_BRAND_PACK);
    for (const scheme of SCHEMES) {
      const own = theme.colorSchemes[scheme]?.palette;
      const base = reference.colorSchemes[scheme]?.palette;
      for (const id of ['background.button.primary.default', 'text.button.primary']) {
        expect(colourAt(own, id), `${scheme} ${id}`).toBe(colourAt(base, id));
      }
      expect(
        contrastRatio(colourAt(own, 'text.button.primary'), colourAt(own, 'background.button.primary.default')),
      ).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
    }
  });

  it('gives the legacy main the colour of the role', () => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme(FILLS[scheme], DEFAULT_BRAND_PACK.brand, scheme);
      for (const [role, main] of ROLE_MAINS) {
        expect(resolved[main], `${scheme} ${main}`).toBe(resolved[`role.${role}`]);
      }
    }
  });
});

describe('a pack that states both the role and the legacy main', () => {
  it('keeps both as stated, and gives the label it does not state a colour that reads on the fill', () => {
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({ 'role.success': FILLS.light['role.success'], 'success.main': STATED }, DEFAULT_BRAND_PACK.brand, scheme);
      expect(resolved['role.success'], scheme).toBe(FILLS.light['role.success']);
      expect(resolved['success.main'], scheme).toBe(STATED);
      expect(contrastRatio(resolved['success.contrastText'] as string, resolved['role.success'] as string), scheme).toBeGreaterThanOrEqual(WCAG_AA_NORMAL_TEXT);
    }
  });

  it('keeps a label that the pack states for the fill', () => {
    const resolved = resolveScheme({ 'role.dangerFill': FILLS.light['role.dangerFill'], 'role.onDangerFill': INK }, DEFAULT_BRAND_PACK.brand, 'light');
    expect(resolved['role.onDangerFill']).toBe(INK);
    expect(resolved['error.main']).toBe(FILLS.light['role.dangerFill']);
  });
});

describe('the default pack and the packs of the client brands', () => {
  it('resolves the default pack to its own values, in both schemes', () => {
    for (const scheme of SCHEMES) {
      const record = DEFAULT_BRAND_PACK.schemes[scheme];
      const resolved = resolveScheme(record, DEFAULT_BRAND_PACK.brand, scheme);
      for (const [id, value] of Object.entries(record)) expect(resolved[id], `${scheme} ${id}`).toBe(value);
    }
  });

  const MANIFESTS = ['brand/elitea', 'brand/sample', 'docs/brand-template/brand/acme'];
  it.each(MANIFESTS)('%s: a pack with its hue only keeps each fill and its label as derived', (folder) => {
    const root = join(import.meta.dirname, '..', '..', '..', '..', '..', '..');
    const { hue } = (JSON.parse(readFileSync(join(root, folder, 'brand.json'), 'utf8')) as { brand: { hue: string } }).brand;
    for (const scheme of SCHEMES) {
      const resolved = resolveScheme({}, { hue }, scheme);
      for (const [role, main] of ROLE_MAINS) {
        expect(resolved[main], `${scheme} ${main}`).toBe(resolved[`role.${role}`]);
      }
      expect(resolved['role.onDangerFill'], scheme).toBe(resolved['error.contrastText']);
    }
  });
});

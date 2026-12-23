import { describe, expect, it } from 'vitest';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import { buildEliteaTheme } from '../buildTheme';
import { formatHex, hslaToRgba } from '../color';
import { floorContrast, washOver } from '../contrast';
import { CONTRAST_FLOORS } from '../contrastFloors';
import { contrastRatio } from '../preview';
import type { BrandInput, SchemeRecord } from '../schema';
import { DEFAULT_BRAND_PACK, LEGACY_ROLES, ROLE_GROUP } from '../tokens';
import type { SchemeName } from '../toMuiPalette';
import { resolveScheme } from '../toMuiPalette';

/**
 * ADR-0062 Amendment 3: `role.primaryText` and the contrast floor.
 *
 * The floor moves a DERIVED colour to the least lightness that reads on the
 * surfaces of its contract pairs; a colour the pack tunes always wins; and the
 * default pack, which states every colour already readable, resolves as before.
 */

const SCHEMES = ['light', 'dark'] as const;
const brand = DEFAULT_BRAND_PACK.brand;
const roleId = (role: string) => `${ROLE_GROUP}.${role}`;
const brandRoles = (scheme: SchemeName) => BRAND_TOKENS.schemes[scheme] as Record<string, string>;
const hueOnly = (h: number, s = 0.7, l = 0.5): BrandInput => ({ hue: formatHex(hslaToRgba({ h, s, l, a: 1 })) });
const grey = (l: number): string => formatHex(hslaToRgba({ h: 0, s: 0, l, a: 1 }));
const TUNED = formatHex(hslaToRgba({ h: 17, s: 0.5, l: 0.4, a: 1 }));

/** The roles the floor holds to their contract pairs: those of tokens.json that are read as text or an edge. */
const FLOORED = ['signal', 'aiText', 'danger', 'success', 'warning', 'borderStrong'] as const;

/** The surfaces `role.primaryText` is held to: each base surface, bare and under the outlined button's hover fill. */
function primaryTextSurfaces(resolved: Record<string, string>): string[] {
  const fill = resolved['background.button.secondary.default'] as string;
  return ['bg', 'surface', 'elevated'].flatMap((name) => {
    const base = resolved[roleId(name)] as string;
    return [base, washOver(fill, base)];
  });
}

const worst = (color: string, surfaces: readonly string[]): number =>
  Math.min(...surfaces.map((surface) => contrastRatio(color, surface) as number));

describe('the floors the page ships', () => {
  it('are the contract pairs of tokens.json for the floored roles, in every scheme', () => {
    const roles: readonly string[] = FLOORED;
    const shipped = CONTRAST_FLOORS.flatMap(({ role, surfaces, min }) => surfaces.map((bg) => `${role} on ${bg} ${min}`));
    for (const scheme of SCHEMES) {
      const stated = BRAND_TOKENS.contrast
        .filter((pair) => roles.includes(pair.fg) && (pair.schemes as readonly string[]).includes(scheme))
        .map((pair) => `${pair.fg} on ${pair.bg} ${pair.min}`);
      expect([...shipped].sort(), scheme).toEqual(stated.sort());
    }
  });
});

describe('role.primaryText in the default pack', () => {
  it('is the brand colour as text: unchanged indigo in light, the same hue made lighter in dark', () => {
    expect(brandRoles('light')['primaryText']).toBe(brandRoles('light')['primary']);
    expect(brandRoles('dark')['primaryText']).not.toBe(brandRoles('dark')['primary']);
  });

  it('states what the floor gives role.primary, in both schemes', () => {
    for (const scheme of SCHEMES) {
      const record = DEFAULT_BRAND_PACK.schemes[scheme];
      const surfaces = primaryTextSurfaces(record);
      const floored = floorContrast(record[roleId('primary')] as string, surfaces, 4.5, scheme === 'dark' ? 'lighter' : 'darker');
      expect(floored.toLowerCase(), scheme).toBe((record[roleId('primaryText')] as string).toLowerCase());
      expect(worst(record[roleId('primaryText')] as string, surfaces), scheme).toBeGreaterThanOrEqual(4.5);
    }
  });
});

describe('the default pack resolves as before (identity)', () => {
  it('gives every id its stated value, for no record, for the whole record, and at the default hue', () => {
    for (const scheme of SCHEMES) {
      const stated = { ...DEFAULT_BRAND_PACK.schemes[scheme] };
      expect(resolveScheme({}, brand, scheme), `${scheme} none`).toEqual(stated);
      expect(resolveScheme(stated, brand, scheme), `${scheme} all`).toEqual(stated);
      expect(resolveScheme({}, { hue: brand.hue }, scheme), `${scheme} hue only`).toEqual(stated);
    }
  });

  it('moves none of the existing roles: each already reads on its contract pairs', () => {
    for (const scheme of SCHEMES) {
      const roles = brandRoles(scheme);
      for (const pair of BRAND_TOKENS.contrast) {
        if (!(FLOORED as readonly string[]).includes(pair.fg) || !(pair.schemes as readonly string[]).includes(scheme)) continue;
        const bg = roles[pair.bg] as string;
        const moved = floorContrast(roles[pair.fg] as string, [bg], pair.min, scheme === 'dark' ? 'lighter' : 'darker');
        expect(moved, `${scheme} ${pair.fg} on ${pair.bg}`).toBe(roles[pair.fg]);
      }
    }
  });
});

describe('the floor, over the hue of the brand', () => {
  const HUES = Array.from({ length: 72 }, (_, i) => i * 5);

  it('gives role.primaryText 4.5:1 on every surface and its hover fill, in both schemes', () => {
    for (const scheme of SCHEMES) {
      for (const h of HUES) {
        const resolved = resolveScheme({}, hueOnly(h), scheme);
        const text = resolved[roleId('primaryText')] as string;
        expect(worst(text, primaryTextSurfaces(resolved)), `${scheme} hue ${h} ${text}`).toBeGreaterThanOrEqual(4.5);
      }
    }
  });

  it('holds every floored role to exactly its contract pairs, in both schemes', () => {
    for (const scheme of SCHEMES) {
      for (const h of HUES) {
        const resolved = resolveScheme({}, hueOnly(h), scheme);
        for (const pair of BRAND_TOKENS.contrast) {
          if (!(FLOORED as readonly string[]).includes(pair.fg) || !(pair.schemes as readonly string[]).includes(scheme)) continue;
          const fg = resolved[roleId(pair.fg)] as string;
          const bg = resolved[roleId(pair.bg)] as string;
          expect(contrastRatio(fg, bg), `${scheme} hue ${h} ${pair.fg} ${fg} on ${pair.bg} ${bg}`).toBeGreaterThanOrEqual(pair.min);
        }
      }
    }
  });

  it('keeps the legacy id of a floored role at the role colour, so links and status text follow', () => {
    for (const scheme of SCHEMES) {
      for (const h of HUES) {
        const resolved = resolveScheme({}, hueOnly(h), scheme);
        for (const [role, ids] of Object.entries(LEGACY_ROLES)) {
          expect(resolved[ids[0] as string], `${scheme} hue ${h} ${role}`).toBe(resolved[roleId(role)]);
        }
      }
    }
  });

  it('floors a pack that states only primary.main from that colour', () => {
    for (const scheme of SCHEMES) {
      for (const h of HUES) {
        const primary = formatHex(hslaToRgba({ h, s: 0.8, l: 0.5, a: 1 }));
        const resolved = resolveScheme({ 'primary.main': primary }, brand, scheme);
        expect(resolved[roleId('primary')], `${scheme} hue ${h}`).toBe(primary);
        expect(worst(resolved[roleId('primaryText')] as string, primaryTextSurfaces(resolved)), `${scheme} hue ${h}`).toBeGreaterThanOrEqual(4.5);
      }
    }
  });

  it('keeps a hue-only brand readable when the colour is grey, very light or very dark', () => {
    // A grey has no hue and repaints the palette red: a known, separate defect. Readability holds regardless.
    for (const input of [hueOnly(0, 0, 0.5), hueOnly(60, 1, 0.97), hueOnly(240, 1, 0.03), hueOnly(0, 0, 1), hueOnly(0, 0, 0)]) {
      for (const scheme of SCHEMES) {
        const resolved = resolveScheme({}, input, scheme);
        expect(worst(resolved[roleId('primaryText')] as string, primaryTextSurfaces(resolved)), `${scheme} ${input.hue}`).toBeGreaterThanOrEqual(4.5);
        for (const pair of BRAND_TOKENS.contrast) {
          if (!(FLOORED as readonly string[]).includes(pair.fg) || !(pair.schemes as readonly string[]).includes(scheme)) continue;
          expect(
            contrastRatio(resolved[roleId(pair.fg)] as string, resolved[roleId(pair.bg)] as string),
            `${scheme} ${input.hue} ${pair.fg} on ${pair.bg}`,
          ).toBeGreaterThanOrEqual(pair.min);
        }
      }
    }
  });
});

describe('a value that the pack tunes always wins', () => {
  it('keeps a tuned role, readable or not', () => {
    // A low-contrast colour on purpose: the editor's contrast warnings are advisory (ADR-0024).
    const unreadable = formatHex(hslaToRgba({ h: 60, s: 1, l: 0.5, a: 1 }));
    for (const scheme of SCHEMES) {
      for (const role of ['primaryText', ...FLOORED]) {
        const record: SchemeRecord = { [roleId(role)]: unreadable };
        expect(resolveScheme(record, hueOnly(90), scheme)[roleId(role)], `${scheme} ${role}`).toBe(unreadable);
        expect(resolveScheme(record, brand, scheme)[roleId(role)], `${scheme} ${role} at the default hue`).toBe(unreadable);
      }
    }
  });

  it('keeps a role that a tuned legacy id sets, and the id itself', () => {
    for (const scheme of SCHEMES) {
      for (const role of ['signal', 'success', 'warning', 'danger']) {
        const id = (LEGACY_ROLES[role] as readonly string[])[0] as string;
        const resolved = resolveScheme({ [id]: TUNED }, hueOnly(90), scheme);
        expect(resolved[roleId(role)], `${scheme} ${role}`).toBe(TUNED);
        expect(resolved[id], `${scheme} ${id}`).toBe(TUNED);
      }
    }
  });

  it('keeps a pin at the default under another hue', () => {
    for (const scheme of SCHEMES) {
      const pinned = DEFAULT_BRAND_PACK.schemes[scheme][roleId('primaryText')] as string;
      expect(resolveScheme({ [roleId('primaryText')]: pinned }, hueOnly(90), scheme)[roleId('primaryText')], scheme).toBe(pinned);
    }
  });

  it('floors only what is not tuned, in the same pack', () => {
    const resolved = resolveScheme({ [roleId('signal')]: TUNED }, hueOnly(60), 'light');
    expect(resolved[roleId('signal')]).toBe(TUNED);
    expect(worst(resolved[roleId('primaryText')] as string, primaryTextSurfaces(resolved))).toBeGreaterThanOrEqual(4.5);
    expect(contrastRatio(resolved[roleId('success')] as string, resolved[roleId('bg')] as string)).toBeGreaterThanOrEqual(4.5);
  });

  it('measures a floored role against the surfaces the pack tunes', () => {
    const tunedBg = formatHex(hslaToRgba({ h: 50, s: 0.6, l: 0.85, a: 1 }));
    const resolved = resolveScheme({ [roleId('bg')]: tunedBg }, hueOnly(90), 'light');
    expect(resolved[roleId('bg')]).toBe(tunedBg);
    expect(contrastRatio(resolved[roleId('success')] as string, tunedBg)).toBeGreaterThanOrEqual(4.5);
  });
});

describe('a tuned surface on the far side of the scheme', () => {
  const STATUS = ['signal', 'danger', 'success', 'warning', 'aiText'] as const;
  const cases: [SchemeName, string][] = [
    ['light', grey(0)],
    ['light', formatHex(hslaToRgba({ h: 240, s: 0.5, l: 0.13, a: 1 }))],
    ['dark', grey(1)],
    ['dark', formatHex(hslaToRgba({ h: 240, s: 1, l: 0.97, a: 1 }))],
  ];

  it('never leaves a derived colour worse than it was, and never at the extreme it cannot read on', () => {
    for (const [scheme, surface] of cases) {
      const record: SchemeRecord = { [roleId('bg')]: surface, [roleId('surface')]: surface, [roleId('elevated')]: surface };
      const resolved = resolveScheme(record, hueOnly(35), scheme);
      for (const role of [...STATUS, 'primaryText']) {
        const value = resolved[roleId(role)] as string;
        const stated = DEFAULT_BRAND_PACK.schemes[scheme][roleId(role)] as string;
        expect(contrastRatio(value, surface) as number, `${scheme} ${surface} ${role}`).toBeGreaterThanOrEqual(
          Math.min(contrastRatio(stated, surface) as number, 4.5),
        );
        expect(value, `${scheme} ${surface} ${role}`).not.toBe(surface);
      }
    }
  });

  it('reads on a black bg in the light scheme', () => {
    const record: SchemeRecord = { [roleId('bg')]: grey(0), [roleId('surface')]: grey(0), [roleId('elevated')]: grey(0) };
    const resolved = resolveScheme(record, hueOnly(35), 'light');
    for (const role of ['danger', 'success']) {
      expect(contrastRatio(resolved[roleId(role)] as string, grey(0)) as number, role).toBeGreaterThanOrEqual(4.5);
    }
  });
});

describe('brand.onBrand on a floored signal', () => {
  it('leaves the derived label, which reads on the floored fill', () => {
    const yellow: BrandInput = { hue: hueOnly(47, 1, 0.5).hue, onBrand: grey(0) };
    const resolved = resolveScheme({}, yellow, 'light');
    expect(resolved[roleId('signal')]).not.toBe(resolved['primary.main']);
    expect(resolved[roleId('onSignal')]).not.toBe(grey(0));
    expect(contrastRatio(resolved[roleId('onSignal')] as string, resolved[roleId('signal')] as string) as number).toBeGreaterThanOrEqual(4.5);
  });
});

describe('the built theme carries the role', () => {
  it('resolves role.primaryText in both schemes, and as a theme variable', () => {
    const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
    for (const scheme of SCHEMES) {
      const palette = theme.colorSchemes[scheme]?.palette as unknown as Record<string, Record<string, string>>;
      expect(palette[ROLE_GROUP]?.['primaryText'], scheme).toBe(brandRoles(scheme)['primaryText']);
    }
    expect(theme.vars.palette.role.primaryText).toBe(
      `var(--el-palette-role-primaryText, ${BRAND_TOKENS.schemes.dark.primaryText})`,
    );
  });
});

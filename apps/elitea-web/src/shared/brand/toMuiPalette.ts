import type { PaletteOptions } from '@mui/material/styles';

import { BRAND_TOKENS } from '@elitea/client-core/brand';

import type { DeriveContext } from './color';
import type { ContrastDirection } from './contrast';
import { hueOf, rehue } from './color';
import { floorContrast, washOver } from './contrast';
import type { BrandInput, SchemeRecord } from './schema';
import { BRAND_ANCHOR_TOKEN, DEFAULT_BRAND_PACK, LEGACY_ROLES, ROLE_GROUP } from './tokens';

/** The two schemes a pack always carries. `hc` is optional and not built yet. */
export type SchemeName = 'light' | 'dark';

/**
 * Token ids the default pack states for a scheme — the derivation catalogue.
 * A pack that omits a token gets the reference value re-hued; a pack that
 * adds an id outside the catalogue gets it verbatim.
 */
export function catalogueFor(scheme: SchemeName): readonly string[] {
  return Object.keys(DEFAULT_BRAND_PACK.schemes[scheme]);
}

/** Hue of `scheme`'s reference accent — what a pack's `brand.hue` replaces. */
function anchorHueFor(scheme: SchemeName): number {
  const anchor = DEFAULT_BRAND_PACK.schemes[scheme][BRAND_ANCHOR_TOKEN];
  if (anchor === undefined) {
    throw new Error(`default pack has no ${BRAND_ANCHOR_TOKEN} in the ${scheme} scheme`);
  }
  return hueOf(anchor);
}

/**
 * Hue rotation applied to `scheme`'s brand family for a given pack hue.
 *
 * The reference is the SCHEME'S OWN accent, not a single global one. That is
 * what makes one `brand.hue` land both schemes on the same hue even though the
 * baseline's two accents are 104° apart (§4.1 Blocker 1).
 */
export function hueDeltaFor(scheme: SchemeName, brand: BrandInput): number {
  return hueOf(brand.hue) - anchorHueFor(scheme);
}

/**
 * The token that paints the outlined button's hover fill: the wash that a
 * brand colour used as a label or an edge has to stay readable on.
 */
const HOVER_FILL_TOKEN = 'background.button.secondary.default';

/** WCAG AA for normal text: the floor of `role.primaryText`. */
const PRIMARY_TEXT_MIN = 4.5;

/**
 * The roles that hold a contract pair in `tokens.json` and are read as text, an
 * icon or an edge, with the pairs the floor holds them to. Not here: a role
 * that is only a fill or a label on a fill (`onPrimary`, `onSignal`), the
 * neutrals, and the non-text `ai`.
 */
const FLOORED_ROLES: readonly string[] = ['signal', 'aiText', 'danger', 'success', 'warning', 'borderStrong'];

interface Floor {
  role: string;
  /** The surface roles the role is held against, without the group. */
  surfaces: string[];
  min: number;
}

/** The contract pairs of `FLOORED_ROLES` in `scheme`, one entry per role and minimum. */
function floorsFor(scheme: SchemeName): Floor[] {
  const floors: Floor[] = [];
  for (const pair of BRAND_TOKENS.contrast) {
    if (!FLOORED_ROLES.includes(pair.fg) || !(pair.schemes as readonly string[]).includes(scheme)) continue;
    const entry = floors.find((f) => f.role === pair.fg && f.min === pair.min);
    if (entry === undefined) floors.push({ role: pair.fg, surfaces: [pair.bg], min: pair.min });
    else entry.surfaces.push(pair.bg);
  }
  return floors;
}

/** Everything one scheme's derivation needs, computed once per build. */
function deriveContextFor(scheme: SchemeName, brand: BrandInput): DeriveContext {
  return {
    deltaDeg: hueDeltaFor(scheme, brand),
    brandHueDeg: hueOf(brand.hue),
    anchorHueDeg: anchorHueFor(scheme),
  };
}

/**
 * Resolve one scheme's full token record: the pack's own values, plus a
 * derived value for every catalogue id the pack does not state.
 *
 * This is where §4.1 Blocker 1 is resolved. The default pack states every id
 * per scheme, so derivation is fully shadowed and rendering is byte-equal
 * to the baseline (N4). A tenant pack that states only `brand.hue` states
 * zero tokens, so every id is derived and the whole surface repaints —
 * accents, neutrals and gradients alike — from one field.
 *
 * A role (`role.<name>`) takes the first value the pack states differently
 * from what that id resolves to when it is not stated (its default, re-hued):
 * the role id itself, then its legacy id in `tokens/legacy-roles.json`
 * (ADR-0062 decision 1.4). So a hand-tuned deployment keeps its colours in
 * the roles, and an id pinned at its default under another hue keeps that
 * pin. If neither counts, the role resolves as every other id above: its
 * stated value, or its default re-hued (decision 1.6). An id stated with the
 * value it gets anyway is not a tuning: at the default hue the file layer can
 * state every id of the product default, and none of them then overrides a
 * role. `onBrand` gives its value to each label role of `onBrandRoles` whose
 * fill resolves to the brand anchor's colour, unless the pack tunes the label
 * or its legacy id. `toMuiPalette` always gives it to `primary.contrastText`.
 */
export function resolveScheme(
  record: SchemeRecord,
  brand: BrandInput,
  scheme: SchemeName,
): Record<string, string> {
  const reference = DEFAULT_BRAND_PACK.schemes[scheme];
  const context = deriveContextFor(scheme, brand);
  const resolved: Record<string, string> = {};
  for (const id of catalogueFor(scheme)) {
    const stated = record[id];
    resolved[id] = stated ?? rehue(reference[id] as string, context);
  }
  const tunes = (id: string): boolean => {
    const stated = record[id];
    const unstated = reference[id];
    return stated !== undefined && (unstated === undefined || !sameColour(stated, rehue(unstated, context)));
  };
  for (const [role, legacyIds] of Object.entries(LEGACY_ROLES)) {
    const roleId = `${ROLE_GROUP}.${role}`;
    const source = [roleId, ...legacyIds].find(tunes);
    if (source !== undefined) resolved[roleId] = record[source] as string;
  }
  const own = (id: string): string => record[id] ?? rehue(reference[id] as string, context);
  applyFloors(resolved, scheme, tunes, own);
  if (brand.onBrand !== undefined) giveOnBrand(resolved, brand.onBrand, scheme, tunes);
  for (const [id, value] of Object.entries(record)) {
    resolved[id] ??= value;
  }
  return resolved;
}

/**
 * The readable floor (ADR-0062 Amendment 3). Only a DERIVED value is moved: a
 * role that the pack tunes (itself or its legacy id) is its owner's choice
 * and keeps its colour, as ADR-0024 says of contrast warnings.
 *
 *  - `role.primaryText` is the resolved `role.primary` as text, icon or thin
 *    edge, moved just far enough to reach 4.5:1 on `bg`, `surface` and
 *    `elevated`, each also under the outlined button's hover fill.
 *  - Each role of `FLOORED_ROLES` is held to exactly its contract pairs of
 *    `tokens.json`, at their minimum. A role on the legacy map gives its
 *    legacy id the same colour, as it does when tuned, so the screens that
 *    still read the legacy id (links, status text) change with it.
 *
 * It runs before `giveOnBrand`: a label follows a fill that still resolves to
 * the brand anchor, and a floored fill no longer does.
 */
function applyFloors(
  resolved: Record<string, string>,
  scheme: SchemeName,
  tunes: (id: string) => boolean,
  own: (id: string) => string,
): void {
  const direction: ContrastDirection = scheme === 'dark' ? 'lighter' : 'darker';
  const rootId = (name: string): string => `${ROLE_GROUP}.${name}`;
  const pinned = (name: string): boolean => [rootId(name), ...(LEGACY_ROLES[name] ?? [])].some(tunes);
  /** The floored colour, spelled as the id already has it when that is the same colour. */
  const settle = (id: string, floored: string): string => (sameColour(own(id), floored) ? own(id) : floored);

  if (!pinned('primaryText')) {
    const bases = ['bg', 'surface', 'elevated'].map((name) => resolved[rootId(name)] as string);
    const fill = resolved[HOVER_FILL_TOKEN] as string;
    const surfaces = bases.flatMap((base) => [base, washOver(fill, base)]);
    const id = rootId('primaryText');
    resolved[id] = settle(id, floorContrast(resolved[rootId('primary')] as string, surfaces, PRIMARY_TEXT_MIN, direction));
  }
  for (const { role, surfaces, min } of floorsFor(scheme)) {
    if (pinned(role)) continue;
    const id = rootId(role);
    const before = resolved[id] as string;
    const grounds = surfaces.map((name) => resolved[rootId(name)] as string);
    const floored = settle(id, floorContrast(before, grounds, min, direction));
    resolved[id] = floored;
    if (floored !== before) {
      for (const legacyId of LEGACY_ROLES[role] ?? []) resolved[legacyId] = floored;
    }
  }
}

/**
 * Give `onBrand` to each label of `onBrandRoles` whose fill resolves to the
 * brand anchor's colour, unless the pack tunes the label or its legacy id.
 */
function giveOnBrand(
  resolved: Record<string, string>,
  onBrand: string,
  scheme: SchemeName,
  tunes: (id: string) => boolean,
): void {
  const anchor = resolved[BRAND_ANCHOR_TOKEN] as string;
  for (const { label, fill } of onBrandRoles(scheme)) {
    const labelIds = [`${ROLE_GROUP}.${label}`, ...(LEGACY_ROLES[label] ?? [])];
    const fillValue = resolved[`${ROLE_GROUP}.${fill}`];
    if (fillValue !== undefined && sameColour(fillValue, anchor) && !labelIds.some(tunes)) {
      resolved[`${ROLE_GROUP}.${label}`] = onBrand;
    }
  }
}

/**
 * The label roles of `scheme`, each `role.on<Name>` with its fill
 * `role.<name>`, both without the group. `resolveScheme` gives `brand.onBrand`
 * to a label whose fill resolves to the brand anchor's colour: such a fill is
 * the brand colour, so its label must follow `onBrand`, as
 * `primary.contrastText` does. With the default pack's colours this is
 * `role.onPrimary` in both schemes and `role.onSignal` in light; a tuned
 * Signal of another colour keeps its own label.
 */
function onBrandRoles(scheme: SchemeName): { label: string; fill: string }[] {
  const prefix = `${ROLE_GROUP}.on`;
  return catalogueFor(scheme).flatMap((id) => {
    const name = id.slice(prefix.length);
    if (!id.startsWith(prefix) || name === '' || name[0] !== name[0]?.toUpperCase()) return [];
    const fill = `${name[0]?.toLowerCase()}${name.slice(1)}`;
    return catalogueFor(scheme).includes(`${ROLE_GROUP}.${fill}`) ? [{ label: `on${name}`, fill }] : [];
  });
}

/**
 * Colours compare without regard to hex case: a hand-edited package can
 * spell hex in lower case, and the colour is the same.
 */
function sameColour(a: string, b: string): boolean {
  return a.toLowerCase() === b.toLowerCase();
}

/** Expand `a.b.c` -> nested objects. Throws on an id that shadows a group. */
export function unflatten(record: Record<string, string>): Record<string, unknown> {
  const root: Record<string, unknown> = {};
  for (const [id, value] of Object.entries(record)) {
    const parts = id.split('.');
    let node = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const key = parts[i] as string;
      const next = node[key];
      if (next === undefined) {
        node[key] = {};
      } else if (typeof next !== 'object' || next === null) {
        throw new Error(`token id ${id} nests under the leaf ${parts.slice(0, i + 1).join('.')}`);
      }
      node = node[key] as Record<string, unknown>;
    }
    const leaf = parts[parts.length - 1] as string;
    if (typeof node[leaf] === 'object' && node[leaf] !== null) {
      throw new Error(`token id ${id} collides with a group of the same name`);
    }
    node[leaf] = value;
  }
  return root;
}

/**
 * Pack scheme record -> MUI palette (spec §4.2 tier 2).
 *
 * Deviation from the §4.2 snippet, deliberate and total: the snippet calls
 * `toMuiPalette(pack.schemes.light, pack.brand)`. The scheme NAME is a third
 * argument because it is needed twice — to set `palette.mode` (MUI's own
 * light/dark component logic reads it, even with CSS variables on) and to
 * pick the scheme's reference ramp and brand anchor. Nothing else differs.
 *
 * `palette.error` and `palette.success` are not special-cased here: the
 * default pack carries them as ordinary token ids (`error.main`, …), so they
 * arrive through the same path as every other token and are white-labelable
 * like every other token. What §4.2 mandates is that they EXIST, and the
 * contract test asserts they resolve to pack values rather than MUI defaults.
 *
 * The single cast is the boundary between the pack's open token vocabulary
 * and MUI's closed `PaletteOptions` type; `tokens/palette.augment.d.ts`
 * types the READ side (`theme.vars.palette.*`) so component authors never
 * touch an `any`.
 */
export function toMuiPalette(
  record: SchemeRecord,
  brand: BrandInput,
  scheme: SchemeName,
): PaletteOptions {
  const palette = unflatten(resolveScheme(record, brand, scheme));
  palette['mode'] = scheme;
  if (brand.onBrand !== undefined) {
    // `onBrand` is the foreground the pack wants on brand-coloured surfaces;
    // MUI's name for exactly that is primary.contrastText. The `primary`
    // group is guaranteed to exist: `hueDeltaFor` (called by `resolveScheme`
    // above) throws unless the reference pack carries BRAND_ANCHOR_TOKEN,
    // and that token lives inside it.
    (palette['primary'] as Record<string, unknown>)['contrastText'] = brand.onBrand;
  }
  return palette;
}

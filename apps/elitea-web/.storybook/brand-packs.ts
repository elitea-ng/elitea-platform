import { BrandPack, DEFAULT_BRAND_PACK } from '../src/shared/brand';
import { HOSTILE_BRAND_PACK_WITH_LABEL } from '../src/shared/brand/__tests__/hostilePack';

/**
 * The brand packs a story can render in (`globals.brand`, `.storybook/preview.tsx`).
 *
 * `compact` is the default pack in compact density: the spacing unit is 6 px
 * instead of 8 (`buildTheme.ts`, `spacing`).
 *
 * `foreign` is the hostile pack of the brand contract test (ADR-0024: every
 * screen must survive a foreign brand) with `brand.onBrand`.
 */
export const BRAND_PACKS = {
  default: DEFAULT_BRAND_PACK,
  compact: BrandPack.parse({ ...DEFAULT_BRAND_PACK, shape: { ...DEFAULT_BRAND_PACK.shape, density: 'compact' } }),
  foreign: HOSTILE_BRAND_PACK_WITH_LABEL,
} as const;

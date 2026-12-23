import { expect } from 'storybook/test';

// Relative, as in `.storybook/preview.tsx`, which imports this file.
import { DEFAULT_COLOR_SCHEME } from '../shared/brand';

/**
 * The variants a page template is shown in (ADR-0062 stage 3): each one is a
 * set of Storybook globals that `.storybook/preview.tsx` turns into a theme.
 * A story sets them in its `globals`, so the variant is a story of its own:
 * the toolbar is a viewer's switch, and the test run does not use it.
 */
export interface StoryVariant {
  readonly scheme: 'dark' | 'light';
  /** A key of `BRAND_PACKS` in `.storybook/brand-packs.ts`. */
  readonly brand: 'default' | 'compact' | 'foreign';
  readonly dir: 'ltr' | 'rtl';
}

export const DEFAULT_STORY_VARIANT: StoryVariant = { scheme: DEFAULT_COLOR_SCHEME, brand: 'default', dir: 'ltr' };

export const STORY_VARIANTS = {
  dark: { scheme: 'dark', brand: 'default', dir: 'ltr' },
  light: { scheme: 'light', brand: 'default', dir: 'ltr' },
  // Dark: in light, a light brand hue gives the derived muted text and the
  // selected tab a contrast under 4.5:1. That comes from how the product
  // derives colours from the hue, not from a template, so the stories do not test it.
  foreign: { scheme: 'dark', brand: 'foreign', dir: 'ltr' },
  rtl: { scheme: 'dark', brand: 'default', dir: 'rtl' },
  compact: { scheme: 'dark', brand: 'compact', dir: 'ltr' },
} as const satisfies Record<string, StoryVariant>;

/** The story's globals, with the defaults for any the story does not set. */
export function storyVariant(globals: Readonly<Record<string, unknown>>): StoryVariant {
  return {
    scheme: globals['scheme'] === 'light' || globals['scheme'] === 'dark' ? globals['scheme'] : DEFAULT_COLOR_SCHEME,
    brand: globals['brand'] === 'compact' || globals['brand'] === 'foreign' ? globals['brand'] : 'default',
    dir: globals['dir'] === 'rtl' ? 'rtl' : 'ltr',
  };
}

/**
 * The page really rendered in its variant: the scheme MUI wrote on the
 * document, the text direction and the style cache that mirrors for it, the
 * spacing unit of the density (8 px or 6 px) and the foreign brand's font.
 * Pass the entry of `STORY_VARIANTS` the story asks for, not the variant read
 * back from its globals: a variant that never reached the story would then
 * agree with itself and pass.
 */
export async function expectVariant(canvasElement: HTMLElement, variant: StoryVariant): Promise<void> {
  const root = document.documentElement;
  await expect(root.getAttribute('data-el-scheme')).toBe(variant.scheme);
  await expect(getComputedStyle(canvasElement).direction).toBe(variant.dir);
  // The class prefix of `createRtlStyleCache()`: `dir` alone does not mirror the physical styles.
  await expect(canvasElement.querySelector('[class*="muirtl-"]') !== null).toBe(variant.dir === 'rtl');
  const spacing = getComputedStyle(root).getPropertyValue('--el-spacing').trim();
  await expect(spacing).toBe(variant.brand === 'default' ? '0.5rem' : '0.375rem');
  const serif = getComputedStyle(document.body).fontFamily.includes('Georgia');
  await expect(serif).toBe(variant.brand === 'foreign');
}

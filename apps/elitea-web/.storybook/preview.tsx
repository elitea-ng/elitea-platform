import { useMemo, type ReactNode } from 'react';

import type { Decorator, Preview } from '@storybook/react-vite';

import type { EmotionCache } from '@emotion/cache';
import { CacheProvider } from '@emotion/react';
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';

// Relative import, not the `@/*` alias: tsgolint's type-aware pass only
// fully resolves the alias for files inside tsconfig's `src` root; verified
// by isolated repro (identical content lints clean under `src/`, errors
// under `.storybook/` — see oxlint no-unsafe-assignment/no-unsafe-call at
// this file's `buildEliteaTheme` call site with the `@/` form). A relative
// import avoids the discrepancy without touching the (F2-owned) lint config.
import { createRtlStyleCache } from '../src/app/providers/rtlStyleCache';
import { buildEliteaTheme } from '../src/shared/brand';
import { DEFAULT_STORY_VARIANT, storyVariant, type StoryVariant } from '../src/test/storyVariants';

import { BRAND_PACKS } from './brand-packs';

/**
 * spec §6.4 — project-level Storybook annotations.
 *
 * Every story renders inside the real Elitea theme (built from a brand pack
 * of `./brand-packs.ts`), because the whole point of R-T7 is that components
 * read `theme.vars.palette.*` — a story with no `ThemeProvider` would render
 * unstyled and could not catch a raw-token regression visually.
 *
 * The variant comes from the story's globals (`src/test/storyVariants.ts`):
 * scheme, brand pack, text direction. A story with no globals renders as
 * before: the default pack, the dark scheme, left to right, emotion's default
 * cache. Right to left takes the app's own cache, `createRtlStyleCache()`,
 * and the theme's `direction`, as `app/providers/BrandThemeProvider.tsx` does,
 * so a story fails where the product fails.
 *
 * `storageManager={null}`: the scheme is the story's, never one a previous
 * story left in localStorage.
 *
 * `a11y.test: 'error'` is the fix for the old app's defect (§6.4 / this
 * unit's brief): `apps/elitea-ui/.storybook/preview.js` set `'todo'`, so a
 * real violation could only ever produce a warning, never fail CI.
 */
let rtlCache: EmotionCache | undefined;

function ThemeFrame({
  variant,
  children,
}: {
  readonly variant: StoryVariant;
  readonly children: ReactNode;
}): ReactNode {
  const { scheme, brand, dir } = variant;
  const theme = useMemo(() => buildEliteaTheme(BRAND_PACKS[brand], undefined, dir), [brand, dir]);
  // Before the first render, as `app/applyStartLocale.ts` sets it before the app mounts.
  document.documentElement.dir = dir;
  const themed = (
    <ThemeProvider key={`${scheme}-${brand}-${dir}`} theme={theme} defaultMode={scheme} storageManager={null}>
      <CssBaseline />
      {children}
    </ThemeProvider>
  );
  if (dir === 'ltr') return themed;
  rtlCache ??= createRtlStyleCache();
  return <CacheProvider value={rtlCache}>{themed}</CacheProvider>;
}

const withEliteaTheme: Decorator = (Story, context) => (
  <ThemeFrame variant={storyVariant(context.globals)}>
    <Story />
  </ThemeFrame>
);

const preview: Preview = {
  decorators: [withEliteaTheme],
  globalTypes: {
    scheme: {
      description: 'Colour scheme',
      toolbar: { title: 'Scheme', icon: 'mirror', items: ['dark', 'light'], dynamicTitle: true },
    },
    brand: {
      description: 'Brand pack',
      toolbar: { title: 'Brand', icon: 'paintbrush', items: ['default', 'compact', 'foreign'], dynamicTitle: true },
    },
    dir: {
      description: 'Text direction',
      toolbar: { title: 'Direction', icon: 'transfer', items: ['ltr', 'rtl'], dynamicTitle: true },
    },
  },
  initialGlobals: { ...DEFAULT_STORY_VARIANT },
  parameters: {
    a11y: {
      test: 'error',
    },
    controls: {
      matchers: {
        color: /(background|color)$/i,
        date: /Date$/i,
      },
    },
  },
};

export default preview;

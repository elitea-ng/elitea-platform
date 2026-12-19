/**
 * The emotion cache for a right-to-left language: its RTL plugin mirrors
 * every physical style (`paddingLeft` → `paddingRight`, …), and the prefixer
 * keeps the vendor prefixes emotion's default cache adds. `app/applyStartLocale.ts` loads
 * this module only for an RTL language (`app/providers/BrandThemeProvider.tsx`).
 *
 * `stylis` in `package.json` is pinned to the version `@emotion/cache` runs
 * (4.2.0): a prefixer from another stylis version makes `::placeholder` rules
 * throw `Cannot read properties of undefined (reading 'push')`.
 * `.github/dependabot.yml` keeps the nightly bump off it.
 */
import createCache, { type EmotionCache } from '@emotion/cache';
import rtlPlugin from '@mui/stylis-plugin-rtl';
import { prefixer } from 'stylis';

export function createRtlStyleCache(): EmotionCache {
  return createCache({ key: 'muirtl', stylisPlugins: [prefixer, rtlPlugin] });
}

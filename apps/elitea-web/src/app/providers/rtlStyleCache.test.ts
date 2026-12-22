import { createRequire } from 'node:module';
import { resolve } from 'node:path';

import createCache from '@emotion/cache';
import { describe, expect, it } from 'vitest';

import { createRtlStyleCache } from './rtlStyleCache';

// A search field's placeholder rule: stylis runs its `lift` step on
// `::placeholder`, the step that crashed when the prefixer came from another
// stylis version than the one `@emotion/cache` runs.
const STYLES = 'padding-left:4px;user-select:none;&::placeholder{color:red;}';
const APP_DIR = resolve(import.meta.dirname, '../../..');

function render(cache: ReturnType<typeof createCache>, key: string): string {
  cache.insert(`.${key}`, { name: key, styles: STYLES }, cache.sheet, true);
  return cache.sheet.tags.map((tag) => tag.textContent).join('');
}

describe('createRtlStyleCache', () => {
  it('inserts a rule with a placeholder without an error', () => {
    const cache = createRtlStyleCache();

    expect(() => render(cache, 'rtl-a')).not.toThrow();
  });

  it('mirrors the physical side and keeps the vendor prefixes of the default cache', () => {
    const rtl = render(createRtlStyleCache(), 'rtl-b');
    const ltr = render(createCache({ key: 'ltr' }), 'ltr-b');

    expect(rtl).toContain('padding-right:4px');
    expect(rtl).not.toContain('padding-left');
    expect(ltr).toContain('-webkit-user-select:none');
    expect(rtl).toContain('-webkit-user-select:none');
    expect(rtl).toContain('::-webkit-input-placeholder');
  });

  it('pins stylis to the version @emotion/cache runs', () => {
    // Read the installed copies, not the range `@emotion/cache` declares.
    const requireFromApp = createRequire(resolve(APP_DIR, 'package.json'));
    const requireFromEmotion = createRequire(requireFromApp.resolve('@emotion/cache'));
    const versionOf = (from: NodeJS.Require): string | undefined =>
      (from('stylis/package.json') as { version?: string }).version;
    const manifest = requireFromApp('./package.json') as { dependencies?: Record<string, string> };

    expect(versionOf(requireFromApp)).toBe(versionOf(requireFromEmotion));
    expect(manifest.dependencies?.['stylis']).toBe(versionOf(requireFromEmotion));
  });
});

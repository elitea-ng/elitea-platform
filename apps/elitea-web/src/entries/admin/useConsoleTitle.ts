import { useEffect } from 'react';

import { t } from '@/shared/i18n';

/**
 * The title of the browser tab: "<product> Console", from the product name of
 * the resolved brand pack and the language of the person. The fixed text of
 * `index.html` is what shows until the bundle runs (and what a build for a
 * client brand rewrites, `scripts/brand-web.mjs`).
 */
export function useConsoleTitle(): void {
  useEffect(() => {
    document.title = t('pages.admin.nav.title', '{{product}} Console');
  }, []);
}

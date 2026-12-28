/**
 * The texts a unit test sees, and the check that none is missing.
 *
 * The running app adds the desktop and the route catalogues when their entry
 * or component loads. A test renders one component without its entry, so every
 * desktop text was reported as a missing key: tens of thousands of lines in
 * each CI run, and the few keys that really were missing went unseen. Here all
 * English catalogues are present, and a key that none of them holds fails the
 * test that asked for it.
 */
import { i18n } from '@/shared/i18n';

const CATALOGUES = import.meta.glob<Record<string, string>>('../**/i18n/en.*.json', { import: 'default', eager: true });

/** The tests of the i18n module itself ask for keys that do not exist. */
const PRETEND_KEY = /^demo\./;

const missing = new Set<string>();

export function registerEveryCatalogue(): void {
  // A copy: i18next merges into the object it was given, which is the module
  // `en.json` that a test may import to see what the shared catalogue holds.
  const shared: unknown = structuredClone(i18n.getResourceBundle('en', 'translation'));
  i18n.removeResourceBundle('en', 'translation');
  i18n.addResourceBundle('en', 'translation', shared);
  for (const catalogue of Object.values(CATALOGUES)) i18n.addResourceBundle('en', 'translation', catalogue, true, false);
  i18n.on('missingKey', (_languages: readonly string[], _namespace: string, key: string) => {
    if (!PRETEND_KEY.test(key)) missing.add(key);
  });
}

/** The missing keys since the last call. */
export function takeMissingKeys(): string[] {
  const keys = [...missing];
  missing.clear();
  return keys;
}

/**
 * #3493 — the Code node's `package_lock`: a resolved package
 * (`<name>@<version>`, or an `https://` module URL) to its expected
 * integrity. The editor shows it as one `<package> <integrity>` pair per
 * line. The bounds match the worker's and Main's: 1 to 2048 entries, a key
 * of at most 512 and a value of at most 256 printable characters.
 */
type CodePackageLock = Readonly<Record<string, string>>;

const PRINTABLE = /^[\x21-\x7e]+$/;
const MAX_ENTRIES = 2048;

export function formatCodePackageLock(lock: unknown): string {
  if (!lock || typeof lock !== 'object' || Array.isArray(lock)) return '';
  return Object.entries(lock as Record<string, unknown>)
    .map(([key, value]) => `${key} ${String(value)}`)
    .join('\n');
}

function validKey(key: string): boolean {
  return key.length <= 512 && PRINTABLE.test(key) && (key.startsWith('https://') || key.slice(1).includes('@'));
}

/** `undefined` clears the lock; `null` is text that does not parse. */
export function parseCodePackageLock(text: string): CodePackageLock | undefined | null {
  const lines = text.split('\n').map(line => line.trim()).filter(line => line !== '');
  if (lines.length === 0) return undefined;
  if (lines.length > MAX_ENTRIES) return null;
  const lock: Record<string, string> = {};
  for (const line of lines) {
    const [key = '', value = '', ...rest] = line.split(/\s+/);
    if (rest.length > 0 || !validKey(key) || value.length > 256 || !PRINTABLE.test(value) || Object.hasOwn(lock, key)) {
      return null;
    }
    lock[key] = value;
  }
  return lock;
}

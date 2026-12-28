/**
 * Which secrets a toolkit's settings point at a host they do not allow
 * (issue 4105). It runs at Save and only warns: the server is the authority
 * and refuses a reference to such a secret when the toolkit runs, so the
 * warning tells the person before that happens.
 *
 * It reads the same addresses the server reads out of a settings document
 * (`secrethosts.DestinationsIn`): every text that starts with a web scheme and
 * the text of every key that ends in url, uri, endpoint, host, hostname,
 * server or domain; headers and env are not addresses. Hosts a toolkit type
 * adds on its own (a vendor host) are known to the server only.
 */
import { hostListAllows } from '@/shared/lib/secretHosts';

export interface SecretHostWarning {
  readonly secret: string;
  readonly host: string;
}

const REFERENCE = /\{\{secret\.([A-Za-z0-9_]+)\}\}/g;
const ADDRESS_KEY = /(url|uri|endpoint|host|hostname|server|domain)$/i;
const SKIPPED_KEYS = new Set(['headers', 'env']);
const SCHEME = /^(https?|wss?):\/\//i;
const MAX_DEPTH = 32;

function addressOf(text: string, key: string): string | undefined {
  const value = text.trim();
  if (value === '' || value.length > 2048 || /\s/.test(value) || value.includes('{{secret.')) return undefined;
  if (SCHEME.test(value)) return value;
  if (!ADDRESS_KEY.test(key)) return undefined;
  return value.includes('://') ? value : `https://${value}`;
}

function walk(value: unknown, key: string, depth: number, refs: Set<string>, addresses: Set<string>): void {
  if (depth > MAX_DEPTH) return;
  if (typeof value === 'string') {
    for (const match of value.matchAll(REFERENCE)) refs.add(match[1]!);
    const address = addressOf(value, key);
    if (address !== undefined) addresses.add(address);
  } else if (Array.isArray(value)) {
    value.forEach((item) => walk(item, key, depth + 1, refs, addresses));
  } else if (typeof value === 'object' && value !== null) {
    for (const [name, item] of Object.entries(value)) {
      // A reference in a header or an env value still counts; only its text is no address.
      walk(item, name, depth + 1, refs, SKIPPED_KEYS.has(name.toLowerCase()) ? new Set<string>() : addresses);
    }
  }
}

function hostOf(address: string): string {
  try {
    return new URL(address).hostname;
  } catch {
    return address;
  }
}

/**
 * `bound` maps a secret name to its list of allowed hosts (only secrets that
 * have one). One warning for each secret and host that the list does not allow.
 */
export function secretHostWarnings(
  settings: Readonly<Record<string, unknown>> | undefined,
  bound: ReadonlyMap<string, readonly string[]>,
): SecretHostWarning[] {
  if (settings === undefined || bound.size === 0) return [];
  const refs = new Set<string>();
  const addresses = new Set<string>();
  walk(settings, '', 0, refs, addresses);
  const warnings: SecretHostWarning[] = [];
  for (const secret of [...refs].sort()) {
    const list = bound.get(secret);
    if (list === undefined || list.length === 0) continue;
    for (const address of [...addresses].sort()) {
      if (!hostListAllows(list, address)) warnings.push({ secret, host: hostOf(address) });
    }
  }
  return warnings;
}

/**
 * The image host policy of rendered markdown (ADR-0058 section 3, story
 * E3.11b, issue 2384).
 *
 * A browser fetches a markdown image with no click, so an image address in an
 * answer is a way to send data out of the page. Under `allowlist` an image
 * loads only when its address is relative or on one of the deployment's own
 * origins, is a `data:image/` URI, or names a host of the platform's list
 * (`markdown_image_hosts` on the platform settings route, issue 2658). Any
 * other image is shown as a link that needs a click (`applyImagePolicy.ts`).
 * Under `open` every image loads, which is the behaviour before the setting.
 *
 * The host grammar is the server's (`libs/go/egresslib`, `ParseHostEntry`):
 * an exact host (`images.example.com`), a host and port
 * (`images.example.com:8443`, that port only), `*.example.com` (names under
 * example.com, never example.com itself and never an IP address) and an IP
 * literal (`192.0.2.7`, `::1`, `[::1]:8443`). Entries are lower case and in
 * their ASCII (xn--) form. The URL's host is read with the URL parser, so a
 * userinfo part (`https://allowed.example@other.example/`) is decided on the
 * real host, the host is lower-cased and in its xn-- form, an IP literal is
 * in its canonical form, and a trailing dot is dropped before the compare.
 */

export type ImagePolicy =
  | { readonly mode: 'open' }
  | {
      readonly mode: 'allowlist';
      /** The deployment's own origins (the page's and the API's): always allowed. The first one resolves a relative address. */
      readonly origins: readonly string[];
      /** The effective host list, in the server's grammar. */
      readonly hosts: readonly string[];
    };

/** Every image loads: the default of a caller that provides no policy (stories, the admin console). */
export const OPEN_IMAGE_POLICY: ImagePolicy = { mode: 'open' };

/**
 * The policy while the settings have not been read: only the deployment's own
 * origins and `data:` images. A short state; the page re-renders once the
 * settings arrive.
 */
export function closedImagePolicy(origins: readonly string[]): ImagePolicy {
  return { mode: 'allowlist', origins, hosts: [] };
}

/**
 * The policy the platform settings name. Only an explicit `open` opens: a mode
 * that is missing, null or one the client does not know reads as `allowlist`
 * (fail closed, issue 3758), so a server that predates the setting, or one
 * that answers without the key, never turns images on by omission.
 */
export function imagePolicyFromSettings(
  mode: string | null | undefined,
  hosts: readonly string[] | null | undefined,
  origins: readonly string[],
): ImagePolicy {
  if (mode === 'open') return OPEN_IMAGE_POLICY;
  return { mode: 'allowlist', origins, hosts: hosts ?? [] };
}

interface HostEntry {
  readonly wildcard: boolean;
  /** The exact host, or the wildcard's suffix with its leading dot (`.example.com`). */
  readonly host: string;
  /** '' when the entry names no port. */
  readonly port: string;
}

const PORT = /^\d{1,5}$/;
const IPV4 = /^\d{1,3}(?:\.\d{1,3}){3}$/;

function isIpLiteral(host: string): boolean {
  return host.includes(':') || IPV4.test(host);
}

function splitPort(raw: string): { host: string; port: string } {
  if (raw.startsWith('[')) {
    const close = raw.indexOf(']');
    const rest = raw.slice(close + 1);
    return { host: raw.slice(1, close), port: rest.startsWith(':') ? rest.slice(1) : '' };
  }
  const colon = raw.lastIndexOf(':');
  // More than one colon and no brackets: a bare IPv6 literal, no port.
  if (colon === -1 || raw.indexOf(':') !== colon) return { host: raw, port: '' };
  return { host: raw.slice(0, colon), port: raw.slice(colon + 1) };
}

/** One list entry, or null when it is not in the grammar (it then matches nothing). */
export function parseHostEntry(raw: string): HostEntry | null {
  const { host, port } = splitPort(raw.trim().toLowerCase());
  if (port !== '' && !PORT.test(port)) return null;
  if (host.startsWith('*.')) {
    const suffix = host.slice(1).replace(/\.+$/, '');
    return suffix.length > 1 && !suffix.includes('*') ? { wildcard: true, host: suffix, port } : null;
  }
  const exact = host.replace(/\.$/, '');
  return exact === '' || exact.includes('*') ? null : { wildcard: false, host: exact, port };
}

function defaultPort(protocol: string): string {
  return protocol === 'https:' ? '443' : '80';
}

function entryMatches(entry: HostEntry, host: string, port: string): boolean {
  if (entry.port !== '' && entry.port !== port) return false;
  if (!entry.wildcard) return entry.host === host;
  return !isIpLiteral(host) && host.length > entry.host.length && host.endsWith(entry.host);
}

/** The URL's host as the list compares it: no brackets, no trailing dot. */
function comparableHost(url: URL): string {
  const host = url.hostname.startsWith('[') ? url.hostname.slice(1, -1) : url.hostname;
  return host.replace(/\.$/, '');
}

function parseUrl(raw: string, base: string): URL | null {
  try {
    return new URL(raw, base);
  } catch {
    return null;
  }
}

/** Whether a host of the list allows this http(s) URL. */
function hostAllowed(url: URL, hosts: readonly string[]): boolean {
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return false;
  const host = comparableHost(url);
  const port = url.port === '' ? defaultPort(url.protocol) : url.port;
  return hosts.some((raw) => {
    const entry = parseHostEntry(raw);
    return entry !== null && entryMatches(entry, host, port);
  });
}

/** Whether an image at `src` may load under `policy`. */
export function imageAllowed(src: string, policy: ImagePolicy): boolean {
  if (policy.mode === 'open') return true;
  const trimmed = src.trim();
  if (/^data:image\//i.test(trimmed)) return true;
  const url = parseUrl(trimmed, policy.origins[0] ?? 'about:blank');
  if (url === null) return false;
  if (policy.origins.includes(url.origin)) return true;
  return hostAllowed(url, policy.hosts);
}

/**
 * The addresses of a `srcset`, read as the HTML parser reads them ("parse a
 * srcset attribute"): white space and commas before a candidate are skipped,
 * the address runs to the next white space, a comma at its end ends the
 * candidate, and otherwise the descriptor runs to the next comma outside
 * parentheses. So `a.png 1x,b.png 2x` is two candidates, and a `data:` URI
 * keeps its comma.
 */
const isSpace = (c: string | undefined): boolean => c !== undefined && /\s/.test(c);

/** The index after the descriptor that starts at `from`: the next comma outside parentheses, or the end. */
function descriptorEnd(srcset: string, from: number): number {
  let depth = 0;
  for (let i = from; i < srcset.length; i += 1) {
    const c = srcset[i];
    if (c === ',' && depth === 0) return i;
    if (c === '(') depth += 1;
    if (c === ')') depth = Math.max(0, depth - 1);
  }
  return srcset.length;
}

export function srcsetAddresses(srcset: string): string[] {
  const out: string[] = [];
  let i = 0;
  while (i < srcset.length) {
    while (i < srcset.length && (isSpace(srcset[i]) || srcset[i] === ',')) i += 1;
    const start = i;
    while (i < srcset.length && !isSpace(srcset[i])) i += 1;
    const token = srcset.slice(start, i);
    const address = token.replace(/,+$/, '');
    // A comma at the end of the address ends the candidate; otherwise a descriptor follows.
    if (address === token) i = descriptorEnd(srcset, i);
    if (address !== '') out.push(address);
  }
  return out;
}

/** Whether every candidate of a `srcset` may load; one that names no address fails closed. */
export function srcsetAllowed(srcset: string, policy: ImagePolicy): boolean {
  if (policy.mode === 'open') return true;
  const addresses = srcsetAddresses(srcset);
  return addresses.length > 0 && addresses.every((address) => imageAllowed(address, policy));
}

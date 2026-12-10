import { identity } from '@/config/identity';

/**
 * The path of an app link as the handlers in `src/linking/` read it: the app's scheme
 * (`elitea://…`) or the bare path expo-router hands over, split into raw segments before
 * any URL normalisation.
 *
 * `namespace` is the first segment, percent-decoded and lower-cased, cut at a decoded `/`,
 * so `security%2Fsignals%2F..` still names `security` and is handled (and refused) by that
 * namespace's handler instead of falling through to the router unchanged.
 * `unsafe` is true when any segment is a dot segment (`.`, `..`) once decoded, or carries an
 * encoded `/` or `\`, or cannot be decoded: a handler then opens its own safe default, never
 * a route built from the segments.
 */
export interface AppLinkPath {
  namespace: string;
  /** The raw segments, the first included (never decoded). */
  segments: string[];
  query: string;
  unsafe: boolean;
}

function decoded(segment: string): string | null {
  try {
    return decodeURIComponent(segment);
  } catch {
    return null;
  }
}

/** Splits an app link, or null when it carries another scheme. */
export function splitAppLink(raw: string): AppLinkPath | null {
  let rest = raw.trim();
  const schemeMatch = /^([a-z][a-z0-9+.-]*):\/\//i.exec(rest);
  if (schemeMatch) {
    const scheme = schemeMatch[1]!.toLowerCase();
    if (!identity.connectSchemes.some((s) => s.toLowerCase() === scheme)) return null;
    rest = rest.slice(schemeMatch[0].length);
  }
  rest = rest.replace(/^\/+/, '');
  const at = rest.search(/[?#]/);
  const pathPart = at === -1 ? rest : rest.slice(0, at);
  const query = at === -1 || rest[at] === '#' ? '' : rest.slice(at + 1).split('#', 1)[0]!;
  const segments = pathPart.split('/').filter(Boolean);
  const unsafe = segments.some((segment) => {
    const text = decoded(segment);
    return text === null || text === '.' || text === '..' || /[/\\]/.test(text);
  });
  const first = decoded(segments[0] ?? '') ?? '';
  return { namespace: first.split(/[/\\]/, 1)[0]!.toLowerCase(), segments, query, unsafe };
}

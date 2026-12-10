/**
 * The text rules of the client telemetry scrubber (ADR-0058 §12, E9.2): what
 * every string of an error report goes through before it leaves the device.
 * The server applies its own scrubber again (E9.1b); this is the first net,
 * not the only one.
 *
 * Each rule replaces what it finds with a fixed marker, so running the rules
 * twice gives the same text. The marker never repeats any part of the value.
 */

/** What a removed credential value becomes. */
export const REDACTED = '[redacted]';
/** What a JSON Web Token becomes. */
export const JWT_MARKER = '[jwt]';
/** What a long opaque token becomes. */
export const TOKEN_MARKER = '[token]';
/** What the home directory becomes. */
export const HOME_MARKER = '~';

// The home directory in the three platforms' spellings, also inside a
// `file://` URL and a stack frame. A POSIX home counts only where a path
// starts (the text's start, a space, a bracket, a quote, `@`, `=`, `:` or the
// slash of `file://`), so a web address's `/home/...` path is kept. The user
// name ends at a separator, a space, a quote, a bracket or the `:line:column`
// of a frame.
const WINDOWS_HOME = /\b[A-Za-z]:[\\/]+Users[\\/]+[^\\/\s:'"()<>]+/gi;
const MAC_HOME = /(^|[\s('"@=:]|file:\/\/)\/Users\/[^/\s:'"()<>]+/g;
const LINUX_HOME = /(^|[\s('"@=:]|file:\/\/)\/home\/[^/\s:'"()<>]+/g;
// The user and password of a URL (`scheme://user:pass@host`).
const URL_USERINFO = /\b([a-z][a-z0-9+.-]*:\/\/)[^\s/?#@"'<>()]+@/gi;

// `Authorization: Bearer x`, `authorization=x`: the whole value, its scheme
// included.
const AUTHORIZATION = /\b(proxy-authorization|authorization)(\s*[=:]\s*)(?:(?:bearer|basic|token|digest)\s+)?[^\s,;"'<>()]+/gi;
const BEARER = /\bbearer\s+[A-Za-z0-9._~+/-]+=*/gi;
// A personal access token in the v2 format (issue 2960), its prefix and id
// included: the whole token goes, not only its long tail.
const PAT = /\belitea_pat_[0-9]+_[A-Za-z0-9_-]+/g;
const JWT = /\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*/g;
// A URL's query string and fragment. A stack frame's `:line:column` after
// them is kept.
const URL_QUERY = /\b([a-z][a-z0-9+.-]*:\/\/[^\s?#"'<>()]*)([?#][^\s"'<>()]*)/gi;
const FRAME_POSITION = /(?::\d+){1,2}$/;
// A credential parameter anywhere in the text: `password=x`, `token: x`.
const CREDENTIAL_PARAM =
  /\b(access_token|refresh_token|id_token|client_secret|api[_-]?key|apikey|password|passwd|secret|token|session_?id|cookie|set-cookie|signature|x-api-key)\b(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s&,;"'<>()]+)/gi;
// A long run of token characters with both letters and digits: an API key, a
// session id, a base64 or hex secret.
const OPAQUE = /[A-Za-z0-9_+=-]{32,}/g;
const HAS_LETTER = /[A-Za-z]/;
const HAS_DIGIT = /[0-9]/;

/** One string of a report with every text rule applied. */
export function scrubText(text: string): string {
  return scrubCredentials(
    text
      .replace(WINDOWS_HOME, HOME_MARKER)
      .replace(MAC_HOME, (_match, start: string) => `${start}${HOME_MARKER}`)
      .replace(LINUX_HOME, (_match, start: string) => `${start}${HOME_MARKER}`),
  );
}

/** Every rule but the home directory's (a route is never a file path). */
function scrubCredentials(text: string): string {
  return text
    .replace(PAT, TOKEN_MARKER)
    .replace(URL_USERINFO, (_match, scheme: string) => `${scheme}${REDACTED}@`)
    .replace(AUTHORIZATION, (_match, name: string, separator: string) => `${name}${separator}${REDACTED}`)
    .replace(BEARER, `Bearer ${REDACTED}`)
    .replace(JWT, JWT_MARKER)
    .replace(URL_QUERY, (_match, url: string, query: string) => url + (FRAME_POSITION.exec(query)?.[0] ?? ''))
    .replace(CREDENTIAL_PARAM, (_match, name: string, separator: string) => `${name}${separator}${REDACTED}`)
    .replace(OPAQUE, (run) => (HAS_LETTER.test(run) && HAS_DIGIT.test(run) ? TOKEN_MARKER : run));
}

const ORIGIN = /^[a-z][a-z0-9+.-]*:\/\/[^/?#]*/i;
const QUERY_AND_FRAGMENT = /[?#].*$/s;

/**
 * A route as a report may carry it: never a full URL. The origin, the query
 * and the fragment go; what is left goes through the credential rules of
 * {@link scrubText} (not the home rule: `/home/dashboard` is a route). The
 * server keeps it only if it is one of its route templates (E9.1b).
 */
export function scrubRoute(route: string): string {
  return scrubCredentials(route.replace(ORIGIN, '').replace(QUERY_AND_FRAGMENT, ''));
}

/** The UTF-8 length of `text`, without a TextEncoder (not in every runtime). */
export function utf8Length(text: string): number {
  let bytes = 0;
  for (const char of text) bytes += charBytes(char);
  return bytes;
}

function charBytes(char: string): number {
  const point = char.codePointAt(0) ?? 0;
  if (point < 0x80) return 1;
  if (point < 0x800) return 2;
  if (point < 0x10000) return 3;
  return 4;
}

/** `text` cut to at most `maxBytes` of UTF-8, never inside a character. */
export function cutToBytes(text: string, maxBytes: number): string {
  if (text.length <= maxBytes / 4 || utf8Length(text) <= maxBytes) return text;
  let used = 0;
  let out = '';
  for (const char of text) {
    const bytes = charBytes(char);
    if (used + bytes > maxBytes) break;
    used += bytes;
    out += char;
  }
  return out;
}

/**
 * The list of allowed hosts of a project secret (issue 4105), as the browser
 * reads it. The server is the authority: it normalises a list on save and
 * checks every reference when a secret is resolved. This module only helps the
 * form: it refuses an entry before the request, and it tells a person that a
 * toolkit points a secret at a host the secret does not allow.
 *
 * `services/elitea-main/internal/secrethosts/testdata/vectors.json` is the
 * shared test table: the Go matcher and this one pass the same entries.
 */

const MAX_ENTRIES = 32;
const MAX_ENTRY_LENGTH = 261;
const DEFAULT_PORTS: Readonly<Record<string, string>> = { 'http:': '80', 'https:': '443', 'ws:': '80', 'wss:': '443' };
const LABEL = /^[a-z0-9]([a-z0-9_-]*[a-z0-9])?$/;
const IPV4 = /^\d{1,3}(\.\d{1,3}){3}$/;
const IPV6 = /^[0-9a-f:.]+$/;
const FORBIDDEN = /[\s/\\@?#]|:\/\//;

interface ParsedEntry {
  readonly wildcard: boolean;
  readonly host: string;
  readonly port: string;
  readonly text: string;
}

function asciiHost(host: string): string | null {
  try {
    return new URL(`http://${host}`).hostname;
  } catch {
    return null;
  }
}

function validName(host: string, wildcard: boolean): boolean {
  if (IPV4.test(host)) return !wildcard && host.split('.').every((part) => Number(part) <= 255);
  const labels = host.split('.');
  if (wildcard && labels.length < 2) return false;
  return labels.every((label) => LABEL.test(label));
}

function splitPort(rest: string): { host: string; port: string } | null {
  if (rest.startsWith('[')) {
    const close = rest.indexOf(']');
    if (close < 0) return null;
    const tail = rest.slice(close + 1);
    if (tail !== '' && !/^:\d+$/.test(tail)) return null;
    return { host: rest.slice(1, close), port: tail.slice(1) };
  }
  const colons = rest.split(':').length - 1;
  if (colons > 1) return { host: rest, port: '' };
  if (colons === 1) {
    const at = rest.indexOf(':');
    return { host: rest.slice(0, at), port: rest.slice(at + 1) };
  }
  return { host: rest, port: '' };
}

function validPort(port: string): boolean {
  if (port === '') return true;
  const number = Number(port);
  return /^\d+$/.test(port) && number >= 1 && number <= 65535;
}

/** The host part of an entry in its ASCII form, or `null` when it is no host name. */
function asciiOf(host: string, wildcard: boolean): string | null {
  const lower = host.toLowerCase().replace(/\.$/, '');
  if (lower.includes(':')) return wildcard || !IPV6.test(lower) ? null : lower;
  const ascii = asciiHost(lower);
  return ascii !== null && validName(ascii, wildcard) ? ascii : null;
}

interface EntryParts {
  readonly wildcard: boolean;
  readonly host: string;
  readonly port: string;
}

/** The three parts of an entry as typed, or `null` for text that is not shaped like an entry. */
function entryParts(raw: string): EntryParts | null {
  const entry = raw.trim();
  if (entry === '' || entry.length > MAX_ENTRY_LENGTH || FORBIDDEN.test(entry)) return null;
  const wildcard = entry.startsWith('*.');
  const split = splitPort(wildcard ? entry.slice(2) : entry);
  if (!split || split.host === '' || split.host.includes('*') || !validPort(split.port)) return null;
  return { wildcard, host: split.host, port: split.port };
}

function parseEntry(raw: string): ParsedEntry | null {
  const parts = entryParts(raw);
  if (parts === null) return null;
  const host = asciiOf(parts.host, parts.wildcard);
  if (host === null) return null;
  const port = parts.port === '' ? '' : String(Number(parts.port));
  const bracket = host.includes(':') && port !== '' ? `[${host}]` : host;
  const text = `${parts.wildcard ? '*.' : ''}${bracket}${port === '' ? '' : `:${port}`}`;
  return { wildcard: parts.wildcard, host, port, text };
}

/** The entry as the server writes it, or `null` when the server refuses it. */
export function normalizeHostEntry(raw: string): string | null {
  return parseEntry(raw)?.text ?? null;
}

/** The entries of a text field: separated by commas, semicolons, spaces or lines. */
export function splitHostText(text: string): string[] {
  return text.split(/[\s,;]+/).filter((item) => item !== '');
}

export type HostListProblem = 'entry' | 'count';

/** What is wrong with a list a person typed, or `null`. */
export function hostListProblem(entries: readonly string[]): { problem: HostListProblem; entry?: string } | null {
  if (entries.length > MAX_ENTRIES) return { problem: 'count' };
  const bad = entries.find((entry) => normalizeHostEntry(entry) === null);
  return bad === undefined ? null : { problem: 'entry', entry: bad };
}

/** The list the server stores for the entries: normalised, without duplicates. */
export function normalizeHostList(entries: readonly string[]): string[] {
  const out: string[] = [];
  for (const entry of entries) {
    const text = normalizeHostEntry(entry);
    if (text !== null && !out.includes(text)) out.push(text);
  }
  return out;
}

interface Destination {
  readonly host: string;
  readonly port: string;
}

function readableUrl(url: string): { scheme: string; readable: string } | null {
  const trimmed = url.trim();
  const scheme = /^([a-z][a-z0-9+.-]*):\/\//i.exec(trimmed)?.[1]?.toLowerCase();
  if (scheme === undefined || !['http', 'https', 'ws', 'wss', 'tcp'].includes(scheme)) return null;
  // A scheme the URL class treats as opaque keeps its host as typed; read it as http.
  return { scheme, readable: scheme === 'tcp' ? `http://${trimmed.slice('tcp://'.length)}` : trimmed };
}

function destinationOf(url: string): Destination | null {
  const read = readableUrl(url);
  if (read === null) return null;
  let parsed: URL;
  try {
    parsed = new URL(read.readable);
  } catch {
    return null;
  }
  if (parsed.username !== '' || parsed.password !== '') return null;
  const host = parsed.hostname.replace(/^\[|\]$/g, '').replace(/\.$/, '').toLowerCase();
  if (host === '') return null;
  const port = read.scheme === 'tcp' ? parsed.port : parsed.port || DEFAULT_PORTS[`${read.scheme}:`] || '';
  return { host, port };
}

function covers(entry: ParsedEntry, destination: Destination): boolean {
  if (entry.port !== '' && entry.port !== destination.port) return false;
  if (entry.wildcard) return destination.host.endsWith(`.${entry.host}`);
  return destination.host === entry.host;
}

/** Whether a destination is on the list. An empty list allows nothing. */
export function hostListAllows(list: readonly string[], url: string): boolean {
  const destination = destinationOf(url);
  if (destination === null) return false;
  return list.some((raw) => {
    const entry = parseEntry(raw);
    return entry !== null && covers(entry, destination);
  });
}

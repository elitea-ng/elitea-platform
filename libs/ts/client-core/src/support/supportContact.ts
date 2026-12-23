/**
 * The IT support line (ADR-0052 decision 7, client contract 1.45): one line
 * of text an administrator sets, shown in About and Settings of the mobile and
 * desktop apps. Two sources: the device's managed configuration
 * (`support_contact`, set by the MDM) and the workspace policy
 * (`client_policy.support_contact`). The managed one wins.
 *
 * The text is shown as written. At most one link is made from it, and only
 * of three kinds: an email address (`mailto:`), a phone number (`tel:`) or an
 * `https` address. Anything else is plain text, never a link: the line comes
 * from configuration, not from the person, but a `javascript:` or `file:`
 * address in it must still not open.
 */

import { trimEndChars } from '../text/trimChars';

/** The server's bound (`platformconfig.MaxSupportContactRunes`), in characters. */
export const MAX_SUPPORT_CONTACT_CHARS = 200;

export interface SupportContact {
  /** The line as shown. */
  readonly text: string;
  /** `mailto:`, `tel:` or `https:` address to open, or null: text only. */
  readonly href: string | null;
}

// Control characters (C0, DEL, C1) and the bidirectional embeddings, overrides and isolates
// (U+202A..U+202E, U+2066..U+2069), which could make the line read differently from what it is.
// The server applies the same rule (platformconfig plainLine).
// eslint-disable-next-line no-control-regex
const UNSAFE = /[\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069]/u;

/** A configured value as the apps use it: trimmed, one line, bounded; anything else is none. */
export function normalizeSupportContact(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const text = raw.trim();
  if (text === '' || UNSAFE.test(text) || [...text].length > MAX_SUPPORT_CONTACT_CHARS) return null;
  return text;
}

/** Managed beats workspace; each is normalized first, so an invalid managed value does not hide the workspace's. */
export function effectiveSupportContact(managed: unknown, workspace: unknown): string | null {
  return normalizeSupportContact(managed) ?? normalizeSupportContact(workspace);
}

// The local part has at most 64 characters (RFC 5321), and starts where its run of characters does.
const EMAIL = /(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+/;
const HTTPS = /https:\/\/[^\s<>"'`]+/i;
// An https address with a host and no userinfo: `https://host[:port][/path][?query][#fragment]`.
// Parsed here rather than with `URL`, whose React Native polyfill reads an `@` anywhere as userinfo.
const PLAIN_HTTPS = /^https:\/\/[A-Za-z0-9.-]+(?::\d{1,5})?(?:[/?#][^\s]*)?$/i;
// A phone number: written with its country code (`+1 555 0100`) or after a phone word
// (`tel`, `phone`, `call`), so a date or opening hours (`08.00-17.00`) never becomes one.
const PHONE = /(?:\+|\b(?:tel|phone|call)\b[.:]?\s*)(\(?\d[\d\s().-]{5,}\d)/i;

/** The line and the one link made from it: the first https address, else email, else phone number. */
export function supportContactLink(text: string): SupportContact {
  const https = HTTPS.exec(text)?.[0];
  if (https !== undefined) {
    // An https address that is not a plain one (credentials, no host) makes no link at all:
    // its userinfo must not turn into an email link either.
    const href = trimTrailing(https);
    return { text, href: PLAIN_HTTPS.test(href) ? href : null };
  }
  const email = EMAIL.exec(text)?.[0];
  if (email !== undefined) return { text, href: `mailto:${email}` };
  const phone = PHONE.exec(text);
  if (phone !== null) {
    const digits = (phone[1] ?? '').replace(/[^\d]/g, '');
    if (digits.length >= 7 && digits.length <= 15) return { text, href: `tel:${phone[0].startsWith('+') ? '+' : ''}${digits}` };
  }
  return { text, href: null };
}

const SENTENCE_PUNCTUATION = '.,;:!?\'"';

/** Sentence punctuation after an address is not part of it; a `)` or `]` is, when the address opened one. */
function trimTrailing(address: string): string {
  let out = trimEndChars(address, SENTENCE_PUNCTUATION);
  for (const [open, close] of [['(', ')'], ['[', ']']] as const) {
    while (out.endsWith(close) && out.split(close).length > out.split(open).length) out = trimEndChars(out.slice(0, -1), SENTENCE_PUNCTUATION);
  }
  return out;
}

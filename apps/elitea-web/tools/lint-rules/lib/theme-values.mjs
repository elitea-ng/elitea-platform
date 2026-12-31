/**
 * What a theme value written by hand is, for elitea/theme-value (ADR-0062
 * Amendment 6, items 3 and 4): which style key belongs to which kind of the
 * style ratchet, which values of it count, and the fix that the message names.
 * Pure: no AST here, the rule gives each value as a number or as text in which
 * a `${…}` part is the one character READ.
 */
import { readFileSync } from 'node:fs';

import { READ } from './style-values.mjs';

/** Style key → kind. `outline*` counts inside a focus selector only (item 4). */
const KIND_OF_KEY = {
  fontWeight: 'font-weight',
  lineHeight: 'line-height',
  letterSpacing: 'letter-spacing',
  textTransform: 'text-case',
  fontFamily: 'font-family',
  transition: 'transition-duration',
  transitionDuration: 'transition-duration',
  transitionDelay: 'transition-duration',
  WebkitTransition: 'transition-duration',
  boxShadow: 'raw-shadow',
  WebkitBoxShadow: 'raw-shadow',
  textShadow: 'raw-shadow',
  outline: 'focus-ring',
  outlineOffset: 'focus-ring',
  outlineWidth: 'focus-ring',
};

const camel = (property) => property.replace(/-([a-z])/g, (_, letter) => letter.toUpperCase());

/** The kind of a style key, `fontWeight` or `font-weight`; undefined when it has none. */
export function kindOf(key) {
  const name = camel(key);
  return Object.hasOwn(KIND_OF_KEY, name) ? KIND_OF_KEY[name] : undefined;
}

/** A time with its unit, not a part of a name: `120ms`, `0.2s`, `.2s`. */
const TIME_RE = /(?<![\w.-])(\d*\.?\d+)(ms|s)\b/g;

/** The times of a transition in ms, zeros left out. */
function timesMs(text) {
  return [...text.matchAll(TIME_RE)].map(([, n, unit]) => Number(n) * (unit === 's' ? 1000 : 1)).filter((ms) => ms > 0);
}

/** `v` with each function call taken out, the inner ones first: colours have numbers too. */
function withoutCalls(v) {
  let text = v;
  for (let next = text.replace(/[\w-]+\([^()]*\)/g, ''); next !== text; next = text.replace(/[\w-]+\([^()]*\)/g, '')) text = next;
  return text;
}

/** A read with the text that stands on it (`…px`, `…40`), or a length that is not a part of a name or a colour. */
const PART_RE = /…\w*|(?<![\w.#-])-?(?:\d+\.?\d*|\.\d+)(?:px|rem|em)?(?![\w%])/g;

/**
 * True when a shadow layer has a blur, its third length: an edge or a ring has
 * none. A read keeps its place as 0. After the last length it is the colour; the
 * first part of a layer can be the colour or an offset, so both are tried.
 */
function layerHasBlur(layer) {
  const parts = (layer.match(PART_RE) ?? []).map((part) => (/^…(?!(?:px|rem|em)$)/.test(part) ? null : Number.parseFloat(part.replace(READ, '0'))));
  const lengths = parts.slice(0, parts.findLastIndex((part) => part !== null) + 1);
  return lengths[2] > 0 || (lengths[0] === null && lengths[3] > 0);
}

const hasBlur = (shadow) => withoutCalls(shadow).split(',').some(layerHasBlur);

/** The value as text, with no `!important`. */
const plain = (value) => String(value).replace(/!\s*important\s*$/, '').trim();

/** The value as text in which a variable of the theme, with its fallback, is a read. */
const ownText = (value) => plain(value).replace(/var\(--el-[^()]*\)/g, READ);

/** True when `value`, a number or text, is written by hand for a key of `kind`. */
export function isHandWritten(kind, value) {
  const text = ownText(value);
  if (text === '' || text === READ || /^(inherit|initial|unset|revert)$/.test(text)) return false;
  switch (kind) {
    case 'font-weight':
      return /^(\d+|bold|bolder|lighter|normal)$/.test(text);
    case 'line-height':
      return /^[\d.]/.test(text) && Number(text) !== 1;
    case 'letter-spacing':
      return /^-?[\d.]/.test(text) && Number.parseFloat(text) !== 0;
    case 'text-case':
    case 'font-family':
      return true;
    case 'transition-duration':
      return timesMs(text).length > 0;
    case 'raw-shadow':
      // A number is a step of MUI's own shadows, and each step has a blur.
      return typeof value === 'number' ? value > 0 : hasBlur(text);
    case 'focus-ring':
      return /\d/.test(text) && !/^0[a-z]*$/.test(text);
    default:
      return false;
  }
}

/** A width in a media query, in the old form and in the range form. */
const WIDTH_QUERY_RE = /\((?:min|max)-width\s*:\s*[\d.]+(?:px|rem|em)|\bwidth\s*[<>]=?\s*[\d.]+(?:px|rem|em)|[\d.]+(?:px|rem|em)\s*[<>]=?\s*width\b/;
export const isWidthQuery = (text) => WIDTH_QUERY_RE.test(text);

const TOKENS_URL = new URL('../../../../../libs/ts/client-core/src/brand/tokens.json', import.meta.url);

/**
 * The two brand durations that a message names, in ms. Read at the first message
 * and once per oxlint process: a run that does not use this rule loads the
 * plugin too, and must not need the file.
 */
let durations;
function brandDurations() {
  if (!durations) {
    const { fast, base } = JSON.parse(readFileSync(TOKENS_URL, 'utf8')).motion;
    durations = Object.entries({ fast, base }).map(([name, time]) => [name, timesMs(time)[0]]);
  }
  return durations;
}

/** The nearer of the two; a time halfway between them takes `fast`. */
function nearestDuration(ms) {
  const [name] = brandDurations().toSorted((a, b) => Math.abs(a[1] - ms) - Math.abs(b[1] - ms))[0];
  return `theme.vars.brandMotion.${name}`;
}

/** Weight → the styles of the type scale that have it; theme-value.test.mjs holds it to typography.ts. */
export const STYLES_BY_WEIGHT = {
  400: ['bodyMedium', 'bodySmall'],
  500: ['labelMedium', 'labelSmall'],
  600: ['labelStrong'],
  700: ['headingSmall', 'headingMedium', 'headingLarge'],
};

/** `labelStrong` is the only style of 600 and it is 14 px: a 12 px text keeps its size and takes 500 (item 7). */
const SMALL_600 = ' (14 px); for a 12 px text, labelSmall (500)';

function weightFix(value) {
  const weight = { normal: 400, bold: 700 }[value] ?? value;
  const styles = STYLES_BY_WEIGHT[weight];
  if (styles) return `use the text style that has it: ${styles.join(', ')}${Number(weight) === 600 ? SMALL_600 : ''}`;
  return `no text style has it: use the nearest one, such as labelStrong (600)`;
}

function caseFix(value) {
  if (value === 'none') return 'remove it, buttons and tabs have it from the theme; on an uppercase style, use another style';
  if (value === 'uppercase') return 'use the text style subtitle';
  return 'write the text in its case';
}

/** A family of code, with or without «mono» in its name. */
const CODE_FAMILY_RE = /mono|menlo|monaco|consolas|courier|fira code/i;

/** The fix that the message of `kind` names for `value` of the style key `key` (the table of item 3). */
export function fixFor(kind, value, key) {
  switch (kind) {
    case 'font-weight':
      return weightFix(plain(value));
    case 'line-height':
      return 'use the line height of the text style';
    case 'letter-spacing':
      return 'use the letter spacing of the text style';
    case 'text-case':
      return caseFix(plain(value));
    case 'font-family':
      return CODE_FAMILY_RE.test(value) ? 'use monoFontFamily from shared/brand/typeScale' : 'remove it, the text style has the family of the brand';
    case 'transition-duration':
      return `use ${nearestDuration(typeof value === 'number' ? value : timesMs(ownText(value))[0])}`;
    case 'raw-shadow':
      return camel(key) === 'textShadow' ? 'remove it' : 'use theme.vars.palette.boxShadow.default';
    case 'focus-ring':
      return 'use focusRingSx from shared/brand/focusRing, with { inset: true } for a ring inside';
    default:
      return 'use theme.breakpoints';
  }
}

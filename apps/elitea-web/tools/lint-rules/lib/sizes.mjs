/**
 * What a size or a border width written by hand is, for elitea/raw-size
 * (ADR-0062 Amendment 7, items 3 and 4): which style key belongs to which kind
 * of the style ratchet, which lengths of a value count, and the fix that the
 * message names. Pure: no AST here.
 */
import { REM_PX, nearestSteps, onScale } from './spacing-scale.mjs';
import { READ } from './style-values.mjs';

/** The steps of `src/shared/brand/sizes.ts`; raw-size.test.mjs holds the two equal. */
export const STEPS = [8, 12, 14, 16, 20, 24, 28, 32, 36, 40, 48, 60, 160, 192, 256, 320, 400, 500];

const SIZE_KEY_RE = /^(?:(?:min|max)(?:Height|Width|BlockSize|InlineSize)|height|width|blockSize|inlineSize)$/;
/** The keys where MUI reads a number up to 1 as a part of the whole: `width: 1` is 100%, `inlineSize: 1` is 1px. */
const FRACTION_KEY_RE = /^(?:(?:min|max)(?:Height|Width)|height|width)$/;
const BORDER_KEY_RE = /^border(?:Top|Right|Bottom|Left|(?:Inline|Block)(?:Start|End)?)?(Width)?$/;

/** The keys where `sx` reads a number as a whole border: `borderTop: 1` is `1px solid`. */
const WHOLE_BORDER_KEY_RE = /^border(?:Top|Right|Bottom|Left)?$/;

const camel = (property) => property.replace(/-([a-z])/g, (_, letter) => letter.toUpperCase());

/** The kind of a style key, `minWidth` or `min-width`; undefined when it has none. */
export function kindOf(key) {
  const name = camel(key);
  if (BORDER_KEY_RE.test(name)) return 'border-width';
  return SIZE_KEY_RE.test(name) ? 'raw-size' : undefined;
}

/** A length in rem or px that is not a part of a name, a number or a read. */
const LENGTH_RE = new RegExp(`(?<![\\w.#${READ}-])(\\d+\\.?\\d*|\\.\\d+)(px|rem)\\b`, 'g');
/** A CSS function is a relation, not a size: `calc()`, `min()`, `var()`. */
const FUNCTION_RE = /[\w-]\(/;

/**
 * The length, in px, that `value` writes for a `key` of `kind`; undefined when it
 * writes none. `context` says what a bare number is (lib/style-context.mjs):
 * with none, it is not known to be a length. A border has one width, its first
 * length.
 */
export function writtenPx(kind, key, value, context) {
  if (typeof value === 'number') {
    const fraction = context === 'sx' && FRACTION_KEY_RE.test(camel(key)) && value <= 1;
    return context && value > 0 && !fraction ? value : undefined;
  }
  if (kind === 'raw-size' && FUNCTION_RE.test(value)) return undefined;
  const lengths = [...value.matchAll(LENGTH_RE)].map(([, n, unit]) => Number(n) * (unit === 'rem' ? REM_PX : 1));
  return lengths.find((px) => px > 0);
}

const FROM = 'from shared/brand/sizes';
const widthName = (px) => `BORDER_WIDTH.${px < 2 ? 'thin' : 'thick'}`;

/** The fix that the message names for a value of `px` (the table of item 3). */
export function fixFor(kind, key, value, px, context) {
  if (kind === 'border-width') {
    // A width alone has no style there, and the border disappears: the message writes the whole value.
    let whole;
    if (typeof value === 'number') whole = context === 'sx' && WHOLE_BORDER_KEY_RE.test(camel(key)) ? `${value}px solid` : undefined;
    else if (!/width$/i.test(key) && /\s/.test(value.trim())) whole = value.trim();
    if (!whole) return `use ${widthName(px)} ${FROM}`;
    let done = false;
    const written = whole.replace(LENGTH_RE, (length, n) => {
      if (done || Number(n) === 0) return length;
      done = true;
      return `\${${widthName(px)}}`;
    });
    return `use \`${written}\`, BORDER_WIDTH is ${FROM}`;
  }
  if (px <= 2) return `this is a line, use ${widthName(px)} ${FROM}`;
  if (onScale(px, STEPS)) return `use sizeRem(${px}) ${FROM}`;
  const near = nearestSteps(px, STEPS).map((step) => `sizeRem(${step})`);
  return `${Number(px.toFixed(2))}px is not a step, use the nearest: ${near.join(' or ')} ${FROM}; if none fits, see ADR-0062 Amendment 7, item 10`;
}

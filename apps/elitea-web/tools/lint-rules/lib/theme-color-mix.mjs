/**
 * Which `color-mix()` calls hold only theme colours (ADR-0062 Amendment 2,
 * item 3). Such a mix is not a raw colour: every colour in it still comes from
 * the brand pack, so it follows the scheme and a white-label brand.
 *
 * A mix is legal when each of its two colours is one of:
 *   - a read of `theme.vars.*`, also through a callback parameter (`t.vars.*`);
 *   - `var(--el-*)` with no fallback;
 *   - `transparent`;
 *   - another legal `color-mix()`.
 * A percentage is a literal or a conditional of literals
 * (`${isOver ? '14%' : '6%'}`). A colour that comes through a local variable or
 * a function call is not legal: the rule cannot see where it comes from.
 *
 * The check reads the shape of the code, not its types: `data.vars.x` of an
 * object that is not the theme passes too. Review holds it.
 */
import { isStringLiteral } from './ast.mjs';

/** Placeholders for `${…}` in the joined text; no source text holds them. */
const THEME_READ = '\uE000';
const UNKNOWN = '\uE001';

const MIX_OPEN_RE = /\bcolor-mix\s*\(/g;
const SPACE_RE = /^in\s+[a-z][a-z0-9-]*(?:\s+(?:shorter|longer|increasing|decreasing)\s+hue)?$/;
const PERCENT_RE = /^\d+(?:\.\d+)?%$/;
const EL_VAR_RE = /^var\(\s*--el-[\w-]+\s*\)$/;

/** True for `theme.vars.…` and `t.vars.…`: a member chain on `<identifier>.vars`. */
function isThemeVarsRead(node) {
  let current = node;
  while (current?.type === 'MemberExpression') {
    const { object } = current;
    if (object.type === 'MemberExpression' && object.object.type === 'Identifier') {
      return !object.computed && object.property.name === 'vars';
    }
    current = object;
  }
  return false;
}

/** The texts a literal, or a conditional of literals, can give; null for anything else. */
function literalTexts(node) {
  if (isStringLiteral(node) || (node.type === 'Literal' && typeof node.value === 'number')) return [String(node.value)];
  if (node.type !== 'ConditionalExpression') return null;
  const consequent = literalTexts(node.consequent);
  const alternate = literalTexts(node.alternate);
  return consequent && alternate ? [...consequent, ...alternate] : null;
}

/** What stands for `${expression}` in the joined text. */
function placeholder(expression) {
  if (isThemeVarsRead(expression)) return THEME_READ;
  const texts = literalTexts(expression) ?? [];
  if (texts.length > 0 && texts.every((text) => PERCENT_RE.test(text))) return '0%';
  if (texts.length > 0 && texts.every((text) => PERCENT_RE.test(`${text}%`))) return '0';
  return UNKNOWN;
}

/** Index of the bracket that closes the one at `open`, or -1. */
function closingBracket(text, open) {
  let depth = 0;
  for (let i = open; i < text.length; i += 1) {
    if (text[i] === '(') depth += 1;
    else if (text[i] === ')') {
      depth -= 1;
      if (depth === 0) return i;
    }
  }
  return -1;
}

/** Splits on top-level `separator` characters; brackets keep their content together. */
function splitTopLevel(text, separator) {
  const parts = [''];
  let depth = 0;
  for (const char of text) {
    if (char === '(') depth += 1;
    if (char === ')') depth -= 1;
    if (depth === 0 && separator.test(char)) parts.push('');
    else parts[parts.length - 1] += char;
  }
  return parts.map((part) => part.trim());
}

function isThemeColor(text) {
  if (text === THEME_READ || text === 'transparent' || EL_VAR_RE.test(text)) return true;
  return /^color-mix\s*\(/.test(text) && closingBracket(text, text.indexOf('(')) === text.length - 1 && isThemeMix(text);
}

/** One colour of a mix, with its percentage before it, after it or left out. */
function isThemeComponent(text) {
  const words = splitTopLevel(text, /\s/).filter(Boolean);
  const colors = words.filter((word) => !PERCENT_RE.test(word));
  return words.length <= 2 && colors.length === 1 && isThemeColor(colors[0]);
}

/** `text` is one whole `color-mix(…)`. */
function isThemeMix(text) {
  const [space, ...components] = splitTopLevel(text.slice(text.indexOf('(') + 1, -1), /,/);
  return SPACE_RE.test(space) && components.length === 2 && components.every(isThemeComponent);
}

/**
 * The texts of a string or of a template's quasis, with the name of each legal
 * mix taken out (`color-mix(` → spaces), so a colour check over them does not
 * see it. The rest of the text stays, and so does every offset.
 */
export function withoutThemeMixes(quasis, expressions = []) {
  const starts = [];
  let joined = '';
  quasis.forEach((text, i) => {
    starts.push(joined.length);
    joined += text;
    if (i < expressions.length) joined += placeholder(expressions[i]);
  });
  const texts = [...quasis];
  for (const match of joined.matchAll(MIX_OPEN_RE)) {
    const open = match.index + match[0].length - 1;
    const close = closingBracket(joined, open);
    if (close === -1 || !isThemeMix(joined.slice(match.index, close + 1))) continue;
    // The name and its bracket are source text, so they sit in one quasi.
    const at = starts.findLastIndex((start) => start <= match.index);
    const from = match.index - starts[at];
    texts[at] = texts[at].slice(0, from) + ' '.repeat(match[0].length) + texts[at].slice(from + match[0].length);
  }
  return texts;
}

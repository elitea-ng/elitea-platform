/**
 * How the rules of the style ratchet read a style value from the syntax tree
 * and from a CSS template (elitea/theme-value, elitea/raw-size).
 */

/** Stands for a `${…}` part: a read, not a written value. */
export const READ = '…';

const WRAPPERS = new Set(['TSAsExpression', 'TSSatisfiesExpression', 'TSNonNullExpression', 'ParenthesizedExpression', 'JSXExpressionContainer']);

export function unwrap(node) {
  let current = node;
  while (current && WRAPPERS.has(current.type)) current = current.expression;
  return current;
}

export const templateText = (node) => node.quasis.map((quasi) => quasi.value.cooked ?? quasi.value.raw).join(READ);

/** Each [node, value] that a style value can be: its branches, entries and a one-line callback. A read gives none. */
export function writtenValues(node) {
  const value = unwrap(node);
  switch (value?.type) {
    case 'Literal':
      // `null` and `false` give the element no value.
      return ['number', 'string'].includes(typeof value.value) ? [[value, value.value]] : [];
    case 'TemplateLiteral':
      return [[value, templateText(value)]];
    case 'UnaryExpression':
      return value.operator === '-' && value.argument.type === 'Literal' ? [[value, -value.argument.value]] : [];
    case 'ConditionalExpression':
      return [value.consequent, value.alternate].flatMap(writtenValues);
    case 'LogicalExpression':
      return [value.left, value.right].flatMap(writtenValues);
    case 'ArrayExpression':
      return value.elements.flatMap(writtenValues);
    case 'ObjectExpression':
      return value.properties.flatMap((property) => (property.type === 'Property' ? writtenValues(property.value) : []));
    case 'ArrowFunctionExpression':
      return value.body.type === 'BlockStatement' ? [] : writtenValues(value.body);
    default:
      return [];
  }
}

/** The name or the selector that a property has as its key; '' for a computed name. */
export function keyText(property) {
  const { key, computed } = property;
  if (key?.type === 'Literal') return String(key.value);
  if (key?.type === 'TemplateLiteral') return templateText(key);
  return !computed && key?.type === 'Identifier' ? key.name : '';
}

/** The keys of the objects around `node`, one text: `&:focus-visible`, `& input:-webkit-autofill`. */
export function selectorsAround(node) {
  const keys = [];
  for (let up = node.parent; up; up = up.parent) if (up.type === 'Property') keys.push(keyText(up));
  return keys.join(' ');
}

/** The declarations of a CSS template and its width queries, each with the selectors around it. */
export function* cssParts(css) {
  const open = [];
  for (const [, text, end] of css.replace(/\/\*[\s\S]*?\*\/|(?<!\S)\/\/[^\n]*/g, '').matchAll(/([^;{}]*)([;{}]|$)/g)) {
    if (end === '{') {
      open.push(text.trim());
      if (/@media/.test(text)) yield { query: text.trim() };
      continue;
    }
    const declaration = /^\s*(-?[a-z][a-z-]*)\s*:\s*([\s\S]+)$/.exec(text);
    if (declaration) yield { property: declaration[1], value: declaration[2].trim(), selectors: open.join(' ') };
    if (end === '}') open.pop();
  }
}

/** The value as a message shows it: on one line, cut when it is long. */
export function shown(value) {
  const text = (typeof value === 'number' ? String(value) : JSON.stringify(value)).replace(/\\n|\s+/g, ' ');
  return text.length > 80 ? `${text.slice(0, 79)}…"` : text;
}

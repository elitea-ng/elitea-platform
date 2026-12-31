/**
 * Values of the theme written by hand (R-T18), for theme-gate check 10 (the
 * style ratchet) ONLY (ADR-0062 Amendment 6, items 3 and 4). It is not in
 * .oxlintrc.json: existing values are allowed, a PR may not add more in a
 * folder than it removes (scripts/lib/style-ratchet-core.mjs).
 *
 * One rule for nine kinds: font-weight, line-height, letter-spacing, text-case,
 * font-family, transition-duration, raw-shadow, focus-ring and raw-breakpoint.
 * lib/theme-values.mjs says which value counts and names the fix.
 *
 * It looks at a style key in an object (`sx`, `styled()`, a styles file), at a
 * declaration in a CSS template, at a JSX prop, and at the number options of
 * `theme.transitions.create()`. One finding is one written value: both branches
 * of a condition count, and so do the entries of an array and of
 * `{ xs: …, md: … }`. A read of the theme is not counted.
 *
 * Not counted (item 4): a transition in an autofill selector, which keeps the
 * browser from painting the field; an outline outside a focus selector, which
 * marks a selection or a drag target; a shadow with no blur, which is an edge.
 * Known limits: a value behind a name, a value that a call (`[…].join()`), a sum
 * or a function with a block body makes, a value inside `${…}`, the `font`
 * shorthand, a number in `theme.breakpoints.down()`, a number in the
 * `transitionDuration` prop of a MUI part (it takes no CSS variable), a focus
 * ring drawn with `boxShadow`, and `outline: 'none'` in a focus selector.
 * Review holds them.
 */
import { cssParts, keyText, selectorsAround, shown, templateText, unwrap, writtenValues } from '../lib/style-values.mjs';
import { fixFor, isHandWritten, isWidthQuery, kindOf } from '../lib/theme-values.mjs';

/** False where item 4 leaves the kind out. */
function countsIn(kind, selectors) {
  // `:focus-visible`, `.Mui-focused`, `[data-focus]`; not `:not(:focus)`, `.unfocused` or `.focusable`, and not a style that is only named `focusedRow`.
  if (kind === 'focus-ring') return /[:.[](?:[\w-]*-)?focus(?:ed|visible|within)?(?!\w)/i.test(selectors.replace(/:not\((?:[^()]|\([^()]*\))*\)/g, ''));
  if (kind === 'transition-duration') return !/:(?:-webkit-)?autofill\b/.test(selectors);
  return true;
}

/** The last name of `a.b.c` or `c`. */
const lastName = (node) => (node?.type === 'MemberExpression' && !node.computed ? node.property.name : node?.name);

export const themeValue = {
  meta: {
    type: 'suggestion',
    docs: { description: 'R-T18: weights, line heights, letter spacing, case, mono family, durations, shadows, focus rings and breakpoints come from the theme' },
    schema: [],
  },
  create(context) {
    const report = (node, kind, name, value, fix = fixFor(kind, value, name)) =>
      context.report({ node, message: `[${kind}] R-T18: ${name}: ${shown(value)} — ${fix}` });

    const checkKey = (key, valueNode, selectorsOf) => {
      const kind = kindOf(key);
      if (!kind) return;
      const written = writtenValues(valueNode).filter(([, value]) => isHandWritten(kind, value));
      if (written.length === 0 || !countsIn(kind, selectorsOf())) return;
      for (const [node, value] of written) report(node, kind, key, value);
    };

    return {
      Property(node) {
        const key = keyText(node);
        checkKey(key, node.value, () => selectorsAround(node));
        if (key.startsWith('@media') && isWidthQuery(key)) report(node.key, 'raw-breakpoint', 'a width', key);
      },
      JSXAttribute(node) {
        const name = node.name.name;
        if (typeof name !== 'string') return;
        checkKey(name, node.value, () => selectorsAround(node));
        if (name !== 'elevation') return;
        for (const [at, value] of writtenValues(node.value)) {
          if (Number(value) > 0) report(at, 'raw-shadow', name, value, 'use elevation={0}, and theme.vars.palette.boxShadow.default for a shadow');
        }
      },
      TemplateLiteral(node) {
        for (const { query, property, value, selectors } of cssParts(templateText(node))) {
          if (query) {
            if (isWidthQuery(query)) report(node, 'raw-breakpoint', 'a width', query);
            continue;
          }
          const kind = kindOf(property);
          if (kind && isHandWritten(kind, value) && countsIn(kind, `${selectors} ${selectorsAround(node)}`)) report(node, kind, property, value);
        }
      },
      CallExpression(node) {
        const callee = lastName(node.callee);
        if (callee === 'useMediaQuery' || callee === 'matchMedia') {
          for (const [at, value] of writtenValues(node.arguments[0])) {
            if (isWidthQuery(String(value))) report(at, 'raw-breakpoint', 'a width', value);
          }
        }
        if (callee !== 'create' || lastName(node.callee.object) !== 'transitions') return;
        const options = unwrap(node.arguments[1]);
        if (options?.type !== 'ObjectExpression') return;
        for (const option of options.properties) {
          if (option.type !== 'Property' || !['duration', 'delay'].includes(keyText(option))) continue;
          for (const [at, value] of writtenValues(option.value)) {
            // MUI takes a number of ms or a CSS time.
            if (typeof value === 'number' ? value <= 0 : !isHandWritten('transition-duration', value)) continue;
            // In `sx`, create() keeps its time when a person asks for less motion (item 2).
            const fix = `${fixFor('transition-duration', value)}; in sx, write it in a plain transition, not in theme.transitions.create()`;
            report(at, 'transition-duration', keyText(option), value, fix);
          }
        }
      },
    };
  },
};

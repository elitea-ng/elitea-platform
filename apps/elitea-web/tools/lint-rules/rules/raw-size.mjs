/**
 * Sizes and border widths written by hand (R-T19), for theme-gate check 10 (the
 * style ratchet) ONLY (ADR-0062 Amendment 7, items 3 and 4). It is not in
 * .oxlintrc.json: existing values are allowed, a PR may not add more in a folder
 * than it removes (scripts/lib/style-ratchet-core.mjs).
 *
 * One rule for two kinds: raw-size (a height, a width, a `min` or `max` limit of
 * them) and border-width. lib/sizes.mjs says which value counts and names the fix.
 *
 * It looks at a style key in an object (`sx`, `styled()`, a styles file), at a
 * declaration in a CSS template, and at a size prop of a MUI part (`Skeleton`).
 * A string with a unit counts in any object, a bare number only where it is a
 * length (lib/style-context.mjs). One finding is one written value: both
 * branches of a condition count, and so do the entries of `{ xs: …, md: … }`.
 *
 * Not counted (item 4): `0`, `auto`, `%`, a fraction in `sx`, `calc()` and the
 * other CSS functions, `vh` and `ch`; the width of a table column, which is
 * data; a text hidden from the eye, whose 1px is its recipe; a size prop of a
 * part that is not from MUI, which can take a number for its own arithmetic; a
 * position, a grid track and `flexBasis`.
 * Known limits: a value behind a name, `theme.spacing()` in a size, a value
 * inside `${…}`, and a value that a call, a sum or a function with a block body
 * makes. Review holds them.
 */
import { fixFor, kindOf, writtenPx } from '../lib/sizes.mjs';
import { withStyleContext } from '../lib/style-context.mjs';
import { cssParts, keyText, shown, templateText, writtenValues } from '../lib/style-values.mjs';

/** True for an object whose size is not a size of the look: a table column, or a text hidden from the eye. */
function isLeftOut(object) {
  const keys = object.properties.filter((property) => property.type === 'Property').map(keyText);
  const isColumn = keys.includes('field') || keys.includes('headerName');
  const isHiddenText = keys.includes('overflow') && (keys.includes('clip') || keys.includes('clipPath'));
  return isColumn || isHiddenText;
}

export const rawSize = {
  meta: {
    type: 'suggestion',
    docs: { description: 'R-T19: heights, widths and border widths come from shared/brand/sizes' },
    schema: [],
  },
  create(context) {
    /** Local names of the parts imported from MUI. */
    const muiParts = new Set();

    const check = (node, key, value, numberContext) => {
      const kind = kindOf(key);
      const px = kind && writtenPx(kind, value, numberContext);
      if (px) context.report({ node, message: `[${kind}] R-T19: ${key}: ${shown(value)} — ${fixFor(kind, key, value, px)}` });
    };

    return withStyleContext((styleContext) => ({
      ImportDeclaration(node) {
        if (!node.source.value.startsWith('@mui/material')) return;
        for (const specifier of node.specifiers) muiParts.add(specifier.local.name);
      },
      Property(node) {
        const key = keyText(node);
        if (!kindOf(key) || node.parent.type !== 'ObjectExpression' || isLeftOut(node.parent)) return;
        for (const [at, value] of writtenValues(node.value)) check(at, key, value, styleContext());
      },
      JSXAttribute(node) {
        const name = node.name.name;
        if (typeof name !== 'string' || !kindOf(name) || !muiParts.has(node.parent.name.name)) return;
        for (const [at, value] of writtenValues(node.value)) check(at, name, value, 'px');
      },
      TemplateLiteral(node) {
        for (const { property, value } of cssParts(templateText(node))) {
          if (property) check(node, property, value, null);
        }
      },
    }));
  },
};

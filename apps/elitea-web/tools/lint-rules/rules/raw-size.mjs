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
 * other CSS functions, `vh` and `ch`; the width of a table column (an object with
 * `field`), which is data; the 1px of a text hidden from the eye (an object with `clip` and
 * `overflow`); a size prop of a part that is not from MUI, which can take a
 * number for its own arithmetic; a position, a grid track and `flexBasis`.
 * Known limits: a value behind a name, `theme.spacing()` in a size, a value
 * inside `${…}`, and a value that a call, a sum or a function with a block body
 * makes are not seen; the 1px of a hidden text in a CSS template is counted.
 * Review holds them.
 */
import { fixFor, kindOf, writtenPx } from '../lib/sizes.mjs';
import { withStyleContext } from '../lib/style-context.mjs';
import { cssParts, keyText, shown, templateText, writtenValues } from '../lib/style-values.mjs';

/** The packages whose parts take a size prop as MUI does. */
const MUI_RE = /^@mui\/(?:material|system|lab)(?:\/|$)/;

/** The parts that read a size prop as `sx` does, a number up to 1 as a fraction; the others write it in px. */
const SYSTEM_PARTS = new Set(['Box', 'Stack', 'Grid', 'Typography']);

/** What an object with a size can be when that size is not a size of the look: a table column, or a text hidden from the eye. */
function purposeOf(object) {
  const keys = object.properties.filter((property) => property.type === 'Property').map(keyText);
  if (keys.includes('field') || keys.includes('headerName')) return 'column';
  return keys.includes('overflow') && (keys.includes('clip') || keys.includes('clipPath')) ? 'hidden-text' : null;
}

export const rawSize = {
  meta: {
    type: 'suggestion',
    docs: { description: 'R-T19: heights, widths and border widths come from shared/brand/sizes' },
    schema: [],
  },
  create(context) {
    /** Local name → the name in MUI: a part under any name, or the package as `M`. */
    const muiNames = new Map();
    /** The MUI part of an element, `Box` for `<MuiBox>` and for `<M.Box>`; undefined when it is not from MUI. */
    const muiPartOf = ({ name }) => {
      if (name.type !== 'JSXMemberExpression') return muiNames.get(name.name);
      return muiNames.has(name.object.name) ? name.property.name : undefined;
    };

    const check = (node, key, value, numberContext, purpose = null) => {
      const kind = kindOf(key);
      const px = kind && writtenPx(kind, key, value, numberContext);
      // Only the 1px of a hidden text is its recipe: a clipped picture has a size as any other part.
      if (purpose === 'hidden-text' && kind === 'raw-size' && px === 1) return;
      if (px) context.report({ node, message: `[${kind}] R-T19: ${key}: ${shown(value)} — ${fixFor(kind, key, value, px, numberContext)}` });
    };

    return withStyleContext((styleContext) => ({
      ImportDeclaration(node) {
        if (!MUI_RE.test(node.source.value)) return;
        for (const { type, imported, local } of node.specifiers) {
          const own = type === 'ImportSpecifier' && imported.name !== 'default' ? imported.name : node.source.value.split('/').at(-1);
          muiNames.set(local.name, own);
        }
      },
      Property(node) {
        const key = keyText(node);
        if (!kindOf(key) || node.parent.type !== 'ObjectExpression') return;
        const purpose = purposeOf(node.parent);
        // The width of a column is data; its height or border is a part of the look.
        if (purpose === 'column' && /^(?:(?:min|max)-?)?width$/i.test(key)) return;
        for (const [at, value] of writtenValues(node.value)) check(at, key, value, styleContext(), purpose);
      },
      JSXAttribute(node) {
        const name = node.name.name;
        if (typeof name !== 'string' || !kindOf(name)) return;
        const part = muiPartOf(node.parent);
        if (!part) return;
        const numberContext = SYSTEM_PARTS.has(part) ? 'sx' : 'px';
        for (const [at, value] of writtenValues(node.value)) check(at, name, value, numberContext);
      },
      TemplateLiteral(node) {
        for (const { property, value } of cssParts(templateText(node))) {
          if (property) check(node, property, value, null);
        }
      },
    }));
  },
};

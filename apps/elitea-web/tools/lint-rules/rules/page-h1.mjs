/**
 * A page title written by hand (ADR-0062 decisions 3.7 and 4, the page frame
 * and header family), for theme-gate check 10 (the style ratchet) ONLY. A
 * page's `h1` comes from `PageHeader` in `shared/ui/page-frame`; existing
 * hand-written ones are allowed, a PR may not add more in a folder than it
 * removes (scripts/lib/style-ratchet-core.mjs).
 *
 * A header copy is `Box` and `Typography`, with no MUI import of its own for a
 * rule to see; its `h1` is the part a rule can see.
 *
 * Counts, once per element:
 *   component="h1" on any element (`<Typography variant="headingLarge" component="h1">`)
 *   a `variant` that renders an h1 by itself and no `component` that changes
 *   it: `headingLarge` (the theme's `variantMapping`,
 *   src/shared/brand/mui-overrides/MuiTypography.ts) and MUI's own `h1`
 *   a native <h1> element
 * A string is a literal, a template literal with no expression, or either
 * branch of a conditional. A value the rule cannot see (a constant, a spread)
 * is not counted. shared/ui is exempt in scripts/style-ratchet.oxlintrc.json.
 */
const MESSAGE = '[page-h1] a page title comes from PageHeader (shared/ui/page-frame); if it is not enough, extend PageHeader';

/** Variants whose default element is an h1. */
const H1_VARIANTS = new Set(['headingLarge', 'h1']);

/** The string values an attribute value can take, as far as the AST shows them. */
function stringsOf(value) {
  if (!value) return [];
  if (value.type === 'Literal') return typeof value.value === 'string' ? [value.value] : [];
  if (value.type === 'TemplateLiteral') {
    return value.expressions.length === 0 ? [value.quasis.map((q) => q.value.cooked).join('')] : [];
  }
  if (value.type === 'JSXExpressionContainer') return stringsOf(value.expression);
  if (value.type === 'ConditionalExpression') return [...stringsOf(value.consequent), ...stringsOf(value.alternate)];
  if (value.type === 'TSAsExpression' || value.type === 'TSSatisfiesExpression') return stringsOf(value.expression);
  return [];
}

function attribute(node, name) {
  return node.attributes.find((a) => a.type === 'JSXAttribute' && a.name.type === 'JSXIdentifier' && a.name.name === name);
}

function rendersH1(node) {
  if (node.name.type === 'JSXIdentifier' && node.name.name === 'h1') return true;
  const component = attribute(node, 'component');
  if (component) return stringsOf(component.value).includes('h1');
  const variant = attribute(node, 'variant');
  return variant !== undefined && stringsOf(variant.value).some((v) => H1_VARIANTS.has(v));
}

export const pageH1 = {
  meta: {
    type: 'suggestion',
    docs: { description: 'A page h1 is written by PageHeader in shared/ui, not by hand' },
    schema: [],
  },
  create(context) {
    return {
      JSXOpeningElement(node) {
        if (rendersH1(node)) context.report({ node, message: MESSAGE });
      },
    };
  },
};

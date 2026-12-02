/**
 * A status drawn with a coloured MUI `Chip` by hand (ADR-0062 decision 4, the
 * status family), for theme-gate check 10 (the style ratchet) ONLY. A status
 * comes from `StatusChip` in `shared/ui/status-chip`; existing coloured chips
 * are allowed, a PR may not add more in a folder than it removes
 * (scripts/lib/style-ratchet-core.mjs).
 *
 * Only a coloured chip is a status. A `Chip` with no `color`, or with
 * `color="default"`, is a tag, a value in a field or a filter — other families —
 * and is not counted; banning every `Chip` would push them into the status.
 *
 * Counts a JSX element bound to MUI's Chip with a `color` attribute other than
 * the literal "default":
 *   import { Chip } from '@mui/material'          (any local name)
 *   import Chip from '@mui/material/Chip'
 *   import { Chip } from '@mui/material/Chip'
 *   import * as Mui from '@mui/material'          (`<Mui.Chip>`)
 *   <Chip color="success" />   <Chip color={tone} />
 * Not counted: <Chip color="default" />, <Chip color={undefined} /> (MUI's
 * default too), and a colour MUI cannot see from the attribute (a spread).
 * shared/ui is exempt in scripts/style-ratchet.oxlintrc.json.
 */
const MESSAGE = '[status-chip] a status comes from StatusChip (shared/ui/status-chip); if it is not enough, extend StatusChip';

/** The local names an import binds to MUI's Chip; `namespaces` gets `import * as M` of `@mui/material`. */
function chipNames(node, namespaces) {
  const source = node.source.value;
  if (source !== '@mui/material' && source !== '@mui/material/Chip') return [];
  if (node.importKind === 'type') return [];
  const names = [];
  for (const spec of node.specifiers) {
    if (spec.importKind === 'type') continue;
    if (spec.type === 'ImportNamespaceSpecifier' && source === '@mui/material') namespaces.add(spec.local.name);
    if (spec.type === 'ImportNamespaceSpecifier' && source === '@mui/material/Chip') namespaces.add(`${spec.local.name}#default`);
    if (spec.type === 'ImportDefaultSpecifier' && source === '@mui/material/Chip') names.push(spec.local.name);
    if (spec.type === 'ImportSpecifier') {
      const imported = spec.imported.type === 'Identifier' ? spec.imported.name : spec.imported.value;
      if (imported === 'Chip' || (imported === 'default' && source === '@mui/material/Chip')) names.push(spec.local.name);
    }
  }
  return names;
}

function isDefaultColour(value) {
  if (!value) return false;
  if (value.type === 'Literal') return value.value === 'default';
  if (value.type === 'JSXExpressionContainer') {
    const e = value.expression;
    if (e.type === 'Identifier' && e.name === 'undefined') return true;
    return (e.type === 'Literal' && e.value === 'default') || (e.type === 'TemplateLiteral' && e.expressions.length === 0 && e.quasis[0]?.value.cooked === 'default');
  }
  return false;
}

/** A JSX name bound to MUI's Chip: a local name, or `Namespace.Chip` of `import * as Namespace`. */
function isChip(name, chips, namespaces) {
  if (name.type === 'JSXIdentifier') return chips.has(name.name);
  return (
    name.type === 'JSXMemberExpression' &&
    name.object.type === 'JSXIdentifier' &&
    ((namespaces.has(name.object.name) && name.property.name === 'Chip') ||
      (namespaces.has(`${name.object.name}#default`) && name.property.name === 'default'))
  );
}

export const statusChip = {
  meta: {
    type: 'suggestion',
    docs: { description: 'A status is drawn by StatusChip in shared/ui, not by a coloured MUI Chip' },
    schema: [],
  },
  create(context) {
    const chips = new Set();
    const namespaces = new Set();
    return {
      ImportDeclaration(node) {
        for (const name of chipNames(node, namespaces)) chips.add(name);
      },
      JSXOpeningElement(node) {
        if (!isChip(node.name, chips, namespaces)) return;
        const colour = node.attributes.find((a) => a.type === 'JSXAttribute' && a.name.type === 'JSXIdentifier' && a.name.name === 'color');
        if (colour && !isDefaultColour(colour.value)) context.report({ node: colour, message: MESSAGE });
      },
    };
  },
};

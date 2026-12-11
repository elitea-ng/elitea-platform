/**
 * Count explicit search fields for theme-gate check 10 (ADR-0062 decision 3.7).
 * Filter rows built with Box remain a review check.
 * Count literal types on intrinsic input and the five MUI input components.
 * Check type, inputProps, InputProps, slotProps.htmlInput and slotProps.input.
 * Count a field once when either conditional or logical operand has a search literal.
 * Match the type literal without case, as HTML does.
 * Read literals through TypeScript assertions and non-null expressions.
 * Known limits: do not resolve variables, spreads, slot callbacks or styled() wrappers,
 * and bind import names per file without scope analysis.
 * shared/ui is exempt in the ratchet config.
 */
const MESSAGE =
  '[search-input] a search field comes from SimpleSearchBar (shared/ui); a row of filters goes in FilterBar (shared/ui/filter-bar)';
const COMPONENTS = new Set(['TextField', 'InputBase', 'Input', 'OutlinedInput', 'FilledInput']);

/** Bind MUI names as the status-chip rule does, including namespace imports. */
function bindImport(node, names, namespaces) {
  if (node.importKind === 'type') return;
  const source = node.source.value;
  const part = source.startsWith('@mui/material/') ? source.slice('@mui/material/'.length) : null;
  if (source !== '@mui/material' && !COMPONENTS.has(part)) return;
  for (const spec of node.specifiers) {
    if (spec.importKind === 'type') continue;
    if (spec.type === 'ImportNamespaceSpecifier') namespaces.set(spec.local.name, part);
    if (spec.type === 'ImportDefaultSpecifier' && part) names.add(spec.local.name);
    if (spec.type === 'ImportSpecifier') {
      const imported = spec.imported.type === 'Identifier' ? spec.imported.name : spec.imported.value;
      if ((!part && COMPONENTS.has(imported)) || (part && (imported === part || imported === 'default')))
        names.add(spec.local.name);
    }
  }
}

function isInput(name, names, namespaces) {
  if (name.type === 'JSXIdentifier') return name.name === 'input' || names.has(name.name);
  if (name.type !== 'JSXMemberExpression' || name.object.type !== 'JSXIdentifier') return false;
  if (!namespaces.has(name.object.name)) return false;
  const part = namespaces.get(name.object.name);
  return part ? name.property.name === 'default' || name.property.name === part : COMPONENTS.has(name.property.name);
}

function unwrap(value) {
  while (
    value?.type === 'TSAsExpression' ||
    value?.type === 'TSSatisfiesExpression' ||
    value?.type === 'TSNonNullExpression'
  ) {
    value = value.expression;
  }
  return value;
}

function isSearchText(text) {
  return typeof text === 'string' && text.toLowerCase() === 'search';
}

function isSearch(value) {
  value = unwrap(value);
  if (!value) return false;
  if (value.type === 'JSXExpressionContainer') return isSearch(value.expression);
  if (value.type === 'ConditionalExpression') return isSearch(value.consequent) || isSearch(value.alternate);
  if (value.type === 'LogicalExpression') return isSearch(value.left) || isSearch(value.right);
  if (value.type === 'Literal') return isSearchText(value.value);
  return value.type === 'TemplateLiteral' && value.expressions.length === 0 && isSearchText(value.quasis[0]?.value.cooked);
}

/** Inspect only direct properties of object literals. */
function properties(object, name) {
  object = unwrap(object);
  if (object?.type !== 'ObjectExpression') return [];
  return object.properties.filter(
    (prop) =>
      prop.type === 'Property' &&
      (prop.key.type === 'Identifier'
        ? !prop.computed && prop.key.name === name
        : prop.key.type === 'Literal' && prop.key.value === name),
  );
}

function hasSearchType(object) {
  return properties(object, 'type').some((prop) => isSearch(prop.value));
}

function carriesSearch(attribute) {
  if (attribute.type !== 'JSXAttribute' || attribute.name.type !== 'JSXIdentifier') return false;
  if (attribute.name.name === 'type') return isSearch(attribute.value);
  const object = attribute.value?.type === 'JSXExpressionContainer' ? attribute.value.expression : null;
  if (attribute.name.name === 'inputProps' || attribute.name.name === 'InputProps') return hasSearchType(object);
  if (attribute.name.name !== 'slotProps') return false;
  return ['htmlInput', 'input'].some((slot) => properties(object, slot).some((prop) => hasSearchType(prop.value)));
}

export const searchInput = {
  meta: {
    type: 'suggestion',
    docs: { description: 'Search fields use SimpleSearchBar; filter rows use FilterBar in shared/ui' },
    schema: [],
  },
  create(context) {
    const names = new Set();
    const namespaces = new Map();
    return {
      ImportDeclaration(node) {
        bindImport(node, names, namespaces);
      },
      JSXOpeningElement(node) {
        if (!isInput(node.name, names, namespaces)) return;
        const attribute = node.attributes.find(carriesSearch);
        // Count each field once, even when more than one prop gives the type.
        if (attribute) context.report({ node: attribute, message: MESSAGE });
      },
    };
  },
};

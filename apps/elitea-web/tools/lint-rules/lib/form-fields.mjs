/**
 * What the rules of theme-gate check 10 read from a form field: the names a
 * file gives to the parts it imports, and the props of an element that say what
 * the field is. elitea/search-input and elitea/form-part share the definition of
 * a search field, so a field is counted once (ADR-0062 Amendment 5, item 4).
 * Known limits: variables, spreads, slot callbacks and styled() wrappers are not
 * resolved, and names are bound per file without scope analysis.
 */

/** The MUI parts that draw a text field. `TextField` with `select` is a list. */
export const INPUT_PARTS = new Set(['TextField', 'InputBase', 'Input', 'OutlinedInput', 'FilledInput']);

/** The imported name of a specifier; null for a type-only one and for a namespace. */
export function importedName(spec) {
  if (spec.importKind === 'type' || spec.type === 'ImportNamespaceSpecifier') return null;
  if (spec.type === 'ImportDefaultSpecifier') return 'default';
  return spec.imported.type === 'Identifier' ? spec.imported.name : spec.imported.value;
}

/** Binds the parts of `@mui/material` that a file imports: named, default and namespace imports. */
export function muiNames(parts) {
  const names = new Map();
  const namespaces = new Map();
  return {
    bind(node) {
      if (node.importKind === 'type') return;
      const source = node.source.value;
      const own = source.startsWith('@mui/material/') ? source.slice('@mui/material/'.length) : null;
      if (source !== '@mui/material' && !parts.has(own)) return;
      for (const spec of node.specifiers) {
        if (spec.type === 'ImportNamespaceSpecifier') namespaces.set(spec.local.name, own);
        const imported = importedName(spec);
        if (own ? imported === 'default' || imported === own : parts.has(imported))
          names.set(spec.local.name, own ?? imported);
      }
    },
    /** The MUI part that a JSX name draws, or null. */
    partOf(name) {
      if (name.type === 'JSXIdentifier') return names.get(name.name) ?? null;
      if (name.type !== 'JSXMemberExpression' || !namespaces.has(name.object.name)) return null;
      const own = namespaces.get(name.object.name);
      const member = name.property.name;
      if (own) return member === 'default' || member === own ? own : null;
      return parts.has(member) ? member : null;
    },
  };
}

/** Reads through TypeScript assertions and non-null expressions. */
export function unwrap(value) {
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
  return (
    value.type === 'TemplateLiteral' && value.expressions.length === 0 && isSearchText(value.quasis[0]?.value.cooked)
  );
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

/** The prop that makes a field a search field: `type`, `inputProps`, `InputProps`, `slotProps.htmlInput` or `slotProps.input`. */
export function carriesSearch(attribute) {
  if (attribute.type !== 'JSXAttribute' || attribute.name.type !== 'JSXIdentifier') return false;
  if (attribute.name.name === 'type') return isSearch(attribute.value);
  const object = attribute.value?.type === 'JSXExpressionContainer' ? attribute.value.expression : null;
  if (attribute.name.name === 'inputProps' || attribute.name.name === 'InputProps') return hasSearchType(object);
  if (attribute.name.name !== 'slotProps') return false;
  return ['htmlInput', 'input'].some((slot) => properties(object, slot).some((prop) => hasSearchType(prop.value)));
}

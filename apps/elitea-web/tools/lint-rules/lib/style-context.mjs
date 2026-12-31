/**
 * Where a bare number in a style object is a length, for the rules of the style
 * ratchet (ADR-0062 decision 3.4): 'sx', where MUI reads the number (a multiple
 * of the spacing unit in spacing, a fraction up to 1 in a size), or 'px', a
 * `styled()` object or a `style` prop, where it is px.
 *
 * An object is an `sx` value when it is typed as one (SX_TYPES) or when its name
 * is `sx` or ends in `Sx` (`const rowSx = {…}`, `<Card headerSx={…}>`,
 * `{ paperSx: {…} }`): the code names untyped sx objects so.
 */
import { propertyKeyName } from './ast.mjs';

/** Type names that mark an object as an `sx` value. */
const SX_TYPES = new Set(['SxProps', 'SystemStyleObject', 'SxProp']);
/** Names that mark an untyped object, prop or key as an `sx` value: `sx`, `rowSx`. */
const SX_NAME_RE = /^sx$|Sx$/;

/** True when a TS type subtree names one of SX_TYPES anywhere. */
function namesSxType(node) {
  if (!node || typeof node !== 'object') return false;
  if (node.type === 'TSTypeReference') {
    const name = node.typeName?.type === 'TSQualifiedName' ? node.typeName.right?.name : node.typeName?.name;
    if (SX_TYPES.has(name)) return true;
  }
  for (const key of Object.keys(node)) {
    if (key === 'parent' || key === 'loc' || key === 'range') continue;
    const child = node[key];
    if (Array.isArray(child)) {
      if (child.some(namesSxType)) return true;
    } else if (child && typeof child === 'object' && typeof child.type === 'string' && namesSxType(child)) {
      return true;
    }
  }
  return false;
}

/** `styled`, `styled.div`, `styled(X)` — the callee of a styled() style call. */
function isStyledCallee(callee) {
  if (!callee) return false;
  if (callee.type === 'Identifier') return callee.name === 'styled';
  if (callee.type === 'MemberExpression') return callee.object?.type === 'Identifier' && callee.object.name === 'styled';
  if (callee.type === 'CallExpression') return isStyledCallee(callee.callee);
  return false;
}

const sxName = (name) => (typeof name === 'string' && SX_NAME_RE.test(name) ? 'sx' : null);
const sxType = (type) => (namesSxType(type) ? 'sx' : null);

/** Node type → the context that a node of it opens, or null. */
const OPENS = {
  JSXAttribute: ({ name }) => (name?.type !== 'JSXIdentifier' ? null : name.name === 'style' ? 'px' : sxName(name.name)),
  Property: (node) => sxName(propertyKeyName(node)),
  VariableDeclarator: ({ id }) => (id?.type === 'Identifier' ? sxName(id.name) : null) ?? sxType(id?.typeAnnotation),
  TSSatisfiesExpression: (node) => sxType(node.typeAnnotation),
  TSAsExpression: (node) => sxType(node.typeAnnotation),
  ArrowFunctionExpression: (node) => sxType(node.returnType),
  FunctionDeclaration: (node) => sxType(node.returnType),
  CallExpression: (node) => (isStyledCallee(node.callee) ? 'px' : null),
};

/**
 * The visitors that `create` returns, with the style context kept around them.
 * `create` gets a function that gives the context at the node in hand: 'sx',
 * 'px' or null. A node's own context is open before its visitor runs.
 */
export function withStyleContext(create) {
  const stack = [];
  const visitors = create(() => stack.at(-1)?.kind ?? null);
  const all = { ...visitors };
  for (const [type, opens] of Object.entries(OPENS)) {
    all[type] = (node) => {
      const kind = opens(node);
      if (kind) stack.push({ node, kind });
      visitors[type]?.(node);
    };
    all[`${type}:exit`] = (node) => {
      visitors[`${type}:exit`]?.(node);
      if (stack.at(-1)?.node === node) stack.pop();
    };
  }
  return all;
}

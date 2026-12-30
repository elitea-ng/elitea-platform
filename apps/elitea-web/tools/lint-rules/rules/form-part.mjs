/**
 * Form parts built past shared/ui, for theme-gate check 10 (R-T17, ADR-0062
 * Amendment 5, items 4 and 5). One rule, five kinds, each by element:
 *
 *   mui-field          a MUI text field
 *   mui-select         a MUI Select or NativeSelect, or a TextField with `select`
 *   mui-radio          a MUI RadioGroup
 *   raw-field          an HTML select, textarea or text input, also by `component`
 *   form-section-copy  a block whose first element is a Typography with
 *                      `component` h2 to h4 and which holds two or more fields
 *                      (a heading known by its `variant` gave false findings)
 *
 * A search field is not counted here: elitea/search-input counts it. The limits
 * are those of ../lib/form-fields.mjs, and a `component` that a condition chooses
 * is not read. shared/ui is exempt in the ratchet config.
 */
import { INPUT_PARTS, carriesSearch, muiNames, unwrap } from '../lib/form-fields.mjs';

const EXTEND = 'in shared/ui';
const MESSAGES = {
  'mui-field': `use InputBase from shared/ui/InputBase: shape="framed" draws the outlined field of the screens of today, shape="bare" a field with no border; if it is not enough, extend InputBase ${EXTEND}`,
  'mui-select': `use SingleSelect from shared/ui/SingleSelect, or MultiSelect from shared/ui/MultiSelect for several values: field={{ shape: 'framed' }} draws the outlined list of the screens of today; if it is not enough, extend it ${EXTEND}`,
  'mui-radio': `use RadioButtonGroup from shared/ui/RadioButtonGroup: direction="column" puts the options in a column; if it is not enough, extend RadioButtonGroup ${EXTEND}`,
  'raw-field': `an HTML field comes from shared/ui: InputBase for a text, with shape="bare" for no border, and SingleSelect for a list; if they are not enough, extend them ${EXTEND}`,
  'form-section-copy': `a form section with a heading is FormSection from shared/ui/form-section; if it is not enough, extend FormSection ${EXTEND}`,
};

const SELECT_PARTS = new Set(['Select', 'NativeSelect']);
const BLOCK_PARTS = new Set(['Box', 'Stack', 'Paper']);
const MUI_PARTS = new Set([
  ...INPUT_PARTS,
  ...SELECT_PARTS,
  ...BLOCK_PARTS,
  'RadioGroup',
  'Typography',
  'Autocomplete',
]);
/** The field components of shared/ui: two of them under a heading are a form section too. */
const SHARED_FIELDS = new Set([
  'InputBase',
  'SingleSelect',
  'MultiSelect',
  'RadioButtonGroup',
  'BaseSwitch',
  'BaseCheckbox',
]);
const SHARED_UI_RE = /(^|\/)shared\/ui(\/|$)/;
const NOT_TEXT = new Set([
  'file',
  'checkbox',
  'radio',
  'hidden',
  'range',
  'color',
  'button',
  'submit',
  'reset',
  'image',
]);
const HEADING_RE = /^h[2-4]$/;

const attributeOf = (element, name) =>
  element.attributes.find((a) => a.type === 'JSXAttribute' && a.name.type === 'JSXIdentifier' && a.name.name === name);

/** Every value a prop can have, both sides of a condition: a literal gives itself, `undefined` gives null, a value that is not read here gives `undefined`. */
function valuesOf(attribute) {
  const read = (node) => {
    const value = unwrap(node);
    if (value?.type === 'JSXExpressionContainer') return read(value.expression);
    if (value?.type === 'ConditionalExpression') return [...read(value.consequent), ...read(value.alternate)];
    if (value?.type === 'TemplateLiteral' && value.expressions.length === 0) return [value.quasis[0].value.cooked];
    if (value?.type === 'Identifier' && value.name === 'undefined') return [null];
    return [value?.type === 'Literal' ? value.value : undefined];
  };
  return attribute.value ? read(attribute.value) : [true];
}

const hasValue = (element, name, test) => {
  const attribute = attributeOf(element, name);
  return attribute !== undefined && valuesOf(attribute).every(test);
};

/** The HTML tag an element draws: its own name, or a literal `component`. */
function tagOf(element) {
  if (element.name.type === 'JSXIdentifier' && /^[a-z]/.test(element.name.name)) return element.name.name;
  const component = attributeOf(element, 'component');
  const [value, ...others] = component ? valuesOf(component) : [];
  return others.length === 0 && typeof value === 'string' ? value : null;
}

export const formPart = {
  meta: {
    type: 'suggestion',
    docs: { description: 'R-T17: fields, selects, radio groups and form sections come from shared/ui' },
    schema: [],
  },
  create(context) {
    const mui = muiNames(MUI_PARTS);
    const shared = new Set();

    /** The kind of a field that goes past shared/ui, or null. */
    const kindOf = (element) => {
      const part = mui.partOf(element.name);
      if (part === 'RadioGroup') return 'mui-radio';
      if (SELECT_PARTS.has(part)) return 'mui-select';
      const isSearch = element.attributes.some(carriesSearch);
      if (INPUT_PARTS.has(part) && isSearch) return null;
      const isList =
        attributeOf(element, 'select') && !hasValue(element, 'select', (value) => !value && value !== undefined);
      if (part === 'TextField' && isList) return 'mui-select';
      if (INPUT_PARTS.has(part)) return 'mui-field';
      const tag = tagOf(element);
      if (tag === 'select' || tag === 'textarea') return 'raw-field';
      if (tag !== 'input' || isSearch || hasValue(element, 'type', (value) => NOT_TEXT.has(value))) return null;
      return 'raw-field';
    };
    const isField = (element) =>
      kindOf(element) !== null ||
      mui.partOf(element.name) === 'Autocomplete' ||
      (element.name.type === 'JSXIdentifier' && shared.has(element.name.name));

    /** How many fields a tree of JSX holds, also inside conditions and callbacks. */
    const fieldsIn = (node) => {
      if (Array.isArray(node)) return node.reduce((sum, child) => sum + fieldsIn(child), 0);
      if (typeof node?.type !== 'string') return 0;
      const own = node.type === 'JSXElement' && isField(node.openingElement) ? 1 : 0;
      return Object.entries(node).reduce((sum, [key, child]) => (key === 'parent' ? sum : sum + fieldsIn(child)), own);
    };
    const isHeading = (node) =>
      node?.type === 'JSXElement' &&
      mui.partOf(node.openingElement.name) === 'Typography' &&
      HEADING_RE.test(tagOf(node.openingElement) ?? '');
    const isSection = ({ openingElement: element, children }) => {
      const isBlock = BLOCK_PARTS.has(mui.partOf(element.name)) || element.name.name === 'section';
      if (!isBlock || tagOf(element) === 'li') return false;
      // A comment in JSX is an empty expression, not a child.
      const first = children.find(
        (child) =>
          child.type === 'JSXElement' ||
          (child.type === 'JSXExpressionContainer' && child.expression.type !== 'JSXEmptyExpression'),
      );
      return isHeading(first) && fieldsIn(children) >= 2;
    };

    const report = (node, kind) => context.report({ node, message: `[${kind}] R-T17: ${MESSAGES[kind]}` });
    return {
      ImportDeclaration(node) {
        mui.bind(node);
        if (node.importKind === 'type' || !SHARED_UI_RE.test(node.source.value)) return;
        for (const spec of node.specifiers) {
          if (spec.type === 'ImportSpecifier' && SHARED_FIELDS.has(spec.imported.name)) shared.add(spec.local.name);
        }
      },
      JSXElement(node) {
        const kind = kindOf(node.openingElement);
        if (kind) report(node.openingElement, kind);
        if (isSection(node)) report(node.openingElement, 'form-section-copy');
      },
    };
  },
};

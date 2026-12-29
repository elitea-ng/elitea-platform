import { propertyKeyName } from '../lib/ast.mjs';
import { KIND_SCHEMA, kindTag } from '../lib/ratchet-kind.mjs';

/**
 * R-T10 (spec §4.4): borderRadius uses the radiusSm|Md|Lg tokens only (via
 * theme.vars.shape.* or var(--el-shape-radius*)). The old app has 71 distinct
 * ad-hoc radius values. Literal numbers and px/percent strings are errors;
 * member expressions (theme.…) and var(--el-shape-radius…) strings pass, and so
 * does the keyword `inherit`: it copies the parent's radius (ADR-0062
 * Amendment 2, item 4).
 * Does not see a literal inside an expression (`isOpen ? 8 : 4`, `radius ?? 8`)
 * or a `borderRadius` JSX prop: review holds them.
 */
const RADIUS_KEYS = new Set([
  'borderRadius',
  'borderTopLeftRadius',
  'borderTopRightRadius',
  'borderBottomLeftRadius',
  'borderBottomRightRadius',
  'borderStartStartRadius',
  'borderStartEndRadius',
  'borderEndStartRadius',
  'borderEndEndRadius',
]);

const ALLOWED_STRING_RE = /^\s*(?:var\(--el-shape-radius|inherit\s*$)/;
const TEMPLATE_RADIUS_RE = /border(?:-[a-z]+)*-radius\s*:\s*(?!\s*var\(--el-shape-radius)(?:[^;{}]*\d|\s*var\()/i;

export const adHocRadius = {
  meta: {
    type: 'problem',
    docs: {
      description:
        'R-T10: ad-hoc borderRadius is banned — use the radiusSm|Md|Lg tokens (theme.vars.shape.* / var(--el-shape-radius*))',
    },
    schema: KIND_SCHEMA,
  },
  create(context) {
    const tag = kindTag(context);
    return {
      Property(node) {
        const key = propertyKeyName(node);
        if (!key || !RADIUS_KEYS.has(key)) return;
        const value = node.value;
        if (value.type === 'Literal') {
          if (typeof value.value === 'number' || (typeof value.value === 'string' && !ALLOWED_STRING_RE.test(value.value))) {
            context.report({
              node: value,
              message: `${tag}R-T10: ${key}: ${JSON.stringify(value.value)} — radii come from the radiusSm|Md|Lg tokens, not ad-hoc values`,
            });
          }
        }
      },
      TemplateElement(node) {
        const raw = node.value && (node.value.cooked ?? node.value.raw);
        if (typeof raw === 'string' && TEMPLATE_RADIUS_RE.test(raw)) {
          context.report({
            node,
            message:
              `${tag}R-T10: ad-hoc border-radius inside a css template — radii come from the radiusSm|Md|Lg tokens`,
          });
        }
      },
    };
  },
};

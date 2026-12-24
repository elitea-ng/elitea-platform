import { stringVisitors } from '../lib/ast.mjs';
import { KIND_SCHEMA, kindTag } from '../lib/ratchet-kind.mjs';

/**
 * R-T6 (spec §3.4 / §4.6 check 4): deep `.Mui<Component>-<slot>` and Emotion
 * `.css-<hash>` selectors are banned outside `shared/brand/mui-overrides/`
 * (exempted via config override). The old app has 564 of these, including a
 * literal Emotion content hash (`'& .css-tgsonj'`, waiver W-004).
 *
 * A class name in the argument of a DOM query (`closest`, `querySelector`,
 * `querySelectorAll`) is not a style selector (ADR-0062 Amendment 2, item 4).
 * theme-gate check 4 is a text search and still refuses it in a .tsx file, so
 * such a query lives in a .ts file.
 */

const MUI_SELECTOR_RE = /\.Mui[A-Za-z]+-[A-Za-z0-9]/;
const EMOTION_HASH_RE = /\.css-[a-z0-9]{5,}/;

const DOM_QUERIES = new Set(['closest', 'querySelector', 'querySelectorAll']);

/** True when a string, or the template a quasi belongs to, is an argument of a DOM query. */
function isDomQueryArgument(node) {
  const argument = node.type === 'TemplateElement' ? node.parent : node;
  const call = argument?.parent;
  return (
    call?.type === 'CallExpression' &&
    call.arguments.includes(argument) &&
    call.callee.type === 'MemberExpression' &&
    !call.callee.computed &&
    DOM_QUERIES.has(call.callee.property.name)
  );
}

export const noMuiInternalSelector = {
  meta: {
    type: 'problem',
    docs: {
      description:
        'R-T6: deep .Mui*-*/.css-* internal-DOM selectors are banned outside shared/brand/mui-overrides/',
    },
    schema: KIND_SCHEMA,
  },
  create(context) {
    const tag = kindTag(context);
    return stringVisitors((text, node) => {
      const match = text.match(MUI_SELECTOR_RE) ?? text.match(EMOTION_HASH_RE);
      if (match && !isDomQueryArgument(node)) {
        context.report({
          node,
          message: `${tag}R-T6: internal MUI/Emotion selector ${JSON.stringify(match[0])} — override components only in shared/brand/mui-overrides/ (one file per component key)`,
        });
      }
    });
  },
};

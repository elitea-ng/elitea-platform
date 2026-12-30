/**
 * Count explicit search fields for theme-gate check 10 (ADR-0062 decision 3.7).
 * Filter rows built with Box remain a review check.
 * Count literal types on intrinsic input and the five MUI input components.
 * Count a field once when either conditional or logical operand has a search literal.
 * What makes a field a search field, and the limits, are in ../lib/form-fields.mjs.
 * shared/ui is exempt in the ratchet config.
 */
import { INPUT_PARTS, carriesSearch, muiNames } from '../lib/form-fields.mjs';

const MESSAGE =
  '[search-input] a search field comes from SimpleSearchBar (shared/ui); a row of filters goes in FilterBar (shared/ui/filter-bar)';

export const searchInput = {
  meta: {
    type: 'suggestion',
    docs: { description: 'Search fields use SimpleSearchBar; filter rows use FilterBar in shared/ui' },
    schema: [],
  },
  create(context) {
    const mui = muiNames(INPUT_PARTS);
    return {
      ImportDeclaration: mui.bind,
      JSXOpeningElement(node) {
        if (node.name.name !== 'input' && !mui.partOf(node.name)) return;
        const attribute = node.attributes.find(carriesSearch);
        // Count each field once, even when more than one prop gives the type.
        if (attribute) context.report({ node: attribute, message: MESSAGE });
      },
    };
  },
};

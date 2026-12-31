//! T-SQL language grammar binding for `tree-sitter`.

use tree_sitter_language::LanguageFn;

unsafe extern "C" {
    fn tree_sitter_tsql() -> *const ();
}

/// The `tree-sitter` [`LanguageFn`] for the T-SQL grammar.
pub const LANGUAGE: LanguageFn = unsafe { LanguageFn::from_raw(tree_sitter_tsql) };

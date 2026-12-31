//! PostgreSQL and optional PL/pgSQL language bindings for `tree-sitter`.

use tree_sitter_language::LanguageFn;

unsafe extern "C" {
    fn tree_sitter_postgres() -> *const ();
    #[cfg(feature = "plpgsql")]
    fn tree_sitter_plpgsql() -> *const ();
}

/// The `tree-sitter` [`LanguageFn`] for the PostgreSQL SQL grammar.
pub const LANGUAGE: LanguageFn = unsafe { LanguageFn::from_raw(tree_sitter_postgres) };

/// The `tree-sitter` [`LanguageFn`] for the PL/pgSQL grammar.
#[cfg(feature = "plpgsql")]
pub const LANGUAGE_PLPGSQL: LanguageFn = unsafe { LanguageFn::from_raw(tree_sitter_plpgsql) };

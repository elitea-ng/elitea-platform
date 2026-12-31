//! Language parsers: source files in, [`model::ParseResult`]s out.
//!
//! Each language is one [`LanguageParser`]. The graph builder hands it ALL of
//! that language's files at once, as the Python builder calls
//! `parse_multiple_files`: cross-file resolution (inheritance, imports,
//! calls into another file) needs every file's symbols before any file's
//! relationships are final.
//!
//! The contract every implementation keeps, because the graph gate depends
//! on it:
//!
//! * the result map is keyed by the path string the caller passed;
//! * output is deterministic — files may be parsed in parallel, but any
//!   cross-file registry is filled and read in the caller's (sorted) order;
//! * `symbol_type` / `rel_type` values are [`model`]'s wire values, and the
//!   extraction semantics are the Python visitor's for that language —
//!   except Kotlin and Swift, which keep the output model of the Inventory
//!   engine's Python regex parsers but extract it from a tree-sitter tree
//!   (see their module docs for what that changes).
//!
//! ## AST Extraction Rule (The Tree Is the Source of Truth)
//!
//! Never take a compound node's text and parse it with string methods
//! (`starts_with`, `ends_with`, `contains`, `split*`, `find`, `trim_*_matches`,
//! `strip_*`, `replace`, regexes, or character scanning for `<...>`, `(...)`,
//! `[...]`). When the structure you need exists as a tree-sitter node kind or
//! field, read that node kind or field directly (e.g.
//! `selector_expression.operand` / `.field`, `qualified_identifier.scope` /
//! `.name`, `generic_type.type_arguments`, `preproc_ifdef.name`).
//!
//! String operations are legitimate only for:
//! 1. a leaf identifier isolated by the AST (`ident`);
//! 2. whole-name comparisons;
//! 3. literal values and comments (`literal`);
//! 4. unparsed preprocessor macro bodies (`preproc_arg`) in C++.
//!
//! Every emitted symbol name, `target_symbol`, and `receiver_type` must be a
//! structured name (identifier segments), never raw source text. Any retained
//! string-method call across `src/**/*.rs` (excluding `tests.rs` and
//! `src/linkers/**`, which match literal HTTP/SQL/event/FFI values) must remain
//! allowlisted in `tests/ast_text_allowlist.toml` (`tests/ast_text_ratchet.rs`),
//! and `tests/names_not_text.rs` runs in CI across all 10 language testdata and
//! fixture corpora (plus optional `lang=path` trees via `CODE_PARSERS_CORPORA`).

pub mod contract;
pub mod cpp;
pub mod csharp;
pub mod expand;
pub mod go;
pub mod input;
pub mod java;
pub mod javascript;
pub mod kotlin;
mod limits;
pub mod linkers;
pub mod model;
pub mod python;
pub mod rust_lang;
pub mod sql_ast;
pub mod swift;
pub mod typescript;
mod visit_support;

pub use input::{STOPPED, Sources, Stop};
pub use limits::{LARGEST_PARSER_STACK, parser_threads, set_parser_threads, with_pool_failures};

use model::ParseResult;
use std::collections::BTreeMap;

/// Opt-in gate for the structured Step 1+ SQL and ORM parser ([`sql_ast`]).
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum SqlAstMode {
    /// Disabled so legacy [`ParseOptions::default`] and [`ParseOptions::ekg_v2`] stay bit-identical.
    #[default]
    Disabled,
    /// Enabled.
    Enabled,
}

/// How a parse departs from the Python engine's output, each opt-in. The
/// default is the Python engine's output exactly, so a caller's results
/// change only when it asks.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
#[non_exhaustive]
pub struct ParseOptions {
    /// Node text and positions are the bytes and points tree-sitter's offsets
    /// name. The Python engine reads C++ and TypeScript node text, and Java,
    /// C# and JavaScript positions, with byte offsets on code points, which
    /// shifts every name (C++, TypeScript) or line and column (Java, C#,
    /// JavaScript) after the file's first multi-byte character. With this
    /// set, a symbol's name is its source text and its range is where it is:
    /// lines are 1-based and columns count UTF-8 bytes of the decoded text
    /// from the line's start (tree-sitter's points), never code points; see
    /// [`model::Position`].
    pub exact_offsets: bool,
    /// Calls carry their receiver, and locals what they were assigned from
    /// (Python, Java, TypeScript).
    pub call_receivers: bool,
    /// Improved graph extraction for EKG v2 (opt-in so `ParseOptions::default()`
    /// stays bit-identical to the legacy Python parity baseline):
    /// - Java, JavaScript & C# `calls`/`creates` carry exact `source_range`s;
    /// - JavaScript `arrow_function` / `function_expression` declarators become
    ///   callable `Function` symbols with active body scopes;
    /// - Java `new Generic<>()` / `new pkg.Type()` and `member_expression`
    ///   constructions emit `Creates`;
    /// - Go resolves receiver types across method receivers & short local
    ///   composite-literal bindings;
    /// - Rust tags symbols inside `#[cfg(test)]` modules and `#[test]` functions
    ///   with `metadata["is_test"] = true`.
    pub enhanced_graph: bool,
    /// Structured SQL & ORM extraction ([`sql_ast`]); disabled by default and
    /// left disabled in [`Self::ekg_v2`] until enabled via [`Self::with_sql_ast`].
    pub sql_ast: SqlAstMode,
}

impl ParseOptions {
    /// [`Self::exact_offsets`] set.
    #[must_use]
    pub const fn with_exact_offsets(mut self) -> Self {
        self.exact_offsets = true;
        self
    }

    /// [`Self::call_receivers`] set.
    #[must_use]
    pub const fn with_call_receivers(mut self) -> Self {
        self.call_receivers = true;
        self
    }

    /// [`Self::enhanced_graph`] set.
    #[must_use]
    pub const fn with_enhanced_graph(mut self) -> Self {
        self.enhanced_graph = true;
        self
    }

    /// [`Self::sql_ast`] enabled.
    #[must_use]
    pub const fn with_sql_ast(mut self) -> Self {
        self.sql_ast = SqlAstMode::Enabled;
        self
    }

    /// Whether structured [`sql_ast`] parsing is enabled.
    #[must_use]
    pub const fn is_sql_ast_enabled(self) -> bool {
        matches!(self.sql_ast, SqlAstMode::Enabled)
    }

    /// Full EKG v2 parser options (`exact_offsets`, `call_receivers`, and
    /// `enhanced_graph`, keeping `sql_ast` disabled).
    #[must_use]
    pub const fn ekg_v2() -> Self {
        Self {
            exact_offsets: true,
            call_receivers: true,
            enhanced_graph: true,
            sql_ast: SqlAstMode::Disabled,
        }
    }
}

/// One language's parser.
pub trait LanguageParser: Send + Sync {
    /// The language name the graph uses (`"python"`, `"typescript"`, …).
    fn language(&self) -> &'static str;

    /// Parse every file of this language in the repository, reading each
    /// from disk.
    ///
    /// `files` are absolute paths in sorted order. A file that cannot be read
    /// or parsed yields a result with `errors` set rather than being dropped,
    /// as the Python parsers do.
    fn parse_files(&self, files: &[String]) -> BTreeMap<String, ParseResult> {
        self.parse_sources(files, Sources::Disk)
    }

    /// [`Self::parse_files`] with each file's bytes from `sources`: the
    /// same decoding and the same result for the same bytes, whoever read
    /// them ([`input`]).
    fn parse_sources(
        &self,
        files: &[String],
        sources: Sources<'_>,
    ) -> BTreeMap<String, ParseResult>;

    /// [`Self::parse_sources`] with `options` ([`ParseOptions`]). A parser
    /// with no departure that applies to it parses as [`Self::parse_sources`].
    fn parse_with(
        &self,
        files: &[String],
        sources: Sources<'_>,
        _options: ParseOptions,
    ) -> BTreeMap<String, ParseResult> {
        self.parse_sources(files, sources)
    }
}

/// The parser for `language`, if this engine has one.
///
/// One arm per ported language; a language without an arm is not parsed
/// (the Python builder logs the same for C and PHP).
#[must_use]
pub fn parser_for(language: &str) -> Option<Box<dyn LanguageParser>> {
    match language {
        "cpp" => Some(Box::new(cpp::CppParser)),
        "csharp" => Some(Box::new(csharp::CSharpParser)),
        "go" => Some(Box::new(go::GoParser)),
        "java" => Some(Box::new(java::JavaParser)),
        "javascript" => Some(Box::new(javascript::JavaScriptParser)),
        "kotlin" => Some(Box::new(kotlin::KotlinParser)),
        "python" => Some(Box::new(python::PythonParser)),
        "rust" => Some(Box::new(rust_lang::RustParser)),
        "swift" => Some(Box::new(swift::SwiftParser)),
        "typescript" => Some(Box::new(typescript::TypeScriptParser)),
        _ => None,
    }
}

/// The tree-sitter grammar this crate parses `language` with (`path` picks
/// TSX over TypeScript), for a caller that needs only the syntax tree, such
/// as a syntax-aware chunker.
#[must_use]
pub fn grammar_for(language: &str, path: &str) -> Option<tree_sitter::Language> {
    Some(match language {
        "cpp" => tree_sitter_cpp::LANGUAGE.into(),
        "csharp" => tree_sitter_c_sharp::LANGUAGE.into(),
        "go" => tree_sitter_go::LANGUAGE.into(),
        "java" => tree_sitter_java::LANGUAGE.into(),
        "javascript" => tree_sitter_javascript::LANGUAGE.into(),
        "kotlin" => tree_sitter_kotlin_ng::LANGUAGE.into(),
        "python" => tree_sitter_python::LANGUAGE.into(),
        "rust" => tree_sitter_rust::LANGUAGE.into(),
        "swift" => tree_sitter_swift::LANGUAGE.into(),
        "typescript" if typescript::ast::is_tsx(path) => {
            tree_sitter_typescript::LANGUAGE_TSX.into()
        }
        "typescript" => tree_sitter_typescript::LANGUAGE_TYPESCRIPT.into(),
        _ => return None,
    })
}

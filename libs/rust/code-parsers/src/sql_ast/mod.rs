//! Multi-dialect SQL AST & ORM result module (result form v3,
//! two-level statement cutting, dialect recognition, 4-bucket counting, limits,
//! and UTF-8 BOM/`CRLF` raw byte positions, plus `SQLAlchemy` ORM extraction).

pub mod ast_support;
pub mod dialect;
pub mod model;
pub mod postgres;
pub mod splitter;
pub mod sqlalchemy;
pub mod tsql;

#[cfg(test)]
mod tests;
#[cfg(test)]
mod walk_audit_tests;

pub use dialect::{rules_for_dialect, scan_content_signals};
pub use model::*;
pub use splitter::parse_sql_file;
pub use sqlalchemy::extract_sqlalchemy_sql;

use crate::{ParseOptions, SqlAstMode};

/// Parses `input` into a structured [`SqlFileParseResult`] only when [`ParseOptions::with_sql_ast`] is enabled.
#[must_use]
pub fn parse_sql_file_if_enabled(
    file_path: &str,
    input: &str,
    options: ParseOptions,
    sql_opts: &SqlParseOptions,
) -> Option<SqlFileParseResult> {
    (options.sql_ast == SqlAstMode::Enabled).then(|| parse_sql_file(file_path, input, sql_opts))
}

/// Extracts Python `SQLAlchemy` models/Core `Table`s only when [`ParseOptions::with_sql_ast`] is enabled.
#[must_use]
pub fn extract_sqlalchemy_sql_if_enabled(
    file_path: &str,
    input: &str,
    options: ParseOptions,
    sql_opts: &SqlParseOptions,
) -> Option<Vec<SqlFileParseResult>> {
    (options.sql_ast == SqlAstMode::Enabled)
        .then(|| extract_sqlalchemy_sql(file_path, input, sql_opts))
}

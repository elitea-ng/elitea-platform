use super::postgres::{
    PG_NO_FACT_CLAUSE_KINDS, PG_NO_FACT_STMT_KINDS, is_pg_no_fact_clause, is_pg_no_fact_stmt,
};
use super::tsql::{
    TSQL_NO_FACT_CLAUSE_KINDS, TSQL_NO_FACT_STMT_KINDS, is_tsql_no_fact_clause,
    is_tsql_no_fact_stmt,
};
use super::{
    Certainty, DeclOp, SqlDeclKind, SqlDialect, SqlParseOptions, StatementOutcome,
    UncertaintyReason, parse_sql_file,
};
use std::collections::HashSet;

fn assert_allowlist_valid(name: &str, entries: &[(&str, &str)], check_fn: fn(&str) -> bool) {
    assert!(!entries.is_empty(), "{name} must not be empty");
    let mut seen = HashSet::new();
    for &(kind, reason) in entries {
        assert!(!kind.is_empty(), "{name}: empty kind");
        assert!(
            !reason.trim().is_empty(),
            "{name}: missing rationale for `{kind}`"
        );
        assert!(seen.insert(kind), "{name}: duplicate entry for `{kind}`");
        assert!(
            check_fn(kind),
            "{name}: predicate returned false for listed `{kind}`"
        );
    }
    assert!(
        !check_fn("__nonexistent_ast_kind__"),
        "{name}: predicate must fail closed on unknown kind"
    );
}

#[test]
fn no_fact_allowlists_are_unique_and_documented() {
    assert_allowlist_valid(
        "TSQL_NO_FACT_STMT_KINDS",
        TSQL_NO_FACT_STMT_KINDS,
        is_tsql_no_fact_stmt,
    );
    assert_allowlist_valid(
        "TSQL_NO_FACT_CLAUSE_KINDS",
        TSQL_NO_FACT_CLAUSE_KINDS,
        is_tsql_no_fact_clause,
    );
    assert_allowlist_valid(
        "PG_NO_FACT_STMT_KINDS",
        PG_NO_FACT_STMT_KINDS,
        is_pg_no_fact_stmt,
    );
    assert_allowlist_valid(
        "PG_NO_FACT_CLAUSE_KINDS",
        PG_NO_FACT_CLAUSE_KINDS,
        is_pg_no_fact_clause,
    );
}

#[test]
fn unsupported_statements_and_clauses_fail_closed() {
    let tsql_opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::TSql),
        ..SqlParseOptions::default()
    };
    let pg_opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        ..SqlParseOptions::default()
    };

    // T-SQL: unhandled DDL (CREATE FULLTEXT CATALOG) and bare ALTER (ADD DEFAULT FOR col)
    // must count as KnownUnsupported with zero bare Alter Table declarations.
    let tsql_res = parse_sql_file(
        "unsupported_tsql.sql",
        "CREATE FULLTEXT CATALOG ft_cat;\nGO\nALTER TABLE dbo.T ADD CONSTRAINT DF_x DEFAULT (0) FOR X WITH VALUES;\nGO\nCREATE PROCEDURE dbo.P AS BEGIN CREATE FULLTEXT CATALOG c2; END;\nGO\n",
        &tsql_opts,
    );
    assert_eq!(tsql_res.counts.not_read, 0);
    assert_eq!(
        tsql_res.statements[0].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        tsql_res.statements[1].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert!(
        !tsql_res
            .declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::Table && d.op == DeclOp::Alter),
        "bare ALTER TABLE without modeled child changes must roll back"
    );
    let proc = tsql_res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Procedure)
        .expect("proc P");
    assert_eq!(
        proc.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
        "unsupported statement inside proc body must mark proc Uncertain"
    );

    // Postgres: ALTER TYPE ADD VALUE, ALTER TABLE REPLICA IDENTITY, and CREATE TABLE LIKE
    // all fail closed explicitly without silent drops or bare Alters.
    let pg_res = parse_sql_file(
        "unsupported_pg.sql",
        "ALTER TYPE mood ADD VALUE 'calm';\nALTER TABLE t REPLICA IDENTITY FULL;\nCREATE TABLE t_like (LIKE base INCLUDING ALL, extra int);\n",
        &pg_opts,
    );
    assert_eq!(pg_res.counts.not_read, 0);
    assert_eq!(
        pg_res.statements[0].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        pg_res.statements[1].outcome,
        StatementOutcome::KnownUnsupported
    );
    let t_like = pg_res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("t_like");
    assert_eq!(
        t_like.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
        "LIKE clause must mark table Uncertain(UnsupportedConstruct)"
    );
}

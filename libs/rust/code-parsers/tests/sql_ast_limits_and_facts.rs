//! The work per file is bounded, and a fact that is not proven is not marked
//! certain: limits of the SQL reader, dialect recognition, statement cutting, and
//! the facts of `T-SQL`, `PostgreSQL` and `SQLAlchemy` models.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, LimitHit, NameSegment, SkipReason, SqlDeclKind, SqlDeclaration, SqlDialect,
    SqlFileParseResult, SqlLimits, SqlParseOptions, extract_sqlalchemy_sql, parse_sql_file,
};
use std::fmt::Write as _;
use std::time::{Duration, Instant};

const BUDGET: Duration = Duration::from_secs(20);

fn opts(dialect: SqlDialect) -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(dialect),
        ..SqlParseOptions::default()
    }
}

fn limited(f: impl FnOnce(&mut SqlLimits)) -> SqlParseOptions {
    let mut limits = SqlLimits::default();
    f(&mut limits);
    SqlParseOptions {
        limits,
        ..SqlParseOptions::default()
    }
}

fn certain(d: &SqlDeclaration) -> bool {
    matches!(d.certainty, Certainty::Certain)
}

fn find_decl(res: &SqlFileParseResult, kind: SqlDeclKind) -> &SqlDeclaration {
    res.declarations
        .iter()
        .find(|d| d.kind == kind)
        .unwrap_or_else(|| panic!("no declaration of kind {kind:?}: {:?}", res.declarations))
}

fn within_budget(started: Instant) {
    assert!(started.elapsed() < BUDGET, "took {:?}", started.elapsed());
}

// ---- limits -------------------------------------------------------------

#[test]
fn long_delimiter_lines_are_not_directives() {
    let long = "a".repeat(300_000);
    let sql = format!("DELIMITER {long}b\n{long}{long};\nSELECT 1;\n");
    let started = Instant::now();
    let result = parse_sql_file("delim.sql", &sql, &opts(SqlDialect::MySql));
    within_budget(started);
    assert!(!result.limits_hit.contains(&LimitHit::MaxParseTimeMs));
}

#[test]
fn a_short_delimiter_is_still_taken() {
    let sql = "DELIMITER $$\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\nDELIMITER ;\n";
    let result = parse_sql_file("delim.sql", sql, &opts(SqlDialect::MySql));
    assert_eq!(result.statements.len(), 1, "{:?}", result.statements);
}

#[test]
fn placeholder_openers_in_a_name_are_read_in_bounded_time() {
    let name = "{{".repeat(150_000);
    let sql = format!("CREATE TABLE \"{name}\" (a int);\n");
    let started = Instant::now();
    let result = parse_sql_file("braces.sql", &sql, &opts(SqlDialect::Postgres));
    within_budget(started);
    let declared = result.declarations.len();
    assert!(declared > 0, "no declaration");
}

#[test]
fn comments_between_trigger_events_are_read_in_bounded_time() {
    let comments = "/**/".repeat(60_000);
    let sql = format!("CREATE TRIGGER t ON x {comments} AFTER INSERT AS SELECT 1\n");
    let started = Instant::now();
    let _ = parse_sql_file("trigger.sql", &sql, &opts(SqlDialect::TSql));
    within_budget(started);
}

#[test]
fn bracket_openers_are_read_in_bounded_time() {
    let sql = format!("SELECT {};\n", "[".repeat(400_000));
    let started = Instant::now();
    let _ = parse_sql_file("brackets.sql", &sql, &opts(SqlDialect::General));
    within_budget(started);
}

#[test]
fn the_line_table_is_counted_against_the_result_limit() {
    let sql = "\n".repeat(2_000);
    let result = parse_sql_file("lines.sql", &sql, &limited(|l| l.max_result_bytes = 1_000));
    assert!(result.limits_hit.contains(&LimitHit::MaxResultBytes));
}

#[test]
fn columns_past_the_fact_limit_are_dropped() {
    let mut alter_sql = String::new();
    for i in 0..20 {
        writeln!(alter_sql, "ALTER TABLE dbo.t ADD c{i} int;\nGO").expect("write to a string");
    }
    let mut o = limited(|l| l.max_facts_per_file = 10);
    o.dialect_hint = Some(SqlDialect::TSql);
    let result = parse_sql_file("t.sql", &alter_sql, &o);
    assert!(result.limits_hit.contains(&LimitHit::MaxFactsPerFile));
    assert!(
        result.declarations.len() <= 10,
        "{}",
        result.declarations.len()
    );

    let mut inline_sql = String::from("CREATE TABLE dbo.t (\n");
    for i in 0..200 {
        writeln!(inline_sql, "  c{i} int,").expect("write to a string");
    }
    inline_sql.push_str("  last int);\nGO\n");
    let mut bo = limited(|l| l.max_result_bytes = 2_000);
    bo.dialect_hint = Some(SqlDialect::TSql);
    let bres = parse_sql_file("tb.sql", &inline_sql, &bo);
    assert!(bres.limits_hit.contains(&LimitHit::MaxResultBytes));
}

#[test]
fn the_python_parse_of_a_model_file_has_a_time_limit() {
    let mut py = String::from("class T(Base):\n    __tablename__ = 't'\n");
    for i in 0..20_000 {
        writeln!(py, "    c{i} = Column(Integer)").expect("write to a string");
    }
    let results = extract_sqlalchemy_sql("models.py", &py, &limited(|l| l.max_parse_time_ms = 0));
    assert!(
        results
            .iter()
            .any(|r| r.limits_hit.contains(&LimitHit::MaxParseTimeMs))
    );
}

#[test]
fn a_long_shared_string_is_not_copied_into_every_column() {
    let long = "a".repeat(100_000);
    let mut py = format!("X = \"{long}\"\nclass T(Base):\n    __tablename__ = 't'\n");
    for i in 0..200 {
        writeln!(py, "    c{i} = Column(X, Integer)").expect("write to a string");
    }
    let results = extract_sqlalchemy_sql("models.py", &py, &SqlParseOptions::default());
    let widest = results
        .iter()
        .flat_map(|r| r.declarations.iter())
        .filter_map(|d| d.name.as_ref())
        .map(|n| n.span.end_byte - n.span.start_byte)
        .max()
        .unwrap_or(0);
    assert!(widest < 100_000, "{widest}");
}

#[test]
fn a_long_dotted_foreign_key_string_is_not_split_into_parts() {
    let dotted = "a.".repeat(100_000);
    let mut py = String::from("class T(Base):\n    __tablename__ = 't'\n");
    writeln!(py, "    X = '{dotted}b'").expect("write to a string");
    for i in 0..50 {
        writeln!(py, "    c{i} = Column(Integer, ForeignKey(X))").expect("write to a string");
    }
    let started = Instant::now();
    let _ = extract_sqlalchemy_sql("models.py", &py, &SqlParseOptions::default());
    within_budget(started);
}

#[test]
fn one_deep_statement_is_dropped_and_the_rest_of_the_file_is_read() {
    let chain = (0..200)
        .map(|i| format!("'p{i}'"))
        .collect::<Vec<_>>()
        .join(" + ");
    let py = format!(
        "class A(Base):\n    __tablename__ = 'a'\n    id = Column(Integer)\n\nX = {chain}\n\nclass B(Base):\n    __tablename__ = 'b'\n    id = Column(Integer)\n"
    );
    let results = extract_sqlalchemy_sql("models.py", &py, &SqlParseOptions::default());
    let tables = results
        .iter()
        .filter(|r| r.declarations.iter().any(|d| d.kind == SqlDeclKind::Table))
        .count();
    assert_eq!(tables, 2, "{results:?}");
    assert!(
        results
            .iter()
            .any(|r| r.limits_hit.contains(&LimitHit::MaxTreeDepth))
    );
}

#[test]
fn a_model_in_a_conditional_block_is_reported_as_not_read() {
    let py =
        "try:\n    class A(Base):\n        __tablename__ = 'a'\nexcept ImportError:\n    pass\n";
    let results = extract_sqlalchemy_sql("models.py", py, &SqlParseOptions::default());
    assert!(
        results.iter().any(|r| r
            .skipped
            .iter()
            .any(|s| s.reason == SkipReason::UnsupportedDialectConstruct)),
        "{results:?}"
    );
}

// ---- SQLAlchemy facts ---------------------------------------------------

#[test]
fn mapped_annotations_give_type_and_nullability() {
    let py = "\
class User(Base):
    __tablename__ = 'users'
    name: Mapped[str]
    nick: Mapped[str | None] = mapped_column()
    age: Mapped[Optional[int]] = mapped_column()
";
    let results = extract_sqlalchemy_sql("models.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 1);
    let col = |label: &str| {
        let tbl = find_decl(&results[0], SqlDeclKind::Table);
        tbl.columns
            .iter()
            .find(|c| {
                &py[c.name.span().start_byte as usize..c.name.span().end_byte as usize] == label
            })
            .unwrap_or_else(|| panic!("no column {label}"))
    };
    assert_eq!(col("name").data_type.as_deref(), Some("str"));
    assert_eq!(col("name").nullable, None);
    assert_eq!(col("nick").data_type.as_deref(), Some("str"));
    assert_eq!(col("nick").nullable, Some(true));
    assert_eq!(col("age").data_type.as_deref(), Some("int"));
    assert_eq!(col("age").nullable, Some(true));
}

// ---- recognition and cutting --------------------------------------------

fn dialect_of(sql: &str) -> SqlDialect {
    parse_sql_file("x.sql", sql, &SqlParseOptions::default())
        .recognition
        .dialect
}

#[test]
fn a_join_on_a_table_named_label_is_not_a_db2_signal() {
    let sql = "CREATE VIEW v AS SELECT a::text FROM t JOIN public.label ON (t.id = label.id);\n\
               COPY t (a) FROM stdin;\n1\n\\.\n";
    assert_eq!(dialect_of(sql), SqlDialect::Postgres);
}

#[test]
fn array_subscripts_are_not_bracketed_names() {
    assert_eq!(
        dialect_of("SELECT ARRAY [a, b]::text[] FROM t;\n"),
        SqlDialect::Postgres
    );
}

#[test]
fn an_escaped_quote_in_a_mysql_string_does_not_start_an_oracle_signal() {
    let sql = "INSERT INTO `u` VALUES ('O\\'Brien','ob@example.com');\n";
    assert_eq!(dialect_of(sql), SqlDialect::MySql);
}

#[test]
fn sqlplus_remark_lines_are_ignored_by_recognition() {
    let sql = "REM Don't edit this file\nCREATE OR REPLACE PACKAGE BODY p AS\nEND;\n/\n";
    assert_eq!(dialect_of(sql), SqlDialect::Oracle);
}

#[test]
fn a_rule_with_semicolons_in_parentheses_is_one_statement() {
    let sql =
        "CREATE RULE r AS ON INSERT TO t DO ALSO (INSERT INTO a VALUES (1); DELETE FROM b);\n";
    let result = parse_sql_file("rule.sql", sql, &opts(SqlDialect::Postgres));
    assert_eq!(result.statements.len(), 1, "{:?}", result.statements);
}

#[test]
fn a_comment_after_a_copy_header_keeps_the_data_block_unread() {
    let sql = "COPY t (a) FROM stdin; -- note\n1\n2\n\\.\nSELECT 1;\n";
    let result = parse_sql_file("copy.sql", sql, &opts(SqlDialect::Postgres));
    assert_eq!(result.unread_data.len(), 1, "{:?}", result.unread_data);
    assert_eq!(result.statements.len(), 2, "{:?}", result.statements);
}

#[test]
fn national_quote_strings_are_cut_like_quote_strings() {
    let sql = "SELECT nq'[it's]' FROM dual;\nSELECT 2 FROM dual;\n";
    let result = parse_sql_file("q.sql", sql, &opts(SqlDialect::Oracle));
    assert_eq!(result.statements.len(), 2, "{:?}", result.statements);
}

#[test]
fn the_sandbox_mode_header_of_a_dump_is_a_comment() {
    let header = "/*!999999\\- enable the sandbox mode */\n";
    let sql = format!("{header}CREATE TABLE t (a int);\n");
    let result = parse_sql_file("dump.sql", &sql, &opts(SqlDialect::MySql));
    assert_eq!(result.statements.len(), 1, "{:?}", result.statements);
    assert!(result.statements[0].span.start_byte as usize >= header.len());
}

#[test]
fn an_alias_named_case_does_not_open_a_case_expression() {
    let sql = "SELECT 1 AS case;\nCREATE TABLE t (id int);\n";
    let result = parse_sql_file("case.sql", sql, &opts(SqlDialect::Postgres));
    assert_eq!(result.statements.len(), 2, "{:?}", result.statements);
}

#[test]
fn an_unterminated_comment_after_a_statement_is_skipped_from_its_own_start() {
    let sql = "SELECT 1;\n/* open";
    let result = parse_sql_file("open.sql", sql, &opts(SqlDialect::Postgres));
    let skipped: Vec<_> = result
        .skipped
        .iter()
        .filter(|s| s.reason == SkipReason::UnterminatedStringOrComment)
        .collect();
    assert_eq!(skipped.len(), 1, "{:?}", result.skipped);
    assert!(skipped[0].span.start_byte >= 10);
}

// ---- T-SQL facts --------------------------------------------------------

#[test]
fn a_column_option_constraint_with_its_own_column_list_keeps_all_columns() {
    let sql = "CREATE TABLE dbo.t (a int, b int CONSTRAINT pk PRIMARY KEY (a, b))\nGO\n";
    let result = parse_sql_file("pk.sql", sql, &opts(SqlDialect::TSql));
    let pk = find_decl(&result, SqlDeclKind::PrimaryKey);
    assert_eq!(pk.own_columns.len(), 2, "{:?}", pk.own_columns);
}

#[test]
fn a_skipped_batch_with_use_makes_the_context_unknown() {
    let sql = "USE db1\nGO\nPRINT 'x'\nUSE db2\nSELECT FROM WHERE ((;\nGO\nCREATE TABLE dbo.T (a int)\nGO\n";
    let result = parse_sql_file("use.sql", sql, &opts(SqlDialect::TSql));
    let table = find_decl(&result, SqlDeclKind::Table);
    let meta = result
        .statements
        .iter()
        .find(|s| s.statement_idx == table.statement_idx)
        .expect("statement meta");
    let ctx = &result.contexts[meta.context_idx as usize];
    assert!(!matches!(ctx.certainty, Certainty::Certain), "{ctx:?}");
}

#[test]
fn an_inner_commit_does_not_close_the_outer_transaction() {
    let sql = "BEGIN TRAN; BEGIN TRAN; CREATE TABLE dbo.t (a int); COMMIT; ROLLBACK;\nGO\n";
    let result = parse_sql_file("tx.sql", sql, &opts(SqlDialect::TSql));
    assert!(!certain(find_decl(&result, SqlDeclKind::Table)));
}

#[test]
fn a_jump_holds_for_the_segments_after_it() {
    let sql = "RETURN; CREATE TABLE dbo.t (a int); FOO BAR (;\nGO\n";
    let result = parse_sql_file("jump.sql", sql, &opts(SqlDialect::TSql));
    for d in result
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Table)
    {
        assert!(!certain(d), "{d:?}");
    }
}

#[test]
fn a_template_parameter_in_a_name_is_not_a_certain_name() {
    let sql = "CREATE TABLE dbo.t (a int, CONSTRAINT PK_<t, sysname, T> PRIMARY KEY (a))\nGO\n";
    let result = parse_sql_file("tpl.sql", sql, &opts(SqlDialect::TSql));
    assert!(!certain(find_decl(&result, SqlDeclKind::PrimaryKey)));
}

#[test]
fn a_bracketed_new_name_of_sp_rename_is_not_read_as_an_identifier() {
    let sql = "EXEC sp_rename 'dbo.T.a', '[b]', 'COLUMN'\nGO\n";
    let result = parse_sql_file("rename.sql", sql, &opts(SqlDialect::TSql));
    for d in result
        .declarations
        .iter()
        .filter(|d| d.op == DeclOp::Rename)
    {
        assert!(!certain(d), "{d:?}");
    }
}

#[test]
fn an_index_on_a_placeholder_table_is_not_certain() {
    let sql = "CREATE INDEX ix ON $(Tbl)(a)\nGO\n";
    let result = parse_sql_file("idx.sql", sql, &opts(SqlDialect::TSql));
    assert!(!certain(find_decl(&result, SqlDeclKind::Index)));
}

// ---- PostgreSQL facts ---------------------------------------------------

#[test]
fn a_key_that_uses_an_existing_index_has_no_certain_column_list() {
    let sql = "ALTER TABLE t ADD CONSTRAINT pk PRIMARY KEY USING INDEX t_idx;\n";
    let result = parse_sql_file("pk.sql", sql, &opts(SqlDialect::Postgres));
    assert!(!certain(find_decl(&result, SqlDeclKind::PrimaryKey)));
}

#[test]
fn rollback_to_a_savepoint_makes_the_transaction_uncertain() {
    let sql = "BEGIN;\nSAVEPOINT s;\nCREATE TABLE t (a int);\nROLLBACK TO s;\nCOMMIT;\n";
    let result = parse_sql_file("sp.sql", sql, &opts(SqlDialect::Postgres));
    assert!(!certain(find_decl(&result, SqlDeclKind::Table)));
}

#[test]
fn drop_function_with_a_name_without_arguments_is_not_read_in_part() {
    let sql = "DROP FUNCTION a(int), b;\n";
    let result = parse_sql_file("drop.sql", sql, &opts(SqlDialect::Postgres));
    let dropped = result
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Function && d.op == DeclOp::Drop)
        .count();
    assert_eq!(dropped, 0, "{:?}", result.declarations);
}

#[test]
fn a_string_in_search_path_keeps_its_case() {
    let sql = "SET search_path = 'MySchema';\nCREATE TABLE t (a int);\n";
    let result = parse_sql_file("sp.sql", sql, &opts(SqlDialect::Postgres));
    let first = result
        .contexts
        .iter()
        .flat_map(|c| c.search_path.iter())
        .next()
        .expect("a search path");
    match first {
        NameSegment::Identifier(p) => {
            assert_eq!(p.text, "MySchema");
            assert!(p.quoted);
        }
        other => panic!("{other:?}"),
    }
}

#[test]
fn a_renamed_trigger_is_not_a_certain_fact() {
    let sql = "ALTER TRIGGER trg ON t RENAME TO trg2;\n";
    let result = parse_sql_file("rn.sql", sql, &opts(SqlDialect::Postgres));
    assert!(!certain(find_decl(&result, SqlDeclKind::Trigger)));
}

#[test]
fn add_column_if_not_exists_keeps_its_clause() {
    let sql = "ALTER TABLE t ADD COLUMN IF NOT EXISTS c int;\n";
    let result = parse_sql_file("add.sql", sql, &opts(SqlDialect::Postgres));
    assert!(
        find_decl(&result, SqlDeclKind::Column)
            .placement
            .if_exists_clause
    );
}

#[test]
fn a_trigger_counts_all_its_arguments() {
    let sql =
        "CREATE TRIGGER trg BEFORE INSERT ON t FOR EACH ROW EXECUTE FUNCTION f('a', 'b', 'c');\n";
    let result = parse_sql_file("trg.sql", sql, &opts(SqlDialect::Postgres));
    let args = find_decl(&result, SqlDeclKind::Trigger)
        .trigger_action
        .as_ref()
        .and_then(|a| a.executes_args.as_ref())
        .expect("the arguments of the called function");
    assert_eq!(args.positional_count, 3);
}

#[test]
fn escapes_with_a_number_in_an_escape_string_are_decoded() {
    let sql = "COMMENT ON TABLE t IS E'caf\\u00e9 \\x41 \\101';\n";
    let result = parse_sql_file("c.sql", sql, &opts(SqlDialect::Postgres));
    let text = &result.descriptions.first().expect("a description").text;
    assert_eq!(text, "caf\u{e9} A A");
}

//! Regression tests for multi-dialect SQL statement cutting, COPY handling,
//! nested comments, client commands, `SQLAlchemy` extraction, and result bounds.

use elitea_code_parsers::sql_ast::{
    Certainty, LimitHit, MigrationSection, NameSegment, PlaceholderStyle, RecognitionSignal,
    SqlDeclKind, SqlDialect, SqlFileParseResult, SqlLimits, SqlParseOptions, UncertaintyReason,
    extract_sqlalchemy_sql, parse_sql_file,
};
use std::fmt::Write as _;
use std::time::Instant;

fn fixture(name: &str) -> &'static str {
    match name {
        "p01" => include_str!("fixtures/sql_regressions/p01_goose_statement_begin_end.sql"),
        "p02" => include_str!("fixtures/sql_regressions/p02_pg_copy_delimiter_csv.sql"),
        "p03" => include_str!("fixtures/sql_regressions/p03_column_named_package_and_event.sql"),
        "p04" => {
            include_str!("fixtures/sql_regressions/p04_tsql_alter_proc_if_begin_try_catch.sql")
        }
        "p05" => {
            include_str!("fixtures/sql_regressions/p05_mysqldump_multi_versioned_comments.sql")
        }
        "p06" => include_str!("fixtures/sql_regressions/p06_mysql_hash_comments.sql"),
        "p07" => include_str!("fixtures/sql_regressions/p07_dialect_string_escapes.sql"),
        "p08" => include_str!("fixtures/sql_regressions/p08_nested_block_comments_tsql_db2.sql"),
        "p09" => include_str!("fixtures/sql_regressions/p09_pg_copy_35_columns.sql"),
        "p10" => include_str!("fixtures/sql_regressions/p10_client_command_lines.sql"),
        "p11" => include_str!("fixtures/sql_regressions/p11_copy_data_email_not_oracle.sql"),
        "p12" => include_str!("fixtures/sql_regressions/p12_sqlalchemy_no_invented_tables.py"),
        "p13" => include_str!("fixtures/sql_regressions/p13_sqlalchemy_column_name_no_fallback.py"),
        "p14" => include_str!("fixtures/sql_regressions/p14_sqlalchemy_unknown_schema_not_none.py"),
        "p15" => {
            include_str!("fixtures/sql_regressions/p15_context_utf8_and_mixed_placeholder.sql")
        }
        _ => panic!("unknown fixture {name}"),
    }
}

fn opts_dialect(dialect: SqlDialect) -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(dialect),
        ..SqlParseOptions::default()
    }
}

fn slice_raw(src: &str, start: u32, end: u32) -> &str {
    &src[start as usize..end as usize]
}

fn seg_label(seg: &NameSegment) -> String {
    match seg {
        NameSegment::Identifier(p) => p.text.clone(),
        NameSegment::Placeholder(p) => p.name.clone().unwrap_or_default(),
        NameSegment::Mixed { written, .. } => written.clone(),
    }
}

#[test]
fn goose_statement_begin_and_end_tracks_sections() {
    let sql = fixture("p01");
    let res = parse_sql_file("001.sql", sql, &opts_dialect(SqlDialect::Postgres));
    assert_eq!(res.counts.seen, 2);
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(res.statements[0].migration_section, MigrationSection::Up);
    assert_eq!(res.statements[1].migration_section, MigrationSection::Down);
}

#[test]
fn copy_delimiter_does_not_switch_statement_delimiter_or_score_mysql() {
    let sql = fixture("p02");
    for hint in [None, Some(SqlDialect::Postgres)] {
        let res = parse_sql_file(
            "copy_delim.sql",
            sql,
            &SqlParseOptions {
                dialect_hint: hint,
                ..SqlParseOptions::default()
            },
        );
        assert_ne!(res.recognition.dialect, SqlDialect::MySql);
        assert_eq!(res.counts.seen, 2);
        assert_eq!(res.counts.not_read, 0);
        let s1 = slice_raw(
            sql,
            res.statements[1].span.start_byte,
            res.statements[1].span.end_byte,
        );
        assert_eq!(s1, "CREATE TABLE public.audit (id int)");
    }
}

#[test]
fn columns_named_package_or_event_do_not_swallow_following_statements() {
    let pg_sql = fixture("p03");
    let pg_res = parse_sql_file("npm.sql", pg_sql, &opts_dialect(SqlDialect::Postgres));
    assert_eq!(pg_res.counts.seen, 2);
    assert_eq!(pg_res.counts.not_read, 0);
    assert_eq!(
        slice_raw(
            pg_sql,
            pg_res.statements[1].span.start_byte,
            pg_res.statements[1].span.end_byte
        ),
        "CREATE TABLE after_npm (id int)"
    );

    let tsql_sql = "CREATE TABLE dbo.Log (Id int, Event int);\nCREATE TABLE dbo.Next (Id int);\n";
    let tsql_res = parse_sql_file("log.sql", tsql_sql, &opts_dialect(SqlDialect::TSql));
    assert_eq!(tsql_res.counts.seen, 2);
    assert_eq!(tsql_res.counts.not_read, 0);
}

#[test]
fn tsql_alter_proc_if_begin_and_try_catch_cut_as_whole_statements() {
    let sql = fixture("p04");
    let res = parse_sql_file("procs.sql", sql, &opts_dialect(SqlDialect::TSql));
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(res.counts.seen, 4);
    assert_eq!(
        slice_raw(
            sql,
            res.statements[3].span.start_byte,
            res.statements[3].span.end_byte
        ),
        "CREATE TABLE dbo.Gamma (Id int)"
    );
}

#[test]
fn mysqldump_split_versioned_comments_stay_one_statement() {
    let sql = fixture("p05");
    let res = parse_sql_file("dump.sql", sql, &SqlParseOptions::default());
    assert_eq!(res.recognition.dialect, SqlDialect::MySql);
    assert_eq!(res.counts.seen, 2);
    assert_eq!(res.counts.not_read, 0);
    let s1 = slice_raw(
        sql,
        res.statements[1].span.start_byte,
        res.statements[1].span.end_byte,
    );
    assert_eq!(s1, "CREATE TABLE summary (id int)");
}

#[test]
fn mysql_hash_comments_are_skipped_and_do_not_score_tsql() {
    let sql = fixture("p06");
    let auto = parse_sql_file("hash.sql", sql, &SqlParseOptions::default());
    assert_eq!(auto.recognition.dialect, SqlDialect::MySql);
    assert!(
        !auto
            .recognition
            .signals
            .contains(&RecognitionSignal::TSqlTempOrTableVar)
    );
    assert_eq!(auto.counts.seen, 1);
    assert_eq!(auto.counts.not_read, 0);
}

#[test]
fn dialect_string_escapes_postgres_general_mysql() {
    let pg = fixture("p07");
    let r_pg = parse_sql_file("pg.sql", pg, &opts_dialect(SqlDialect::Postgres));
    assert_eq!(r_pg.counts.seen, 2);
    assert_eq!(r_pg.counts.not_read, 0);

    let gen_sql = "SELECT 1 FROM t WHERE a LIKE 'a\\_%' ESCAPE '\\';\nSELECT 2;\n";
    let r_gen = parse_sql_file("gen.sql", gen_sql, &opts_dialect(SqlDialect::General));
    assert_eq!(r_gen.counts.seen, 2);
    assert_eq!(r_gen.counts.not_read, 0);

    let my_sql = "SELECT \"a\\\"b; c\";\nSELECT 1;\n";
    let r_my = parse_sql_file("my.sql", my_sql, &opts_dialect(SqlDialect::MySql));
    assert_eq!(r_my.counts.seen, 2);
    assert_eq!(r_my.counts.not_read, 0);
}

#[test]
fn nested_block_comments_supported_in_tsql_and_db2() {
    let sql = fixture("p08");
    for dialect in [SqlDialect::TSql, SqlDialect::Db2] {
        let res = parse_sql_file("nested.sql", sql, &opts_dialect(dialect));
        assert_eq!(res.counts.seen, 1);
        assert_eq!(res.counts.not_read, 0);
        let s0 = slice_raw(
            sql,
            res.statements[0].span.start_byte,
            res.statements[0].span.end_byte,
        );
        assert!(!s0.contains("Dangerous"));
    }
}

#[test]
fn copy_from_stdin_with_many_columns_skips_data_block() {
    let sql = fixture("p09");
    let res = parse_sql_file("wide.sql", sql, &opts_dialect(SqlDialect::Postgres));
    assert_eq!(res.counts.seen, 2);
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(
        slice_raw(
            sql,
            res.statements[1].span.start_byte,
            res.statements[1].span.end_byte
        ),
        "CREATE TABLE public.after_wide (id int)"
    );
}

#[test]
fn psql_and_sqlcmd_client_lines_cut_cleanly() {
    let pg_sql = fixture("p10");
    let pg_res = parse_sql_file("psql.sql", pg_sql, &opts_dialect(SqlDialect::Postgres));
    assert_eq!(pg_res.counts.seen, 5);
    assert_eq!(pg_res.counts.not_read, 0);
    assert_eq!(
        slice_raw(
            pg_sql,
            pg_res.statements[4].span.start_byte,
            pg_res.statements[4].span.end_byte
        ),
        "CREATE TABLE public.after_psql (id int)"
    );

    let tsql_sql = ":setvar Db Sales\n:r init.sql\nCREATE TABLE dbo.A (Id int);\n";
    let tsql_res = parse_sql_file("sqlcmd.sql", tsql_sql, &opts_dialect(SqlDialect::TSql));
    assert_eq!(tsql_res.counts.seen, 3);
    assert_eq!(tsql_res.counts.not_read, 0);
    assert_eq!(
        slice_raw(
            tsql_sql,
            tsql_res.statements[2].span.start_byte,
            tsql_res.statements[2].span.end_byte
        ),
        "CREATE TABLE dbo.A (Id int)"
    );
}

#[test]
fn copy_data_emails_and_mysql_grants_never_trigger_oracle() {
    let pg_sql = fixture("p11");
    let pg_res = parse_sql_file("emails.sql", pg_sql, &SqlParseOptions::default());
    assert_eq!(pg_res.recognition.dialect, SqlDialect::Postgres);
    assert!(
        !pg_res
            .recognition
            .signals
            .contains(&RecognitionSignal::OracleDbLinkAt)
    );

    let my_sql = "GRANT SELECT ON `app`.* TO 'app'@localhost;\nCREATE TABLE `t` (`id` int);\n";
    let my_res = parse_sql_file("grant.sql", my_sql, &SqlParseOptions::default());
    assert_eq!(my_res.recognition.dialect, SqlDialect::MySql);
    assert!(
        !my_res
            .recognition
            .signals
            .contains(&RecognitionSignal::OracleDbLinkAt)
    );
}

#[test]
fn sqlalchemy_ignores_non_sqlalchemy_table_calls() {
    let py = fixture("p12");
    let res = extract_sqlalchemy_sql("non_sa.py", py, &SqlParseOptions::default());
    assert!(
        res.is_empty(),
        "must not invent tables for dynamodb.Table or rich.table.Table; got {}",
        res.len()
    );
}

#[test]
fn sqlalchemy_never_falls_back_to_attribute_for_unresolved_col_and_skips_comments() {
    let py = fixture("p13");
    let res = extract_sqlalchemy_sql("cols.py", py, &SqlParseOptions::default());
    let bad_cls = res.iter().find(|r| {
        matches!(
            &r.origin,
            elitea_code_parsers::sql_ast::SqlOrigin::OrmClass { class_name, .. } if class_name == "BadCols"
        )
    })
    .expect("BadCols class result");

    let bad_tbl = bad_cls
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("BadCols Table");
    let inline_cols: Vec<_> = bad_tbl
        .columns
        .iter()
        .map(|c| {
            (
                c.certainty,
                c.name.clone(),
                bad_cls.column_full_name(bad_tbl, c),
            )
        })
        .collect();
    let standalone_cols: Vec<_> = bad_cls
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Column)
        .collect();
    for attr in ["owner", "a", "b", "c"] {
        let fabricated_inline = inline_cols
            .iter()
            .any(|(cert, seg, _)| *cert == Certainty::Certain && seg_label(seg) == attr);
        let fabricated_standalone = standalone_cols.iter().any(|d| {
            d.certainty == Certainty::Certain
                && d.name
                    .as_ref()
                    .and_then(|n| n.column.as_ref())
                    .is_some_and(|c| seg_label(c) == attr)
        });
        assert!(
            !fabricated_inline && !fabricated_standalone,
            "must not emit Certain fallback column `{attr}`"
        );
    }

    let c_col = inline_cols
        .iter()
        .find(|(_, seg, _)| seg_label(seg) == "X")
        .expect("quoted_name X column");
    assert!(matches!(
        &c_col.1,
        NameSegment::Identifier(p) if p.quoted && p.text == "X"
    ));
    assert!(matches!(
        c_col.2.as_ref().and_then(|n| n.column.as_ref()),
        Some(NameSegment::Identifier(p)) if p.quoted && p.text == "X"
    ));

    assert!(
        inline_cols
            .iter()
            .any(|(_, seg, _)| seg_label(seg) == "real_d")
    );

    let core_tbl = res
        .iter()
        .find(|r| {
            r.declarations.iter().any(|d| {
                d.kind == SqlDeclKind::Table
                    && d.name
                        .as_ref()
                        .is_some_and(|n| seg_label(&n.object) == "real_t")
            })
        })
        .expect("Core Table skipping leading comment");
    assert_eq!(core_tbl.declarations[0].certainty, Certainty::Certain);
}

#[test]
fn sqlalchemy_preserves_unknown_schema_as_placeholder_and_resolves_dict_metadata() {
    let py = fixture("p14");
    let res = extract_sqlalchemy_sql("schemas.py", py, &SqlParseOptions::default());

    let find_cls = |name: &str| -> &SqlFileParseResult {
        res.iter()
            .find(|r| {
                matches!(
                    &r.origin,
                    elitea_code_parsers::sql_ast::SqlOrigin::OrmClass { class_name, .. }
                        if class_name == name
                )
            })
            .unwrap_or_else(|| panic!("missing class {name}"))
    };

    let local = find_cls("LocalArgs")
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("LocalArgs");
    assert_eq!(local.certainty, Certainty::Certain);
    assert_eq!(
        local
            .name
            .as_ref()
            .and_then(|n| n.schema.as_ref())
            .map(seg_label)
            .as_deref(),
        Some("runtime")
    );

    for cname in ["OpaqueArgs", "SplatArgs"] {
        let tbl = find_cls(cname)
            .declarations
            .iter()
            .find(|d| d.kind == SqlDeclKind::Table)
            .expect("table");
        assert!(
            tbl.name.as_ref().and_then(|n| n.schema.as_ref()).is_none(),
            "{cname} unknown __table_args__ schema must remain None"
        );
        assert_eq!(
            tbl.certainty,
            Certainty::Uncertain(UncertaintyReason::ContextUnknown),
            "{cname} unknown __table_args__ must mark table ContextUnknown"
        );
    }

    let billing = find_cls("DictCallSchema")
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("DictCallSchema");
    assert_eq!(
        billing
            .name
            .as_ref()
            .and_then(|n| n.schema.as_ref())
            .map(seg_label)
            .as_deref(),
        Some("billing")
    );

    let mixin = find_cls("SchemaOnlyMixin");
    assert!(matches!(
        &mixin.origin,
        elitea_code_parsers::sql_ast::SqlOrigin::OrmClass {
            no_table: true,
            table_schema: Some(NameSegment::Identifier(p)),
            ..
        } if p.text == "shared"
    ));
    assert_eq!(
        mixin.declarations,
        [] as [elitea_code_parsers::sql_ast::SqlDeclaration; 0]
    );

    let core_auth = find_cls("core_auth")
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("core_auth");
    assert_eq!(
        core_auth
            .name
            .as_ref()
            .and_then(|n| n.schema.as_ref())
            .map(seg_label)
            .as_deref(),
        Some("auth")
    );
}

#[test]
fn context_keeps_utf8_and_mixed_placeholders_whole() {
    let sql = fixture("p15");
    let res = parse_sql_file("ctx.sql", sql, &opts_dialect(SqlDialect::TSql));
    assert_eq!(res.counts.seen, 5);
    assert_eq!(res.counts.not_read, 1);

    let ctx_after_utf8 = res.context(res.statements[1].context_idx).expect("ctx1");
    assert_eq!(
        ctx_after_utf8.database.as_ref().map(seg_label).as_deref(),
        Some("Vertrieb_Süd")
    );
    assert_eq!(ctx_after_utf8.certainty, Certainty::Certain);

    let ctx_after_ph = res.context(res.statements[3].context_idx).expect("ctx3");
    assert!(matches!(
        &ctx_after_ph.database,
        Some(NameSegment::Placeholder(p))
            if p.name.as_deref() == Some("Db") && p.style == PlaceholderStyle::SqlCmd
    ));
    assert_eq!(
        ctx_after_ph.certainty,
        Certainty::Uncertain(UncertaintyReason::ExternalPlaceholder)
    );
    assert_eq!(
        res.statements[4].outcome,
        elitea_code_parsers::sql_ast::StatementOutcome::NotRead
    );
}

#[test]
fn hostile_begin_nested_comment_never_blows_up_time_and_honors_intra_stmt_timeout() {
    let mut sql = String::from("CREATE PROCEDURE dbo.Spin AS ");
    for _ in 0..20_000 {
        sql.push_str("begin/*/**/");
    }
    let started = Instant::now();
    let res = parse_sql_file("spin.sql", &sql, &opts_dialect(SqlDialect::TSql));
    let elapsed_ms = started.elapsed().as_millis();
    assert!(
        elapsed_ms < 500,
        "quadratic comment scan regressed: took {elapsed_ms} ms"
    );
    assert_ne!(
        res.statements,
        [] as [elitea_code_parsers::sql_ast::StatementMeta; 0]
    );

    let mut huge_sql = String::from("SELECT ");
    for i in 0..250_000 {
        if i > 0 {
            huge_sql.push_str(", ");
        }
        let _ = write!(huge_sql, "col_{i}");
    }
    huge_sql.push(';');
    let tight = SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        limits: SqlLimits {
            max_parse_time_ms: 1,
            max_statement_bytes: 8 * 1024 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let timed = parse_sql_file("huge.sql", &huge_sql, &tight);
    assert!(timed.limits_hit.contains(&LimitHit::MaxParseTimeMs));
}

#[test]
fn context_interning_and_max_result_bytes_prevent_memory_blowup() {
    let mut sql = String::from("SET search_path TO ");
    for i in 0..2_500 {
        if i > 0 {
            sql.push_str(", ");
        }
        let _ = write!(sql, "schema_segment_name_{i:04}");
    }
    sql.push_str(";\n");
    for _ in 0..300 {
        sql.push_str("SELECT 1;\n");
    }

    let opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        limits: SqlLimits {
            max_result_bytes: 256 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let res = parse_sql_file("ctx_heavy.sql", &sql, &opts);
    assert!(res.contexts.len() <= 2);
    let serialized = serde_json::to_vec(&res).expect("serialize");
    assert!(
        serialized.len() <= 300 * 1024,
        "result blew memory/JSON budget: {} bytes",
        serialized.len()
    );

    let mut py = String::from(
        "from sqlalchemy import Column, Integer\nclass Giant(Base):\n    __tablename__ = \"",
    );
    for _ in 0..64 * 1024 {
        py.push('a');
    }
    py.push_str("\"\n");
    for i in 0..40 {
        let _ = writeln!(py, "    c{i} = Column(Integer)");
    }
    let py_opts = SqlParseOptions {
        limits: SqlLimits {
            max_result_bytes: 200 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let py_res = extract_sqlalchemy_sql("giant.py", &py, &py_opts);
    assert_eq!(py_res.len(), 1);
    assert!(
        py_res[0].limits_hit.is_empty(),
        "limits_hit={:?}",
        py_res[0].limits_hit
    );
    assert_eq!(py_res[0].declarations.len(), 1);
    assert_eq!(py_res[0].declarations[0].columns.len(), 40);
    let py_bytes = serde_json::to_vec(&py_res[0]).expect("serialize py").len();
    assert!(
        py_bytes <= 200 * 1024,
        "compacted 40-col 64KiB model output {py_bytes} > 200 KiB"
    );

    let mut fk_py = String::from("from sqlalchemy import Column, ForeignKey, Integer\nBIG = \"");
    for _ in 0..64 * 1024 {
        fk_py.push('a');
    }
    fk_py.push_str(".id\"\nclass GiantFk(Base):\n    __tablename__ = \"giant_fk\"\n");
    for i in 0..40 {
        let _ = writeln!(fk_py, "    c{i} = Column(Integer, ForeignKey(BIG))");
    }
    let fk_res = extract_sqlalchemy_sql("giant_fk.py", &fk_py, &py_opts);
    assert_eq!(fk_res.len(), 1);
    let fk_bytes = serde_json::to_vec(&fk_res[0])
        .expect("serialize fk_res")
        .len();
    assert!(
        fk_bytes <= 250 * 1024,
        "SQLAlchemy shared-const FK output {fk_bytes} > cap"
    );
}

#[test]
fn inline_giant_fk_literals_hit_max_result_bytes() {
    use std::fmt::Write;
    let py_opts = SqlParseOptions {
        limits: SqlLimits {
            max_result_bytes: 200 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let big_inline = format!("{}.id", "a".repeat(64 * 1024));
    let mut inline_fk_py = String::from(
        "from sqlalchemy import Column, ForeignKey, Integer\nclass GiantInlineFk(Base):\n    __tablename__ = \"giant_inline_fk\"\n",
    );
    for i in 0..40 {
        let _ = writeln!(
            inline_fk_py,
            "    c{i} = Column(Integer, ForeignKey(\"{big_inline}\"))"
        );
    }
    let inline_fk_res = extract_sqlalchemy_sql("giant_inline_fk.py", &inline_fk_py, &py_opts);
    assert_eq!(inline_fk_res.len(), 1);
    assert!(
        inline_fk_res[0]
            .limits_hit
            .contains(&LimitHit::MaxResultBytes),
        "expected MaxResultBytes on inline 64KiB FKs: {:?}",
        inline_fk_res[0].limits_hit
    );
    assert!(inline_fk_res[0].dropped.declarations > 0);
    let inline_fk_bytes = serde_json::to_vec(&inline_fk_res[0])
        .expect("serialize inline_fk_res")
        .len();
    assert!(
        inline_fk_bytes <= 250 * 1024,
        "SQLAlchemy inline FK output {inline_fk_bytes} > cap"
    );
}

//! Integration tests for large SQL/ORM dump handling: compact inline
//! `ColumnDecl` serialization, `column_full_name`, `5,000 x 12` clean fit under
//! the 32 MiB budget, and statement-atomic limit truncation with zero partial tables.

use elitea_code_parsers::sql_ast::{
    Certainty, ColumnDecl, DEFAULT_MAX_FACTS_PER_FILE, DEFAULT_MAX_RESULT_BYTES, DeclOp,
    DeclPlacement, DialectRecognition, DroppedCounts, LimitHit, MigrationSection, NamePart,
    NameSegment, OrmFramework, ParserProvenance, RecognitionMethod, SQL_RESULT_SCHEMA_VERSION,
    SQL_RULES_VERSION, SqlDeclKind, SqlDeclaration, SqlDialect, SqlFileParseResult, SqlLimits,
    SqlName, SqlOrigin, SqlParseOptions, SqlSpan, StatementCounts, extract_sqlalchemy_sql,
    parse_sql_file, rules_for_dialect,
};
use std::collections::{BTreeMap, HashSet};
use std::fmt::Write as _;

fn seg_text(seg: &NameSegment) -> &str {
    match seg {
        NameSegment::Identifier(p) => p.text.as_str(),
        NameSegment::Placeholder(p) => p.name.as_deref().unwrap_or(""),
        NameSegment::Mixed { written, .. } => written.as_str(),
    }
}

fn gen_wide_table_dump(count: usize, tsql_go: bool, tsql_nogo: bool) -> String {
    let mut out = String::with_capacity(count * 520);
    if !tsql_go && !tsql_nogo {
        out.push_str("SET standard_conforming_strings = on;\n");
    }
    for i in 0..count {
        let _ = writeln!(out, "CREATE TABLE dbo.table_{i} (");
        let _ = writeln!(out, "  id int NOT NULL,");
        for c in 1..=10 {
            let _ = writeln!(out, "  col_{c} character varying({}) NULL,", 10 + c);
        }
        let _ = writeln!(out, "  parent_id int NOT NULL,");
        let _ = writeln!(out, "  CONSTRAINT pk_{i} PRIMARY KEY (id),");
        let _ = writeln!(
            out,
            "  CONSTRAINT fk_{i} FOREIGN KEY (parent_id) REFERENCES dbo.table_0 (id)"
        );
        if tsql_go {
            out.push_str(")\nGO\n");
        } else {
            out.push_str(");\n");
        }
    }
    out
}

fn gen_single_line_2col_dump(count: usize) -> String {
    let mut out = String::with_capacity(count * 52);
    for i in 0..count {
        let _ = write!(out, "CREATE TABLE t{i} (id int, name varchar(20));");
    }
    out
}

fn gen_sqlalchemy_500x12() -> String {
    let mut out = String::with_capacity(260 * 1024);
    out.push_str("from sqlalchemy import Column, ForeignKey, Integer, String\n");
    for i in 0..500 {
        let _ = writeln!(out, "class Model_{i}(Base):");
        let _ = writeln!(out, "    __tablename__ = \"table_{i}\"");
        let _ = writeln!(out, "    id = Column(Integer, primary_key=True)");
        for c in 1..=10 {
            let _ = writeln!(out, "    col_{c} = Column(String({}))", 10 + c);
        }
        let _ = writeln!(
            out,
            "    parent_id = Column(Integer, ForeignKey(\"table_0.id\"), nullable=False)"
        );
    }
    out
}

fn assert_clean_5000x12(tag: &str, res: &SqlFileParseResult) {
    assert_eq!(res.counts.not_read, 0, "{tag}: not_read");
    assert!(
        res.limits_hit.is_empty(),
        "{tag}: unexpected limits {:?}",
        res.limits_hit
    );
    assert!(res.counts.is_consistent(), "{tag}: counts");

    let tables: Vec<_> = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Table)
        .collect();
    let pks = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::PrimaryKey)
        .count();
    let fks = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::ForeignKey)
        .count();
    let standalone_cols = res
        .declarations
        .iter()
        .filter(|d| d.kind == SqlDeclKind::Column)
        .count();
    let inline_cols: usize = tables.iter().map(|t| t.columns.len()).sum();

    assert_eq!(tables.len(), 5_000, "{tag}: table count");
    assert_eq!(pks, 5_000, "{tag}: pk count");
    assert_eq!(fks, 5_000, "{tag}: fk count");
    assert_eq!(standalone_cols, 0, "{tag}: standalone cols");
    assert_eq!(inline_cols, 60_000, "{tag}: inline col count");
    assert_eq!(res.declarations.len(), 15_000, "{tag}: decl len");

    for idx in [0usize, 4_999] {
        let tbl = tables[idx];
        let full_id = res.column_full_name(tbl, &tbl.columns[0]).expect("id full");
        assert_eq!(seg_text(full_id.schema.as_ref().expect("schema")), "dbo");
        assert_eq!(seg_text(&full_id.object), format!("table_{idx}"));
        assert_eq!(seg_text(full_id.column.as_ref().expect("col")), "id");

        let full_last = res
            .column_full_name(tbl, &tbl.columns[11])
            .expect("parent_id full");
        assert_eq!(
            seg_text(full_last.column.as_ref().expect("last col")),
            "parent_id"
        );
    }

    let compact = serde_json::to_vec(res).expect("serialize compact json");
    assert!(
        compact.len() <= DEFAULT_MAX_RESULT_BYTES,
        "{tag}: compact json {} > 32 MiB",
        compact.len()
    );
}

fn assert_atomic_overflow(
    tag: &str,
    res: &SqlFileParseResult,
    max_result_bytes: usize,
    expected_limit: LimitHit,
    expected_read_no_facts: u32,
    expected_cols: usize,
    expect_pk_fk: bool,
) {
    assert!(
        res.limits_hit.contains(&expected_limit),
        "{tag}: expected {expected_limit:?} in {:?}",
        res.limits_hit
    );
    assert!(res.counts.is_consistent(), "{tag}: counts");
    assert!(res.counts.not_read > 0, "{tag}: expected not_read > 0");
    assert_eq!(
        res.counts.read_no_graph_facts, expected_read_no_facts,
        "{tag}: unexpected read_no_graph_facts count"
    );
    assert_eq!(
        res.dropped.statements, res.counts.not_read,
        "{tag}: dropped.statements must match not_read"
    );
    assert_eq!(
        res.dropped.declarations, 0,
        "{tag}: atomic rollback must keep dropped.declarations == 0"
    );

    let mut by_stmt: BTreeMap<u32, Vec<&SqlDeclaration>> = BTreeMap::new();
    for d in &res.declarations {
        by_stmt.entry(d.statement_idx).or_default().push(d);
    }
    assert!(
        !by_stmt.is_empty(),
        "{tag}: expected complete prefix tables"
    );

    let mut table_ids = HashSet::new();
    for (stmt_idx, decls) in &by_stmt {
        let Some(tbl) = decls.iter().copied().find(|d| d.kind == SqlDeclKind::Table) else {
            panic!("{tag}: stmt {stmt_idx} missing Table declaration");
        };
        table_ids.insert(tbl.id);
        assert_eq!(
            tbl.columns.len(),
            expected_cols,
            "{tag}: stmt {stmt_idx} partial column count"
        );
        if expect_pk_fk {
            assert_eq!(decls.len(), 3, "{tag}: stmt {stmt_idx} partial child decls");
            let pk = decls
                .iter()
                .find(|d| d.kind == SqlDeclKind::PrimaryKey)
                .expect("PK");
            let fk = decls
                .iter()
                .find(|d| d.kind == SqlDeclKind::ForeignKey)
                .expect("FK");
            assert_eq!(pk.parent_id, Some(tbl.id));
            assert_eq!(fk.parent_id, Some(tbl.id));
        } else {
            assert_eq!(decls.len(), 1, "{tag}: stmt {stmt_idx} unexpected child");
        }
    }

    assert_eq!(table_ids.len(), by_stmt.len());
    let compact = serde_json::to_vec(res).expect("serialize compact json");
    assert!(
        compact.len() <= max_result_bytes,
        "{tag}: actual compact json {} > cap {max_result_bytes}",
        compact.len()
    );
}

#[test]
fn serde_roundtrip_and_default_omission_are_lossless() {
    let sql = "\
CREATE TABLE dbo.Orders (
    OrderId int NOT NULL,
    Note nvarchar(50) NULL DEFAULT N'ok',
    CONSTRAINT PK_Orders PRIMARY KEY (OrderId)
);
GO
ALTER TABLE dbo.Orders ADD Extra int NOT NULL;
GO
CREATE TRIGGER dbo.trg_Orders ON dbo.Orders AFTER INSERT AS BEGIN SELECT 1; END
GO
";
    let res = parse_sql_file(
        "roundtrip.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    let decls_json = serde_json::to_string(&res.declarations).expect("serialize decls");
    assert!(!decls_json.contains("\"placement\""));
    assert!(!decls_json.contains("\"certainty\""));
    assert!(!decls_json.contains("\"server\""));
    assert!(!decls_json.contains("\"decl_span\""));
    assert!(decls_json.contains("\"columns\""));
    assert!(decls_json.contains("\"trigger_action\""));

    let compact = serde_json::to_string(&res).expect("serialize");
    let decoded: SqlFileParseResult = serde_json::from_str(&compact).expect("deserialize");
    assert_eq!(decoded, res);
}

#[test]
fn column_full_name_preserves_qualifiers_and_placeholders() {
    let tsql = "\
CREATE TABLE db.sch.Ord (Id int, Note text);
CREATE TABLE $(SchemaName).Items (Id int);
";
    let res = parse_sql_file(
        "names.sql",
        tsql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    let ord = &res.declarations[0];
    let full = res.column_full_name(ord, &ord.columns[0]).expect("full");
    assert!(full.server.is_none());
    assert_eq!(seg_text(full.database.as_ref().expect("db")), "db");
    assert_eq!(seg_text(full.schema.as_ref().expect("sch")), "sch");
    assert_eq!(seg_text(&full.object), "Ord");
    assert_eq!(seg_text(full.column.as_ref().expect("col")), "Id");
    assert_eq!(full.span, ord.columns[0].name.span());

    let mut qualified_ord = ord.clone();
    let ord_name = qualified_ord.name.as_mut().expect("ord name");
    ord_name.server = Some(NameSegment::Identifier(NamePart {
        text: "srv".into(),
        quoted: false,
        span: SqlSpan::zero(),
    }));
    ord_name.package = Some(NameSegment::Identifier(NamePart {
        text: "pkg".into(),
        quoted: false,
        span: SqlSpan::zero(),
    }));
    ord_name.db_link = Some(NameSegment::Identifier(NamePart {
        text: "lnk".into(),
        quoted: false,
        span: SqlSpan::zero(),
    }));
    let synthetic = res
        .column_full_name(&qualified_ord, &qualified_ord.columns[0])
        .expect("synthetic full");
    assert_eq!(seg_text(synthetic.server.as_ref().expect("srv")), "srv");
    assert_eq!(seg_text(synthetic.package.as_ref().expect("pkg")), "pkg");
    assert_eq!(seg_text(synthetic.db_link.as_ref().expect("lnk")), "lnk");

    let items = &res.declarations[1];
    assert_eq!(items.columns[0].certainty, Certainty::Certain);
    let items_id = res.column_full_name(items, &items.columns[0]).expect("ph");
    assert!(items_id.has_placeholder());
    assert!(!items_id.has_object_or_column_placeholder());

    let mut unnamed = ord.clone();
    unnamed.name = None;
    assert_eq!(res.column_full_name(&unnamed, &ord.columns[0]), None);
}

#[test]
fn column_full_name_uses_orm_table_schema_fallback() {
    let synth = SqlFileParseResult {
        file_path: "m.py".to_owned(),
        provenance: ParserProvenance {
            schema_version: SQL_RESULT_SCHEMA_VERSION,
            rules_version: SQL_RULES_VERSION,
            grammar_name: "test".to_owned(),
            grammar_version: "1".to_owned(),
        },
        origin: SqlOrigin::OrmClass {
            host_file: "m.py".to_owned(),
            host_language: "python".to_owned(),
            framework: OrmFramework::SqlAlchemy,
            class_name: "Item".to_owned(),
            bases: vec!["Base".to_owned()],
            no_table: false,
            table_schema: Some(NameSegment::Identifier(NamePart {
                text: "billing".to_owned(),
                quoted: false,
                span: SqlSpan::zero(),
            })),
            host_span: SqlSpan::zero(),
        },
        recognition: DialectRecognition {
            dialect: SqlDialect::General,
            method: RecognitionMethod::FallbackGeneral,
            signals: Vec::new(),
        },
        rules: rules_for_dialect(SqlDialect::General),
        counts: StatementCounts::default(),
        limits_hit: Vec::new(),
        dropped: DroppedCounts::default(),
        statements: Vec::new(),
        migration_markers: Vec::new(),
        declarations: Vec::new(),
        usages: Vec::new(),
        lineage: Vec::new(),
        descriptions: Vec::new(),
        dynamic_sql: Vec::new(),
        skipped: Vec::new(),
        unread_data: Vec::new(),
        scopes: Vec::new(),
        contexts: Vec::new(),
    };
    let no_schema_parent = SqlDeclaration {
        id: 0,
        statement_idx: 0,
        migration_section: MigrationSection::None,
        placement: DeclPlacement::default(),
        kind: SqlDeclKind::Table,
        op: DeclOp::Create,
        name: Some(SqlName {
            server: None,
            database: None,
            schema: None,
            package: None,
            object: NameSegment::Identifier(NamePart {
                text: "items".to_owned(),
                quoted: false,
                span: SqlSpan::zero(),
            }),
            column: None,
            db_link: None,
            span: SqlSpan::zero(),
        }),
        parent_id: None,
        span: SqlSpan::zero(),
        statement_span: SqlSpan::zero(),
        data_type: None,
        nullable: None,
        has_default: false,
        columns: Vec::new(),
        own_columns: Vec::new(),
        target_name: None,
        target_columns: Vec::new(),
        table_relation: None,
        trigger_action: None,
        params: Vec::new(),
        return_type: None,
        certainty: Certainty::Certain,
    };
    let orm_col = ColumnDecl {
        name: NameSegment::Identifier(NamePart {
            text: "id".to_owned(),
            quoted: false,
            span: SqlSpan::zero(),
        }),
        decl_span: None,
        data_type: Some("Integer".to_owned()),
        nullable: Some(false),
        has_default: false,
        certainty: Certainty::Certain,
    };
    let resolved = synth
        .column_full_name(&no_schema_parent, &orm_col)
        .expect("orm fallback");
    assert_eq!(seg_text(resolved.schema.as_ref().expect("sch")), "billing");
    assert_eq!(seg_text(&resolved.object), "items");
    assert_eq!(seg_text(resolved.column.as_ref().expect("col")), "id");
}

#[test]
fn dump_5000x12_completes_under_32_mib_for_tsql_go_tsql_nogo_and_pg() {
    let opts = |dialect| SqlParseOptions {
        dialect_hint: Some(dialect),
        limits: SqlLimits {
            max_parse_time_ms: 60_000,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };

    let tsql_go_5k = gen_wide_table_dump(5_000, true, false);
    let r_tsql_go = parse_sql_file("tsql_go_5k.sql", &tsql_go_5k, &opts(SqlDialect::TSql));
    assert_eq!(r_tsql_go.counts.seen, 5_000);
    assert_clean_5000x12("tsql_go_5k", &r_tsql_go);

    let tsql_nogo_5k = gen_wide_table_dump(5_000, false, true);
    let r_tsql_nogo = parse_sql_file("tsql_nogo_5k.sql", &tsql_nogo_5k, &opts(SqlDialect::TSql));
    assert_eq!(r_tsql_nogo.counts.seen, 5_000);
    assert_clean_5000x12("tsql_nogo_5k", &r_tsql_nogo);

    let pg_5k = gen_wide_table_dump(5_000, false, false);
    let r_pg = parse_sql_file("pg_5k.sql", &pg_5k, &opts(SqlDialect::Postgres));
    assert_eq!(r_pg.counts.seen, 5_001);
    assert_clean_5000x12("pg_5k", &r_pg);
}

#[test]
fn sqlalchemy_500x12_dump_completes_within_default_budgets() {
    let py = gen_sqlalchemy_500x12();
    let results = extract_sqlalchemy_sql("models_500x12.py", &py, &SqlParseOptions::default());
    assert_eq!(results.len(), 500);
    let mut total_bytes = 0usize;
    for (i, res) in results.iter().enumerate() {
        assert!(res.limits_hit.is_empty(), "model {i}: {:?}", res.limits_hit);
        assert_eq!(res.declarations.len(), 3);
        let tbl = &res.declarations[0];
        assert_eq!(tbl.kind, SqlDeclKind::Table);
        assert_eq!(tbl.columns.len(), 12);
        let first = res.column_full_name(tbl, &tbl.columns[0]).expect("id");
        assert_eq!(seg_text(&first.object), format!("table_{i}"));
        assert_eq!(seg_text(first.column.as_ref().expect("col")), "id");
        total_bytes += serde_json::to_vec(res).expect("json").len();
    }
    assert!(total_bytes <= DEFAULT_MAX_RESULT_BYTES);
}

#[test]
fn overflow_7000x12_dumps_truncate_atomically_under_32_mib() {
    let pg_opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        limits: SqlLimits {
            max_parse_time_ms: 60_000,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let pg_7000 = gen_wide_table_dump(7_000, false, false);
    let res_pg_7k = parse_sql_file("pg_7000x12.sql", &pg_7000, &pg_opts);
    assert_atomic_overflow(
        "pg_7000x12",
        &res_pg_7k,
        DEFAULT_MAX_RESULT_BYTES,
        LimitHit::MaxResultBytes,
        1,
        12,
        true,
    );

    let tsql_opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::TSql),
        limits: SqlLimits {
            max_parse_time_ms: 60_000,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let tsql_7000 = gen_wide_table_dump(7_000, true, false);
    let res_tsql_7k = parse_sql_file("tsql_7000x12.sql", &tsql_7000, &tsql_opts);
    assert_atomic_overflow(
        "tsql_7000x12",
        &res_tsql_7k,
        DEFAULT_MAX_RESULT_BYTES,
        LimitHit::MaxResultBytes,
        0,
        12,
        true,
    );
}

#[test]
fn overflow_30000x2_tight_and_max_facts_truncate_atomically() {
    let pg_opts = SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        limits: SqlLimits {
            max_parse_time_ms: 60_000,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let line_30k = gen_single_line_2col_dump(30_000);
    let res_30k = parse_sql_file("line_30000x2.sql", &line_30k, &pg_opts);
    assert_atomic_overflow(
        "pg_30000x2",
        &res_30k,
        DEFAULT_MAX_RESULT_BYTES,
        LimitHit::MaxResultBytes,
        0,
        2,
        false,
    );

    let line_1500 = gen_single_line_2col_dump(1_500);
    let tight_bytes = 256 * 1024;
    let tight_res = parse_sql_file(
        "single_line_tight.sql",
        &line_1500,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_result_bytes: tight_bytes,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_atomic_overflow(
        "single_line_tight",
        &tight_res,
        tight_bytes,
        LimitHit::MaxResultBytes,
        0,
        2,
        false,
    );

    let dump_10 = gen_wide_table_dump(10, false, false);
    let fact_capped = parse_sql_file(
        "facts_10.sql",
        &dump_10,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_facts_per_file: 10,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(fact_capped.declarations.len(), 9);
    assert_atomic_overflow(
        "facts_10",
        &fact_capped,
        DEFAULT_MAX_RESULT_BYTES,
        LimitHit::MaxFactsPerFile,
        1,
        12,
        true,
    );
    assert_eq!(DEFAULT_MAX_FACTS_PER_FILE, 50_000);
}

#[test]
fn post_budget_copy_data_block_is_skipped_without_fake_statements_or_unread_blocks() {
    let mut sql = String::new();
    for i in 0..80 {
        let _ = writeln!(sql, "CREATE TABLE t_{i} (id int, val text);");
    }
    sql.push_str("COPY t_0 FROM stdin;\n1\thello\nCREATE TABLE fake_copy_row (id int);\n\\.\n");
    sql.push_str("CREATE TABLE after_copy (id int);\n");

    let res = parse_sql_file(
        "copy_after_budget.sql",
        &sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_result_bytes: 12 * 1024,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(res.limits_hit.contains(&LimitHit::MaxResultBytes));
    assert!(res.counts.is_consistent());
    assert_eq!(res.counts.seen, 82);
    assert_eq!(res.dropped.statements, res.counts.not_read);
    assert!(!res.limits_hit.contains(&LimitHit::MaxBulkInsertRows));
    assert!(
        res.unread_data.is_empty(),
        "unread_data={:?}",
        res.unread_data
    );
    assert!(!res.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| matches!(seg_text(&n.object), "fake_copy_row" | "after_copy"))
    }));
}

#[test]
fn copy_dropped_by_statement_limit_skips_rows_without_attaching_to_prior_statement() {
    use elitea_code_parsers::sql_ast::StatementOutcome;

    let sql = concat!(
        "CREATE TABLE app.last (id int);\n",
        "COPY app.other (id, val) FROM stdin;\n",
        "1\thello\n",
        "2\tworld\n",
        "CREATE TABLE app.fake_inside_copy (id int);\n",
        "\\.\n",
        "CREATE TABLE app.after (id int);\n",
    );

    let at_1 = parse_sql_file(
        "copy_stmt_limit_1.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_statements: 1,
                max_bulk_insert_rows: 1,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(at_1.limits_hit.contains(&LimitHit::MaxStatements));
    assert!(!at_1.limits_hit.contains(&LimitHit::MaxBulkInsertRows));
    assert_eq!(at_1.statements.len(), 1);
    assert!(
        at_1.unread_data.is_empty(),
        "unread_data={:?}",
        at_1.unread_data
    );
    assert_eq!(at_1.declarations.len(), 1);
    assert_eq!(at_1.counts.seen, 3);
    assert_eq!(at_1.counts.not_read, 2);
    assert_eq!(at_1.dropped.statements, 2);
    assert!(at_1.counts.is_consistent());

    let at_2 = parse_sql_file(
        "copy_stmt_limit_2.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_statements: 2,
                max_bulk_insert_rows: 1,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(at_2.limits_hit.contains(&LimitHit::MaxStatements));
    assert!(at_2.limits_hit.contains(&LimitHit::MaxBulkInsertRows));
    assert_eq!(at_2.statements.len(), 2);
    assert_ne!(at_2.statements[1].outcome, StatementOutcome::NotRead);
    assert_eq!(at_2.unread_data.len(), 1);
    assert_eq!(at_2.unread_data[0].statement_idx, 1);
    assert_eq!(at_2.unread_data[0].lines, 3);
    assert_eq!(at_2.declarations.len(), 1);
    assert!(at_2.counts.is_consistent());

    let at_3 = parse_sql_file(
        "copy_stmt_limit_3.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_statements: 3,
                max_bulk_insert_rows: 1,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(!at_3.limits_hit.contains(&LimitHit::MaxStatements));
    assert!(at_3.limits_hit.contains(&LimitHit::MaxBulkInsertRows));
    assert_eq!(at_3.statements.len(), 3);
    assert_eq!(at_3.unread_data.len(), 1);
    assert_eq!(at_3.unread_data[0].statement_idx, 1);
    assert_eq!(at_3.declarations.len(), 2);
}

#[test]
fn sqlalchemy_class_rolls_back_atomically_on_fact_limit() {
    let two_models = concat!(
        "from sqlalchemy import Column, ForeignKey, Integer, String\n",
        "from sqlalchemy.orm import declarative_base\n",
        "Base = declarative_base()\n",
        "class Org(Base):\n",
        "    __tablename__ = 'orgs'\n",
        "    id = Column(Integer, primary_key=True)\n",
        "    code = Column(String, ForeignKey('tenants.code'), nullable=False)\n",
        "class User(Base):\n",
        "    __tablename__ = 'users'\n",
        "    id = Column(Integer, primary_key=True)\n",
        "    org_id = Column(Integer, ForeignKey('orgs.id'), nullable=False)\n",
        "trailing_constant = 42\n",
    );

    let fit_both = extract_sqlalchemy_sql(
        "models.py",
        two_models,
        &SqlParseOptions {
            limits: SqlLimits {
                max_facts_per_file: 6,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(fit_both.len(), 2);
    assert!(fit_both.iter().all(|r| r.limits_hit.is_empty()));
    assert!(fit_both.iter().all(|r| r.declarations.len() == 3));
    assert!(
        fit_both
            .iter()
            .all(|r| r.declarations[0].columns.len() == 2)
    );

    let cut_second = extract_sqlalchemy_sql(
        "models.py",
        two_models,
        &SqlParseOptions {
            limits: SqlLimits {
                max_facts_per_file: 5,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(cut_second.len(), 1);
    assert_eq!(cut_second[0].declarations.len(), 3);
    assert_eq!(cut_second[0].declarations[0].columns.len(), 2);
    assert!(
        cut_second[0]
            .limits_hit
            .contains(&LimitHit::MaxFactsPerFile)
    );
    assert!(cut_second[0].dropped.declarations >= 1);

    let cut_first = extract_sqlalchemy_sql(
        "models.py",
        two_models,
        &SqlParseOptions {
            limits: SqlLimits {
                max_facts_per_file: 2,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(cut_first.len(), 1);
    assert!(
        cut_first[0].declarations.is_empty(),
        "decls={:?}",
        cut_first[0].declarations
    );
    assert!(
        cut_first[0].descriptions.is_empty(),
        "descs={:?}",
        cut_first[0].descriptions
    );
    assert_eq!(cut_first[0].fact_count(), 0);
    assert!(cut_first[0].limits_hit.contains(&LimitHit::MaxFactsPerFile));
    assert!(cut_first[0].dropped.declarations >= 2);
}

#[test]
fn sqlalchemy_class_rolls_back_atomically_on_byte_limit() {
    let mut wide_models = String::from(
        "from sqlalchemy import Column, ForeignKey, Integer, String\nfrom sqlalchemy.orm import declarative_base\nBase = declarative_base()\n",
    );
    for m in 0..4 {
        let _ = writeln!(wide_models, "class M{m}(Base):");
        let _ = writeln!(wide_models, "    __tablename__ = 'm_{m}'");
        let _ = writeln!(wide_models, "    id = Column(Integer, primary_key=True)");
        let _ = writeln!(
            wide_models,
            "    parent_id = Column(Integer, ForeignKey('parents.id'))"
        );
        for c in 0..10 {
            let _ = writeln!(wide_models, "    c{c} = Column(String, nullable=False)");
        }
    }
    let full_wide = extract_sqlalchemy_sql("wide.py", &wide_models, &SqlParseOptions::default());
    assert_eq!(full_wide.len(), 4);

    let byte_capped = extract_sqlalchemy_sql(
        "wide.py",
        &wide_models,
        &SqlParseOptions {
            limits: SqlLimits {
                max_result_bytes: 9_000,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        !byte_capped.is_empty(),
        "expected at least one complete model"
    );
    assert!(byte_capped.len() < 4);
    assert!(
        byte_capped
            .iter()
            .all(|r| r.declarations.len() == 3 && r.declarations[0].columns.len() == 12)
    );
    assert!(
        byte_capped
            .last()
            .is_some_and(|r| r.limits_hit.contains(&LimitHit::MaxResultBytes))
    );

    let single_too_small = extract_sqlalchemy_sql(
        "wide.py",
        &wide_models,
        &SqlParseOptions {
            limits: SqlLimits {
                max_result_bytes: 2_900,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(single_too_small.len(), 1);
    assert!(
        single_too_small[0].declarations.is_empty(),
        "decls={:?}",
        single_too_small[0].declarations
    );
    assert!(
        single_too_small[0]
            .limits_hit
            .contains(&LimitHit::MaxResultBytes)
    );
}

fn span_slice(src: &str, span: elitea_code_parsers::sql_ast::SqlSpan) -> &str {
    let start = usize::try_from(span.start_byte).expect("span start fits usize");
    let end = usize::try_from(span.end_byte).expect("span end fits usize");
    &src[start..end]
}

#[test]
fn sqlalchemy_columns_preserve_definition_line_in_decl_span() {
    let py = concat!(
        "from sqlalchemy import Column, Integer, MetaData, String, Table\n",
        "from sqlalchemy.orm import DeclarativeBase, Mapped, mapped_column\n",
        "class Base(DeclarativeBase):\n",
        "    pass\n",
        "class Account(Base):\n",
        "    __tablename__ = 'accounts'\n",
        "    id: Mapped[int] = mapped_column(Integer, primary_key=True)\n",
        "    email = Column(String(255), nullable=False)\n",
        "    display: Mapped[str] = mapped_column('display_name', String(20))\n",
        "md = MetaData()\n",
        "events = Table(\n",
        "    'events',\n",
        "    md,\n",
        "    Column('id', Integer, primary_key=True),\n",
        ")\n",
    );
    let results = extract_sqlalchemy_sql("places.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 2);

    let acct_cols = &results[0].declarations[0].columns;
    assert_eq!(acct_cols.len(), 3);

    let id_col = &acct_cols[0];
    assert_eq!(span_slice(py, id_col.name.span()), "id");
    let id_decl_span = id_col.decl_span.expect("mapped column decl_span");
    assert_eq!(
        span_slice(py, id_decl_span),
        "id: Mapped[int] = mapped_column(Integer, primary_key=True)"
    );
    assert_eq!(id_col.span(), id_decl_span);

    let email_col = &acct_cols[1];
    let email_decl_span = email_col.decl_span.expect("Column decl_span");
    assert_eq!(
        span_slice(py, email_decl_span),
        "email = Column(String(255), nullable=False)"
    );

    let disp_col = &acct_cols[2];
    assert_eq!(span_slice(py, disp_col.name.span()), "display_name");
    let disp_decl_span = disp_col.decl_span.expect("named mapped column decl_span");
    assert_eq!(
        span_slice(py, disp_decl_span),
        "display: Mapped[str] = mapped_column('display_name', String(20))"
    );

    let event_cols = &results[1].declarations[0].columns;
    assert_eq!(event_cols.len(), 1);
    let ev_id = &event_cols[0];
    assert_eq!(span_slice(py, ev_id.name.span()), "id");
    let ev_decl_span = ev_id.decl_span.expect("Core Column decl_span");
    assert_eq!(
        span_slice(py, ev_decl_span),
        "Column('id', Integer, primary_key=True)"
    );
}

#[test]
fn schema_version_3_roundtrips_and_rejects_v2_and_future_versions() {
    use elitea_code_parsers::sql_ast::SqlFileParseResult;

    assert_eq!(SQL_RESULT_SCHEMA_VERSION, 3);
    let parsed = parse_sql_file(
        "schema.sql",
        "CREATE TABLE app.items (id int PRIMARY KEY);\n",
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(parsed.provenance.schema_version, 3);

    let json = serde_json::to_string(&parsed).expect("serialize v3");
    let roundtrip: SqlFileParseResult = serde_json::from_str(&json).expect("deserialize v3");
    assert_eq!(roundtrip, parsed);

    let mut val: serde_json::Value = serde_json::from_str(&json).expect("value");
    for bad_ver in [2u64, 4u64] {
        val["provenance"]["schema_version"] = serde_json::json!(bad_ver);
        let bad_json = serde_json::to_string(&val).expect("serialize mismatched version");
        let err = serde_json::from_str::<SqlFileParseResult>(&bad_json)
            .expect_err("must reject mismatched schema_version");
        assert!(
            err.to_string().contains("schema_version"),
            "unexpected error for version {bad_ver}: {err}"
        );
    }
}

#[test]
fn open_tsql_tx_becomes_truncated_by_limit() {
    use elitea_code_parsers::sql_ast::{Certainty, UncertaintyReason};

    let tsql_tx = concat!(
        "BEGIN TRAN;\n",
        "CREATE TABLE app.t1 (id INT);\n",
        "CREATE TABLE app.t2 (id INT);\n",
        "ROLLBACK;\n",
    );
    let tsql_trunc = parse_sql_file(
        "tx_trunc.sql",
        tsql_tx,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_statements: 2,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(tsql_trunc.limits_hit.contains(&LimitHit::MaxStatements));
    assert_eq!(tsql_trunc.declarations.len(), 1);
    assert_eq!(
        tsql_trunc.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );
    assert_eq!(
        tsql_trunc.declarations[0].columns[0].certainty,
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );

    let tsql_full_rollback = parse_sql_file(
        "tx_full_rollback.sql",
        tsql_tx,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_statements: 4,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        tsql_full_rollback.limits_hit.is_empty(),
        "limits={:?}",
        tsql_full_rollback.limits_hit
    );
    assert_eq!(tsql_full_rollback.declarations.len(), 2);
    assert_eq!(
        tsql_full_rollback.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let no_limit_open = parse_sql_file(
        "tx_open_eof.sql",
        "BEGIN TRAN;\nCREATE TABLE app.t1 (id INT);\n",
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    assert!(
        no_limit_open.limits_hit.is_empty(),
        "limits={:?}",
        no_limit_open.limits_hit
    );
    assert_eq!(no_limit_open.declarations[0].certainty, Certainty::Certain);
}

#[test]
fn open_pg_tx_becomes_truncated_by_limit() {
    use elitea_code_parsers::sql_ast::{Certainty, UncertaintyReason};

    let pg_tx = concat!(
        "BEGIN;\n",
        "CREATE TABLE app.t1 (id int);\n",
        "CREATE TABLE app.t2 (id int);\n",
        "COMMIT;\n",
    );
    let pg_trunc = parse_sql_file(
        "pg_tx_trunc.sql",
        pg_tx,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_statements: 2,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(pg_trunc.limits_hit.contains(&LimitHit::MaxStatements));
    assert_eq!(pg_trunc.declarations.len(), 1);
    assert_eq!(
        pg_trunc.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );

    let pg_commit = parse_sql_file(
        "pg_tx_commit.sql",
        pg_tx,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            limits: SqlLimits {
                max_statements: 4,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        pg_commit.limits_hit.is_empty(),
        "limits={:?}",
        pg_commit.limits_hit
    );
    assert_eq!(pg_commit.declarations.len(), 2);
    assert_eq!(pg_commit.declarations[0].certainty, Certainty::Certain);
}

#[test]
fn open_tsql_condition_becomes_truncated_by_limit_when_limit_stops_reading() {
    use elitea_code_parsers::sql_ast::{Certainty, UncertaintyReason};

    let noexec_sql = concat!(
        "IF @dry_run = 1\n    SET NOEXEC ON;\n",
        "CREATE TABLE app.t1 (id INT);\n",
        "SET NOEXEC OFF;\n",
    );
    let noexec_trunc = parse_sql_file(
        "noexec_trunc.sql",
        noexec_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_statements: 2,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(noexec_trunc.limits_hit.contains(&LimitHit::MaxStatements));
    assert_eq!(noexec_trunc.declarations.len(), 1);
    assert_eq!(
        noexec_trunc.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );

    let noexec_full = parse_sql_file(
        "noexec_full.sql",
        noexec_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_statements: 3,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        noexec_full.limits_hit.is_empty(),
        "limits={:?}",
        noexec_full.limits_hit
    );
    assert_eq!(noexec_full.declarations[0].certainty, Certainty::Certain);

    let batch_guard_sql = concat!(
        "IF @dry_run = 1 RETURN\n",
        "CREATE TABLE app.t1 (id INT)\n",
        "CREATE TABLE app.t2 (id INT)\n",
    );
    let batch_trunc = parse_sql_file(
        "batch_guard_trunc.sql",
        batch_guard_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_facts_per_file: 1,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(batch_trunc.limits_hit.contains(&LimitHit::MaxFactsPerFile));
    assert_eq!(batch_trunc.declarations.len(), 1);
    assert_eq!(
        batch_trunc.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );

    let batch_full = parse_sql_file(
        "batch_guard_full.sql",
        batch_guard_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_facts_per_file: 2,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        batch_full.limits_hit.is_empty(),
        "limits={:?}",
        batch_full.limits_hit
    );
    assert_eq!(batch_full.declarations.len(), 2);
    assert_eq!(batch_full.declarations[0].certainty, Certainty::Certain);
}

fn decl_cert_by_obj<'a>(res: &'a SqlFileParseResult, obj: &str) -> &'a Certainty {
    &res.declarations
        .iter()
        .find(|d| d.name.as_ref().is_some_and(|n| seg_text(&n.object) == obj))
        .unwrap_or_else(|| panic!("missing declaration for {obj}"))
        .certainty
}

#[test]
fn pg_connect_after_limit_marks_open_tx_truncated_and_open_connect_marks_uncertain() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let sql = concat!(
        "BEGIN;\n",
        "CREATE TABLE app.a (id int);\n",
        "CREATE TABLE app.b (id int);\n",
        "ROLLBACK;\n",
        "\\connect other\n",
        "CREATE TABLE app.c (id int);\n",
    );
    let parse_lim = |max_statements| {
        parse_sql_file(
            "pg_connect_lim.sql",
            sql,
            &SqlParseOptions {
                dialect_hint: Some(SqlDialect::Postgres),
                limits: SqlLimits {
                    max_statements,
                    ..SqlLimits::default()
                },
                ..SqlParseOptions::default()
            },
        )
    };
    let r2 = parse_lim(2);
    assert_eq!(
        *decl_cert_by_obj(&r2, "a"),
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );
    let r3 = parse_lim(3);
    assert_eq!(
        *decl_cert_by_obj(&r3, "a"),
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );
    assert_eq!(
        *decl_cert_by_obj(&r3, "b"),
        Certainty::Uncertain(UncertaintyReason::TruncatedByLimit)
    );
    let r4 = parse_lim(4);
    assert_eq!(
        *decl_cert_by_obj(&r4, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(
        *decl_cert_by_obj(&r4, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let open = concat!(
        "BEGIN;\n",
        "CREATE TABLE app.a (id int);\n",
        "\\connect other\n",
        "CREATE TABLE app.c (id int);\n",
    );
    let ro = parse_sql_file(
        "pg_connect_open.sql",
        open,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(
        *decl_cert_by_obj(&ro, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(*decl_cert_by_obj(&ro, "c"), Certainty::Certain);
}

#[test]
fn tsql_nested_commit_does_not_close_outer_transaction() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let sql = concat!(
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.a (Id int);\n",
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.b (Id int);\n",
        "COMMIT;\n",
        "CREATE TABLE dbo.c (Id int);\n",
        "ROLLBACK;\n",
        "CREATE TABLE dbo.d (Id int);\n",
    );
    let res = parse_sql_file(
        "tsql_nested.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    for t in ["a", "b", "c"] {
        assert_eq!(
            *decl_cert_by_obj(&res, t),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "table {t} should be uncertain after outer rollback"
        );
    }
    assert_eq!(*decl_cert_by_obj(&res, "d"), Certainty::Certain);
}

#[test]
fn tsql_savepoint_rollback_is_partial_and_keeps_outer_transaction_open() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let t2 = concat!(
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.a (Id int);\n",
        "SAVE TRAN s1;\n",
        "CREATE TABLE dbo.b (Id int);\n",
        "ROLLBACK TRAN s1;\n",
        "CREATE TABLE dbo.c (Id int);\n",
        "COMMIT;\n",
    );
    let r2 = parse_sql_file(
        "t2_sp.sql",
        t2,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(*decl_cert_by_obj(&r2, "a"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&r2, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(*decl_cert_by_obj(&r2, "c"), Certainty::Certain);

    let t3 = concat!(
        "BEGIN TRAN;\n",
        "SAVE TRAN s1;\n",
        "CREATE TABLE dbo.b (Id int);\n",
        "ROLLBACK TRAN s1;\n",
        "CREATE TABLE dbo.c (Id int);\n",
        "ROLLBACK;\n",
    );
    let r3 = parse_sql_file(
        "t3_sp.sql",
        t3,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    for t in ["b", "c"] {
        assert_eq!(
            *decl_cert_by_obj(&r3, t),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "t3 table {t} should be uncertain after outer rollback"
        );
    }

    let dyn_sp = concat!(
        "DECLARE @sp sysname = 's1';\n",
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.a (Id int);\n",
        "ROLLBACK TRAN @sp;\n",
        "CREATE TABLE dbo.b (Id int);\n",
        "ROLLBACK;\n",
    );
    let rd = parse_sql_file(
        "t_dyn_sp.sql",
        dyn_sp,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    for t in ["a", "b"] {
        assert_eq!(
            *decl_cert_by_obj(&rd, t),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "dyn table {t} should be uncertain"
        );
    }

    let miss_sp = concat!(
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.a (Id int);\n",
        "ROLLBACK TRAN missing;\n",
        "COMMIT;\n",
    );
    let rm = parse_sql_file(
        "t_miss_sp.sql",
        miss_sp,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(
        *decl_cert_by_obj(&rm, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
}

#[test]
fn pg_rollback_to_savepoint_marks_undone_tables_uncertain() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let sql = concat!(
        "BEGIN;\n",
        "CREATE TABLE app.a (id int);\n",
        "SAVEPOINT s1;\n",
        "CREATE TABLE app.b (id int);\n",
        "ROLLBACK TO SAVEPOINT s1;\n",
        "CREATE TABLE app.c (id int);\n",
        "COMMIT;\n",
        "CREATE TABLE app.d (id int);\n",
    );
    let res = parse_sql_file(
        "p1_sp.sql",
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    for t in ["a", "c", "d"] {
        assert_eq!(*decl_cert_by_obj(&res, t), Certainty::Certain, "p1 {t}");
    }
    assert_eq!(
        *decl_cert_by_obj(&res, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let rel = concat!(
        "BEGIN;\n",
        "SAVEPOINT s1;\n",
        "CREATE TABLE app.a (id int);\n",
        "RELEASE SAVEPOINT s1;\n",
        "ROLLBACK TO SAVEPOINT s1;\n",
        "COMMIT;\n",
    );
    let rr = parse_sql_file(
        "p_rel_miss.sql",
        rel,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    assert_eq!(
        *decl_cert_by_obj(&rr, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
}

fn parse_pg_default(name: &str, sql: &str) -> SqlFileParseResult {
    parse_sql_file(
        name,
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    )
}

fn parse_tsql_default(name: &str, sql: &str) -> SqlFileParseResult {
    parse_sql_file(
        name,
        sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    )
}

#[test]
fn pg_5000_savepoints_cap_and_deduplicate_context() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;
    use std::fmt::Write;

    let long_ident = "n".repeat(100_000);
    let mut sql = format!(
        "SET search_path TO \"{long_ident}\";\nBEGIN;\nCREATE TABLE app.before_cap (id int);\n"
    );
    for i in 0..5_000 {
        let _ = writeln!(sql, "SAVEPOINT s{i};");
    }
    sql.push_str(
        "CREATE TABLE app.after_cap (id int);\nCOMMIT;\nCREATE TABLE app.after_commit (id int);\n",
    );
    let res = parse_pg_default("pg_5000_sp.sql", &sql);
    assert!(
        res.limits_hit.contains(&LimitHit::MaxSavepoints),
        "expected MaxSavepoints, got {:?}",
        res.limits_hit
    );
    for tbl in ["before_cap", "after_cap"] {
        assert_eq!(
            *decl_cert_by_obj(&res, tbl),
            Certainty::Uncertain(UncertaintyReason::TruncatedByLimit),
            "expected {tbl} to be TruncatedByLimit"
        );
    }
    assert_eq!(
        *decl_cert_by_obj(&res, "after_commit"),
        Certainty::Certain,
        "after_commit must remain certain after COMMIT"
    );
    assert!(
        res.contexts.len() <= 2,
        "expected deduplicated contexts <= 2, got {}",
        res.contexts.len()
    );
}

#[test]
fn savepoint_release_cycle_and_tsql_savepoint_cap() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;
    use std::fmt::Write;

    let mut pg_sql = String::from("BEGIN;\n");
    for i in 0..1_200 {
        let _ = writeln!(
            pg_sql,
            "SAVEPOINT s;\nCREATE TABLE app.t{i} (id int);\nRELEASE s;"
        );
    }
    pg_sql.push_str("COMMIT;\n");
    let pg_res = parse_pg_default("pg_sp_cycle.sql", &pg_sql);
    assert!(
        !pg_res.limits_hit.contains(&LimitHit::MaxSavepoints),
        "sequential save/release must not hit MaxSavepoints: {:?}",
        pg_res.limits_hit
    );
    assert_eq!(pg_res.declarations.len(), 1_200, "all 1200 tables emitted");
    assert!(
        pg_res
            .declarations
            .iter()
            .all(|d| d.certainty == Certainty::Certain),
        "all tables in committed release cycle must be certain"
    );

    let tsql_sql = concat!(
        "BEGIN TRAN;\n",
        "CREATE TABLE dbo.a (Id int);\n",
        "SAVE TRAN s1;\nSAVE TRAN s2;\nSAVE TRAN s3;\nSAVE TRAN s4;\nSAVE TRAN s5;\n",
        "CREATE TABLE dbo.b (Id int);\n",
        "COMMIT;\n",
        "CREATE TABLE dbo.c (Id int);\n",
    );
    let tsql_res = parse_sql_file(
        "tsql_sp_cap.sql",
        tsql_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            limits: SqlLimits {
                max_savepoints: 4,
                ..SqlLimits::default()
            },
            ..SqlParseOptions::default()
        },
    );
    assert!(
        tsql_res.limits_hit.contains(&LimitHit::MaxSavepoints),
        "expected T-SQL MaxSavepoints, got {:?}",
        tsql_res.limits_hit
    );
    for tbl in ["a", "b"] {
        assert_eq!(
            *decl_cert_by_obj(&tsql_res, tbl),
            Certainty::Uncertain(UncertaintyReason::TruncatedByLimit),
            "T-SQL {tbl} must be TruncatedByLimit"
        );
    }
    assert_eq!(
        *decl_cert_by_obj(&tsql_res, "c"),
        Certainty::Certain,
        "T-SQL c after COMMIT must be certain"
    );
}

#[test]
fn repeated_rollbacks_mark_ranges_once() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;
    use std::fmt::Write;

    let mut pg_sql = String::from("BEGIN;\nSAVEPOINT s;\n");
    for i in 0..1_000 {
        let _ = writeln!(pg_sql, "CREATE TABLE app.t{i} (id int);");
    }
    for _ in 0..2_000 {
        pg_sql.push_str("ROLLBACK TO s;\n");
    }
    pg_sql.push_str("COMMIT;\n");
    let pg_res = parse_pg_default("pg_many_rb.sql", &pg_sql);
    assert_eq!(pg_res.declarations.len(), 1_000, "pg decl count");
    assert!(
        pg_res
            .declarations
            .iter()
            .all(|d| d.certainty == Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)),
        "all rolled-back pg tables must be uncertain"
    );

    let mut tsql_sql = String::from("BEGIN TRAN;\n");
    for i in 0..1_000 {
        let _ = writeln!(tsql_sql, "CREATE TABLE dbo.t{i} (Id int);");
    }
    for _ in 0..2_000 {
        tsql_sql.push_str("ROLLBACK TRAN missing;\n");
    }
    tsql_sql.push_str("COMMIT;\n");
    let tsql_res = parse_tsql_default("tsql_many_rb.sql", &tsql_sql);
    assert_eq!(tsql_res.declarations.len(), 1_000, "tsql decl count");
    assert!(
        tsql_res
            .declarations
            .iter()
            .all(|d| d.certainty == Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)),
        "all rolled-back tsql tables must be uncertain"
    );
}

#[test]
fn pg_tx_chain_and_aborted_savepoint_state() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let c_chain = parse_pg_default(
        "pg_chain.sql",
        "BEGIN;\nCREATE TABLE app.a (id int);\nCOMMIT AND CHAIN;\nCREATE TABLE app.b (id int);\nROLLBACK;\nCREATE TABLE app.c (id int);\n",
    );
    assert_eq!(*decl_cert_by_obj(&c_chain, "a"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&c_chain, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(*decl_cert_by_obj(&c_chain, "c"), Certainty::Certain);

    let r_chain = parse_pg_default(
        "pg_rchain.sql",
        "BEGIN;\nCREATE TABLE app.a (id int);\nROLLBACK AND CHAIN;\nCREATE TABLE app.b (id int);\nCOMMIT;\nCREATE TABLE app.c (id int);\n",
    );
    assert_eq!(
        *decl_cert_by_obj(&r_chain, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(*decl_cert_by_obj(&r_chain, "b"), Certainty::Certain);
    assert_eq!(*decl_cert_by_obj(&r_chain, "c"), Certainty::Certain);

    let no_chain = parse_pg_default(
        "pg_no_chain.sql",
        "BEGIN;\nCREATE TABLE app.a (id int);\nCOMMIT AND NO CHAIN;\nCREATE TABLE app.b (id int);\nBEGIN;\nCREATE TABLE app.c (id int);\nROLLBACK;\n",
    );
    assert_eq!(*decl_cert_by_obj(&no_chain, "a"), Certainty::Certain);
    assert_eq!(*decl_cert_by_obj(&no_chain, "b"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&no_chain, "c"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let aborted = parse_pg_default(
        "pg_aborted.sql",
        "BEGIN;\nCREATE TABLE app.a (id int);\nSAVEPOINT s;\nCREATE TABLE app.b (id int);\nRELEASE SAVEPOINT s;\nROLLBACK TO s;\nCREATE TABLE app.c (id int);\nCOMMIT;\nCREATE TABLE app.d (id int);\n",
    );
    for tbl in ["a", "b", "c"] {
        assert_eq!(
            *decl_cert_by_obj(&aborted, tbl),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "aborted tx table {tbl} must be uncertain"
        );
    }
    assert_eq!(*decl_cert_by_obj(&aborted, "d"), Certainty::Certain);

    let recovered = parse_pg_default(
        "pg_recovered.sql",
        "BEGIN;\nSAVEPOINT o;\nCREATE TABLE app.a (id int);\nSAVEPOINT s;\nCREATE TABLE app.b (id int);\nRELEASE s;\nROLLBACK TO s;\nROLLBACK TO o;\nCREATE TABLE app.c (id int);\nCOMMIT;\n",
    );
    assert_eq!(*decl_cert_by_obj(&recovered, "c"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&recovered, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(
        *decl_cert_by_obj(&recovered, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
}

#[test]
fn tsql_conditional_commit_and_rollback_rules() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let guarded_commit = parse_tsql_default(
        "t_gcommit.sql",
        "BEGIN TRAN\nGO\nCREATE TABLE dbo.a (Id int)\nGO\nIF @@TRANCOUNT > 0 COMMIT TRAN\nGO\nBEGIN TRAN\nGO\nCREATE TABLE dbo.b (Id int)\nGO\nROLLBACK TRAN\nGO",
    );
    assert_eq!(*decl_cert_by_obj(&guarded_commit, "a"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&guarded_commit, "b"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    for (name, cond) in [
        (
            "t_err_eq.sql",
            "IF @@ERROR = 0 COMMIT TRAN ELSE ROLLBACK TRAN",
        ),
        (
            "t_err_ne.sql",
            "IF @@ERROR <> 0 ROLLBACK TRAN ELSE COMMIT TRAN",
        ),
    ] {
        let sql = format!(
            "BEGIN TRAN\nGO\nCREATE TABLE dbo.a (Id int)\nGO\n{cond}\nGO\nBEGIN TRAN\nGO\nCREATE TABLE dbo.b (Id int)\nGO\nCOMMIT TRAN\nGO\nBEGIN TRAN\nGO\nCREATE TABLE dbo.c (Id int)\nGO\nROLLBACK TRAN\nGO"
        );
        let res = parse_tsql_default(name, &sql);
        assert_eq!(*decl_cert_by_obj(&res, "a"), Certainty::Certain, "{name} a");
        assert_eq!(*decl_cert_by_obj(&res, "b"), Certainty::Certain, "{name} b");
        assert_eq!(
            *decl_cert_by_obj(&res, "c"),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "{name} c"
        );
    }

    for (name, cond) in [
        ("t_dry1.sql", "IF @dry = 1 ROLLBACK; ELSE COMMIT;"),
        ("t_dry2.sql", "IF @dry = 0 COMMIT; ELSE ROLLBACK;"),
        ("t_dry3.sql", "IF @dry = 1 ROLLBACK;\nIF @dry = 0 COMMIT;"),
    ] {
        let sql = format!(
            "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\n{cond}\nCREATE TABLE dbo.b (Id int);\n"
        );
        let res = parse_tsql_default(name, &sql);
        assert_eq!(
            *decl_cert_by_obj(&res, "a"),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "{name} a"
        );
        assert_eq!(*decl_cert_by_obj(&res, "b"), Certainty::Certain, "{name} b");
    }

    let catch_ret = parse_tsql_default(
        "t_catch_ret.sql",
        "BEGIN TRAN;\nBEGIN TRY\n  CREATE TABLE dbo.a (Id int);\nEND TRY\nBEGIN CATCH\n  ROLLBACK;\n  RETURN;\nEND CATCH;\nCOMMIT;\nCREATE TABLE dbo.c (Id int);\nBEGIN TRAN;\nCREATE TABLE dbo.d (Id int);\nROLLBACK;\n",
    );
    assert_eq!(*decl_cert_by_obj(&catch_ret, "a"), Certainty::Certain);
    assert_eq!(*decl_cert_by_obj(&catch_ret, "c"), Certainty::Certain);
    assert_eq!(
        *decl_cert_by_obj(&catch_ret, "d"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
}

#[test]
fn tsql_case_sensitive_savepoint_conflicts_and_pg_dash_reconnect() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let c1 = parse_tsql_default(
        "t_case1.sql",
        "BEGIN TRAN;\nSAVE TRAN s1;\nCREATE TABLE dbo.a (Id int);\nSAVE TRAN S1;\nCREATE TABLE dbo.b (Id int);\nROLLBACK TRAN s1;\nCOMMIT;\n",
    );
    for tbl in ["a", "b"] {
        assert_eq!(
            *decl_cert_by_obj(&c1, tbl),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "c1 {tbl}"
        );
    }

    let c2 = parse_tsql_default(
        "t_case2.sql",
        "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nSAVE TRAN s1;\nCREATE TABLE dbo.b (Id int);\nSAVE TRAN S1;\nCREATE TABLE dbo.c (Id int);\nROLLBACK TRAN s1;\nCOMMIT;\n",
    );
    assert_eq!(*decl_cert_by_obj(&c2, "a"), Certainty::Certain);
    for tbl in ["b", "c"] {
        assert_eq!(
            *decl_cert_by_obj(&c2, tbl),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "c2 {tbl}"
        );
    }

    let c3 = parse_tsql_default(
        "t_case3.sql",
        "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nSAVE TRAN S1;\nCREATE TABLE dbo.b (Id int);\nROLLBACK TRAN s1;\nCOMMIT;\n",
    );
    for tbl in ["a", "b"] {
        assert_eq!(
            *decl_cert_by_obj(&c3, tbl),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "c3 {tbl}"
        );
    }

    let dash = parse_pg_default(
        "pg_dash.sql",
        "\\connect initialdb\nBEGIN;\nCREATE TABLE app.a (id int);\n\\c -\nCREATE TABLE app.b (id int);\n",
    );
    assert_eq!(
        *decl_cert_by_obj(&dash, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    let dash_decl = dash
        .declarations
        .iter()
        .find(|d| d.name.as_ref().is_some_and(|n| seg_text(&n.object) == "b"))
        .expect("b decl");
    assert_eq!(dash_decl.certainty, Certainty::Certain);
    let dash_ctx =
        &dash.contexts[dash.statements[dash_decl.statement_idx as usize].context_idx as usize];
    assert_eq!(dash_ctx.database.as_ref().map(seg_text), Some("initialdb"));

    let dash_user = parse_pg_default(
        "pg_dash_user.sql",
        "\\connect initialdb\nBEGIN;\nCREATE TABLE app.a (id int);\n\\connect - joe\nCREATE TABLE app.b (id int);\n",
    );
    assert_eq!(
        *decl_cert_by_obj(&dash_user, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    let user_decl = dash_user
        .declarations
        .iter()
        .find(|d| d.name.as_ref().is_some_and(|n| seg_text(&n.object) == "b"))
        .expect("user decl");
    assert_eq!(user_decl.certainty, Certainty::Certain);
    let user_ctx = &dash_user.contexts
        [dash_user.statements[user_decl.statement_idx as usize].context_idx as usize];
    assert_eq!(user_ctx.database.as_ref().map(seg_text), Some("initialdb"));

    let info_only = parse_pg_default(
        "pg_c_info.sql",
        "BEGIN;\nCREATE TABLE app.a (id int);\n\\c\nCREATE TABLE app.b (id int);\nCOMMIT;\n",
    );
    assert_eq!(*decl_cert_by_obj(&info_only, "a"), Certainty::Certain);
    assert_eq!(*decl_cert_by_obj(&info_only, "b"), Certainty::Certain);
}

#[test]
fn tsql_conditional_tx_end_keeps_outer_tx_open_until_unconditional_end() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    for (name, sql) in [
        (
            "d1.sql",
            "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF @commit = 1 COMMIT TRAN;\nIF @@TRANCOUNT > 0 ROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
        ),
        (
            "d2.sql",
            "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF @commit = 1 COMMIT TRAN;\nROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
        ),
        (
            "d3.sql",
            "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF @commit = 1 COMMIT TRAN;\nIF @commit = 0 ROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
        ),
        (
            "d4.sql",
            "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF @commit = 1 BEGIN COMMIT TRAN; RETURN; END\nROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
        ),
    ] {
        let res = parse_tsql_default(name, sql);
        assert_eq!(
            *decl_cert_by_obj(&res, "a"),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "{name} a must be uncertain"
        );
        assert_eq!(*decl_cert_by_obj(&res, "z"), Certainty::Certain, "{name} z");
    }

    let u4 = parse_tsql_default(
        "u4.sql",
        "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF @err <> 0 ROLLBACK TRAN;\nCREATE TABLE dbo.b (Id int);\nROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
    );
    for tbl in ["a", "b"] {
        assert_eq!(
            *decl_cert_by_obj(&u4, tbl),
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            "u4 {tbl} must be uncertain"
        );
    }
    assert_eq!(*decl_cert_by_obj(&u4, "z"), Certainty::Certain, "u4 z");

    let u3 = parse_tsql_default(
        "u3.sql",
        "BEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nIF OBJECT_ID(N'dbo.a') IS NULL BEGIN ROLLBACK TRAN; END\nELSE COMMIT TRAN;\nCREATE TABLE dbo.z (Id int);\nBEGIN TRAN;\nCREATE TABLE dbo.b (Id int);\nCOMMIT TRAN;\nBEGIN TRAN;\nCREATE TABLE dbo.c (Id int);\nROLLBACK TRAN;\n",
    );
    assert_eq!(
        *decl_cert_by_obj(&u3, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
        "u3 a"
    );
    assert_eq!(*decl_cert_by_obj(&u3, "z"), Certainty::Certain, "u3 z");
    assert_eq!(*decl_cert_by_obj(&u3, "b"), Certainty::Certain, "u3 b");
    assert_eq!(
        *decl_cert_by_obj(&u3, "c"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
        "u3 c"
    );
}

#[test]
fn tsql_error_capture_vars_and_ssdt_redgate_patterns() {
    use elitea_code_parsers::sql_ast::UncertaintyReason;

    let d5 = parse_tsql_default(
        "d5.sql",
        "IF (SELECT OBJECT_ID('tempdb..#tmpErrors')) IS NOT NULL DROP TABLE #tmpErrors\nGO\nCREATE TABLE #tmpErrors (Error int)\nGO\nSET XACT_ABORT ON\nGO\nBEGIN TRANSACTION\nGO\nCREATE TABLE dbo.a (Id int);\nGO\nIF @@ERROR <> 0 AND @@TRANCOUNT > 0\n    BEGIN\n        ROLLBACK;\n    END\nIF @@TRANCOUNT = 0\n    BEGIN\n        INSERT INTO #tmpErrors (Error) VALUES (1);\n        BEGIN TRANSACTION;\n    END\nGO\nCREATE TABLE dbo.b (Id int);\nGO\nIF EXISTS (SELECT * FROM #tmpErrors) ROLLBACK TRANSACTION\nGO\nIF @@TRANCOUNT>0 BEGIN\nPRINT N'ok'\nCOMMIT TRANSACTION\nEND\nELSE PRINT N'failed'\nGO\nDROP TABLE #tmpErrors\nGO\nCREATE TABLE dbo.z (Id int)\nGO\n",
    );
    for tbl in ["a", "b", "z"] {
        assert_eq!(*decl_cert_by_obj(&d5, tbl), Certainty::Certain, "d5 {tbl}");
    }

    let d6 = parse_tsql_default(
        "d6.sql",
        "SET XACT_ABORT ON\nGO\nBEGIN TRANSACTION\nGO\nIF @@ERROR <> 0 SET NOEXEC ON\nGO\nCREATE TABLE dbo.a (Id int)\nGO\nIF @@ERROR <> 0 SET NOEXEC ON\nGO\nCOMMIT TRANSACTION\nGO\nIF @@ERROR <> 0 SET NOEXEC ON\nGO\nDECLARE @Success AS BIT\nSET @Success = 1\nSET NOEXEC OFF\nIF (@Success = 1) PRINT 'ok'\nELSE BEGIN\n\tIF (@@TRANCOUNT > 0) ROLLBACK TRANSACTION\n\tPRINT 'failed'\nEND\nGO\nCREATE TABLE dbo.z (Id int)\nGO\n",
    );
    for tbl in ["a", "z"] {
        assert_eq!(*decl_cert_by_obj(&d6, tbl), Certainty::Certain, "d6 {tbl}");
    }

    let u1 = parse_tsql_default(
        "u1.sql",
        "DECLARE @err int;\nBEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nSELECT @err = @@ERROR;\nIF @err <> 0 BEGIN ROLLBACK TRAN; RETURN; END\nCREATE TABLE dbo.b (Id int);\nCOMMIT TRAN;\nCREATE TABLE dbo.z (Id int);\n",
    );
    for tbl in ["a", "b", "z"] {
        let decl = u1
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_text(&n.object) == tbl))
            .unwrap_or_else(|| panic!("missing {tbl}"));
        assert_eq!(decl.certainty, Certainty::Certain, "u1 {tbl} certainty");
        assert!(
            !decl.placement.conditional,
            "u1 {tbl} must be unconditional"
        );
    }

    let u2 = parse_tsql_default(
        "u2.sql",
        "DECLARE @err int;\nBEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nSELECT @err = @@ERROR;\nIF @err = 0 COMMIT TRAN ELSE ROLLBACK TRAN;\nCREATE TABLE dbo.z (Id int);\n",
    );
    for tbl in ["a", "z"] {
        assert_eq!(*decl_cert_by_obj(&u2, tbl), Certainty::Certain, "u2 {tbl}");
    }

    let overwritten = parse_tsql_default(
        "set_err_overwrite.sql",
        "DECLARE @err int, @other int;\nBEGIN TRAN;\nCREATE TABLE dbo.a (Id int);\nSET @err = @@ERROR;\nSET @err = @other;\nIF @err <> 0 ROLLBACK TRAN;\nCOMMIT TRAN;\n",
    );
    assert_eq!(
        *decl_cert_by_obj(&overwritten, "a"),
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
        "overwritten @err must not remain an error guard"
    );
}

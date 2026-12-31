//! Integration tests covering T-SQL and PostgreSQL DDL edge cases,
//! 1,000-table scaling & byte-cap consistency, AST structural fidelity,
//! and recovery after syntax or depth limits.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, LimitHit, MigrationSection, NameSegment,
    PlaceholderStyle, SkipReason, SqlDeclKind, SqlDialect, SqlFileParseResult, SqlLimits, SqlName,
    SqlParseOptions, TableRelation, UncertaintyReason, parse_sql_file,
};
use std::fmt::Write as _;

fn seg_text(seg: &NameSegment) -> &str {
    match seg {
        NameSegment::Identifier(part) => part.text.as_str(),
        NameSegment::Placeholder(ph) => ph.name.as_deref().unwrap_or(""),
        NameSegment::Mixed { written, .. } => written.as_str(),
    }
}

fn pg_opts() -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(SqlDialect::Postgres),
        ..SqlParseOptions::default()
    }
}

fn tsql_opts() -> SqlParseOptions {
    SqlParseOptions {
        dialect_hint: Some(SqlDialect::TSql),
        ..SqlParseOptions::default()
    }
}

fn auto_opts() -> SqlParseOptions {
    SqlParseOptions::default()
}

fn find_decl<'a>(
    res: &'a SqlFileParseResult,
    kind: SqlDeclKind,
    obj: &str,
) -> &'a elitea_code_parsers::sql_ast::SqlDeclaration {
    res.declarations
        .iter()
        .find(|d| d.kind == kind && d.name.as_ref().is_some_and(|n| seg_text(&n.object) == obj))
        .unwrap_or_else(|| panic!("missing decl {kind:?} {obj}"))
}

fn find_col<'a>(
    res: &'a SqlFileParseResult,
    table: &str,
    col: &str,
) -> &'a elitea_code_parsers::sql_ast::SqlDeclaration {
    res.declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Column
                && d.name.as_ref().is_some_and(|n| {
                    seg_text(&n.object) == table
                        && n.column.as_ref().is_some_and(|c| seg_text(c) == col)
                })
        })
        .unwrap_or_else(|| panic!("missing column {table}.{col}"))
}

fn assert_all_spans_valid(raw: &str, res: &SqlFileParseResult) {
    assert!(
        res.counts.is_consistent(),
        "counts inconsistent: {:?}",
        res.counts
    );
    for stmt in &res.statements {
        let s = usize::try_from(stmt.span.start_byte).expect("start");
        let e = usize::try_from(stmt.span.end_byte).expect("end");
        assert!(raw.get(s..e).is_some(), "bad stmt span {:?}", stmt.span);
    }
    for decl in &res.declarations {
        let s = usize::try_from(decl.span.start_byte).expect("start");
        let e = usize::try_from(decl.span.end_byte).expect("end");
        assert!(raw.get(s..e).is_some(), "bad decl span {:?}", decl.span);
        for col in &decl.columns {
            let cs = usize::try_from(col.span().start_byte).expect("col start");
            let ce = usize::try_from(col.span().end_byte).expect("col end");
            assert!(raw.get(cs..ce).is_some(), "bad col span {:?}", col.span());
            let ns = usize::try_from(col.name.span().start_byte).expect("col name start");
            let ne = usize::try_from(col.name.span().end_byte).expect("col name end");
            assert!(
                raw.get(ns..ne).is_some(),
                "bad col name span {:?}",
                col.name.span()
            );
        }
    }
    for desc in &res.descriptions {
        let s = usize::try_from(desc.span.start_byte).expect("start");
        let e = usize::try_from(desc.span.end_byte).expect("end");
        assert!(raw.get(s..e).is_some(), "bad desc span {:?}", desc.span);
    }
}

fn build_1000_table_schema(pg: bool) -> String {
    let mut sql = String::with_capacity(128 * 1024);
    for i in 0..1000 {
        if pg {
            let _ = writeln!(
                sql,
                "CREATE TABLE s{0}.tbl_{i} (id bigint NOT NULL PRIMARY KEY, tenant_id int NOT NULL, label text, total numeric(12,2));",
                i % 10
            );
        } else {
            let _ = writeln!(
                sql,
                "CREATE TABLE dbo.Tbl_{i} (Id bigint NOT NULL PRIMARY KEY, TenantId int NOT NULL, Label nvarchar(80), Total decimal(12,2));"
            );
        }
    }
    sql
}

fn table_cols(res: &SqlFileParseResult, table: &str) -> Vec<String> {
    let mut out: Vec<String> = res
        .declarations
        .iter()
        .filter(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == table)
        })
        .flat_map(|d| {
            d.columns.iter().map(move |c| {
                let full = res.column_full_name(d, c).expect("column full name");
                seg_text(full.column.as_ref().expect("col segment")).to_owned()
            })
        })
        .collect();
    for d in &res.declarations {
        if d.kind == SqlDeclKind::Column
            && d.op == DeclOp::Create
            && let Some(n) = &d.name
            && seg_text(&n.object) == table
            && let Some(col) = &n.column
        {
            out.push(seg_text(col).to_owned());
        }
    }
    out
}

fn view_own_cols(res: &SqlFileParseResult, view: &str) -> Vec<String> {
    find_decl(res, SqlDeclKind::View, view)
        .own_columns
        .iter()
        .map(|c| seg_text(&c.name).to_owned())
        .collect()
}

fn decl_name_parts(n: &SqlName) -> (Option<&str>, Option<&str>, Option<&str>, &str, Option<&str>) {
    (
        n.server.as_ref().map(seg_text),
        n.database.as_ref().map(seg_text),
        n.schema.as_ref().map(seg_text),
        seg_text(&n.object),
        n.column.as_ref().map(seg_text),
    )
}

#[test]
fn pg_1000_table_schema_fits_default_limits() {
    let sql = build_1000_table_schema(true);
    let res = parse_sql_file("a01.sql", &sql, &pg_opts());
    assert!(res.counts.is_consistent());
    assert_eq!(res.limits_hit, []);
    assert_eq!(res.dropped.statements, 0);
    assert_eq!(res.dropped.declarations, 0);
    assert_eq!(res.counts.seen, 1000);
    assert_eq!(res.counts.read_with_facts, 1000);
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::Table)
            .count(),
        1000
    );
}

#[test]
fn tsql_1000_table_schema_fits_default_limits() {
    let sql = build_1000_table_schema(false);
    let res = parse_sql_file("a02.sql", &sql, &tsql_opts());
    assert!(res.counts.is_consistent());
    assert_eq!(res.limits_hit, []);
    assert_eq!(res.dropped.statements, 0);
    assert_eq!(res.dropped.declarations, 0);
    assert_eq!(res.counts.seen, 1000);
    assert_eq!(res.counts.read_with_facts, 1000);
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::Table)
            .count(),
        1000
    );
}

#[test]
fn small_max_result_bytes_truncates_with_consistent_counts() {
    let pg_sql = build_1000_table_schema(true);
    let tsql_sql = build_1000_table_schema(false);
    let cap_opts = |dialect| SqlParseOptions {
        dialect_hint: Some(dialect),
        limits: SqlLimits {
            max_result_bytes: 32 * 1024,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    for (name, sql, dialect) in [
        ("a03_pg.sql", &pg_sql, SqlDialect::Postgres),
        ("a03_tsql.sql", &tsql_sql, SqlDialect::TSql),
    ] {
        let res = parse_sql_file(name, sql, &cap_opts(dialect));
        assert!(res.counts.is_consistent(), "{name}: {:?}", res.counts);
        assert!(res.limits_hit.contains(&LimitHit::MaxResultBytes));
        assert!(
            res.dropped.statements > 0,
            "{name}: expected dropped statements"
        );
        assert!(
            res.counts.not_read > 0,
            "{name}: dropped work must count in not_read"
        );
    }
}

#[test]
fn tsql_alter_column_extracts_column_name_not_definition() {
    let sql = "\
ALTER TABLE dbo.Acct ALTER COLUMN [Full Name] nvarchar(120) NOT NULL;
ALTER TABLE dbo.Acct ALTER COLUMN Balance decimal(18,4) NULL;
ALTER TABLE dbo.Acct ALTER COLUMN Secret ADD MASKED WITH (FUNCTION = 'default()');
";
    let res = parse_sql_file("a04.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);

    let full_name = find_col(&res, "Acct", "Full Name");
    assert_eq!(full_name.op, DeclOp::Alter);
    assert_eq!(full_name.data_type.as_deref(), Some("nvarchar(120)"));
    assert_eq!(full_name.nullable, Some(false));

    let balance = find_col(&res, "Acct", "Balance");
    assert_eq!(balance.data_type.as_deref(), Some("decimal(18,4)"));
    assert_eq!(balance.nullable, Some(true));

    let secret = find_col(&res, "Acct", "Secret");
    assert_eq!(secret.op, DeclOp::Alter);
}

#[test]
fn pg_alter_column_drop_not_null_and_drop_identity_emit_alter() {
    let sql = "\
ALTER TABLE users ALTER COLUMN email DROP NOT NULL;
ALTER TABLE users ALTER COLUMN ext_id DROP IDENTITY IF EXISTS;
ALTER TABLE users ALTER COLUMN status SET NOT NULL;
ALTER TABLE users ALTER COLUMN retries SET DEFAULT 0;
ALTER TABLE users ALTER COLUMN notes DROP DEFAULT;
";
    let res = parse_sql_file("a05.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);
    assert_eq!(res.counts.known_unsupported, 0);

    let email = find_col(&res, "users", "email");
    assert_eq!(email.op, DeclOp::Alter);
    assert_eq!(email.nullable, Some(true));

    let ext_id = find_col(&res, "users", "ext_id");
    assert_eq!(ext_id.op, DeclOp::Alter);

    let status = find_col(&res, "users", "status");
    assert_eq!(status.op, DeclOp::Alter);
    assert_eq!(status.nullable, Some(false));

    let retries = find_col(&res, "users", "retries");
    assert!(retries.has_default);

    let notes = find_col(&res, "users", "notes");
    assert!(!notes.has_default);
}

#[test]
fn pg_alter_column_type_ignores_using_and_default_casts() {
    let sql = "\
ALTER TABLE events ALTER COLUMN payload TYPE jsonb USING payload::text::jsonb;
ALTER TABLE events ALTER COLUMN score TYPE numeric(10,2) USING COALESCE(score::int, 0)::numeric(10,2);
ALTER TABLE events ALTER COLUMN kind SET DEFAULT 'v1'::varchar(16);
";
    let res = parse_sql_file("a06.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);

    assert_eq!(
        find_col(&res, "events", "payload").data_type.as_deref(),
        Some("jsonb")
    );
    assert_eq!(
        find_col(&res, "events", "score").data_type.as_deref(),
        Some("numeric(10,2)")
    );
    let kind = find_col(&res, "events", "kind");
    assert_eq!(kind.data_type, None);
    assert!(kind.has_default);
}

#[test]
fn tsql_module_batches_with_errors_never_split_at_inner_semicolons() {
    let sql = "\
CREATE PROCEDURE dbo.BadProc AS BEGIN SELECT 1; CREATE BROKEN SYNTAX ON dbo.G(Shape); DROP TABLE dbo.Victim1; END
GO
CREATE OR ALTER FUNCTION dbo.BadFn() RETURNS int AS BEGIN RETURN 1; CREATE BROKEN SYNTAX ON dbo.G(Shape); CREATE TABLE dbo.Victim2 (Id int); END
GO
CREATE TRIGGER dbo.BadTrg ON dbo.T AFTER INSERT AS BEGIN SELECT 1; CREATE BROKEN SYNTAX ON dbo.G(Shape); CREATE TABLE dbo.Victim3 (Id int); END
GO
CREATE TABLE dbo.Survived (Id int)
GO
";
    let res = parse_sql_file("a07.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);
    assert_eq!(res.counts.not_read, 3);
    assert!(res.declarations.iter().all(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| !seg_text(&n.object).starts_with("Victim"))
    }));
    let _ = find_decl(&res, SqlDeclKind::Table, "Survived");
}

#[test]
fn tsql_four_part_server_on_synonym_and_extended_property() {
    let sql = "\
CREATE SYNONYM dbo.RemoteCust FOR [LINKED_ERP].[SalesDB].[crm].[Customers];
GO
EXEC [ArchiveDb].sys.sp_addextendedproperty
    N'MS_Description', N'Archived ledger amount',
    N'SCHEMA', N'fin', N'TABLE', N'Ledger', N'COLUMN', N'Amt';
GO
";
    let res = parse_sql_file("a08.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);

    let syn = find_decl(&res, SqlDeclKind::Synonym, "RemoteCust");
    let target = syn.target_name.as_ref().expect("synonym target");
    assert_eq!(
        decl_name_parts(target),
        (
            Some("LINKED_ERP"),
            Some("SalesDB"),
            Some("crm"),
            "Customers",
            None
        )
    );
    let desc = res.descriptions.first().expect("description");
    let DescriptionTarget::Column { table, column } = &desc.target else {
        panic!("expected column description");
    };
    assert_eq!(
        decl_name_parts(table),
        (None, Some("ArchiveDb"), Some("fin"), "Ledger", None)
    );
    assert_eq!(seg_text(column), "Amt");
}

#[test]
fn pg_set_config_and_unreadable_search_path_invalidate_certainty() {
    let sql = "\
SELECT set_config('search_path', 'tenant_a, public', false);
CREATE TABLE ta (id int);
BEGIN;
SELECT pg_catalog.set_config('search_path', 'tenant_b', true);
CREATE TABLE tb (id int);
COMMIT;
CREATE TABLE tb_after (id int);
SET search_path TO ${bad_var};
CREATE TABLE tc (id int);
SET search_path TO good_after;
SELECT set_config('search_path', :dyn_var, false);
CREATE TABLE td (id int);
RESET search_path;
CREATE TABLE te (id int);
";
    let res = parse_sql_file("a09.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);

    let ctx_of = |tbl: &str| {
        let d = find_decl(&res, SqlDeclKind::Table, tbl);
        let idx = usize::try_from(d.statement_idx).expect("idx");
        res.context(res.statements[idx].context_idx).expect("ctx")
    };
    assert_eq!(
        ctx_of("ta")
            .search_path
            .iter()
            .map(seg_text)
            .collect::<Vec<_>>(),
        vec!["tenant_a", "public"]
    );
    assert_eq!(
        ctx_of("tb")
            .search_path
            .iter()
            .map(seg_text)
            .collect::<Vec<_>>(),
        vec!["tenant_b"]
    );
    assert_eq!(
        ctx_of("tb_after")
            .search_path
            .iter()
            .map(seg_text)
            .collect::<Vec<_>>(),
        vec!["tenant_a", "public"]
    );
    assert!(matches!(ctx_of("tc").certainty, Certainty::Uncertain(_)));
    assert!(matches!(ctx_of("td").certainty, Certainty::Uncertain(_)));
    assert_eq!(ctx_of("te").certainty, Certainty::Certain);
    assert_eq!(ctx_of("te").search_path, []);
}

#[test]
fn tsql_unreadable_use_invalidates_prior_certain_database() {
    let sql = "\
USE ProdDb
GO
CREATE TABLE dbo.T0 (Id int)
GO
USE ${EnvDb}
GO
CREATE TABLE dbo.T1 (Id int)
GO
USE [$(CmdDb)]
GO
CREATE TABLE dbo.T2 (Id int)
GO
";
    let res = parse_sql_file("a10.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);
    let ctx_of = |tbl: &str| {
        let d = find_decl(&res, SqlDeclKind::Table, tbl);
        let idx = usize::try_from(d.statement_idx).expect("idx");
        res.context(res.statements[idx].context_idx).expect("ctx")
    };
    assert_eq!(ctx_of("T0").database.as_ref().map(seg_text), Some("ProdDb"));
    assert_eq!(ctx_of("T0").certainty, Certainty::Certain);
    assert!(matches!(ctx_of("T1").certainty, Certainty::Uncertain(_)));
    assert!(ctx_of("T1").database.is_none());
    assert_eq!(ctx_of("T2").database.as_ref().map(seg_text), Some("CmdDb"));
    assert!(matches!(ctx_of("T2").certainty, Certainty::Uncertain(_)));
}

#[test]
fn psql_inline_exec_terminators_separate_next_statements() {
    let sql = "\
SELECT 1 \\g
CREATE TABLE t_g (id int);
SELECT 2 \\gset row_
CREATE TABLE t_gset (id int);
SELECT 3 \\gexec
CREATE TABLE t_gexec (id int);
SELECT 4 \\gx
CREATE TABLE t_gx (id int);
SELECT 5 \\gdesc
CREATE TABLE t_gdesc (id int);
SELECT 6 \\crosstabview
CREATE TABLE t_xtab (id int);
SELECT 7 \\watch 2
CREATE TABLE t_watch (id int);
";
    let res = parse_sql_file("a11.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);
    for t in [
        "t_g", "t_gset", "t_gexec", "t_gx", "t_gdesc", "t_xtab", "t_watch",
    ] {
        let _ = find_decl(&res, SqlDeclKind::Table, t);
    }
}

#[test]
fn plain_create_synonym_go_recognizes_tsql_never_oracle() {
    let sql = "\
CREATE SYNONYM dbo.Cust FOR Corp.dbo.Customer
GO
CREATE SYNONYM dbo.Ord FOR Corp.dbo.Orders
GO
";
    let res = parse_sql_file("a12.sql", sql, &auto_opts());
    assert_all_spans_valid(sql, &res);
    assert_eq!(res.recognition.dialect, SqlDialect::TSql);
    assert_eq!(res.counts.read_with_facts, 2);
    let _ = find_decl(&res, SqlDeclKind::Synonym, "Cust");
    let _ = find_decl(&res, SqlDeclKind::Synonym, "Ord");
}

#[test]
fn constraint_drops_and_tsql_inline_constraints_and_index() {
    let tsql = "\
ALTER TABLE dbo.Ord DROP CONSTRAINT [PK_Ord], [FK_Ord];
CREATE TABLE dbo.Cfg (
    Id int NOT NULL CONSTRAINT PK_Cfg PRIMARY KEY,
    Code nvarchar(20) NOT NULL INDEX IX_Code NONCLUSTERED,
    Val int CONSTRAINT CK_Val CHECK (Val >= 0)
);
";
    let res_t = parse_sql_file("a13_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    assert_eq!(
        find_decl(&res_t, SqlDeclKind::Constraint, "PK_Ord").op,
        DeclOp::Drop
    );
    assert_eq!(
        find_decl(&res_t, SqlDeclKind::Constraint, "FK_Ord").op,
        DeclOp::Drop
    );
    let ix = find_decl(&res_t, SqlDeclKind::Index, "IX_Code");
    assert_eq!(
        ix.target_name.as_ref().map(|n| seg_text(&n.object)),
        Some("Cfg")
    );
    let _ = find_decl(&res_t, SqlDeclKind::PrimaryKey, "PK_Cfg");
    let _ = find_decl(&res_t, SqlDeclKind::CheckConstraint, "CK_Val");

    let pg = "ALTER TABLE public.ord DROP CONSTRAINT IF EXISTS ord_fk;";
    let res_p = parse_sql_file("a13_p.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    let dc = find_decl(&res_p, SqlDeclKind::Constraint, "ord_fk");
    assert_eq!(dc.op, DeclOp::Drop);
    assert!(dc.placement.if_exists_clause);
}

#[test]
fn tsql_sp_rename_variants_and_span_integrity() {
    let sql = "\
EXEC sp_rename @objname = N'dbo.TblA', @newname = N'TblB', @objtype = N'OBJECT';
EXEC ProdDb.dbo.sp_rename 'sales.TblB.OldCol', 'NewCol', 'COLUMN';
EXEC sp_rename N'sales.TblB.IX_Old', N'IX_New', N'INDEX';
EXEC sp_rename @objname = N'OldDb', @newname = N'NewDb', @objtype = N'DATABASE';
";
    let res = parse_sql_file("a14.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);

    let r1 = find_decl(&res, SqlDeclKind::Table, "TblA");
    assert_eq!(r1.op, DeclOp::Rename);
    assert_eq!(
        r1.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );
    assert_eq!(
        decl_name_parts(r1.target_name.as_ref().expect("target")),
        (None, None, Some("dbo"), "TblB", None)
    );

    let r2 = find_decl(&res, SqlDeclKind::Column, "TblB");
    assert_eq!(r2.op, DeclOp::Rename);
    assert_eq!(r2.certainty, Certainty::Certain);
    assert_eq!(
        decl_name_parts(r2.name.as_ref().expect("name")),
        (None, Some("ProdDb"), Some("sales"), "TblB", Some("OldCol"))
    );
    assert_eq!(
        decl_name_parts(r2.target_name.as_ref().expect("target")),
        (None, Some("ProdDb"), Some("sales"), "TblB", Some("NewCol"))
    );

    let r3 = find_decl(&res, SqlDeclKind::Index, "IX_Old");
    assert_eq!(r3.certainty, Certainty::Certain);
    assert_eq!(
        r3.target_name.as_ref().map(|n| seg_text(&n.object)),
        Some("IX_New")
    );
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.op == DeclOp::Rename)
            .count(),
        3
    );
}

#[test]
fn tsql_create_type_as_table() {
    let sql = "\
CREATE TYPE billing.LineItemList AS TABLE (
    LineId int NOT NULL PRIMARY KEY,
    Sku nvarchar(40) NOT NULL,
    UNIQUE (Sku)
);
";
    let res = parse_sql_file("a15.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);
    let ty = find_decl(&res, SqlDeclKind::Type, "LineItemList");
    assert_eq!(
        decl_name_parts(ty.name.as_ref().expect("name")),
        (None, None, Some("billing"), "LineItemList", None)
    );
    assert_eq!(table_cols(&res, "LineItemList"), vec!["LineId", "Sku"]);
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::PrimaryKey)
            .count(),
        1
    );
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::UniqueKey)
            .count(),
        1
    );
}

#[test]
fn pg_create_as_foreign_table_partition_and_of_type_constraints() {
    let sql = "\
CREATE TABLE snap_orders (order_id, total) AS SELECT id, amount FROM orders;
CREATE FOREIGN TABLE ext_items (id bigint NOT NULL, label text) SERVER pg_fdw;
CREATE TABLE p_2025 PARTITION OF events (CONSTRAINT p25_pk PRIMARY KEY (id), CHECK (id > 0)) FOR VALUES IN (2025);
CREATE TABLE typed_t OF rec_type (CONSTRAINT tt_pk PRIMARY KEY (k), UNIQUE (v));
";
    let res = parse_sql_file("a16.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);

    assert_eq!(table_cols(&res, "snap_orders"), vec!["order_id", "total"]);
    assert_eq!(table_cols(&res, "ext_items"), vec!["id", "label"]);
    let part = find_decl(&res, SqlDeclKind::Table, "p_2025");
    assert!(matches!(
        part.table_relation,
        Some(TableRelation::PartitionOf(_))
    ));
    let _ = find_decl(&res, SqlDeclKind::PrimaryKey, "p25_pk");
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::CheckConstraint)
            .count(),
        1
    );
    let _ = find_decl(&res, SqlDeclKind::PrimaryKey, "tt_pk");
    assert_eq!(
        res.declarations
            .iter()
            .filter(|d| d.kind == SqlDeclKind::UniqueKey)
            .count(),
        1
    );
}

#[test]
fn pg_detach_partition_identity_add_value_and_function_rename() {
    let sql = "\
ALTER TABLE events DETACH PARTITION p_old;
ALTER TABLE users ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY;
ALTER TYPE mood ADD VALUE IF NOT EXISTS 'calm';
ALTER FUNCTION public.calc(int) RENAME TO compute;
";
    let res = parse_sql_file("a17.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);
    assert_eq!(res.counts.known_unsupported, 2);

    let id_col = find_col(&res, "users", "id");
    assert_eq!(id_col.op, DeclOp::Alter);

    assert!(
        !res.declarations.iter().any(|d| d.kind == SqlDeclKind::Type),
        "bare ALTER TYPE ADD VALUE without member/rename detail must fail closed as KnownUnsupported"
    );

    let calc = find_decl(&res, SqlDeclKind::Function, "calc");
    assert_eq!(calc.op, DeclOp::Rename);
    assert_eq!(
        calc.target_name.as_ref().map(|n| seg_text(&n.object)),
        Some("compute")
    );
}

#[test]
fn select_into_permanent_vs_temp_in_tsql_and_pg() {
    let tsql = "\
SELECT Id INTO dbo.Arch FROM dbo.Src;
SELECT Id INTO #LocalTmp FROM dbo.Src;
";
    let res_t = parse_sql_file("a18_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    let _ = find_decl(&res_t, SqlDeclKind::Table, "Arch");
    let _ = find_decl(&res_t, SqlDeclKind::TempTable, "#LocalTmp");
    assert_eq!(res_t.declarations.len(), 2);

    let pg = "\
SELECT id INTO analytics.snap FROM orders;
SELECT id INTO TEMP TABLE temp_snap FROM orders;
";
    let res_p = parse_sql_file("a18_p.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    let _ = find_decl(&res_p, SqlDeclKind::Table, "snap");
    let _ = find_decl(&res_p, SqlDeclKind::TempTable, "temp_snap");
}

#[test]
fn view_explicit_column_lists_in_tsql_and_pg() {
    let tsql = "\
CREATE VIEW dbo.vSales (SaleId, Region) AS SELECT 1, 'US';
GO
CREATE OR ALTER VIEW dbo.vSales2 (Id) AS SELECT 1;
";
    let res_t = parse_sql_file("a19_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    assert_eq!(view_own_cols(&res_t, "vSales"), vec!["SaleId", "Region"]);
    assert_eq!(view_own_cols(&res_t, "vSales2"), vec!["Id"]);

    let pg = "CREATE OR REPLACE VIEW app.v_summary (cid, total) AS SELECT 1, 2;";
    let res_p = parse_sql_file("a19_p.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    let v = find_decl(&res_p, SqlDeclKind::View, "v_summary");
    assert_eq!(v.op, DeclOp::CreateOrReplace);
    assert_eq!(view_own_cols(&res_p, "v_summary"), vec!["cid", "total"]);
}

#[test]
fn pg_create_schema_nested_elts_and_authorization() {
    let sql = "\
CREATE SCHEMA AUTHORIZATION svc_acct;
CREATE SCHEMA billing AUTHORIZATION svc_acct
  CREATE TABLE inv (id int PRIMARY KEY)
  CREATE VIEW v_inv AS SELECT id FROM inv
  CREATE INDEX ix_inv ON inv (id);
";
    let res = parse_sql_file("a20.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);

    let _ = find_decl(&res, SqlDeclKind::Schema, "svc_acct");
    let _ = find_decl(&res, SqlDeclKind::Schema, "billing");
    for (kind, obj) in [
        (SqlDeclKind::Table, "inv"),
        (SqlDeclKind::View, "v_inv"),
        (SqlDeclKind::Index, "ix_inv"),
    ] {
        let d = find_decl(&res, kind, obj);
        let idx = usize::try_from(d.statement_idx).expect("idx");
        let ctx = res.context(res.statements[idx].context_idx).expect("ctx");
        assert_eq!(ctx.schema.as_ref().map(seg_text), Some("billing"));
    }
}

#[test]
fn pg_expression_index_marks_uncertain_unsupported_construct() {
    let sql = "\
CREATE INDEX ix_pure_expr ON docs ((payload->>'k'));
CREATE INDEX ix_mixed ON docs (tenant_id, lower(email), status);
CREATE INDEX ix_plain ON docs (tenant_id);
";
    let res = parse_sql_file("a21.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);

    let pure_expr = find_decl(&res, SqlDeclKind::Index, "ix_pure_expr");
    assert_eq!(pure_expr.own_columns, []);
    assert_eq!(
        pure_expr.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let mixed = find_decl(&res, SqlDeclKind::Index, "ix_mixed");
    assert_eq!(
        mixed
            .own_columns
            .iter()
            .map(|c| seg_text(&c.name))
            .collect::<Vec<_>>(),
        vec!["tenant_id", "status"]
    );
    assert_eq!(
        mixed.certainty,
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    );

    let plain = find_decl(&res, SqlDeclKind::Index, "ix_plain");
    assert_eq!(plain.certainty, Certainty::Certain);
}

#[test]
fn tsql_bracketed_placeholders_mixed_vs_pure() {
    let sql = "\
USE [$(DatabaseName)];
GO
CREATE TABLE dbo.[Ledger_${env}] (Id int NOT NULL);
GO
";
    let res = parse_sql_file("a22.sql", sql, &tsql_opts());
    assert_all_spans_valid(sql, &res);

    let tbl = find_decl(&res, SqlDeclKind::Table, "Ledger_${env}");
    let obj = &tbl.name.as_ref().expect("name").object;
    assert!(matches!(obj, NameSegment::Mixed { written, .. } if written == "Ledger_${env}"));
    assert!(matches!(tbl.certainty, Certainty::Uncertain(_)));

    let idx = usize::try_from(tbl.statement_idx).expect("idx");
    let ctx = res.context(res.statements[idx].context_idx).expect("ctx");
    assert!(matches!(
        ctx.database.as_ref(),
        Some(NameSegment::Placeholder(p))
            if p.style == PlaceholderStyle::SqlCmd && p.name.as_deref() == Some("DatabaseName")
    ));
}

#[test]
fn tsql_double_colon_grant_scope_never_recognizes_postgres() {
    let sql = "\
GRANT EXECUTE ON SCHEMA::sales TO app_user;
GRANT SELECT ON SCHEMA::hr TO report_role;
";
    let res = parse_sql_file("a23.sql", sql, &auto_opts());
    assert_all_spans_valid(sql, &res);
    assert_ne!(res.recognition.dialect, SqlDialect::Postgres);
    assert!(matches!(
        res.recognition.dialect,
        SqlDialect::TSql | SqlDialect::General
    ));
}

#[test]
fn pg_signals_avoid_db2_and_recognize_postgres() {
    let lang_sql = "CREATE FUNCTION f_one() RETURNS int LANGUAGE sql AS 'SELECT 1;';";
    let r_lang = parse_sql_file("a24_lang.sql", lang_sql, &auto_opts());
    assert_ne!(r_lang.recognition.dialect, SqlDialect::Db2);

    for (name, sql) in [
        ("copy.sql", "COPY t1 (a) FROM stdin;\n1\n\\.\n"),
        (
            "only.sql",
            "ALTER TABLE ONLY public.items DROP COLUMN legacy;",
        ),
        ("idx.sql", "CREATE UNIQUE INDEX ON items (email);"),
        ("big.sql", "CREATE TABLE seq_t (id bigserial PRIMARY KEY);"),
        (
            "small.sql",
            "CREATE TABLE seq_s (id smallserial PRIMARY KEY);",
        ),
    ] {
        let r = parse_sql_file(name, sql, &auto_opts());
        assert_all_spans_valid(sql, &r);
        assert_eq!(
            r.recognition.dialect,
            SqlDialect::Postgres,
            "failed on {name}"
        );
    }
}

#[test]
fn unclosed_block_comment_preserves_prefix_and_records_unterminated() {
    let pg = "CREATE TABLE a (id int);\n/* unclosed comment\nCREATE TABLE b (id int);";
    let res_p = parse_sql_file("a25_pg.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    let _ = find_decl(&res_p, SqlDeclKind::Table, "a");
    assert_eq!(res_p.counts.not_read, 1);
    assert!(
        res_p
            .skipped
            .iter()
            .any(|s| s.reason == SkipReason::UnterminatedStringOrComment)
    );

    let tsql = "CREATE TABLE dbo.First (Id int);\n/* unclosed comment";
    let res_t = parse_sql_file("a25_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    let _ = find_decl(&res_t, SqlDeclKind::Table, "First");
    assert_eq!(res_t.counts.not_read, 1);
    assert!(
        res_t
            .skipped
            .iter()
            .any(|s| s.reason == SkipReason::UnterminatedStringOrComment)
    );
}

#[test]
fn tsql_depth_limit_exceeded_splits_on_semicolon_to_rescue_following() {
    let open = "(".repeat(1000);
    let close = ")".repeat(1000);
    let sql = format!("SELECT {open}1{close};\nCREATE TABLE dbo.Rescued (Id int);\n");
    let res = parse_sql_file("a26.sql", &sql, &tsql_opts());
    assert_all_spans_valid(&sql, &res);
    assert_eq!(res.counts.not_read, 1);
    assert!(
        res.skipped
            .iter()
            .any(|s| s.reason == SkipReason::DepthLimitExceeded)
    );
    let _ = find_decl(&res, SqlDeclKind::Table, "Rescued");
}

#[test]
fn pg_continued_string_literal_merges_text_and_validates_span() {
    let sql = "COMMENT ON TABLE app.orders IS 'Order header '\n  'updated daily';";
    let res = parse_sql_file("a27.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);
    let desc = res.descriptions.first().expect("desc");
    assert_eq!(desc.text, "Order header updated daily");
}

#[test]
fn pg_drop_index_concurrently_handles_multiple_targets() {
    let sql = "DROP INDEX CONCURRENTLY IF EXISTS app.idx_one, idx_two;";
    let res = parse_sql_file("a28.sql", sql, &pg_opts());
    assert_all_spans_valid(sql, &res);
    let i1 = find_decl(&res, SqlDeclKind::Index, "idx_one");
    let i2 = find_decl(&res, SqlDeclKind::Index, "idx_two");
    assert_eq!(i1.op, DeclOp::Drop);
    assert!(i1.placement.if_exists_clause);
    assert_eq!(
        decl_name_parts(i1.name.as_ref().expect("name")).2,
        Some("app")
    );
    assert_eq!(i2.op, DeclOp::Drop);
    assert!(i2.placement.if_exists_clause);
}

#[test]
fn plus_migrate_up_down_markers_in_pg_and_tsql() {
    let pg = "\
-- +migrate Up
-- +migrate StatementBegin
CREATE FUNCTION f_up() RETURNS int AS $$ BEGIN RETURN 1; END $$ LANGUAGE plpgsql;
-- +migrate StatementEnd
-- +migrate Down
DROP FUNCTION f_up();
";
    let res_p = parse_sql_file("a29_pg.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    let f = find_decl(&res_p, SqlDeclKind::Function, "f_up");
    assert_eq!(f.migration_section, MigrationSection::Up);
    let f_drop = res_p
        .declarations
        .iter()
        .find(|d| d.op == DeclOp::Drop && d.kind == SqlDeclKind::Function)
        .expect("drop func");
    assert_eq!(f_drop.migration_section, MigrationSection::Down);

    let tsql =
        "-- +migrate Up\nCREATE TABLE dbo.T (Id int);\n-- +migrate Down\nDROP TABLE dbo.T;\n";
    let res_t = parse_sql_file("a29_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    assert_eq!(
        find_decl(&res_t, SqlDeclKind::Table, "T").migration_section,
        MigrationSection::Up
    );
    assert_eq!(
        res_t
            .declarations
            .iter()
            .find(|d| d.op == DeclOp::Drop)
            .expect("drop table")
            .migration_section,
        MigrationSection::Down
    );
}

#[test]
fn pg_e_strings_utf8_and_tsql_three_part_unicode_spans() {
    let pg = "COMMENT ON TABLE app.cafe IS E'héllo\\n\\tworld';\r\nCOMMENT ON TABLE app.bar IS 'café '\r\n'bar';\r\n";
    let res_p = parse_sql_file("a30_pg.sql", pg, &pg_opts());
    assert_all_spans_valid(pg, &res_p);
    assert_eq!(res_p.descriptions[0].text, "héllo\n\tworld");
    assert_eq!(res_p.descriptions[1].text, "café bar");

    let tsql = "CREATE TABLE [Prod DB]..[Größe] (Id int);\r\n";
    let res_t = parse_sql_file("a30_t.sql", tsql, &tsql_opts());
    assert_all_spans_valid(tsql, &res_t);
    let tbl = find_decl(&res_t, SqlDeclKind::Table, "Größe");
    assert_eq!(
        decl_name_parts(tbl.name.as_ref().expect("name")),
        (None, Some("Prod DB"), None, "Größe", None)
    );
}

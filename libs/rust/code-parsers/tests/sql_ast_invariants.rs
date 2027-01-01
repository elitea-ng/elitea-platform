//! Structural AST-walk, bare-alter, context, and outcome-consistency invariants across
//! T-SQL, PostgreSQL, and auto-detected SQL fixtures.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, DynamicSqlForm, NameSegment, SqlDeclKind, SqlDialect,
    SqlFileParseResult, SqlName, SqlParseOptions, SqlSpan, StatementOutcome, TableRelation,
    parse_sql_file,
};
use std::collections::HashSet;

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

fn check_span(raw: &str, tag: &str, span: SqlSpan) {
    let s = usize::try_from(span.start_byte).expect("start_byte fits usize");
    let e = usize::try_from(span.end_byte).expect("end_byte fits usize");
    assert!(s <= e, "{tag}: inverted span {span:?}");
    assert!(
        raw.get(s..e).is_some(),
        "{tag}: span out of bounds or mid-codepoint {span:?}"
    );
    assert!(span.start_line >= 1, "{tag}: start_line < 1 in {span:?}");
    assert!(
        span.end_line >= span.start_line,
        "{tag}: end_line < start_line in {span:?}"
    );
}

fn check_seg(raw: &str, tag: &str, seg: &NameSegment) {
    match seg {
        NameSegment::Identifier(p) => check_span(raw, tag, p.span),
        NameSegment::Placeholder(p) => check_span(raw, tag, p.span),
        NameSegment::Mixed {
            span, placeholders, ..
        } => {
            check_span(raw, tag, *span);
            for ph in placeholders {
                check_span(raw, tag, ph.span);
            }
        }
    }
}

fn check_sql_name(raw: &str, tag: &str, name: &SqlName) {
    check_span(raw, tag, name.span);
    if let Some(s) = &name.server {
        check_seg(raw, tag, s);
    }
    if let Some(d) = &name.database {
        check_seg(raw, tag, d);
    }
    if let Some(sc) = &name.schema {
        check_seg(raw, tag, sc);
    }
    if let Some(p) = &name.package {
        check_seg(raw, tag, p);
    }
    check_seg(raw, tag, &name.object);
    if let Some(c) = &name.column {
        check_seg(raw, tag, c);
    }
    if let Some(l) = &name.db_link {
        check_seg(raw, tag, l);
    }
}

fn check_decl_invariants(
    case_id: &str,
    raw: &str,
    res: &SqlFileParseResult,
    d: &elitea_code_parsers::sql_ast::SqlDeclaration,
    parent_ids_with_children: &HashSet<u32>,
) {
    check_span(raw, case_id, d.span);
    check_span(raw, case_id, d.statement_span);
    if let Some(n) = &d.name {
        check_sql_name(raw, case_id, n);
    }
    for col in &d.columns {
        check_span(raw, case_id, col.span());
        check_seg(raw, case_id, &col.name);
        if d.name.is_some() {
            let full = res
                .column_full_name(d, col)
                .unwrap_or_else(|| panic!("{case_id}: missing inline column_full_name"));
            check_sql_name(raw, case_id, &full);
        }
    }
    if let Some(tn) = &d.target_name {
        check_sql_name(raw, case_id, tn);
    }
    for c in &d.own_columns {
        check_span(raw, case_id, c.span);
        check_seg(raw, case_id, &c.name);
    }
    for c in &d.target_columns {
        check_span(raw, case_id, c.span);
        check_seg(raw, case_id, &c.name);
    }
    for p in &d.params {
        check_span(raw, case_id, p.span);
        if let Some(n) = &p.name {
            check_span(raw, case_id, n.span);
        }
    }
    if let Some(tr) = &d.table_relation {
        match tr {
            TableRelation::PartitionOf(n) => check_sql_name(raw, case_id, n),
            TableRelation::InheritsFrom(v) => {
                for n in v {
                    check_sql_name(raw, case_id, n);
                }
            }
        }
    }
    if let Some(ta) = &d.trigger_action {
        check_sql_name(raw, case_id, &ta.target_table);
        if let Some(ex) = &ta.executes {
            check_sql_name(raw, case_id, ex);
        }
    }

    // Zero bare Alter declarations for non-column / non-sequence objects:
    // an Alter must link child decls, target_name (e.g. SET SCHEMA / SWITCH),
    // or table_relation (e.g. PARTOF / INHERITS).
    if d.op == DeclOp::Alter
        && !matches!(
            d.kind,
            SqlDeclKind::Column
                | SqlDeclKind::Sequence
                | SqlDeclKind::View
                | SqlDeclKind::Procedure
                | SqlDeclKind::Function
                | SqlDeclKind::Trigger
        )
    {
        let has_detail = parent_ids_with_children.contains(&d.id)
            || d.target_name.is_some()
            || d.table_relation.is_some();
        assert!(
            has_detail,
            "{case_id}: bare Alter declaration without children/target/relation: {d:?}"
        );
    }
}

fn assert_ast_invariants(case_id: &str, raw: &str, opts: &SqlParseOptions) -> SqlFileParseResult {
    let res = parse_sql_file(&format!("{case_id}.sql"), raw, opts);
    assert!(
        res.counts.is_consistent(),
        "{case_id}: counts inconsistent: {:?}",
        res.counts
    );

    let parent_ids_with_children: HashSet<u32> = res
        .declarations
        .iter()
        .filter_map(|d| d.parent_id)
        .collect();

    for st in &res.statements {
        check_span(raw, case_id, st.span);
        let decl_n = res
            .declarations
            .iter()
            .filter(|d| d.statement_idx == st.statement_idx)
            .count();
        let desc_n = res
            .descriptions
            .iter()
            .filter(|d| d.statement_idx == st.statement_idx)
            .count();
        let fact_n = decl_n + desc_n;
        match st.outcome {
            StatementOutcome::ReadWithFacts => assert!(
                fact_n >= 1,
                "{case_id}: stmt {} marked ReadWithFacts with 0 graph facts",
                st.statement_idx
            ),
            StatementOutcome::ReadNoGraphFacts
            | StatementOutcome::KnownUnsupported
            | StatementOutcome::NotRead => assert_eq!(
                fact_n, 0,
                "{case_id}: stmt {} marked {:?} still emitted {fact_n} graph facts",
                st.statement_idx, st.outcome
            ),
        }
    }

    for d in &res.declarations {
        check_decl_invariants(case_id, raw, &res, d, &parent_ids_with_children);
    }

    for desc in &res.descriptions {
        check_span(raw, case_id, desc.span);
        check_span(raw, case_id, desc.statement_span);
        match &desc.target {
            DescriptionTarget::Object(n) => check_sql_name(raw, case_id, n),
            DescriptionTarget::Column { table, column } => {
                check_sql_name(raw, case_id, table);
                check_seg(raw, case_id, column);
            }
        }
    }

    for dyn_site in &res.dynamic_sql {
        check_span(raw, case_id, dyn_site.span);
        check_span(raw, case_id, dyn_site.statement_span);
    }

    for sk in &res.skipped {
        check_span(raw, case_id, sk.span);
    }

    res
}

#[test]
fn sql_ast_walk_enforces_bare_alter_and_outcome_invariants() {
    type AuditCase = (&'static str, &'static str, fn() -> SqlParseOptions);
    let cases: &[AuditCase] = &[
        (
            "tsql_alter_and_rename",
            "ALTER TABLE dbo.T ADD CONSTRAINT DF_T DEFAULT 0 FOR X WITH VALUES;\nGO\nALTER TABLE dbo.T ADD C int NOT NULL;\nGO\nEXEC sp_rename N'dbo.Parcel.IX_Old', N'IX_New', N'INDEX';\nGO\nEXEC [ArchiveDb].sys.sp_addextendedproperty N'MS_Description', N'Desc', N'SCHEMA', N'dbo', N'TABLE', N'T';\nGO\n",
            tsql_opts,
        ),
        (
            "tsql_control_flow_and_exec",
            "USE Main\nGO\nIF 1=1 CREATE TABLE dbo.A (Id int) ELSE CREATE TABLE dbo.B (Id int)\nGO\nCREATE PROC dbo.P AS BEGIN TRY CREATE TABLE dbo.T1 (Id int) END TRY BEGIN CATCH CREATE TABLE dbo.T2 (Id int) END CATCH\nGO\nINSERT INTO #r EXEC sp_executesql @q\nGO\nEXEC [SRV].Other.sys.sp_executesql N'DROP TABLE dbo.Victim'\nGO\nEXEC('USE Other; CREATE TABLE dbo.InOther (Id int)')\nGO\nSELECT * INTO dbo.OutFg ON [PRIMARY] FROM dbo.A\nGO\nCREATE SPATIAL INDEX SIX_G ON dbo.A (Id) USING GEOGRAPHY_GRID;\nGO\n",
            tsql_opts,
        ),
        (
            "pg_alter_inherit_schema_select_into",
            "CREATE TABLE inv.base (id int PRIMARY KEY);\nCREATE TABLE inv.child (extra text) INHERITS (inv.base);\nCREATE TABLE inv.typed OF inv.row_t (PRIMARY KEY (id));\nCREATE FOREIGN TABLE inv.ft (id int) SERVER srv OPTIONS (table_name 'x');\nALTER TABLE inv.child INHERIT inv.extra_p;\nALTER TABLE inv.child NO INHERIT inv.base;\nALTER TABLE inv.child SET SCHEMA arch;\nALTER INDEX inv.idx_p ATTACH PARTITION inv.idx_c;\nALTER TYPE inv.mood RENAME VALUE 'a' TO 'b';\nALTER TYPE inv.pt ADD ATTRIBUTE z text, DROP ATTRIBUTE IF EXISTS y;\nCREATE FUNCTION inv.fn(a int) RETURNS TABLE (k text, v int) LANGUAGE sql AS $$ SELECT 'a', 1 $$; \nWITH x AS (SELECT 1 AS a) SELECT a INTO inv.bak FROM x;\nSELECT a INTO inv.bak_u FROM x UNION SELECT 2;\nALTER TABLE inv.child REPLICA IDENTITY FULL;\n",
            pg_opts,
        ),
        (
            "auto_quoted_ident_and_graph",
            "SET QUOTED_IDENTIFIER OFF\nGO\nCREATE TABLE dbo.Q (Id int DEFAULT \"ok\", B binary varying(16));\nGO\nCREATE TABLE dbo.G (CONSTRAINT EC CONNECTION (dbo.A TO dbo.B)) AS EDGE;\nGO\nSET QUOTED_IDENTIFIER ON\nGO\n",
            auto_opts,
        ),
        (
            "auto_pg_like_serial",
            "CREATE TABLE base_x (id serial PRIMARY KEY, txt text);\nCREATE TABLE copy_x (LIKE base_x INCLUDING CONSTRAINTS);\n",
            auto_opts,
        ),
    ];

    for &(id, sql, opts_fn) in cases {
        let _ = assert_ast_invariants(id, sql, &opts_fn());
    }

    // Embedded/dynamic SQL context isolation invariants:
    let exec_res = assert_ast_invariants(
        "dynamic_exec_ctx",
        "USE Main\nGO\nEXEC [SRV].Other.sys.sp_executesql N'DROP TABLE dbo.Remote'\nGO\nEXEC Other.sys.sp_executesql N'CREATE TABLE dbo.Other (Id int)'\nGO\nEXEC('USE Other; CREATE TABLE dbo.InsideExec (Id int)')\nGO\nCREATE TABLE dbo.MainTbl (Id int)\nGO\nINSERT INTO #r EXEC sp_executesql @q\nGO\n",
        &tsql_opts(),
    );
    assert!(
        !exec_res.declarations.iter().any(|d| {
            d.name.as_ref().is_some_and(|n| {
                matches!(
                    n.object,
                    NameSegment::Identifier(ref p)
                        if matches!(p.text.as_str(), "Remote" | "Other" | "InsideExec")
                )
            })
        }),
        "remote/cross-db/USE-changing embedded SQL must never emit local Certain facts"
    );
    assert_eq!(exec_res.dynamic_sql.len(), 4);
    assert!(
        exec_res
            .dynamic_sql
            .iter()
            .all(|ds| ds.form == DynamicSqlForm::SpExecuteSql
                || ds.form == DynamicSqlForm::ExecString)
    );
    let main_tbl = exec_res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Table
                && d.name.as_ref().is_some_and(
                    |n| matches!(&n.object, NameSegment::Identifier(p) if p.text == "MainTbl"),
                )
        })
        .expect("MainTbl");
    let main_ctx = exec_res
        .context(
            exec_res.statements[usize::try_from(main_tbl.statement_idx).expect("stmt idx")]
                .context_idx,
        )
        .expect("ctx");
    assert_eq!(main_ctx.certainty, Certainty::Certain);
    assert!(matches!(
        main_ctx.database,
        Some(NameSegment::Identifier(ref p)) if p.text == "Main"
    ));
}

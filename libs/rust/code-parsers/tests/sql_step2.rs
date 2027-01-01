//! Step 2 SQL AST integration tests (`TSql` & `Postgres`) and env-gated external fixture verifier.

use elitea_code_parsers::sql_ast::{
    Certainty, ColumnDecl, DeclOp, DeclPlacement, DescriptionTarget, DynamicSqlForm,
    EnclosingScope, MigrationSection, NameSegment, ParamMode, SkipReason, SqlDeclKind,
    SqlDeclaration, SqlDialect, SqlFileParseResult, SqlName, SqlParseOptions, SqlSpan,
    StatementOutcome, TableRelation, TriggerEvent, TriggerTiming, extract_sqlalchemy_sql,
    parse_sql_file,
};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

fn slice_raw(input: &str, span: SqlSpan) -> &str {
    input
        .get(
            usize::try_from(span.start_byte).unwrap_or(0)
                ..usize::try_from(span.end_byte).unwrap_or(0),
        )
        .unwrap_or("<oob>")
}

#[test]
fn tsql_ddl_tables_constraints_views_procs_funcs_triggers_and_extprops() {
    let sql = "\
USE SalesDb;
GO
CREATE SCHEMA billing;
GO
CREATE TABLE billing.Orders (
    OrderId int NOT NULL,
    TenantId int NOT NULL,
    CustomerId int NOT NULL,
    Total decimal(18, 2) DEFAULT 0,
    CONSTRAINT PK_Orders PRIMARY KEY (OrderId, TenantId),
    CONSTRAINT FK_Orders_Cust FOREIGN KEY (TenantId, CustomerId) REFERENCES billing.Customers (TenantId, Id)
);
GO
DECLARE @Work TABLE (RowId int NOT NULL);
CREATE TABLE #Stage (Id int);
GO
CREATE OR ALTER PROCEDURE billing.CloseOrder @Id int, @OutCode varchar(16) = 'OK' OUTPUT AS
BEGIN
    CREATE TABLE #LocalTmp (ItemId int);
    DECLARE @sql nvarchar(max) = N'SELECT * FROM ' + CAST(@Id AS nvarchar(20));
    EXEC (@sql);
    EXEC sp_executesql N'DELETE FROM billing.Stale';
END
GO
IF OBJECT_ID('billing.Audit', 'U') IS NULL
BEGIN
    CREATE TABLE billing.Audit (Id int);
END
GO
EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = N'Order total',
    @level0type = N'SCHEMA', @level0name = N'billing',
    @level1type = N'TABLE', @level1name = N'Orders',
    @level2type = N'COLUMN', @level2name = N'Total';
GO
";
    let res = parse_sql_file("tsql_full.sql", sql, &SqlParseOptions::default());
    assert_eq!(res.recognition.dialect, SqlDialect::TSql);
    assert_eq!(res.counts.not_read, 0);
    assert_eq!(res.counts.known_unsupported, 0);
    assert!(res.counts.is_consistent());
    assert_tsql_ddl_facts(sql, &res);
}

fn assert_tsql_ddl_facts(sql: &str, res: &SqlFileParseResult) {
    // Schema + Orders table + 4 columns + PK + FK + @Work + #Stage + #Stage.Id + @Work.RowId + CloseOrder + #LocalTmp + Audit...
    let orders = res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Table
                && matches!(&d.name, Some(n) if seg_text(&n.object) == "Orders")
        })
        .expect("Orders table");
    assert_eq!(orders.op, DeclOp::Create);
    assert_eq!(
        res.context(res.statements[usize::try_from(orders.statement_idx).unwrap_or(0)].context_idx)
            .and_then(|c| c.database.as_ref())
            .map(seg_text),
        Some("SalesDb")
    );

    let pk = res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::PrimaryKey)
        .expect("PK_Orders");
    assert_eq!(pk.own_columns.len(), 2);
    assert_eq!(seg_text(&pk.own_columns[0].name), "OrderId");
    assert_eq!(seg_text(&pk.own_columns[1].name), "TenantId");

    let fk = res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::ForeignKey)
        .expect("FK_Orders_Cust");
    assert_eq!(fk.own_columns.len(), 2);
    assert_eq!(fk.target_columns.len(), 2);
    assert_eq!(
        seg_text(&fk.target_name.as_ref().unwrap().object),
        "Customers"
    );

    let proc_decl = res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Procedure)
        .expect("CloseOrder");
    assert_eq!(proc_decl.op, DeclOp::CreateOrAlter);
    assert_eq!(proc_decl.params.len(), 2);
    assert_eq!(proc_decl.params[0].mode, ParamMode::In);
    assert_eq!(proc_decl.params[1].mode, ParamMode::InOut);
    assert!(proc_decl.params[1].has_default);

    let local_tmp = res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::TempTable
                && matches!(&d.name, Some(n) if seg_text(&n.object) == "#LocalTmp")
        })
        .expect("#LocalTmp inside proc");
    assert!(matches!(
        res.scope(local_tmp.placement.scope_idx),
        Some(EnclosingScope::Procedure(_))
    ));

    // Only `EXEC (@sql)` is dynamic SQL; constant `EXEC sp_executesql N'...'` is not.
    assert_eq!(res.dynamic_sql.len(), 1);
    assert_eq!(res.dynamic_sql[0].form, DynamicSqlForm::ExecString);
    assert_eq!(slice_raw(sql, res.dynamic_sql[0].span), "EXEC (@sql)");

    let audit = res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Table
                && matches!(&d.name, Some(n) if seg_text(&n.object) == "Audit")
        })
        .expect("Audit table inside IF");
    assert!(audit.placement.conditional);

    assert_eq!(res.descriptions.len(), 1);
    assert_eq!(res.descriptions[0].text, "Order total");
    assert!(matches!(
        &res.descriptions[0].target,
        DescriptionTarget::Column { table, column }
            if seg_text(&table.object) == "Orders" && seg_text(column) == "Total"
    ));
}

#[test]
fn postgres_tx_search_path_partitions_triggers_comments_and_error_isolation() {
    let sql = "\
BEGIN;
SET LOCAL search_path TO staging, public;
CREATE TABLE staged_items (id int);
ROLLBACK;
CREATE SCHEMA inline_s CREATE TABLE scoped_tbl (id int);
CREATE TABLE events (at date) PARTITION BY RANGE (at);
CREATE TABLE events_2026 PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE TABLE audit_events (who text) INHERITS (events);
CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$;
CREATE TRIGGER trg_events AFTER INSERT OR UPDATE ON events FOR EACH ROW EXECUTE FUNCTION touch();
COMMENT ON COLUMN inline_s.scoped_tbl.id IS 'Primary identifier';
CREATE TABLE broken_tbl (id int,, FROM;
CREATE TABLE surviving_tbl (id int);
";
    let res = parse_sql_file("pg_full.sql", sql, &SqlParseOptions::default());
    assert_eq!(res.recognition.dialect, SqlDialect::Postgres);
    assert!(res.counts.is_consistent());
    assert_eq!(res.counts.not_read, 1);
    assert_eq!(res.skipped.len(), 1);
    assert_eq!(res.skipped[0].reason, SkipReason::SyntaxError);

    // Confirm zero facts were emitted for `broken_tbl`, while `surviving_tbl` survived cleanly.
    assert!(!res.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| seg_text(&n.object) == "broken_tbl")
    }));
    assert!(res.declarations.iter().any(|d| {
        d.kind == SqlDeclKind::Table
            && d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "surviving_tbl")
    }));
    assert_pg_tx_and_ddl_facts(&res);
}

fn assert_pg_tx_and_ddl_facts(res: &SqlFileParseResult) {
    // Rollback restored empty search_path for later statements.
    let staged = res
        .declarations
        .iter()
        .find(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "staged_items")
        })
        .expect("staged_items");
    let staged_ctx = res
        .context(res.statements[usize::try_from(staged.statement_idx).unwrap_or(0)].context_idx)
        .unwrap();
    assert_eq!(staged_ctx.search_path.len(), 2);

    let surviving = res
        .declarations
        .iter()
        .find(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "surviving_tbl")
        })
        .expect("surviving_tbl");
    let surviving_ctx = res
        .context(res.statements[usize::try_from(surviving.statement_idx).unwrap_or(0)].context_idx)
        .unwrap();
    assert_eq!(surviving_ctx.search_path, [] as [NameSegment; 0]);

    // Inline CREATE SCHEMA local context only on its own statement.
    let scoped = res
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Table
                && d.name
                    .as_ref()
                    .is_some_and(|n| seg_text(&n.object) == "scoped_tbl")
        })
        .expect("scoped_tbl");
    let scoped_ctx = res
        .context(res.statements[usize::try_from(scoped.statement_idx).unwrap_or(0)].context_idx)
        .unwrap();
    assert_eq!(scoped_ctx.schema.as_ref().map(seg_text), Some("inline_s"));

    // Partitions & Inherits.
    let part = res
        .declarations
        .iter()
        .find(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "events_2026")
        })
        .expect("events_2026");
    assert!(matches!(
        part.table_relation,
        Some(TableRelation::PartitionOf(_))
    ));

    let inh = res
        .declarations
        .iter()
        .find(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_text(&n.object) == "audit_events")
        })
        .expect("audit_events");
    assert!(matches!(
        inh.table_relation,
        Some(TableRelation::InheritsFrom(_))
    ));

    // Trigger metadata & COMMENT ON COLUMN.
    let trig = res
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Trigger)
        .expect("trg_events");
    let ta = trig.trigger_action.as_ref().expect("trigger_action");
    assert_eq!(ta.timing, TriggerTiming::After);
    assert_eq!(ta.events, vec![TriggerEvent::Insert, TriggerEvent::Update]);
    assert_eq!(
        ta.executes.as_ref().map(|n| seg_text(&n.object)),
        Some("touch")
    );

    assert_eq!(res.descriptions.len(), 1);
    assert_eq!(res.descriptions[0].text, "Primary identifier");
}

#[test]
fn tsql_batch_error_isolation_keeps_clean_siblings() {
    let sql = "\
CREATE TABLE [dbo].[GoodOne] (Id int);
CREATE TABLE [dbo].[BrokenOne] (Id int,,;
CREATE TABLE [dbo].[GoodTwo] (Id int);
";
    let res = parse_sql_file("tsql_err.sql", sql, &SqlParseOptions::default());
    assert_eq!(res.counts.seen, 3);
    assert_eq!(res.counts.not_read, 1);
    assert_eq!(res.skipped.len(), 1);
    assert_eq!(res.skipped[0].statement_idx, 1);
    assert_eq!(res.skipped[0].reason, SkipReason::SyntaxError);
    assert!(res.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| seg_text(&n.object) == "GoodOne")
    }));
    assert!(res.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| seg_text(&n.object) == "GoodTwo")
    }));
    assert!(!res.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| seg_text(&n.object) == "BrokenOne")
    }));
}

fn seg_text(seg: &NameSegment) -> &str {
    match seg {
        NameSegment::Identifier(p) => p.text.as_str(),
        NameSegment::Placeholder(p) => p.name.as_deref().unwrap_or(""),
        NameSegment::Mixed { written, .. } => written.as_str(),
    }
}

#[test]
#[ignore = "requires external SQL fixture directory env var"]
fn step2_fixture_suite_set_a() {
    let dir = std::env::var("ELITEA_SQL_FIXTURE_DIR")
        .expect("ELITEA_SQL_FIXTURE_DIR must be set to run ignored Step-2 SET_A fixture tests");
    assert!(
        !dir.trim().is_empty(),
        "ELITEA_SQL_FIXTURE_DIR must not be blank"
    );
    run_fixture_folder("SET_A", Path::new(&dir));
}

#[test]
#[ignore = "requires external SQL fixture directory env var"]
fn step2_fixture_suite_set_b() {
    let dir = std::env::var("ELITEA_SQL_FIXTURE_V3_DIR")
        .expect("ELITEA_SQL_FIXTURE_V3_DIR must be set to run ignored Step-2 SET_B fixture tests");
    assert!(
        !dir.trim().is_empty(),
        "ELITEA_SQL_FIXTURE_V3_DIR must not be blank"
    );
    run_fixture_folder("SET_B", Path::new(&dir));
}

fn run_fixture_folder(label: &str, dir: &Path) {
    let mut json_files: Vec<PathBuf> = fs::read_dir(dir)
        .expect("read fixture dir")
        .filter_map(|e| e.ok().map(|x| x.path()))
        .filter(|p| p.extension().and_then(|s| s.to_str()) == Some("json"))
        .collect();
    json_files.sort();
    assert!(!json_files.is_empty(), "empty fixture dir");

    let mut wrong = 0usize;
    let mut total = 0usize;
    println!(
        "=== SQL Step 2 Fixture Report ({label}: {} cases) ===",
        json_files.len()
    );
    for json_path in json_files {
        total += 1;
        let raw_json = fs::read_to_string(&json_path).expect("read json");
        let spec: Value = serde_json::from_str(&raw_json).expect("parse json");
        let case_id = spec["case"].as_str().unwrap_or("unknown");

        let py_path = json_path.with_extension("py");
        let sql_path = json_path.with_extension("sql");
        let (is_python, input_path) = if py_path.exists() {
            (true, py_path)
        } else {
            (false, sql_path)
        };
        let input = fs::read_to_string(&input_path).expect("read fixture source");
        let opts = parse_options(&spec["options"]);

        let results: Vec<SqlFileParseResult> = if is_python {
            extract_sqlalchemy_sql(
                input_path.file_name().unwrap().to_str().unwrap(),
                &input,
                &opts,
            )
        } else {
            vec![parse_sql_file(
                input_path.file_name().unwrap().to_str().unwrap(),
                &input,
                &opts,
            )]
        };

        let uncertain_cnt: usize = results.iter().map(count_uncertain_names).sum();
        let errors = compare_expected(&spec["expected"], &results, is_python);
        if errors.is_empty() {
            println!("  PASS   {case_id:<42} uncertain_names={uncertain_cnt}");
        } else {
            wrong += 1;
            println!("  WRONG  {case_id:<42} uncertain_names={uncertain_cnt}");
            for err in errors {
                println!("         - {err}");
            }
        }
    }
    println!("SUMMARY {label}: total={total} wrong={wrong}");
    assert_eq!(wrong, 0, "{label} had {wrong} failing fixture(s)");
}

fn parse_options(v: &Value) -> SqlParseOptions {
    let mut opts = SqlParseOptions::default();
    if let Some(d) = v.get("dialect").and_then(Value::as_str) {
        opts.dialect_hint = Some(match d {
            "Postgres" => SqlDialect::Postgres,
            "TSql" => SqlDialect::TSql,
            "MySql" => SqlDialect::MySql,
            "Oracle" => SqlDialect::Oracle,
            "Db2" => SqlDialect::Db2,
            _ => SqlDialect::General,
        });
    }
    if let Some(lim) = v.get("limits").and_then(Value::as_object) {
        if let Some(x) = lim.get("max_file_bytes").and_then(Value::as_u64) {
            opts.limits.max_file_bytes = usize::try_from(x).unwrap_or(usize::MAX);
        }
        if let Some(x) = lim.get("max_bulk_insert_rows").and_then(Value::as_u64) {
            opts.limits.max_bulk_insert_rows = u32::try_from(x).unwrap_or(u32::MAX);
        }
        if let Some(x) = lim.get("max_statement_bytes").and_then(Value::as_u64) {
            opts.limits.max_statement_bytes = usize::try_from(x).unwrap_or(usize::MAX);
        }
        if let Some(x) = lim.get("max_statements").and_then(Value::as_u64) {
            opts.limits.max_statements = u32::try_from(x).unwrap_or(u32::MAX);
        }
    }
    opts
}

fn count_uncertain_names(res: &SqlFileParseResult) -> usize {
    let mut count = 0usize;
    for d in &res.declarations {
        if matches!(d.certainty, Certainty::Uncertain(_))
            || d.name.as_ref().is_some_and(SqlName::has_placeholder)
        {
            count += 1;
        }
        for col in &d.columns {
            if matches!(col.certainty, Certainty::Uncertain(_))
                || res
                    .column_full_name(d, col)
                    .is_some_and(|n| n.has_placeholder())
            {
                count += 1;
            }
        }
    }
    for desc in &res.descriptions {
        let has_ph = match &desc.target {
            DescriptionTarget::Object(n) => n.has_placeholder(),
            DescriptionTarget::Column { table, column } => {
                table.has_placeholder() || column.has_placeholder()
            }
        };
        if matches!(desc.certainty, Certainty::Uncertain(_)) || has_ph {
            count += 1;
        }
    }
    for ctx in &res.contexts {
        if matches!(ctx.certainty, Certainty::Uncertain(_)) {
            count += 1;
        }
    }
    count
}

fn compare_expected(
    expected: &Value,
    results: &[SqlFileParseResult],
    is_python: bool,
) -> Vec<String> {
    let mut errs = Vec::new();
    if let Some(exp_list) = expected.get("results").and_then(Value::as_array) {
        if results.len() != exp_list.len() {
            errs.push(format!(
                "results length: got {} want {}",
                results.len(),
                exp_list.len()
            ));
            return errs;
        }
        for (idx, (got, want)) in results.iter().zip(exp_list.iter()).enumerate() {
            compare_single_result(want, got, is_python, &format!("results[{idx}]"), &mut errs);
        }
    } else if let Some(first) = results.first() {
        compare_single_result(expected, first, is_python, "root", &mut errs);
    } else {
        errs.push("expected at least 1 result, got 0".to_owned());
    }
    errs
}

fn compare_recognition_and_counts(
    want: &Value,
    got: &SqlFileParseResult,
    is_ast_ddl_dialect: bool,
    prefix: &str,
    errs: &mut Vec<String>,
) {
    if let Some(exp_rec) = want.get("recognition") {
        let got_rec = serde_json::to_value(&got.recognition).unwrap();
        if let Some(wd) = exp_rec.get("dialect")
            && &got_rec["dialect"] != wd
        {
            errs.push(format!(
                "{prefix}.recognition.dialect: got {} want {wd}",
                got_rec["dialect"]
            ));
        }
        if let Some(wm) = exp_rec.get("method")
            && &got_rec["method"] != wm
        {
            errs.push(format!(
                "{prefix}.recognition.method: got {} want {wm}",
                got_rec["method"]
            ));
        }
        if let Some(ws) = exp_rec.get("signals").and_then(Value::as_array) {
            let gs = got_rec["signals"].as_array().cloned().unwrap_or_default();
            for sig in ws {
                if !gs.contains(sig) {
                    errs.push(format!("{prefix}.recognition.signals missing {sig}"));
                }
            }
        }
    }

    if let Some(exp_rules) = want.get("rules") {
        let got_rules = serde_json::to_value(&got.rules).unwrap();
        check_subset_json(&format!("{prefix}.rules"), &got_rules, exp_rules, errs);
    }
    if let Some(exp_origin) = want.get("origin") {
        let got_origin = serde_json::to_value(&got.origin).unwrap();
        check_subset_json(&format!("{prefix}.origin"), &got_origin, exp_origin, errs);
    }
    if let Some(ts) = want.get("table_schema") {
        let got_origin = serde_json::to_value(&got.origin).unwrap();
        check_subset_json(
            &format!("{prefix}.table_schema"),
            &got_origin["OrmClass"]["table_schema"],
            ts,
            errs,
        );
    }

    if let Some(exp_counts) = want.get("counts") {
        if let Some(ws) = exp_counts.get("seen").and_then(Value::as_u64)
            && u64::from(got.counts.seen) != ws
        {
            errs.push(format!(
                "{prefix}.counts.seen: got {} want {ws}",
                got.counts.seen
            ));
        }
        if let Some(wnr) = exp_counts.get("not_read").and_then(Value::as_u64)
            && u64::from(got.counts.not_read) != wnr
        {
            errs.push(format!(
                "{prefix}.counts.not_read: got {} want {wnr}",
                got.counts.not_read
            ));
        }
        let has_step3_dml_or_step4 = want.get("usages").is_some()
            || !is_ast_ddl_dialect
            || got.statements.iter().any(|s| {
                want.get("statements")
                    .and_then(Value::as_array)
                    .and_then(|arr| arr.get(usize::try_from(s.statement_idx).unwrap_or(usize::MAX)))
                    .is_some_and(|ws| {
                        ws.get("outcome").and_then(Value::as_str) == Some("ReadWithFacts")
                            && matches!(
                                s.outcome,
                                StatementOutcome::ReadNoGraphFacts
                                    | StatementOutcome::KnownUnsupported
                            )
                    })
            });
        if !has_step3_dml_or_step4
            && want.get("usages").is_none()
            && got.declarations.is_empty()
            && got.descriptions.is_empty()
            && let Some(wrwf) = exp_counts.get("read_with_facts").and_then(Value::as_u64)
            && u64::from(got.counts.read_with_facts) != wrwf
        {
            errs.push(format!(
                "{prefix}.counts.read_with_facts: got {} want {wrwf}",
                got.counts.read_with_facts
            ));
        }
    }
}

fn compare_statements(
    exp_stmts: &[Value],
    got: &SqlFileParseResult,
    is_ast_ddl_dialect: bool,
    prefix: &str,
    errs: &mut Vec<String>,
) {
    if got.statements.len() != exp_stmts.len() {
        errs.push(format!(
            "{prefix}.statements.len: got {} want {}",
            got.statements.len(),
            exp_stmts.len()
        ));
        return;
    }
    for (idx, (gs, ws)) in got.statements.iter().zip(exp_stmts.iter()).enumerate() {
        if let Some(w_idx) = ws.get("statement_idx").and_then(Value::as_u64)
            && u64::from(gs.statement_idx) != w_idx
        {
            errs.push(format!(
                "{prefix}.statements[{idx}].statement_idx: got {} want {w_idx}",
                gs.statement_idx
            ));
        }
        if let Some(w_sec) = ws.get("migration_section") {
            let g_sec = serde_json::to_value(gs.migration_section).unwrap();
            if &g_sec != w_sec {
                errs.push(format!(
                    "{prefix}.statements[{idx}].migration_section: got {g_sec} want {w_sec}"
                ));
            }
        }
        if let Some(w_span) = ws.get("span") {
            let g_span = serde_json::to_value(gs.span).unwrap();
            check_subset_json(
                &format!("{prefix}.statements[{idx}].span"),
                &g_span,
                w_span,
                errs,
            );
        }
        if let Some(w_out) = ws.get("outcome").and_then(Value::as_str) {
            let g_out = gs.outcome;
            let has_step2_fact = got
                .declarations
                .iter()
                .any(|d| d.statement_idx == gs.statement_idx)
                || got
                    .descriptions
                    .iter()
                    .any(|d| d.statement_idx == gs.statement_idx);
            let ok = match w_out {
                "NotRead" => g_out == StatementOutcome::NotRead,
                "ReadNoGraphFacts" => g_out == StatementOutcome::ReadNoGraphFacts,
                "KnownUnsupported" => g_out == StatementOutcome::KnownUnsupported,
                "ReadWithFacts" if is_ast_ddl_dialect && has_step2_fact => {
                    g_out == StatementOutcome::ReadWithFacts
                }
                "ReadWithFacts" => matches!(
                    g_out,
                    StatementOutcome::ReadWithFacts
                        | StatementOutcome::ReadNoGraphFacts
                        | StatementOutcome::KnownUnsupported
                ),
                _ => true,
            };
            if !ok {
                errs.push(format!(
                    "{prefix}.statements[{idx}].outcome: got {g_out:?} want {w_out}"
                ));
            }
        }
        if let Some(w_ctx) = ws.get("context") {
            let ctx_val = got
                .context(gs.context_idx)
                .map_or(Value::Null, |c| serde_json::to_value(c).unwrap());
            check_subset_json(
                &format!("{prefix}.statements[{idx}].context"),
                &ctx_val,
                w_ctx,
                errs,
            );
        }
    }
}

fn hydrate_sql_names_in_value(val: &mut Value) {
    match val {
        Value::Object(map) => {
            if map.contains_key("object") && map.contains_key("span") {
                for key in [
                    "server", "database", "schema", "package", "column", "db_link",
                ] {
                    map.entry(key).or_insert(Value::Null);
                }
            }
            for child in map.values_mut() {
                hydrate_sql_names_in_value(child);
            }
        }
        Value::Array(arr) => {
            for item in arr {
                hydrate_sql_names_in_value(item);
            }
        }
        _ => {}
    }
}

fn hydrate_decl_value(val: &mut Value) {
    hydrate_sql_names_in_value(val);
    if let Some(obj) = val.as_object_mut() {
        obj.entry("migration_section")
            .or_insert_with(|| json!(MigrationSection::None));
        obj.entry("placement")
            .or_insert_with(|| serde_json::to_value(DeclPlacement::default()).unwrap());
        for key in [
            "name",
            "parent_id",
            "data_type",
            "nullable",
            "target_name",
            "table_relation",
            "trigger_action",
            "return_type",
        ] {
            obj.entry(key).or_insert(Value::Null);
        }
        obj.entry("has_default").or_insert(Value::Bool(false));
        for key in ["own_columns", "target_columns", "params"] {
            obj.entry(key).or_insert_with(|| Value::Array(Vec::new()));
        }
        obj.entry("certainty")
            .or_insert_with(|| json!(Certainty::Certain));
    }
}

fn inline_col_as_decl(
    got: &SqlFileParseResult,
    parent: &SqlDeclaration,
    col: &ColumnDecl,
) -> SqlDeclaration {
    SqlDeclaration {
        id: 0,
        statement_idx: parent.statement_idx,
        migration_section: parent.migration_section,
        placement: parent.placement,
        kind: SqlDeclKind::Column,
        op: DeclOp::Create,
        name: got.column_full_name(parent, col),
        parent_id: Some(parent.id),
        span: col.span(),
        statement_span: parent.statement_span,
        data_type: col.data_type.clone(),
        nullable: col.nullable,
        has_default: col.has_default,
        columns: Vec::new(),
        own_columns: Vec::new(),
        target_name: None,
        target_columns: Vec::new(),
        table_relation: None,
        trigger_action: None,
        params: Vec::new(),
        return_type: None,
        certainty: col.certainty,
    }
}

struct ExpandedDecl {
    orig_id: Option<u32>,
    parent_id: Option<u32>,
    scope_idx: u32,
    sort_key: (u8, u32, u8),
    value: Value,
}

fn expand_decls_for_fixture(got: &SqlFileParseResult, is_python: bool) -> Vec<ExpandedDecl> {
    let mut expanded = Vec::new();
    for gd in &got.declarations {
        let mut p_val = serde_json::to_value(gd).unwrap();
        hydrate_decl_value(&mut p_val);
        let rank = u8::from(gd.kind != SqlDeclKind::Table);
        expanded.push(ExpandedDecl {
            orig_id: Some(gd.id),
            parent_id: gd.parent_id,
            scope_idx: gd.placement.scope_idx,
            sort_key: (rank, gd.span.start_byte, rank),
            value: p_val,
        });
        for col in &gd.columns {
            let col_decl = inline_col_as_decl(got, gd, col);
            let mut c_val = serde_json::to_value(&col_decl).unwrap();
            hydrate_decl_value(&mut c_val);
            expanded.push(ExpandedDecl {
                orig_id: None,
                parent_id: Some(gd.id),
                scope_idx: gd.placement.scope_idx,
                sort_key: (1, col.span().start_byte, 0),
                value: c_val,
            });
        }
    }
    if is_python {
        expanded.sort_by_key(|d| d.sort_key);
    }
    expanded
}

fn compare_declarations(
    exp_decls: &[Value],
    got: &SqlFileParseResult,
    is_python: bool,
    prefix: &str,
    errs: &mut Vec<String>,
) {
    let kept_decls = expand_decls_for_fixture(got, is_python);

    if kept_decls.len() != exp_decls.len() {
        errs.push(format!(
            "{prefix}.declarations.len: got {} want {}",
            kept_decls.len(),
            exp_decls.len()
        ));
        return;
    }
    let mut id_to_idx = BTreeMap::new();
    for (i, d) in kept_decls.iter().enumerate() {
        if let Some(id) = d.orig_id {
            id_to_idx.insert(id, i);
        }
    }
    for (idx, (gd, wd)) in kept_decls.iter().zip(exp_decls.iter()).enumerate() {
        let mut g_val = gd.value.clone();
        let obj = g_val.as_object_mut().unwrap();
        if let Some(pid) = gd.parent_id
            && let Some(&pidx) = id_to_idx.get(&pid)
        {
            obj.insert("parent".to_owned(), json!(pidx));
        }
        if let Some(scope) = got.scope(gd.scope_idx) {
            let mut scope_val = serde_json::to_value(scope).unwrap();
            hydrate_sql_names_in_value(&mut scope_val);
            obj["placement"]
                .as_object_mut()
                .unwrap()
                .insert("enclosing".to_owned(), scope_val);
        }
        if let Some(mc) = wd.get("mixed_column") {
            let got_col = &obj["name"]["column"]["Mixed"];
            let mut mc_obj = mc.clone();
            if let Some(wp) = mc_obj.get("placeholders").and_then(Value::as_array)
                && wp.iter().all(Value::is_string)
            {
                let got_ph_names: Vec<Value> = got_col["placeholders"]
                    .as_array()
                    .map(|arr| arr.iter().filter_map(|p| p.get("name").cloned()).collect())
                    .unwrap_or_default();
                check_subset_json(
                    &format!("{prefix}.declarations[{idx}].mixed_column.placeholders"),
                    &json!(got_ph_names),
                    &Value::Array(wp.clone()),
                    errs,
                );
                if let Some(m) = mc_obj.as_object_mut() {
                    m.remove("placeholders");
                }
            }
            check_subset_json(
                &format!("{prefix}.declarations[{idx}].mixed_column"),
                got_col,
                &mc_obj,
                errs,
            );
        }
        let mut filtered_wd = wd.clone();
        if let Some(m) = filtered_wd.as_object_mut() {
            m.remove("mixed_column");
        }
        check_subset_json(
            &format!("{prefix}.declarations[{idx}]"),
            &g_val,
            &filtered_wd,
            errs,
        );
    }
}

fn compare_single_result(
    want: &Value,
    got: &SqlFileParseResult,
    is_python: bool,
    prefix: &str,
    errs: &mut Vec<String>,
) {
    let is_ast_ddl_dialect = is_python
        || matches!(
            got.recognition.dialect,
            SqlDialect::TSql | SqlDialect::Postgres
        );
    compare_recognition_and_counts(want, got, is_ast_ddl_dialect, prefix, errs);

    if let Some(exp_stmts) = want.get("statements").and_then(Value::as_array) {
        compare_statements(exp_stmts, got, is_ast_ddl_dialect, prefix, errs);
    }
    if let Some(exp_unread) = want.get("unread_data") {
        let got_unread = serde_json::to_value(&got.unread_data).unwrap();
        check_array_exact(
            &format!("{prefix}.unread_data"),
            &got_unread,
            exp_unread,
            errs,
        );
    }
    if let Some(exp_skip) = want.get("skipped") {
        let got_skip = serde_json::to_value(&got.skipped).unwrap();
        check_array_exact(&format!("{prefix}.skipped"), &got_skip, exp_skip, errs);
    }
    if let Some(exp_dyn) = want.get("dynamic_sql").and_then(Value::as_array) {
        if got.dynamic_sql.len() == exp_dyn.len() {
            for (idx, (gd, wd)) in got.dynamic_sql.iter().zip(exp_dyn.iter()).enumerate() {
                let mut g_val = serde_json::to_value(gd).unwrap();
                if let Some(scope) = got.scope(gd.scope_idx) {
                    g_val
                        .as_object_mut()
                        .unwrap()
                        .insert("enclosing".to_owned(), serde_json::to_value(scope).unwrap());
                }
                hydrate_sql_names_in_value(&mut g_val);
                check_subset_json(&format!("{prefix}.dynamic_sql[{idx}]"), &g_val, wd, errs);
            }
        } else {
            errs.push(format!(
                "{prefix}.dynamic_sql.len: got {} want {}",
                got.dynamic_sql.len(),
                exp_dyn.len()
            ));
        }
    }
    if let Some(exp_descs) = want.get("descriptions") {
        let mut got_descs = serde_json::to_value(&got.descriptions).unwrap();
        hydrate_sql_names_in_value(&mut got_descs);
        check_array_exact(
            &format!("{prefix}.descriptions"),
            &got_descs,
            exp_descs,
            errs,
        );
    }
    if let Some(exp_decls) = want.get("declarations").and_then(Value::as_array)
        && is_ast_ddl_dialect
    {
        compare_declarations(exp_decls, got, is_python, prefix, errs);
    }
}

fn check_array_exact(path: &str, got: &Value, want: &Value, errs: &mut Vec<String>) {
    let (Some(ga), Some(wa)) = (got.as_array(), want.as_array()) else {
        check_subset_json(path, got, want, errs);
        return;
    };
    if ga.len() != wa.len() {
        errs.push(format!("{path}.len: got {} want {}", ga.len(), wa.len()));
        return;
    }
    for (idx, (g, w)) in ga.iter().zip(wa.iter()).enumerate() {
        check_subset_json(&format!("{path}[{idx}]"), g, w, errs);
    }
}

fn check_subset_json(path: &str, got: &Value, want: &Value, errs: &mut Vec<String>) {
    match (got, want) {
        (Value::Object(go), Value::Object(wo)) => {
            for (k, wv) in wo {
                match go.get(k) {
                    Some(gv) => check_subset_json(&format!("{path}.{k}"), gv, wv, errs),
                    None => errs.push(format!("{path}.{k}: missing (want {wv})")),
                }
            }
        }
        (Value::Array(ga), Value::Array(wa)) => {
            if ga.len() == wa.len() {
                for (i, (g, w)) in ga.iter().zip(wa.iter()).enumerate() {
                    check_subset_json(&format!("{path}[{i}]"), g, w, errs);
                }
            } else {
                errs.push(format!("{path}.len: got {} want {}", ga.len(), wa.len()));
            }
        }
        _ => {
            if got != want {
                errs.push(format!("{path}: got {got} want {want}"));
            }
        }
    }
}

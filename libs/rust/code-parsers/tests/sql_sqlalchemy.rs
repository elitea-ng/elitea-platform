//! Integration tests for `SQLAlchemy` ORM model and Core `Table` extraction (`33–36`,
//! opt-in gate, constraints, module constants, `CRLF` raw spans, and limits).

use elitea_code_parsers::sql_ast::{
    Certainty, ColumnDecl, DeclOp, DescriptionTarget, LimitHit, NamePart, NameSegment,
    OrmFramework, PlaceholderStyle, SqlDeclKind, SqlDeclaration, SqlFileParseResult, SqlLimits,
    SqlOrigin, SqlParseOptions, SqlSpan, UncertaintyReason, extract_sqlalchemy_sql,
    extract_sqlalchemy_sql_if_enabled,
};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use std::collections::BTreeMap;

fn slice_raw(input: &str, span: SqlSpan) -> &str {
    &input[span.start_byte as usize..span.end_byte as usize]
}

fn assert_span_text(
    span: SqlSpan,
    raw: &str,
    expected: &str,
    bounds: (u32, u32, u32, u32, u32, u32),
) {
    assert_eq!(slice_raw(raw, span), expected);
    assert_eq!(
        (
            span.start_byte,
            span.end_byte,
            span.start_line,
            span.start_col,
            span.end_line,
            span.end_col,
        ),
        bounds
    );
}

#[test]
fn opt_in_gate_and_existing_python_parser_unaffected() {
    let src = "class User(Base):\n    __tablename__ = 'users'\n    id = Column(Integer, primary_key=True)\n";
    let sql_opts = SqlParseOptions::default();

    assert!(
        extract_sqlalchemy_sql_if_enabled("m.py", src, ParseOptions::default(), &sql_opts)
            .is_none()
    );
    assert!(
        extract_sqlalchemy_sql_if_enabled("m.py", src, ParseOptions::ekg_v2(), &sql_opts).is_none()
    );
    let enabled = extract_sqlalchemy_sql_if_enabled(
        "m.py",
        src,
        ParseOptions::default().with_sql_ast(),
        &sql_opts,
    )
    .expect("enabled via with_sql_ast");
    assert_eq!(enabled.len(), 1);

    let py = parser_for("python").expect("python parser");
    let files = vec!["m.py".to_owned()];
    let mut map = BTreeMap::new();
    map.insert("m.py".to_owned(), src.as_bytes());
    let base = py.parse_with(&files, Sources::Memory(&map), ParseOptions::default());
    let with_sql = py.parse_with(
        &files,
        Sources::Memory(&map),
        ParseOptions::default().with_sql_ast(),
    );
    assert_eq!(base, with_sql);
}

#[test]
fn case_33_declarative_class_matches_all_declarations_and_spans() {
    let py = "\
class Folder(Base):
    __tablename__ = \"folders\"
    __table_args__ = {\"schema\": \"chat\"}
    id: Mapped[int] = mapped_column(Integer, primary_key=True)
    owner = Column(\"owner_id\", Integer, ForeignKey(\"chat.users.id\"), nullable=False)
    items = relationship(\"Item\", back_populates=\"folder\")
";
    let results = extract_sqlalchemy_sql("models.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 1);
    let r = &results[0];
    assert!(matches!(
        &r.origin,
        SqlOrigin::OrmClass {
            framework: OrmFramework::SqlAlchemy,
            class_name,
            bases,
            no_table: false,
            ..
        } if class_name == "Folder" && bases.as_slice() == ["Base"]
    ));
    assert_eq!(r.declarations.len(), 3);

    let tbl = &r.declarations[0];
    assert_eq!(tbl.kind, SqlDeclKind::Table);
    assert_eq!(tbl.op, DeclOp::Create);
    assert_eq!(tbl.columns.len(), 2);
    let tbl_name = tbl.name.as_ref().expect("table name");
    assert_eq!(
        tbl_name.schema,
        Some(NameSegment::Identifier(NamePart {
            text: "chat".to_owned(),
            quoted: false,
            span: SqlSpan {
                start_byte: 83,
                end_byte: 87,
                start_line: 3,
                start_col: 33,
                end_line: 3,
                end_col: 37,
            },
        }))
    );
    assert_span_text(tbl_name.span, py, "folders", (41, 48, 2, 21, 2, 28));

    let col_id = &tbl.columns[0];
    assert_eq!(col_id.data_type.as_deref(), Some("Integer"));
    assert_eq!(col_id.nullable, None);
    let col_id_name = r.column_full_name(tbl, col_id).expect("id full name");
    assert_span_text(col_id_name.span, py, "id", (94, 96, 4, 4, 4, 6));
    assert_span_text(col_id.name.span(), py, "id", (94, 96, 4, 4, 4, 6));
    assert_span_text(
        col_id.span(),
        py,
        "id: Mapped[int] = mapped_column(Integer, primary_key=True)",
        (94, 152, 4, 4, 4, 62),
    );

    let pk = &r.declarations[1];
    assert_eq!(pk.kind, SqlDeclKind::PrimaryKey);
    assert_eq!(pk.name, None);
    assert_eq!(pk.own_columns.len(), 1);
    assert_span_text(pk.own_columns[0].span, py, "id", (94, 96, 4, 4, 4, 6));

    let col_owner = &tbl.columns[1];
    assert_eq!(col_owner.data_type.as_deref(), Some("Integer"));
    assert_eq!(col_owner.nullable, Some(false));
    let owner_name = r
        .column_full_name(tbl, col_owner)
        .expect("owner_id full name");
    assert_span_text(owner_name.span, py, "owner_id", (173, 181, 5, 20, 5, 28));

    let fk = &r.declarations[2];
    assert_eq!(fk.kind, SqlDeclKind::ForeignKey);
    assert_eq!(fk.name, None);
    assert_span_text(
        fk.own_columns[0].span,
        py,
        "owner_id",
        (173, 181, 5, 20, 5, 28),
    );
    let fk_target = fk.target_name.as_ref().expect("fk target");
    assert_span_text(fk_target.span, py, "chat.users", (205, 215, 5, 52, 5, 62));
    assert_span_text(
        fk.target_columns[0].span,
        py,
        "id",
        (216, 218, 5, 63, 5, 65),
    );
}

#[test]
fn case_34_dynamic_schema_preserves_certainty_and_host_expression_spans() {
    let py = "\
class Item(Base):
    __tablename__ = \"items\"
    __table_args__ = {\"schema\": conf.TENANT_SCHEMA}
    folder_id = Column(Integer, ForeignKey(f\"{conf.TENANT_SCHEMA}.folders.id\"))
";
    let results = extract_sqlalchemy_sql("items.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 1);
    let decls = &results[0].declarations;
    assert_eq!(decls.len(), 2);

    let tbl = &decls[0];
    assert_eq!(tbl.certainty, Certainty::Certain);
    let tbl_name = tbl.name.as_ref().expect("table name");
    assert_span_text(tbl_name.span, py, "items", (39, 44, 2, 21, 2, 26));
    assert!(matches!(
        &tbl_name.schema,
        Some(NameSegment::Placeholder(p))
            if p.name.as_deref() == Some("conf.TENANT_SCHEMA")
                && p.style == PlaceholderStyle::HostExpression
                && slice_raw(py, p.span) == "conf.TENANT_SCHEMA"
                && p.span.start_byte == 78
                && p.span.end_byte == 96
    ));
    assert_eq!(tbl.columns.len(), 1);
    let col_full = results[0]
        .column_full_name(tbl, &tbl.columns[0])
        .expect("inline column full name");
    assert!(matches!(
        &col_full.column,
        Some(NameSegment::Identifier(part)) if part.text == "folder_id"
    ));
    assert!(matches!(
        &col_full.schema,
        Some(NameSegment::Placeholder(p))
            if p.name.as_deref() == Some("conf.TENANT_SCHEMA")
    ));

    let fk = &decls[1];
    assert_eq!(fk.kind, SqlDeclKind::ForeignKey);
    assert_eq!(fk.certainty, Certainty::Certain);
    let fk_target = fk.target_name.as_ref().expect("fk target");
    assert_span_text(fk_target.span, py, "folders", (164, 171, 4, 66, 4, 73));
    assert!(matches!(
        &fk_target.schema,
        Some(NameSegment::Placeholder(p))
            if p.name.as_deref() == Some("conf.TENANT_SCHEMA")
                && p.style == PlaceholderStyle::HostExpression
                && p.span.start_byte == 143
                && p.span.end_byte == 163
    ));
    assert_span_text(
        fk.target_columns[0].span,
        py,
        "id",
        (172, 174, 4, 74, 4, 76),
    );
}

#[test]
fn case_35_local_vs_imported_tablename_constant_certainty() {
    let py = "\
from .names import RUNS_TABLE
PLANS_TABLE = \"plans\"

class Plan(Base):
    __tablename__ = PLANS_TABLE

class Run(Base):
    __tablename__ = RUNS_TABLE
";
    let results = extract_sqlalchemy_sql("runs.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 2);

    let plan_tbl = &results[0].declarations[0];
    assert_eq!(plan_tbl.certainty, Certainty::Certain);
    let plan_name = plan_tbl.name.as_ref().expect("plan table name");
    assert_span_text(plan_name.span, py, "plans", (45, 50, 2, 15, 2, 20));

    let run_tbl = &results[1].declarations[0];
    assert_eq!(
        run_tbl.certainty,
        Certainty::Uncertain(UncertaintyReason::ExternalPlaceholder)
    );
    let run_name = run_tbl.name.as_ref().expect("run table name");
    assert!(matches!(
        &run_name.object,
        NameSegment::Placeholder(p)
            if p.name.as_deref() == Some("RUNS_TABLE")
                && p.style == PlaceholderStyle::HostExpression
                && p.span.start_byte == 141
                && p.span.end_byte == 151
    ));
    assert_span_text(run_name.span, py, "RUNS_TABLE", (141, 151, 8, 20, 8, 30));
}

#[test]
fn case_36_mixin_columns_and_bases_preserved() {
    let py = "\
class Dated:
    created_at = Column(DateTime)
    updated_at = Column(DateTime)

class Note(Dated, Base):
    __tablename__ = \"notes\"
    id = Column(Integer, primary_key=True)
";
    let results = extract_sqlalchemy_sql("notes.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 2);

    let dated = &results[0];
    assert!(matches!(
        &dated.origin,
        SqlOrigin::OrmClass {
            class_name,
            bases,
            no_table: true,
            ..
        } if class_name == "Dated" && bases.is_empty()
    ));
    assert_eq!(dated.declarations.len(), 2);
    assert_eq!(dated.declarations[0].kind, SqlDeclKind::Column);
    assert_eq!(dated.declarations[0].name, None);
    assert_eq!(dated.declarations[0].data_type.as_deref(), Some("DateTime"));
    assert_span_text(
        dated.declarations[0].own_columns[0].span,
        py,
        "created_at",
        (17, 27, 2, 4, 2, 14),
    );
    assert_span_text(
        dated.declarations[1].own_columns[0].span,
        py,
        "updated_at",
        (51, 61, 3, 4, 3, 14),
    );

    let note = &results[1];
    assert!(matches!(
        &note.origin,
        SqlOrigin::OrmClass {
            class_name,
            bases,
            no_table: false,
            ..
        } if class_name == "Note" && bases.as_slice() == ["Dated", "Base"]
    ));
    assert_eq!(note.declarations.len(), 2);
    assert_eq!(note.declarations[0].kind, SqlDeclKind::Table);
    assert_eq!(note.declarations[0].columns.len(), 1);
    assert_eq!(
        note.column_full_name(&note.declarations[0], &note.declarations[0].columns[0])
            .and_then(|n| n.column)
            .map(|c| match c {
                NameSegment::Identifier(p) => p.text,
                _ => String::new(),
            })
            .as_deref(),
        Some("id")
    );
    assert_eq!(note.declarations[1].kind, SqlDeclKind::PrimaryKey);
}

#[test]
fn core_table_tuple_table_args_reassigned_consts_and_crlf_work() {
    let py = "\
class Helper:\r\n    pass\r\n\r\nREASSIGNED = \"first\"\r\nif dynamic_flag:\r\n    REASSIGNED = \"second\"\r\n\r\nclass Invoice(Base):\r\n    __tablename__ = REASSIGNED\r\n    __table_args__ = (\r\n        UniqueConstraint(\"tenant\", \"code\", name=\"uq_inv_code\"),\r\n        Index(\"ix_inv_status\", \"status\"),\r\n        ForeignKeyConstraint([\"tenant\"], [\"ref.tenants.id\"]),\r\n        {\"schema\": \"billing\", \"comment\": \"Customer invoices\"},\r\n    )\r\n    tenant = Column(String(64), default=\"acme\", unique=True, index=True, comment=\"Tenant key\")\r\n    code = Column(String(32))\r\n    status = Column(Integer)\r\n\r\nusers_tbl = Table(\r\n    \"users\",\r\n    metadata,\r\n    Column(\"id\", Integer, primary_key=True),\r\n    Column(\"org_id\", Integer, ForeignKey(\"auth.orgs.id\"), nullable=False),\r\n    schema=\"auth\",\r\n    comment=\"Core users\",\r\n)\r\n";
    let results = extract_sqlalchemy_sql("extra.py", py, &SqlParseOptions::default());
    assert_eq!(results.len(), 2);

    // Non-ORM Helper skipped; reassigned constant never guessed.
    let inv = &results[0];
    assert_eq!(
        inv.declarations[0].certainty,
        Certainty::Uncertain(UncertaintyReason::ExternalPlaceholder)
    );
    assert!(matches!(
        &inv.descriptions[0].target,
        DescriptionTarget::Object(tbl) if tbl.schema.as_ref().is_some_and(|s| matches!(s, NameSegment::Identifier(p) if p.text == "billing"))
    ));
    assert_eq!(inv.descriptions[0].text, "Customer invoices");
    assert!(inv.declarations[0].columns.iter().any(|c| c.has_default));
    assert!(
        inv.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::UniqueKey && d.own_columns.len() == 2)
    );
    assert!(
        inv.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::Index && d.target_name.is_some())
    );
    assert!(
        inv.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::ForeignKey)
    );

    let core = &results[1];
    assert_eq!(core.declarations[0].kind, SqlDeclKind::Table);
    assert_eq!(core.descriptions[0].text, "Core users");
    assert!(
        core.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::PrimaryKey)
    );
    assert!(
        core.declarations
            .iter()
            .any(|d| d.kind == SqlDeclKind::ForeignKey)
    );
}

#[test]
fn limits_bound_oversized_and_fact_heavy_models() {
    let py = "\
class Big(Base):
    __tablename__ = \"big\"
    a = Column(Integer, primary_key=True)
    b = Column(Integer, unique=True)
    c = Column(Integer, ForeignKey(\"other.id\"), index=True)
";
    let file_opts = SqlParseOptions {
        limits: SqlLimits {
            max_file_bytes: 16,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let oversized = extract_sqlalchemy_sql("big.py", py, &file_opts);
    assert_eq!(oversized.len(), 1);
    assert!(oversized[0].limits_hit.contains(&LimitHit::MaxFileBytes));
    assert_eq!(oversized[0].dropped.statements, 1);

    let depth_opts = SqlParseOptions {
        limits: SqlLimits {
            max_tree_depth: 2,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let deep = extract_sqlalchemy_sql("big.py", py, &depth_opts);
    assert_eq!(deep.len(), 1);
    assert!(deep[0].limits_hit.contains(&LimitHit::MaxTreeDepth));

    let fact_opts = SqlParseOptions {
        limits: SqlLimits {
            max_facts_per_file: 2,
            ..SqlLimits::default()
        },
        ..SqlParseOptions::default()
    };
    let res = extract_sqlalchemy_sql("big.py", py, &fact_opts);
    assert_eq!(res.len(), 1);
    assert!(res[0].limits_hit.contains(&LimitHit::MaxFactsPerFile));
    assert_eq!(res[0].fact_count(), 0);
    assert!(
        res[0].declarations.is_empty(),
        "decls={:?}",
        res[0].declarations
    );
    assert!(res[0].dropped.declarations >= 2);
}

const SQLALCHEMY_CASE_FILES: &[&str] = &[
    "33-sqlalchemy-class",
    "34-sqlalchemy-schema-from-a-setting",
    "35-sqlalchemy-name-from-a-constant",
    "36-sqlalchemy-shared-columns",
];

fn json_subset_diff(
    expected: &serde_json::Value,
    actual: &serde_json::Value,
    ctx: &str,
    errs: &mut Vec<String>,
) {
    match (expected, actual) {
        (serde_json::Value::Object(exp_map), serde_json::Value::Object(act_map)) => {
            for (k, exp_v) in exp_map {
                let Some(act_v) = act_map.get(k) else {
                    errs.push(format!("{ctx}: missing key `{k}`"));
                    continue;
                };
                json_subset_diff(exp_v, act_v, &format!("{ctx}.{k}"), errs);
            }
        }
        (serde_json::Value::Array(exp_arr), serde_json::Value::Array(act_arr)) => {
            if exp_arr.len() != act_arr.len() {
                errs.push(format!(
                    "{ctx}: array length {} != actual {}",
                    exp_arr.len(),
                    act_arr.len()
                ));
                return;
            }
            for (idx, (e, a)) in exp_arr.iter().zip(act_arr.iter()).enumerate() {
                json_subset_diff(e, a, &format!("{ctx}[{idx}]"), errs);
            }
        }
        _ if expected != actual => {
            errs.push(format!("{ctx}: expected {expected} != actual {actual}"));
        }
        _ => {}
    }
}

fn hydrate_sa_names(val: &mut serde_json::Value) {
    match val {
        serde_json::Value::Object(map) => {
            if map.contains_key("object") && map.contains_key("span") {
                for key in [
                    "server", "database", "schema", "package", "column", "db_link",
                ] {
                    map.entry(key).or_insert(serde_json::Value::Null);
                }
            }
            for child in map.values_mut() {
                hydrate_sa_names(child);
            }
        }
        serde_json::Value::Array(arr) => {
            for item in arr {
                hydrate_sa_names(item);
            }
        }
        _ => {}
    }
}

fn expand_sa_col_decl(
    res: &SqlFileParseResult,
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
        name: res.column_full_name(parent, col),
        parent_id: Some(parent.id),
        span: col.name.span(),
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

fn hydrate_sa_decl(val: &mut serde_json::Value) {
    let Some(map) = val.as_object_mut() else {
        return;
    };
    for (key, default) in [
        ("migration_section", serde_json::json!("None")),
        (
            "placement",
            serde_json::json!({
                "scope_idx": 0,
                "if_exists_clause": false,
                "conditional": false,
            }),
        ),
        ("name", serde_json::Value::Null),
        ("parent_id", serde_json::Value::Null),
        ("data_type", serde_json::Value::Null),
        ("nullable", serde_json::Value::Null),
        ("has_default", serde_json::Value::Bool(false)),
        ("columns", serde_json::json!([])),
        ("own_columns", serde_json::json!([])),
        ("target_name", serde_json::Value::Null),
        ("target_columns", serde_json::json!([])),
        ("table_relation", serde_json::Value::Null),
        ("trigger_action", serde_json::Value::Null),
        ("params", serde_json::json!([])),
        ("return_type", serde_json::Value::Null),
        ("certainty", serde_json::json!("Certain")),
    ] {
        map.entry(key).or_insert(default);
    }
}

fn expand_result_for_sa_fixture(res: &SqlFileParseResult) -> serde_json::Value {
    let mut keyed: Vec<((u8, u32, u8), serde_json::Value)> = Vec::new();
    for gd in &res.declarations {
        let mut v = serde_json::to_value(gd).expect("serialize decl");
        hydrate_sa_names(&mut v);
        hydrate_sa_decl(&mut v);
        let rank = u8::from(gd.kind != SqlDeclKind::Table);
        keyed.push(((rank, gd.span.start_byte, rank), v));
        for col in &gd.columns {
            let cd = expand_sa_col_decl(res, gd, col);
            let mut cv = serde_json::to_value(&cd).expect("serialize col decl");
            hydrate_sa_names(&mut cv);
            hydrate_sa_decl(&mut cv);
            keyed.push(((1u8, col.span().start_byte, 0u8), cv));
        }
    }
    keyed.sort_by_key(|(key, _)| *key);
    let expanded_decls: Vec<serde_json::Value> = keyed.into_iter().map(|(_, val)| val).collect();
    let mut out = serde_json::to_value(res).expect("serialize result");
    hydrate_sa_names(&mut out);
    if let Some(obj) = out.as_object_mut() {
        obj.insert(
            "declarations".to_owned(),
            serde_json::Value::Array(expanded_decls),
        );
    }
    out
}

fn check_sqlalchemy_case(case_dir: &std::path::Path, case_name: &str) -> Result<String, String> {
    let py_path = case_dir.join(format!("{case_name}.py"));
    let json_path = case_dir.join(format!("{case_name}.json"));
    let py = std::fs::read_to_string(&py_path)
        .map_err(|e| format!("read {}: {e}", py_path.display()))?;
    let json_src = std::fs::read_to_string(&json_path)
        .map_err(|e| format!("read {}: {e}", json_path.display()))?;
    let doc: serde_json::Value = serde_json::from_str(&json_src)
        .map_err(|e| format!("parse {}: {e}", json_path.display()))?;

    let results =
        extract_sqlalchemy_sql(&format!("{case_name}.py"), &py, &SqlParseOptions::default());
    let actual_results =
        serde_json::Value::Array(results.iter().map(expand_result_for_sa_fixture).collect());
    let expected = &doc["expected"];

    let mut errs = Vec::new();
    if let Some(exp_list) = expected.get("results") {
        json_subset_diff(
            exp_list,
            &actual_results,
            &format!("{case_name}.results"),
            &mut errs,
        );
    } else {
        let act_arr = actual_results.as_array().map_or(&[][..], Vec::as_slice);
        if act_arr.len() == 1 {
            json_subset_diff(expected, &act_arr[0], case_name, &mut errs);
        } else {
            errs.push(format!(
                "{case_name}: expected 1 result, got {}",
                act_arr.len()
            ));
        }
    }

    if errs.is_empty() {
        Ok(format!("{} result(s) exact", results.len()))
    } else {
        Err(errs.join("; "))
    }
}

#[test]
fn shared_sql_fixtures_sqlalchemy_match_all_4_cases() {
    let Ok(dir) = std::env::var("ELITEA_SQL_FIXTURE_DIR") else {
        return;
    };
    if dir.trim().is_empty() {
        return;
    }
    let case_dir = std::path::Path::new(&dir);
    let mut failures = Vec::new();
    for case_name in SQLALCHEMY_CASE_FILES {
        match check_sqlalchemy_case(case_dir, case_name) {
            Ok(note) => println!("ORM_CASE {case_name}: RIGHT ({note})"),
            Err(err) => {
                println!("ORM_CASE {case_name}: WRONG ({err})");
                failures.push(format!("{case_name}: {err}"));
            }
        }
    }
    assert!(
        failures.is_empty(),
        "SQLAlchemy shared cases failed ({}/{}):\n{}",
        failures.len(),
        SQLALCHEMY_CASE_FILES.len(),
        failures.join("\n")
    );
}

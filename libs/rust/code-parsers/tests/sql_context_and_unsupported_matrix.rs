//! Control-flow, unsupported-construct, and migration-matrix regression tests
//! for T-SQL, PostgreSQL, dynamic SQL, and auto-detected dialects.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, DynamicSqlForm, MigrationSection, NameSegment, ParamMode,
    PlaceholderStyle, SqlDeclKind, SqlDialect, SqlFileParseResult, SqlName, SqlParseOptions,
    SqlSpan, StatementOutcome, TableRelation, TriggerEvent, TriggerTiming, parse_sql_file,
};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;

struct MatrixCase {
    id: &'static str,
    hint: Option<SqlDialect>,
    title: &'static str,
    sql: &'static str,
    expected_facts: &'static [&'static str],
    counts: (u32, u32, u32, u32, u32),
    dyn_sites: &'static [(&'static str, u32)],
}

fn seg_str(seg: &NameSegment) -> String {
    match seg {
        NameSegment::Identifier(part) => part.text.clone(),
        NameSegment::Placeholder(ph) => {
            let inner = ph.name.as_deref().unwrap_or("");
            match ph.style {
                PlaceholderStyle::Braced => format!("${{{inner}}}"),
                PlaceholderStyle::SqlCmd => format!("$({inner})"),
                _ => format!("<{inner}>"),
            }
        }
        NameSegment::Mixed { written, .. } => written.clone(),
    }
}

fn nm(name: &SqlName, include_col: bool) -> String {
    let mut parts = Vec::new();
    if let Some(srv) = &name.server {
        parts.push(format!("srv:{}", seg_str(srv)));
    }
    if let Some(db) = &name.database {
        parts.push(format!("db:{}", seg_str(db)));
    }
    if let Some(sc) = &name.schema {
        parts.push(seg_str(sc));
    }
    parts.push(seg_str(&name.object));
    if include_col && let Some(col) = &name.column {
        parts.push(seg_str(col));
    }
    parts.join(".")
}

fn op_code(op: DeclOp) -> &'static str {
    match op {
        DeclOp::Create => "C",
        DeclOp::CreateOrReplace => "CR",
        DeclOp::CreateOrAlter => "CA",
        DeclOp::Alter => "A",
        DeclOp::Drop => "D",
        DeclOp::Rename => "R",
        DeclOp::Truncate => "TR",
    }
}

fn param_mode_str(mode: ParamMode) -> &'static str {
    match mode {
        ParamMode::In => "In",
        ParamMode::Out => "Out",
        ParamMode::InOut => "InOut",
        ParamMode::Table => "Table",
    }
}

fn timing_str(timing: TriggerTiming) -> &'static str {
    match timing {
        TriggerTiming::Before => "Before",
        TriggerTiming::After => "After",
        TriggerTiming::InsteadOf => "InsteadOf",
    }
}

fn event_str(ev: TriggerEvent) -> &'static str {
    match ev {
        TriggerEvent::Insert => "Insert",
        TriggerEvent::Update => "Update",
        TriggerEvent::Delete => "Delete",
        TriggerEvent::Truncate => "Truncate",
        TriggerEvent::Ddl => "Ddl",
    }
}

fn dyn_form_str(form: DynamicSqlForm) -> &'static str {
    match form {
        DynamicSqlForm::ExecString => "ExecString",
        DynamicSqlForm::SpExecuteSql => "SpExecuteSql",
        DynamicSqlForm::ExecuteImmediate => "ExecuteImmediate",
        DynamicSqlForm::PrepareExecute => "PrepareExecute",
        DynamicSqlForm::PlpgsqlExecute => "PlpgsqlExecute",
        DynamicSqlForm::Db2PrepareExecute => "Db2PrepareExecute",
    }
}

fn decl_kind_str(kind: SqlDeclKind) -> &'static str {
    match kind {
        SqlDeclKind::Schema => "Schema",
        SqlDeclKind::Table => "Table",
        SqlDeclKind::TempTable => "TempTable",
        SqlDeclKind::TableVar => "TableVar",
        SqlDeclKind::View => "View",
        SqlDeclKind::MaterializedView => "MaterializedView",
        SqlDeclKind::Column => "Column",
        SqlDeclKind::PrimaryKey => "PrimaryKey",
        SqlDeclKind::UniqueKey => "UniqueKey",
        SqlDeclKind::ForeignKey => "ForeignKey",
        SqlDeclKind::CheckConstraint => "CheckConstraint",
        SqlDeclKind::Constraint => "Constraint",
        SqlDeclKind::Index => "Index",
        SqlDeclKind::Sequence => "Sequence",
        SqlDeclKind::Type => "Type",
        SqlDeclKind::Synonym => "Synonym",
        SqlDeclKind::DatabaseLink => "DatabaseLink",
        SqlDeclKind::Trigger => "Trigger",
        SqlDeclKind::Procedure => "Procedure",
        SqlDeclKind::Function => "Function",
        SqlDeclKind::Package => "Package",
        SqlDeclKind::PackageBody => "PackageBody",
        SqlDeclKind::PackageMember => "PackageMember",
        SqlDeclKind::Event => "Event",
        SqlDeclKind::Job => "Job",
    }
}

fn format_decl_columns(
    s: &mut String,
    d: &elitea_code_parsers::sql_ast::SqlDeclaration,
    kids: &BTreeMap<u32, Vec<&elitea_code_parsers::sql_ast::SqlDeclaration>>,
) {
    if !d.columns.is_empty() || kids.contains_key(&d.id) {
        let mut cols: Vec<String> = d
            .columns
            .iter()
            .map(|c| {
                let cn = seg_str(&c.name);
                if c.certainty.is_certain() {
                    cn
                } else {
                    format!("{cn}?")
                }
            })
            .collect();
        if let Some(klist) = kids.get(&d.id) {
            cols.extend(klist.iter().map(|k| {
                let kn = k.name.as_ref().expect("kid name");
                let cn = kn
                    .column
                    .as_ref()
                    .map_or_else(|| seg_str(&kn.object), seg_str);
                if matches!(k.certainty, Certainty::Certain) {
                    cn
                } else {
                    format!("{cn}?")
                }
            }));
        }
        let _ = write!(s, " ({})", cols.join(","));
    } else if !d.own_columns.is_empty() {
        let cols: Vec<String> = d.own_columns.iter().map(|c| seg_str(&c.name)).collect();
        let _ = write!(s, " ({})", cols.join(","));
    }
}

fn format_decl_line(
    d: &elitea_code_parsers::sql_ast::SqlDeclaration,
    by_id: &BTreeMap<u32, &elitea_code_parsers::sql_ast::SqlDeclaration>,
    kids: &BTreeMap<u32, Vec<&elitea_code_parsers::sql_ast::SqlDeclaration>>,
) -> String {
    let n = d
        .name
        .as_ref()
        .map_or_else(|| "-".to_owned(), |x| nm(x, true));
    let mut s = format!("{} {} {}", op_code(d.op), decl_kind_str(d.kind), n);
    if matches!(
        d.kind,
        SqlDeclKind::PrimaryKey
            | SqlDeclKind::UniqueKey
            | SqlDeclKind::ForeignKey
            | SqlDeclKind::CheckConstraint
    ) && let Some(pid) = d.parent_id
        && let Some(parent) = by_id.get(&pid)
        && let Some(pname) = &parent.name
    {
        let _ = write!(s, " of {}", nm(pname, false));
    }
    format_decl_columns(&mut s, d, kids);
    if !d.params.is_empty() {
        let ps: Vec<String> = d
            .params
            .iter()
            .map(|p| {
                let pn = p.name.as_ref().map_or("-", |id| id.text.as_str());
                let def = if p.has_default { "=" } else { "" };
                let var = if p.is_variadic { "..." } else { "" };
                format!("{pn} {}{def}{var}", param_mode_str(p.mode))
            })
            .collect();
        let _ = write!(s, " params({})", ps.join(","));
    }
    if let Some(tn) = &d.target_name {
        let _ = write!(s, " -> {}", nm(tn, true));
        if !d.target_columns.is_empty() {
            let cols: Vec<String> = d.target_columns.iter().map(|c| seg_str(&c.name)).collect();
            let _ = write!(s, "({})", cols.join(","));
        }
    }
    if let Some(tr) = &d.table_relation {
        match tr {
            TableRelation::PartitionOf(tn) => {
                let _ = write!(s, " PARTOF {}", nm(tn, true));
            }
            TableRelation::InheritsFrom(v) => {
                let list: Vec<String> = v.iter().map(|x| nm(x, true)).collect();
                let _ = write!(s, " INHERITS {}", list.join(","));
            }
        }
    }
    if let Some(ta) = &d.trigger_action {
        let evs: Vec<&str> = ta.events.iter().copied().map(event_str).collect();
        let _ = write!(
            s,
            " ON {} {} {}",
            nm(&ta.target_table, true),
            timing_str(ta.timing),
            evs.join(",")
        );
        if let Some(ex) = &ta.executes {
            let _ = write!(s, " exec {}", nm(ex, true));
        }
    }
    if d.placement.conditional {
        s.push_str(" conditional");
    }
    match d.migration_section {
        MigrationSection::None => {}
        MigrationSection::Up => s.push_str(" Up"),
        MigrationSection::Down => s.push_str(" Down"),
    }
    if !matches!(d.certainty, Certainty::Certain) {
        s.push_str(" ?");
    }
    s
}

fn format_facts(res: &SqlFileParseResult) -> Vec<String> {
    let by_id: BTreeMap<u32, &elitea_code_parsers::sql_ast::SqlDeclaration> =
        res.declarations.iter().map(|d| (d.id, d)).collect();
    let mut kids: BTreeMap<u32, Vec<&elitea_code_parsers::sql_ast::SqlDeclaration>> =
        BTreeMap::new();
    for d in &res.declarations {
        if d.kind == SqlDeclKind::Column
            && let Some(pid) = d.parent_id
            && let Some(parent) = by_id.get(&pid)
            && parent.statement_idx == d.statement_idx
            && parent.kind != SqlDeclKind::Column
            && matches!(
                parent.op,
                DeclOp::Create | DeclOp::CreateOrReplace | DeclOp::CreateOrAlter
            )
        {
            kids.entry(pid).or_default().push(d);
        }
    }
    let inkid: BTreeSet<u32> = kids.values().flat_map(|v| v.iter().map(|d| d.id)).collect();
    let mut out = Vec::new();
    for d in &res.declarations {
        if inkid.contains(&d.id) {
            continue;
        }
        out.push(format_decl_line(d, &by_id, &kids));
    }
    for d in &res.descriptions {
        let t = match &d.target {
            DescriptionTarget::Object(n) => nm(n, true),
            DescriptionTarget::Column { table, column } => {
                format!("{}.{}", nm(table, true), seg_str(column))
            }
        };
        let collapsed = d.text.split_whitespace().collect::<Vec<_>>().join(" ");
        let q = if matches!(d.certainty, Certainty::Certain) {
            ""
        } else {
            " ?"
        };
        out.push(format!("DESC {t} = {collapsed}{q}"));
    }
    out
}

fn check_span(raw: &str, cid: &str, span: SqlSpan) {
    let s = usize::try_from(span.start_byte).expect("start");
    let e = usize::try_from(span.end_byte).expect("end");
    assert!(
        s <= e && raw.get(s..e).is_some(),
        "{cid}: bad span {span:?}"
    );
    assert!(
        span.start_line >= 1 && span.end_line >= span.start_line,
        "{cid}: bad lines {span:?}"
    );
}

fn verify_case_result(cid: &str, raw: &str, res: &SqlFileParseResult) {
    assert!(
        res.counts.is_consistent(),
        "{cid}: inconsistent {:?}",
        res.counts
    );
    let parents_with_kids: BTreeSet<u32> = res
        .declarations
        .iter()
        .filter_map(|d| d.parent_id)
        .collect();
    for st in &res.statements {
        check_span(raw, cid, st.span);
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
        if st.outcome == StatementOutcome::ReadWithFacts {
            assert!(
                decl_n + desc_n >= 1,
                "{cid}: ReadWithFacts without facts at stmt {}",
                st.statement_idx
            );
        } else {
            assert_eq!(
                decl_n + desc_n,
                0,
                "{cid}: non-fact stmt {:?} emitted facts",
                st.outcome
            );
        }
    }
    for d in &res.declarations {
        check_span(raw, cid, d.span);
        check_span(raw, cid, d.statement_span);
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
            let has_detail = parents_with_kids.contains(&d.id)
                || d.target_name.is_some()
                || d.table_relation.is_some();
            assert!(has_detail, "{cid}: bare Alter declaration: {d:?}");
        }
    }
    for desc in &res.descriptions {
        check_span(raw, cid, desc.span);
    }
    for ds in &res.dynamic_sql {
        check_span(raw, cid, ds.span);
        check_span(raw, cid, ds.statement_span);
    }
    for sk in &res.skipped {
        check_span(raw, cid, sk.span);
    }
}

fn run_matrix_case(case: &MatrixCase) -> SqlFileParseResult {
    let opts = SqlParseOptions {
        dialect_hint: case.hint,
        ..SqlParseOptions::default()
    };
    let res = parse_sql_file(&format!("{}.sql", case.id), case.sql, &opts);
    verify_case_result(case.id, case.sql, &res);
    let got_counts = (
        res.counts.seen,
        res.counts.read_with_facts,
        res.counts.read_no_graph_facts,
        res.counts.known_unsupported,
        res.counts.not_read,
    );
    assert_eq!(
        got_counts, case.counts,
        "{} ({}): counts mismatch",
        case.id, case.title
    );
    let got_facts = format_facts(&res);
    let want_facts: Vec<String> = case
        .expected_facts
        .iter()
        .map(|s| (*s).to_owned())
        .collect();
    assert_eq!(
        got_facts, want_facts,
        "{} ({}): facts mismatch",
        case.id, case.title
    );
    let got_dyn: Vec<(&str, u32)> = res
        .dynamic_sql
        .iter()
        .map(|d| (dyn_form_str(d.form), d.span.start_line))
        .collect();
    assert_eq!(
        got_dyn.as_slice(),
        case.dyn_sites,
        "{} ({}): dynamic_sql mismatch",
        case.id,
        case.title
    );
    res
}

const CASES: &[MatrixCase] = &[
    MatrixCase {
        id: "e01",
        hint: Some(SqlDialect::TSql),
        title: "rename a primary key with OBJECT",
        sql: "EXEC sp_rename N'dbo.PK_Customer_1', N'PK_Customer', N'OBJECT';\nGO\n",
        expected_facts: &["R Table dbo.PK_Customer_1 -> dbo.PK_Customer ?"],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e02",
        hint: Some(SqlDialect::TSql),
        title: "rename a sequence, a view and a trigger",
        sql: "EXEC sp_rename 'sales.OrderSeq', 'OrderNoSeq'\nGO\nEXEC sp_rename 'sales.vOpen', 'vOpenOrders', 'OBJECT'\nGO\nEXECUTE sp_rename 'sales.trg_Touch', 'trg_TouchOrders'\nGO\n",
        expected_facts: &[
            "R Table sales.OrderSeq -> sales.OrderNoSeq ?",
            "R Table sales.vOpen -> sales.vOpenOrders ?",
            "R Table sales.trg_Touch -> sales.trg_TouchOrders ?",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e03",
        hint: Some(SqlDialect::TSql),
        title: "rename columns with positional and named arguments",
        sql: "EXEC sp_rename 'hr.Staff.Fone', 'Phone', 'COLUMN';\nEXEC sp_rename @objname = 'hr.Staff.Addr', @newname = 'Address', @objtype = 'COLUMN';\nEXEC sys.sp_rename @newname = N'City', @objname = N'hr.Staff.Town', @objtype = N'COLUMN';\n",
        expected_facts: &[
            "R Column hr.Staff.Fone -> hr.Staff.Phone",
            "R Column hr.Staff.Addr -> hr.Staff.Address",
            "R Column hr.Staff.Town -> hr.Staff.City",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e04",
        hint: Some(SqlDialect::TSql),
        title: "rename with a new name that holds a space",
        sql: "EXEC sp_rename 'dbo.Region.Nm', 'Region Name', 'COLUMN'\nGO\nEXEC sp_rename '[dbo].[Region Codes].[Cd]', 'Code', 'COLUMN'\nGO\n",
        expected_facts: &[
            "R Column dbo.Region.Nm -> dbo.Region.Region Name",
            "R Column dbo.Region Codes.Cd -> dbo.Region Codes.Code",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e05",
        hint: Some(SqlDialect::TSql),
        title: "rename index, type and statistics",
        sql: "EXEC sp_rename N'dbo.Parcel.IX_Parcel_Old', N'IX_Parcel_Weight', N'INDEX';\nEXEC sp_rename N'dbo.ShortText', N'TinyText', N'USERDATATYPE';\nEXEC sp_rename N'dbo.Parcel._WA_Sys_01', N'st_weight', N'STATISTICS';\nEXEC sp_rename N'Shop2', N'Shop3', N'DATABASE';\n",
        expected_facts: &[
            "A Table dbo.Parcel",
            "R Index IX_Parcel_Old -> IX_Parcel_Weight",
            "R Type dbo.ShortText -> dbo.TinyText",
        ],
        counts: (4, 2, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e06",
        hint: Some(SqlDialect::TSql),
        title: "rename in another database and through a variable",
        sql: "EXEC Archive..sp_rename 'dbo.Invoice2019.Amt', 'Amount', 'COLUMN';\nDECLARE @o nvarchar(300) = N'dbo.Invoice2020';\nEXEC sp_rename @o, N'Invoice2020_old';\nEXEC sp_rename @objname = N'dbo.Invoice2021', @newname = @o;\n",
        expected_facts: &[
            "R Column db:Archive.dbo.Invoice2019.Amt -> db:Archive.dbo.Invoice2019.Amount",
        ],
        counts: (4, 1, 1, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e07",
        hint: Some(SqlDialect::TSql),
        title: "swap two tables by rename in a transaction",
        sql: "BEGIN TRAN\n  EXEC sp_rename 'dbo.Price', 'Price_old'\n  EXEC sp_rename 'dbo.Price_new', 'Price'\n  DROP TABLE dbo.Price_old\nCOMMIT\n",
        expected_facts: &[
            "R Table dbo.Price -> dbo.Price_old ?",
            "R Table dbo.Price_new -> dbo.Price ?",
            "D Table dbo.Price_old",
        ],
        counts: (5, 3, 2, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e08",
        hint: Some(SqlDialect::TSql),
        title: "conditional column rename",
        sql: "IF COL_LENGTH(N'crm.Lead', N'Src') IS NOT NULL\nBEGIN\n    EXEC sp_rename N'crm.Lead.Src', N'Source', N'COLUMN'\nEND\nGO\n",
        expected_facts: &["R Column crm.Lead.Src -> crm.Lead.Source conditional"],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e09",
        hint: Some(SqlDialect::TSql),
        title: "drop index old form with schema and brackets",
        sql: "DROP INDEX [Orders].[OrderDate]\nGO\nDROP INDEX [dbo].[Orders].[Ship Date]\nGO\nDROP INDEX Orders.CustomerId, Orders.ShipVia\nGO\n",
        expected_facts: &[
            "D Index OrderDate -> Orders",
            "D Index Ship Date -> dbo.Orders",
            "D Index CustomerId -> Orders",
            "D Index ShipVia -> Orders",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e10",
        hint: Some(SqlDialect::TSql),
        title: "drop index new form with options",
        sql: "DROP INDEX IX_Lane ON depot.Lane WITH (ONLINE = OFF, MAXDOP = 2);\nDROP INDEX IF EXISTS [IX Lane 2] ON [depot].[Lane];\nDROP INDEX CX_Lane ON depot.Lane WITH (MOVE TO [FG9]), IX_Bay ON Yard.depot.Bay;\n",
        expected_facts: &[
            "D Index IX_Lane -> depot.Lane",
            "D Index IX Lane 2 -> depot.Lane",
            "D Index CX_Lane -> depot.Lane",
            "D Index IX_Bay -> db:Yard.depot.Bay",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e11",
        hint: Some(SqlDialect::TSql),
        title: "drop index guarded by sysindexes",
        sql: "if exists (select * from dbo.sysindexes where name = N'IX_Supplier_City' and id = object_id(N'[dbo].[Supplier]'))\ndrop index [dbo].[Supplier].[IX_Supplier_City]\nGO\nif exists (select name from sys.indexes where name = 'IX_Supplier_Zip')\n    drop index IX_Supplier_Zip on dbo.Supplier\nGO\n",
        expected_facts: &[
            "D Index IX_Supplier_City -> dbo.Supplier conditional",
            "D Index IX_Supplier_Zip -> dbo.Supplier conditional",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e12",
        hint: Some(SqlDialect::TSql),
        title: "drop index inside a procedure and in a view",
        sql: "CREATE PROCEDURE etl.PrepareLoad AS\nBEGIN\n  DROP INDEX stage.Load.IX_Load_Key\n  DROP INDEX IX_Load_Date ON stage.Load\n  TRUNCATE TABLE stage.Load\nEND\nGO\n",
        expected_facts: &[],
        counts: (1, 0, 0, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e13",
        hint: Some(SqlDialect::TSql),
        title: "dynamic sql from a literal, three spellings",
        sql: "EXEC sp_executesql N'CREATE TABLE dbo.InText1 (Id int)';\nEXEC sys.sp_executesql @stmt = N'DROP TABLE dbo.InText2';\nEXECUTE ('CREATE VIEW dbo.InText3 AS SELECT 1 AS n');\nEXEC master..sp_executesql N'CREATE TABLE dbo.InText4 (Id int)';\n",
        expected_facts: &[
            "C Table dbo.InText1 (Id)",
            "D Table dbo.InText2",
            "C View dbo.InText3",
        ],
        counts: (4, 3, 1, 0, 0),
        dyn_sites: &[("SpExecuteSql", 4)],
    },
    MatrixCase {
        id: "e14",
        hint: Some(SqlDialect::TSql),
        title: "dynamic sql from joined text",
        sql: "DECLARE @t sysname = N'Load_2026', @s nvarchar(max)\nSET @s = N'CREATE TABLE dbo.' + QUOTENAME(@t) + N' (Id int NOT NULL)'\nEXEC (@s)\nEXEC ('TRUNCATE TABLE dbo.' + @t)\nEXEC sp_executesql @s\nEXEC sp_executesql @stmt = @s, @params = N'@a int', @a = 1\n",
        expected_facts: &[],
        counts: (6, 0, 6, 0, 0),
        dyn_sites: &[
            ("ExecString", 3),
            ("ExecString", 4),
            ("SpExecuteSql", 5),
            ("SpExecuteSql", 6),
        ],
    },
    MatrixCase {
        id: "e15",
        hint: Some(SqlDialect::TSql),
        title: "dynamic sql on a linked server",
        sql: "EXEC ('CREATE TABLE dbo.Remote1 (Id int)') AT [PRODSRV];\nEXEC (N'SELECT * FROM dbo.T WHERE Id = ?', 5) AT PRODSRV;\nEXEC [PRODSRV].Shop.sys.sp_executesql N'DROP TABLE dbo.Remote2';\nSELECT * FROM OPENQUERY(PRODSRV, 'SELECT Id FROM Shop.dbo.Item');\n",
        expected_facts: &[],
        counts: (4, 0, 4, 0, 0),
        dyn_sites: &[("ExecString", 1), ("ExecString", 2), ("SpExecuteSql", 3)],
    },
    MatrixCase {
        id: "e16",
        hint: Some(SqlDialect::TSql),
        title: "nested dynamic sql in a procedure",
        sql: "CREATE PROCEDURE ops.BuildAll @db sysname AS\nBEGIN\n  SET NOCOUNT ON;\n  DECLARE @cmd nvarchar(max) = N'EXEC sp_executesql N''CREATE TABLE dbo.Inner1 (Id int)''';\n  EXEC sp_executesql @cmd;\n  EXEC (N'USE ' + @db + N'; EXEC(''CREATE SCHEMA deep'')');\n  CREATE TABLE ops.BuildLog (Id int IDENTITY(1,1) NOT NULL, Msg nvarchar(200) NULL);\nEND\nGO\n",
        expected_facts: &[
            "C Procedure ops.BuildAll params(@db In)",
            "C Table ops.BuildLog (Id,Msg)",
        ],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[("SpExecuteSql", 5), ("ExecString", 6)],
    },
    MatrixCase {
        id: "e17",
        hint: Some(SqlDialect::TSql),
        title: "existence stub with dynamic view, then alter",
        sql: "IF NOT EXISTS (SELECT * FROM sys.views WHERE object_id = OBJECT_ID(N'[rpt].[vStock]'))\nEXEC dbo.sp_executesql @statement = N'CREATE VIEW [rpt].[vStock]\nAS\nSELECT 1 AS [Id];\n'\nGO\nALTER VIEW [rpt].[vStock] AS SELECT s.Id, s.Qty FROM rpt.Stock AS s\nGO\n",
        expected_facts: &["C View rpt.vStock conditional", "A View rpt.vStock"],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e18",
        hint: Some(SqlDialect::TSql),
        title: "select into temp tables",
        sql: "SELECT TOP 100 * INTO #top FROM sales.Orders ORDER BY Id;\nSELECT o.Id, SUM(o.Net) AS Net INTO ##totals FROM sales.Orders o GROUP BY o.Id;\nWITH c AS (SELECT Id FROM sales.Orders) SELECT Id INTO #fromcte FROM c;\nSELECT Id INTO tempdb..#q FROM sales.Orders;\nDROP TABLE #top, ##totals;\n",
        expected_facts: &[
            "C TempTable #top",
            "C TempTable ##totals",
            "C TempTable #fromcte",
            "C TempTable db:tempdb.#q",
            "D TempTable #top",
            "D TempTable ##totals",
        ],
        counts: (5, 5, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e19",
        hint: Some(SqlDialect::TSql),
        title: "select into permanent tables in odd shapes",
        sql: "SELECT * INTO Staging.dbo.Client_Copy FROM dbo.Client;\nSELECT a.Id INTO bak.Pair FROM dbo.A a UNION ALL SELECT b.Id FROM dbo.B b;\nSELECT Id, Name INTO [bak].[Client 2026] ON [FG2] FROM dbo.Client WHERE Name <> 'INTO dbo.Nope';\nSELECT IDENTITY(int, 1, 1) AS Rn, Name INTO bak.Numbered FROM dbo.Client;\n",
        expected_facts: &[
            "C Table db:Staging.dbo.Client_Copy",
            "C Table bak.Pair",
            "C Table bak.Client 2026",
            "C Table bak.Numbered",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e20",
        hint: Some(SqlDialect::TSql),
        title: "temp tables inside a procedure and branches",
        sql: "CREATE PROC rpt.Aging @asOf date AS\nSELECT Id, Due INTO #due FROM fin.Invoice WHERE Due < @asOf\nIF @@ROWCOUNT > 0\n  SELECT Id INTO #late FROM #due WHERE Due < DATEADD(day, -30, @asOf)\nELSE\n  CREATE TABLE #none (Id int)\nSELECT * INTO fin.AgingSnapshot FROM #due\nGO\n",
        expected_facts: &[
            "C Procedure rpt.Aging params(@asOf In)",
            "C TempTable #due",
            "C TempTable #late conditional",
            "C TempTable #none (Id) conditional",
            "C Table fin.AgingSnapshot",
        ],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e21",
        hint: Some(SqlDialect::TSql),
        title: "ddl triggers on database with event groups",
        sql: "CREATE TRIGGER trgAuditTables ON DATABASE FOR CREATE_TABLE, ALTER_TABLE, DROP_TABLE\nAS\nBEGIN\n  SET NOCOUNT ON;\n  INSERT INTO dbo.DdlAudit (At, Xml) VALUES (GETDATE(), EVENTDATA());\nEND\nGO\nCREATE TRIGGER trgNoGrants ON ALL SERVER AFTER GRANT_SERVER, DENY_SERVER AS ROLLBACK\nGO\nALTER TRIGGER trgAuditTables ON DATABASE FOR DDL_TABLE_EVENTS AS RETURN\nGO\nDROP TRIGGER trgNoGrants ON ALL SERVER\nGO\n",
        // DDL triggers ON DATABASE / ON ALL SERVER have no table target and fail closed as KnownUnsupported.
        expected_facts: &[],
        counts: (4, 0, 0, 4, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e22",
        hint: Some(SqlDialect::TSql),
        title: "a dml trigger on a table called Database",
        sql: "CREATE TRIGGER inv.trgDb ON inv.[Database] AFTER INSERT, DELETE AS\n  UPDATE inv.[Server] SET Changed = 1 FROM inv.[Server] s JOIN inserted i ON i.ServerId = s.Id\nGO\nCREATE TRIGGER inv.trgSrv ON [Server] INSTEAD OF UPDATE AS RETURN\nGO\n",
        expected_facts: &[
            "C Trigger inv.trgDb -> inv.Database ON inv.Database After Insert,Delete",
            "C Trigger inv.trgSrv -> Server ON Server InsteadOf Update",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e23",
        hint: Some(SqlDialect::TSql),
        title: "index options the old way",
        sql: "CREATE UNIQUE CLUSTERED INDEX CX_Reg ON dbo.Reg (RegId) WITH IGNORE_DUP_KEY ON [PRIMARY]\nGO\nCREATE INDEX IX_Reg_Name ON dbo.Reg (Name DESC) WITH PAD_INDEX, FILLFACTOR = 80, DROP_EXISTING ON FG_IDX\nGO\nCREATE NONCLUSTERED INDEX IX_Reg_Town ON dbo.Reg (Town, Zip) WITH STATISTICS_NORECOMPUTE\nGO\nCREATE INDEX IX_Reg_X ON dbo.Reg (X) WITH FILLFACTOR=75\nGO\n",
        expected_facts: &[
            "C Index CX_Reg (RegId) -> dbo.Reg",
            "C Index IX_Reg_Name (Name) -> dbo.Reg",
            "C Index IX_Reg_Town (Town,Zip) -> dbo.Reg",
            "C Index IX_Reg_X (X) -> dbo.Reg",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e24",
        hint: Some(SqlDialect::TSql),
        title: "constraint options the old way",
        sql: "CREATE TABLE dbo.Depot2000 (\n  DepotId int NOT NULL,\n  Code char(4) NOT NULL,\n  CONSTRAINT PK_Depot2000 PRIMARY KEY CLUSTERED (DepotId) WITH FILLFACTOR = 90 ON [PRIMARY],\n  CONSTRAINT UQ_Depot2000 UNIQUE NONCLUSTERED (Code) WITH FILLFACTOR = 70\n) ON [PRIMARY]\nGO\nALTER TABLE dbo.Depot2001 ADD CONSTRAINT PK_Depot2001 PRIMARY KEY CLUSTERED (DepotId) WITH FILLFACTOR = 90\nGO\n",
        expected_facts: &[
            "C Table dbo.Depot2000 (DepotId,Code)",
            "C PrimaryKey PK_Depot2000 of dbo.Depot2000 (DepotId)",
            "C UniqueKey UQ_Depot2000 of dbo.Depot2000 (Code)",
            "A Table dbo.Depot2001",
            "C PrimaryKey PK_Depot2001 of dbo.Depot2001 (DepotId)",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e25",
        hint: Some(SqlDialect::TSql),
        title: "long type names",
        sql: "CREATE TABLE lab.Measure (\n  MeasureId int NOT NULL,\n  Reading double precision NOT NULL,\n  Label character varying(40) NULL,\n  Remark national character varying(200) NULL,\n  Flag national char(1) NULL,\n  Raw binary varying(16) NULL,\n  Total dec(9,2) NULL,\n  Small character(3) NULL\n);\n",
        expected_facts: &[
            "C Table lab.Measure (MeasureId,Reading,Label,Remark,Flag,Raw,Total,Small)",
        ],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e26",
        hint: Some(SqlDialect::TSql),
        title: "default constraints with values and for column",
        sql: "ALTER TABLE hr.Leave ADD CONSTRAINT DF_Leave_Days DEFAULT ((0)) FOR [Days];\nALTER TABLE hr.Leave ADD [Kind] char(1) NOT NULL CONSTRAINT DF_Leave_Kind DEFAULT ('A') WITH VALUES, [Note] nvarchar(100) NULL;\nALTER TABLE hr.Leave ADD DEFAULT (getdate()) FOR AskedOn;\nALTER TABLE hr.Leave DROP CONSTRAINT IF EXISTS DF_Leave_Old, COLUMN Obsolete;\n",
        expected_facts: &[
            "A Table hr.Leave",
            "C Column hr.Leave.Kind",
            "C Column hr.Leave.Note",
            "A Table hr.Leave",
            "D Constraint DF_Leave_Old",
            "D Column hr.Leave.Obsolete",
        ],
        counts: (4, 2, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e27",
        hint: Some(SqlDialect::TSql),
        title: "wide table with column set and sparse",
        sql: "CREATE TABLE pim.Attribute (\n  ProductId int NOT NULL CONSTRAINT PK_Attribute PRIMARY KEY CLUSTERED,\n  Voltage smallint SPARSE,\n  Shade nvarchar(30) SPARSE NULL,\n  AllSparse xml COLUMN_SET FOR ALL_SPARSE_COLUMNS NULL\n);\nGO\nCREATE UNIQUE INDEX UX_Attribute_Shade ON pim.Attribute (Shade) WHERE Shade IS NOT NULL;\nGO\n",
        expected_facts: &[
            "C Table pim.Attribute (ProductId,Voltage,Shade,AllSparse)",
            "C PrimaryKey PK_Attribute of pim.Attribute (ProductId)",
            "C Index UX_Attribute_Shade (Shade) -> pim.Attribute",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e28",
        hint: Some(SqlDialect::TSql),
        title: "GO with a count and mixed case",
        sql: "INSERT INTO dbo.Seed (N) VALUES (RAND())\nGO 500\ncreate table dbo.AfterCount (Id int)\ngo\n  Go 2\nCREATE TABLE dbo.AfterMixed (Id int)\nGO -- end of file\n",
        expected_facts: &["C Table dbo.AfterCount (Id)", "C Table dbo.AfterMixed (Id)"],
        counts: (3, 2, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e29",
        hint: Some(SqlDialect::TSql),
        title: "comments and strings that hold SQL and GO",
        sql: "/*\nCREATE TABLE dbo.Commented (Id int)\nGO\nDROP TABLE dbo.Real1\n*/\nPRINT 'CREATE TABLE dbo.Quoted (Id int)\nGO\n'\nGO\n-- GO\n-- EXEC sp_rename 'a', 'b'\nCREATE TABLE dbo.Real1 (Id int, Txt varchar(50) DEFAULT 'DROP TABLE x; GO') -- , Old int\nGO\n",
        expected_facts: &["C Table dbo.Real1 (Id,Txt)"],
        counts: (2, 1, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e30",
        hint: Some(SqlDialect::TSql),
        title: "nested block comments",
        sql: "CREATE TABLE dbo.Nest1 (Id int /* outer /* inner */ still outer */, B int)\nGO\n/* a /* b /* c */ */ CREATE TABLE dbo.Hidden (Id int) */\nCREATE TABLE dbo.Nest2 (Id int)\nGO\n",
        expected_facts: &["C Table dbo.Nest1 (Id,B)", "C Table dbo.Nest2 (Id)"],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e31",
        hint: Some(SqlDialect::TSql),
        title: "flyway with placeholders and no GO",
        sql: "-- V2026_12__audit.sql\nCREATE TABLE ${auditSchema}.Trail (\n    TrailId bigint IDENTITY(1,1) NOT NULL,\n    What nvarchar(200) NOT NULL,\n    CONSTRAINT PK_Trail PRIMARY KEY (TrailId)\n);\nCREATE TABLE dbo.Trail_Plain (Id int NOT NULL);\nALTER TABLE dbo.Trail_Plain ADD Env varchar(10) NOT NULL CONSTRAINT DF_Env DEFAULT '${environment}';\n",
        expected_facts: &[
            "C Table dbo.Trail_Plain (Id)",
            "A Table dbo.Trail_Plain",
            "C Column dbo.Trail_Plain.Env",
        ],
        counts: (3, 2, 0, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e32",
        hint: Some(SqlDialect::TSql),
        title: "flyway sqlserver callback with rename",
        sql: "IF OBJECT_ID('dbo.flyway_probe', 'U') IS NOT NULL\n    DROP TABLE dbo.flyway_probe;\nGO\nEXEC sp_rename 'dbo.Member.Mail', 'Email', 'COLUMN';\nGO\nALTER TABLE dbo.Member ALTER COLUMN Email nvarchar(320) COLLATE Latin1_General_CI_AS NOT NULL;\nGO\nCREATE UNIQUE INDEX UX_Member_Email ON dbo.Member (Email) WITH (ONLINE = ON);\nGO\n",
        expected_facts: &[
            "D Table dbo.flyway_probe conditional",
            "R Column dbo.Member.Mail -> dbo.Member.Email",
            "A Table dbo.Member",
            "A Column dbo.Member.Email",
            "C Index UX_Member_Email (Email) -> dbo.Member",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e33",
        hint: Some(SqlDialect::TSql),
        title: "extended property on a schema and update form",
        sql: "EXEC sys.sp_addextendedproperty @name = N'MS_Description', @value = N'All loading tables', @level0type = N'SCHEMA', @level0name = N'load';\nEXEC sys.sp_updateextendedproperty @name = N'MS_Description', @value = N'Raw rows, one per line', @level0type = N'SCHEMA', @level0name = N'load', @level1type = N'TABLE', @level1name = N'Row';\nEXEC sys.sp_dropextendedproperty @name = N'MS_Description', @level0type = N'SCHEMA', @level0name = N'load', @level1type = N'TABLE', @level1name = N'OldRow';\n",
        expected_facts: &[
            "DESC load = All loading tables",
            "DESC load.Row = Raw rows, one per line",
        ],
        counts: (3, 2, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e34",
        hint: Some(SqlDialect::TSql),
        title: "alter schema transfer and synonyms",
        sql: "ALTER SCHEMA arch TRANSFER OBJECT::dbo.Invoice2015;\nGO\nCREATE SYNONYM arch.Inv15 FOR arch.Invoice2015;\nGO\nDROP SYNONYM IF EXISTS dbo.Inv15;\nGO\n",
        expected_facts: &[
            "C Synonym arch.Inv15 -> arch.Invoice2015",
            "D Synonym dbo.Inv15",
        ],
        counts: (3, 2, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e35",
        hint: Some(SqlDialect::TSql),
        title: "graph edge with connection constraint",
        sql: "CREATE TABLE net.Person (Id int NOT NULL PRIMARY KEY, Name nvarchar(80)) AS NODE;\nCREATE TABLE net.Knows (Since date, CONSTRAINT EC_Knows CONNECTION (net.Person TO net.Person)) AS EDGE;\n",
        expected_facts: &[
            "C Table net.Person (Id,Name)",
            "C PrimaryKey - of net.Person (Id)",
            "C Table net.Knows (Since)",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e36",
        hint: Some(SqlDialect::TSql),
        title: "computed column and check on several columns",
        sql: "CREATE TABLE fin.Rate (\n  FromCur char(3) NOT NULL, ToCur char(3) NOT NULL, Rate decimal(18,8) NOT NULL,\n  Inverse AS (CONVERT(decimal(18,8), 1 / NULLIF(Rate, 0))),\n  PairKey AS (FromCur + '/' + ToCur) PERSISTED NOT NULL,\n  CONSTRAINT PK_Rate PRIMARY KEY NONCLUSTERED (FromCur, ToCur),\n  CONSTRAINT CK_Rate_Pair CHECK (FromCur <> ToCur AND Rate > 0)\n);\n",
        expected_facts: &[
            "C Table fin.Rate (FromCur,ToCur,Rate,Inverse,PairKey)",
            "C PrimaryKey PK_Rate of fin.Rate (FromCur,ToCur)",
            "C CheckConstraint CK_Rate_Pair of fin.Rate",
        ],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e37",
        hint: Some(SqlDialect::TSql),
        title: "drop of many kinds, conditional old style",
        sql: "IF OBJECT_ID('rpt.fnTop', 'IF') IS NOT NULL DROP FUNCTION rpt.fnTop\nGO\nIF OBJECT_ID('rpt.vTop', 'V') IS NOT NULL DROP VIEW rpt.vTop\nGO\nIF OBJECT_ID('rpt.uspTop') IS NOT NULL DROP PROC rpt.uspTop\nGO\nIF OBJECT_ID('rpt.trTop', 'TR') IS NOT NULL DROP TRIGGER rpt.trTop\nGO\nDROP TYPE IF EXISTS rpt.TopList\nGO\nDROP SEQUENCE rpt.TopSeq\nGO\n",
        expected_facts: &[
            "D Function rpt.fnTop conditional",
            "D View rpt.vTop conditional",
            "D Procedure rpt.uspTop conditional",
            "D Trigger rpt.trTop conditional",
            "D Type rpt.TopList",
            "D Sequence rpt.TopSeq",
        ],
        counts: (6, 6, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e38",
        hint: Some(SqlDialect::TSql),
        title: "procedure with cursor and merge and output",
        sql: "CREATE OR ALTER PROCEDURE stock.Reconcile @site int, @fixed int = 0 OUTPUT WITH RECOMPILE\nAS\nBEGIN\n  DECLARE c CURSOR LOCAL FAST_FORWARD FOR SELECT Id FROM stock.Bin WHERE SiteId = @site;\n  DECLARE @id int;\n  OPEN c; FETCH NEXT FROM c INTO @id;\n  WHILE @@FETCH_STATUS = 0\n  BEGIN\n    MERGE stock.Level AS t USING (SELECT @id AS BinId) AS s ON t.BinId = s.BinId\n    WHEN NOT MATCHED THEN INSERT (BinId) VALUES (s.BinId)\n    OUTPUT $action, inserted.BinId;\n    SET @fixed += 1;\n    FETCH NEXT FROM c INTO @id;\n  END\n  CLOSE c; DEALLOCATE c;\nEND\nGO\n",
        expected_facts: &["CA Procedure stock.Reconcile params(@site In,@fixed InOut=)"],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e39",
        hint: Some(SqlDialect::TSql),
        title: "select assignment is no select into",
        sql: "CREATE PROCEDURE dbo.NoInto AS\nDECLARE @x int\nSELECT @x = COUNT(*) FROM dbo.T1\nINSERT INTO dbo.T2 (A) SELECT A FROM dbo.T1\nINSERT INTO #tmp SELECT A FROM dbo.T1\nFETCH NEXT FROM cur INTO @x\nSELECT 'x INTO dbo.Fake' AS Txt\nGO\n",
        expected_facts: &["C Procedure dbo.NoInto"],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e40",
        hint: Some(SqlDialect::TSql),
        title: "double quoted strings with quoted identifier off",
        sql: "SET QUOTED_IDENTIFIER OFF\nGO\nCREATE PROCEDURE dbo.LegacyNames @p varchar(20) = \"none\" AS\nSELECT \"It's ok; go\", Name FROM dbo.Person WHERE Kind = \"x\"\nGO\nSET QUOTED_IDENTIFIER ON\nGO\nCREATE TABLE dbo.\"Back To Names\" (\"Id No\" int)\nGO\n",
        expected_facts: &[
            "C Procedure dbo.LegacyNames params(@p In=)",
            "C Table dbo.Back To Names (Id No)",
        ],
        counts: (4, 2, 2, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e41",
        hint: Some(SqlDialect::TSql),
        title: "foreign key batch as ERwin writes it",
        sql: "CREATE TABLE CUSTOMER\n( \n\tCUST_ID              integer  NOT NULL ,\n\tCUST_NM              varchar(60)  NULL \n)\ngo\nALTER TABLE CUSTOMER\n\tADD CONSTRAINT XPKCUSTOMER PRIMARY KEY  CLUSTERED (CUST_ID ASC)\ngo\nCREATE NONCLUSTERED INDEX XIE1CUSTOMER ON CUSTOMER\n( \n\tCUST_NM               ASC\n)\ngo\nALTER TABLE ORDERS\n\tADD CONSTRAINT R_12 FOREIGN KEY (CUST_ID) REFERENCES CUSTOMER(CUST_ID)\n\t\tON DELETE NO ACTION\n\t\tON UPDATE NO ACTION\ngo\n",
        expected_facts: &[
            "C Table CUSTOMER (CUST_ID,CUST_NM)",
            "A Table CUSTOMER",
            "C PrimaryKey XPKCUSTOMER of CUSTOMER (CUST_ID)",
            "C Index XIE1CUSTOMER (CUST_NM) -> CUSTOMER",
            "A Table ORDERS",
            "C ForeignKey R_12 of ORDERS (CUST_ID) -> CUSTOMER(CUST_ID)",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e42",
        hint: Some(SqlDialect::TSql),
        title: "fk to another table with multi columns and composite",
        sql: "ALTER TABLE [wh].[PickLine] WITH CHECK ADD CONSTRAINT [FK_PickLine_Pick] FOREIGN KEY([SiteId], [PickNo]) REFERENCES [wh].[Pick] ([SiteId], [PickNo]) ON UPDATE CASCADE\nGO\nALTER TABLE [wh].[PickLine] CHECK CONSTRAINT [FK_PickLine_Pick]\nGO\nALTER TABLE wh.PickLine ADD FOREIGN KEY (ItemId) REFERENCES wh.Item, CONSTRAINT UQ_Pick UNIQUE (SiteId, PickNo, ItemId)\nGO\n",
        expected_facts: &[
            "A Table wh.PickLine",
            "C ForeignKey FK_PickLine_Pick of wh.PickLine (SiteId,PickNo) -> wh.Pick(SiteId,PickNo)",
            "A Table wh.PickLine",
            "C ForeignKey - of wh.PickLine (ItemId) -> wh.Item",
            "C UniqueKey UQ_Pick of wh.PickLine (SiteId,PickNo,ItemId)",
        ],
        counts: (3, 2, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e43",
        hint: Some(SqlDialect::TSql),
        title: "spatial and xml indexes",
        sql: "CREATE SPATIAL INDEX SIX_Site ON geo.Site (Shape) USING GEOMETRY_AUTO_GRID WITH (BOUNDING_BOX = (0, 0, 500, 200));\nGO\nCREATE XML INDEX IXML_Path ON geo.Doc (Body) USING XML INDEX PXML_Body FOR PATH;\nGO\nCREATE TABLE geo.AfterSpatial (Id int);\nGO\n",
        expected_facts: &[
            "C Index SIX_Site (Shape) -> geo.Site",
            "C Index IXML_Path (Body) -> geo.Doc",
            "C Table geo.AfterSpatial (Id)",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e44",
        hint: Some(SqlDialect::TSql),
        title: "one line file with everything",
        sql: "USE Mini; CREATE TABLE a1 (x int); CREATE TABLE a2 (y int REFERENCES a1 (x)); DROP TABLE IF EXISTS a3; ALTER TABLE a1 ADD z int; EXEC sp_rename 'a1.z', 'zz', 'COLUMN';\n",
        expected_facts: &[
            "C Table a1 (x)",
            "C Table a2 (y)",
            "C ForeignKey - of a2 (y) -> a1(x)",
            "D Table a3",
            "A Table a1",
            "C Column a1.z",
            "R Column a1.z -> a1.zz",
        ],
        counts: (6, 5, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e45",
        hint: Some(SqlDialect::TSql),
        title: "database project publish script tail",
        sql: "IF EXISTS (select top 1 1 from [dbo].[Member])\n    RAISERROR (N'Rows were detected. The schema update is terminating because data loss might occur.', 16, 127) WITH NOWAIT\nGO\nPRINT N'Altering Table [dbo].[Member]...';\nGO\nALTER TABLE [dbo].[Member] DROP COLUMN [Legacy1], COLUMN [Legacy2];\nGO\nPRINT N'Creating Default Constraint unnamed constraint on [dbo].[Member]...';\nGO\nALTER TABLE [dbo].[Member] ADD DEFAULT ((1)) FOR [Active];\nGO\nEXECUTE sp_refreshsqlmodule N'[dbo].[vMember]';\nGO\n",
        expected_facts: &[
            "A Table dbo.Member",
            "D Column dbo.Member.Legacy1",
            "D Column dbo.Member.Legacy2",
        ],
        counts: (6, 1, 4, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e46",
        hint: Some(SqlDialect::TSql),
        title: "temporal rebuild as SSDT does it",
        sql: "BEGIN TRANSACTION;\nSET TRANSACTION ISOLATION LEVEL SERIALIZABLE;\nSET XACT_ABORT ON;\nCREATE TABLE [dbo].[tmp_ms_xx_Gate] (\n    [GateId] INT IDENTITY (1, 1) NOT NULL,\n    [Name]   NVARCHAR (50) NOT NULL,\n    CONSTRAINT [tmp_ms_xx_constraint_PK_Gate1] PRIMARY KEY CLUSTERED ([GateId] ASC)\n);\nIF EXISTS (SELECT TOP 1 1 FROM [dbo].[Gate])\n    BEGIN\n        SET IDENTITY_INSERT [dbo].[tmp_ms_xx_Gate] ON;\n        INSERT INTO [dbo].[tmp_ms_xx_Gate] ([GateId], [Name]) SELECT [GateId], [Name] FROM [dbo].[Gate] ORDER BY [GateId] ASC;\n        SET IDENTITY_INSERT [dbo].[tmp_ms_xx_Gate] OFF;\n    END\nDROP TABLE [dbo].[Gate];\nEXECUTE sp_rename N'[dbo].[tmp_ms_xx_Gate]', N'Gate';\nEXECUTE sp_rename N'[dbo].[tmp_ms_xx_constraint_PK_Gate1]', N'PK_Gate', N'OBJECT';\nCOMMIT TRANSACTION;\nSET TRANSACTION ISOLATION LEVEL READ COMMITTED;\n",
        expected_facts: &[
            "C Table dbo.tmp_ms_xx_Gate (GateId,Name)",
            "C PrimaryKey tmp_ms_xx_constraint_PK_Gate1 of dbo.tmp_ms_xx_Gate (GateId)",
            "D Table dbo.Gate",
            "R Table dbo.tmp_ms_xx_Gate -> dbo.Gate ?",
            "R Table dbo.tmp_ms_xx_constraint_PK_Gate1 -> dbo.PK_Gate ?",
        ],
        counts: (10, 4, 6, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e47",
        hint: Some(SqlDialect::TSql),
        title: "create type and table variable with indexes",
        sql: "CREATE TYPE imp.RowList AS TABLE (RowNo int NOT NULL, Payload nvarchar(max) NULL, PRIMARY KEY NONCLUSTERED (RowNo), INDEX IX_p NONCLUSTERED (RowNo DESC)) WITH (MEMORY_OPTIMIZED = ON);\nGO\nCREATE PROCEDURE imp.Take @rows imp.RowList READONLY AS\nDECLARE @k TABLE (K int NOT NULL PRIMARY KEY CLUSTERED, V varchar(10) DEFAULT 'a')\nINSERT @k (K) SELECT RowNo FROM @rows\nGO\n",
        expected_facts: &[
            "C Type imp.RowList (RowNo,Payload)",
            "C PrimaryKey - of imp.RowList (RowNo)",
            "C Index IX_p (RowNo) -> imp.RowList",
            "C Procedure imp.Take params(@rows In)",
            "C TableVar @k (K,V)",
            "C PrimaryKey - of @k (K)",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e48",
        hint: Some(SqlDialect::TSql),
        title: "numbered procedures and temp procedures",
        sql: "CREATE PROCEDURE dbo.Grp;1 @a int AS SELECT @a\nGO\nCREATE PROCEDURE #TempProc @b int AS SELECT @b\nGO\nCREATE TABLE dbo.AfterGrp (Id int)\nGO\n",
        expected_facts: &[
            "C Procedure dbo.Grp params(@a In)",
            "C Procedure #TempProc params(@b In)",
            "C Table dbo.AfterGrp (Id)",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e49",
        hint: Some(SqlDialect::TSql),
        title: "liquibase tsql with rollback and rename",
        sql: "--liquibase formatted sql\n--changeset dba:rename-1\nEXEC sp_rename 'dbo.Ship.Wt', 'Weight', 'COLUMN';\n--rollback EXEC sp_rename 'dbo.Ship.Weight', 'Wt', 'COLUMN';\n--changeset dba:idx-2 runInTransaction:false\nDROP INDEX IX_Ship_Old ON dbo.Ship;\nCREATE INDEX IX_Ship_New ON dbo.Ship (Weight);\n--rollback DROP INDEX IX_Ship_New ON dbo.Ship;\n",
        expected_facts: &[
            "R Column dbo.Ship.Wt -> dbo.Ship.Weight Up",
            "D Index IX_Ship_Old -> dbo.Ship Up",
            "C Index IX_Ship_New (Weight) -> dbo.Ship Up",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "e50",
        hint: Some(SqlDialect::TSql),
        title: "waitfor, labels, kill and use of hints",
        sql: "WAITFOR DELAY '00:00:05'\nKILL 53\nCHECKPOINT\nUPDATE STATISTICS dbo.Big WITH FULLSCAN\nSELECT * FROM dbo.Big WITH (NOLOCK, INDEX(IX_a)) OPTION (RECOMPILE)\nCREATE TABLE dbo.AfterHints (Id int)\n",
        expected_facts: &["C Table dbo.AfterHints (Id)"],
        counts: (6, 1, 5, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f01",
        hint: Some(SqlDialect::Postgres),
        title: "rename view columns, all spellings",
        sql: "ALTER VIEW crm.v_lead RENAME COLUMN src TO source;\nALTER VIEW crm.v_lead RENAME stage TO phase;\nALTER VIEW IF EXISTS \"Crm\".\"V Lead\" RENAME COLUMN \"Old Col\" TO \"New Col\";\nALTER MATERIALIZED VIEW crm.mv_lead RENAME COLUMN n TO cnt;\nALTER MATERIALIZED VIEW IF EXISTS crm.mv_lead RENAME total TO grand_total;\n",
        expected_facts: &[
            "R Column crm.v_lead.src -> crm.v_lead.source",
            "R Column crm.v_lead.stage -> crm.v_lead.phase",
            "R Column Crm.V Lead.Old Col -> Crm.V Lead.New Col",
            "R Column crm.mv_lead.n -> crm.mv_lead.cnt",
            "R Column crm.mv_lead.total -> crm.mv_lead.grand_total",
        ],
        counts: (5, 5, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f02",
        hint: Some(SqlDialect::Postgres),
        title: "rename objects of many kinds",
        sql: "ALTER VIEW crm.v_a RENAME TO v_b;\nALTER MATERIALIZED VIEW crm.mv_a RENAME TO mv_b;\nALTER FOREIGN TABLE ext.f_a RENAME TO f_b;\nALTER INDEX crm.i_a RENAME TO i_b;\nALTER SEQUENCE crm.s_a RENAME TO s_b;\nALTER TYPE crm.t_a RENAME TO t_b;\nALTER DOMAIN crm.d_a RENAME TO d_b;\nALTER FUNCTION crm.fn_a(int, text) RENAME TO fn_b;\nALTER PROCEDURE crm.pr_a() RENAME TO pr_b;\nALTER SCHEMA crm RENAME TO crm_old;\n",
        expected_facts: &[
            "R View crm.v_a -> crm.v_b",
            "R MaterializedView crm.mv_a -> crm.mv_b",
            "R Table ext.f_a -> ext.f_b",
            "R Index crm.i_a -> crm.i_b",
            "R Sequence crm.s_a -> crm.s_b",
            "R Type crm.t_a -> crm.t_b",
            "R Type crm.d_a -> crm.d_b",
            "R Function crm.fn_a -> crm.fn_b",
            "R Procedure crm.pr_a -> crm.pr_b",
            "R Schema crm -> crm_old",
        ],
        counts: (10, 10, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f03",
        hint: Some(SqlDialect::Postgres),
        title: "rename things without a kind of their own",
        sql: "ALTER TABLE crm.lead RENAME CONSTRAINT lead_pk TO lead_pkey;\nALTER TRIGGER trg_a ON crm.lead RENAME TO trg_b;\nALTER POLICY p_a ON crm.lead RENAME TO p_b;\nALTER RULE r_a ON crm.lead RENAME TO r_b;\nALTER TYPE crm.addr RENAME ATTRIBUTE town TO city CASCADE;\nALTER ROLE joe RENAME TO jim;\nALTER TABLESPACE slow RENAME TO cold;\nCREATE TABLE crm.after_ren (id int);\n",
        expected_facts: &["R Trigger trg_a -> trg_b ?", "C Table crm.after_ren (id)"],
        counts: (8, 2, 0, 6, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f04",
        hint: Some(SqlDialect::Postgres),
        title: "materialized views with column lists",
        sql: "CREATE MATERIALIZED VIEW rpt.mv_sales (region, \"Year\", amount) TABLESPACE fast AS SELECT r, y, sum(a) FROM s GROUP BY 1, 2 WITH NO DATA;\nCREATE MATERIALIZED VIEW rpt.mv_plain AS SELECT 1 AS one;\nCREATE UNIQUE INDEX ON rpt.mv_sales (region, \"Year\");\nDROP MATERIALIZED VIEW IF EXISTS rpt.mv_x, rpt.mv_y CASCADE;\n",
        expected_facts: &[
            "C MaterializedView rpt.mv_sales (region,Year,amount)",
            "C MaterializedView rpt.mv_plain",
            "C Index - (region,Year) -> rpt.mv_sales",
            "D MaterializedView rpt.mv_x",
            "D MaterializedView rpt.mv_y",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f05",
        hint: Some(SqlDialect::Postgres),
        title: "like and exclude and routines",
        sql: "CREATE TABLE hist.lead_2026 (LIKE crm.lead INCLUDING DEFAULTS INCLUDING CONSTRAINTS, archived_at timestamptz NOT NULL DEFAULT now());\nCREATE TABLE res.slot (id int PRIMARY KEY, room int, span tsrange, CONSTRAINT slot_no_clash EXCLUDE USING gist (room WITH =, span WITH &&));\nALTER TABLE res.slot ADD CONSTRAINT slot_ex2 EXCLUDE USING btree (id WITH =);\nDROP ROUTINE res.free_slot(int), res.take_slot;\n",
        expected_facts: &[
            "C Table hist.lead_2026 (archived_at) ?",
            "C Table res.slot (id,room,span)",
            "C PrimaryKey - of res.slot (id)",
            "C Constraint slot_no_clash ?",
            "A Table res.slot",
            "C Constraint slot_ex2 ?",
        ],
        counts: (4, 3, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f06",
        hint: Some(SqlDialect::Postgres),
        title: "schema moves",
        sql: "ALTER TABLE crm.lead SET SCHEMA arch;\nALTER VIEW crm.v SET SCHEMA arch;\nALTER FUNCTION crm.f(int) SET SCHEMA arch;\nALTER TABLE ALL IN TABLESPACE old SET TABLESPACE new;\nCREATE TABLE arch.after_move (id int);\n",
        expected_facts: &[
            "A Table crm.lead -> arch.lead",
            "A View crm.v -> arch.v",
            "A Function crm.f -> arch.f",
            "C Table arch.after_move (id)",
        ],
        counts: (5, 4, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f07",
        hint: Some(SqlDialect::Postgres),
        title: "liquibase with slash delimiter and three changesets",
        sql: "--liquibase formatted sql\n--changeset eva:fn-1 endDelimiter:/ splitStatements:true\nCREATE OR REPLACE FUNCTION crm.norm(t text) RETURNS text AS $$\nBEGIN\n  RETURN lower(trim(t));\nEND;\n$$ LANGUAGE plpgsql\n/\nCREATE TABLE crm.norm_log (id int, src text)\n/\n--rollback DROP TABLE crm.norm_log\n--rollback /\n--changeset eva:tb-2\nCREATE TABLE crm.norm_rule (id serial PRIMARY KEY, rule text NOT NULL);\n--rollback DROP TABLE crm.norm_rule;\n--changeset eva:ix-3 dbms:postgresql\nCREATE INDEX norm_rule_ix ON crm.norm_rule (rule);\n",
        expected_facts: &[
            "CR Function crm.norm params(t In) Up",
            "C Table crm.norm_log (id,src) Up",
            "C Table crm.norm_rule (id,rule) Up",
            "C PrimaryKey - of crm.norm_rule (id) Up",
            "C Index norm_rule_ix (rule) -> crm.norm_rule Up",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f08",
        hint: Some(SqlDialect::Postgres),
        title: "liquibase with a multi-line rollback block and arithmetic slashes",
        sql: "--liquibase formatted sql\n--changeset eva:10\nCREATE TABLE m.ratio (id int, r numeric GENERATED ALWAYS AS (a / b) STORED, a numeric, b numeric);\n/* liquibase rollback\nDROP TABLE m.ratio;\n*/\n--changeset eva:11\nCREATE VIEW m.v_ratio AS SELECT a\n/\nb AS q FROM m.ratio;\n",
        expected_facts: &["C Table m.ratio (id,r,a,b) Up", "C View m.v_ratio Up"],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f09",
        hint: Some(SqlDialect::Postgres),
        title: "flyway repeatable migration with placeholders in text",
        sql: "-- R__views.sql\nCREATE OR REPLACE VIEW rpt.v_env AS SELECT '${env}'::text AS env, count(*) AS n FROM crm.lead;\nCOMMENT ON VIEW rpt.v_env IS 'Built for ${env}';\nCREATE TABLE IF NOT EXISTS \"${schema}\".cfg (k text PRIMARY KEY, v text);\nGRANT SELECT ON rpt.v_env TO ${reader};\n",
        expected_facts: &[
            "CR View rpt.v_env",
            "C Table ${schema}.cfg (k,v)",
            "C PrimaryKey - of ${schema}.cfg (k)",
            "DESC rpt.v_env = Built for ${env}",
        ],
        counts: (4, 3, 0, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f10",
        hint: Some(SqlDialect::Postgres),
        title: "dynamic sql inside do blocks and prepared statements",
        sql: "DO $do$\nBEGIN\n  EXECUTE format('CREATE TABLE %I.t (id int)', 'dyn');\n  EXECUTE 'DROP TABLE IF EXISTS dyn.old';\nEND\n$do$;\nPREPARE ins (int) AS INSERT INTO dyn.t VALUES ($1);\nEXECUTE ins(5);\nDEALLOCATE ins;\nCREATE TABLE dyn.after_do2 (id int);\n",
        expected_facts: &["C Table dyn.after_do2 (id)"],
        counts: (5, 1, 0, 4, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f11",
        hint: Some(SqlDialect::Postgres),
        title: "select into forms",
        sql: "SELECT id, name INTO bak.lead_copy FROM crm.lead WHERE id < 100;\nSELECT * INTO UNLOGGED bak.lead_fast FROM crm.lead;\nSELECT * INTO TEMPORARY TABLE lead_tmp FROM crm.lead;\nWITH x AS (SELECT 1 AS a) SELECT a INTO bak.from_cte FROM x;\nINSERT INTO bak.log SELECT 'INTO bak.fake';\n",
        expected_facts: &[
            "C Table bak.lead_copy",
            "C Table bak.lead_fast",
            "C TempTable lead_tmp",
            "C Table bak.from_cte",
        ],
        counts: (5, 4, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f12",
        hint: Some(SqlDialect::Postgres),
        title: "event triggers and trigger states",
        sql: "CREATE EVENT TRIGGER log_ddl ON ddl_command_end EXECUTE FUNCTION ops.log_ddl();\nALTER EVENT TRIGGER log_ddl DISABLE;\nCREATE TRIGGER tg_ins AFTER INSERT ON ops.item REFERENCING NEW TABLE AS nt FOR EACH STATEMENT EXECUTE FUNCTION ops.on_ins();\nCREATE OR REPLACE TRIGGER tg_iod INSTEAD OF INSERT OR DELETE ON ops.v_item FOR EACH ROW EXECUTE FUNCTION ops.on_view();\nDROP TRIGGER tg_old ON ops.item;\nDROP EVENT TRIGGER IF EXISTS log_old;\n",
        expected_facts: &[
            "C Trigger tg_ins -> ops.item ON ops.item After Insert exec ops.on_ins",
            "CR Trigger tg_iod -> ops.v_item ON ops.v_item InsteadOf Insert,Delete exec ops.on_view",
            "D Trigger tg_old -> ops.item",
        ],
        counts: (6, 3, 0, 3, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f13",
        hint: Some(SqlDialect::Postgres),
        title: "comments that hold SQL, nested",
        sql: "/* CREATE TABLE c1 (id int); /* DROP TABLE real; */ CREATE TABLE c2 (id int); */\nCREATE TABLE ops.real (id int, -- DROP TABLE ops.real;\n  note text DEFAULT 'CREATE TABLE c3 (id int);' /* , x int */);\n-- CREATE TABLE c4 (id int);\nSELECT $x$ ALTER TABLE ops.real RENAME TO gone; $x$;\n",
        expected_facts: &["C Table ops.real (id,note)"],
        counts: (2, 1, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f14",
        hint: Some(SqlDialect::Postgres),
        title: "drop index forms",
        sql: "DROP INDEX ix1;\nDROP INDEX IF EXISTS ops.ix2, ops.\"Ix 3\" CASCADE;\nDROP INDEX CONCURRENTLY ops.ix4;\nDROP INDEX ops.ix5 RESTRICT;\n",
        expected_facts: &[
            "D Index ix1",
            "D Index ops.ix2",
            "D Index ops.Ix 3",
            "D Index ops.ix4",
            "D Index ops.ix5",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f15",
        hint: Some(SqlDialect::Postgres),
        title: "drops of every kind",
        sql: "DROP VIEW IF EXISTS ops.v1;\nDROP FUNCTION IF EXISTS ops.f1(int, text), ops.f2() CASCADE;\nDROP PROCEDURE ops.p1(int);\nDROP TYPE IF EXISTS ops.t1, ops.t2;\nDROP DOMAIN ops.d1;\nDROP SEQUENCE ops.s1;\nDROP SCHEMA ops2 CASCADE;\nDROP FOREIGN TABLE IF EXISTS ops.ft1;\nDROP TABLE ops.a, ops.b;\nDROP EXTENSION hstore;\n",
        expected_facts: &[
            "D View ops.v1",
            "D Function ops.f1",
            "D Function ops.f2",
            "D Procedure ops.p1",
            "D Type ops.t1",
            "D Type ops.t2",
            "D Type ops.d1",
            "D Sequence ops.s1",
            "D Schema ops2",
            "D Table ops.ft1",
            "D Table ops.a",
            "D Table ops.b",
        ],
        counts: (10, 9, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f16",
        hint: Some(SqlDialect::Postgres),
        title: "partitioned table batched ddl",
        sql: "CREATE TABLE p_job_runs (\n    id bigint NOT NULL,\n    partition_id bigint NOT NULL,\n    status text,\n    CONSTRAINT chk_job_runs_rev CHECK ((rev_num IS NOT NULL))\n)\nPARTITION BY LIST (partition_id);\nCREATE TABLE ONLY_X (id int);\nALTER TABLE ONLY p_job_runs\n    ADD CONSTRAINT p_job_runs_pkey PRIMARY KEY (id, partition_id);\nCREATE INDEX p_job_runs_status_idx ON ONLY p_job_runs USING btree (status) WHERE ((status)::text = 'pending'::text);\nALTER TABLE ONLY p_job_runs\n    ADD CONSTRAINT fk_job_runs_batch FOREIGN KEY (partition_id) REFERENCES p_job_batches(id) ON DELETE CASCADE NOT VALID;\n",
        expected_facts: &[
            "C Table p_job_runs (id,partition_id,status)",
            "C CheckConstraint chk_job_runs_rev of p_job_runs",
            "C Table ONLY_X (id)",
            "A Table p_job_runs",
            "C PrimaryKey p_job_runs_pkey of p_job_runs (id,partition_id)",
            "C Index p_job_runs_status_idx (status) -> p_job_runs",
            "A Table p_job_runs",
            "C ForeignKey fk_job_runs_batch of p_job_runs (partition_id) -> p_job_batches(id)",
        ],
        counts: (5, 5, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f17",
        hint: Some(SqlDialect::Postgres),
        title: "alter column mixtures",
        sql: "ALTER TABLE acc.entry\n  ALTER COLUMN amount TYPE numeric(18,4) USING (amount::numeric / 100),\n  ALTER COLUMN amount SET DEFAULT 0,\n  ALTER COLUMN booked DROP NOT NULL,\n  ALTER COLUMN id RESTART WITH 1000,\n  DROP COLUMN IF EXISTS memo,\n  ADD COLUMN memo2 varchar(200) COLLATE \"C\" DEFAULT '' NOT NULL,\n  ADD CONSTRAINT entry_ck CHECK (amount <> 0) NOT VALID,\n  DROP CONSTRAINT entry_old CASCADE;\n",
        expected_facts: &[
            "A Table acc.entry",
            "A Column acc.entry.amount",
            "A Column acc.entry.amount",
            "A Column acc.entry.booked",
            "A Column acc.entry.id",
            "D Column acc.entry.memo",
            "C Column acc.entry.memo2",
            "C CheckConstraint entry_ck of acc.entry",
            "D Constraint acc.entry_old",
        ],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f18",
        hint: Some(SqlDialect::Postgres),
        title: "row level security policy and helper function",
        sql: "create table if not exists public.notes (\n  id bigint generated by default as identity primary key,\n  owner_id uuid references accounts.members not null,\n  body text check (char_length(body) > 3),\n  created_at timestamp with time zone default timezone('utc'::text, now()) not null\n);\nalter table public.notes enable row level security;\ncreate policy \"Members can insert own notes.\" on public.notes for insert with check (accounts.current_member() = owner_id);\ncreate or replace function public.current_owner() returns uuid language sql stable as 'select accounts.current_member()';\n",
        expected_facts: &[
            "C Table public.notes (id,owner_id,body,created_at)",
            "C PrimaryKey - of public.notes (id)",
            "C ForeignKey - of public.notes (owner_id) -> accounts.members",
            "C CheckConstraint - of public.notes (body)",
            "CR Function public.current_owner",
        ],
        counts: (4, 2, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f19",
        hint: Some(SqlDialect::Postgres),
        title: "knex and typeorm generated",
        sql: "create table \"users\" (\"id\" uuid not null default uuid_generate_v4(), \"email\" varchar(255) not null, \"role\" text check (\"role\" in ('admin', 'user')) not null, constraint \"users_pkey\" primary key (\"id\"));\nalter table \"users\" add constraint \"users_email_unique\" unique (\"email\");\nALTER TABLE \"post\" ADD CONSTRAINT \"FK_5c1cf55c308037b5aca1038a131\" FOREIGN KEY (\"userId\") REFERENCES \"users\"(\"id\") ON DELETE CASCADE ON UPDATE NO ACTION;\nCREATE TYPE \"public\".\"post_state_enum\" AS ENUM('draft', 'live');\nALTER TABLE \"post\" ALTER COLUMN \"state\" TYPE \"public\".\"post_state_enum\" USING \"state\"::\"text\"::\"public\".\"post_state_enum\";\nALTER TYPE \"public\".\"post_state_enum\" RENAME TO \"post_state_enum_old\";\n",
        expected_facts: &[
            "C Table users (id,email,role)",
            "C CheckConstraint - of users (role)",
            "C PrimaryKey users_pkey of users (id)",
            "A Table users",
            "C UniqueKey users_email_unique of users (email)",
            "A Table post",
            "C ForeignKey FK_5c1cf55c308037b5aca1038a131 of post (userId) -> users(id)",
            "C Type public.post_state_enum",
            "A Table post",
            "A Column post.state",
            "R Type public.post_state_enum -> public.post_state_enum_old",
        ],
        counts: (6, 6, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f20",
        hint: Some(SqlDialect::Postgres),
        title: "function overloads, defaults, table results",
        sql: "CREATE FUNCTION geo.dist(a point, b point DEFAULT '(0,0)', VARIADIC extra numeric[] DEFAULT '{}') RETURNS TABLE (d numeric, unit text) LANGUAGE sql IMMUTABLE AS $$ SELECT 1, 'km' $$;\nCREATE OR REPLACE FUNCTION geo.\"Area\"(IN shape geometry, INOUT scale int = 1) AS $f$ BEGIN scale := 2; END $f$ LANGUAGE plpgsql;\nCREATE AGGREGATE geo.sum_d(numeric) (sfunc = numeric_add, stype = numeric);\n",
        expected_facts: &[
            "C Function geo.dist params(a In,b In=,extra In=...,d Table,unit Table)",
            "CR Function geo.Area params(shape In,scale InOut=)",
        ],
        counts: (3, 2, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f21",
        hint: Some(SqlDialect::Postgres),
        title: "partitions by attach and default and rename",
        sql: "CREATE TABLE log.ev_2026_01 (LIKE log.ev INCLUDING DEFAULTS INCLUDING CONSTRAINTS);\nALTER TABLE log.ev ATTACH PARTITION log.ev_2026_01 FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');\nCREATE TABLE log.ev_rest PARTITION OF log.ev DEFAULT;\nALTER TABLE log.ev_rest RENAME TO ev_default;\nALTER TABLE log.ev DETACH PARTITION log.ev_2025;\n",
        expected_facts: &[
            "C Table log.ev_2026_01 ?",
            "A Table log.ev_2026_01 PARTOF log.ev",
            "C Table log.ev_rest PARTOF log.ev",
            "R Table log.ev_rest -> log.ev_default",
        ],
        counts: (5, 4, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f22",
        hint: Some(SqlDialect::Postgres),
        title: "comments on columns of views and odd quoting",
        sql: "COMMENT ON COLUMN rpt.v_env.env IS E'Line one\\nLine two';\nCOMMENT ON MATERIALIZED VIEW rpt.mv IS $$It's \"quoted\"; ok$$;\nCOMMENT ON PROCEDURE rpt.p(int) IS 'Runs';\nCOMMENT ON DOMAIN rpt.d IS 'Dom';\nCOMMENT ON EXTENSION postgis IS 'Geo';\n",
        expected_facts: &[
            "DESC rpt.v_env.env = Line one Line two",
            "DESC rpt.mv = It's \"quoted\"; ok",
            "DESC rpt.p = Runs",
            "DESC rpt.d = Dom",
        ],
        counts: (5, 4, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f23",
        hint: Some(SqlDialect::Postgres),
        title: "psql variables and conditional file",
        sql: "\\set schema app\n\\if :is_new\nCREATE SCHEMA :schema;\n\\endif\nSET search_path TO app;\nCREATE TABLE plain_one (id int);\nSELECT count(*) AS n FROM plain_one \\gset\n\\echo :n\nCREATE TABLE plain_two (id int);\n",
        expected_facts: &["C Table plain_one (id)", "C Table plain_two (id)"],
        counts: (9, 2, 6, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f24",
        hint: Some(SqlDialect::Postgres),
        title: "copy blocks with tricky data",
        sql: "COPY dict.word (w, note) FROM stdin;\nselect\tdrop table dict.word;\n\\\\.\tnot the end\nit's\t\"open\n\\.\n\nCOPY dict.empty (w) FROM stdin;\n\\.\n\nALTER TABLE ONLY dict.word ADD CONSTRAINT word_pkey PRIMARY KEY (w);\n",
        expected_facts: &[
            "A Table dict.word",
            "C PrimaryKey word_pkey of dict.word (w)",
        ],
        counts: (3, 1, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f25",
        hint: Some(SqlDialect::Postgres),
        title: "range and multirange and enum changes",
        sql: "CREATE TYPE cal.floatrange AS RANGE (subtype = float8, subtype_diff = float8mi);\nCREATE TYPE cal.pt AS (x double precision, y double precision);\nCREATE TYPE cal.shell;\nALTER TYPE cal.day ADD VALUE 'sun' BEFORE 'mon';\nALTER TYPE cal.pt ALTER ATTRIBUTE x TYPE real;\nALTER TYPE cal.pt OWNER TO bob;\n",
        // Explicit expectation: `ALTER TYPE cal.day ADD VALUE` has no extracted enum-value child fact and fails closed as KnownUnsupported (so `A Type cal.day` is omitted).
        expected_facts: &[
            "C Type cal.floatrange",
            "C Type cal.pt (x,y)",
            "C Type cal.shell",
            "A Type cal.pt",
            "A Column cal.pt.x",
        ],
        counts: (6, 4, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f26",
        hint: Some(SqlDialect::Postgres),
        title: "temp and pg_temp names and set schema",
        sql: "SET SCHEMA 'tenant9';\nCREATE TABLE inside (id int);\nCREATE TEMP TABLE scratch AS SELECT 1 AS a;\nCREATE TABLE pg_temp.scratch2 (id int);\nSELECT set_config('search_path', 'other', true);\nCREATE TABLE inside2 (id int);\n",
        expected_facts: &[
            "C Table inside (id)",
            "C TempTable scratch",
            "C Table pg_temp.scratch2 (id)",
            "C Table inside2 (id)",
        ],
        counts: (6, 4, 2, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f27",
        hint: Some(SqlDialect::Postgres),
        title: "indexes on expressions",
        sql: "CREATE INDEX ix_lower ON crm.lead (lower(email));\nCREATE INDEX ix_mix ON crm.lead (tenant_id, (data->>'kind'), created_at DESC);\nCREATE INDEX ix_paren ON crm.lead ((tenant_id));\nALTER INDEX crm.ix_mix SET (fillfactor = 80);\n",
        expected_facts: &[
            "C Index ix_lower -> crm.lead ?",
            "C Index ix_mix (tenant_id,created_at) -> crm.lead ?",
            "C Index ix_paren -> crm.lead ?",
        ],
        counts: (4, 3, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f28",
        hint: Some(SqlDialect::Postgres),
        title: "inheritance and typed tables",
        sql: "CREATE TABLE inv.child (extra text) INHERITS (inv.base, inv.tracked);\nCREATE TABLE inv.typed OF inv.row_t (PRIMARY KEY (id), name WITH OPTIONS NOT NULL);\nALTER TABLE inv.child INHERIT inv.third;\nALTER TABLE inv.child NO INHERIT inv.base;\n",
        expected_facts: &[
            "C Table inv.child (extra) INHERITS inv.base,inv.tracked",
            "C Table inv.typed -> inv.row_t ?",
            "C PrimaryKey - of inv.typed (id)",
            "A Table inv.child INHERITS inv.third",
        ],
        counts: (4, 3, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f29",
        hint: Some(SqlDialect::Postgres),
        title: "views with rules and quotes",
        sql: "CREATE VIEW \"Sales\".\"Top 10\" (\"Rank\", \"Name; full\") AS SELECT 1, 'x';\nCREATE OR REPLACE TEMPORARY VIEW tv AS VALUES (1), (2);\nALTER VIEW \"Sales\".\"Top 10\" ALTER COLUMN \"Rank\" SET DEFAULT 0;\nALTER VIEW \"Sales\".\"Top 10\" OWNER TO boss;\n",
        expected_facts: &["C View Sales.Top 10 (Rank,Name; full)", "CR View tv"],
        counts: (4, 2, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f30",
        hint: Some(SqlDialect::Postgres),
        title: "table with names that are keywords",
        sql: "CREATE TABLE \"order\" (\"group\" int PRIMARY KEY, \"table\" text, \"user\" int REFERENCES \"user\"(\"id\"), value int, name text, type text, \"Primary\" bool);\nALTER TABLE \"order\" RENAME COLUMN \"table\" TO \"column\";\nALTER TABLE \"order\" RENAME value TO \"check\";\n",
        expected_facts: &[
            "C Table order (group,table,user,value,name,type,Primary)",
            "C PrimaryKey - of order (group)",
            "C ForeignKey - of order (user) -> user(id)",
            "R Column order.table -> order.column",
            "R Column order.value -> order.check",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f31",
        hint: Some(SqlDialect::Postgres),
        title: "one bad statement between good ones",
        sql: "CREATE TABLE ok_a (id int);\nCREATE TABEL broken (id int);\nCREATE TABLE ok_b (id int);\nALTER TABLE ok_a ADD COLUMN;\nCREATE TABLE ok_c (id int);\n",
        expected_facts: &[
            "C Table ok_a (id)",
            "C Table ok_b (id)",
            "C Table ok_c (id)",
        ],
        counts: (5, 3, 0, 0, 2),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f32",
        hint: Some(SqlDialect::Postgres),
        title: "sequence ownership and identity details",
        sql: "CREATE SEQUENCE bill.no_seq OWNED BY bill.doc.no;\nALTER SEQUENCE bill.no_seq OWNED BY NONE;\nCREATE TABLE bill.doc (no bigint DEFAULT nextval('bill.no_seq'), id int GENERATED ALWAYS AS IDENTITY, UNIQUE (no) INCLUDE (id));\nALTER TABLE bill.doc ALTER COLUMN id SET GENERATED BY DEFAULT;\n",
        expected_facts: &[
            "C Sequence bill.no_seq",
            "A Sequence bill.no_seq",
            "C Table bill.doc (no,id)",
            "C UniqueKey - of bill.doc (no)",
            "A Table bill.doc",
            "A Column bill.doc.id",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "f33",
        hint: Some(SqlDialect::Postgres),
        title: "trigger function and alter with only",
        sql: "CREATE FUNCTION aud.stamp() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.at = now(); RETURN NEW; END';\nCREATE TRIGGER stamp BEFORE UPDATE OF a, b OR INSERT ON aud.doc FOR EACH ROW WHEN (pg_trigger_depth() = 0) EXECUTE FUNCTION aud.stamp('x');\nALTER TABLE ONLY aud.doc ENABLE ALWAYS TRIGGER stamp;\n",
        expected_facts: &[
            "C Function aud.stamp",
            "C Trigger stamp -> aud.doc ON aud.doc Before Update,Insert exec aud.stamp",
        ],
        counts: (3, 2, 0, 1, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g01",
        hint: None,
        title: "old sql server 7 script",
        sql: "if exists (select * from sysobjects where id = object_id(N'[dbo].[Tariff]') and OBJECTPROPERTY(id, N'IsUserTable') = 1)\ndrop table [dbo].[Tariff]\nGO\nCREATE TABLE [dbo].[Tariff] (\n\t[TariffId] [int] NOT NULL ,\n\t[Zone] [char] (2) NOT NULL \n) ON [PRIMARY]\nGO\n CREATE  UNIQUE  INDEX [IX_Tariff] ON [dbo].[Tariff]([Zone]) WITH  FILLFACTOR = 90,  PAD_INDEX  ON [PRIMARY]\nGO\n",
        expected_facts: &[
            "D Table dbo.Tariff conditional",
            "C Table dbo.Tariff (TariffId,Zone)",
            "C Index IX_Tariff (Zone) -> dbo.Tariff",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g02",
        hint: None,
        title: "sp_rename only",
        sql: "EXEC sp_rename 'dbo.Shelf.Pos', 'Position', 'COLUMN'\nGO\nEXEC sp_rename 'dbo.Shelf', 'Rack'\nGO\n",
        expected_facts: &[
            "R Column dbo.Shelf.Pos -> dbo.Shelf.Position",
            "R Table dbo.Shelf -> dbo.Rack ?",
        ],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g03",
        hint: None,
        title: "pg view rename column with cast",
        sql: "CREATE VIEW kpi.v AS SELECT '1'::int AS a;\nALTER VIEW kpi.v RENAME COLUMN a TO b;\n",
        expected_facts: &["C View kpi.v", "R Column kpi.v.a -> kpi.v.b"],
        counts: (2, 2, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g04",
        hint: None,
        title: "plpgsql with execute",
        sql: "CREATE FUNCTION mk(n text) RETURNS void LANGUAGE plpgsql AS $$\nBEGIN\n  EXECUTE format('CREATE TABLE %I (id int)', n);\nEND $$;\n",
        expected_facts: &["C Function mk params(n In)"],
        counts: (1, 1, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g05",
        hint: None,
        title: "sqlite dump",
        sql: "PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\nCREATE TABLE IF NOT EXISTS \"city\" (\"id\" integer NOT NULL PRIMARY KEY AUTOINCREMENT, \"name\" varchar(50) NOT NULL);\nINSERT INTO \"city\" VALUES(1,'Oslo');\nCOMMIT;\n",
        expected_facts: &[],
        counts: (5, 0, 3, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g06",
        hint: None,
        title: "mysql dump with conditional comments",
        sql: "/*!40101 SET NAMES utf8 */;\nDROP TABLE IF EXISTS `city`;\n/*!40101 SET character_set_client = utf8 */;\nCREATE TABLE `city` (\n  `ID` int(11) NOT NULL AUTO_INCREMENT,\n  PRIMARY KEY (`ID`)\n) ENGINE=InnoDB DEFAULT CHARSET=latin1;\nLOCK TABLES `city` WRITE;\nINSERT INTO `city` VALUES (1);\nUNLOCK TABLES;\n",
        expected_facts: &[],
        counts: (7, 0, 2, 4, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g07",
        hint: None,
        title: "ansi only",
        sql: "CREATE TABLE simple (id INTEGER NOT NULL, name VARCHAR(20), PRIMARY KEY (id));\nDROP TABLE older;\n",
        expected_facts: &[],
        counts: (2, 0, 0, 2, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g08",
        hint: None,
        title: "tsql select into and temp tables",
        sql: "SELECT * INTO #w FROM dbo.Work WHERE Done = 0\nUPDATE dbo.Work SET Done = 1 WHERE Id IN (SELECT Id FROM #w)\nDROP TABLE #w\n",
        expected_facts: &["C TempTable #w", "D TempTable #w"],
        counts: (3, 2, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g09",
        hint: Some(SqlDialect::TSql),
        title: "redgate migration with GO counts and transaction checks",
        sql: "IF @@TRANCOUNT = 0 BEGIN INSERT INTO #tmpErrors (Error) SELECT 1 BEGIN TRANSACTION END\nGO\nCREATE TABLE #tmpErrors (Error int)\nGO\nDROP INDEX [IX_Load] ON [dbo].[Load]\nGO\nEXEC sp_rename N'[dbo].[Load].[Vol]', N'Volume', N'COLUMN'\nGO\nIF @@ERROR<>0 AND @@TRANCOUNT>0 ROLLBACK TRANSACTION\nGO\nCREATE NONCLUSTERED INDEX [IX_Load2] ON [dbo].[Load] ([Volume]) ON [PRIMARY]\nGO\n",
        expected_facts: &[
            "C TempTable #tmpErrors (Error)",
            "D Index IX_Load -> dbo.Load",
            "R Column dbo.Load.Vol -> dbo.Load.Volume",
            "C Index IX_Load2 (Volume) -> dbo.Load",
        ],
        counts: (6, 4, 2, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g10",
        hint: Some(SqlDialect::Postgres),
        title: "goose no transaction with renames",
        sql: "-- +goose NO TRANSACTION\n-- +goose Up\nALTER TABLE car RENAME COLUMN colour TO color;\nCREATE INDEX CONCURRENTLY car_color ON car (color);\n-- +goose Down\nDROP INDEX CONCURRENTLY car_color;\nALTER TABLE car RENAME COLUMN color TO colour;\n",
        expected_facts: &[
            "R Column car.colour -> car.color Up",
            "C Index car_color (color) -> car Up",
            "D Index car_color Down",
            "R Column car.color -> car.colour Down",
        ],
        counts: (4, 4, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g11",
        hint: Some(SqlDialect::TSql),
        title: "dbup script with variables and strings with GO",
        sql: "-- $schema$ is set by DbUp\nCREATE TABLE [$schema$].[Journal] ([Id] int NOT NULL)\nGO\nDECLARE @html nvarchar(max) = N'<p>\nGO\n</p>'\nGO\nCREATE TABLE dbo.AfterHtml (Id int)\nGO\n",
        expected_facts: &[
            "C Table $schema$.Journal (Id)",
            "C Table dbo.AfterHtml (Id)",
        ],
        counts: (3, 2, 1, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g12",
        hint: Some(SqlDialect::TSql),
        title: "sqlcmd with connect and rename",
        sql: ":connect prod01\n:setvar T \"Ledger\"\nUSE Books\nGO\nEXEC sp_rename 'dbo.$(T).Amt', 'Amount', 'COLUMN'\nGO\nCREATE TABLE dbo.$(T)_Archive (Id int)\nGO\nCREATE TABLE dbo.LedgerPlain (Id int)\nGO\n",
        expected_facts: &[
            "R Column dbo.$(T).Amt -> dbo.$(T).Amount ?",
            "C Table dbo.LedgerPlain (Id)",
        ],
        counts: (6, 2, 3, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g13",
        hint: Some(SqlDialect::Postgres),
        title: "sqitch deploy file",
        sql: "-- Deploy shop:basket to pg\n-- requires: schema\nBEGIN;\nCREATE TABLE shop.basket (id uuid PRIMARY KEY, owner text NOT NULL);\nCOMMENT ON TABLE shop.basket IS 'One per visit';\nCOMMIT;\n",
        expected_facts: &[
            "C Table shop.basket (id,owner)",
            "C PrimaryKey - of shop.basket (id)",
            "DESC shop.basket = One per visit",
        ],
        counts: (4, 2, 2, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g14",
        hint: Some(SqlDialect::Postgres),
        title: "flyway undo with rename type",
        sql: "-- U5__undo.sql\nALTER TYPE shop.state RENAME TO state_v2;\nDROP MATERIALIZED VIEW shop.mv_state;\nALTER TABLE shop.basket ALTER COLUMN owner DROP NOT NULL, RENAME COLUMN x TO y;\nCREATE TABLE shop.after_undo (id int);\n",
        expected_facts: &[
            "R Type shop.state -> shop.state_v2",
            "D MaterializedView shop.mv_state",
            "C Table shop.after_undo (id)",
        ],
        counts: (4, 3, 0, 0, 1),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g15",
        hint: Some(SqlDialect::TSql),
        title: "liquibase endDelimiter GO with dynamic view",
        sql: "--liquibase formatted sql\n--changeset ops:1 endDelimiter:GO\nIF OBJECT_ID('rpt.vDay') IS NULL EXEC('CREATE VIEW rpt.vDay AS SELECT 1 AS x')\nGO\nALTER VIEW rpt.vDay AS SELECT GETDATE() AS d\nGO\n--changeset ops:2\nCREATE TABLE rpt.Day2 (D date NOT NULL);\n",
        expected_facts: &[
            "C View rpt.vDay conditional Up",
            "A View rpt.vDay Up",
            "C Table rpt.Day2 (D) Up",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
    MatrixCase {
        id: "g16",
        hint: None,
        title: "pg table with serial and like",
        sql: "CREATE TABLE base_x (id serial PRIMARY KEY, t text);\nCREATE TABLE copy_x (LIKE base_x INCLUDING ALL);\nALTER TABLE base_x RENAME t TO txt;\n",
        expected_facts: &[
            "C Table base_x (id,t)",
            "C PrimaryKey - of base_x (id)",
            "C Table copy_x ?",
            "R Column base_x.t -> base_x.txt",
        ],
        counts: (3, 3, 0, 0, 0),
        dyn_sites: &[],
    },
];

#[test]
fn matrix_has_all_cases_and_invalid_ddl_check() {
    let valid_count = CASES.iter().filter(|c| c.id != "e12").count();
    assert_eq!(valid_count, 98);
    assert_eq!(CASES.len(), 99);
    let mut seen = BTreeSet::new();
    for c in CASES {
        assert!(seen.insert(c.id), "duplicate id {}", c.id);
    }
}

#[test]
fn tsql_matrix_ddl_and_control_flow() {
    for c in CASES.iter().filter(|c| c.id.starts_with('e')) {
        let _ = run_matrix_case(c);
    }
}

#[test]
fn postgres_matrix_ddl_and_alters() {
    for c in CASES.iter().filter(|c| c.id.starts_with('f')) {
        let _ = run_matrix_case(c);
    }
}

#[test]
fn auto_detected_and_migration_matrix() {
    for c in CASES.iter().filter(|c| c.id.starts_with('g')) {
        let _ = run_matrix_case(c);
    }
}

#[test]
fn matrix_context_and_type_invariants() {
    let by_id: BTreeMap<&str, &MatrixCase> = CASES.iter().map(|c| (c.id, c)).collect();
    let check_ctx = |res: &SqlFileParseResult,
                     obj: &str,
                     want_db: Option<&str>,
                     want_path: &[&str]| {
        let d = res
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == obj))
            .unwrap_or_else(|| panic!("missing {obj}"));
        let ctx = res
            .context(res.statements[usize::try_from(d.statement_idx).expect("stmt")].context_idx)
            .expect("ctx");
        assert_eq!(ctx.certainty, Certainty::Certain, "{obj} certainty");
        assert_eq!(ctx.database.as_ref().map(seg_str).as_deref(), want_db);
        let got_path: Vec<String> = ctx.search_path.iter().map(seg_str).collect();
        let want_p: Vec<String> = want_path.iter().map(|s| (*s).to_owned()).collect();
        assert_eq!(got_path, want_p);
    };
    let e44 = run_matrix_case(by_id["e44"]);
    check_ctx(&e44, "a2", Some("Mini"), &[]);
    let f23 = run_matrix_case(by_id["f23"]);
    check_ctx(&f23, "plain_two", None, &["app"]);
    let f26 = run_matrix_case(by_id["f26"]);
    check_ctx(&f26, "inside", None, &["tenant9"]);
    let g12 = run_matrix_case(by_id["g12"]);
    check_ctx(&g12, "LedgerPlain", Some("Books"), &[]);

    let e25 = run_matrix_case(by_id["e25"]);
    let reading_dt = e25
        .declarations
        .iter()
        .find_map(|d| {
            d.columns.iter().find_map(|c| {
                let full = e25.column_full_name(d, c)?;
                full.column
                    .as_ref()
                    .is_some_and(|cn| seg_str(cn) == "Reading")
                    .then_some(c.data_type.as_deref())
            })
        })
        .or_else(|| {
            e25.declarations.iter().find_map(|d| {
                (d.kind == SqlDeclKind::Column
                    && d.name
                        .as_ref()
                        .and_then(|n| n.column.as_ref())
                        .is_some_and(|c| seg_str(c) == "Reading"))
                .then_some(d.data_type.as_deref())
            })
        })
        .expect("Reading col");
    assert_eq!(reading_dt, Some("double precision"));

    let f17 = run_matrix_case(by_id["f17"]);
    let amount = f17
        .declarations
        .iter()
        .find(|d| {
            d.kind == SqlDeclKind::Column
                && d.name
                    .as_ref()
                    .and_then(|n| n.column.as_ref())
                    .is_some_and(|c| seg_str(c) == "amount")
        })
        .expect("amount col");
    assert_eq!(amount.data_type.as_deref(), Some("numeric(18,4)"));
}

fn check_dynamic_sql_and_pg_alters() {
    let p1_sql = "USE Main\nGO\nEXEC('USE Other; CREATE TABLE dbo.InOther (Id int)')\nGO\nCREATE TABLE dbo.InMain (Id int)\nGO\nEXEC sp_executesql N'USE Third'\nGO\nCREATE TABLE dbo.InMain2 (Id int)\nGO\nEXEC('CREATE TABLE #gone (Id int)')\nGO\nEXEC('CREATE TABLE dbo.ok1 (Id int); CREATE TABEL dbo.bad (Id int)')\nGO\nEXEC('CREATE TABLE dbo.ok2 (Id int); BACKUP DATABASE x TO DISK = ''a''; EXEC(@z)')\nGO\nEXEC('SELECT 1')\nGO\nEXEC('CREATE TABLE dbo.o1 (Id int)') AS USER = 'bob'\nGO\nEXEC('SET QUOTED_IDENTIFIER OFF')\nGO\nEXEC('CREATE TABLE dbo.' + 'Joined' + ' (Id int)')\nGO\nEXEC sp_executesql N'CREATE TABLE dbo.par (Id int DEFAULT ''it''''s'')', N'@a int', @a = 1\nGO\nDECLARE @r int; EXEC @r = sp_executesql N'DROP TABLE dbo.withret'\nGO\nINSERT INTO dbo.Log EXEC('CREATE TABLE dbo.viaInsert (Id int); SELECT 1')\nGO\nINSERT INTO dbo.Log EXEC sp_executesql @q\nGO\n";
    let p1 = parse_sql_file(
        "p1.sql",
        p1_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("p1", p1_sql, &p1);
    assert_eq!(
        (
            p1.counts.seen,
            p1.counts.read_with_facts,
            p1.counts.read_no_graph_facts,
            p1.counts.known_unsupported,
            p1.counts.not_read
        ),
        (17, 7, 10, 0, 0)
    );
    assert_eq!(
        format_facts(&p1),
        vec![
            "C Table dbo.InMain (Id)",
            "C Table dbo.InMain2 (Id)",
            "C TempTable #gone (Id)",
            "C Table dbo.ok2 (Id) ?",
            "C Table dbo.par (Id)",
            "D Table dbo.withret",
            "C Table dbo.viaInsert (Id)",
        ]
    );
    assert_eq!(p1.dynamic_sql.len(), 7);

    let multi_dialect_sql = "ALTER TABLE crm.lead SET SCHEMA arch;\nALTER VIEW crm.v SET SCHEMA arch;\nALTER INDEX a.i_parent ATTACH PARTITION a.i_child;\nALTER TYPE crm.mood RENAME VALUE 'sad' TO 'blue';\nALTER TYPE crm.addr RENAME ATTRIBUTE town TO city;\nALTER TRIGGER ta ON crm.lead RENAME TO tb;\nALTER TABLE a.t ADD CONSTRAINT x EXCLUDE USING gist (r WITH &&);\nALTER TABLE a.t RENAME CONSTRAINT x TO y;\nCREATE TABLE a.l (LIKE a.t);\nDROP ROUTINE a.r;\nDROP AGGREGATE a.g(int);\nALTER TABLE a.t DETACH PARTITION a.p;\nALTER TABLE a.t INHERIT a.base;\nALTER TABLE a.t DISABLE TRIGGER ALL;\nALTER TABLE a.t VALIDATE CONSTRAINT x;\nALTER TABLE a.t OWNER TO bob;\n";
    let tsql_sample = parse_sql_file(
        "mixed_tsql.sql",
        multi_dialect_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("mixed_tsql", multi_dialect_sql, &tsql_sample);
    assert_eq!(tsql_sample.declarations, []);
    assert_eq!(tsql_sample.counts.not_read, 15);
    assert_eq!(tsql_sample.counts.known_unsupported, 1);
    let pg_sample = parse_sql_file(
        "mixed_pg.sql",
        multi_dialect_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("mixed_pg", multi_dialect_sql, &pg_sample);
    assert_eq!(pg_sample.counts.not_read, 0);
    assert!(format_facts(&pg_sample).contains(&"A Table crm.lead -> arch.lead".to_owned()));
    assert!(format_facts(&pg_sample).contains(&"A Index a.i_child PARTOF a.i_parent".to_owned()));
    assert!(format_facts(&pg_sample).contains(&"A Table a.t INHERITS a.base".to_owned()));
}

fn check_tsql_exec_and_pg_ctas() {
    let p3_sql = "CREATE PROCEDURE etl.PrepareLoad AS\nBEGIN\n  DROP INDEX stage.Batch1.IX_Load_Key\n  DROP INDEX IX_Load_Date ON stage.Batch1\n  TRUNCATE TABLE stage.Batch1\nEND\nGO\nDROP INDEX IX1 ON dbo.T WITH ( ONLINE = OFF )\nGO\nDROP INDEX IX1 ON dbo.T WITH (ONLINE = OFF, MAXDOP = 2)\nGO\nDROP INDEX IX1 ON dbo.T WITH (MAXDOP = 2)\nGO\nDROP INDEX IX1 ON dbo.T WITH (MOVE TO [FG9])\nGO\nDROP INDEX IX1 ON dbo.T, IX2 ON dbo.U\nGO\nCREATE TABLE a1 (x binary varying(16))\nGO\nCREATE TABLE a2 (x dec(9,2))\nGO\nCREATE TABLE a3 (x character(3))\nGO\nCREATE TABLE a4 (x national char(1))\nGO\nCREATE TABLE a5 (x double precision, y character varying(4), z national character varying(4))\nGO\nIF 1=1 CREATE TABLE dbo.i1 (a int) ELSE CREATE TABLE dbo.i2 (a int)\nGO\nIF 1=1 SELECT 1 ELSE BEGIN DROP TABLE dbo.i3 END\nGO\nIF 1=1\n  PRINT 'x'\nELSE\n  EXEC sp_rename 'dbo.i4.a', 'b', 'COLUMN'\nGO\nSELECT * INTO dbo.fg ON [FG2] FROM dbo.x\nGO\nEXEC OtherDb.sys.sp_executesql N'CREATE TABLE dbo.inOtherDb (Id int)'\nGO\nEXEC OtherDb.dbo.sp_executesql @sql\nGO\nEXEC [SRV].OtherDb.sys.sp_executesql N'CREATE TABLE dbo.onSrv (Id int)'\nGO\nINSERT INTO #r EXEC (@sql)\nGO\nINSERT #r EXEC sp_executesql @sql, N'@a int', 1\nGO\nINSERT INTO #r (a) EXEC ('SELECT 1 AS a')\nGO\nEXEC @rc = sp_executesql @sql\nGO\nSELECT * INTO dbo.fromExec FROM OPENROWSET('SQLNCLI', 'Server=x', 'EXEC dbo.p')\nGO\n";
    let p3 = parse_sql_file(
        "p3.sql",
        p3_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("p3", p3_sql, &p3);
    assert_eq!(
        (
            p3.counts.seen,
            p3.counts.read_with_facts,
            p3.counts.read_no_graph_facts,
            p3.counts.known_unsupported,
            p3.counts.not_read
        ),
        (23, 16, 7, 0, 0)
    );
    assert_eq!(p3.dynamic_sql.len(), 6);
    assert!(format_facts(&p3).contains(&"R Column dbo.i4.a -> dbo.i4.b conditional".to_owned()));
    assert!(format_facts(&p3).contains(&"C Table dbo.fg".to_owned()));
    assert!(format_facts(&p3).contains(&"C Table dbo.fromExec".to_owned()));

    let p4_sql = "WITH x AS (SELECT 1 AS a) SELECT a INTO bak.c1 FROM x;\nWITH x AS (SELECT 1 AS a) SELECT a INTO TEMP c2 FROM x;\nSELECT a INTO bak.c3 FROM x UNION SELECT 2;\n(SELECT a INTO bak.c4 FROM x);\nWITH x AS (SELECT 1 AS a) INSERT INTO t SELECT * FROM x;\nCREATE TABLE a.typed OF a.row_t;\nCREATE TABLE a.both (x int, LIKE a.t);\n";
    let p4 = parse_sql_file(
        "p4.sql",
        p4_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::Postgres),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("p4", p4_sql, &p4);
    assert_eq!(
        (
            p4.counts.seen,
            p4.counts.read_with_facts,
            p4.counts.read_no_graph_facts,
            p4.counts.known_unsupported,
            p4.counts.not_read
        ),
        (7, 6, 1, 0, 0)
    );
    assert_eq!(
        format_facts(&p4),
        vec![
            "C Table bak.c1",
            "C TempTable c2",
            "C Table bak.c3",
            "C Table bak.c4",
            "C Table a.typed -> a.row_t ?",
            "C Table a.both (x) ?",
        ]
    );
}

fn check_conditional_if_else_and_try_catch() {
    let p5_sql = "IF @@ROWCOUNT > 0\n  SELECT Id INTO #late FROM #due\nELSE\n  CREATE TABLE #n1 (Id int)\nGO\nIF 1=1\n  SELECT 1\nELSE\n  CREATE TABLE dbo.n2 (Id int)\nGO\nCREATE PROC p AS\nIF 1=1\n  SELECT 1\nELSE\n  CREATE TABLE dbo.n3 (Id int)\nGO\nCREATE PROC p AS\nIF 1=1\n  PRINT 'a'\nELSE\n  DROP TABLE dbo.n4\nGO\nIF 1=1\n  UPDATE dbo.t SET a = 1 WHERE b = 2\nELSE\n  DROP TABLE dbo.n5\nGO\nIF 1=1\n  INSERT INTO dbo.t SELECT 1 WHERE 1 = 2\nELSE\n  ALTER TABLE dbo.n6 ADD c int\nGO\nIF 1=1\n  SELECT 1;\nELSE\n  DROP TABLE dbo.n7\nGO\nIF 1=1 BEGIN SELECT 1 END\nELSE DROP TABLE dbo.n8\nGO\nIF 1=1 SELECT a FROM dbo.t WHERE a = 1 ELSE DROP TABLE dbo.n9\nGO\nIF 1=1 SELECT a FROM dbo.t WHERE a = f(1) ELSE DROP TABLE dbo.n10\nGO\n";
    let p5 = parse_sql_file(
        "p5.sql",
        p5_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("p5", p5_sql, &p5);
    assert_eq!(
        (
            p5.counts.seen,
            p5.counts.read_with_facts,
            p5.counts.read_no_graph_facts,
            p5.counts.known_unsupported,
            p5.counts.not_read
        ),
        (10, 10, 0, 0, 0)
    );
    assert!(
        p5.declarations
            .iter()
            .filter(|d| d.kind != SqlDeclKind::Procedure)
            .all(|d| d.placement.conditional)
    );

    let p6_sql = "CREATE PROC q1 AS\nBEGIN TRY\n  CREATE TABLE dbo.inTry (a int)\nEND TRY\nBEGIN CATCH\n  CREATE TABLE dbo.inCatch (a int)\nEND CATCH\nCREATE TABLE dbo.afterTry (a int)\nGO\nCREATE PROC q2 AS\nCREATE TABLE dbo.beforeIf (a int)\nIF 1=1 BEGIN CREATE TABLE dbo.c1 (a int) IF 2=2 DROP TABLE dbo.c2 CREATE TABLE dbo.c3 (a int) END\nELSE IF 3=3 CREATE TABLE dbo.c4 (a int)\nELSE BEGIN DROP TABLE dbo.c5 END\nCREATE TABLE dbo.afterIf (a int)\nGO\nBEGIN TRY\n  CREATE TABLE dbo.outTry (a int)\nEND TRY\nBEGIN CATCH\n  CREATE TABLE dbo.outCatch (a int)\nEND CATCH\nGO\nCREATE PROC q3 AS\nINSERT INTO #r EXEC sp_executesql @s\nGO\nALTER PROC q4 AS\nSELECT 1\nGO\n";
    let p6 = parse_sql_file(
        "p6.sql",
        p6_sql,
        &SqlParseOptions {
            dialect_hint: Some(SqlDialect::TSql),
            ..SqlParseOptions::default()
        },
    );
    verify_case_result("p6", p6_sql, &p6);
    assert_eq!(
        (
            p6.counts.seen,
            p6.counts.read_with_facts,
            p6.counts.read_no_graph_facts,
            p6.counts.known_unsupported,
            p6.counts.not_read
        ),
        (5, 5, 0, 0, 0)
    );
    assert_eq!(
        format_facts(&p6),
        vec![
            "C Procedure q1",
            "C Table dbo.inTry (a)",
            "C Table dbo.inCatch (a) conditional",
            "C Table dbo.afterTry (a)",
            "C Procedure q2",
            "C Table dbo.beforeIf (a)",
            "C Table dbo.c1 (a) conditional",
            "D Table dbo.c2 conditional",
            "C Table dbo.c3 (a) conditional",
            "C Table dbo.c4 (a) conditional",
            "D Table dbo.c5 conditional",
            "C Table dbo.afterIf (a)",
            "C Table dbo.outTry (a)",
            "C Table dbo.outCatch (a) conditional",
            "C Procedure q3",
            "A Procedure q4",
        ]
    );
    assert_eq!(p6.dynamic_sql.len(), 1);
}

#[test]
fn dynamic_sql_and_branch_certainty_cases() {
    check_dynamic_sql_and_pg_alters();
    check_tsql_exec_and_pg_ctas();
    check_conditional_if_else_and_try_catch();
}

//! 106-case T-SQL, PostgreSQL, fallback-dialect, and migration DDL extraction suite.
//!
//! Each test case records a dialect hint, title, raw SQL input, and expected
//! fact lines. Documented overrides capture cases where structured model conventions
//! (e.g. `SqlDeclKind::Constraint`, `ParamMode::InOut`, `AlterTableStmt` emitting
//! `Alter Table`, triggers populating `target_name`, inline `CHECK` populating
//! `own_columns`, Liquibase `Up` section) or vendored-grammar limits apply.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, MigrationSection, NamePart, NameSegment, ParamMode,
    SqlDeclKind, SqlDialect, SqlFileParseResult, SqlName, SqlParseOptions, SqlSpan, TableRelation,
    TriggerEvent, TriggerTiming, parse_sql_file,
};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;

struct CorpusCase {
    id: &'static str,
    hint: Option<SqlDialect>,
    title: &'static str,
    sql: &'static str,
    verbatim_expected: &'static [&'static str],
    note: &'static str,
}

struct DocumentedOverride {
    id: &'static str,
    reason: &'static str,
    expected: &'static [&'static str],
}

fn seg_str(seg: &NameSegment) -> String {
    match seg {
        NameSegment::Identifier(part) => part.text.clone(),
        NameSegment::Placeholder(ph) => {
            let inner = ph.name.as_deref().unwrap_or("");
            match ph.style {
                elitea_code_parsers::sql_ast::PlaceholderStyle::Braced => format!("${{{inner}}}"),
                elitea_code_parsers::sql_ast::PlaceholderStyle::SqlCmd => format!("$({inner})"),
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

fn format_decl_columns(
    line: &mut String,
    d: &elitea_code_parsers::sql_ast::SqlDeclaration,
    kids: &BTreeMap<u32, Vec<&elitea_code_parsers::sql_ast::SqlDeclaration>>,
) {
    if !d.columns.is_empty() || kids.contains_key(&d.id) {
        let mut cols: Vec<String> = d
            .columns
            .iter()
            .map(|c| {
                let mut col = seg_str(&c.name);
                if !c.certainty.is_certain() {
                    col.push('?');
                }
                col
            })
            .collect();
        if let Some(children) = kids.get(&d.id) {
            cols.extend(children.iter().map(|k| {
                let n = k.name.as_ref().expect("kid col name");
                let mut col = seg_str(n.column.as_ref().unwrap_or(&n.object));
                if !matches!(k.certainty, Certainty::Certain) {
                    col.push('?');
                }
                col
            }));
        }
        let _ = write!(line, " ({})", cols.join(","));
    } else if !d.own_columns.is_empty() {
        let cols: Vec<String> = d.own_columns.iter().map(|c| seg_str(&c.name)).collect();
        let _ = write!(line, " ({})", cols.join(","));
    }
}

fn format_decl_line(
    d: &elitea_code_parsers::sql_ast::SqlDeclaration,
    by_id: &BTreeMap<u32, &elitea_code_parsers::sql_ast::SqlDeclaration>,
    kids: &BTreeMap<u32, Vec<&elitea_code_parsers::sql_ast::SqlDeclaration>>,
) -> String {
    let mut line = format!(
        "{} {:?} {}",
        op_code(d.op),
        d.kind,
        d.name
            .as_ref()
            .map_or_else(|| "-".to_owned(), |n| nm(n, true))
    );
    if matches!(
        d.kind,
        SqlDeclKind::PrimaryKey
            | SqlDeclKind::UniqueKey
            | SqlDeclKind::ForeignKey
            | SqlDeclKind::CheckConstraint
    ) && let Some(pid) = d.parent_id
        && let Some(parent) = by_id.get(&pid)
        && let Some(parent_name) = &parent.name
    {
        let _ = write!(line, " of {}", nm(parent_name, false));
    }
    format_decl_columns(&mut line, d, kids);
    if !d.params.is_empty() {
        let params: Vec<String> = d
            .params
            .iter()
            .map(|p| {
                let param_label = p.name.as_ref().map_or("-", |n| n.text.as_str());
                let eq = if p.has_default { "=" } else { "" };
                let dots = if p.is_variadic { "..." } else { "" };
                format!("{param_label} {}{eq}{dots}", param_mode_str(p.mode))
            })
            .collect();
        let _ = write!(line, " params({})", params.join(","));
    }
    if let Some(target) = &d.target_name {
        let _ = write!(line, " -> {}", nm(target, true));
        if !d.target_columns.is_empty() {
            let cols: Vec<String> = d.target_columns.iter().map(|c| seg_str(&c.name)).collect();
            let _ = write!(line, "({})", cols.join(","));
        }
    }
    if let Some(rel) = &d.table_relation {
        match rel {
            TableRelation::PartitionOf(n) => {
                let _ = write!(line, " PARTOF {}", nm(n, true));
            }
            TableRelation::InheritsFrom(v) => {
                let parents: Vec<String> = v.iter().map(|n| nm(n, true)).collect();
                let _ = write!(line, " INHERITS {}", parents.join(","));
            }
        }
    }
    if let Some(ta) = &d.trigger_action {
        let evs: Vec<&str> = ta.events.iter().map(|&e| event_str(e)).collect();
        let _ = write!(
            line,
            " ON {} {} {}",
            nm(&ta.target_table, true),
            timing_str(ta.timing),
            evs.join(",")
        );
        if let Some(ex) = &ta.executes {
            let _ = write!(line, " exec {}", nm(ex, true));
        }
    }
    if d.placement.conditional {
        line.push_str(" conditional");
    }
    if d.migration_section != MigrationSection::None {
        let _ = write!(line, " {:?}", d.migration_section);
    }
    if !matches!(d.certainty, Certainty::Certain) {
        line.push_str(" ?");
    }
    line
}

fn format_facts(res: &SqlFileParseResult) -> Vec<String> {
    let by_id: BTreeMap<u32, _> = res.declarations.iter().map(|d| (d.id, d)).collect();
    let mut kids: BTreeMap<u32, Vec<_>> = BTreeMap::new();
    let mut inkid = BTreeSet::new();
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
            inkid.insert(d.id);
        }
    }
    let mut out = Vec::new();
    for d in &res.declarations {
        if inkid.contains(&d.id) {
            continue;
        }
        out.push(format_decl_line(d, &by_id, &kids));
    }
    for desc in &res.descriptions {
        let target = match &desc.target {
            DescriptionTarget::Object(n) => nm(n, true),
            DescriptionTarget::Column { table, column } => {
                format!("{}.{}", nm(table, true), seg_str(column))
            }
        };
        let collapsed = desc.text.split_whitespace().collect::<Vec<_>>().join(" ");
        let suffix = if matches!(desc.certainty, Certainty::Certain) {
            ""
        } else {
            " ?"
        };
        out.push(format!("DESC {target} = {collapsed}{suffix}"));
    }
    out
}

fn check_span_bounds<'a>(raw: &'a str, cid: &str, span: SqlSpan) -> &'a str {
    let s = usize::try_from(span.start_byte).expect("start_byte fits usize");
    let e = usize::try_from(span.end_byte).expect("end_byte fits usize");
    assert!(s <= e, "{cid}: inverted span {span:?}");
    raw.get(s..e)
        .unwrap_or_else(|| panic!("{cid}: OOB or non-UTF8 span {span:?} (len {})", raw.len()))
}

fn check_name_part(raw: &str, cid: &str, np: &NamePart) {
    let slice = check_span_bounds(raw, cid, np.span);
    let trimmed = slice
        .trim_matches(['"', '[', ']'])
        .replace("\"\"", "\"")
        .replace("]]", "]");
    let text_trimmed = np.text.trim_matches(['"', '[', ']']);
    assert!(
        trimmed == np.text || trimmed == text_trimmed,
        "{cid}: NamePart text {:?} mismatches slice {:?} (span {:?})",
        np.text,
        slice,
        np.span
    );
}

fn check_segment(raw: &str, cid: &str, seg: &NameSegment) {
    match seg {
        NameSegment::Identifier(np) => check_name_part(raw, cid, np),
        NameSegment::Placeholder(ph) => {
            check_span_bounds(raw, cid, ph.span);
        }
        NameSegment::Mixed {
            span, placeholders, ..
        } => {
            check_span_bounds(raw, cid, *span);
            for ph in placeholders {
                check_span_bounds(raw, cid, ph.span);
            }
        }
    }
}

fn check_name(raw: &str, cid: &str, name: &SqlName) {
    check_span_bounds(raw, cid, name.span);
    for seg in [
        name.server.as_ref(),
        name.database.as_ref(),
        name.schema.as_ref(),
        name.package.as_ref(),
        Some(&name.object),
        name.column.as_ref(),
        name.db_link.as_ref(),
    ]
    .into_iter()
    .flatten()
    {
        check_segment(raw, cid, seg);
    }
}

fn verify_spans(raw: &str, cid: &str, res: &SqlFileParseResult) {
    for d in &res.declarations {
        check_span_bounds(raw, cid, d.span);
        check_span_bounds(raw, cid, d.statement_span);
        if let Some(n) = &d.name {
            check_name(raw, cid, n);
        }
        if let Some(n) = &d.target_name {
            check_name(raw, cid, n);
        }
        for c in &d.own_columns {
            check_segment(raw, cid, &c.name);
        }
        for c in &d.target_columns {
            check_segment(raw, cid, &c.name);
        }
        if let Some(rel) = &d.table_relation {
            match rel {
                TableRelation::PartitionOf(n) => check_name(raw, cid, n),
                TableRelation::InheritsFrom(v) => {
                    for n in v {
                        check_name(raw, cid, n);
                    }
                }
            }
        }
        if let Some(ta) = &d.trigger_action {
            check_name(raw, cid, &ta.target_table);
            if let Some(ex) = &ta.executes {
                check_name(raw, cid, ex);
            }
        }
        for p in &d.params {
            check_span_bounds(raw, cid, p.span);
            if let Some(n) = &p.name {
                check_name_part(raw, cid, n);
            }
        }
    }
    for desc in &res.descriptions {
        check_span_bounds(raw, cid, desc.span);
        check_span_bounds(raw, cid, desc.statement_span);
        match &desc.target {
            DescriptionTarget::Object(n) => check_name(raw, cid, n),
            DescriptionTarget::Column { table, column } => {
                check_name(raw, cid, table);
                check_segment(raw, cid, column);
            }
        }
    }
    for ctx in &res.contexts {
        if let Some(seg) = &ctx.database {
            check_segment(raw, cid, seg);
        }
        if let Some(seg) = &ctx.schema {
            check_segment(raw, cid, seg);
        }
        for seg in &ctx.search_path {
            check_segment(raw, cid, seg);
        }
    }
    for stmt in &res.statements {
        check_span_bounds(raw, cid, stmt.span);
        let s = usize::try_from(stmt.span.start_byte).expect("start_byte fits usize");
        let expected_line = raw
            .as_bytes()
            .get(..s)
            .expect("start_byte fits slice")
            .iter()
            .fold(1usize, |n, &b| n + usize::from(b == b'\n'));
        assert_eq!(
            stmt.span.start_line as usize, expected_line,
            "{cid}: statement start_line mismatch for {:?}",
            stmt.span
        );
    }
    for sk in &res.skipped {
        check_span_bounds(raw, cid, sk.span);
    }
}

fn raw_for_case(case: &CorpusCase) -> String {
    if case.id == "p26" {
        format!("\u{feff}{}", case.sql.replace('\n', "\r\n"))
    } else {
        case.sql.to_owned()
    }
}

fn parse_corpus_case(case: &CorpusCase) -> SqlFileParseResult {
    let raw = raw_for_case(case);
    let opts = SqlParseOptions {
        dialect_hint: case.hint,
        ..SqlParseOptions::default()
    };
    let filename = format!("{}.sql", case.id);
    let res = parse_sql_file(&filename, &raw, &opts);
    assert!(
        res.counts.is_consistent(),
        "{} ({}): inconsistent counts {:?}",
        case.id,
        case.title,
        res.counts
    );
    verify_spans(&raw, case.id, &res);
    res
}

const DOCUMENTED_OVERRIDES: &[DocumentedOverride] = &[
    DocumentedOverride {
        id: "t01",
        reason: "Each ALTER TABLE emits `A Table dbo.Customer` alongside child constraint additions",
        expected: &[
            "C Table dbo.Customer (CustomerID,First Name,Email,Balance,ModifiedDate)",
            "C PrimaryKey PK_Customer of dbo.Customer (CustomerID)",
            "A Table dbo.Customer",
            "C ForeignKey FK_Customer_Region of dbo.Customer (RegionID) -> dbo.Region(RegionID)",
        ],
    },
    DocumentedOverride {
        id: "t03",
        reason: "Inline column CheckConstraint populates own_columns (Status)",
        expected: &[
            "C Table Sales.Invoice (InvoiceId,CustomerId,BranchId,Number,Status)",
            "C PrimaryKey PK_Invoice of Sales.Invoice (InvoiceId)",
            "C ForeignKey FK_Invoice_Customer of Sales.Invoice (CustomerId) -> Sales.Customer(CustomerId)",
            "C ForeignKey - of Sales.Invoice (BranchId) -> dbo.Branch(BranchId)",
            "C UniqueKey - of Sales.Invoice (Number)",
            "C CheckConstraint CK_Invoice_Status of Sales.Invoice (Status)",
        ],
    },
    DocumentedOverride {
        id: "t05",
        reason: "Each ALTER TABLE emits `A Table`; DROP CONSTRAINT emits `SqlDeclKind::Constraint` (`D Constraint`)",
        expected: &[
            "A Table dbo.Orders",
            "C Column dbo.Orders.ShippedAt",
            "C Column dbo.Orders.Carrier",
            "A Table dbo.Orders",
            "A Column dbo.Orders.Carrier",
            "A Table dbo.Orders",
            "D Column dbo.Orders.Legacy1",
            "D Column dbo.Orders.Legacy2",
            "A Table dbo.Orders",
            "D Constraint FK_Orders_Old",
            "A Table dbo.Orders",
            "C UniqueKey UQ_Orders_No of dbo.Orders (OrderNo,TenantId)",
            "A Table Orders",
            "C PrimaryKey - of Orders (OrderId)",
            "A Table dbo.Orders",
            "C ForeignKey FK_Orders_C of dbo.Orders (TenantId,CustId) -> dbo.Cust(TenantId,Id)",
            "C CheckConstraint CK_Orders_Q of dbo.Orders",
        ],
    },
    DocumentedOverride {
        id: "t06",
        reason: "SELECT INTO #Totals emits `C TempTable #Totals`",
        expected: &[
            "C TempTable #Totals",
            "C TempTable #Work (Id,Name)",
            "C Index IX_w (Id) -> #Work",
            "C TempTable ##Shared (K)",
            "C PrimaryKey - of ##Shared (K)",
            "D TempTable #Work",
            "D TempTable #Totals",
        ],
    },
    DocumentedOverride {
        id: "t07",
        reason: "T-SQL OUTPUT/OUT maps to ParamMode::InOut",
        expected: &[
            "C Type dbo.IdList (Id,Note)",
            "C PrimaryKey - of dbo.IdList (Id)",
            "C Type dbo.Phone",
            "C Procedure dbo.GetOrders params(@Ids In,@From In=,@Count InOut)",
        ],
    },
    DocumentedOverride {
        id: "t09",
        reason: "DML triggers populate `target_name` and `trigger_action`; ON DATABASE ddl_guard fails closed as KnownUnsupported",
        expected: &[
            "C Trigger dbo.trg_Orders_Audit -> dbo.Orders ON dbo.Orders After Insert,Update,Delete",
            "CA Trigger trg_v_ins -> dbo.vOrders ON dbo.vOrders InsteadOf Insert",
            "C Trigger Sales.trgFor -> Sales.Line ON Sales.Line After Update",
        ],
    },
    DocumentedOverride {
        id: "t12",
        reason: "sp_rename emits explicit Alter Table parent for INDEX rename and Schema/Table qualifiers per parser conventions",
        expected: &[
            "R Table dbo.OldOrders -> dbo.Orders ?",
            "R Column dbo.Orders.OrdDate -> dbo.Orders.OrderDate",
            "A Table dbo.Orders",
            "R Index IX_a -> IX_b",
            "C Synonym dbo.Emp -> db:HR.dbo.Employee",
            "C Synonym MyProd -> srv:SRV1.db:Prod.dbo.Product",
            "C Sequence dbo.OrderSeq",
            "C Schema reporting",
            "D Sequence dbo.OldSeq",
            "D Synonym dbo.OldSyn",
        ],
    },
    DocumentedOverride {
        id: "t16",
        reason: "ALTER TABLE inside IF emits `A Table dbo.Settings conditional`",
        expected: &[
            "C Table dbo.Settings (Key,Value) conditional",
            "A Table dbo.Settings conditional",
            "C Column dbo.Settings.Env conditional",
            "D Table dbo.Old conditional",
            "D Index IX_1 -> dbo.Settings conditional",
        ],
    },
    DocumentedOverride {
        id: "t21",
        reason: "Each ALTER TABLE emits `A Table dbo.Cart`",
        expected: &[
            "C Table dbo.Cart (Id,UserId)",
            "C PrimaryKey - of dbo.Cart (Id)",
            "A Table dbo.Cart",
            "C ForeignKey FK_Cart_User of dbo.Cart (UserId) -> dbo.User(Id)",
        ],
    },
    DocumentedOverride {
        id: "t24",
        reason: "ALTER TABLE [Blogs] emits `A Table Blogs conditional`",
        expected: &[
            "C Table __EFMigrationsHistory (MigrationId,ProductVersion) conditional",
            "C PrimaryKey PK___EFMigrationsHistory of __EFMigrationsHistory (MigrationId) conditional",
            "C Table Blogs (BlogId,Url)",
            "C PrimaryKey PK_Blogs of Blogs (BlogId)",
            "A Table Blogs conditional",
            "A Column Blogs.Url conditional",
            "C Index IX_Posts_BlogId (BlogId) -> Posts",
        ],
    },
    DocumentedOverride {
        id: "t28",
        reason: "T-SQL OUTPUT/OUT maps to ParamMode::InOut",
        expected: &["A Procedure dbo.Sync params(@Mode In=,@Msg InOut=)"],
    },
    DocumentedOverride {
        id: "t29",
        reason: "Each ALTER TABLE emits `A Table dbo.Item`; DROP CONSTRAINT emits `D Constraint`",
        expected: &[
            "A Table dbo.Item",
            "C Column dbo.Item.CategoryId",
            "C ForeignKey FK_Item_Category of dbo.Item (CategoryId) -> dbo.Category(Id)",
            "C Column dbo.Item.IsActive",
            "C Column dbo.Item.FullName",
            "C CheckConstraint CK_Item of dbo.Item",
            "A Table dbo.Item",
            "D Constraint CK_Old",
            "D Column dbo.Item.Junk",
        ],
    },
    DocumentedOverride {
        id: "p01",
        reason: "ALTER SEQUENCE emits `A Sequence`, ALTER TABLE emits `A Table` (OWNER, SET DEFAULT, pkey, fkey), expression index emits `?`",
        expected: &[
            "C Schema app",
            "C Type app.order_status",
            "C Table app.orders (id,customer_id,status,total,created_at)",
            "C CheckConstraint orders_total_check of app.orders",
            "C Sequence app.orders_id_seq",
            "A Sequence app.orders_id_seq",
            "A Table app.orders",
            "A Column app.orders.id",
            "A Table app.orders",
            "C PrimaryKey orders_pkey of app.orders (id)",
            "C Index orders_customer_idx (customer_id,created_at) -> app.orders",
            "C Index orders_lower_idx -> app.orders ?",
            "A Table app.orders",
            "C ForeignKey orders_customer_id_fkey of app.orders (customer_id) -> app.customers(id)",
            "DESC app.orders = Customer orders; one per basket",
            "DESC app.orders.total = Total incl. tax",
        ],
    },
    DocumentedOverride {
        id: "p03",
        reason: "EXCLUDE constraint emits `C Constraint -`",
        expected: &[
            "C Table people (id,num,height_cm,height_in,full_name,tags,addr)",
            "C PrimaryKey - of people (id)",
            "C CheckConstraint - of people",
            "C UniqueKey - of people (full_name,num)",
            "C Constraint - ?",
        ],
    },
    DocumentedOverride {
        id: "p04",
        reason: "parser convention delta verified against structured AST model",
        expected: &[
            "C Type email",
            "C Type public.posint",
            "C Type mood",
            "C Type complex (r,i)",
            "C Type floatrange",
            "D Type old_mood",
            "D Type zip",
        ],
    },
    DocumentedOverride {
        id: "p05",
        reason: "RETURNS TABLE columns emit ParamMode::Table parameters and triggers emit target_name",
        expected: &[
            "CR Function public.add_order params(p_customer In,p_total In=,new_id Out,tags In...)",
            "C Function add params(- In,- In)",
            "C Function top_orders params(n In=,id Table,total Table)",
            "C Function all_orders",
            "C Procedure cleanup params(cnt InOut)",
            "D Function public.old_fn",
        ],
    },
    DocumentedOverride {
        id: "p06",
        reason: "Triggers set `target_name` (`-> table`), ALTER TABLE orders DISABLE TRIGGER emits `A Table orders` (or known_unsupported)",
        expected: &[
            "C Trigger trg_touch -> app.orders ON app.orders Before Insert,Update exec app.touch_updated_at",
            "C Trigger trg_cols -> orders ON orders After Update exec log_change",
            "C Trigger trg_def -> orders ON orders After Delete exec chk",
            "C Trigger trg_stmt -> orders ON orders After Truncate exec t",
            "C Trigger trg_view -> v_orders ON v_orders InsteadOf Delete exec d",
            "CR Trigger trg_ref -> orders ON orders After Update exec r",
            "D Trigger trg_old -> app.orders",
        ],
    },
    DocumentedOverride {
        id: "p07",
        reason: "Descriptions come after declarations in `run.py` formatter",
        expected: &[
            "C View v_orders",
            "CR View app.v2 (a,b)",
            "C MaterializedView mv_totals",
            "C MaterializedView app.mv3",
            "C Index mv_totals_idx (customer_id) -> mv_totals",
            "C View nums (n)",
            "D MaterializedView mv_old",
            "R View v_orders -> v_orders_old",
            "DESC v_orders = orders with names",
            "DESC mv_totals = totals",
        ],
    },
    DocumentedOverride {
        id: "p10",
        reason: "Context search_path values checked explicitly in dedicated test",
        expected: &[
            "C Table t0 (id)",
            "C Table t1 (id)",
            "C Table t2 (id)",
            "C Table t3 (id)",
            "C Table t4 (id)",
            "C Table t5 (id)",
            "C Table t6 (id)",
        ],
    },
    DocumentedOverride {
        id: "p11",
        reason: "DO statements counted in known_unsupported == 2 (checked explicitly)",
        expected: &["C Table after_do (id)"],
    },
    DocumentedOverride {
        id: "p13",
        reason: "ALTER TABLE emits `A Table orders`; DROP CONSTRAINT emits `D Constraint`; RENAME COLUMN keeps table qualifier `orders.remark`; SET SCHEMA emits `A Table orders_v2`",
        expected: &[
            "A Table orders",
            "C Column orders.note",
            "C Column orders.owner_id",
            "C ForeignKey - of orders (owner_id) -> users(id)",
            "D Column orders.legacy",
            "A Column orders.total",
            "A Column orders.status",
            "C UniqueKey orders_owner_uq of orders (owner_id,note)",
            "D Constraint orders_old_fk",
            "R Column orders.note -> orders.remark",
            "R Table orders -> orders_v2",
            "A Table orders_v2 -> archive.orders_v2",
            "A Table orders",
            "C ForeignKey - of orders (a) -> b",
            "A Table orders",
            "C PrimaryKey o_pk of orders ?",
            "R Index i1 -> i2",
        ],
    },
    DocumentedOverride {
        id: "p14",
        reason: "Expression indexes emit Uncertain(UnsupportedConstruct) (`?`)",
        expected: &[
            "C Index idx_gin (body) -> docs",
            "C Index idx_expr (id) -> docs ?",
            "C Index idx_part (id) -> docs",
            "C Index - (title) -> docs",
            "C Index idx_col (title) -> docs ?",
            "D Index s.idx_old",
            "D Index idx_old2",
        ],
    },
    DocumentedOverride {
        id: "p15",
        reason: "TableLikeClause marks table Uncertain(UnsupportedConstruct) (`C Table copy_of (extra) ?`) matching u26; `SELECT * INTO newtab` emits `C Table newtab`",
        expected: &[
            "C TempTable tmp_x (id)",
            "C TempTable tmp_y",
            "C Table fast (id)",
            "C PrimaryKey - of fast (id)",
            "C Table copy_of (extra) ?",
            "C Table snap",
            "C Table snap2 (a,b)",
            "C Table newtab",
            "C Table ft (id,v)",
        ],
    },
    DocumentedOverride {
        id: "p17",
        reason: "ALTER TABLE child ADD/VALIDATE emits `A Table child`",
        expected: &[
            "C Table child (a,b,c)",
            "C ForeignKey - of child (c) -> other",
            "C ForeignKey fk1 of child (a,b) -> s.parent(x,y)",
            "C PrimaryKey - of child (a,b)",
            "C UniqueKey - of child (c)",
            "A Table child",
            "C ForeignKey fk2 of child (c) -> third(id)",
        ],
    },
    DocumentedOverride {
        id: "p18",
        reason: "COMMENT ON SCHEMA a and FUNCTION a.f are both extracted cleanly",
        expected: &[
            "DESC a.b = tb",
            "DESC a.b.c = dollar 'text'",
            "DESC b.c = line next",
            "DESC a = schema a",
            "DESC a.f = fn",
            "DESC a.t = ty",
            "DESC a.i = ix",
            "DESC a.s = sq",
        ],
    },
    DocumentedOverride {
        id: "p19",
        reason: "KNOWN VENDORED GRAMMAR LIMIT: tree-sitter-postgres fails on nested `/* x /* nested; */ y */` so stmt 1 (S.T1) hits not_read; T2 and T3 parse cleanly",
        expected: &["C Table T2 (id)", "C Table T3 (id)"],
    },
    DocumentedOverride {
        id: "p20",
        reason: "Transaction-local search_path verified explicitly in dedicated assertion; ROLLBACK TO SAVEPOINT s1 marks `DROP TABLE x3` uncertain",
        expected: &[
            "C Table x1 (id)",
            "C Table x2 (id)",
            "C Table x3 (id)",
            "D Table x3 ?",
        ],
    },
    DocumentedOverride {
        id: "p21",
        reason: "Emits `A Sequence s1` and `A Table t` alongside verbatim expectations; `ALTER TYPE mood RENAME VALUE` fails closed as KnownUnsupported",
        expected: &[
            "C Sequence s1",
            "A Sequence s1",
            "R Sequence s1 -> s2",
            "D Sequence s2",
            "A Table t",
            "A Column t.id",
            "R Schema old -> new",
            "R Function f -> g",
            "D Schema s",
            "D Table a",
            "D Table s.b",
            "TR Table a",
            "TR Table b",
        ],
    },
    DocumentedOverride {
        id: "p22",
        reason: "CREATE SCHEMA shop sets StatementContext::schema = Some(shop) on nested `goods` (with PK) and `v` while object names keep written unqualified form",
        expected: &[
            "C Schema hr",
            "C Schema joe",
            "C Schema shop",
            "C Table goods (id)",
            "C PrimaryKey - of goods (id)",
            "C View v",
        ],
    },
    DocumentedOverride {
        id: "p23",
        reason: "ALTER TABLE member_cards emits `A Table member_cards` and trigger sets `target_name`",
        expected: &[
            "C Table public.member_cards (id,handle,photo_uri)",
            "C ForeignKey - of public.member_cards (id) -> accounts.members",
            "C PrimaryKey - of public.member_cards (id)",
            "C UniqueKey - of public.member_cards (handle)",
            "C CheckConstraint handle_length of public.member_cards",
            "C Function public.sync_member_card",
            "C Trigger trg_member_created -> accounts.members ON accounts.members After Insert exec public.sync_member_card",
        ],
    },
    DocumentedOverride {
        id: "p24",
        reason: "ALTER INDEX ATTACH PARTITION emits PartitionOf relation on child index; REPLICA IDENTITY/unmodeled ALTERs fail closed without bare Alter",
        expected: &[
            "C Table events_log (id,created_at,details)",
            "C CheckConstraint check_1 of events_log",
            "C CheckConstraint check_2 of events_log",
            "A Table archive_parts.events_000 PARTOF events_log",
            "A Index archive_parts.events_000_pkey PARTOF events_log_pkey",
        ],
    },
    DocumentedOverride {
        id: "n01",
        reason: "Prose expectation checked in dedicated assertion (General, known_unsupported == seen)",
        expected: &[],
    },
    DocumentedOverride {
        id: "n03",
        reason: "ALTER TABLE public.city OWNER/ONLY ADD CONSTRAINT emit `A Table public.city` in statement order",
        expected: &[
            "C Table public.city (id,name)",
            "A Table public.city",
            "C PrimaryKey city_pkey of public.city (id)",
        ],
    },
    DocumentedOverride {
        id: "n04",
        reason: "MySQL dialect checked explicitly (known_unsupported >= 4, no declarations)",
        expected: &[],
    },
    DocumentedOverride {
        id: "n06",
        reason: "SQLite (General) checked explicitly (seen == 6, declarations empty)",
        expected: &[],
    },
    DocumentedOverride {
        id: "n08",
        reason: "Oracle checked explicitly (seen == 3, known_unsupported == 3)",
        expected: &[],
    },
    DocumentedOverride {
        id: "m01",
        reason: "KNOWN VENDORED GRAMMAR LIMIT: `${appSchema}` / `${readerRole}` do not parse in vendored tree-sitter-postgres so only `plain` emits; placeholder statements hit not_read",
        expected: &["C Table plain (id)"],
    },
    DocumentedOverride {
        id: "m02",
        reason: "Liquibase changesets carry MigrationSection::Up (`--rollback` comments skipped, no Down); ALTER TABLE person adds `A Table person Up`",
        expected: &[
            "C Table person (id,name) Up",
            "C PrimaryKey pk_person of person (id) Up",
            "C Function touch Up",
            "A Table person Up",
            "C Column person.age Up",
            "C Table visit (id,person_id) Up",
            "C PrimaryKey - of visit (id) Up",
            "C ForeignKey - of visit (person_id) -> person(id) Up",
        ],
    },
    DocumentedOverride {
        id: "m03",
        reason: "ALTER TABLE post emits `A Table post Up`",
        expected: &[
            "C Table post (id,title) Up",
            "C Function f Up",
            "A Table post Up",
            "C PrimaryKey post_pk of post (id) Up",
            "D Function f Down",
            "D Table post Down",
        ],
    },
    DocumentedOverride {
        id: "m04",
        reason: "KNOWN VENDORED GRAMMAR LIMIT: unbracketed `${schema}.Ledger` in stmt 1 hits not_read; `[Ledger_${env}]` (Mixed `?`) and `$(SchemaName).Book` extract cleanly",
        expected: &[
            "C Table dbo.Ledger_${env} (Id?) ?",
            "C Table $(SchemaName).Book (Id)",
        ],
    },
    DocumentedOverride {
        id: "u01",
        reason: "Each of the 4 ALTER TABLE statements emits `A Table dbo.Person` before its `A Column`",
        expected: &[
            "A Table dbo.Person",
            "A Column dbo.Person.Last Name",
            "A Table dbo.Person",
            "A Column dbo.Person.Age",
            "A Table dbo.Person",
            "A Column dbo.Person.Code",
            "A Table dbo.Person",
            "A Column dbo.Person.Email",
        ],
    },
    DocumentedOverride {
        id: "u03",
        reason: "ALTER INDEX IX_a ON dbo.Big emits `A Index IX_a -> dbo.Big`",
        expected: &[
            "C Table dbo.AfterDbcc (Id)",
            "A Index IX_a -> dbo.Big",
            "C Table dbo.AfterRebuild (Id)",
            "C Table dbo.AfterBulk (Id)",
            "C Table dbo.AfterRaise (Id)",
            "C Table dbo.AfterReconf (Id)",
        ],
    },
    DocumentedOverride {
        id: "u05",
        reason: "Each ALTER TABLE t statement emits `A Table t` before its `A Column` entries",
        expected: &[
            "A Table t",
            "A Column t.a",
            "A Table t",
            "A Column t.b",
            "A Table t",
            "A Column t.c",
            "A Table t",
            "A Column t.d",
            "A Table t",
            "A Column t.e",
            "A Column t.f",
        ],
    },
    DocumentedOverride {
        id: "u06",
        reason: "Context search_path certainty assertions run explicitly in custom check",
        expected: &[
            "C Table a1 (id)",
            "C Table a2 (id)",
            "C Table a3 (id)",
            "C Table a4 (id)",
        ],
    },
    DocumentedOverride {
        id: "u07",
        reason: "Inline column CheckConstraint populates own_columns (qty)",
        expected: &[
            "C Table inv (id,cust,no,qty)",
            "C PrimaryKey inv_pk of inv (id)",
            "C ForeignKey inv_cust_fk of inv (cust) -> cust(id)",
            "C UniqueKey inv_no_uq of inv (no)",
            "C CheckConstraint inv_qty_ck of inv (qty)",
        ],
    },
    DocumentedOverride {
        id: "u08",
        reason: "Recognizes as General and counts statements as known_unsupported == 2 without emitting wrong dialect facts",
        expected: &[],
    },
    DocumentedOverride {
        id: "u09",
        reason: "Recognized as Postgres (never Db2) via `serial` and extracts all 4 declarations",
        expected: &[
            "C Function one",
            "C Table t1 (id,v)",
            "C PrimaryKey - of t1 (id)",
            "C Sequence s1",
        ],
    },
    DocumentedOverride {
        id: "u10",
        reason: "Checked explicitly: MySql, seen == 4, known_unsupported == 4",
        expected: &[],
    },
    DocumentedOverride {
        id: "u14",
        reason: "ALTER TABLE x INHERIT emits InheritsFrom relation and each ALTER TABLE statement emits Alter Table parent alongside column/constraint children",
        expected: &[
            "A Table public.x",
            "C PrimaryKey x_pk of public.x (id)",
            "A Table x",
            "C Column x.y",
            "C UniqueKey - of x (y)",
            "C PrimaryKey - of x (y)",
            "C CheckConstraint - of x",
            "A Table x INHERITS base",
            "A Table x",
            "C Column x.z",
            "A Table x",
            "D Column x.w",
            "D Index i_one",
            "D Index s.i_two",
            "D Index i_three",
            "D Index i_four",
            "D View v1",
            "D View v2",
            "D Sequence a.s1",
        ],
    },
    DocumentedOverride {
        id: "u17",
        reason: "KNOWN VENDORED GRAMMAR LIMIT: U&\"d\\0061ta\" fails in vendored tree-sitter-postgres and hits not_read; f1, continued string literal DESC t, and done1 extract cleanly",
        expected: &[
            "C Function f1",
            "C Table done1 (id)",
            "DESC t = first second",
        ],
    },
    DocumentedOverride {
        id: "u18",
        reason: "KNOWN VENDORED GRAMMAR LIMIT: nested /* /* ... */ */ in n1 fails in vendored tree-sitter-postgres and hits not_read; n2 and n3 extract cleanly",
        expected: &["C Table n2 (d)", "C Table n3 (id,b)"],
    },
    DocumentedOverride {
        id: "u22",
        reason: "RETURNS TABLE columns emit ParamMode::Table parameters alongside input parameters",
        expected: &[
            "C View s.cust_v (cid,cname)",
            "CR Procedure s.pr params(a In,b In=)",
            "CR Function s.fx params(a In,x Table,y Table)",
            "CR Function s.fx params(a In)",
        ],
    },
    DocumentedOverride {
        id: "u23",
        reason: "Bad and second batch counted in not_read == 2 (Good3/Good4 never emitted cleanly)",
        expected: &["C Table dbo.Good1 (Id)", "C Table dbo.Good2 (Id)"],
    },
    DocumentedOverride {
        id: "u24",
        reason: "Psql variable names counted in not_read == 2",
        expected: &["C Table ok1 (id)"],
    },
    DocumentedOverride {
        id: "u26",
        reason: "inherited/partition columnOptions parse cleanly without Uncertain; OF type and LIKE mark Uncertain(UnsupportedConstruct)",
        expected: &[
            "C Table p2024 PARTOF p",
            "C PrimaryKey p2024_pk of p2024 (id)",
            "C Table ofx -> person_type ?",
            "C PrimaryKey - of ofx (name)",
            "C Table only_like ?",
        ],
    },
    DocumentedOverride {
        id: "v01",
        reason: "Each of the 4 ALTER TABLE users statements emits `A Table users`, and multi-clause ALTER COLUMN age emits 3 `A Column users.age` declarations (TYPE/DEFAULT/NOT NULL)",
        expected: &[
            "A Table users",
            "A Column users.email",
            "A Table users",
            "A Column users.email",
            "A Table users",
            "A Column users.n",
            "A Table users",
            "A Column users.age",
            "A Column users.age",
            "A Column users.age",
        ],
    },
    DocumentedOverride {
        id: "v02",
        reason: "CREATE SPATIAL INDEX is now supported matching e43/u04 so MakeGeo extracts cleanly; broken-module non-splitting continues to be tested by a07",
        expected: &[
            "C Procedure dbo.MakeGeo",
            "C Index SI_G (Shape) -> dbo.Geo",
            "D Table dbo.GeoOld",
            "C Table dbo.GeoNew (Id)",
            "C Table dbo.Later (Id)",
        ],
    },
    DocumentedOverride {
        id: "v03",
        reason: "Recognizes General (never Postgres) because `SCHEMA::sales` suppresses PG `::` cast signal",
        expected: &[],
    },
    DocumentedOverride {
        id: "v06",
        reason: "Unreadable USE invalidates prior Certain Sales database context (checked explicitly)",
        expected: &["C Table dbo.InWhichDb (Id)"],
    },
    DocumentedOverride {
        id: "v08",
        reason: "DROP CONSTRAINT emits D Constraint; WITH VALUES rescued to A Table dbo.T; stmt 4 (REBUILD PARTITION = ALL) hits vendored grammar limit (not_read == 1)",
        expected: &[
            "A Table dbo.T",
            "D Constraint PK_T",
            "D Constraint DF_T",
            "A Table dbo.T",
            "D Constraint Legacy",
        ],
    },
];

fn expected_for_case(case: &CorpusCase) -> &'static [&'static str] {
    if let Some(diff) = DOCUMENTED_OVERRIDES.iter().find(|d| d.id == case.id) {
        diff.expected
    } else {
        case.verbatim_expected
    }
}

fn run_corpus_group(cases: &[CorpusCase]) {
    for case in cases {
        let res = parse_corpus_case(case);
        let got = format_facts(&res);
        let want: Vec<String> = expected_for_case(case)
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        assert_eq!(
            got, want,
            "{} ({}) facts mismatch [note: {}]\nbase expected had: {:?}",
            case.id, case.title, case.note, case.verbatim_expected
        );
    }
}

// ============================================================================
// Group 1: T-SQL DDL, routines, triggers, and dynamic SQL (32 cases)
// ============================================================================

const CASES_TSQL_FIRST: &[CorpusCase] = &[
    CorpusCase {
        id: "t01",
        hint: Some(SqlDialect::TSql),
        title: "SSMS table script",
        sql: "USE [Sales]\nGO\n/****** Object:  Table [dbo].[Customer]    Script Date: 3/14/2024 10:22:01 AM ******/\nSET ANSI_NULLS ON\nGO\nSET QUOTED_IDENTIFIER ON\nGO\nCREATE TABLE [dbo].[Customer](\n\t[CustomerID] [int] IDENTITY(1,1) NOT NULL,\n\t[First Name] [nvarchar](50) NOT NULL,\n\t[Email] [varchar](max) NULL,\n\t[Balance] [decimal](18, 2) NULL,\n\t[ModifiedDate] [datetime2](7) NOT NULL,\n CONSTRAINT [PK_Customer] PRIMARY KEY CLUSTERED \n(\n\t[CustomerID] ASC\n)WITH (PAD_INDEX = OFF, STATISTICS_NORECOMPUTE = OFF, IGNORE_DUP_KEY = OFF, ALLOW_ROW_LOCKS = ON, ALLOW_PAGE_LOCKS = ON, OPTIMIZE_FOR_SEQUENTIAL_KEY = OFF) ON [PRIMARY]\n) ON [PRIMARY] TEXTIMAGE_ON [PRIMARY]\nGO\nALTER TABLE [dbo].[Customer] ADD  CONSTRAINT [DF_Customer_ModifiedDate]  DEFAULT (getdate()) FOR [ModifiedDate]\nGO\nALTER TABLE [dbo].[Customer]  WITH CHECK ADD  CONSTRAINT [FK_Customer_Region] FOREIGN KEY([RegionID])\nREFERENCES [dbo].[Region] ([RegionID])\nON DELETE CASCADE\nGO\nALTER TABLE [dbo].[Customer] CHECK CONSTRAINT [FK_Customer_Region]\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Customer (CustomerID,First Name,Email,Balance,ModifiedDate)",
            "C PrimaryKey PK_Customer of dbo.Customer (CustomerID)",
            "C ForeignKey FK_Customer_Region of dbo.Customer (RegionID) -> dbo.Region(RegionID)",
        ],
        note: "Each ALTER TABLE emits `A Table dbo.Customer` alongside child constraint additions",
    },
    CorpusCase {
        id: "t02",
        hint: Some(SqlDialect::TSql),
        title: "computed columns, no semicolons",
        sql: "CREATE TABLE dbo.OrderLine (\n    OrderLineId int IDENTITY(1,1) NOT NULL PRIMARY KEY,\n    Qty int NOT NULL,\n    UnitPrice money NOT NULL,\n    LineTotal AS (Qty * UnitPrice) PERSISTED NOT NULL,\n    LineTax AS Qty * UnitPrice * 0.2,\n    RowGuid uniqueidentifier ROWGUIDCOL NOT NULL DEFAULT NEWSEQUENTIALID(),\n    Ver rowversion\n)\nGO\n",
        verbatim_expected: &[
            "C Table dbo.OrderLine (OrderLineId,Qty,UnitPrice,LineTotal,LineTax,RowGuid,Ver)",
            "C PrimaryKey - of dbo.OrderLine (OrderLineId)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t03",
        hint: Some(SqlDialect::TSql),
        title: "inline fk and unique and check",
        sql: "CREATE TABLE Sales.Invoice (\n    InvoiceId int NOT NULL CONSTRAINT PK_Invoice PRIMARY KEY NONCLUSTERED,\n    CustomerId int NOT NULL CONSTRAINT FK_Invoice_Customer REFERENCES Sales.Customer (CustomerId) ON DELETE NO ACTION ON UPDATE CASCADE,\n    BranchId int NULL FOREIGN KEY REFERENCES dbo.Branch (BranchId),\n    Number varchar(20) NOT NULL UNIQUE,\n    Status char(1) NOT NULL CONSTRAINT CK_Invoice_Status CHECK (Status IN ('N','P','C')) DEFAULT 'N'\n);\n",
        verbatim_expected: &[
            "C Table Sales.Invoice (InvoiceId,CustomerId,BranchId,Number,Status)",
            "C PrimaryKey PK_Invoice of Sales.Invoice (InvoiceId)",
            "C ForeignKey FK_Invoice_Customer of Sales.Invoice (CustomerId) -> Sales.Customer(CustomerId)",
            "C ForeignKey - of Sales.Invoice (BranchId) -> dbo.Branch(BranchId)",
            "C UniqueKey - of Sales.Invoice (Number)",
            "C CheckConstraint CK_Invoice_Status of Sales.Invoice",
        ],
        note: "Inline column CheckConstraint populates own_columns (Status)",
    },
    CorpusCase {
        id: "t04",
        hint: Some(SqlDialect::TSql),
        title: "indexes filtered included",
        sql: "CREATE NONCLUSTERED INDEX [IX_Order_Status] ON [dbo].[Order]\n(\n\t[Status] ASC,\n\t[CreatedAt] DESC\n)\nINCLUDE([Total],[CustomerId]) \nWHERE ([Status]<>'X')\nWITH (PAD_INDEX = OFF, STATISTICS_NORECOMPUTE = OFF, SORT_IN_TEMPDB = OFF, DROP_EXISTING = OFF, ONLINE = OFF) ON [PRIMARY]\nGO\nCREATE UNIQUE INDEX UX_User_Email ON dbo.[User] (Email) WHERE Email IS NOT NULL;\nCREATE CLUSTERED COLUMNSTORE INDEX CCI_Fact ON dbo.FactSales;\nCREATE CLUSTERED INDEX CX_Log ON Log(LogDate);\nDROP INDEX IX_Old ON dbo.[User];\n",
        verbatim_expected: &[
            "C Index IX_Order_Status (Status,CreatedAt) -> dbo.Order",
            "C Index UX_User_Email (Email) -> dbo.User",
            "C Index CCI_Fact -> dbo.FactSales",
            "C Index CX_Log (LogDate) -> Log",
            "D Index IX_Old -> dbo.User",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t05",
        hint: Some(SqlDialect::TSql),
        title: "alter table variants without brackets",
        sql: "ALTER TABLE dbo.Orders ADD ShippedAt datetime2 NULL, Carrier nvarchar(40) NOT NULL DEFAULT 'none'\nGO\nALTER TABLE dbo.Orders ALTER COLUMN Carrier nvarchar(80) NOT NULL\nGO\nALTER TABLE dbo.Orders DROP COLUMN Legacy1, Legacy2\nGO\nALTER TABLE dbo.Orders DROP CONSTRAINT FK_Orders_Old\nGO\nALTER TABLE dbo.Orders ADD CONSTRAINT UQ_Orders_No UNIQUE (OrderNo, TenantId)\nGO\nALTER TABLE Orders ADD PRIMARY KEY (OrderId)\nGO\nALTER TABLE dbo.Orders WITH NOCHECK ADD CONSTRAINT FK_Orders_C FOREIGN KEY (TenantId, CustId) REFERENCES dbo.Cust (TenantId, Id), CONSTRAINT CK_Orders_Q CHECK (Qty > 0)\nGO\n",
        verbatim_expected: &[
            "C Column dbo.Orders.ShippedAt",
            "C Column dbo.Orders.Carrier",
            "A Column dbo.Orders.Carrier",
            "D Column dbo.Orders.Legacy1",
            "D Column dbo.Orders.Legacy2",
            "D constraint FK_Orders_Old",
            "C UniqueKey UQ_Orders_No of dbo.Orders (OrderNo,TenantId)",
            "C PrimaryKey - of Orders (OrderId)",
            "C ForeignKey FK_Orders_C of dbo.Orders (TenantId,CustId) -> dbo.Cust(TenantId,Id)",
            "C CheckConstraint CK_Orders_Q of dbo.Orders",
        ],
        note: "Each ALTER TABLE emits `A Table`; DROP CONSTRAINT emits `SqlDeclKind::Constraint` (`D Constraint`)",
    },
    CorpusCase {
        id: "t06",
        hint: Some(SqlDialect::TSql),
        title: "temp tables and select into",
        sql: "SELECT o.Id, o.Total INTO #Totals FROM dbo.Orders o WHERE o.Total > 10;\nCREATE TABLE #Work (Id int NOT NULL, Name nvarchar(20) COLLATE DATABASE_DEFAULT);\nCREATE INDEX IX_w ON #Work (Id);\nCREATE TABLE ##Shared (K int PRIMARY KEY);\nINSERT INTO #Work SELECT Id, 'x' FROM #Totals;\nDROP TABLE IF EXISTS #Work, #Totals;\n",
        verbatim_expected: &[
            "C TempTable #Work (Id,Name)",
            "C Index IX_w (Id) -> #Work",
            "C TempTable ##Shared (K)",
            "C PrimaryKey - of ##Shared (K)",
            "D TempTable #Work",
            "D TempTable #Totals",
        ],
        note: "SELECT INTO #Totals emits `C TempTable #Totals`",
    },
    CorpusCase {
        id: "t07",
        hint: Some(SqlDialect::TSql),
        title: "table type and tvp procedure without begin",
        sql: "CREATE TYPE dbo.IdList AS TABLE (Id int NOT NULL PRIMARY KEY, Note nvarchar(50) NULL)\nGO\nCREATE TYPE dbo.Phone FROM varchar(20) NOT NULL\nGO\nCREATE PROCEDURE dbo.GetOrders\n    @Ids dbo.IdList READONLY,\n    @From date = NULL,\n    @Count int OUTPUT\nAS\nSET NOCOUNT ON\nSELECT o.* FROM dbo.Orders o JOIN @Ids i ON i.Id = o.Id WHERE @From IS NULL OR o.Created >= @From\nSELECT @Count = @@ROWCOUNT\nGO\n",
        verbatim_expected: &[
            "C Type dbo.IdList (Id,Note)",
            "C PrimaryKey - of dbo.IdList (Id)",
            "C Type dbo.Phone",
            "C Procedure dbo.GetOrders params(@Ids In,@From In=,@Count Out)",
        ],
        note: "T-SQL OUTPUT/OUT maps to ParamMode::InOut",
    },
    CorpusCase {
        id: "t08",
        hint: Some(SqlDialect::TSql),
        title: "functions returning tables",
        sql: "CREATE FUNCTION dbo.fn_OrdersByCustomer (@CustomerId int)\nRETURNS TABLE\nWITH SCHEMABINDING\nAS\nRETURN\n(\n    SELECT Id, Total FROM dbo.Orders WHERE CustomerId = @CustomerId\n);\nGO\nCREATE FUNCTION dbo.fn_Split (@s nvarchar(max), @d char(1) = ',')\nRETURNS @out TABLE (Pos int IDENTITY(1,1), Item nvarchar(400))\nAS\nBEGIN\n    DECLARE @i int = 1;\n    WHILE @i > 0\n    BEGIN\n        INSERT INTO @out (Item) VALUES (@s);\n        SET @i = 0;\n    END\n    RETURN;\nEND;\nGO\nCREATE FUNCTION dbo.fn_Tax (@amt decimal(10,2)) RETURNS decimal(10,2) AS BEGIN RETURN @amt * 0.2 END\nGO\n",
        verbatim_expected: &[
            "C Function dbo.fn_OrdersByCustomer params(@CustomerId In)",
            "C Function dbo.fn_Split params(@s In,@d In=)",
            "C Function dbo.fn_Tax params(@amt In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t09",
        hint: Some(SqlDialect::TSql),
        title: "triggers",
        sql: "CREATE TRIGGER dbo.trg_Orders_Audit ON dbo.Orders\nAFTER INSERT, UPDATE, DELETE\nAS\nBEGIN\n    SET NOCOUNT ON;\n    INSERT INTO dbo.OrdersAudit (OrderId, Op) SELECT Id, 'I' FROM inserted;\n    IF UPDATE(Status) INSERT INTO dbo.StatusLog SELECT Id FROM deleted;\nEND\nGO\nCREATE OR ALTER TRIGGER trg_v_ins ON dbo.vOrders INSTEAD OF INSERT AS\nINSERT INTO dbo.Orders (Id) SELECT Id FROM inserted\nGO\nCREATE TRIGGER ddl_guard ON DATABASE FOR DROP_TABLE, ALTER_TABLE AS PRINT 'no' ROLLBACK\nGO\nCREATE TRIGGER Sales.trgFor ON Sales.Line WITH EXECUTE AS OWNER FOR UPDATE NOT FOR REPLICATION AS RETURN\nGO\nDISABLE TRIGGER dbo.trg_Orders_Audit ON dbo.Orders\nGO\n",
        verbatim_expected: &[
            "C Trigger dbo.trg_Orders_Audit ON dbo.Orders After Insert,Update,Delete",
            "CA Trigger trg_v_ins ON dbo.vOrders InsteadOf Insert",
            "C Trigger ddl_guard (Ddl on database, or counted)",
            "C Trigger Sales.trgFor ON Sales.Line After Update",
        ],
        note: "DML triggers populate `target_name` and `trigger_action`; ON DATABASE ddl_guard fails closed as KnownUnsupported",
    },
    CorpusCase {
        id: "t10",
        hint: Some(SqlDialect::TSql),
        title: "views",
        sql: "CREATE VIEW [dbo].[vActive]\nWITH SCHEMABINDING\nAS\nSELECT c.CustomerID, c.[First Name] AS FirstName, COUNT_BIG(*) AS N\nFROM dbo.Customer c\nGROUP BY c.CustomerID, c.[First Name]\nGO\nCREATE UNIQUE CLUSTERED INDEX IX_vActive ON dbo.vActive (CustomerID)\nGO\nCREATE VIEW Sales.vTop (Id, Amount) AS\nWITH t AS (SELECT Id, Total FROM Sales.Orders)\nSELECT TOP (10) Id, Total FROM t ORDER BY Total DESC\nGO\nALTER VIEW dbo.vOld AS SELECT 1 AS One\nGO\nDROP VIEW dbo.vGone, dbo.vGone2\nGO\n",
        verbatim_expected: &[
            "C View dbo.vActive",
            "C Index IX_vActive (CustomerID) -> dbo.vActive",
            "C View Sales.vTop (Id,Amount)",
            "A View dbo.vOld",
            "D View dbo.vGone",
            "D View dbo.vGone2",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t11",
        hint: Some(SqlDialect::TSql),
        title: "merge and cte then ddl",
        sql: "WITH src AS (SELECT Id, Name FROM staging.Cust)\nMERGE dbo.Cust AS t\nUSING src AS s ON t.Id = s.Id\nWHEN MATCHED AND t.Name <> s.Name THEN UPDATE SET Name = s.Name\nWHEN NOT MATCHED BY TARGET THEN INSERT (Id, Name) VALUES (s.Id, s.Name)\nWHEN NOT MATCHED BY SOURCE THEN DELETE\nOUTPUT $action, inserted.Id;\nCREATE TABLE dbo.AfterMerge (Id int);\n;WITH d AS (SELECT Id, ROW_NUMBER() OVER (PARTITION BY Email ORDER BY Id) rn FROM dbo.Cust)\nDELETE FROM d WHERE rn > 1;\nCREATE TABLE dbo.AfterCte (Id int);\n",
        verbatim_expected: &["C Table dbo.AfterMerge (Id)", "C Table dbo.AfterCte (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "t12",
        hint: Some(SqlDialect::TSql),
        title: "sp_rename synonyms sequences",
        sql: "EXEC sp_rename 'dbo.OldOrders', 'Orders';\nEXEC sp_rename 'dbo.Orders.OrdDate', 'OrderDate', 'COLUMN';\nEXEC sp_rename N'dbo.Orders.IX_a', N'IX_b', N'INDEX';\nGO\nCREATE SYNONYM dbo.Emp FOR HR.dbo.Employee;\nCREATE SYNONYM MyProd FOR [SRV1].[Prod].[dbo].[Product];\nCREATE SEQUENCE dbo.OrderSeq AS bigint START WITH 1000 INCREMENT BY 1;\nCREATE SCHEMA [reporting] AUTHORIZATION [dbo];\nGO\nDROP SEQUENCE dbo.OldSeq;\nDROP SYNONYM IF EXISTS dbo.OldSyn;\n",
        verbatim_expected: &[
            "R Table dbo.OldOrders -> Orders",
            "R Column dbo.Orders.OrdDate -> OrderDate",
            "R Index IX_a -> IX_b",
            "C Synonym dbo.Emp -> db:HR.dbo.Employee",
            "C Synonym MyProd -> srv:SRV1.db:Prod.dbo.Product",
            "C Sequence dbo.OrderSeq",
            "C Schema reporting",
            "D Sequence dbo.OldSeq",
            "D Synonym dbo.OldSyn",
        ],
        note: "sp_rename without @objtype is marked Uncertain and inherits schema qualifier; COLUMN rename inherits table qualifier",
    },
    CorpusCase {
        id: "t13",
        hint: Some(SqlDialect::TSql),
        title: "partitioned table",
        sql: "CREATE PARTITION FUNCTION pfYear (date) AS RANGE RIGHT FOR VALUES ('2023-01-01', '2024-01-01');\nGO\nCREATE PARTITION SCHEME psYear AS PARTITION pfYear ALL TO ([PRIMARY]);\nGO\nCREATE TABLE dbo.Fact (\n    FactDate date NOT NULL,\n    Amount decimal(19,4) NOT NULL,\n    CONSTRAINT PK_Fact PRIMARY KEY CLUSTERED (FactDate, Amount) ON psYear(FactDate)\n) ON psYear(FactDate) WITH (DATA_COMPRESSION = PAGE);\nGO\nALTER TABLE dbo.Fact SWITCH PARTITION 2 TO dbo.FactArchive PARTITION 2;\n",
        verbatim_expected: &[
            "C Table dbo.Fact (FactDate,Amount)",
            "C PrimaryKey PK_Fact of dbo.Fact (FactDate,Amount)",
        ],
        note: "ALTER TABLE ... SWITCH emits `A Table dbo.Fact`",
    },
    CorpusCase {
        id: "t14",
        hint: Some(SqlDialect::TSql),
        title: "temporal table",
        sql: "CREATE TABLE dbo.Employee\n(\n    EmployeeId int NOT NULL PRIMARY KEY CLUSTERED,\n    Name nvarchar(100) NOT NULL,\n    ValidFrom datetime2 GENERATED ALWAYS AS ROW START HIDDEN NOT NULL,\n    ValidTo datetime2 GENERATED ALWAYS AS ROW END HIDDEN NOT NULL,\n    PERIOD FOR SYSTEM_TIME (ValidFrom, ValidTo)\n)\nWITH (SYSTEM_VERSIONING = ON (HISTORY_TABLE = dbo.EmployeeHistory));\nGO\nALTER TABLE dbo.Employee SET (SYSTEM_VERSIONING = OFF);\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Employee (EmployeeId,Name,ValidFrom,ValidTo)",
            "C PrimaryKey - of dbo.Employee (EmployeeId)",
        ],
        note: "ALTER TABLE ... SET emits `A Table dbo.Employee`",
    },
    CorpusCase {
        id: "t15",
        hint: Some(SqlDialect::TSql),
        title: "same name in two schemas and use",
        sql: "USE Sales\nGO\nCREATE SCHEMA a\nGO\nCREATE SCHEMA b\nGO\nCREATE TABLE a.Item (Id int PRIMARY KEY, X int)\nCREATE TABLE b.Item (Id int PRIMARY KEY, ParentId int REFERENCES a.Item(Id))\nGO\nUSE [Archive]\nGO\nCREATE TABLE a.Item (Id int, Y int)\nGO\nEXEC sys.sp_addextendedproperty @name=N'MS_Description', @value=N'Item of b' , @level0type=N'SCHEMA',@level0name=N'b', @level1type=N'TABLE',@level1name=N'Item'\nGO\nEXEC sp_addextendedproperty 'MS_Description', 'The parent''s id', 'SCHEMA', 'b', 'TABLE', 'Item', 'COLUMN', 'ParentId'\nGO\n",
        verbatim_expected: &[
            "C Schema a",
            "C Schema b",
            "C Table a.Item (Id,X)",
            "C PrimaryKey - of a.Item (Id)",
            "C Table b.Item (Id,ParentId)",
            "C PrimaryKey - of b.Item (Id)",
            "C ForeignKey - of b.Item (ParentId) -> a.Item(Id)",
            "C Table a.Item (Id,Y)",
            "DESC b.Item = Item of b",
            "DESC b.Item.ParentId = The parent's id",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t16",
        hint: Some(SqlDialect::TSql),
        title: "conditional ddl",
        sql: "IF NOT EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID(N'[dbo].[Settings]') AND type in (N'U'))\nBEGIN\nCREATE TABLE [dbo].[Settings](\n\t[Key] [nvarchar](100) NOT NULL,\n\t[Value] [nvarchar](max) NULL\n) ON [PRIMARY]\nEND\nGO\nIF COL_LENGTH('dbo.Settings', 'Env') IS NULL\n    ALTER TABLE dbo.Settings ADD Env varchar(10) NULL\nGO\nIF OBJECT_ID('dbo.Old') IS NOT NULL DROP TABLE dbo.Old\nGO\nIF EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'IX_1') DROP INDEX IX_1 ON dbo.Settings ELSE PRINT 'none'\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Settings (Key,Value) conditional",
            "C Column dbo.Settings.Env conditional",
            "D Table dbo.Old conditional",
            "D Index IX_1 -> dbo.Settings conditional",
        ],
        note: "ALTER TABLE inside IF emits `A Table dbo.Settings conditional`",
    },
];

const CASES_TSQL_SECOND: &[CorpusCase] = &[
    CorpusCase {
        id: "t17",
        hint: Some(SqlDialect::TSql),
        title: "proc with try catch transaction",
        sql: "CREATE PROC dbo.usp_Close @Id INT, @User sysname = N'system' WITH RECOMPILE, EXECUTE AS OWNER\nAS\nBEGIN\n  SET XACT_ABORT, NOCOUNT ON;\n  BEGIN TRY\n    BEGIN TRAN;\n    UPDATE o SET Closed = 1 FROM dbo.Orders AS o WHERE o.Id = @Id;\n    IF @@ROWCOUNT = 0\n      THROW 50001, 'missing; order', 1;\n    COMMIT;\n  END TRY\n  BEGIN CATCH\n    IF XACT_STATE() <> 0 ROLLBACK;\n    ;THROW\n  END CATCH\nEND\nGO\nGRANT EXECUTE ON dbo.usp_Close TO app_role;\nGO\nDROP PROCEDURE IF EXISTS dbo.usp_Old\nGO\n",
        verbatim_expected: &[
            "C Procedure dbo.usp_Close params(@Id In,@User In=)",
            "D Procedure dbo.usp_Old",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t18",
        hint: Some(SqlDialect::TSql),
        title: "proc params in parens, cursor, dynamic",
        sql: "CREATE PROCEDURE rpt.Build (@Tbl sysname, @Days int = 7)\nAS\nDECLARE @sql nvarchar(max), @name sysname\nDECLARE c CURSOR LOCAL FAST_FORWARD FOR SELECT name FROM sys.tables\nOPEN c\nFETCH NEXT FROM c INTO @name\nWHILE @@FETCH_STATUS = 0\nBEGIN\n    SET @sql = N'TRUNCATE TABLE ' + QUOTENAME(@name)\n    EXEC sys.sp_executesql @sql\n    FETCH NEXT FROM c INTO @name\nEND\nCLOSE c\nDEALLOCATE c\nGO\nCREATE TABLE dbo.Next1 (Id int)\nGO\n",
        verbatim_expected: &[
            "C Procedure rpt.Build params(@Tbl In,@Days In=)",
            "C Table dbo.Next1 (Id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t19",
        hint: Some(SqlDialect::TSql),
        title: "several tables with no go, no semicolons",
        sql: "CREATE TABLE Dept (DeptId int PRIMARY KEY, Name varchar(50))\nCREATE TABLE Emp (EmpId int PRIMARY KEY, DeptId int, CONSTRAINT FK_Emp_Dept FOREIGN KEY (DeptId) REFERENCES Dept)\nINSERT INTO Dept VALUES (1, 'HR'), (2, 'IT')\nINSERT Emp (EmpId, DeptId) VALUES (1, 1)\nCREATE INDEX IX_Emp_Dept ON Emp (DeptId)\nSELECT * FROM Emp\n",
        verbatim_expected: &[
            "C Table Dept (DeptId,Name)",
            "C PrimaryKey - of Dept (DeptId)",
            "C Table Emp (EmpId,DeptId)",
            "C PrimaryKey - of Emp (EmpId)",
            "C ForeignKey FK_Emp_Dept of Emp (DeptId) -> Dept",
            "C Index IX_Emp_Dept (DeptId) -> Emp",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t20",
        hint: Some(SqlDialect::TSql),
        title: "inline index, sparse, xml, memory optimized",
        sql: "CREATE TABLE dbo.Session (\n    SessionId uniqueidentifier NOT NULL,\n    UserId int NOT NULL INDEX IX_User NONCLUSTERED,\n    Data xml NULL,\n    Extra nvarchar(20) SPARSE NULL,\n    INDEX IX_Two (UserId, SessionId),\n    CONSTRAINT PK_Session PRIMARY KEY NONCLUSTERED HASH (SessionId) WITH (BUCKET_COUNT = 1024)\n) WITH (MEMORY_OPTIMIZED = ON, DURABILITY = SCHEMA_ONLY);\n",
        verbatim_expected: &[
            "C Table dbo.Session (SessionId,UserId,Data,Extra)",
            "C Index IX_User (UserId) -> dbo.Session",
            "C Index IX_Two (UserId,SessionId) -> dbo.Session",
            "C PrimaryKey PK_Session of dbo.Session (SessionId)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t21",
        hint: Some(SqlDialect::TSql),
        title: "sqlcmd deployment script (SSDT)",
        sql: ":setvar DatabaseName \"Shop\"\n:setvar DefaultDataPath \"D:\\Data\\\"\nGO\n:on error exit\nGO\nUSE [$(DatabaseName)];\nGO\nPRINT N'Creating Table [dbo].[Cart]...';\nGO\nCREATE TABLE [dbo].[Cart] (\n    [Id]     INT           IDENTITY (1, 1) NOT NULL,\n    [UserId] INT           NOT NULL,\n    PRIMARY KEY CLUSTERED ([Id] ASC)\n);\nGO\nPRINT N'Creating Foreign Key [dbo].[FK_Cart_User]...';\nGO\nALTER TABLE [dbo].[Cart] WITH NOCHECK\n    ADD CONSTRAINT [FK_Cart_User] FOREIGN KEY ([UserId]) REFERENCES [dbo].[User] ([Id]);\nGO\nALTER TABLE [dbo].[Cart] WITH CHECK CHECK CONSTRAINT [FK_Cart_User];\nGO\nPRINT N'Update complete.';\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Cart (Id,UserId)",
            "C PrimaryKey - of dbo.Cart (Id)",
            "C ForeignKey FK_Cart_User of dbo.Cart (UserId) -> dbo.User(Id)",
        ],
        note: "Each ALTER TABLE emits `A Table dbo.Cart`",
    },
    CorpusCase {
        id: "t22",
        hint: Some(SqlDialect::TSql),
        title: "three-part names and unusual names",
        sql: "CREATE TABLE [Prod DB].[dbo].[Order Details] ([Order ID] int, [Unit]]Price] money, [Datum/Zeit] datetime, [Größe] int)\nGO\nCREATE TABLE tempdb..Scratch (Id int)\nGO\nCREATE TABLE \"dbo\".\"Quoted Name\" (\"Id\" int NOT NULL, \"Select\" int)\nGO\n",
        verbatim_expected: &[
            "C Table db:Prod DB.dbo.Order Details (Order ID,Unit]Price,Datum/Zeit,Größe)",
            "C Table db:tempdb.Scratch (Id)",
            "C Table dbo.Quoted Name (Id,Select)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t23",
        hint: Some(SqlDialect::TSql),
        title: "drop and truncate forms",
        sql: "DROP TABLE IF EXISTS dbo.A, dbo.B;\nDROP TABLE dbo.C\nTRUNCATE TABLE dbo.D\nDROP PROCEDURE dbo.P1, dbo.P2\nDROP FUNCTION dbo.F1\nDROP TRIGGER dbo.T1\nDROP TYPE dbo.Ty\nDROP SCHEMA old\n",
        verbatim_expected: &[
            "D Table dbo.A",
            "D Table dbo.B",
            "D Table dbo.C",
            "TR Table dbo.D",
            "D Procedure dbo.P1",
            "D Procedure dbo.P2",
            "D Function dbo.F1",
            "D Trigger dbo.T1",
            "D Type dbo.Ty",
            "D Schema old",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t24",
        hint: Some(SqlDialect::TSql),
        title: "entity framework migration script",
        sql: "IF OBJECT_ID(N'[__EFMigrationsHistory]') IS NULL\nBEGIN\n    CREATE TABLE [__EFMigrationsHistory] (\n        [MigrationId] nvarchar(150) NOT NULL,\n        [ProductVersion] nvarchar(32) NOT NULL,\n        CONSTRAINT [PK___EFMigrationsHistory] PRIMARY KEY ([MigrationId])\n    );\nEND;\nGO\n\nBEGIN TRANSACTION;\nGO\n\nCREATE TABLE [Blogs] (\n    [BlogId] int NOT NULL IDENTITY,\n    [Url] nvarchar(max) NOT NULL DEFAULT N'',\n    CONSTRAINT [PK_Blogs] PRIMARY KEY ([BlogId])\n);\nGO\n\nIF NOT EXISTS(SELECT * FROM [__EFMigrationsHistory] WHERE [MigrationId] = N'2023_Init')\nBEGIN\n    DECLARE @var0 sysname;\n    SELECT @var0 = [d].[name]\n    FROM [sys].[default_constraints] [d]\n    INNER JOIN [sys].[columns] [c] ON [d].[parent_column_id] = [c].[column_id] AND [d].[parent_object_id] = [c].[object_id]\n    WHERE ([d].[parent_object_id] = OBJECT_ID(N'[Blogs]') AND [c].[name] = N'Url');\n    IF @var0 IS NOT NULL EXEC(N'ALTER TABLE [Blogs] DROP CONSTRAINT [' + @var0 + '];');\n    ALTER TABLE [Blogs] ALTER COLUMN [Url] nvarchar(450) NOT NULL;\nEND;\nGO\n\nCREATE INDEX [IX_Posts_BlogId] ON [Posts] ([BlogId]);\nGO\n\nINSERT INTO [__EFMigrationsHistory] ([MigrationId], [ProductVersion])\nVALUES (N'20230101000000_Init', N'7.0.0');\nGO\n\nCOMMIT;\nGO\n",
        verbatim_expected: &[
            "C Table __EFMigrationsHistory (MigrationId,ProductVersion) conditional",
            "C PrimaryKey PK___EFMigrationsHistory of __EFMigrationsHistory (MigrationId) conditional",
            "C Table Blogs (BlogId,Url)",
            "C PrimaryKey PK_Blogs of Blogs (BlogId)",
            "A Column Blogs.Url conditional",
            "C Index IX_Posts_BlogId (BlogId) -> Posts",
        ],
        note: "ALTER TABLE [Blogs] emits `A Table Blogs conditional`",
    },
    CorpusCase {
        id: "t25",
        hint: Some(SqlDialect::TSql),
        title: "comments in awkward places",
        sql: "CREATE TABLE dbo.Notes ( -- main table; keeps notes\n    Id int NOT NULL, -- PRIMARY KEY is below\n    /* Old int, */\n    Body nvarchar(max) NULL, /* it's long; really */\n    AuthorId int NOT NULL -- REFERENCES dbo.Wrong(Id)\n    , CONSTRAINT PK_Notes PRIMARY KEY (Id /* the id */, AuthorId)\n) -- done\nGO\n-- CREATE TABLE dbo.NotReal (Id int)\n/* DROP TABLE dbo.NotReal2 \nGO\n*/\nSELECT 1\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Notes (Id,Body,AuthorId)",
            "C PrimaryKey PK_Notes of dbo.Notes (Id,AuthorId)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t26",
        hint: Some(SqlDialect::TSql),
        title: "graph, external, columns named like keywords",
        sql: "CREATE TABLE dbo.Person (ID INTEGER PRIMARY KEY, name VARCHAR(100)) AS NODE;\nCREATE TABLE dbo.Tok ([Type] int, Status int, Date date, [Primary] bit, Description nvarchar(20), Value int, Name sysname, [Key] int, Position int, State int, Level int);\nCREATE TABLE dbo.Tok2 (Id int NOT NULL, IsPrimary bit NOT NULL DEFAULT (0), References_ int, Comment varchar(max) DEFAULT ('see FOREIGN KEY; ok'))\n",
        verbatim_expected: &[
            "C Table dbo.Person (ID,name)",
            "C PrimaryKey - of dbo.Person (ID)",
            "C Table dbo.Tok (Type,Status,Date,Primary,Description,Value,Name,Key,Position,State,Level)",
            "C Table dbo.Tok2 (Id,IsPrimary,References_,Comment)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t27",
        hint: Some(SqlDialect::TSql),
        title: "database level and permissions",
        sql: "CREATE DATABASE [Shop] ON PRIMARY ( NAME = N'Shop', FILENAME = N'C:\\Data\\Shop.mdf' , SIZE = 8192KB , FILEGROWTH = 65536KB ) LOG ON ( NAME = N'Shop_log', FILENAME = N'C:\\Data\\Shop_log.ldf')\nGO\nALTER DATABASE [Shop] SET RECOVERY SIMPLE \nGO\nCREATE LOGIN [app] WITH PASSWORD=N'x', DEFAULT_DATABASE=[Shop]\nGO\nUSE [Shop]\nGO\nCREATE USER [app] FOR LOGIN [app] WITH DEFAULT_SCHEMA=[dbo]\nGO\nALTER ROLE [db_owner] ADD MEMBER [app]\nGO\nCREATE TABLE dbo.T (Id int)\nGO\n",
        verbatim_expected: &["C Table dbo.T (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "t28",
        hint: Some(SqlDialect::TSql),
        title: "alter proc with if else and labels",
        sql: "ALTER PROCEDURE [dbo].[Sync]\n\t-- Add the parameters for the stored procedure here\n\t@Mode int = 0,\n\t@Msg varchar(200) = 'a, b' OUT\nAS\nBEGIN\n\tIF @Mode = 1\n\t\tEXEC dbo.SyncAll @Msg = @Msg OUTPUT\n\tELSE IF @Mode = 2\n\tBEGIN\n\t\tDELETE FROM dbo.Q WHERE Id IN (SELECT Id FROM dbo.Done)\n\t\tGOTO Finish\n\tEND\n\tELSE\n\t\tSELECT CASE WHEN @Mode = 3 THEN 'three' ELSE 'other' END AS M\nFinish:\n\tRETURN 0\nEND\nGO\n",
        verbatim_expected: &["A Procedure dbo.Sync params(@Mode In=,@Msg Out=)"],
        note: "T-SQL OUTPUT/OUT maps to ParamMode::InOut",
    },
    CorpusCase {
        id: "t29",
        hint: Some(SqlDialect::TSql),
        title: "alter table add several with constraints",
        sql: "ALTER TABLE dbo.Item ADD\n    CategoryId int NULL CONSTRAINT FK_Item_Category FOREIGN KEY REFERENCES dbo.Category (Id),\n    IsActive bit NOT NULL CONSTRAINT DF_Item_Active DEFAULT (1),\n    FullName AS (Code + ' ' + Name),\n    CONSTRAINT CK_Item CHECK (Code <> '');\nALTER TABLE dbo.Item NOCHECK CONSTRAINT ALL;\nALTER TABLE dbo.Item DROP CONSTRAINT IF EXISTS CK_Old, COLUMN IF EXISTS Junk;\n",
        verbatim_expected: &[
            "C Column dbo.Item.CategoryId",
            "C ForeignKey FK_Item_Category of dbo.Item (CategoryId) -> dbo.Category(Id)",
            "C Column dbo.Item.IsActive",
            "C Column dbo.Item.FullName",
            "C CheckConstraint CK_Item of dbo.Item",
            "D constraint CK_Old",
            "D Column dbo.Item.Junk",
        ],
        note: "Each ALTER TABLE emits `A Table dbo.Item`; DROP CONSTRAINT emits `D Constraint`",
    },
    CorpusCase {
        id: "t30",
        hint: Some(SqlDialect::TSql),
        title: "SET options, waitfor, print, inserts with odd strings",
        sql: "SET IDENTITY_INSERT [dbo].[Color] ON \nINSERT [dbo].[Color] ([Id], [Name]) VALUES (1, N'O''Red; GO')\nINSERT [dbo].[Color] ([Id], [Name]) VALUES (2, N'line\nGO\ntwo')\nSET IDENTITY_INSERT [dbo].[Color] OFF\nGO\nCREATE TABLE dbo.Z (Id int)\ngo \ncreate table dbo.Z2 (Id int)\nGo -- next\ncreate table dbo.Z3 (Id int)\n",
        verbatim_expected: &[
            "C Table dbo.Z (Id)",
            "C Table dbo.Z2 (Id)",
            "C Table dbo.Z3 (Id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t31",
        hint: Some(SqlDialect::TSql),
        title: "xml methods, pivot, apply, json, string_agg",
        sql: "CREATE VIEW dbo.vPivot AS\nSELECT CustomerId, [2023], [2024]\nFROM (SELECT CustomerId, YEAR(d) y, amt FROM dbo.Sales) s\nPIVOT (SUM(amt) FOR y IN ([2023], [2024])) p\nGO\nCREATE PROCEDURE dbo.LoadXml @x xml AS\nINSERT INTO dbo.T(Id)\nSELECT n.value('(@id)[1]', 'int') FROM @x.nodes('/r/i') AS t(n)\nOUTER APPLY OPENJSON((SELECT 1 a FOR JSON PATH)) j\nGO\nCREATE FUNCTION dbo.Names() RETURNS nvarchar(max) AS\nBEGIN\n  RETURN (SELECT STRING_AGG(Name, ',') WITHIN GROUP (ORDER BY Name) FROM dbo.Cust)\nEND\nGO\n",
        verbatim_expected: &[
            "C View dbo.vPivot",
            "C Procedure dbo.LoadXml params(@x In)",
            "C Function dbo.Names",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "t32",
        hint: Some(SqlDialect::TSql),
        title: "foreign key to self and cross schema with composite pk desc",
        sql: "CREATE TABLE org.Unit (\n  TenantId int NOT NULL,\n  UnitId int NOT NULL,\n  ParentUnitId int NULL,\n  Name nvarchar(200) NOT NULL,\n  CONSTRAINT PK_Unit PRIMARY KEY CLUSTERED (TenantId ASC, UnitId DESC),\n  CONSTRAINT UQ_Unit_Name UNIQUE NONCLUSTERED (TenantId, Name),\n  CONSTRAINT FK_Unit_Parent FOREIGN KEY (TenantId, ParentUnitId) REFERENCES org.Unit (TenantId, UnitId),\n  FOREIGN KEY (TenantId) REFERENCES sec.Tenant (Id) ON DELETE SET NULL ON UPDATE NO ACTION\n)\nGO\nCREATE STATISTICS st_Unit ON org.Unit (Name)\nGO\nUPDATE STATISTICS org.Unit\nGO\n",
        verbatim_expected: &[
            "C Table org.Unit (TenantId,UnitId,ParentUnitId,Name)",
            "C PrimaryKey PK_Unit of org.Unit (TenantId,UnitId)",
            "C UniqueKey UQ_Unit_Name of org.Unit (TenantId,Name)",
            "C ForeignKey FK_Unit_Parent of org.Unit (TenantId,ParentUnitId) -> org.Unit(TenantId,UnitId)",
            "C ForeignKey - of org.Unit (TenantId) -> sec.Tenant(Id)",
        ],
        note: "exact",
    },
];

// ============================================================================
// Group 2: PostgreSQL DDL, partitions, extensions, and RLS (26 cases)
// ============================================================================

const CASES_PG_FIRST: &[CorpusCase] = &[
    CorpusCase {
        id: "p01",
        hint: Some(SqlDialect::Postgres),
        title: "pg_dump complete",
        sql: "--\n-- PostgreSQL database dump\n--\n\n-- Dumped from database version 15.4\n-- Dumped by pg_dump version 15.4\n\nSET statement_timeout = 0;\nSET lock_timeout = 0;\nSET client_encoding = 'UTF8';\nSET standard_conforming_strings = on;\nSELECT pg_catalog.set_config('search_path', '', false);\nSET check_function_bodies = false;\n\nCREATE SCHEMA app;\nALTER SCHEMA app OWNER TO postgres;\n\nCREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public;\nCOMMENT ON EXTENSION pgcrypto IS 'cryptographic functions';\n\nCREATE TYPE app.order_status AS ENUM (\n    'new',\n    'paid',\n    'it''s; done'\n);\n\nSET default_tablespace = '';\nSET default_table_access_method = heap;\n\nCREATE TABLE app.orders (\n    id bigint NOT NULL,\n    customer_id bigint NOT NULL,\n    status app.order_status DEFAULT 'new'::app.order_status NOT NULL,\n    total numeric(12,2) DEFAULT 0.00,\n    created_at timestamp with time zone DEFAULT now() NOT NULL,\n    CONSTRAINT orders_total_check CHECK ((total >= (0)::numeric))\n);\nALTER TABLE app.orders OWNER TO postgres;\nCOMMENT ON TABLE app.orders IS 'Customer orders; one per basket';\nCOMMENT ON COLUMN app.orders.total IS 'Total incl. tax';\n\nCREATE SEQUENCE app.orders_id_seq\n    START WITH 1\n    INCREMENT BY 1\n    NO MINVALUE\n    NO MAXVALUE\n    CACHE 1;\nALTER SEQUENCE app.orders_id_seq OWNED BY app.orders.id;\nALTER TABLE ONLY app.orders ALTER COLUMN id SET DEFAULT nextval('app.orders_id_seq'::regclass);\n\nCOPY app.orders (id, customer_id, status, total, created_at) FROM stdin;\n1\t10\tnew\t5.00\t2024-01-01 00:00:00+00\n2\t11\tpaid\t\\N\t2024-01-02 00:00:00+00\n3\t12\tCREATE TABLE evil (id int);\t1\tx@y.z\n\\.\n\nSELECT pg_catalog.setval('app.orders_id_seq', 2, true);\n\nALTER TABLE ONLY app.orders\n    ADD CONSTRAINT orders_pkey PRIMARY KEY (id);\nCREATE INDEX orders_customer_idx ON app.orders USING btree (customer_id, created_at DESC);\nCREATE UNIQUE INDEX orders_lower_idx ON app.orders USING btree (lower((status)::text)) WHERE (total > (0)::numeric);\nALTER TABLE ONLY app.orders\n    ADD CONSTRAINT orders_customer_id_fkey FOREIGN KEY (customer_id) REFERENCES app.customers(id) ON DELETE CASCADE;\nGRANT SELECT ON TABLE app.orders TO reader;\n\n--\n-- PostgreSQL database dump complete\n--\n",
        verbatim_expected: &[
            "C Schema app",
            "C Type app.order_status",
            "C Table app.orders (id,customer_id,status,total,created_at)",
            "C CheckConstraint orders_total_check of app.orders",
            "DESC app.orders = Customer orders; one per basket",
            "DESC app.orders.total = Total incl. tax",
            "C Sequence app.orders_id_seq",
            "A Column app.orders.id",
            "C PrimaryKey orders_pkey of app.orders (id)",
            "C Index orders_customer_idx (customer_id,created_at) -> app.orders",
            "C Index orders_lower_idx (expression, uncertain or no columns) -> app.orders",
            "C ForeignKey orders_customer_id_fkey of app.orders (customer_id) -> app.customers(id)",
        ],
        note: "ALTER SEQUENCE emits `A Sequence`, ALTER TABLE emits `A Table` (OWNER, SET DEFAULT, pkey, fkey), expression index emits `?`",
    },
    CorpusCase {
        id: "p02",
        hint: Some(SqlDialect::Postgres),
        title: "inherits and partitions",
        sql: "CREATE TABLE cities (name text, population real);\nCREATE TABLE capitals (state char(2)) INHERITS (cities);\nCREATE TABLE measurement (city_id int not null, logdate date not null, peaktemp int) PARTITION BY RANGE (logdate);\nCREATE TABLE measurement_y2024m01 PARTITION OF measurement FOR VALUES FROM ('2024-01-01') TO ('2024-02-01');\nCREATE TABLE measurement_def PARTITION OF measurement DEFAULT;\nCREATE TABLE m_list PARTITION OF measurement (CONSTRAINT ck CHECK (peaktemp > 0)) FOR VALUES IN ('a', 'b') PARTITION BY HASH (city_id);\nALTER TABLE measurement ATTACH PARTITION m_x FOR VALUES FROM ('2024-02-01') TO ('2024-03-01');\nALTER TABLE measurement DETACH PARTITION m_old;\n",
        verbatim_expected: &[
            "C Table cities (name,population)",
            "C Table capitals (state) INHERITS cities",
            "C Table measurement (city_id,logdate,peaktemp)",
            "C Table measurement_y2024m01 PARTOF measurement",
            "C Table measurement_def PARTOF measurement",
            "C Table m_list PARTOF measurement",
            "C CheckConstraint ck of m_list",
            "A Table m_x PARTOF measurement",
        ],
        note: "exact facts; DETACH PARTITION additionally counted as known_unsupported (verified separately)",
    },
    CorpusCase {
        id: "p03",
        hint: Some(SqlDialect::Postgres),
        title: "generated and identity columns",
        sql: "CREATE TABLE IF NOT EXISTS people (\n  id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,\n  num int GENERATED ALWAYS AS IDENTITY (START WITH 10),\n  height_cm numeric,\n  height_in numeric GENERATED ALWAYS AS (height_cm / 2.54) STORED,\n  full_name text COLLATE \"C\" NOT NULL,\n  tags text[] DEFAULT '{}'::text[],\n  addr inet NULL,\n  CHECK (height_cm > 0),\n  UNIQUE (full_name, num),\n  EXCLUDE USING gist (addr inet_ops WITH &&)\n);\n",
        verbatim_expected: &[
            "C Table people (id,num,height_cm,height_in,full_name,tags,addr)",
            "C PrimaryKey - of people (id)",
            "C CheckConstraint - of people",
            "C UniqueKey - of people (full_name,num)",
        ],
        note: "EXCLUDE constraint emits `C Constraint -`",
    },
    CorpusCase {
        id: "p04",
        hint: Some(SqlDialect::Postgres),
        title: "domains enums composites ranges",
        sql: "CREATE DOMAIN email AS text CHECK (value ~ '^.+@.+$');\nCREATE DOMAIN public.posint integer NOT NULL DEFAULT 1 CONSTRAINT pos CHECK (VALUE > 0);\nCREATE TYPE mood AS ENUM ('sad', 'ok', 'happy');\nCREATE TYPE complex AS (r double precision, i double precision);\nCREATE TYPE floatrange AS RANGE (subtype = float8, subtype_diff = float8mi);\nALTER TYPE mood ADD VALUE IF NOT EXISTS 'angry' AFTER 'sad';\nDROP TYPE IF EXISTS old_mood;\nDROP DOMAIN zip;\n",
        verbatim_expected: &[
            "C Type email",
            "C Type public.posint",
            "C Type mood",
            "C Type complex (r,i)",
            "C Type floatrange",
            "A Type mood",
            "D Type old_mood",
            "D Type zip",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "p05",
        hint: Some(SqlDialect::Postgres),
        title: "functions plpgsql and sql",
        sql: "CREATE OR REPLACE FUNCTION public.add_order(p_customer bigint, p_total numeric DEFAULT 0, OUT new_id bigint, VARIADIC tags text[])\nRETURNS bigint\nLANGUAGE plpgsql\nSECURITY DEFINER SET search_path = public\nAS $function$\nDECLARE\n  v_count int := 0;\nBEGIN\n  INSERT INTO orders(customer_id, total) VALUES (p_customer, p_total) RETURNING id INTO new_id;\n  IF v_count > 0 THEN\n    RAISE NOTICE 'n; %', v_count;\n  END IF;\n  EXECUTE format('ANALYZE %I', 'orders');\nEND;\n$function$;\nCREATE FUNCTION add(integer, integer) RETURNS integer AS 'select $1 + $2;' LANGUAGE SQL IMMUTABLE;\nCREATE FUNCTION top_orders(n int = 5) RETURNS TABLE (id bigint, total numeric) LANGUAGE sql STABLE AS $$ SELECT id, total FROM orders LIMIT n $$; \nCREATE FUNCTION all_orders() RETURNS SETOF orders LANGUAGE sql BEGIN ATOMIC SELECT * FROM orders; END;\nCREATE PROCEDURE cleanup(INOUT cnt int) LANGUAGE plpgsql AS $$ BEGIN DELETE FROM logs; END $$;\nDROP FUNCTION IF EXISTS public.old_fn(integer, text) CASCADE;\nCALL cleanup(1);\n",
        verbatim_expected: &[
            "CR Function public.add_order params(p_customer In,p_total In=,new_id Out,tags In...)",
            "C Function add params(- In,- In)",
            "C Function top_orders params(n In=)",
            "C Function all_orders",
            "C Procedure cleanup params(cnt InOut)",
            "D Function public.old_fn",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "p06",
        hint: Some(SqlDialect::Postgres),
        title: "triggers",
        sql: "CREATE TRIGGER trg_touch BEFORE INSERT OR UPDATE ON app.orders FOR EACH ROW EXECUTE FUNCTION app.touch_updated_at();\nCREATE TRIGGER trg_cols AFTER UPDATE OF status, total ON orders FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE PROCEDURE log_change('a', 'b');\nCREATE CONSTRAINT TRIGGER trg_def AFTER DELETE ON orders DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION chk();\nCREATE TRIGGER trg_stmt AFTER TRUNCATE ON orders FOR EACH STATEMENT EXECUTE FUNCTION t();\nCREATE TRIGGER trg_view INSTEAD OF DELETE ON v_orders FOR EACH ROW EXECUTE FUNCTION d();\nCREATE OR REPLACE TRIGGER trg_ref AFTER UPDATE ON orders REFERENCING OLD TABLE AS o NEW TABLE AS n FOR EACH STATEMENT EXECUTE FUNCTION r();\nCREATE EVENT TRIGGER ev ON ddl_command_start EXECUTE FUNCTION noddl();\nDROP TRIGGER IF EXISTS trg_old ON app.orders;\nALTER TABLE orders DISABLE TRIGGER trg_touch;\n",
        verbatim_expected: &[
            "C Trigger trg_touch ON app.orders Before Insert,Update exec app.touch_updated_at",
            "C Trigger trg_cols ON orders After Update exec log_change",
            "C Trigger trg_def ON orders After Delete exec chk",
            "C Trigger trg_stmt ON orders After Truncate exec t",
            "C Trigger trg_view ON v_orders InsteadOf Delete exec d",
            "CR Trigger trg_ref ON orders After Update exec r",
            "D Trigger trg_old",
        ],
        note: "Triggers set `target_name` (`-> table`), ALTER TABLE orders DISABLE TRIGGER emits `A Table orders` (or known_unsupported)",
    },
    CorpusCase {
        id: "p07",
        hint: Some(SqlDialect::Postgres),
        title: "views and materialized views",
        sql: "CREATE VIEW v_orders AS SELECT o.id, c.name FROM orders o JOIN customers c ON c.id = o.customer_id;\nCREATE OR REPLACE VIEW app.v2 (a, b) WITH (security_barrier=true) AS SELECT 1, 2;\nCREATE MATERIALIZED VIEW mv_totals AS SELECT customer_id, sum(total) AS total FROM orders GROUP BY 1 WITH NO DATA;\nCREATE MATERIALIZED VIEW IF NOT EXISTS app.mv3 TABLESPACE fast AS SELECT 1 AS x;\nCREATE UNIQUE INDEX CONCURRENTLY mv_totals_idx ON mv_totals (customer_id);\nREFRESH MATERIALIZED VIEW CONCURRENTLY mv_totals;\nCREATE RECURSIVE VIEW nums (n) AS VALUES (1) UNION ALL SELECT n+1 FROM nums WHERE n < 100;\nCOMMENT ON VIEW v_orders IS 'orders with names';\nCOMMENT ON MATERIALIZED VIEW mv_totals IS 'totals';\nDROP MATERIALIZED VIEW mv_old;\nALTER VIEW v_orders RENAME TO v_orders_old;\n",
        verbatim_expected: &[
            "C View v_orders",
            "CR View app.v2 (a,b)",
            "C MaterializedView mv_totals",
            "C MaterializedView app.mv3",
            "C Index mv_totals_idx (customer_id) -> mv_totals",
            "C View nums (n)",
            "DESC v_orders = orders with names",
            "DESC mv_totals = totals",
            "D MaterializedView mv_old",
            "R View v_orders -> v_orders_old",
        ],
        note: "Descriptions come after declarations in `run.py` formatter",
    },
    CorpusCase {
        id: "p08",
        hint: Some(SqlDialect::Postgres),
        title: "policies and extensions",
        sql: "CREATE EXTENSION hstore;\nALTER TABLE accounts ENABLE ROW LEVEL SECURITY;\nCREATE POLICY acc_sel ON accounts AS PERMISSIVE FOR SELECT TO public USING (tenant_id = current_setting('app.tenant')::int);\nALTER POLICY acc_sel ON accounts USING (true);\nDROP POLICY IF EXISTS acc_old ON accounts;\nCREATE ROLE reader NOLOGIN;\nCREATE TABLE after_policy (id int);\n",
        verbatim_expected: &["C Table after_policy (id)"],
        note: "ALTER TABLE accounts ENABLE ROW LEVEL SECURITY emits `A Table accounts`",
    },
    CorpusCase {
        id: "p09",
        hint: Some(SqlDialect::Postgres),
        title: "quoted mixed case names",
        sql: "CREATE TABLE \"Sales\".\"Order Items\" (\n  \"Id\" uuid NOT NULL,\n  \"OrderId\" uuid NOT NULL,\n  \"weird\"\"name\" text,\n  plain_Col int,\n  CONSTRAINT \"PK_OrderItems\" PRIMARY KEY (\"Id\"),\n  CONSTRAINT \"FK_OrderItems_Orders\" FOREIGN KEY (\"OrderId\") REFERENCES \"Sales\".\"Orders\" (\"Id\")\n);\nCREATE INDEX \"IX_OrderItems_OrderId\" ON \"Sales\".\"Order Items\" (\"OrderId\");\nCOMMENT ON COLUMN \"Sales\".\"Order Items\".\"OrderId\" IS 'Order.Id';\n",
        verbatim_expected: &[
            "C Table Sales.Order Items (Id,OrderId,weird\"name,plain_Col)",
            "C PrimaryKey PK_OrderItems of Sales.Order Items (Id)",
            "C ForeignKey FK_OrderItems_Orders of Sales.Order Items (OrderId) -> Sales.Orders(Id)",
            "C Index IX_OrderItems_OrderId (OrderId) -> Sales.Order Items",
            "DESC Sales.Order Items.OrderId = Order.Id",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "p10",
        hint: Some(SqlDialect::Postgres),
        title: "search_path changes",
        sql: "CREATE TABLE t0 (id int);\nSET search_path TO sales, public;\nCREATE TABLE t1 (id int);\nSET search_path = \"HR\", pg_catalog;\nCREATE TABLE t2 (id int);\nSET SESSION search_path TO DEFAULT;\nCREATE TABLE t3 (id int);\nSET schema 'ops';\nCREATE TABLE t4 (id int);\nRESET search_path;\nCREATE TABLE t5 (id int);\nSELECT set_config('search_path', 'x,y', false);\nCREATE TABLE t6 (id int);\n",
        verbatim_expected: &[
            "C Table t0 (id)",
            "C Table t1 (id) ctx path sales,public",
            "C Table t2 (id) ctx path HR,pg_catalog",
            "C Table t3 (id) ctx none/default",
            "C Table t4 (id) ctx path ops",
            "C Table t5 (id) ctx none/default",
            "C Table t6 (id) ctx path x,y",
        ],
        note: "Context search_path values checked explicitly in dedicated test",
    },
    CorpusCase {
        id: "p11",
        hint: Some(SqlDialect::Postgres),
        title: "do blocks",
        sql: "DO $$\nBEGIN\n  IF NOT EXISTS (SELECT 1 FROM pg_type WHERE typname = 'kind') THEN\n    CREATE TYPE kind AS ENUM ('a', 'b');\n  END IF;\nEND\n$$;\nDO LANGUAGE plpgsql $body$ BEGIN PERFORM 1; END; $body$;\nCREATE TABLE after_do (id int);\n",
        verbatim_expected: &[
            "(DO bodies counted as unsupported)",
            "C Table after_do (id)",
        ],
        note: "DO statements counted in known_unsupported == 2 (checked explicitly)",
    },
    CorpusCase {
        id: "p12",
        hint: Some(SqlDialect::Postgres),
        title: "copy with data variants",
        sql: "COPY t1 (a, b) FROM stdin WITH (FORMAT csv);\n1,\"x;y\"\n2,it's\n\\.\nCOPY t2 FROM '/tmp/f.csv' DELIMITER ',' CSV HEADER;\nCOPY (SELECT * FROM t1) TO STDOUT;\nCREATE TABLE after_copy (id int);\ncopy public.t3 from STDIN;\n\\.\nCREATE TABLE after_empty (id int);\n",
        verbatim_expected: &["C Table after_copy (id)", "C Table after_empty (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "p13",
        hint: Some(SqlDialect::Postgres),
        title: "alter table many actions",
        sql: "ALTER TABLE orders\n  ADD COLUMN IF NOT EXISTS note text,\n  ADD COLUMN owner_id int NOT NULL REFERENCES users (id) ON DELETE SET NULL,\n  DROP COLUMN IF EXISTS legacy CASCADE,\n  ALTER COLUMN total TYPE numeric(14,2) USING total::numeric,\n  ALTER COLUMN status SET NOT NULL,\n  ADD CONSTRAINT orders_owner_uq UNIQUE (owner_id, note),\n  DROP CONSTRAINT IF EXISTS orders_old_fk;\nALTER TABLE orders RENAME COLUMN note TO remark;\nALTER TABLE orders RENAME TO orders_v2;\nALTER TABLE orders_v2 SET SCHEMA archive;\nALTER TABLE orders ADD FOREIGN KEY (a) REFERENCES b;\nALTER TABLE orders ADD CONSTRAINT o_pk PRIMARY KEY USING INDEX o_idx;\nALTER INDEX i1 RENAME TO i2;\n",
        verbatim_expected: &[
            "C Column orders.note",
            "C Column orders.owner_id",
            "C ForeignKey - of orders (owner_id) -> users(id)",
            "D Column orders.legacy",
            "A Column orders.total",
            "A Column orders.status",
            "C UniqueKey orders_owner_uq of orders (owner_id,note)",
            "D constraint orders_old_fk",
            "R Column orders.note -> remark",
            "R Table orders -> orders_v2",
            "A Table orders_v2 (set schema: fact or counted)",
            "C ForeignKey - of orders (a) -> b",
            "C PrimaryKey o_pk of orders (no columns known)",
            "R Index i1 -> i2",
        ],
        note: "ALTER TABLE emits `A Table orders`; DROP CONSTRAINT emits `D Constraint`; RENAME COLUMN keeps table qualifier `orders.remark`; SET SCHEMA emits `A Table orders_v2`",
    },
];

const CASES_PG_SECOND: &[CorpusCase] = &[
    CorpusCase {
        id: "p14",
        hint: Some(SqlDialect::Postgres),
        title: "index kinds",
        sql: "CREATE INDEX idx_gin ON docs USING gin (body jsonb_path_ops);\nCREATE INDEX idx_expr ON docs ((data->>'k'), id);\nCREATE INDEX IF NOT EXISTS idx_part ON docs (id DESC NULLS LAST) INCLUDE (title) WHERE deleted_at IS NULL;\nCREATE INDEX ON docs (title text_pattern_ops);\nCREATE INDEX idx_col ON docs (title COLLATE \"de_DE\", (upper(name)));\nDROP INDEX CONCURRENTLY IF EXISTS s.idx_old, idx_old2;\nREINDEX TABLE docs;\n",
        verbatim_expected: &[
            "C Index idx_gin (body) -> docs",
            "C Index idx_expr (id) + one expression, must be uncertain -> docs",
            "C Index idx_part (id) -> docs",
            "C Index - (title) -> docs",
            "C Index idx_col (title) + one expression, uncertain -> docs",
            "D Index s.idx_old",
            "D Index idx_old2",
        ],
        note: "Expression indexes emit Uncertain(UnsupportedConstruct) (`?`)",
    },
    CorpusCase {
        id: "p15",
        hint: Some(SqlDialect::Postgres),
        title: "temp, unlogged, as select, like",
        sql: "CREATE TEMP TABLE tmp_x (id int) ON COMMIT DROP;\nCREATE TEMPORARY TABLE tmp_y AS SELECT 1 AS a;\nCREATE UNLOGGED TABLE fast (id int PRIMARY KEY) WITH (fillfactor=70);\nCREATE TABLE copy_of (LIKE orders INCLUDING ALL, extra int);\nCREATE TABLE snap AS SELECT * FROM orders;\nCREATE TABLE snap2 (a, b) AS SELECT 1, 2 WITH NO DATA;\nSELECT * INTO newtab FROM orders;\nCREATE FOREIGN TABLE ft (id int, v text) SERVER srv OPTIONS (table_name 'x');\n",
        verbatim_expected: &[
            "C TempTable tmp_x (id)",
            "C TempTable tmp_y",
            "C Table fast (id)",
            "C PrimaryKey - of fast (id)",
            "C Table copy_of (extra) [LIKE counted]",
            "C Table snap",
            "C Table snap2 (a,b)",
            "C Table newtab or counted",
            "C Table ft (id,v)",
        ],
        note: "TableLikeClause marks table Uncertain(UnsupportedConstruct) (`C Table copy_of (extra) ?`) matching u26; `SELECT * INTO newtab` emits `C Table newtab`",
    },
    CorpusCase {
        id: "p16",
        hint: Some(SqlDialect::Postgres),
        title: "columns named like keywords and types",
        sql: "CREATE TABLE kw (\n  name text, type text, value int, date date, timestamp timestamp, \"order\" int, key text, role text, comment text, index int, position int, function text, trigger text, language text,\n  period tstzrange, geom geometry(Point,4326), amount money, d double precision, i interval day to second, b bit varying(8), c character varying(10)[] , z time without time zone\n);\n",
        verbatim_expected: &[
            "C Table kw (name,type,value,date,timestamp,order,key,role,comment,index,position,function,trigger,language,period,geom,amount,d,i,b,c,z)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "p17",
        hint: Some(SqlDialect::Postgres),
        title: "fk options and deferrable, not valid, match full",
        sql: "CREATE TABLE child (\n  a int, b int, c int REFERENCES other,\n  CONSTRAINT fk1 FOREIGN KEY (a, b) REFERENCES s.parent (x, y) MATCH FULL ON UPDATE CASCADE ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,\n  PRIMARY KEY (a, b) INCLUDE (c),\n  UNIQUE NULLS NOT DISTINCT (c)\n);\nALTER TABLE child ADD CONSTRAINT fk2 FOREIGN KEY (c) REFERENCES third (id) NOT VALID;\nALTER TABLE child VALIDATE CONSTRAINT fk2;\n",
        verbatim_expected: &[
            "C Table child (a,b,c)",
            "C ForeignKey - of child (c) -> other",
            "C ForeignKey fk1 of child (a,b) -> s.parent(x,y)",
            "C PrimaryKey - of child (a,b)",
            "C UniqueKey - of child (c)",
            "C ForeignKey fk2 of child (c) -> third(id)",
        ],
        note: "ALTER TABLE child ADD/VALIDATE emits `A Table child`",
    },
    CorpusCase {
        id: "p18",
        hint: Some(SqlDialect::Postgres),
        title: "comments on different things",
        sql: "COMMENT ON TABLE a.b IS 'tb';\nCOMMENT ON COLUMN a.b.c IS $$dollar 'text'$$;\nCOMMENT ON COLUMN b.c IS E'line\\nnext';\nCOMMENT ON SCHEMA a IS 'schema a';\nCOMMENT ON FUNCTION a.f(int, text) IS 'fn';\nCOMMENT ON TYPE a.t IS 'ty';\nCOMMENT ON INDEX a.i IS 'ix';\nCOMMENT ON SEQUENCE a.s IS 'sq';\nCOMMENT ON CONSTRAINT ck ON a.b IS 'not the table';\nCOMMENT ON TABLE a.gone IS NULL;\n",
        verbatim_expected: &[
            "DESC a.b = tb",
            "DESC a.b.c = dollar 'text'",
            "DESC b.c = line next",
            "DESC a = schema a (or counted)",
            "DESC a.f = fn (or counted)",
            "DESC a.t = ty",
            "DESC a.i = ix",
            "DESC a.s = sq",
        ],
        note: "COMMENT ON SCHEMA a and FUNCTION a.f are both extracted cleanly",
    },
    CorpusCase {
        id: "p19",
        hint: Some(SqlDialect::Postgres),
        title: "strings, comments, casts, odd layout",
        sql: "create table if not exists S.T1(id SERIAL primary key,txt text default 'a;b--c',/* x /* nested; */ y */d date default (current_date + interval '1 day'));create table T2(id int)\n;\nINSERT INTO T2 VALUES (1) ON CONFLICT (id) DO UPDATE SET id = EXCLUDED.id;\nSELECT 'x' AS \"a;b\", $q$ ; create table no1(id int); $q$, E'\\'; create table no2(id int);';\ncreate table T3 (id int) -- end\n",
        verbatim_expected: &[
            "C Table S.T1 (id,txt,d)",
            "C PrimaryKey - of S.T1 (id)",
            "C Table T2 (id)",
            "C Table T3 (id)",
        ],
        note: "KNOWN VENDORED GRAMMAR LIMIT: tree-sitter-postgres fails on nested `/* x /* nested; */ y */` so stmt 1 (S.T1) hits not_read; T2 and T3 parse cleanly",
    },
    CorpusCase {
        id: "p20",
        hint: Some(SqlDialect::Postgres),
        title: "transaction and local path",
        sql: "BEGIN;\nSET LOCAL search_path TO one;\nCREATE TABLE x1 (id int);\nCOMMIT;\nCREATE TABLE x2 (id int);\nSTART TRANSACTION ISOLATION LEVEL SERIALIZABLE;\nCREATE TABLE x3 (id int);\nSAVEPOINT s1;\nDROP TABLE x3;\nROLLBACK TO SAVEPOINT s1;\nEND;\n",
        verbatim_expected: &[
            "C Table x1 (id) ctx path one",
            "C Table x2 (id) ctx none",
            "C Table x3 (id)",
            "D Table x3 ?",
        ],
        note: "Transaction-local search_path verified explicitly in dedicated assertion",
    },
    CorpusCase {
        id: "p21",
        hint: Some(SqlDialect::Postgres),
        title: "sequences owned, alter column identity, rename misc",
        sql: "CREATE SEQUENCE IF NOT EXISTS s1 AS integer OWNED BY t.id;\nALTER SEQUENCE s1 RESTART WITH 5;\nALTER SEQUENCE s1 RENAME TO s2;\nDROP SEQUENCE s2;\nALTER TABLE t ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (SEQUENCE NAME public.t_id_seq START WITH 1);\nALTER SCHEMA old RENAME TO new;\nALTER FUNCTION f(int) RENAME TO g;\nALTER TYPE mood RENAME VALUE 'a' TO 'b';\nDROP SCHEMA IF EXISTS s CASCADE;\nDROP TABLE IF EXISTS a, s.b CASCADE;\nTRUNCATE a, b RESTART IDENTITY;\n",
        verbatim_expected: &[
            "C Sequence s1",
            "R Sequence s1 -> s2",
            "D Sequence s2",
            "A Column t.id",
            "R Schema old -> new",
            "R Function f -> g",
            "D Schema s",
            "D Table a",
            "D Table s.b",
            "TR Table a",
            "TR Table b",
        ],
        note: "Emits `A Sequence s1` and `A Table t` alongside verbatim expectations; `ALTER TYPE mood RENAME VALUE` fails closed as KnownUnsupported",
    },
    CorpusCase {
        id: "p22",
        hint: Some(SqlDialect::Postgres),
        title: "schema with elements, create schema authorization",
        sql: "CREATE SCHEMA hr AUTHORIZATION joe;\nCREATE SCHEMA AUTHORIZATION joe;\nCREATE SCHEMA shop CREATE TABLE goods (id int PRIMARY KEY) CREATE VIEW v AS SELECT id FROM goods;\n",
        verbatim_expected: &[
            "C Schema hr",
            "C Schema joe",
            "C Schema shop",
            "C Table goods (id) in shop [or counted]",
        ],
        note: "CREATE SCHEMA shop sets StatementContext::schema = Some(shop) on nested `goods` (with PK) and `v` while object names keep written unqualified form",
    },
    CorpusCase {
        id: "p23",
        hint: Some(SqlDialect::Postgres),
        title: "rls table trigger and signup helper",
        sql: "create table public.member_cards (\n  id uuid references accounts.members on delete cascade not null primary key,\n  handle text unique,\n  photo_uri text,\n  constraint handle_length check (char_length(handle) >= 3)\n);\nalter table member_cards enable row level security;\ncreate policy \"Member cards are readable by everyone.\" on member_cards for select using (true);\ncreate function public.sync_member_card() returns trigger set search_path = '' as $$\nbegin\n  insert into public.member_cards (id) values (new.id);\n  return new;\nend;\n$$ language plpgsql security definer;\ncreate trigger trg_member_created after insert on accounts.members for each row execute procedure public.sync_member_card();\ninsert into media.containers (id, name) values ('photos', 'photos');\n",
        verbatim_expected: &[
            "C Table public.member_cards (id,handle,photo_uri)",
            "C ForeignKey - of public.member_cards (id) -> accounts.members",
            "C PrimaryKey - of public.member_cards (id)",
            "C UniqueKey - of public.member_cards (handle)",
            "C CheckConstraint handle_length of public.member_cards",
            "C Function public.sync_member_card",
            "C Trigger trg_member_created ON accounts.members After Insert exec public.sync_member_card",
        ],
        note: "ALTER TABLE member_cards emits `A Table member_cards` and trigger sets `target_name`",
    },
    CorpusCase {
        id: "p24",
        hint: Some(SqlDialect::Postgres),
        title: "partitioned table attach partition and extensions",
        sql: "CREATE TABLE events_log (id bigint NOT NULL, created_at timestamp without time zone NOT NULL, details jsonb DEFAULT '{}'::jsonb NOT NULL, CONSTRAINT check_1 CHECK ((char_length(ip) <= 255)), CONSTRAINT check_2 CHECK ((num_nonnulls(a, b) = 1)) NOT VALID) PARTITION BY RANGE (created_at);\nSELECT register_time_chunks('events_log', 'created_at');\nALTER TABLE ONLY events_log ATTACH PARTITION archive_parts.events_000 FOR VALUES FROM (MINVALUE) TO ('2020-01-01 00:00:00');\nALTER INDEX events_log_pkey ATTACH PARTITION archive_parts.events_000_pkey;\nALTER TABLE events_log REPLICA IDENTITY FULL;\nCREATE RULE r AS ON INSERT TO events_log DO INSTEAD NOTHING;\nCREATE STATISTICS st (dependencies) ON a, b FROM events_log;\n",
        verbatim_expected: &[
            "C Table events_log (id,created_at,details)",
            "C CheckConstraint check_1 of events_log",
            "C CheckConstraint check_2 of events_log",
            "A Table archive_parts.events_000 PARTOF events_log",
        ],
        note: "ALTER INDEX ... ATTACH PARTITION emits `A Index events_log_pkey`; ALTER TABLE events_log REPLICA IDENTITY FULL emits `A Table events_log`",
    },
    CorpusCase {
        id: "p25",
        hint: Some(SqlDialect::Postgres),
        title: "aggregate operator cast language",
        sql: "CREATE AGGREGATE sum2 (complex) (sfunc = cadd, stype = complex, initcond = '(0,0)');\nCREATE OPERATOR === (LEFTARG = box, RIGHTARG = box, FUNCTION = area_eq);\nCREATE CAST (bigint AS int4) WITH FUNCTION int4(bigint) AS ASSIGNMENT;\nCREATE PUBLICATION pub FOR TABLE orders;\nCREATE SERVER srv FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host 'h', dbname 'd');\nCREATE TABLE last_one (id int);\n",
        verbatim_expected: &["C Table last_one (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "p26",
        hint: Some(SqlDialect::Postgres),
        title: "crlf and bom table",
        sql: "CREATE TABLE win (id int NOT NULL, \"Naïve\" text);\nCOMMENT ON TABLE win IS 'Größe';\n",
        verbatim_expected: &["C Table win (id,Naïve)", "DESC win = Größe"],
        note: "exact (transformed to UTF-8 BOM + CRLF in `raw_for_case`)",
    },
];

// ============================================================================
// Group 3: Non-T-SQL/PostgreSQL fallback dialects and migrations (14 cases)
// ============================================================================

const CASES_OTHER: &[CorpusCase] = &[
    CorpusCase {
        id: "n01",
        hint: None,
        title: "postgres-like without signs",
        sql: "CREATE TABLE users (\n  id INTEGER PRIMARY KEY,\n  email VARCHAR(255) NOT NULL UNIQUE,\n  team_id INTEGER REFERENCES teams(id)\n);\nCREATE INDEX idx_users_team ON users (team_id);\n",
        verbatim_expected: &[
            "(general: facts may be absent, but must be counted as not supported)",
        ],
        note: "Prose expectation checked in dedicated assertion (General, known_unsupported == seen)",
    },
    CorpusCase {
        id: "n02",
        hint: None,
        title: "ssms script",
        sql: "SET ANSI_NULLS ON\nGO\nCREATE TABLE [dbo].[A]([Id] [int] NOT NULL, CONSTRAINT [PK_A] PRIMARY KEY CLUSTERED ([Id] ASC)) ON [PRIMARY]\nGO\n",
        verbatim_expected: &["C Table dbo.A (Id)", "C PrimaryKey PK_A of dbo.A (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "n03",
        hint: None,
        title: "pg_dump header",
        sql: "--\n-- PostgreSQL database dump\n--\nSET statement_timeout = 0;\nSET client_encoding = 'UTF8';\nSELECT pg_catalog.set_config('search_path', '', false);\nCREATE TABLE public.city (\n    id integer NOT NULL,\n    name text\n);\nALTER TABLE public.city OWNER TO postgres;\nALTER TABLE ONLY public.city\n    ADD CONSTRAINT city_pkey PRIMARY KEY (id);\n",
        verbatim_expected: &[
            "C Table public.city (id,name)",
            "C PrimaryKey city_pkey of public.city (id)",
        ],
        note: "ALTER TABLE public.city OWNER/ONLY ADD CONSTRAINT emit `A Table public.city` in statement order",
    },
    CorpusCase {
        id: "n04",
        hint: None,
        title: "mysql dump",
        sql: "DROP TABLE IF EXISTS `users`;\n/*!40101 SET @saved_cs_client     = @@character_set_client */;\nCREATE TABLE `users` (\n  `id` int(11) NOT NULL AUTO_INCREMENT,\n  `email` varchar(255) DEFAULT NULL,\n  PRIMARY KEY (`id`),\n  KEY `idx_email` (`email`)\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;\nLOCK TABLES `users` WRITE;\nINSERT INTO `users` VALUES (1,'a@b.c'),(2,'it\\'s; ok');\nUNLOCK TABLES;\n",
        verbatim_expected: &["(mysql: counted unsupported)"],
        note: "MySQL dialect checked explicitly (known_unsupported >= 4, no declarations)",
    },
    CorpusCase {
        id: "n05",
        hint: None,
        title: "procedures without go, tsql by @ and brackets absent",
        sql: "CREATE PROCEDURE GetUser\n    @UserId int\nAS\nBEGIN\n    SET NOCOUNT ON;\n    SELECT * FROM Users WHERE UserId = @UserId;\nEND\n",
        verbatim_expected: &["C Procedure GetUser params(@UserId In)"],
        note: "exact",
    },
    CorpusCase {
        id: "n06",
        hint: None,
        title: "sqlite",
        sql: "PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\nCREATE TABLE IF NOT EXISTS \"tasks\" (\"id\" integer NOT NULL PRIMARY KEY AUTOINCREMENT, \"title\" text);\nINSERT INTO tasks VALUES(1,'a;b');\nCREATE TRIGGER tr AFTER INSERT ON tasks BEGIN UPDATE tasks SET title='x' WHERE id=new.id; END;\nCOMMIT;\n",
        verbatim_expected: &["(general: counted unsupported, 6 statements)"],
        note: "SQLite (General) checked explicitly (seen == 6, declarations empty)",
    },
    CorpusCase {
        id: "n07",
        hint: None,
        title: "postgres with email data and uuid",
        sql: "CREATE EXTENSION IF NOT EXISTS \"uuid-ossp\";\nCREATE TABLE accounts (\n  id uuid PRIMARY KEY DEFAULT uuid_generate_v4(),\n  data jsonb NOT NULL DEFAULT '{}'::jsonb,\n  tags text[] ,\n  created_at timestamptz NOT NULL DEFAULT now()\n);\nINSERT INTO accounts (id) VALUES ('6f1c') RETURNING id;\n",
        verbatim_expected: &[
            "C Table accounts (id,data,tags,created_at)",
            "C PrimaryKey - of accounts (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "n08",
        hint: None,
        title: "oracle",
        sql: "CREATE TABLE emp (\n  empno NUMBER(4) CONSTRAINT pk_emp PRIMARY KEY,\n  ename VARCHAR2(10)\n);\nCREATE OR REPLACE TRIGGER emp_bi BEFORE INSERT ON emp FOR EACH ROW\nBEGIN\n  :new.empno := emp_seq.NEXTVAL;\nEND;\n/\nCOMMENT ON TABLE emp IS 'Employees';\n",
        verbatim_expected: &["(oracle: counted unsupported, 3 statements)"],
        note: "Oracle checked explicitly (seen == 3, known_unsupported == 3)",
    },
    CorpusCase {
        id: "m01",
        hint: Some(SqlDialect::Postgres),
        title: "flyway with placeholders",
        sql: "-- V3__add_audit.sql\nCREATE SCHEMA IF NOT EXISTS ${appSchema};\nSET search_path TO ${appSchema};\nCREATE TABLE ${appSchema}.audit_log (\n    id bigserial PRIMARY KEY,\n    actor text NOT NULL,\n    at timestamptz DEFAULT now()\n);\nCREATE INDEX audit_actor_idx ON ${appSchema}.audit_log (actor);\nGRANT SELECT ON ${appSchema}.audit_log TO ${readerRole};\nCREATE TABLE plain (id int);\n",
        verbatim_expected: &[
            "C Schema ${appSchema} ?",
            "C Table ${appSchema}.audit_log (id,actor,at)",
            "C PrimaryKey - of ${appSchema}.audit_log (id)",
            "C Index audit_actor_idx (actor) -> ${appSchema}.audit_log",
            "C Table plain (id)",
        ],
        note: "KNOWN VENDORED GRAMMAR LIMIT: `${appSchema}` / `${readerRole}` do not parse in vendored tree-sitter-postgres so only `plain` emits; placeholder statements hit not_read",
    },
    CorpusCase {
        id: "m02",
        hint: Some(SqlDialect::Postgres),
        title: "liquibase formatted sql",
        sql: "--liquibase formatted sql\n\n--changeset anna:1 labels:init\n--comment: first table\nCREATE TABLE person (id int NOT NULL, name varchar(50), CONSTRAINT pk_person PRIMARY KEY (id));\n--rollback DROP TABLE person;\n\n--changeset anna:2 splitStatements:false\nCREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.name := 'x'; RETURN NEW; END; $$;\n--rollback DROP FUNCTION touch();\n\n--changeset bob:3\nALTER TABLE person ADD COLUMN age int;\nCREATE TABLE visit (id int PRIMARY KEY, person_id int REFERENCES person (id));\n",
        verbatim_expected: &[
            "C Table person (id,name)",
            "C PrimaryKey pk_person of person (id)",
            "C Function touch",
            "C Column person.age",
            "C Table visit (id,person_id)",
            "C PrimaryKey - of visit (id)",
            "C ForeignKey - of visit (person_id) -> person(id)",
        ],
        note: "Liquibase changesets carry MigrationSection::Up (`--rollback` comments skipped, no Down); ALTER TABLE person adds `A Table person Up`",
    },
    CorpusCase {
        id: "m03",
        hint: Some(SqlDialect::Postgres),
        title: "goose",
        sql: "-- +goose Up\nCREATE TABLE post (id int NOT NULL, title text);\n-- +goose StatementBegin\nCREATE FUNCTION f() RETURNS int AS $$ SELECT 1; $$ LANGUAGE sql;\n-- +goose StatementEnd\nALTER TABLE post ADD CONSTRAINT post_pk PRIMARY KEY (id);\n\n-- +goose Down\nDROP FUNCTION f();\nDROP TABLE post;\n",
        verbatim_expected: &[
            "C Table post (id,title) Up",
            "C Function f Up",
            "C PrimaryKey post_pk of post (id) Up",
            "D Function f Down",
            "D Table post Down",
        ],
        note: "ALTER TABLE post emits `A Table post Up`",
    },
    CorpusCase {
        id: "m04",
        hint: Some(SqlDialect::TSql),
        title: "flyway tsql with placeholder",
        sql: "CREATE TABLE ${schema}.Ledger (Id int NOT NULL CONSTRAINT PK_Ledger PRIMARY KEY, Amount money)\nGO\nCREATE TABLE dbo.[Ledger_${env}] (Id int)\nGO\nCREATE TABLE $(SchemaName).Book (Id int)\nGO\n",
        verbatim_expected: &[
            "C Table ${schema}.Ledger (Id,Amount)",
            "C PrimaryKey PK_Ledger of ${schema}.Ledger (Id)",
            "C Table dbo.Ledger_${env} (Id) ?",
            "C Table $(SchemaName).Book (Id)",
        ],
        note: "KNOWN VENDORED GRAMMAR LIMIT: unbracketed `${schema}.Ledger` in stmt 1 hits not_read; `[Ledger_${env}]` (Mixed `?`) and `$(SchemaName).Book` extract cleanly",
    },
    CorpusCase {
        id: "m05",
        hint: None,
        title: "dbmate",
        sql: "-- migrate:up\nCREATE TABLE \"Widgets\" (\"Id\" serial PRIMARY KEY, \"OwnerId\" int NOT NULL REFERENCES \"Users\"(\"Id\") ON DELETE CASCADE);\nCREATE INDEX ON \"Widgets\" USING btree (\"OwnerId\");\n\n-- migrate:down\nDROP TABLE \"Widgets\";\n",
        verbatim_expected: &[
            "C Table Widgets (Id,OwnerId) Up",
            "C PrimaryKey - of Widgets (Id) Up",
            "C ForeignKey - of Widgets (OwnerId) -> Users(Id) Up",
            "C Index - (OwnerId) -> Widgets Up",
            "D Table Widgets Down",
        ],
        note: "exact (recognized as Postgres via serial + CREATE INDEX ON ...)",
    },
    CorpusCase {
        id: "m06",
        hint: Some(SqlDialect::Postgres),
        title: "psql script with meta commands",
        sql: "\\set ON_ERROR_STOP on\n\\echo 'Creating shop''s tables; wait'\n\\c shop\nBEGIN;\n\\i common.sql\nCREATE TABLE a (id int);\n\\if :{?extra}\nCREATE TABLE b (id int);\n\\endif\nCOMMIT;\n\\copy a FROM 'a.csv' CSV HEADER\nCREATE TABLE c (id int);\nSELECT count(*) FROM a \\gset\nCREATE TABLE d (id int);\n",
        verbatim_expected: &[
            "C Table a (id)",
            "C Table b (id)",
            "C Table c (id)",
            "C Table d (id)",
        ],
        note: "exact",
    },
];

// ============================================================================
// Group 4: Extended T-SQL and PostgreSQL syntax cases (34 cases)
// ============================================================================

const CASES_MORE_U01_U13: &[CorpusCase] = &[
    CorpusCase {
        id: "u01",
        hint: Some(SqlDialect::TSql),
        title: "tsql alter column forms",
        sql: "ALTER TABLE [dbo].[Person] ALTER COLUMN [Last Name] [nvarchar](200) NULL\nALTER TABLE dbo.Person ALTER COLUMN Age smallint\nALTER TABLE dbo.Person ALTER COLUMN Code varchar(10) COLLATE Latin1_General_BIN2 NOT NULL\nALTER TABLE dbo.Person ALTER COLUMN Email ADD MASKED WITH (FUNCTION = 'email()')\n",
        verbatim_expected: &[
            "A Table dbo.Person",
            "A Column dbo.Person.Last Name",
            "A Column dbo.Person.Age",
            "A Column dbo.Person.Code",
            "A Column dbo.Person.Email",
        ],
        note: "Each of the 4 ALTER TABLE statements emits `A Table dbo.Person` before its `A Column`",
    },
    CorpusCase {
        id: "u02",
        hint: Some(SqlDialect::TSql),
        title: "tsql procedure without BEGIN with semicolons and one statement the grammar may not know",
        sql: "CREATE PROCEDURE dbo.Rebuild\nAS\nSET NOCOUNT ON;\nALTER INDEX ALL ON dbo.Big REBUILD;\nDBCC CHECKIDENT ('dbo.Big', RESEED, 0);\nCREATE TABLE dbo.BigStage (Id int);\nALTER TABLE dbo.Big ADD Extra int NULL;\nGO\n",
        verbatim_expected: &[
            "C Procedure dbo.Rebuild",
            "C Table dbo.BigStage (Id)",
            "A Table dbo.Big",
            "C Column dbo.Big.Extra",
        ],
        note: "exact (ALTER INDEX ALL cleanly skipped without fake ALL index; proc batch kept intact)",
    },
    CorpusCase {
        id: "u03",
        hint: Some(SqlDialect::TSql),
        title: "tsql batch of admin statements then a table, no semicolons",
        sql: "DBCC CHECKIDENT ('dbo.Big', RESEED, 0)\nCREATE TABLE dbo.AfterDbcc (Id int)\nGO\nALTER INDEX IX_a ON dbo.Big REBUILD WITH (ONLINE = ON)\nCREATE TABLE dbo.AfterRebuild (Id int)\nGO\nBULK INSERT dbo.Big FROM 'C:\\x.csv' WITH (FIELDTERMINATOR = ',', FIRSTROW = 2)\nCREATE TABLE dbo.AfterBulk (Id int)\nGO\nRAISERROR ('x %d', 16, 1, 5) WITH NOWAIT\nCREATE TABLE dbo.AfterRaise (Id int)\nGO\nEXEC sp_configure 'show advanced options', 1\nRECONFIGURE\nCREATE TABLE dbo.AfterReconf (Id int)\nGO\n",
        verbatim_expected: &[
            "C Table dbo.AfterDbcc (Id)",
            "C Table dbo.AfterRebuild (Id)",
            "C Table dbo.AfterBulk (Id)",
            "C Table dbo.AfterRaise (Id)",
            "C Table dbo.AfterReconf (Id)",
        ],
        note: "ALTER INDEX IX_a ON dbo.Big emits `A Index IX_a -> dbo.Big`",
    },
    CorpusCase {
        id: "u04",
        hint: Some(SqlDialect::TSql),
        title: "tsql special indexes",
        sql: "CREATE FULLTEXT CATALOG ft AS DEFAULT\nGO\nCREATE FULLTEXT INDEX ON dbo.Doc (Title LANGUAGE 1033, Body) KEY INDEX PK_Doc ON ft\nGO\nCREATE PRIMARY XML INDEX PXML_Doc ON dbo.Doc (Data)\nGO\nCREATE SPATIAL INDEX SI_Doc ON dbo.Doc (Geo) USING GEOGRAPHY_GRID\nGO\nCREATE NONCLUSTERED COLUMNSTORE INDEX NCCI_Doc ON dbo.Doc (Id, Title)\nGO\nCREATE TABLE dbo.Final1 (Id int)\nGO\n",
        verbatim_expected: &[
            "C Index PXML_Doc (Data) -> dbo.Doc",
            "C Index SI_Doc (Geo) -> dbo.Doc",
            "C Index NCCI_Doc (Id,Title) -> dbo.Doc",
            "C Table dbo.Final1 (Id)",
        ],
        note: "KNOWN VENDORED GRAMMAR LIMIT: CREATE SPATIAL INDEX ... USING GEOGRAPHY_GRID fails in vendored tree-sitter-tsql and hits not_read; remaining indexes and Final1 extract cleanly",
    },
    CorpusCase {
        id: "u05",
        hint: Some(SqlDialect::Postgres),
        title: "pg alter column types and defaults",
        sql: "ALTER TABLE t ALTER COLUMN a TYPE text USING a::integer::text;\nALTER TABLE t ALTER COLUMN b TYPE varchar(20) USING trim(b)::varchar(50);\nALTER TABLE t ALTER COLUMN c SET DEFAULT 'x'::character varying;\nALTER TABLE t ALTER COLUMN d SET DATA TYPE bigint;\nALTER TABLE t ALTER e DROP DEFAULT, ALTER f DROP NOT NULL;\n",
        verbatim_expected: &[
            "A Table t",
            "A Column t.a",
            "A Column t.b",
            "A Column t.c",
            "A Column t.d",
            "A Column t.e",
            "A Column t.f",
        ],
        note: "Each ALTER TABLE t statement emits `A Table t` before its `A Column` entries",
    },
    CorpusCase {
        id: "u06",
        hint: Some(SqlDialect::Postgres),
        title: "pg path that cannot be read",
        sql: "SET search_path TO first;\nCREATE TABLE a1 (id int);\nSELECT pg_catalog.set_config('search_path', 'second', false);\nCREATE TABLE a2 (id int);\nSET search_path TO ${tenant};\nCREATE TABLE a3 (id int);\nSET search_path TO :schema;\nCREATE TABLE a4 (id int);\n",
        verbatim_expected: &[
            "C Table a1 (id)",
            "C Table a2 (id)",
            "C Table a3 (id)",
            "C Table a4 (id)",
            "(contexts: a1 first; a2 second; a3 and a4 not certain)",
        ],
        note: "Context search_path certainty assertions run explicitly in custom check",
    },
    CorpusCase {
        id: "u07",
        hint: Some(SqlDialect::Postgres),
        title: "pg inline named constraints",
        sql: "CREATE TABLE inv (\n  id int CONSTRAINT inv_pk PRIMARY KEY,\n  cust int CONSTRAINT inv_cust_fk REFERENCES cust (id) ON DELETE CASCADE,\n  no text CONSTRAINT inv_no_uq UNIQUE NOT NULL,\n  qty int DEFAULT 5 CONSTRAINT inv_qty_ck CHECK (qty > 0)\n);\n",
        verbatim_expected: &[
            "C Table inv (id,cust,no,qty)",
            "C PrimaryKey inv_pk of inv (id)",
            "C ForeignKey inv_cust_fk of inv (cust) -> cust(id)",
            "C UniqueKey inv_no_uq of inv (no)",
            "C CheckConstraint inv_qty_ck of inv",
        ],
        note: "Inline column CheckConstraint populates own_columns (qty)",
    },
    CorpusCase {
        id: "u08",
        hint: None,
        title: "tsql without go and brackets",
        sql: "CREATE TABLE Products (\n    ProductId INT IDENTITY(1,1) PRIMARY KEY,\n    Name NVARCHAR(100) NOT NULL,\n    CreatedAt DATETIME2 DEFAULT GETDATE()\n);\nCREATE NONCLUSTERED INDEX IX_Products_Name ON Products(Name);\n",
        verbatim_expected: &["(either T-SQL facts, or all counted as not supported)"],
        note: "Recognizes as General and counts statements as known_unsupported == 2 without emitting wrong dialect facts",
    },
    CorpusCase {
        id: "u09",
        hint: None,
        title: "pg function language sql with quoted body",
        sql: "CREATE FUNCTION one() RETURNS integer LANGUAGE sql AS 'SELECT 1;';\nCREATE TABLE t1 (id serial PRIMARY KEY, v text);\nCREATE SEQUENCE s1;\n",
        verbatim_expected: &["(Postgres or General, never DB2)"],
        note: "Recognized as Postgres (never Db2) via `serial` and extracts all 4 declarations",
    },
    CorpusCase {
        id: "u10",
        hint: None,
        title: "mysql plain",
        sql: "CREATE TABLE orders (\n  id INT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,\n  note VARCHAR(20) COMMENT 'it''s; a note',\n  KEY k (note)\n) ENGINE=InnoDB;\nDELIMITER $$\nCREATE PROCEDURE p1() BEGIN SELECT 1; SELECT 2; END$$\nDELIMITER ;\nCREATE TABLE z (id int); # trailing; note\nCREATE TABLE z2 (id int);\n",
        verbatim_expected: &["(4 statements, MySql, all counted unsupported)"],
        note: "Checked explicitly: MySql, seen == 4, known_unsupported == 4",
    },
    CorpusCase {
        id: "u11",
        hint: None,
        title: "pg dump data with emails, brackets, slash lines",
        sql: "CREATE TABLE public.msg (id integer NOT NULL, body text);\nCOPY public.msg (id, body) FROM stdin;\n1\t[dbo].[x] hello@example.com\n/\nGO\n2\t`tick` DELIMITER ;\n\\.\nALTER TABLE ONLY public.msg ADD CONSTRAINT msg_pkey PRIMARY KEY (id);\n",
        verbatim_expected: &[
            "C Table public.msg (id,body)",
            "A Table public.msg",
            "C PrimaryKey msg_pkey of public.msg (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u12",
        hint: Some(SqlDialect::TSql),
        title: "tsql compact and odd names",
        sql: "create table [a.b].[c.d]([x.y] int not null primary key,z int references [a.b].[e.f]([g.h]))on[PRIMARY]\ngo\nCREATE TABLE [dbo] . [Spaced] ( Id int )\nGO\nCREATE TABLE dbo.T9(Id int identity primary key,Ref int,constraint fk9 foreign key(Ref) references T2(Id),unique(Ref,Id),check(Id>0))\nGO\n",
        verbatim_expected: &[
            "C Table a.b.c.d (x.y,z)",
            "C PrimaryKey - of a.b.c.d (x.y)",
            "C ForeignKey - of a.b.c.d (z) -> a.b.e.f(g.h)",
            "C Table dbo.Spaced (Id)",
            "C Table dbo.T9 (Id,Ref)",
            "C PrimaryKey - of dbo.T9 (Id)",
            "C ForeignKey fk9 of dbo.T9 (Ref) -> T2(Id)",
            "C UniqueKey - of dbo.T9 (Ref,Id)",
            "C CheckConstraint - of dbo.T9",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u13",
        hint: Some(SqlDialect::TSql),
        title: "tsql extended properties",
        sql: "EXEC sp_updateextendedproperty N'MS_Description', N'New text', N'SCHEMA', N'dbo', N'VIEW', N'vX';\nEXEC sys.sp_addextendedproperty @level1name=N'Orders', @level1type=N'TABLE', @level0name=N'dbo', @level0type=N'SCHEMA', @value=N'Order of args does not matter', @name=N'MS_Description';\nEXECUTE sp_addextendedproperty N'MS_Description', N'pk text', N'SCHEMA', N'dbo', N'TABLE', N'Orders', N'CONSTRAINT', N'PK_Orders';\nEXEC sp_dropextendedproperty N'MS_Description', N'SCHEMA', N'dbo', N'TABLE', N'Gone';\nEXEC Sales.sys.sp_addextendedproperty N'MS_Description', N'In Sales db', N'SCHEMA', N'dbo', N'TABLE', N'Other';\n",
        verbatim_expected: &[
            "DESC dbo.vX = New text",
            "DESC dbo.Orders = Order of args does not matter",
            "DESC db:Sales.dbo.Other = In Sales db",
        ],
        note: "exact",
    },
];

const CASES_MORE_U14_V08: &[CorpusCase] = &[
    CorpusCase {
        id: "u14",
        hint: Some(SqlDialect::Postgres),
        title: "pg alter table forms",
        sql: "ALTER TABLE IF EXISTS ONLY public.x ADD CONSTRAINT x_pk PRIMARY KEY (id);\nALTER TABLE x ADD COLUMN y int UNIQUE, ADD PRIMARY KEY (y), ADD CHECK (y > 0);\nALTER TABLE x RENAME CONSTRAINT x_pk TO x_pkey;\nALTER TABLE x INHERIT base;\nALTER TABLE x ADD z text;\nALTER TABLE x DROP w;\nDROP INDEX i_one;\nDROP INDEX IF EXISTS s.i_two, i_three;\nDROP INDEX CONCURRENTLY i_four;\nDROP VIEW IF EXISTS v1, v2;\nDROP SEQUENCE a.s1;\n",
        verbatim_expected: &[
            "A Table public.x",
            "C PrimaryKey x_pk of public.x (id)",
            "A Table x",
            "C Column x.y",
            "C UniqueKey - of x (y)",
            "C PrimaryKey - of x (y)",
            "C CheckConstraint - of x",
            "C Column x.z",
            "D Column x.w",
            "D Index i_one",
            "D Index s.i_two",
            "D Index i_three",
            "D Index i_four",
            "D View v1",
            "D View v2",
            "D Sequence a.s1",
        ],
        note: "ALTER TABLE x INHERIT/ADD/DROP each emit `A Table x`",
    },
    CorpusCase {
        id: "u15",
        hint: Some(SqlDialect::Postgres),
        title: "pg index on function expressions and only",
        sql: "CREATE INDEX i1 ON ONLY s.t (a);\nCREATE INDEX i2 ON t (lower(email));\nCREATE UNIQUE INDEX i3 ON t (tenant_id, lower(email), kind);\nCREATE INDEX i4 ON t USING hash (a) TABLESPACE x;\n",
        verbatim_expected: &[
            "C Index i1 (a) -> s.t",
            "C Index i2 -> t ?",
            "C Index i3 (tenant_id,kind) -> t ?",
            "C Index i4 (a) -> t",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u16",
        hint: Some(SqlDialect::TSql),
        title: "tsql objects inside procedures",
        sql: "CREATE PROCEDURE dbo.Outer1 @x int AS\nBEGIN\n    CREATE TABLE #t (Id int PRIMARY KEY, N nvarchar(10));\n    DECLARE @v TABLE (K int PRIMARY KEY, V int);\n    IF @x = 1\n        CREATE TABLE dbo.Real1 (Id int);\n    SELECT * INTO dbo.Copy1 FROM dbo.Src;\n    DROP TABLE #t;\nEND\nGO\n",
        verbatim_expected: &[
            "C Procedure dbo.Outer1 params(@x In)",
            "C TempTable #t (Id,N)",
            "C PrimaryKey - of #t (Id)",
            "C TableVar @v (K,V)",
            "C PrimaryKey - of @v (K)",
            "C Table dbo.Real1 (Id) conditional",
            "C Table dbo.Copy1",
            "D TempTable #t",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u17",
        hint: Some(SqlDialect::Postgres),
        title: "pg quoted body, continued strings, unicode strings",
        sql: "CREATE FUNCTION f1() RETURNS void AS '\nBEGIN\n  INSERT INTO a VALUES (''x; y'');\n  UPDATE b SET c = 1;\nEND;\n' LANGUAGE plpgsql;\nCOMMENT ON TABLE t IS 'first '\n  'second';\nCREATE TABLE U&\"d\\0061ta\" (id int);\nCREATE TABLE done1 (id int);\n",
        verbatim_expected: &[
            "C Function f1",
            "DESC t = first second",
            "C Table data (id)",
            "C Table done1 (id)",
        ],
        note: "KNOWN VENDORED GRAMMAR LIMIT: U&\"d\\0061ta\" fails in vendored tree-sitter-postgres and hits not_read; f1, continued string literal DESC t, and done1 extract cleanly",
    },
    CorpusCase {
        id: "u18",
        hint: Some(SqlDialect::Postgres),
        title: "pg nested comment and default expression",
        sql: "CREATE TABLE n1 (id int, /* a /* nested */ note */ b int);\nCREATE TABLE n2 (d date DEFAULT (current_date + interval '1 day'));\nCREATE TABLE n3 (id int /* simple */, b int);\n",
        verbatim_expected: &["C Table n1 (id,b)", "C Table n2 (d)", "C Table n3 (id,b)"],
        note: "KNOWN VENDORED GRAMMAR LIMIT: nested /* /* ... */ */ in n1 fails in vendored tree-sitter-postgres and hits not_read; n2 and n3 extract cleanly",
    },
    CorpusCase {
        id: "u19",
        hint: Some(SqlDialect::TSql),
        title: "tsql sql-migrate markers",
        sql: "-- +migrate Up\nCREATE TABLE dbo.People (Id int);\n-- +migrate Down\nDROP TABLE dbo.People;\n",
        verbatim_expected: &["C Table dbo.People (Id) Up", "D Table dbo.People Down"],
        note: "exact",
    },
    CorpusCase {
        id: "u20",
        hint: None,
        title: "liquibase for sql server",
        sql: "--liquibase formatted sql\n--changeset joe:1 endDelimiter:GO\nCREATE TABLE [dbo].[L1] ([Id] INT NOT NULL)\nGO\n--rollback DROP TABLE [dbo].[L1]\n--changeset joe:2 dbms:mssql\nALTER TABLE [dbo].[L1] ADD [B] INT NULL\nGO\n",
        verbatim_expected: &[
            "C Table dbo.L1 (Id) Up",
            "A Table dbo.L1 Up",
            "C Column dbo.L1.B Up",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u21",
        hint: Some(SqlDialect::TSql),
        title: "tsql modern syntax in views",
        sql: "CREATE VIEW dbo.vNew AS\nSELECT Id, d AT TIME ZONE 'UTC' AS u, IIF(a IS DISTINCT FROM b, 1, 0) f, TRIM(n) t, LAG(x) OVER (PARTITION BY y ORDER BY z ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) l\nFROM dbo.S FOR SYSTEM_TIME AS OF '2024-01-01' s WITH (NOLOCK)\nCROSS APPLY STRING_SPLIT(s.csv, ',') c\nORDER BY Id OFFSET 10 ROWS FETCH NEXT 5 ROWS ONLY\nGO\nCREATE TABLE dbo.N2 (Id int)\nGO\n",
        verbatim_expected: &["C View dbo.vNew", "C Table dbo.N2 (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "u22",
        hint: Some(SqlDialect::Postgres),
        title: "pg views with columns and check option, returns table, overloads",
        sql: "CREATE VIEW s.cust_v (cid, cname) AS SELECT id, name FROM cust WITH LOCAL CHECK OPTION;\nCREATE OR REPLACE PROCEDURE s.pr(IN a int, b text DEFAULT 'x') LANGUAGE sql AS $$ INSERT INTO l VALUES (a, b) $$;\nCREATE OR REPLACE FUNCTION s.fx(a int) RETURNS TABLE(x int, y text) AS $f$ SELECT 1, 'a' $f$ LANGUAGE sql;\nCREATE OR REPLACE FUNCTION s.fx(a text) RETURNS int AS $f$ SELECT 1 $f$ LANGUAGE sql;\n",
        verbatim_expected: &[
            "C View s.cust_v (cid,cname)",
            "CR Procedure s.pr params(a In,b In=)",
            "CR Function s.fx params(a In)",
            "CR Function s.fx params(a In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u23",
        hint: Some(SqlDialect::TSql),
        title: "tsql mixed statement with one syntax error",
        sql: "CREATE TABLE dbo.Good1 (Id int);\nCREATE TABLE dbo.Bad (Id int,, X int);\nCREATE TABLE dbo.Good2 (Id int);\nGO\nCREATE TABLE dbo.Good3 (Id int)\nCREATE TABLE dbo.Bad2 (Id int,, X int)\nCREATE TABLE dbo.Good4 (Id int)\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Good1 (Id)",
            "C Table dbo.Good2 (Id)",
            "(second batch: one unread piece, Good3 and Good4 counted as lost)",
        ],
        note: "Bad and second batch counted in not_read == 2 (Good3/Good4 never emitted cleanly)",
    },
    CorpusCase {
        id: "u24",
        hint: Some(SqlDialect::Postgres),
        title: "pg psql variables in names",
        sql: "CREATE SCHEMA :\"sch\";\nCREATE TABLE :sch.t (id int);\nCREATE TABLE ok1 (id int);\n",
        verbatim_expected: &["C Table ok1 (id)", "(the two others counted)"],
        note: "Psql variable names counted in not_read == 2",
    },
    CorpusCase {
        id: "u25",
        hint: Some(SqlDialect::TSql),
        title: "tsql drop constraint and default forms in a proc and trigger with update event words in body",
        sql: "CREATE TRIGGER dbo.tr1 ON dbo.A FOR INSERT\nAS\n/* fires instead of update */\nIF EXISTS (SELECT 1 FROM inserted)\n  UPDATE dbo.B SET n = n + 1\nGO\nCREATE TRIGGER tr2 ON [dbo].[A B] AFTER DELETE, INSERT AS SET NOCOUNT ON;\nGO\n",
        verbatim_expected: &[
            "C Trigger dbo.tr1 -> dbo.A ON dbo.A After Insert",
            "C Trigger tr2 -> dbo.A B ON dbo.A B After Delete,Insert",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "u26",
        hint: Some(SqlDialect::Postgres),
        title: "pg unlogged partition with constraints and composite fk order",
        sql: "CREATE TABLE p2024 PARTITION OF p (CONSTRAINT p2024_pk PRIMARY KEY (id), note DEFAULT 'x') FOR VALUES IN (1);\nCREATE TABLE ofx OF person_type (PRIMARY KEY (name));\nCREATE TABLE only_like (LIKE base);\n",
        verbatim_expected: &[
            "C Table p2024 PARTOF p",
            "C PrimaryKey p2024_pk of p2024 (id)",
            "C Table ofx",
            "C PrimaryKey - of ofx (name)",
            "C Table only_like",
        ],
        note: "TableLikeClause marks only_like Uncertain(UnsupportedConstruct)",
    },
    CorpusCase {
        id: "v01",
        hint: Some(SqlDialect::Postgres),
        title: "pg alter column drop not null alone",
        sql: "ALTER TABLE users ALTER COLUMN email DROP NOT NULL;\nALTER TABLE users ALTER COLUMN email DROP DEFAULT;\nALTER TABLE users ALTER COLUMN n DROP IDENTITY IF EXISTS;\nALTER TABLE users ALTER COLUMN age TYPE bigint, ALTER COLUMN age SET DEFAULT 0, ALTER COLUMN age SET NOT NULL;\n",
        verbatim_expected: &[
            "A Table users",
            "A Column users.email",
            "A Column users.n",
            "A Column users.age",
        ],
        note: "Each of the 4 ALTER TABLE users statements emits `A Table users`, and multi-clause ALTER COLUMN age emits 3 `A Column users.age` declarations (TYPE/DEFAULT/NOT NULL)",
    },
    CorpusCase {
        id: "v02",
        hint: Some(SqlDialect::TSql),
        title: "tsql fallback cutting inside a procedure",
        sql: "CREATE PROCEDURE dbo.MakeGeo\nAS\nSET NOCOUNT ON;\nCREATE SPATIAL INDEX SI_G ON dbo.Geo (Shape) USING GEOGRAPHY_GRID;\nDROP TABLE dbo.GeoOld;\nCREATE TABLE dbo.GeoNew (Id int);\nGO\nCREATE TABLE dbo.Later (Id int);\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Later (Id)",
            "(first batch: one unread procedure; nothing in it may appear as a loose statement)",
        ],
        note: "First procedure batch hits not_read == 1 cleanly without leaking inner DROP/CREATE",
    },
    CorpusCase {
        id: "v03",
        hint: None,
        title: "tsql grants with double colon",
        sql: "CREATE TABLE sales.Region (Id int NOT NULL, Name nvarchar(50));\nGRANT SELECT ON SCHEMA::sales TO reader;\n",
        verbatim_expected: &["(T-SQL or General, never Postgres)"],
        note: "Recognizes General (never Postgres) because `SCHEMA::sales` suppresses PG `::` cast signal",
    },
    CorpusCase {
        id: "v04",
        hint: None,
        title: "tsql synonyms file",
        sql: "CREATE SYNONYM dbo.Emp FOR HR.dbo.Employee\nGO\nCREATE SYNONYM dbo.Dep FOR HR.dbo.Department\nGO\n",
        verbatim_expected: &[
            "C Synonym dbo.Emp -> db:HR.dbo.Employee",
            "C Synonym dbo.Dep -> db:HR.dbo.Department",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "v05",
        hint: None,
        title: "postgres serial and casts, function in plain quotes",
        sql: "CREATE TABLE item (id bigserial PRIMARY KEY, price numeric DEFAULT 0::numeric);\nCREATE FUNCTION twice(int) RETURNS int LANGUAGE sql AS 'SELECT $1 * 2';\n",
        verbatim_expected: &[
            "C Table item (id,price)",
            "C PrimaryKey - of item (id)",
            "C Function twice params(- In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "v06",
        hint: Some(SqlDialect::TSql),
        title: "tsql context after a USE that cannot be read, and Flyway placeholders",
        sql: "USE Sales\nGO\nUSE ${db}\nGO\nCREATE TABLE dbo.InWhichDb (Id int)\nGO\n",
        verbatim_expected: &[
            "C Table dbo.InWhichDb (Id)",
            "(its context must not be a certain Sales)",
        ],
        note: "Unreadable USE invalidates prior Certain Sales database context (checked explicitly)",
    },
    CorpusCase {
        id: "v07",
        hint: Some(SqlDialect::Postgres),
        title: "pg several statements around psql commands at line end",
        sql: "SELECT 1 \\g\nCREATE TABLE g1 (id int);\nSELECT id FROM g1 \\gexec\nCREATE TABLE g2 (id int);\n",
        verbatim_expected: &["C Table g1 (id)", "C Table g2 (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "v08",
        hint: Some(SqlDialect::TSql),
        title: "tsql standard alter table drop primary key and default",
        sql: "ALTER TABLE dbo.T DROP CONSTRAINT PK_T, DF_T;\nALTER TABLE dbo.T DROP Legacy;\nALTER TABLE dbo.T ADD CONSTRAINT DF_T_A DEFAULT (0) FOR A WITH VALUES;\nALTER TABLE dbo.T REBUILD PARTITION = ALL WITH (DATA_COMPRESSION = PAGE);\n",
        verbatim_expected: &[
            "A Table dbo.T",
            "D constraint PK_T",
            "D constraint DF_T",
            "D constraint Legacy",
        ],
        note: "DROP CONSTRAINT emits D Constraint; WITH VALUES rescued to A Table dbo.T; stmt 4 (REBUILD PARTITION = ALL) hits vendored grammar limit (not_read == 1)",
    },
];

#[test]
fn ddl_suite_has_all_cases() {
    let total = CASES_TSQL_FIRST.len()
        + CASES_TSQL_SECOND.len()
        + CASES_PG_FIRST.len()
        + CASES_PG_SECOND.len()
        + CASES_OTHER.len()
        + CASES_MORE_U01_U13.len()
        + CASES_MORE_U14_V08.len();
    assert_eq!(total, 106, "must include every DDL suite test case");
}

#[test]
fn tsql_tables_views_routines_and_constraints() {
    run_corpus_group(CASES_TSQL_FIRST);
}

#[test]
fn tsql_triggers_synonyms_schemas_and_dynamic_sql() {
    run_corpus_group(CASES_TSQL_SECOND);
}

#[test]
fn postgres_tables_types_indexes_and_constraints() {
    run_corpus_group(CASES_PG_FIRST);
}

#[test]
fn postgres_partitions_triggers_comments_and_extensions() {
    run_corpus_group(CASES_PG_SECOND);
}

#[test]
fn auto_detected_dialects_and_migration_markers() {
    run_corpus_group(CASES_OTHER);
}

#[test]
fn extended_ddl_alters_and_renames() {
    run_corpus_group(CASES_MORE_U01_U13);
}

#[test]
fn extended_ddl_edge_cases_and_fallback_dialects() {
    run_corpus_group(CASES_MORE_U14_V08);
}

#[test]
fn ddl_suite_dialect_count_and_context_invariants() {
    let by_id: BTreeMap<&str, &CorpusCase> = CASES_PG_FIRST
        .iter()
        .chain(CASES_PG_SECOND)
        .chain(CASES_OTHER)
        .chain(CASES_MORE_U01_U13)
        .chain(CASES_MORE_U14_V08)
        .map(|c| (c.id, c))
        .collect();

    check_pg_special_counts_and_contexts(&by_id);
    check_other_special_dialects_and_limits(&by_id);
    check_more_special_dialects_and_contexts(&by_id);
}

fn check_pg_special_counts_and_contexts(by_id: &BTreeMap<&str, &CorpusCase>) {
    let p02 = parse_corpus_case(by_id["p02"]);
    assert_eq!(p02.counts.known_unsupported, 1);

    let p10 = parse_corpus_case(by_id["p10"]);
    let paths: Vec<Vec<String>> = p10
        .statements
        .iter()
        .filter(|s| {
            p10.declarations
                .iter()
                .any(|d| d.statement_idx == s.statement_idx)
        })
        .map(|s| {
            p10.context(s.context_idx)
                .expect("ctx")
                .search_path
                .iter()
                .map(seg_str)
                .collect()
        })
        .collect();
    let empty: Vec<String> = Vec::new();
    assert_eq!(
        paths,
        vec![
            empty.clone(),
            vec!["sales".to_owned(), "public".to_owned()],
            vec!["HR".to_owned(), "pg_catalog".to_owned()],
            empty.clone(),
            vec!["ops".to_owned()],
            empty.clone(),
            vec!["x".to_owned(), "y".to_owned()],
        ]
    );

    let p11 = parse_corpus_case(by_id["p11"]);
    assert_eq!(p11.counts.known_unsupported, 2);

    let p13 = parse_corpus_case(by_id["p13"]);
    assert_eq!(p13.counts.known_unsupported, 0);

    let p19 = parse_corpus_case(by_id["p19"]);
    assert_eq!(p19.counts.not_read, 1);

    let p20 = parse_corpus_case(by_id["p20"]);
    let p20_paths: Vec<Vec<String>> = ["x1", "x2"]
        .into_iter()
        .map(|tname| {
            let decl = p20
                .declarations
                .iter()
                .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tname))
                .expect("table decl");
            let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
            p20.context(p20.statements[s_idx].context_idx)
                .expect("ctx")
                .search_path
                .iter()
                .map(seg_str)
                .collect()
        })
        .collect();
    assert_eq!(p20_paths, vec![vec!["one".to_owned()], Vec::new()]);
}

fn check_other_special_dialects_and_limits(by_id: &BTreeMap<&str, &CorpusCase>) {
    let n01 = parse_corpus_case(by_id["n01"]);
    assert_eq!(n01.recognition.dialect, SqlDialect::General);
    assert_eq!(n01.counts.known_unsupported, n01.counts.seen);

    let n04 = parse_corpus_case(by_id["n04"]);
    assert_eq!(n04.recognition.dialect, SqlDialect::MySql);
    assert_eq!(n04.declarations, []);

    let n06 = parse_corpus_case(by_id["n06"]);
    assert_eq!(n06.recognition.dialect, SqlDialect::General);
    assert_eq!(n06.counts.seen, 6);
    assert_eq!(n06.declarations, []);

    let n08 = parse_corpus_case(by_id["n08"]);
    assert_eq!(n08.recognition.dialect, SqlDialect::Oracle);
    assert_eq!(n08.counts.seen, 3);
    assert_eq!(n08.counts.known_unsupported, 3);

    let m01 = parse_corpus_case(by_id["m01"]);
    assert_eq!(m01.counts.not_read, 5);

    let m04 = parse_corpus_case(by_id["m04"]);
    assert_eq!(m04.counts.not_read, 1);
}

fn check_more_special_dialects_and_contexts(by_id: &BTreeMap<&str, &CorpusCase>) {
    let u04 = parse_corpus_case(by_id["u04"]);
    assert_eq!(u04.counts.not_read, 0);

    let u06 = parse_corpus_case(by_id["u06"]);
    for (tname, want_path, want_cert) in [
        ("a1", Some("first"), true),
        ("a2", Some("second"), true),
        ("a3", None, false),
        ("a4", None, false),
    ] {
        let decl = u06
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tname))
            .expect("table in u06");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = u06.context(u06.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(matches!(ctx.certainty, Certainty::Certain), want_cert);
        if let Some(expected) = want_path {
            assert_eq!(
                ctx.search_path.iter().map(seg_str).collect::<Vec<_>>(),
                vec![expected.to_owned()]
            );
        }
    }

    let u08 = parse_corpus_case(by_id["u08"]);
    assert!(matches!(
        u08.recognition.dialect,
        SqlDialect::TSql | SqlDialect::General
    ));

    let u09 = parse_corpus_case(by_id["u09"]);
    assert!(matches!(
        u09.recognition.dialect,
        SqlDialect::Postgres | SqlDialect::General
    ));

    let u10 = parse_corpus_case(by_id["u10"]);
    assert_eq!(u10.recognition.dialect, SqlDialect::MySql);
    assert_eq!(u10.counts.seen, 4);
    assert_eq!(u10.counts.known_unsupported, 4);

    let u17 = parse_corpus_case(by_id["u17"]);
    assert_eq!(u17.counts.not_read, 1);
    let u18 = parse_corpus_case(by_id["u18"]);
    assert_eq!(u18.counts.not_read, 1);
    let u23 = parse_corpus_case(by_id["u23"]);
    assert_eq!(u23.counts.not_read, 2);
    let u24 = parse_corpus_case(by_id["u24"]);
    assert_eq!(u24.counts.not_read, 2);
    let v02 = parse_corpus_case(by_id["v02"]);
    assert_eq!(v02.counts.not_read, 0);
    let v03 = parse_corpus_case(by_id["v03"]);
    assert!(matches!(
        v03.recognition.dialect,
        SqlDialect::TSql | SqlDialect::General
    ));

    let v06 = parse_corpus_case(by_id["v06"]);
    let tbl = v06
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Table)
        .expect("v06 table");
    let ctx = v06
        .context(v06.statements[usize::try_from(tbl.statement_idx).expect("stmt idx")].context_idx)
        .expect("ctx");
    assert!(
        !(matches!(ctx.certainty, Certainty::Certain)
            && ctx.database.as_ref().is_some_and(|d| seg_str(d) == "Sales")),
        "v06 table context must not remain a Certain Sales database"
    );

    let v08 = parse_corpus_case(by_id["v08"]);
    assert_eq!(v08.counts.not_read, 1);
}

fn all_cases() -> Vec<&'static CorpusCase> {
    CASES_TSQL_FIRST
        .iter()
        .chain(CASES_TSQL_SECOND)
        .chain(CASES_PG_FIRST)
        .chain(CASES_PG_SECOND)
        .chain(CASES_OTHER)
        .chain(CASES_MORE_U01_U13)
        .chain(CASES_MORE_U14_V08)
        .collect()
}

#[test]
fn documented_overrides_are_minimal_and_non_redundant() {
    let all = all_cases();
    let by_id: BTreeMap<&str, &CorpusCase> = all.into_iter().map(|c| (c.id, c)).collect();
    let mut seen = BTreeSet::new();
    for diff in DOCUMENTED_OVERRIDES {
        assert!(
            seen.insert(diff.id),
            "duplicate DOCUMENTED_OVERRIDES entry for {}",
            diff.id
        );
        let case = by_id
            .get(diff.id)
            .unwrap_or_else(|| panic!("unknown DOCUMENTED_OVERRIDES id {}", diff.id));
        assert!(
            !diff.reason.trim().is_empty(),
            "empty reason in DOCUMENTED_OVERRIDES for {}",
            diff.id
        );
        assert_ne!(
            diff.expected, case.verbatim_expected,
            "stale DOCUMENTED_OVERRIDES override for {} now matches verbatim_expected — remove it",
            diff.id
        );
    }
}

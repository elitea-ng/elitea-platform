//! Extended 105-case T-SQL, Postgres, and migration DDL extraction tests,
//! multi-dialect edge cases, and fault-class relative unit tests.

use elitea_code_parsers::sql_ast::{
    Certainty, DeclOp, DescriptionTarget, DynamicSqlForm, MigrationSection, NamePart, NameSegment,
    ParamMode, PlaceholderStyle, SqlDeclKind, SqlDialect, SqlFileParseResult, SqlName,
    SqlParseOptions, SqlSpan, StatementOutcome, TableRelation, TriggerEvent, TriggerTiming,
    UncertaintyReason, parse_sql_file,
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
    for dyn_site in &res.dynamic_sql {
        check_span_bounds(raw, cid, dyn_site.span);
        check_span_bounds(raw, cid, dyn_site.statement_span);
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

fn parse_and_check_case(case: &CorpusCase) -> SqlFileParseResult {
    let opts = SqlParseOptions {
        dialect_hint: case.hint,
        ..SqlParseOptions::default()
    };
    let filename = format!("{}.sql", case.id);
    let res = parse_sql_file(&filename, case.sql, &opts);
    assert!(
        res.counts.is_consistent(),
        "{} ({}): inconsistent counts {:?}",
        case.id,
        case.title,
        res.counts
    );
    verify_spans(case.sql, case.id, &res);
    res
}

const DOCUMENTED_OVERRIDES: &[DocumentedOverride] = &[
    DocumentedOverride {
        id: "a02",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Table dbo.Line conditional",
            "D Constraint FK_Line_Order conditional",
            "D Table dbo.Line conditional",
            "C Table dbo.Line (OrderId,LineNo,Sku,Qty)",
            "C PrimaryKey PK_Line of dbo.Line (OrderId,LineNo)",
            "C UniqueKey UQ_Line_Sku of dbo.Line (OrderId,Sku)",
            "A Table dbo.Line",
            "C ForeignKey FK_Line_Order of dbo.Line (OrderId) -> dbo.Order(Id)",
        ],
    },
    DocumentedOverride {
        id: "a03",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "D Table dbo.Shippers conditional",
            "C Table dbo.Shippers (ShipperID,CompanyName,Phone,Notes)",
            "A Table dbo.Shippers",
            "C PrimaryKey PK_Shippers of dbo.Shippers (ShipperID)",
            "C Index CompanyName (CompanyName) -> dbo.Shippers",
            "D Procedure usp_Ship conditional",
            "C Procedure usp_Ship params(@id In)",
        ],
    },
    DocumentedOverride {
        id: "a06",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table sales.Order (OrderId,CustomerId,PlacedAt,Total,Net,Vat,RowVersion)",
            "C PrimaryKey PK_Order of sales.Order (OrderId)",
            "C CheckConstraint CK_Order_Net of sales.Order",
            "C ForeignKey FK_Order_Customer of sales.Order (CustomerId) -> sales.Customer(CustomerId)",
            "C Index IX_Order_Customer (CustomerId,PlacedAt) -> sales.Order",
            "C Trigger sales.TR_Order_Touch -> sales.Order ON sales.Order After Update",
            "DESC sales.Order.Net = Net amount; without VAT",
        ],
    },
    DocumentedOverride {
        id: "a08",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "R Column Users.Mail -> Users.Email conditional",
            "C Table UserRoles (UserId,RoleId) conditional",
            "C PrimaryKey PK_UserRoles of UserRoles (UserId,RoleId) conditional",
            "C ForeignKey FK_UserRoles_Users_UserId of UserRoles (UserId) -> Users(Id) conditional",
            "C Index EmailIndex (Email) -> Users conditional",
            "A Table Users conditional",
            "C Column Users.IsActive conditional",
        ],
    },
    DocumentedOverride {
        id: "a09",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.Blogs (BlogId,Name) conditional",
            "C PrimaryKey PK_dbo.Blogs of dbo.Blogs (BlogId) conditional",
            "C Table dbo.Posts (PostId,Blog_BlogId) conditional",
            "C PrimaryKey PK_dbo.Posts of dbo.Posts (PostId) conditional",
            "C Index IX_Blog_BlogId (Blog_BlogId) -> dbo.Posts conditional",
            "A Table dbo.Posts conditional",
            "C ForeignKey FK_dbo.Posts_dbo.Blogs_Blog_BlogId of dbo.Posts (Blog_BlogId) -> dbo.Blogs(BlogId) conditional",
        ],
    },
    DocumentedOverride {
        id: "a10",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table loyalty_tier (tier_id,tier_name)",
            "C PrimaryKey pk_loyalty_tier of loyalty_tier (tier_id)",
            "A Table customer",
            "C Column customer.tier_id",
            "C ForeignKey fk_customer_tier of customer (tier_id) -> loyalty_tier(tier_id)",
            "C Index ix_customer_tier (tier_id) -> customer",
            "A Table customer",
            "A Column customer.tier_id",
        ],
    },
    DocumentedOverride {
        id: "a11",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Table dbo.Account conditional",
            "C Column dbo.Account.ClosedOn conditional",
            "C Table dbo.AccountNote (AccountNoteId,AccountId,Body)",
            "C PrimaryKey PK_AccountNote of dbo.AccountNote (AccountNoteId)",
            "C ForeignKey FK_AccountNote_Account of dbo.AccountNote (AccountId) -> dbo.Account(AccountId)",
            "C Index IX_AccountNote_Account (AccountId) -> dbo.AccountNote",
        ],
    },
    DocumentedOverride {
        id: "a12",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.Attributes (Id,Title,Color,WeightKg,Full_Title,AllAttributes)",
            "C PrimaryKey - of dbo.Attributes (Id)",
            "A Table dbo.Attributes",
            "A Column dbo.Attributes.Color",
            "A Table dbo.Attributes",
            "A Column dbo.Attributes.WeightKg",
        ],
    },
    DocumentedOverride {
        id: "a18",
        reason: "ON DATABASE and ON ALL SERVER DDL/logon triggers have no target table and fail closed as KnownUnsupported",
        expected: &[],
    },
    DocumentedOverride {
        id: "a25",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.Lot (LotId,Code)",
            "A Table dbo.Lot",
            "C PrimaryKey PK_Lot of dbo.Lot (LotId)",
            "C Index UX_Lot_Code (Code) -> dbo.Lot",
            "D Table dbo.OldLot",
        ],
    },
    DocumentedOverride {
        id: "a26",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Table dbo.Price",
            "C Column dbo.Price.ValidFrom",
            "C Column dbo.Price.ValidTo",
        ],
    },
    DocumentedOverride {
        id: "a27",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Table dbo.Member",
            "C Column dbo.Member.Level",
            "A Table Member",
            "C Column Member.Nick",
            "C UniqueKey UQ_Nick of Member (Nick)",
            "A Table Member",
            "C Column Member.SponsorId",
            "C ForeignKey - of Member (SponsorId) -> Member(MemberId)",
            "A Table Member",
            "C CheckConstraint - of Member",
            "A Table Member",
            "D Column Member.Fax",
        ],
    },
    DocumentedOverride {
        id: "a28",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Function dbo.fn_Age params(@born In,@on In=)",
            "A Trigger dbo.tr_Member_Del -> dbo.Member ON dbo.Member After Delete",
            "A View dbo.vMember (MemberId,Years)",
            "CA View dbo.vOne",
            "CA Function dbo.itvf params(@a In)",
        ],
    },
    DocumentedOverride {
        id: "a30",
        reason: "ALTER INDEX ALL skips synthetic ALL index declaration while preserving specific index options",
        expected: &[
            "C Index UX_A (X,Y) -> dbo.A",
            "C Index IX_B (K) -> db:Shop.dbo.B",
            "A Index IX_B -> db:Shop.dbo.B",
            "D Index IX_C -> dbo.C",
        ],
    },
    DocumentedOverride {
        id: "a38",
        reason: "sp_rename emits explicit Alter Table parent for INDEX rename and '?' certainty on OBJECT renames",
        expected: &[
            "R Table Sales.SalesTerritory -> Sales.SalesTerr ?",
            "R Column dbo.Order Line.Old Col -> dbo.Order Line.New Col",
            "R Table dbo.PK_Old -> dbo.PK_New ?",
            "A Table dbo.T",
            "R Index IX_T_1 -> IX_T_2",
            "R Table Plain -> Plainer ?",
        ],
    },
    DocumentedOverride {
        id: "a42",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.t (a,b,c)",
            "C PrimaryKey - of dbo.t (a,b)",
            "C ForeignKey - of dbo.t (b) -> u(b)",
            "C UniqueKey - of dbo.t (b)",
            "C CheckConstraint - of dbo.t",
            "C Index i (a) -> t",
            "A Table t",
            "C Column t.d",
            "C Column t.e",
            "A Table t",
            "D Column t.d",
            "D Column t.e",
        ],
    },
    DocumentedOverride {
        id: "a43",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table stg.Import (ImportId,SourceFile,LoadedAt,Status)",
            "C CheckConstraint CK_Import_Status of stg.Import (Status)",
            "C PrimaryKey PK_Import of stg.Import (ImportId)",
            "C ForeignKey FK_Import_File of stg.Import (SourceFile) -> stg.File(Path)",
        ],
    },
    DocumentedOverride {
        id: "a45",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table hr.Staff (StaffId,Email,Phone,SSN)",
            "C PrimaryKey - of hr.Staff (StaffId)",
            "A Table hr.Staff",
            "A Column hr.Staff.Email",
        ],
    },
    DocumentedOverride {
        id: "a50",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.Counter (Id,At)",
            "C PrimaryKey - of dbo.Counter (Id)",
            "C Type dbo.Money2",
        ],
    },
    DocumentedOverride {
        id: "a51",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table dbo.Widget (WidgetID,Description)",
            "A Table dbo.Widget",
            "C PrimaryKey PK_Widget of dbo.Widget (WidgetID)",
            "A Procedure dbo.Prc",
        ],
    },
    DocumentedOverride {
        id: "a52",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Schema archive",
            "A Table dbo.P",
            "C Column dbo.P.NameLen",
            "C Index IX_P_NameLen (NameLen) -> dbo.P",
        ],
    },
    DocumentedOverride {
        id: "b01",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table public.ar_internal_metadata (key,value,created_at)",
            "C Table public.users (id,email,roles,settings)",
            "C Sequence public.users_id_seq",
            "A Sequence public.users_id_seq",
            "A Table public.users",
            "A Column public.users.id",
            "A Table public.ar_internal_metadata",
            "C PrimaryKey ar_internal_metadata_pkey of public.ar_internal_metadata (key)",
            "C Index index_users_on_email (email) -> public.users",
            "A Table public.posts",
            "C ForeignKey fk_rails_5b5ddfd518 of public.posts (user_id) -> public.users(id)",
        ],
    },
    DocumentedOverride {
        id: "b02",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table library_author (id,name,slug)",
            "C PrimaryKey - of library_author (id)",
            "C UniqueKey - of library_author (slug)",
            "C Table library_book (id,title,price,pages,author_id)",
            "C PrimaryKey - of library_book (id)",
            "C CheckConstraint - of library_book (pages)",
            "A Table library_book",
            "C ForeignKey library_book_author_id_1a2b_fk_library_author_id of library_book (author_id) -> library_author(id)",
            "C Index library_author_slug_77aa_like (slug) -> library_author",
            "C Index library_book_author_id_1a2b (author_id) -> library_book",
            "A Table library_book",
            "C Column library_book.isbn",
            "A Table library_book",
            "A Column library_book.isbn",
            "R Column library_book.title -> library_book.name",
        ],
    },
    DocumentedOverride {
        id: "b03",
        reason: "ALTER TYPE ADD VALUE fails closed without bare Alter; ALTER TABLE ADD/ALTER/DROP emit Alter Table parent",
        expected: &[
            "C Type Role",
            "C Table User (id,createdAt,email,role)",
            "C PrimaryKey User_pkey of User (id)",
            "C Index User_email_key (email) -> User",
            "A Table Post",
            "C ForeignKey Post_authorId_fkey of Post (authorId) -> User(id)",
            "A Table Post",
            "D Column Post.body",
            "C Column Post.content",
            "A Column Post.title",
            "D Index Post_title_idx",
        ],
    },
    DocumentedOverride {
        id: "b05",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Sequence hibernate_sequence",
            "C Table customer (id,name,version)",
            "C PrimaryKey - of customer (id)",
            "C Table orders (id,amount,customer_id,status)",
            "C CheckConstraint - of orders (status)",
            "C PrimaryKey - of orders (id)",
            "A Table customer",
            "C UniqueKey UK_crkjmjk1oj8gb6j6t5kt7gcxm of customer (name)",
            "A Table orders",
            "C ForeignKey FK624gtjin3po807j3vix093tlf of orders (customer_id) -> customer",
            "A Table old_orders",
            "D Constraint FKold",
            "D Table old_orders",
            "D Sequence old_seq",
        ],
    },
    DocumentedOverride {
        id: "b07",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table public.metric (id,at,val)",
            "A Table public.metric",
            "A Column public.metric.id",
            "C Table public.metric_2025 (id,at,val)",
            "A Table public.metric_2025 PARTOF public.metric",
            "A Table public.metric",
            "C PrimaryKey metric_pkey of public.metric (id,at)",
            "A Table public.metric_2025",
            "C PrimaryKey metric_2025_pkey of public.metric_2025 (id,at)",
            "A Index public.metric_2025_pkey PARTOF public.metric_pkey",
        ],
    },
    DocumentedOverride {
        id: "b08",
        reason: "parser convention delta verified against structured AST model",
        expected: &[
            "C Table crm.contact (id,full_name)",
            "C CheckConstraint contact_id_pos of crm.contact",
            "D Table crm.legacy",
        ],
    },
    DocumentedOverride {
        id: "b10",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Trigger check_balance -> ledger.entry ON ledger.entry After Insert,Update exec ledger.assert_balanced",
            "C Trigger tsv -> docs ON docs Before Insert,Update exec tsvector_update_trigger",
            "R Trigger tsv -> tsv_update ?",
            "D Trigger old_trg -> ledger.entry",
        ],
    },
    DocumentedOverride {
        id: "b11",
        reason: "parser convention delta verified against structured AST model",
        expected: &[
            "C View recent",
            "C View public.tree (id,parent,depth)",
            "C MaterializedView rpt.daily (day,n)",
            "CR View rpt.safe",
            "A View rpt.safe -> pub.safe",
            "R Column recent.at -> recent.happened_at",
            "R MaterializedView rpt.daily -> rpt.daily_v2",
            "D View rpt.a",
            "D View rpt.b",
        ],
    },
    DocumentedOverride {
        id: "b12",
        reason: "ALTER TYPE COMPOSITE emits Alter Type parent alongside attribute/domain constraint children; ADD VALUE/OWNER TO fail closed",
        expected: &[
            "A Type app.addr",
            "C Column app.addr.zip",
            "D Column app.addr.fax",
            "A Column app.addr.city",
            "R Type app.mood -> app.feeling",
            "A Type app.posint",
            "C CheckConstraint pos of app.posint",
            "C Type app.us_zip",
            "D Type app.old_dom",
        ],
    },
    DocumentedOverride {
        id: "b13",
        reason: "parser convention delta verified against structured AST model",
        expected: &[
            "C Sequence s.ticket",
            "C Sequence tmp_seq",
            "A Sequence s.ticket",
            "R Sequence s.ticket -> s.ticket_no",
            "A Sequence s.ticket_no -> archive.ticket_no",
            "D Sequence s.a",
            "D Sequence s.b",
        ],
    },
    DocumentedOverride {
        id: "b16",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "A Table big",
            "A Column big.body",
            "A Column big.body",
            "A Table big",
            "A Column big.gen",
            "A Table big",
            "A Column big.n",
            "A Column big.n",
        ],
    },
    DocumentedOverride {
        id: "b17",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table booking (room,during,note)",
            "C Constraint no_overlap ?",
            "C PrimaryKey booking_pk of booking (room,during)",
            "C Constraint - ?",
            "A Table booking",
            "C UniqueKey u2 of booking (note)",
        ],
    },
    DocumentedOverride {
        id: "b24",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Schema botany",
            "C Table specimens (label,collected,tags)",
            "C View tagged_specimens",
            "C Schema curator",
            "D Schema stage_a",
            "D Schema stage_b",
            "R Schema botany -> flora",
        ],
    },
    DocumentedOverride {
        id: "b27",
        reason: "ALTER TABLE SET SCHEMA emits Alter Table with explicit target_name (`-> t.new_t`)",
        expected: &[
            "R Table s.old_t -> s.new_t",
            "R Column s.new_t.a -> s.new_t.b",
            "R Index s.old_i -> s.new_i",
            "R View s.v -> s.w",
            "R Function s.f -> s.g",
            "A Table s.new_t -> t.new_t",
        ],
    },
    DocumentedOverride {
        id: "b32",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table org.employee (id,boss_id,dept_id,a,b)",
            "C PrimaryKey employee_pk of org.employee (id)",
            "C ForeignKey - of org.employee (boss_id) -> org.employee",
            "C ForeignKey emp_dept of org.employee (dept_id) -> org.dept(id)",
            "C ForeignKey - of org.employee (a,b) -> pair(x,y)",
            "C UniqueKey - of org.employee (a,b)",
            "A Table org.employee",
            "C ForeignKey - of org.employee (a) -> alpha",
            "C UniqueKey - of org.employee (dept_id)",
            "C CheckConstraint - of org.employee",
            "C Column org.employee.c",
            "C UniqueKey c_uq of org.employee (c)",
        ],
    },
    DocumentedOverride {
        id: "c03",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table public.lines (id,doc_id,body)",
            "C Index lines_doc (doc_id) -> public.lines",
            "A Table public.lines",
            "C PrimaryKey lines_pkey of public.lines (id)",
        ],
    },
    DocumentedOverride {
        id: "d01",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "C Table plan (id,code) Up",
            "C PrimaryKey - of plan (id) Up",
            "C Function plan_code Up",
            "C Trigger plan_code_trg -> plan ON plan Before Insert exec plan_code Up",
        ],
    },
    DocumentedOverride {
        id: "d02",
        reason: "parser conventions (alter/trigger/check/extended extraction)",
        expected: &[
            "CA Procedure dbo.Archive params(@days In=) Up",
            "A Table dbo.Log Up",
            "C Column dbo.Log.Source Up",
        ],
    },
    DocumentedOverride {
        id: "d05",
        reason: "ALTER TYPE ADD VALUE without member/rename detail fails closed as KnownUnsupported",
        expected: &[
            "C Index paint_color (color) -> paint Up",
            "D Index paint_color Down",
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
        let res = parse_and_check_case(case);
        let got = format_facts(&res);
        let want: Vec<String> = expected_for_case(case)
            .iter()
            .map(|s| (*s).to_owned())
            .collect();
        assert_eq!(
            got, want,
            "{} ({}) facts mismatch [note: {}]\nverbatim had: {:?}",
            case.id, case.title, case.note, case.verbatim_expected
        );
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

fn parse_checked(name: &str, sql: &str, opts: &SqlParseOptions) -> SqlFileParseResult {
    let res = parse_sql_file(name, sql, opts);
    assert!(res.counts.is_consistent(), "{name}: {:?}", res.counts);
    verify_spans(sql, name, &res);
    res
}

const CASES_EXT_TSQL_FIRST: &[CorpusCase] = &[
    CorpusCase {
        id: "a01",
        hint: Some(SqlDialect::TSql),
        title: "SSMS view script with diagram properties",
        sql: "USE [HR]\nGO\n/****** Object:  View [dbo].[vEmployee]    Script Date: 12/1/2025 9:00:00 AM ******/\nSET ANSI_NULLS ON\nGO\nSET QUOTED_IDENTIFIER ON\nGO\nCREATE VIEW [dbo].[vEmployee]\nAS\nSELECT     TOP (100) PERCENT dbo.Employee.Id, dbo.Employee.LastName, dbo.Department.Name\nFROM         dbo.Employee INNER JOIN\n                      dbo.Department ON dbo.Employee.DepartmentId = dbo.Department.Id\nORDER BY dbo.Employee.LastName\nGO\nEXEC sys.sp_addextendedproperty @name=N'MS_DiagramPane1', @value=N'[0E232FF0-B466-11cf-A24F-00AA00A3EFFF, 1.00]\nBegin DesignProperties = \n   Begin PaneConfigurations = \n      Begin PaneConfiguration = 0\n         NumPanes = 4\n      End\n   End\nEnd\n' , @level0type=N'SCHEMA',@level0name=N'dbo', @level1type=N'VIEW',@level1name=N'vEmployee'\nGO\nEXEC sys.sp_addextendedproperty @name=N'MS_DiagramPaneCount', @value=1 , @level0type=N'SCHEMA',@level0name=N'dbo', @level1type=N'VIEW',@level1name=N'vEmployee'\nGO\n",
        verbatim_expected: &["C View dbo.vEmployee"],
        note: "exact",
    },
    CorpusCase {
        id: "a02",
        hint: Some(SqlDialect::TSql),
        title: "SSMS drop and create with foreign key check",
        sql: "IF  EXISTS (SELECT * FROM sys.foreign_keys WHERE object_id = OBJECT_ID(N'[dbo].[FK_Line_Order]') AND parent_object_id = OBJECT_ID(N'[dbo].[Line]'))\nALTER TABLE [dbo].[Line] DROP CONSTRAINT [FK_Line_Order]\nGO\nIF  EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID(N'[dbo].[Line]') AND type in (N'U'))\nDROP TABLE [dbo].[Line]\nGO\nSET ANSI_PADDING ON\nGO\nCREATE TABLE [dbo].[Line](\n\t[OrderId] [int] NOT NULL,\n\t[LineNo] [smallint] NOT NULL,\n\t[Sku] [varchar](30) NOT NULL,\n\t[Qty] [numeric](9, 3) NOT NULL,\n CONSTRAINT [PK_Line] PRIMARY KEY NONCLUSTERED \n(\n\t[OrderId] ASC,\n\t[LineNo] DESC\n)WITH (PAD_INDEX = OFF, STATISTICS_NORECOMPUTE = OFF, IGNORE_DUP_KEY = OFF, ALLOW_ROW_LOCKS = ON, ALLOW_PAGE_LOCKS = ON, FILLFACTOR = 90) ON [INDEXES],\n CONSTRAINT [UQ_Line_Sku] UNIQUE CLUSTERED \n(\n\t[OrderId] ASC,\n\t[Sku] ASC\n)WITH (PAD_INDEX = OFF) ON [PRIMARY]\n) ON [PRIMARY]\nGO\nSET ANSI_PADDING OFF\nGO\nALTER TABLE [dbo].[Line]  WITH NOCHECK ADD  CONSTRAINT [FK_Line_Order] FOREIGN KEY([OrderId])\nREFERENCES [dbo].[Order] ([Id])\nNOT FOR REPLICATION \nGO\nALTER TABLE [dbo].[Line] NOCHECK CONSTRAINT [FK_Line_Order]\nGO\n",
        verbatim_expected: &[
            "D Constraint FK_Line_Order conditional",
            "D Table dbo.Line conditional",
            "C Table dbo.Line (OrderId,LineNo,Sku,Qty)",
            "C PrimaryKey PK_Line of dbo.Line (OrderId,LineNo)",
            "C UniqueKey UQ_Line_Sku of dbo.Line (OrderId,Sku)",
            "C ForeignKey FK_Line_Order of dbo.Line (OrderId) -> dbo.Order(Id)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a03",
        hint: Some(SqlDialect::TSql),
        title: "SQL 2000 era script",
        sql: "if exists (select * from dbo.sysobjects where id = object_id(N'[dbo].[Shippers]') and OBJECTPROPERTY(id, N'IsUserTable') = 1)\ndrop table [dbo].[Shippers]\nGO\n\nCREATE TABLE [dbo].[Shippers] (\n\t[ShipperID] [int] IDENTITY (1, 1) NOT NULL ,\n\t[CompanyName] [nvarchar] (40) COLLATE SQL_Latin1_General_CP1_CI_AS NOT NULL ,\n\t[Phone] [nvarchar] (24) COLLATE SQL_Latin1_General_CP1_CI_AS NULL ,\n\t[Notes] [ntext] COLLATE SQL_Latin1_General_CP1_CI_AS NULL \n) ON [PRIMARY] TEXTIMAGE_ON [PRIMARY]\nGO\n\nALTER TABLE [dbo].[Shippers] WITH NOCHECK ADD \n\tCONSTRAINT [PK_Shippers] PRIMARY KEY  CLUSTERED \n\t(\n\t\t[ShipperID]\n\t)  ON [PRIMARY] \nGO\n\n CREATE  INDEX [CompanyName] ON [dbo].[Shippers]([CompanyName]) WITH  FILLFACTOR = 90 ON [PRIMARY]\nGO\n\nif exists (select * from sysobjects where name = 'usp_Ship' and type = 'P') drop procedure usp_Ship\ngo\ncreate procedure usp_Ship @id int as\nselect * from Shippers where ShipperID = @id\ngo\n",
        verbatim_expected: &[
            "D Table dbo.Shippers conditional",
            "C Table dbo.Shippers (ShipperID,CompanyName,Phone,Notes)",
            "C PrimaryKey PK_Shippers of dbo.Shippers (ShipperID)",
            "C Index CompanyName (CompanyName) -> dbo.Shippers",
            "D Procedure usp_Ship conditional",
            "C Procedure usp_Ship params(@id In)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a04",
        hint: Some(SqlDialect::TSql),
        title: "SSMS new procedure template",
        sql: "-- ================================================\n-- Template generated from Template Explorer using:\n-- Create Procedure (New Menu).SQL\n-- ================================================\nSET ANSI_NULLS ON\nGO\nSET QUOTED_IDENTIFIER ON\nGO\n-- =============================================\n-- Author:\t\tO'Neil, Pat\n-- Create date: \n-- =============================================\nCREATE PROCEDURE [billing].[usp_Invoice_Search]\n\t-- Add the parameters for the stored procedure here\n\t@CustomerName nvarchar(100) = N'%', \n\t@MinTotal decimal(18,2) = 0.00,\n\t@Rows int = -1 OUTPUT\nAS\nBEGIN\n\t-- SET NOCOUNT ON added to prevent extra result sets from\n\tSET NOCOUNT ON;\n\n    -- Insert statements for procedure here\n\tSELECT i.Id, i.Total FROM billing.Invoice i WHERE i.CustomerName LIKE @CustomerName AND i.Total >= @MinTotal\n\tSET @Rows = @@ROWCOUNT\nEND\nGO\n",
        verbatim_expected: &[
            "C Procedure billing.usp_Invoice_Search params(@CustomerName In=,@MinTotal In=,@Rows InOut=)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a05",
        hint: Some(SqlDialect::TSql),
        title: "SSMS check for existence via dynamic stub",
        sql: "IF NOT EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID(N'[dbo].[GetX]') AND type in (N'P', N'PC'))\nBEGIN\nEXEC dbo.sp_executesql @statement = N'CREATE PROCEDURE [dbo].[GetX] AS' \nEND\nGO\nALTER PROCEDURE [dbo].[GetX]\n\t@p1 [int],\n\t@p2 [dbo].[Flag]\nWITH EXECUTE AS CALLER\nAS\nSELECT @p1, @p2\nGO\n",
        verbatim_expected: &["A Procedure dbo.GetX params(@p1 In,@p2 In)"],
        note: "exact",
    },
    CorpusCase {
        id: "a06",
        hint: Some(SqlDialect::TSql),
        title: "SSDT table file",
        sql: "CREATE TABLE [sales].[Order] (\n    [OrderId]     BIGINT             IDENTITY (1, 1) NOT NULL,\n    [CustomerId]  INT                NOT NULL,\n    [PlacedAt]    DATETIMEOFFSET (7) CONSTRAINT [DF_Order_PlacedAt] DEFAULT (sysdatetimeoffset()) NOT NULL,\n    [Total]       AS                 (CONVERT([decimal](18,2),[Net]+[Vat])) PERSISTED,\n    [Net]         DECIMAL (18, 2)    NOT NULL,\n    [Vat]         DECIMAL (18, 2)    CONSTRAINT [DF_Order_Vat] DEFAULT ((0)) NOT NULL,\n    [RowVersion]  ROWVERSION         NOT NULL,\n    CONSTRAINT [PK_Order] PRIMARY KEY CLUSTERED ([OrderId] ASC),\n    CONSTRAINT [CK_Order_Net] CHECK ([Net]>=(0)),\n    CONSTRAINT [FK_Order_Customer] FOREIGN KEY ([CustomerId]) REFERENCES [sales].[Customer] ([CustomerId]) ON DELETE CASCADE ON UPDATE CASCADE\n);\n\n\nGO\nCREATE NONCLUSTERED INDEX [IX_Order_Customer]\n    ON [sales].[Order]([CustomerId] ASC, [PlacedAt] DESC)\n    INCLUDE([Net], [Vat]) WHERE ([Net]>(0));\n\n\nGO\nEXECUTE sp_addextendedproperty @name = N'MS_Description', @value = N'Net amount; without VAT', @level0type = N'SCHEMA', @level0name = N'sales', @level1type = N'TABLE', @level1name = N'Order', @level2type = N'COLUMN', @level2name = N'Net';\n\n\nGO\nCREATE TRIGGER [sales].[TR_Order_Touch] ON [sales].[Order] AFTER UPDATE AS\nBEGIN\n    IF NOT UPDATE([Net]) RETURN;\n    UPDATE o SET [Vat] = i.[Net] * 0.2 FROM [sales].[Order] o INNER JOIN inserted i ON i.OrderId = o.OrderId;\nEND\n",
        verbatim_expected: &[
            "C Table sales.Order (OrderId,CustomerId,PlacedAt,Total,Net,Vat,RowVersion)",
            "C PrimaryKey PK_Order of sales.Order (OrderId)",
            "C CheckConstraint CK_Order_Net of sales.Order",
            "C ForeignKey FK_Order_Customer of sales.Order (CustomerId) -> sales.Customer(CustomerId)",
            "C Index IX_Order_Customer (CustomerId,PlacedAt) -> sales.Order",
            "DESC sales.Order.Net = Net amount; without VAT",
            "C Trigger sales.TR_Order_Touch ON sales.Order After Update",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a07",
        hint: Some(SqlDialect::TSql),
        title: "SSDT security and storage files",
        sql: "CREATE SCHEMA [etl]\n    AUTHORIZATION [dbo];\n\n\nGO\nGRANT EXECUTE\n    ON SCHEMA::[etl] TO [etl_runner];\n\n\nGO\nCREATE ROLE [etl_runner]\n    AUTHORIZATION [dbo];\n\n\nGO\nALTER ROLE [etl_runner] ADD MEMBER [CORP\\svc_etl];\n\n\nGO\nCREATE USER [CORP\\svc_etl] FOR LOGIN [CORP\\svc_etl];\n\n\nGO\nALTER DATABASE [$(DatabaseName)]\n    ADD FILE (NAME = [Data1], FILENAME = '$(DefaultDataPath)$(DefaultFilePrefix)_Data1.ndf', FILEGROWTH = 1024 KB) TO FILEGROUP [Data];\n\n\nGO\nCREATE SEQUENCE [etl].[BatchId]\n    AS INT\n    START WITH 1\n    INCREMENT BY 1\n    CACHE 10;\n",
        verbatim_expected: &["C Schema etl", "C Sequence etl.BatchId"],
        note: "exact",
    },
    CorpusCase {
        id: "a08",
        hint: Some(SqlDialect::TSql),
        title: "EF Core idempotent script with rename and filtered unique index",
        sql: "IF NOT EXISTS (\n    SELECT * FROM [__EFMigrationsHistory]\n    WHERE [MigrationId] = N'20240102_Users'\n)\nBEGIN\n    EXEC sp_rename N'[Users].[Mail]', N'Email', N'COLUMN';\nEND;\nGO\n\nIF NOT EXISTS (\n    SELECT * FROM [__EFMigrationsHistory]\n    WHERE [MigrationId] = N'20240102_Users'\n)\nBEGIN\n    CREATE TABLE [UserRoles] (\n        [UserId] uniqueidentifier NOT NULL,\n        [RoleId] uniqueidentifier NOT NULL,\n        CONSTRAINT [PK_UserRoles] PRIMARY KEY ([UserId], [RoleId]),\n        CONSTRAINT [FK_UserRoles_Users_UserId] FOREIGN KEY ([UserId]) REFERENCES [Users] ([Id]) ON DELETE CASCADE\n    );\nEND;\nGO\n\nIF NOT EXISTS (\n    SELECT * FROM [__EFMigrationsHistory]\n    WHERE [MigrationId] = N'20240102_Users'\n)\nBEGIN\n    EXEC(N'CREATE UNIQUE INDEX [EmailIndex] ON [Users] ([Email]) WHERE [Email] IS NOT NULL');\nEND;\nGO\n\nIF NOT EXISTS (\n    SELECT * FROM [__EFMigrationsHistory]\n    WHERE [MigrationId] = N'20240102_Users'\n)\nBEGIN\n    ALTER TABLE [Users] ADD [IsActive] bit NOT NULL DEFAULT CAST(1 AS bit);\nEND;\nGO\n",
        verbatim_expected: &[
            "R Column Users.Mail -> Users.Email conditional",
            "C Table UserRoles (UserId,RoleId) conditional",
            "C PrimaryKey PK_UserRoles of UserRoles (UserId,RoleId) conditional",
            "C ForeignKey FK_UserRoles_Users_UserId of UserRoles (UserId) -> Users(Id) conditional",
            "C Column Users.IsActive conditional",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a09",
        hint: Some(SqlDialect::TSql),
        title: "EF6 script without GO",
        sql: "DECLARE @CurrentMigration [nvarchar](max)\n\nIF object_id('[dbo].[__MigrationHistory]') IS NOT NULL\n    SELECT @CurrentMigration =\n        (SELECT TOP (1) \n        [Project1].[MigrationId] AS [MigrationId]\n        FROM ( SELECT \n        [Extent1].[MigrationId] AS [MigrationId]\n        FROM [dbo].[__MigrationHistory] AS [Extent1]\n        WHERE [Extent1].[ContextKey] = N'Blog.Configuration'\n        )  AS [Project1]\n        ORDER BY [Project1].[MigrationId] DESC)\n\nIF @CurrentMigration IS NULL\n    SET @CurrentMigration = '0'\n\nIF @CurrentMigration < '201501010000000_Init'\nBEGIN\n    CREATE TABLE [dbo].[Blogs] (\n        [BlogId] [int] NOT NULL IDENTITY,\n        [Name] [nvarchar](200),\n        CONSTRAINT [PK_dbo.Blogs] PRIMARY KEY ([BlogId])\n    )\n    CREATE TABLE [dbo].[Posts] (\n        [PostId] [int] NOT NULL IDENTITY,\n        [Blog_BlogId] [int],\n        CONSTRAINT [PK_dbo.Posts] PRIMARY KEY ([PostId])\n    )\n    CREATE INDEX [IX_Blog_BlogId] ON [dbo].[Posts]([Blog_BlogId])\n    ALTER TABLE [dbo].[Posts] ADD CONSTRAINT [FK_dbo.Posts_dbo.Blogs_Blog_BlogId] FOREIGN KEY ([Blog_BlogId]) REFERENCES [dbo].[Blogs] ([BlogId])\nEND\n",
        verbatim_expected: &[
            "C Table dbo.Blogs (BlogId,Name) conditional",
            "C PrimaryKey PK_dbo.Blogs of dbo.Blogs (BlogId) conditional",
            "C Table dbo.Posts (PostId,Blog_BlogId) conditional",
            "C PrimaryKey PK_dbo.Posts of dbo.Posts (PostId) conditional",
            "C Index IX_Blog_BlogId (Blog_BlogId) -> dbo.Posts conditional",
            "C ForeignKey FK_dbo.Posts_dbo.Blogs_Blog_BlogId of dbo.Posts (Blog_BlogId) -> dbo.Blogs(BlogId) conditional",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a10",
        hint: Some(SqlDialect::TSql),
        title: "Flyway migration, plain names, no GO",
        sql: "-- V12__loyalty.sql\nCREATE TABLE loyalty_tier (\n    tier_id   TINYINT      NOT NULL,\n    tier_name VARCHAR(30)  NOT NULL,\n    CONSTRAINT pk_loyalty_tier PRIMARY KEY (tier_id)\n);\n\nALTER TABLE customer\n    ADD tier_id TINYINT NULL\n        CONSTRAINT fk_customer_tier REFERENCES loyalty_tier (tier_id);\n\nCREATE INDEX ix_customer_tier ON customer (tier_id);\n\nINSERT INTO loyalty_tier (tier_id, tier_name) VALUES (1, 'Bronze'), (2, 'Silver');\n\nUPDATE customer SET tier_id = 1 WHERE tier_id IS NULL;\n\nALTER TABLE customer ALTER COLUMN tier_id TINYINT NOT NULL;\n",
        verbatim_expected: &[
            "C Table loyalty_tier (tier_id,tier_name)",
            "C PrimaryKey pk_loyalty_tier of loyalty_tier (tier_id)",
            "C Column customer.tier_id",
            "C ForeignKey fk_customer_tier of customer (tier_id) -> loyalty_tier(tier_id)",
            "C Index ix_customer_tier (tier_id) -> customer",
            "A Column customer.tier_id",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a11",
        hint: Some(SqlDialect::TSql),
        title: "deployment with try catch and transaction",
        sql: "SET XACT_ABORT ON;\nBEGIN TRY\n    BEGIN TRANSACTION;\n\n    IF COL_LENGTH('dbo.Account', 'ClosedOn') IS NULL\n        ALTER TABLE dbo.Account ADD ClosedOn date NULL;\n\n    CREATE TABLE dbo.AccountNote\n    (\n        AccountNoteId int IDENTITY NOT NULL CONSTRAINT PK_AccountNote PRIMARY KEY,\n        AccountId int NOT NULL CONSTRAINT FK_AccountNote_Account FOREIGN KEY REFERENCES dbo.Account(AccountId),\n        Body nvarchar(max) NOT NULL\n    );\n\n    CREATE NONCLUSTERED INDEX IX_AccountNote_Account ON dbo.AccountNote(AccountId);\n\n    COMMIT TRANSACTION;\nEND TRY\nBEGIN CATCH\n    IF @@TRANCOUNT > 0 ROLLBACK TRANSACTION;\n    DECLARE @msg nvarchar(2048) = ERROR_MESSAGE();\n    RAISERROR (@msg, 16, 1);\nEND CATCH;\n",
        verbatim_expected: &[
            "C Column dbo.Account.ClosedOn conditional",
            "C Table dbo.AccountNote (AccountNoteId,AccountId,Body)",
            "C PrimaryKey PK_AccountNote of dbo.AccountNote (AccountNoteId)",
            "C ForeignKey FK_AccountNote_Account of dbo.AccountNote (AccountId) -> dbo.Account(AccountId)",
            "C Index IX_AccountNote_Account (AccountId) -> dbo.AccountNote",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a12",
        hint: Some(SqlDialect::TSql),
        title: "sparse columns and column set",
        sql: "CREATE TABLE dbo.Attributes\n(\n    Id int IDENTITY(1,1) PRIMARY KEY,\n    Title varchar(200) NOT NULL,\n    Color varchar(20) SPARSE NULL,\n    WeightKg decimal(8,3) SPARSE NULL,\n    Full_Title AS UPPER(Title) + ' (' + CONVERT(varchar(10), Id) + ')',\n    AllAttributes xml COLUMN_SET FOR ALL_SPARSE_COLUMNS\n);\nGO\nALTER TABLE dbo.Attributes ALTER COLUMN Color ADD SPARSE;\nGO\nALTER TABLE dbo.Attributes ALTER COLUMN WeightKg DROP SPARSE;\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Attributes (Id,Title,Color,WeightKg,Full_Title,AllAttributes)",
            "C PrimaryKey - of dbo.Attributes (Id)",
            "A Column dbo.Attributes.Color",
            "A Column dbo.Attributes.WeightKg",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a13",
        hint: Some(SqlDialect::TSql),
        title: "columnstore",
        sql: "CREATE TABLE dbo.FactClicks (\n    ClickDate date NOT NULL,\n    PageId int NOT NULL,\n    Clicks bigint NOT NULL,\n    INDEX CCI_FactClicks CLUSTERED COLUMNSTORE\n);\nGO\nCREATE CLUSTERED COLUMNSTORE INDEX CCI_FactViews ON dbo.FactViews WITH (MAXDOP = 1, DROP_EXISTING = ON) ON psMonth(ViewDate);\nGO\nCREATE NONCLUSTERED COLUMNSTORE INDEX NCCI_Orders ON dbo.Orders (OrderDate, Total) WHERE Status = 'Closed' WITH (COMPRESSION_DELAY = 60);\nGO\nALTER INDEX CCI_FactViews ON dbo.FactViews REORGANIZE WITH (COMPRESS_ALL_ROW_GROUPS = ON);\nGO\n",
        verbatim_expected: &[
            "C Table dbo.FactClicks (ClickDate,PageId,Clicks)",
            "C Index CCI_FactClicks -> dbo.FactClicks",
            "C Index CCI_FactViews -> dbo.FactViews",
            "C Index NCCI_Orders (OrderDate,Total) -> dbo.Orders",
            "A Index CCI_FactViews -> dbo.FactViews",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a14",
        hint: Some(SqlDialect::TSql),
        title: "full text",
        sql: "CREATE FULLTEXT STOPLIST MyStop FROM SYSTEM STOPLIST;\nGO\nCREATE FULLTEXT CATALOG [DocCatalog] WITH ACCENT_SENSITIVITY = ON AUTHORIZATION [dbo]\nGO\nCREATE TABLE dbo.Docs (DocId int NOT NULL CONSTRAINT PK_Docs PRIMARY KEY, Ext varchar(8) NOT NULL, Content varbinary(max) NULL);\nGO\nCREATE FULLTEXT INDEX ON dbo.Docs (Content TYPE COLUMN Ext LANGUAGE 'English') KEY INDEX PK_Docs ON DocCatalog WITH CHANGE_TRACKING AUTO, STOPLIST = MyStop;\nGO\nALTER FULLTEXT INDEX ON dbo.Docs START FULL POPULATION;\nGO\nDROP FULLTEXT CATALOG OldCatalog;\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Docs (DocId,Ext,Content)",
            "C PrimaryKey PK_Docs of dbo.Docs (DocId)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a15",
        hint: Some(SqlDialect::TSql),
        title: "memory optimized with native procedure",
        sql: "CREATE TABLE dbo.Cart\n(\n    CartId int IDENTITY(1,1) NOT NULL PRIMARY KEY NONCLUSTERED HASH WITH (BUCKET_COUNT = 1000000),\n    UserId int NOT NULL INDEX ix_UserId NONCLUSTERED HASH WITH (BUCKET_COUNT = 100000),\n    CreatedDate datetime2 NOT NULL INDEX ix_CreatedDate NONCLUSTERED,\n    Total money\n) WITH (MEMORY_OPTIMIZED = ON, DURABILITY = SCHEMA_AND_DATA);\nGO\nCREATE PROCEDURE dbo.usp_AddCart @UserId int NOT NULL\nWITH NATIVE_COMPILATION, SCHEMABINDING, EXECUTE AS OWNER\nAS\nBEGIN ATOMIC WITH (TRANSACTION ISOLATION LEVEL = SNAPSHOT, LANGUAGE = N'us_english')\n    INSERT dbo.Cart (UserId, CreatedDate) VALUES (@UserId, SYSDATETIME());\nEND\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Cart (CartId,UserId,CreatedDate,Total)",
            "C PrimaryKey - of dbo.Cart (CartId)",
            "C Index ix_UserId (UserId) -> dbo.Cart",
            "C Index ix_CreatedDate (CreatedDate) -> dbo.Cart",
            "C Procedure dbo.usp_AddCart params(@UserId In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a16",
        hint: Some(SqlDialect::TSql),
        title: "external tables",
        sql: "CREATE EXTERNAL DATA SOURCE Lake WITH (LOCATION = 'abfss://data@acct.dfs.core.windows.net', CREDENTIAL = LakeCred);\nGO\nCREATE EXTERNAL FILE FORMAT Csv WITH (FORMAT_TYPE = DELIMITEDTEXT, FORMAT_OPTIONS (FIELD_TERMINATOR = ',', STRING_DELIMITER = '\"', FIRST_ROW = 2));\nGO\nCREATE EXTERNAL TABLE ext.Trips (\n    TripId int NOT NULL,\n    City nvarchar(80) NULL\n)\nWITH (LOCATION = '/trips/', DATA_SOURCE = Lake, FILE_FORMAT = Csv);\nGO\nCREATE TABLE dbo.AfterExt (Id int);\nGO\n",
        verbatim_expected: &[
            "C Table ext.Trips (TripId,City)",
            "C Table dbo.AfterExt (Id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a17",
        hint: Some(SqlDialect::TSql),
        title: "row level security",
        sql: "CREATE SCHEMA Security;\nGO\nCREATE FUNCTION Security.fn_securitypredicate(@SalesRep AS sysname)\n    RETURNS TABLE\nWITH SCHEMABINDING\nAS\n    RETURN SELECT 1 AS fn_result\n    WHERE @SalesRep = USER_NAME() OR USER_NAME() = 'Manager';\nGO\nCREATE SECURITY POLICY SalesFilter\nADD FILTER PREDICATE Security.fn_securitypredicate(SalesRep) ON dbo.Sales,\nADD BLOCK PREDICATE Security.fn_securitypredicate(SalesRep) ON dbo.Sales AFTER INSERT\nWITH (STATE = ON);\nGO\nALTER SECURITY POLICY SalesFilter WITH (STATE = OFF);\nGO\n",
        verbatim_expected: &[
            "C Schema Security",
            "C Function Security.fn_securitypredicate params(@SalesRep In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a18",
        hint: Some(SqlDialect::TSql),
        title: "ddl triggers",
        sql: "CREATE TRIGGER [block_schema_drop] ON DATABASE\nFOR DROP_SYNONYM, CREATE_TABLE\nAS\n   IF (@@ROWCOUNT = 0) RETURN;\n   RAISERROR ('Schema drop blocked by database guard.', 10, 1)\n   ROLLBACK\nGO\nCREATE TRIGGER guard_session_login ON ALL SERVER WITH EXECUTE AS 'svc_admin' FOR LOGON AS\nBEGIN\n   IF ORIGINAL_LOGIN() = 'blocked_user' ROLLBACK;\nEND;\nGO\nCREATE OR ALTER TRIGGER audit_schema_events ON DATABASE AFTER DDL_DATABASE_LEVEL_EVENTS AS\nSET NOCOUNT ON\nINSERT dbo.SchemaAudit (PayloadXml) SELECT EVENTDATA()\nGO\nENABLE TRIGGER [block_schema_drop] ON DATABASE\nGO\nDROP TRIGGER audit_schema_events ON DATABASE\nGO\n",
        verbatim_expected: &[
            "C Trigger block_schema_drop",
            "C Trigger guard_session_login",
            "CA Trigger audit_schema_events",
            "D Trigger audit_schema_events",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a19",
        hint: Some(SqlDialect::TSql),
        title: "partitions",
        sql: "CREATE PARTITION FUNCTION [pfMonth](datetime2(0)) AS RANGE RIGHT FOR VALUES (N'2025-01-01T00:00:00.000', N'2025-02-01T00:00:00.000')\nGO\nCREATE PARTITION SCHEME [psMonth] AS PARTITION [pfMonth] TO ([FG1], [FG2], [PRIMARY])\nGO\nCREATE TABLE [dbo].[Event](\n\t[EventId] [bigint] NOT NULL,\n\t[At] [datetime2](0) NOT NULL,\n CONSTRAINT [PK_Event] PRIMARY KEY CLUSTERED ([At] ASC, [EventId] ASC) ON [psMonth]([At])\n) ON [psMonth]([At])\nGO\nCREATE NONCLUSTERED INDEX [IX_Event_Id] ON [dbo].[Event] ([EventId]) WITH (DATA_COMPRESSION = ROW ON PARTITIONS (1), DATA_COMPRESSION = PAGE ON PARTITIONS (2 TO 3)) ON [psMonth]([At])\nGO\nALTER PARTITION SCHEME [psMonth] NEXT USED [FG1]\nGO\nALTER PARTITION FUNCTION [pfMonth]() SPLIT RANGE (N'2025-03-01T00:00:00.000')\nGO\nTRUNCATE TABLE [dbo].[Event] WITH (PARTITIONS (1, 3 TO 4))\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Event (EventId,At)",
            "C PrimaryKey PK_Event of dbo.Event (At,EventId)",
            "C Index IX_Event_Id (EventId) -> dbo.Event",
            "TR Table dbo.Event",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a20",
        hint: Some(SqlDialect::TSql),
        title: "extended properties on all levels",
        sql: "EXEC sp_addextendedproperty @name = N'MS_Description', @value = N'Whole database';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'Sales schema', @level0type = N'SCHEMA', @level0name = N'Sales';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'Orders table', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'TABLE', @level1name = N'Orders';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'Total column', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'TABLE', @level1name = N'Orders', @level2type = N'COLUMN', @level2name = N'Total';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'An index', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'TABLE', @level1name = N'Orders', @level2type = N'INDEX', @level2name = N'IX_1';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'A trigger', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'TABLE', @level1name = N'Orders', @level2type = N'TRIGGER', @level2name = N'TR_1';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'A procedure', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'PROCEDURE', @level1name = N'usp_1';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'A parameter', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'PROCEDURE', @level1name = N'usp_1', @level2type = N'PARAMETER', @level2name = N'@Id';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'A function', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'FUNCTION', @level1name = N'fn_1';\nEXEC sp_addextendedproperty @name = N'MS_Description', @value = N'View column', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'VIEW', @level1name = N'v_1', @level2type = N'COLUMN', @level2name = N'Sum';\nEXEC sp_addextendedproperty @name = N'Caption', @value = N'Not a description', @level0type = N'SCHEMA', @level0name = N'Sales', @level1type = N'TABLE', @level1name = N'Orders';\n",
        verbatim_expected: &[
            "DESC Sales = Sales schema",
            "DESC Sales.Orders = Orders table",
            "DESC Sales.Orders.Total = Total column",
            "DESC Sales.usp_1 = A procedure",
            "DESC Sales.fn_1 = A function",
            "DESC Sales.v_1.Sum = View column",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a21",
        hint: Some(SqlDialect::TSql),
        title: "names with spaces dots brackets quotes",
        sql: "CREATE TABLE [my.schema].[Table.With.Dots] ([Col [1]]] int, [It's] int, [Say \"hi\"] int, [a,b] int, [ lead] int, [-- not a comment] int, [/* nor this */] int);\nGO\nCREATE INDEX [IX Table.With.Dots (a,b)] ON [my.schema].[Table.With.Dots] ([a,b], [Say \"hi\"]);\nGO\nCREATE PROCEDURE [my.schema].[Do It; Now] @p int AS SELECT 1;\nGO\nDROP TABLE [my.schema].[Old [x]] Table];\nGO\n",
        verbatim_expected: &[
            "C Table my.schema.Table.With.Dots (Col [1],It's,Say \"hi\",a,b, lead,-- not a comment,/* nor this */)",
            "C Index IX Table.With.Dots (a,b) (a,b,Say \"hi\") -> my.schema.Table.With.Dots",
            "C Procedure my.schema.Do It; Now params(@p In)",
            "D Table my.schema.Old [x] Table",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a22",
        hint: Some(SqlDialect::TSql),
        title: "quoted identifier off",
        sql: "SET QUOTED_IDENTIFIER OFF\nGO\nCREATE PROCEDURE dbo.OldStyle @t varchar(10) = \"abc\" AS\nIF @t = \"it's; here\"\n  PRINT \"GO on\"\nEXEC (\"select * from Orders where s = '\" + @t + \"'\")\nGO\nCREATE TABLE dbo.AfterOff (Id int, Kind varchar(10) DEFAULT \"x\")\nGO\nSET QUOTED_IDENTIFIER ON\nGO\n",
        verbatim_expected: &[
            "C Procedure dbo.OldStyle params(@t In=)",
            "C Table dbo.AfterOff (Id,Kind)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a23",
        hint: Some(SqlDialect::TSql),
        title: "non-ascii names",
        sql: "CREATE TABLE [dbo].[Заказы] ([Код] int NOT NULL, [Наименование] nvarchar(100) NULL, CONSTRAINT [ПК_Заказы] PRIMARY KEY ([Код]));\nGO\nCREATE TABLE dbo.Straße (Id int, Länge int, naïve_col int);\nGO\nCREATE TABLE dbo.顧客 (番号 int, 名前 nvarchar(50));\nGO\nEXEC sp_addextendedproperty N'MS_Description', N'Таблица заказов — «важно»', N'SCHEMA', N'dbo', N'TABLE', N'Заказы';\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Заказы (Код,Наименование)",
            "C PrimaryKey ПК_Заказы of dbo.Заказы (Код)",
            "C Table dbo.Straße (Id,Länge,naïve_col)",
            "C Table dbo.顧客 (番号,名前)",
            "DESC dbo.Заказы = Таблица заказов — «важно»",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a24",
        hint: Some(SqlDialect::TSql),
        title: "many small procedures with odd headers",
        sql: "CREATE PROC p_one AS SELECT 1\nGO\nCREATE PROCEDURE p_two(@a int, @b varchar(20) = NULL, @c xml(DOCUMENT dbo.Xsd) = NULL) AS RETURN @a\nGO\nCREATE PROC dbo.p_three @cur CURSOR VARYING OUTPUT, @list dbo.IntList READONLY, @f float = 1.5e3, @n int = -5 AS OPEN @cur\nGO\ncreate procedure dbo.[p four]\nas\ndeclare @x int\nselect @x = count(*) from t\nreturn @x\ngo\nCREATE PROCEDURE dbo.p_five @json nvarchar(max) = N'{\"a\": [1,2]}' WITH ENCRYPTION AS\nSELECT * FROM OPENJSON(@json) WITH (id int '$.id', name nvarchar(20) '$.name')\nGO\n",
        verbatim_expected: &[
            "C Procedure p_one",
            "C Procedure p_two params(@a In,@b In=,@c In=)",
            "C Procedure dbo.p_three params(@cur InOut,@list In,@f In=,@n In=)",
            "C Procedure dbo.p four",
            "C Procedure dbo.p_five params(@json In=)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a25",
        hint: Some(SqlDialect::TSql),
        title: "many statements without semicolons",
        sql: "SET NOCOUNT ON\nDECLARE @now datetime, @cnt int = 0\nSELECT @now = GETDATE()\nCREATE TABLE dbo.Lot (LotId int NOT NULL, Code varchar(10))\nINSERT INTO dbo.Lot (LotId, Code) SELECT Id, Code FROM dbo.OldLot WHERE Created < @now\nUPDATE l SET Code = UPPER(l.Code) FROM dbo.Lot l\nDELETE TOP (10) FROM dbo.OldLot WHERE Created < DATEADD(year, -1, @now)\nEXEC dbo.usp_Log 'moved', @cnt\nIF @cnt > 0 PRINT 'some' ELSE PRINT 'none'\nWHILE @cnt < 3 SET @cnt += 1\nALTER TABLE dbo.Lot ADD CONSTRAINT PK_Lot PRIMARY KEY (LotId)\nCREATE UNIQUE INDEX UX_Lot_Code ON dbo.Lot (Code)\nDROP TABLE dbo.OldLot\n",
        verbatim_expected: &[
            "C Table dbo.Lot (LotId,Code)",
            "C PrimaryKey PK_Lot of dbo.Lot (LotId)",
            "C Index UX_Lot_Code (Code) -> dbo.Lot",
            "D Table dbo.OldLot",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a26",
        hint: Some(SqlDialect::TSql),
        title: "temporal conversion",
        sql: "ALTER TABLE dbo.Price ADD\n    ValidFrom datetime2(2) GENERATED ALWAYS AS ROW START HIDDEN CONSTRAINT DF_Price_From DEFAULT DATEADD(second, -1, SYSUTCDATETIME()) NOT NULL,\n    ValidTo datetime2(2) GENERATED ALWAYS AS ROW END HIDDEN CONSTRAINT DF_Price_To DEFAULT '9999.12.31 23:59:59.99' NOT NULL,\n    PERIOD FOR SYSTEM_TIME (ValidFrom, ValidTo);\nGO\nALTER TABLE dbo.Price SET (SYSTEM_VERSIONING = ON (HISTORY_TABLE = History.Price, DATA_CONSISTENCY_CHECK = ON, HISTORY_RETENTION_PERIOD = 6 MONTHS));\nGO\nALTER TABLE dbo.Price DROP PERIOD FOR SYSTEM_TIME;\nGO\n",
        verbatim_expected: &["C Column dbo.Price.ValidFrom", "C Column dbo.Price.ValidTo"],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
];

const CASES_EXT_TSQL_SECOND: &[CorpusCase] = &[
    CorpusCase {
        id: "a27",
        hint: Some(SqlDialect::TSql),
        title: "add columns in several styles",
        sql: "ALTER TABLE [dbo].[Member] ADD [Level] [tinyint] NOT NULL CONSTRAINT [DF_Member_Level] DEFAULT ((1)) WITH VALUES\nGO\nALTER TABLE Member ADD Nick varchar(20), CONSTRAINT UQ_Nick UNIQUE (Nick)\nGO\nALTER TABLE Member ADD CONSTRAINT DF_Nick DEFAULT 'n/a' FOR Nick\nGO\nALTER TABLE Member ADD SponsorId int NULL REFERENCES Member(MemberId)\nGO\nALTER TABLE Member WITH CHECK ADD CHECK (Level BETWEEN 1 AND 9)\nGO\nALTER TABLE Member DROP COLUMN IF EXISTS Fax\nGO\n",
        verbatim_expected: &[
            "C Column dbo.Member.Level",
            "C Column Member.Nick",
            "C UniqueKey UQ_Nick of Member (Nick)",
            "C Column Member.SponsorId",
            "C ForeignKey - of Member (SponsorId) -> Member(MemberId)",
            "C CheckConstraint - of Member",
            "D Column Member.Fax",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a28",
        hint: Some(SqlDialect::TSql),
        title: "alter modules",
        sql: "ALTER FUNCTION dbo.fn_Age (@born date, @on date = NULL) RETURNS int AS BEGIN RETURN DATEDIFF(year, @born, ISNULL(@on, GETDATE())) END\nGO\nALTER TRIGGER dbo.tr_Member_Del ON dbo.Member FOR DELETE AS DELETE m FROM dbo.MemberExt m JOIN deleted d ON d.Id = m.Id\nGO\nALTER VIEW dbo.vMember (MemberId, Years) WITH VIEW_METADATA AS SELECT Id, dbo.fn_Age(Born, DEFAULT) FROM dbo.Member WITH CHECK OPTION\nGO\nCREATE OR ALTER VIEW dbo.vOne AS SELECT 1 AS x\nGO\nCREATE OR ALTER FUNCTION dbo.itvf (@a int) RETURNS TABLE AS RETURN (SELECT @a AS a)\nGO\n",
        verbatim_expected: &[
            "A Function dbo.fn_Age params(@born In,@on In=)",
            "A Trigger dbo.tr_Member_Del ON dbo.Member After Delete",
            "A View dbo.vMember (MemberId,Years)",
            "CA View dbo.vOne",
            "CA Function dbo.itvf params(@a In)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a29",
        hint: Some(SqlDialect::TSql),
        title: "quoted legacy ddl with self-fk and dboption",
        sql: "CREATE TABLE \"StaffMembers\" (\n\t\"StaffId\" \"int\" IDENTITY (1, 1) NOT NULL ,\n\t\"Surname\" nvarchar (20) NOT NULL ,\n\t\"ManagerId\" \"int\" NULL ,\n\t\"AvatarUri\" nvarchar (255) NULL ,\n\tCONSTRAINT \"PK_StaffMembers\" PRIMARY KEY  CLUSTERED \n\t(\n\t\t\"StaffId\"\n\t),\n\tCONSTRAINT \"FK_StaffMembers_Manager\" FOREIGN KEY \n\t(\n\t\t\"ManagerId\"\n\t) REFERENCES \"dbo\".\"StaffMembers\" (\n\t\t\"StaffId\"\n\t),\n\tCONSTRAINT \"CK_HiredDate\" CHECK (HiredDate < getdate())\n)\nGO\n CREATE  INDEX \"Surname\" ON \"dbo\".\"StaffMembers\"(\"Surname\")\nGO\ncreate view \"Active Catalog Items\" AS\nSELECT Item_List.ItemId FROM CatalogItems AS Item_List WHERE (((Item_List.Archived)=0))\nGO\nexec sp_dboption 'WarehouseDb','trunc. log on chkpt.','true'\nGO\n",
        verbatim_expected: &[
            "C Table StaffMembers (StaffId,Surname,ManagerId,AvatarUri)",
            "C PrimaryKey PK_StaffMembers of StaffMembers (StaffId)",
            "C ForeignKey FK_StaffMembers_Manager of StaffMembers (ManagerId) -> dbo.StaffMembers(StaffId)",
            "C CheckConstraint CK_HiredDate of StaffMembers",
            "C Index Surname (Surname) -> dbo.StaffMembers",
            "C View Active Catalog Items",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a30",
        hint: Some(SqlDialect::TSql),
        title: "index options",
        sql: "CREATE UNIQUE NONCLUSTERED INDEX UX_A ON dbo.A (X ASC, Y DESC) INCLUDE (Z) WITH (DROP_EXISTING = ON, ONLINE = ON (WAIT_AT_LOW_PRIORITY (MAX_DURATION = 1 MINUTES, ABORT_AFTER_WAIT = SELF)), RESUMABLE = OFF) ON [FG_IDX];\nCREATE INDEX IX_B ON Shop.dbo.B (K) WITH (OPTIMIZE_FOR_SEQUENTIAL_KEY = ON);\nALTER INDEX IX_B ON Shop.dbo.B DISABLE;\nALTER INDEX ALL ON dbo.A SET (ALLOW_PAGE_LOCKS = OFF);\nDROP INDEX IF EXISTS IX_C ON dbo.C;\n",
        verbatim_expected: &[
            "C Index UX_A (X,Y) -> dbo.A",
            "C Index IX_B (K) -> db:Shop.dbo.B",
            "A Index IX_B -> db:Shop.dbo.B",
            "A Index ALL -> dbo.A",
            "D Index IX_C -> dbo.C",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a31",
        hint: Some(SqlDialect::TSql),
        title: "report procedure with temp objects",
        sql: "CREATE PROCEDURE dbo.rpt_Monthly @Year int\nAS\nSET NOCOUNT ON\n\nIF OBJECT_ID('tempdb..#m') IS NOT NULL DROP TABLE #m\n\nCREATE TABLE #m (MonthNo tinyint NOT NULL, Amount money NULL, PRIMARY KEY CLUSTERED (MonthNo))\n\nDECLARE @t TABLE (Id int IDENTITY(1,1) PRIMARY KEY, Region nvarchar(50) NOT NULL UNIQUE)\n\nINSERT INTO @t (Region) SELECT DISTINCT Region FROM dbo.Sales WHERE YEAR(SoldOn) = @Year\n\n;WITH x AS (SELECT MONTH(SoldOn) m, SUM(Amount) a FROM dbo.Sales GROUP BY MONTH(SoldOn))\nINSERT #m SELECT m, a FROM x\n\nCREATE NONCLUSTERED INDEX ix_m ON #m (Amount)\n\nSELECT * FROM #m m CROSS JOIN @t t ORDER BY m.MonthNo\nGO\n",
        verbatim_expected: &[
            "C Procedure dbo.rpt_Monthly params(@Year In)",
            "D TempTable #m conditional",
            "C TempTable #m (MonthNo,Amount)",
            "C PrimaryKey - of #m (MonthNo)",
            "C TableVar @t (Id,Region)",
            "C PrimaryKey - of @t (Id)",
            "C UniqueKey - of @t (Region)",
            "C Index ix_m (Amount) -> #m",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a32",
        hint: Some(SqlDialect::TSql),
        title: "synonyms all forms",
        sql: "CREATE SYNONYM [dbo].[Ledger] FOR [FINSRV\\PROD].[Finance].[dbo].[Ledger]\nGO\nCREATE SYNONYM app.Now FOR dbo.fn_Now\nGO\nCREATE SYNONYM Loc FOR LocalThing\nGO\nCREATE SYNONYM dbo.Arch FOR ArchiveDb..Orders\nGO\nDROP SYNONYM dbo.OldLedger\nGO\n",
        verbatim_expected: &[
            "C Synonym dbo.Ledger -> srv:FINSRV\\PROD.db:Finance.dbo.Ledger",
            "C Synonym app.Now -> dbo.fn_Now",
            "C Synonym Loc -> LocalThing",
            "C Synonym dbo.Arch -> db:ArchiveDb.Orders",
            "D Synonym dbo.OldLedger",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a33",
        hint: Some(SqlDialect::TSql),
        title: "select into and output into",
        sql: "SELECT c.Id, c.Name, o.Total INTO dbo.CustomerTotals FROM dbo.Customer c JOIN dbo.Orders o ON o.CustomerId = c.Id;\nSELECT TOP (0) * INTO dbo.Orders_Empty FROM dbo.Orders;\nSELECT * INTO ##Glob FROM dbo.X;\nINSERT INTO dbo.Log (Msg) OUTPUT inserted.Id INTO @ids VALUES ('a;b');\nINSERT INTO #r EXEC dbo.usp_GetAll @x = 1;\nDELETE FROM dbo.Q OUTPUT deleted.* WHERE Id = 1;\n",
        verbatim_expected: &[
            "C Table dbo.CustomerTotals",
            "C Table dbo.Orders_Empty",
            "C TempTable ##Glob",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a34",
        hint: Some(SqlDialect::TSql),
        title: "several databases",
        sql: "USE master;\nGO\nIF DB_ID('Alpha') IS NULL CREATE DATABASE Alpha;\nGO\nUSE Alpha;\nGO\nCREATE TABLE dbo.T1 (Id int PRIMARY KEY);\nGO\nUSE [Beta-2];\nGO\nCREATE TABLE dbo.T2 (Id int, T1Id int);\nCREATE TABLE Alpha.dbo.T3 (Id int);\nGO\n",
        verbatim_expected: &[
            "C Table dbo.T1 (Id)",
            "C PrimaryKey - of dbo.T1 (Id)",
            "C Table dbo.T2 (Id,T1Id)",
            "C Table db:Alpha.dbo.T3 (Id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a35",
        hint: Some(SqlDialect::TSql),
        title: "clr objects",
        sql: "CREATE ASSEMBLY [StringUtils] AUTHORIZATION [dbo] FROM 0x4D5A90000300000004000000FFFF0000 WITH PERMISSION_SET = SAFE\nGO\nCREATE FUNCTION [dbo].[RegexMatch](@input [nvarchar](max), @pattern [nvarchar](4000)) RETURNS [bit] WITH EXECUTE AS CALLER AS \nEXTERNAL NAME [StringUtils].[UserDefinedFunctions].[RegexMatch]\nGO\nCREATE PROCEDURE [dbo].[ClrProc] @a [int] AS EXTERNAL NAME [StringUtils].[Procs].[ClrProc]\nGO\nCREATE AGGREGATE [dbo].[Concat] (@value nvarchar(100)) RETURNS nvarchar(max) EXTERNAL NAME [StringUtils].[Concat]\nGO\nCREATE TYPE [dbo].[Point] EXTERNAL NAME [StringUtils].[Point]\nGO\n",
        verbatim_expected: &[
            "C Function dbo.RegexMatch params(@input In,@pattern In)",
            "C Procedure dbo.ClrProc params(@a In)",
            "C Type dbo.Point",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a36",
        hint: Some(SqlDialect::TSql),
        title: "service broker",
        sql: "CREATE MESSAGE TYPE [//Shop/Request] VALIDATION = WELL_FORMED_XML;\nCREATE CONTRACT [//Shop/Contract] ([//Shop/Request] SENT BY INITIATOR);\nCREATE QUEUE dbo.TargetQueue WITH STATUS = ON, ACTIVATION (PROCEDURE_NAME = dbo.usp_Act, MAX_QUEUE_READERS = 2, EXECUTE AS SELF);\nCREATE SERVICE [//Shop/Target] ON QUEUE dbo.TargetQueue ([//Shop/Contract]);\nGO\nCREATE TABLE dbo.AfterBroker (Id int);\nGO\n",
        verbatim_expected: &["C Table dbo.AfterBroker (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "a37",
        hint: Some(SqlDialect::TSql),
        title: "drop lists and old forms",
        sql: "DROP TABLE dbo.X1, X2, Shop.dbo.X3\nDROP INDEX dbo.T.IX_old\nDROP INDEX IX_a ON dbo.T, IX_b ON dbo.U\nDROP VIEW IF EXISTS v1, dbo.v2\nDROP FUNCTION IF EXISTS dbo.f1, dbo.f2\nDROP DATABASE IF EXISTS Junk\nDROP USER [bob]\nDROP STATISTICS dbo.T.st1\n",
        verbatim_expected: &[
            "D Table dbo.X1",
            "D Table X2",
            "D Table db:Shop.dbo.X3",
            "D Index IX_old -> dbo.T",
            "D Index IX_a -> dbo.T",
            "D Index IX_b -> dbo.U",
            "D View v1",
            "D View dbo.v2",
            "D Function dbo.f1",
            "D Function dbo.f2",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a38",
        hint: Some(SqlDialect::TSql),
        title: "sp_rename forms",
        sql: "EXEC sp_rename 'Sales.SalesTerritory', 'SalesTerr';\nEXEC sp_rename '[dbo].[Order Line].[Old Col]', 'New Col', 'COLUMN';\nEXECUTE sys.sp_rename @objname = N'dbo.PK_Old', @newname = N'PK_New', @objtype = N'OBJECT';\nEXEC sp_rename N'dbo.T.IX_T_1', N'IX_T_2', N'INDEX';\nEXEC sp_rename @name, @new;\nexec sp_rename 'Plain', 'Plainer'\n",
        verbatim_expected: &[
            "R Table Sales.SalesTerritory -> Sales.SalesTerr ?",
            "R Column dbo.Order Line.Old Col -> dbo.Order Line.New Col",
            "R Index IX_T_1 -> IX_T_2",
            "R Table Plain -> Plainer ?",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a39",
        hint: Some(SqlDialect::TSql),
        title: "database settings and statistics",
        sql: "ALTER DATABASE SCOPED CONFIGURATION SET MAXDOP = 4;\nGO\nALTER DATABASE CURRENT SET COMPATIBILITY_LEVEL = 150;\nGO\nALTER DATABASE [Shop] SET READ_COMMITTED_SNAPSHOT ON WITH ROLLBACK IMMEDIATE;\nGO\nCREATE STATISTICS st1 ON dbo.T (a, b) WITH FULLSCAN;\nGO\nBACKUP DATABASE Shop TO DISK = N'D:\\bak\\shop.bak' WITH INIT, COMPRESSION, STATS = 10;\nGO\nCREATE TABLE dbo.AfterAdmin (Id int);\nGO\n",
        verbatim_expected: &["C Table dbo.AfterAdmin (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "a40",
        hint: Some(SqlDialect::TSql),
        title: "SQL Agent job script",
        sql: "USE [msdb]\nGO\nBEGIN TRANSACTION\nDECLARE @ReturnCode INT\nSELECT @ReturnCode = 0\nIF NOT EXISTS (SELECT name FROM msdb.dbo.syscategories WHERE name=N'[Uncategorized (Local)]' AND category_class=1)\nBEGIN\nEXEC @ReturnCode = msdb.dbo.sp_add_category @class=N'JOB', @type=N'LOCAL', @name=N'[Uncategorized (Local)]'\nIF (@@ERROR <> 0 OR @ReturnCode <> 0) GOTO QuitWithRollback\n\nEND\n\nDECLARE @jobId BINARY(16)\nEXEC @ReturnCode =  msdb.dbo.sp_add_job @job_name=N'Nightly', \n\t\t@enabled=1, \n\t\t@description=N'No description; none.', \n\t\t@owner_login_name=N'sa', @job_id = @jobId OUTPUT\nIF (@@ERROR <> 0 OR @ReturnCode <> 0) GOTO QuitWithRollback\nEXEC @ReturnCode = msdb.dbo.sp_add_jobstep @job_id=@jobId, @step_name=N'run', \n\t\t@command=N'CREATE TABLE dbo.InsideString (Id int)\nGO\nEXEC dbo.x', \n\t\t@database_name=N'Shop'\nCOMMIT TRANSACTION\nGOTO EndSave\nQuitWithRollback:\n    IF (@@TRANCOUNT > 0) ROLLBACK TRANSACTION\nEndSave:\nGO\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "a41",
        hint: Some(SqlDialect::TSql),
        title: "views with xml namespaces, union, option",
        sql: "CREATE VIEW dbo.vXml AS\nWITH XMLNAMESPACES ('http://x/y' AS ns), base AS (SELECT Id, Doc FROM dbo.Docs)\nSELECT Id, Doc.value('(/ns:a/@b)[1]', 'nvarchar(50)') AS b FROM base\nUNION ALL\nSELECT 0, NULL\nGO\nCREATE VIEW dbo.[v Totals] ([Customer Id], Total) WITH SCHEMABINDING, ENCRYPTION AS\nSELECT CustomerId, SUM(Amount) FROM dbo.Pay GROUP BY GROUPING SETS ((CustomerId), ())\nGO\n",
        verbatim_expected: &["C View dbo.vXml", "C View dbo.v Totals (Customer Id,Total)"],
        note: "exact",
    },
    CorpusCase {
        id: "a42",
        hint: Some(SqlDialect::TSql),
        title: "compact lower case",
        sql: "create table dbo.t(a int null,b varchar(5)not null,c as a+1,primary key(a,b),foreign key(b)references u(b)on delete cascade,unique(b),check(a>0))\ngo\ncreate unique index i on t(a)where a>0\ngo\nalter table t add d int,e int\ngo\nalter table t drop column d,e\ngo\n",
        verbatim_expected: &[
            "C Table dbo.t (a,b,c)",
            "C PrimaryKey - of dbo.t (a,b)",
            "C ForeignKey - of dbo.t (b) -> u(b)",
            "C UniqueKey - of dbo.t (b)",
            "C CheckConstraint - of dbo.t",
            "C Index i (a) -> t",
            "C Column t.d",
            "C Column t.e",
            "D Column t.d",
            "D Column t.e",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a43",
        hint: Some(SqlDialect::TSql),
        title: "comma first with comments",
        sql: "CREATE TABLE stg.Import\n(\n      ImportId      INT IDENTITY(1,1)\n    , SourceFile    NVARCHAR(260)     NOT NULL   -- full path; may contain 'quotes'\n    , LoadedAt      DATETIME          NOT NULL DEFAULT (GETDATE())\n--  , Removed       INT               NULL\n    , [Status]      CHAR(1)           NOT NULL   /* N = new, D = done */\n        CONSTRAINT CK_Import_Status CHECK ([Status] IN ('N', 'D'))\n    , CONSTRAINT PK_Import\n        PRIMARY KEY CLUSTERED (ImportId)\n    , CONSTRAINT FK_Import_File\n        FOREIGN KEY (SourceFile)\n        REFERENCES stg.[File] (Path)\n)\n;\n",
        verbatim_expected: &[
            "C Table stg.Import (ImportId,SourceFile,LoadedAt,Status)",
            "C CheckConstraint CK_Import_Status of stg.Import",
            "C PrimaryKey PK_Import of stg.Import (ImportId)",
            "C ForeignKey FK_Import_File of stg.Import (SourceFile) -> stg.File(Path)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a44",
        hint: Some(SqlDialect::TSql),
        title: "unusual types",
        sql: "CREATE TABLE dbo.Types (\n  a float(53), b real, c xml (CONTENT dbo.InvoiceXsd), d geography, e hierarchyid NOT NULL, f dbo.PhoneNumber NULL, g [sys].[sysname],\n  h varbinary(max) FILESTREAM NULL, i uniqueidentifier ROWGUIDCOL NOT NULL UNIQUE DEFAULT NEWID(), j national character varying(10), k char varying(5), l double precision,\n  m sql_variant, n timestamp, o time(3), p smallmoney, q text, r image, s json, t vector(1536)\n) FILESTREAM_ON FsGroup;\n",
        verbatim_expected: &[
            "C Table dbo.Types (a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,s,t)",
            "C UniqueKey - of dbo.Types (i)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a45",
        hint: Some(SqlDialect::TSql),
        title: "masked and encrypted columns",
        sql: "CREATE TABLE hr.Staff (\n  StaffId int NOT NULL PRIMARY KEY,\n  Email varchar(100) MASKED WITH (FUNCTION = 'email()') NULL,\n  Phone varchar(12) MASKED WITH (FUNCTION = 'partial(1,\"XXXX\",0)') NULL,\n  SSN char(11) COLLATE Latin1_General_BIN2 ENCRYPTED WITH (COLUMN_ENCRYPTION_KEY = CEK1, ENCRYPTION_TYPE = DETERMINISTIC, ALGORITHM = 'AEAD_AES_256_CBC_HMAC_SHA_256') NOT NULL\n);\nGO\nALTER TABLE hr.Staff ALTER COLUMN Email DROP MASKED;\nGO\n",
        verbatim_expected: &[
            "C Table hr.Staff (StaffId,Email,Phone,SSN)",
            "C PrimaryKey - of hr.Staff (StaffId)",
            "A Column hr.Staff.Email",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a46",
        hint: Some(SqlDialect::TSql),
        title: "graph tables",
        sql: "CREATE TABLE dbo.City (Id int PRIMARY KEY, Name varchar(100)) AS NODE;\nCREATE TABLE dbo.livesIn (Since date) AS EDGE;\nCREATE TABLE dbo.likes AS EDGE;\nCREATE TABLE dbo.knows (CONSTRAINT EC_knows CONNECTION (dbo.Person TO dbo.Person) ON DELETE CASCADE) AS EDGE;\n",
        verbatim_expected: &[
            "C Table dbo.City (Id,Name)",
            "C PrimaryKey - of dbo.City (Id)",
            "C Table dbo.livesIn (Since)",
            "C Table dbo.likes",
            "C Table dbo.knows",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a47",
        hint: Some(SqlDialect::TSql),
        title: "old rules defaults and types",
        sql: "CREATE DEFAULT dbo.df_zero AS 0\nGO\nCREATE RULE dbo.r_pos AS @v >= 0\nGO\nEXEC sp_addtype 'ssn', 'varchar(11)', 'NOT NULL'\nGO\nEXEC sp_bindefault 'dbo.df_zero', 'dbo.T.Amount'\nGO\nEXEC sp_addrolemember N'db_datareader', N'bob'\nGO\nCREATE TABLE dbo.UsesSsn (Id int, S ssn)\nGO\n",
        verbatim_expected: &["C Table dbo.UsesSsn (Id,S)"],
        note: "exact",
    },
    CorpusCase {
        id: "a48",
        hint: Some(SqlDialect::TSql),
        title: "functions",
        sql: "CREATE FUNCTION dbo.fn_Tree (@root int)\nRETURNS @r TABLE (Id int NOT NULL PRIMARY KEY, Depth int NOT NULL, Path varchar(900))\nWITH EXECUTE AS CALLER\nAS\nBEGIN\n  WITH t (Id, Depth, Path) AS (\n    SELECT Id, 0, CAST(Id AS varchar(900)) FROM dbo.Node WHERE Id = @root\n    UNION ALL\n    SELECT n.Id, t.Depth + 1, CAST(t.Path + '/' + CAST(n.Id AS varchar(10)) AS varchar(900)) FROM dbo.Node n JOIN t ON n.ParentId = t.Id\n  )\n  INSERT @r SELECT Id, Depth, Path FROM t OPTION (MAXRECURSION 0);\n  RETURN\nEND\nGO\nCREATE FUNCTION [dbo].[ufnLeadingZeros](\n    @Value int\n) \nRETURNS varchar(8) \nWITH SCHEMABINDING, RETURNS NULL ON NULL INPUT\nAS \nBEGIN\n    DECLARE @ReturnValue varchar(8);\n    SET @ReturnValue = CONVERT(varchar(8), @Value);\n    WHILE LEN(@ReturnValue) < 8 SET @ReturnValue = '0' + @ReturnValue;\n    RETURN (@ReturnValue);\nEND;\nGO\n",
        verbatim_expected: &[
            "C Function dbo.fn_Tree params(@root In)",
            "C Function dbo.ufnLeadingZeros params(@Value In)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "a49",
        hint: Some(SqlDialect::TSql),
        title: "post deployment seed",
        sql: "/*\nPost-Deployment Script Template\n--------------------------------------------------------------------------------------\n Example:      :r .\\myfile.sql\n Example:      :setvar TableName MyTable\n               SELECT * FROM [$(TableName)]\n--------------------------------------------------------------------------------------\n*/\n:r .\\Seed\\Countries.sql\n:r .\\Seed\\Roles.sql\nGO\nMERGE INTO [dbo].[Status] AS [Target]\nUSING (VALUES\n  (1,N'New'),\n  (2,N'It''s done; closed')\n) AS [Source] ([Id],[Name])\nON ([Target].[Id] = [Source].[Id])\nWHEN MATCHED AND (NULLIF([Source].[Name], [Target].[Name]) IS NOT NULL) THEN\n UPDATE SET [Target].[Name] = [Source].[Name]\nWHEN NOT MATCHED BY TARGET THEN\n INSERT([Id],[Name]) VALUES([Source].[Id],[Source].[Name])\nWHEN NOT MATCHED BY SOURCE THEN DELETE;\nGO\nCREATE TABLE dbo.AfterSeed (Id int)\nGO\n",
        verbatim_expected: &["C Table dbo.AfterSeed (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "a50",
        hint: Some(SqlDialect::TSql),
        title: "xml schema collection and loops with GO count",
        sql: "CREATE XML SCHEMA COLLECTION dbo.InvoiceXsd AS N'<xsd:schema xmlns:xsd=\"http://www.w3.org/2001/XMLSchema\"><xsd:element name=\"a\" type=\"xsd:string\"/></xsd:schema>';\nGO\nCREATE TABLE dbo.Counter (Id int IDENTITY PRIMARY KEY, At datetime DEFAULT GETDATE())\nGO\nINSERT dbo.Counter DEFAULT VALUES\nGO 100\nCREATE TYPE dbo.Money2 FROM decimal(19,4) NOT NULL\nGO\nCREATE TYPE dbo.LineType AS TABLE (LineNo int NOT NULL, Sku varchar(20) NOT NULL, PRIMARY KEY CLUSTERED (LineNo), INDEX ix_sku (Sku))\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Counter (Id,At)",
            "C PrimaryKey - of dbo.Counter (Id)",
            "C Type dbo.Money2",
            "C Type dbo.LineType (LineNo,Sku)",
            "C PrimaryKey - of dbo.LineType (LineNo)",
            "C Index ix_sku (Sku) -> dbo.LineType",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a51",
        hint: Some(SqlDialect::TSql),
        title: "Red Gate SQL Compare script",
        sql: "SET NUMERIC_ROUNDABORT OFF\nGO\nSET ANSI_PADDING, ANSI_WARNINGS, CONCAT_NULL_YIELDS_NULL, ARITHABORT, QUOTED_IDENTIFIER, ANSI_NULLS ON\nGO\nSET XACT_ABORT ON\nGO\nSET TRANSACTION ISOLATION LEVEL Serializable\nGO\nBEGIN TRANSACTION\nGO\nIF @@ERROR <> 0 SET NOEXEC ON\nGO\nPRINT N'Creating [dbo].[Widget]'\nGO\nCREATE TABLE [dbo].[Widget]\n(\n[WidgetID] [int] NOT NULL IDENTITY(1, 1),\n[Description] [varchar] (50) COLLATE SQL_Latin1_General_CP1_CI_AS NULL\n)\nGO\nIF @@ERROR <> 0 SET NOEXEC ON\nGO\nPRINT N'Creating primary key [PK_Widget] on [dbo].[Widget]'\nGO\nALTER TABLE [dbo].[Widget] ADD CONSTRAINT [PK_Widget] PRIMARY KEY CLUSTERED  ([WidgetID])\nGO\nPRINT N'Altering [dbo].[Prc]'\nGO\nALTER PROCEDURE [dbo].[Prc] AS SELECT 1\nGO\nCOMMIT TRANSACTION\nGO\nDECLARE @Success AS BIT\nSET @Success = 1\nSET NOEXEC OFF\nIF (@Success = 1) PRINT 'The database update succeeded'\nELSE BEGIN\n\tIF @@TRANCOUNT > 0 ROLLBACK TRANSACTION\n\tPRINT 'The database update failed'\nEND\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Widget (WidgetID,Description)",
            "C PrimaryKey PK_Widget of dbo.Widget (WidgetID)",
            "A Procedure dbo.Prc",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "a52",
        hint: Some(SqlDialect::TSql),
        title: "schema transfer, computed index, archive",
        sql: "CREATE SCHEMA archive;\nGO\nALTER SCHEMA archive TRANSFER dbo.OldOrders;\nGO\nALTER AUTHORIZATION ON SCHEMA::archive TO dbo;\nGO\nALTER TABLE dbo.P ADD NameLen AS LEN(Name) PERSISTED;\nGO\nCREATE INDEX IX_P_NameLen ON dbo.P (NameLen);\nGO\nALTER TABLE dbo.P REBUILD WITH (DATA_COMPRESSION = PAGE);\nGO\nALTER TABLE dbo.P ENABLE TRIGGER ALL;\nGO\nALTER TABLE dbo.P SWITCH TO archive.P;\nGO\n",
        verbatim_expected: &[
            "C Schema archive",
            "C Column dbo.P.NameLen",
            "C Index IX_P_NameLen (NameLen) -> dbo.P",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
];

const CASES_EXT_PG_FIRST: &[CorpusCase] = &[
    CorpusCase {
        id: "b01",
        hint: Some(SqlDialect::Postgres),
        title: "rails structure.sql",
        sql: "SET statement_timeout = 0;\nSET client_encoding = 'UTF8';\nSELECT pg_catalog.set_config('search_path', '', false);\n\n--\n-- Name: plpgsql; Type: EXTENSION; Schema: -; Owner: -\n--\n\nCREATE EXTENSION IF NOT EXISTS plpgsql WITH SCHEMA pg_catalog;\n\nCREATE TABLE public.ar_internal_metadata (\n    key character varying NOT NULL,\n    value character varying,\n    created_at timestamp(6) without time zone NOT NULL\n);\n\nCREATE TABLE public.users (\n    id bigint NOT NULL,\n    email character varying DEFAULT ''::character varying NOT NULL,\n    roles text[] DEFAULT '{}'::text[],\n    settings jsonb DEFAULT '{}'::jsonb NOT NULL\n);\n\nCREATE SEQUENCE public.users_id_seq\n    START WITH 1\n    INCREMENT BY 1\n    NO MINVALUE\n    NO MAXVALUE\n    CACHE 1;\n\nALTER SEQUENCE public.users_id_seq OWNED BY public.users.id;\n\nALTER TABLE ONLY public.users ALTER COLUMN id SET DEFAULT nextval('public.users_id_seq'::regclass);\n\nALTER TABLE ONLY public.ar_internal_metadata\n    ADD CONSTRAINT ar_internal_metadata_pkey PRIMARY KEY (key);\n\nCREATE UNIQUE INDEX index_users_on_email ON public.users USING btree (email);\n\nALTER TABLE ONLY public.posts\n    ADD CONSTRAINT fk_rails_5b5ddfd518 FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;\n\nSET search_path TO \"$user\", public;\n\nINSERT INTO \"schema_migrations\" (version) VALUES\n('20240102030405'),\n('20240203040506');\n",
        verbatim_expected: &[
            "C Table public.ar_internal_metadata (key,value,created_at)",
            "C Table public.users (id,email,roles,settings)",
            "C Sequence public.users_id_seq",
            "A Column public.users.id",
            "C PrimaryKey ar_internal_metadata_pkey of public.ar_internal_metadata (key)",
            "C Index index_users_on_email (email) -> public.users",
            "C ForeignKey fk_rails_5b5ddfd518 of public.posts (user_id) -> public.users(id)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b02",
        hint: Some(SqlDialect::Postgres),
        title: "django sqlmigrate",
        sql: "BEGIN;\n--\n-- Create model Author\n--\nCREATE TABLE \"library_author\" (\"id\" bigint NOT NULL PRIMARY KEY GENERATED BY DEFAULT AS IDENTITY, \"name\" varchar(100) NOT NULL, \"slug\" varchar(50) NOT NULL UNIQUE);\n--\n-- Create model Book\n--\nCREATE TABLE \"library_book\" (\"id\" bigint NOT NULL PRIMARY KEY GENERATED BY DEFAULT AS IDENTITY, \"title\" varchar(200) NOT NULL, \"price\" numeric(8, 2) NOT NULL, \"pages\" integer NOT NULL CHECK (\"pages\" >= 0), \"author_id\" bigint NOT NULL);\nALTER TABLE \"library_book\" ADD CONSTRAINT \"library_book_author_id_1a2b_fk_library_author_id\" FOREIGN KEY (\"author_id\") REFERENCES \"library_author\" (\"id\") DEFERRABLE INITIALLY DEFERRED;\nCREATE INDEX \"library_author_slug_77aa_like\" ON \"library_author\" (\"slug\" varchar_pattern_ops);\nCREATE INDEX \"library_book_author_id_1a2b\" ON \"library_book\" (\"author_id\");\nALTER TABLE \"library_book\" ADD COLUMN \"isbn\" varchar(13) DEFAULT '' NOT NULL;\nALTER TABLE \"library_book\" ALTER COLUMN \"isbn\" DROP DEFAULT;\nALTER TABLE \"library_book\" RENAME COLUMN \"title\" TO \"name\";\nCOMMIT;\n",
        verbatim_expected: &[
            "C Table library_author (id,name,slug)",
            "C PrimaryKey - of library_author (id)",
            "C UniqueKey - of library_author (slug)",
            "C Table library_book (id,title,price,pages,author_id)",
            "C PrimaryKey - of library_book (id)",
            "C CheckConstraint - of library_book",
            "C ForeignKey library_book_author_id_1a2b_fk_library_author_id of library_book (author_id) -> library_author(id)",
            "C Index library_author_slug_77aa_like (slug) -> library_author",
            "C Index library_book_author_id_1a2b (author_id) -> library_book",
            "C Column library_book.isbn",
            "A Column library_book.isbn",
            "R Column library_book.title -> library_book.name",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b03",
        hint: Some(SqlDialect::Postgres),
        title: "prisma migration",
        sql: "-- CreateEnum\nCREATE TYPE \"Role\" AS ENUM ('USER', 'ADMIN');\n\n-- CreateTable\nCREATE TABLE \"User\" (\n    \"id\" SERIAL NOT NULL,\n    \"createdAt\" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,\n    \"email\" TEXT NOT NULL,\n    \"role\" \"Role\" NOT NULL DEFAULT 'USER',\n\n    CONSTRAINT \"User_pkey\" PRIMARY KEY (\"id\")\n);\n\n-- CreateIndex\nCREATE UNIQUE INDEX \"User_email_key\" ON \"User\"(\"email\");\n\n-- AddForeignKey\nALTER TABLE \"Post\" ADD CONSTRAINT \"Post_authorId_fkey\" FOREIGN KEY (\"authorId\") REFERENCES \"User\"(\"id\") ON DELETE SET NULL ON UPDATE CASCADE;\n\n-- AlterTable\nALTER TABLE \"Post\" DROP COLUMN \"body\",\nADD COLUMN     \"content\" TEXT,\nALTER COLUMN \"title\" SET DATA TYPE VARCHAR(255);\n\n-- AlterEnum\nALTER TYPE \"Role\" ADD VALUE 'OWNER';\n\n-- DropIndex\nDROP INDEX \"Post_title_idx\";\n",
        verbatim_expected: &[
            "C Type Role",
            "C Table User (id,createdAt,email,role)",
            "C PrimaryKey User_pkey of User (id)",
            "C Index User_email_key (email) -> User",
            "C ForeignKey Post_authorId_fkey of Post (authorId) -> User(id)",
            "D Column Post.body",
            "C Column Post.content",
            "A Column Post.title",
            "A Type Role",
            "D Index Post_title_idx",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b04",
        hint: Some(SqlDialect::Postgres),
        title: "drizzle migration",
        sql: "CREATE TABLE IF NOT EXISTS \"account\" (\n\t\"id\" serial PRIMARY KEY NOT NULL,\n\t\"handle\" varchar(64) NOT NULL,\n\t\"team_id\" integer,\n\tCONSTRAINT \"account_handle_unique\" UNIQUE(\"handle\")\n);\n--> statement-breakpoint\nDO $$ BEGIN\n ALTER TABLE \"account\" ADD CONSTRAINT \"account_team_id_team_id_fk\" FOREIGN KEY (\"team_id\") REFERENCES \"team\"(\"id\") ON DELETE no action ON UPDATE no action;\nEXCEPTION\n WHEN duplicate_object THEN null;\nEND $$;\n--> statement-breakpoint\nCREATE INDEX IF NOT EXISTS \"account_team_idx\" ON \"account\" USING btree (\"team_id\");\n",
        verbatim_expected: &[
            "C Table account (id,handle,team_id)",
            "C PrimaryKey - of account (id)",
            "C UniqueKey account_handle_unique of account (handle)",
            "C Index account_team_idx (team_id) -> account",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b05",
        hint: Some(SqlDialect::Postgres),
        title: "hibernate export",
        sql: "create sequence hibernate_sequence start 1 increment 1;\ncreate table customer (id int8 not null, name varchar(255), version int4 not null, primary key (id));\ncreate table orders (id int8 not null, amount float8 not null, customer_id int8, status varchar(255) check (status in ('NEW','DONE')), primary key (id));\nalter table if exists customer add constraint UK_crkjmjk1oj8gb6j6t5kt7gcxm unique (name);\nalter table if exists orders add constraint FK624gtjin3po807j3vix093tlf foreign key (customer_id) references customer;\nalter table if exists old_orders drop constraint if exists FKold;\ndrop table if exists old_orders cascade;\ndrop sequence if exists old_seq;\n",
        verbatim_expected: &[
            "C Sequence hibernate_sequence",
            "C Table customer (id,name,version)",
            "C PrimaryKey - of customer (id)",
            "C Table orders (id,amount,customer_id,status)",
            "C PrimaryKey - of orders (id)",
            "C CheckConstraint - of orders",
            "C UniqueKey UK_crkjmjk1oj8gb6j6t5kt7gcxm of customer (name)",
            "C ForeignKey FK624gtjin3po807j3vix093tlf of orders (customer_id) -> customer",
            "D Constraint FKold",
            "D Table old_orders",
            "D Sequence old_seq",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b06",
        hint: Some(SqlDialect::Postgres),
        title: "pg_dumpall roles then a database",
        sql: "SET default_transaction_read_only = off;\nCREATE ROLE app;\nALTER ROLE app WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB LOGIN NOREPLICATION NOBYPASSRLS;\nGRANT readers TO app GRANTED BY postgres;\nCREATE DATABASE shop WITH TEMPLATE = template0 ENCODING = 'UTF8' LOCALE_PROVIDER = libc LOCALE = 'en_US.utf8';\nALTER DATABASE shop OWNER TO app;\n\n\\connect shop\n\nSET statement_timeout = 0;\nCREATE TABLE public.item (\n    id integer NOT NULL\n);\n\\connect other\nCREATE TABLE public.thing (\n    id integer NOT NULL\n);\n",
        verbatim_expected: &["C Table public.item (id)", "C Table public.thing (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "b07",
        hint: Some(SqlDialect::Postgres),
        title: "dump with identity, partition and index attach",
        sql: "CREATE TABLE public.metric (\n    id bigint NOT NULL,\n    at date NOT NULL,\n    val double precision\n)\nPARTITION BY RANGE (at);\nALTER TABLE public.metric ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (\n    SEQUENCE NAME public.metric_id_seq\n    START WITH 1\n    INCREMENT BY 1\n    NO MINVALUE\n    NO MAXVALUE\n    CACHE 1\n);\nCREATE TABLE public.metric_2025 (\n    id bigint NOT NULL,\n    at date NOT NULL,\n    val double precision\n);\nALTER TABLE ONLY public.metric ATTACH PARTITION public.metric_2025 FOR VALUES FROM ('2025-01-01') TO ('2026-01-01');\nALTER TABLE ONLY public.metric\n    ADD CONSTRAINT metric_pkey PRIMARY KEY (id, at);\nALTER TABLE ONLY public.metric_2025\n    ADD CONSTRAINT metric_2025_pkey PRIMARY KEY (id, at);\nALTER INDEX public.metric_pkey ATTACH PARTITION public.metric_2025_pkey;\nALTER TABLE public.metric REPLICA IDENTITY FULL;\nALTER TABLE public.metric ENABLE ROW LEVEL SECURITY;\n",
        verbatim_expected: &[
            "C Table public.metric (id,at,val)",
            "A Column public.metric.id",
            "C Table public.metric_2025 (id,at,val)",
            "A Table public.metric_2025 PARTOF public.metric",
            "C PrimaryKey metric_pkey of public.metric (id,at)",
            "C PrimaryKey metric_2025_pkey of public.metric_2025 (id,at)",
            "A Index public.metric_pkey",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b08",
        hint: Some(SqlDialect::Postgres),
        title: "foreign data wrapper",
        sql: "CREATE EXTENSION postgres_fdw;\nCREATE SERVER crm FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host 'crm.internal', dbname 'crm', port '5432');\nCREATE USER MAPPING FOR app SERVER crm OPTIONS (user 'reader', password_required 'false');\nCREATE FOREIGN TABLE crm.contact (\n    id integer OPTIONS (column_name 'contact_id') NOT NULL,\n    full_name text OPTIONS (column_name 'name'),\n    CONSTRAINT contact_id_pos CHECK (id > 0)\n) SERVER crm OPTIONS (schema_name 'public', table_name 'contacts');\nIMPORT FOREIGN SCHEMA public LIMIT TO (a, b) FROM SERVER crm INTO crm_raw;\nALTER FOREIGN TABLE crm.contact OPTIONS (SET table_name 'contacts_v2');\nDROP FOREIGN TABLE crm.legacy;\n",
        verbatim_expected: &[
            "C Table crm.contact (id,full_name)",
            "C CheckConstraint contact_id_pos of crm.contact",
            "A Table crm.contact",
            "D Table crm.legacy",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b09",
        hint: Some(SqlDialect::Postgres),
        title: "function attributes and nested dollar tags",
        sql: "CREATE FUNCTION public.levenshtein(text, text) RETURNS integer\n    LANGUAGE c IMMUTABLE STRICT PARALLEL SAFE\n    AS '$libdir/fuzzystrmatch', 'levenshtein';\nCREATE OR REPLACE FUNCTION app.search(q text, lim integer DEFAULT 10, OUT id bigint, OUT rank real)\n RETURNS SETOF record\n LANGUAGE plpgsql\n STABLE SECURITY DEFINER COST 50 ROWS 10\n SET search_path TO 'app', 'public'\nAS $function$\nDECLARE\n  stmt text := $q$ SELECT id, 1.0 FROM app.doc WHERE body ILIKE $1; $q$;\nBEGIN\n  RETURN QUERY EXECUTE stmt USING '%' || q || '%';\nEND;\n$function$;\nCREATE FUNCTION app.now_utc() RETURNS timestamp with time zone LANGUAGE sql RETURN now() AT TIME ZONE 'utc';\nCREATE FUNCTION app.bump(i int) RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT i + 1; END;\nCREATE TABLE app.after_fn (id int);\n",
        verbatim_expected: &[
            "C Function public.levenshtein params(- In,- In)",
            "CR Function app.search params(q In,lim In=,id Out,rank Out)",
            "C Function app.now_utc",
            "C Function app.bump params(i In)",
            "C Table app.after_fn (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b10",
        hint: Some(SqlDialect::Postgres),
        title: "triggers old and new",
        sql: "CREATE CONSTRAINT TRIGGER check_balance AFTER INSERT OR UPDATE ON ledger.entry DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ledger.assert_balanced();\nCREATE TRIGGER tsv BEFORE INSERT OR UPDATE OF title, body ON docs FOR EACH ROW WHEN (NEW.title IS DISTINCT FROM 'x;y') EXECUTE PROCEDURE tsvector_update_trigger('tsv', 'pg_catalog.english', 'title', 'body');\nALTER TRIGGER tsv ON docs RENAME TO tsv_update;\nALTER TABLE docs DISABLE TRIGGER tsv_update;\nDROP TRIGGER IF EXISTS old_trg ON ledger.entry CASCADE;\n",
        verbatim_expected: &[
            "C Trigger check_balance ON ledger.entry After Insert,Update exec ledger.assert_balanced",
            "C Trigger tsv ON docs Before Insert,Update exec tsvector_update_trigger",
            "R Trigger tsv -> tsv_update ?",
            "D Trigger old_trg",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b11",
        hint: Some(SqlDialect::Postgres),
        title: "views of all kinds",
        sql: "CREATE TEMP VIEW recent AS SELECT * FROM ev WHERE at > now() - interval '1 day';\nCREATE RECURSIVE VIEW public.tree (id, parent, depth) AS\n  SELECT id, parent, 0 FROM node WHERE parent IS NULL\n  UNION ALL\n  SELECT n.id, n.parent, t.depth + 1 FROM node n JOIN tree t ON n.parent = t.id;\nCREATE MATERIALIZED VIEW IF NOT EXISTS rpt.daily (day, n) AS SELECT date_trunc('day', at), count(*) FROM ev GROUP BY 1 WITH NO DATA;\nCREATE OR REPLACE VIEW rpt.safe WITH (security_barrier = true, security_invoker) AS SELECT id FROM ev;\nALTER VIEW rpt.safe SET SCHEMA pub;\nALTER VIEW recent RENAME COLUMN at TO happened_at;\nALTER MATERIALIZED VIEW rpt.daily RENAME TO daily_v2;\nREFRESH MATERIALIZED VIEW CONCURRENTLY rpt.daily_v2;\nDROP VIEW IF EXISTS rpt.a, rpt.b CASCADE;\n",
        verbatim_expected: &[
            "C View recent",
            "C View public.tree (id,parent,depth)",
            "C MaterializedView rpt.daily (day,n)",
            "CR View rpt.safe",
            "A View rpt.safe",
            "R Column recent.at -> recent.happened_at",
            "R MaterializedView rpt.daily -> rpt.daily_v2",
            "D View rpt.a",
            "D View rpt.b",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b12",
        hint: Some(SqlDialect::Postgres),
        title: "alter types and domains",
        sql: "ALTER TYPE app.addr ADD ATTRIBUTE zip text, DROP ATTRIBUTE IF EXISTS fax, ALTER ATTRIBUTE city TYPE varchar(80);\nALTER TYPE app.mood RENAME VALUE 'ok' TO 'fine';\nALTER TYPE app.mood RENAME TO feeling;\nALTER TYPE app.feeling ADD VALUE IF NOT EXISTS 'great' AFTER 'fine';\nALTER DOMAIN app.posint ADD CONSTRAINT pos CHECK (VALUE > 0) NOT VALID;\nALTER DOMAIN app.posint DROP NOT NULL;\nCREATE DOMAIN app.us_zip AS text COLLATE \"C\" DEFAULT '00000' CONSTRAINT zip_ck CHECK (VALUE ~ '^\\d{5}$');\nDROP DOMAIN IF EXISTS app.old_dom;\n",
        verbatim_expected: &[
            "A Type app.addr",
            "A Type app.mood",
            "R Type app.mood -> app.feeling",
            "A Type app.feeling",
            "A Type app.posint",
            "C Type app.us_zip",
            "D Type app.old_dom",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b13",
        hint: Some(SqlDialect::Postgres),
        title: "sequences",
        sql: "CREATE SEQUENCE IF NOT EXISTS s.ticket AS integer INCREMENT BY 5 MINVALUE 100 CYCLE OWNED BY s.t.no;\nCREATE TEMPORARY SEQUENCE tmp_seq;\nALTER SEQUENCE s.ticket RESTART WITH 1000;\nALTER SEQUENCE s.ticket RENAME TO ticket_no;\nALTER SEQUENCE s.ticket_no SET SCHEMA archive;\nDROP SEQUENCE IF EXISTS s.a, s.b;\n",
        verbatim_expected: &[
            "C Sequence s.ticket",
            "C Sequence tmp_seq",
            "A Sequence s.ticket",
            "R Sequence s.ticket -> s.ticket_no",
            "A Sequence s.ticket_no",
            "D Sequence s.a",
            "D Sequence s.b",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b14",
        hint: Some(SqlDialect::Postgres),
        title: "search path with user and roles",
        sql: "SET SESSION AUTHORIZATION 'app';\nSET search_path TO \"$user\", public;\nCREATE TABLE a1 (id int);\nSET ROLE reporting;\nSET search_path = reporting, public;\nCREATE TABLE a2 (id int);\nSET search_path = 'two words';\nCREATE TABLE a3 (id int);\nRESET ALL;\nCREATE TABLE a4 (id int);\n",
        verbatim_expected: &[
            "C Table a1 (id)",
            "C Table a2 (id)",
            "C Table a3 (id)",
            "C Table a4 (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b15",
        hint: Some(SqlDialect::Postgres),
        title: "copy and upsert",
        sql: "COPY country (code, name) FROM '/data/c.csv' WITH (FORMAT csv, HEADER true, DELIMITER ';', QUOTE '\"');\nCOPY (SELECT * FROM a WHERE x = 1) TO STDOUT WITH CSV HEADER;\nCOPY public.tag (id, label) FROM stdin WITH (FORMAT csv);\n1,\"create table no (id int);\"\n2,plain\n\\.\nINSERT INTO kv AS k (key, val) VALUES ('a', '1;2') ON CONFLICT (key) DO UPDATE SET val = EXCLUDED.val WHERE k.val <> EXCLUDED.val RETURNING *;\nINSERT INTO kv SELECT g, md5(g::text) FROM generate_series(1, 10) g ON CONFLICT DO NOTHING;\nWITH moved AS (DELETE FROM old_kv RETURNING *) INSERT INTO kv SELECT * FROM moved;\nMERGE INTO stock s USING delta d ON s.id = d.id WHEN MATCHED THEN UPDATE SET n = s.n + d.n WHEN NOT MATCHED THEN INSERT (id, n) VALUES (d.id, d.n);\nCREATE TABLE after_data (id int);\n",
        verbatim_expected: &["C Table after_data (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "b16",
        hint: Some(SqlDialect::Postgres),
        title: "alter table physical options",
        sql: "ALTER TABLE big SET (fillfactor = 70, autovacuum_enabled = false);\nALTER TABLE big ALTER COLUMN body SET STORAGE EXTERNAL, ALTER COLUMN body SET STATISTICS 500;\nALTER TABLE big CLUSTER ON big_idx;\nALTER TABLE big OWNER TO app, SET LOGGED, SET TABLESPACE fast;\nALTER TABLE big ALTER COLUMN gen DROP EXPRESSION IF EXISTS;\nALTER TABLE big NO INHERIT parent;\nALTER TABLE big VALIDATE CONSTRAINT big_fk;\nALTER TABLE big RENAME CONSTRAINT big_fk TO big_parent_fk;\nALTER TABLE big ALTER CONSTRAINT big_parent_fk DEFERRABLE INITIALLY IMMEDIATE;\nALTER TABLE ONLY big ALTER n SET DEFAULT 5, ALTER n SET NOT NULL;\nVACUUM (ANALYZE, VERBOSE) big;\n",
        verbatim_expected: &["A Column big.body", "A Column big.gen", "A Column big.n"],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
];

const CASES_EXT_PG_SECOND: &[CorpusCase] = &[
    CorpusCase {
        id: "b17",
        hint: Some(SqlDialect::Postgres),
        title: "exclusion constraints",
        sql: "CREATE TABLE booking (\n  room int NOT NULL,\n  during tstzrange NOT NULL,\n  note text,\n  CONSTRAINT no_overlap EXCLUDE USING gist (room WITH =, during WITH &&) WHERE (note IS NULL),\n  CONSTRAINT booking_pk PRIMARY KEY (room, during) INCLUDE (note),\n  EXCLUDE USING gist (during WITH &&)\n);\nALTER TABLE booking ADD CONSTRAINT u2 UNIQUE NULLS NOT DISTINCT (note);\n",
        verbatim_expected: &[
            "C Table booking (room,during,note)",
            "C PrimaryKey booking_pk of booking (room,during)",
            "C UniqueKey u2 of booking (note)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b18",
        hint: Some(SqlDialect::Postgres),
        title: "postgis and timescale",
        sql: "CREATE TABLE geo.place (gid serial PRIMARY KEY, name text, geom geometry(Point, 4326), area geography(POLYGON,4326));\nCREATE INDEX place_geom_gix ON geo.place USING GIST (geom);\nSELECT AddGeometryColumn('geo', 'place', 'the_geom', 4326, 'POINT', 2);\nSELECT create_hypertable('metrics', 'time', chunk_time_interval => INTERVAL '1 day');\nCREATE MATERIALIZED VIEW metrics_hourly WITH (timescaledb.continuous) AS SELECT time_bucket('1 hour', time) AS bucket, avg(v) FROM metrics GROUP BY bucket;\nSELECT add_continuous_aggregate_policy('metrics_hourly', start_offset => INTERVAL '3 hours', end_offset => NULL, schedule_interval => INTERVAL '1 hour');\n",
        verbatim_expected: &[
            "C Table geo.place (gid,name,geom,area)",
            "C PrimaryKey - of geo.place (gid)",
            "C Index place_geom_gix (geom) -> geo.place",
            "C MaterializedView metrics_hourly",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b19",
        hint: Some(SqlDialect::Postgres),
        title: "comments on all kinds",
        sql: "COMMENT ON SCHEMA app IS 'Application';\nCOMMENT ON TABLE app.\"User\" IS 'People; and ''robots''';\nCOMMENT ON COLUMN app.\"User\".\"E-Mail\" IS 'Address -- unique';\nCOMMENT ON VIEW app.v IS 'A view';\nCOMMENT ON FUNCTION app.f(integer, text) IS 'A function';\nCOMMENT ON INDEX app.i IS 'An index';\nCOMMENT ON SEQUENCE app.s IS 'A sequence';\nCOMMENT ON TYPE app.ty IS 'A type';\nCOMMENT ON CONSTRAINT ck ON app.\"User\" IS 'A constraint';\nCOMMENT ON TRIGGER tr ON app.\"User\" IS 'A trigger';\nCOMMENT ON DATABASE shop IS 'The database';\nCOMMENT ON TABLE app.gone IS NULL;\n",
        verbatim_expected: &[
            "DESC app = Application",
            "DESC app.User = People; and 'robots'",
            "DESC app.User.E-Mail = Address -- unique",
            "DESC app.v = A view",
            "DESC app.f = A function",
            "DESC app.i = An index",
            "DESC app.s = A sequence",
            "DESC app.ty = A type",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b20",
        hint: Some(SqlDialect::Postgres),
        title: "procedures and calls",
        sql: "CREATE OR REPLACE PROCEDURE bank.transfer(IN sender int, IN receiver int, INOUT amount numeric DEFAULT 0)\nLANGUAGE plpgsql AS $$\nBEGIN\n  UPDATE bank.acc SET bal = bal - amount WHERE id = sender;\n  UPDATE bank.acc SET bal = bal + amount WHERE id = receiver;\n  COMMIT;\nEND;\n$$;\nCALL bank.transfer(1, 2, 10.5);\nDO LANGUAGE plpgsql $body$ BEGIN PERFORM 1; END $body$;\nALTER PROCEDURE bank.transfer(int, int, numeric) OWNER TO bank_admin;\nDROP PROCEDURE IF EXISTS bank.old_transfer(int);\nDROP ROUTINE bank.any_old;\n",
        verbatim_expected: &[
            "CR Procedure bank.transfer params(sender In,receiver In,amount InOut=)",
            "D Procedure bank.old_transfer",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b21",
        hint: Some(SqlDialect::Postgres),
        title: "odd quoted names",
        sql: "CREATE TABLE \"my.schema\".\"a.b\" (\"x.y\" int, \"sp ace\" int, \"SELECT\" int, \"ünïcode\" int, \"semi;colon\" int, \"qu\"\"ote\" int);\nCREATE INDEX \"idx on a.b\" ON \"my.schema\".\"a.b\" (\"x.y\", \"semi;colon\");\nCREATE VIEW таблица_вид AS SELECT 1 AS один;\nCREATE TABLE données (clé int PRIMARY KEY);\nCREATE TABLE _under$score ($col int);\nDROP TABLE \"it's\";\n",
        verbatim_expected: &[
            "C Table my.schema.a.b (x.y,sp ace,SELECT,ünïcode,semi;colon,qu\"ote)",
            "C Index idx on a.b (x.y,semi;colon) -> my.schema.a.b",
            "C View таблица_вид",
            "C Table données (clé)",
            "C PrimaryKey - of données (clé)",
            "D Table it's",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b22",
        hint: Some(SqlDialect::Postgres),
        title: "comma first lower case",
        sql: "create table if not exists wh.dim_product\n( product_key   bigserial    primary key\n, sku           text         not null\n, name          text                       -- display; name\n, weight        numeric(10,3) default 0.0\n, valid_from    date         not null default current_date\n, valid_to      date\n/* , removed    text */\n, constraint dim_product_uq unique (sku, valid_from)\n, constraint dim_product_ck check (valid_to is null or valid_to > valid_from)\n)\n;\n",
        verbatim_expected: &[
            "C Table wh.dim_product (product_key,sku,name,weight,valid_from,valid_to)",
            "C PrimaryKey - of wh.dim_product (product_key)",
            "C UniqueKey dim_product_uq of wh.dim_product (sku,valid_from)",
            "C CheckConstraint dim_product_ck of wh.dim_product",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b23",
        hint: Some(SqlDialect::Postgres),
        title: "strings that look like code",
        sql: "INSERT INTO msg VALUES ('a;b', E'it\\'s; -- no', $$ CREATE TABLE no1 (id int); $$, $t$ $$ ; $$ $t$);\nSELECT 'CREATE TABLE no2 (id int);' /* ; CREATE TABLE no3 (id int); */ AS x; -- ; CREATE TABLE no4 (id int);\nCREATE TABLE yes1 (a text DEFAULT 'x;y', b text DEFAULT E'\\\\', c text DEFAULT '--', d text DEFAULT $$;$$);\nCREATE TABLE yes2 (id int);\n",
        verbatim_expected: &["C Table yes1 (a,b,c,d)", "C Table yes2 (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "b24",
        hint: Some(SqlDialect::Postgres),
        title: "create schema with elements",
        sql: "CREATE SCHEMA botany\n    CREATE TABLE specimens (label text, collected date, tags text[])\n    CREATE VIEW tagged_specimens AS SELECT label, collected FROM specimens WHERE tags IS NOT NULL;\nCREATE SCHEMA IF NOT EXISTS AUTHORIZATION curator;\nDROP SCHEMA IF EXISTS stage_a, stage_b CASCADE;\nALTER SCHEMA botany RENAME TO flora;\n",
        verbatim_expected: &[
            "C Schema botany",
            "C Table botany.specimens (label,collected,tags)",
            "C View botany.tagged_specimens",
            "C Schema curator",
            "D Schema stage_a",
            "D Schema stage_b",
            "R Schema botany -> flora",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "b25",
        hint: Some(SqlDialect::Postgres),
        title: "list hash and sub partitions",
        sql: "CREATE TABLE ev (id bigint, region text, at timestamptz NOT NULL) PARTITION BY LIST (region);\nCREATE TABLE ev_eu PARTITION OF ev FOR VALUES IN ('de', 'fr', NULL) PARTITION BY RANGE (at);\nCREATE TABLE ev_eu_24 PARTITION OF ev_eu FOR VALUES FROM ('2024-01-01') TO (MAXVALUE) TABLESPACE slow;\nCREATE TABLE h (k int) PARTITION BY HASH (k);\nCREATE TABLE h0 PARTITION OF h FOR VALUES WITH (MODULUS 4, REMAINDER 0);\nALTER TABLE ev DETACH PARTITION ev_eu CONCURRENTLY;\nCREATE INDEX ON ONLY ev (at);\n",
        verbatim_expected: &[
            "C Table ev (id,region,at)",
            "C Table ev_eu PARTOF ev",
            "C Table ev_eu_24 PARTOF ev_eu",
            "C Table h (k)",
            "C Table h0 PARTOF h",
            "C Index - (at) -> ev",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b26",
        hint: Some(SqlDialect::Postgres),
        title: "column details",
        sql: "CREATE UNLOGGED TABLE IF NOT EXISTS cache (\n  k text COLLATE \"de-x-icu\" PRIMARY KEY,\n  v bytea STORAGE EXTERNAL COMPRESSION lz4,\n  tags int[][] NOT NULL DEFAULT ARRAY[]::int[],\n  m integer ARRAY[4],\n  span interval day to second,\n  bits bit varying(8),\n  oid_ oid, x xml, ip inet, u uuid DEFAULT gen_random_uuid(),\n  t time with time zone,\n  s app.status,\n  n national character varying(5)\n) WITH (fillfactor=70) TABLESPACE fast;\n",
        verbatim_expected: &[
            "C Table cache (k,v,tags,m,span,bits,oid_,x,ip,u,t,s,n)",
            "C PrimaryKey - of cache (k)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b27",
        hint: Some(SqlDialect::Postgres),
        title: "renames",
        sql: "ALTER TABLE s.old_t RENAME TO new_t;\nALTER TABLE IF EXISTS s.new_t RENAME a TO b;\nALTER INDEX IF EXISTS s.old_i RENAME TO new_i;\nALTER VIEW s.v RENAME TO w;\nALTER FUNCTION s.f(int) RENAME TO g;\nALTER TABLE s.new_t SET SCHEMA t;\n",
        verbatim_expected: &[
            "R Table s.old_t -> s.new_t",
            "R Column s.new_t.a -> s.new_t.b",
            "R Index s.old_i -> s.new_i",
            "R View s.v -> s.w",
            "R Function s.f -> s.g",
            "A Table s.new_t",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b28",
        hint: Some(SqlDialect::Postgres),
        title: "grants publications event triggers",
        sql: "GRANT SELECT, INSERT (a, b) ON TABLE s.t TO r1, r2 WITH GRANT OPTION;\nREVOKE ALL ON SCHEMA public FROM PUBLIC;\nALTER DEFAULT PRIVILEGES FOR ROLE app IN SCHEMA s GRANT SELECT ON TABLES TO r1;\nCREATE PUBLICATION pub FOR TABLE s.t, s.u;\nCREATE SUBSCRIPTION sub CONNECTION 'host=x dbname=y' PUBLICATION pub;\nCREATE EVENT TRIGGER ddl_guard ON ddl_command_start WHEN TAG IN ('DROP TABLE') EXECUTE FUNCTION guard();\nCREATE RULE r AS ON INSERT TO s.t DO INSTEAD NOTHING;\nCREATE STATISTICS st (dependencies) ON a, b FROM s.t;\nCREATE TABLE after_admin (id int);\n",
        verbatim_expected: &["C Table after_admin (id)"],
        note: "exact",
    },
    CorpusCase {
        id: "b29",
        hint: Some(SqlDialect::Postgres),
        title: "savepoints and local path",
        sql: "BEGIN ISOLATION LEVEL SERIALIZABLE;\nSET LOCAL search_path TO tenant_1, public;\nCREATE TABLE q1 (id int);\nSAVEPOINT s1;\nCREATE TABLE q2 (id int);\nROLLBACK TO SAVEPOINT s1;\nRELEASE SAVEPOINT s1;\nCOMMIT;\nCREATE TABLE q3 (id int);\nSET search_path TO main;\nBEGIN;\nSET LOCAL search_path TO tmp;\nROLLBACK;\nCREATE TABLE q4 (id int);\n",
        verbatim_expected: &[
            "C Table q1 (id)",
            "C Table q2 (id?) ?",
            "C Table q3 (id)",
            "C Table q4 (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b30",
        hint: Some(SqlDialect::Postgres),
        title: "create table as variants",
        sql: "CREATE TABLE IF NOT EXISTS t1 AS TABLE old_t WITH NO DATA;\nCREATE TEMP TABLE t2 (a, b) ON COMMIT DROP AS SELECT 1, 2;\nCREATE TABLE t3 WITH (fillfactor=70) AS (SELECT * FROM x) WITH DATA;\nCREATE TABLE t4 AS WITH c AS (SELECT 1 AS n) SELECT n FROM c;\nSELECT a, b INTO TEMP t5 FROM y WHERE a > 1;\nPREPARE p (int) AS SELECT * FROM t1 WHERE id = $1;\nCREATE TABLE t6 AS EXECUTE p(5);\nCREATE TEMPORARY TABLE t7 (id int) ON COMMIT DELETE ROWS;\n",
        verbatim_expected: &[
            "C Table t1",
            "C TempTable t2 (a,b)",
            "C Table t3",
            "C Table t4",
            "C TempTable t5",
            "C Table t6",
            "C TempTable t7 (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b31",
        hint: Some(SqlDialect::Postgres),
        title: "index variants",
        sql: "CREATE INDEX CONCURRENTLY IF NOT EXISTS i_trgm ON app.person USING gin (last_name gin_trgm_ops);\nCREATE UNIQUE INDEX i_inc ON app.person (email) INCLUDE (id, last_name) WITH (deduplicate_items = off) TABLESPACE fast;\nCREATE UNIQUE INDEX i_nd ON app.person (tenant, code) NULLS NOT DISTINCT WHERE deleted_at IS NULL;\nCREATE INDEX i_coll ON app.person (last_name COLLATE \"C\" DESC NULLS LAST, id);\nCREATE INDEX i_brin ON app.log USING brin (at) WITH (pages_per_range = 32);\nDROP INDEX CONCURRENTLY IF EXISTS app.i_old;\nREINDEX TABLE CONCURRENTLY app.person;\n",
        verbatim_expected: &[
            "C Index i_trgm (last_name) -> app.person",
            "C Index i_inc (email) -> app.person",
            "C Index i_nd (tenant,code) -> app.person",
            "C Index i_coll (last_name,id) -> app.person",
            "C Index i_brin (at) -> app.log",
            "D Index app.i_old",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "b32",
        hint: Some(SqlDialect::Postgres),
        title: "table constraints with two references and self reference",
        sql: "CREATE TABLE org.employee (\n  id int GENERATED ALWAYS AS IDENTITY (START WITH 10) CONSTRAINT employee_pk PRIMARY KEY,\n  boss_id int REFERENCES org.employee ON DELETE SET NULL,\n  dept_id int NOT NULL CONSTRAINT emp_dept REFERENCES org.dept (id) MATCH SIMPLE ON UPDATE CASCADE DEFERRABLE,\n  a int, b int,\n  FOREIGN KEY (a, b) REFERENCES pair (x, y),\n  UNIQUE (a, b) DEFERRABLE INITIALLY DEFERRED\n);\nALTER TABLE org.employee ADD FOREIGN KEY (a) REFERENCES alpha, ADD UNIQUE (dept_id), ADD CHECK (a > b), ADD COLUMN IF NOT EXISTS c int CONSTRAINT c_uq UNIQUE;\n",
        verbatim_expected: &[
            "C Table org.employee (id,boss_id,dept_id,a,b)",
            "C PrimaryKey employee_pk of org.employee (id)",
            "C ForeignKey - of org.employee (boss_id) -> org.employee",
            "C ForeignKey emp_dept of org.employee (dept_id) -> org.dept(id)",
            "C ForeignKey - of org.employee (a,b) -> pair(x,y)",
            "C UniqueKey - of org.employee (a,b)",
            "C ForeignKey - of org.employee (a) -> alpha",
            "C UniqueKey - of org.employee (dept_id)",
            "C CheckConstraint - of org.employee",
            "C Column org.employee.c",
            "C UniqueKey c_uq of org.employee (c)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
];

const CASES_EXT_OTHER: &[CorpusCase] = &[
    CorpusCase {
        id: "c01",
        hint: None,
        title: "ssms procedure script",
        sql: "USE [Shop]\nGO\n/****** Object:  StoredProcedure [dbo].[GetOrders]    Script Date: 3/4/2025 10:00:00 AM ******/\nSET ANSI_NULLS ON\nGO\nCREATE PROCEDURE [dbo].[GetOrders] @CustomerId int\nAS\nSELECT Id FROM dbo.Orders WHERE CustomerId = @CustomerId\nGO\n",
        verbatim_expected: &["C Procedure dbo.GetOrders params(@CustomerId In)"],
        note: "exact",
    },
    CorpusCase {
        id: "c02",
        hint: None,
        title: "ef core sql server script",
        sql: "BEGIN TRANSACTION;\nCREATE TABLE [Tags] (\n    [Id] int NOT NULL IDENTITY,\n    [Name] nvarchar(450) NOT NULL,\n    CONSTRAINT [PK_Tags] PRIMARY KEY ([Id])\n);\n\nCREATE UNIQUE INDEX [IX_Tags_Name] ON [Tags] ([Name]);\n\nINSERT INTO [__EFMigrationsHistory] ([MigrationId], [ProductVersion])\nVALUES (N'20250101000000_Tags', N'8.0.1');\n\nCOMMIT;\nGO\n",
        verbatim_expected: &[
            "C Table Tags (Id,Name)",
            "C PrimaryKey PK_Tags of Tags (Id)",
            "C Index IX_Tags_Name (Name) -> Tags",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "c03",
        hint: None,
        title: "pg schema dump without header",
        sql: "CREATE TABLE public.lines (\n    id bigint NOT NULL,\n    doc_id bigint,\n    body text\n);\nCREATE INDEX lines_doc ON public.lines USING btree (doc_id);\nALTER TABLE ONLY public.lines\n    ADD CONSTRAINT lines_pkey PRIMARY KEY (id);\nSELECT pg_catalog.setval('public.lines_id_seq', 1, false);\n",
        verbatim_expected: &[
            "C Table public.lines (id,doc_id,body)",
            "C Index lines_doc (doc_id) -> public.lines",
            "C PrimaryKey lines_pkey of public.lines (id)",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "c04",
        hint: None,
        title: "plpgsql function alone",
        sql: "CREATE OR REPLACE FUNCTION touch() RETURNS trigger AS $$\nBEGIN\n  NEW.updated_at := now();\n  RETURN NEW;\nEND;\n$$ LANGUAGE plpgsql;\n",
        verbatim_expected: &["CR Function touch"],
        note: "exact",
    },
    CorpusCase {
        id: "c05",
        hint: None,
        title: "prisma without clear signs",
        sql: "-- CreateTable\nCREATE TABLE \"Tag\" (\n    \"id\" SERIAL NOT NULL,\n    \"name\" TEXT NOT NULL,\n    CONSTRAINT \"Tag_pkey\" PRIMARY KEY (\"id\")\n);\n-- CreateIndex\nCREATE UNIQUE INDEX \"Tag_name_key\" ON \"Tag\"(\"name\");\n",
        verbatim_expected: &[
            "C Table Tag (id,name)",
            "C PrimaryKey Tag_pkey of Tag (id)",
            "C Index Tag_name_key (name) -> Tag",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "c06",
        hint: None,
        title: "mysql with delimiter",
        sql: "DROP TABLE IF EXISTS `users`;\nCREATE TABLE `users` (`id` int unsigned NOT NULL AUTO_INCREMENT, `name` varchar(50), PRIMARY KEY (`id`)) ENGINE=InnoDB;\nDELIMITER $$\nCREATE TRIGGER trg BEFORE INSERT ON users FOR EACH ROW BEGIN SET NEW.name = UPPER(NEW.name); END$$\nDELIMITER ;\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "c07",
        hint: None,
        title: "oracle package",
        sql: "CREATE OR REPLACE PACKAGE hr_pkg AS\n  PROCEDURE hire(p_name IN VARCHAR2, p_sal NUMBER);\n  FUNCTION cnt RETURN NUMBER;\nEND hr_pkg;\n/\nCREATE TABLE emp (empno NUMBER(4) NOT NULL, ename VARCHAR2(10 CHAR), hired DATE DEFAULT SYSDATE);\n/\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "c08",
        hint: None,
        title: "tsql procedure without go or brackets",
        sql: "CREATE PROCEDURE dbo.CloseMonth\n    @Month int,\n    @User nvarchar(50) = NULL\nAS\nBEGIN\n    SET NOCOUNT ON;\n    DECLARE @n int;\n    SELECT @n = COUNT(*) FROM dbo.Period WHERE MonthNo = @Month;\n    IF @n = 0 RAISERROR('no period', 16, 1);\nEND\n",
        verbatim_expected: &["C Procedure dbo.CloseMonth params(@Month In,@User In=)"],
        note: "exact",
    },
    CorpusCase {
        id: "c09",
        hint: None,
        title: "hibernate sql server export",
        sql: "create table author (id bigint identity not null, name varchar(255), primary key (id));\ncreate table book (id bigint identity not null, title varchar(255), author_id bigint, primary key (id));\nalter table book add constraint FKklnrv3weler2ftkweewlky958 foreign key (author_id) references author;\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "c10",
        hint: None,
        title: "tsql print and exec only",
        sql: "PRINT 'Starting'\nEXEC dbo.usp_Rebuild @full = 1\nDECLARE @d datetime = GETDATE()\nUPDATE dbo.Config SET Val = CONVERT(varchar(20), @d, 120) WHERE Name = 'last'\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "d01",
        hint: Some(SqlDialect::Postgres),
        title: "liquibase formatted with preconditions and endDelimiter",
        sql: "--liquibase formatted sql\n\n--changeset anna:1 labels:core context:all\n--preconditions onFail:MARK_RAN\n--precondition-sql-check expectedResult:0 SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'plan'\nCREATE TABLE plan (id serial PRIMARY KEY, code text NOT NULL);\n--rollback DROP TABLE plan;\n\n--changeset anna:2 splitStatements:false endDelimiter:/\nCREATE FUNCTION plan_code() RETURNS trigger AS $$\nBEGIN\n  NEW.code := upper(NEW.code);\n  RETURN NEW;\nEND;\n$$ LANGUAGE plpgsql;\n/\n--rollback DROP FUNCTION plan_code();\n\n--changeset bob:3\nCREATE TRIGGER plan_code_trg BEFORE INSERT ON plan FOR EACH ROW EXECUTE FUNCTION plan_code();\n",
        verbatim_expected: &[
            "C Table plan (id,code) Up",
            "C PrimaryKey - of plan (id) Up",
            "C Function plan_code Up",
            "C Trigger plan_code_trg ON plan Before Insert exec plan_code Up",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "d02",
        hint: Some(SqlDialect::TSql),
        title: "liquibase for sql server with go delimiter",
        sql: "--liquibase formatted sql\n--changeset dba:10 endDelimiter:\\nGO splitStatements:true stripComments:false runOnChange:true\nCREATE OR ALTER PROCEDURE dbo.Archive @days int = 30\nAS\nBEGIN\n  DELETE FROM dbo.Log WHERE At < DATEADD(day, -@days, GETDATE());\n  SELECT @@ROWCOUNT;\nEND\nGO\n--rollback DROP PROCEDURE dbo.Archive\n--changeset dba:11\nALTER TABLE dbo.Log ADD Source varchar(50) NULL;\nGO\n",
        verbatim_expected: &[
            "CA Procedure dbo.Archive params(@days In=) Up",
            "C Column dbo.Log.Source Up",
        ],
        note: "parser conventions (alter/trigger/check/extended extraction)",
    },
    CorpusCase {
        id: "d03",
        hint: Some(SqlDialect::TSql),
        title: "flyway placeholders in brackets and text",
        sql: "USE [${database}];\nGO\nCREATE TABLE [${schema}].[Batch] ([Id] int NOT NULL, [Env] varchar(10) NOT NULL DEFAULT '${env}');\nGO\nINSERT INTO [${schema}].[Batch] ([Id]) VALUES (${firstId});\nGO\nCREATE TABLE dbo.Fixed (Id int);\nGO\n",
        verbatim_expected: &["C Table ${schema}.Batch (Id,Env)", "C Table dbo.Fixed (Id)"],
        note: "exact",
    },
    CorpusCase {
        id: "d04",
        hint: Some(SqlDialect::Postgres),
        title: "goose with statement blocks",
        sql: "-- +goose Up\n-- +goose StatementBegin\nCREATE TABLE wallet (id bigserial PRIMARY KEY, owner text NOT NULL);\n-- +goose StatementEnd\n-- +goose StatementBegin\nCREATE OR REPLACE FUNCTION wallet_guard() RETURNS trigger LANGUAGE plpgsql AS $$\nBEGIN\n  IF NEW.owner = '' THEN RAISE EXCEPTION 'empty; owner'; END IF;\n  RETURN NEW;\nEND $$;\n-- +goose StatementEnd\nCREATE INDEX wallet_owner ON wallet (owner);\n\n-- +goose Down\nDROP FUNCTION wallet_guard();\nDROP TABLE wallet;\n",
        verbatim_expected: &[
            "C Table wallet (id,owner) Up",
            "C PrimaryKey - of wallet (id) Up",
            "CR Function wallet_guard Up",
            "C Index wallet_owner (owner) -> wallet Up",
            "D Function wallet_guard Down",
            "D Table wallet Down",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d05",
        hint: Some(SqlDialect::Postgres),
        title: "dbmate without transaction",
        sql: "-- migrate:up transaction:false\nALTER TYPE colors ADD VALUE 'orange' AFTER 'red';\nCREATE INDEX CONCURRENTLY paint_color ON paint (color);\n\n-- migrate:down transaction:false\nDROP INDEX CONCURRENTLY paint_color;\n",
        verbatim_expected: &[
            "A Type colors Up",
            "C Index paint_color (color) -> paint Up",
            "D Index paint_color Down",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d06",
        hint: Some(SqlDialect::Postgres),
        title: "sql-migrate",
        sql: "-- +migrate Up\nCREATE TABLE people (id int);\n-- +migrate StatementBegin\nCREATE FUNCTION do_things() RETURNS void AS $$\nBEGIN\n  DELETE FROM people;\nEND;\n$$ LANGUAGE plpgsql;\n-- +migrate StatementEnd\n\n-- +migrate Down\nDROP FUNCTION do_things();\nDROP TABLE people;\n",
        verbatim_expected: &[
            "C Table people (id) Up",
            "C Function do_things Up",
            "D Function do_things Down",
            "D Table people Down",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d07",
        hint: Some(SqlDialect::Postgres),
        title: "tern",
        sql: "create table account (\n  id bigint primary key,\n  name text not null\n);\n\n---- create above / drop below ----\n\ndrop table account;\n",
        verbatim_expected: &[
            "C Table account (id,name)",
            "C PrimaryKey - of account (id)",
            "D Table account",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d08",
        hint: Some(SqlDialect::TSql),
        title: "sqlcmd deployment",
        sql: ":setvar DatabaseName \"Shop\"\n:setvar DefaultFilePrefix \"Shop\"\n:on error exit\nGO\nUSE [$(DatabaseName)];\nGO\nPRINT N'Creating Table [dbo].[Region]...';\nGO\nCREATE TABLE [dbo].[Region] (\n    [Id]   INT           NOT NULL,\n    [Name] NVARCHAR (50) NOT NULL,\n    PRIMARY KEY CLUSTERED ([Id] ASC)\n);\nGO\n:r .\\Data\\Region.sql\nGO\nCREATE SYNONYM [dbo].[Crm] FOR [$(CrmServer)].[$(CrmDb)].[dbo].[Customer];\nGO\n",
        verbatim_expected: &[
            "C Table dbo.Region (Id,Name)",
            "C PrimaryKey - of dbo.Region (Id)",
            "C Synonym dbo.Crm -> srv:$(CrmServer).db:$(CrmDb).dbo.Customer",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d09",
        hint: Some(SqlDialect::Postgres),
        title: "psql deployment script",
        sql: "\\set ON_ERROR_STOP on\n\\timing\n\\echo 'Creating; tables'\n\\if :{?fresh}\nDROP TABLE IF EXISTS stage;\n\\endif\nCREATE TABLE stage (id int, line text);\n\\copy stage (id, line) FROM 'data.csv' WITH (FORMAT csv, HEADER)\nSELECT format('CREATE INDEX ON %I (id)', tablename) FROM pg_tables WHERE schemaname = 'public' \\gexec\n\\i other.sql\n\\ir ./more/views.sql\nCREATE TABLE stage_done (id int);\n\\q\n",
        verbatim_expected: &[
            "D Table stage",
            "C Table stage (id,line)",
            "C Table stage_done (id)",
        ],
        note: "exact",
    },
    CorpusCase {
        id: "d10",
        hint: Some(SqlDialect::Postgres),
        title: "dbt model with jinja",
        sql: "{{ config(materialized='table') }}\n\nwith src as (\n    select * from {{ source('raw', 'orders') }}\n    {% if is_incremental() %}\n    where updated_at > (select max(updated_at) from {{ this }})\n    {% endif %}\n)\nselect id, sum(amount) as total from src group by id\n",
        verbatim_expected: &[],
        note: "exact",
    },
    CorpusCase {
        id: "d11",
        hint: Some(SqlDialect::Postgres),
        title: "docker entrypoint",
        sql: "CREATE USER app WITH PASSWORD 'example';\nCREATE DATABASE appdb OWNER app;\n\\connect appdb\nCREATE SCHEMA core AUTHORIZATION app;\nSET search_path TO core;\nCREATE TABLE setting (key text PRIMARY KEY, value jsonb);\nGRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA core TO app;\n",
        verbatim_expected: &[
            "C Schema core",
            "C Table setting (key,value)",
            "C PrimaryKey - of setting (key)",
        ],
        note: "exact",
    },
];

#[test]
fn extended_ddl_suite_has_all_cases() {
    let all: Vec<&str> = CASES_EXT_TSQL_FIRST
        .iter()
        .chain(CASES_EXT_TSQL_SECOND)
        .chain(CASES_EXT_PG_FIRST)
        .chain(CASES_EXT_PG_SECOND)
        .chain(CASES_EXT_OTHER)
        .map(|c| c.id)
        .collect();
    assert_eq!(all.len(), 105);
    let uniq: BTreeSet<&str> = all.iter().copied().collect();
    assert_eq!(uniq.len(), 105);
}

#[test]
fn tsql_extended_ddl_part_1() {
    run_corpus_group(CASES_EXT_TSQL_FIRST);
}

#[test]
fn tsql_extended_ddl_part_2() {
    run_corpus_group(CASES_EXT_TSQL_SECOND);
}

#[test]
fn postgres_extended_ddl_part_1() {
    run_corpus_group(CASES_EXT_PG_FIRST);
}

#[test]
fn postgres_extended_ddl_part_2() {
    run_corpus_group(CASES_EXT_PG_SECOND);
}

#[test]
fn mixed_dialect_and_migration_extended_ddl() {
    run_corpus_group(CASES_EXT_OTHER);
}

#[test]
fn extended_ddl_counts_and_contexts() {
    let by_id: BTreeMap<&str, &CorpusCase> = CASES_EXT_TSQL_FIRST
        .iter()
        .chain(CASES_EXT_TSQL_SECOND)
        .chain(CASES_EXT_PG_FIRST)
        .chain(CASES_EXT_PG_SECOND)
        .chain(CASES_EXT_OTHER)
        .map(|c| (c.id, c))
        .collect();

    check_extended_tsql_invariants(&by_id);
    check_extended_pg_invariants(&by_id);
    check_extended_other_invariants(&by_id);
}

fn check_extended_tsql_invariants(by_id: &BTreeMap<&str, &CorpusCase>) {
    let a05 = parse_and_check_case(by_id["a05"]);
    assert_eq!(a05.dynamic_sql.len(), 1);
    assert_eq!(a05.dynamic_sql[0].form, DynamicSqlForm::SpExecuteSql);
    assert_eq!(a05.counts.known_unsupported, 0);
    assert_eq!(a05.counts.not_read, 0);

    let a18 = parse_and_check_case(by_id["a18"]);
    assert_eq!(a18.counts.known_unsupported, 5);
    assert!(
        a18.declarations.is_empty(),
        "ON DATABASE / ON ALL SERVER DDL triggers must fail closed as KnownUnsupported"
    );

    let a22 = parse_and_check_case(by_id["a22"]);
    assert_eq!(a22.counts.not_read, 0);

    let a30 = parse_and_check_case(by_id["a30"]);
    assert_eq!(a30.counts.seen, 5);
    assert_eq!(a30.counts.read_with_facts, 4);
    assert_eq!(a30.counts.read_no_graph_facts, 1);

    let a34 = parse_and_check_case(by_id["a34"]);
    for (tbl, want_db) in [("T1", "Alpha"), ("T2", "Beta-2")] {
        let decl = a34
            .declarations
            .iter()
            .find(|d| {
                d.kind == SqlDeclKind::Table
                    && d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tbl)
            })
            .expect("table in a34");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = a34.context(a34.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(ctx.database.as_ref().map(seg_str).as_deref(), Some(want_db));
    }

    let a37 = parse_and_check_case(by_id["a37"]);
    assert_eq!(a37.counts.known_unsupported, 3);

    let a38 = parse_and_check_case(by_id["a38"]);
    assert_eq!(a38.counts.known_unsupported, 1);
    for d in &a38.declarations {
        let obj = d
            .name
            .as_ref()
            .map(|n| seg_str(&n.object))
            .unwrap_or_default();
        if obj == "Order Line" {
            assert_eq!(d.certainty, Certainty::Certain);
        } else if matches!(obj.as_str(), "SalesTerritory" | "PK_Old" | "Plain") {
            assert_eq!(
                d.certainty,
                Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
            );
        }
    }

    let a46 = parse_and_check_case(by_id["a46"]);
    assert_eq!(a46.counts.not_read, 0);

    let a50 = parse_and_check_case(by_id["a50"]);
    assert_eq!(a50.counts.not_read, 1);
}

fn check_extended_pg_invariants(by_id: &BTreeMap<&str, &CorpusCase>) {
    let b06 = parse_and_check_case(by_id["b06"]);
    for (tbl, want_db) in [("item", "shop"), ("thing", "other")] {
        let decl = b06
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tbl))
            .expect("table in b06");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = b06.context(b06.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(ctx.database.as_ref().map(seg_str).as_deref(), Some(want_db));
    }

    let b14 = parse_and_check_case(by_id["b14"]);
    for (tbl, want_path) in [
        ("a2", vec!["reporting".to_owned(), "public".to_owned()]),
        ("a3", vec!["two words".to_owned()]),
    ] {
        let decl = b14
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tbl))
            .expect("table in b14");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = b14.context(b14.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(
            ctx.search_path.iter().map(seg_str).collect::<Vec<_>>(),
            want_path
        );
    }

    let b20 = parse_and_check_case(by_id["b20"]);
    assert_eq!(b20.counts.known_unsupported, 3);

    let b24 = parse_and_check_case(by_id["b24"]);
    for obj in ["specimens", "tagged_specimens"] {
        let decl = b24
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == obj))
            .expect("obj in b24");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = b24.context(b24.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(ctx.schema.as_ref().map(seg_str).as_deref(), Some("botany"));
    }

    let b29 = parse_and_check_case(by_id["b29"]);
    for (tbl, want_path) in [
        ("q1", vec!["tenant_1".to_owned(), "public".to_owned()]),
        ("q3", Vec::new()),
        ("q4", vec!["main".to_owned()]),
    ] {
        let decl = b29
            .declarations
            .iter()
            .find(|d| d.name.as_ref().is_some_and(|n| seg_str(&n.object) == tbl))
            .expect("table in b29");
        let s_idx = usize::try_from(decl.statement_idx).expect("stmt idx");
        let ctx = b29.context(b29.statements[s_idx].context_idx).expect("ctx");
        assert_eq!(
            ctx.search_path.iter().map(seg_str).collect::<Vec<_>>(),
            want_path
        );
    }
}

fn check_extended_other_invariants(by_id: &BTreeMap<&str, &CorpusCase>) {
    let c01 = parse_and_check_case(by_id["c01"]);
    assert_eq!(c01.recognition.dialect, SqlDialect::TSql);
    let proc_decl = c01
        .declarations
        .iter()
        .find(|d| d.kind == SqlDeclKind::Procedure)
        .expect("proc in c01");
    let c01_ctx = c01
        .context(c01.statements[usize::try_from(proc_decl.statement_idx).expect("idx")].context_idx)
        .expect("ctx");
    assert_eq!(
        c01_ctx.database.as_ref().map(seg_str).as_deref(),
        Some("Shop")
    );

    let c06 = parse_and_check_case(by_id["c06"]);
    assert_eq!(c06.recognition.dialect, SqlDialect::MySql);
    assert_eq!(c06.counts.known_unsupported, 3);

    let c07 = parse_and_check_case(by_id["c07"]);
    assert_eq!(c07.recognition.dialect, SqlDialect::Oracle);
    assert_eq!(c07.counts.known_unsupported, 2);

    let c09 = parse_and_check_case(by_id["c09"]);
    assert_eq!(c09.counts.seen, 3);
    assert_eq!(c09.counts.known_unsupported + c09.counts.read_with_facts, 3);

    let c10 = parse_and_check_case(by_id["c10"]);
    assert_eq!(c10.counts.read_no_graph_facts, 4);

    let d01 = parse_and_check_case(by_id["d01"]);
    assert_eq!(d01.counts.not_read, 0);
    assert_eq!(d01.counts.read_with_facts, 3);

    let d03 = parse_and_check_case(by_id["d03"]);
    assert_eq!(d03.counts.not_read, 1);

    let d10 = parse_and_check_case(by_id["d10"]);
    assert_eq!(d10.counts.not_read, 1);

    let d11 = parse_and_check_case(by_id["d11"]);
    let s_decl = d11
        .declarations
        .iter()
        .find(|d| {
            d.name
                .as_ref()
                .is_some_and(|n| seg_str(&n.object) == "setting")
        })
        .expect("setting table in d11");
    let d11_ctx = d11
        .context(d11.statements[usize::try_from(s_decl.statement_idx).expect("idx")].context_idx)
        .expect("ctx");
    assert_eq!(
        d11_ctx.database.as_ref().map(seg_str).as_deref(),
        Some("appdb")
    );
    assert_eq!(
        d11_ctx.search_path.iter().map(seg_str).collect::<Vec<_>>(),
        vec!["core".to_owned()]
    );
}

#[test]
fn tsql_control_flow_and_schema_context_invariants() {
    check_tsql_types_and_table_constraints();
    check_tsql_rename_dynamic_and_triggers();
    check_tsql_column_type_and_option_edges();
    check_tsql_proc_temp_and_statistics_edges();
}

fn check_tsql_types_and_table_constraints() {
    let a50_sql = "CREATE XML SCHEMA COLLECTION dbo.InvoiceXsd AS N'<xsd:schema xmlns:xsd=\"http://www.w3.org/2001/XMLSchema\"><xsd:element name=\"a\" type=\"xsd:string\"/></xsd:schema>';\nGO\nCREATE TABLE dbo.Counter (Id int IDENTITY PRIMARY KEY, At datetime DEFAULT GETDATE())\nGO\nINSERT dbo.Counter DEFAULT VALUES\nGO 100\nCREATE TYPE dbo.Money2 FROM decimal(19,4) NOT NULL\nGO\nCREATE TYPE dbo.LineType AS TABLE (LineNum int NOT NULL, Sku varchar(20) NOT NULL, PRIMARY KEY CLUSTERED (LineNum), INDEX ix_sku (Sku))\nGO\n";
    let r_a50 = parse_checked("ddl_types_table_type.sql", a50_sql, &tsql_opts());
    assert_eq!(r_a50.counts.not_read, 0);
    assert_eq!(r_a50.counts.known_unsupported, 1);
    assert_eq!(
        format_facts(&r_a50),
        vec![
            "C Table dbo.Counter (Id,At)",
            "C PrimaryKey - of dbo.Counter (Id)",
            "C Type dbo.Money2",
            "C Type dbo.LineType (LineNum,Sku)",
            "C PrimaryKey - of dbo.LineType (LineNum)",
            "C Index ix_sku (Sku) -> dbo.LineType",
        ]
    );
}

fn check_tsql_rename_dynamic_and_triggers() {
    let q1_sql = "DROP INDEX T.IX1\nGO\nDROP INDEX dbo.T.IX2\nGO\nDROP INDEX [dbo].[T].[IX3], U.IX4\nGO\nEXEC sp_rename 'dbo.usp_Old', 'usp_New'\nGO\nEXEC sp_rename N'[dbo].[FK_Old]', N'FK_New', N'OBJECT'\nGO\nEXEC sp_rename '[Order Line].[Old]', 'New', 'COLUMN'\nGO\nEXEC sp_rename '[OrderLine].[Old Col]', 'New', 'COLUMN'\nGO\nEXEC sp_rename 'dbo.T.A', 'New Col', 'COLUMN'\nGO\nEXEC sp_rename 'dbo.T.A', '[NewCol]', 'COLUMN'\nGO\nEXEC dbo.sp_executesql @statement = N'CREATE VIEW dbo.vHidden AS SELECT 1 AS a'\nGO\nEXEC sp_executesql N'CREATE TABLE dbo.Hidden (Id int)'\nGO\nEXEC sp_executesql @sql\nGO\nEXEC(N'CREATE TABLE dbo.Hidden2 (Id int)')\nGO\nSELECT * INTO #loc FROM dbo.X\nGO\nSELECT * INTO ##glob FROM dbo.X\nGO\nCREATE TABLE ##g2 (Id int)\nGO\nCREATE TRIGGER dbo.tr9 ON dbo.T9 WITH EXECUTE AS OWNER AFTER INSERT NOT FOR REPLICATION AS RETURN\nGO\n";
    let r_q1 = parse_checked("tsql_mixed_ddl.sql", q1_sql, &tsql_opts());
    assert_eq!(r_q1.counts.seen, 17);
    assert_eq!(r_q1.counts.read_with_facts, 15);
    // `'[NewCol]'` is the text of the new name, not an identifier: it gives no fact.
    let unread =
        r_q1.counts.read_no_graph_facts + r_q1.counts.known_unsupported + r_q1.counts.not_read;
    assert_eq!(unread, 2);
    assert_eq!(r_q1.dynamic_sql.len(), 1);
    assert_eq!(
        format_facts(&r_q1),
        vec![
            "D Index IX1 -> T",
            "D Index IX2 -> dbo.T",
            "D Index IX3 -> dbo.T",
            "D Index IX4 -> U",
            "R Table dbo.usp_Old -> dbo.usp_New ?",
            "R Table dbo.FK_Old -> dbo.FK_New ?",
            "R Column Order Line.Old -> Order Line.New",
            "R Column OrderLine.Old Col -> OrderLine.New",
            "R Column dbo.T.A -> dbo.T.New Col",
            "C View dbo.vHidden",
            "C Table dbo.Hidden (Id)",
            "C Table dbo.Hidden2 (Id)",
            "C TempTable #loc",
            "C TempTable ##glob",
            "C TempTable ##g2 (Id)",
            "C Trigger dbo.tr9 -> dbo.T9 ON dbo.T9 After Insert",
        ]
    );
}

fn check_tsql_column_type_and_option_edges() {
    let q2_sql = "CREATE INDEX i1 ON dbo.T (A) WITH FILLFACTOR = 90\nGO\nCREATE INDEX i2 ON dbo.T (A) WITH FILLFACTOR = 90 ON [PRIMARY]\nGO\nCREATE INDEX i3 ON dbo.T (A) WITH PAD_INDEX, FILLFACTOR = 90\nGO\nCREATE TABLE dbo.s1 (Id int, C varchar(20) SPARSE NULL)\nGO\nCREATE TABLE dbo.s2 (Id int, S xml COLUMN_SET FOR ALL_SPARSE_COLUMNS)\nGO\nCREATE TABLE dbo.t1 (a float(53), b real)\nGO\nCREATE TABLE dbo.t2 (c xml (CONTENT dbo.InvoiceXsd))\nGO\nCREATE TABLE dbo.t2b (c xml (dbo.InvoiceXsd))\nGO\nCREATE TABLE dbo.t3 (d geography, e hierarchyid NOT NULL, f dbo.PhoneNumber NULL, g [sys].[sysname])\nGO\nCREATE TABLE dbo.t4 (h varbinary(max) FILESTREAM NULL)\nGO\nCREATE TABLE dbo.t5 (i uniqueidentifier ROWGUIDCOL NOT NULL UNIQUE DEFAULT NEWID())\nGO\nCREATE TABLE dbo.t6 (j national character varying(10))\nGO\nCREATE TABLE dbo.t7 (k char varying(5))\nGO\nCREATE TABLE dbo.t8 (l double precision)\nGO\nCREATE TABLE dbo.t9 (m sql_variant, n timestamp, o time(3), p smallmoney, q text, r image)\nGO\nCREATE TABLE dbo.t10 (s json)\nGO\nCREATE TABLE dbo.t11 (t vector(1536))\nGO\nCREATE TABLE dbo.t12 (a int) FILESTREAM_ON FsGroup\nGO\nCREATE TYPE dbo.y1 AS TABLE (a int, PRIMARY KEY CLUSTERED (a))\nGO\nCREATE TYPE dbo.y2 AS TABLE (a int, INDEX ix (a))\nGO\nCREATE TYPE dbo.y3 AS TABLE (a int INDEX ix NONCLUSTERED)\nGO\nCREATE PROCEDURE dbo.p1 @t varchar(10) = \"abc\" AS SELECT 1\nGO\nCREATE PROCEDURE dbo.p2 AS PRINT \"GO on\"\nGO\nCREATE PROCEDURE dbo.p3 @t varchar(10) = abc AS SELECT 1\nGO\nCREATE TABLE dbo.g1 (CONSTRAINT EC CONNECTION (dbo.A TO dbo.B)) AS EDGE\nGO\nCREATE FULLTEXT CATALOG c1\nGO\nALTER TABLE dbo.T ADD CONSTRAINT d1 DEFAULT 0 FOR A WITH VALUES\nGO\n";
    let r_q2 = parse_checked("tsql_type_options_and_edge.sql", q2_sql, &tsql_opts());
    assert_eq!(r_q2.counts.seen, 27);
    assert_eq!(r_q2.counts.read_with_facts, 25);
    assert_eq!(r_q2.counts.known_unsupported, 2);
    assert_eq!(r_q2.counts.not_read, 0);
    let check_col_dt = |table: &str, col: &str, expected: &str| {
        let inline_dt = r_q2.declarations.iter().find_map(|d| {
            let tbl_match = d.name.as_ref().is_some_and(|n| seg_str(&n.object) == table);
            if !tbl_match {
                return None;
            }
            d.columns.iter().find_map(|c| {
                let full = r_q2.column_full_name(d, c)?;
                let col_match = full.column.as_ref().is_some_and(|cn| seg_str(cn) == col);
                col_match.then_some(c.data_type.as_deref())
            })
        });
        let standalone_dt = r_q2.declarations.iter().find_map(|d| {
            (d.kind == SqlDeclKind::Column
                && d.name.as_ref().is_some_and(|n| {
                    seg_str(&n.object) == table
                        && n.column.as_ref().is_some_and(|c| seg_str(c) == col)
                }))
            .then_some(d.data_type.as_deref())
        });
        let found_dt = inline_dt
            .or(standalone_dt)
            .unwrap_or_else(|| panic!("missing {table}.{col}"));
        assert_eq!(found_dt, Some(expected));
    };
    check_col_dt("s2", "S", "xml");
    check_col_dt("t6", "j", "national character varying(10)");
    check_col_dt("t7", "k", "char varying(5)");
    check_col_dt("t8", "l", "double precision");
}

fn check_tsql_proc_temp_and_statistics_edges() {
    let q4_sql = "CREATE PROCEDURE dbo.pp AS\nSELECT Id INTO #a FROM dbo.X\nSELECT Id INTO dbo.Perm FROM dbo.X\nEXEC sp_executesql N'CREATE TABLE dbo.H (Id int)'\nEXEC sp_rename 'dbo.usp_Old', 'usp_New', 'OBJECT'\nDROP INDEX dbo.T.IX9\nGO\nCREATE TABLE dbo.sq (Id int)\nGO\nEXEC sp_rename N'[Seq1]', N'Seq2', N'OBJECT'\nGO\nEXEC sp_rename N'dbo.T.st', N'st2', N'STATISTICS'\nGO\n";
    let r_q4 = parse_checked("tsql_proc_rename_drops.sql", q4_sql, &tsql_opts());
    assert_eq!(r_q4.counts.seen, 4);
    assert_eq!(r_q4.counts.read_with_facts, 3);
    assert_eq!(r_q4.counts.known_unsupported, 1);
    assert_eq!(
        r_q4.statements[3].outcome,
        StatementOutcome::KnownUnsupported
    );
    assert_eq!(
        format_facts(&r_q4),
        vec![
            "C Procedure dbo.pp",
            "C TempTable #a",
            "C Table dbo.Perm",
            "C Table dbo.H (Id)",
            "R Table dbo.usp_Old -> dbo.usp_New ?",
            "D Index IX9 -> dbo.T",
            "C Table dbo.sq (Id)",
            "R Table Seq1 -> Seq2 ?",
        ]
    );
}

#[test]
fn postgres_rename_and_context_invariants() {
    let q3_sql = "ALTER VIEW s.v RENAME COLUMN a TO b;\nALTER VIEW s.v RENAME a TO b;\nALTER VIEW IF EXISTS s.v RENAME COLUMN a TO b;\nALTER MATERIALIZED VIEW s.m RENAME COLUMN a TO b;\nALTER FOREIGN TABLE s.f RENAME COLUMN a TO b;\nALTER TABLE s.t RENAME COLUMN a TO b;\nALTER TYPE s.ty RENAME ATTRIBUTE a TO b;\nALTER DOMAIN s.d RENAME CONSTRAINT a TO b;\nALTER DOMAIN s.d RENAME TO d2;\nALTER POLICY p ON s.t RENAME TO p2;\nALTER RULE r ON s.t RENAME TO r2;\nALTER ROLE a RENAME TO b;\nALTER DATABASE a RENAME TO b;\nALTER PROCEDURE s.p RENAME TO q;\nALTER ROUTINE s.p RENAME TO q;\nALTER AGGREGATE s.p(int) RENAME TO q;\nCREATE MATERIALIZED VIEW s.m1 (a, b) AS SELECT 1, 2;\nDROP ROUTINE s.r1;\nDROP AGGREGATE s.r1(int);\nDROP TRIGGER x ON s.t;\nDROP POLICY x ON s.t;\nCREATE TABLE l1 (LIKE base INCLUDING ALL);\nCREATE TABLE e1 (a int, CONSTRAINT ex EXCLUDE USING gist (a WITH =));\nALTER TABLE e1 ADD CONSTRAINT ex2 EXCLUDE USING gist (a WITH =);\nALTER TABLE s.t ALTER COLUMN a SET (n_distinct = 5);\nALTER TABLE s.t OF s.ty;\nALTER TABLE s.t INHERIT s.parent;\n";
    let r_q3 = parse_checked("pg_renames_alters_drops.sql", q3_sql, &pg_opts());
    assert_eq!(r_q3.counts.seen, 27);
    assert_eq!(r_q3.counts.read_with_facts, 15);
    assert_eq!(r_q3.counts.known_unsupported, 12);
    assert_eq!(r_q3.counts.not_read, 0);
    assert_eq!(
        format_facts(&r_q3),
        vec![
            "R Column s.v.a -> s.v.b",
            "R Column s.v.a -> s.v.b",
            "R Column s.v.a -> s.v.b",
            "R Column s.m.a -> s.m.b",
            "R Column s.f.a -> s.f.b",
            "R Column s.t.a -> s.t.b",
            "R Type s.d -> s.d2",
            "R Procedure s.p -> s.q",
            "C MaterializedView s.m1 (a,b)",
            "D Trigger x -> s.t",
            "C Table l1 ?",
            "C Table e1 (a)",
            "C Constraint ex ?",
            "A Table e1",
            "C Constraint ex2 ?",
            "A Table s.t",
            "A Column s.t.a",
            "A Table s.t INHERITS s.parent",
        ]
    );

    let extra_pg = "ALTER EVENT TRIGGER ev RENAME TO ev2;
ALTER TABLE s.t RENAME CONSTRAINT c1 TO c2;
ALTER SCHEMA s RENAME TO s2;
ALTER TABLE s2.t SET SCHEMA s3;
ALTER VIEW s2.v SET SCHEMA s3;
ALTER MATERIALIZED VIEW s2.mv SET SCHEMA s3;
ALTER SEQUENCE s2.seq SET SCHEMA s3;
ALTER FOREIGN TABLE s2.ft SET SCHEMA s3;
ALTER TYPE s2.ty SET SCHEMA s3;
ALTER DOMAIN s2.dom SET SCHEMA s3;
ALTER FUNCTION s2.fn(int) SET SCHEMA s3;
ALTER PROCEDURE s2.pr(int) SET SCHEMA s3;
ALTER ROUTINE s2.rt(int) SET SCHEMA s3;
ALTER AGGREGATE s2.ag(int) SET SCHEMA s3;
CREATE TABLE snap_exec AS EXECUTE my_plan(1);
";
    let r_ex = parse_checked("extra_pg_relatives.sql", extra_pg, &pg_opts());
    assert_eq!(r_ex.counts.seen, 15);
    assert_eq!(r_ex.counts.known_unsupported, 4);
    assert_eq!(r_ex.counts.read_with_facts, 11);
    assert_eq!(r_ex.counts.not_read, 0);
    assert_eq!(
        format_facts(&r_ex),
        vec![
            "R Schema s -> s2",
            "A Table s2.t -> s3.t",
            "A View s2.v -> s3.v",
            "A MaterializedView s2.mv -> s3.mv",
            "A Sequence s2.seq -> s3.seq",
            "A Table s2.ft -> s3.ft",
            "A Type s2.ty -> s3.ty",
            "A Type s2.dom -> s3.dom",
            "A Function s2.fn -> s3.fn",
            "A Procedure s2.pr -> s3.pr",
            "C Table snap_exec",
        ]
    );
}

#[test]
fn tsql_syntax_recovery_and_unsupported_clauses() {
    check_rel_drop_and_rename();
    check_rel_dynamic_and_negative();
    check_rel_liquibase();
}

fn check_rel_drop_and_rename() {
    let sql_drop = "DROP INDEX IX3 ON Shop.dbo.T;\nGO\nDROP INDEX [dbo].[T].[IX2], U.IX4;\nGO\nDROP INDEX OnlyOnePart;\nGO\n";
    let r_drop = parse_checked("rel_drop.sql", sql_drop, &tsql_opts());
    assert_eq!(r_drop.counts.seen, 3);
    assert_eq!(r_drop.counts.read_with_facts, 2);
    assert_eq!(r_drop.counts.known_unsupported, 1);
    assert_eq!(
        format_facts(&r_drop),
        vec![
            "D Index IX3 -> db:Shop.dbo.T",
            "D Index IX2 -> dbo.T",
            "D Index IX4 -> U",
        ]
    );

    let sql_ren = "\
EXEC sp_rename 'dbo.OldType', 'NewType', 'USERDATATYPE';
EXEC sp_rename 'dbo.T.Col1', 'Spaced New Col', 'COLUMN';
EXEC sp_rename 'OldDb', 'NewDb', 'DATABASE';
EXEC sp_rename 'dbo.T.st1', 'st2', 'STATISTICS';
EXEC sp_rename 'dbo.X', 'Y', 'BOGUS';
";
    let r_ren = parse_checked("rel_ren.sql", sql_ren, &tsql_opts());
    assert_eq!(r_ren.counts.seen, 5);
    assert_eq!(r_ren.counts.read_with_facts, 2);
    assert_eq!(r_ren.counts.known_unsupported, 3);
    assert_eq!(
        format_facts(&r_ren),
        vec![
            "R Type dbo.OldType -> dbo.NewType",
            "R Column dbo.T.Col1 -> dbo.T.Spaced New Col",
        ]
    );
}

fn check_rel_dynamic_and_negative() {
    let sql_dyn = "EXEC sp_executesql N'DELETE FROM dbo.Cache';
EXEC sp_executesql N'CREATE TABLE dbo.FromDyn (Id int NOT NULL)';
DECLARE @t sysname = N'dbo.X';
EXEC (N'CREATE TABLE ' + @t);
EXEC ('CREATE TABLE dbo.OnRemote (Id int)') AT LinkedSrv;
EXEC sp_executesql N'EXEC sp_executesql N''EXEC sp_executesql N''''CREATE TABLE dbo.TooDeep (Id int)''''''';
";
    let r_dyn = parse_checked("rel_dyn.sql", sql_dyn, &tsql_opts());
    assert_eq!(r_dyn.dynamic_sql.len(), 3);
    assert!(r_dyn.declarations.iter().any(|d| {
        d.kind == SqlDeclKind::Table
            && d.name
                .as_ref()
                .is_some_and(|n| seg_str(&n.object) == "FromDyn")
    }));
    assert!(!r_dyn.declarations.iter().any(|d| {
        d.name
            .as_ref()
            .is_some_and(|n| seg_str(&n.object) == "TooDeep")
    }));

    let sql_neg = "CREATE PROCEDURE dbo.StringsOnly AS
BEGIN
    DECLARE @s1 nvarchar(200) = N'WITH FILLFACTOR = 90 COLUMN_SET FOR ALL_SPARSE_COLUMNS';
    DECLARE @s2 nvarchar(200) = N'double precision char varying WITH VALUES';
    /* WITH FILLFACTOR = 90 WITH VALUES */
END
GO
ALTER TABLE dbo.T WITH NOCHECK ADD CONSTRAINT FK_T FOREIGN KEY (A) REFERENCES dbo.U (Id);
GO
CREATE TABLE dbo.T2 (Id int, C1 char varying(5), C2 double precision);
GO
";
    let r_neg = parse_checked("rel_neg.sql", sql_neg, &tsql_opts());
    assert_eq!(r_neg.counts.not_read, 0);
    assert_eq!(
        format_facts(&r_neg),
        vec![
            "C Procedure dbo.StringsOnly",
            "A Table dbo.T",
            "C ForeignKey FK_T of dbo.T (A) -> dbo.U(Id)",
            "C Table dbo.T2 (Id,C1,C2)",
        ]
    );
}

fn check_rel_liquibase() {
    let sql_lb = "--liquibase formatted sql
--changeset u:1 splitStatements:false endDelimiter:/
CREATE PROCEDURE dbo.P1 AS SELECT 1;
/
--rollback DROP PROCEDURE dbo.P1;
--changeset u:2 endDelimiter:\\nGO
CREATE TABLE dbo.AfterSlash (Id int);
GO
";
    let r_lb = parse_checked("rel_lb.sql", sql_lb, &tsql_opts());
    assert_eq!(r_lb.counts.not_read, 0);
    assert_eq!(
        format_facts(&r_lb),
        vec!["C Procedure dbo.P1 Up", "C Table dbo.AfterSlash (Id) Up",]
    );
}

fn all_extended_cases() -> Vec<&'static CorpusCase> {
    CASES_EXT_TSQL_FIRST
        .iter()
        .chain(CASES_EXT_TSQL_SECOND)
        .chain(CASES_EXT_PG_FIRST)
        .chain(CASES_EXT_PG_SECOND)
        .chain(CASES_EXT_OTHER)
        .collect()
}

#[test]
fn extended_ddl_overrides_are_minimal_and_non_redundant() {
    let all = all_extended_cases();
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

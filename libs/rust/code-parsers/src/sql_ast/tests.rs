use super::ast_support::parse_name_segment;
use super::dialect::recognize_dialect;
use super::model::*;
use super::splitter::{LineIndex, parse_sql_file, slice_bytes, slice_str};

#[test]
fn sql_ast_v2_type_invariants() {
    let lines = LineIndex::new("SELECT * FROM $(Db).dbo.:tbl;");
    let db_seg = parse_name_segment("$(Db)", 0, 5, &lines).expect("sqlcmd").0;
    let tbl_seg = parse_name_segment(":tbl", 0, 4, &lines).expect("colon").0;

    let mut cert = Certainty::Certain.with_segment(&db_seg);
    assert_eq!(
        cert,
        Certainty::Uncertain(UncertaintyReason::ExternalPlaceholder)
    );

    // Existing non-placeholder uncertainty stays intact.
    cert = Certainty::Uncertain(UncertaintyReason::DynamicSql).with_segment(&tbl_seg);
    assert_eq!(cert, Certainty::Uncertain(UncertaintyReason::DynamicSql));

    // Qualifier-only placeholders keep Certain on the fact while object/column placeholders force uncertainty.
    let qualifier_only = SqlName {
        server: None,
        database: Some(db_seg.clone()),
        schema: None,
        package: None,
        object: NameSegment::Identifier(NamePart {
            text: "orders".to_owned(),
            quoted: false,
            span: SqlSpan::zero(),
        }),
        column: None,
        db_link: None,
        span: SqlSpan::zero(),
    };
    assert!(qualifier_only.has_placeholder());
    assert!(!qualifier_only.has_object_or_column_placeholder());
    assert_eq!(
        Certainty::Certain.with_name(&qualifier_only),
        Certainty::Certain
    );

    let mixed_schema_name = SqlName {
        server: None,
        database: None,
        schema: Some(NameSegment::Mixed {
            written: "tenant_${tenant}".to_owned(),
            placeholders: vec![Placeholder {
                name: Some("tenant".to_owned()),
                style: PlaceholderStyle::Braced,
                span: SqlSpan::zero(),
            }],
            span: SqlSpan::zero(),
        }),
        package: None,
        object: NameSegment::Identifier(NamePart {
            text: "orders".to_owned(),
            quoted: false,
            span: SqlSpan::zero(),
        }),
        column: None,
        db_link: None,
        span: SqlSpan::zero(),
    };
    assert!(mixed_schema_name.has_placeholder());

    let placeholder_obj = SqlName::simple(tbl_seg);
    assert!(placeholder_obj.has_object_or_column_placeholder());
    assert_eq!(
        Certainty::Certain.with_name(&placeholder_obj),
        Certainty::Uncertain(UncertaintyReason::ExternalPlaceholder)
    );

    let placement_if_not_exists = DeclPlacement {
        scope_idx: 0,
        if_exists_clause: true,
        conditional: false,
    };
    let placement_branch = DeclPlacement {
        scope_idx: 1,
        if_exists_clause: false,
        conditional: true,
    };
    assert!(placement_if_not_exists.if_exists_clause && !placement_if_not_exists.conditional);
    assert!(!placement_branch.if_exists_clause && placement_branch.conditional);
}

#[test]
fn slice_helpers_respect_bounds_and_scope_table_interning() {
    assert_eq!(slice_str("abcdef", 1, 4), "bcd");
    assert_eq!(slice_str("abc", 10, 20), "");
    assert_eq!(slice_bytes(b"abcdef", 2, 5), b"cde");
    assert_eq!(slice_bytes(b"abc", 9, 10), b"");

    let mut parsed = parse_sql_file("empty.sql", "", &SqlParseOptions::default());
    assert_eq!(parsed.provenance.schema_version, SQL_RESULT_SCHEMA_VERSION);
    assert_eq!(parsed.provenance.rules_version, SQL_RULES_VERSION);

    let s0 = parsed.intern_scope(EnclosingScope::LooseStatement);
    let s1 = parsed.intern_scope(EnclosingScope::AnonymousBlock {
        span: SqlSpan::zero(),
    });
    let s1_again = parsed.intern_scope(EnclosingScope::AnonymousBlock {
        span: SqlSpan::zero(),
    });
    assert_eq!(s0, 0);
    assert_eq!(s1, 1);
    assert_eq!(s1_again, 1);
    assert!(matches!(
        parsed.scope(1),
        Some(EnclosingScope::AnonymousBlock { .. })
    ));

    let c0 = parsed.intern_context(StatementContext::default());
    assert_eq!(c0, 0);
    let c1_ctx = StatementContext {
        database: Some(
            parse_name_segment("Sales", 0, 5, &LineIndex::new("Sales"))
                .expect("ident")
                .0,
        ),
        ..StatementContext::default()
    };
    let c1 = parsed.intern_context(c1_ctx.clone());
    let c1_again = parsed.intern_context(c1_ctx);
    assert_eq!(c1, 1);
    assert_eq!(c1_again, 1);
    assert!(
        parsed
            .context(1)
            .and_then(|c| c.database.as_ref())
            .is_some()
    );
}

#[test]
fn dialect_signal_ties_fall_back_to_general() {
    let mixed = "CREATE TABLE `a` (id INT);\nCREATE TABLE [b] (id INT);";
    let res = recognize_dialect(mixed, &SqlParseOptions::default());
    assert_eq!(res.recognition.dialect, SqlDialect::General);
    assert_eq!(res.recognition.method, RecognitionMethod::FallbackGeneral);
}

#[test]
fn parse_name_segment_preserves_utf8_and_mixed_placeholders() {
    let src = "Vertrieb_Süd $(Db) Prod_$(Env) $(Db)_Archive";
    let lines = LineIndex::new(src);
    let end = src.len();

    let (utf8, p1) = parse_name_segment(src, 0, end, &lines).expect("utf8");
    assert!(
        matches!(utf8, NameSegment::Identifier(ref part) if part.text == "Vertrieb_Süd" && !part.quoted)
    );

    let (ph, p2) = parse_name_segment(src, p1, end, &lines).expect("sqlcmd");
    assert!(
        matches!(ph, NameSegment::Placeholder(ref p) if p.name.as_deref() == Some("Db") && p.style == PlaceholderStyle::SqlCmd)
    );

    let (mix1, p3) = parse_name_segment(src, p2, end, &lines).expect("suffix mixed");
    assert!(matches!(
        mix1,
        NameSegment::Mixed { ref written, ref placeholders, .. }
            if written == "Prod_$(Env)"
                && placeholders.len() == 1
                && placeholders[0].name.as_deref() == Some("Env")
    ));

    let (mix2, p4) = parse_name_segment(src, p3, end, &lines).expect("prefix mixed");
    assert_eq!(p4, end);
    assert!(matches!(
        mix2,
        NameSegment::Mixed { ref written, ref placeholders, .. }
            if written == "$(Db)_Archive"
                && placeholders.len() == 1
                && placeholders[0].name.as_deref() == Some("Db")
    ));
}

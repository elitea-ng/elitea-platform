//! Postgres Level-2 AST extractor powered by `tree-sitter-postgres`.

use super::ast_support::{
    ColumnEmitMode, SqlBuildCtx, StmtCheckpoint, collect_nested_list_nodes, make_decl,
    node_end_without_trailing_semi, parse_name_segment, parse_tree_bounded,
    recompute_context_certainty, segment_from_ast_node, span_in_chunk, span_range_in_chunk,
    unescape_sql_string_literal, unescape_sql_string_literal_with_map,
};
use super::model::{
    CallArgs, Certainty, ColumnDecl, ColumnRef, DeclOp, DeclPlacement, DescriptionTarget, LimitHit,
    NamePart, NameSegment, ParamMode, RoutineParam, SkipReason, SkippedStatement, SqlDeclKind,
    SqlDescription, SqlDialect, SqlName, SqlSpan, StatementContext, StatementMeta,
    StatementOutcome, TableRelation, TriggerAction, TriggerEvent, TriggerTiming, UncertaintyReason,
};
use super::splitter::{
    LineIndex, ParseSession, SkipLexResult, bytes_eq_icase, check_bulk_insert_limit,
    collect_head_words, line_end, match_dollar_quote_tag, skip_block_comment, skip_dollar_quote,
    skip_quoted_ident, skip_single_quote, slice_bytes, slice_has_byte, slice_str, trim_ascii_range,
};
use crate::visit_support::{byte_bounds, raw_node_text};
use tree_sitter::{Node, Parser};

/// PostgreSQL statement node kinds that intentionally carry no DDL fact.
///
/// Any statement node kind NOT handled by an extractor and NOT listed here fails
/// closed (`KnownUnsupported` or `Uncertain(UnsupportedConstruct)`).
pub(crate) const PG_NO_FACT_STMT_KINDS: &[(&str, &str)] = &[
    ("comment", "SQL block comment carries no schema fact"),
    ("line_comment", "SQL line comment carries no schema fact"),
    (
        "TransactionStmt",
        "Transaction control statement carries no DDL fact",
    ),
    (
        "TransactionStmtLegacy",
        "Legacy transaction control statement carries no DDL fact",
    ),
    (
        "VariableSetStmt",
        "Session SET option updates context without declaring an object",
    ),
    (
        "VariableResetStmt",
        "Session RESET option updates context without declaring an object",
    ),
    (
        "InsertStmt",
        "DML INSERT writes rows; DML usage extraction is omitted here",
    ),
    (
        "UpdateStmt",
        "DML UPDATE modifies rows; DML usage extraction is omitted here",
    ),
    (
        "DeleteStmt",
        "DML DELETE removes rows; DML usage extraction is omitted here",
    ),
    (
        "MergeStmt",
        "DML MERGE mutates rows; DML usage extraction is omitted here",
    ),
    ("CopyStmt", "COPY bulk data transfer carries no DDL fact"),
    (
        "CallStmt",
        "Procedure CALL usage extraction is omitted here",
    ),
    ("ExplainStmt", "EXPLAIN query plan carries no DDL fact"),
    ("VariableShowStmt", "Session SHOW query carries no DDL fact"),
    (
        "GrantStmt",
        "Permission GRANT does not declare schema structure",
    ),
    (
        "GrantRoleStmt",
        "Role membership GRANT does not declare schema structure",
    ),
];

/// Clause node kinds allowed inside PostgreSQL table/type statements without
/// marking the owning declaration uncertain.
pub(crate) const PG_NO_FACT_CLAUSE_KINDS: &[(&str, &str)] = &[
    ("comment", "Inline comment inside DDL statement"),
    ("line_comment", "Line comment inside DDL statement"),
    ("OptTemp", "TEMPORARY / UNLOGGED / LOCAL storage modifier"),
    ("qualified_name", "Statement target object name"),
    ("any_name", "Statement target object name"),
    ("relation_expr", "Target relation expression"),
    ("OptPartitionSpec", "PARTITION BY specification"),
    ("OptWith", "Storage parameters WITH (...)"),
    ("OnCommitOption", "Temporary table ON COMMIT option"),
    ("OptTableSpace", "TABLESPACE storage clause"),
    ("OptInherit", "Table INHERITS list handled separately"),
    (
        "OptTableElementList",
        "Table element list handled explicitly",
    ),
    (
        "OptTypedTableElementList",
        "Typed table element list handled explicitly",
    ),
    ("opt_column_list", "Explicit column name list"),
    ("columnList", "Column name list"),
    (
        "table_access_method_clause",
        "USING access method specification",
    ),
    (
        "PartitionBoundSpec",
        "Partition bound FOR VALUES clause on PARTITION OF",
    ),
    ("opt_if_not_exists", "IF NOT EXISTS guard"),
    ("opt_with", "Optional WITH storage parameters"),
    ("OptNoLog", "Optional LOGGED/UNLOGGED modifier"),
    (
        "create_generic_options",
        "Foreign table OPTIONS (...) clause carries no schema fact",
    ),
    (
        "columnOptions",
        "Inherited or partition column option override carries no new column declaration",
    ),
];

#[must_use]
pub(crate) fn is_pg_no_fact_stmt(kind: &str) -> bool {
    for &(k, _) in PG_NO_FACT_STMT_KINDS {
        if k == kind {
            return true;
        }
    }
    false
}

#[must_use]
pub(crate) fn is_pg_no_fact_clause(kind: &str) -> bool {
    if matches!(kind.as_bytes(), [b'k', b'w', b'_', ..]) {
        return true;
    }
    for &(k, _) in PG_NO_FACT_CLAUSE_KINDS {
        if k == kind {
            return true;
        }
    }
    false
}

/// Tracks transaction-scoped `search_path` / schema state across sequential Postgres statements.
#[derive(Debug, Clone, Default)]
pub(crate) struct PgSessionState {
    pub(crate) in_tx: bool,
    pub(crate) tx_aborted: bool,
    pub(crate) savepoints_overflowed: bool,
    pub(crate) pre_tx_context: Option<StatementContext>,
    pub(crate) pre_local_context: Option<StatementContext>,
    pub(crate) tx_start: Option<(usize, usize)>,
    pub(crate) savepoints: Vec<(Vec<u8>, (usize, usize), u32)>,
}

struct PgCtx<'a, 'b, 'c> {
    build: &'a mut SqlBuildCtx<'b>,
    session: &'a mut ParseSession<'c>,
    pg_state: &'a mut PgSessionState,
    chunk: &'a str,
    chunk_base: usize,
}

/// Parses one Postgres statement chunk (or a multi-statement migration block chunk).
pub(crate) fn parse_postgres_statement(
    ctx: &mut SqlBuildCtx<'_>,
    stmt_chunk: &str,
    stmt_base: usize,
    pg_state: &mut PgSessionState,
    session: &mut ParseSession<'_>,
) {
    parse_pg_inner(ctx, stmt_chunk, stmt_base, pg_state, session, false);
}

fn map_pg_limit_hit(reason: SkipReason) -> Option<LimitHit> {
    match reason {
        SkipReason::ParseTimeout => Some(LimitHit::MaxParseTimeMs),
        SkipReason::DepthLimitExceeded => Some(LimitHit::MaxTreeDepth),
        SkipReason::StatementTooLarge => Some(LimitHit::MaxStatementBytes),
        SkipReason::BulkInsertDumpTruncated => Some(LimitHit::MaxBulkInsertRows),
        SkipReason::SyntaxError
        | SkipReason::UnterminatedStringOrComment
        | SkipReason::UnsupportedDialectConstruct => None,
    }
}

fn try_split_pg_chunk(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    pg_state: &mut PgSessionState,
    session: &mut ParseSession<'_>,
    already_split: bool,
) -> bool {
    if already_split {
        return false;
    }
    let segs = split_pg_top_level_semis(chunk);
    if segs.len() <= 1 {
        return false;
    }
    for (s, e) in segs {
        parse_pg_inner(
            ctx,
            slice_str(chunk, s, e),
            chunk_base + s,
            pg_state,
            session,
            true,
        );
    }
    true
}

fn handle_oversized_pg_chunk(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    pg_state: &mut PgSessionState,
    session: &mut ParseSession<'_>,
    already_split: bool,
) {
    if try_split_pg_chunk(ctx, chunk, chunk_base, pg_state, session, already_split) {
        return;
    }
    if check_bulk_insert_limit(
        AsRef::<[u8]>::as_ref(chunk),
        session.dialect,
        ctx.limits.max_bulk_insert_rows,
    )
    .is_some()
    {
        ctx.result.record_limit_hit(LimitHit::MaxBulkInsertRows);
        push_pg_skipped(
            ctx,
            chunk,
            chunk_base,
            session,
            SkipReason::BulkInsertDumpTruncated,
        );
        return;
    }
    ctx.result.record_limit_hit(LimitHit::MaxStatementBytes);
    push_pg_skipped(
        ctx,
        chunk,
        chunk_base,
        session,
        SkipReason::StatementTooLarge,
    );
}

fn parse_pg_inner(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    pg_state: &mut PgSessionState,
    session: &mut ParseSession<'_>,
    already_split: bool,
) {
    if ctx.is_budget_exhausted() {
        let bytes = AsRef::<[u8]>::as_ref(chunk);
        let (ts, te) = trim_ascii_range(bytes, 0, bytes.len());
        if ts < te && !ctx.hit_max_statements() {
            ctx.drop_statement_due_to_budget();
        }
        return;
    }

    if ctx.is_timed_out() {
        ctx.result.record_limit_hit(LimitHit::MaxParseTimeMs);
        push_pg_skipped(ctx, chunk, chunk_base, session, SkipReason::ParseTimeout);
        return;
    }

    if chunk.len() > ctx.limits.max_statement_bytes {
        handle_oversized_pg_chunk(ctx, chunk, chunk_base, pg_state, session, already_split);
        return;
    }

    let mut parser = Parser::new();
    if parser
        .set_language(&tree_sitter_postgres::LANGUAGE.into())
        .is_err()
    {
        return;
    }

    let tree = match parse_tree_bounded(&mut parser, chunk, ctx.limits.max_tree_depth, ctx.deadline)
    {
        Ok(t) => t,
        Err(reason) => {
            if let Some(hit) = map_pg_limit_hit(reason) {
                ctx.result.record_limit_hit(hit);
            }
            push_pg_skipped(ctx, chunk, chunk_base, session, reason);
            return;
        }
    };

    let root = tree.root_node();
    if root.has_error() {
        if !try_split_pg_chunk(ctx, chunk, chunk_base, pg_state, session, already_split) {
            push_pg_skipped(ctx, chunk, chunk_base, session, SkipReason::SyntaxError);
        }
        return;
    }

    let mut pctx = PgCtx {
        build: ctx,
        session,
        pg_state,
        chunk,
        chunk_base,
    };
    walk_source_file(&mut pctx, root);
}

fn split_pg_top_level_semis(chunk: &str) -> Vec<(usize, usize)> {
    let bytes = AsRef::<[u8]>::as_ref(chunk);
    let mut out = Vec::new();
    let mut p = 0;
    let mut seg_start = 0;
    while p < bytes.len() {
        let b = bytes[p];
        if matches!(b, b'e' | b'E') && bytes.get(p + 1) == Some(&b'\'') {
            p = match skip_single_quote(bytes, p + 1, true) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            };
            continue;
        }
        if b == b'\'' {
            p = match skip_single_quote(bytes, p, false) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            };
            continue;
        }
        if b == b'"' {
            p = match skip_quoted_ident(bytes, p, b'"') {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            };
            continue;
        }
        if b == b'$'
            && let Some(tag_len) = match_dollar_quote_tag(bytes, p)
        {
            p = match skip_dollar_quote(bytes, p, tag_len) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            };
            continue;
        }
        if b == b'-' && bytes.get(p + 1) == Some(&b'-') {
            p = line_end(bytes, p);
            continue;
        }
        if b == b'/' && bytes.get(p + 1) == Some(&b'*') {
            p = match skip_block_comment(bytes, p, true) {
                SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
            };
            continue;
        }
        if b == b';' {
            let (ts, te) = trim_ascii_range(bytes, seg_start, p);
            if ts < te {
                out.push((ts, p + 1));
            }
            seg_start = p + 1;
        }
        p += 1;
    }
    let (ts, te) = trim_ascii_range(bytes, seg_start, bytes.len());
    if ts < te {
        out.push((ts, te));
    }
    out
}

fn is_skipped_pg_set_config_search_path(stmt_bytes: &[u8], after_set_config_pos: usize) -> bool {
    let mut p = after_set_config_pos;
    while p < stmt_bytes.len() && stmt_bytes[p].is_ascii_whitespace() {
        p += 1;
    }
    if stmt_bytes.get(p).copied() != Some(b'(') {
        return false;
    }
    p += 1;
    while p < stmt_bytes.len() && stmt_bytes[p].is_ascii_whitespace() {
        p += 1;
    }
    if stmt_bytes.get(p).copied() != Some(b'\'') {
        return false;
    }
    if let SkipLexResult::Advanced(end_q) = skip_single_quote(stmt_bytes, p, false) {
        let raw_s = slice_bytes(stmt_bytes, p, end_q);
        if let Ok(raw_str) = std::str::from_utf8(raw_s)
            && let Some((decoded, _, _)) = unescape_sql_string_literal(raw_str)
        {
            return bytes_eq_icase(AsRef::<[u8]>::as_ref(decoded.as_str()), b"search_path");
        }
    }
    false
}

fn invalidate_pg_context_on_skipped(stmt_bytes: &[u8], session: &mut ParseSession<'_>) {
    let words = collect_head_words(stmt_bytes, 0, stmt_bytes.len(), SqlDialect::Postgres, 7);
    let tok = |idx: usize| words.get(idx).map(|&(s, e)| slice_bytes(stmt_bytes, s, e));
    let should_invalidate = match tok(0) {
        Some(w0) if bytes_eq_icase(w0, b"set") => {
            let mut idx = 1usize;
            if tok(idx)
                .is_some_and(|t| bytes_eq_icase(t, b"local") || bytes_eq_icase(t, b"session"))
            {
                idx += 1;
            }
            tok(idx)
                .is_some_and(|t| bytes_eq_icase(t, b"search_path") || bytes_eq_icase(t, b"schema"))
        }
        Some(w0) if bytes_eq_icase(w0, b"reset") => {
            tok(1).is_some_and(|t| bytes_eq_icase(t, b"search_path") || bytes_eq_icase(t, b"all"))
        }
        Some(w0) if bytes_eq_icase(w0, b"select") => {
            if tok(1).is_some_and(|t| bytes_eq_icase(t, b"set_config")) {
                let sc_end = words[1].1;
                is_skipped_pg_set_config_search_path(stmt_bytes, sc_end)
            } else if tok(1).is_some_and(|t| bytes_eq_icase(t, b"pg_catalog"))
                && tok(2) == Some(b".")
                && tok(3).is_some_and(|t| bytes_eq_icase(t, b"set_config"))
            {
                let sc_end = words[3].1;
                is_skipped_pg_set_config_search_path(stmt_bytes, sc_end)
            } else {
                false
            }
        }
        _ => false,
    };
    if should_invalidate {
        session.current_context.search_path.clear();
        session.current_context.schema = None;
        session.current_context.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
    }
}

fn push_pg_skipped(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    session: &mut ParseSession<'_>,
    reason: SkipReason,
) {
    let bytes = AsRef::<[u8]>::as_ref(chunk);
    let (ts, te) = trim_ascii_range(bytes, 0, bytes.len());
    if ts >= te {
        return;
    }
    if ctx.hit_max_statements() {
        invalidate_pg_context_on_skipped(slice_bytes(bytes, ts, te), session);
        return;
    }
    if ctx.is_budget_exhausted() {
        ctx.drop_statement_due_to_budget();
        invalidate_pg_context_on_skipped(slice_bytes(bytes, ts, te), session);
        return;
    }
    let mut end_no_semi = te;
    if bytes[end_no_semi - 1] == b';' {
        let (_, trimmed_end) = trim_ascii_range(bytes, ts, end_no_semi - 1);
        if trimmed_end > ts {
            end_no_semi = trimmed_end;
        }
    }
    let span = ctx.lines.span(chunk_base + ts, chunk_base + end_no_semi);
    let stmt_cp = ctx.begin_stmt();
    let context_idx = ctx.intern_context(session.current_context.clone());
    let stmt_idx = u32::try_from(ctx.result.statements.len()).unwrap_or(u32::MAX);
    ctx.result.counts.seen = ctx.result.counts.seen.saturating_add(1);
    if ctx.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span,
        outcome: StatementOutcome::NotRead,
        migration_section: session.current_section,
        context_idx,
    }) {
        ctx.push_skipped(SkippedStatement {
            statement_idx: stmt_idx,
            span,
            reason,
        });
        if let Some(limit) = ctx.stmt_limit_hit() {
            ctx.rollback_stmt(stmt_cp, limit);
        } else {
            ctx.result.counts.not_read = ctx.result.counts.not_read.saturating_add(1);
        }
    } else {
        ctx.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
    }
    invalidate_pg_context_on_skipped(slice_bytes(bytes, ts, te), session);
}

fn walk_source_file(pctx: &mut PgCtx<'_, '_, '_>, root: Node<'_>) {
    let mut cursor = root.walk();
    for ch in root.named_children(&mut cursor) {
        if ch.kind() == "toplevel_stmt" {
            let inner = unwrap_pg_stmt(ch);
            handle_pg_stmt(pctx, ch, inner);
        }
    }
}

fn unwrap_pg_stmt(mut node: Node<'_>) -> Node<'_> {
    while matches!(node.kind(), "toplevel_stmt" | "stmt" | "schema_stmt")
        && node.named_child_count() == 1
        && let Some(ch) = node.named_child(0)
    {
        node = ch;
    }
    node
}

fn pg_has_error(node: Node<'_>) -> bool {
    if node.has_error() || node.is_missing() {
        return true;
    }
    let mut cursor = node.walk();
    let mut visiting = true;
    while visiting {
        let cur = cursor.node();
        if cur.has_error() || cur.is_missing() || cur.kind() == "ERROR" {
            return true;
        }
        if cursor.goto_first_child() {
            continue;
        }
        while !cursor.goto_next_sibling() {
            if !cursor.goto_parent() {
                visiting = false;
                break;
            }
        }
    }
    false
}

fn pg_role_spec_name_node(role_spec: Node<'_>) -> Option<Node<'_>> {
    if let Some(cid) = find_direct_child(role_spec, "ColId") {
        return Some(cid);
    }
    find_direct_child(role_spec, "NonReservedWord")
}

fn pg_create_schema_name(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'_>) -> Option<NameSegment> {
    let node = find_direct_child(stmt, "opt_single_name")
        .or_else(|| find_direct_child(stmt, "ColId"))
        .or_else(|| {
            has_kw_kind(stmt, "kw_authorization")
                .then(|| find_direct_child(stmt, "RoleSpec"))
                .flatten()
                .and_then(pg_role_spec_name_node)
        })?;
    Some(segment_from_ast_node(
        node,
        pctx.chunk,
        pctx.chunk_base,
        pctx.build.lines,
    ))
}

fn create_schema_stmt_context(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'_>) -> StatementContext {
    let mut ctx = pctx.session.current_context.clone();
    if let Some(elt_list) = find_direct_child(stmt, "OptSchemaEltList")
        && elt_list.named_child_count() > 0
        && let Some(seg) = pg_create_schema_name(pctx, stmt)
    {
        let seg_cert = ctx.certainty.with_segment(&seg);
        ctx.schema = Some(seg);
        if matches!(ctx.certainty, Certainty::Certain) {
            ctx.certainty = recompute_context_certainty(&ctx);
        } else {
            ctx.certainty = seg_cert;
        }
    }
    ctx
}

fn unwrap_pg_expr_chain<'a>(mut node: Node<'a>, stop_kinds: &[&str]) -> Option<Node<'a>> {
    for _ in 0..8 {
        if stop_kinds.iter().any(|&k| node.kind() == k) {
            return Some(node);
        }
        let next = find_direct_child(node, "a_expr")
            .or_else(|| find_direct_child(node, "a_expr_prec"))
            .or_else(|| find_direct_child(node, "c_expr"))
            .or_else(|| find_direct_child(node, "AexprConst"));
        if let Some(ch) = next
            && node.named_child_count() == 1
        {
            node = ch;
        } else {
            return None;
        }
    }
    None
}

fn pg_set_config_app<'a>(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'a>) -> Option<Node<'a>> {
    let snp = find_direct_child(stmt, "select_no_parens")?;
    let ss = find_direct_child(snp, "simple_select")?;
    if find_direct_child(ss, "from_clause").is_some()
        || find_direct_child(ss, "into_clause").is_some()
    {
        return None;
    }
    let otl = find_direct_child(ss, "opt_target_list")?;
    let tl = find_direct_child(otl, "target_list")?;
    if tl.named_child_count() != 1 {
        return None;
    }
    let tel = find_direct_child(tl, "target_el")?;
    let expr = find_direct_child(tel, "a_expr")?;
    let c_expr = unwrap_pg_expr_chain(expr, &["c_expr"])?;
    let fe = find_direct_child(c_expr, "func_expr")?;
    let fa = find_direct_child(fe, "func_application")?;
    let fname_node = find_direct_child(fa, "func_name")?;
    let fname = parse_pg_object_name(pctx, fname_node);
    if let NameSegment::Identifier(fn_part) = &fname.object {
        if !bytes_eq_icase(AsRef::<[u8]>::as_ref(fn_part.text.as_str()), b"set_config") {
            return None;
        }
    } else {
        return None;
    }
    if let Some(sc) = fname.schema.as_ref() {
        let NameSegment::Identifier(sc_part) = sc else {
            return None;
        };
        if !bytes_eq_icase(AsRef::<[u8]>::as_ref(sc_part.text.as_str()), b"pg_catalog") {
            return None;
        }
    } else if fname.database.is_some() || fname.server.is_some() {
        return None;
    }
    Some(fa)
}

struct DecodedSearchPath<'a> {
    decoded: &'a str,
    dec_bytes: &'a [u8],
    dec_lines: LineIndex,
    map: &'a [usize],
    arg1_start: usize,
}

fn push_decoded_search_path_segment(
    pctx: &PgCtx<'_, '_, '_>,
    src: &DecodedSearchPath<'_>,
    part_start: usize,
    part_end: usize,
    values: &mut Vec<NameSegment>,
) {
    let (ts, te) = trim_ascii_range(src.dec_bytes, part_start, part_end);
    if ts < te
        && let Some((mut seg, consumed)) = parse_name_segment(src.decoded, ts, te, &src.dec_lines)
        && consumed == te
        && let (Some(&rs), Some(&re)) = (src.map.get(ts), src.map.get(te))
    {
        let span = span_range_in_chunk(
            pctx.build.lines,
            pctx.chunk_base,
            src.arg1_start + rs,
            src.arg1_start + re,
        );
        match &mut seg {
            NameSegment::Identifier(p) => p.span = span,
            NameSegment::Placeholder(ph) => ph.span = span,
            NameSegment::Mixed { span: ms, .. } => *ms = span,
        }
        values.push(seg);
    }
}

fn collect_decoded_search_path_values(
    pctx: &PgCtx<'_, '_, '_>,
    decoded: &str,
    map: &[usize],
    arg1_start: usize,
) -> Vec<NameSegment> {
    let mut values = Vec::new();
    let mut part_start = 0usize;
    let src = DecodedSearchPath {
        decoded,
        dec_bytes: AsRef::<[u8]>::as_ref(decoded),
        dec_lines: LineIndex::new(decoded),
        map,
        arg1_start,
    };
    let mut in_quotes = false;
    for (idx, &b) in src.dec_bytes.iter().enumerate() {
        if b == b'"' {
            in_quotes = !in_quotes;
        } else if b == b',' && !in_quotes {
            push_decoded_search_path_segment(pctx, &src, part_start, idx, &mut values);
            part_start = idx + 1;
        }
    }
    push_decoded_search_path_segment(pctx, &src, part_start, src.dec_bytes.len(), &mut values);
    values
}

fn parse_pg_set_config_search_path(pctx: &mut PgCtx<'_, '_, '_>, fa: Node<'_>) -> bool {
    let Some(arg_list) = find_direct_child(fa, "func_arg_list") else {
        return false;
    };
    let args = collect_nested_list_nodes(arg_list, &["func_arg_list"], &["func_arg_expr"]);
    let Some(&first_arg) = args.first() else {
        return false;
    };
    let Some(a0_expr) = find_direct_child(first_arg, "a_expr") else {
        return false;
    };
    let Some(a0_const) = unwrap_pg_expr_chain(a0_expr, &["AexprConst"]) else {
        return false;
    };
    let Some(a0_lit) = find_direct_child(a0_const, "Sconst") else {
        return false;
    };
    let Some((key_str, _, _)) = unescape_sql_string_literal(raw_node_text(pctx.chunk, a0_lit))
    else {
        return false;
    };
    if !bytes_eq_icase(AsRef::<[u8]>::as_ref(key_str.as_str()), b"search_path") {
        return false;
    }

    let is_local = args.get(2).is_some_and(|&local_arg| {
        find_direct_child(local_arg, "a_expr")
            .and_then(|e| unwrap_pg_expr_chain(e, &["AexprConst"]))
            .is_some_and(|c| {
                has_kw_kind(c, "kw_true")
                    || find_direct_child(c, "Sconst").is_some_and(|s| {
                        unescape_sql_string_literal(raw_node_text(pctx.chunk, s)).is_some_and(
                            |(v, _, _)| {
                                let b = AsRef::<[u8]>::as_ref(v.as_str());
                                bytes_eq_icase(b, b"true") || bytes_eq_icase(b, b"t")
                            },
                        )
                    })
            })
    });
    if is_local && !pctx.pg_state.in_tx {
        return true;
    }
    if is_local && pctx.pg_state.in_tx && pctx.pg_state.pre_local_context.is_none() {
        pctx.pg_state.pre_local_context = Some(pctx.session.current_context.clone());
    }

    let Some(arg1_lit) = args
        .get(1)
        .and_then(|&arg1| find_direct_child(arg1, "a_expr"))
        .and_then(|e| unwrap_pg_expr_chain(e, &["AexprConst"]))
        .and_then(|c| find_direct_child(c, "Sconst"))
    else {
        pctx.session.current_context.search_path.clear();
        pctx.session.current_context.schema = None;
        pctx.session.current_context.certainty =
            Certainty::Uncertain(UncertaintyReason::ContextUnknown);
        return true;
    };

    let (arg1_start, _) = byte_bounds(arg1_lit);
    let Some((decoded, map)) =
        unescape_sql_string_literal_with_map(raw_node_text(pctx.chunk, arg1_lit))
    else {
        pctx.session.current_context.search_path.clear();
        pctx.session.current_context.schema = None;
        pctx.session.current_context.certainty =
            Certainty::Uncertain(UncertaintyReason::ContextUnknown);
        return true;
    };

    let values = collect_decoded_search_path_values(pctx, &decoded, &map, arg1_start);

    let is_empty = values.is_empty();
    update_search_path_context(pctx, is_empty, values);
    if !is_local && pctx.pg_state.in_tx && pctx.pg_state.pre_local_context.is_some() {
        pctx.pg_state.pre_local_context = Some(pctx.session.current_context.clone());
    }
    true
}

fn check_pg_stmt_preflight(
    pctx: &mut PgCtx<'_, '_, '_>,
    outer: Node<'_>,
    stmt: Node<'_>,
    raw_s: usize,
    raw_e: usize,
) -> bool {
    let stmt_bytes = slice_bytes(AsRef::<[u8]>::as_ref(pctx.chunk), raw_s, raw_e);
    if raw_e.saturating_sub(raw_s) > pctx.build.limits.max_statement_bytes {
        pctx.build
            .result
            .record_limit_hit(LimitHit::MaxStatementBytes);
        push_pg_skipped(
            pctx.build,
            slice_str(pctx.chunk, raw_s, raw_e),
            pctx.chunk_base + raw_s,
            pctx.session,
            SkipReason::StatementTooLarge,
        );
        return true;
    }
    if pg_has_error(outer) {
        push_pg_skipped(
            pctx.build,
            slice_str(pctx.chunk, raw_s, raw_e),
            pctx.chunk_base + raw_s,
            pctx.session,
            SkipReason::SyntaxError,
        );
        return true;
    }
    if stmt.kind() == "InsertStmt"
        && check_bulk_insert_limit(
            stmt_bytes,
            pctx.session.dialect,
            pctx.build.limits.max_bulk_insert_rows,
        )
        .is_some()
    {
        pctx.build
            .result
            .record_limit_hit(LimitHit::MaxBulkInsertRows);
        push_pg_skipped(
            pctx.build,
            slice_str(pctx.chunk, raw_s, raw_e),
            pctx.chunk_base + raw_s,
            pctx.session,
            SkipReason::BulkInsertDumpTruncated,
        );
        return true;
    }
    false
}

fn finish_pg_stmt(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt_cp: StmtCheckpoint,
    decls_before: usize,
    descs_before: usize,
    supported: bool,
) {
    if let Some(limit) = pctx.build.stmt_limit_hit() {
        pctx.build.rollback_stmt(stmt_cp, limit);
        return;
    }
    let facts_added = pctx.build.result.declarations.len() > decls_before
        || pctx.build.result.descriptions.len() > descs_before;
    if facts_added && !supported {
        pctx.build.mark_range_uncertain_unsupported(decls_before);
    }
    if facts_added {
        if pctx.pg_state.tx_aborted {
            pctx.build
                .mark_all_range_uncertain_unsupported(decls_before, descs_before);
        } else if pctx.pg_state.savepoints_overflowed {
            pctx.build.mark_range_uncertain(
                decls_before,
                descs_before,
                UncertaintyReason::TruncatedByLimit,
            );
        }
    }

    let outcome = if facts_added {
        pctx.build.result.counts.read_with_facts =
            pctx.build.result.counts.read_with_facts.saturating_add(1);
        StatementOutcome::ReadWithFacts
    } else if !supported {
        pctx.build.result.counts.known_unsupported =
            pctx.build.result.counts.known_unsupported.saturating_add(1);
        StatementOutcome::KnownUnsupported
    } else {
        pctx.build.result.counts.read_no_graph_facts = pctx
            .build
            .result
            .counts
            .read_no_graph_facts
            .saturating_add(1);
        StatementOutcome::ReadNoGraphFacts
    };
    if let Some(meta) = pctx.build.result.statements.last_mut() {
        meta.outcome = outcome;
    }
}

fn handle_pg_stmt(pctx: &mut PgCtx<'_, '_, '_>, outer: Node<'_>, stmt: Node<'_>) {
    if pctx.build.hit_max_statements() {
        return;
    }
    if pctx.build.is_budget_exhausted() {
        pctx.build.drop_statement_due_to_budget();
        return;
    }
    let (raw_s, _) = byte_bounds(outer);
    let raw_e = node_end_without_trailing_semi(outer);
    let stmt_span = span_range_in_chunk(pctx.build.lines, pctx.chunk_base, raw_s, raw_e);
    if check_pg_stmt_preflight(pctx, outer, stmt, raw_s, raw_e) {
        return;
    }

    if matches!(
        stmt.kind(),
        "TransactionStmt" | "TransactionStmtLegacy" | "VariableSetStmt" | "VariableResetStmt"
    ) {
        handle_pg_session_or_tx(pctx, stmt, stmt_span);
        return;
    }

    if stmt.kind() == "DiscardStmt" && has_kw_kind(stmt, "kw_all") {
        update_search_path_context(pctx, true, Vec::new());
        record_pg_session_meta(pctx, stmt_span);
        return;
    }

    if stmt.kind() == "SelectStmt"
        && let Some(fa) = pg_set_config_app(pctx, stmt)
        && parse_pg_set_config_search_path(pctx, fa)
    {
        record_pg_session_meta(pctx, stmt_span);
        return;
    }

    let stmt_cp = pctx.build.begin_stmt();
    let stmt_ctx = if stmt.kind() == "CreateSchemaStmt" {
        create_schema_stmt_context(pctx, stmt)
    } else {
        pctx.session.current_context.clone()
    };
    let context_idx = pctx.build.intern_context(stmt_ctx);
    let stmt_idx = u32::try_from(pctx.build.result.statements.len()).unwrap_or(u32::MAX);
    pctx.build.result.counts.seen = pctx.build.result.counts.seen.saturating_add(1);
    if !pctx.build.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span: stmt_span,
        outcome: StatementOutcome::ReadNoGraphFacts,
        migration_section: pctx.session.current_section,
        context_idx,
    }) {
        pctx.build.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
        return;
    }

    let decls_before = pctx.build.result.declarations.len();
    let descs_before = pctx.build.result.descriptions.len();
    let supported = extract_pg_stmt_facts(pctx, stmt, stmt_idx, stmt_span);
    finish_pg_stmt(pctx, stmt_cp, decls_before, descs_before, supported);
}

fn record_pg_session_meta(pctx: &mut PgCtx<'_, '_, '_>, stmt_span: SqlSpan) {
    if pctx.build.hit_max_statements() {
        return;
    }
    if pctx.build.is_budget_exhausted() {
        pctx.build.drop_statement_due_to_budget();
        return;
    }
    let stmt_cp = pctx.build.begin_stmt();
    let context_idx = pctx.build.intern_context_ref(pctx.session.current_context);
    let stmt_idx = u32::try_from(pctx.build.result.statements.len()).unwrap_or(u32::MAX);
    pctx.build.result.counts.seen = pctx.build.result.counts.seen.saturating_add(1);
    if pctx.build.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span: stmt_span,
        outcome: StatementOutcome::ReadNoGraphFacts,
        migration_section: pctx.session.current_section,
        context_idx,
    }) {
        pctx.build.result.counts.read_no_graph_facts = pctx
            .build
            .result
            .counts
            .read_no_graph_facts
            .saturating_add(1);
    } else {
        pctx.build.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
    }
}

fn handle_pg_session_or_tx(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>, stmt_span: SqlSpan) {
    if pctx.build.hit_max_statements() {
        return;
    }
    match stmt.kind() {
        "TransactionStmt" | "TransactionStmtLegacy" => apply_pg_tx(pctx, stmt),
        "VariableSetStmt" => apply_pg_set(pctx, stmt),
        "VariableResetStmt" => apply_pg_reset(pctx, stmt),
        _ => {}
    }
    record_pg_session_meta(pctx, stmt_span);
}

fn extract_pg_savepoint_key(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'_>) -> Option<Vec<u8>> {
    let name_node = find_direct_child(stmt, "ColId")
        .or_else(|| find_direct_child(stmt, "name").and_then(|n| find_direct_child(n, "ColId")))
        .or_else(|| find_direct_child(stmt, "name"))?;
    let NameSegment::Identifier(part) =
        segment_from_ast_node(name_node, pctx.chunk, pctx.chunk_base, pctx.build.lines)
    else {
        return None;
    };
    let raw = AsRef::<[u8]>::as_ref(part.text.as_str());
    if raw.is_empty() {
        return None;
    }
    if part.quoted {
        Some(raw.to_vec())
    } else {
        Some(
            raw.iter()
                .map(|&b| if b.is_ascii_uppercase() { b + 32 } else { b })
                .collect(),
        )
    }
}

fn has_pg_tx_chain(stmt: Node<'_>) -> bool {
    let target = if let Some(opt) = find_direct_child(stmt, "opt_transaction_chain") {
        opt
    } else {
        stmt
    };
    let mut stack = vec![target];
    let mut saw_chain = false;
    let mut saw_no = false;
    while let Some(cur) = stack.pop() {
        match cur.kind() {
            "kw_chain" => saw_chain = true,
            "kw_no" => saw_no = true,
            _ => {
                let mut cursor = cur.walk();
                for ch in cur.children(&mut cursor) {
                    stack.push(ch);
                }
            }
        }
    }
    saw_chain && !saw_no
}

fn start_pg_tx(pctx: &mut PgCtx<'_, '_, '_>) {
    pctx.pg_state.in_tx = true;
    pctx.pg_state.tx_aborted = false;
    pctx.pg_state.savepoints_overflowed = false;
    pctx.pg_state.pre_tx_context = Some(pctx.session.current_context.clone());
    pctx.pg_state.pre_local_context = None;
    pctx.pg_state.tx_start = Some((
        pctx.build.result.declarations.len(),
        pctx.build.result.descriptions.len(),
    ));
    pctx.pg_state.savepoints.clear();
}

fn reset_pg_tx_state(pctx: &mut PgCtx<'_, '_, '_>) {
    pctx.pg_state.savepoints.clear();
    pctx.pg_state.pre_local_context = None;
    pctx.pg_state.pre_tx_context = None;
    pctx.pg_state.tx_start = None;
    pctx.pg_state.in_tx = false;
    pctx.pg_state.tx_aborted = false;
    pctx.pg_state.savepoints_overflowed = false;
}

fn mark_pg_tx_open_uncertain(pctx: &mut PgCtx<'_, '_, '_>, reason: UncertaintyReason) {
    if let Some((d0, desc0)) = pctx.pg_state.tx_start {
        pctx.build.mark_range_uncertain(d0, desc0, reason);
    }
}

fn apply_pg_savepoint(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    if !pctx.pg_state.in_tx || pctx.pg_state.tx_aborted {
        return;
    }
    if pctx.pg_state.savepoints_overflowed
        || pctx.pg_state.savepoints.len() >= pctx.build.limits.max_savepoints
    {
        pctx.build.result.record_limit_hit(LimitHit::MaxSavepoints);
        pctx.pg_state.savepoints_overflowed = true;
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::TruncatedByLimit);
        return;
    }
    if let Some(key) = extract_pg_savepoint_key(pctx, stmt) {
        let mark = (
            pctx.build.result.declarations.len(),
            pctx.build.result.descriptions.len(),
        );
        let ctx_idx = pctx.build.intern_context_ref(pctx.session.current_context);
        pctx.pg_state.savepoints.push((key, mark, ctx_idx));
    }
}

fn apply_pg_release_savepoint(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    if !pctx.pg_state.in_tx {
        return;
    }
    if pctx.pg_state.savepoints_overflowed {
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::TruncatedByLimit);
        return;
    }
    if pctx.pg_state.tx_aborted {
        return;
    }
    if let Some(key) = extract_pg_savepoint_key(pctx, stmt)
        && let Some(idx) = pctx
            .pg_state
            .savepoints
            .iter()
            .rposition(|(k, _, _)| *k == key)
    {
        pctx.pg_state.savepoints.truncate(idx);
    } else {
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::UnsupportedConstruct);
        pctx.pg_state.tx_aborted = true;
    }
}

fn apply_pg_rollback_to(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    if !pctx.pg_state.in_tx {
        return;
    }
    if pctx.pg_state.savepoints_overflowed {
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::TruncatedByLimit);
        return;
    }
    if let Some(key) = extract_pg_savepoint_key(pctx, stmt)
        && let Some(idx) = pctx
            .pg_state
            .savepoints
            .iter()
            .rposition(|(k, _, _)| *k == key)
    {
        let (_, (sd0, sdesc0), ctx_idx) = pctx.pg_state.savepoints[idx];
        pctx.build.mark_all_range_uncertain_unsupported(sd0, sdesc0);
        if let Some(saved_ctx) = pctx.build.result.contexts.get(ctx_idx as usize) {
            *pctx.session.current_context = saved_ctx.clone();
        }
        pctx.pg_state.savepoints.truncate(idx + 1);
        pctx.pg_state.tx_aborted = false;
    } else {
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::UnsupportedConstruct);
        pctx.pg_state.tx_aborted = true;
    }
}

fn close_pg_tx(pctx: &mut PgCtx<'_, '_, '_>, rollback: bool, chain: bool) {
    if !pctx.pg_state.in_tx {
        return;
    }
    if rollback || pctx.pg_state.tx_aborted {
        if let Some(prev) = pctx.pg_state.pre_tx_context.take() {
            *pctx.session.current_context = prev;
        }
        mark_pg_tx_open_uncertain(pctx, UncertaintyReason::UnsupportedConstruct);
    } else if let Some(prev) = pctx.pg_state.pre_local_context.take() {
        *pctx.session.current_context = prev;
    }
    reset_pg_tx_state(pctx);
    if chain {
        start_pg_tx(pctx);
    }
}

fn apply_pg_tx(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    let is_rollback = has_kw_kind(stmt, "kw_rollback") || has_kw_kind(stmt, "kw_abort");
    let is_commit = has_kw_kind(stmt, "kw_commit") || has_kw_kind(stmt, "kw_end");
    if has_kw_kind(stmt, "kw_prepare") {
        if pctx.pg_state.in_tx {
            mark_pg_tx_open_uncertain(pctx, UncertaintyReason::UnsupportedConstruct);
            if let Some(prev) = pctx.pg_state.pre_local_context.take() {
                *pctx.session.current_context = prev;
            }
            reset_pg_tx_state(pctx);
        }
    } else if has_kw_kind(stmt, "kw_begin") || has_kw_kind(stmt, "kw_start") {
        if !pctx.pg_state.in_tx {
            start_pg_tx(pctx);
        }
    } else if has_kw_kind(stmt, "kw_release") {
        apply_pg_release_savepoint(pctx, stmt);
    } else if is_rollback && (has_kw_kind(stmt, "kw_to") || has_kw_kind(stmt, "kw_savepoint")) {
        apply_pg_rollback_to(pctx, stmt);
    } else if has_kw_kind(stmt, "kw_savepoint") {
        apply_pg_savepoint(pctx, stmt);
    } else if is_commit {
        close_pg_tx(pctx, false, has_pg_tx_chain(stmt));
    } else if is_rollback {
        close_pg_tx(pctx, true, has_pg_tx_chain(stmt));
    }
}

fn apply_pg_set(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    let is_local = has_kw_kind(stmt, "kw_local");
    if is_local && !pctx.pg_state.in_tx {
        return;
    }
    let Some(set_rest) = find_direct_child(stmt, "set_rest") else {
        return;
    };
    let (is_schema_set, gen_opt, schema_container) =
        if let Some(more) = find_direct_child(set_rest, "set_rest_more") {
            (
                has_kw_kind(more, "kw_schema"),
                find_direct_child(more, "generic_set"),
                more,
            )
        } else {
            (
                has_kw_kind(set_rest, "kw_schema"),
                find_direct_child(set_rest, "generic_set"),
                set_rest,
            )
        };

    let mut is_search_path = is_schema_set;
    let mut is_default = false;
    let mut values: Vec<NameSegment> = Vec::new();

    if let Some(gen_node) = gen_opt {
        if let Some(var_name) = find_direct_child(gen_node, "var_name") {
            let seg =
                segment_from_ast_node(var_name, pctx.chunk, pctx.chunk_base, pctx.build.lines);
            if let NameSegment::Identifier(ref part) = seg
                && bytes_eq_icase(AsRef::<[u8]>::as_ref(part.text.as_str()), b"search_path")
            {
                is_search_path = true;
            }
        }
        if has_kw_kind(gen_node, "kw_default") {
            is_default = true;
        } else {
            collect_var_values(pctx, gen_node, &mut values);
        }
    } else if is_schema_set {
        collect_var_values(pctx, schema_container, &mut values);
    }

    if !is_search_path {
        return;
    }

    if is_local && pctx.pg_state.in_tx && pctx.pg_state.pre_local_context.is_none() {
        pctx.pg_state.pre_local_context = Some(pctx.session.current_context.clone());
    }

    update_search_path_context(pctx, is_default, values);
    if !is_local && pctx.pg_state.in_tx && pctx.pg_state.pre_local_context.is_some() {
        pctx.pg_state.pre_local_context = Some(pctx.session.current_context.clone());
    }
}

fn collect_var_values(pctx: &PgCtx<'_, '_, '_>, parent: Node<'_>, out: &mut Vec<NameSegment>) {
    let found = collect_nested_list_nodes(parent, &["var_list"], &["var_value", "Sconst", "ColId"]);
    for v in found {
        let inner = unwrap_var_value(v);
        if inner.kind() == "Sconst" {
            let raw = raw_node_text(pctx.chunk, inner);
            if let Some((decoded, rel_s, rel_e)) = unescape_sql_string_literal(raw) {
                // `SET search_path = ''` names no schema.
                if decoded.is_empty() {
                    continue;
                }
                let (s, _) = byte_bounds(inner);
                let span =
                    span_range_in_chunk(pctx.build.lines, pctx.chunk_base, s + rel_s, s + rel_e);
                // A string keeps its case: it is not folded like a bare word.
                out.push(NameSegment::Identifier(NamePart {
                    text: decoded,
                    quoted: true,
                    span,
                }));
                continue;
            }
        }
        out.push(segment_from_ast_node(
            inner,
            pctx.chunk,
            pctx.chunk_base,
            pctx.build.lines,
        ));
    }
}

fn unwrap_var_value(mut node: Node<'_>) -> Node<'_> {
    if node.kind() == "var_value" {
        if let Some(obs) = find_direct_child(node, "opt_boolean_or_string") {
            node = obs;
        } else if let Some(sc) = find_direct_child(node, "Sconst") {
            return sc;
        } else if let Some(cid) = find_direct_child(node, "ColId") {
            return cid;
        }
    }
    if node.kind() == "opt_boolean_or_string" {
        if let Some(nr) = find_direct_child(node, "NonReservedWord_or_Sconst") {
            node = nr;
        } else if let Some(sc) = find_direct_child(node, "Sconst") {
            return sc;
        }
    }
    if node.kind() == "NonReservedWord_or_Sconst" {
        if let Some(sc) = find_direct_child(node, "Sconst") {
            return sc;
        }
        if let Some(nrw) = find_direct_child(node, "NonReservedWord") {
            return nrw;
        }
    }
    node
}

fn update_search_path_context(
    pctx: &mut PgCtx<'_, '_, '_>,
    is_default: bool,
    values: Vec<NameSegment>,
) {
    pctx.session.current_context.schema = None;
    if is_default || values.is_empty() {
        pctx.session.current_context.search_path.clear();
    } else {
        pctx.session.current_context.search_path = values;
    }
    pctx.session.current_context.certainty =
        recompute_context_certainty(pctx.session.current_context);
}

fn apply_pg_reset(pctx: &mut PgCtx<'_, '_, '_>, stmt: Node<'_>) {
    let mut is_search_path_reset = has_kw_kind(stmt, "kw_all");
    if !is_search_path_reset
        && let Some(rr) = find_direct_child(stmt, "reset_rest")
        && let Some(gr) = find_direct_child(rr, "generic_reset")
    {
        if has_kw_kind(gr, "kw_all") {
            is_search_path_reset = true;
        } else if let Some(var_node) = find_direct_child(gr, "var_name")
            && let NameSegment::Identifier(ref part) =
                segment_from_ast_node(var_node, pctx.chunk, pctx.chunk_base, pctx.build.lines)
        {
            is_search_path_reset =
                bytes_eq_icase(AsRef::<[u8]>::as_ref(part.text.as_str()), b"search_path");
        }
    }
    if is_search_path_reset {
        update_search_path_context(pctx, true, Vec::new());
    }
}

fn extract_pg_stmt_facts(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    match stmt.kind() {
        "CreateSchemaStmt" => extract_pg_create_schema(pctx, stmt, stmt_idx, stmt_span),
        "CreateStmt" | "CreateForeignTableStmt" => {
            extract_pg_create_table(pctx, stmt, stmt_idx, stmt_span)
        }
        "ViewStmt" => extract_pg_view(pctx, stmt, stmt_idx, stmt_span),
        "CreateMatViewStmt" | "CreateAsStmt" => {
            extract_pg_create_as_or_matview(pctx, stmt, stmt_idx, stmt_span)
        }
        "IndexStmt" => extract_pg_index(pctx, stmt, stmt_idx, stmt_span),
        "CreateSeqStmt" | "AlterSeqStmt" => extract_pg_sequence(pctx, stmt, stmt_idx, stmt_span),
        "CreateEnumStmt" | "CompositeTypeStmt" | "CreateDomainStmt" | "CreateRangeStmt" => {
            extract_pg_type(pctx, stmt, stmt_idx, stmt_span)
        }
        "AlterEnumStmt" => extract_pg_alter_enum(pctx, stmt, stmt_idx, stmt_span),
        "DefineStmt" => extract_pg_define(pctx, stmt, stmt_idx, stmt_span),
        "CreateFunctionStmt" => extract_pg_function_or_proc(pctx, stmt, stmt_idx, stmt_span),
        "CreateTrigStmt" => extract_pg_trigger(pctx, stmt, stmt_idx, stmt_span),
        "AlterTableStmt" => extract_pg_alter_table(pctx, stmt, stmt_idx, stmt_span),
        "AlterObjectSchemaStmt" => extract_pg_alter_object_schema(pctx, stmt, stmt_idx, stmt_span),
        "AlterCompositeTypeStmt" | "AlterDomainStmt" => {
            extract_pg_alter_type_or_domain(pctx, stmt, stmt_idx, stmt_span)
        }
        "ExecuteStmt" => extract_pg_execute_stmt(pctx, stmt, stmt_idx, stmt_span),
        "RenameStmt" => extract_pg_rename(pctx, stmt, stmt_idx, stmt_span),
        "DropStmt" => extract_pg_drop(pctx, stmt, stmt_idx, stmt_span),
        "RemoveFuncStmt" => extract_pg_drop_func(pctx, stmt, stmt_idx, stmt_span),
        "TruncateStmt" => extract_pg_truncate(pctx, stmt, stmt_idx, stmt_span),
        "CommentStmt" => extract_pg_comment(pctx, stmt, stmt_idx, stmt_span),
        "SelectStmt" => extract_pg_select_into(pctx, stmt, stmt_idx, stmt_span),
        other if is_pg_no_fact_stmt(other) => true,
        _ => false,
    }
}

fn collect_name_segments_recursive(pctx: &PgCtx<'_, '_, '_>, node: Node<'_>) -> Vec<NameSegment> {
    let mut parts = Vec::new();
    let mut stack = vec![node];
    let mut nodes = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if matches!(
                ch.kind(),
                "ColId" | "attr_name" | "type_function_name" | "col_label" | "identifier"
            ) {
                nodes.push(ch);
            } else {
                stack.push(ch);
            }
        }
    }
    if nodes.is_empty() {
        return vec![segment_from_ast_node(
            node,
            pctx.chunk,
            pctx.chunk_base,
            pctx.build.lines,
        )];
    }
    nodes.sort_by_key(|n| byte_bounds(*n).0);
    for n in nodes {
        parts.push(segment_from_ast_node(
            n,
            pctx.chunk,
            pctx.chunk_base,
            pctx.build.lines,
        ));
    }
    parts
}

fn empty_ident_part(span: SqlSpan) -> NameSegment {
    NameSegment::Identifier(NamePart {
        text: String::new(),
        quoted: false,
        span,
    })
}

fn sql_name_from_parts(parts: Vec<NameSegment>, span: SqlSpan) -> SqlName {
    let mut it = parts.into_iter().rev();
    let object = it.next().unwrap_or_else(|| empty_ident_part(span));
    let schema = it.next();
    let database = it.next();
    let server = it.next();
    SqlName {
        server,
        database,
        schema,
        package: None,
        object,
        column: None,
        db_link: None,
        span,
    }
}

fn pg_relation_target_node(rel: Node<'_>) -> Option<Node<'_>> {
    match rel.kind() {
        "relation_expr" => find_direct_child(rel, "qualified_name").or_else(|| {
            find_direct_child(rel, "extended_relation_expr")
                .and_then(|ext| find_direct_child(ext, "qualified_name"))
        }),
        "extended_relation_expr" => find_direct_child(rel, "qualified_name"),
        _ => Some(rel),
    }
}

fn parse_pg_object_name(pctx: &PgCtx<'_, '_, '_>, node: Node<'_>) -> SqlName {
    let span = span_in_chunk(pctx.build.lines, pctx.chunk_base, node);
    let parts = collect_name_segments_recursive(pctx, node);
    sql_name_from_parts(parts, span)
}

fn extract_pg_create_schema(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let Some(seg) = pg_create_schema_name(pctx, stmt) else {
        return false;
    };
    let span = seg.span();
    let name = SqlName {
        server: None,
        database: None,
        schema: None,
        package: None,
        object: seg,
        column: None,
        db_link: None,
        span,
    };
    let cert = Certainty::Certain.with_name(&name);
    pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Schema,
        DeclOp::Create,
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    ));

    let mut supported = true;
    if let Some(elt_list) = find_direct_child(stmt, "OptSchemaEltList") {
        for ch in collect_nested_list_nodes(elt_list, &["OptSchemaEltList"], &["schema_stmt"]) {
            let target = unwrap_pg_stmt(ch);
            if !extract_pg_stmt_facts(pctx, target, stmt_idx, stmt_span) {
                supported = false;
            }
        }
    }
    supported
}

fn extract_pg_create_table(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let is_temp = find_direct_child(stmt, "OptTemp")
        .is_some_and(|ot| has_kw_kind(ot, "kw_temp") || has_kw_kind(ot, "kw_temporary"));
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let Some(qname_node) = find_direct_child(stmt, "qualified_name") else {
        return false;
    };
    let name = parse_pg_object_name(pctx, qname_node);
    let kind = if is_temp {
        SqlDeclKind::TempTable
    } else {
        SqlDeclKind::Table
    };
    let elts = find_direct_child(stmt, "OptTableElementList")
        .or_else(|| find_direct_child(stmt, "OptTypedTableElementList"));
    let is_typed_of = !has_kw_kind(stmt, "kw_partition")
        && (has_kw_kind(stmt, "kw_of")
            || find_direct_child(stmt, "OptTypedTableElementList").is_some());
    let has_like = elts.is_some_and(has_pg_table_like);
    let cert = if has_like || is_typed_of {
        Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
    } else {
        Certainty::Certain.with_name(&name)
    };

    let mut of_type_name = None;
    if is_typed_of {
        let (_, q_end) = byte_bounds(qname_node);
        let mut cursor = stmt.walk();
        for ch in stmt.named_children(&mut cursor) {
            let (cs, _) = byte_bounds(ch);
            if cs > q_end && matches!(ch.kind(), "any_name" | "Typename" | "qualified_name") {
                of_type_name = Some(parse_pg_object_name(pctx, ch));
                break;
            }
        }
    }

    let mut relation = None;
    if has_kw_kind(stmt, "kw_partition") && has_kw_kind(stmt, "kw_of") {
        let mut cursor = stmt.walk();
        let qnames: Vec<Node<'_>> = stmt
            .named_children(&mut cursor)
            .filter(|n| n.kind() == "qualified_name")
            .collect();
        if let Some(&parent_q) = qnames.get(1) {
            let parent = parse_pg_object_name(pctx, parent_q);
            relation = Some(TableRelation::PartitionOf(Box::new(parent)));
        }
    } else if let Some(inh) = find_direct_child(stmt, "OptInherit") {
        let qnodes = collect_nested_list_nodes(inh, &["qualified_name_list"], &["qualified_name"]);
        let parents: Vec<SqlName> = qnodes
            .into_iter()
            .map(|ch| parse_pg_object_name(pctx, ch))
            .collect();
        if !parents.is_empty() {
            relation = Some(TableRelation::InheritsFrom(parents));
        }
    }

    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        kind,
        DeclOp::Create,
        Some(name.clone()),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, qname_node),
        stmt_span,
        cert,
    );
    decl.target_name = of_type_name;
    decl.table_relation = relation;
    let table_id = pctx.build.push_decl(decl);

    let mut supported = true;
    if let Some(elts) = elts {
        supported &= extract_pg_table_elements(pctx, elts, &name, table_id, stmt_idx, stmt_span);
    }
    let is_foreign_table = stmt.kind() == "CreateForeignTableStmt";
    let mut cursor = stmt.walk();
    for ch in stmt.named_children(&mut cursor) {
        let ck = ch.kind();
        if is_pg_no_fact_clause(ck)
            || (is_typed_of && ck == "Typename")
            || (is_foreign_table && matches!(ck, "ColId" | "name"))
        {
            continue;
        }
        supported = false;
    }
    supported
}

fn has_pg_table_like(elts: Node<'_>) -> bool {
    !collect_nested_list_nodes(
        elts,
        &[
            "OptTableElementList",
            "TableElementList",
            "TableElement",
            "OptTypedTableElementList",
            "TypedTableElementList",
            "TypedTableElement",
        ],
        &["TableLikeClause"],
    )
    .is_empty()
}

fn extract_pg_table_elements(
    pctx: &mut PgCtx<'_, '_, '_>,
    elts: Node<'_>,
    table_name: &SqlName,
    table_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![elts];
    let mut items = Vec::new();
    let mut supported = true;
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            let ck = ch.kind();
            match ck {
                "columnDef" | "TableConstraint" => items.push(ch),
                "TableLikeClause" => {
                    supported = false;
                }
                "OptTableElementList"
                | "TableElementList"
                | "TableElement"
                | "OptTypedTableElementList"
                | "TypedTableElementList"
                | "TypedTableElement" => stack.push(ch),
                _ if is_pg_no_fact_clause(ck) => {}
                _ => {
                    supported = false;
                }
            }
        }
    }
    items.sort_by_key(|n| byte_bounds(*n).0);
    for n in items {
        match n.kind() {
            "columnDef" => {
                extract_pg_column_def(
                    pctx,
                    n,
                    table_name,
                    ColumnEmitMode::Inline(table_id),
                    stmt_idx,
                    stmt_span,
                );
            }
            "TableConstraint"
                if !extract_pg_table_constraint(pctx, n, table_id, stmt_idx, stmt_span) =>
            {
                supported = false;
            }
            _ => {}
        }
    }
    supported
}

fn extract_pg_column_def(
    pctx: &mut PgCtx<'_, '_, '_>,
    col_node: Node<'_>,
    table_name: &SqlName,
    mode: ColumnEmitMode,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let is_full = match mode {
        ColumnEmitMode::Inline(_) => pctx.build.inline_columns_full(),
        ColumnEmitMode::Standalone(_) => pctx.build.declarations_full(),
    };
    if is_full {
        return;
    }
    let table_id = mode.table_id();
    let Some(name_node) = find_direct_child(col_node, "ColId") else {
        return;
    };
    let col_seg = segment_from_ast_node(name_node, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let col_ref = ColumnRef {
        name: col_seg.clone(),
        span: col_seg.span(),
    };
    let col_span = span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node);
    let data_type = find_direct_child(col_node, "Typename")
        .map(|t| normalize_ws_trim(raw_node_text(pctx.chunk, t)));
    let (nullable, has_default) = inspect_pg_col_quals(col_node);

    if let ColumnEmitMode::Inline(Some(tid)) = mode {
        let col_cert = Certainty::Certain
            .with_name(table_name)
            .with_segment(&col_seg);
        let inline_ok = pctx.build.push_inline_column(
            Some(tid),
            ColumnDecl {
                name: col_seg,
                decl_span: (col_span != col_ref.span).then_some(col_span),
                data_type,
                nullable,
                has_default,
                certainty: col_cert,
            },
        );
        if !inline_ok {
            return;
        }
    } else {
        let full = SqlName {
            server: table_name.server.clone(),
            database: table_name.database.clone(),
            schema: table_name.schema.clone(),
            package: None,
            object: table_name.object.clone(),
            column: Some(col_seg),
            db_link: None,
            span: col_ref.span,
        };
        let cert = Certainty::Certain.with_name(&full);
        let mut decl = make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            SqlDeclKind::Column,
            DeclOp::Create,
            Some(full),
            table_id,
            col_span,
            stmt_span,
            cert,
        );
        decl.data_type = data_type;
        decl.nullable = nullable;
        decl.has_default = has_default;
        pctx.build.push_decl(decl);
    }

    emit_pg_inline_col_constraints(pctx, col_node, table_id, &col_ref, stmt_idx, stmt_span);
}

fn normalize_ws_trim(raw: &str) -> String {
    let bytes = AsRef::<[u8]>::as_ref(raw);
    let (s, e) = trim_ascii_range(bytes, 0, bytes.len());
    slice_str(raw, s, e).to_owned()
}

fn inspect_pg_col_quals(col_node: Node<'_>) -> (Option<bool>, bool) {
    let mut nullable = None;
    let mut has_default = false;
    let mut stack = vec![col_node];
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if ch.kind() == "ColConstraintElem" {
                if has_kw_kind(ch, "kw_null") {
                    if has_kw_kind(ch, "kw_not") {
                        nullable = Some(false);
                    } else {
                        nullable = Some(true);
                    }
                }
                if has_kw_kind(ch, "kw_default") {
                    has_default = true;
                }
            } else {
                stack.push(ch);
            }
        }
    }
    (nullable, has_default)
}

fn emit_pg_inline_col_constraints(
    pctx: &mut PgCtx<'_, '_, '_>,
    col_node: Node<'_>,
    table_id: Option<u32>,
    col_ref: &ColumnRef,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let mut stack = vec![col_node];
    let mut constraints = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if ch.kind() == "ColConstraint" {
                constraints.push(ch);
            } else {
                stack.push(ch);
            }
        }
    }
    constraints.sort_by_key(|n| byte_bounds(*n).0);

    for cc in constraints {
        let cname = find_direct_child(cc, "name")
            .or_else(|| find_direct_child(cc, "ColId"))
            .map(|n| parse_pg_object_name(pctx, n));
        let Some(elem) = find_direct_child(cc, "ColConstraintElem") else {
            continue;
        };
        let cspan = span_in_chunk(pctx.build.lines, pctx.chunk_base, elem);
        if has_kw_kind(elem, "kw_references") {
            let target_name =
                find_direct_child(elem, "qualified_name").map(|q| parse_pg_object_name(pctx, q));
            let target_columns = find_direct_child(elem, "opt_column_list")
                .or_else(|| find_direct_child(elem, "opt_column_and_period_list"))
                .map(|cl| collect_pg_column_list(pctx, cl))
                .unwrap_or_default();
            let cert = target_name
                .as_ref()
                .map_or(Certainty::Certain, |tn| Certainty::Certain.with_name(tn));
            let mut fk = make_decl(
                stmt_idx,
                pctx.session.current_section,
                DeclPlacement {
                    scope_idx: 0,
                    if_exists_clause: false,
                    conditional: false,
                },
                SqlDeclKind::ForeignKey,
                DeclOp::Create,
                cname,
                table_id,
                cspan,
                stmt_span,
                cert,
            );
            fk.own_columns = vec![col_ref.clone()];
            fk.target_name = target_name;
            fk.target_columns = target_columns;
            pctx.build.push_decl(fk);
            continue;
        }
        let kind = if has_kw_kind(elem, "kw_primary") {
            Some(SqlDeclKind::PrimaryKey)
        } else if has_kw_kind(elem, "kw_unique") {
            Some(SqlDeclKind::UniqueKey)
        } else if has_kw_kind(elem, "kw_check") {
            Some(SqlDeclKind::CheckConstraint)
        } else {
            None
        };
        if let Some(k) = kind {
            let cert = cname
                .as_ref()
                .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
            let mut d = make_decl(
                stmt_idx,
                pctx.session.current_section,
                DeclPlacement {
                    scope_idx: 0,
                    if_exists_clause: false,
                    conditional: false,
                },
                k,
                DeclOp::Create,
                cname,
                table_id,
                cspan,
                stmt_span,
                cert,
            );
            d.own_columns = vec![col_ref.clone()];
            pctx.build.push_decl(d);
        }
    }
}

fn collect_pg_column_list(pctx: &PgCtx<'_, '_, '_>, cl: Node<'_>) -> Vec<ColumnRef> {
    let nodes = collect_nested_list_nodes(
        cl,
        &[
            "columnList",
            "opt_column_list",
            "opt_column_and_period_list",
        ],
        &["columnElem", "ColId"],
    );
    let mut cols = Vec::with_capacity(nodes.len());
    for n in nodes {
        let target = if n.kind() == "columnElem" {
            let Some(cid) = find_direct_child(n, "ColId") else {
                continue;
            };
            cid
        } else {
            n
        };
        let seg = segment_from_ast_node(target, pctx.chunk, pctx.chunk_base, pctx.build.lines);
        cols.push(ColumnRef {
            span: seg.span(),
            name: seg,
        });
    }
    cols
}

fn extract_pg_table_constraint(
    pctx: &mut PgCtx<'_, '_, '_>,
    node: Node<'_>,
    table_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let cname = find_direct_child(node, "name")
        .or_else(|| find_direct_child(node, "ColId"))
        .map(|n| parse_pg_object_name(pctx, n));
    let Some(elem) = find_direct_child(node, "ConstraintElem") else {
        return false;
    };
    let cspan = span_in_chunk(pctx.build.lines, pctx.chunk_base, node);

    if has_kw_kind(elem, "kw_foreign") {
        let own_columns = find_direct_child(elem, "columnList")
            .map(|l| collect_pg_column_list(pctx, l))
            .unwrap_or_default();
        let target_columns = find_direct_child(elem, "opt_column_and_period_list")
            .or_else(|| find_direct_child(elem, "opt_column_list"))
            .map(|l| collect_pg_column_list(pctx, l))
            .unwrap_or_default();
        let target_name =
            find_direct_child(elem, "qualified_name").map(|q| parse_pg_object_name(pctx, q));
        let cert = target_name
            .as_ref()
            .map_or(Certainty::Certain, |tn| Certainty::Certain.with_name(tn));
        let mut fk = make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            SqlDeclKind::ForeignKey,
            DeclOp::Create,
            cname,
            table_id,
            cspan,
            stmt_span,
            cert,
        );
        fk.own_columns = own_columns;
        fk.target_name = target_name;
        fk.target_columns = target_columns;
        pctx.build.push_decl(fk);
        return true;
    }

    let kind = if has_kw_kind(elem, "kw_primary") {
        Some(SqlDeclKind::PrimaryKey)
    } else if has_kw_kind(elem, "kw_unique") {
        Some(SqlDeclKind::UniqueKey)
    } else if has_kw_kind(elem, "kw_check") {
        Some(SqlDeclKind::CheckConstraint)
    } else if has_kw_kind(elem, "kw_exclude") {
        Some(SqlDeclKind::Constraint)
    } else {
        None
    };

    if let Some(k) = kind {
        let own_columns = find_direct_child(elem, "columnList")
            .map(|l| collect_pg_column_list(pctx, l))
            .unwrap_or_default();
        let cert = cname
            .as_ref()
            .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
        // `PRIMARY KEY USING INDEX ix` and `EXCLUDE (...)` name no column list here:
        // a key with no columns is not a fact that is proven.
        let cert = if own_columns.is_empty() && k != SqlDeclKind::CheckConstraint {
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct)
        } else {
            cert
        };
        let mut d = make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            k,
            DeclOp::Create,
            cname,
            table_id,
            cspan,
            stmt_span,
            cert,
        );
        d.own_columns = own_columns;
        pctx.build.push_decl(d);
        return true;
    }
    false
}

fn node_is_nonempty(node: Node<'_>) -> bool {
    let (s, e) = byte_bounds(node);
    e > s
}

fn extract_pg_view(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let op = if has_kw_kind(stmt, "kw_replace")
        || find_direct_child(stmt, "opt_or_replace").is_some_and(node_is_nonempty)
    {
        DeclOp::CreateOrReplace
    } else {
        DeclOp::Create
    };
    let Some(qname_node) = find_direct_child(stmt, "qualified_name") else {
        return false;
    };
    let name = parse_pg_object_name(pctx, qname_node);
    let cert = Certainty::Certain.with_name(&name);
    let own_columns = find_direct_child(stmt, "opt_column_list")
        .or_else(|| find_direct_child(stmt, "columnList"))
        .map(|cl| collect_pg_column_list(pctx, cl))
        .unwrap_or_default();
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        SqlDeclKind::View,
        op,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, qname_node),
        stmt_span,
        cert,
    );
    decl.own_columns = own_columns;
    pctx.build.push_decl(decl);
    true
}

fn emit_pg_list_columns(
    pctx: &mut PgCtx<'_, '_, '_>,
    col_list_node: Node<'_>,
    table_name: &SqlName,
    table_id: Option<u32>,
) {
    let col_refs = collect_pg_column_list(pctx, col_list_node);
    for cr in col_refs {
        let col_cert = Certainty::Certain
            .with_name(table_name)
            .with_segment(&cr.name);
        if !pctx.build.push_inline_column(
            table_id,
            ColumnDecl {
                decl_span: (cr.span != cr.name.span()).then_some(cr.span),
                name: cr.name,
                data_type: None,
                nullable: None,
                has_default: false,
                certainty: col_cert,
            },
        ) {
            break;
        }
    }
}

fn extract_pg_create_as_or_matview(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let is_matview = stmt.kind() == "CreateMatViewStmt" || has_kw_kind(stmt, "kw_materialized");
    let is_temp = !is_matview
        && find_direct_child(stmt, "OptTemp")
            .is_some_and(|ot| has_kw_kind(ot, "kw_temp") || has_kw_kind(ot, "kw_temporary"));
    let kind = if is_matview {
        SqlDeclKind::MaterializedView
    } else if is_temp {
        SqlDeclKind::TempTable
    } else {
        SqlDeclKind::Table
    };
    let Some(target) = find_direct_child(stmt, "create_mv_target")
        .or_else(|| find_direct_child(stmt, "create_as_target"))
    else {
        return false;
    };
    let Some(name_node) = find_direct_child(target, "qualified_name") else {
        return false;
    };
    let name = parse_pg_object_name(pctx, name_node);
    let cert = Certainty::Certain.with_name(&name);
    let decl_id = pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        kind,
        DeclOp::Create,
        Some(name.clone()),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node),
        stmt_span,
        cert,
    ));
    if let Some(cl_node) = find_direct_child(target, "opt_column_list")
        .or_else(|| find_direct_child(target, "columnList"))
    {
        emit_pg_list_columns(pctx, cl_node, &name, decl_id);
    }
    true
}

fn extract_pg_execute_stmt(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if find_direct_child(stmt, "create_as_target").is_some() {
        return extract_pg_create_as_or_matview(pctx, stmt, stmt_idx, stmt_span);
    }
    false
}

fn extract_pg_select_into(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![stmt];
    let mut simple_selects = Vec::new();
    while let Some(cur) = stack.pop() {
        if cur.kind() == "simple_select" {
            simple_selects.push(cur);
        }
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if matches!(
                ch.kind(),
                "SelectStmt"
                    | "select_no_parens"
                    | "select_with_parens"
                    | "select_clause"
                    | "simple_select"
            ) {
                stack.push(ch);
            }
        }
    }
    simple_selects.sort_by_key(|n| byte_bounds(*n).0);
    let mut supported = true;
    for ss in simple_selects {
        let Some(into) = find_direct_child(ss, "into_clause") else {
            continue;
        };
        let Some(ottn) = find_direct_child(into, "OptTempTableName") else {
            supported = false;
            continue;
        };
        let is_temp = has_kw_kind(ottn, "kw_temp") || has_kw_kind(ottn, "kw_temporary");
        let Some(qname_node) = find_direct_child(ottn, "qualified_name") else {
            supported = false;
            continue;
        };
        let name = parse_pg_object_name(pctx, qname_node);
        let cert = Certainty::Certain.with_name(&name);
        let kind = if is_temp {
            SqlDeclKind::TempTable
        } else {
            SqlDeclKind::Table
        };
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            kind,
            DeclOp::Create,
            Some(name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, qname_node),
            stmt_span,
            cert,
        ));
    }
    supported
}

fn extract_pg_index(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let idx_name_node = find_direct_child(stmt, "opt_single_name")
        .or_else(|| find_direct_child(stmt, "name"))
        .or_else(|| find_direct_child(stmt, "ColId"));
    let idx_name = idx_name_node.map(|n| parse_pg_object_name(pctx, n));
    let rel_node = find_direct_child(stmt, "relation_expr");
    let table_name = rel_node
        .and_then(pg_relation_target_node)
        .map(|q| parse_pg_object_name(pctx, q));

    let mut own_columns = Vec::new();
    let mut has_expr_elem = false;
    if let Some(params) = find_direct_child(stmt, "index_params") {
        for ch in collect_nested_list_nodes(params, &["index_params"], &["index_elem"]) {
            if let Some(col_id) = find_direct_child(ch, "ColId") {
                let seg =
                    segment_from_ast_node(col_id, pctx.chunk, pctx.chunk_base, pctx.build.lines);
                own_columns.push(ColumnRef {
                    span: seg.span(),
                    name: seg,
                });
            } else {
                has_expr_elem = true;
            }
        }
    }

    let mut cert = idx_name
        .as_ref()
        .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
    if has_expr_elem && matches!(cert, Certainty::Certain) {
        cert = Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct);
    }
    let decl_span = idx_name_node.or(rel_node).map_or(stmt_span, |n| {
        span_in_chunk(pctx.build.lines, pctx.chunk_base, n)
    });
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Index,
        DeclOp::Create,
        idx_name,
        None,
        decl_span,
        stmt_span,
        cert,
    );
    decl.target_name = table_name;
    decl.own_columns = own_columns;
    pctx.build.push_decl(decl);
    true
}

fn extract_pg_sequence(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let op = if stmt.kind() == "AlterSeqStmt" {
        DeclOp::Alter
    } else {
        DeclOp::Create
    };
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let Some(qname) = find_direct_child(stmt, "qualified_name") else {
        return false;
    };
    let name = parse_pg_object_name(pctx, qname);
    let cert = Certainty::Certain.with_name(&name);
    pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Sequence,
        op,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, qname),
        stmt_span,
        cert,
    ));
    true
}

fn extract_pg_type(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) =
        find_direct_child(stmt, "any_name").or_else(|| find_direct_child(stmt, "qualified_name"))
    else {
        return false;
    };
    let name = parse_pg_object_name(pctx, name_node);
    let cert = Certainty::Certain.with_name(&name);
    let type_id = pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        SqlDeclKind::Type,
        DeclOp::Create,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node),
        stmt_span,
        cert,
    ));

    if stmt.kind() == "CompositeTypeStmt" {
        emit_pg_composite_attrs(pctx, stmt, type_id, cert);
    }
    true
}

fn extract_pg_alter_enum(
    _pctx: &mut PgCtx<'_, '_, '_>,
    _stmt: Node<'_>,
    _stmt_idx: u32,
    _stmt_span: SqlSpan,
) -> bool {
    false
}

fn pg_alter_domain_add_check(
    pctx: &mut PgCtx<'_, '_, '_>,
    node: Node<'_>,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if let Some(elem) = find_direct_child(node, "DomainConstraintElem") {
        if !has_kw_kind(elem, "kw_check") {
            return false;
        }
        let cname = find_direct_child(node, "name")
            .or_else(|| find_direct_child(node, "ColId"))
            .map(|n| parse_pg_object_name(pctx, n));
        let cert = cname
            .as_ref()
            .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
        let cspan = span_in_chunk(pctx.build.lines, pctx.chunk_base, node);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            SqlDeclKind::CheckConstraint,
            DeclOp::Create,
            cname,
            alter_id,
            cspan,
            stmt_span,
            cert,
        ));
        return true;
    }
    false
}

fn apply_pg_alter_composite_type(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    type_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> Option<bool> {
    let cmds_root = find_direct_child(stmt, "alter_type_cmds")
        .or_else(|| find_direct_child(stmt, "alter_table_cmds"))?;
    let cmds = collect_nested_list_nodes(
        cmds_root,
        &["alter_type_cmds", "alter_table_cmds"],
        &["alter_type_cmd", "alter_table_cmd"],
    );
    if cmds.is_empty() {
        return None;
    }
    let mut supported = true;
    for cmd in cmds {
        let op = if has_kw_kind(cmd, "kw_add") {
            Some(DeclOp::Create)
        } else if has_kw_kind(cmd, "kw_alter") {
            Some(DeclOp::Alter)
        } else if has_kw_kind(cmd, "kw_drop") {
            Some(DeclOp::Drop)
        } else {
            None
        };
        let elem = find_direct_child(cmd, "TableFuncElement")
            .or_else(|| find_direct_child(cmd, "table_func_column"));
        let col_node = elem.map_or_else(
            || find_direct_child(cmd, "ColId").or_else(|| find_direct_child(cmd, "attr_name")),
            |e| find_direct_child(e, "ColId").or_else(|| find_direct_child(e, "attr_name")),
        );
        let (Some(col_op), Some(cid)) = (op, col_node) else {
            supported = false;
            continue;
        };
        let seg = segment_from_ast_node(cid, pctx.chunk, pctx.chunk_base, pctx.build.lines);
        let full = SqlName {
            server: type_name.server.clone(),
            database: type_name.database.clone(),
            schema: type_name.schema.clone(),
            package: None,
            object: type_name.object.clone(),
            column: Some(seg.clone()),
            db_link: None,
            span: seg.span(),
        };
        let col_cert = Certainty::Certain.with_name(&full);
        let if_exists = col_op == DeclOp::Drop && has_kw_kind(cmd, "kw_exists");
        let mut d = make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: if_exists,
                conditional: false,
            },
            SqlDeclKind::Column,
            col_op,
            Some(full),
            alter_id,
            seg.span(),
            stmt_span,
            col_cert,
        );
        if matches!(col_op, DeclOp::Create | DeclOp::Alter) {
            d.data_type = elem
                .map_or_else(
                    || find_direct_child(cmd, "Typename"),
                    |e| find_direct_child(e, "Typename"),
                )
                .map(|t| normalize_ws_trim(raw_node_text(pctx.chunk, t)));
        }
        pctx.build.push_decl(d);
    }
    Some(supported)
}

fn apply_pg_alter_domain(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    type_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if has_kw_kind(stmt, "kw_add") {
        if let Some(tc) = find_direct_child(stmt, "TableConstraint") {
            return extract_pg_table_constraint(pctx, tc, alter_id, stmt_idx, stmt_span);
        }
        if let Some(dc) = find_direct_child(stmt, "DomainConstraint") {
            return pg_alter_domain_add_check(pctx, dc, alter_id, stmt_idx, stmt_span);
        }
        return false;
    }
    if has_kw_kind(stmt, "kw_drop")
        && has_kw_kind(stmt, "kw_constraint")
        && let Some(cnode) =
            find_direct_child(stmt, "name").or_else(|| find_direct_child(stmt, "ColId"))
    {
        let cseg = segment_from_ast_node(cnode, pctx.chunk, pctx.chunk_base, pctx.build.lines);
        let cname = SqlName {
            server: type_name.server.clone(),
            database: type_name.database.clone(),
            schema: type_name.schema.clone(),
            package: None,
            object: cseg.clone(),
            column: None,
            db_link: None,
            span: cseg.span(),
        };
        let constr_cert = Certainty::Certain.with_name(&cname);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: has_kw_kind(stmt, "kw_exists"),
                conditional: false,
            },
            SqlDeclKind::Constraint,
            DeclOp::Drop,
            Some(cname),
            alter_id,
            cseg.span(),
            stmt_span,
            constr_cert,
        ));
        return true;
    }
    false
}

fn extract_pg_alter_type_or_domain(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) =
        find_direct_child(stmt, "any_name").or_else(|| find_direct_child(stmt, "qualified_name"))
    else {
        return false;
    };
    let type_name = parse_pg_object_name(pctx, name_node);
    let cert = Certainty::Certain.with_name(&type_name);
    let cp = pctx.build.decl_checkpoint();
    let alter_id = pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        SqlDeclKind::Type,
        DeclOp::Alter,
        Some(type_name.clone()),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node),
        stmt_span,
        cert,
    ));
    let before_children = pctx.build.result.declarations.len();
    let supported = match stmt.kind() {
        "AlterCompositeTypeStmt" => {
            let Some(ok) = apply_pg_alter_composite_type(
                pctx, stmt, &type_name, alter_id, stmt_idx, stmt_span,
            ) else {
                pctx.build.rollback_decls(cp);
                return false;
            };
            ok
        }
        "AlterDomainStmt" => {
            apply_pg_alter_domain(pctx, stmt, &type_name, alter_id, stmt_idx, stmt_span)
        }
        _ => false,
    };

    if pctx.build.result.declarations.len() == before_children {
        pctx.build.rollback_decls(cp);
        return false;
    }
    supported
}

fn stmt_or_objtype_has_kw(stmt: Node<'_>, kw_kind: &str) -> bool {
    has_kw_kind(stmt, kw_kind)
        || find_direct_child(stmt, "object_type_any_name").is_some_and(|o| has_kw_kind(o, kw_kind))
        || find_direct_child(stmt, "object_type_name").is_some_and(|o| has_kw_kind(o, kw_kind))
}

fn pg_alter_schema_kind(stmt: Node<'_>) -> Option<SqlDeclKind> {
    if stmt_or_objtype_has_kw(stmt, "kw_routine") || stmt_or_objtype_has_kw(stmt, "kw_aggregate") {
        return None;
    }
    if stmt_or_objtype_has_kw(stmt, "kw_materialized") && stmt_or_objtype_has_kw(stmt, "kw_view") {
        Some(SqlDeclKind::MaterializedView)
    } else if stmt_or_objtype_has_kw(stmt, "kw_view") {
        Some(SqlDeclKind::View)
    } else if stmt_or_objtype_has_kw(stmt, "kw_table") {
        Some(SqlDeclKind::Table)
    } else if stmt_or_objtype_has_kw(stmt, "kw_sequence") {
        Some(SqlDeclKind::Sequence)
    } else if stmt_or_objtype_has_kw(stmt, "kw_index") {
        Some(SqlDeclKind::Index)
    } else if stmt_or_objtype_has_kw(stmt, "kw_type") || stmt_or_objtype_has_kw(stmt, "kw_domain") {
        Some(SqlDeclKind::Type)
    } else if stmt_or_objtype_has_kw(stmt, "kw_procedure") {
        Some(SqlDeclKind::Procedure)
    } else if stmt_or_objtype_has_kw(stmt, "kw_function") {
        Some(SqlDeclKind::Function)
    } else {
        None
    }
}

fn extract_pg_alter_object_schema(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let Some(kind) = pg_alter_schema_kind(stmt) else {
        return false;
    };
    let (name, span_node) = if matches!(kind, SqlDeclKind::Function | SqlDeclKind::Procedure) {
        let Some(fwa) = find_direct_child(stmt, "function_with_argtypes") else {
            return false;
        };
        let Some(n) = pg_comment_func_name(pctx, fwa) else {
            return false;
        };
        (n, fwa)
    } else {
        let target = find_direct_child(stmt, "relation_expr")
            .and_then(pg_relation_target_node)
            .or_else(|| find_direct_child(stmt, "qualified_name"))
            .or_else(|| find_direct_child(stmt, "any_name"));
        let Some(tn) = target else {
            return false;
        };
        (parse_pg_object_name(pctx, tn), tn)
    };
    let (_, obj_end) = byte_bounds(span_node);
    let mut new_schema_node = None;
    let mut cursor = stmt.walk();
    for ch in stmt.named_children(&mut cursor) {
        if byte_bounds(ch).0 >= obj_end && matches!(ch.kind(), "ColId" | "name") {
            new_schema_node = Some(ch);
        }
    }
    let Some(schema_node) = new_schema_node else {
        return false;
    };
    let new_schema_seg =
        segment_from_ast_node(schema_node, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let mut target_name = name.clone();
    target_name.schema = Some(new_schema_seg.clone());
    target_name.span = new_schema_seg.span();
    let cert = Certainty::Certain.with_name(&name).with_name(&target_name);
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        kind,
        DeclOp::Alter,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, span_node),
        stmt_span,
        cert,
    );
    decl.target_name = Some(target_name);
    pctx.build.push_decl(decl);
    true
}

fn emit_pg_composite_attrs(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    type_id: Option<u32>,
    cert: Certainty,
) {
    let Some(tfl) = find_direct_child(stmt, "OptTableFuncElementList")
        .or_else(|| find_direct_child(stmt, "TableFuncElementList"))
    else {
        return;
    };
    for ch in collect_nested_list_nodes(
        tfl,
        &["OptTableFuncElementList", "TableFuncElementList"],
        &["TableFuncElement"],
    ) {
        if let Some(cid) = find_direct_child(ch, "ColId") {
            let seg = segment_from_ast_node(cid, pctx.chunk, pctx.chunk_base, pctx.build.lines);
            let data_type = find_direct_child(ch, "Typename")
                .map(|t| normalize_ws_trim(raw_node_text(pctx.chunk, t)));
            let col_cert = cert.with_segment(&seg);
            if !pctx.build.push_inline_column(
                type_id,
                ColumnDecl {
                    name: seg,
                    decl_span: None,
                    data_type,
                    nullable: None,
                    has_default: false,
                    certainty: col_cert,
                },
            ) {
                break;
            }
        }
    }
}

fn extract_pg_define(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if has_kw_kind(stmt, "kw_type")
        && let Some(name_node) = find_direct_child(stmt, "any_name")
    {
        let name = parse_pg_object_name(pctx, name_node);
        let cert = Certainty::Certain.with_name(&name);
        let type_id = pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            SqlDeclKind::Type,
            DeclOp::Create,
            Some(name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node),
            stmt_span,
            cert,
        ));
        emit_pg_composite_attrs(pctx, stmt, type_id, cert);
        return true;
    }
    false
}

fn extract_func_return_type(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'_>) -> Option<String> {
    let ret = find_direct_child(stmt, "func_return")?;
    let mut cursor = ret.walk();
    let mut after_kw = None;
    for ch in ret.children(&mut cursor) {
        if ch.kind() == "kw_returns" {
            after_kw = Some(byte_bounds(ch).1);
            break;
        }
    }
    let (_, ret_end) = byte_bounds(ret);
    if let Some(start) = after_kw
        && start < ret_end
    {
        let trimmed = normalize_ws_trim(slice_str(pctx.chunk, start, ret_end));
        if !trimmed.is_empty() {
            return Some(trimmed);
        }
    }
    Some(normalize_ws_trim(raw_node_text(pctx.chunk, ret)))
}

fn extract_pg_function_or_proc(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let is_proc = has_kw_kind(stmt, "kw_procedure");
    let kind = if is_proc {
        SqlDeclKind::Procedure
    } else {
        SqlDeclKind::Function
    };
    let op = if has_kw_kind(stmt, "kw_replace")
        || find_direct_child(stmt, "opt_or_replace").is_some_and(node_is_nonempty)
    {
        DeclOp::CreateOrReplace
    } else {
        DeclOp::Create
    };
    let Some(fname) = find_direct_child(stmt, "func_name") else {
        return false;
    };
    let name = parse_pg_object_name(pctx, fname);
    let cert = Certainty::Certain.with_name(&name);
    let mut params = collect_pg_func_params(pctx, stmt);
    let supported = collect_pg_returns_table_params(pctx, stmt, &mut params);
    let return_type = extract_func_return_type(pctx, stmt);
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        kind,
        op,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, fname),
        stmt_span,
        cert,
    );
    decl.params = params;
    decl.return_type = return_type;
    pctx.build.push_decl(decl);
    supported
}

fn collect_pg_returns_table_params(
    pctx: &PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    params: &mut Vec<RoutineParam>,
) -> bool {
    let root = if let Some(list) = find_direct_child(stmt, "table_func_column_list") {
        list
    } else if let Some(ret) = find_direct_child(stmt, "func_return")
        && (has_kw_kind(ret, "kw_table")
            || find_direct_child(ret, "table_func_column_list").is_some())
    {
        ret
    } else if has_kw_kind(stmt, "kw_returns") && has_kw_kind(stmt, "kw_table") {
        stmt
    } else {
        return true;
    };
    let cols = collect_nested_list_nodes(
        root,
        &[
            "func_return",
            "table_func_column_list",
            "OptTableFuncElementList",
            "TableFuncElementList",
        ],
        &["table_func_column", "TableFuncElement"],
    );
    let mut added = 0usize;
    for col in cols {
        let name_node =
            find_direct_child(col, "param_name").or_else(|| find_direct_child(col, "ColId"));
        let Some(nn) = name_node else {
            continue;
        };
        let p_name = match segment_from_ast_node(nn, pctx.chunk, pctx.chunk_base, pctx.build.lines)
        {
            NameSegment::Identifier(part) => Some(part),
            _ => None,
        };
        let data_type = find_direct_child(col, "func_type")
            .or_else(|| find_direct_child(col, "Typename"))
            .map_or_else(String::new, |t| {
                normalize_ws_trim(raw_node_text(pctx.chunk, t))
            });
        params.push(RoutineParam {
            name: p_name,
            data_type,
            mode: ParamMode::Table,
            has_default: false,
            is_variadic: false,
            span: span_in_chunk(pctx.build.lines, pctx.chunk_base, col),
        });
        added += 1;
    }
    added > 0
}

fn collect_pg_func_params(pctx: &PgCtx<'_, '_, '_>, stmt: Node<'_>) -> Vec<RoutineParam> {
    let mut params = Vec::new();
    let Some(args) = find_direct_child(stmt, "func_args_with_defaults") else {
        return params;
    };
    let mut stack = vec![args];
    let mut arg_nodes = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if ch.kind() == "func_arg_with_default" || ch.kind() == "func_arg" {
                arg_nodes.push(ch);
            } else {
                stack.push(ch);
            }
        }
    }
    arg_nodes.sort_by_key(|n| byte_bounds(*n).0);

    for wrapper in arg_nodes {
        let arg = if wrapper.kind() == "func_arg_with_default" {
            let Some(fa) = find_direct_child(wrapper, "func_arg") else {
                continue;
            };
            fa
        } else {
            wrapper
        };
        let is_variadic = has_kw_kind(arg, "kw_variadic")
            || find_direct_child(arg, "arg_class").is_some_and(|ac| has_kw_kind(ac, "kw_variadic"));
        let mode = if has_kw_kind(arg, "kw_inout")
            || find_direct_child(arg, "arg_class").is_some_and(|ac| has_kw_kind(ac, "kw_inout"))
        {
            ParamMode::InOut
        } else if has_kw_kind(arg, "kw_out")
            || find_direct_child(arg, "arg_class").is_some_and(|ac| has_kw_kind(ac, "kw_out"))
        {
            ParamMode::Out
        } else {
            ParamMode::In
        };
        let p_name =
            find_direct_child(arg, "param_name").and_then(|n| {
                match segment_from_ast_node(n, pctx.chunk, pctx.chunk_base, pctx.build.lines) {
                    NameSegment::Identifier(part) => Some(part),
                    _ => None,
                }
            });
        let data_type = find_direct_child(arg, "func_type").map_or_else(String::new, |t| {
            normalize_ws_trim(raw_node_text(pctx.chunk, t))
        });
        let wrap_bytes = AsRef::<[u8]>::as_ref(raw_node_text(pctx.chunk, wrapper));
        let has_default = has_kw_kind(wrapper, "kw_default") || slice_has_byte(wrap_bytes, b'=');
        params.push(RoutineParam {
            name: p_name,
            data_type,
            mode,
            has_default,
            is_variadic,
            span: span_in_chunk(pctx.build.lines, pctx.chunk_base, wrapper),
        });
    }
    params
}

fn extract_pg_trigger(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let op = if has_kw_kind(stmt, "kw_replace")
        || find_direct_child(stmt, "opt_or_replace").is_some_and(node_is_nonempty)
    {
        DeclOp::CreateOrReplace
    } else {
        DeclOp::Create
    };
    let Some(name_node) =
        find_direct_child(stmt, "name").or_else(|| find_direct_child(stmt, "ColId"))
    else {
        return false;
    };
    let name = parse_pg_object_name(pctx, name_node);
    let Some(qname) = find_direct_child(stmt, "qualified_name") else {
        return false;
    };
    let table = parse_pg_object_name(pctx, qname);
    let timing = find_direct_child(stmt, "TriggerActionTime").map_or(TriggerTiming::After, |t| {
        if has_kw_kind(t, "kw_before") {
            TriggerTiming::Before
        } else if has_kw_kind(t, "kw_instead") {
            TriggerTiming::InsteadOf
        } else {
            TriggerTiming::After
        }
    });
    let mut events = Vec::new();
    if let Some(ev_root) = find_direct_child(stmt, "TriggerEvents") {
        collect_pg_trigger_events_preorder(ev_root, &mut events);
    }
    let executes = find_direct_child(stmt, "func_name").map(|f| parse_pg_object_name(pctx, f));
    let executes_args = executes.as_ref().map(|_| {
        // The list is left-recursive (`Args ',' Arg`): a node holds the earlier
        // arguments as one child, so its own child count is 2 from three arguments on.
        let positional_count = find_direct_child(stmt, "TriggerFuncArgs").map_or(0, |a| {
            let items = collect_nested_list_nodes(a, &["TriggerFuncArgs"], &["TriggerFuncArg"]);
            let count = if items.is_empty() {
                a.named_child_count()
            } else {
                items.len()
            };
            u32::try_from(count).unwrap_or(u32::MAX)
        });
        CallArgs {
            positional_count,
            named: Vec::new(),
        }
    });
    let cert = Certainty::Certain.with_name(&name);
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        SqlDeclKind::Trigger,
        op,
        Some(name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, name_node),
        stmt_span,
        cert,
    );
    decl.target_name = Some(table.clone());
    decl.trigger_action = Some(Box::new(TriggerAction {
        target_table: table,
        timing,
        events,
        executes,
        executes_args,
    }));
    pctx.build.push_decl(decl);
    true
}

fn extract_pg_alter_index(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let idx_node = find_direct_child(stmt, "relation_expr")
        .and_then(pg_relation_target_node)
        .or_else(|| find_direct_child(stmt, "qualified_name"))
        .or_else(|| find_direct_child(stmt, "any_name"));
    let Some(idx_node) = idx_node else {
        return false;
    };
    let Some(pc) = find_direct_child(stmt, "index_partition_cmd")
        .or_else(|| find_direct_child(stmt, "partition_cmd"))
    else {
        return false;
    };
    if !(has_kw_kind(pc, "kw_attach") && has_kw_kind(pc, "kw_partition")) {
        return false;
    }
    let Some(child_q) =
        find_direct_child(pc, "qualified_name").or_else(|| find_direct_child(pc, "any_name"))
    else {
        return false;
    };
    let parent_idx = parse_pg_object_name(pctx, idx_node);
    let child_idx = parse_pg_object_name(pctx, child_q);
    let cert = Certainty::Certain
        .with_name(&child_idx)
        .with_name(&parent_idx);
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Index,
        DeclOp::Alter,
        Some(child_idx),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, child_q),
        stmt_span,
        cert,
    );
    decl.table_relation = Some(TableRelation::PartitionOf(Box::new(parent_idx)));
    pctx.build.push_decl(decl);
    true
}

fn extract_pg_attach_partition(
    pctx: &mut PgCtx<'_, '_, '_>,
    pc: Node<'_>,
    table_name: SqlName,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if !(has_kw_kind(pc, "kw_attach") && has_kw_kind(pc, "kw_partition")) {
        return false;
    }
    let Some(child_q) = find_direct_child(pc, "qualified_name") else {
        return false;
    };
    let child_name = parse_pg_object_name(pctx, child_q);
    let child_cert = Certainty::Certain.with_name(&child_name);
    let mut decl = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Table,
        DeclOp::Alter,
        Some(child_name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, child_q),
        stmt_span,
        child_cert,
    );
    decl.table_relation = Some(TableRelation::PartitionOf(Box::new(table_name)));
    pctx.build.push_decl(decl);
    true
}

fn extract_pg_alter_table(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    if has_kw_kind(stmt, "kw_index") {
        return extract_pg_alter_index(pctx, stmt, if_exists, stmt_idx, stmt_span);
    }
    let Some(rel) = find_direct_child(stmt, "relation_expr") else {
        return false;
    };
    let Some(qname_node) = pg_relation_target_node(rel) else {
        return false;
    };
    let table_name = parse_pg_object_name(pctx, qname_node);
    if let Some(pc) = find_direct_child(stmt, "partition_cmd") {
        return extract_pg_attach_partition(pctx, pc, table_name, if_exists, stmt_idx, stmt_span);
    }
    let cert = Certainty::Certain.with_name(&table_name);
    let cp = pctx.build.decl_checkpoint();
    let alter_id = pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Table,
        DeclOp::Alter,
        Some(table_name.clone()),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, qname_node),
        stmt_span,
        cert,
    ));
    let before_children = pctx.build.result.declarations.len();

    let Some(cmds_root) = find_direct_child(stmt, "alter_table_cmds") else {
        pctx.build.rollback_decls(cp);
        return false;
    };
    let cmds = collect_nested_list_nodes(cmds_root, &["alter_table_cmds"], &["alter_table_cmd"]);

    let mut supported = !cmds.is_empty();
    let mut inherits_parents = Vec::new();
    for ch in cmds {
        if !apply_pg_alter_cmd(
            pctx,
            ch,
            &table_name,
            alter_id,
            stmt_idx,
            stmt_span,
            &mut inherits_parents,
        ) {
            supported = false;
        }
    }
    let has_inherits = !inherits_parents.is_empty();
    if has_inherits
        && let Some(aid) = alter_id
        && let Some(parent_decl) = pctx
            .build
            .result
            .declarations
            .iter_mut()
            .rev()
            .find(|d| d.id == aid)
    {
        for p in &inherits_parents {
            parent_decl.certainty = parent_decl.certainty.with_name(p);
        }
        parent_decl.table_relation = Some(TableRelation::InheritsFrom(inherits_parents));
    }
    let has_change = pctx.build.result.declarations.len() > before_children || has_inherits;
    if !has_change {
        pctx.build.rollback_decls(cp);
        return false;
    }
    supported
}

fn apply_pg_alter_column_cmd(
    pctx: &mut PgCtx<'_, '_, '_>,
    ch: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(col_node) = find_direct_child(ch, "ColId") else {
        return false;
    };
    let col_seg = segment_from_ast_node(col_node, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let full = SqlName {
        server: table_name.server.clone(),
        database: table_name.database.clone(),
        schema: table_name.schema.clone(),
        package: None,
        object: table_name.object.clone(),
        column: Some(col_seg.clone()),
        db_link: None,
        span: col_seg.span(),
    };
    let col_cert = Certainty::Certain.with_name(&full);
    let mut d = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        SqlDeclKind::Column,
        DeclOp::Alter,
        Some(full),
        alter_id,
        col_seg.span(),
        stmt_span,
        col_cert,
    );
    d.data_type =
        find_direct_child(ch, "Typename").map(|t| normalize_ws_trim(raw_node_text(pctx.chunk, t)));
    if has_kw_kind(ch, "kw_not") && has_kw_kind(ch, "kw_null") {
        if has_kw_kind(ch, "kw_set") {
            d.nullable = Some(false);
        } else if has_kw_kind(ch, "kw_drop") {
            d.nullable = Some(true);
        }
    }
    if find_direct_child(ch, "alter_column_default").is_some_and(|acd| has_kw_kind(acd, "kw_set")) {
        d.has_default = true;
    }
    pctx.build.push_decl(d);
    true
}

fn apply_pg_alter_drop_cmd(
    pctx: &mut PgCtx<'_, '_, '_>,
    ch: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(ch, "kw_exists");
    if has_kw_kind(ch, "kw_constraint") {
        let Some(cname_node) =
            find_direct_child(ch, "name").or_else(|| find_direct_child(ch, "ColId"))
        else {
            return false;
        };
        let cseg = segment_from_ast_node(cname_node, pctx.chunk, pctx.chunk_base, pctx.build.lines);
        let cname = SqlName {
            server: table_name.server.clone(),
            database: table_name.database.clone(),
            schema: table_name.schema.clone(),
            package: None,
            object: cseg.clone(),
            column: None,
            db_link: None,
            span: cseg.span(),
        };
        let ccert = Certainty::Certain.with_name(&cname);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: if_exists,
                conditional: false,
            },
            SqlDeclKind::Constraint,
            DeclOp::Drop,
            Some(cname),
            alter_id,
            cseg.span(),
            stmt_span,
            ccert,
        ));
        return true;
    }
    let Some(col_node) = find_direct_child(ch, "ColId") else {
        return false;
    };
    let col_seg = segment_from_ast_node(col_node, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let full = SqlName {
        server: table_name.server.clone(),
        database: table_name.database.clone(),
        schema: table_name.schema.clone(),
        package: None,
        object: table_name.object.clone(),
        column: Some(col_seg.clone()),
        db_link: None,
        span: col_seg.span(),
    };
    let col_cert = Certainty::Certain.with_name(&full);
    pctx.build.push_decl(make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Column,
        DeclOp::Drop,
        Some(full),
        alter_id,
        col_seg.span(),
        stmt_span,
        col_cert,
    ));
    true
}

fn apply_pg_alter_cmd(
    pctx: &mut PgCtx<'_, '_, '_>,
    ch: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
    inherits_parents: &mut Vec<SqlName>,
) -> bool {
    if has_kw_kind(ch, "kw_inherit") {
        let is_no_inherit = has_kw_kind(ch, "kw_no")
            || find_direct_child(ch, "opt_no").is_some_and(|n| has_kw_kind(n, "kw_no"))
            || find_direct_child(ch, "opt_no_inherit").is_some_and(|n| has_kw_kind(n, "kw_no"));
        if is_no_inherit {
            return false;
        }
        let target = find_direct_child(ch, "qualified_name")
            .or_else(|| find_direct_child(ch, "relation_expr").and_then(pg_relation_target_node));
        let Some(tn) = target else {
            return false;
        };
        inherits_parents.push(parse_pg_object_name(pctx, tn));
        return true;
    }
    if has_kw_kind(ch, "kw_alter") {
        return apply_pg_alter_column_cmd(pctx, ch, table_name, alter_id, stmt_idx, stmt_span);
    }
    if has_kw_kind(ch, "kw_add") {
        if let Some(col_def) = find_direct_child(ch, "columnDef") {
            let before = pctx.build.result.declarations.len();
            extract_pg_column_def(
                pctx,
                col_def,
                table_name,
                ColumnEmitMode::Standalone(alter_id),
                stmt_idx,
                stmt_span,
            );
            // `ADD COLUMN IF NOT EXISTS`: the clause is on the command, not the column.
            if has_kw_kind(ch, "kw_exists") {
                for d in pctx.build.result.declarations.iter_mut().skip(before) {
                    d.placement.if_exists_clause = true;
                }
            }
            return true;
        }
        if let Some(tc) = find_direct_child(ch, "TableConstraint") {
            return extract_pg_table_constraint(pctx, tc, alter_id, stmt_idx, stmt_span);
        }
        return false;
    }
    if has_kw_kind(ch, "kw_drop") {
        return apply_pg_alter_drop_cmd(pctx, ch, table_name, alter_id, stmt_idx, stmt_span);
    }
    false
}

fn emit_pg_rename_column(
    pctx: &mut PgCtx<'_, '_, '_>,
    rel: Node<'_>,
    old_col: Node<'_>,
    new_col: Node<'_>,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let tbl = parse_pg_object_name(pctx, rel);
    let old_seg = segment_from_ast_node(old_col, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let new_seg = segment_from_ast_node(new_col, pctx.chunk, pctx.chunk_base, pctx.build.lines);
    let old_full = SqlName {
        server: tbl.server.clone(),
        database: tbl.database.clone(),
        schema: tbl.schema.clone(),
        package: None,
        object: tbl.object.clone(),
        column: Some(old_seg),
        db_link: None,
        span: span_in_chunk(pctx.build.lines, pctx.chunk_base, old_col),
    };
    let new_full = SqlName {
        server: tbl.server,
        database: tbl.database,
        schema: tbl.schema,
        package: None,
        object: tbl.object,
        column: Some(new_seg),
        db_link: None,
        span: span_in_chunk(pctx.build.lines, pctx.chunk_base, new_col),
    };
    let cert = Certainty::Certain.with_name(&old_full);
    let mut d = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Column,
        DeclOp::Rename,
        Some(old_full),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, old_col),
        stmt_span,
        cert,
    );
    d.target_name = Some(new_full);
    pctx.build.push_decl(d);
    true
}

fn propagate_rename_qualifiers(old_name: &SqlName, new_name: &mut SqlName) {
    if new_name.schema.is_none() && new_name.database.is_none() && new_name.server.is_none() {
        new_name.server.clone_from(&old_name.server);
        new_name.database.clone_from(&old_name.database);
        new_name.schema.clone_from(&old_name.schema);
    }
}

fn pg_rename_is_unsupported(stmt: Node<'_>) -> bool {
    has_kw_kind(stmt, "kw_constraint")
        || has_kw_kind(stmt, "kw_attribute")
        || has_kw_kind(stmt, "kw_policy")
        || has_kw_kind(stmt, "kw_rule")
        || has_kw_kind(stmt, "kw_event")
        || has_kw_kind(stmt, "kw_value")
        || has_kw_kind(stmt, "kw_routine")
        || has_kw_kind(stmt, "kw_aggregate")
        || has_kw_kind(stmt, "kw_role")
        || has_kw_kind(stmt, "kw_user")
        || has_kw_kind(stmt, "kw_database")
        || has_kw_kind(stmt, "kw_tablespace")
        || has_kw_kind(stmt, "kw_server")
        || has_kw_kind(stmt, "kw_wrapper")
        || has_kw_kind(stmt, "kw_publication")
        || has_kw_kind(stmt, "kw_subscription")
        || has_kw_kind(stmt, "kw_statistics")
        || has_kw_kind(stmt, "kw_collation")
        || has_kw_kind(stmt, "kw_conversion")
        || has_kw_kind(stmt, "kw_language")
        || has_kw_kind(stmt, "kw_operator")
}

fn extract_pg_rename_func(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    names: &[Node<'_>],
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let kind = if has_kw_kind(stmt, "kw_procedure") {
        SqlDeclKind::Procedure
    } else {
        SqlDeclKind::Function
    };
    let (Some(fwa), [dst]) = (find_direct_child(stmt, "function_with_argtypes"), names) else {
        return false;
    };
    let Some(old_name) = pg_comment_func_name(pctx, fwa) else {
        return false;
    };
    let mut new_name = parse_pg_object_name(pctx, *dst);
    propagate_rename_qualifiers(&old_name, &mut new_name);
    let cert = Certainty::Certain.with_name(&old_name);
    let mut d = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        kind,
        DeclOp::Rename,
        Some(old_name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, fwa),
        stmt_span,
        cert,
    );
    d.target_name = Some(new_name);
    pctx.build.push_decl(d);
    true
}

fn pg_rename_object_kind(stmt: Node<'_>) -> Option<SqlDeclKind> {
    if has_kw_kind(stmt, "kw_materialized") && has_kw_kind(stmt, "kw_view") {
        Some(SqlDeclKind::MaterializedView)
    } else if has_kw_kind(stmt, "kw_view") {
        Some(SqlDeclKind::View)
    } else if has_kw_kind(stmt, "kw_index") {
        Some(SqlDeclKind::Index)
    } else if has_kw_kind(stmt, "kw_sequence") {
        Some(SqlDeclKind::Sequence)
    } else if has_kw_kind(stmt, "kw_type") || has_kw_kind(stmt, "kw_domain") {
        Some(SqlDeclKind::Type)
    } else if has_kw_kind(stmt, "kw_table") {
        Some(SqlDeclKind::Table)
    } else {
        None
    }
}

fn extract_pg_rename_trigger(
    pctx: &mut PgCtx<'_, '_, '_>,
    rel_node: Option<Node<'_>>,
    names: &[Node<'_>],
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let (Some(_rel), [old_trig, new_trig]) = (rel_node, names) else {
        return false;
    };
    let old_name = parse_pg_object_name(pctx, *old_trig);
    let new_name = parse_pg_object_name(pctx, *new_trig);
    // A trigger name is unique only on its table, and the fact keeps no table:
    // it cannot be linked with certainty.
    let cert = Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct);
    let mut d = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        SqlDeclKind::Trigger,
        DeclOp::Rename,
        Some(old_name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, *old_trig),
        stmt_span,
        cert,
    );
    d.target_name = Some(new_name);
    pctx.build.push_decl(d);
    true
}

fn extract_pg_rename(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if pg_rename_is_unsupported(stmt) {
        return false;
    }
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let mut names: Vec<Node<'_>> = Vec::new();
    let mut cursor = stmt.walk();
    for ch in stmt.named_children(&mut cursor) {
        if ch.kind() == "name" {
            names.push(ch);
        }
    }
    names.sort_by_key(|n| byte_bounds(*n).0);
    let raw_rel = find_direct_child(stmt, "relation_expr")
        .or_else(|| find_direct_child(stmt, "qualified_name"))
        .or_else(|| find_direct_child(stmt, "any_name"));
    let rel_node = raw_rel.and_then(pg_relation_target_node);

    if has_kw_kind(stmt, "kw_function") || has_kw_kind(stmt, "kw_procedure") {
        return extract_pg_rename_func(pctx, stmt, &names, if_exists, stmt_idx, stmt_span);
    }

    if has_kw_kind(stmt, "kw_trigger") {
        return extract_pg_rename_trigger(pctx, rel_node, &names, if_exists, stmt_idx, stmt_span);
    }

    if (has_kw_kind(stmt, "kw_table") || has_kw_kind(stmt, "kw_view"))
        && (find_direct_child(stmt, "opt_column").is_some_and(|o| has_kw_kind(o, "kw_column"))
            || names.len() >= 2)
    {
        let (Some(rel), [old_col, new_col]) = (rel_node, names.as_slice()) else {
            return false;
        };
        return emit_pg_rename_column(
            pctx, rel, *old_col, *new_col, if_exists, stmt_idx, stmt_span,
        );
    }

    let (kind, src_node, dst_node, inherit_qualifiers) = if has_kw_kind(stmt, "kw_schema") {
        if rel_node.is_some() {
            return false;
        }
        let [old_node, new_node] = names.as_slice() else {
            return false;
        };
        (SqlDeclKind::Schema, *old_node, *new_node, false)
    } else {
        let Some(kind) = pg_rename_object_kind(stmt) else {
            return false;
        };
        let (Some(src), [dst]) = (rel_node, names.as_slice()) else {
            return false;
        };
        (kind, src, *dst, true)
    };

    let old_name = parse_pg_object_name(pctx, src_node);
    let mut new_name = parse_pg_object_name(pctx, dst_node);
    if inherit_qualifiers {
        propagate_rename_qualifiers(&old_name, &mut new_name);
    }
    let cert = Certainty::Certain.with_name(&old_name);
    let mut d = make_decl(
        stmt_idx,
        pctx.session.current_section,
        DeclPlacement {
            scope_idx: 0,
            if_exists_clause: if_exists,
            conditional: false,
        },
        kind,
        DeclOp::Rename,
        Some(old_name),
        None,
        span_in_chunk(pctx.build.lines, pctx.chunk_base, src_node),
        stmt_span,
        cert,
    );
    d.target_name = Some(new_name);
    pctx.build.push_decl(d);
    true
}

fn emit_pg_drop_decls(
    pctx: &mut PgCtx<'_, '_, '_>,
    nodes: Vec<Node<'_>>,
    kind: SqlDeclKind,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    for ch in nodes {
        let name = parse_pg_object_name(pctx, ch);
        let cert = Certainty::Certain.with_name(&name);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: if_exists,
                conditional: false,
            },
            kind,
            DeclOp::Drop,
            Some(name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, ch),
            stmt_span,
            cert,
        ));
    }
}

fn extract_pg_drop_trigger(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    on_any: Node<'_>,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if has_kw_kind(on_any, "kw_trigger")
        && let (Some(trig_node), Some(table_node)) = (
            find_direct_child(stmt, "name"),
            find_direct_child(stmt, "any_name"),
        )
    {
        let trig_name = parse_pg_object_name(pctx, trig_node);
        let table_name = parse_pg_object_name(pctx, table_node);
        let cert = Certainty::Certain.with_name(&trig_name);
        let mut d = make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: if_exists,
                conditional: false,
            },
            SqlDeclKind::Trigger,
            DeclOp::Drop,
            Some(trig_name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, trig_node),
            stmt_span,
            cert,
        );
        d.target_name = Some(table_name);
        pctx.build.push_decl(d);
        return true;
    }
    false
}

fn pg_drop_any_name_kind(type_node: Node<'_>) -> Option<SqlDeclKind> {
    if has_kw_kind(type_node, "kw_materialized") {
        Some(SqlDeclKind::MaterializedView)
    } else if has_kw_kind(type_node, "kw_table") {
        Some(SqlDeclKind::Table)
    } else if has_kw_kind(type_node, "kw_view") {
        Some(SqlDeclKind::View)
    } else if has_kw_kind(type_node, "kw_index") {
        Some(SqlDeclKind::Index)
    } else if has_kw_kind(type_node, "kw_sequence") {
        Some(SqlDeclKind::Sequence)
    } else {
        None
    }
}

fn extract_pg_drop(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_kw_kind(stmt, "kw_exists");
    if let Some(on_any) = find_direct_child(stmt, "object_type_name_on_any_name") {
        return extract_pg_drop_trigger(pctx, stmt, on_any, if_exists, stmt_idx, stmt_span);
    }

    let drop_tn = find_direct_child(stmt, "drop_type_name");
    let obj_any = find_direct_child(stmt, "object_type_any_name");
    let is_type_or_domain = has_kw_kind(stmt, "kw_type")
        || has_kw_kind(stmt, "kw_domain")
        || drop_tn.is_some_and(|d| has_kw_kind(d, "kw_type") || has_kw_kind(d, "kw_domain"))
        || obj_any.is_some_and(|d| has_kw_kind(d, "kw_type") || has_kw_kind(d, "kw_domain"));
    if is_type_or_domain {
        let nodes = if let Some(list) = find_direct_child(stmt, "type_name_list") {
            collect_nested_list_nodes(list, &["type_name_list"], &["Typename"])
        } else if let Some(list) = find_direct_child(stmt, "any_name_list") {
            collect_nested_list_nodes(list, &["any_name_list"], &["any_name"])
        } else {
            return false;
        };
        if nodes.is_empty() {
            return false;
        }
        emit_pg_drop_decls(
            pctx,
            nodes,
            SqlDeclKind::Type,
            if_exists,
            stmt_idx,
            stmt_span,
        );
        return true;
    }

    if drop_tn.is_some_and(|d| has_kw_kind(d, "kw_schema")) || has_kw_kind(stmt, "kw_schema") {
        let Some(list) = find_direct_child(stmt, "name_list") else {
            return false;
        };
        let nodes = collect_nested_list_nodes(list, &["name_list"], &["name"]);
        if nodes.is_empty() {
            return false;
        }
        emit_pg_drop_decls(
            pctx,
            nodes,
            SqlDeclKind::Schema,
            if_exists,
            stmt_idx,
            stmt_span,
        );
        return true;
    }

    let kind = if has_kw_kind(stmt, "kw_index") {
        SqlDeclKind::Index
    } else if let Some(type_node) = obj_any
        && let Some(k) = pg_drop_any_name_kind(type_node)
    {
        k
    } else {
        return false;
    };

    let Some(list) = find_direct_child(stmt, "any_name_list") else {
        return false;
    };
    let nodes = collect_nested_list_nodes(list, &["any_name_list"], &["any_name"]);
    if nodes.is_empty() {
        return false;
    }
    emit_pg_drop_decls(pctx, nodes, kind, if_exists, stmt_idx, stmt_span);
    true
}

fn extract_pg_drop_func(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    if has_kw_kind(stmt, "kw_routine") || has_kw_kind(stmt, "kw_aggregate") {
        return false;
    }
    let if_exists = has_kw_kind(stmt, "kw_exists");
    let kind = if has_kw_kind(stmt, "kw_procedure") {
        SqlDeclKind::Procedure
    } else {
        SqlDeclKind::Function
    };
    let mut stack = vec![stmt];
    let mut funcs = Vec::new();
    let mut targets = 0usize;
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if ch.kind() == "func_name" {
                funcs.push(ch);
            } else {
                if ch.kind() == "function_with_argtypes" {
                    targets += 1;
                }
                stack.push(ch);
            }
        }
    }
    // `DROP FUNCTION a(int), b`: a target written without a parenthesis has no
    // `func_name`; the statement is not read rather than read without it.
    if funcs.is_empty() || targets > funcs.len() {
        return false;
    }
    funcs.sort_by_key(|n| byte_bounds(*n).0);
    for f in funcs {
        let name = parse_pg_object_name(pctx, f);
        let cert = Certainty::Certain.with_name(&name);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: if_exists,
                conditional: false,
            },
            kind,
            DeclOp::Drop,
            Some(name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, f),
            stmt_span,
            cert,
        ));
    }
    true
}

fn extract_pg_truncate(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(list) = find_direct_child(stmt, "relation_expr_list") else {
        return false;
    };
    for ch in collect_nested_list_nodes(list, &["relation_expr_list"], &["relation_expr"]) {
        let Some(target) = pg_relation_target_node(ch) else {
            continue;
        };
        let name = parse_pg_object_name(pctx, target);
        let cert = Certainty::Certain.with_name(&name);
        pctx.build.push_decl(make_decl(
            stmt_idx,
            pctx.session.current_section,
            DeclPlacement {
                scope_idx: 0,
                if_exists_clause: false,
                conditional: false,
            },
            SqlDeclKind::Table,
            DeclOp::Truncate,
            Some(name),
            None,
            span_in_chunk(pctx.build.lines, pctx.chunk_base, target),
            stmt_span,
            cert,
        ));
    }
    true
}

fn pg_comment_func_name(pctx: &PgCtx<'_, '_, '_>, fwa: Node<'_>) -> Option<SqlName> {
    if let Some(fn_node) = find_direct_child(fwa, "func_name") {
        return Some(parse_pg_object_name(pctx, fn_node));
    }
    let mut name_nodes = Vec::new();
    let mut cur = fwa.walk();
    for ch in fwa.named_children(&mut cur) {
        if matches!(
            ch.kind(),
            "ColId" | "type_function_name" | "col_label" | "indirection" | "attrs"
        ) {
            name_nodes.push(ch);
        }
    }
    if name_nodes.is_empty() {
        return None;
    }
    let mut parts = Vec::new();
    for n in &name_nodes {
        parts.extend(collect_name_segments_recursive(pctx, *n));
    }
    if parts.is_empty() {
        return None;
    }
    let first_s = usize::try_from(parts[0].span().start_byte).unwrap_or(0);
    let last_e = parts.last().map_or(first_s, |s| {
        first_s.max(usize::try_from(s.span().end_byte).unwrap_or(0))
    });
    Some(sql_name_from_parts(
        parts,
        pctx.build.lines.span(first_s, last_e),
    ))
}

fn pg_comment_target(
    pctx: &PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
) -> Option<(DescriptionTarget, Certainty)> {
    if has_kw_kind(stmt, "kw_constraint")
        || find_direct_child(stmt, "object_type_name_on_any_name").is_some()
    {
        return None;
    }
    let obj_any = find_direct_child(stmt, "object_type_any_name");
    if has_kw_kind(stmt, "kw_column") || obj_any.is_some_and(|o| has_kw_kind(o, "kw_column")) {
        let any_node = find_direct_child(stmt, "any_name")?;
        let mut parts = collect_name_segments_recursive(pctx, any_node);
        if parts.len() < 2 {
            return None;
        }
        let col_seg = parts.pop()?;
        let first_s = usize::try_from(parts[0].span().start_byte).unwrap_or(0);
        let last_e = parts.last().map_or(first_s, |seg| {
            first_s.max(usize::try_from(seg.span().end_byte).unwrap_or(0))
        });
        let tbl = sql_name_from_parts(parts, pctx.build.lines.span(first_s, last_e));
        let cert = Certainty::Certain.with_name(&tbl);
        return Some((
            DescriptionTarget::Column {
                table: tbl,
                column: col_seg,
            },
            cert,
        ));
    }
    if let Some(o) = obj_any {
        let supported = has_kw_kind(o, "kw_table")
            || has_kw_kind(o, "kw_view")
            || has_kw_kind(o, "kw_materialized")
            || has_kw_kind(o, "kw_index")
            || has_kw_kind(o, "kw_sequence");
        if !supported {
            return None;
        }
        let any_node = find_direct_child(stmt, "any_name")?;
        let obj = parse_pg_object_name(pctx, any_node);
        let cert = Certainty::Certain.with_name(&obj);
        return Some((DescriptionTarget::Object(obj), cert));
    }
    if has_kw_kind(stmt, "kw_function") || has_kw_kind(stmt, "kw_procedure") {
        let fwa = find_direct_child(stmt, "function_with_argtypes")?;
        let obj = pg_comment_func_name(pctx, fwa)?;
        let cert = Certainty::Certain.with_name(&obj);
        return Some((DescriptionTarget::Object(obj), cert));
    }
    if has_kw_kind(stmt, "kw_type") || has_kw_kind(stmt, "kw_domain") {
        let tn = find_direct_child(stmt, "Typename")?;
        let obj = parse_pg_object_name(pctx, tn);
        let cert = Certainty::Certain.with_name(&obj);
        return Some((DescriptionTarget::Object(obj), cert));
    }
    if find_direct_child(stmt, "object_type_name").is_some_and(|o| {
        has_kw_kind(o, "kw_schema")
            || find_direct_child(o, "drop_type_name").is_some_and(|d| has_kw_kind(d, "kw_schema"))
    }) {
        let sc = find_direct_child(stmt, "name")?;
        let obj = parse_pg_object_name(pctx, sc);
        let cert = Certainty::Certain.with_name(&obj);
        return Some((DescriptionTarget::Object(obj), cert));
    }
    None
}

fn extract_pg_comment(
    pctx: &mut PgCtx<'_, '_, '_>,
    stmt: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some((target, cert)) = pg_comment_target(pctx, stmt) else {
        return false;
    };
    let Some(ct_node) = find_direct_child(stmt, "comment_text") else {
        return false;
    };
    if has_kw_kind(ct_node, "kw_null") {
        return true;
    }
    let Some(str_node) = find_direct_child(ct_node, "Sconst") else {
        return false;
    };
    let raw_lit = raw_node_text(pctx.chunk, str_node);
    let Some((decoded, rel_s, rel_e)) = unescape_sql_string_literal(raw_lit) else {
        return false;
    };
    let (s, _) = byte_bounds(str_node);
    let text_span = span_range_in_chunk(pctx.build.lines, pctx.chunk_base, s + rel_s, s + rel_e);

    pctx.build.push_desc(SqlDescription {
        statement_idx: stmt_idx,
        migration_section: pctx.session.current_section,
        target,
        text: decoded,
        span: text_span,
        statement_span: stmt_span,
        certainty: cert,
    });
    true
}

fn collect_pg_trigger_events_preorder(root: Node<'_>, events: &mut Vec<TriggerEvent>) {
    let mut stack = vec![root];
    while let Some(node) = stack.pop() {
        match node.kind() {
            "kw_insert" => push_pg_trigger_event(events, TriggerEvent::Insert),
            "kw_update" => push_pg_trigger_event(events, TriggerEvent::Update),
            "kw_delete" => push_pg_trigger_event(events, TriggerEvent::Delete),
            "kw_truncate" => push_pg_trigger_event(events, TriggerEvent::Truncate),
            _ => {
                let mut cursor = node.walk();
                let children: Vec<Node<'_>> = node.children(&mut cursor).collect();
                for ch in children.into_iter().rev() {
                    stack.push(ch);
                }
            }
        }
    }
}

fn push_pg_trigger_event(events: &mut Vec<TriggerEvent>, ev: TriggerEvent) {
    for &existing in &*events {
        if existing == ev {
            return;
        }
    }
    events.push(ev);
}

fn find_direct_child<'a>(node: Node<'a>, kind: &str) -> Option<Node<'a>> {
    let mut cursor = node.walk();
    node.named_children(&mut cursor)
        .find(|ch| ch.kind() == kind)
}

fn has_kw_kind(node: Node<'_>, kw_kind: &str) -> bool {
    let mut cursor = node.walk();
    for ch in node.children(&mut cursor) {
        if ch.kind() == kw_kind {
            return true;
        }
    }
    false
}

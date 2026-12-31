//! T-SQL Level-2 AST extractor powered by `tree-sitter-tsql`.

use super::ast_support::{
    ColumnEmitMode, SqlBuildCtx, StmtCheckpoint, has_direct_child_kind, make_decl,
    node_end_without_trailing_semi, parse_name_segment, parse_tree_bounded,
    unescape_sql_string_literal, unescape_sql_string_literal_with_map,
};
use super::model::{
    Certainty, ColumnDecl, ColumnRef, DeclOp, DeclPlacement, DescriptionTarget, DynamicSqlForm,
    DynamicSqlSite, EnclosingScope, LimitHit, NamePart, NameSegment, ParamMode, Placeholder,
    PlaceholderStyle, RoutineKey, RoutineParam, SkipReason, SkippedStatement, SqlDeclKind,
    SqlDescription, SqlDialect, SqlName, SqlSpan, StatementContext, StatementMeta,
    StatementOutcome, TriggerAction, TriggerEvent, TriggerTiming, UncertaintyReason,
};
use super::splitter::{
    LineIndex, ParseSession, SkipLexResult, TsqlFlowSkip, TsqlTxState, bytes_eq_icase,
    check_bulk_insert_limit, collect_head_words, has_truncating_limit, is_ident_cont,
    is_ident_start, line_end, skip_block_comment, skip_quoted_ident, skip_single_quote,
    slice_bytes, slice_has_byte, slice_str, trim_ascii_range,
};
use crate::visit_support::{byte_bounds, raw_node_text};
use tree_sitter::{Node, Parser};

const MAX_DYNAMIC_SQL_DEPTH: u8 = 2;

/// T-SQL statement node kinds that intentionally carry no DDL/schema fact.
///
/// Any statement kind NOT handled by an extractor and NOT listed here fails closed
/// (`KnownUnsupported` or `Uncertain(UnsupportedConstruct)`) to enforce AST coverage.
pub(crate) const TSQL_NO_FACT_STMT_KINDS: &[(&str, &str)] = &[
    ("comment", "SQL block comment carries no schema fact"),
    ("line_comment", "SQL line comment carries no schema fact"),
    (
        "update_statement",
        "DML UPDATE writes data; DML usage extraction is omitted here",
    ),
    (
        "delete_statement",
        "DML DELETE removes rows; DML usage extraction is omitted here",
    ),
    (
        "merge_statement",
        "DML MERGE mutates rows; DML usage extraction is omitted here",
    ),
    ("begin_statement", "Transaction/block control statement"),
    ("commit_statement", "Transaction commit carries no DDL fact"),
    (
        "rollback_statement",
        "Transaction rollback carries no DDL fact",
    ),
    (
        "transaction_statement",
        "Transaction boundary carries no DDL fact",
    ),
    ("save_statement", "Savepoint command carries no DDL fact"),
    (
        "set_statement",
        "Session option SET carries no schema object declaration",
    ),
    (
        "grant_statement",
        "Permission GRANT does not declare schema structure",
    ),
    (
        "revoke_statement",
        "Permission REVOKE does not declare schema structure",
    ),
    (
        "deny_statement",
        "Permission DENY does not declare schema structure",
    ),
    (
        "permission_statement",
        "Permission statement does not declare schema structure",
    ),
    ("print_statement", "Diagnostic PRINT carries no DDL fact"),
    (
        "return_statement",
        "Control-flow RETURN carries no DDL fact",
    ),
    (
        "raiserror_statement",
        "Diagnostic RAISERROR carries no DDL fact",
    ),
    ("throw_statement", "Error THROW carries no DDL fact"),
    (
        "dbcc_statement",
        "Administrative DBCC command carries no DDL fact",
    ),
    (
        "cursor_statement",
        "Procedural cursor declaration carries no persistent DDL fact",
    ),
    ("open_cursor", "Cursor OPEN carries no DDL fact"),
    ("close_cursor", "Cursor CLOSE carries no DDL fact"),
    ("deallocate_cursor", "Cursor DEALLOCATE carries no DDL fact"),
    ("fetch_statement", "Cursor FETCH carries no DDL fact"),
    ("goto_statement", "Control-flow GOTO carries no DDL fact"),
    ("label_statement", "Control-flow label carries no DDL fact"),
    (
        "simple_statement",
        "Control/no-op simple statement carries no DDL fact",
    ),
    ("break_statement", "Loop BREAK carries no DDL fact"),
    ("continue_statement", "Loop CONTINUE carries no DDL fact"),
    ("waitfor_statement", "Delay WAITFOR carries no DDL fact"),
    (
        "execute_as_statement",
        "Impersonation EXECUTE AS carries no DDL fact",
    ),
    (
        "revert_statement",
        "Impersonation REVERT carries no DDL fact",
    ),
    (
        "checkpoint_statement",
        "Checkpoint administrative command carries no DDL fact",
    ),
    (
        "shutdown_statement",
        "Server SHUTDOWN command carries no DDL fact",
    ),
    (
        "reconfigure_statement",
        "Server RECONFIGURE command carries no DDL fact",
    ),
    (
        "update_statistics",
        "Statistics maintenance carries no schema structure change",
    ),
    ("sqlcmd_command", "Client SQLCMD directive"),
    ("go_statement", "Client batch separator GO"),
    (
        "use_statement",
        "Database context switch handled at session level",
    ),
    (
        "external_name",
        "CLR EXTERNAL NAME routine binding carries no nested SQL DDL statements",
    ),
    (
        "isolation_level",
        "ATOMIC / session isolation level clause carries no DDL fact",
    ),
    (
        "language_term",
        "ATOMIC block language option carries no DDL fact",
    ),
];

/// Clause node kinds allowed inside T-SQL `CREATE TABLE` / `CREATE TYPE` / `ALTER TABLE`
/// without making the parent object uncertain.
pub(crate) const TSQL_NO_FACT_CLAUSE_KINDS: &[(&str, &str)] = &[
    ("comment", "Inline comment inside table/alter definition"),
    ("line_comment", "Line comment inside table/alter definition"),
    (
        "table_option",
        "Physical storage option (ON filegroup, TEXTIMAGE_ON, FILESTREAM_ON, WITH options)",
    ),
    (
        "period_definition",
        "System-versioned temporal PERIOD definition",
    ),
];

#[must_use]
pub(crate) fn is_tsql_no_fact_stmt(kind: &str) -> bool {
    for &(k, _) in TSQL_NO_FACT_STMT_KINDS {
        if k == kind {
            return true;
        }
    }
    false
}

#[must_use]
pub(crate) fn is_tsql_no_fact_clause(kind: &str) -> bool {
    for &(k, _) in TSQL_NO_FACT_CLAUSE_KINDS {
        if k == kind {
            return true;
        }
    }
    false
}

enum SpanMapper<'a> {
    Direct {
        base: usize,
    },
    Mapped {
        file_map: &'a [usize],
        orig_chunk: Option<(&'a str, usize)>,
    },
}

#[derive(Clone)]
enum StmtDeclCtxState {
    None,
    Single(StatementContext),
    Mixed,
}

const TSQL_FLAG_CONDITIONAL: u8 = 1 << 0;
const TSQL_FLAG_IN_GUARD_IF: u8 = 1 << 1;
const TSQL_FLAG_IN_CATCH: u8 = 1 << 2;
const TSQL_FLAG_IN_ERROR_GUARD: u8 = 1 << 3;
const TSQL_FLAG_BRANCH_CLOSED_TX: u8 = 1 << 4;

const MAX_TSQL_ERROR_VARS: usize = 64;

#[derive(Default, Clone, Copy)]
struct TsqlFlowFlags(u8);

impl TsqlFlowFlags {
    const fn has(self, bit: u8) -> bool {
        (self.0 & bit) != 0
    }

    const fn set(&mut self, bit: u8, val: bool) {
        if val {
            self.0 |= bit;
        } else {
            self.0 &= !bit;
        }
    }
}

struct TsqlCtx<'a, 'b, 'c> {
    build: &'a mut SqlBuildCtx<'b>,
    session: &'a mut ParseSession<'c>,
    chunk: &'a str,
    mapper: SpanMapper<'a>,
    flags: TsqlFlowFlags,
    after_jump: TsqlFlowSkip,
    batch_cond_start: Option<(usize, usize)>,
    error_vars: Vec<Vec<u8>>,
    scope_idx: u32,
    dyn_depth: u8,
    saw_use_count: u32,
    stmt_decl_ctx_state: StmtDeclCtxState,
}

impl TsqlCtx<'_, '_, '_> {
    const fn is_conditional(&self) -> bool {
        self.flags.has(TSQL_FLAG_CONDITIONAL)
    }

    const fn in_guard_if(&self) -> bool {
        self.flags.has(TSQL_FLAG_IN_GUARD_IF)
    }

    const fn in_catch(&self) -> bool {
        self.flags.has(TSQL_FLAG_IN_CATCH)
    }

    const fn in_error_guard(&self) -> bool {
        self.flags.has(TSQL_FLAG_IN_ERROR_GUARD)
    }

    fn effective_skip(&self) -> TsqlFlowSkip {
        self.after_jump.max(*self.session.tsql_noexec)
    }

    fn record_jump(&mut self) {
        if self.in_guard_if() || self.in_catch() {
            return;
        }
        if self.is_conditional() {
            self.after_jump = self.after_jump.max(TsqlFlowSkip::Conditional);
            if self.batch_cond_start.is_none() {
                self.batch_cond_start = Some((
                    self.build.result.declarations.len(),
                    self.build.result.descriptions.len(),
                ));
            }
        } else {
            self.after_jump = TsqlFlowSkip::Uncertain;
        }
    }
    fn map_abs(&self, byte_in_chunk: usize) -> usize {
        match &self.mapper {
            SpanMapper::Direct { base } => base.saturating_add(byte_in_chunk),
            SpanMapper::Mapped { file_map, .. } => {
                if let Some(&mapped) = file_map.get(byte_in_chunk) {
                    mapped
                } else if let Some(&last) = file_map.last() {
                    last
                } else {
                    byte_in_chunk
                }
            }
        }
    }

    fn span_for_range(&self, s: usize, e: usize) -> SqlSpan {
        let abs_s = self.map_abs(s);
        let abs_e = self.map_abs(e).max(abs_s);
        self.build.lines.span(abs_s, abs_e)
    }

    fn span_for_node(&self, node: Node<'_>) -> SqlSpan {
        let (s, e) = byte_bounds(node);
        self.span_for_range(s, e)
    }

    fn segment_from_node(&self, node: Node<'_>) -> NameSegment {
        let raw = raw_node_text(self.chunk, node);
        let (start, end) = byte_bounds(node);
        let span = self.span_for_range(start, end);
        let raw_bytes = AsRef::<[u8]>::as_ref(raw);
        if !raw_bytes.is_empty()
            && let Some((seg, consumed)) =
                parse_name_segment(raw, 0, raw_bytes.len(), &LineIndex::new(raw))
            && consumed == raw_bytes.len()
        {
            return match seg {
                NameSegment::Identifier(mut part) => {
                    part.span = span;
                    NameSegment::Identifier(part)
                }
                NameSegment::Placeholder(mut ph) => {
                    ph.span = span;
                    NameSegment::Placeholder(ph)
                }
                NameSegment::Mixed {
                    written,
                    mut placeholders,
                    ..
                } => {
                    for ph in &mut placeholders {
                        let ps = start + usize::try_from(ph.span.start_byte).unwrap_or(0);
                        let pe = start + usize::try_from(ph.span.end_byte).unwrap_or(0);
                        ph.span = self.span_for_range(ps, pe);
                    }
                    NameSegment::Mixed {
                        written,
                        placeholders,
                        span,
                    }
                }
            };
        }
        // An SSMS template parameter (`PK_<table_name, sysname, T>`) is a value the
        // reader does not have: the name is a placeholder, not a certain identifier.
        let is_template = slice_has_byte(raw_bytes, b'<') && slice_has_byte(raw_bytes, b'>');
        if is_template {
            return NameSegment::Placeholder(Placeholder {
                name: Some(raw.to_owned()),
                style: PlaceholderStyle::HostExpression,
                span,
            });
        }
        NameSegment::Identifier(NamePart {
            text: raw.to_owned(),
            quoted: false,
            span,
        })
    }

    fn original_node_text(&self, node: Node<'_>) -> &str {
        if let SpanMapper::Mapped {
            orig_chunk: Some((orig, orig_base)),
            ..
        } = self.mapper
        {
            let (s, e) = byte_bounds(node);
            let abs_s = self.map_abs(s);
            let abs_e = self.map_abs(e);
            if abs_s >= orig_base && abs_e >= abs_s {
                let rs = abs_s - orig_base;
                let re = abs_e - orig_base;
                if re <= orig.len() && orig.is_char_boundary(rs) && orig.is_char_boundary(re) {
                    return slice_str(orig, rs, re);
                }
            }
        }
        raw_node_text(self.chunk, node)
    }

    fn build_child_map(&self, lit_node: Node<'_>, rel_map: &[usize]) -> Vec<usize> {
        let (s, _) = byte_bounds(lit_node);
        let mut out = Vec::with_capacity(rel_map.len());
        for &rel in rel_map {
            out.push(self.map_abs(s.saturating_add(rel)));
        }
        out
    }
}

/// Parses a T-SQL batch chunk (between `GO` separators or migration block markers).
pub(crate) fn parse_tsql_batch(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    session: &mut ParseSession<'_>,
) {
    parse_tsql_batch_inner(ctx, chunk, chunk_base, session, false);
}

fn map_limit_hit(reason: SkipReason) -> Option<LimitHit> {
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

fn try_split_tsql_batch_on_semis(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    session: &mut ParseSession<'_>,
    already_split: bool,
) -> bool {
    if already_split {
        return false;
    }
    let segs = split_tsql_top_level_semis(chunk);
    if segs.len() <= 1 {
        return false;
    }
    // A jump (`RETURN`, `GOTO`, ...) in one segment holds for the segments after
    // it in the same batch; it ends with the batch.
    let before = *session.tsql_noexec;
    for (s, e) in segs {
        parse_tsql_batch_inner(ctx, slice_str(chunk, s, e), chunk_base + s, session, true);
    }
    *session.tsql_noexec = before;
    true
}

fn parse_tsql_batch_inner(
    ctx: &mut SqlBuildCtx<'_>,
    chunk: &str,
    chunk_base: usize,
    session: &mut ParseSession<'_>,
    already_split: bool,
) {
    if already_split && ctx.is_budget_exhausted() {
        let bytes = AsRef::<[u8]>::as_ref(chunk);
        let (ts, te) = trim_ascii_range(bytes, 0, bytes.len());
        if ts < te && !ctx.hit_max_statements() {
            ctx.drop_statement_due_to_budget();
        }
        return;
    }

    if ctx.is_timed_out() {
        ctx.result.record_limit_hit(LimitHit::MaxParseTimeMs);
        push_skipped_batch(ctx, chunk, chunk_base, session, SkipReason::ParseTimeout);
        return;
    }

    if chunk.len() > ctx.limits.max_statement_bytes {
        if try_split_tsql_batch_on_semis(ctx, chunk, chunk_base, session, already_split) {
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
            push_skipped_batch(
                ctx,
                chunk,
                chunk_base,
                session,
                SkipReason::BulkInsertDumpTruncated,
            );
            return;
        }
        ctx.result.record_limit_hit(LimitHit::MaxStatementBytes);
        push_skipped_batch(
            ctx,
            chunk,
            chunk_base,
            session,
            SkipReason::StatementTooLarge,
        );
        return;
    }

    let mut parser = Parser::new();
    if parser
        .set_language(&tree_sitter_tsql::LANGUAGE.into())
        .is_err()
    {
        return;
    }

    let tree = match parse_tree_bounded(&mut parser, chunk, ctx.limits.max_tree_depth, ctx.deadline)
    {
        Ok(t) => t,
        Err(reason) => {
            if reason == SkipReason::DepthLimitExceeded
                && try_split_tsql_batch_on_semis(ctx, chunk, chunk_base, session, already_split)
            {
                return;
            }
            if let Some(hit) = map_limit_hit(reason) {
                ctx.result.record_limit_hit(hit);
            }
            push_skipped_batch(ctx, chunk, chunk_base, session, reason);
            return;
        }
    };

    let root = tree.root_node();
    if root.has_error() {
        if try_split_tsql_batch_on_semis(ctx, chunk, chunk_base, session, already_split) {
            return;
        }
        if try_parse_tsql_compat_retry(ctx, &mut parser, chunk, chunk_base, session, already_split)
        {
            return;
        }
        push_skipped_batch(ctx, chunk, chunk_base, session, SkipReason::SyntaxError);
        return;
    }

    let mut tctx = TsqlCtx {
        build: ctx,
        session,
        chunk,
        mapper: SpanMapper::Direct { base: chunk_base },
        flags: TsqlFlowFlags::default(),
        after_jump: TsqlFlowSkip::None,
        batch_cond_start: None,
        error_vars: Vec::new(),
        scope_idx: 0,
        dyn_depth: 0,
        saw_use_count: 0,
        stmt_decl_ctx_state: StmtDeclCtxState::None,
    };
    walk_root_batches(&mut tctx, root);
    if already_split {
        let jump = tctx.after_jump;
        *tctx.session.tsql_noexec = (*tctx.session.tsql_noexec).max(jump);
    }
}

/// A batch that is not read can still hold a `USE` or a `SET NOEXEC`, which change
/// what every later statement means: the context is then unknown.
fn invalidate_context_on_skipped_use(stmt_bytes: &[u8], session: &mut ParseSession<'_>) {
    let mut cur = 0usize;
    let mut saw_use = false;
    let mut saw_noexec = false;
    while cur < stmt_bytes.len() {
        if let Some(next) = skip_tsql_quoted_or_comment(stmt_bytes, cur) {
            cur = next;
            continue;
        }
        if is_ident_start(stmt_bytes[cur]) {
            let start = cur;
            while cur < stmt_bytes.len() && is_ident_cont(stmt_bytes[cur]) {
                cur += 1;
            }
            let word = slice_bytes(stmt_bytes, start, cur);
            saw_use |= bytes_eq_icase(word, b"use");
            saw_noexec |= bytes_eq_icase(word, b"noexec");
            continue;
        }
        cur += 1;
    }
    if saw_use {
        session.current_context.database = None;
        session.current_context.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
    }
    if saw_noexec {
        *session.tsql_noexec = TsqlFlowSkip::Uncertain;
    }
}

fn push_skipped_batch(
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
        invalidate_context_on_skipped_use(slice_bytes(bytes, ts, te), session);
        return;
    }
    if ctx.is_budget_exhausted() {
        ctx.drop_statement_due_to_budget();
        invalidate_context_on_skipped_use(slice_bytes(bytes, ts, te), session);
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
    invalidate_context_on_skipped_use(slice_bytes(bytes, ts, te), session);
}

fn skip_tsql_quoted_or_comment(bytes: &[u8], p: usize) -> Option<usize> {
    let b = bytes[p];
    if b == b'\'' {
        return Some(match skip_single_quote(bytes, p, false) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
        });
    }
    if matches!(b, b'"' | b'[') {
        let close = if b == b'[' { b']' } else { b'"' };
        return Some(match skip_quoted_ident(bytes, p, close) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
        });
    }
    if b == b'-' && bytes.get(p + 1) == Some(&b'-') {
        return Some(line_end(bytes, p));
    }
    if b == b'/' && bytes.get(p + 1) == Some(&b'*') {
        return Some(match skip_block_comment(bytes, p, true) {
            SkipLexResult::Advanced(n) | SkipLexResult::Unterminated(n) => n,
        });
    }
    None
}

fn is_tsql_module_batch_header(bytes: &[u8]) -> bool {
    let words = collect_head_words(bytes, 0, bytes.len(), SqlDialect::TSql, 5);
    let mut i = 0;
    let Some(&(s0, e0)) = words.get(i) else {
        return false;
    };
    let w0 = slice_bytes(bytes, s0, e0);
    if bytes_eq_icase(w0, b"create") {
        i += 1;
        if let (Some(&(s1, e1)), Some(&(s2, e2))) = (words.get(i), words.get(i + 1))
            && bytes_eq_icase(slice_bytes(bytes, s1, e1), b"or")
            && bytes_eq_icase(slice_bytes(bytes, s2, e2), b"alter")
        {
            i += 2;
        }
    } else if bytes_eq_icase(w0, b"alter") {
        i += 1;
    } else {
        return false;
    }
    let Some(&(sk, ek)) = words.get(i) else {
        return false;
    };
    let wk = slice_bytes(bytes, sk, ek);
    bytes_eq_icase(wk, b"proc")
        || bytes_eq_icase(wk, b"procedure")
        || bytes_eq_icase(wk, b"trigger")
        || bytes_eq_icase(wk, b"function")
        || bytes_eq_icase(wk, b"view")
}

fn split_tsql_top_level_semis(chunk: &str) -> Vec<(usize, usize)> {
    let bytes = AsRef::<[u8]>::as_ref(chunk);
    if is_tsql_module_batch_header(bytes) {
        let (ts, te) = trim_ascii_range(bytes, 0, bytes.len());
        return if ts < te { vec![(ts, te)] } else { Vec::new() };
    }
    let mut out = Vec::new();
    let mut p = 0;
    let mut seg_start = 0;
    let mut block_depth = 0u32;
    let mut prev_word_was_begin = false;

    while p < bytes.len() {
        let b = bytes[p];
        if b.is_ascii_whitespace() {
            p += 1;
            continue;
        }
        if let Some(next) = skip_tsql_quoted_or_comment(bytes, p) {
            if !matches!(b, b'-' | b'/') {
                prev_word_was_begin = false;
            }
            p = next;
            continue;
        }
        if is_ident_start(b) {
            let ws = p;
            p += 1;
            while p < bytes.len() && is_ident_cont(bytes[p]) {
                p += 1;
            }
            let word = slice_bytes(bytes, ws, p);
            if bytes_eq_icase(word, b"begin") || bytes_eq_icase(word, b"case") {
                block_depth = block_depth.saturating_add(1);
                prev_word_was_begin = bytes_eq_icase(word, b"begin");
            } else if bytes_eq_icase(word, b"end")
                || (prev_word_was_begin
                    && (bytes_eq_icase(word, b"transaction")
                        || bytes_eq_icase(word, b"tran")
                        || bytes_eq_icase(word, b"distributed")))
            {
                block_depth = block_depth.saturating_sub(1);
                prev_word_was_begin = false;
            } else {
                prev_word_was_begin = false;
            }
            continue;
        }
        if b == b';' && block_depth == 0 {
            let (ts, te) = trim_ascii_range(bytes, seg_start, p);
            if ts < te {
                out.push((ts, p + 1));
            }
            seg_start = p + 1;
        }
        prev_word_was_begin = false;
        p += 1;
    }

    let (ts, te) = trim_ascii_range(bytes, seg_start, bytes.len());
    if ts < te {
        out.push((ts, te));
    }
    out
}

fn walk_root_batches(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) {
    let mut cursor = node.walk();
    for child in node.named_children(&mut cursor) {
        if child.kind() == "batch" {
            walk_batch_children(tctx, child);
        } else if !matches!(child.kind(), "go_statement" | "comment" | "line_comment") {
            handle_top_node(tctx, child);
        }
    }
    if has_truncating_limit(tctx.build)
        && let Some((d0, desc0)) = tctx.batch_cond_start.take()
    {
        tctx.build
            .mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
    }
}

enum CompatRepl {
    Static(&'static str),
    Owned(String),
}

impl CompatRepl {
    fn as_str(&self) -> &str {
        match self {
            Self::Static(s) => s,
            Self::Owned(s) => s.as_str(),
        }
    }
}

struct CompatEdit {
    start: usize,
    end: usize,
    repl: CompatRepl,
}

#[derive(Clone, Copy)]
struct CompatTok {
    start: usize,
    end: usize,
    kind: CompatTokKind,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum CompatTokKind {
    Word,
    Number,
    LParen,
    RParen,
    Comma,
    Eq,
    Semi,
    QuotedOrComment,
    Other,
}

fn tokenize_tsql_compat(bytes: &[u8]) -> Vec<CompatTok> {
    let mut out = Vec::new();
    let mut p = 0usize;
    while p < bytes.len() {
        let b = bytes[p];
        if b.is_ascii_whitespace() {
            p += 1;
            continue;
        }
        if let Some(next) = skip_tsql_quoted_or_comment(bytes, p) {
            out.push(CompatTok {
                start: p,
                end: next,
                kind: CompatTokKind::QuotedOrComment,
            });
            p = next;
            continue;
        }
        if is_ident_start(b) {
            let s = p;
            p += 1;
            while p < bytes.len() && is_ident_cont(bytes[p]) {
                p += 1;
            }
            out.push(CompatTok {
                start: s,
                end: p,
                kind: CompatTokKind::Word,
            });
            continue;
        }
        if b.is_ascii_digit() {
            let s = p;
            p += 1;
            while p < bytes.len() && (bytes[p].is_ascii_digit() || bytes[p] == b'.') {
                p += 1;
            }
            out.push(CompatTok {
                start: s,
                end: p,
                kind: CompatTokKind::Number,
            });
            continue;
        }
        let kind = match b {
            b'(' => CompatTokKind::LParen,
            b')' => CompatTokKind::RParen,
            b',' => CompatTokKind::Comma,
            b'=' => CompatTokKind::Eq,
            b';' => CompatTokKind::Semi,
            _ => CompatTokKind::Other,
        };
        out.push(CompatTok {
            start: p,
            end: p + 1,
            kind,
        });
        p += 1;
    }
    out
}

fn tok_is_word(bytes: &[u8], tok: CompatTok, lower_kw: &[u8]) -> bool {
    tok.kind == CompatTokKind::Word
        && bytes_eq_icase(slice_bytes(bytes, tok.start, tok.end), lower_kw)
}

fn is_legacy_index_opt(bytes: &[u8], tok: CompatTok) -> bool {
    const OPTS: &[&[u8]] = &[
        b"fillfactor",
        b"pad_index",
        b"drop_existing",
        b"sort_in_tempdb",
        b"statistics_norecompute",
        b"ignore_dup_key",
        b"allow_row_locks",
        b"allow_page_locks",
    ];
    if tok.kind != CompatTokKind::Word {
        return false;
    }
    let w = slice_bytes(bytes, tok.start, tok.end);
    OPTS.iter().any(|kw| bytes_eq_icase(w, kw))
}

/// The index of the `)` that closes each `(` token (`None` for any other token and
/// for a `(` that is never closed), computed once per statement. A search from each
/// `(` to the end was quadratic on `with(with(with(...`.
fn paren_match_table(toks: &[CompatTok]) -> Vec<Option<usize>> {
    let mut table = vec![None; toks.len()];
    let mut open: Vec<usize> = Vec::new();
    for (i, t) in toks.iter().enumerate() {
        if t.kind == CompatTokKind::LParen {
            open.push(i);
        } else if t.kind == CompatTokKind::RParen
            && let Some(l) = open.pop()
            && let Some(slot) = table.get_mut(l)
        {
            *slot = Some(i);
        }
    }
    table
}

fn match_balanced_parens_tok(parens: &[Option<usize>], lparen_idx: usize) -> Option<usize> {
    parens.get(lparen_idx).copied().flatten()
}

fn is_name_part_tok(bytes: &[u8], tok: CompatTok) -> bool {
    match tok.kind {
        CompatTokKind::Word => true,
        CompatTokKind::QuotedOrComment => {
            matches!(bytes.get(tok.start), Some(b'[' | b'"'))
        }
        _ => false,
    }
}

fn collect_quoted_ident_off_edits(
    _src: &str,
    bytes: &[u8],
    toks: &[CompatTok],
    quoted_ident_off: bool,
    edits: &mut Vec<CompatEdit>,
) {
    let mut qi_off = quoted_ident_off;
    let mut i = 0usize;
    while i < toks.len() {
        if i + 2 < toks.len()
            && tok_is_word(bytes, toks[i], b"set")
            && tok_is_word(bytes, toks[i + 1], b"quoted_identifier")
        {
            if tok_is_word(bytes, toks[i + 2], b"off") {
                qi_off = true;
                i += 3;
                continue;
            } else if tok_is_word(bytes, toks[i + 2], b"on") {
                qi_off = false;
                i += 3;
                continue;
            }
        }
        let tok = toks[i];
        if qi_off
            && tok.kind == CompatTokKind::QuotedOrComment
            && bytes.get(tok.start) == Some(&b'"')
            && tok.end > tok.start + 1
            && bytes.get(tok.end - 1) == Some(&b'"')
        {
            let inner_bytes = slice_bytes(bytes, tok.start + 1, tok.end - 1);
            let mut out = Vec::with_capacity(inner_bytes.len() + 4);
            out.push(b'\'');
            let mut k = 0usize;
            while let Some(&b) = inner_bytes.get(k) {
                if b == b'\'' {
                    out.extend_from_slice(b"''");
                } else if b == b'"' && inner_bytes.get(k + 1) == Some(&b'"') {
                    out.push(b'"');
                    k += 1;
                } else {
                    out.push(b);
                }
                k += 1;
            }
            out.push(b'\'');
            if let Ok(s) = String::from_utf8(out) {
                edits.push(CompatEdit {
                    start: tok.start,
                    end: tok.end,
                    repl: CompatRepl::Owned(s),
                });
            }
        }
        i += 1;
    }
}

fn collect_drop_index_with_edits(
    bytes: &[u8],
    toks: &[CompatTok],
    parens: &[Option<usize>],
    edits: &mut Vec<CompatEdit>,
) {
    let mut in_drop_index = false;
    let mut i = 0usize;
    while i < toks.len() {
        if tok_is_word(bytes, toks[i], b"drop")
            && toks
                .get(i + 1)
                .is_some_and(|&t| tok_is_word(bytes, t, b"index"))
        {
            in_drop_index = true;
            i += 2;
            continue;
        }
        if in_drop_index
            && (toks[i].kind == CompatTokKind::Semi
                || tok_is_word(bytes, toks[i], b"go")
                || (i + 1 < toks.len()
                    && (tok_is_word(bytes, toks[i], b"create")
                        || tok_is_word(bytes, toks[i], b"alter")
                        || tok_is_word(bytes, toks[i], b"select")
                        || tok_is_word(bytes, toks[i], b"insert")
                        || tok_is_word(bytes, toks[i], b"update")
                        || tok_is_word(bytes, toks[i], b"delete"))))
        {
            in_drop_index = false;
        }
        if in_drop_index
            && tok_is_word(bytes, toks[i], b"with")
            && let Some(rparen) = match_balanced_parens_tok(parens, i + 1)
        {
            edits.push(CompatEdit {
                start: toks[i].start,
                end: toks[rparen].end,
                repl: CompatRepl::Static(""),
            });
            i = rparen + 1;
            continue;
        }
        i += 1;
    }
}

fn collect_spatial_index_edits(
    bytes: &[u8],
    toks: &[CompatTok],
    parens: &[Option<usize>],
    edits: &mut Vec<CompatEdit>,
) {
    let mut in_spatial_index = false;
    let mut after_col_list = false;
    let mut paren_depth = 0usize;
    let mut i = 0usize;
    while i < toks.len() {
        if tok_is_word(bytes, toks[i], b"create") {
            let mut pos = i + 1;
            if toks
                .get(pos)
                .is_some_and(|&t| tok_is_word(bytes, t, b"unique"))
            {
                pos += 1;
            }
            if toks
                .get(pos)
                .is_some_and(|&t| tok_is_word(bytes, t, b"spatial"))
                && toks
                    .get(pos + 1)
                    .is_some_and(|&t| tok_is_word(bytes, t, b"index"))
            {
                edits.push(CompatEdit {
                    start: toks[pos].start,
                    end: toks[pos].end,
                    repl: CompatRepl::Static(""),
                });
                in_spatial_index = true;
                after_col_list = false;
                paren_depth = 0;
                i = pos + 2;
                continue;
            }
        }
        if in_spatial_index {
            if toks[i].kind == CompatTokKind::Semi || tok_is_word(bytes, toks[i], b"go") {
                in_spatial_index = false;
                after_col_list = false;
                i += 1;
                continue;
            }
            if toks[i].kind == CompatTokKind::LParen {
                if !after_col_list
                    && paren_depth == 0
                    && let Some(rp) = match_balanced_parens_tok(parens, i)
                {
                    after_col_list = true;
                    i = rp + 1;
                    continue;
                }
                paren_depth += 1;
            } else if toks[i].kind == CompatTokKind::RParen {
                paren_depth = paren_depth.saturating_sub(1);
            } else if after_col_list && paren_depth == 0 {
                if tok_is_word(bytes, toks[i], b"using")
                    && toks.get(i + 1).is_some_and(|t| is_name_part_tok(bytes, *t))
                {
                    edits.push(CompatEdit {
                        start: toks[i].start,
                        end: toks[i + 1].end,
                        repl: CompatRepl::Static(""),
                    });
                    i += 2;
                    continue;
                }
                if tok_is_word(bytes, toks[i], b"with")
                    && let Some(rp) = match_balanced_parens_tok(parens, i + 1)
                {
                    edits.push(CompatEdit {
                        start: toks[i].start,
                        end: toks[rp].end,
                        repl: CompatRepl::Static(""),
                    });
                    i = rp + 1;
                    continue;
                }
            }
        }
        i += 1;
    }
}

fn collect_select_into_on_fg_edits(bytes: &[u8], toks: &[CompatTok], edits: &mut Vec<CompatEdit>) {
    let mut i = 0usize;
    while i < toks.len() {
        if !tok_is_word(bytes, toks[i], b"into") {
            i += 1;
            continue;
        }
        let prev_is_dml = i > 0
            && (tok_is_word(bytes, toks[i - 1], b"insert")
                || tok_is_word(bytes, toks[i - 1], b"merge"));
        if prev_is_dml {
            i += 1;
            continue;
        }
        let mut cur = i + 1;
        if !toks.get(cur).is_some_and(|t| is_name_part_tok(bytes, *t)) {
            i += 1;
            continue;
        }
        cur += 1;
        let mut dots = 0usize;
        while dots < 3
            && toks.get(cur).is_some_and(|t| {
                t.kind == CompatTokKind::Other && slice_bytes(bytes, t.start, t.end) == b"."
            })
        {
            cur += 1;
            dots += 1;
            if toks.get(cur).is_some_and(|t| is_name_part_tok(bytes, *t)) {
                cur += 1;
            }
        }
        if toks.get(cur).is_some_and(|&t| tok_is_word(bytes, t, b"on"))
            && toks
                .get(cur + 1)
                .is_some_and(|t| is_name_part_tok(bytes, *t))
            && toks
                .get(cur + 2)
                .is_some_and(|&t| tok_is_word(bytes, t, b"from"))
        {
            edits.push(CompatEdit {
                start: toks[cur].start,
                end: toks[cur + 1].end,
                repl: CompatRepl::Static(""),
            });
            i = cur + 2;
            continue;
        }
        i += 1;
    }
}

fn collect_graph_connection_edits(
    bytes: &[u8],
    toks: &[CompatTok],
    parens: &[Option<usize>],
    edits: &mut Vec<CompatEdit>,
) {
    let mut i = 0usize;
    while i < toks.len() {
        if !tok_is_word(bytes, toks[i], b"connection") {
            i += 1;
            continue;
        }
        let Some(rparen) = match_balanced_parens_tok(parens, i + 1) else {
            i += 1;
            continue;
        };
        let mut start_tok = i;
        if i >= 2
            && tok_is_word(bytes, toks[i - 2], b"constraint")
            && is_name_part_tok(bytes, toks[i - 1])
        {
            start_tok = i - 2;
        }
        let mut end_tok = rparen;
        if toks
            .get(end_tok + 1)
            .is_some_and(|&t| tok_is_word(bytes, t, b"on"))
            && toks
                .get(end_tok + 2)
                .is_some_and(|&t| tok_is_word(bytes, t, b"delete"))
        {
            if toks
                .get(end_tok + 3)
                .is_some_and(|&t| tok_is_word(bytes, t, b"cascade"))
            {
                end_tok += 3;
            } else if toks
                .get(end_tok + 3)
                .is_some_and(|&t| tok_is_word(bytes, t, b"no"))
                && toks
                    .get(end_tok + 4)
                    .is_some_and(|&t| tok_is_word(bytes, t, b"action"))
            {
                end_tok += 4;
            }
        }
        let prev_idx = start_tok.checked_sub(1);
        let next_idx = (end_tok + 1 < toks.len()).then_some(end_tok + 1);
        if let Some(p) = prev_idx
            && toks[p].kind == CompatTokKind::Comma
        {
            edits.push(CompatEdit {
                start: toks[p].start,
                end: toks[end_tok].end,
                repl: CompatRepl::Static(""),
            });
        } else if let Some(n) = next_idx
            && toks[n].kind == CompatTokKind::Comma
        {
            edits.push(CompatEdit {
                start: toks[start_tok].start,
                end: toks[n].end,
                repl: CompatRepl::Static(""),
            });
        } else if let (Some(p), Some(n)) = (prev_idx, next_idx)
            && toks[p].kind == CompatTokKind::LParen
            && toks[n].kind == CompatTokKind::RParen
        {
            edits.push(CompatEdit {
                start: toks[p].start,
                end: toks[n].end,
                repl: CompatRepl::Static(""),
            });
        }
        i = end_tok + 1;
    }
}

fn collect_unparen_index_with_edits(bytes: &[u8], toks: &[CompatTok], edits: &mut Vec<CompatEdit>) {
    let mut in_create_index = false;
    let mut i = 0usize;
    while i < toks.len() {
        if tok_is_word(bytes, toks[i], b"create") {
            let mut pos = i + 1;
            while pos < toks.len() && toks[pos].kind == CompatTokKind::QuotedOrComment {
                pos += 1;
            }
            if pos < toks.len() && tok_is_word(bytes, toks[pos], b"unique") {
                pos += 1;
            }
            if pos < toks.len()
                && (tok_is_word(bytes, toks[pos], b"clustered")
                    || tok_is_word(bytes, toks[pos], b"nonclustered"))
            {
                pos += 1;
            }
            in_create_index = pos < toks.len() && tok_is_word(bytes, toks[pos], b"index");
        } else if toks[i].kind == CompatTokKind::Semi || tok_is_word(bytes, toks[i], b"go") {
            in_create_index = false;
        }
        if !in_create_index || !tok_is_word(bytes, toks[i], b"with") {
            i += 1;
            continue;
        }
        let Some(&first) = toks.get(i + 1) else {
            break;
        };
        if !is_legacy_index_opt(bytes, first) {
            i += 1;
            continue;
        }
        let mut cur = i + 1;
        let mut last_end = first.end;
        while let Some(&opt_tok) = toks.get(cur) {
            if opt_tok.kind != CompatTokKind::Word {
                break;
            }
            last_end = opt_tok.end;
            cur += 1;
            if toks.get(cur).is_some_and(|t| t.kind == CompatTokKind::Eq)
                && let Some(&val_tok) = toks.get(cur + 1)
                && matches!(val_tok.kind, CompatTokKind::Word | CompatTokKind::Number)
            {
                last_end = val_tok.end;
                cur += 2;
            }
            if toks
                .get(cur)
                .is_some_and(|t| t.kind == CompatTokKind::Comma)
            {
                cur += 1;
                continue;
            }
            break;
        }
        edits.push(CompatEdit {
            start: first.start,
            end: first.start,
            repl: CompatRepl::Static("("),
        });
        edits.push(CompatEdit {
            start: last_end,
            end: last_end,
            repl: CompatRepl::Static(")"),
        });
        in_create_index = false;
        i = cur;
    }
}

fn collect_compat_phrase_edits(bytes: &[u8], toks: &[CompatTok], edits: &mut Vec<CompatEdit>) {
    let mut saw_alter_table = false;
    let mut i = 0usize;
    while i < toks.len() {
        if i + 1 < toks.len()
            && tok_is_word(bytes, toks[i], b"alter")
            && tok_is_word(bytes, toks[i + 1], b"table")
        {
            saw_alter_table = true;
        } else if toks[i].kind == CompatTokKind::Semi
            || tok_is_word(bytes, toks[i], b"go")
            || (toks[i].kind == CompatTokKind::Word
                && i + 1 < toks.len()
                && (tok_is_word(bytes, toks[i], b"create")
                    || tok_is_word(bytes, toks[i], b"select")
                    || tok_is_word(bytes, toks[i], b"insert")
                    || tok_is_word(bytes, toks[i], b"update")
                    || tok_is_word(bytes, toks[i], b"delete")
                    || tok_is_word(bytes, toks[i], b"drop")))
        {
            saw_alter_table = false;
        }
        if let Some((advance, edit)) = match_compat_phrase(bytes, toks, i, saw_alter_table) {
            edits.push(edit);
            i += advance;
        } else {
            i += 1;
        }
    }
}

fn match_type_compat_phrase(
    bytes: &[u8],
    toks: &[CompatTok],
    i: usize,
) -> Option<(usize, CompatEdit)> {
    if i + 2 < toks.len()
        && tok_is_word(bytes, toks[i], b"national")
        && (tok_is_word(bytes, toks[i + 1], b"character")
            || tok_is_word(bytes, toks[i + 1], b"char"))
        && tok_is_word(bytes, toks[i + 2], b"varying")
    {
        return Some((
            3,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 2].end,
                repl: CompatRepl::Static("NVARCHAR"),
            },
        ));
    }
    if i + 1 < toks.len()
        && tok_is_word(bytes, toks[i], b"national")
        && (tok_is_word(bytes, toks[i + 1], b"character")
            || tok_is_word(bytes, toks[i + 1], b"char"))
    {
        return Some((
            2,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 1].end,
                repl: CompatRepl::Static("NCHAR"),
            },
        ));
    }
    if i + 1 < toks.len()
        && (tok_is_word(bytes, toks[i], b"character") || tok_is_word(bytes, toks[i], b"char"))
        && tok_is_word(bytes, toks[i + 1], b"varying")
    {
        return Some((
            2,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 1].end,
                repl: CompatRepl::Static("VARCHAR"),
            },
        ));
    }
    if i + 1 < toks.len()
        && tok_is_word(bytes, toks[i], b"binary")
        && tok_is_word(bytes, toks[i + 1], b"varying")
    {
        return Some((
            2,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 1].end,
                repl: CompatRepl::Static("VARBINARY"),
            },
        ));
    }
    if i + 1 < toks.len()
        && tok_is_word(bytes, toks[i], b"double")
        && tok_is_word(bytes, toks[i + 1], b"precision")
    {
        return Some((
            2,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 1].end,
                repl: CompatRepl::Static("FLOAT"),
            },
        ));
    }
    None
}

fn match_compat_phrase(
    bytes: &[u8],
    toks: &[CompatTok],
    i: usize,
    saw_alter_table: bool,
) -> Option<(usize, CompatEdit)> {
    if i + 2 < toks.len()
        && tok_is_word(bytes, toks[i], b"column_set")
        && tok_is_word(bytes, toks[i + 1], b"for")
        && tok_is_word(bytes, toks[i + 2], b"all_sparse_columns")
    {
        return Some((
            3,
            CompatEdit {
                start: toks[i].start,
                end: toks[i + 2].end,
                repl: CompatRepl::Static(""),
            },
        ));
    }
    if let Some(hit) = match_type_compat_phrase(bytes, toks, i) {
        return Some(hit);
    }
    if saw_alter_table
        && i + 1 < toks.len()
        && tok_is_word(bytes, toks[i], b"with")
        && tok_is_word(bytes, toks[i + 1], b"values")
    {
        let next = toks.get(i + 2).copied();
        let ends_clause = next.is_none_or(|t| {
            matches!(t.kind, CompatTokKind::Comma | CompatTokKind::Semi)
                || tok_is_word(bytes, t, b"go")
        });
        if ends_clause {
            return Some((
                2,
                CompatEdit {
                    start: toks[i].start,
                    end: toks[i + 1].end,
                    repl: CompatRepl::Static(""),
                },
            ));
        }
    }
    None
}

fn try_normalize_tsql_compat(
    stmt_src: &str,
    stmt_base: usize,
    quoted_ident_off: bool,
) -> Option<(String, Vec<usize>)> {
    let bytes = AsRef::<[u8]>::as_ref(stmt_src);
    let toks = tokenize_tsql_compat(bytes);
    if toks.is_empty() {
        return None;
    }
    let parens = paren_match_table(&toks);
    let mut edits: Vec<CompatEdit> = Vec::new();
    collect_quoted_ident_off_edits(stmt_src, bytes, &toks, quoted_ident_off, &mut edits);
    collect_unparen_index_with_edits(bytes, &toks, &mut edits);
    collect_drop_index_with_edits(bytes, &toks, &parens, &mut edits);
    collect_spatial_index_edits(bytes, &toks, &parens, &mut edits);
    collect_select_into_on_fg_edits(bytes, &toks, &mut edits);
    collect_graph_connection_edits(bytes, &toks, &parens, &mut edits);
    collect_compat_phrase_edits(bytes, &toks, &mut edits);
    if edits.is_empty() {
        return None;
    }
    edits.sort_by_key(|e| (e.start, e.end));
    let mut prev_end = 0usize;
    let mut out = String::with_capacity(stmt_src.len() + 8);
    let mut map = Vec::with_capacity(stmt_src.len() + 9);
    for ed in edits {
        if ed.start < prev_end {
            return None;
        }
        if ed.start > prev_end {
            out.push_str(slice_str(stmt_src, prev_end, ed.start));
            for off in prev_end..ed.start {
                map.push(stmt_base + off);
            }
        }
        let repl_str = ed.repl.as_str();
        if !repl_str.is_empty() {
            out.push_str(repl_str);
            let span_len = ed.end.saturating_sub(ed.start);
            for k in 0..repl_str.len() {
                let off = if span_len == 0 {
                    ed.start
                } else {
                    ed.start + k.min(span_len - 1)
                };
                map.push(stmt_base + off);
            }
        }
        prev_end = ed.end;
    }
    if prev_end < stmt_src.len() {
        out.push_str(slice_str(stmt_src, prev_end, stmt_src.len()));
        for off in prev_end..stmt_src.len() {
            map.push(stmt_base + off);
        }
    }
    map.push(stmt_base + stmt_src.len());
    Some((out, map))
}

fn try_parse_tsql_compat_retry(
    ctx: &mut SqlBuildCtx<'_>,
    parser: &mut Parser,
    chunk: &str,
    chunk_base: usize,
    session: &mut ParseSession<'_>,
    already_split: bool,
) -> bool {
    let Some((normalized, file_map)) =
        try_normalize_tsql_compat(chunk, chunk_base, *session.tsql_quoted_identifier_off)
    else {
        return false;
    };
    let Ok(retry_tree) =
        parse_tree_bounded(parser, &normalized, ctx.limits.max_tree_depth, ctx.deadline)
    else {
        return false;
    };
    let retry_root = retry_tree.root_node();
    if node_has_error_or_missing(retry_root) {
        return false;
    }
    let mut tctx = TsqlCtx {
        build: ctx,
        session,
        chunk: &normalized,
        mapper: SpanMapper::Mapped {
            file_map: &file_map,
            orig_chunk: Some((chunk, chunk_base)),
        },
        flags: TsqlFlowFlags::default(),
        after_jump: TsqlFlowSkip::None,
        batch_cond_start: None,
        error_vars: Vec::new(),
        scope_idx: 0,
        dyn_depth: 0,
        saw_use_count: 0,
        stmt_decl_ctx_state: StmtDeclCtxState::None,
    };
    walk_root_batches(&mut tctx, retry_root);
    if already_split {
        let jump = tctx.after_jump;
        *tctx.session.tsql_noexec = (*tctx.session.tsql_noexec).max(jump);
    }
    true
}

fn walk_batch_children(tctx: &mut TsqlCtx<'_, '_, '_>, batch: Node<'_>) {
    let mut cursor = batch.walk();
    for child in batch.named_children(&mut cursor) {
        match child.kind() {
            "go_statement" | "comment" | "line_comment" => {}
            "sql_clauses" => walk_sql_clauses(tctx, child),
            "execute_body_batch" => walk_execute_body_batch(tctx, child),
            _ => handle_top_node(tctx, child),
        }
    }
}

fn walk_execute_body_batch(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) {
    let mut cursor = node.walk();
    let mut handled = false;
    for child in node.named_children(&mut cursor) {
        if child.kind() == "execute_statement" {
            handle_top_node(tctx, child);
            handled = true;
        }
    }
    if !handled {
        handle_top_node(tctx, node);
    }
}

fn walk_sql_clauses(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) {
    let mut cursor = node.walk();
    let children: Vec<Node<'_>> = node.named_children(&mut cursor).collect();
    for ch in children {
        if matches!(ch.kind(), "comment" | "line_comment") {
            continue;
        }
        let unwrapped = unwrap_wrapper_node(ch);
        if unwrapped.kind() == "sql_clauses" {
            walk_sql_clauses(tctx, unwrapped);
        } else {
            handle_top_node(tctx, unwrapped);
        }
    }
}

fn unwrap_wrapper_node(mut node: Node<'_>) -> Node<'_> {
    loop {
        let kind = node.kind();
        if matches!(
            kind,
            "ddl_statement"
                | "dml_statement"
                | "dml_clause"
                | "another_statement"
                | "cfl_statement"
                | "security_statement"
        ) && node.named_child_count() == 1
            && let Some(inner) = node.named_child(0)
        {
            node = inner;
            continue;
        }
        return node;
    }
}

fn handle_top_node(tctx: &mut TsqlCtx<'_, '_, '_>, raw_node: Node<'_>) {
    let node = unwrap_wrapper_node(raw_node);
    if matches!(node.kind(), "comment" | "line_comment") {
        return;
    }
    if node.kind() == "sql_clauses" {
        walk_sql_clauses(tctx, node);
        return;
    }
    dispatch_top_statement(tctx, node);
}

fn node_span_no_semi(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> SqlSpan {
    let (s, _) = byte_bounds(node);
    let e = node_end_without_trailing_semi(node);
    tctx.span_for_range(s, e)
}

fn node_has_error_or_missing(node: Node<'_>) -> bool {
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

fn finalize_top_stmt_ctx(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    entry_ctx: &StatementContext,
    stmt_pos: usize,
    decls_before: usize,
    descs_before: usize,
) {
    let next_stmt_ctx = match &tctx.stmt_decl_ctx_state {
        StmtDeclCtxState::None => (tctx.session.current_context != entry_ctx)
            .then(|| tctx.session.current_context.clone()),
        StmtDeclCtxState::Single(ctx) => (ctx != entry_ctx).then(|| ctx.clone()),
        StmtDeclCtxState::Mixed => {
            for decl in tctx.build.result.declarations.iter_mut().skip(decls_before) {
                if matches!(decl.certainty, Certainty::Certain) {
                    decl.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
                }
                for col in &mut decl.columns {
                    if matches!(col.certainty, Certainty::Certain) {
                        col.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
                    }
                }
            }
            for desc in tctx.build.result.descriptions.iter_mut().skip(descs_before) {
                if matches!(desc.certainty, Certainty::Certain) {
                    desc.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
                }
            }
            Some(StatementContext {
                database: None,
                schema: None,
                search_path: Vec::new(),
                certainty: Certainty::Uncertain(UncertaintyReason::ContextUnknown),
            })
        }
    };
    if let Some(updated_ctx) = next_stmt_ctx {
        let updated_idx = tctx.build.intern_context(updated_ctx);
        if let Some(meta) = tctx.build.result.statements.get_mut(stmt_pos) {
            meta.context_idx = updated_idx;
        }
    }
}

fn finish_tsql_stmt(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    stmt_cp: StmtCheckpoint,
    entry_ctx: &StatementContext,
    decls_before: usize,
    descs_before: usize,
    supported: bool,
) {
    if let Some(limit) = tctx.build.stmt_limit_hit() {
        tctx.build.rollback_stmt(stmt_cp, limit);
        return;
    }
    let facts_added = tctx.build.result.declarations.len() > decls_before
        || tctx.build.result.descriptions.len() > descs_before;
    if facts_added && !supported {
        tctx.build.mark_range_uncertain_unsupported(decls_before);
    }
    if facts_added && tctx.session.tsql_tx.savepoints_overflowed {
        tctx.build.mark_range_uncertain(
            decls_before,
            descs_before,
            UncertaintyReason::TruncatedByLimit,
        );
    }
    let stmt_pos = tctx.build.result.statements.len().saturating_sub(1);
    finalize_top_stmt_ctx(tctx, entry_ctx, stmt_pos, decls_before, descs_before);
    let outcome = if facts_added {
        tctx.build.result.counts.read_with_facts =
            tctx.build.result.counts.read_with_facts.saturating_add(1);
        StatementOutcome::ReadWithFacts
    } else if !supported {
        tctx.build.result.counts.known_unsupported =
            tctx.build.result.counts.known_unsupported.saturating_add(1);
        StatementOutcome::KnownUnsupported
    } else {
        tctx.build.result.counts.read_no_graph_facts = tctx
            .build
            .result
            .counts
            .read_no_graph_facts
            .saturating_add(1);
        StatementOutcome::ReadNoGraphFacts
    };
    if let Some(meta) = tctx.build.result.statements.last_mut() {
        meta.outcome = outcome;
    }
}

fn dispatch_top_statement(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) {
    if tctx.build.hit_max_statements() {
        return;
    }
    if tctx.build.is_budget_exhausted() {
        tctx.build.drop_statement_due_to_budget();
        return;
    }
    let (raw_s, _) = byte_bounds(node);
    let raw_e = node_end_without_trailing_semi(node);
    let stmt_span = tctx.span_for_range(raw_s, raw_e);
    let stmt_bytes = slice_bytes(AsRef::<[u8]>::as_ref(tctx.chunk), raw_s, raw_e);

    if raw_e.saturating_sub(raw_s) > tctx.build.limits.max_statement_bytes {
        tctx.build
            .result
            .record_limit_hit(LimitHit::MaxStatementBytes);
        record_tsql_skipped(tctx, stmt_span, stmt_bytes, SkipReason::StatementTooLarge);
        return;
    }

    if node_has_error_or_missing(node) {
        record_tsql_skipped(tctx, stmt_span, stmt_bytes, SkipReason::SyntaxError);
        return;
    }

    if node.kind() == "insert_statement"
        && check_bulk_insert_limit(
            stmt_bytes,
            tctx.session.dialect,
            tctx.build.limits.max_bulk_insert_rows,
        )
        .is_some()
    {
        tctx.build
            .result
            .record_limit_hit(LimitHit::MaxBulkInsertRows);
        record_tsql_skipped(
            tctx,
            stmt_span,
            stmt_bytes,
            SkipReason::BulkInsertDumpTruncated,
        );
        return;
    }

    if node.kind() == "use_statement" {
        if tctx.effective_skip() == TsqlFlowSkip::Uncertain {
            tctx.session.current_context.database = None;
            tctx.session.current_context.certainty =
                Certainty::Uncertain(UncertaintyReason::ContextUnknown);
        } else if let Some(db_node) = node.child_by_field_name("database") {
            let seg = tctx.segment_from_node(db_node);
            tctx.session.current_context.database = Some(seg);
            tctx.session.current_context.certainty =
                super::ast_support::recompute_context_certainty(tctx.session.current_context);
        }
        record_tsql_meta(tctx, StatementOutcome::ReadNoGraphFacts, stmt_span);
        return;
    }

    let stmt_cp = tctx.build.begin_stmt();
    let entry_ctx = tctx.session.current_context.clone();
    tctx.stmt_decl_ctx_state = StmtDeclCtxState::None;
    let context_idx = tctx.build.intern_context(entry_ctx.clone());
    let stmt_idx = u32::try_from(tctx.build.result.statements.len()).unwrap_or(u32::MAX);
    tctx.build.result.counts.seen = tctx.build.result.counts.seen.saturating_add(1);
    if !tctx.build.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span: stmt_span,
        outcome: StatementOutcome::ReadNoGraphFacts,
        migration_section: tctx.session.current_section,
        context_idx,
    }) {
        tctx.build.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
        return;
    }

    let decls_before = tctx.build.result.declarations.len();
    let descs_before = tctx.build.result.descriptions.len();
    let supported = extract_statement_tree_facts(tctx, node, stmt_idx, stmt_span);
    finish_tsql_stmt(
        tctx,
        stmt_cp,
        &entry_ctx,
        decls_before,
        descs_before,
        supported,
    );
}

fn record_tsql_meta(tctx: &mut TsqlCtx<'_, '_, '_>, outcome: StatementOutcome, span: SqlSpan) {
    let stmt_cp = tctx.build.begin_stmt();
    let context_idx = tctx.build.intern_context_ref(tctx.session.current_context);
    let stmt_idx = u32::try_from(tctx.build.result.statements.len()).unwrap_or(u32::MAX);
    tctx.build.result.counts.seen = tctx.build.result.counts.seen.saturating_add(1);
    if !tctx.build.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span,
        outcome,
        migration_section: tctx.session.current_section,
        context_idx,
    }) {
        tctx.build.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
        return;
    }
    match outcome {
        StatementOutcome::ReadNoGraphFacts => {
            tctx.build.result.counts.read_no_graph_facts = tctx
                .build
                .result
                .counts
                .read_no_graph_facts
                .saturating_add(1);
        }
        StatementOutcome::ReadWithFacts => {
            tctx.build.result.counts.read_with_facts =
                tctx.build.result.counts.read_with_facts.saturating_add(1);
        }
        StatementOutcome::KnownUnsupported => {
            tctx.build.result.counts.known_unsupported =
                tctx.build.result.counts.known_unsupported.saturating_add(1);
        }
        StatementOutcome::NotRead => {
            tctx.build.result.counts.not_read = tctx.build.result.counts.not_read.saturating_add(1);
        }
    }
}

fn record_tsql_skipped(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    span: SqlSpan,
    stmt_bytes: &[u8],
    reason: SkipReason,
) {
    if tctx.build.hit_max_statements() {
        invalidate_context_on_skipped_use(stmt_bytes, tctx.session);
        return;
    }
    if tctx.build.is_budget_exhausted() {
        tctx.build.drop_statement_due_to_budget();
        invalidate_context_on_skipped_use(stmt_bytes, tctx.session);
        return;
    }
    let stmt_cp = tctx.build.begin_stmt();
    let context_idx = tctx.build.intern_context_ref(tctx.session.current_context);
    let stmt_idx = u32::try_from(tctx.build.result.statements.len()).unwrap_or(u32::MAX);
    tctx.build.result.counts.seen = tctx.build.result.counts.seen.saturating_add(1);
    if tctx.build.push_stmt_meta(StatementMeta {
        statement_idx: stmt_idx,
        span,
        outcome: StatementOutcome::NotRead,
        migration_section: tctx.session.current_section,
        context_idx,
    }) {
        tctx.build.push_skipped(SkippedStatement {
            statement_idx: stmt_idx,
            span,
            reason,
        });
        if let Some(limit) = tctx.build.stmt_limit_hit() {
            tctx.build.rollback_stmt(stmt_cp, limit);
        } else {
            tctx.build.result.counts.not_read = tctx.build.result.counts.not_read.saturating_add(1);
        }
    } else {
        tctx.build.rollback_stmt(stmt_cp, LimitHit::MaxResultBytes);
    }
    invalidate_context_on_skipped_use(stmt_bytes, tctx.session);
}

fn record_stmt_decl_ctx(tctx: &mut TsqlCtx<'_, '_, '_>) {
    match &tctx.stmt_decl_ctx_state {
        StmtDeclCtxState::None => {
            tctx.stmt_decl_ctx_state =
                StmtDeclCtxState::Single(tctx.session.current_context.clone());
        }
        StmtDeclCtxState::Single(prev) if prev != tctx.session.current_context => {
            tctx.stmt_decl_ctx_state = StmtDeclCtxState::Mixed;
        }
        StmtDeclCtxState::Single(_) | StmtDeclCtxState::Mixed => {}
    }
}

fn mark_context_unknown(ctx: &mut StatementContext) {
    *ctx = StatementContext {
        database: None,
        schema: None,
        search_path: Vec::new(),
        certainty: Certainty::Uncertain(UncertaintyReason::ContextUnknown),
    };
}

fn sqlcmd_var_guard_check(bytes: &[u8]) -> Option<bool> {
    let mut saw_env_guard = false;
    let mut i = 0usize;
    while i + 3 < bytes.len() {
        if bytes.get(i) == Some(&b'$') && bytes.get(i + 1) == Some(&b'(') {
            let mut j = i + 2;
            while j < bytes.len() && bytes.get(j).is_some_and(|&b| is_ident_cont(b)) {
                j += 1;
            }
            if j > i + 2 && bytes.get(j) == Some(&b')') {
                let var_name = slice_bytes(bytes, i + 2, j);
                if !bytes_eq_icase(var_name, b"__issqlcmdenabled") {
                    return None;
                }
                saw_env_guard = true;
                i = j + 1;
                continue;
            }
        }
        i += 1;
    }
    Some(saw_env_guard)
}

fn is_tsql_guard_ident(rb: &[u8]) -> bool {
    bytes_eq_icase(rb, b"@@error")
        || bytes_eq_icase(rb, b"@@trancount")
        || bytes_eq_icase(rb, b"xact_state")
        || bytes_eq_icase(rb, b"error_number")
        || bytes_eq_icase(rb, b"error_severity")
        || bytes_eq_icase(rb, b"error_state")
}

fn is_tsql_guard_glue(rb: &[u8], tok: Node<'_>) -> bool {
    matches!(
        rb,
        b"(" | b")" | b"=" | b"<>" | b"!=" | b"<" | b">" | b"<=" | b">=" | b"+" | b"-" | b","
    ) || bytes_eq_icase(rb, b"and")
        || bytes_eq_icase(rb, b"or")
        || bytes_eq_icase(rb, b"not")
        || bytes_eq_icase(rb, b"like")
        || bytes_eq_icase(rb, b"is")
        || bytes_eq_icase(rb, b"null")
        || bytes_eq_icase(rb, b"in")
        || bytes_eq_icase(rb, b"between")
        || (!rb.is_empty() && rb.iter().all(u8::is_ascii_digit))
        || (!tok.is_named() && (rb == b"n" || rb == b"N"))
}

fn collect_if_condition_tokens(if_node: Node<'_>) -> Vec<Node<'_>> {
    let mut stack = Vec::new();
    if let Some(cond) = if_node.child_by_field_name("condition") {
        stack.push(cond);
    } else {
        let stop_byte = if_node
            .child_by_field_name("consequence")
            .or_else(|| if_node.child_by_field_name("alternative"))
            .or_else(|| if_node.child_by_field_name("else"))
            .map_or(usize::MAX, |n| byte_bounds(n).0);
        let mut cursor = if_node.walk();
        for ch in if_node.named_children(&mut cursor) {
            if !matches!(ch.kind(), "comment" | "line_comment") && byte_bounds(ch).0 < stop_byte {
                stack.push(ch);
            }
        }
    }
    let mut tokens = Vec::new();
    while let Some(cur) = stack.pop() {
        if cur.kind() == "string_lit" || cur.child_count() == 0 {
            if !matches!(cur.kind(), "comment" | "line_comment") {
                tokens.push(cur);
            }
            continue;
        }
        let mut cursor = cur.walk();
        for ch in cur.children(&mut cursor) {
            if !matches!(ch.kind(), "comment" | "line_comment") {
                stack.push(ch);
            }
        }
    }
    tokens.sort_by_key(|n| byte_bounds(*n).0);
    tokens
}

fn lower_ascii_bytes(bytes: &[u8]) -> Vec<u8> {
    bytes
        .iter()
        .map(|&b| if b.is_ascii_uppercase() { b + 32 } else { b })
        .collect()
}

fn is_tsql_error_var(tctx: &TsqlCtx<'_, '_, '_>, tok: Node<'_>) -> bool {
    if tok.kind() != "LOCAL_ID_" || tctx.error_vars.is_empty() {
        return false;
    }
    let key = lower_ascii_bytes(AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tok)));
    tctx.error_vars
        .iter()
        .any(|v| v.as_slice() == key.as_slice())
}

fn rhs_is_tsql_error_capture(tctx: &TsqlCtx<'_, '_, '_>, toks: &[Node<'_>], start: usize) -> bool {
    let mut saw_err = false;
    let mut idx = start;
    while idx < toks.len() {
        let tok = toks[idx];
        let rb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tok));
        if rb == b";" {
            idx += 1;
            continue;
        }
        if rb == b"@@" && idx + 1 < toks.len() {
            let nxt = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, toks[idx + 1]));
            if bytes_eq_icase(nxt, b"error") {
                saw_err = true;
                idx += 2;
                continue;
            }
            return false;
        }
        if bytes_eq_icase(rb, b"@@error")
            || bytes_eq_icase(rb, b"xact_state")
            || bytes_eq_icase(rb, b"error_number")
            || bytes_eq_icase(rb, b"error_severity")
            || bytes_eq_icase(rb, b"error_state")
            || is_tsql_error_var(tctx, tok)
        {
            saw_err = true;
            idx += 1;
            continue;
        }
        if bytes_eq_icase(rb, b"isnull")
            || bytes_eq_icase(rb, b"coalesce")
            || matches!(rb, b"(" | b")" | b"," | b"+" | b"-" | b"|")
            || (!rb.is_empty() && rb.iter().all(u8::is_ascii_digit))
        {
            idx += 1;
            continue;
        }
        return false;
    }
    saw_err
}

fn observe_tsql_var_assign(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    var_tok: Node<'_>,
    toks: &[Node<'_>],
    rhs_start: usize,
    allow_insert: bool,
) {
    let key = lower_ascii_bytes(AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, var_tok)));
    if allow_insert && !tctx.is_conditional() && rhs_is_tsql_error_capture(tctx, toks, rhs_start) {
        if !tctx
            .error_vars
            .iter()
            .any(|v| v.as_slice() == key.as_slice())
            && tctx.error_vars.len() < MAX_TSQL_ERROR_VARS
        {
            tctx.error_vars.push(key);
        }
    } else {
        tctx.error_vars.retain(|v| v.as_slice() != key.as_slice());
    }
}

fn is_tsql_guard_condition(tctx: &TsqlCtx<'_, '_, '_>, if_node: Node<'_>) -> bool {
    let tokens = collect_if_condition_tokens(if_node);
    if tokens.is_empty() {
        return false;
    }
    let mut saw_guard = false;
    let mut idx = 0usize;
    while idx < tokens.len() {
        let tok = tokens[idx];
        let rb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tok));
        if rb == b"@@" && idx + 1 < tokens.len() {
            let nxt = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx + 1]));
            if bytes_eq_icase(nxt, b"error") || bytes_eq_icase(nxt, b"trancount") {
                saw_guard = true;
                idx += 2;
                continue;
            }
            return false;
        }
        if rb == b"$" && idx + 3 < tokens.len() {
            let p1 = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx + 1]));
            let p2 = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx + 2]));
            let p3 = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx + 3]));
            if p1 == b"(" && p3 == b")" && bytes_eq_icase(p2, b"__issqlcmdenabled") {
                saw_guard = true;
                idx += 4;
                continue;
            }
            return false;
        }
        match sqlcmd_var_guard_check(rb) {
            Some(true) => {
                saw_guard = true;
                idx += 1;
                continue;
            }
            Some(false) if tok.kind() == "string_lit" => {
                idx += 1;
                continue;
            }
            Some(false) => {}
            None => return false,
        }
        if is_tsql_guard_ident(rb) || is_tsql_error_var(tctx, tok) {
            saw_guard = true;
            idx += 1;
            continue;
        }
        if is_tsql_guard_glue(rb, tok) {
            idx += 1;
            continue;
        }
        return false;
    }
    saw_guard
}

fn is_tsql_error_or_xact_guard(tctx: &TsqlCtx<'_, '_, '_>, if_node: Node<'_>) -> bool {
    let tokens = collect_if_condition_tokens(if_node);
    if tokens.is_empty() {
        return false;
    }
    if is_tsql_tmp_errors_exists_guard(tctx.chunk, &tokens) {
        return true;
    }
    let mut saw_error_or_xact = false;
    let mut idx = 0usize;
    while idx < tokens.len() {
        let tok = tokens[idx];
        let rb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tok));
        if rb == b"@@" && idx + 1 < tokens.len() {
            let nxt = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx + 1]));
            if bytes_eq_icase(nxt, b"error") {
                saw_error_or_xact = true;
                idx += 2;
                continue;
            }
            if bytes_eq_icase(nxt, b"trancount") {
                idx += 2;
                continue;
            }
            return false;
        }
        if bytes_eq_icase(rb, b"@@error")
            || bytes_eq_icase(rb, b"xact_state")
            || bytes_eq_icase(rb, b"error_number")
            || bytes_eq_icase(rb, b"error_severity")
            || bytes_eq_icase(rb, b"error_state")
            || is_tsql_error_var(tctx, tok)
        {
            saw_error_or_xact = true;
            idx += 1;
            continue;
        }
        if bytes_eq_icase(rb, b"@@trancount") || is_tsql_guard_glue(rb, tok) {
            idx += 1;
            continue;
        }
        return false;
    }
    saw_error_or_xact
}

fn is_tsql_tmp_errors_exists_guard(chunk: &str, tokens: &[Node<'_>]) -> bool {
    let mut saw_exists = false;
    let mut saw_tmp_errors = false;
    for &tok in tokens {
        let rb = AsRef::<[u8]>::as_ref(raw_node_text(chunk, tok));
        if bytes_eq_icase(rb, b"exists") {
            saw_exists = true;
        } else if bytes_eq_icase(rb, b"#tmperrors") {
            saw_tmp_errors = true;
        } else if !(bytes_eq_icase(rb, b"select")
            || bytes_eq_icase(rb, b"from")
            || bytes_eq_icase(rb, b"top")
            || matches!(rb, b"1" | b"*" | b"(" | b")"))
        {
            return false;
        }
    }
    saw_exists && saw_tmp_errors
}

enum TsqlTxTarget {
    None,
    Named(Vec<u8>),
    DynamicVar,
}

fn is_tsql_tx_keyword(bytes: &[u8]) -> bool {
    bytes_eq_icase(bytes, b"begin")
        || bytes_eq_icase(bytes, b"commit")
        || bytes_eq_icase(bytes, b"rollback")
        || bytes_eq_icase(bytes, b"save")
        || bytes_eq_icase(bytes, b"tran")
        || bytes_eq_icase(bytes, b"transaction")
        || bytes_eq_icase(bytes, b"work")
        || bytes_eq_icase(bytes, b"distributed")
        || bytes_eq_icase(bytes, b"with")
        || bytes_eq_icase(bytes, b"mark")
        || bytes_eq_icase(bytes, b"delayed_durability")
}

fn tsql_tx_target(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> TsqlTxTarget {
    let candidate = node
        .child_by_field_name("name")
        .or_else(|| node.child_by_field_name("variable"));
    if let Some(c) = candidate {
        if c.kind() == "LOCAL_ID_" {
            return TsqlTxTarget::DynamicVar;
        }
        if let NameSegment::Identifier(part) = tctx.segment_from_node(c) {
            let b = AsRef::<[u8]>::as_ref(part.text.as_str());
            if !b.is_empty() {
                return TsqlTxTarget::Named(b.to_vec());
            }
        }
    }
    let mut cur = node.walk();
    for ch in node.named_children(&mut cur) {
        if ch.kind() == "LOCAL_ID_" {
            return TsqlTxTarget::DynamicVar;
        }
        if matches!(ch.kind(), "id_" | "identifier" | "delimited_name")
            && let NameSegment::Identifier(part) = tctx.segment_from_node(ch)
        {
            let b = AsRef::<[u8]>::as_ref(part.text.as_str());
            if !b.is_empty() && !is_tsql_tx_keyword(b) {
                return TsqlTxTarget::Named(b.to_vec());
            }
        }
    }
    TsqlTxTarget::None
}

fn close_one_tsql_tx_level(tctx: &mut TsqlCtx<'_, '_, '_>) {
    if tctx.session.tsql_tx.depth > 1 {
        tctx.session.tsql_tx.depth -= 1;
    } else if tctx.session.tsql_tx.depth == 1 {
        *tctx.session.tsql_tx = TsqlTxState::default();
    }
}

fn handle_tsql_tx_control(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) {
    if node.kind() != "transaction_statement" || tctx.effective_skip() == TsqlFlowSkip::Uncertain {
        return;
    }
    let target = tsql_tx_target(tctx, node);
    let mark = (
        tctx.build.result.declarations.len(),
        tctx.build.result.descriptions.len(),
    );
    if has_direct_child_kind(node, "SAVE") {
        if !tctx.is_conditional()
            && tctx.effective_skip() == TsqlFlowSkip::None
            && tctx.session.tsql_tx.depth > 0
        {
            if tctx.session.tsql_tx.savepoints_overflowed
                || tctx.session.tsql_tx.savepoints.len() >= tctx.build.limits.max_savepoints
            {
                tctx.build.result.record_limit_hit(LimitHit::MaxSavepoints);
                tctx.session.tsql_tx.savepoints_overflowed = true;
                if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
                    tctx.build
                        .mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
                }
            } else if let TsqlTxTarget::Named(name) = target {
                tctx.session.tsql_tx.savepoints.push((name, mark));
            }
        }
    } else if has_direct_child_kind(node, "BEGIN") {
        if !tctx.is_conditional() && tctx.effective_skip() == TsqlFlowSkip::None {
            if tctx.session.tsql_tx.depth == 0 {
                tctx.session.tsql_tx.outer_start = Some(mark);
                tctx.session.tsql_tx.outer_name = match target {
                    TsqlTxTarget::Named(n) => Some(n),
                    _ => None,
                };
                tctx.session.tsql_tx.savepoints.clear();
                tctx.session.tsql_tx.savepoints_overflowed = false;
            }
            tctx.session.tsql_tx.depth = tctx.session.tsql_tx.depth.saturating_add(1);
        }
    } else if has_direct_child_kind(node, "COMMIT") {
        if tctx.in_catch() {
            return;
        }
        if !tctx.is_conditional() || tctx.in_guard_if() || tctx.in_error_guard() {
            close_one_tsql_tx_level(tctx);
        } else if tctx.session.tsql_tx.depth > 0 {
            tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, true);
        }
    } else if has_direct_child_kind(node, "ROLLBACK") {
        if tctx.in_catch() || (tctx.is_conditional() && tctx.in_error_guard()) {
            return;
        }
        apply_tsql_rollback(tctx, target, tctx.is_conditional());
    }
}

fn apply_tsql_named_rollback(tctx: &mut TsqlCtx<'_, '_, '_>, name: &[u8], is_cond: bool) {
    if tctx.session.tsql_tx.savepoints_overflowed {
        if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
            tctx.build
                .mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
        }
        return;
    }
    let sp_ci_conflict = tctx
        .session
        .tsql_tx
        .savepoints
        .iter()
        .any(|(n, _)| bytes_eq_icase(n, name) && n.as_slice() != name);
    let outer_ci_conflict = tctx
        .session
        .tsql_tx
        .outer_name
        .as_deref()
        .is_some_and(|o| bytes_eq_icase(o, name) && o != name);
    if sp_ci_conflict || outer_ci_conflict {
        let outer_matches_ci = tctx
            .session
            .tsql_tx
            .outer_name
            .as_deref()
            .is_some_and(|o| bytes_eq_icase(o, name));
        let has_exact_sp = tctx
            .session
            .tsql_tx
            .savepoints
            .iter()
            .any(|(n, _)| n.as_slice() == name);
        if outer_matches_ci || !has_exact_sp {
            if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
                tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
            }
        } else if let Some(min_idx) = tctx
            .session
            .tsql_tx
            .savepoints
            .iter()
            .position(|(n, _)| bytes_eq_icase(n, name))
        {
            let (_, (sd0, sdesc0)) = tctx.session.tsql_tx.savepoints[min_idx];
            tctx.build.mark_all_range_uncertain_unsupported(sd0, sdesc0);
            tctx.session.tsql_tx.savepoints.truncate(min_idx + 1);
        }
        return;
    }
    if let Some(idx) = tctx
        .session
        .tsql_tx
        .savepoints
        .iter()
        .rposition(|(n, _)| n.as_slice() == name)
    {
        let (_, (sd0, sdesc0)) = tctx.session.tsql_tx.savepoints[idx];
        tctx.build.mark_all_range_uncertain_unsupported(sd0, sdesc0);
        tctx.session.tsql_tx.savepoints.truncate(idx + 1);
    } else if tctx.session.tsql_tx.outer_name.as_deref() == Some(name) {
        if is_cond {
            if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
                tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
            }
            if tctx.session.tsql_tx.depth > 0 {
                tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, true);
            }
        } else {
            if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start.take() {
                tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
            }
            *tctx.session.tsql_tx = TsqlTxState::default();
        }
    } else if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
        tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
    }
}

fn apply_tsql_rollback(tctx: &mut TsqlCtx<'_, '_, '_>, target: TsqlTxTarget, is_cond: bool) {
    match target {
        TsqlTxTarget::None => {
            if is_cond {
                if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
                    tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
                }
                if tctx.session.tsql_tx.depth > 0 {
                    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, true);
                }
            } else {
                if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start.take() {
                    tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
                }
                *tctx.session.tsql_tx = TsqlTxState::default();
            }
        }
        TsqlTxTarget::Named(name) => apply_tsql_named_rollback(tctx, &name, is_cond),
        TsqlTxTarget::DynamicVar => {
            if let Some((d0, desc0)) = tctx.session.tsql_tx.outer_start {
                if tctx.session.tsql_tx.savepoints_overflowed {
                    tctx.build
                        .mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
                } else {
                    tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
                }
            }
        }
    }
}

fn extract_if_statement_facts(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let saved_ctx = tctx.session.current_context.clone();
    let saved_flags = tctx.flags;
    let use_before = tctx.saw_use_count;
    let jump_before = tctx.after_jump;
    let is_guard = is_tsql_guard_condition(tctx, node);
    let is_err_guard = is_tsql_error_or_xact_guard(tctx, node);
    let next_err_guard = saved_flags.has(TSQL_FLAG_IN_ERROR_GUARD) || is_err_guard;
    tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
    tctx.flags.set(
        TSQL_FLAG_IN_GUARD_IF,
        saved_flags.has(TSQL_FLAG_IN_GUARD_IF) || is_guard,
    );
    tctx.flags.set(TSQL_FLAG_IN_ERROR_GUARD, next_err_guard);
    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, false);
    let mut supported = true;
    if let Some(cons) = node.child_by_field_name("consequence") {
        supported &= extract_statement_tree_facts(tctx, cons, stmt_idx, stmt_span);
    }
    let cons_closed = tctx.flags.has(TSQL_FLAG_BRANCH_CLOSED_TX);
    let jump_cons = tctx.after_jump;
    *tctx.session.current_context = saved_ctx.clone();
    tctx.after_jump = jump_before;
    tctx.flags.set(
        TSQL_FLAG_IN_GUARD_IF,
        saved_flags.has(TSQL_FLAG_IN_GUARD_IF),
    );
    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, false);
    let alt_node = node
        .child_by_field_name("alternative")
        .or_else(|| node.child_by_field_name("else"));
    let has_alt = alt_node.is_some();
    if let Some(alt) = alt_node {
        supported &= extract_statement_tree_facts(tctx, alt, stmt_idx, stmt_span);
    }
    let alt_closed = has_alt && tctx.flags.has(TSQL_FLAG_BRANCH_CLOSED_TX);
    tctx.after_jump = tctx.after_jump.max(jump_cons);
    if tctx.saw_use_count > use_before {
        mark_context_unknown(tctx.session.current_context);
    } else {
        *tctx.session.current_context = saved_ctx;
    }
    tctx.flags = saved_flags;
    if cons_closed && alt_closed {
        if tctx.is_conditional() {
            tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, true);
        } else {
            close_one_tsql_tx_level(tctx);
        }
    }
    supported
}

fn is_uppercase_kw_kind(kind: &str) -> bool {
    !kind.is_empty()
        && AsRef::<[u8]>::as_ref(kind)
            .iter()
            .all(|&b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
}

fn extract_set_statement(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) -> bool {
    let mut saw_qi = false;
    let mut saw_noexec = false;
    let mut stack = vec![node];
    let mut tokens: Vec<Node<'_>> = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.children(&mut cursor) {
            if matches!(ch.kind(), "comment" | "line_comment") {
                continue;
            }
            if ch.child_count() == 0 {
                tokens.push(ch);
            } else {
                stack.push(ch);
            }
        }
    }
    tokens.sort_by_key(|n| byte_bounds(*n).0);
    if tokens.len() >= 4
        && bytes_eq_icase(
            AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[0])),
            b"set",
        )
        && tokens[1].kind() == "LOCAL_ID_"
        && matches!(
            AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[2])),
            b"=" | b"+=" | b"|="
        )
    {
        observe_tsql_var_assign(tctx, tokens[1], &tokens, 3, true);
    }
    for tok in tokens {
        let raw = raw_node_text(tctx.chunk, tok);
        let rb = AsRef::<[u8]>::as_ref(raw);
        if bytes_eq_icase(rb, b"quoted_identifier") {
            saw_qi = true;
            saw_noexec = false;
            continue;
        }
        if bytes_eq_icase(rb, b"noexec") {
            saw_noexec = true;
            saw_qi = false;
            continue;
        }
        if saw_qi {
            if bytes_eq_icase(rb, b"off") {
                *tctx.session.tsql_quoted_identifier_off = true;
            } else if bytes_eq_icase(rb, b"on") {
                *tctx.session.tsql_quoted_identifier_off = false;
            }
            saw_qi = false;
        }
        if saw_noexec {
            if bytes_eq_icase(rb, b"on") {
                if !tctx.in_guard_if() {
                    if tctx.is_conditional() {
                        *tctx.session.tsql_noexec =
                            (*tctx.session.tsql_noexec).max(TsqlFlowSkip::Conditional);
                        if tctx.session.tsql_cond_start.is_none() {
                            *tctx.session.tsql_cond_start = Some((
                                tctx.build.result.declarations.len(),
                                tctx.build.result.descriptions.len(),
                            ));
                        }
                    } else {
                        *tctx.session.tsql_noexec = TsqlFlowSkip::Uncertain;
                    }
                }
            } else if bytes_eq_icase(rb, b"off")
                && !tctx.is_conditional()
                && tctx.after_jump != TsqlFlowSkip::Uncertain
            {
                *tctx.session.tsql_noexec = TsqlFlowSkip::None;
                *tctx.session.tsql_cond_start = None;
            }
            saw_noexec = false;
        }
    }
    true
}

fn extract_use_statement_in_tree(tctx: &mut TsqlCtx<'_, '_, '_>, node: Node<'_>) -> bool {
    tctx.saw_use_count = tctx.saw_use_count.saturating_add(1);
    if tctx.effective_skip() == TsqlFlowSkip::Uncertain {
        mark_context_unknown(tctx.session.current_context);
        return true;
    }
    if let Some(db_node) = node.child_by_field_name("database") {
        let seg = tctx.segment_from_node(db_node);
        tctx.session.current_context.database = Some(seg);
        tctx.session.current_context.certainty = if tctx.is_conditional() {
            Certainty::Uncertain(UncertaintyReason::ContextUnknown)
        } else {
            super::ast_support::recompute_context_certainty(tctx.session.current_context)
        };
    }
    true
}

fn extract_insert_statement(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![node];
    let mut exec_nodes = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            let k = ch.kind();
            if matches!(k, "execute_statement" | "execute_body") {
                exec_nodes.push(ch);
            } else if !matches!(
                k,
                "select_statement"
                    | "select_statement_standalone"
                    | "query_expression"
                    | "query_specification"
                    | "subquery"
            ) {
                stack.push(ch);
            }
        }
    }
    if exec_nodes.is_empty() {
        return true;
    }
    exec_nodes.sort_by_key(|n| byte_bounds(*n).0);
    let mut supported = true;
    for en in exec_nodes {
        if en.kind() == "execute_statement" {
            supported &= extract_execute_statement(tctx, en, stmt_idx, stmt_span);
        } else {
            supported &= extract_execute_body(tctx, en, en, stmt_idx, stmt_span);
        }
    }
    supported
}

fn extract_try_statement_facts(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut supported = true;
    let mut cursor = node.walk();
    let mut in_catch = false;
    let mut catch_saved: Option<(StatementContext, u32, TsqlFlowSkip)> = None;
    for ch in node.children(&mut cursor) {
        if !ch.is_named() {
            if ch.kind() == "CATCH" {
                in_catch = true;
                catch_saved = Some((
                    tctx.session.current_context.clone(),
                    tctx.saw_use_count,
                    tctx.after_jump,
                ));
            }
            continue;
        }
        let saved_flags = tctx.flags;
        if in_catch {
            tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
            tctx.flags.set(TSQL_FLAG_IN_CATCH, true);
        }
        supported &= extract_statement_tree_facts(tctx, ch, stmt_idx, stmt_span);
        tctx.flags = saved_flags;
    }
    if let Some((prev_ctx, use_before, prev_jump)) = catch_saved {
        if tctx.saw_use_count > use_before {
            mark_context_unknown(tctx.session.current_context);
        } else {
            *tctx.session.current_context = prev_ctx;
        }
        tctx.after_jump = prev_jump;
    }
    supported
}

fn extract_tsql_leaf_fact(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    match node.kind() {
        "create_schema" => extract_create_schema(tctx, node, stmt_idx, stmt_span),
        "create_table" => extract_create_table(tctx, node, stmt_idx, stmt_span),
        "declare_statement" => extract_declare_table_vars(tctx, node, stmt_idx, stmt_span),
        "create_view" => extract_create_view(tctx, node, stmt_idx, stmt_span),
        "create_procedure" => extract_create_procedure(tctx, node, stmt_idx, stmt_span),
        "create_function" => extract_create_function(tctx, node, stmt_idx, stmt_span),
        "create_trigger" => extract_create_trigger(tctx, node, stmt_idx, stmt_span),
        "create_index" | "alter_index" => {
            extract_create_or_alter_index(tctx, node, stmt_idx, stmt_span)
        }
        "create_sequence" => extract_create_sequence(tctx, node, stmt_idx, stmt_span),
        "create_type" => extract_create_type(tctx, node, stmt_idx, stmt_span),
        "create_synonym" => extract_create_synonym(tctx, node, stmt_idx, stmt_span),
        "alter_table" => extract_alter_table(tctx, node, stmt_idx, stmt_span),
        "drop_statement" | "drop_index" => extract_drop_statement(tctx, node, stmt_idx, stmt_span),
        "truncate_statement" => extract_truncate_statement(tctx, node, stmt_idx, stmt_span),
        "execute_statement" => extract_execute_statement(tctx, node, stmt_idx, stmt_span),
        "insert_statement" => extract_insert_statement(tctx, node, stmt_idx, stmt_span),
        "set_statement" => extract_set_statement(tctx, node),
        "use_statement" => extract_use_statement_in_tree(tctx, node),
        "select_statement" | "select_statement_standalone" => {
            extract_select_into_table(tctx, node, stmt_idx, stmt_span)
        }
        _ if is_tsql_no_fact_stmt(node.kind()) => true,
        _ => false,
    }
}

/// Recursively walks one top-level T-SQL statement (including `IF`, `TRY`, `WHILE`, `BEGIN..END`),
/// keeping the single outer `stmt_idx` and `stmt_span`.
fn extract_statement_tree_facts(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    raw_node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let node = unwrap_wrapper_node(raw_node);
    match node.kind() {
        "sql_clauses" | "block_statement" => {
            let mut supported = true;
            let mut cursor = node.walk();
            for ch in node.named_children(&mut cursor) {
                if !extract_statement_tree_facts(tctx, ch, stmt_idx, stmt_span) {
                    supported = false;
                }
            }
            supported
        }
        "if_statement" => extract_if_statement_facts(tctx, node, stmt_idx, stmt_span),
        "while_statement" => {
            if let Some(body) = node.child_by_field_name("body") {
                let saved_ctx = tctx.session.current_context.clone();
                let use_before = tctx.saw_use_count;
                let saved_flags = tctx.flags;
                tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
                let ok = extract_statement_tree_facts(tctx, body, stmt_idx, stmt_span);
                if tctx.saw_use_count > use_before {
                    mark_context_unknown(tctx.session.current_context);
                } else {
                    *tctx.session.current_context = saved_ctx;
                }
                tctx.flags = saved_flags;
                ok
            } else {
                false
            }
        }
        "try_statement" => extract_try_statement_facts(tctx, node, stmt_idx, stmt_span),
        "return_statement" | "goto_statement" => {
            tctx.record_jump();
            true
        }
        "transaction_statement" => {
            handle_tsql_tx_control(tctx, node);
            true
        }
        _ => {
            let d0 = tctx.build.result.declarations.len();
            let desc0 = tctx.build.result.descriptions.len();
            let ok = extract_tsql_leaf_fact(tctx, node, stmt_idx, stmt_span);
            if tctx.build.result.declarations.len() > d0
                || tctx.build.result.descriptions.len() > desc0
            {
                record_stmt_decl_ctx(tctx);
                if tctx.effective_skip() == TsqlFlowSkip::Uncertain {
                    tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
                }
            }
            ok
        }
    }
}

fn nonempty_field<'a>(node: Node<'a>, field: &str) -> Option<Node<'a>> {
    node.child_by_field_name(field).filter(|n| {
        let (s, e) = byte_bounds(*n);
        e > s
    })
}

fn try_parse_tsql_object_name(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> Option<SqlName> {
    if node.kind() == "object_name" || node.kind() == "full_table_name" {
        let obj_field = if node.kind() == "object_name" {
            "name"
        } else {
            "table"
        };
        let obj_node = nonempty_field(node, obj_field)?;
        let server = nonempty_field(node, "server").map(|n| tctx.segment_from_node(n));
        let database = nonempty_field(node, "database").map(|n| tctx.segment_from_node(n));
        let schema = nonempty_field(node, "schema").map(|n| tctx.segment_from_node(n));
        let object = tctx.segment_from_node(obj_node);
        return Some(SqlName {
            server,
            database,
            schema,
            package: None,
            object,
            column: None,
            db_link: None,
            span: tctx.span_for_node(node),
        });
    }
    if matches!(
        node.kind(),
        "func_proc_name_server_database_schema"
            | "func_proc_name_database_schema"
            | "func_proc_name_schema"
    ) {
        let mut cur = node;
        let mut server = None;
        let mut database = None;
        let mut schema = None;
        let mut proc_node = None;
        loop {
            if server.is_none()
                && let Some(n) = nonempty_field(cur, "server")
            {
                server = Some(tctx.segment_from_node(n));
            }
            if database.is_none()
                && let Some(n) = nonempty_field(cur, "database")
            {
                database = Some(tctx.segment_from_node(n));
            }
            if schema.is_none()
                && let Some(n) = nonempty_field(cur, "schema")
            {
                schema = Some(tctx.segment_from_node(n));
            }
            if let Some(n) = nonempty_field(cur, "procedure") {
                proc_node = Some(n);
                break;
            }
            if let Some(next) = find_child_kind(cur, "func_proc_name_database_schema")
                .or_else(|| find_child_kind(cur, "func_proc_name_schema"))
            {
                cur = next;
            } else {
                break;
            }
        }
        let pn = proc_node?;
        let object = tctx.segment_from_node(pn);
        return Some(SqlName {
            server,
            database,
            schema,
            package: None,
            object,
            column: None,
            db_link: None,
            span: tctx.span_for_node(node),
        });
    }
    if matches!(
        node.kind(),
        "id_" | "identifier" | "delimited_name" | "LOCAL_ID_" | "variable" | "local_id"
    ) {
        let (s, e) = byte_bounds(node);
        if s >= e {
            return None;
        }
        let object = tctx.segment_from_node(node);
        return Some(SqlName {
            server: None,
            database: None,
            schema: None,
            package: None,
            object,
            column: None,
            db_link: None,
            span: tctx.span_for_node(node),
        });
    }
    None
}

fn placement(tctx: &TsqlCtx<'_, '_, '_>, if_exists_clause: bool) -> DeclPlacement {
    DeclPlacement {
        scope_idx: tctx.scope_idx,
        if_exists_clause,
        conditional: tctx.is_conditional() || tctx.effective_skip() != TsqlFlowSkip::None,
    }
}

fn module_op(node: Node<'_>) -> DeclOp {
    let saw_create = has_direct_child_kind(node, "CREATE");
    let saw_alter = has_direct_child_kind(node, "ALTER");
    match (saw_create, saw_alter) {
        (true, true) => DeclOp::CreateOrAlter,
        (false, true) => DeclOp::Alter,
        _ => DeclOp::Create,
    }
}

fn extract_create_schema(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let name_node = nonempty_field(node, "name").or_else(|| {
        has_direct_child_kind(node, "AUTHORIZATION")
            .then(|| nonempty_field(node, "owner"))
            .flatten()
    });
    let Some(name_node) = name_node else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Schema,
        DeclOp::Create,
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    ));
    true
}

fn is_temp_table_name(name: &SqlName) -> bool {
    match &name.object {
        NameSegment::Identifier(part) => {
            AsRef::<[u8]>::as_ref(part.text.as_str()).first() == Some(&b'#')
        }
        _ => false,
    }
}

fn extract_create_table(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let kind = if is_temp_table_name(&name) {
        SqlDeclKind::TempTable
    } else {
        SqlDeclKind::Table
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    let table_id = tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        kind,
        DeclOp::Create,
        Some(name.clone()),
        None,
        span,
        stmt_span,
        cert,
    ));
    extract_table_elements(
        tctx,
        node,
        Some(name_node.id()),
        Some(&name),
        table_id,
        stmt_idx,
        stmt_span,
    )
}

fn extract_declare_table_vars(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut supported = true;
    let mut cursor = node.walk();
    for ch in node.named_children(&mut cursor) {
        if ch.kind() == "variable_declaration" {
            let Some(type_node) = ch.child_by_field_name("type") else {
                continue;
            };
            let table_type = find_child_kind(type_node, "table_type")
                .or_else(|| (type_node.kind() == "table_type").then_some(type_node));
            let Some(tt) = table_type else {
                continue;
            };
            let Some(name_node) =
                nonempty_field(ch, "name").or_else(|| nonempty_field(tt, "variable"))
            else {
                return false;
            };
            let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
                return false;
            };
            let cert = Certainty::Certain.with_name(&name);
            let span = tctx.span_for_node(name_node);
            let var_id = tctx.build.push_decl(make_decl(
                stmt_idx,
                tctx.session.current_section,
                placement(tctx, false),
                SqlDeclKind::TableVar,
                DeclOp::Create,
                Some(name.clone()),
                None,
                span,
                stmt_span,
                cert,
            ));
            supported &= extract_table_elements(
                tctx,
                tt,
                Some(name_node.id()),
                Some(&name),
                var_id,
                stmt_idx,
                stmt_span,
            );
        }
    }
    supported
}

fn extract_table_elements(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    parent: Node<'_>,
    name_node_id: Option<usize>,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![parent];
    let mut items = Vec::new();
    let mut supported = true;
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if name_node_id.is_some_and(|nid| ch.id() == nid) {
                continue;
            }
            let k = ch.kind();
            match k {
                "column_definition" | "table_constraint" | "index_definition" => items.push(ch),
                "table_definition" | "table_element_list" | "table_type" => stack.push(ch),
                _ if is_uppercase_kw_kind(k)
                    || matches!(k, "LOCAL_ID_" | "variable" | "local_id" | "object_name")
                    || is_tsql_no_fact_clause(k) => {}
                _ => {
                    supported = false;
                }
            }
        }
    }
    items.sort_by_key(|n| byte_bounds(*n).0);
    for ch in items {
        match ch.kind() {
            "column_definition" => {
                extract_column_def(
                    tctx,
                    ch,
                    table_name,
                    ColumnEmitMode::Inline(table_id),
                    stmt_idx,
                    stmt_span,
                );
            }
            "table_constraint" => {
                let ok = extract_table_constraint(tctx, ch, table_id, stmt_idx, stmt_span);
                if !ok && !has_direct_child_kind(ch, "CONNECTION") {
                    supported = false;
                }
            }
            "index_definition" => {
                extract_inline_index_def(tctx, ch, table_name, table_id, stmt_idx, stmt_span);
            }
            _ => {}
        }
    }
    supported
}

fn extract_column_def(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    table_name: Option<&SqlName>,
    mode: ColumnEmitMode,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let is_full = match mode {
        ColumnEmitMode::Inline(_) => tctx.build.inline_columns_full(),
        ColumnEmitMode::Standalone(_) => tctx.build.declarations_full(),
    };
    if is_full {
        return;
    }
    let table_id = mode.table_id();
    let Some(name_node) = node.child_by_field_name("name") else {
        return;
    };
    let col_seg = tctx.segment_from_node(name_node);
    let col_ref = ColumnRef {
        name: col_seg.clone(),
        span: col_seg.span(),
    };
    let col_span = tctx.span_for_node(name_node);
    let data_type = node
        .child_by_field_name("type")
        .map(|t| normalize_type_text(tctx.original_node_text(t)));
    let (nullable, has_default) = inspect_column_options_meta(node);

    if let ColumnEmitMode::Inline(Some(tid)) = mode
        && let Some(tbl) = table_name
    {
        let col_cert = Certainty::Certain.with_name(tbl).with_segment(&col_seg);
        let inline_ok = tctx.build.push_inline_column(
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
        let full_name = table_name.map(|tbl| SqlName {
            server: tbl.server.clone(),
            database: tbl.database.clone(),
            schema: tbl.schema.clone(),
            package: None,
            object: tbl.object.clone(),
            column: Some(col_seg.clone()),
            db_link: None,
            span: col_seg.span(),
        });
        let cert = match &full_name {
            Some(n) => Certainty::Certain.with_name(n),
            None => Certainty::Certain.with_segment(&col_seg),
        };
        let mut col_decl = make_decl(
            stmt_idx,
            tctx.session.current_section,
            placement(tctx, false),
            SqlDeclKind::Column,
            DeclOp::Create,
            full_name,
            table_id,
            col_span,
            stmt_span,
            cert,
        );
        col_decl.data_type = data_type;
        col_decl.nullable = nullable;
        col_decl.has_default = has_default;
        if table_name.is_none() {
            col_decl.own_columns = vec![col_ref.clone()];
        }
        tctx.build.push_decl(col_decl);
    }

    emit_inline_column_constraints(
        tctx, node, table_name, table_id, &col_ref, stmt_idx, stmt_span,
    );
}

fn normalize_type_text(raw: &str) -> String {
    let bytes = AsRef::<[u8]>::as_ref(raw);
    let (s, e) = trim_ascii_range(bytes, 0, bytes.len());
    slice_str(raw, s, e).to_owned()
}

fn inspect_column_options_meta(col_node: Node<'_>) -> (Option<bool>, bool) {
    let mut nullable = None;
    let mut has_default = false;
    let mut cursor = col_node.walk();
    for ch in col_node.named_children(&mut cursor) {
        if ch.kind() == "column_option" {
            if has_direct_child_kind(ch, "null_") {
                nullable = Some(!has_direct_child_kind(ch, "NOT"));
            }
            if has_direct_child_kind(ch, "default") {
                has_default = true;
            }
        }
    }
    (nullable, has_default)
}

#[allow(
    clippy::too_many_lines,
    reason = "one pass over the constraint kinds of a column"
)]
fn emit_inline_column_constraints(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    col_node: Node<'_>,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    col_ref: &ColumnRef,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let mut pending_cname: Option<SqlName> = None;
    let mut cursor = col_node.walk();
    for ch in col_node.named_children(&mut cursor) {
        if ch.kind() != "column_option" {
            continue;
        }
        let direct_cname =
            nonempty_field(ch, "constraint").and_then(|n| try_parse_tsql_object_name(tctx, n));
        let cspan = tctx.span_for_node(ch);

        if has_direct_child_kind(ch, "INDEX") {
            pending_cname = None;
            let idx_name =
                find_child_kind(ch, "id_").and_then(|n| try_parse_tsql_object_name(tctx, n));
            let cert = idx_name
                .as_ref()
                .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
            let mut d = make_decl(
                stmt_idx,
                tctx.session.current_section,
                placement(tctx, false),
                SqlDeclKind::Index,
                DeclOp::Create,
                idx_name,
                table_id,
                cspan,
                stmt_span,
                cert,
            );
            d.own_columns = find_child_kind(ch, "column_list")
                .map_or_else(|| vec![col_ref.clone()], |cl| collect_column_list(tctx, cl));
            d.target_name = table_name.cloned();
            tctx.build.push_decl(d);
            continue;
        }

        if let Some(ref_node) = find_child_kind(ch, "references_clause") {
            let cname = direct_cname.or_else(|| pending_cname.take());
            let (target_name, target_columns) = parse_references_clause(tctx, ref_node);
            let mut cert = cname
                .as_ref()
                .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
            if matches!(cert, Certainty::Certain)
                && let Some(ref tn) = target_name
            {
                cert = Certainty::Certain.with_name(tn);
            }
            let mut fk = make_decl(
                stmt_idx,
                tctx.session.current_section,
                placement(tctx, false),
                SqlDeclKind::ForeignKey,
                DeclOp::Create,
                cname,
                table_id,
                cspan,
                stmt_span,
                cert,
            );
            fk.own_columns = find_child_kind(ch, "column_list")
                .map_or_else(|| vec![col_ref.clone()], |cl| collect_column_list(tctx, cl));
            fk.target_name = target_name;
            fk.target_columns = target_columns;
            tctx.build.push_decl(fk);
            continue;
        }

        let kind = if has_direct_child_kind(ch, "PRIMARY") {
            Some(SqlDeclKind::PrimaryKey)
        } else if has_direct_child_kind(ch, "UNIQUE") {
            Some(SqlDeclKind::UniqueKey)
        } else if has_direct_child_kind(ch, "CHECK") {
            Some(SqlDeclKind::CheckConstraint)
        } else {
            None
        };

        if let Some(k) = kind {
            let cname = direct_cname.or_else(|| pending_cname.take());
            let cert = cname
                .as_ref()
                .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
            let mut d = make_decl(
                stmt_idx,
                tctx.session.current_section,
                placement(tctx, false),
                k,
                DeclOp::Create,
                cname,
                table_id,
                cspan,
                stmt_span,
                cert,
            );
            // `b int CONSTRAINT pk PRIMARY KEY (a, b)`: the constraint names its own
            // column list, which is not just the column it follows.
            d.own_columns = find_child_kind(ch, "column_list")
                .map_or_else(|| vec![col_ref.clone()], |cl| collect_column_list(tctx, cl));
            tctx.build.push_decl(d);
            continue;
        }

        if has_direct_child_kind(ch, "default") {
            pending_cname = None;
        } else if has_direct_child_kind(ch, "CONSTRAINT") && direct_cname.is_some() {
            pending_cname = direct_cname;
        }
    }
}

fn parse_references_clause(
    tctx: &TsqlCtx<'_, '_, '_>,
    ref_node: Node<'_>,
) -> (Option<SqlName>, Vec<ColumnRef>) {
    let target_name =
        nonempty_field(ref_node, "table").and_then(|n| try_parse_tsql_object_name(tctx, n));
    let target_columns = find_child_kind(ref_node, "column_list")
        .map(|cl| collect_column_list(tctx, cl))
        .unwrap_or_default();
    (target_name, target_columns)
}

fn collect_column_list(tctx: &TsqlCtx<'_, '_, '_>, cl: Node<'_>) -> Vec<ColumnRef> {
    let mut cols = Vec::new();
    let mut cursor = cl.walk();
    for ch in cl.named_children(&mut cursor) {
        if matches!(ch.kind(), "id_" | "identifier") {
            let seg = tctx.segment_from_node(ch);
            cols.push(ColumnRef {
                span: seg.span(),
                name: seg,
            });
        }
    }
    cols
}

fn extract_table_constraint(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    table_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let cname = nonempty_field(node, "name").and_then(|n| try_parse_tsql_object_name(tctx, n));
    let cspan = tctx.span_for_node(node);
    let own_columns = find_child_kind(node, "column_list")
        .map(|cl| collect_column_list(tctx, cl))
        .unwrap_or_default();

    if let Some(ref_node) = find_child_kind(node, "references_clause") {
        let (target_name, target_columns) = parse_references_clause(tctx, ref_node);
        let mut cert = cname
            .as_ref()
            .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
        if matches!(cert, Certainty::Certain)
            && let Some(ref tn) = target_name
        {
            cert = Certainty::Certain.with_name(tn);
        }
        let mut fk = make_decl(
            stmt_idx,
            tctx.session.current_section,
            placement(tctx, false),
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
        tctx.build.push_decl(fk);
        return true;
    }

    let kind = if has_direct_child_kind(node, "PRIMARY") {
        Some(SqlDeclKind::PrimaryKey)
    } else if has_direct_child_kind(node, "UNIQUE") {
        Some(SqlDeclKind::UniqueKey)
    } else if has_direct_child_kind(node, "CHECK") {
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
            tctx.session.current_section,
            placement(tctx, false),
            k,
            DeclOp::Create,
            cname,
            table_id,
            cspan,
            stmt_span,
            cert,
        );
        d.own_columns = own_columns;
        tctx.build.push_decl(d);
        return true;
    }
    false
}

fn extract_inline_index_def(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let idx_name = nonempty_field(node, "name").and_then(|n| try_parse_tsql_object_name(tctx, n));
    let own_columns = find_child_kind(node, "column_list")
        .map(|cl| collect_column_list(tctx, cl))
        .unwrap_or_default();
    let cert = idx_name
        .as_ref()
        .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
    let cspan = tctx.span_for_node(node);
    let mut d = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Index,
        DeclOp::Create,
        idx_name,
        table_id,
        cspan,
        stmt_span,
        cert,
    );
    d.own_columns = own_columns;
    d.target_name = table_name.cloned();
    tctx.build.push_decl(d);
}

fn extract_create_view(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    let own_columns = find_child_kind(node, "column_list")
        .map(|cl| collect_column_list(tctx, cl))
        .unwrap_or_default();
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::View,
        module_op(node),
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    );
    decl.own_columns = own_columns;
    tctx.build.push_decl(decl);
    true
}

fn collect_routine_params(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> Vec<RoutineParam> {
    let mut params = Vec::new();
    let mut cursor = node.walk();
    for ch in node.named_children(&mut cursor) {
        if ch.kind() == "parameter"
            && let Some(name_node) = ch.child_by_field_name("name")
        {
            let seg = tctx.segment_from_node(name_node);
            let name_part = match seg {
                NameSegment::Identifier(part) => Some(part),
                _ => None,
            };
            let data_type = ch
                .child_by_field_name("type")
                .map_or_else(String::new, |t| {
                    normalize_type_text(tctx.original_node_text(t))
                });
            let mode = if has_direct_child_kind(ch, "OUTPUT") || has_direct_child_kind(ch, "OUT") {
                ParamMode::InOut
            } else {
                ParamMode::In
            };
            let has_default =
                ch.child_by_field_name("default").is_some() || has_direct_child_kind(ch, "=");
            params.push(RoutineParam {
                name: name_part,
                data_type,
                mode,
                has_default,
                is_variadic: false,
                span: tctx.span_for_node(ch),
            });
        }
    }
    params
}

fn run_routine_body(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    scope: EnclosingScope,
    body: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
    decl_id: Option<u32>,
) {
    let prev_scope = tctx.scope_idx;
    let prev_jump = tctx.after_jump;
    let prev_batch_cond_start = tctx.batch_cond_start.take();
    let prev_flags = tctx.flags;
    let prev_err_vars = std::mem::take(&mut tctx.error_vars);
    let prev_noexec = *tctx.session.tsql_noexec;
    let prev_tx = std::mem::take(tctx.session.tsql_tx);
    let prev_cond = tctx.session.tsql_cond_start.take();
    let prev_use_count = tctx.saw_use_count;
    let prev_ctx = tctx.session.current_context.clone();
    tctx.scope_idx = tctx.build.intern_scope(scope);
    tctx.after_jump = TsqlFlowSkip::None;
    tctx.flags.set(TSQL_FLAG_IN_GUARD_IF, false);
    tctx.flags.set(TSQL_FLAG_IN_CATCH, false);
    tctx.flags.set(TSQL_FLAG_IN_ERROR_GUARD, false);
    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, false);
    *tctx.session.tsql_noexec = TsqlFlowSkip::None;
    let body_ok = walk_routine_body(tctx, body, stmt_idx, stmt_span);
    tctx.scope_idx = prev_scope;
    tctx.after_jump = prev_jump;
    tctx.batch_cond_start = prev_batch_cond_start;
    tctx.flags = prev_flags;
    tctx.error_vars = prev_err_vars;
    *tctx.session.tsql_noexec = prev_noexec;
    *tctx.session.tsql_tx = prev_tx;
    *tctx.session.tsql_cond_start = prev_cond;
    tctx.saw_use_count = prev_use_count;
    *tctx.session.current_context = prev_ctx;
    if !body_ok && let Some(pid) = decl_id {
        mark_decl_unsupported(tctx, pid);
    }
}

fn extract_create_procedure(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let params = collect_routine_params(tctx, node);
    let param_types: Vec<String> = params.iter().map(|p| p.data_type.clone()).collect();
    let span = tctx.span_for_node(name_node);
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Procedure,
        module_op(node),
        Some(name.clone()),
        None,
        span,
        stmt_span,
        cert,
    );
    decl.params = params;
    let decl_id = tctx.build.push_decl(decl);

    if let Some(body) = node.child_by_field_name("body") {
        run_routine_body(
            tctx,
            EnclosingScope::Procedure(Box::new(RoutineKey { name, param_types })),
            body,
            stmt_idx,
            stmt_span,
            decl_id,
        );
    }
    true
}

fn mark_decl_unsupported(tctx: &mut TsqlCtx<'_, '_, '_>, decl_id: u32) {
    if let Some(d) = tctx
        .build
        .result
        .declarations
        .iter_mut()
        .rev()
        .find(|d| d.id == decl_id)
        && matches!(d.certainty, Certainty::Certain)
    {
        d.certainty = Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct);
    }
}

fn extract_create_function(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let params = collect_routine_params(tctx, node);
    let param_types: Vec<String> = params.iter().map(|p| p.data_type.clone()).collect();
    let return_type = node
        .child_by_field_name("return_type")
        .map(|t| normalize_type_text(tctx.original_node_text(t)));
    let span = tctx.span_for_node(name_node);
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Function,
        module_op(node),
        Some(name.clone()),
        None,
        span,
        stmt_span,
        cert,
    );
    decl.params = params;
    decl.return_type = return_type;
    let decl_id = tctx.build.push_decl(decl);

    if let Some(body) = node.child_by_field_name("body") {
        run_routine_body(
            tctx,
            EnclosingScope::Function(Box::new(RoutineKey { name, param_types })),
            body,
            stmt_idx,
            stmt_span,
            decl_id,
        );
    }
    true
}

fn extract_create_trigger(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let Some(table) =
        nonempty_field(node, "table").and_then(|n| try_parse_tsql_object_name(tctx, n))
    else {
        return false;
    };
    let timing = if has_direct_child_kind(node, "INSTEAD") {
        TriggerTiming::InsteadOf
    } else {
        TriggerTiming::After
    };
    let body_node = node.child_by_field_name("body");
    let body_id = body_node.map(|b| b.id());
    let mut events = Vec::new();
    // One cursor, so each child's field name is read in O(1): `field_name_for_child`
    // walks from the first child, and comments between the events are children too.
    let mut ev_cursor = node.walk();
    if ev_cursor.goto_first_child() {
        loop {
            let ch = ev_cursor.node();
            if body_id.is_none_or(|bid| ch.id() != bid) {
                let is_event_field = ev_cursor.field_name() == Some("event");
                if is_event_field || matches!(ch.kind(), "INSERT" | "UPDATE" | "DELETE") {
                    match ch.kind() {
                        "INSERT" => push_trigger_event(&mut events, TriggerEvent::Insert),
                        "UPDATE" => push_trigger_event(&mut events, TriggerEvent::Update),
                        "DELETE" => push_trigger_event(&mut events, TriggerEvent::Delete),
                        _ if is_event_field => push_trigger_event(&mut events, TriggerEvent::Ddl),
                        _ => {}
                    }
                }
            }
            if !ev_cursor.goto_next_sibling() {
                break;
            }
        }
    }
    let cert = Certainty::Certain.with_name(&name).with_name(&table);
    let span = tctx.span_for_node(name_node);
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Trigger,
        module_op(node),
        Some(name.clone()),
        None,
        span,
        stmt_span,
        cert,
    );
    decl.target_name = Some(table.clone());
    decl.trigger_action = Some(Box::new(TriggerAction {
        target_table: table,
        timing,
        events,
        executes: None,
        executes_args: None,
    }));
    let decl_id = tctx.build.push_decl(decl);

    if let Some(body) = body_node {
        run_routine_body(
            tctx,
            EnclosingScope::Trigger(Box::new(name)),
            body,
            stmt_idx,
            stmt_span,
            decl_id,
        );
    }
    true
}

fn dispatch_routine_stmt(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    un: Node<'_>,
    outer_stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> bool {
    match un.kind() {
        "create_schema" => extract_create_schema(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_table" => extract_create_table(tctx, un, outer_stmt_idx, outer_stmt_span),
        "declare_statement" => {
            extract_declare_table_vars(tctx, un, outer_stmt_idx, outer_stmt_span)
        }
        "create_view" => extract_create_view(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_procedure" => extract_create_procedure(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_function" => extract_create_function(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_trigger" => extract_create_trigger(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_index" | "alter_index" => {
            extract_create_or_alter_index(tctx, un, outer_stmt_idx, outer_stmt_span)
        }
        "create_sequence" => extract_create_sequence(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_type" => extract_create_type(tctx, un, outer_stmt_idx, outer_stmt_span),
        "create_synonym" => extract_create_synonym(tctx, un, outer_stmt_idx, outer_stmt_span),
        "alter_table" => extract_alter_table(tctx, un, outer_stmt_idx, outer_stmt_span),
        "drop_statement" | "drop_index" => {
            extract_drop_statement(tctx, un, outer_stmt_idx, outer_stmt_span)
        }
        "truncate_statement" => {
            extract_truncate_statement(tctx, un, outer_stmt_idx, outer_stmt_span)
        }
        "execute_statement" => extract_execute_statement(tctx, un, outer_stmt_idx, outer_stmt_span),
        "insert_statement" => extract_insert_statement(tctx, un, outer_stmt_idx, outer_stmt_span),
        "set_statement" => extract_set_statement(tctx, un),
        "use_statement" => extract_use_statement_in_tree(tctx, un),
        "select_statement" | "select_statement_standalone" => {
            extract_select_into_table(tctx, un, outer_stmt_idx, outer_stmt_span)
        }
        other if is_tsql_no_fact_stmt(other) => true,
        _ => false,
    }
}

enum RoutineBodyItem<'a> {
    Visit(Node<'a>),
    RestoreWhile {
        saved_ctx: StatementContext,
        use_before: u32,
        saved_flags: TsqlFlowFlags,
    },
    MidIf {
        saved_ctx: StatementContext,
        jump_before: TsqlFlowSkip,
        saved_flags: TsqlFlowFlags,
    },
    EndIf {
        saved_ctx: StatementContext,
        use_before: u32,
        saved_flags: TsqlFlowFlags,
        has_alt: bool,
    },
    BeginCatch,
    EndCatch {
        saved_flags: TsqlFlowFlags,
    },
}

fn push_routine_block_children<'a>(stack: &mut Vec<RoutineBodyItem<'a>>, un: Node<'a>) {
    let is_atomic = un.kind() == "block_statement" && has_direct_child_kind(un, "ATOMIC");
    let mut cursor = un.walk();
    let children: Vec<Node<'a>> = un.named_children(&mut cursor).collect();
    for ch in children.into_iter().rev() {
        if is_atomic && matches!(ch.kind(), "string_lit" | "parenthesized_expression") {
            continue;
        }
        stack.push(RoutineBodyItem::Visit(ch));
    }
}

fn push_routine_try_children<'a>(
    tctx: &TsqlCtx<'_, '_, '_>,
    stack: &mut Vec<RoutineBodyItem<'a>>,
    un: Node<'a>,
) {
    let saved_flags = tctx.flags;
    let mut tc = un.walk();
    let parts: Vec<Node<'_>> = un.children(&mut tc).collect();
    let catch_byte = parts
        .iter()
        .find(|p| p.kind() == "CATCH")
        .map(|p| byte_bounds(*p).0);
    let mut try_nodes = Vec::new();
    let mut catch_nodes = Vec::new();
    for p in parts {
        if !p.is_named() {
            continue;
        }
        if catch_byte.is_some_and(|cb| byte_bounds(p).0 >= cb) {
            catch_nodes.push(p);
        } else {
            try_nodes.push(p);
        }
    }
    if catch_byte.is_some() {
        stack.push(RoutineBodyItem::EndCatch { saved_flags });
        for p in catch_nodes.into_iter().rev() {
            stack.push(RoutineBodyItem::Visit(p));
        }
        stack.push(RoutineBodyItem::BeginCatch);
    }
    for p in try_nodes.into_iter().rev() {
        stack.push(RoutineBodyItem::Visit(p));
    }
}

fn push_routine_if_children<'a>(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    stack: &mut Vec<RoutineBodyItem<'a>>,
    un: Node<'a>,
) {
    let saved_ctx = tctx.session.current_context.clone();
    let saved_flags = tctx.flags;
    let use_before = tctx.saw_use_count;
    let jump_before = tctx.after_jump;
    let is_guard = is_tsql_guard_condition(tctx, un);
    let is_err_guard = is_tsql_error_or_xact_guard(tctx, un);
    let alt_node = un
        .child_by_field_name("alternative")
        .or_else(|| un.child_by_field_name("else"));
    let has_alt = alt_node.is_some();
    tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
    tctx.flags.set(
        TSQL_FLAG_IN_GUARD_IF,
        saved_flags.has(TSQL_FLAG_IN_GUARD_IF) || is_guard,
    );
    tctx.flags.set(
        TSQL_FLAG_IN_ERROR_GUARD,
        saved_flags.has(TSQL_FLAG_IN_ERROR_GUARD) || is_err_guard,
    );
    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, false);
    stack.push(RoutineBodyItem::EndIf {
        saved_ctx: saved_ctx.clone(),
        use_before,
        saved_flags,
        has_alt,
    });
    if let Some(alt) = alt_node {
        stack.push(RoutineBodyItem::Visit(alt));
    }
    stack.push(RoutineBodyItem::MidIf {
        saved_ctx,
        jump_before,
        saved_flags,
    });
    if let Some(cons) = un.child_by_field_name("consequence") {
        stack.push(RoutineBodyItem::Visit(cons));
    }
}

fn restore_routine_cond_scope(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    saved_ctx: StatementContext,
    use_before: u32,
    saved_flags: TsqlFlowFlags,
) {
    if tctx.saw_use_count > use_before {
        mark_context_unknown(tctx.session.current_context);
    } else {
        *tctx.session.current_context = saved_ctx;
    }
    tctx.flags = saved_flags;
}

fn apply_routine_control_item(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    item: RoutineBodyItem<'_>,
    if_jumps: &mut Vec<TsqlFlowSkip>,
    if_closed: &mut Vec<bool>,
    catch_ctxs: &mut Vec<(StatementContext, u32, TsqlFlowSkip)>,
) {
    match item {
        RoutineBodyItem::RestoreWhile {
            saved_ctx,
            use_before,
            saved_flags,
        } => restore_routine_cond_scope(tctx, saved_ctx, use_before, saved_flags),
        RoutineBodyItem::EndIf {
            saved_ctx,
            use_before,
            saved_flags,
            has_alt,
        } => {
            if let Some(jump_cons) = if_jumps.pop() {
                tctx.after_jump = tctx.after_jump.max(jump_cons);
            }
            let cons_closed = if_closed.pop().unwrap_or(false);
            let alt_closed = has_alt && tctx.flags.has(TSQL_FLAG_BRANCH_CLOSED_TX);
            restore_routine_cond_scope(tctx, saved_ctx, use_before, saved_flags);
            if cons_closed && alt_closed {
                if tctx.is_conditional() {
                    tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, true);
                } else {
                    close_one_tsql_tx_level(tctx);
                }
            }
        }
        RoutineBodyItem::MidIf {
            saved_ctx,
            jump_before,
            saved_flags,
        } => {
            if_jumps.push(tctx.after_jump);
            if_closed.push(tctx.flags.has(TSQL_FLAG_BRANCH_CLOSED_TX));
            *tctx.session.current_context = saved_ctx;
            tctx.after_jump = jump_before;
            tctx.flags.set(
                TSQL_FLAG_IN_GUARD_IF,
                saved_flags.has(TSQL_FLAG_IN_GUARD_IF),
            );
            tctx.flags.set(TSQL_FLAG_BRANCH_CLOSED_TX, false);
        }
        RoutineBodyItem::BeginCatch => {
            catch_ctxs.push((
                tctx.session.current_context.clone(),
                tctx.saw_use_count,
                tctx.after_jump,
            ));
            tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
            tctx.flags.set(TSQL_FLAG_IN_CATCH, true);
        }
        RoutineBodyItem::EndCatch { saved_flags } => {
            if let Some((saved_ctx, use_before, prev_jump)) = catch_ctxs.pop() {
                restore_routine_cond_scope(tctx, saved_ctx, use_before, saved_flags);
                tctx.after_jump = prev_jump;
            }
        }
        RoutineBodyItem::Visit(_) => {}
    }
}

fn walk_routine_body(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    outer_stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> bool {
    let mut supported = true;
    let mut if_jumps: Vec<TsqlFlowSkip> = Vec::new();
    let mut if_closed: Vec<bool> = Vec::new();
    let mut catch_ctxs: Vec<(StatementContext, u32, TsqlFlowSkip)> = Vec::new();
    let mut stack = vec![RoutineBodyItem::Visit(node)];
    while let Some(item) = stack.pop() {
        let cur = match item {
            RoutineBodyItem::Visit(n) => n,
            other => {
                apply_routine_control_item(
                    tctx,
                    other,
                    &mut if_jumps,
                    &mut if_closed,
                    &mut catch_ctxs,
                );
                continue;
            }
        };
        let un = unwrap_wrapper_node(cur);
        match un.kind() {
            "comment" | "line_comment" => {}
            "body" | "sql_clauses" | "block_statement" => {
                push_routine_block_children(&mut stack, un);
            }
            "while_statement" => {
                if let Some(body) = un.child_by_field_name("body") {
                    stack.push(RoutineBodyItem::RestoreWhile {
                        saved_ctx: tctx.session.current_context.clone(),
                        use_before: tctx.saw_use_count,
                        saved_flags: tctx.flags,
                    });
                    stack.push(RoutineBodyItem::Visit(body));
                    tctx.flags.set(TSQL_FLAG_CONDITIONAL, true);
                } else {
                    supported = false;
                }
            }
            "try_statement" => push_routine_try_children(tctx, &mut stack, un),
            "if_statement" => push_routine_if_children(tctx, &mut stack, un),
            "return_statement" | "goto_statement" => tctx.record_jump(),
            "transaction_statement" => handle_tsql_tx_control(tctx, un),
            _ => {
                let d0 = tctx.build.result.declarations.len();
                let desc0 = tctx.build.result.descriptions.len();
                let ok = dispatch_routine_stmt(tctx, un, outer_stmt_idx, outer_stmt_span);
                if tctx.build.result.declarations.len() > d0
                    || tctx.build.result.descriptions.len() > desc0
                {
                    record_stmt_decl_ctx(tctx);
                    if tctx.effective_skip() == TsqlFlowSkip::Uncertain {
                        tctx.build.mark_all_range_uncertain_unsupported(d0, desc0);
                    } else if tctx.session.tsql_tx.savepoints_overflowed {
                        tctx.build.mark_range_uncertain(
                            d0,
                            desc0,
                            UncertaintyReason::TruncatedByLimit,
                        );
                    }
                }
                supported &= ok;
            }
        }
    }
    supported
}

fn observe_tsql_select_var_assigns(tctx: &mut TsqlCtx<'_, '_, '_>, qspec: Node<'_>) {
    let Some(sel_list) = find_child_kind(qspec, "select_list") else {
        return;
    };
    let has_no_from = !has_direct_child_kind(qspec, "from_clause")
        && !has_direct_child_kind(qspec, "FROM")
        && qspec.child_by_field_name("from").is_none();
    let mut stack = vec![sel_list];
    let mut tokens: Vec<Node<'_>> = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.children(&mut cursor) {
            if matches!(ch.kind(), "comment" | "line_comment") {
                continue;
            }
            if ch.child_count() == 0 {
                tokens.push(ch);
            } else {
                stack.push(ch);
            }
        }
    }
    tokens.sort_by_key(|n| byte_bounds(*n).0);
    let mut depth = 0usize;
    let mut seg_start = 0usize;
    for idx in 0..=tokens.len() {
        let is_sep = if idx == tokens.len() {
            true
        } else {
            let rb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, tokens[idx]));
            if rb == b"(" {
                depth = depth.saturating_add(1);
                false
            } else if rb == b")" {
                depth = depth.saturating_sub(1);
                false
            } else {
                depth == 0 && rb == b","
            }
        };
        if !is_sep {
            continue;
        }
        if idx.saturating_sub(seg_start) >= 3 {
            let var_tok = tokens[seg_start];
            let op_tok = tokens[seg_start + 1];
            if var_tok.kind() == "LOCAL_ID_"
                && matches!(
                    AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, op_tok)),
                    b"=" | b"+=" | b"|="
                )
            {
                let seg: Vec<Node<'_>> = tokens
                    .iter()
                    .copied()
                    .skip(seg_start)
                    .take(idx.saturating_sub(seg_start))
                    .collect();
                observe_tsql_var_assign(tctx, var_tok, &seg, 2, has_no_from);
            }
        }
        seg_start = idx + 1;
    }
}

fn extract_select_into_table(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![node];
    while let Some(cur) = stack.pop() {
        if cur.kind() == "query_specification" {
            observe_tsql_select_var_assigns(tctx, cur);
            if let Some(into_node) = nonempty_field(cur, "into")
                && let Some(name) = try_parse_tsql_object_name(tctx, into_node)
            {
                let kind = if is_temp_table_name(&name) {
                    SqlDeclKind::TempTable
                } else {
                    SqlDeclKind::Table
                };
                let cert = Certainty::Certain.with_name(&name);
                let span = tctx.span_for_node(into_node);
                tctx.build.push_decl(make_decl(
                    stmt_idx,
                    tctx.session.current_section,
                    placement(tctx, false),
                    kind,
                    DeclOp::Create,
                    Some(name),
                    None,
                    span,
                    stmt_span,
                    cert,
                ));
            }
            continue;
        }
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if matches!(
                ch.kind(),
                "select_statement"
                    | "select_statement_standalone"
                    | "query_expression"
                    | "query_expression_body"
                    | "query_specification"
            ) {
                stack.push(ch);
            }
        }
    }
    true
}

fn is_unquoted_all_name(name: &SqlName) -> bool {
    name.server.is_none()
        && name.database.is_none()
        && name.schema.is_none()
        && matches!(
            &name.object,
            NameSegment::Identifier(part)
                if !part.quoted && bytes_eq_icase(AsRef::<[u8]>::as_ref(part.text.as_str()), b"all")
        )
}

fn extract_create_or_alter_index(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let op = if node.kind() == "alter_index" {
        DeclOp::Alter
    } else {
        DeclOp::Create
    };
    let name_node = nonempty_field(node, "name");
    let name = name_node.and_then(|n| try_parse_tsql_object_name(tctx, n));
    if op == DeclOp::Alter && name.as_ref().is_some_and(is_unquoted_all_name) {
        return true;
    }
    let table = nonempty_field(node, "table").and_then(|n| try_parse_tsql_object_name(tctx, n));
    let own_columns = find_child_kind(node, "column_list")
        .map(|cl| collect_column_list(tctx, cl))
        .unwrap_or_default();
    // A placeholder in the name or in the table makes the fact not certain.
    let cert = name
        .as_ref()
        .map_or(Certainty::Certain, |n| Certainty::Certain.with_name(n));
    let cert = table.as_ref().map_or(cert, |t| cert.with_name(t));
    let span = name_node.map_or(stmt_span, |n| tctx.span_for_node(n));
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Index,
        op,
        name,
        None,
        span,
        stmt_span,
        cert,
    );
    decl.target_name = table;
    decl.own_columns = own_columns;
    tctx.build.push_decl(decl);
    true
}

fn extract_create_sequence(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let op = if has_direct_child_kind(node, "ALTER") {
        DeclOp::Alter
    } else {
        DeclOp::Create
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Sequence,
        op,
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    ));
    true
}

fn extract_create_type(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    let type_id = tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Type,
        DeclOp::Create,
        Some(name.clone()),
        None,
        span,
        stmt_span,
        cert,
    ));
    extract_table_elements(
        tctx,
        node,
        Some(name_node.id()),
        Some(&name),
        type_id,
        stmt_idx,
        stmt_span,
    );
    true
}

fn extract_create_synonym(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let target = nonempty_field(node, "target").and_then(|n| try_parse_tsql_object_name(tctx, n));
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(name_node);
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Synonym,
        DeclOp::Create,
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    );
    decl.target_name = target;
    tctx.build.push_decl(decl);
    true
}

fn extract_alter_table(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(name_node) = nonempty_field(node, "name") else {
        return false;
    };
    let Some(table_name) = try_parse_tsql_object_name(tctx, name_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&table_name);
    let span = tctx.span_for_node(name_node);
    let cp = tctx.build.decl_checkpoint();
    let alter_id = tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Table,
        DeclOp::Alter,
        Some(table_name.clone()),
        None,
        span,
        stmt_span,
        cert,
    ));
    let before_children = tctx.build.result.declarations.len();

    let mut supported = true;
    let mut cursor = node.walk();
    for ch in node.named_children(&mut cursor) {
        if ch.id() == name_node.id() {
            continue;
        }
        let k = ch.kind();
        match k {
            "add_clause" => {
                supported &=
                    extract_alter_add_clause(tctx, ch, &table_name, alter_id, stmt_idx, stmt_span);
            }
            "drop_clause" => {
                if !extract_alter_drop_clause(tctx, ch, &table_name, alter_id, stmt_idx, stmt_span)
                {
                    supported = false;
                }
            }
            "alter_column_clause" => {
                if !extract_alter_column_clause(
                    tctx,
                    ch,
                    &table_name,
                    alter_id,
                    stmt_idx,
                    stmt_span,
                ) {
                    supported = false;
                }
            }
            _ if is_uppercase_kw_kind(k) || is_tsql_no_fact_clause(k) => {}
            _ => {
                supported = false;
            }
        }
    }
    let children_added = tctx.build.result.declarations.len() > before_children;
    if !children_added {
        tctx.build.rollback_decls(cp);
        return false;
    }
    if !supported && let Some(aid) = alter_id {
        mark_decl_unsupported(tctx, aid);
    }
    supported
}

fn extract_alter_add_clause(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    clause: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let mut stack = vec![clause];
    let mut nodes = Vec::new();
    let mut supported = true;
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            let k = ch.kind();
            match k {
                "column_definition" | "table_constraint" => nodes.push(ch),
                "table_element_list" | "add_item" => stack.push(ch),
                _ if is_uppercase_kw_kind(k) || is_tsql_no_fact_clause(k) => {}
                _ => {
                    supported = false;
                }
            }
        }
    }
    nodes.sort_by_key(|n| byte_bounds(*n).0);
    for ch in nodes {
        match ch.kind() {
            "column_definition" => {
                extract_column_def(
                    tctx,
                    ch,
                    Some(table_name),
                    ColumnEmitMode::Standalone(alter_id),
                    stmt_idx,
                    stmt_span,
                );
            }
            "table_constraint" => {
                supported &= extract_table_constraint(tctx, ch, alter_id, stmt_idx, stmt_span);
            }
            _ => {}
        }
    }
    supported
}

fn extract_alter_drop_clause(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    clause: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    #[derive(Clone, Copy, PartialEq, Eq)]
    enum DropItemKind {
        Column,
        Constraint,
    }

    let lines = tctx.build.lines;
    let mut mode = DropItemKind::Constraint;
    let mut if_exists = false;
    let mut all_ok = true;
    let mut cursor = clause.walk();
    for ch in clause.named_children(&mut cursor) {
        if ch.kind() != "drop_item" {
            continue;
        }
        if has_direct_child_kind(ch, "COLUMN") {
            mode = DropItemKind::Column;
            if_exists = has_direct_child_kind(ch, "IF") && has_direct_child_kind(ch, "EXISTS");
        } else if has_direct_child_kind(ch, "CONSTRAINT") {
            mode = DropItemKind::Constraint;
            if_exists = has_direct_child_kind(ch, "IF") && has_direct_child_kind(ch, "EXISTS");
        } else if has_direct_child_kind(ch, "IF") && has_direct_child_kind(ch, "EXISTS") {
            if_exists = true;
        }
        let Some(target) = nonempty_field(ch, "name") else {
            all_ok = false;
            continue;
        };
        let dspan = tctx.span_for_node(target);
        match mode {
            DropItemKind::Column => {
                let col_seg = tctx.segment_from_node(target);
                let full = SqlName {
                    server: table_name.server.clone(),
                    database: table_name.database.clone(),
                    schema: table_name.schema.clone(),
                    package: None,
                    object: table_name.object.clone(),
                    column: Some(col_seg),
                    db_link: None,
                    span: dspan,
                };
                let cert = Certainty::Certain.with_name(&full);
                tctx.build.push_decl(make_decl(
                    stmt_idx,
                    tctx.session.current_section,
                    placement(tctx, if_exists),
                    SqlDeclKind::Column,
                    DeclOp::Drop,
                    Some(full),
                    alter_id,
                    dspan,
                    stmt_span,
                    cert,
                ));
            }
            DropItemKind::Constraint => {
                let Some(cname) = try_parse_tsql_object_name(tctx, target) else {
                    all_ok = false;
                    continue;
                };
                let cert = Certainty::Certain.with_name(&cname);
                tctx.build.push_decl(make_decl(
                    stmt_idx,
                    tctx.session.current_section,
                    placement(tctx, if_exists),
                    SqlDeclKind::Constraint,
                    DeclOp::Drop,
                    Some(cname),
                    alter_id,
                    dspan,
                    stmt_span,
                    cert,
                ));
            }
        }
    }
    let _ = lines;
    all_ok
}

fn extract_alter_column_clause(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    clause: Node<'_>,
    table_name: &SqlName,
    alter_id: Option<u32>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let (col_node, data_type, nullable, has_default) =
        if let Some(col_def) = find_child_kind(clause, "column_definition") {
            let Some(cn) = nonempty_field(col_def, "name") else {
                return false;
            };
            let dt = col_def
                .child_by_field_name("type")
                .map(|t| normalize_type_text(tctx.original_node_text(t)));
            let (null_opt, has_def) = inspect_column_options_meta(col_def);
            (cn, dt, null_opt, has_def)
        } else if let Some(cn) = nonempty_field(clause, "name") {
            let dt = clause
                .child_by_field_name("type")
                .map(|t| normalize_type_text(tctx.original_node_text(t)));
            (cn, dt, None, false)
        } else {
            return false;
        };
    let col_seg = tctx.segment_from_node(col_node);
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
    let cert = Certainty::Certain.with_name(&full);
    let dspan = tctx.span_for_node(col_node);
    let mut d = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Column,
        DeclOp::Alter,
        Some(full),
        alter_id,
        dspan,
        stmt_span,
        cert,
    );
    d.data_type = data_type;
    d.nullable = nullable;
    d.has_default = has_default;
    tctx.build.push_decl(d);
    true
}

fn span_covering(first: &NameSegment, last: &NameSegment) -> SqlSpan {
    let fs = first.span();
    let ls = last.span();
    SqlSpan {
        start_byte: fs.start_byte,
        end_byte: ls.end_byte,
        start_line: fs.start_line,
        start_col: fs.start_col,
        end_line: ls.end_line,
        end_col: ls.end_col,
    }
}

fn split_legacy_table_index(name: SqlName) -> Option<(SqlName, SqlName)> {
    let tbl_obj = name.schema?;
    let first_seg = match name.server.as_ref().or(name.database.as_ref()) {
        Some(seg) => seg,
        None => &tbl_obj,
    };
    let tbl_span = span_covering(first_seg, &tbl_obj);
    let idx_span = name.object.span();
    let mut idx = SqlName::simple(name.object);
    idx.span = idx_span;
    let tbl = SqlName {
        server: None,
        database: name.server,
        schema: name.database,
        package: None,
        object: tbl_obj,
        column: None,
        db_link: None,
        span: tbl_span,
    };
    Some((idx, tbl))
}

fn has_drop_trigger_db_or_server_scope(node: Node<'_>) -> bool {
    let mut stack = vec![node];
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.children(&mut cursor) {
            let k = ch.kind();
            if matches!(k, "comment" | "line_comment" | "object_name" | "id_") {
                continue;
            }
            if matches!(k, "DATABASE" | "SERVER") {
                return true;
            }
            if ch.child_count() > 0 {
                stack.push(ch);
            }
        }
    }
    false
}

fn drop_stmt_kind(node: Node<'_>) -> Option<SqlDeclKind> {
    let mut kws = [""; 4];
    let mut len = 0usize;
    let mut cursor = node.walk();
    for ch in node.children(&mut cursor) {
        let k = ch.kind();
        if matches!(k, "comment" | "line_comment") {
            continue;
        }
        if ch.is_named() || k == "IF" || k == "EXISTS" {
            break;
        }
        if len == 0 && k == "DROP" {
            continue;
        }
        if len >= kws.len() {
            return None;
        }
        kws[len] = k;
        len += 1;
    }
    match (len, kws) {
        (1, ["TABLE", ..]) | (2, ["EXTERNAL", "TABLE", ..]) => Some(SqlDeclKind::Table),
        (1, ["VIEW", ..]) => Some(SqlDeclKind::View),
        (1, ["PROCEDURE" | "PROC", ..]) => Some(SqlDeclKind::Procedure),
        (1, ["FUNCTION", ..]) => Some(SqlDeclKind::Function),
        (1, ["TRIGGER", ..]) => {
            (!has_drop_trigger_db_or_server_scope(node)).then_some(SqlDeclKind::Trigger)
        }
        (1, ["SCHEMA", ..]) => Some(SqlDeclKind::Schema),
        (1, ["SEQUENCE", ..]) => Some(SqlDeclKind::Sequence),
        (1, ["SYNONYM", ..]) => Some(SqlDeclKind::Synonym),
        (1, ["TYPE", ..]) => Some(SqlDeclKind::Type),
        (1, ["INDEX", ..]) => Some(SqlDeclKind::Index),
        _ => None,
    }
}

fn push_drop_index_decl(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    idx_name: SqlName,
    table: Option<SqlName>,
    if_exists: bool,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) {
    let cert = Certainty::Certain.with_name(&idx_name);
    let dspan = idx_name.span;
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, if_exists),
        SqlDeclKind::Index,
        DeclOp::Drop,
        Some(idx_name),
        None,
        dspan,
        stmt_span,
        cert,
    );
    decl.target_name = table;
    tctx.build.push_decl(decl);
}

fn extract_drop_statement(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let if_exists = has_direct_child_kind(node, "IF") && has_direct_child_kind(node, "EXISTS");

    if node.kind() == "drop_index" {
        let name_node = nonempty_field(node, "name");
        let parsed_idx = name_node.and_then(|n| try_parse_tsql_object_name(tctx, n));
        let parsed_tbl =
            nonempty_field(node, "table").and_then(|n| try_parse_tsql_object_name(tctx, n));
        let Some(raw_idx) = parsed_idx else {
            return false;
        };
        let (idx_name, table) = if let Some(t) = parsed_tbl {
            (raw_idx, Some(t))
        } else {
            let Some((split_idx, split_tbl)) = split_legacy_table_index(raw_idx) else {
                return false;
            };
            (split_idx, Some(split_tbl))
        };
        push_drop_index_decl(tctx, idx_name, table, if_exists, stmt_idx, stmt_span);
        return true;
    }

    let Some(kind) = drop_stmt_kind(node) else {
        return false;
    };

    let mut supported = true;
    let mut emitted = false;
    let mut cursor = node.walk();
    for ch in node.named_children(&mut cursor) {
        if ch.kind() == "drop_index" {
            let ok = extract_drop_statement(tctx, ch, stmt_idx, stmt_span);
            supported &= ok;
            if ok {
                emitted = true;
            }
            continue;
        }
        if matches!(ch.kind(), "object_name" | "id_") {
            let Some(raw_name) = try_parse_tsql_object_name(tctx, ch) else {
                supported = false;
                continue;
            };
            if kind == SqlDeclKind::Index {
                let Some((idx_name, tbl)) = split_legacy_table_index(raw_name) else {
                    supported = false;
                    continue;
                };
                push_drop_index_decl(tctx, idx_name, Some(tbl), if_exists, stmt_idx, stmt_span);
                emitted = true;
                continue;
            }
            let decl_kind = if kind == SqlDeclKind::Table && is_temp_table_name(&raw_name) {
                SqlDeclKind::TempTable
            } else {
                kind
            };
            let cert = Certainty::Certain.with_name(&raw_name);
            let dspan = tctx.span_for_node(ch);
            tctx.build.push_decl(make_decl(
                stmt_idx,
                tctx.session.current_section,
                placement(tctx, if_exists),
                decl_kind,
                DeclOp::Drop,
                Some(raw_name),
                None,
                dspan,
                stmt_span,
                cert,
            ));
            emitted = true;
        }
    }
    supported && emitted
}

fn extract_truncate_statement(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some(tbl_node) = nonempty_field(node, "table") else {
        return false;
    };
    let Some(name) = try_parse_tsql_object_name(tctx, tbl_node) else {
        return false;
    };
    let cert = Certainty::Certain.with_name(&name);
    let span = tctx.span_for_node(tbl_node);
    tctx.build.push_decl(make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        SqlDeclKind::Table,
        DeclOp::Truncate,
        Some(name),
        None,
        span,
        stmt_span,
        cert,
    ));
    true
}

fn extract_execute_statement(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> bool {
    let Some(body) = find_child_kind(node, "execute_body") else {
        return false;
    };
    extract_execute_body(tctx, node, body, stmt_idx, outer_stmt_span)
}

fn find_execute_proc_node<'a>(stmt_node: Node<'a>, body: Node<'a>) -> Option<Node<'a>> {
    nonempty_field(stmt_node, "procedure")
        .or_else(|| nonempty_field(body, "procedure"))
        .or_else(|| find_child_kind(body, "func_proc_name_server_database_schema"))
        .or_else(|| find_child_kind(body, "func_proc_name_database_schema"))
        .or_else(|| find_child_kind(body, "func_proc_name_schema"))
        .or_else(|| find_child_kind(body, "object_name"))
        .or_else(|| {
            if has_exec_paren_expr(body) {
                return None;
            }
            let ret_id = stmt_node
                .child_by_field_name("return_status")
                .or_else(|| body.child_by_field_name("return_status"))
                .map(|n| n.id());
            let mut cursor = body.walk();
            for ch in body.named_children(&mut cursor) {
                if ret_id.is_some_and(|id| id == ch.id()) {
                    continue;
                }
                if matches!(ch.kind(), "id_" | "identifier" | "delimited_name") {
                    let (s, e) = byte_bounds(ch);
                    if e > s {
                        return Some(ch);
                    }
                }
            }
            None
        })
}

fn is_tsql_unsupported_exec_proc(b: &[u8]) -> bool {
    bytes_eq_icase(b, b"sp_addtype")
        || bytes_eq_icase(b, b"sp_droptype")
        || bytes_eq_icase(b, b"sp_dropindex")
        || bytes_eq_icase(b, b"sp_changeobjectowner")
        || bytes_eq_icase(b, b"sp_bindrule")
        || bytes_eq_icase(b, b"sp_unbindrule")
        || bytes_eq_icase(b, b"sp_bindefault")
        || bytes_eq_icase(b, b"sp_unbindefault")
}

fn push_tsql_exec_dynamic_site(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    form: DynamicSqlForm,
    stmt_node: Node<'_>,
    stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) {
    let exec_span = node_span_no_semi(tctx, stmt_node);
    tctx.build.push_dynamic_sql(DynamicSqlSite {
        statement_idx: stmt_idx,
        migration_section: tctx.session.current_section,
        scope_idx: tctx.scope_idx,
        form,
        span: exec_span,
        statement_span: outer_stmt_span,
    });
}

fn extract_execute_body(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    stmt_node: Node<'_>,
    body: Node<'_>,
    stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> bool {
    let linked = body.child_by_field_name("linkedServer").is_some()
        || has_direct_child_kind(stmt_node, "AT")
        || has_direct_child_kind(body, "AT");
    let has_exec_opt = find_child_kind(stmt_node, "execute_option").is_some()
        || find_child_kind(body, "execute_option").is_some()
        || has_direct_child_kind(stmt_node, "AS")
        || has_direct_child_kind(body, "AS");
    if let Some(pn) = find_execute_proc_node(stmt_node, body) {
        let Some(proc_name) = try_parse_tsql_object_name(tctx, pn) else {
            return false;
        };
        if let NameSegment::Identifier(ref id_part) = proc_name.object {
            let b = AsRef::<[u8]>::as_ref(id_part.text.as_str());
            if bytes_eq_icase(b, b"sp_addextendedproperty")
                || bytes_eq_icase(b, b"sp_updateextendedproperty")
            {
                if linked {
                    return false;
                }
                return emit_extended_property_description(
                    tctx,
                    body,
                    &proc_name,
                    stmt_idx,
                    outer_stmt_span,
                );
            }
            if bytes_eq_icase(b, b"sp_rename") {
                if linked {
                    return false;
                }
                return emit_sp_rename_decl(tctx, body, &proc_name, stmt_idx, outer_stmt_span);
            }
            if is_tsql_unsupported_exec_proc(b) {
                return false;
            }
            if bytes_eq_icase(b, b"sp_msforeachdb") || bytes_eq_icase(b, b"sp_msforeachtable") {
                if linked {
                    return false;
                }
                push_tsql_exec_dynamic_site(
                    tctx,
                    DynamicSqlForm::ExecString,
                    stmt_node,
                    stmt_idx,
                    outer_stmt_span,
                );
                return true;
            }
            if bytes_eq_icase(b, b"sp_executesql") {
                let remote_or_other_db =
                    linked || proc_name.server.is_some() || proc_name.database.is_some();
                if !remote_or_other_db
                    && !has_exec_opt
                    && let Some(lit_node) = find_sp_executesql_pure_literal(tctx, body)
                    && let Some(all_supported) =
                        try_parse_embedded_literal_sql(tctx, lit_node, stmt_idx, outer_stmt_span)
                {
                    return all_supported;
                }
                let exec_span = node_span_no_semi(tctx, stmt_node);
                tctx.build.push_dynamic_sql(DynamicSqlSite {
                    statement_idx: stmt_idx,
                    migration_section: tctx.session.current_section,
                    scope_idx: tctx.scope_idx,
                    form: DynamicSqlForm::SpExecuteSql,
                    span: exec_span,
                    statement_span: outer_stmt_span,
                });
                return true;
            }
        }
    } else if has_exec_paren_expr(body)
        || find_child_kind(body, "execute_var_string").is_some()
        || find_child_kind(body, "LOCAL_ID_").is_some()
    {
        if !linked
            && !has_exec_opt
            && let Some(lit_node) = find_exec_paren_pure_literal(body)
            && let Some(all_supported) =
                try_parse_embedded_literal_sql(tctx, lit_node, stmt_idx, outer_stmt_span)
        {
            return all_supported;
        }
        let exec_span = node_span_no_semi(tctx, stmt_node);
        tctx.build.push_dynamic_sql(DynamicSqlSite {
            statement_idx: stmt_idx,
            migration_section: tctx.session.current_section,
            scope_idx: tctx.scope_idx,
            form: DynamicSqlForm::ExecString,
            span: exec_span,
            statement_span: outer_stmt_span,
        });
    }
    true
}

fn collect_exec_args(node: Node<'_>) -> Vec<Node<'_>> {
    let mut stack = vec![node];
    let mut items = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            if matches!(
                ch.kind(),
                "execute_statement_arg_named" | "execute_statement_arg_unnamed"
            ) {
                items.push(ch);
            } else if ch.kind() == "execute_statement_arg" {
                stack.push(ch);
            }
        }
    }
    items.sort_by_key(|n| byte_bounds(*n).0);
    items
}

fn extract_pure_string_lit_node(node: Node<'_>) -> Option<Node<'_>> {
    if node.kind() == "string_lit" {
        return Some(node);
    }
    if !matches!(
        node.kind(),
        "execute_parameter"
            | "constant"
            | "execute_var_string"
            | "execute_statement_arg"
            | "execute_statement_arg_unnamed"
    ) {
        return None;
    }
    let mut cur = node.walk();
    let named: Vec<Node<'_>> = node.named_children(&mut cur).collect();
    let [only] = named.as_slice() else {
        return None;
    };
    if node.kind() == "execute_var_string" && node.child_count() != 1 {
        return None;
    }
    extract_pure_string_lit_node(*only)
}

fn find_sp_executesql_pure_literal<'a>(
    tctx: &TsqlCtx<'_, '_, '_>,
    body: Node<'a>,
) -> Option<Node<'a>> {
    let items = collect_exec_args(body);
    let mut pos0_val: Option<Node<'a>> = None;
    for item in items {
        if item.kind() == "execute_statement_arg_named" {
            if let (Some(k), Some(v)) = (
                item.child_by_field_name("name"),
                item.child_by_field_name("value"),
            ) {
                let kb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, k));
                if bytes_eq_icase(kb, b"@stmt") || bytes_eq_icase(kb, b"@statement") {
                    return extract_pure_string_lit_node(v);
                }
            }
        } else if pos0_val.is_none() {
            pos0_val = Some(match item.child_by_field_name("value") {
                Some(v) => v,
                None => item,
            });
        }
    }
    pos0_val.and_then(extract_pure_string_lit_node)
}

fn find_exec_paren_pure_literal(body: Node<'_>) -> Option<Node<'_>> {
    if !has_exec_paren_expr(body) {
        return None;
    }
    let mut cur = body.walk();
    let named: Vec<Node<'_>> = body
        .named_children(&mut cur)
        .filter(|ch| !matches!(ch.kind(), "comment" | "line_comment"))
        .collect();
    let [only] = named.as_slice() else {
        return None;
    };
    extract_pure_string_lit_node(*only)
}

fn embedded_tree_has_use_statement(root: Node<'_>) -> bool {
    let mut stack = vec![root];
    while let Some(cur) = stack.pop() {
        if cur.kind() == "use_statement" {
            return true;
        }
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            stack.push(ch);
        }
    }
    false
}

fn try_parse_embedded_literal_sql(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    lit_node: Node<'_>,
    outer_stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> Option<bool> {
    if tctx.dyn_depth >= MAX_DYNAMIC_SQL_DEPTH || tctx.build.is_timed_out() {
        return None;
    }
    let raw = raw_node_text(tctx.chunk, lit_node);
    let (decoded, rel_map) = unescape_sql_string_literal_with_map(raw)?;
    if decoded.len() > tctx.build.limits.max_statement_bytes {
        tctx.build
            .result
            .record_limit_hit(LimitHit::MaxStatementBytes);
        return None;
    }
    let mut parser = Parser::new();
    if parser
        .set_language(&tree_sitter_tsql::LANGUAGE.into())
        .is_err()
    {
        return None;
    }
    let Ok(tree) = parse_tree_bounded(
        &mut parser,
        &decoded,
        tctx.build.limits.max_tree_depth,
        tctx.build.deadline,
    ) else {
        return None;
    };
    let root = tree.root_node();
    if node_has_error_or_missing(root) || embedded_tree_has_use_statement(root) {
        return None;
    }
    let child_map = tctx.build_child_map(lit_node, &rel_map);
    let mut local_ctx = tctx.session.current_context.clone();
    let mut local_qi_off = *tctx.session.tsql_quoted_identifier_off;
    let mut local_noexec = *tctx.session.tsql_noexec;
    let mut local_tx = TsqlTxState::default();
    let mut local_cond_start = None;
    let mut local_session = ParseSession {
        dialect: tctx.session.dialect,
        current_context: &mut local_ctx,
        current_section: tctx.session.current_section,
        tsql_quoted_identifier_off: &mut local_qi_off,
        tsql_noexec: &mut local_noexec,
        tsql_tx: &mut local_tx,
        tsql_cond_start: &mut local_cond_start,
    };
    let mut child_ctx = TsqlCtx {
        build: tctx.build,
        session: &mut local_session,
        chunk: &decoded,
        mapper: SpanMapper::Mapped {
            file_map: &child_map,
            orig_chunk: None,
        },
        flags: tctx.flags,
        after_jump: tctx.after_jump,
        batch_cond_start: None,
        error_vars: Vec::new(),
        scope_idx: tctx.scope_idx,
        dyn_depth: tctx.dyn_depth.saturating_add(1),
        saw_use_count: 0,
        stmt_decl_ctx_state: StmtDeclCtxState::None,
    };
    let ok = walk_embedded_tsql_root(&mut child_ctx, root, outer_stmt_idx, outer_stmt_span);
    let child_batch_cond = child_ctx.batch_cond_start.take();
    if has_truncating_limit(tctx.build) {
        for (d0, desc0) in [
            child_batch_cond,
            local_tx.outer_start.take(),
            local_cond_start.take(),
        ]
        .into_iter()
        .flatten()
        {
            tctx.build
                .mark_range_uncertain(d0, desc0, UncertaintyReason::TruncatedByLimit);
        }
    }
    ok
}

fn walk_embedded_tsql_root(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    root: Node<'_>,
    outer_stmt_idx: u32,
    outer_stmt_span: SqlSpan,
) -> Option<bool> {
    let mut stack = vec![root];
    let mut leaves = Vec::new();
    while let Some(cur) = stack.pop() {
        let mut c = cur.walk();
        for ch in cur.named_children(&mut c) {
            let un = unwrap_wrapper_node(ch);
            if matches!(
                un.kind(),
                "tsql_file" | "batch" | "sql_clauses" | "execute_body_batch"
            ) {
                stack.push(un);
            } else if !matches!(un.kind(), "go_statement" | "comment" | "line_comment") {
                leaves.push(un);
            }
        }
    }
    if leaves.is_empty() {
        return None;
    }
    leaves.sort_by_key(|n| byte_bounds(*n).0);
    let mut all_supported = true;
    for leaf in leaves {
        all_supported &= extract_statement_tree_facts(tctx, leaf, outer_stmt_idx, outer_stmt_span);
    }
    Some(all_supported)
}

fn has_exec_paren_expr(node: Node<'_>) -> bool {
    let mut cursor = node.walk();
    for ch in node.children(&mut cursor) {
        if !ch.is_named() && ch.kind() == "(" {
            return true;
        }
    }
    false
}

struct LiteralArgWithMap {
    decoded: String,
    map: Vec<usize>,
    node_start: usize,
}

fn decode_string_arg_with_map(
    tctx: &TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
) -> Option<LiteralArgWithMap> {
    let raw = raw_node_text(tctx.chunk, node);
    let (s, _) = byte_bounds(node);
    let (decoded, map) = unescape_sql_string_literal_with_map(raw)?;
    Some(LiteralArgWithMap {
        decoded,
        map,
        node_start: s,
    })
}

fn parse_sp_rename_dotted_segments(
    tctx: &TsqlCtx<'_, '_, '_>,
    lit: &LiteralArgWithMap,
) -> Option<Vec<NameSegment>> {
    let s = lit.decoded.as_str();
    let bytes = AsRef::<[u8]>::as_ref(s);
    let mut parts = Vec::new();
    let mut seg_start = 0usize;
    let mut i = 0usize;
    let mut delim_close: Option<u8> = None;
    let mut spans_ranges = Vec::new();
    while i < bytes.len() {
        let b = bytes[i];
        if let Some(close) = delim_close {
            if b == close {
                if bytes.get(i + 1).copied() == Some(close) {
                    i += 2;
                    continue;
                }
                delim_close = None;
            }
            i += 1;
            continue;
        }
        if matches!(b, b'[' | b'"') {
            delim_close = Some(if b == b'[' { b']' } else { b'"' });
            i += 1;
            continue;
        }
        if b == b'.' {
            spans_ranges.push((seg_start, i));
            seg_start = i + 1;
        }
        i += 1;
    }
    if delim_close.is_some() {
        return None;
    }
    spans_ranges.push((seg_start, bytes.len()));
    let lines = LineIndex::new(s);
    for (rs, re) in spans_ranges {
        let (ts, te) = trim_ascii_range(bytes, rs, re);
        if ts >= te {
            return None;
        }
        let (mut seg, consumed) = parse_name_segment(s, ts, te, &lines)?;
        if consumed != te {
            return None;
        }
        let raw_s = lit.node_start + *lit.map.get(ts)?;
        let raw_e = lit.node_start + *lit.map.get(te)?;
        let actual_span = tctx.span_for_range(raw_s, raw_e);
        match &mut seg {
            NameSegment::Identifier(part) => part.span = actual_span,
            NameSegment::Placeholder(ph) => ph.span = actual_span,
            NameSegment::Mixed {
                span, placeholders, ..
            } => {
                *span = actual_span;
                for ph in placeholders {
                    let Ok(ps) = usize::try_from(ph.span.start_byte) else {
                        return None;
                    };
                    let Ok(pe) = usize::try_from(ph.span.end_byte) else {
                        return None;
                    };
                    let prs = lit.node_start + *lit.map.get(ps)?;
                    let pre = lit.node_start + *lit.map.get(pe)?;
                    ph.span = tctx.span_for_range(prs, pre);
                }
            }
        }
        parts.push(seg);
    }
    (!parts.is_empty()).then_some(parts)
}

fn parse_sp_rename_new_name_segment(
    tctx: &TsqlCtx<'_, '_, '_>,
    lit: &LiteralArgWithMap,
) -> Option<NameSegment> {
    let s = lit.decoded.as_str();
    let bytes = AsRef::<[u8]>::as_ref(s);
    let (ts, te) = trim_ascii_range(bytes, 0, bytes.len());
    if ts >= te {
        return None;
    }
    let raw_s = lit.node_start + *lit.map.get(ts)?;
    let raw_e = lit.node_start + *lit.map.get(te)?;
    let actual_span = tctx.span_for_range(raw_s, raw_e);
    // The new name of `sp_rename` is the text of the string, not an identifier
    // to unquote: `'[b]'` names a column `[b]`. Such a name is not read.
    if matches!(bytes.get(ts), Some(b'[' | b'"')) {
        return None;
    }
    if let Some((mut seg, consumed)) = parse_name_segment(s, ts, te, &LineIndex::new(s))
        && consumed == te
    {
        match &mut seg {
            NameSegment::Identifier(part) => part.span = actual_span,
            NameSegment::Placeholder(ph) => ph.span = actual_span,
            NameSegment::Mixed {
                span, placeholders, ..
            } => {
                *span = actual_span;
                for ph in placeholders {
                    let ps = usize::try_from(ph.span.start_byte).ok()?;
                    let pe = usize::try_from(ph.span.end_byte).ok()?;
                    let prs = lit.node_start + *lit.map.get(ps)?;
                    let pre = lit.node_start + *lit.map.get(pe)?;
                    ph.span = tctx.span_for_range(prs, pre);
                }
            }
        }
        return Some(seg);
    }
    let trimmed = slice_bytes(bytes, ts, te);
    if trimmed
        .iter()
        .any(|b| matches!(b, b'.' | b'[' | b']' | b'"'))
    {
        return None;
    }
    Some(NameSegment::Identifier(NamePart {
        text: slice_str(s, ts, te).to_owned(),
        quoted: true,
        span: actual_span,
    }))
}

fn sql_name_from_segments(mut segs: Vec<NameSegment>, proc_name: &SqlName) -> Option<SqlName> {
    let object = segs.pop()?;
    let schema = segs.pop();
    let database = segs.pop().or_else(|| proc_name.database.clone());
    let server = segs.pop().or_else(|| proc_name.server.clone());
    let first_span = server
        .as_ref()
        .or(database.as_ref())
        .or(schema.as_ref())
        .map_or_else(|| object.span(), NameSegment::span);
    let full_span = SqlSpan {
        start_byte: first_span.start_byte,
        end_byte: object.span().end_byte,
        start_line: first_span.start_line,
        start_col: first_span.start_col,
        end_line: object.span().end_line,
        end_col: object.span().end_col,
    };
    Some(SqlName {
        server,
        database,
        schema,
        package: None,
        object,
        column: None,
        db_link: None,
        span: full_span,
    })
}

fn collect_sp_rename_args<'a>(
    tctx: &TsqlCtx<'_, '_, '_>,
    body: Node<'a>,
) -> Option<(Node<'a>, Node<'a>, Option<Node<'a>>)> {
    let mut obj_node: Option<Node<'a>> = None;
    let mut new_node: Option<Node<'a>> = None;
    let mut type_node: Option<Node<'a>> = None;
    let mut pos_idx = 0usize;
    for item in collect_exec_args(body) {
        if item.kind() == "execute_statement_arg_named" {
            let (Some(k), Some(v)) = (
                item.child_by_field_name("name"),
                item.child_by_field_name("value"),
            ) else {
                continue;
            };
            let kb = AsRef::<[u8]>::as_ref(raw_node_text(tctx.chunk, k));
            if bytes_eq_icase(kb, b"@objname") {
                obj_node = Some(v);
            } else if bytes_eq_icase(kb, b"@newname") {
                new_node = Some(v);
            } else if bytes_eq_icase(kb, b"@objtype") {
                type_node = Some(v);
            }
        } else if let Some(v) = item.child_by_field_name("value") {
            match pos_idx {
                0 => obj_node = Some(v),
                1 => new_node = Some(v),
                2 => type_node = Some(v),
                _ => {}
            }
            pos_idx += 1;
        }
    }
    Some((obj_node?, new_node?, type_node))
}

fn build_sp_rename_target(
    explicit_type: Option<&str>,
    mut obj_parts: Vec<NameSegment>,
    new_seg: NameSegment,
    proc_name: &SqlName,
) -> Option<(SqlDeclKind, SqlName, SqlName, Certainty, Option<SqlName>)> {
    let Some(ot_str) = explicit_type else {
        let obj_name = sql_name_from_segments(obj_parts, proc_name)?;
        let mut target_obj = obj_name.clone();
        let tgt_span = new_seg.span();
        target_obj.object = new_seg;
        target_obj.span = tgt_span;
        return Some((
            SqlDeclKind::Table,
            obj_name,
            target_obj,
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            None,
        ));
    };
    let type_bytes = AsRef::<[u8]>::as_ref(ot_str);
    let (ts, te) = trim_ascii_range(type_bytes, 0, type_bytes.len());
    let ot = slice_bytes(type_bytes, ts, te);
    if bytes_eq_icase(ot, b"column") {
        if obj_parts.len() < 2 {
            return None;
        }
        let col_seg = obj_parts.pop()?;
        let mut tbl = sql_name_from_segments(obj_parts, proc_name)?;
        let mut target_tbl = tbl.clone();
        let col_span = col_seg.span();
        tbl.column = Some(col_seg);
        tbl.span = col_span;
        let tgt_span = new_seg.span();
        target_tbl.column = Some(new_seg);
        target_tbl.span = tgt_span;
        let c = Certainty::Certain.with_name(&tbl).with_name(&target_tbl);
        Some((SqlDeclKind::Column, tbl, target_tbl, c, None))
    } else if bytes_eq_icase(ot, b"index") {
        if obj_parts.len() < 2 {
            return None;
        }
        let idx_seg = obj_parts.pop()?;
        let owner_table = sql_name_from_segments(obj_parts, proc_name)?;
        let old_idx = SqlName::simple(idx_seg);
        let target_idx = SqlName::simple(new_seg);
        let c = Certainty::Certain
            .with_name(&owner_table)
            .with_name(&old_idx)
            .with_name(&target_idx);
        Some((
            SqlDeclKind::Index,
            old_idx,
            target_idx,
            c,
            Some(owner_table),
        ))
    } else if bytes_eq_icase(ot, b"userdatatype") {
        let ty_name = sql_name_from_segments(obj_parts, proc_name)?;
        let mut target_ty = ty_name.clone();
        let tgt_span = new_seg.span();
        target_ty.object = new_seg;
        target_ty.span = tgt_span;
        let c = Certainty::Certain.with_name(&ty_name).with_name(&target_ty);
        Some((SqlDeclKind::Type, ty_name, target_ty, c, None))
    } else if bytes_eq_icase(ot, b"object") {
        let obj_name = sql_name_from_segments(obj_parts, proc_name)?;
        let mut target_obj = obj_name.clone();
        let tgt_span = new_seg.span();
        target_obj.object = new_seg;
        target_obj.span = tgt_span;
        Some((
            SqlDeclKind::Table,
            obj_name,
            target_obj,
            Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct),
            None,
        ))
    } else {
        None
    }
}

fn emit_sp_rename_decl(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    body: Node<'_>,
    proc_name: &SqlName,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some((on, nn, type_node)) = collect_sp_rename_args(tctx, body) else {
        return false;
    };
    let (Some(obj_lit), Some(new_lit)) = (
        decode_string_arg_with_map(tctx, on),
        decode_string_arg_with_map(tctx, nn),
    ) else {
        return false;
    };
    let explicit_type = match type_node {
        Some(tn) => {
            let Some((t_str, _)) = decode_string_arg(tctx, tn) else {
                return false;
            };
            Some(t_str)
        }
        None => None,
    };
    let Some(obj_parts) = parse_sp_rename_dotted_segments(tctx, &obj_lit) else {
        return false;
    };
    let Some(new_seg) = parse_sp_rename_new_name_segment(tctx, &new_lit) else {
        return false;
    };
    let Some((kind, old_name, target_name, cert, owner_table)) =
        build_sp_rename_target(explicit_type.as_deref(), obj_parts, new_seg, proc_name)
    else {
        return false;
    };

    let parent_id = owner_table.and_then(|tbl| {
        let tbl_cert = Certainty::Certain.with_name(&tbl);
        let tbl_span = tbl.span;
        tctx.build.push_decl(make_decl(
            stmt_idx,
            tctx.session.current_section,
            placement(tctx, false),
            SqlDeclKind::Table,
            DeclOp::Alter,
            Some(tbl),
            None,
            tbl_span,
            stmt_span,
            tbl_cert,
        ))
    });

    let span = old_name.span;
    let mut decl = make_decl(
        stmt_idx,
        tctx.session.current_section,
        placement(tctx, false),
        kind,
        DeclOp::Rename,
        Some(old_name),
        parent_id,
        span,
        stmt_span,
        cert,
    );
    decl.target_name = Some(target_name);
    tctx.build.push_decl(decl);
    true
}

#[derive(Default)]
struct ExtPropArgs {
    prop_name: Option<String>,
    value: Option<(String, SqlSpan)>,
    level0type: Option<String>,
    level0name: Option<(String, SqlSpan)>,
    level1type: Option<String>,
    level1name: Option<(String, SqlSpan)>,
    level2type: Option<String>,
    level2name: Option<(String, SqlSpan)>,
}

fn is_supported_ext_prop_l1_type(t: &str) -> bool {
    let b = AsRef::<[u8]>::as_ref(t);
    bytes_eq_icase(b, b"table")
        || bytes_eq_icase(b, b"view")
        || bytes_eq_icase(b, b"procedure")
        || bytes_eq_icase(b, b"function")
        || bytes_eq_icase(b, b"synonym")
        || bytes_eq_icase(b, b"sequence")
        || bytes_eq_icase(b, b"type")
}

fn collect_ext_prop_args(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> ExtPropArgs {
    let mut args = ExtPropArgs::default();
    let mut pos_idx = 0usize;
    for item in collect_exec_args(node) {
        if item.kind() == "execute_statement_arg_named" {
            let Some(k_node) = item.child_by_field_name("name") else {
                continue;
            };
            let Some(v_node) = item.child_by_field_name("value") else {
                continue;
            };
            let k_raw = raw_node_text(tctx.chunk, k_node);
            assign_ext_prop_field(tctx, &mut args, k_raw, v_node);
        } else {
            let Some(v_node) = item.child_by_field_name("value") else {
                continue;
            };
            let slot_name = match pos_idx {
                0 => "@name",
                1 => "@value",
                2 => "@level0type",
                3 => "@level0name",
                4 => "@level1type",
                5 => "@level1name",
                6 => "@level2type",
                7 => "@level2name",
                _ => "",
            };
            pos_idx += 1;
            assign_ext_prop_field(tctx, &mut args, slot_name, v_node);
        }
    }
    args
}

fn emit_schema_extended_property(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    args: ExtPropArgs,
    proc_name: &SqlName,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let Some((text, val_span)) = args.value else {
        return true;
    };
    let Some(l0_val) = args.level0name else {
        return false;
    };
    let schema_seg = segment_from_literal(tctx, &l0_val);
    let mut schema_obj = SqlName::simple(schema_seg);
    schema_obj.server.clone_from(&proc_name.server);
    schema_obj.database.clone_from(&proc_name.database);
    schema_obj.span = l0_val.1;
    let cert = Certainty::Certain.with_name(&schema_obj);
    tctx.build.push_desc(SqlDescription {
        statement_idx: stmt_idx,
        migration_section: tctx.session.current_section,
        target: DescriptionTarget::Object(schema_obj),
        text,
        span: val_span,
        statement_span: stmt_span,
        certainty: cert,
    });
    true
}

fn emit_extended_property_description(
    tctx: &mut TsqlCtx<'_, '_, '_>,
    node: Node<'_>,
    proc_name: &SqlName,
    stmt_idx: u32,
    stmt_span: SqlSpan,
) -> bool {
    let args = collect_ext_prop_args(tctx, node);

    if let Some(ref prop) = args.prop_name {
        if !bytes_eq_icase(AsRef::<[u8]>::as_ref(prop.as_str()), b"ms_description") {
            return true;
        }
    } else {
        return false;
    }

    if args.level1type.is_none()
        && args.level1name.is_none()
        && args.level2type.is_none()
        && args.level2name.is_none()
        && args
            .level0type
            .as_deref()
            .is_some_and(|t| bytes_eq_icase(AsRef::<[u8]>::as_ref(t), b"schema"))
    {
        return emit_schema_extended_property(tctx, args, proc_name, stmt_idx, stmt_span);
    }

    if !args
        .level1type
        .as_deref()
        .is_some_and(is_supported_ext_prop_l1_type)
    {
        return false;
    }

    let Some((text, val_span)) = args.value else {
        return true;
    };
    let Some(l0_val) = args.level0name else {
        return false;
    };
    if !args
        .level0type
        .as_deref()
        .is_some_and(|t| bytes_eq_icase(AsRef::<[u8]>::as_ref(t), b"schema"))
    {
        return false;
    }
    let schema_seg = Some(segment_from_literal(tctx, &l0_val));
    let Some((l1_str, l1_span)) = args.level1name else {
        return false;
    };
    let l1_seg = segment_from_literal(tctx, &(l1_str, l1_span));
    let base_table = SqlName {
        server: proc_name.server.clone(),
        database: proc_name.database.clone(),
        schema: schema_seg,
        package: None,
        object: l1_seg,
        column: None,
        db_link: None,
        span: l1_span,
    };

    let (target, cert) = match (args.level2type, args.level2name) {
        (None, None) => (
            DescriptionTarget::Object(base_table.clone()),
            Certainty::Certain.with_name(&base_table),
        ),
        (Some(l2t), Some(l2n))
            if bytes_eq_icase(AsRef::<[u8]>::as_ref(l2t.as_str()), b"column") =>
        {
            let col_seg = segment_from_literal(tctx, &l2n);
            let cert = Certainty::Certain
                .with_name(&base_table)
                .with_segment(&col_seg);
            (
                DescriptionTarget::Column {
                    table: base_table,
                    column: col_seg,
                },
                cert,
            )
        }
        _ => return false,
    };
    tctx.build.push_desc(SqlDescription {
        statement_idx: stmt_idx,
        migration_section: tctx.session.current_section,
        target,
        text,
        span: val_span,
        statement_span: stmt_span,
        certainty: cert,
    });
    true
}

fn assign_ext_prop_field(
    tctx: &TsqlCtx<'_, '_, '_>,
    args: &mut ExtPropArgs,
    key_raw: &str,
    val_node: Node<'_>,
) {
    let Some((decoded, span)) = decode_string_arg(tctx, val_node) else {
        return;
    };
    let kb = AsRef::<[u8]>::as_ref(key_raw);
    if bytes_eq_icase(kb, b"@name") {
        args.prop_name = Some(decoded);
    } else if bytes_eq_icase(kb, b"@value") {
        args.value = Some((decoded, span));
    } else if bytes_eq_icase(kb, b"@level0type") {
        args.level0type = Some(decoded);
    } else if bytes_eq_icase(kb, b"@level0name") {
        args.level0name = Some((decoded, span));
    } else if bytes_eq_icase(kb, b"@level1type") {
        args.level1type = Some(decoded);
    } else if bytes_eq_icase(kb, b"@level1name") {
        args.level1name = Some((decoded, span));
    } else if bytes_eq_icase(kb, b"@level2type") {
        args.level2type = Some(decoded);
    } else if bytes_eq_icase(kb, b"@level2name") {
        args.level2name = Some((decoded, span));
    }
}

fn decode_string_arg(tctx: &TsqlCtx<'_, '_, '_>, node: Node<'_>) -> Option<(String, SqlSpan)> {
    let raw = raw_node_text(tctx.chunk, node);
    let (s, _) = byte_bounds(node);
    let (decoded, rel_s, rel_e) = unescape_sql_string_literal(raw)?;
    let span = tctx.span_for_range(s + rel_s, s + rel_e);
    Some((decoded, span))
}

fn segment_from_literal(
    tctx: &TsqlCtx<'_, '_, '_>,
    (raw, inner_span): &(String, SqlSpan),
) -> NameSegment {
    let lines = tctx.build.lines;
    let abs_base = usize::try_from(inner_span.start_byte).unwrap_or(0);
    if let Some((seg, consumed)) = parse_name_segment(raw, 0, raw.len(), &LineIndex::new(raw))
        && consumed == raw.len()
    {
        return match seg {
            NameSegment::Identifier(_) => NameSegment::Identifier(NamePart {
                text: raw.clone(),
                quoted: false,
                span: *inner_span,
            }),
            NameSegment::Placeholder(mut ph) => {
                ph.span = *inner_span;
                NameSegment::Placeholder(ph)
            }
            NameSegment::Mixed {
                written,
                mut placeholders,
                ..
            } => {
                for ph in &mut placeholders {
                    let s = abs_base + usize::try_from(ph.span.start_byte).unwrap_or(0);
                    let e = abs_base + usize::try_from(ph.span.end_byte).unwrap_or(0);
                    ph.span = lines.span(s, e);
                }
                NameSegment::Mixed {
                    written,
                    placeholders,
                    span: *inner_span,
                }
            }
        };
    }
    NameSegment::Identifier(NamePart {
        text: raw.clone(),
        quoted: false,
        span: *inner_span,
    })
}

fn push_trigger_event(events: &mut Vec<TriggerEvent>, ev: TriggerEvent) {
    for &existing in &*events {
        if existing == ev {
            return;
        }
    }
    events.push(ev);
}

fn find_child_kind<'a>(node: Node<'a>, target_kind: &str) -> Option<Node<'a>> {
    let mut cursor = node.walk();
    node.named_children(&mut cursor)
        .find(|ch| ch.kind() == target_kind)
}

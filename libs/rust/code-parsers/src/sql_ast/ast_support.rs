//! Shared bounded AST parsing, result buffering, span translation, and name/literal helpers
//! used across the SQL AST dialect extractors (`tsql`, `postgres`, and the statement lexer).
//!
//! All text slicing routes through `super::splitter::slice_str`,
//! `super::splitter::slice_bytes`, and `crate::visit_support` so `ast_text_ratchet` stays at
//! zero new allowlist entries.

use super::model::{
    Certainty, ColumnDecl, DeclOp, DeclPlacement, DroppedCounts, DynamicSqlSite,
    ESTIMATE_DYNAMIC_SITE_BYTES, ESTIMATE_MARKER_BYTES, ESTIMATE_SKIPPED_BYTES,
    ESTIMATE_STMT_META_BYTES, ESTIMATE_UNREAD_DATA_BYTES, EnclosingScope, LimitHit,
    MigrationMarker, MigrationSection, NamePart, NameSegment, Placeholder, PlaceholderStyle,
    SkipReason, SkippedStatement, SqlDeclKind, SqlDeclaration, SqlDescription, SqlFileParseResult,
    SqlLimits, SqlName, SqlSpan, StatementContext, StatementMeta, UncertaintyReason,
    UnreadDataBlock, estimate_base_envelope_bytes, estimate_column_decl_bytes,
    estimate_context_bytes, estimate_decl_bytes, estimate_desc_bytes, estimate_scope_bytes,
};
use super::splitter::{LineIndex, lower_ascii, slice_bytes, slice_str, trim_ascii_range};
use crate::limits;
use crate::visit_support::{byte_bounds, raw_node_text};
use std::ops::ControlFlow;
use std::time::{Duration, Instant};
use tree_sitter::{Node, ParseOptions, Parser, Tree};

#[derive(Clone, Copy)]
pub(crate) enum ColumnEmitMode {
    Inline(Option<u32>),
    Standalone(Option<u32>),
}

impl ColumnEmitMode {
    pub(crate) const fn table_id(self) -> Option<u32> {
        match self {
            Self::Inline(id) | Self::Standalone(id) => id,
        }
    }
}

#[derive(Clone, Copy)]
pub(crate) struct StmtCheckpoint {
    statements_len: usize,
    declarations_len: usize,
    descriptions_len: usize,
    dynamic_sql_len: usize,
    skipped_len: usize,
    unread_data_len: usize,
    scopes_len: usize,
    contexts_len: usize,
    est_bytes: usize,
    next_decl_id: u32,
    dropped: DroppedCounts,
}

/// Mutable result accumulator enforcing per-file limits (`max_facts_per_file`, `max_result_bytes`,
/// `max_statements`, `max_parse_time_ms`) across statement cutting and AST extraction.
pub(crate) struct SqlBuildCtx<'a> {
    pub(crate) result: SqlFileParseResult,
    pub(crate) lines: &'a LineIndex,
    pub(crate) limits: SqlLimits,
    pub(crate) deadline: Option<Instant>,
    est_bytes: usize,
    next_decl_id: u32,
    stmt_limit_hit: Option<LimitHit>,
    budget_exhausted: bool,
    marked_decl_intervals: Vec<(usize, usize)>,
    marked_desc_intervals: Vec<(usize, usize)>,
}

impl<'a> SqlBuildCtx<'a> {
    pub(crate) fn new(
        result: SqlFileParseResult,
        lines: &'a LineIndex,
        limits: SqlLimits,
        started_at: Instant,
    ) -> Self {
        let est_bytes = estimate_base_envelope_bytes(result.file_path.len());
        let deadline = started_at.checked_add(Duration::from_millis(limits.max_parse_time_ms));
        Self {
            result,
            lines,
            limits,
            deadline,
            est_bytes,
            next_decl_id: 0,
            stmt_limit_hit: None,
            budget_exhausted: false,
            marked_decl_intervals: Vec::new(),
            marked_desc_intervals: Vec::new(),
        }
    }

    pub(crate) const fn is_budget_exhausted(&self) -> bool {
        self.budget_exhausted
    }

    pub(crate) fn drop_statement_due_to_budget(&mut self) {
        self.result.counts.seen = self.result.counts.seen.saturating_add(1);
        self.result.counts.not_read = self.result.counts.not_read.saturating_add(1);
        self.result.dropped.statements = self.result.dropped.statements.saturating_add(1);
    }

    pub(crate) fn begin_stmt(&mut self) -> StmtCheckpoint {
        self.stmt_limit_hit = None;
        StmtCheckpoint {
            statements_len: self.result.statements.len(),
            declarations_len: self.result.declarations.len(),
            descriptions_len: self.result.descriptions.len(),
            dynamic_sql_len: self.result.dynamic_sql.len(),
            skipped_len: self.result.skipped.len(),
            unread_data_len: self.result.unread_data.len(),
            scopes_len: self.result.scopes.len(),
            contexts_len: self.result.contexts.len(),
            est_bytes: self.est_bytes,
            next_decl_id: self.next_decl_id,
            dropped: self.result.dropped,
        }
    }

    pub(crate) const fn stmt_limit_hit(&self) -> Option<LimitHit> {
        self.stmt_limit_hit
    }

    pub(crate) fn rollback_stmt(&mut self, cp: StmtCheckpoint, limit: LimitHit) {
        self.result.statements.truncate(cp.statements_len);
        self.result.declarations.truncate(cp.declarations_len);
        self.result.descriptions.truncate(cp.descriptions_len);
        clamp_marked_intervals(&mut self.marked_decl_intervals, cp.declarations_len);
        clamp_marked_intervals(&mut self.marked_desc_intervals, cp.descriptions_len);
        self.result.dynamic_sql.truncate(cp.dynamic_sql_len);
        self.result.skipped.truncate(cp.skipped_len);
        self.result.unread_data.truncate(cp.unread_data_len);
        self.result.scopes.truncate(cp.scopes_len);
        self.result.contexts.truncate(cp.contexts_len);
        self.est_bytes = cp.est_bytes;
        self.next_decl_id = cp.next_decl_id;
        self.result.dropped = cp.dropped;
        self.result.dropped.statements = self.result.dropped.statements.saturating_add(1);
        self.result.counts.not_read = self.result.counts.not_read.saturating_add(1);
        self.result.record_limit_hit(limit);
        self.stmt_limit_hit = None;
        self.budget_exhausted = true;
    }

    pub(crate) fn is_timed_out(&mut self) -> bool {
        if self.deadline.is_some_and(|d| Instant::now() >= d) {
            self.result.record_limit_hit(LimitHit::MaxParseTimeMs);
            true
        } else {
            false
        }
    }

    pub(crate) fn intern_scope(&mut self, scope: EnclosingScope) -> u32 {
        if let Some(pos) = self
            .result
            .scopes
            .iter()
            .position(|existing| existing == &scope)
        {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        let delta = estimate_scope_bytes(&scope);
        self.est_bytes = self.est_bytes.saturating_add(delta);
        self.result.intern_scope(scope)
    }

    pub(crate) fn intern_context_ref(&mut self, ctx: &StatementContext) -> u32 {
        if let Some(pos) = self
            .result
            .contexts
            .iter()
            .position(|existing| existing == ctx)
        {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        let ctx_bytes = estimate_context_bytes(ctx);
        if !ctx.search_path.is_empty()
            && self.est_bytes.saturating_add(ctx_bytes) > self.limits.max_result_bytes
        {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            let cleared = StatementContext {
                database: ctx.database.clone(),
                schema: ctx.schema.clone(),
                search_path: Vec::new(),
                certainty: Certainty::Uncertain(UncertaintyReason::ContextUnknown),
            };
            return self.intern_context(cleared);
        }
        self.intern_context(ctx.clone())
    }

    pub(crate) fn intern_context(&mut self, mut ctx: StatementContext) -> u32 {
        if let Some(pos) = self
            .result
            .contexts
            .iter()
            .position(|existing| existing == &ctx)
        {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        let ctx_bytes = estimate_context_bytes(&ctx);
        if !ctx.search_path.is_empty()
            && self.est_bytes.saturating_add(ctx_bytes) > self.limits.max_result_bytes
        {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            ctx.search_path.clear();
            ctx.certainty = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
        } else if matches!(ctx.certainty, Certainty::Certain) {
            ctx.certainty = recompute_context_certainty(&ctx);
        }
        if let Some(pos) = self
            .result
            .contexts
            .iter()
            .position(|existing| existing == &ctx)
        {
            return u32::try_from(pos).unwrap_or(u32::MAX);
        }
        self.est_bytes = self.est_bytes.saturating_add(estimate_context_bytes(&ctx));
        self.result.intern_context(ctx)
    }

    pub(crate) fn push_marker(&mut self, marker: MigrationMarker) -> bool {
        if self.est_bytes.saturating_add(ESTIMATE_MARKER_BYTES) > self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            return false;
        }
        self.est_bytes += ESTIMATE_MARKER_BYTES;
        self.result.migration_markers.push(marker);
        true
    }

    pub(crate) fn hit_max_statements(&mut self) -> bool {
        if self.result.counts.seen >= self.limits.max_statements {
            self.result.record_limit_hit(LimitHit::MaxStatements);
            self.result.counts.seen = self.result.counts.seen.saturating_add(1);
            self.result.counts.not_read = self.result.counts.not_read.saturating_add(1);
            self.result.dropped.statements = self.result.dropped.statements.saturating_add(1);
            true
        } else {
            false
        }
    }

    pub(crate) fn push_stmt_meta(&mut self, meta: StatementMeta) -> bool {
        if self.est_bytes.saturating_add(ESTIMATE_STMT_META_BYTES) > self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.result.dropped.statements = self.result.dropped.statements.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
            return false;
        }
        self.est_bytes += ESTIMATE_STMT_META_BYTES;
        self.result.statements.push(meta);
        true
    }

    pub(crate) fn push_skipped(&mut self, sk: SkippedStatement) {
        if self.est_bytes.saturating_add(ESTIMATE_SKIPPED_BYTES) <= self.limits.max_result_bytes {
            self.est_bytes += ESTIMATE_SKIPPED_BYTES;
            self.result.skipped.push(sk);
        } else {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
        }
    }

    pub(crate) fn push_unread_data(&mut self, blk: UnreadDataBlock) {
        if self.est_bytes.saturating_add(ESTIMATE_UNREAD_DATA_BYTES) <= self.limits.max_result_bytes
        {
            self.est_bytes += ESTIMATE_UNREAD_DATA_BYTES;
            self.result.unread_data.push(blk);
        } else {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
        }
    }

    pub(crate) fn push_dynamic_sql(&mut self, site: DynamicSqlSite) {
        if self.est_bytes.saturating_add(ESTIMATE_DYNAMIC_SITE_BYTES)
            <= self.limits.max_result_bytes
        {
            self.est_bytes += ESTIMATE_DYNAMIC_SITE_BYTES;
            self.result.dynamic_sql.push(site);
        } else {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
        }
    }

    /// Whether no more declarations are stored. A caller that builds a name per
    /// item asks first, so that it does not copy a name for a fact that is refused.
    pub(crate) fn declarations_full(&mut self) -> bool {
        let count = u32::try_from(self.result.fact_count()).unwrap_or(u32::MAX);
        let (limit, full) = if count >= self.limits.max_facts_per_file {
            (LimitHit::MaxFactsPerFile, true)
        } else if self.est_bytes >= self.limits.max_result_bytes {
            (LimitHit::MaxResultBytes, true)
        } else {
            (LimitHit::MaxResultBytes, false)
        };
        if full {
            self.result.record_limit_hit(limit);
            self.result.dropped.declarations = self.result.dropped.declarations.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(limit);
        }
        full
    }

    /// Whether the result byte budget is already exhausted for inline column definitions.
    pub(crate) fn inline_columns_full(&mut self) -> bool {
        if self.est_bytes >= self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
            true
        } else {
            false
        }
    }

    pub(crate) fn push_decl(&mut self, mut decl: SqlDeclaration) -> Option<u32> {
        let count = u32::try_from(self.result.fact_count()).unwrap_or(u32::MAX);
        if count >= self.limits.max_facts_per_file {
            self.result.record_limit_hit(LimitHit::MaxFactsPerFile);
            self.result.dropped.declarations = self.result.dropped.declarations.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxFactsPerFile);
            return None;
        }
        let delta = estimate_decl_bytes(&decl);
        if self.est_bytes.saturating_add(delta) > self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.result.dropped.declarations = self.result.dropped.declarations.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
            return None;
        }
        let id = self.next_decl_id;
        self.next_decl_id = self.next_decl_id.saturating_add(1);
        decl.id = id;
        self.est_bytes += delta;
        self.result.declarations.push(decl);
        Some(id)
    }

    pub(crate) fn push_inline_column(&mut self, parent_id: Option<u32>, col: ColumnDecl) -> bool {
        let Some(pid) = parent_id else {
            return false;
        };
        let delta = estimate_column_decl_bytes(&col);
        if self.est_bytes.saturating_add(delta) > self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
            return false;
        }
        let Some(parent) = self
            .result
            .declarations
            .iter_mut()
            .rev()
            .find(|d| d.id == pid)
        else {
            return false;
        };
        parent.columns.push(col);
        self.est_bytes += delta;
        true
    }

    pub(crate) fn push_desc(&mut self, desc: SqlDescription) -> bool {
        let count = u32::try_from(self.result.fact_count()).unwrap_or(u32::MAX);
        if count >= self.limits.max_facts_per_file {
            self.result.record_limit_hit(LimitHit::MaxFactsPerFile);
            self.result.dropped.descriptions = self.result.dropped.descriptions.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxFactsPerFile);
            return false;
        }
        let delta = estimate_desc_bytes(&desc);
        if self.est_bytes.saturating_add(delta) > self.limits.max_result_bytes {
            self.result.record_limit_hit(LimitHit::MaxResultBytes);
            self.result.dropped.descriptions = self.result.dropped.descriptions.saturating_add(1);
            self.stmt_limit_hit.get_or_insert(LimitHit::MaxResultBytes);
            return false;
        }
        self.est_bytes += delta;
        self.result.descriptions.push(desc);
        true
    }

    pub(crate) fn decl_checkpoint(&self) -> (usize, usize, u32) {
        (
            self.result.declarations.len(),
            self.est_bytes,
            self.next_decl_id,
        )
    }

    pub(crate) fn rollback_decls(&mut self, cp: (usize, usize, u32)) {
        self.result.declarations.truncate(cp.0);
        clamp_marked_intervals(&mut self.marked_decl_intervals, cp.0);
        self.est_bytes = cp.1;
        self.next_decl_id = cp.2;
    }

    pub(crate) fn mark_range_uncertain_unsupported(&mut self, decls_before: usize) {
        for decl in self.result.declarations.iter_mut().skip(decls_before) {
            if decl.parent_id.is_none() && matches!(decl.certainty, Certainty::Certain) {
                decl.certainty = Certainty::Uncertain(UncertaintyReason::UnsupportedConstruct);
            }
        }
    }

    pub(crate) fn mark_range_uncertain(
        &mut self,
        decl_start: usize,
        desc_start: usize,
        reason: UncertaintyReason,
    ) {
        let decl_end = self.result.declarations.len();
        let decls = &mut self.result.declarations;
        mark_suffix_intervals(
            &mut self.marked_decl_intervals,
            decl_start,
            decl_end,
            |lo, hi| {
                for decl in decls.iter_mut().skip(lo).take(hi.saturating_sub(lo)) {
                    if matches!(decl.certainty, Certainty::Certain) {
                        decl.certainty = Certainty::Uncertain(reason);
                    }
                    for col in &mut decl.columns {
                        if matches!(col.certainty, Certainty::Certain) {
                            col.certainty = Certainty::Uncertain(reason);
                        }
                    }
                }
            },
        );
        let desc_end = self.result.descriptions.len();
        let descs = &mut self.result.descriptions;
        mark_suffix_intervals(
            &mut self.marked_desc_intervals,
            desc_start,
            desc_end,
            |lo, hi| {
                for desc in descs.iter_mut().skip(lo).take(hi.saturating_sub(lo)) {
                    if matches!(desc.certainty, Certainty::Certain) {
                        desc.certainty = Certainty::Uncertain(reason);
                    }
                }
            },
        );
    }

    pub(crate) fn mark_all_range_uncertain_unsupported(
        &mut self,
        decl_start: usize,
        desc_start: usize,
    ) {
        self.mark_range_uncertain(
            decl_start,
            desc_start,
            UncertaintyReason::UnsupportedConstruct,
        );
    }

    pub(crate) fn finish(self) -> SqlFileParseResult {
        self.result
    }
}

fn clamp_marked_intervals(intervals: &mut Vec<(usize, usize)>, new_len: usize) {
    while let Some(&(a, b)) = intervals.last() {
        if a >= new_len {
            intervals.pop();
        } else if b > new_len {
            if let Some(last) = intervals.last_mut() {
                last.1 = new_len;
            }
            break;
        } else {
            break;
        }
    }
}

fn mark_suffix_intervals(
    intervals: &mut Vec<(usize, usize)>,
    start: usize,
    end: usize,
    mut mark_range: impl FnMut(usize, usize),
) {
    let start = start.min(end);
    if start >= end {
        return;
    }
    if intervals
        .last()
        .is_some_and(|&(a, b)| a <= start && b == end)
    {
        return;
    }
    let mut k = intervals.len();
    while k > 0 && intervals[k - 1].1 >= start {
        k -= 1;
    }
    let merged_start = if k < intervals.len() {
        intervals[k].0.min(start)
    } else {
        start
    };
    let mut cursor = start;
    for &(ia, ib) in intervals.iter().skip(k) {
        if ia > cursor {
            mark_range(cursor, ia);
        }
        cursor = cursor.max(ib);
    }
    if cursor < end {
        mark_range(cursor, end);
    }
    intervals.truncate(k);
    intervals.push((merged_start, end));
}

fn tree_depths(root: Node<'_>) -> (usize, usize) {
    let mut cursor = root.walk();
    let mut stack: Vec<(&str, usize)> = vec![(root.kind(), 0usize)];
    let mut max_raw = 0usize;
    let mut max_logical = 0usize;
    loop {
        let raw = stack.len().saturating_sub(1);
        max_raw = max_raw.max(raw);
        if let Some(&(_, log_d)) = stack.last() {
            max_logical = max_logical.max(log_d);
        }
        if cursor.goto_first_child() {
            let child_kind = cursor.node().kind();
            let (parent_kind, parent_log) = stack.last().copied().unwrap_or(("", 0));
            let next_log = if child_kind == parent_kind {
                parent_log
            } else {
                parent_log.saturating_add(1)
            };
            stack.push((child_kind, next_log));
            continue;
        }
        loop {
            if cursor.goto_next_sibling() {
                let child_kind = cursor.node().kind();
                stack.pop();
                let (parent_kind, parent_log) = stack.last().copied().unwrap_or(("", 0));
                let next_log = if child_kind == parent_kind {
                    parent_log
                } else {
                    parent_log.saturating_add(1)
                };
                stack.push((child_kind, next_log));
                break;
            }
            if !cursor.goto_parent() {
                return (max_raw, max_logical);
            }
            stack.pop();
        }
    }
}

/// Parses `input` with `parser`, giving up once `deadline` has passed
/// ([`SkipReason::ParseTimeout`]); no depth check.
pub(crate) fn parse_with_deadline(
    parser: &mut Parser,
    input: &str,
    deadline: Option<Instant>,
) -> Result<Tree, SkipReason> {
    if deadline.is_some_and(|d| Instant::now() >= d) {
        return Err(SkipReason::ParseTimeout);
    }
    let input_bytes = AsRef::<[u8]>::as_ref(input);
    let mut timed_out = false;
    let mut on_progress = |_: &tree_sitter::ParseState| -> ControlFlow<()> {
        if deadline.is_some_and(|d| Instant::now() >= d) {
            timed_out = true;
            ControlFlow::Break(())
        } else {
            ControlFlow::Continue(())
        }
    };
    let options = ParseOptions::new().progress_callback(&mut on_progress);
    let mut read_cb = |byte_offset: usize, _pos: tree_sitter::Point| -> &[u8] {
        slice_bytes(input_bytes, byte_offset, input_bytes.len())
    };
    let tree = parser.parse_with_options(&mut read_cb, None, Some(options));
    if timed_out {
        return Err(SkipReason::ParseTimeout);
    }
    tree.ok_or(SkipReason::SyntaxError)
}

/// Parses `input` with an active deadline via [`parse_with_deadline`] and checks
/// logical and raw tree depths against `max_depth` and [`limits::MAX_TREE_DEPTH`].
pub(crate) fn parse_tree_bounded(
    parser: &mut Parser,
    input: &str,
    max_depth: usize,
    deadline: Option<Instant>,
) -> Result<Tree, SkipReason> {
    let tree = parse_with_deadline(parser, input, deadline)?;
    let depth_cap = max_depth.min(limits::MAX_TREE_DEPTH);
    let (raw_depth, logical_depth) = tree_depths(tree.root_node());
    if raw_depth > limits::MAX_TREE_DEPTH || logical_depth > depth_cap {
        return Err(SkipReason::DepthLimitExceeded);
    }
    Ok(tree)
}

#[must_use]
pub(crate) fn kind_in(kind: &str, candidates: &[&str]) -> bool {
    for &c in candidates {
        if c == kind {
            return true;
        }
    }
    false
}

#[must_use]
pub(crate) fn has_direct_child_kind(node: Node<'_>, kind: &str) -> bool {
    let mut cur = node.walk();
    node.children(&mut cur).any(|ch| ch.kind() == kind)
}

/// Iteratively collects all named descendant nodes matching `item_kinds` inside nested grammar
/// list wrappers matching `descend_kinds`, ordered by source byte offset.
#[must_use]
pub(crate) fn collect_nested_list_nodes<'a>(
    root: Node<'a>,
    descend_kinds: &[&str],
    item_kinds: &[&str],
) -> Vec<Node<'a>> {
    let mut out = Vec::new();
    let mut stack = vec![root];
    while let Some(cur) = stack.pop() {
        let mut cursor = cur.walk();
        for ch in cur.named_children(&mut cursor) {
            let k = ch.kind();
            if kind_in(k, item_kinds) {
                out.push(ch);
            } else if kind_in(k, descend_kinds) {
                stack.push(ch);
            }
        }
    }
    out.sort_by_key(|n| byte_bounds(*n).0);
    out
}

#[must_use]
pub(crate) fn span_range_in_chunk(
    lines: &LineIndex,
    chunk_base: usize,
    start: usize,
    end: usize,
) -> SqlSpan {
    lines.span(chunk_base + start, chunk_base + end)
}

#[must_use]
pub(crate) fn span_in_chunk(lines: &LineIndex, chunk_base: usize, node: Node<'_>) -> SqlSpan {
    let (start, end) = byte_bounds(node);
    lines.span(chunk_base + start, chunk_base + end)
}

/// Returns the end byte of `node` (chunk-relative) excluding any trailing `;` token children.
#[must_use]
pub(crate) fn node_end_without_trailing_semi(node: Node<'_>) -> usize {
    let (node_start, mut end) = byte_bounds(node);
    let mut cur = node.walk();
    let children: Vec<Node<'_>> = node.children(&mut cur).collect();
    for ch in children.into_iter().rev() {
        if !ch.is_named() && ch.kind() == ";" {
            let (semi_start, _) = byte_bounds(ch);
            end = semi_start.max(node_start);
        } else {
            break;
        }
    }
    end
}

/// Constructs a baseline [`SqlDeclaration`] with optional/list fields defaulted.
#[must_use]
#[allow(clippy::too_many_arguments)]
pub(crate) const fn make_decl(
    statement_idx: u32,
    migration_section: MigrationSection,
    placement: DeclPlacement,
    kind: SqlDeclKind,
    op: DeclOp,
    name: Option<SqlName>,
    parent_id: Option<u32>,
    span: SqlSpan,
    statement_span: SqlSpan,
    certainty: Certainty,
) -> SqlDeclaration {
    SqlDeclaration {
        id: 0,
        statement_idx,
        migration_section,
        placement,
        kind,
        op,
        name,
        parent_id,
        span,
        statement_span,
        data_type: None,
        nullable: None,
        has_default: false,
        columns: Vec::new(),
        own_columns: Vec::new(),
        target_name: None,
        target_columns: Vec::new(),
        table_relation: None,
        trigger_action: None,
        params: Vec::new(),
        return_type: None,
        certainty,
    }
}

/// Computes aggregate certainty over database, schema, and `search_path`.
#[must_use]
pub(crate) fn recompute_context_certainty(ctx: &StatementContext) -> Certainty {
    let mut cert = Certainty::Certain;
    if let Some(db) = ctx.database.as_ref() {
        cert = cert.with_segment(db);
    }
    if let Some(schema) = ctx.schema.as_ref() {
        cert = cert.with_segment(schema);
    }
    for seg in &ctx.search_path {
        cert = cert.with_segment(seg);
    }
    cert
}

/// Unescapes delimited identifiers (doubled closing delimiters: `]`, `"`, or backtick).
#[must_use]
pub(crate) fn unescape_delimited_ident(raw: &str, open: u8, close: u8) -> String {
    let bytes = AsRef::<[u8]>::as_ref(raw);
    if bytes.len() < 2 || bytes[0] != open || bytes[bytes.len() - 1] != close {
        return raw.to_owned();
    }
    let inner = slice_str(raw, 1, bytes.len() - 1);
    let inner_bytes = AsRef::<[u8]>::as_ref(inner);
    let mut out = String::with_capacity(inner.len());
    let mut run_start = 0usize;
    let mut i = 0usize;
    while i < inner_bytes.len() {
        if inner_bytes[i] == close && inner_bytes.get(i + 1).copied() == Some(close) {
            out.push_str(slice_str(inner, run_start, i + 1));
            i += 2;
            run_start = i;
        } else {
            i += 1;
        }
    }
    out.push_str(slice_str(inner, run_start, inner.len()));
    out
}

/// Decodes a SQL string literal (`'...'`, `N'...'`, `E'...'`, `$tag$...$tag$`), including
/// `PostgreSQL` adjacent newline-separated string continuations (`'a'\n'b'`), returning
/// `(unescaped_text, inner_start_rel, inner_end_rel)` with offsets relative to `raw`.
#[must_use]
pub(crate) fn unescape_sql_string_literal(raw: &str) -> Option<(String, usize, usize)> {
    let (decoded, inner_start, inner_end, _) = decode_sql_string_literal(raw, false)?;
    Some((decoded, inner_start, inner_end))
}

/// Decodes a SQL string literal and returns a raw byte offset map (`map[decoded_byte] = raw_rel_byte`,
/// with `map[decoded.len()] = inner_end_rel`) for mapping substrings back to source spans.
#[must_use]
pub(crate) fn unescape_sql_string_literal_with_map(raw: &str) -> Option<(String, Vec<usize>)> {
    let (decoded, _, _, map) = decode_sql_string_literal(raw, true)?;
    Some((decoded, map))
}

fn push_mapped_run(
    out: &mut String,
    map: &mut Vec<usize>,
    src: &str,
    base: usize,
    s: usize,
    e: usize,
    with_map: bool,
) {
    let part = slice_str(src, s, e);
    if part.is_empty() {
        return;
    }
    if with_map {
        for off in s..e {
            map.push(base + off);
        }
    }
    out.push_str(part);
}

fn find_continued_string_chunk(inner_bytes: &[u8], close_quote_pos: usize) -> Option<usize> {
    let mut q = close_quote_pos + 1;
    let mut saw_newline = false;
    while q < inner_bytes.len() {
        let b = inner_bytes[q];
        if matches!(b, b'\n' | b'\r') {
            saw_newline = true;
            q += 1;
            continue;
        }
        if b.is_ascii_whitespace() {
            q += 1;
            continue;
        }
        if b == b'-' && inner_bytes.get(q + 1).copied() == Some(b'-') {
            while q < inner_bytes.len() && inner_bytes[q] != b'\n' {
                q += 1;
            }
            if q < inner_bytes.len() && inner_bytes[q] == b'\n' {
                saw_newline = true;
                q += 1;
            }
            continue;
        }
        if b == b'\'' && saw_newline {
            return Some(q + 1);
        }
        return None;
    }
    None
}

fn decode_dollar_quoted_literal(
    raw: &str,
    bytes: &[u8],
    with_map: bool,
) -> Option<(String, usize, usize, Vec<usize>)> {
    let mut tag_end = 1usize;
    while tag_end < bytes.len() && bytes[tag_end] != b'$' {
        tag_end += 1;
    }
    if tag_end >= bytes.len() {
        return None;
    }
    let tag_len = tag_end + 1;
    if bytes.len() < tag_len * 2
        || slice_bytes(bytes, 0, tag_len) != slice_bytes(bytes, bytes.len() - tag_len, bytes.len())
    {
        return None;
    }
    let start = tag_len;
    let end = bytes.len() - tag_len;
    let map = if with_map {
        (start..=end).collect()
    } else {
        Vec::new()
    };
    Some((slice_str(raw, start, end).to_owned(), start, end, map))
}

/// The character of a numeric escape of an `E'...'` string at `idx` (the
/// backslash): `\xH` or `\xHH`, `\O`, `\OO` or `\OOO` (octal), `\uXXXX` and
/// `\UXXXXXXXX`, and the index after it. Only a value of a character that is one
/// byte in UTF-8 (below 128) is read from `\x` and octal: a higher value is a byte
/// of the server encoding, which is not known here. `None` leaves the escape to the
/// caller's generic handling.
fn decode_pg_numeric_escape(inner_bytes: &[u8], idx: usize) -> Option<(char, usize)> {
    let kind = *inner_bytes.get(idx + 1)?;
    let (start, min, max, radix) = match kind {
        b'x' | b'X' => (idx + 2, 1usize, 2usize, 16u32),
        b'u' => (idx + 2, 4, 4, 16),
        b'U' => (idx + 2, 8, 8, 16),
        b'0'..=b'7' => (idx + 1, 1, 3, 8),
        _ => return None,
    };
    let mut value = 0u32;
    let mut count = 0usize;
    while count < max {
        let Some(d) = inner_bytes
            .get(start + count)
            .and_then(|&b| char::from(b).to_digit(radix))
        else {
            break;
        };
        value = value.checked_mul(radix)?.checked_add(d)?;
        count += 1;
    }
    if count < min {
        return None;
    }
    let ch = char::from_u32(value)?;
    if value == 0 || (matches!(kind, b'x' | b'X' | b'0'..=b'7') && value >= 128) {
        return None;
    }
    Some((ch, start + count))
}

fn decode_pg_escape_seq(
    inner: &str,
    inner_bytes: &[u8],
    idx: usize,
    inner_start: usize,
    with_map: bool,
    out: &mut String,
    map: &mut Vec<usize>,
) -> usize {
    let esc = match inner_bytes[idx + 1] {
        b'n' => Some('\n'),
        b'r' => Some('\r'),
        b't' => Some('\t'),
        b'b' => Some('\x08'),
        b'f' => Some('\x0C'),
        _ => None,
    };
    if let Some(ch) = esc {
        if with_map {
            map.push(inner_start + idx);
        }
        out.push(ch);
        return idx + 2;
    }
    if let Some((ch, next)) = decode_pg_numeric_escape(inner_bytes, idx) {
        if with_map {
            for _ in 0..ch.len_utf8() {
                map.push(inner_start + idx);
            }
        }
        out.push(ch);
        return next;
    }
    let ch_len = utf8_char_byte_len(inner_bytes[idx + 1]).min(inner_bytes.len() - idx - 1);
    let ch_str = slice_str(inner, idx + 1, idx + 1 + ch_len);
    if !ch_str.is_empty() {
        if with_map {
            for off in 0..ch_str.len() {
                map.push(inner_start + idx + 1 + off);
            }
        }
        out.push_str(ch_str);
    } else if inner_bytes[idx + 1].is_ascii() {
        if with_map {
            map.push(inner_start + idx);
        }
        out.push(inner_bytes[idx + 1] as char);
    }
    idx + 1 + ch_len
}

fn decode_sql_string_literal(
    raw: &str,
    with_map: bool,
) -> Option<(String, usize, usize, Vec<usize>)> {
    let bytes = AsRef::<[u8]>::as_ref(raw);
    if bytes.len() < 2 {
        return None;
    }
    if bytes[0] == b'$' {
        return decode_dollar_quoted_literal(raw, bytes, with_map);
    }

    let (quote_start, is_pg_escape) = if bytes[0] == b'\'' {
        (0usize, false)
    } else if matches!(lower_ascii(bytes[0]), b'n' | b'e') && bytes.get(1).copied() == Some(b'\'') {
        (1usize, lower_ascii(bytes[0]) == b'e')
    } else {
        return None;
    };

    let quote_end = bytes.len() - 1;
    if quote_end <= quote_start || bytes[quote_end] != b'\'' {
        return None;
    }
    let inner_start = quote_start + 1;
    let inner_end = quote_end;
    let inner = slice_str(raw, inner_start, inner_end);
    let inner_bytes = AsRef::<[u8]>::as_ref(inner);
    let mut out = String::with_capacity(inner.len());
    let mut map = if with_map {
        Vec::with_capacity(inner.len() + 1)
    } else {
        Vec::new()
    };
    let mut run_start = 0usize;
    let mut i = 0usize;
    while i < inner_bytes.len() {
        let b = inner_bytes[i];
        if b == b'\'' {
            if inner_bytes.get(i + 1).copied() == Some(b'\'') {
                push_mapped_run(
                    &mut out,
                    &mut map,
                    inner,
                    inner_start,
                    run_start,
                    i + 1,
                    with_map,
                );
                i += 2;
                run_start = i;
                continue;
            }
            if let Some(next_inner_start) = find_continued_string_chunk(inner_bytes, i) {
                push_mapped_run(
                    &mut out,
                    &mut map,
                    inner,
                    inner_start,
                    run_start,
                    i,
                    with_map,
                );
                i = next_inner_start;
                run_start = i;
                continue;
            }
        }
        if is_pg_escape && b == b'\\' && i + 1 < inner_bytes.len() {
            push_mapped_run(
                &mut out,
                &mut map,
                inner,
                inner_start,
                run_start,
                i,
                with_map,
            );
            i = decode_pg_escape_seq(
                inner,
                inner_bytes,
                i,
                inner_start,
                with_map,
                &mut out,
                &mut map,
            );
            run_start = i;
            continue;
        }
        i += 1;
    }
    push_mapped_run(
        &mut out,
        &mut map,
        inner,
        inner_start,
        run_start,
        inner.len(),
        with_map,
    );
    if with_map {
        map.push(inner_end);
    }
    Some((out, inner_start, inner_end, map))
}

#[inline]
const fn is_ascii_ident_start(b: u8) -> bool {
    b.is_ascii_alphabetic() || b == b'_'
}

#[inline]
const fn is_ascii_ident_cont(b: u8) -> bool {
    b.is_ascii_alphanumeric() || matches!(b, b'_' | b'$' | b'#' | b'@')
}

#[inline]
const fn utf8_char_byte_len(first: u8) -> usize {
    if first < 0x80 {
        1
    } else if first < 0xE0 {
        2
    } else if first < 0xF0 {
        3
    } else {
        4
    }
}

#[inline]
const fn is_sql_ident_token_byte(b: u8) -> bool {
    !b.is_ascii() || b.is_ascii_alphanumeric() || matches!(b, b'_' | b'$' | b'#' | b'@')
}

fn match_ssms_template_param(
    input: &str,
    bytes: &[u8],
    cur: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(NameSegment, usize)> {
    if bytes.get(cur).copied() != Some(b'<') {
        return None;
    }
    let mut p = cur + 1;
    while p < end && bytes[p] != b'>' && bytes[p] != b'\n' && bytes[p] != b'\r' && bytes[p] != b'<'
    {
        p += 1;
    }
    if p >= end || bytes[p] != b'>' {
        return None;
    }
    let mut comma = cur + 1;
    while comma < p && bytes[comma] != b',' {
        comma += 1;
    }
    let (ns, ne) = trim_ascii_range(bytes, cur + 1, comma);
    let name = slice_str(input, ns, ne);
    Some((
        NameSegment::Placeholder(Placeholder {
            name: (!name.is_empty()).then(|| name.to_owned()),
            style: PlaceholderStyle::Template,
            span: lines.span(cur, p + 1),
        }),
        p + 1,
    ))
}

/// The longest placeholder (`$(x)`, `${x}`, `{{x}}`) that is read as one.
const MAX_PLACEHOLDER_BYTES: usize = 256;

fn match_delimited_placeholder(
    input: &str,
    bytes: &[u8],
    cur: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(Placeholder, usize)> {
    let first = bytes.get(cur).copied()?;
    // An opener without its closer would scan to the end of the name, once per
    // opener: a quoted name of `{{{{...` was quadratic. A placeholder is a short word.
    let limit = end.min(cur.saturating_add(MAX_PLACEHOLDER_BYTES));
    if first == b'$' && bytes.get(cur + 1).copied() == Some(b'(') {
        let mut p = cur + 2;
        while p < limit && bytes[p] != b')' && !bytes[p].is_ascii_whitespace() {
            p += 1;
        }
        if p < limit && bytes[p] == b')' {
            let name = slice_str(input, cur + 2, p);
            return Some((
                Placeholder {
                    name: (!name.is_empty()).then(|| name.to_owned()),
                    style: PlaceholderStyle::SqlCmd,
                    span: lines.span(cur, p + 1),
                },
                p + 1,
            ));
        }
    }
    if first == b'$' && bytes.get(cur + 1).copied() == Some(b'{') {
        let mut p = cur + 2;
        while p < limit && bytes[p] != b'}' && bytes[p] != b'\n' {
            p += 1;
        }
        if p < limit && bytes[p] == b'}' {
            let (ns, ne) = trim_ascii_range(bytes, cur + 2, p);
            let name = slice_str(input, ns, ne);
            return Some((
                Placeholder {
                    name: (!name.is_empty()).then(|| name.to_owned()),
                    style: PlaceholderStyle::Braced,
                    span: lines.span(cur, p + 1),
                },
                p + 1,
            ));
        }
    }
    if first == b'{' && bytes.get(cur + 1).copied() == Some(b'{') {
        let mut p = cur + 2;
        while p + 1 < limit && !(bytes[p] == b'}' && bytes[p + 1] == b'}') && bytes[p] != b'\n' {
            p += 1;
        }
        if p + 1 < limit && bytes[p] == b'}' && bytes[p + 1] == b'}' {
            let (ns, ne) = trim_ascii_range(bytes, cur + 2, p);
            let name = slice_str(input, ns, ne);
            return Some((
                Placeholder {
                    name: (!name.is_empty()).then(|| name.to_owned()),
                    style: PlaceholderStyle::Template,
                    span: lines.span(cur, p + 2),
                },
                p + 2,
            ));
        }
    }
    None
}

fn collect_interior_placeholders(
    input: &str,
    bytes: &[u8],
    interior_start: usize,
    interior_end: usize,
    close: u8,
    lines: &LineIndex,
) -> (Vec<Placeholder>, bool) {
    let mut placeholders = Vec::new();
    let mut full_span = false;
    let mut q = interior_start;
    while q < interior_end {
        if bytes[q] == close && bytes.get(q + 1).copied() == Some(close) {
            q += 2;
            continue;
        }
        if let Some((ph, next_q)) =
            match_delimited_placeholder(input, bytes, q, interior_end, lines)
        {
            full_span = q == interior_start && next_q == interior_end && placeholders.is_empty();
            placeholders.push(ph);
            q = next_q;
            continue;
        }
        q += utf8_char_byte_len(bytes[q]);
    }
    let is_full_placeholder = full_span && placeholders.len() == 1;
    (placeholders, is_full_placeholder)
}

fn parse_delimited_name(
    input: &str,
    bytes: &[u8],
    cur: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(NameSegment, usize)> {
    let first = bytes.get(cur).copied()?;
    let close = if first == b'[' { b']' } else { first };
    let mut p = cur + 1;
    while p < end {
        let b = bytes[p];
        if b == close {
            if bytes.get(p + 1).copied() == Some(close) {
                p += 2;
                continue;
            }
            let next = p + 1;
            let raw = slice_str(input, cur, next);
            let span = lines.span(cur, next);
            let (mut placeholders, full_span) =
                collect_interior_placeholders(input, bytes, cur + 1, p, close, lines);
            if placeholders.is_empty() {
                return Some((
                    NameSegment::Identifier(NamePart {
                        text: unescape_delimited_ident(raw, first, close),
                        quoted: true,
                        span,
                    }),
                    next,
                ));
            }
            if full_span && let Some(mut ph) = placeholders.pop() {
                ph.span = span;
                return Some((NameSegment::Placeholder(ph), next));
            }
            return Some((
                NameSegment::Mixed {
                    written: unescape_delimited_ident(raw, first, close),
                    placeholders,
                    span,
                },
                next,
            ));
        }
        if first == b'[' && matches!(b, b'\n' | b'\r') {
            return None;
        }
        p += 1;
    }
    None
}

fn parse_prefixed_placeholder(
    input: &str,
    bytes: &[u8],
    cur: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(NameSegment, usize)> {
    let first = bytes.get(cur).copied()?;
    let style = if first == b'&' {
        PlaceholderStyle::Ampersand
    } else {
        PlaceholderStyle::Colon
    };
    let mut p = cur + 1;
    if p < end && (is_ascii_ident_start(bytes[p]) || !bytes[p].is_ascii()) {
        while p < end && is_sql_ident_token_byte(bytes[p]) {
            p += utf8_char_byte_len(bytes[p]);
        }
        return Some((
            NameSegment::Placeholder(Placeholder {
                name: Some(slice_str(input, cur + 1, p).to_owned()),
                style,
                span: lines.span(cur, p),
            }),
            p,
        ));
    }
    None
}

/// Parses a single identifier, quoted identifier, external placeholder, or mixed placeholder segment
/// (`Vertrieb_Süd`, `$(Db)`, `${s}`, `{{ s }}`, `Prod_$(Env)`, `$(Db)_Archive`, `:tbl`, `&owner`,
/// `[dbo]`, `"Users"`, `<name, sysname, dbo>`).
pub(crate) fn parse_name_segment(
    input: &str,
    pos: usize,
    end: usize,
    lines: &LineIndex,
) -> Option<(NameSegment, usize)> {
    let bytes = AsRef::<[u8]>::as_ref(input);
    let mut cur = pos;
    while cur < end && bytes.get(cur).is_some_and(u8::is_ascii_whitespace) {
        cur += 1;
    }
    let first = bytes.get(cur).copied()?;

    if matches!(first, b'"' | b'`' | b'[') {
        return parse_delimited_name(input, bytes, cur, end, lines);
    }

    if let Some(ssms) = match_ssms_template_param(input, bytes, cur, end, lines) {
        return Some(ssms);
    }

    if first == b'&' || first == b':' {
        return parse_prefixed_placeholder(input, bytes, cur, end, lines);
    }

    // Scan contiguous literal and braced placeholder pieces so `Prod_$(Env)` and `$(Db)_Archive`
    // stay one `NameSegment::Mixed` instead of being split or truncated at ASCII boundaries.
    let tok_start = cur;
    let mut placeholders = Vec::new();
    let mut piece_count = 0usize;
    let mut p = cur;
    while p < end {
        if let Some((ph, next)) = match_delimited_placeholder(input, bytes, p, end, lines) {
            placeholders.push(ph);
            piece_count += 1;
            p = next;
            continue;
        }
        let b = bytes[p];
        if is_sql_ident_token_byte(b) {
            let lit_start = p;
            while p < end {
                if bytes[p] == b'$' && matches!(bytes.get(p + 1).copied(), Some(b'(' | b'{')) {
                    break;
                }
                if is_sql_ident_token_byte(bytes[p]) {
                    p += utf8_char_byte_len(bytes[p]);
                } else {
                    break;
                }
            }
            if p > lit_start {
                piece_count += 1;
            } else {
                break;
            }
            continue;
        }
        break;
    }
    if piece_count == 0 || p <= tok_start {
        return None;
    }
    let span = lines.span(tok_start, p);
    let seg = if placeholders.is_empty() {
        NameSegment::Identifier(NamePart {
            text: slice_str(input, tok_start, p).to_owned(),
            quoted: false,
            span,
        })
    } else if piece_count == 1 && placeholders.len() == 1 {
        let ph = placeholders.pop()?;
        NameSegment::Placeholder(ph)
    } else {
        NameSegment::Mixed {
            written: slice_str(input, tok_start, p).to_owned(),
            placeholders,
            span,
        }
    };
    Some((seg, p))
}

/// Converts a single AST leaf/token node (`node`) into a [`NameSegment`].
#[must_use]
pub(crate) fn segment_from_ast_node(
    node: Node<'_>,
    chunk: &str,
    chunk_base: usize,
    lines: &LineIndex,
) -> NameSegment {
    let raw = raw_node_text(chunk, node);
    let (start, end) = byte_bounds(node);
    let span = span_range_in_chunk(lines, chunk_base, start, end);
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
                    let ph_s =
                        chunk_base + start + usize::try_from(ph.span.start_byte).unwrap_or(0);
                    let ph_e = chunk_base + start + usize::try_from(ph.span.end_byte).unwrap_or(0);
                    ph.span = lines.span(ph_s, ph_e);
                }
                NameSegment::Mixed {
                    written,
                    placeholders,
                    span,
                }
            }
        };
    }
    NameSegment::Identifier(NamePart {
        text: raw.to_owned(),
        quoted: false,
        span,
    })
}

#[allow(dead_code)]
pub(crate) const fn is_ident_word_bytes(bytes: &[u8]) -> bool {
    !bytes.is_empty() && is_ascii_ident_cont(bytes[0])
}

//! `SQLAlchemy` ORM model and Core `Table` extractor using `tree-sitter-python`.
//!
//! Extracts [`SqlFileParseResult`] entries strictly from `tree-sitter-python` AST node kinds and
//! fields without regex or ad-hoc string parsing. Returns one [`SqlFileParseResult`] per
//! `SQLAlchemy` declarative class, mixin class declaring columns or table metadata (`no_table: true`),
//! or Core `Table(...)` definition in source order.

use super::ast_support::parse_with_deadline;
use super::dialect::{dialect_provenance_name, recognize_dialect, rules_for_dialect};
use super::model::{
    Certainty, ColumnDecl, ColumnRef, DeclOp, DeclPlacement, DescriptionTarget, DroppedCounts,
    EnclosingScope, LimitHit, MigrationSection, NamePart, NameSegment, OrmFramework,
    ParserProvenance, Placeholder, PlaceholderStyle, SQL_RESULT_SCHEMA_VERSION, SQL_RULES_VERSION,
    SkipReason, SkippedStatement, SqlDeclKind, SqlDeclaration, SqlDescription, SqlFileParseResult,
    SqlName, SqlOrigin, SqlParseOptions, SqlSpan, StatementContext, StatementCounts,
    UncertaintyReason, estimate_base_envelope_bytes, estimate_column_decl_bytes,
    estimate_decl_bytes, estimate_desc_bytes,
};
use super::splitter::{LineIndex, slice_str};
use crate::limits;
use crate::visit_support::{byte_bounds, ident, literal};
use std::collections::{HashMap, HashSet};
use std::time::{Duration, Instant};
use tree_sitter::Node;

const FLAG_PRIMARY_KEY: u8 = 1 << 0;
const FLAG_UNIQUE: u8 = 1 << 1;
const FLAG_INDEX: u8 = 1 << 2;
const FLAG_HAS_DEFAULT: u8 = 1 << 3;

#[derive(Clone, Copy, Default)]
struct ColFlagBits(u8);

impl ColFlagBits {
    const fn set(&mut self, bit: u8, enabled: bool) {
        if enabled {
            self.0 |= bit;
        } else {
            self.0 &= !bit;
        }
    }

    const fn has(self, bit: u8) -> bool {
        (self.0 & bit) != 0
    }
}

#[derive(Clone)]
struct ResolvedString {
    text: String,
    span: SqlSpan,
}

#[derive(Clone)]
enum TableArgsConst {
    Known {
        schema: Option<NameSegment>,
        comment: Option<(String, SqlSpan)>,
    },
    Unknown,
}

/// The longest string a module-level name keeps for later use. A name, a schema
/// or a comment is cloned into every class and column that uses it, so a
/// megabyte string used by 60,000 columns would be 60 GB, far below the byte
/// budget that is counted only when a fact is stored. Longer values are read as
/// unknown, like any value that is not a plain literal.
const MAX_SHARED_STRING_BYTES: usize = 1024;

#[derive(Default)]
struct ConstTable {
    entries: HashMap<String, Option<ResolvedString>>,
}

impl ConstTable {
    fn record_assign(&mut self, name: &str, value: Option<ResolvedString>) {
        // Sequential Python top-level semantics: an unconditional literal overwrites prior bindings;
        // non-literal assignments clear any statically known string value.
        let value = value.filter(|v| v.text.len() <= MAX_SHARED_STRING_BYTES);
        self.entries.insert(name.to_owned(), value);
    }

    fn poison(&mut self, name: &str) {
        self.entries.insert(name.to_owned(), None);
    }

    fn lookup(&self, name: &str) -> Option<&ResolvedString> {
        self.entries.get(name).and_then(Option::as_ref)
    }
}

#[derive(Clone)]
enum MetaDataSchemaState {
    Known(NameSegment),
    Empty,
    Unknown,
}

#[derive(Default)]
struct ModuleEnv {
    consts: ConstTable,
    table_args_consts: HashMap<String, TableArgsConst>,
    sa_aliases: HashSet<String>,
    table_from_sa: HashSet<String>,
    table_from_non_sa: HashSet<String>,
    metadata_callees: HashSet<String>,
    declarative_base_callees: HashSet<String>,
    metadata_schemas: HashMap<String, MetaDataSchemaState>,
    base_schemas: HashMap<String, NameSegment>,
    unknown_schema_bases: HashSet<String>,
}

impl ModuleEnv {
    fn new() -> Self {
        let mut env = Self::default();
        env.metadata_callees.insert("MetaData".to_owned());
        env.declarative_base_callees
            .insert("declarative_base".to_owned());
        env
    }

    fn has_metadata_callee(&self, name: &str) -> bool {
        self.metadata_callees.iter().any(|k| k == name)
    }

    fn has_declarative_base_callee(&self, name: &str) -> bool {
        self.declarative_base_callees.iter().any(|k| k == name)
    }

    fn has_sa_alias(&self, name: &str) -> bool {
        self.sa_aliases.iter().any(|k| k == name)
    }

    fn has_table_from_sa(&self, name: &str) -> bool {
        self.table_from_sa.iter().any(|k| k == name)
    }

    fn has_table_from_non_sa(&self, name: &str) -> bool {
        self.table_from_non_sa.iter().any(|k| k == name)
    }

    fn has_unknown_schema_base(&self, name: &str) -> bool {
        self.unknown_schema_bases.iter().any(|k| k == name)
    }
}

struct ExtractCtx<'a> {
    file_path: &'a str,
    src: &'a str,
    lines: &'a LineIndex,
    sql_opts: &'a SqlParseOptions,
    env: ModuleEnv,
    started_at: Instant,
    total_estimated_bytes: usize,
    total_facts: u32,
    hit_max_bytes: bool,
    hit_max_facts: bool,
    /// A statement deeper than the limit was left out (not the whole file).
    hit_depth: bool,
    dropped_classes: u32,
    dropped_decls: u32,
    dropped_descs: u32,
}

impl ExtractCtx<'_> {
    fn timed_out(&self) -> bool {
        self.started_at.elapsed().as_millis() > u128::from(self.sql_opts.limits.max_parse_time_ms)
    }

    fn node_span(&self, node: Node<'_>) -> SqlSpan {
        let (start, end) = byte_bounds(node);
        self.lines.span(start, end)
    }
}

fn named_children_vec(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cur = node.walk();
    node.named_children(&mut cur)
        .filter(|child| child.kind() != "comment")
        .collect()
}

fn unwrap_paren(mut node: Node<'_>) -> Node<'_> {
    for _ in 0..32 {
        if node.kind() != "parenthesized_expression" {
            break;
        }
        let Some(inner) = node.named_child(0) else {
            break;
        };
        node = inner;
    }
    node
}

fn callee_short_name<'a>(src: &'a str, func: Node<'_>) -> Option<&'a str> {
    let node = unwrap_paren(func);
    match node.kind() {
        "identifier" | "keyword_identifier" => {
            ident(src, node).or_else(|| Some(literal(src, node)))
        }
        "attribute" => {
            let attr = node.child_by_field_name("attribute")?;
            ident(src, attr).or_else(|| Some(literal(src, attr)))
        }
        _ => None,
    }
}

fn expr_label(src: &str, expr: Node<'_>, depth: usize) -> Option<String> {
    if depth >= 32 {
        return None;
    }
    let node = unwrap_paren(expr);
    match node.kind() {
        "identifier" | "keyword_identifier" => ident(src, node)
            .or_else(|| Some(literal(src, node)))
            .map(str::to_owned),
        "attribute" => {
            let obj = node.child_by_field_name("object")?;
            let attr = node.child_by_field_name("attribute")?;
            let obj_str = expr_label(src, obj, depth + 1)?;
            let attr_str = ident(src, attr).or_else(|| Some(literal(src, attr)))?;
            Some(format!("{obj_str}.{attr_str}"))
        }
        _ => None,
    }
}

fn is_plain_str_prefix(prefix_text: &str) -> (bool, bool) {
    let mut raw = false;
    for &b in AsRef::<[u8]>::as_ref(prefix_text) {
        match b {
            b'f' | b'F' | b'b' | b'B' => return (false, false),
            b'r' | b'R' => raw = true,
            _ => {}
        }
    }
    (true, raw)
}

fn node_contains_escape_sequence(node: Node<'_>) -> bool {
    let mut cur = node.walk();
    for ch in node.children(&mut cur) {
        if ch.kind() == "escape_sequence" {
            return true;
        }
    }
    false
}

fn plain_string_literal(src: &str, lines: &LineIndex, node: Node<'_>) -> Option<ResolvedString> {
    let node = unwrap_paren(node);
    if node.kind() != "string" {
        return None;
    }
    let mut cur = node.walk();
    let mut content_node: Option<Node<'_>> = None;
    for child in node.children(&mut cur) {
        match child.kind() {
            "string_start" => {
                let (is_plain, _) = is_plain_str_prefix(literal(src, child));
                if !is_plain {
                    return None;
                }
            }
            "string_content" => {
                if content_node.is_some() || node_contains_escape_sequence(child) {
                    return None;
                }
                content_node = Some(child);
            }
            "interpolation" | "escape_sequence" => return None,
            _ => {}
        }
    }
    let content = content_node?;
    let (start, end) = byte_bounds(content);
    let text = literal(src, content);
    (!text.is_empty()).then(|| ResolvedString {
        text: text.to_owned(),
        span: lines.span(start, end),
    })
}

fn comment_string_literal(src: &str, node: Node<'_>) -> Option<String> {
    let node = unwrap_paren(node);
    if node.kind() != "string" {
        return None;
    }
    let mut cur = node.walk();
    let mut start_end: Option<usize> = None;
    let mut end_start: Option<usize> = None;
    let mut raw = false;
    for child in node.children(&mut cur) {
        match child.kind() {
            "string_start" => {
                let (is_plain, is_raw) = is_plain_str_prefix(literal(src, child));
                if !is_plain {
                    return None;
                }
                raw = is_raw;
                let (_, end) = byte_bounds(child);
                start_end = Some(end);
            }
            "string_end" => {
                let (start, _) = byte_bounds(child);
                end_start = Some(start);
            }
            "interpolation" => return None,
            _ => {}
        }
    }
    let (from, to) = (start_end?, end_start?);
    if to < from {
        return None;
    }
    Some(crate::python::text::decode_str(
        slice_str(src, from, to),
        raw,
    ))
}

fn resolve_name_segment(ctx: &ExtractCtx<'_>, expr: Node<'_>) -> NameSegment {
    let node = unwrap_paren(expr);
    if let Some(lit) = plain_string_literal(ctx.src, ctx.lines, node) {
        return NameSegment::Identifier(NamePart {
            text: lit.text,
            quoted: false,
            span: lit.span,
        });
    }
    if node.kind() == "identifier"
        && let Some(id) = ident(ctx.src, node)
        && let Some(resolved) = ctx.env.consts.lookup(id)
    {
        return NameSegment::Identifier(NamePart {
            text: resolved.text.clone(),
            quoted: false,
            span: resolved.span,
        });
    }
    NameSegment::Placeholder(Placeholder {
        name: expr_label(ctx.src, node, 0),
        style: PlaceholderStyle::HostExpression,
        span: ctx.node_span(node),
    })
}

fn root_module_name<'a>(src: &'a str, mod_node: Node<'_>) -> Option<&'a str> {
    if mod_node.kind() == "relative_import" {
        return None;
    }
    if mod_node.kind() == "dotted_name" {
        let first = mod_node.named_child(0)?;
        return ident(src, first).or_else(|| Some(literal(src, first)));
    }
    ident(src, mod_node).or_else(|| Some(literal(src, mod_node)))
}

fn is_sqlalchemy_root(root_name: Option<&str>) -> bool {
    matches!(
        root_name,
        Some("sqlalchemy" | "sqlmodel" | "flask_sqlalchemy" | "geoalchemy2")
    )
}

fn observe_import_stmt(src: &str, node: Node<'_>, env: &mut ModuleEnv) {
    match node.kind() {
        "import_statement" => {
            for ch in named_children_vec(node) {
                if ch.kind() == "aliased_import" {
                    let Some(mod_node) = ch.child_by_field_name("name") else {
                        continue;
                    };
                    let alias_node = ch.child_by_field_name("alias").unwrap_or(mod_node);
                    let bound = ident(src, alias_node).or_else(|| Some(literal(src, alias_node)));
                    let Some(bound_name) = bound else {
                        continue;
                    };
                    if is_sqlalchemy_root(root_module_name(src, mod_node)) {
                        env.sa_aliases.insert(bound_name.to_owned());
                    } else {
                        env.consts.poison(bound_name);
                    }
                } else if ch.kind() == "dotted_name"
                    && let Some(root) = root_module_name(src, ch)
                {
                    if is_sqlalchemy_root(Some(root)) {
                        env.sa_aliases.insert(root.to_owned());
                    } else {
                        env.consts.poison(root);
                    }
                }
            }
        }
        "import_from_statement" => {
            let is_sa = node
                .child_by_field_name("module_name")
                .is_some_and(|m| is_sqlalchemy_root(root_module_name(src, m)));
            let mut past_module = false;
            let mut cur = node.walk();
            for ch in node.children(&mut cur) {
                if ch.kind() == "import" {
                    past_module = true;
                    continue;
                }
                if !past_module || ch.kind() == "comment" || !ch.is_named() {
                    continue;
                }
                let (orig_name, bound_name) = if ch.kind() == "aliased_import" {
                    let Some(orig_n) = ch.child_by_field_name("name") else {
                        continue;
                    };
                    let alias_n = ch.child_by_field_name("alias").unwrap_or(orig_n);
                    let orig = ident(src, orig_n).or_else(|| Some(literal(src, orig_n)));
                    let bound = ident(src, alias_n).or_else(|| Some(literal(src, alias_n)));
                    match (orig, bound) {
                        (Some(o), Some(b)) => (o, b),
                        _ => continue,
                    }
                } else {
                    let Some(name) = ident(src, ch).or_else(|| Some(literal(src, ch))) else {
                        continue;
                    };
                    (name, name)
                };
                env.consts.poison(bound_name);
                env.table_args_consts
                    .insert(bound_name.to_owned(), TableArgsConst::Unknown);
                if orig_name == "Table" {
                    if is_sa {
                        env.table_from_non_sa.remove(bound_name);
                        env.table_from_sa.insert(bound_name.to_owned());
                    } else {
                        env.table_from_sa.remove(bound_name);
                        env.table_from_non_sa.insert(bound_name.to_owned());
                    }
                } else if is_sa && orig_name == "MetaData" {
                    env.metadata_callees.insert(bound_name.to_owned());
                } else if is_sa && orig_name == "declarative_base" {
                    env.declarative_base_callees.insert(bound_name.to_owned());
                }
            }
        }
        _ => {}
    }
}

fn parse_metadata_schema_state(
    src: &str,
    lines: &LineIndex,
    env: &ModuleEnv,
    expr: Node<'_>,
) -> Option<MetaDataSchemaState> {
    let call = unwrap_paren(expr);
    if call.kind() == "identifier"
        && let Some(id) = ident(src, call)
    {
        return env.metadata_schemas.get(id).cloned();
    }
    if call.kind() != "call" {
        return None;
    }
    let callee = callee_short_name(src, call.child_by_field_name("function")?)?;
    if !env.has_metadata_callee(callee) {
        return None;
    }
    let args = call.child_by_field_name("arguments")?;
    let mut schema_node = None;
    let mut has_splat = false;
    for ch in named_children_vec(args) {
        if ch.kind() == "dictionary_splat" {
            has_splat = true;
        } else if ch.kind() == "keyword_argument"
            && let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            )
            && ident(src, k) == Some("schema")
        {
            schema_node = Some(v);
        }
    }
    if let Some(v) = schema_node {
        let seg = resolve_name_segment_with_env(src, lines, env, v);
        return Some(match &seg {
            NameSegment::Placeholder(p) if p.name.is_none() => MetaDataSchemaState::Unknown,
            NameSegment::Identifier(p) if p.text.len() > MAX_SHARED_STRING_BYTES => {
                MetaDataSchemaState::Unknown
            }
            _ => MetaDataSchemaState::Known(seg),
        });
    }
    if has_splat {
        return Some(MetaDataSchemaState::Unknown);
    }
    Some(MetaDataSchemaState::Empty)
}

fn parse_metadata_schema(
    src: &str,
    lines: &LineIndex,
    env: &ModuleEnv,
    expr: Node<'_>,
) -> Option<NameSegment> {
    match parse_metadata_schema_state(src, lines, env, expr) {
        Some(MetaDataSchemaState::Known(seg)) => Some(seg),
        _ => None,
    }
}

fn parse_declarative_base_schema_state(
    src: &str,
    lines: &LineIndex,
    env: &ModuleEnv,
    expr: Node<'_>,
) -> Option<MetaDataSchemaState> {
    let call = unwrap_paren(expr);
    if call.kind() != "call" {
        return None;
    }
    let callee = callee_short_name(src, call.child_by_field_name("function")?)?;
    if !env.has_declarative_base_callee(callee) {
        return None;
    }
    let args = call.child_by_field_name("arguments")?;
    for ch in named_children_vec(args) {
        if ch.kind() == "keyword_argument"
            && let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            )
            && ident(src, k) == Some("metadata")
        {
            return parse_metadata_schema_state(src, lines, env, v)
                .or(Some(MetaDataSchemaState::Unknown));
        }
    }
    Some(MetaDataSchemaState::Empty)
}

fn resolve_name_segment_with_env(
    src: &str,
    lines: &LineIndex,
    env: &ModuleEnv,
    expr: Node<'_>,
) -> NameSegment {
    let node = unwrap_paren(expr);
    if let Some(lit) = plain_string_literal(src, lines, node) {
        return NameSegment::Identifier(NamePart {
            text: lit.text,
            quoted: false,
            span: lit.span,
        });
    }
    if node.kind() == "identifier"
        && let Some(id) = ident(src, node)
        && let Some(resolved) = env.consts.lookup(id)
    {
        return NameSegment::Identifier(NamePart {
            text: resolved.text.clone(),
            quoted: false,
            span: resolved.span,
        });
    }
    let (start, end) = byte_bounds(node);
    NameSegment::Placeholder(Placeholder {
        name: expr_label(src, node, 0),
        style: PlaceholderStyle::HostExpression,
        span: lines.span(start, end),
    })
}

fn poison_target_pattern(src: &str, node: Node<'_>, env: &mut ModuleEnv, depth: usize) {
    if depth >= 32 {
        return;
    }
    if matches!(node.kind(), "identifier" | "keyword_identifier") {
        if let Some(id) = ident(src, node) {
            env.consts.poison(id);
            env.table_args_consts
                .insert(id.to_owned(), TableArgsConst::Unknown);
            env.metadata_schemas
                .insert(id.to_owned(), MetaDataSchemaState::Unknown);
            if env.base_schemas.remove(id).is_some() {
                env.unknown_schema_bases.insert(id.to_owned());
            }
        }
        return;
    }
    let mut cur = node.walk();
    for ch in node.named_children(&mut cur) {
        if ch.kind() != "comment" {
            poison_target_pattern(src, ch, env, depth + 1);
        }
    }
}

fn parse_table_args_const(
    src: &str,
    lines: &LineIndex,
    env: &ModuleEnv,
    rhs: Node<'_>,
) -> TableArgsConst {
    let node = unwrap_paren(rhs);
    if node.kind() == "identifier"
        && let Some(id) = ident(src, node)
    {
        return env
            .table_args_consts
            .get(id)
            .cloned()
            .unwrap_or(TableArgsConst::Unknown);
    }
    let mut schema: Option<NameSegment> = None;
    let mut comment: Option<(String, SqlSpan)> = None;
    let mut has_splat = false;
    match node.kind() {
        "dictionary" => {
            for pair in named_children_vec(node) {
                if pair.kind() == "dictionary_splat" {
                    has_splat = true;
                    continue;
                }
                if pair.kind() == "pair"
                    && let (Some(k), Some(v)) = (
                        pair.child_by_field_name("key"),
                        pair.child_by_field_name("value"),
                    )
                    && let Some(key_lit) = plain_string_literal(src, lines, k)
                {
                    if AsRef::<[u8]>::as_ref(&key_lit.text) == b"schema" {
                        schema = Some(resolve_name_segment_with_env(src, lines, env, v));
                    } else if AsRef::<[u8]>::as_ref(&key_lit.text) == b"comment"
                        && let Some(c) = comment_string_literal(src, v)
                    {
                        let (start, end) = byte_bounds(v);
                        comment = Some((c, lines.span(start, end)));
                    }
                }
            }
            if schema.is_none() && has_splat {
                return TableArgsConst::Unknown;
            }
            TableArgsConst::Known { schema, comment }
        }
        "call" => {
            let Some(callee) = node
                .child_by_field_name("function")
                .and_then(|f| callee_short_name(src, f))
            else {
                return TableArgsConst::Unknown;
            };
            if callee != "dict" {
                return TableArgsConst::Unknown;
            }
            if let Some(args) = node.child_by_field_name("arguments") {
                for ch in named_children_vec(args) {
                    if ch.kind() == "dictionary_splat" {
                        has_splat = true;
                    } else if ch.kind() == "keyword_argument"
                        && let (Some(k), Some(v)) = (
                            ch.child_by_field_name("name"),
                            ch.child_by_field_name("value"),
                        )
                        && let Some(kw) = ident(src, k)
                    {
                        if kw == "schema" {
                            schema = Some(resolve_name_segment_with_env(src, lines, env, v));
                        } else if kw == "comment"
                            && let Some(c) = comment_string_literal(src, v)
                        {
                            let (start, end) = byte_bounds(v);
                            comment = Some((c, lines.span(start, end)));
                        }
                    }
                }
            }
            if schema.is_none() && has_splat {
                return TableArgsConst::Unknown;
            }
            TableArgsConst::Known { schema, comment }
        }
        _ => TableArgsConst::Unknown,
    }
}

fn observe_top_level_assign(src: &str, node: Node<'_>, lines: &LineIndex, env: &mut ModuleEnv) {
    if node.kind() == "augmented_assignment" {
        if let Some(left) = node.child_by_field_name("left") {
            poison_target_pattern(src, left, env, 0);
        }
        return;
    }
    if node.kind() != "assignment" {
        return;
    }
    let Some(left) = node.child_by_field_name("left") else {
        return;
    };
    let Some(right) = node.child_by_field_name("right") else {
        return;
    };
    if left.kind() != "identifier" {
        poison_target_pattern(src, left, env, 0);
        return;
    }
    let Some(id) = ident(src, left) else {
        return;
    };
    if let Some(meta_state) = parse_metadata_schema_state(src, lines, env, right) {
        env.metadata_schemas.insert(id.to_owned(), meta_state);
        env.consts.poison(id);
        env.table_args_consts
            .insert(id.to_owned(), TableArgsConst::Unknown);
        return;
    }
    if let Some(base_state) = parse_declarative_base_schema_state(src, lines, env, right) {
        match base_state {
            MetaDataSchemaState::Known(schema) => {
                env.base_schemas.insert(id.to_owned(), schema);
                env.unknown_schema_bases.remove(id);
            }
            MetaDataSchemaState::Empty => {
                env.base_schemas.remove(id);
                env.unknown_schema_bases.remove(id);
            }
            MetaDataSchemaState::Unknown => {
                env.base_schemas.remove(id);
                env.unknown_schema_bases.insert(id.to_owned());
            }
        }
        env.consts.poison(id);
        env.table_args_consts
            .insert(id.to_owned(), TableArgsConst::Unknown);
        return;
    }
    let mut ta_const = parse_table_args_const(src, lines, env, right);
    if let TableArgsConst::Known { schema, comment } = &ta_const
        && (comment
            .as_ref()
            .is_some_and(|(c, _)| c.len() > MAX_SHARED_STRING_BYTES)
            || matches!(schema, Some(NameSegment::Identifier(p)) if p.text.len() > MAX_SHARED_STRING_BYTES))
    {
        ta_const = TableArgsConst::Unknown;
    }
    env.table_args_consts.insert(id.to_owned(), ta_const);
    env.consts
        .record_assign(id, plain_string_literal(src, lines, right));
}

fn poison_assigned_names(src: &str, node: Node<'_>, env: &mut ModuleEnv, depth: usize) {
    if depth >= 32 {
        return;
    }
    match node.kind() {
        "assignment" | "augmented_assignment" | "for_statement" => {
            if let Some(left) = node.child_by_field_name("left") {
                poison_target_pattern(src, left, env, 0);
            }
        }
        "with_item" | "as_pattern" => {
            if let Some(alias) = node.child_by_field_name("alias") {
                poison_target_pattern(src, alias, env, 0);
            }
        }
        _ => {}
    }
    let mut cur = node.walk();
    for child in node.named_children(&mut cur) {
        if !matches!(
            child.kind(),
            "comment" | "class_definition" | "function_definition"
        ) {
            poison_assigned_names(src, child, env, depth + 1);
        }
    }
}

enum SegPiece {
    Literal {
        text: String,
        start: usize,
        end: usize,
    },
    Placeholder(Placeholder, usize, usize),
}

struct PendingSeg {
    pieces: Vec<SegPiece>,
}

impl PendingSeg {
    const fn new() -> Self {
        Self { pieces: Vec::new() }
    }

    fn push_lit(&mut self, text: &str, start: usize, end: usize) {
        if !text.is_empty() && end > start {
            self.pieces.push(SegPiece::Literal {
                text: text.to_owned(),
                start,
                end,
            });
        }
    }

    fn push_placeholder(&mut self, ph: Placeholder, start: usize, end: usize) {
        self.pieces.push(SegPiece::Placeholder(ph, start, end));
    }

    fn into_segment(self, ctx: &ExtractCtx<'_>) -> Option<(NameSegment, bool)> {
        if self.pieces.is_empty() {
            return None;
        }
        if self.pieces.len() == 1 {
            return match self.pieces.into_iter().next()? {
                SegPiece::Literal { text, start, end } => Some((
                    NameSegment::Identifier(NamePart {
                        text,
                        quoted: false,
                        span: ctx.lines.span(start, end),
                    }),
                    false,
                )),
                SegPiece::Placeholder(ph, _, _) => Some((NameSegment::Placeholder(ph), true)),
            };
        }
        let mut placeholders = Vec::new();
        let mut start = usize::MAX;
        let mut end = 0usize;
        for piece in &self.pieces {
            match piece {
                SegPiece::Literal {
                    start: s, end: e, ..
                } => {
                    start = start.min(*s);
                    end = end.max(*e);
                }
                SegPiece::Placeholder(ph, s, e) => {
                    start = start.min(*s);
                    end = end.max(*e);
                    placeholders.push(ph.clone());
                }
            }
        }
        let has_ph = !placeholders.is_empty();
        let seg = NameSegment::Mixed {
            written: slice_str(ctx.src, start, end).to_owned(),
            placeholders,
            span: ctx.lines.span(start, end),
        };
        Some((seg, has_ph))
    }
}

fn split_dot_literal(
    ctx: &ExtractCtx<'_>,
    node: Node<'_>,
    current: &mut PendingSeg,
    out: &mut Vec<PendingSeg>,
) {
    if node_contains_escape_sequence(node) {
        return;
    }
    let text = literal(ctx.src, node);
    let (node_start, _) = byte_bounds(node);
    let bytes = AsRef::<[u8]>::as_ref(text);
    let mut seg_start = 0usize;
    let mut idx = 0usize;
    while idx < bytes.len() {
        if bytes[idx] == b'.' {
            if idx > seg_start {
                current.push_lit(
                    slice_str(text, seg_start, idx),
                    node_start + seg_start,
                    node_start + idx,
                );
            }
            if !current.pieces.is_empty() {
                out.push(std::mem::replace(current, PendingSeg::new()));
            }
            seg_start = idx + 1;
        }
        idx += 1;
    }
    if bytes.len() > seg_start {
        current.push_lit(
            slice_str(text, seg_start, bytes.len()),
            node_start + seg_start,
            node_start + bytes.len(),
        );
    }
}

/// The most dotted parts of a foreign-key string that are read.
const MAX_FK_STRING_SEGMENTS: usize = 4;

fn split_const_fk_string(
    ctx: &ExtractCtx<'_>,
    text: &str,
    base_byte_u32: u32,
) -> Option<Vec<(NameSegment, bool)>> {
    let base_byte = usize::try_from(base_byte_u32).ok()?;
    let bytes = AsRef::<[u8]>::as_ref(text);
    let mut out = Vec::new();
    let mut seg_start = 0usize;
    let mut idx = 0usize;
    while idx < bytes.len() {
        if bytes[idx] == b'.' {
            // `schema.table.column` has at most three parts; a longer dotted
            // string is not a reference to read.
            if out.len() >= MAX_FK_STRING_SEGMENTS {
                return None;
            }
            if idx > seg_start {
                out.push((
                    NameSegment::Identifier(NamePart {
                        text: slice_str(text, seg_start, idx).to_owned(),
                        quoted: false,
                        span: ctx.lines.span(base_byte + seg_start, base_byte + idx),
                    }),
                    false,
                ));
            }
            seg_start = idx + 1;
        }
        idx += 1;
    }
    if bytes.len() > seg_start {
        out.push((
            NameSegment::Identifier(NamePart {
                text: slice_str(text, seg_start, bytes.len()).to_owned(),
                quoted: false,
                span: ctx
                    .lines
                    .span(base_byte + seg_start, base_byte + bytes.len()),
            }),
            false,
        ));
    }
    (!out.is_empty()).then_some(out)
}

fn collect_string_pieces(
    ctx: &ExtractCtx<'_>,
    node: Node<'_>,
    split_dots: bool,
    current: &mut PendingSeg,
    out: &mut Vec<PendingSeg>,
) -> bool {
    let string_nodes = if node.kind() == "concatenated_string" {
        named_children_vec(node)
    } else if node.kind() == "string" {
        vec![node]
    } else {
        return false;
    };
    for snode in string_nodes {
        if snode.kind() != "string" {
            return false;
        }
        let mut cur = snode.walk();
        for child in snode.children(&mut cur) {
            match child.kind() {
                "string_start" => {
                    for &b in AsRef::<[u8]>::as_ref(literal(ctx.src, child)) {
                        if matches!(b, b'b' | b'B') {
                            return false;
                        }
                    }
                }
                "string_content" => {
                    if node_contains_escape_sequence(child) {
                        return false;
                    }
                    if split_dots {
                        split_dot_literal(ctx, child, current, out);
                    } else {
                        let (start, end) = byte_bounds(child);
                        current.push_lit(literal(ctx.src, child), start, end);
                    }
                }
                "interpolation" => {
                    let Some(inner) = child.child_by_field_name("expression") else {
                        return false;
                    };
                    let (start, end) = byte_bounds(child);
                    current.push_placeholder(
                        Placeholder {
                            name: expr_label(ctx.src, inner, 0),
                            style: PlaceholderStyle::HostExpression,
                            span: ctx.lines.span(start, end),
                        },
                        start,
                        end,
                    );
                }
                "escape_sequence" => return false,
                _ => {}
            }
        }
    }
    true
}

fn parse_fk_string_segments(
    ctx: &ExtractCtx<'_>,
    expr: Node<'_>,
) -> Option<Vec<(NameSegment, bool)>> {
    let node = unwrap_paren(expr);
    if node.kind() == "identifier"
        && let Some(id) = ident(ctx.src, node)
        && let Some(resolved) = ctx.env.consts.lookup(id)
    {
        return split_const_fk_string(ctx, &resolved.text, resolved.span.start_byte);
    }

    let mut out = Vec::new();
    let mut current = PendingSeg::new();
    if !collect_string_pieces(ctx, node, true, &mut current, &mut out) {
        return None;
    }
    if !current.pieces.is_empty() {
        out.push(current);
    }
    let mut finalized = Vec::with_capacity(out.len());
    for pending in out {
        finalized.push(pending.into_segment(ctx)?);
    }
    (!finalized.is_empty()).then_some(finalized)
}

struct ForeignKeySpec {
    target_name: SqlName,
    target_columns: Vec<ColumnRef>,
    span: SqlSpan,
    certainty: Certainty,
}

fn assemble_table_name(ctx: &ExtractCtx<'_>, segs: Vec<(NameSegment, bool)>) -> Option<SqlName> {
    let mut iter = segs.into_iter().rev();
    let (object, obj_interp) = iter.next()?;
    let (schema, schema_interp) = iter.next().map_or((None, false), |(s, i)| (Some(s), i));
    let (database, db_interp) = iter.next().map_or((None, false), |(s, i)| (Some(s), i));
    let (server, srv_interp) = iter.next().map_or((None, false), |(s, i)| (Some(s), i));

    let any_interp = obj_interp || schema_interp || db_interp || srv_interp;
    let obj_span = object.span();
    let span = if any_interp {
        obj_span
    } else {
        let first_span = server
            .as_ref()
            .or(database.as_ref())
            .or(schema.as_ref())
            .map_or(obj_span, NameSegment::span);
        ctx.lines.span(
            usize::try_from(first_span.start_byte).unwrap_or(0),
            usize::try_from(obj_span.end_byte).unwrap_or(0),
        )
    };

    Some(SqlName {
        server,
        database,
        schema,
        package: None,
        object,
        column: None,
        db_link: None,
        span,
    })
}

fn parse_foreign_key_call(ctx: &ExtractCtx<'_>, call: Node<'_>) -> Option<ForeignKeySpec> {
    let args = call.child_by_field_name("arguments")?;
    let mut first_arg: Option<Node<'_>> = None;
    for child in named_children_vec(args) {
        if child.kind() == "keyword_argument" {
            if let Some(kw) = child.child_by_field_name("name")
                && ident(ctx.src, kw) == Some("column")
                && first_arg.is_none()
            {
                first_arg = child.child_by_field_name("value");
            }
        } else if first_arg.is_none() {
            first_arg = Some(child);
        }
    }
    let mut segments = parse_fk_string_segments(ctx, first_arg?)?;
    if segments.len() >= 2 {
        let (col_seg, _) = segments.pop()?;
        let col_ref = ColumnRef {
            span: col_seg.span(),
            name: col_seg,
        };
        let target_name = assemble_table_name(ctx, segments)?;
        let certainty = Certainty::Certain
            .with_name(&target_name)
            .with_segment(&col_ref.name);
        Some(ForeignKeySpec {
            target_name,
            target_columns: vec![col_ref],
            span: ctx.node_span(call),
            certainty,
        })
    } else {
        let target_name = assemble_table_name(ctx, segments)?;
        let certainty = Certainty::Certain.with_name(&target_name);
        Some(ForeignKeySpec {
            target_name,
            target_columns: Vec::new(),
            span: ctx.node_span(call),
            certainty,
        })
    }
}

fn is_non_type_column_helper(name: &str) -> bool {
    matches!(
        name,
        "ForeignKey" | "CheckConstraint" | "Identity" | "Computed" | "Sequence" | "FetchedValue"
    )
}

fn is_schema_construct_call(src: &str, node: Node<'_>) -> bool {
    let inner = unwrap_paren(node);
    if inner.kind() != "call" {
        return false;
    }
    let Some(callee) = inner
        .child_by_field_name("function")
        .and_then(|f| callee_short_name(src, f))
    else {
        return false;
    };
    matches!(
        callee,
        "Column"
            | "mapped_column"
            | "PrimaryKeyConstraint"
            | "UniqueConstraint"
            | "ForeignKeyConstraint"
            | "Index"
            | "CheckConstraint"
    )
}

fn format_column_type(ctx: &ExtractCtx<'_>, node: Node<'_>) -> Option<String> {
    let node = unwrap_paren(node);
    match node.kind() {
        "identifier" | "keyword_identifier" => ident(ctx.src, node).map(str::to_owned),
        "attribute" => expr_label(ctx.src, node, 0),
        "call" => {
            let callee = callee_short_name(ctx.src, node.child_by_field_name("function")?)?;
            if is_non_type_column_helper(callee) || callee == "quoted_name" {
                return None;
            }
            limits::kept_str(literal(ctx.src, node)).or_else(|| Some(callee.to_owned()))
        }
        _ => None,
    }
}

fn parse_bool_node(node: Node<'_>) -> Option<bool> {
    match unwrap_paren(node).kind() {
        "true" => Some(true),
        "false" => Some(false),
        _ => None,
    }
}

fn parse_quoted_name_call(ctx: &ExtractCtx<'_>, expr: Node<'_>) -> Option<NameSegment> {
    let call = unwrap_paren(expr);
    if call.kind() != "call" {
        return None;
    }
    let callee = callee_short_name(ctx.src, call.child_by_field_name("function")?)?;
    if callee != "quoted_name" {
        return None;
    }
    let args = call.child_by_field_name("arguments")?;
    let mut pos = Vec::new();
    let mut quote_flag = true;
    for ch in named_children_vec(args) {
        if ch.kind() == "keyword_argument" {
            if let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            ) {
                match ident(ctx.src, k) {
                    Some("value") if pos.is_empty() => pos.push(v),
                    Some("quote") => quote_flag = parse_bool_node(v).unwrap_or(true),
                    _ => {}
                }
            }
        } else if !matches!(ch.kind(), "list_splat" | "dictionary_splat") {
            pos.push(ch);
        }
    }
    if let Some(&q_arg) = pos.get(1) {
        quote_flag = parse_bool_node(q_arg).unwrap_or(quote_flag);
    }
    let name_arg = *pos.first()?;
    if let Some(lit) = plain_string_literal(ctx.src, ctx.lines, name_arg) {
        return Some(NameSegment::Identifier(NamePart {
            text: lit.text,
            quoted: quote_flag,
            span: lit.span,
        }));
    }
    Some(resolve_explicit_ident_or_fstring(ctx, name_arg))
}

fn resolve_explicit_ident_or_fstring(ctx: &ExtractCtx<'_>, expr: Node<'_>) -> NameSegment {
    let node = unwrap_paren(expr);
    if let Some(quoted_seg) = parse_quoted_name_call(ctx, node) {
        return quoted_seg;
    }
    if let Some(lit) = plain_string_literal(ctx.src, ctx.lines, node) {
        return NameSegment::Identifier(NamePart {
            text: lit.text,
            quoted: false,
            span: lit.span,
        });
    }
    if matches!(node.kind(), "string" | "concatenated_string") {
        let mut out = Vec::new();
        let mut cur = PendingSeg::new();
        if collect_string_pieces(ctx, node, false, &mut cur, &mut out)
            && let Some((seg, _)) = cur.into_segment(ctx)
        {
            return seg;
        }
    }
    resolve_name_segment(ctx, node)
}

#[derive(Default)]
struct ColumnFlags {
    bits: ColFlagBits,
    nullable: Option<bool>,
    data_type: Option<String>,
    comment: Option<String>,
    comment_span: Option<SqlSpan>,
}

struct ExtractedColumn {
    col_seg: NameSegment,
    data_type: Option<String>,
    nullable: Option<bool>,
    bits: ColFlagBits,
    foreign_keys: Vec<ForeignKeySpec>,
    comment: Option<(String, SqlSpan)>,
    decl_span: SqlSpan,
    stmt_span: SqlSpan,
}

fn apply_column_kwarg(
    ctx: &ExtractCtx<'_>,
    kw_name: &str,
    val: Node<'_>,
    explicit_name: &mut Option<NameSegment>,
    has_explicit_name: &mut bool,
    flags: &mut ColumnFlags,
) {
    match kw_name {
        "name" => {
            *has_explicit_name = true;
            if explicit_name.is_none() {
                *explicit_name = Some(resolve_explicit_ident_or_fstring(ctx, val));
            }
        }
        "type_" => {
            if flags.data_type.is_none() {
                flags.data_type = format_column_type(ctx, val);
            }
        }
        "primary_key" => flags
            .bits
            .set(FLAG_PRIMARY_KEY, parse_bool_node(val).unwrap_or(false)),
        "unique" => flags
            .bits
            .set(FLAG_UNIQUE, parse_bool_node(val).unwrap_or(false)),
        "index" => flags
            .bits
            .set(FLAG_INDEX, parse_bool_node(val).unwrap_or(false)),
        "nullable" => flags.nullable = parse_bool_node(val),
        "default" | "server_default" => flags.bits.set(FLAG_HAS_DEFAULT, true),
        "comment" => {
            if let Some(txt) = comment_string_literal(ctx.src, val) {
                flags.comment = Some(txt);
                flags.comment_span = Some(ctx.node_span(val));
            }
        }
        _ => {}
    }
}

fn first_pos_is_explicit_col_name(
    ctx: &ExtractCtx<'_>,
    first: Node<'_>,
    second: Option<Node<'_>>,
) -> bool {
    let unwrapped = unwrap_paren(first);
    if matches!(unwrapped.kind(), "string" | "concatenated_string") {
        return true;
    }
    if unwrapped.kind() == "call"
        && unwrapped
            .child_by_field_name("function")
            .and_then(|f| callee_short_name(ctx.src, f))
            == Some("quoted_name")
    {
        return true;
    }
    if matches!(unwrapped.kind(), "identifier" | "attribute")
        && let Some(snd) = second
        && format_column_type(ctx, snd).is_some()
    {
        return true;
    }
    false
}

fn observe_column_other_pos_arg(
    ctx: &ExtractCtx<'_>,
    arg: Node<'_>,
    flags: &mut ColumnFlags,
    foreign_keys: &mut Vec<ForeignKeySpec>,
) {
    let unwrapped = unwrap_paren(arg);
    if unwrapped.kind() == "call"
        && let Some(arg_callee) = unwrapped
            .child_by_field_name("function")
            .and_then(|f| callee_short_name(ctx.src, f))
    {
        if arg_callee == "ForeignKey" {
            if let Some(fk) = parse_foreign_key_call(ctx, unwrapped) {
                foreign_keys.push(fk);
            }
            return;
        }
        if flags.data_type.is_none() {
            flags.data_type = format_column_type(ctx, unwrapped);
        }
        return;
    }
    if flags.data_type.is_none() {
        flags.data_type = format_column_type(ctx, unwrapped);
    }
}

/// The node under parentheses and `type` wrappers: tree-sitter-python wraps
/// every annotation in a `type` node.
fn unwrap_type(mut node: Node<'_>) -> Node<'_> {
    for _ in 0..32 {
        node = unwrap_paren(node);
        if node.kind() != "type" {
            break;
        }
        let Some(inner) = node.named_child(0) else {
            break;
        };
        node = inner;
    }
    node
}

/// The head and the first argument of `Head[arg]`, written as a `subscript`
/// (an expression) or as a `generic_type` (inside an annotation).
fn subscript_parts(node: Node<'_>) -> Option<(Node<'_>, Node<'_>)> {
    match node.kind() {
        "subscript" => Some((
            node.child_by_field_name("value")?,
            node.child_by_field_name("subscript")?,
        )),
        "generic_type" => {
            let params = node.named_child(1)?;
            (params.kind() == "type_parameter")
                .then(|| Some((node.named_child(0)?, params.named_child(0)?)))
                .flatten()
        }
        _ => None,
    }
}

fn format_mapped_annotation_type(
    ctx: &ExtractCtx<'_>,
    ann: Node<'_>,
) -> (Option<String>, Option<bool>) {
    let Some((base, sub)) = subscript_parts(unwrap_type(ann)) else {
        return (None, None);
    };
    if callee_short_name(ctx.src, base) != Some("Mapped") {
        return (None, None);
    }
    let inner = unwrap_type(sub);
    match inner.kind() {
        "identifier" | "attribute" => (expr_label(ctx.src, inner, 0), None),
        "subscript" | "generic_type" => {
            let parts = subscript_parts(inner);
            let outer = parts.and_then(|(v, _)| callee_short_name(ctx.src, v));
            if outer == Some("Optional") {
                let inner_ty = parts.and_then(|(_, arg)| expr_label(ctx.src, unwrap_type(arg), 0));
                (inner_ty, Some(true))
            } else {
                (limits::kept_str(literal(ctx.src, inner)), None)
            }
        }
        "binary_operator" => {
            let left = inner.child_by_field_name("left").map(unwrap_type);
            let right = inner.child_by_field_name("right").map(unwrap_type);
            let is_opt = right.is_some_and(|r| r.kind() == "none");
            let ty = left.and_then(|l| expr_label(ctx.src, l, 0));
            (ty, is_opt.then_some(true))
        }
        _ => (None, None),
    }
}

fn extract_column_from_call(
    ctx: &ExtractCtx<'_>,
    fallback_ident: Option<Node<'_>>,
    annotation: Option<Node<'_>>,
    call: Node<'_>,
    stmt_span: SqlSpan,
) -> Option<ExtractedColumn> {
    let call = unwrap_paren(call);
    if call.kind() != "call" {
        return None;
    }
    let callee = callee_short_name(ctx.src, call.child_by_field_name("function")?)?;
    if !matches!(callee, "Column" | "mapped_column") {
        return None;
    }
    let args_node = call.child_by_field_name("arguments")?;

    let mut pos_nodes = Vec::new();
    let mut explicit_name: Option<NameSegment> = None;
    let mut has_explicit_name = false;
    let mut flags = ColumnFlags::default();
    let mut foreign_keys = Vec::new();

    for child in named_children_vec(args_node) {
        if child.kind() == "keyword_argument" {
            if let (Some(k), Some(v)) = (
                child.child_by_field_name("name"),
                child.child_by_field_name("value"),
            ) && let Some(kw) = ident(ctx.src, k)
            {
                apply_column_kwarg(
                    ctx,
                    kw,
                    v,
                    &mut explicit_name,
                    &mut has_explicit_name,
                    &mut flags,
                );
            }
            continue;
        }
        if matches!(child.kind(), "list_splat" | "dictionary_splat") {
            continue;
        }
        pos_nodes.push(child);
    }

    let first_is_name = if let Some(&first) = pos_nodes.first() {
        !has_explicit_name && first_pos_is_explicit_col_name(ctx, first, pos_nodes.get(1).copied())
    } else {
        false
    };
    if first_is_name && let Some(&first) = pos_nodes.first() {
        has_explicit_name = true;
        explicit_name = Some(resolve_explicit_ident_or_fstring(ctx, first));
    }

    let start_idx = usize::from(first_is_name);
    for &arg in pos_nodes.iter().skip(start_idx) {
        observe_column_other_pos_arg(ctx, arg, &mut flags, &mut foreign_keys);
    }

    if (flags.data_type.is_none() || flags.nullable.is_none())
        && let Some(ann) = annotation
    {
        let (ann_ty, ann_null) = format_mapped_annotation_type(ctx, ann);
        if flags.data_type.is_none() {
            flags.data_type = ann_ty;
        }
        if flags.nullable.is_none() {
            flags.nullable = ann_null;
        }
    }

    let col_seg = if let Some(seg) = explicit_name {
        seg
    } else if has_explicit_name {
        return None;
    } else {
        let lhs = fallback_ident?;
        let id = ident(ctx.src, lhs)?;
        NameSegment::Identifier(NamePart {
            text: id.to_owned(),
            quoted: false,
            span: ctx.node_span(lhs),
        })
    };
    let decl_span = col_seg.span();
    Some(ExtractedColumn {
        col_seg,
        data_type: flags.data_type,
        nullable: flags.nullable,
        bits: flags.bits,
        foreign_keys,
        comment: flags.comment.zip(flags.comment_span),
        decl_span,
        stmt_span,
    })
}

fn extract_bare_mapped_column(
    ctx: &ExtractCtx<'_>,
    left: Node<'_>,
    ann: Node<'_>,
    stmt_span: SqlSpan,
) -> Option<ExtractedColumn> {
    let id = ident(ctx.src, left)?;
    let (data_type, nullable) = format_mapped_annotation_type(ctx, ann);
    data_type.as_ref()?;
    let decl_span = ctx.node_span(left);
    Some(ExtractedColumn {
        col_seg: NameSegment::Identifier(NamePart {
            text: id.to_owned(),
            quoted: false,
            span: decl_span,
        }),
        data_type,
        nullable,
        bits: ColFlagBits::default(),
        foreign_keys: Vec::new(),
        comment: None,
        decl_span,
        stmt_span,
    })
}

struct TableConstraint {
    kind: SqlDeclKind,
    name: Option<SqlName>,
    own_columns: Vec<ColumnRef>,
    target_name: Option<SqlName>,
    target_columns: Vec<ColumnRef>,
    span: SqlSpan,
    stmt_span: SqlSpan,
    certainty: Certainty,
}

fn parse_col_ref_list(ctx: &ExtractCtx<'_>, node: Node<'_>) -> (Vec<ColumnRef>, bool) {
    let mut out = Vec::new();
    let mut has_unresolved = false;
    for item in named_children_vec(node) {
        let seg = resolve_explicit_ident_or_fstring(ctx, item);
        if seg.has_placeholder() {
            has_unresolved = true;
        }
        let span = seg.span();
        out.push(ColumnRef { name: seg, span });
    }
    (out, has_unresolved)
}

fn simple_constraint_name(lit: ResolvedString) -> SqlName {
    SqlName::simple(NameSegment::Identifier(NamePart {
        text: lit.text,
        quoted: false,
        span: lit.span,
    }))
}

fn collect_col_refs(ctx: &ExtractCtx<'_>, nodes: &[Node<'_>]) -> (Vec<ColumnRef>, bool) {
    let mut cols = Vec::new();
    let mut has_unresolved = false;
    for &node in nodes {
        let seg = resolve_explicit_ident_or_fstring(ctx, node);
        if seg.has_placeholder() {
            has_unresolved = true;
        }
        let span = seg.span();
        cols.push(ColumnRef { name: seg, span });
    }
    (cols, has_unresolved)
}

fn parse_fk_constraint(
    ctx: &ExtractCtx<'_>,
    pos_nodes: &[Node<'_>],
    kw_name: Option<SqlName>,
    call_span: SqlSpan,
    stmt_span: SqlSpan,
) -> Option<TableConstraint> {
    let (Some(own_list), Some(ref_list)) = (pos_nodes.first(), pos_nodes.get(1)) else {
        return None;
    };
    let (own_columns, own_unresolved) = parse_col_ref_list(ctx, *own_list);
    let mut target_name: Option<SqlName> = None;
    let mut target_columns = Vec::new();
    let mut certainty = if own_unresolved {
        Certainty::Uncertain(super::model::UncertaintyReason::ExternalPlaceholder)
    } else {
        Certainty::Certain
    };
    for item in named_children_vec(*ref_list) {
        let Some(mut segs) = parse_fk_string_segments(ctx, item) else {
            certainty = Certainty::Uncertain(super::model::UncertaintyReason::ExternalPlaceholder);
            continue;
        };
        if segs.len() >= 2 {
            let (col_seg, _) = segs.pop()?;
            certainty = certainty.with_segment(&col_seg);
            target_columns.push(ColumnRef {
                span: col_seg.span(),
                name: col_seg,
            });
            if target_name.is_none() {
                target_name = assemble_table_name(ctx, segs);
            }
        }
    }
    if let Some(target) = target_name.as_ref() {
        certainty = certainty.with_name(target);
    }
    target_name.map(|target| TableConstraint {
        kind: SqlDeclKind::ForeignKey,
        name: kw_name,
        own_columns,
        target_name: Some(target),
        target_columns,
        span: call_span,
        stmt_span,
        certainty,
    })
}

fn parse_table_arg_call(
    ctx: &ExtractCtx<'_>,
    call: Node<'_>,
    stmt_span: SqlSpan,
) -> Option<TableConstraint> {
    let call = unwrap_paren(call);
    if call.kind() != "call" {
        return None;
    }
    let callee = callee_short_name(ctx.src, call.child_by_field_name("function")?)?;
    let args_node = call.child_by_field_name("arguments")?;
    let mut pos_nodes = Vec::new();
    let mut kw_name: Option<SqlName> = None;
    for ch in named_children_vec(args_node) {
        if ch.kind() == "keyword_argument" {
            if let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            ) && ident(ctx.src, k) == Some("name")
                && let Some(lit) = plain_string_literal(ctx.src, ctx.lines, v)
            {
                kw_name = Some(simple_constraint_name(lit));
            }
        } else if !matches!(ch.kind(), "list_splat" | "dictionary_splat") {
            pos_nodes.push(ch);
        }
    }

    let call_span = ctx.node_span(call);
    match callee {
        "PrimaryKeyConstraint" | "UniqueConstraint" => {
            let (own_columns, has_unresolved) = collect_col_refs(ctx, &pos_nodes);
            let kind = if callee == "PrimaryKeyConstraint" {
                SqlDeclKind::PrimaryKey
            } else {
                SqlDeclKind::UniqueKey
            };
            let certainty = if has_unresolved {
                Certainty::Uncertain(super::model::UncertaintyReason::ExternalPlaceholder)
            } else {
                Certainty::Certain
            };
            (!own_columns.is_empty()).then_some(TableConstraint {
                kind,
                name: kw_name,
                own_columns,
                target_name: None,
                target_columns: Vec::new(),
                span: call_span,
                stmt_span,
                certainty,
            })
        }
        "Index" => {
            let head = *pos_nodes.first()?;
            let idx_name = plain_string_literal(ctx.src, ctx.lines, head)
                .map(simple_constraint_name)
                .or(kw_name);
            let tail: Vec<Node<'_>> = pos_nodes.iter().skip(1).copied().collect();
            let (own_columns, has_unresolved) = collect_col_refs(ctx, &tail);
            let certainty = if has_unresolved {
                Certainty::Uncertain(super::model::UncertaintyReason::ExternalPlaceholder)
            } else {
                Certainty::Certain
            };
            (!own_columns.is_empty()).then_some(TableConstraint {
                kind: SqlDeclKind::Index,
                name: idx_name,
                own_columns,
                target_name: None,
                target_columns: Vec::new(),
                span: call_span,
                stmt_span,
                certainty,
            })
        }
        "ForeignKeyConstraint" => {
            parse_fk_constraint(ctx, &pos_nodes, kw_name, call_span, stmt_span)
        }
        _ => None,
    }
}

#[derive(Default)]
struct TableArgs {
    schema: Option<NameSegment>,
    comment: Option<(String, SqlSpan)>,
    constraints: Vec<TableConstraint>,
    unknown_schema_context: bool,
}

fn parse_table_args_dict(ctx: &ExtractCtx<'_>, dict: Node<'_>, out: &mut TableArgs) {
    let mut has_splat = false;
    for pair in named_children_vec(dict) {
        if pair.kind() == "dictionary_splat" {
            has_splat = true;
            continue;
        }
        if pair.kind() != "pair" {
            continue;
        }
        let (Some(key_node), Some(val_node)) = (
            pair.child_by_field_name("key"),
            pair.child_by_field_name("value"),
        ) else {
            continue;
        };
        let Some(key_lit) = plain_string_literal(ctx.src, ctx.lines, key_node) else {
            continue;
        };
        if AsRef::<[u8]>::as_ref(&key_lit.text) == b"schema" {
            out.schema = Some(resolve_name_segment(ctx, val_node));
        } else if AsRef::<[u8]>::as_ref(&key_lit.text) == b"comment"
            && let Some(comment) = comment_string_literal(ctx.src, val_node)
        {
            out.comment = Some((comment, ctx.node_span(val_node)));
        }
    }
    if out.schema.is_none() && has_splat {
        out.unknown_schema_context = true;
    }
}

fn parse_table_args_dict_call(ctx: &ExtractCtx<'_>, call: Node<'_>, out: &mut TableArgs) -> bool {
    let Some(callee) = call
        .child_by_field_name("function")
        .and_then(|f| callee_short_name(ctx.src, f))
    else {
        return false;
    };
    if callee != "dict" {
        return false;
    }
    let Some(args) = call.child_by_field_name("arguments") else {
        return true;
    };
    let mut has_splat = false;
    for ch in named_children_vec(args) {
        if ch.kind() == "dictionary_splat" {
            has_splat = true;
            continue;
        }
        if ch.kind() == "keyword_argument"
            && let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            )
            && let Some(kw) = ident(ctx.src, k)
        {
            if kw == "schema" {
                out.schema = Some(resolve_name_segment(ctx, v));
            } else if kw == "comment"
                && let Some(comment) = comment_string_literal(ctx.src, v)
            {
                out.comment = Some((comment, ctx.node_span(v)));
            }
        }
    }
    if out.schema.is_none() && has_splat {
        out.unknown_schema_context = true;
    }
    true
}

fn parse_table_args(ctx: &ExtractCtx<'_>, rhs: Node<'_>, stmt_span: SqlSpan) -> TableArgs {
    let mut out = TableArgs::default();
    let node = unwrap_paren(rhs);
    if node.kind() == "identifier"
        && let Some(id) = ident(ctx.src, node)
    {
        match ctx.env.table_args_consts.get(id) {
            Some(TableArgsConst::Known { schema, comment }) => {
                out.schema.clone_from(schema);
                out.comment.clone_from(comment);
            }
            Some(TableArgsConst::Unknown) | None => {
                out.unknown_schema_context = true;
            }
        }
        return out;
    }
    if node.kind() == "dictionary" {
        parse_table_args_dict(ctx, node, &mut out);
        return out;
    }
    if node.kind() == "call" && parse_table_args_dict_call(ctx, node, &mut out) {
        return out;
    }
    if node.kind() == "tuple" {
        let mut saw_unknown = false;
        for item in named_children_vec(node) {
            let inner = unwrap_paren(item);
            if inner.kind() == "dictionary" {
                parse_table_args_dict(ctx, inner, &mut out);
            } else if inner.kind() == "call" && parse_table_args_dict_call(ctx, inner, &mut out) {
            } else if let Some(c) = parse_table_arg_call(ctx, inner, stmt_span) {
                out.constraints.push(c);
            } else if inner.kind() == "identifier"
                && let Some(id) = ident(ctx.src, inner)
            {
                match ctx.env.table_args_consts.get(id) {
                    Some(TableArgsConst::Known { schema, comment }) => {
                        if out.schema.is_none() {
                            out.schema.clone_from(schema);
                        }
                        if out.comment.is_none() {
                            out.comment.clone_from(comment);
                        }
                    }
                    Some(TableArgsConst::Unknown) | None => {
                        saw_unknown = true;
                    }
                }
            } else {
                saw_unknown = true;
            }
        }
        if out.schema.is_none() && saw_unknown {
            out.unknown_schema_context = true;
        }
        return out;
    }
    out.unknown_schema_context = true;
    out
}

fn extract_class_bases(src: &str, class_node: Node<'_>) -> Vec<String> {
    let Some(supers) = class_node.child_by_field_name("superclasses") else {
        return Vec::new();
    };
    let mut bases = Vec::new();
    for ch in named_children_vec(supers) {
        if ch.kind() == "keyword_argument" || matches!(ch.kind(), "list_splat" | "dictionary_splat")
        {
            continue;
        }
        let target = if ch.kind() == "subscript" {
            ch.child_by_field_name("value").unwrap_or(ch)
        } else {
            ch
        };
        if let Some(name) = expr_label(src, target, 0) {
            bases.push(name);
        }
    }
    bases
}

fn blank_orm_result(
    ctx: &ExtractCtx<'_>,
    class_name: String,
    bases: Vec<String>,
    no_table: bool,
    table_schema: Option<NameSegment>,
    host_span: SqlSpan,
) -> SqlFileParseResult {
    let recognition = recognize_dialect("", ctx.sql_opts).recognition;
    let dialect = recognition.dialect;
    SqlFileParseResult {
        file_path: ctx.file_path.to_owned(),
        provenance: ParserProvenance {
            schema_version: SQL_RESULT_SCHEMA_VERSION,
            rules_version: SQL_RULES_VERSION,
            grammar_name: format!("sqlalchemy-python-{}", dialect_provenance_name(dialect)),
            grammar_version: env!("CARGO_PKG_VERSION").to_owned(),
        },
        origin: SqlOrigin::OrmClass {
            host_file: ctx.file_path.to_owned(),
            host_language: "python".to_owned(),
            framework: OrmFramework::SqlAlchemy,
            class_name,
            bases,
            no_table,
            table_schema,
            host_span,
        },
        recognition,
        rules: rules_for_dialect(dialect),
        scopes: vec![EnclosingScope::LooseStatement],
        contexts: vec![StatementContext::default()],
        counts: StatementCounts::default(),
        limits_hit: Vec::new(),
        dropped: DroppedCounts::default(),
        migration_markers: Vec::new(),
        statements: Vec::new(),
        unread_data: Vec::new(),
        skipped: Vec::new(),
        dynamic_sql: Vec::new(),
        declarations: Vec::new(),
        usages: Vec::new(),
        lineage: Vec::new(),
        descriptions: Vec::new(),
    }
}

struct ResultBuffer {
    result: SqlFileParseResult,
    estimated_bytes: usize,
    prior_facts: u32,
    max_facts: u32,
    max_result_bytes: usize,
    hit_limit: Option<LimitHit>,
    decl_overflows: u32,
    desc_overflows: u32,
}

impl ResultBuffer {
    fn new(result: SqlFileParseResult, ctx: &ExtractCtx<'_>) -> Self {
        let estimated_bytes = ctx
            .total_estimated_bytes
            .saturating_add(estimate_base_envelope_bytes(result.file_path.len()));
        Self {
            result,
            estimated_bytes,
            prior_facts: ctx.total_facts,
            max_facts: ctx.sql_opts.limits.max_facts_per_file,
            max_result_bytes: ctx.sql_opts.limits.max_result_bytes,
            hit_limit: None,
            decl_overflows: 0,
            desc_overflows: 0,
        }
    }

    fn total_facts(&self) -> u32 {
        self.prior_facts
            .saturating_add(u32::try_from(self.result.fact_count()).unwrap_or(u32::MAX))
    }

    fn push_decl(&mut self, mut decl: SqlDeclaration) -> Option<u32> {
        if self.hit_limit.is_some() {
            self.decl_overflows = self.decl_overflows.saturating_add(1);
            return None;
        }
        if self.total_facts() >= self.max_facts {
            self.hit_limit = Some(LimitHit::MaxFactsPerFile);
            self.decl_overflows = self.decl_overflows.saturating_add(1);
            return None;
        }
        let delta = estimate_decl_bytes(&decl);
        if self.estimated_bytes.saturating_add(delta) > self.max_result_bytes {
            self.hit_limit = Some(LimitHit::MaxResultBytes);
            self.decl_overflows = self.decl_overflows.saturating_add(1);
            return None;
        }
        let id = u32::try_from(self.result.declarations.len()).unwrap_or(u32::MAX);
        decl.id = id;
        self.estimated_bytes = self.estimated_bytes.saturating_add(delta);
        self.result.declarations.push(decl);
        Some(id)
    }

    fn push_description(&mut self, desc: SqlDescription) {
        if self.hit_limit.is_some() {
            self.desc_overflows = self.desc_overflows.saturating_add(1);
            return;
        }
        if self.total_facts() >= self.max_facts {
            self.hit_limit = Some(LimitHit::MaxFactsPerFile);
            self.desc_overflows = self.desc_overflows.saturating_add(1);
            return;
        }
        let delta = estimate_desc_bytes(&desc);
        if self.estimated_bytes.saturating_add(delta) > self.max_result_bytes {
            self.hit_limit = Some(LimitHit::MaxResultBytes);
            self.desc_overflows = self.desc_overflows.saturating_add(1);
            return;
        }
        self.estimated_bytes = self.estimated_bytes.saturating_add(delta);
        self.result.descriptions.push(desc);
    }

    fn push_inline_column(&mut self, parent_id: Option<u32>, col: ColumnDecl) -> bool {
        if self.hit_limit.is_some() {
            return false;
        }
        let Some(pid) = parent_id else {
            return false;
        };
        let delta = estimate_column_decl_bytes(&col);
        if self.estimated_bytes.saturating_add(delta) > self.max_result_bytes {
            self.hit_limit = Some(LimitHit::MaxResultBytes);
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
        self.estimated_bytes = self.estimated_bytes.saturating_add(delta);
        true
    }

    fn finish_into(self, ctx: &mut ExtractCtx<'_>) -> Option<SqlFileParseResult> {
        if let Some(limit) = self.hit_limit {
            match limit {
                LimitHit::MaxResultBytes => ctx.hit_max_bytes = true,
                LimitHit::MaxFactsPerFile => ctx.hit_max_facts = true,
                _ => {}
            }
            ctx.dropped_classes = ctx.dropped_classes.saturating_add(1);
            let lost_decls = u32::try_from(self.result.declarations.len())
                .unwrap_or(u32::MAX)
                .saturating_add(self.decl_overflows)
                .max(1);
            let lost_descs = u32::try_from(self.result.descriptions.len())
                .unwrap_or(u32::MAX)
                .saturating_add(self.desc_overflows);
            ctx.dropped_decls = ctx.dropped_decls.saturating_add(lost_decls);
            ctx.dropped_descs = ctx.dropped_descs.saturating_add(lost_descs);
            return None;
        }
        ctx.total_estimated_bytes = self.estimated_bytes;
        ctx.total_facts = self.total_facts();
        Some(self.result)
    }
}

const fn base_declaration(
    kind: SqlDeclKind,
    name: Option<SqlName>,
    parent_id: Option<u32>,
    span: SqlSpan,
    statement_span: SqlSpan,
    certainty: Certainty,
) -> SqlDeclaration {
    SqlDeclaration {
        id: 0,
        statement_idx: 0,
        migration_section: MigrationSection::None,
        placement: DeclPlacement {
            scope_idx: 0,
            if_exists_clause: false,
            conditional: false,
        },
        kind,
        op: DeclOp::Create,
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

fn push_inline_column_constraints(
    buf: &mut ResultBuffer,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    emit_inline_pk: bool,
    col_ref: &ColumnRef,
    col: ExtractedColumn,
) {
    for (enabled, kind, target_name) in [
        (emit_inline_pk, SqlDeclKind::PrimaryKey, None),
        (col.bits.has(FLAG_UNIQUE), SqlDeclKind::UniqueKey, None),
        (
            col.bits.has(FLAG_INDEX),
            SqlDeclKind::Index,
            table_name.cloned(),
        ),
    ] {
        if enabled {
            let mut decl = base_declaration(
                kind,
                None,
                table_id,
                col.decl_span,
                col.stmt_span,
                Certainty::Certain,
            );
            decl.own_columns = vec![col_ref.clone()];
            decl.target_name = target_name;
            buf.push_decl(decl);
        }
    }
    for fk in col.foreign_keys {
        let mut fk_decl = base_declaration(
            SqlDeclKind::ForeignKey,
            None,
            table_id,
            fk.span,
            col.stmt_span,
            fk.certainty,
        );
        fk_decl.own_columns = vec![col_ref.clone()];
        fk_decl.target_name = Some(fk.target_name);
        fk_decl.target_columns = fk.target_columns;
        buf.push_decl(fk_decl);
    }
}

fn push_column_and_constraints(
    buf: &mut ResultBuffer,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    emit_inline_pk: bool,
    mut col: ExtractedColumn,
) -> Option<ColumnRef> {
    let col_ref = ColumnRef {
        name: col.col_seg.clone(),
        span: col.col_seg.span(),
    };
    let is_pk = col.bits.has(FLAG_PRIMARY_KEY);
    let col_certainty = if let (Some(tbl), Some(tid)) = (table_name, table_id) {
        let cert = Certainty::Certain.with_name(tbl).with_segment(&col.col_seg);
        let inline_col = ColumnDecl {
            name: col.col_seg.clone(),
            decl_span: (col.stmt_span != col.col_seg.span()).then_some(col.stmt_span),
            data_type: col.data_type.take(),
            nullable: col.nullable,
            has_default: col.bits.has(FLAG_HAS_DEFAULT),
            certainty: cert,
        };
        buf.push_inline_column(Some(tid), inline_col);
        cert
    } else {
        let (decl_name, own_columns, cert) = match table_name {
            Some(tbl) => {
                let full = SqlName {
                    server: tbl.server.clone(),
                    database: tbl.database.clone(),
                    schema: tbl.schema.clone(),
                    package: None,
                    object: tbl.object.clone(),
                    column: Some(col.col_seg.clone()),
                    db_link: None,
                    span: col.col_seg.span(),
                };
                let c = Certainty::Certain.with_name(&full);
                (Some(full), Vec::new(), c)
            }
            None => (
                None,
                vec![col_ref.clone()],
                Certainty::Certain.with_segment(&col.col_seg),
            ),
        };
        let mut col_decl = base_declaration(
            SqlDeclKind::Column,
            decl_name,
            table_id,
            col.decl_span,
            col.stmt_span,
            cert,
        );
        col_decl.data_type = col.data_type.take();
        col_decl.nullable = col.nullable;
        col_decl.has_default = col.bits.has(FLAG_HAS_DEFAULT);
        col_decl.own_columns = own_columns;
        buf.push_decl(col_decl);
        cert
    };

    if let (Some(tbl), Some((comment_txt, comment_span))) = (table_name, col.comment.take()) {
        buf.push_description(SqlDescription {
            statement_idx: 0,
            migration_section: MigrationSection::None,
            target: DescriptionTarget::Column {
                table: tbl.clone(),
                column: col.col_seg.clone(),
            },
            text: comment_txt,
            span: comment_span,
            statement_span: col.stmt_span,
            certainty: col_certainty,
        });
    }

    push_inline_column_constraints(
        buf,
        table_name,
        table_id,
        is_pk && emit_inline_pk,
        &col_ref,
        col,
    );
    is_pk.then_some(col_ref)
}

fn push_table_constraints(
    buf: &mut ResultBuffer,
    table_name: Option<&SqlName>,
    table_id: Option<u32>,
    constraints: Vec<TableConstraint>,
) {
    for constraint in constraints {
        let mut decl = base_declaration(
            constraint.kind,
            constraint.name,
            table_id,
            constraint.span,
            constraint.stmt_span,
            constraint.certainty,
        );
        decl.own_columns = constraint.own_columns;
        decl.target_name = if constraint.kind == SqlDeclKind::Index {
            table_name.cloned()
        } else {
            constraint.target_name
        };
        decl.target_columns = constraint.target_columns;
        buf.push_decl(decl);
    }
}

fn emit_tabled_result(
    ctx: &mut ExtractCtx<'_>,
    result: SqlFileParseResult,
    parsed: CoreTableParsed,
    table_stmt_span: SqlSpan,
    unknown_schema_context: bool,
) -> Option<SqlFileParseResult> {
    let mut buf = ResultBuffer::new(result, ctx);
    let table_name = &parsed.table_name;
    let mut table_cert = Certainty::Certain.with_name(table_name);
    if unknown_schema_context
        && table_name.schema.is_none()
        && matches!(table_cert, Certainty::Certain)
    {
        table_cert = Certainty::Uncertain(UncertaintyReason::ContextUnknown);
    }
    let table_decl = base_declaration(
        SqlDeclKind::Table,
        Some(table_name.clone()),
        None,
        table_name.span,
        table_stmt_span,
        table_cert,
    );
    let table_id = buf.push_decl(table_decl);
    if table_id.is_none() {
        return buf.finish_into(ctx);
    }
    if let Some((comment_txt, comment_span)) = parsed.table_comment {
        buf.push_description(SqlDescription {
            statement_idx: 0,
            migration_section: MigrationSection::None,
            target: DescriptionTarget::Object(table_name.clone()),
            text: comment_txt,
            span: comment_span,
            statement_span: table_stmt_span,
            certainty: table_cert,
        });
    }
    let pk_count = parsed
        .columns
        .iter()
        .filter(|c| c.bits.has(FLAG_PRIMARY_KEY))
        .count();
    let emit_inline_pk = pk_count <= 1;
    let mut composite_pks = Vec::new();
    for col in parsed.columns {
        if let Some(pk_ref) =
            push_column_and_constraints(&mut buf, Some(table_name), table_id, emit_inline_pk, col)
        {
            composite_pks.push(pk_ref);
        }
    }
    if pk_count > 1 && !composite_pks.is_empty() {
        let mut pk_decl = base_declaration(
            SqlDeclKind::PrimaryKey,
            None,
            table_id,
            table_stmt_span,
            table_stmt_span,
            Certainty::Certain,
        );
        pk_decl.own_columns = composite_pks;
        buf.push_decl(pk_decl);
    }
    push_table_constraints(&mut buf, Some(table_name), table_id, parsed.constraints);
    buf.finish_into(ctx)
}

fn core_table_class_name(src: &str, binding: Option<Node<'_>>, table_seg: &NameSegment) -> String {
    binding
        .and_then(|n| ident(src, n))
        .map(str::to_owned)
        .or_else(|| match table_seg {
            NameSegment::Identifier(p) => Some(p.text.clone()),
            NameSegment::Placeholder(p) => p.name.clone(),
            NameSegment::Mixed { written, .. } => Some(written.clone()),
        })
        .unwrap_or_else(|| "Table".to_owned())
}

struct CoreTableParsed {
    table_name: SqlName,
    table_comment: Option<(String, SqlSpan)>,
    columns: Vec<ExtractedColumn>,
    constraints: Vec<TableConstraint>,
}

struct CoreTableArgs<'a> {
    pos_nodes: Vec<Node<'a>>,
    table_seg: Option<NameSegment>,
    schema: Option<NameSegment>,
    has_schema_kw: bool,
    table_comment: Option<(String, SqlSpan)>,
    columns: Vec<ExtractedColumn>,
    constraints: Vec<TableConstraint>,
    has_sa_evidence: bool,
}

fn collect_core_table_args<'a>(ctx: &ExtractCtx<'_>, args_node: Node<'a>) -> CoreTableArgs<'a> {
    let mut out = CoreTableArgs {
        pos_nodes: Vec::new(),
        table_seg: None,
        schema: None,
        has_schema_kw: false,
        table_comment: None,
        columns: Vec::new(),
        constraints: Vec::new(),
        has_sa_evidence: false,
    };
    for ch in named_children_vec(args_node) {
        if ctx.timed_out() {
            break;
        }
        if ch.kind() == "keyword_argument" {
            if let (Some(k), Some(v)) = (
                ch.child_by_field_name("name"),
                ch.child_by_field_name("value"),
            ) && let Some(kw) = ident(ctx.src, k)
            {
                if kw == "schema" {
                    out.has_schema_kw = true;
                    out.schema = Some(resolve_name_segment(ctx, v));
                } else if kw == "comment"
                    && let Some(comment) = comment_string_literal(ctx.src, v)
                {
                    out.table_comment = Some((comment, ctx.node_span(v)));
                } else if kw == "metadata"
                    && let Some(m_schema) = parse_metadata_schema(ctx.src, ctx.lines, &ctx.env, v)
                {
                    out.has_sa_evidence = true;
                    if out.schema.is_none() {
                        out.schema = Some(m_schema);
                    }
                }
            }
            continue;
        }
        if !matches!(ch.kind(), "list_splat" | "dictionary_splat") {
            out.pos_nodes.push(ch);
        }
    }
    for (idx, &ch) in out.pos_nodes.iter().enumerate() {
        if idx == 0 {
            out.table_seg = Some(resolve_explicit_ident_or_fstring(ctx, ch));
        } else if idx == 1 {
            if let Some(m_schema) = parse_metadata_schema(ctx.src, ctx.lines, &ctx.env, ch) {
                out.has_sa_evidence = true;
                if out.schema.is_none() {
                    out.schema = Some(m_schema);
                }
            }
            if let Some(col) = extract_column_from_call(ctx, None, None, ch, ctx.node_span(ch)) {
                out.has_sa_evidence = true;
                out.columns.push(col);
            }
        } else {
            let inner = unwrap_paren(ch);
            if let Some(col) =
                extract_column_from_call(ctx, None, None, inner, ctx.node_span(inner))
            {
                out.has_sa_evidence = true;
                out.columns.push(col);
            } else if let Some(c) = parse_table_arg_call(ctx, inner, ctx.node_span(inner)) {
                out.has_sa_evidence = true;
                out.constraints.push(c);
            } else if is_schema_construct_call(ctx.src, inner) {
                out.has_sa_evidence = true;
            }
        }
    }
    out
}

fn extract_core_table_spec(ctx: &ExtractCtx<'_>, call: Node<'_>) -> Option<CoreTableParsed> {
    let call = unwrap_paren(call);
    if call.kind() != "call" {
        return None;
    }
    let fn_node = unwrap_paren(call.child_by_field_name("function")?);
    if callee_short_name(ctx.src, fn_node)? != "Table" {
        return None;
    }
    let args = collect_core_table_args(ctx, call.child_by_field_name("arguments")?);
    let is_recognized = match fn_node.kind() {
        "identifier" | "keyword_identifier" => {
            let fn_name = ident(ctx.src, fn_node)?;
            if ctx.env.has_table_from_non_sa(fn_name) {
                return None;
            }
            ctx.env.has_table_from_sa(fn_name)
                || args.has_sa_evidence
                || (args.pos_nodes.len() >= 2
                    && (args.has_schema_kw || args.table_comment.is_some()))
        }
        "attribute" => {
            let obj_label = expr_label(ctx.src, fn_node.child_by_field_name("object")?, 0);
            let is_sa_obj = obj_label
                .as_deref()
                .is_some_and(|l| ctx.env.has_sa_alias(l));
            is_sa_obj || args.has_sa_evidence
        }
        _ => false,
    };
    if !is_recognized {
        return None;
    }

    let table_seg = args.table_seg?;
    if !matches!(table_seg, NameSegment::Identifier(_)) && args.columns.is_empty() {
        return None;
    }
    let table_name = SqlName {
        server: None,
        database: None,
        schema: args.schema,
        package: None,
        object: table_seg.clone(),
        column: None,
        db_link: None,
        span: table_seg.span(),
    };
    Some(CoreTableParsed {
        table_name,
        table_comment: args.table_comment,
        columns: args.columns,
        constraints: args.constraints,
    })
}

fn extract_core_table_call(
    ctx: &mut ExtractCtx<'_>,
    binding_name: Option<Node<'_>>,
    call: Node<'_>,
    stmt_span: SqlSpan,
) -> Option<SqlFileParseResult> {
    let parsed = extract_core_table_spec(ctx, call)?;
    let class_name = core_table_class_name(ctx.src, binding_name, &parsed.table_name.object);
    let result = blank_orm_result(ctx, class_name, Vec::new(), false, None, stmt_span);
    emit_tabled_result(ctx, result, parsed, stmt_span, false)
}

struct ClassBodyState {
    table_attr: Option<(NameSegment, SqlSpan)>,
    table_args: TableArgs,
    table_args_seen: bool,
    table_args_span: Option<SqlSpan>,
    metadata_schema: Option<NameSegment>,
    metadata_unknown_schema: bool,
    core_table: Option<(CoreTableParsed, SqlSpan)>,
    columns: Vec<ExtractedColumn>,
}

impl ClassBodyState {
    fn new() -> Self {
        Self {
            table_attr: None,
            table_args: TableArgs::default(),
            table_args_seen: false,
            table_args_span: None,
            metadata_schema: None,
            metadata_unknown_schema: false,
            core_table: None,
            columns: Vec::new(),
        }
    }
}

fn observe_class_assignment(
    ctx: &ExtractCtx<'_>,
    assign: Node<'_>,
    stmt_span: SqlSpan,
    state: &mut ClassBodyState,
) {
    let (Some(left), Some(right)) = (
        assign.child_by_field_name("left"),
        assign.child_by_field_name("right"),
    ) else {
        return;
    };
    let Some(attr_name) = ident(ctx.src, left) else {
        return;
    };
    let ann = assign.child_by_field_name("type");
    match attr_name {
        "__tablename__" => {
            state.table_attr = Some((resolve_explicit_ident_or_fstring(ctx, right), stmt_span));
        }
        "__table_args__" => {
            state.table_args = parse_table_args(ctx, right, stmt_span);
            state.table_args_seen = true;
            state.table_args_span = Some(stmt_span);
        }
        "metadata" => match parse_metadata_schema_state(ctx.src, ctx.lines, &ctx.env, right) {
            Some(MetaDataSchemaState::Known(schema)) => {
                state.metadata_schema = Some(schema);
            }
            Some(MetaDataSchemaState::Empty) => {
                state.metadata_schema = None;
                state.metadata_unknown_schema = false;
            }
            Some(MetaDataSchemaState::Unknown) | None => {
                state.metadata_schema = None;
                state.metadata_unknown_schema = true;
            }
        },
        "__table__" => {
            if let Some(parsed) = extract_core_table_spec(ctx, right) {
                state.core_table = Some((parsed, stmt_span));
            }
        }
        _ => {
            if let Some(col) = extract_column_from_call(ctx, Some(left), ann, right, stmt_span) {
                state.columns.push(col);
            }
        }
    }
}

fn observe_class_decorated_def(
    ctx: &ExtractCtx<'_>,
    def: Node<'_>,
    stmt_span: SqlSpan,
    state: &mut ClassBodyState,
) {
    let Some(fn_node) = def.child_by_field_name("definition") else {
        return;
    };
    if fn_node.kind() != "function_definition" {
        return;
    }
    let Some(fn_name) = fn_node
        .child_by_field_name("name")
        .and_then(|n| ident(ctx.src, n))
    else {
        return;
    };
    match fn_name {
        "__tablename__" => {
            state.table_attr = Some((
                NameSegment::Placeholder(Placeholder {
                    name: Some("__tablename__".to_owned()),
                    style: PlaceholderStyle::HostExpression,
                    span: ctx.node_span(fn_node),
                }),
                stmt_span,
            ));
        }
        "__table_args__" => {
            state.table_args.unknown_schema_context = true;
            state.table_args_seen = true;
            state.table_args_span = Some(stmt_span);
        }
        _ => {}
    }
}

fn resolve_inherited_schema(
    ctx: &ExtractCtx<'_>,
    bases: &[String],
    mut schema: Option<NameSegment>,
    mut unknown_schema_context: bool,
) -> (Option<NameSegment>, bool) {
    if schema.is_none() && !unknown_schema_context {
        for base in bases {
            if let Some(base_schema) = ctx.env.base_schemas.get(base) {
                schema = Some(base_schema.clone());
                break;
            }
            if ctx.env.has_unknown_schema_base(base) {
                unknown_schema_context = true;
                break;
            }
        }
    }
    (schema, unknown_schema_context)
}

fn collect_class_body_state(ctx: &ExtractCtx<'_>, body: Node<'_>) -> ClassBodyState {
    let mut state = ClassBodyState::new();
    for stmt in named_children_vec(body) {
        if ctx.timed_out() {
            break;
        }
        let stmt_span = ctx.node_span(stmt);
        let inner = if stmt.kind() == "expression_statement" {
            let Some(ch) = stmt.named_child(0) else {
                continue;
            };
            ch
        } else {
            stmt
        };
        match inner.kind() {
            "assignment" => {
                if inner.child_by_field_name("right").is_some() {
                    observe_class_assignment(ctx, inner, stmt_span, &mut state);
                } else if let (Some(left), Some(ann)) = (
                    inner.child_by_field_name("left"),
                    inner.child_by_field_name("type"),
                ) && let Some(col) = extract_bare_mapped_column(ctx, left, ann, stmt_span)
                {
                    state.columns.push(col);
                }
            }
            "decorated_definition" => {
                observe_class_decorated_def(ctx, inner, stmt_span, &mut state);
            }
            _ => {}
        }
    }
    state
}

fn record_mixin_schema(
    ctx: &mut ExtractCtx<'_>,
    class_name: String,
    mixin_schema: Option<NameSegment>,
    inherited_unknown: bool,
) {
    if let Some(schema_seg) = mixin_schema {
        ctx.env.unknown_schema_bases.remove(&class_name);
        ctx.env.base_schemas.insert(class_name, schema_seg);
    } else if inherited_unknown {
        ctx.env.base_schemas.remove(&class_name);
        ctx.env.unknown_schema_bases.insert(class_name);
    }
}

fn extract_class_result(
    ctx: &mut ExtractCtx<'_>,
    class_node: Node<'_>,
    outer_span: SqlSpan,
) -> Option<SqlFileParseResult> {
    let class_name = ident(ctx.src, class_node.child_by_field_name("name")?)?.to_owned();
    let bases = extract_class_bases(ctx.src, class_node);
    let body = class_node.child_by_field_name("body")?;
    let state = collect_class_body_state(ctx, body);

    if let Some((mut core, core_span)) = state.core_table {
        if core.table_name.schema.is_none() {
            core.table_name.schema = state.table_args.schema.or(state.metadata_schema);
        }
        if core.table_comment.is_none() {
            core.table_comment = state.table_args.comment;
        }
        let result = blank_orm_result(ctx, class_name, bases, false, None, outer_span);
        return emit_tabled_result(
            ctx,
            result,
            core,
            core_span,
            state.table_args.unknown_schema_context || state.metadata_unknown_schema,
        );
    }

    let direct_schema = state.table_args.schema.or(state.metadata_schema);
    let direct_unknown = state.table_args.unknown_schema_context || state.metadata_unknown_schema;
    let has_table_args_fact = state.table_args_seen
        && (direct_schema.is_some()
            || !state.table_args.constraints.is_empty()
            || state.table_args.comment.is_some());

    if let Some((table_seg, table_stmt_span)) = state.table_attr {
        let (schema, unknown_schema_context) =
            resolve_inherited_schema(ctx, &bases, direct_schema, direct_unknown);
        let qualified_table = SqlName {
            server: None,
            database: None,
            schema,
            package: None,
            object: table_seg.clone(),
            column: None,
            db_link: None,
            span: table_seg.span(),
        };
        let result = blank_orm_result(ctx, class_name, bases, false, None, outer_span);
        emit_tabled_result(
            ctx,
            result,
            CoreTableParsed {
                table_name: qualified_table,
                table_comment: state.table_args.comment,
                columns: state.columns,
                constraints: state.table_args.constraints,
            },
            table_stmt_span,
            unknown_schema_context,
        )
    } else {
        let (mixin_schema, inherited_unknown) =
            resolve_inherited_schema(ctx, &bases, direct_schema, direct_unknown);
        if state.columns.is_empty() && !has_table_args_fact {
            record_mixin_schema(ctx, class_name, mixin_schema, inherited_unknown);
            return None;
        }
        let result = blank_orm_result(
            ctx,
            class_name.clone(),
            bases,
            true,
            mixin_schema.clone(),
            outer_span,
        );
        let mut buf = ResultBuffer::new(result, ctx);
        for col in state.columns {
            push_column_and_constraints(&mut buf, None, None, true, col);
        }
        push_table_constraints(&mut buf, None, None, state.table_args.constraints);
        let finished = buf.finish_into(ctx)?;
        record_mixin_schema(ctx, class_name, mixin_schema, inherited_unknown);
        Some(finished)
    }
}

#[allow(
    clippy::too_many_lines,
    reason = "one pass over the statements of a module"
)]
fn walk_module_items(
    ctx: &mut ExtractCtx<'_>,
    node: Node<'_>,
    depth: usize,
    out: &mut Vec<SqlFileParseResult>,
    timed_out: &mut bool,
) {
    if depth >= ctx.sql_opts.limits.max_tree_depth {
        return;
    }
    if ctx.timed_out() {
        *timed_out = true;
        return;
    }
    for child in named_children_vec(node) {
        if ctx.timed_out() {
            *timed_out = true;
            break;
        }
        if ctx.hit_max_bytes || ctx.hit_max_facts {
            break;
        }
        let depth_cap = ctx
            .sql_opts
            .limits
            .max_tree_depth
            .min(limits::MAX_TREE_DEPTH);
        if limits::tree_depth(child) > depth_cap {
            // Only this statement is left out; the names it assigns are unknown.
            ctx.hit_depth = true;
            poison_assigned_names(ctx.src, child, &mut ctx.env, 0);
            continue;
        }
        match child.kind() {
            "import_statement" | "import_from_statement" => {
                observe_import_stmt(ctx.src, child, &mut ctx.env);
            }
            "if_statement" | "try_statement" | "for_statement" | "while_statement"
            | "with_statement" | "match_statement" => {
                poison_assigned_names(ctx.src, child, &mut ctx.env, 0);
                if holds_model_definition(ctx.src, child) {
                    out.push(unread_block_result(ctx, child));
                }
            }
            "class_definition" => {
                let outer_span = ctx.node_span(child);
                if let Some(res) = extract_class_result(ctx, child, outer_span) {
                    out.push(res);
                }
            }
            "decorated_definition" => {
                let outer_span = ctx.node_span(child);
                if let Some(def) = child.child_by_field_name("definition")
                    && def.kind() == "class_definition"
                    && let Some(res) = extract_class_result(ctx, def, outer_span)
                {
                    out.push(res);
                }
            }
            "expression_statement" => {
                let Some(inner) = child.named_child(0) else {
                    continue;
                };
                let stmt_span = ctx.node_span(child);
                match inner.kind() {
                    "assignment" => {
                        if let (Some(left), Some(right)) = (
                            inner.child_by_field_name("left"),
                            inner.child_by_field_name("right"),
                        ) && let Some(res) =
                            extract_core_table_call(ctx, Some(left), right, stmt_span)
                        {
                            out.push(res);
                        }
                        observe_top_level_assign(ctx.src, inner, ctx.lines, &mut ctx.env);
                    }
                    "augmented_assignment" => {
                        observe_top_level_assign(ctx.src, inner, ctx.lines, &mut ctx.env);
                    }
                    "call" => {
                        if let Some(res) = extract_core_table_call(ctx, None, inner, stmt_span) {
                            out.push(res);
                        }
                    }
                    _ => {}
                }
            }
            "assignment" => {
                if let (Some(left), Some(right)) = (
                    child.child_by_field_name("left"),
                    child.child_by_field_name("right"),
                ) && let Some(res) =
                    extract_core_table_call(ctx, Some(left), right, ctx.node_span(child))
                {
                    out.push(res);
                }
                observe_top_level_assign(ctx.src, child, ctx.lines, &mut ctx.env);
            }
            "augmented_assignment" => {
                observe_top_level_assign(ctx.src, child, ctx.lines, &mut ctx.env);
            }
            _ => {}
        }
    }
}

/// Whether a compound statement (`if`, `try`, `with`, ...) holds a class or a
/// `Table(...)` call: a model written there is not read.
fn holds_model_definition(src: &str, root: Node<'_>) -> bool {
    let mut stack = vec![root];
    while let Some(cur) = stack.pop() {
        match cur.kind() {
            "class_definition" => return true,
            "call"
                if cur
                    .child_by_field_name("function")
                    .and_then(|f| callee_short_name(src, f))
                    == Some("Table") =>
            {
                return true;
            }
            _ => {}
        }
        let mut cursor = cur.walk();
        stack.extend(cur.named_children(&mut cursor));
    }
    false
}

/// The result that says a model block was not read: a statement was skipped.
fn unread_block_result(ctx: &ExtractCtx<'_>, node: Node<'_>) -> SqlFileParseResult {
    let mut res = limit_hit_result(ctx.file_path, ctx.sql_opts, LimitHit::MaxTreeDepth);
    res.limits_hit.clear();
    res.skipped.push(SkippedStatement {
        statement_idx: 0,
        span: ctx.node_span(node),
        reason: SkipReason::UnsupportedDialectConstruct,
    });
    res
}

fn limit_hit_result(
    file_path: &str,
    sql_opts: &SqlParseOptions,
    limit: LimitHit,
) -> SqlFileParseResult {
    let recognition = recognize_dialect("", sql_opts).recognition;
    let dialect = recognition.dialect;
    SqlFileParseResult {
        file_path: file_path.to_owned(),
        provenance: ParserProvenance {
            schema_version: SQL_RESULT_SCHEMA_VERSION,
            rules_version: SQL_RULES_VERSION,
            grammar_name: format!("sqlalchemy-python-{}", dialect_provenance_name(dialect)),
            grammar_version: env!("CARGO_PKG_VERSION").to_owned(),
        },
        origin: SqlOrigin::StandaloneFile,
        recognition,
        rules: rules_for_dialect(dialect),
        scopes: vec![EnclosingScope::LooseStatement],
        contexts: vec![StatementContext::default()],
        counts: StatementCounts::default(),
        limits_hit: vec![limit],
        dropped: DroppedCounts {
            statements: 1,
            ..DroppedCounts::default()
        },
        migration_markers: Vec::new(),
        statements: Vec::new(),
        unread_data: Vec::new(),
        skipped: Vec::new(),
        dynamic_sql: Vec::new(),
        declarations: Vec::new(),
        usages: Vec::new(),
        lineage: Vec::new(),
        descriptions: Vec::new(),
    }
}

/// Extracts structured SQL facts from Python `SQLAlchemy` declarative models, mixin classes, and
/// Core `Table(...)` definitions.
///
/// Returns one [`SqlFileParseResult`] per extracted ORM class or Core `Table` in source order, with
/// exact raw UTF-8 byte spans into `input`. Files exceeding [`super::model::SqlLimits::max_file_bytes`],
/// tree depth limits, or parse time return a single result recording the triggered [`LimitHit`].
#[must_use]
#[allow(clippy::too_many_lines, reason = "one pass over a model file")]
pub fn extract_sqlalchemy_sql(
    file_path: &str,
    input: &str,
    sql_opts: &SqlParseOptions,
) -> Vec<SqlFileParseResult> {
    if AsRef::<[u8]>::as_ref(input).len() > sql_opts.limits.max_file_bytes {
        return vec![limit_hit_result(
            file_path,
            sql_opts,
            LimitHit::MaxFileBytes,
        )];
    }
    if LineIndex::table_bytes(input) > sql_opts.limits.max_result_bytes {
        return vec![limit_hit_result(
            file_path,
            sql_opts,
            LimitHit::MaxResultBytes,
        )];
    }
    // The clock starts before the Python parse, which is bounded by it too.
    let started_at = Instant::now();
    let deadline = started_at.checked_add(Duration::from_millis(sql_opts.limits.max_parse_time_ms));
    let mut parser = tree_sitter::Parser::new();
    if parser
        .set_language(&tree_sitter_python::LANGUAGE.into())
        .is_err()
    {
        return Vec::new();
    }
    let tree = match parse_with_deadline(&mut parser, input, deadline) {
        Ok(tree) => tree,
        Err(SkipReason::ParseTimeout) => {
            return vec![limit_hit_result(
                file_path,
                sql_opts,
                LimitHit::MaxParseTimeMs,
            )];
        }
        Err(_) => return Vec::new(),
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        return vec![limit_hit_result(
            file_path,
            sql_opts,
            LimitHit::MaxTreeDepth,
        )];
    }
    let lines = LineIndex::new(input);
    let mut ctx = ExtractCtx {
        file_path,
        src: input,
        lines: &lines,
        sql_opts,
        env: ModuleEnv::new(),
        started_at,
        total_estimated_bytes: 0,
        total_facts: 0,
        hit_max_bytes: false,
        hit_max_facts: false,
        hit_depth: false,
        dropped_classes: 0,
        dropped_decls: 0,
        dropped_descs: 0,
    };

    let mut results = Vec::new();
    let mut timed_out = false;
    walk_module_items(&mut ctx, root, 0, &mut results, &mut timed_out);
    let mut any_limit = false;
    for (hit, limit) in [
        (ctx.hit_max_bytes, LimitHit::MaxResultBytes),
        (ctx.hit_max_facts, LimitHit::MaxFactsPerFile),
        (timed_out, LimitHit::MaxParseTimeMs),
    ] {
        if hit {
            any_limit = true;
            if let Some(last) = results.last_mut() {
                last.record_limit_hit(limit);
            } else {
                results.push(limit_hit_result(file_path, sql_opts, limit));
            }
        }
    }
    if ctx.hit_depth {
        any_limit = true;
        if let Some(last) = results.last_mut() {
            last.record_limit_hit(LimitHit::MaxTreeDepth);
        } else {
            results.push(limit_hit_result(
                file_path,
                sql_opts,
                LimitHit::MaxTreeDepth,
            ));
        }
    }
    if any_limit && let Some(last) = results.last_mut() {
        last.dropped.statements = if last.declarations.is_empty() && ctx.dropped_classes > 0 {
            ctx.dropped_classes
        } else {
            last.dropped.statements.saturating_add(ctx.dropped_classes)
        };
        last.dropped.declarations = last.dropped.declarations.saturating_add(ctx.dropped_decls);
        last.dropped.descriptions = last.dropped.descriptions.saturating_add(ctx.dropped_descs);
    }
    results
}

//! One Rust file: the Python `RustVisitorParser.parse_file`, item handlers
//! and `use` declarations. Function bodies and signature references are in
//! [`super::body`].
//!
//! Every rule here is the Python visitor's, quirks included, because the
//! graph gate compares this output with the Python output field by field.
//! Each quirk the port keeps on purpose is marked "Python quirk". Node kinds
//! are the `tree-sitter-rust` 0.24 grammar's, which is the grammar
//! `tree_sitter_language_pack` 1.16.1 ships (same state, symbol, alias and
//! field counts). In that grammar a generic parameter is `type_parameter`,
//! not `constrained_type_parameter`, so several Python branches never fire.

use super::{REFERENCE_WRAPPERS, is_builtin_type};
use crate::limits;
use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use indexmap::IndexMap;
use serde_json::{Map, Value};
use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

/// Tuple-struct field types (`_extract_tuple_struct_fields`).
const TUPLE_FIELD_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "reference_type",
    "scoped_type_identifier",
    "primitive_type",
    "tuple_type",
    "array_type",
    "dynamic_type",
    "abstract_type",
];

/// Named-field types (`_extract_field_type_string`).
const FIELD_TYPE_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "reference_type",
    "scoped_type_identifier",
    "primitive_type",
    "tuple_type",
    "array_type",
    "dynamic_type",
    "abstract_type",
    "function_type",
    "macro_invocation",
];

/// Tuple enum-variant field types: a shorter list than a tuple struct's.
const VARIANT_TUPLE_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "reference_type",
    "scoped_type_identifier",
    "primitive_type",
];

/// The aliased type of a `type` item.
const ALIAS_TARGET_KINDS: &[&str] = &[
    "type_identifier",
    "generic_type",
    "scoped_type_identifier",
    "reference_type",
    "tuple_type",
    "array_type",
    "function_type",
    "dynamic_type",
    "abstract_type",
];

/// `(name, bound)` pairs, as Python's type-parameter tuples.
type Pair = (String, String);

pub(super) struct ParsedRustFile {
    pub result: ParseResult,
    pub fn_returns: HashMap<String, super::FnReturnPair>,
    pub struct_fields: HashMap<(String, String), String>,
    pub fn_sig_types: Vec<(String, String, crate::model::Range)>,
}

/// Parse one Rust source (already decoded as Python decodes it) into the
/// per-file result. Cross-file linking happens later, in `super`.
#[cfg(test)]
pub(super) fn parse_source(file_path: &str, source: &str) -> ParseResult {
    parse_source_with(file_path, source, false)
}

/// `parse_source` with opt-in `enhanced_graph` (`#[cfg(test)]` / `#[test]`
/// symbol-level `is_test` metadata tagging).
#[cfg(test)]
pub(super) fn parse_source_with(
    file_path: &str,
    source: &str,
    enhanced_graph: bool,
) -> ParseResult {
    parse_source_with_facts(file_path, source, enhanced_graph).result
}

pub(super) fn parse_source_with_facts(
    file_path: &str,
    source: &str,
    enhanced_graph: bool,
) -> ParsedRustFile {
    let empty_facts = |result: ParseResult| ParsedRustFile {
        result,
        fn_returns: HashMap::new(),
        struct_fields: HashMap::new(),
        fn_sig_types: Vec::new(),
    };
    let mut parser = tree_sitter::Parser::new();
    let language: tree_sitter::Language = tree_sitter_rust::LANGUAGE.into();
    if parser.set_language(&language).is_err() {
        return empty_facts(failed(file_path, "Tree-sitter Rust parser not available"));
    }
    let Some(tree) = parser.parse(source, None) else {
        return empty_facts(failed(
            file_path,
            "Tree-sitter Rust parser returned no tree",
        ));
    };
    if limits::too_deep(tree.root_node()) {
        return empty_facts(failed(file_path, limits::RECURSION_ERROR));
    }
    let mut visitor = Visitor::new(file_path, source);
    visitor.enhanced_graph = enhanced_graph;
    if enhanced_graph {
        visitor.precollect_file_signatures(tree.root_node());
    }
    visitor.visit_top_level(tree.root_node());
    if enhanced_graph {
        let mut seen = std::collections::HashSet::new();
        visitor.relationships.retain(|r| {
            let line = r.source_range.map_or(0, |rng| rng.start.line);
            let col = r.source_range.map_or(0, |rng| rng.start.column);
            seen.insert((
                r.source_symbol.clone(),
                r.target_symbol.clone(),
                r.relationship_type,
                line,
                col,
            ))
        });
    }
    let result = ParseResult {
        imports: visitor.imports.values().cloned().collect(),
        symbols: visitor.symbols,
        relationships: visitor.relationships,
        ..ParseResult::new(file_path, "rust")
    };
    let fn_returns = visitor
        .fn_return_types
        .into_iter()
        .map(|(k, (val_opt, _, iter_opt))| (k, (val_opt, iter_opt)))
        .collect();
    ParsedRustFile {
        result,
        fn_returns,
        struct_fields: visitor.file_struct_fields,
        fn_sig_types: visitor.fn_sig_types,
    }
}

/// A result that carries only an error, as every Python failure path builds.
pub(super) fn failed(file_path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(file_path, "rust");
    result.errors.push(error.into());
    result
}

#[cfg(test)]
thread_local! {
    static TEST_COPIED_INHERITED_PAIRS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
    static TEST_PARAM_NAME_COMPARISONS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
    static TEST_FORMAT_BOUND_APPENDS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

#[derive(Clone, Debug)]
struct IndexedParamName(String);

trait ParamKey {
    fn key_str(&self) -> &str;
}

impl ParamKey for IndexedParamName {
    fn key_str(&self) -> &str {
        &self.0
    }
}

impl ParamKey for &str {
    fn key_str(&self) -> &str {
        self
    }
}

impl PartialEq for IndexedParamName {
    fn eq(&self, other: &Self) -> bool {
        #[cfg(test)]
        TEST_PARAM_NAME_COMPARISONS.set(TEST_PARAM_NAME_COMPARISONS.get().saturating_add(1));
        self.0 == other.0
    }
}

impl Eq for IndexedParamName {}

impl std::hash::Hash for IndexedParamName {
    fn hash<H: std::hash::Hasher>(&self, state: &mut H) {
        let s: &str = &self.0;
        s.hash(state);
    }
}

impl PartialEq for dyn ParamKey + '_ {
    fn eq(&self, other: &Self) -> bool {
        #[cfg(test)]
        TEST_PARAM_NAME_COMPARISONS.set(TEST_PARAM_NAME_COMPARISONS.get().saturating_add(1));
        self.key_str() == other.key_str()
    }
}

impl Eq for dyn ParamKey + '_ {}

impl std::hash::Hash for dyn ParamKey + '_ {
    fn hash<H: std::hash::Hasher>(&self, state: &mut H) {
        self.key_str().hash(state);
    }
}

impl<'a> std::borrow::Borrow<dyn ParamKey + 'a> for IndexedParamName {
    fn borrow(&self) -> &(dyn ParamKey + 'a) {
        self
    }
}

#[derive(Default, Clone)]
pub(super) struct EnhancedGenerics {
    pub type_params: Vec<Pair>,
    pub const_params: Vec<Pair>,
    pub precharged_bytes: std::cell::Cell<usize>,
}

impl EnhancedGenerics {
    fn take_precharged(&self) -> usize {
        self.precharged_bytes.take()
    }
}

/// Options of `_handle_function_item` for a method.
#[derive(Default, Clone, Copy)]
pub(super) struct MethodContext<'a> {
    pub parent: Option<&'a str>,
    pub impl_kind: Option<&'a str>,
    pub impl_trait: Option<&'a str>,
    pub is_trait_default: bool,
    pub inherited_generics: Option<&'a EnhancedGenerics>,
}

pub(super) type FnSignatureInfo = (Option<String>, Option<String>, Option<String>);

/// Per-file visitor state (the Python parser's `_current_*` / `_pending_*`).
pub(super) struct Visitor<'s> {
    pub(super) file: &'s str,
    source: &'s str,
    /// `Path(file).stem`: the source of every `imports` edge.
    stem: String,
    pub(super) symbols: Vec<Symbol>,
    pub(super) relationships: Vec<Relationship>,
    /// Short name → import path. A later import with the same key replaces
    /// the value in place, as a Python dict assignment does.
    pub(super) imports: IndexMap<String, String>,
    /// The impl block being visited, for `Self` resolution.
    pub(super) impl_target: Option<String>,
    /// Python quirk: pending derives and attributes live on the parser, so
    /// an attribute that no item consumes (one before a `use`, or the last
    /// member of an impl) is applied to the next item that consumes them.
    pending_derives: Vec<String>,
    pending_attributes: Vec<Value>,
    /// `extern crate x as y`: effective name → crate name.
    pub(super) extern_crate_aliases: HashMap<String, String>,
    pub(super) enhanced_graph: bool,
    in_test_depth: usize,
    active_cfgs: Vec<String>,
    pub(super) local_vars: HashMap<String, String>,
    pub(super) local_inits: HashMap<String, String>,
    pub(super) local_bindings: HashSet<String>,
    pub(super) fn_return_types: HashMap<String, FnSignatureInfo>,
    pub(super) file_struct_fields: HashMap<(String, String), String>,
    pub(super) file_type_aliases: HashMap<String, String>,
    pub(super) current_fn_err_type: Option<String>,
    pub(super) macro_reparse_depth: usize,
    pub(super) macro_row_offset: Option<usize>,
    pub(super) fn_sig_types: Vec<(String, String, crate::model::Range)>,
    inline_mod_stack: Vec<String>,
}

impl<'s> Visitor<'s> {
    pub(super) fn new(file: &'s str, source: &'s str) -> Self {
        let stem = std::path::Path::new(file)
            .file_stem()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_default();
        Self {
            file,
            source,
            stem,
            symbols: Vec::new(),
            relationships: Vec::new(),
            imports: IndexMap::new(),
            impl_target: None,
            pending_derives: Vec::new(),
            pending_attributes: Vec::new(),
            extern_crate_aliases: HashMap::new(),
            enhanced_graph: false,
            in_test_depth: 0,
            active_cfgs: Vec::new(),
            local_vars: HashMap::new(),
            local_inits: HashMap::new(),
            local_bindings: HashSet::new(),
            fn_return_types: HashMap::new(),
            file_struct_fields: HashMap::new(),
            file_type_aliases: HashMap::new(),
            current_fn_err_type: None,
            macro_reparse_depth: 0,
            macro_row_offset: None,
            fn_sig_types: Vec::new(),
            inline_mod_stack: Vec::new(),
        }
    }

    /// `_get_node_text`: the node's own UTF-8 bytes.
    pub(super) fn text(&self, node: Node<'_>) -> &'s str {
        crate::visit_support::raw_node_text(self.source, node)
    }

    pub(super) fn source_text(&self) -> &'s str {
        self.source
    }

    fn symbol(&self, name: &str, symbol_type: SymbolType, scope: Scope, node: Node<'_>) -> Symbol {
        let mut symbol = Symbol::new(name, symbol_type, scope, range_of(node), self.file);
        if self.enhanced_graph && self.in_test_depth > 0 {
            symbol
                .metadata
                .insert("is_test".to_owned(), Value::Bool(true));
        }
        if self.enhanced_graph && !self.active_cfgs.is_empty() {
            symbol
                .metadata
                .insert("cfg_gated".to_owned(), Value::Bool(true));
            symbol.metadata.insert(
                "cfg".to_owned(),
                Value::String(self.active_cfgs.join(" && ")),
            );
        }
        symbol
    }

    /// `_make_relationship`: the target file is always this file.
    pub(super) fn relate(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        node: Node<'_>,
        annotations: Map<String, Value>,
    ) {
        let mut relationship = Relationship::new(source, target, rel_type, self.file);
        relationship.target_file = Some(self.file.to_owned());
        relationship.source_range = Some(self.node_range(node));
        relationship.annotations = annotations;
        if self.enhanced_graph && !self.active_cfgs.is_empty() {
            relationship
                .annotations
                .insert("cfg_gated".to_owned(), Value::Bool(true));
            relationship.annotations.insert(
                "cfg".to_owned(),
                Value::String(self.active_cfgs.join(" && ")),
            );
        }
        self.relationships.push(relationship);
    }

    pub(super) fn node_range(&self, node: Node<'_>) -> Range {
        if let Some(base_row) = self.macro_row_offset {
            let (start, end) = (node.start_position(), node.end_position());
            return Range::new(
                to_u32(start.row.saturating_sub(1) + base_row + 1),
                to_u32(start.column),
                to_u32(end.row.saturating_sub(1) + base_row + 1),
                to_u32(end.column),
            );
        }
        range_of(node)
    }

    fn visit_top_level(&mut self, root: Node<'_>) {
        for child in children(root) {
            match child.kind() {
                "attribute_item" => self.attribute(child),
                "struct_item" => self.struct_item(child),
                "enum_item" => self.enum_item(child),
                "trait_item" => self.trait_item(child),
                "impl_item" => self.impl_item(child),
                "function_item" => self.function_item(child, MethodContext::default()),
                "const_item" => self.const_item(child, None, None),
                "static_item" => self.static_item(child),
                "type_item" => self.type_item(child, None, None),
                "mod_item" => self.mod_item(child),
                "use_declaration" => self.use_declaration(child),
                "macro_definition" => self.macro_definition(child),
                "union_item" => self.union_item(child),
                "extern_crate_declaration" => self.extern_crate(child),
                // Python quirk: anything else, a comment included, drops
                // the pending derives and attributes.
                _ => {
                    self.pending_derives.clear();
                    self.pending_attributes.clear();
                }
            }
        }
    }

    fn consume_pending(&mut self) -> (Vec<String>, Vec<Value>) {
        (
            std::mem::take(&mut self.pending_derives),
            std::mem::take(&mut self.pending_attributes),
        )
    }

    fn extract_cfg_predicates(attrs: &[Value]) -> Vec<String> {
        let mut out = Vec::new();
        for attr in attrs {
            let raw = attr
                .get("text")
                .and_then(Value::as_str)
                .map_or("", str::trim);
            with_parsed_rust_attribute(raw, |src, attr_node| {
                let path = rust_attribute_path(src, attr_node);
                let Some(args) = attr_node.child_by_field_name("arguments") else {
                    return;
                };
                if path == "cfg" {
                    if let Some(pred) = token_tree_inner_slice(src, args)
                        .map(py_strip)
                        .filter(|p| !p.is_empty() && *p != "test")
                    {
                        out.push(pred.to_owned());
                    }
                } else if path == "cfg_attr" {
                    let groups = split_token_tree_groups(args);
                    if let Some(first_group) = groups.first()
                        && let Some(pred) = token_group_slice(src, first_group)
                            .map(py_strip)
                            .filter(|p| !p.is_empty() && *p != "test")
                    {
                        out.push(pred.to_owned());
                    }
                }
            });
        }
        out
    }

    fn extract_path_attribute(attrs: &[Value]) -> Option<String> {
        for attr in attrs {
            let raw = attr
                .get("text")
                .and_then(Value::as_str)
                .map_or("", str::trim);
            let found = with_parsed_rust_attribute(raw, |src, attr_node| {
                if rust_attribute_path(src, attr_node) != "path" {
                    return None;
                }
                let val_node = attr_node.child_by_field_name("value")?;
                if val_node.kind() != "string_literal" {
                    return None;
                }
                unquote_rust_string_literal(slice_src(src, val_node)).filter(|s| !s.is_empty())
            })
            .flatten();
            if found.is_some() {
                return found;
            }
        }
        None
    }

    fn push_cfgs(&mut self, attrs: &[Value]) -> usize {
        if !self.enhanced_graph {
            return 0;
        }
        let mut pushed = 0usize;
        for pred in Self::extract_cfg_predicates(attrs) {
            if !self.active_cfgs.contains(&pred) {
                self.active_cfgs.push(pred);
                pushed += 1;
            }
        }
        pushed
    }

    fn take_pending_cfg_attributes(&mut self) -> Vec<Value> {
        if !self.enhanced_graph {
            return Vec::new();
        }
        let attrs = std::mem::take(&mut self.pending_attributes);
        let mut cfgs = Vec::new();
        for attr in attrs {
            if Self::extract_cfg_predicates(std::slice::from_ref(&attr)).is_empty() {
                self.pending_attributes.push(attr);
            } else {
                cfgs.push(attr);
            }
        }
        cfgs
    }

    fn pop_cfgs(&mut self, count: usize) {
        for _ in 0..count {
            self.active_cfgs.pop();
        }
    }

    /// `_get_visibility`.
    pub(super) fn visibility(&self, node: Node<'_>) -> &'static str {
        let Some(modifier) = child_of_kind(node, "visibility_modifier") else {
            return "private";
        };
        if self.enhanced_graph {
            return if child_of_kind(modifier, "crate").is_some() {
                "crate"
            } else if child_of_kind(modifier, "super").is_some() {
                "protected"
            } else if child_of_kind(modifier, "self").is_some()
                || children(modifier)
                    .iter()
                    .any(|c| !c.is_named() && c.kind() == "in")
            {
                "restricted"
            } else {
                "public"
            };
        }
        let text = self.text(modifier);
        if text == "pub" {
            "public"
        } else if text.contains("crate") {
            "crate"
        } else if text.contains("super") {
            "protected"
        } else if text.contains("in") {
            "restricted"
        } else {
            "public"
        }
    }

    /// `_get_preceding_comment`: the run of `///`, `//!` and `/** */`
    /// comments right before the item. Python quirk: an attribute between
    /// the doc comment and the item hides the comment, and a plain `//`
    /// comment ends the run.
    pub(super) fn preceding_comment(&self, node: Node<'_>) -> Option<String> {
        let mut comments = Vec::new();
        let mut previous = node.prev_named_sibling();
        while let Some(prev) = previous {
            if !matches!(prev.kind(), "line_comment" | "block_comment") {
                break;
            }
            let text = self.text(prev);
            if let Some(rest) = text
                .strip_prefix("///")
                .or_else(|| text.strip_prefix("//!"))
            {
                comments.push(py_strip(rest));
            } else if text.starts_with("/**") && text.ends_with("*/") {
                // `text[3:-2]`, empty when the two ends overlap (`/**/`).
                comments.push(py_strip(text.get(3..text.len() - 2).unwrap_or("")));
            } else {
                break;
            }
            previous = prev.prev_named_sibling();
        }
        if comments.is_empty() {
            return None;
        }
        comments.reverse();
        Some(comments.join("\n"))
    }

    /// `_extract_function_modifiers`: substring tests on the modifiers text.
    pub(super) fn function_modifiers(&self, node: Node<'_>) -> Map<String, Value> {
        let mut modifiers = Map::new();
        if let Some(m) = child_of_kind(node, "function_modifiers") {
            if self.enhanced_graph {
                for child in children(m) {
                    match child.kind() {
                        "async" => {
                            modifiers.insert("is_async".to_owned(), Value::Bool(true));
                        }
                        "unsafe" => {
                            modifiers.insert("is_unsafe".to_owned(), Value::Bool(true));
                        }
                        "extern" | "extern_modifier" => {
                            modifiers.insert("is_extern".to_owned(), Value::Bool(true));
                        }
                        _ => {}
                    }
                }
                return modifiers;
            }
            let text = self.text(m);
            for (word, key) in [
                ("async", "is_async"),
                ("unsafe", "is_unsafe"),
                ("extern", "is_extern"),
            ] {
                if text.contains(word) {
                    modifiers.insert(key.to_owned(), Value::Bool(true));
                }
            }
        }
        modifiers
    }

    /// `_extract_type_parameters`. Python quirk: the grammar's generic
    /// parameter is `type_parameter`, which Python does not list, so only a
    /// bare `type_identifier` or `lifetime` child (neither occurs) would
    /// count — this is empty in practice, and kept as written.
    fn type_parameters(&self, node: Node<'_>) -> Vec<Pair> {
        let mut params = Vec::new();
        let Some(list) = child_of_kind(node, "type_parameters") else {
            return params;
        };
        for child in children(list) {
            match child.kind() {
                "type_identifier" => params.push((self.text(child).to_owned(), String::new())),
                "constrained_type_parameter" => {
                    let name = child_of_kind(child, "type_identifier").map_or("", |n| self.text(n));
                    let bounds = child_of_kind(child, "trait_bounds").map_or("", |n| self.text(n));
                    params.push((name.to_owned(), bounds.to_owned()));
                }
                "lifetime" => params.push((self.text(child).to_owned(), "lifetime".to_owned())),
                _ => {}
            }
        }
        params
    }

    /// `_extract_lifetimes`: lifetime names without the leading `'`.
    fn lifetimes(&self, node: Node<'_>) -> Vec<String> {
        let mut lifetimes = Vec::new();
        let Some(list) = child_of_kind(node, "type_parameters") else {
            return lifetimes;
        };
        for child in children(list) {
            let lifetime = match child.kind() {
                "lifetime_parameter" => child_of_kind(child, "lifetime"),
                "lifetime" => Some(child),
                _ => None,
            };
            if let Some(rest) = lifetime.and_then(|l| self.text(l).strip_prefix('\'')) {
                lifetimes.push(rest.to_owned());
            }
        }
        lifetimes
    }

    fn is_comment_node(node: Node<'_>) -> bool {
        matches!(node.kind(), "line_comment" | "block_comment")
    }

    fn format_for_binder(&self, tp_node: Node<'_>) -> String {
        let mut parts = Vec::new();
        for c in children(tp_node) {
            if !c.is_named() || Self::is_comment_node(c) {
                continue;
            }
            match c.kind() {
                "lifetime_parameter" => {
                    let lt = c.child_by_field_name("name").map_or("", |n| self.text(n));
                    if lt.is_empty() {
                        continue;
                    }
                    if let Some(b) = c.child_by_field_name("bounds") {
                        let mut dummy = 0usize;
                        let btxt = self.format_trait_bounds(b, None, &mut dummy);
                        if btxt.is_empty() {
                            parts.push(lt.to_owned());
                        } else {
                            parts.push(format!("{lt}: {btxt}"));
                        }
                    } else {
                        parts.push(lt.to_owned());
                    }
                }
                "lifetime" => {
                    let lt = self.text(c);
                    if !lt.is_empty() {
                        parts.push(lt.to_owned());
                    }
                }
                _ => {}
            }
        }
        if parts.is_empty() {
            String::new()
        } else {
            format!("for<{}>", parts.join(", "))
        }
    }

    fn format_bound_item(&self, ch: Node<'_>) -> String {
        match ch.kind() {
            "higher_ranked_trait_bound" => {
                let binder = ch
                    .child_by_field_name("type_parameters")
                    .map(|tp| self.format_for_binder(tp))
                    .unwrap_or_default();
                let inner = ch
                    .child_by_field_name("type")
                    .map(|t| self.format_bound_item(t))
                    .unwrap_or_default();
                match (binder.is_empty(), inner.is_empty()) {
                    (true, _) => inner,
                    (_, true) => binder,
                    (false, false) => format!("{binder} {inner}"),
                }
            }
            "removed_trait_bound" => children(ch)
                .into_iter()
                .find(|c| c.is_named() && !Self::is_comment_node(*c))
                .map_or_else(String::new, |inner| {
                    format!("?{}", self.format_bound_item(inner))
                }),
            _ => self.text(ch).to_owned(),
        }
    }

    fn format_trait_bounds(
        &self,
        bounds_node: Node<'_>,
        for_prefix: Option<&str>,
        precharged: &mut usize,
    ) -> String {
        if limits::is_exceeded() {
            return String::new();
        }
        let pfx = for_prefix.filter(|p| !p.is_empty());
        let mut out = String::new();
        for ch in children(bounds_node) {
            if !ch.is_named() || Self::is_comment_node(ch) {
                continue;
            }
            if limits::is_exceeded() {
                return String::new();
            }
            let item = self.format_bound_item(ch);
            if item.is_empty() {
                continue;
            }
            let sep_len: usize = if out.is_empty() { 0 } else { 3 };
            let use_pfx = pfx.filter(|_| ch.kind() != "lifetime");
            let pfx_len = use_pfx.map_or(0, |p| p.len() + 1);
            let added = sep_len.saturating_add(pfx_len).saturating_add(item.len());
            if !limits::charge(added) {
                return String::new();
            }
            *precharged = precharged.saturating_add(added);
            #[cfg(test)]
            TEST_FORMAT_BOUND_APPENDS.set(TEST_FORMAT_BOUND_APPENDS.get().saturating_add(1));
            if !out.is_empty() {
                out.push_str(" + ");
            }
            if let Some(p) = use_pfx {
                out.push_str(p);
                out.push(' ');
            }
            out.push_str(&item);
        }
        out
    }

    fn extract_one_enhanced_param(&self, child: Node<'_>, out: &mut EnhancedGenerics) {
        if limits::is_exceeded() {
            return;
        }
        match child.kind() {
            "type_parameter" | "constrained_type_parameter" | "optional_type_parameter" => {
                let (name_node, bounds_node) =
                    if let Some(inner) = child_of_kind(child, "constrained_type_parameter") {
                        (
                            child_of_kind(inner, "type_identifier"),
                            child_of_kind(inner, "trait_bounds"),
                        )
                    } else {
                        (
                            child
                                .child_by_field_name("name")
                                .filter(|n| n.kind() == "type_identifier")
                                .or_else(|| child_of_kind(child, "type_identifier")),
                            child
                                .child_by_field_name("bounds")
                                .or_else(|| child_of_kind(child, "trait_bounds")),
                        )
                    };
                let Some(name) = name_node
                    .map(|n| super::strip_raw_ident(self.text(n)))
                    .filter(|s| !s.is_empty())
                else {
                    return;
                };
                let mut pc = out.precharged_bytes.get();
                let bounds = bounds_node
                    .map(|b| self.format_trait_bounds(b, None, &mut pc))
                    .unwrap_or_default();
                out.precharged_bytes.set(pc);
                if limits::is_exceeded() {
                    return;
                }
                out.type_params.push((name.to_owned(), bounds));
            }
            "const_parameter" => {
                let Some(name_node) = child
                    .child_by_field_name("name")
                    .or_else(|| child_of_kind(child, "identifier"))
                else {
                    return;
                };
                let name = super::strip_raw_ident(self.text(name_node));
                if name.is_empty() {
                    return;
                }
                let ty_text = child
                    .child_by_field_name("type")
                    .map_or("", |t| self.text(t));
                if !limits::charge(ty_text.len()) {
                    return;
                }
                out.precharged_bytes
                    .set(out.precharged_bytes.get().saturating_add(ty_text.len()));
                out.const_params.push((name.to_owned(), ty_text.to_owned()));
            }
            "type_identifier" => {
                let name = super::strip_raw_ident(self.text(child));
                if !name.is_empty() {
                    out.type_params.push((name.to_owned(), String::new()));
                }
            }
            _ => {}
        }
    }

    fn enhanced_own_generics(&self, node: Node<'_>) -> EnhancedGenerics {
        let mut out = EnhancedGenerics::default();
        if limits::is_exceeded() {
            return out;
        }
        if let Some(list) = child_of_kind(node, "type_parameters") {
            for child in children(list) {
                self.extract_one_enhanced_param(child, &mut out);
                if limits::is_exceeded() {
                    return EnhancedGenerics::default();
                }
            }
        }
        if let Some(where_node) = child_of_kind(node, "where_clause") {
            let mut type_param_pos: HashMap<IndexedParamName, usize> =
                HashMap::with_capacity(out.type_params.len());
            for (idx, (name, _)) in out.type_params.iter().enumerate() {
                type_param_pos
                    .entry(IndexedParamName(name.clone()))
                    .or_insert(idx);
            }
            for pred in children(where_node) {
                if limits::is_exceeded() {
                    return EnhancedGenerics::default();
                }
                if pred.kind() != "where_predicate" {
                    continue;
                }
                let left = pred.child_by_field_name("left").or_else(|| {
                    children(pred).into_iter().find(|c| {
                        c.is_named() && !Self::is_comment_node(*c) && c.kind() != "trait_bounds"
                    })
                });
                let (left_node, for_binder) = match left {
                    Some(l) if l.kind() == "type_identifier" => (Some(l), None),
                    Some(l) if l.kind() == "higher_ranked_trait_bound" => (
                        l.child_by_field_name("type")
                            .filter(|t| t.kind() == "type_identifier"),
                        l.child_by_field_name("type_parameters")
                            .map(|tp| self.format_for_binder(tp))
                            .filter(|s| !s.is_empty()),
                    ),
                    _ => (None, None),
                };
                let Some(left_node) = left_node else {
                    continue;
                };
                let lname = super::strip_raw_ident(self.text(left_node));
                let Some(&tp_idx) = type_param_pos.get(&lname as &dyn ParamKey) else {
                    continue;
                };
                let Some(bnode) = pred
                    .child_by_field_name("bounds")
                    .or_else(|| child_of_kind(pred, "trait_bounds"))
                else {
                    continue;
                };
                let mut pc = out.precharged_bytes.get();
                let wbounds = self.format_trait_bounds(bnode, for_binder.as_deref(), &mut pc);
                out.precharged_bytes.set(pc);
                if limits::is_exceeded() {
                    return EnhancedGenerics::default();
                }
                if !wbounds.is_empty() {
                    let (_, existing_bounds) = &mut out.type_params[tp_idx];
                    if existing_bounds.is_empty() {
                        *existing_bounds = wbounds;
                    } else {
                        if !limits::charge(3) {
                            return EnhancedGenerics::default();
                        }
                        out.precharged_bytes
                            .set(out.precharged_bytes.get().saturating_add(3));
                        existing_bounds.push_str(" + ");
                        existing_bounds.push_str(&wbounds);
                    }
                }
            }
        }
        out
    }

    fn merge_param_pairs(inherited: &[Pair], own: Vec<Pair>) -> Vec<Pair> {
        let mut out = Vec::with_capacity(inherited.len().saturating_add(own.len()));
        if own.is_empty() {
            for (name, bounds) in inherited {
                #[cfg(test)]
                TEST_COPIED_INHERITED_PAIRS
                    .set(TEST_COPIED_INHERITED_PAIRS.get().saturating_add(1));
                out.push((name.clone(), bounds.clone()));
            }
            return out;
        }
        let mut pos_by_name: HashMap<IndexedParamName, usize> =
            HashMap::with_capacity(inherited.len().saturating_add(own.len()));
        for (name, bounds) in inherited {
            let idx = out.len();
            let pair = (name.clone(), bounds.clone());
            #[cfg(test)]
            TEST_COPIED_INHERITED_PAIRS.set(TEST_COPIED_INHERITED_PAIRS.get().saturating_add(1));
            pos_by_name
                .entry(IndexedParamName(pair.0.clone()))
                .or_insert(idx);
            out.push(pair);
        }
        for (name, bounds) in own {
            let name_ref: &str = &name;
            if let Some(&idx) = pos_by_name.get(&name_ref as &dyn ParamKey) {
                out[idx] = (name, bounds);
            } else {
                let idx = out.len();
                pos_by_name.insert(IndexedParamName(name.clone()), idx);
                out.push((name, bounds));
            }
        }
        out
    }

    fn merge_and_insert_enhanced_generics(
        &self,
        map: &mut Map<String, Value>,
        inherited: Option<&EnhancedGenerics>,
        node: Node<'_>,
    ) {
        if limits::is_exceeded() {
            return;
        }
        let own = self.enhanced_own_generics(node);
        if limits::is_exceeded() {
            return;
        }
        let Some(inherited) = inherited else {
            insert_enhanced_generics(map, &own);
            return;
        };
        let total_bytes =
            merged_pairs_bytes(&inherited.type_params, &own.type_params).saturating_add(
                merged_pairs_bytes(&inherited.const_params, &own.const_params),
            );
        let precharged = own
            .take_precharged()
            .saturating_add(inherited.take_precharged());
        let remaining = total_bytes.saturating_sub(precharged);
        if !limits::charge(remaining) {
            return;
        }
        let type_params = Self::merge_param_pairs(&inherited.type_params, own.type_params);
        if !type_params.is_empty() {
            map.insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        let const_params = Self::merge_param_pairs(&inherited.const_params, own.const_params);
        if !const_params.is_empty() {
            map.insert("const_parameters".to_owned(), pairs_value(&const_params));
        }
    }

    fn insert_inherited_enhanced_generics(
        map: &mut Map<String, Value>,
        inherited: &EnhancedGenerics,
    ) {
        if limits::is_exceeded() {
            return;
        }
        let total_bytes = pairs_byte_cost(&inherited.type_params)
            .saturating_add(pairs_byte_cost(&inherited.const_params));
        let remaining = total_bytes.saturating_sub(inherited.take_precharged());
        if !limits::charge(remaining) {
            return;
        }
        if !inherited.type_params.is_empty() {
            let copied = Self::merge_param_pairs(&inherited.type_params, Vec::new());
            map.insert("type_parameters".to_owned(), pairs_value(&copied));
        }
        if !inherited.const_params.is_empty() {
            let copied = Self::merge_param_pairs(&inherited.const_params, Vec::new());
            map.insert("const_parameters".to_owned(), pairs_value(&copied));
        }
    }

    // ------------------------------------------------------------------
    // Items
    // ------------------------------------------------------------------

    /// `_handle_attribute`: `#[derive(…)]` (any attribute whose text holds
    /// `derive`, `cfg_attr(…, derive(…))` included) adds the comma-split
    /// text of its first token tree to the pending derives; any other
    /// attribute is kept as `{text, range}`.
    pub(super) fn attribute(&mut self, node: Node<'_>) {
        if self.enhanced_graph
            && let Some(attr) = child_of_kind(node, "attribute")
        {
            let path = rust_attribute_path(self.source, attr);
            if path == "derive" || path.ends_with("::derive") {
                if let Some(tt) = attr.child_by_field_name("arguments") {
                    collect_derive_names_from_token_tree(
                        self.source,
                        tt,
                        &mut self.pending_derives,
                    );
                }
                return;
            }
            if path == "cfg_attr"
                && let Some(tt) = attr.child_by_field_name("arguments")
            {
                let groups = split_token_tree_groups(tt);
                for grp in groups.iter().skip(1) {
                    collect_derives_from_cfg_attr_group(
                        self.source,
                        grp,
                        &mut self.pending_derives,
                    );
                }
            }
            let mut attribute = Map::new();
            attribute.insert("text".to_owned(), Value::String(self.text(node).to_owned()));
            attribute.insert("range".to_owned(), range_value(range_of(node)));
            self.pending_attributes.push(Value::Object(attribute));
            return;
        }
        let text = self.text(node);
        if text.contains("derive") {
            if let Some(tree) = first_descendant_of_kind(node, "token_tree") {
                let inner = self.text(tree).trim_matches(['(', ')']);
                self.pending_derives.extend(
                    inner
                        .split(',')
                        .map(py_strip)
                        .filter(|d| !d.is_empty())
                        .map(str::to_owned),
                );
            }
        } else {
            let mut attribute = Map::new();
            attribute.insert("text".to_owned(), Value::String(text.to_owned()));
            attribute.insert("range".to_owned(), range_value(range_of(node)));
            self.pending_attributes.push(Value::Object(attribute));
        }
    }

    /// `ANNOTATES` edges from each non-builtin derive to the type.
    fn derive_edges(&mut self, name: &str, node: Node<'_>, derives: &[String]) {
        for derive in derives {
            if !is_builtin_type(derive) {
                let annotations = object([("derives", strings(derives))]);
                self.relate(derive, name, RelationshipType::Annotates, node, annotations);
            }
        }
    }

    fn struct_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (derives, attributes) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&attributes);
        let type_params = self.type_parameters(node);
        let lifetimes = self.lifetimes(node);

        let mut metadata = Map::new();
        if self.enhanced_graph {
            let generics = self.enhanced_own_generics(node);
            insert_enhanced_generics(&mut metadata, &generics);
        } else if !type_params.is_empty() {
            metadata.insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        if !lifetimes.is_empty() {
            metadata.insert("lifetimes".to_owned(), strings(&lifetimes));
        }
        if !derives.is_empty() {
            metadata.insert("derives".to_owned(), strings(&derives));
        }
        if !attributes.is_empty() {
            metadata.insert("attributes".to_owned(), Value::Array(attributes));
        }
        let mut symbol = self.symbol(name, SymbolType::Struct, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(format!("struct {name}{}", generic_suffix(&type_params)));
        symbol.metadata.extend(metadata);
        self.symbols.push(symbol);

        self.derive_edges(name, node, &derives);
        if let Some(list) = child_of_kind(node, "field_declaration_list") {
            self.struct_fields(name, list);
        }
        if let Some(list) = child_of_kind(node, "ordered_field_declaration_list") {
            self.tuple_struct_fields(name, list);
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_extract_struct_fields`.
    fn struct_fields(&mut self, struct_name: &str, list: Node<'_>) {
        for decl in children_of_kind(list, "field_declaration") {
            let Some(name_node) = child_of_kind(decl, "field_identifier") else {
                continue;
            };
            let field_name = self.text(name_node);
            let field_type = field_type_string(self, decl);
            let full_name = format!("{struct_name}.{field_name}");
            let mut symbol = self.symbol(field_name, SymbolType::Field, Scope::Class, decl);
            symbol.full_name = Some(full_name.clone());
            symbol.parent_symbol = Some(struct_name.to_owned());
            symbol.visibility = Some(self.visibility(decl).to_owned());
            symbol.source_text = limits::kept_str(self.text(decl));
            symbol.metadata.extend(object([(
                "field_type",
                Value::String(field_type.to_owned()),
            )]));
            self.symbols.push(symbol);

            let annotations = object([("member_type", Value::String("field".to_owned()))]);
            self.relate(
                struct_name,
                &full_name,
                RelationshipType::Defines,
                decl,
                annotations,
            );
            if self.enhanced_graph {
                if let Some(ty_node) = decl.child_by_field_name("type").or_else(|| {
                    children(decl).into_iter().rev().find(|c| {
                        FIELD_TYPE_KINDS.contains(&c.kind()) || c.kind() == "pointer_type"
                    })
                }) {
                    self.field_type_edges_ast(struct_name, ty_node, decl);
                }
            } else {
                self.field_type_edges(struct_name, field_type, decl);
            }
        }
    }

    /// `_extract_tuple_struct_fields`: fields `0`, `1`, … Python quirk: the
    /// visibility is the LIST's first modifier, so one `pub` field makes
    /// every field public; a tuple field has no source text.
    fn tuple_struct_fields(&mut self, struct_name: &str, list: Node<'_>) {
        let visibility = self.visibility(list);
        let mut index = 0usize;
        for child in children(list) {
            if !TUPLE_FIELD_KINDS.contains(&child.kind()) {
                continue;
            }
            let field_name = index.to_string();
            let field_type = self.text(child);
            let full_name = format!("{struct_name}.{field_name}");
            let mut symbol = self.symbol(&field_name, SymbolType::Field, Scope::Class, child);
            symbol.full_name = Some(full_name.clone());
            symbol.parent_symbol = Some(struct_name.to_owned());
            symbol.visibility = Some(visibility.to_owned());
            symbol.metadata.extend(object([
                ("field_type", Value::String(field_type.to_owned())),
                ("is_tuple_field", Value::Bool(true)),
            ]));
            self.symbols.push(symbol);

            let annotations = object([
                ("member_type", Value::String("field".to_owned())),
                ("is_tuple_field", Value::Bool(true)),
            ]);
            self.relate(
                struct_name,
                &full_name,
                RelationshipType::Defines,
                child,
                annotations,
            );
            if self.enhanced_graph {
                self.field_type_edges_ast(struct_name, child, child);
            } else {
                self.field_type_edges(struct_name, field_type, child);
            }
            index += 1;
        }
    }

    /// `_emit_field_type_relationships`: `aggregation` for a reference,
    /// pointer or wrapper-prefixed type, else `composition`, to the core
    /// type name.
    fn field_type_edges(&mut self, owner: &str, field_type: &str, node: Node<'_>) {
        if field_type.is_empty() {
            return;
        }
        let core = core_type_name(field_type);
        if core.is_empty() || is_builtin_type(&core) {
            return;
        }
        let is_reference = field_type.starts_with('&')
            || field_type.starts_with('*')
            || REFERENCE_WRAPPERS.iter().any(|w| field_type.starts_with(w));
        let rel_type = if is_reference {
            RelationshipType::Aggregation
        } else {
            RelationshipType::Composition
        };
        self.relate(owner, &core, rel_type, node, Map::new());
    }

    fn field_type_edges_ast(&mut self, owner: &str, ty_node: Node<'_>, rel_node: Node<'_>) {
        let Some((core, is_reference)) = ast_field_core_type(self.source, ty_node, false) else {
            return;
        };
        if core.is_empty() || is_builtin_type(&core) {
            return;
        }
        let rel_type = if is_reference {
            RelationshipType::Aggregation
        } else {
            RelationshipType::Composition
        };
        self.relate(owner, &core, rel_type, rel_node, Map::new());
    }

    fn enum_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (derives, attributes) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&attributes);
        let type_params = self.type_parameters(node);

        let mut metadata = Map::new();
        if self.enhanced_graph {
            let generics = self.enhanced_own_generics(node);
            insert_enhanced_generics(&mut metadata, &generics);
        } else if !type_params.is_empty() {
            metadata.insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        if !derives.is_empty() {
            metadata.insert("derives".to_owned(), strings(&derives));
        }
        if !attributes.is_empty() {
            metadata.insert("attributes".to_owned(), Value::Array(attributes));
        }
        let mut symbol = self.symbol(name, SymbolType::Enum, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(format!("enum {name}{}", generic_suffix(&type_params)));
        symbol.metadata.extend(metadata);
        self.symbols.push(symbol);

        self.derive_edges(name, node, &derives);
        if let Some(list) = child_of_kind(node, "enum_variant_list") {
            for variant in children_of_kind(list, "enum_variant") {
                self.enum_variant(name, variant);
            }
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_enum_variant`: a `field` symbol with no visibility.
    fn enum_variant(&mut self, enum_name: &str, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let variant_name = self.text(name_node);
        let field_list = child_of_kind(node, "field_declaration_list");
        let ordered_list = child_of_kind(node, "ordered_field_declaration_list");
        let kind = if field_list.is_some() {
            "struct"
        } else if ordered_list.is_some() {
            "tuple"
        } else {
            "unit"
        };
        let full_name = format!("{enum_name}.{variant_name}");
        let mut symbol = self.symbol(variant_name, SymbolType::Field, Scope::Class, node);
        symbol.full_name = Some(full_name.clone());
        symbol.parent_symbol = Some(enum_name.to_owned());
        symbol.source_text = limits::kept_str(self.text(node));
        symbol
            .metadata
            .extend(object([("variant_kind", Value::String(kind.to_owned()))]));
        self.symbols.push(symbol);

        let annotations = object([
            ("member_type", Value::String("variant".to_owned())),
            ("variant_kind", Value::String(kind.to_owned())),
        ]);
        self.relate(
            enum_name,
            &full_name,
            RelationshipType::Defines,
            node,
            annotations,
        );

        if let Some(list) = field_list {
            for decl in children_of_kind(list, "field_declaration") {
                if self.enhanced_graph {
                    if let Some(ty_node) = decl.child_by_field_name("type").or_else(|| {
                        children(decl).into_iter().rev().find(|c| {
                            FIELD_TYPE_KINDS.contains(&c.kind()) || c.kind() == "pointer_type"
                        })
                    }) {
                        self.field_type_edges_ast(enum_name, ty_node, decl);
                    }
                } else {
                    let field_type = field_type_string(self, decl);
                    self.field_type_edges(enum_name, field_type, decl);
                }
            }
        } else if let Some(list) = ordered_list {
            for child in children(list) {
                if VARIANT_TUPLE_KINDS.contains(&child.kind())
                    || (self.enhanced_graph && child.kind() == "pointer_type")
                {
                    if self.enhanced_graph {
                        self.field_type_edges_ast(enum_name, child, child);
                    } else {
                        let field_type = self.text(child);
                        self.field_type_edges(enum_name, field_type, child);
                    }
                }
            }
        }
    }

    /// `_handle_trait_item`. The derives and attributes are consumed and
    /// dropped. Only `type_identifier` and `scoped_type_identifier`
    /// supertraits give `inheritance` edges (a generic one does not).
    /// Python quirk: an attribute inside the trait body is not handled.
    fn trait_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let type_params = self.type_parameters(node);
        let trait_generics = self
            .enhanced_graph
            .then(|| self.enhanced_own_generics(node));

        let mut symbol = self.symbol(name, SymbolType::Trait, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(format!("trait {name}{}", generic_suffix(&type_params)));
        if let Some(ref generics) = trait_generics {
            insert_enhanced_generics(&mut symbol.metadata, generics);
        } else if !type_params.is_empty() {
            symbol
                .metadata
                .insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        self.symbols.push(symbol);

        if let Some(bounds) = child_of_kind(node, "trait_bounds") {
            for bound in children(bounds) {
                if matches!(bound.kind(), "type_identifier" | "scoped_type_identifier") {
                    let supertrait = self.text(bound);
                    if !supertrait.is_empty() && !is_builtin_type(supertrait) {
                        let annotations = object([("supertrait", Value::Bool(true))]);
                        self.relate(
                            name,
                            supertrait,
                            RelationshipType::Inheritance,
                            bound,
                            annotations,
                        );
                    }
                }
            }
        }

        let inherited = trait_generics.as_ref();
        if let Some(list) = child_of_kind(node, "declaration_list") {
            for child in children(list) {
                match child.kind() {
                    "function_signature_item" => {
                        self.trait_method_signature(name, child, inherited);
                    }
                    "function_item" => self.function_item(
                        child,
                        MethodContext {
                            parent: Some(name),
                            is_trait_default: true,
                            inherited_generics: inherited,
                            ..MethodContext::default()
                        },
                    ),
                    "type_item" => self.type_item(child, Some(name), inherited),
                    "const_item" => self.const_item(child, Some(name), inherited),
                    "attribute_item" => self.attribute(child),
                    _ => {}
                }
            }
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_trait_method_signature`: an abstract method, always public,
    /// with no docstring. It consumes no pending attributes.
    fn trait_method_signature(
        &mut self,
        trait_name: &str,
        node: Node<'_>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) {
        let Some(name_node) =
            child_of_kind(node, "identifier").or_else(|| child_of_kind(node, "name"))
        else {
            return;
        };
        let method_name = self.text(name_node);
        let modifiers = self.function_modifiers(node);
        let return_type = self.return_type(node);
        let full_name = format!("{trait_name}.{method_name}");

        let mut symbol = self.symbol(method_name, SymbolType::Method, Scope::Class, node);
        symbol.full_name = Some(full_name.clone());
        symbol.parent_symbol = Some(trait_name.to_owned());
        symbol.visibility = Some("public".to_owned());
        symbol.is_abstract = true;
        symbol.is_async = modifiers.contains_key("is_async");
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(self.function_signature(method_name, node, return_type));
        symbol.return_type = return_type.map(str::to_owned);
        symbol.parameter_types = self.parameter_types(node);
        let mut metadata = object([("is_abstract", Value::Bool(true))]);
        metadata.extend(modifiers);
        if self.enhanced_graph {
            self.merge_and_insert_enhanced_generics(&mut metadata, inherited_generics, node);
        }
        symbol.metadata.extend(metadata);
        let sym_range = symbol.range;
        self.symbols.push(symbol);

        let annotations = object([
            ("member_type", Value::String("method".to_owned())),
            ("is_abstract", Value::Bool(true)),
        ]);
        self.relate(
            trait_name,
            &full_name,
            RelationshipType::Defines,
            node,
            annotations,
        );
        self.signature_type_references(&full_name, node);
        if self.enhanced_graph {
            self.collect_fn_sig_type_idents(&full_name, node, sym_range);
        }
    }

    /// `_handle_impl_item`: not a symbol. Its target is the `type` field's
    /// text cut at the first `<` (`&'a Foo`, `dyn Bar`, `(A, B)` stay as
    /// written); its trait likewise. A trait impl gives one
    /// `implementation` edge; its functions are methods of the target.
    /// Pending attributes are left for the first function to consume.
    fn impl_item(&mut self, node: Node<'_>) {
        let (mut target, mut trait_name) = if self.enhanced_graph {
            (
                node.child_by_field_name("type")
                    .and_then(|t| ast_impl_type_name(t, self.source)),
                node.child_by_field_name("trait")
                    .and_then(|t| ast_impl_type_name(t, self.source)),
            )
        } else {
            (
                node.child_by_field_name("type")
                    .map(|t| cut_generics(self.text(t)).to_owned()),
                node.child_by_field_name("trait")
                    .map(|t| cut_generics(self.text(t)).to_owned()),
            )
        };

        if target.as_deref().is_none_or(str::is_empty) {
            let type_ids = children_of_kind(node, "type_identifier");
            let has_for = children(node)
                .iter()
                .any(|c| c.kind() == "for" || self.text(*c) == "for");
            if has_for && type_ids.len() >= 2 {
                trait_name = Some(self.text(type_ids[0]).to_owned());
                target = Some(self.text(type_ids[type_ids.len() - 1]).to_owned());
            } else if let Some(last) = type_ids.last() {
                target = Some(self.text(*last).to_owned());
            }
            if target.as_deref().is_none_or(str::is_empty)
                && let Some(last) = children_of_kind(node, "generic_type").last()
            {
                let text = self.text(*last);
                target = Some(text.split('<').next().unwrap_or(text).to_owned());
            }
        }
        let Some(target) = target.filter(|t| !t.is_empty()) else {
            return;
        };
        let trait_name = trait_name.filter(|t| !t.is_empty());

        let impl_generics = self
            .enhanced_graph
            .then(|| self.enhanced_own_generics(node));
        let saved = self.impl_target.replace(target.clone());
        let impl_cfg_attrs = self.take_pending_cfg_attributes();
        let cfg_pushed = self.push_cfgs(&impl_cfg_attrs);
        if let Some(trait_name) = trait_name.as_deref() {
            let mut annotations = object([
                ("trait_name", Value::String(trait_name.to_owned())),
                ("target", Value::String(target.clone())),
                ("impl_kind", Value::String("trait".to_owned())),
            ]);
            if let Some(ref generics) = impl_generics {
                insert_enhanced_generics(&mut annotations, generics);
            }
            self.relate(
                &target,
                trait_name,
                RelationshipType::Implementation,
                node,
                annotations,
            );
        }
        let inherited = impl_generics.as_ref();
        if let Some(list) = child_of_kind(node, "declaration_list") {
            for child in children(list) {
                match child.kind() {
                    "function_item" => self.function_item(
                        child,
                        MethodContext {
                            parent: Some(&target),
                            impl_kind: Some(if trait_name.is_some() {
                                "trait"
                            } else {
                                "inherent"
                            }),
                            impl_trait: trait_name.as_deref(),
                            is_trait_default: false,
                            inherited_generics: inherited,
                        },
                    ),
                    "type_item" => self.type_item(child, Some(&target), inherited),
                    "const_item" => self.const_item(child, Some(&target), inherited),
                    "attribute_item" => self.attribute(child),
                    _ => {}
                }
            }
        }
        self.pop_cfgs(cfg_pushed);
        self.impl_target = saved;
    }

    /// `_handle_function_item`: a free function, or a method when it has a
    /// parent (impl target or trait). A method is always `public`; one
    /// without a `self` parameter is static.
    pub(super) fn function_item(&mut self, node: Node<'_>, context: MethodContext<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let func_name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let is_test_fn = Self::attrs_mark_test(&pending_attrs);
        let modifiers = self.function_modifiers(node);
        let is_method = context.parent.is_some();
        let is_static_method = is_method && !self.has_self_parameter(node);
        let return_type = self.return_type(node);
        let full_name = context
            .parent
            .map_or_else(|| func_name.to_owned(), |p| format!("{p}.{func_name}"));

        let mut metadata = modifiers.clone();
        if self.enhanced_graph {
            self.merge_and_insert_enhanced_generics(
                &mut metadata,
                context.inherited_generics,
                node,
            );
        } else {
            let type_params = self.type_parameters(node);
            if !type_params.is_empty() {
                metadata.insert("type_parameters".to_owned(), pairs_value(&type_params));
            }
        }
        if let Some(kind) = context.impl_kind {
            metadata.insert("impl_kind".to_owned(), Value::String(kind.to_owned()));
        }
        if let Some(trait_name) = context.impl_trait {
            metadata.insert(
                "impl_trait".to_owned(),
                Value::String(trait_name.to_owned()),
            );
        }
        if context.is_trait_default {
            metadata.insert("is_default".to_owned(), Value::Bool(true));
        }
        if is_static_method {
            metadata.insert("is_static_method".to_owned(), Value::Bool(true));
        }
        if self.enhanced_graph && (self.in_test_depth > 0 || is_test_fn) {
            metadata.insert("is_test".to_owned(), Value::Bool(true));
        }

        let (symbol_type, scope) = if is_method {
            (SymbolType::Method, Scope::Class)
        } else {
            (SymbolType::Function, Scope::Global)
        };
        let mut symbol = self.symbol(func_name, symbol_type, scope, node);
        symbol.full_name = Some(full_name.clone());
        symbol.parent_symbol = context.parent.map(str::to_owned);
        symbol.visibility = Some(
            if is_method {
                "public"
            } else {
                self.visibility(node)
            }
            .to_owned(),
        );
        symbol.is_static = is_static_method;
        symbol.is_async = modifiers.contains_key("is_async");
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(self.function_signature(func_name, node, return_type));
        symbol.return_type = return_type.map(str::to_owned);
        symbol.parameter_types = self.parameter_types(node);
        symbol.metadata.extend(metadata);
        let sym_range = symbol.range;
        self.symbols.push(symbol);

        if let Some(parent) = context.parent {
            let impl_kind = match (context.impl_kind, context.is_trait_default) {
                (Some(kind), _) => Value::String(kind.to_owned()),
                (None, true) => Value::String("default".to_owned()),
                (None, false) => Value::Null,
            };
            let annotations = object([
                ("member_type", Value::String("method".to_owned())),
                ("impl_kind", impl_kind),
                ("cross_file", Value::Bool(false)),
            ]);
            self.relate(
                parent,
                &full_name,
                RelationshipType::Defines,
                node,
                annotations,
            );
        }

        self.signature_type_references(&full_name, node);
        if self.enhanced_graph {
            self.collect_fn_sig_type_idents(&full_name, node, sym_range);
        }
        self.walk_function_body(node, &full_name);
        self.pop_cfgs(cfg_pushed);
    }

    fn walk_function_body(&mut self, node: Node<'_>, full_name: &str) {
        let Some(block) = child_of_kind(node, "block") else {
            return;
        };
        let saved_state = if self.enhanced_graph {
            let saved_locals = std::mem::take(&mut self.local_vars);
            let saved_inits = std::mem::take(&mut self.local_inits);
            let saved_bindings = std::mem::take(&mut self.local_bindings);
            let saved_err = self.current_fn_err_type.take();
            self.seed_param_types(node);
            Some((saved_locals, saved_inits, saved_bindings, saved_err))
        } else {
            None
        };
        self.walk_body(block, full_name);
        if let Some((saved_locals, saved_inits, saved_bindings, saved_err)) = saved_state {
            self.local_vars = saved_locals;
            self.local_inits = saved_inits;
            self.local_bindings = saved_bindings;
            self.current_fn_err_type = saved_err;
        }
    }

    /// `_handle_const_item`.
    fn const_item(
        &mut self,
        node: Node<'_>,
        parent: Option<&str>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let full_name = parent.map_or_else(|| name.to_owned(), |p| format!("{p}.{name}"));
        let scope = if parent.is_some() {
            Scope::Class
        } else {
            Scope::Global
        };
        let mut symbol = self.symbol(name, SymbolType::Constant, scope, node);
        symbol.full_name = Some(full_name.clone());
        symbol.parent_symbol = parent.map(str::to_owned);
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        if self.enhanced_graph
            && let Some(generics) = inherited_generics
        {
            Self::insert_inherited_enhanced_generics(&mut symbol.metadata, generics);
        }
        self.symbols.push(symbol);

        if let Some(parent) = parent {
            let annotations = object([("member_type", Value::String("constant".to_owned()))]);
            self.relate(
                parent,
                &full_name,
                RelationshipType::Defines,
                node,
                annotations,
            );
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_static_item`: a global `constant` marked static.
    fn static_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let mut symbol = self.symbol(name, SymbolType::Constant, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.is_static = true;
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol
            .metadata
            .extend(object([("is_static", Value::Bool(true))]));
        self.symbols.push(symbol);
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_type_item`: a `type_alias` symbol, and `alias_of` edges from
    /// the BARE name to the aliased type's core name and, for a generic
    /// target, to each plain type argument that is not one of the alias's
    /// own parameters.
    fn type_item(
        &mut self,
        node: Node<'_>,
        parent: Option<&str>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let full_name = parent.map_or_else(|| name.to_owned(), |p| format!("{p}.{name}"));
        let scope = if parent.is_some() {
            Scope::Class
        } else {
            Scope::Global
        };
        let mut symbol = self.symbol(name, SymbolType::TypeAlias, scope, node);
        symbol.full_name = Some(full_name.clone());
        symbol.parent_symbol = parent.map(str::to_owned);
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        if self.enhanced_graph {
            self.merge_and_insert_enhanced_generics(&mut symbol.metadata, inherited_generics, node);
        }
        self.symbols.push(symbol);

        if let Some(parent) = parent {
            let annotations = object([("member_type", Value::String("type".to_owned()))]);
            self.relate(
                parent,
                &full_name,
                RelationshipType::Defines,
                node,
                annotations,
            );
        }

        let all = children(node);
        let Some(&child) = all
            .iter()
            .rev()
            .find(|c| ALIAS_TARGET_KINDS.contains(&c.kind()) && **c != name_node)
        else {
            self.pop_cfgs(cfg_pushed);
            return;
        };
        let core = if self.enhanced_graph {
            ast_field_core_type(self.source, child, false)
                .map(|(c, _)| c)
                .unwrap_or_default()
        } else {
            core_type_name(self.text(child))
        };
        let core_last = core.rsplit_once("::").map_or(core.as_str(), |(_, r)| r);
        let builtin = is_builtin_type(&core) || is_builtin_type(core_last);
        if !core.is_empty() && !builtin && core != name {
            self.relate(name, &core, RelationshipType::AliasOf, child, Map::new());
        }
        if child.kind() == "generic_type" {
            let mut own_params = Vec::new();
            if let Some(list) = child_of_kind(node, "type_parameters") {
                for param in children_of_kind(list, "type_parameter") {
                    if let Some(ident) = child_of_kind(param, "type_identifier") {
                        own_params.push(self.text(ident));
                    }
                }
            }
            if let Some(args) = child_of_kind(child, "type_arguments") {
                for arg in children_of_kind(args, "type_identifier") {
                    let arg_name = self.text(arg);
                    if !is_builtin_type(arg_name)
                        && arg_name != name
                        && !own_params.contains(&arg_name)
                    {
                        self.relate(name, arg_name, RelationshipType::AliasOf, arg, Map::new());
                    }
                }
            }
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_mod_item`: a `module` symbol; an inline module's items are
    /// visited with the top-level handlers. Python quirk: a nested `mod`,
    /// a `union`, an `extern crate` or a macro call inside an inline module
    /// is skipped, and an unhandled member does not clear pending attributes.
    fn attrs_mark_test(attrs: &[Value]) -> bool {
        attrs.iter().any(|attr| {
            let name = attr.get("name").and_then(Value::as_str).unwrap_or("");
            if name == "test" || name.ends_with("::test") {
                return true;
            }
            let raw = attr
                .get("text")
                .and_then(Value::as_str)
                .unwrap_or("")
                .trim();
            with_parsed_rust_attribute(raw, |src, attr_node| {
                let path = rust_attribute_path(src, attr_node);
                if path == "test" || path.ends_with("::test") {
                    return true;
                }
                if path == "cfg"
                    && let Some(tt) = attr_node.child_by_field_name("arguments")
                {
                    return token_tree_marks_positive_test(src, tt);
                }
                if path == "cfg_attr"
                    && let Some(tt) = attr_node.child_by_field_name("arguments")
                {
                    return split_token_tree_groups(tt)
                        .into_iter()
                        .skip(1)
                        .any(|grp| token_group_is_test(src, &grp));
                }
                false
            })
            .unwrap_or(false)
        })
    }

    fn mod_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let is_cfg_test = Self::attrs_mark_test(&pending_attrs) || name == "tests";
        let list = child_of_kind(node, "declaration_list");
        let mut symbol = self.symbol(name, SymbolType::Module, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol
            .metadata
            .extend(object([("is_inline", Value::Bool(list.is_some()))]));
        if self.enhanced_graph && list.is_none() {
            if let Some(mod_path) = Self::extract_path_attribute(&pending_attrs) {
                symbol
                    .metadata
                    .insert("mod_path".to_owned(), Value::String(mod_path));
            }
            if !self.inline_mod_stack.is_empty() {
                symbol.metadata.insert(
                    "inline_mod_parents".to_owned(),
                    strings(&self.inline_mod_stack),
                );
            }
        }
        if self.enhanced_graph && (self.in_test_depth > 0 || is_cfg_test) {
            symbol
                .metadata
                .insert("is_test".to_owned(), Value::Bool(true));
        }
        self.symbols.push(symbol);

        let Some(list) = list else {
            self.pop_cfgs(cfg_pushed);
            return;
        };
        if self.enhanced_graph {
            self.inline_mod_stack.push(name.to_owned());
        }
        if self.enhanced_graph && is_cfg_test {
            self.in_test_depth += 1;
        }
        for child in children(list) {
            match child.kind() {
                "struct_item" => self.struct_item(child),
                "enum_item" => self.enum_item(child),
                "trait_item" => self.trait_item(child),
                "impl_item" => self.impl_item(child),
                "function_item" => self.function_item(child, MethodContext::default()),
                "const_item" => self.const_item(child, None, None),
                "static_item" => self.static_item(child),
                "type_item" => self.type_item(child, None, None),
                "mod_item" if self.enhanced_graph => self.mod_item(child),
                "use_declaration" => self.use_declaration(child),
                "macro_definition" => self.macro_definition(child),
                "attribute_item" => self.attribute(child),
                _ => {}
            }
        }
        if self.enhanced_graph && is_cfg_test {
            self.in_test_depth = self.in_test_depth.saturating_sub(1);
        }
        if self.enhanced_graph {
            self.inline_mod_stack.pop();
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_macro_definition`: `macro_rules!`, always public.
    fn macro_definition(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let mut symbol = self.symbol(name, SymbolType::Macro, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some("public".to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol
            .metadata
            .extend(object([("is_declarative", Value::Bool(true))]));
        self.symbols.push(symbol);
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_union_item`: a `struct` marked `is_union`, with no derive
    /// edges.
    fn union_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (derives, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let mut metadata = object([("is_union", Value::Bool(true))]);
        if self.enhanced_graph {
            let generics = self.enhanced_own_generics(node);
            insert_enhanced_generics(&mut metadata, &generics);
        }
        if !derives.is_empty() {
            metadata.insert("derives".to_owned(), strings(&derives));
        }
        let mut symbol = self.symbol(name, SymbolType::Struct, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(format!("union {name}"));
        symbol.metadata.extend(metadata);
        self.symbols.push(symbol);
        if let Some(list) = child_of_kind(node, "field_declaration_list") {
            self.struct_fields(name, list);
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_extern_crate`: the first identifier is the crate, a second
    /// one the alias. Python quirk: `extern crate self as x` has one
    /// identifier, so the "crate" is `x`.
    fn extern_crate(&mut self, node: Node<'_>) {
        let identifiers = children_of_kind(node, "identifier");
        let Some(crate_name) = identifiers.first().map(|n| self.text(*n)) else {
            return;
        };
        let alias = identifiers
            .last()
            .filter(|_| identifiers.len() > 1)
            .map(|n| self.text(*n));
        if crate_name.is_empty() {
            return;
        }
        self.extern_crate_aliases.insert(
            alias
                .filter(|a| !a.is_empty())
                .unwrap_or(crate_name)
                .to_owned(),
            crate_name.to_owned(),
        );
        let annotations = object([
            ("path", Value::String(crate_name.to_owned())),
            (
                "alias",
                alias.map_or(Value::Null, |a| Value::String(a.to_owned())),
            ),
            ("cross_crate", Value::Bool(true)),
            ("extern_crate", Value::Bool(true)),
        ]);
        let stem = self.stem.clone();
        self.relate(
            &stem,
            crate_name,
            RelationshipType::Imports,
            node,
            annotations,
        );
    }

    // ------------------------------------------------------------------
    // `use` declarations
    // ------------------------------------------------------------------

    /// `_handle_use_declaration`: `re_export` only for a plain `pub`.
    fn use_declaration(&mut self, node: Node<'_>) {
        let is_pub = self.visibility(node) == "public";
        let use_cfg_attrs = self.take_pending_cfg_attributes();
        let cfg_pushed = self.push_cfgs(&use_cfg_attrs);
        self.use_paths(node, "", is_pub);
        self.pop_cfgs(cfg_pushed);
    }

    fn import_edge(
        &mut self,
        full_path: &str,
        node: Node<'_>,
        extra: &[(&str, Value)],
        is_pub: bool,
    ) {
        let mut annotations = object([("path", Value::String(full_path.to_owned()))]);
        for (key, value) in extra {
            annotations.insert((*key).to_owned(), value.clone());
        }
        annotations.insert("re_export".to_owned(), Value::Bool(is_pub));
        let stem = self.stem.clone();
        self.relate(
            &stem,
            full_path,
            RelationshipType::Imports,
            node,
            annotations,
        );
    }

    /// `_extract_use_paths`, also called on a `use_as_clause` inside a
    /// bracketed list. Python quirks kept:
    ///
    /// * `use a::*;` puts the path INSIDE the `use_wildcard` node, where
    ///   Python does not look, so the target is `::*` (plus any prefix);
    /// * in `{a::b as c}` the recursion records `…a::b` (short name `b`)
    ///   and then `…c`, the alias as if it were a path;
    /// * a bare top-level `use {…}` list skips `a::b` and nested lists.
    fn use_paths(&mut self, node: Node<'_>, prefix: &str, is_pub: bool) {
        let all = children(node);
        for (position, &child) in all.iter().enumerate() {
            match child.kind() {
                "scoped_identifier" => {
                    let path = self.text(child);
                    let full_path = format!("{prefix}{path}");
                    let short = path.rsplit_once("::").map_or(path, |(_, r)| r);
                    self.imports.insert(short.to_owned(), full_path.clone());
                    self.import_edge(&full_path, child, &[], is_pub);
                }
                "use_as_clause" => {
                    let path_node = child_of_kind(child, "scoped_identifier")
                        .or_else(|| child_of_kind(child, "identifier"));
                    let identifiers = children_of_kind(child, "identifier");
                    if let (Some(path_node), Some(alias_node)) = (path_node, identifiers.last()) {
                        let full_path = format!("{prefix}{}", self.text(path_node));
                        let alias = self.text(*alias_node);
                        self.imports.insert(alias.to_owned(), full_path.clone());
                        self.import_edge(
                            &full_path,
                            child,
                            &[("alias", Value::String(alias.to_owned()))],
                            is_pub,
                        );
                    }
                }
                "use_list" => {
                    let mut scope_path = String::new();
                    for sibling in &all[..position] {
                        if matches!(sibling.kind(), "scoped_identifier" | "identifier") {
                            scope_path = format!("{}::", self.text(*sibling));
                        }
                    }
                    for item in children(child) {
                        match item.kind() {
                            "identifier" => {
                                let item_name = self.text(item);
                                let full_path = format!("{prefix}{scope_path}{item_name}");
                                self.imports.insert(item_name.to_owned(), full_path.clone());
                                self.import_edge(&full_path, item, &[], is_pub);
                            }
                            "self" => self.import_self(prefix, &scope_path),
                            "use_as_clause" => {
                                self.use_paths(item, &format!("{prefix}{scope_path}"), is_pub);
                            }
                            _ => {}
                        }
                    }
                }
                "scoped_use_list" => self.scoped_use_list(child, prefix, is_pub),
                "use_wildcard" => {
                    let mut path = prefix.trim_end_matches(':');
                    for sibling in &all[..position] {
                        if matches!(sibling.kind(), "scoped_identifier" | "identifier") {
                            path = self.text(*sibling);
                        }
                    }
                    let glob = format!("{path}::*");
                    self.imports.insert(glob.clone(), glob.clone());
                    self.import_edge(&glob, child, &[("glob", Value::Bool(true))], is_pub);
                }
                "identifier" if position + 1 == all.len() => {
                    let name = self.text(child);
                    if name != "use" && name != "pub" {
                        let full_path = format!("{prefix}{name}");
                        self.imports.insert(name.to_owned(), full_path.clone());
                        self.import_edge(&full_path, child, &[], is_pub);
                    }
                }
                _ => {}
            }
        }
    }

    /// `{self, …}`: the module itself, recorded as an import but with no
    /// edge.
    fn import_self(&mut self, prefix: &str, scope_path: &str) {
        let trimmed = scope_path.trim_end_matches(':');
        let module = trimmed.rsplit_once("::").map_or(trimmed, |(_, r)| r);
        if !scope_path.is_empty() && !module.is_empty() {
            self.imports
                .insert(module.to_owned(), format!("{prefix}{trimmed}"));
        }
    }

    /// `_handle_scoped_use_list`: `a::b::{…}`. Python quirk: inside the
    /// braces only plain names, nested lists, `self` and `*` count — an
    /// `x::Y` or `x as y` item is dropped.
    fn scoped_use_list(&mut self, node: Node<'_>, prefix: &str, is_pub: bool) {
        let mut parts = Vec::new();
        let mut use_list = None;
        for child in children(node) {
            match child.kind() {
                "use_list" => use_list = Some(child),
                "identifier" | "scoped_identifier" | "self" | "crate" | "super" => {
                    parts.push(self.text(child));
                }
                _ => {}
            }
        }
        let scope_path = if parts.is_empty() {
            String::new()
        } else {
            format!("{}::", parts.join("::"))
        };
        let full_prefix = format!("{prefix}{scope_path}");
        let Some(use_list) = use_list else {
            return;
        };
        for item in children(use_list) {
            match item.kind() {
                "identifier" => {
                    let item_name = self.text(item);
                    let full_path = format!("{full_prefix}{item_name}");
                    self.imports.insert(item_name.to_owned(), full_path.clone());
                    self.import_edge(&full_path, item, &[], is_pub);
                }
                "scoped_use_list" => self.scoped_use_list(item, &full_prefix, is_pub),
                "use_as_clause" if self.enhanced_graph => {
                    self.use_paths(item, &full_prefix, is_pub);
                }
                "self" => self.import_self(prefix, &scope_path),
                "use_wildcard" => {
                    let glob = format!("{}::*", full_prefix.trim_end_matches(':'));
                    self.imports.insert(glob.clone(), glob.clone());
                    self.import_edge(&glob, item, &[("glob", Value::Bool(true))], is_pub);
                }
                _ => {}
            }
        }
    }
}

// ----------------------------------------------------------------------
// Helpers
// ----------------------------------------------------------------------

/// `_extract_field_type_string`: the LAST child of a type kind.
fn field_type_string<'s>(visitor: &Visitor<'s>, decl: Node<'_>) -> &'s str {
    children(decl)
        .iter()
        .rev()
        .find(|c| FIELD_TYPE_KINDS.contains(&c.kind()))
        .map_or("", |c| visitor.text(*c))
}

/// `<…>` after a type's name in its signature: `T: Bound` or `T`.
fn generic_suffix(params: &[Pair]) -> String {
    if params.is_empty() {
        return String::new();
    }
    let joined = params
        .iter()
        .map(|(n, c)| {
            if c.is_empty() || c == "lifetime" {
                n.clone()
            } else {
                format!("{n}: {c}")
            }
        })
        .collect::<Vec<_>>()
        .join(", ");
    format!("<{joined}>")
}

/// `text[:text.index('<')]`, or the whole text.
fn cut_generics(text: &str) -> &str {
    text.find('<').map_or(text, |i| &text[..i])
}

/// `_extract_core_type_name`: strip `&`, `*`, `mut `, `dyn `, `impl `;
/// unwrap one builtin single-argument generic (`Box<T>` → `T`, recursing);
/// otherwise keep the text before `<`; else the last `::` segment.
///
/// Python quirks kept: `&'a T` stays `'a T` (the lifetime is not stripped),
/// `*const T` becomes `const T`, and a scoped generic keeps its full path
/// (`std::sync::Arc<X>` → `std::sync::Arc`).
pub(super) fn core_type_name(type_str: &str) -> String {
    let mut s = py_strip(type_str);
    while s.starts_with('&') || s.starts_with('*') {
        s = py_strip(s.trim_start_matches(['&', '*']));
        if let Some(rest) = s.strip_prefix("mut ") {
            s = py_strip(rest);
        }
    }
    if let Some(rest) = s.strip_prefix("dyn ") {
        s = py_strip(rest);
    }
    if let Some(rest) = s.strip_prefix("impl ") {
        s = py_strip(rest);
    }
    if let Some(open) = s.find('<') {
        let outer = py_strip(&s[..open]);
        let inner = match s.rfind('>') {
            Some(close) if close > open => py_strip(&s[open + 1..close]),
            _ => "",
        };
        if is_builtin_type(outer) && !inner.is_empty() && !inner.contains(',') {
            return core_type_name(inner);
        }
        return outer.to_owned();
    }
    s.rsplit_once("::").map_or(s, |(_, r)| r).to_owned()
}

/// Python's `str.strip()` with no argument: Unicode whitespace plus the
/// ASCII separators `\x1c`–`\x1f`, which `str.isspace` also counts.
pub(super) fn py_strip(text: &str) -> &str {
    text.trim_matches(|c: char| c.is_whitespace() || ('\x1c'..='\x1f').contains(&c))
}

thread_local! {
    static RUST_ATTR_PARSER: RefCell<tree_sitter::Parser> = RefCell::new({
        let mut p = tree_sitter::Parser::new();
        let _ = p.set_language(&tree_sitter_rust::LANGUAGE.into());
        p
    });
}

fn slice_src<'a>(src: &'a str, node: Node<'_>) -> &'a str {
    crate::visit_support::raw_node_text(src, node)
}

fn with_parsed_rust_attribute<F, R>(raw: &str, f: F) -> Option<R>
where
    F: FnOnce(&str, Node<'_>) -> R,
{
    let trimmed = py_strip(raw);
    if trimmed.is_empty() {
        return None;
    }
    RUST_ATTR_PARSER.with(|cell| {
        let mut parser = cell.borrow_mut();
        let snippet = format!("{trimmed}\nstruct _S;");
        let tree = parser.parse(&snippet, None)?;
        if tree.root_node().has_error() {
            return None;
        }
        let item = child_of_kind(tree.root_node(), "attribute_item")
            .or_else(|| child_of_kind(tree.root_node(), "inner_attribute_item"))?;
        let attr = child_of_kind(item, "attribute")?;
        Some(f(&snippet, attr))
    })
}

fn rust_attribute_path(src: &str, attr_node: Node<'_>) -> String {
    for child in children(attr_node) {
        match child.kind() {
            "identifier" | "crate" | "self" | "super" => return slice_src(src, child).to_owned(),
            "scoped_identifier" => {
                let mut parts = Vec::new();
                collect_scoped_ident_parts(src, child, &mut parts);
                return parts.join("::");
            }
            _ => {}
        }
    }
    String::new()
}

fn collect_scoped_ident_parts<'a>(src: &'a str, node: Node<'_>, out: &mut Vec<&'a str>) {
    match node.kind() {
        "scoped_identifier" | "scoped_type_identifier" => {
            if let Some(p) = node.child_by_field_name("path") {
                collect_scoped_ident_parts(src, p, out);
            }
            if let Some(n) = node.child_by_field_name("name") {
                collect_scoped_ident_parts(src, n, out);
            }
        }
        _ => {
            let s = slice_src(src, node);
            if !s.is_empty() {
                out.push(s);
            }
        }
    }
}

fn split_token_tree_groups(tt: Node<'_>) -> Vec<Vec<Node<'_>>> {
    let mut groups = Vec::new();
    let mut cur = Vec::new();
    for child in children(tt) {
        if !child.is_named() && matches!(child.kind(), "(" | ")" | "[" | "]" | "{" | "}") {
            continue;
        }
        if !child.is_named() && child.kind() == "," {
            if !cur.is_empty() {
                groups.push(std::mem::take(&mut cur));
            }
            continue;
        }
        cur.push(child);
    }
    if !cur.is_empty() {
        groups.push(cur);
    }
    groups
}

fn token_group_slice<'a>(src: &'a str, group: &[Node<'_>]) -> Option<&'a str> {
    let first = group.first()?;
    let last = group.last()?;
    crate::visit_support::span_text(src, *first, *last)
}

fn token_tree_inner_slice<'a>(src: &'a str, tt: Node<'_>) -> Option<&'a str> {
    let kids: Vec<Node<'_>> = children(tt)
        .into_iter()
        .filter(|c| c.is_named() || !matches!(c.kind(), "(" | ")"))
        .collect();
    token_group_slice(src, &kids)
}

fn unquote_rust_string_literal(raw: &str) -> Option<String> {
    // text: A-literal unquotes attribute string and raw-string literal tokens
    if let Some(inner) = raw.strip_prefix('"').and_then(|s| s.strip_suffix('"')) {
        return Some(inner.to_owned());
    }
    if let Some(rest) = raw.strip_prefix('r') {
        let hashes = rest.bytes().take_while(|&b| b == b'#').count();
        let body = rest.get(hashes..)?;
        let inner = body.strip_prefix('"')?;
        let trimmed = inner.get(..inner.len().checked_sub(1 + hashes)?)?;
        if inner.ends_with(&raw[1..=hashes + 1]) {
            return Some(trimmed.to_owned());
        }
    }
    None
}

fn collect_derive_names_from_token_tree(src: &str, tt: Node<'_>, out: &mut Vec<String>) {
    for grp in split_token_tree_groups(tt) {
        let mut path = String::new();
        for tok in grp {
            if tok.kind() == "::" {
                path.push_str("::");
            } else if matches!(
                tok.kind(),
                "identifier" | "type_identifier" | "crate" | "self" | "super"
            ) {
                path.push_str(slice_src(src, tok));
            }
        }
        if !path.is_empty() {
            out.push(path);
        }
    }
}

fn group_leading_attr_path(src: &str, grp: &[Node<'_>]) -> (String, Option<Node<'static>>) {
    let mut parts: Vec<&str> = Vec::new();
    for tok in grp {
        if tok.kind() == "::" {
            continue;
        }
        if matches!(tok.kind(), "identifier" | "crate" | "self" | "super") {
            parts.push(slice_src(src, *tok));
        } else {
            break;
        }
    }
    (parts.join("::"), None)
}

fn collect_derives_from_cfg_attr_group(src: &str, grp: &[Node<'_>], out: &mut Vec<String>) {
    let (path, _) = group_leading_attr_path(src, grp);
    if (path == "derive" || path.ends_with("::derive"))
        && let Some(tt) = grp.iter().find(|n| n.kind() == "token_tree")
    {
        collect_derive_names_from_token_tree(src, *tt, out);
    }
}

fn token_group_is_test(src: &str, grp: &[Node<'_>]) -> bool {
    let (path, _) = group_leading_attr_path(src, grp);
    (path == "test" || path.ends_with("::test"))
        && !grp.iter().any(|n| !n.is_named() && n.kind() == "=")
}

fn token_group_marks_positive_test(src: &str, grp: &[Node<'_>]) -> bool {
    let Some(first) = grp.first() else {
        return false;
    };
    if grp.len() == 1 && first.kind() == "identifier" {
        return slice_src(src, *first) == "test";
    }
    if first.kind() == "identifier"
        && matches!(slice_src(src, *first), "all" | "any")
        && let Some(inner_tt) = grp.get(1).filter(|n| n.kind() == "token_tree")
    {
        return split_token_tree_groups(*inner_tt)
            .into_iter()
            .any(|sub| token_group_marks_positive_test(src, &sub));
    }
    false
}

fn token_tree_marks_positive_test(src: &str, tt: Node<'_>) -> bool {
    let inner: Vec<Node<'_>> = children(tt)
        .into_iter()
        .filter(|c| c.is_named() || !matches!(c.kind(), "(" | ")"))
        .collect();
    token_group_marks_positive_test(src, &inner)
}

fn is_ref_wrapper_ident(name: &str) -> bool {
    matches!(
        name,
        "Box"
            | "Arc"
            | "Rc"
            | "Weak"
            | "Ref"
            | "RefMut"
            | "MutexGuard"
            | "RwLockReadGuard"
            | "RwLockWriteGuard"
    ) || REFERENCE_WRAPPERS
        .iter()
        // text: A-ident matches wrapper identifier against REFERENCE_WRAPPERS entries
        .any(|w| w.strip_suffix('<').is_some_and(|prefix| prefix == name))
}

fn ast_field_core_type(src: &str, node: Node<'_>, is_ref: bool) -> Option<(String, bool)> {
    match node.kind() {
        "reference_type" | "pointer_type" => node
            .child_by_field_name("type")
            .and_then(|inner| ast_field_core_type(src, inner, true)),
        "dynamic_type" | "abstract_type" => node
            .child_by_field_name("trait")
            .and_then(|inner| ast_field_core_type(src, inner, is_ref)),
        "bounded_type" => children(node)
            .into_iter()
            .find(|c| c.is_named() && !matches!(c.kind(), "lifetime" | "use_bounds"))
            .and_then(|inner| ast_field_core_type(src, inner, is_ref)),
        "tuple_type" => {
            let named: Vec<Node<'_>> = children(node).into_iter().filter(Node::is_named).collect();
            if named.len() == 1 {
                ast_field_core_type(src, named[0], is_ref)
            } else {
                None
            }
        }
        "generic_type" => {
            let ty_child = node.child_by_field_name("type")?;
            let outer_short = match ty_child.kind() {
                "scoped_type_identifier" => ty_child
                    .child_by_field_name("name")
                    .map_or("", |n| slice_src(src, n)),
                _ => slice_src(src, ty_child),
            };
            let next_ref = is_ref || is_ref_wrapper_ident(outer_short);
            if let Some(args) = node.child_by_field_name("type_arguments") {
                let type_args: Vec<Node<'_>> = children(args)
                    .into_iter()
                    .filter(|c| c.is_named() && !matches!(c.kind(), "lifetime" | "use_bounds"))
                    .collect();
                if type_args.len() == 1 && is_builtin_type(outer_short) {
                    return ast_field_core_type(src, type_args[0], next_ref);
                }
            }
            Some((outer_short.to_owned(), next_ref))
        }
        "scoped_type_identifier" => node
            .child_by_field_name("name")
            .map(|n| (slice_src(src, n).to_owned(), is_ref)),
        "type_identifier" | "primitive_type" => Some((slice_src(src, node).to_owned(), is_ref)),
        _ => None,
    }
}

pub(super) fn children(node: Node<'_>) -> Vec<Node<'_>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).collect()
}

pub(super) fn child_of_kind<'t>(node: Node<'t>, kind: &str) -> Option<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor).find(|c| c.kind() == kind)
}

pub(super) fn children_of_kind<'t>(node: Node<'t>, kind: &str) -> Vec<Node<'t>> {
    let mut cursor = node.walk();
    node.children(&mut cursor)
        .filter(|c| c.kind() == kind)
        .collect()
}

/// The first descendant of `kind` in pre-order (`_iter_descendants`).
fn first_descendant_of_kind<'t>(node: Node<'t>, kind: &str) -> Option<Node<'t>> {
    for child in children(node) {
        if child.kind() == kind {
            return Some(child);
        }
        if let Some(found) = first_descendant_of_kind(child, kind) {
            return Some(found);
        }
    }
    None
}

/// `_make_range`: 1-based lines, 0-based byte columns.
pub(super) fn range_of(node: Node<'_>) -> Range {
    let (start, end) = (node.start_position(), node.end_position());
    Range::new(
        to_u32(start.row + 1),
        to_u32(start.column),
        to_u32(end.row + 1),
        to_u32(end.column),
    )
}

fn to_u32(value: usize) -> u32 {
    u32::try_from(value).unwrap_or(u32::MAX)
}

/// A `Range` as Python's dump writes the dataclass inside metadata.
fn range_value(range: Range) -> Value {
    let position = |line: u32, column: u32| {
        object([("line", Value::from(line)), ("column", Value::from(column))])
    };
    Value::Object(object([
        (
            "start",
            Value::Object(position(range.start.line, range.start.column)),
        ),
        (
            "end",
            Value::Object(position(range.end.line, range.end.column)),
        ),
    ]))
}

/// A JSON object from key/value pairs, in order.
pub(super) fn object<const N: usize>(pairs: [(&str, Value); N]) -> Map<String, Value> {
    pairs.into_iter().map(|(k, v)| (k.to_owned(), v)).collect()
}

fn strings(values: &[String]) -> Value {
    Value::Array(values.iter().cloned().map(Value::String).collect())
}

const PARAM_PAIR_BYTES: usize = 96;

/// Pairs as Python's JSON writes a list of tuples.
fn pairs_value(pairs: &[Pair]) -> Value {
    Value::Array(
        pairs
            .iter()
            .map(|(n, t)| Value::Array(vec![Value::String(n.clone()), Value::String(t.clone())]))
            .collect(),
    )
}

fn pairs_byte_cost(pairs: &[Pair]) -> usize {
    pairs.iter().fold(0usize, |acc, (n, t)| {
        acc.saturating_add(n.len())
            .saturating_add(t.len())
            .saturating_add(PARAM_PAIR_BYTES)
    })
}

fn merged_pairs_bytes(inherited: &[Pair], own: &[Pair]) -> usize {
    pairs_byte_cost(inherited).saturating_add(pairs_byte_cost(own))
}

/// Count copied parameters in the output budget before building metadata arrays.
fn kept_pairs_value(pairs: &[Pair], precharged: usize) -> Option<Value> {
    let bytes = pairs_byte_cost(pairs).saturating_sub(precharged);
    limits::charge(bytes).then(|| pairs_value(pairs))
}

fn insert_enhanced_generics(map: &mut Map<String, Value>, generics: &EnhancedGenerics) {
    if limits::is_exceeded() {
        return;
    }
    let mut pre = generics.take_precharged();
    let charge_with_pre = |cost: usize, pre: &mut usize| -> usize {
        let used = (*pre).min(cost);
        *pre -= used;
        used
    };
    if !generics.type_params.is_empty() {
        let used_pre = charge_with_pre(pairs_byte_cost(&generics.type_params), &mut pre);
        if let Some(val) = kept_pairs_value(&generics.type_params, used_pre) {
            map.insert("type_parameters".to_owned(), val);
        }
    }
    if !generics.const_params.is_empty() {
        let used_pre = charge_with_pre(pairs_byte_cost(&generics.const_params), &mut pre);
        if let Some(val) = kept_pairs_value(&generics.const_params, used_pre) {
            map.insert("const_parameters".to_owned(), val);
        }
    }
}

fn ast_impl_type_name(node: Node<'_>, source: &str) -> Option<String> {
    match node.kind() {
        "type_identifier" | "primitive_type" => crate::visit_support::ident(source, node)
            .filter(|s| !s.is_empty())
            .map(str::to_owned),
        "scoped_type_identifier" => {
            let name = node
                .child_by_field_name("name")
                .and_then(|n| ast_impl_type_name(n, source))?;
            if let Some(path) = node.child_by_field_name("path")
                && let Some(pfx) = ast_impl_scoped_path(path, source)
            {
                return Some(format!("{pfx}::{name}"));
            }
            Some(name)
        }
        "generic_type" => node
            .child_by_field_name("type")
            .and_then(|t| ast_impl_type_name(t, source)),
        "reference_type" | "pointer_type" => node
            .child_by_field_name("type")
            .and_then(|t| ast_impl_type_name(t, source)),
        "dynamic_type" | "abstract_type" => node
            .child_by_field_name("trait")
            .and_then(|t| ast_impl_type_name(t, source)),
        "bounded_type" | "parenthesized_type" => {
            let mut cursor = node.walk();
            node.named_children(&mut cursor)
                .find_map(|c| ast_impl_type_name(c, source))
        }
        _ => None,
    }
}

fn ast_impl_scoped_path(node: Node<'_>, source: &str) -> Option<String> {
    match node.kind() {
        "identifier" | "type_identifier" | "crate" | "super" | "self" => {
            crate::visit_support::ident(source, node)
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
        }
        "scoped_type_identifier" | "scoped_identifier" => {
            let name = node
                .child_by_field_name("name")
                .map(|n| crate::visit_support::raw_node_text(source, n))
                .filter(|s| !s.is_empty())?;
            if let Some(path) = node.child_by_field_name("path")
                && let Some(pfx) = ast_impl_scoped_path(path, source)
            {
                return Some(format!("{pfx}::{name}"));
            }
            Some(name.to_owned())
        }
        "generic_type" => node
            .child_by_field_name("type")
            .and_then(|t| ast_impl_scoped_path(t, source)),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn inherited_parameter_copy_stops_once_output_budget_refuses() {
        use std::fmt::Write;

        let mut src = String::from("pub trait BigTrait<T: Clone + Send, const N: usize> {\n");
        for i in 0..50 {
            let _ = writeln!(src, "    fn m{i:02}();");
        }
        src.push_str("}\n");

        TEST_COPIED_INHERITED_PAIRS.set(0);
        let full = limits::with_output_budget(|| parse_source_with("t.rs", &src, true))
            .expect("small trait fits full budget");
        assert_eq!(full.symbols.len(), 51);
        let full_copies = TEST_COPIED_INHERITED_PAIRS.get();
        assert_eq!(full_copies, 50 * 2);

        // Tight budget that runs out after a few methods: copying stops at refusal.
        let one_method_approx = src.len() + 6 * (PARAM_PAIR_BYTES + 24);
        TEST_COPIED_INHERITED_PAIRS.set(0);
        let res = limits::with_test_output_budget(one_method_approx, || {
            parse_source_with("t.rs", &src, true)
        });
        assert!(res.is_err(), "expected budget exceeded error");
        let stopped_copies = TEST_COPIED_INHERITED_PAIRS.get();
        assert!(
            stopped_copies > 0 && stopped_copies < full_copies,
            "expected inherited pair copies to stop after refusal: got {stopped_copies} vs full {full_copies}"
        );
    }

    #[test]
    fn parameter_name_indexing_is_linear_in_lookup_count() {
        use std::fmt::Write;

        let build_merge_src = |n: usize| -> String {
            let mut src = String::from("impl<");
            for i in 0..n {
                if i > 0 {
                    src.push_str(", ");
                }
                let _ = write!(src, "T{i}: Copy");
            }
            src.push_str("> S {\n    fn m<");
            for i in 0..n {
                if i > 0 {
                    src.push_str(", ");
                }
                if i % 2 == 0 {
                    let _ = write!(src, "T{i}: Send");
                } else {
                    let _ = write!(src, "U{i}: Sync");
                }
            }
            src.push_str(">() {}\n}\n");
            src
        };

        let run_count = |src: &str| -> usize {
            TEST_PARAM_NAME_COMPARISONS.set(0);
            let parsed = limits::with_output_budget(|| parse_source_with("t.rs", src, true))
                .expect("indexed merge fits budget");
            assert_eq!(parsed.symbols.len(), 1);
            TEST_PARAM_NAME_COMPARISONS.get()
        };

        let small_merge = run_count(&build_merge_src(150));
        let large_merge = run_count(&build_merge_src(600));
        assert!(
            small_merge >= 75 && large_merge <= small_merge * 5 && large_merge <= 3 * 600,
            "merge comparison count should stay linear: 150->{small_merge}, 600->{large_merge}"
        );

        let parsed_order = parse_source_with(
            "t.rs",
            "impl<A: Copy, B: Clone, const C: usize> S { fn m<B: Send, D: Sync, const E: u8>() {} }",
            true,
        );
        assert_eq!(
            parsed_order.symbols[0].metadata.get("type_parameters"),
            Some(&serde_json::json!([
                ["A", "Copy"],
                ["B", "Send"],
                ["D", "Sync"]
            ]))
        );
        assert_eq!(
            parsed_order.symbols[0].metadata.get("const_parameters"),
            Some(&serde_json::json!([["C", "usize"], ["E", "u8"]]))
        );

        let build_where_src = |n: usize| -> String {
            let mut src = String::from("pub fn f<");
            for i in 0..n {
                if i > 0 {
                    src.push_str(", ");
                }
                let _ = write!(src, "T{i}");
            }
            src.push_str(">() where ");
            for i in 0..n {
                if i > 0 {
                    src.push_str(", ");
                }
                let _ = write!(src, "T{i}: Send, T{i}: Sync");
            }
            src.push_str(" {}\n");
            src
        };

        let small_where = run_count(&build_where_src(150));
        let large_where = run_count(&build_where_src(600));
        assert!(
            small_where >= 300 && large_where <= small_where * 5 && large_where <= 4 * 600,
            "where comparison count should stay linear: 150->{small_where}, 600->{large_where}"
        );
    }

    #[test]
    fn function_parameter_bounds_stop_once_output_budget_refuses() {
        use std::fmt::Write;

        let long_name = "P".repeat(16_000);
        let mut src = format!("pub fn f<{long_name}: ");
        for i in 0..64 {
            if i > 0 {
                src.push_str(" + ");
            }
            let _ = write!(src, "B{i:02}");
        }
        src.push_str(">() {}");

        let full = limits::with_output_budget(|| parse_source_with("t.rs", &src, true))
            .expect("64 bounds fit full budget");
        assert_eq!(full.symbols.len(), 1);
        let full_rels = full.relationships.len();
        assert_eq!(full_rels, 64);

        let tight_budget = src.len() + 2 * long_name.len() + 10 * long_name.len();
        let res =
            limits::with_test_output_budget(tight_budget, || parse_source_with("t.rs", &src, true));
        assert!(
            res.is_err(),
            "expected budget exceeded error for long param bounds"
        );
    }

    #[test]
    fn format_trait_bounds_stops_appending_once_output_budget_refuses() {
        use std::fmt::Write;

        let binder_lt = format!("'{}", "a".repeat(2_000));
        let mut src = format!("pub fn f<T>() where for<{binder_lt}> T: ");
        for i in 0..64 {
            if i > 0 {
                src.push_str(" + ");
            }
            let _ = write!(src, "B{i:02}");
        }
        src.push_str(" {}");

        TEST_FORMAT_BOUND_APPENDS.set(0);
        let full = limits::with_output_budget(|| parse_source_with("t.rs", &src, true))
            .expect("64 bounds fit full budget");
        assert_eq!(full.symbols.len(), 1);
        assert_eq!(TEST_FORMAT_BOUND_APPENDS.get(), 64);

        let tight_budget = src.len() + 12 * 2_020;
        TEST_FORMAT_BOUND_APPENDS.set(0);
        let res =
            limits::with_test_output_budget(tight_budget, || parse_source_with("t.rs", &src, true));
        assert!(res.is_err(), "expected budget exceeded error");
        let stopped = TEST_FORMAT_BOUND_APPENDS.get();
        assert!(
            stopped > 0 && stopped < 64,
            "expected bound building to stop once budget refuses: got {stopped}"
        );
    }
}

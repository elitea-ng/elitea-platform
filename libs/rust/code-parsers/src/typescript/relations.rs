//! Pass 1b: the Python `RelationshipExtractor` (calls, references, creates,
//! alias-of) and `_extract_defines_relationships`.
//!
//! Python quirks kept, because the graph is built from them:
//!
//! * the scope stack starts EMPTY (no module stem), so a method's computed
//!   name is `Class.method` while its symbol's full name is
//!   `module.Class.method`; the lookup then falls back to the first symbol
//!   with the bare name — which may be another file-local symbol of that
//!   name;
//! * every handler is followed by the generic walk of the node's children,
//!   so a class, function, method or arrow body is walked twice: once inside
//!   the handler (scope pushed, current symbol set) and once more after it
//!   with the outer state. The second walk attributes the body's calls and
//!   references to the ENCLOSING symbol too. Validation later drops exact
//!   duplicates (first wins), so only the differently-attributed copies
//!   survive.
//!
//! The double walk is exponential in nesting depth. Its output depends only
//! on the node and the walk state (scope stack, current symbol), and a
//! repeated (node, state) visit can only re-emit relationships that are
//! already in the list — which validation drops — so a repeat is skipped.
//! The output is the Python output; only the wasted work is gone.

use super::ast::{children, find_child, range, starts_lower, starts_upper, stem, text};
use super::source::Source;
use crate::model::{Range, Relationship, RelationshipType, Symbol, SymbolType};
use serde_json::{Map, Value, json};
use std::collections::{HashMap, HashSet};
use std::rc::Rc;
use tree_sitter::Node;

/// `self.ts_keywords`: never the target of a call or reference.
const TS_KEYWORDS: &[&str] = &[
    "abstract",
    "any",
    "as",
    "async",
    "await",
    "boolean",
    "break",
    "case",
    "catch",
    "class",
    "const",
    "constructor",
    "continue",
    "debugger",
    "declare",
    "default",
    "delete",
    "do",
    "else",
    "enum",
    "export",
    "extends",
    "false",
    "finally",
    "for",
    "from",
    "function",
    "get",
    "if",
    "implements",
    "import",
    "in",
    "instanceof",
    "interface",
    "is",
    "keyof",
    "let",
    "module",
    "namespace",
    "never",
    "new",
    "null",
    "number",
    "of",
    "package",
    "private",
    "protected",
    "public",
    "readonly",
    "require",
    "return",
    "set",
    "static",
    "string",
    "super",
    "switch",
    "symbol",
    "this",
    "throw",
    "true",
    "try",
    "type",
    "typeof",
    "undefined",
    "unique",
    "unknown",
    "var",
    "void",
    "while",
    "with",
    "yield",
];

/// Generic types whose base is not a reference (their arguments still are).
const BUILTIN_GENERICS: &[&str] = &[
    "Array", "Promise", "Map", "Set", "Record", "Partial", "Required", "Readonly", "Pick", "Omit",
];

fn is_keyword(name: &str) -> bool {
    TS_KEYWORDS.contains(&name)
}

fn is_non_callable_keyword(name: &str) -> bool {
    is_keyword(name) && !matches!(name, "get" | "set" | "delete" | "from" | "of")
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum TsParentKind {
    Object,
    TypeMemberContainer,
    ExportStatement,
    Other,
}

impl TsParentKind {
    fn from_kind(kind: &str) -> Self {
        match kind {
            "object" => Self::Object,
            "interface_body" | "class_body" => Self::TypeMemberContainer,
            "export_statement" => Self::ExportStatement,
            _ => Self::Other,
        }
    }
}

#[derive(Default)]
struct TsShadowFrame {
    own: HashMap<String, bool>,
    shared: Option<Rc<HashMap<String, bool>>>,
}

enum TsClassRelCtx {
    Named(String),
    Expr(HashMap<(String, bool), String>),
    NoClassThis,
}

type TypeUndoFrame = Vec<(String, Option<String>)>;
type VarDepthUndoFrame = Vec<(String, Option<usize>)>;
type CallUndoFrame = Vec<(String, Option<(String, bool)>)>;
type DestructuredCallUndoFrame = Vec<(String, Option<(String, bool, String)>)>;
type TypePropUndoFrame = Vec<(String, Option<(String, String)>)>;
type MemberCallUndoFrame = Vec<(String, Option<(String, String, bool, Option<String>)>)>;

pub(super) struct RelationshipExtractor<'a> {
    source: &'a Source,
    file_path: &'a str,
    symbols: &'a [Symbol],
    by_name: HashMap<&'a str, usize>,
    by_full_name: HashMap<&'a str, usize>,
    by_range: HashMap<Range, usize>,
    pub(super) relationships: Vec<Relationship>,
    scope_stack: Vec<String>,
    class_scope_stack: Vec<super::FieldOwnerKey>,
    current: Option<usize>,
    /// The interned id of (scope stack, current symbol, `inside_function`).
    state: u32,
    states: HashMap<(String, Option<usize>, bool), u32>,
    visited: HashSet<(usize, u32)>,
    /// Add each call's receiver ([`crate::ParseOptions::call_receivers`]).
    pub(super) call_receivers: bool,
    pub(super) enhanced_graph: bool,
    reopened_ns: &'a super::TsReopenedNsMaps,
    fn_depth: usize,
    parent_kinds: Vec<TsParentKind>,
    claimed_callables: HashMap<usize, bool>,
    local_var_types: HashMap<String, String>,
    local_var_call_sources: HashMap<String, (String, bool)>,
    local_var_destructured_calls: HashMap<String, (String, bool, String)>,
    local_var_type_props: HashMap<String, (String, String)>,
    local_var_member_calls: HashMap<String, (String, String, bool, Option<String>)>,
    local_imported_iter_sources: HashMap<String, (String, bool)>,
    local_iterable_elem_types: HashMap<String, String>,
    local_map_value_types: HashMap<String, String>,
    local_var_scope_depth: HashMap<String, usize>,
    type_undo: Vec<TypeUndoFrame>,
    call_undo: Vec<CallUndoFrame>,
    destructured_call_undo: Vec<DestructuredCallUndoFrame>,
    type_prop_undo: Vec<TypePropUndoFrame>,
    member_call_undo: Vec<MemberCallUndoFrame>,
    imported_iter_undo: Vec<CallUndoFrame>,
    iterable_elem_undo: Vec<TypeUndoFrame>,
    map_value_undo: Vec<TypeUndoFrame>,
    var_depth_undo: Vec<VarDepthUndoFrame>,
    local_var_bindings: Vec<HashSet<String>>,
    scoped_shadow_names: Vec<TsShadowFrame>,
    blocked_types: super::TsBlockedTypeScopes,
    class_field_types: HashMap<(super::FieldOwnerKey, String), String>,
    type_props_by_owner: HashMap<String, HashMap<String, String>>,
    imported_names: HashMap<String, bool>,
    lexical_container_ids: Vec<usize>,
    active_ns_prefix: Vec<String>,
    saved_ns_prefixes: Vec<Vec<String>>,
    enclosing_ns_scopes: Vec<(String, usize, usize)>,
    class_rel_path_stack: Vec<TsClassRelCtx>,
    this_is_static_stack: Vec<bool>,
}

impl<'a> RelationshipExtractor<'a> {
    /// `symbols` is the extractor's raw list (before validation), as Python
    /// passes it; lookups return the FIRST symbol with a name.
    #[allow(clippy::too_many_arguments)]
    pub(super) fn new(
        source: &'a Source,
        file_path: &'a str,
        symbols: &'a [Symbol],
        enhanced_graph: bool,
        class_field_types: HashMap<(super::FieldOwnerKey, String), String>,
        type_prop_types: HashMap<(String, String), String>,
        imported_names: HashMap<String, bool>,
        reopened_ns: &'a super::TsReopenedNsMaps,
    ) -> Self {
        let mut by_name = HashMap::new();
        let mut by_full_name = HashMap::new();
        let mut by_range = HashMap::new();
        let file_stem = stem(file_path);
        for (index, symbol) in symbols.iter().enumerate() {
            let allow_bare = !enhanced_graph
                || (!matches!(
                    symbol.symbol_type,
                    SymbolType::Parameter | SymbolType::Module | SymbolType::Namespace
                ) && (symbol.parent_symbol.is_none()
                    || symbol.parent_symbol.as_deref() == Some(file_stem.as_str())));
            if allow_bare {
                by_name.entry(symbol.name.as_str()).or_insert(index);
            }
            if let Some(full) = symbol.full_name.as_deref().filter(|f| !f.is_empty()) {
                by_full_name.entry(full).or_insert(index);
            }
            if !matches!(
                symbol.symbol_type,
                SymbolType::Module | SymbolType::Parameter | SymbolType::Namespace
            ) {
                by_range.entry(symbol.range).or_insert(index);
            }
        }
        let mut type_props_by_owner: HashMap<String, HashMap<String, String>> = HashMap::new();
        for ((owner, prop), prop_ty) in type_prop_types {
            type_props_by_owner
                .entry(owner)
                .or_default()
                .insert(prop, prop_ty);
        }
        let mut extractor = Self {
            source,
            file_path,
            symbols,
            by_name,
            by_full_name,
            by_range,
            relationships: Vec::new(),
            scope_stack: Vec::new(),
            class_scope_stack: Vec::new(),
            current: None,
            state: 0,
            states: HashMap::new(),
            visited: HashSet::new(),
            call_receivers: false,
            enhanced_graph,
            reopened_ns,
            fn_depth: 0,
            parent_kinds: Vec::new(),
            claimed_callables: HashMap::new(),
            local_var_types: HashMap::new(),
            local_var_call_sources: HashMap::new(),
            local_var_destructured_calls: HashMap::new(),
            local_var_type_props: HashMap::new(),
            local_var_member_calls: HashMap::new(),
            local_imported_iter_sources: HashMap::new(),
            local_iterable_elem_types: HashMap::new(),
            local_map_value_types: HashMap::new(),
            local_var_scope_depth: HashMap::new(),
            type_undo: Vec::new(),
            call_undo: Vec::new(),
            destructured_call_undo: Vec::new(),
            type_prop_undo: Vec::new(),
            member_call_undo: Vec::new(),
            imported_iter_undo: Vec::new(),
            iterable_elem_undo: Vec::new(),
            map_value_undo: Vec::new(),
            var_depth_undo: Vec::new(),
            local_var_bindings: Vec::new(),
            scoped_shadow_names: Vec::new(),
            blocked_types: super::TsBlockedTypeScopes::default(),
            class_field_types,
            type_props_by_owner,
            imported_names,
            lexical_container_ids: Vec::new(),
            active_ns_prefix: Vec::new(),
            saved_ns_prefixes: Vec::new(),
            enclosing_ns_scopes: Vec::new(),
            class_rel_path_stack: Vec::new(),
            this_is_static_stack: Vec::new(),
        };
        extractor.refresh_state();
        extractor
    }

    fn current_container_id(&self) -> usize {
        self.lexical_container_ids.last().copied().unwrap_or(0)
    }

    fn enclosing_ns_annotation(&self) -> Option<Value> {
        if !self.enhanced_graph || self.enclosing_ns_scopes.is_empty() {
            return None;
        }
        let items = self
            .enclosing_ns_scopes
            .iter()
            .map(|(path, cid, bid)| {
                Value::Array(vec![
                    Value::String(path.clone()),
                    Value::from(*cid as u64),
                    Value::from(*bid as u64),
                ])
            })
            .collect();
        Some(Value::Array(items))
    }

    fn push_undo_frame(&mut self) {
        self.type_undo.push(Vec::new());
        self.call_undo.push(Vec::new());
        self.destructured_call_undo.push(Vec::new());
        self.type_prop_undo.push(Vec::new());
        self.member_call_undo.push(Vec::new());
        self.imported_iter_undo.push(Vec::new());
        self.iterable_elem_undo.push(Vec::new());
        self.map_value_undo.push(Vec::new());
        self.var_depth_undo.push(Vec::new());
    }

    fn pop_undo_frame(&mut self) {
        if let Some(entries) = self.type_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_types.insert(k, v);
                } else {
                    self.local_var_types.remove(&k);
                }
            }
        }
        if let Some(entries) = self.call_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_call_sources.insert(k, v);
                } else {
                    self.local_var_call_sources.remove(&k);
                }
            }
        }
        if let Some(entries) = self.destructured_call_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_destructured_calls.insert(k, v);
                } else {
                    self.local_var_destructured_calls.remove(&k);
                }
            }
        }
        if let Some(entries) = self.type_prop_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_type_props.insert(k, v);
                } else {
                    self.local_var_type_props.remove(&k);
                }
            }
        }
        if let Some(entries) = self.member_call_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_member_calls.insert(k, v);
                } else {
                    self.local_var_member_calls.remove(&k);
                }
            }
        }
        if let Some(entries) = self.imported_iter_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_imported_iter_sources.insert(k, v);
                } else {
                    self.local_imported_iter_sources.remove(&k);
                }
            }
        }
        if let Some(entries) = self.iterable_elem_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_iterable_elem_types.insert(k, v);
                } else {
                    self.local_iterable_elem_types.remove(&k);
                }
            }
        }
        if let Some(entries) = self.map_value_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_map_value_types.insert(k, v);
                } else {
                    self.local_map_value_types.remove(&k);
                }
            }
        }
        if let Some(entries) = self.var_depth_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.local_var_scope_depth.insert(k, v);
                } else {
                    self.local_var_scope_depth.remove(&k);
                }
            }
        }
    }

    fn record_local_var_depth(&mut self, key: String) {
        let prev = self
            .local_var_scope_depth
            .insert(key.clone(), self.scoped_shadow_names.len());
        if let Some(frame) = self.var_depth_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_local_var_type(&mut self, key: String, val: String) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_var_types.insert(key.clone(), val);
        if let Some(frame) = self.type_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_destructured_call_source(&mut self, key: String, val: (String, bool, String)) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_var_destructured_calls.insert(key.clone(), val);
        if let Some(frame) = self.destructured_call_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_local_type_prop(&mut self, key: String, val: (String, String)) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_var_type_props.insert(key.clone(), val);
        if let Some(frame) = self.type_prop_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_member_call_source(
        &mut self,
        key: String,
        val: (String, String, bool, Option<String>),
    ) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_var_member_calls.insert(key.clone(), val);
        if let Some(frame) = self.member_call_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_imported_iter_source(&mut self, key: String, val: (String, bool)) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_imported_iter_sources.insert(key.clone(), val);
        if let Some(frame) = self.imported_iter_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_iterable_elem_type(&mut self, key: String, val: String) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_iterable_elem_types.insert(key.clone(), val);
        if let Some(frame) = self.iterable_elem_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn insert_map_value_type(&mut self, key: String, val: String) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_map_value_types.insert(key.clone(), val);
        if let Some(frame) = self.map_value_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn clear_local_var_inference(&mut self, key: &str) {
        if let Some(prev) = self.local_var_types.remove(key)
            && let Some(frame) = self.type_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_var_call_sources.remove(key)
            && let Some(frame) = self.call_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_var_destructured_calls.remove(key)
            && let Some(frame) = self.destructured_call_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_var_type_props.remove(key)
            && let Some(frame) = self.type_prop_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_var_member_calls.remove(key)
            && let Some(frame) = self.member_call_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_imported_iter_sources.remove(key)
            && let Some(frame) = self.imported_iter_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_iterable_elem_types.remove(key)
            && let Some(frame) = self.iterable_elem_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_map_value_types.remove(key)
            && let Some(frame) = self.map_value_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
        if let Some(prev) = self.local_var_scope_depth.remove(key)
            && let Some(frame) = self.var_depth_undo.last_mut()
        {
            frame.push((key.to_owned(), Some(prev)));
        }
    }

    fn is_shadowed_by_local(&self, name: &str) -> bool {
        self.scoped_shadow_names.iter().rev().any(|f| {
            f.own.contains_key(name) || f.shared.as_deref().is_some_and(|m| m.contains_key(name))
        })
    }

    fn is_var_shadowed_by_shared(&self, name: &str) -> bool {
        let Some(&d) = self.local_var_scope_depth.get(name) else {
            return false;
        };
        self.scoped_shadow_names
            .iter()
            .skip(d)
            .any(|f| f.shared.as_deref().is_some_and(|m| m.contains_key(name)))
    }

    #[allow(clippy::too_many_lines)]
    fn collect_ts_decl_shadow_names(
        &self,
        ch: Node<'_>,
        include_block_decls: bool,
        binding_names: &mut Vec<String>,
        shadow_only_names: &mut Vec<String>,
        container_names: &mut Vec<String>,
    ) {
        match ch.kind() {
            "variable_declaration" => {
                for decl in children(ch) {
                    if decl.kind() == "variable_declarator"
                        && let Some(lhs) = decl.child_by_field_name("name")
                    {
                        if self.by_range.contains_key(&range(decl)) {
                            self.collect_ts_pattern_idents(lhs, shadow_only_names);
                        } else {
                            self.collect_ts_pattern_idents(lhs, binding_names);
                        }
                    }
                }
            }
            "function_declaration" | "generator_function_declaration" | "function_signature" => {
                if let Some(id) = find_child(ch, &["identifier"]) {
                    shadow_only_names.push(self.text(id));
                }
            }
            "lexical_declaration" if include_block_decls => {
                for decl in children(ch) {
                    if decl.kind() == "variable_declarator"
                        && let Some(lhs) = decl.child_by_field_name("name")
                    {
                        if self.by_range.contains_key(&range(decl)) {
                            self.collect_ts_pattern_idents(lhs, shadow_only_names);
                        } else {
                            self.collect_ts_pattern_idents(lhs, binding_names);
                        }
                    }
                }
            }
            "class_declaration" | "abstract_class_declaration" if include_block_decls => {
                if let Some(id) = find_child(ch, &["type_identifier", "identifier"]) {
                    container_names.push(self.text(id));
                }
            }
            "enum_declaration" if include_block_decls => {
                if let Some(id) = ch
                    .child_by_field_name("name")
                    .or_else(|| find_child(ch, &["identifier"]))
                {
                    container_names.push(self.text(id));
                }
            }
            "internal_module" | "module" if include_block_decls && ch.is_named() => {
                if let Some(name_node) = ch.child_by_field_name("name") {
                    match name_node.kind() {
                        "identifier" => container_names.push(self.text(name_node)),
                        "nested_identifier" => {
                            let mut parts = Vec::new();
                            super::symbols::collect_nested_ident_parts(
                                self.source,
                                name_node,
                                &mut parts,
                            );
                            if let Some(first) = parts.into_iter().next() {
                                container_names.push(first);
                            }
                        }
                        _ => {}
                    }
                }
            }
            "expression_statement" if include_block_decls => {
                for inner in children(ch) {
                    if matches!(inner.kind(), "internal_module" | "module") && inner.is_named() {
                        self.collect_ts_decl_shadow_names(
                            inner,
                            include_block_decls,
                            binding_names,
                            shadow_only_names,
                            container_names,
                        );
                    }
                }
            }
            "import_alias" if include_block_decls => {
                if let Some(id) = find_child(ch, &["identifier", "type_identifier"]) {
                    shadow_only_names.push(self.text(id));
                }
            }
            "import_statement" if include_block_decls => {
                for inner in children(ch) {
                    if inner.kind() == "import_alias" {
                        self.collect_ts_decl_shadow_names(
                            inner,
                            include_block_decls,
                            binding_names,
                            shadow_only_names,
                            container_names,
                        );
                    }
                }
            }
            "export_statement" if include_block_decls => {
                for inner in children(ch) {
                    if inner.is_named() {
                        self.collect_ts_decl_shadow_names(
                            inner,
                            include_block_decls,
                            binding_names,
                            shadow_only_names,
                            container_names,
                        );
                    }
                }
            }
            "ambient_declaration" if !super::is_declare_global(ch) => {
                for inner in children(ch) {
                    if inner.is_named() {
                        self.collect_ts_decl_shadow_names(
                            inner,
                            include_block_decls,
                            binding_names,
                            shadow_only_names,
                            container_names,
                        );
                    }
                }
            }
            _ => {}
        }
    }

    fn seed_ts_hoisted_fn_locals(&mut self, fn_node: Node<'_>) {
        if !self.enhanced_graph {
            return;
        }
        let Some(body) = find_child(fn_node, &["statement_block"]) else {
            return;
        };
        let mut var_binding_names = Vec::new();
        let mut shadow_only_names = Vec::new();
        let mut container_names = Vec::new();
        let mut stack = vec![body];
        while let Some(cur) = stack.pop() {
            let is_fn_top = cur.id() == body.id();
            for ch in children(cur) {
                self.collect_ts_decl_shadow_names(
                    ch,
                    is_fn_top,
                    &mut var_binding_names,
                    &mut shadow_only_names,
                    &mut container_names,
                );
                match ch.kind() {
                    "for_in_statement" => {
                        if super::ast::has_child(ch, "var")
                            && let Some(left) = ch.child_by_field_name("left")
                        {
                            self.collect_ts_pattern_idents(left, &mut var_binding_names);
                        }
                        stack.push(ch);
                    }
                    "statement_block" | "if_statement" | "else_clause" | "for_statement"
                    | "while_statement" | "do_statement" | "switch_statement" | "switch_body"
                    | "switch_case" | "switch_default" | "try_statement" | "catch_clause"
                    | "finally_clause" | "labeled_statement" => {
                        stack.push(ch);
                    }
                    _ => {}
                }
            }
        }
        for nm in container_names.into_iter().chain(shadow_only_names) {
            self.clear_local_var_inference(&nm);
            if let Some(frame) = self.scoped_shadow_names.last_mut() {
                frame.own.insert(nm, true);
            }
        }
        for nm in var_binding_names {
            self.clear_local_var_inference(&nm);
            if let Some(scope) = self.local_var_bindings.last_mut() {
                scope.insert(nm.clone());
            }
            if let Some(frame) = self.scoped_shadow_names.last_mut() {
                frame.own.insert(nm, true);
            }
        }
    }

    fn insert_local_call_source(&mut self, key: String, val: (String, bool)) {
        self.record_local_var_depth(key.clone());
        let prev = self.local_var_call_sources.insert(key.clone(), val);
        if let Some(frame) = self.call_undo.last_mut() {
            frame.push((key, prev));
        }
    }

    fn is_type_parameter(&self, name: &str) -> bool {
        self.blocked_types.has_type_param(name)
    }

    fn is_local_binding(&self, name: &str) -> bool {
        self.local_var_bindings
            .iter()
            .rev()
            .any(|s| s.contains(name))
    }

    fn push_type_params(&mut self, node: Node<'_>) {
        if self.enhanced_graph {
            self.blocked_types.push_type_params(node, self.source);
        }
    }

    fn pop_type_params(&mut self) {
        if self.enhanced_graph {
            self.blocked_types.pop();
        }
    }

    fn collect_ts_pattern_idents(&self, node: Node<'_>, out: &mut Vec<String>) {
        match node.kind() {
            "identifier"
            | "shorthand_property_identifier"
            | "shorthand_property_identifier_pattern" => {
                let s = self.text(node);
                if !s.is_empty() {
                    out.push(s);
                }
            }
            "pair_pattern" => {
                let kids = children(node);
                let key = kids
                    .iter()
                    .find(|c| {
                        matches!(
                            c.kind(),
                            "property_identifier"
                                | "identifier"
                                | "string"
                                | "computed_property_name"
                        )
                    })
                    .copied();
                if let Some(val) = kids.iter().rfind(|c| Some(**c) != key && c.is_named()) {
                    self.collect_ts_pattern_idents(*val, out);
                }
            }
            "assignment_pattern" | "object_assignment_pattern" => {
                if let Some(left) = node
                    .child_by_field_name("left")
                    .or_else(|| children(node).into_iter().next())
                {
                    self.collect_ts_pattern_idents(left, out);
                }
            }
            "required_parameter" | "optional_parameter" => {
                if let Some(pat) = node.child_by_field_name("pattern").or_else(|| {
                    find_child(
                        node,
                        &[
                            "identifier",
                            "object_pattern",
                            "array_pattern",
                            "rest_pattern",
                            "assignment_pattern",
                        ],
                    )
                }) {
                    self.collect_ts_pattern_idents(pat, out);
                }
            }
            "object_pattern" | "array_pattern" | "rest_pattern" => {
                for ch in children(node) {
                    if ch.is_named() {
                        self.collect_ts_pattern_idents(ch, out);
                    }
                }
            }
            _ => {}
        }
    }

    fn seed_param_bindings(&mut self, fn_node: Node<'_>) {
        if self.local_var_bindings.is_empty() {
            return;
        }
        let mut names = Vec::new();
        if let Some(params) = find_child(fn_node, &["formal_parameters"]) {
            for child in children(params) {
                self.collect_ts_pattern_idents(child, &mut names);
            }
        } else if let Some(param) = fn_node.child_by_field_name("parameter") {
            self.collect_ts_pattern_idents(param, &mut names);
        }
        if let Some(scope) = self.local_var_bindings.last_mut() {
            for name in &names {
                scope.insert(name.clone());
            }
        }
        for name in names {
            self.clear_local_var_inference(&name);
            if let Some(frame) = self.scoped_shadow_names.last_mut() {
                frame.own.insert(name, true);
            }
        }
    }

    fn refresh_state(&mut self) {
        let key = (
            self.scope_stack.join("\u{0}"),
            self.current,
            self.fn_depth > 0,
        );
        let next = u32::try_from(self.states.len()).unwrap_or(u32::MAX);
        self.state = *self.states.entry(key).or_insert(next);
    }

    fn set_current(&mut self, current: Option<usize>) {
        self.current = current;
        self.refresh_state();
    }

    fn text(&self, node: Node<'_>) -> String {
        text(self.source, node).to_owned()
    }

    /// `_find_symbol(full_name, name)`. Under `enhanced_graph`, strips the
    /// leading module stem when matching `SymbolExtractor`'s `Class.method` /
    /// `hook.nested` full names before falling back to top-level bare names.
    fn find_symbol(&self, full_name: &str, name: &str) -> Option<usize> {
        if let Some(&idx) = self.by_full_name.get(full_name) {
            return Some(idx);
        }
        if self.enhanced_graph
            && let Some((_, rest)) = full_name.split_once('.')
        {
            if let Some(&idx) = self.by_full_name.get(rest) {
                return Some(idx);
            }
            if !rest.contains('.') {
                return self.by_name.get(name).copied();
            }
            return None;
        }
        self.by_name.get(name).copied()
    }

    /// `symbol.full_name or symbol.name`.
    fn source_name(&self, index: usize) -> String {
        let symbol = &self.symbols[index];
        symbol
            .full_name
            .clone()
            .filter(|f| !f.is_empty())
            .unwrap_or_else(|| symbol.name.clone())
    }

    fn qualified(&self, name: &str) -> String {
        if self.scope_stack.is_empty() {
            name.to_owned()
        } else {
            let parent = self.scope_stack.join(".");
            if parent.is_empty() {
                name.to_owned()
            } else {
                format!("{parent}.{name}")
            }
        }
    }

    fn push(
        &mut self,
        source: usize,
        target: String,
        rel_type: RelationshipType,
        node: Node<'_>,
        mut annotations: Map<String, Value>,
    ) {
        if self.enhanced_graph && !target.contains('.') {
            let mark_local = match rel_type {
                RelationshipType::Calls => {
                    annotations
                        .get("receiver")
                        .and_then(Value::as_str)
                        .is_none_or(|r| r == "none")
                        && !annotations.contains_key("_inner_call_key")
                        && !annotations.contains_key("_inner_await_call_key")
                        && self.is_local_binding(&target)
                }
                RelationshipType::Creates => self.is_local_binding(&target),
                RelationshipType::References => {
                    self.is_local_binding(&target) || self.is_type_parameter(&target)
                }
                _ => false,
            };
            if mark_local {
                annotations.insert("local".to_owned(), Value::Bool(true));
            }
        }
        if self.enhanced_graph
            && matches!(
                rel_type,
                RelationshipType::Calls | RelationshipType::Creates
            )
        {
            annotations.insert("inside_function".to_owned(), Value::Bool(self.fn_depth > 0));
        }
        if matches!(
            rel_type,
            RelationshipType::Calls | RelationshipType::References | RelationshipType::Creates
        ) && let Some(ns_val) = self.enclosing_ns_annotation()
        {
            annotations.insert("_enclosing_ns".to_owned(), ns_val);
        }
        let mut rel = Relationship::new(self.source_name(source), target, rel_type, self.file_path);
        rel.source_range = Some(range(node));
        rel.annotations = annotations;
        self.relationships.push(rel);
    }

    pub(super) fn visit(&mut self, node: Node<'_>) {
        if !self.visited.insert((node.id(), self.state)) {
            return;
        }
        let parent_kind = self.parent_kinds.last().copied();
        self.parent_kinds.push(TsParentKind::from_kind(node.kind()));
        self.visit_inner(node, parent_kind);
        self.parent_kinds.pop();
    }

    #[allow(clippy::too_many_lines)]
    fn visit_inner(&mut self, node: Node<'_>, parent_kind: Option<TsParentKind>) {
        match node.kind() {
            "program" if self.enhanced_graph => {
                let file_stem = stem(self.file_path);
                let module_sym = self.find_symbol(&file_stem, &file_stem);
                self.lexical_container_ids.push(node.id());
                self.scope_stack.push(file_stem);
                self.current = module_sym;
                self.refresh_state();
                for child in children(node) {
                    self.visit(child);
                }
                self.current = None;
                self.scope_stack.pop();
                self.lexical_container_ids.pop();
                self.refresh_state();
                return;
            }
            "internal_module" if self.enhanced_graph => {
                self.visit_namespace_scope(node);
                return;
            }
            "module" if self.enhanced_graph && node.is_named() => {
                self.visit_namespace_scope(node);
                return;
            }
            "ambient_declaration" if self.enhanced_graph => {
                if super::is_declare_global(node)
                    && let Some(body) = find_child(node, &["statement_block"])
                {
                    self.push_undo_frame();
                    self.blocked_types.push_local_types(body, self.source);
                    for child in children(body) {
                        self.visit(child);
                    }
                    self.blocked_types.pop();
                    self.pop_undo_frame();
                    return;
                }
            }
            "class_static_block" if self.enhanced_graph => {
                self.this_is_static_stack.push(true);
                for child in children(node) {
                    self.visit(child);
                }
                self.this_is_static_stack.pop();
                return;
            }
            "public_field_definition" if self.enhanced_graph => {
                let is_static = super::symbols::has_modifier(node, "static")
                    || super::ast::has_child(node, "static");
                let val_id = node.child_by_field_name("value").map(|v| v.id());
                for child in children(node) {
                    if Some(child.id()) == val_id {
                        self.this_is_static_stack.push(is_static);
                        if !is_static {
                            self.fn_depth += 1;
                            self.refresh_state();
                        }
                        self.visit(child);
                        if !is_static {
                            self.fn_depth -= 1;
                            self.refresh_state();
                        }
                        self.this_is_static_stack.pop();
                    } else {
                        self.visit(child);
                    }
                }
                return;
            }
            "class_declaration" | "abstract_class_declaration" | "interface_declaration" => {
                self.visit_scope(node);
                if self.enhanced_graph {
                    return;
                }
            }
            "class" if self.enhanced_graph && self.by_range.contains_key(&range(node)) => {
                self.visit_scope(node);
                return;
            }
            "class" if self.enhanced_graph => {
                let own_name = find_child(node, &["type_identifier", "identifier"])
                    .map(|id| self.text(id))
                    .filter(|s| !s.is_empty());
                let mut own_methods: HashMap<(String, bool), String> = HashMap::new();
                if let Some(body) = find_child(node, &["class_body"]) {
                    for ch in children(body) {
                        if let Some(&sym_idx) = self.by_range.get(&range(ch)) {
                            let sym = &self.symbols[sym_idx];
                            if sym.symbol_type == SymbolType::Method {
                                own_methods.insert(
                                    (sym.name.clone(), sym.is_static),
                                    sym.full_name.clone().unwrap_or_else(|| sym.name.clone()),
                                );
                            }
                        }
                    }
                }
                self.push_type_params(node);
                if let Some(ref nm) = own_name {
                    self.blocked_types.push_single_local_type(nm);
                    self.push_undo_frame();
                    self.clear_local_var_inference(nm);
                    self.scoped_shadow_names.push(TsShadowFrame {
                        own: HashMap::from([(nm.clone(), true)]),
                        shared: None,
                    });
                }
                self.class_scope_stack.push((
                    node.id(),
                    String::new(),
                    own_name.clone().unwrap_or_default(),
                ));
                self.class_rel_path_stack
                    .push(TsClassRelCtx::Expr(own_methods));
                for child in children(node) {
                    self.visit(child);
                }
                self.class_rel_path_stack.pop();
                self.class_scope_stack.pop();
                if own_name.is_some() {
                    self.scoped_shadow_names.pop();
                    self.pop_undo_frame();
                    self.blocked_types.pop();
                }
                self.pop_type_params();
                return;
            }
            "function_declaration" => {
                self.visit_function(node, &["identifier"]);
                if self.enhanced_graph {
                    return;
                }
            }
            "generator_function_declaration" if self.enhanced_graph => {
                self.visit_function(node, &["identifier"]);
                return;
            }
            "function_signature" if self.enhanced_graph => {
                if let Some(symbol) = self.by_range.get(&range(node)).copied() {
                    self.push_type_params(node);
                    if let Some(params) = find_child(node, &["formal_parameters"]) {
                        self.parameter_references(params, symbol);
                    }
                    self.return_type_references(node, symbol);
                    self.pop_type_params();
                }
                return;
            }
            "method_definition" => {
                self.visit_function(node, &["property_identifier", "identifier"]);
                if self.enhanced_graph {
                    return;
                }
            }
            "lexical_declaration" => {
                if self.enhanced_graph {
                    self.visit_ts_var_decl_enhanced(node);
                    return;
                }
                self.visit_lexical_declaration(node);
            }
            "variable_declaration" if self.enhanced_graph => {
                self.visit_ts_var_decl_enhanced(node);
                return;
            }
            "pair" if self.enhanced_graph && parent_kind == Some(TsParentKind::Object) => {
                if self.visit_ts_pair_enhanced(node) {
                    return;
                }
            }
            "assignment_expression" if self.enhanced_graph => {
                if self.visit_ts_assignment_enhanced(node) {
                    return;
                }
            }
            "export_statement" if self.enhanced_graph && super::ast::has_child(node, "default") => {
                if self.visit_ts_default_export_enhanced(node) {
                    return;
                }
            }
            "arrow_function" | "function_expression" | "generator_function"
                if self.enhanced_graph =>
            {
                if self.claimed_callables.contains_key(&node.id()) {
                    return;
                }
                self.visit_ts_unclaimed_callable(node);
                return;
            }
            "statement_block" | "switch_body" | "for_statement" | "for_in_statement"
            | "catch_clause"
                if self.enhanced_graph =>
            {
                if node.kind() == "statement_block" && super::is_error_recovered_module_block(node)
                {
                    for child in children(node) {
                        self.visit(child);
                    }
                    return;
                }
                self.push_undo_frame();
                let mut block_bindings = HashSet::new();
                let mut block_shadows = HashMap::new();
                let mut binding_names = Vec::new();
                let mut shadow_only_names = Vec::new();
                let mut container_names = Vec::new();
                if node.kind() == "catch_clause"
                    && let Some(param) = node.child_by_field_name("parameter")
                {
                    self.collect_ts_pattern_idents(param, &mut binding_names);
                } else if node.kind() == "for_in_statement"
                    && let Some(left) = node.child_by_field_name("left")
                {
                    self.collect_ts_pattern_idents(left, &mut binding_names);
                } else if node.kind() == "for_statement"
                    && let Some(init) = node.child_by_field_name("initializer")
                    && matches!(init.kind(), "lexical_declaration" | "variable_declaration")
                {
                    for decl in children(init) {
                        if decl.kind() == "variable_declarator"
                            && let Some(lhs) = decl.child_by_field_name("name")
                        {
                            if self.by_range.contains_key(&range(decl)) {
                                self.collect_ts_pattern_idents(lhs, &mut shadow_only_names);
                            } else {
                                self.collect_ts_pattern_idents(lhs, &mut binding_names);
                            }
                        }
                    }
                } else if node.kind() == "statement_block" {
                    for ch in children(node) {
                        self.collect_ts_decl_shadow_names(
                            ch,
                            true,
                            &mut binding_names,
                            &mut shadow_only_names,
                            &mut container_names,
                        );
                    }
                } else if node.kind() == "switch_body" {
                    for arm in children(node) {
                        if matches!(arm.kind(), "switch_case" | "switch_default") {
                            for ch in children(arm) {
                                self.collect_ts_decl_shadow_names(
                                    ch,
                                    true,
                                    &mut binding_names,
                                    &mut shadow_only_names,
                                    &mut container_names,
                                );
                            }
                        }
                    }
                }
                for nm in container_names.into_iter().chain(shadow_only_names) {
                    self.clear_local_var_inference(&nm);
                    block_shadows.insert(nm, true);
                }
                for nm in binding_names {
                    self.clear_local_var_inference(&nm);
                    block_bindings.insert(nm.clone());
                    block_shadows.insert(nm, true);
                }
                let for_of_info = if node.kind() == "for_in_statement"
                    && super::ast::has_child(node, "of")
                    && let Some(left) = node.child_by_field_name("left")
                    && left.kind() == "identifier"
                    && let Some(right) = node.child_by_field_name("right")
                {
                    let loop_var = self.text(left);
                    if let Some(ty) = self.infer_for_of_element_type(right) {
                        Some((loop_var, Ok(ty)))
                    } else {
                        self.infer_expr_imported_iter(right)
                            .map(|imp_src| (loop_var, Err(imp_src)))
                    }
                } else {
                    None
                };
                self.local_var_bindings.push(block_bindings);
                self.scoped_shadow_names.push(TsShadowFrame {
                    own: block_shadows,
                    shared: None,
                });
                let pushed_local_types = matches!(node.kind(), "statement_block" | "switch_body");
                if pushed_local_types {
                    self.lexical_container_ids.push(node.id());
                    self.saved_ns_prefixes
                        .push(std::mem::take(&mut self.active_ns_prefix));
                    self.blocked_types.push_local_types(node, self.source);
                }
                if let Some((loop_var, info)) = for_of_info {
                    match info {
                        Ok(elem_ty) => self.insert_local_var_type(loop_var, elem_ty),
                        Err(imp_src) => self.insert_imported_iter_source(loop_var, imp_src),
                    }
                }
                for child in children(node) {
                    self.visit(child);
                }
                if pushed_local_types {
                    self.blocked_types.pop();
                    if let Some(prev_ns) = self.saved_ns_prefixes.pop() {
                        self.active_ns_prefix = prev_ns;
                    }
                    self.lexical_container_ids.pop();
                }
                self.scoped_shadow_names.pop();
                self.local_var_bindings.pop();
                self.pop_undo_frame();
                return;
            }
            "call_expression" => self.visit_call(node),
            "new_expression" => self.visit_new(node),
            "type_alias_declaration" => self.visit_type_alias(node),
            "type_identifier" => self.visit_type_identifier(node),
            "identifier" => self.visit_identifier(node),
            "jsx_element" => {
                if self.current.is_some() {
                    if let Some(opening) = find_child(node, &["jsx_opening_element"]) {
                        self.jsx_component_reference(opening);
                    }
                    for child in children(node) {
                        self.visit(child);
                    }
                }
            }
            "jsx_self_closing_element" if self.current.is_some() => {
                self.jsx_component_reference(node);
            }
            _ => {}
        }
        for child in children(node) {
            self.visit(child);
        }
    }

    fn push_namespace_body_shadows(
        &mut self,
        body: Node<'_>,
        shared_types: Option<Rc<HashMap<String, bool>>>,
        shared_values: Option<Rc<HashMap<String, bool>>>,
    ) {
        self.push_undo_frame();
        let mut block_bindings = HashSet::new();
        let mut block_shadows = HashMap::new();
        let mut binding_names = Vec::new();
        let mut shadow_only_names = Vec::new();
        let mut container_names = Vec::new();
        for ch in children(body) {
            self.collect_ts_decl_shadow_names(
                ch,
                true,
                &mut binding_names,
                &mut shadow_only_names,
                &mut container_names,
            );
        }
        for nm in container_names.into_iter().chain(shadow_only_names) {
            self.clear_local_var_inference(&nm);
            block_shadows.insert(nm, true);
        }
        for nm in binding_names {
            self.clear_local_var_inference(&nm);
            block_bindings.insert(nm.clone());
            block_shadows.insert(nm, true);
        }
        self.local_var_bindings.push(block_bindings);
        self.scoped_shadow_names.push(TsShadowFrame {
            own: block_shadows,
            shared: shared_values,
        });
        self.blocked_types
            .push_local_types_with_shared(body, self.source, shared_types);
    }

    fn pop_namespace_body_shadows(&mut self) {
        self.blocked_types.pop();
        self.scoped_shadow_names.pop();
        self.local_var_bindings.pop();
        self.pop_undo_frame();
    }

    fn namespace_scope_segments(&self, name_node: Node<'_>) -> Vec<String> {
        match name_node.kind() {
            "identifier" => {
                let s = self.text(name_node);
                if s.is_empty() { Vec::new() } else { vec![s] }
            }
            "nested_identifier" => {
                let mut out = Vec::new();
                super::symbols::collect_nested_ident_parts(self.source, name_node, &mut out);
                out
            }
            "string" => find_child(name_node, &["string_fragment"])
                .map(|frag| super::symbols::sanitize_module_segment(&self.text(frag)))
                .filter(|clean| !clean.is_empty())
                .map_or_else(Vec::new, |clean| vec![clean]),
            _ => Vec::new(),
        }
    }

    fn current_enclosing_ns_path(&self) -> String {
        let mut ns_scope = String::new();
        for s in self.scope_stack.iter().skip(1) {
            if !s.is_empty() {
                if !ns_scope.is_empty() {
                    ns_scope.push('.');
                }
                ns_scope.push_str(s);
            }
        }
        ns_scope
    }

    fn visit_namespace_scope(&mut self, node: Node<'_>) {
        let segs = node
            .child_by_field_name("name")
            .map_or_else(Vec::new, |n| self.namespace_scope_segments(n));
        if segs.is_empty() {
            if let Some(body) = find_child(node, &["statement_block"]) {
                self.push_namespace_body_shadows(body, None, None);
                for child in children(body) {
                    self.visit(child);
                }
                self.pop_namespace_body_shadows();
            }
            return;
        }
        let cid = self.current_container_id();
        let body_opt = find_child(node, &["statement_block"]);
        let bid = body_opt.map_or(0, |b| b.id());
        let saved_len = self.scope_stack.len();
        let saved_ns_len = self.active_ns_prefix.len();
        let saved_enclosing_ns_len = self.enclosing_ns_scopes.len();
        let last_seg = segs.len().saturating_sub(1);
        let mut extra_type_frames = 0usize;
        let mut extra_shadow_frames = 0usize;
        for (i, seg) in segs.iter().enumerate() {
            self.scope_stack.push(seg.clone());
            self.active_ns_prefix.push(seg.clone());
            if i < last_seg {
                let prefix_path = self.active_ns_prefix.join(".");
                if let Some(shared_types) = self
                    .reopened_ns
                    .exported_types
                    .get(&(cid, prefix_path.clone()))
                {
                    self.blocked_types
                        .push_shared_local_types(shared_types.clone());
                    extra_type_frames += 1;
                }
                if let Some(shared_values) =
                    self.reopened_ns.exported_values.get(&(cid, prefix_path))
                {
                    self.scoped_shadow_names.push(TsShadowFrame {
                        own: HashMap::new(),
                        shared: Some(shared_values.clone()),
                    });
                    extra_shadow_frames += 1;
                }
            }
            let ns_scope = self.current_enclosing_ns_path();
            let seg_bid = if i + 1 == segs.len() { bid } else { 0 };
            self.enclosing_ns_scopes.push((ns_scope, cid, seg_bid));
        }
        self.refresh_state();
        if let Some(body) = body_opt {
            let ns_path = self.active_ns_prefix.join(".");
            let shared_types = self
                .reopened_ns
                .exported_types
                .get(&(cid, ns_path.clone()))
                .cloned();
            let shared_values = self
                .reopened_ns
                .exported_values
                .get(&(cid, ns_path))
                .cloned();
            self.push_namespace_body_shadows(body, shared_types, shared_values);
            for child in children(body) {
                self.visit(child);
            }
            self.pop_namespace_body_shadows();
        } else {
            self.push_undo_frame();
            self.pop_undo_frame();
        }
        for _ in 0..extra_shadow_frames {
            self.scoped_shadow_names.pop();
        }
        for _ in 0..extra_type_frames {
            self.blocked_types.pop();
        }
        self.enclosing_ns_scopes.truncate(saved_enclosing_ns_len);
        self.active_ns_prefix.truncate(saved_ns_len);
        self.scope_stack.truncate(saved_len);
        self.refresh_state();
    }

    /// A class or interface: walk the children with its name pushed.
    fn visit_scope(&mut self, node: Node<'_>) {
        let own_class_expr_name = (node.kind() == "class")
            .then(|| find_child(node, &["type_identifier", "identifier"]).map(|id| self.text(id)))
            .flatten()
            .filter(|s| !s.is_empty());
        let name = if let Some(name_node) = find_child(node, &["type_identifier"]) {
            self.text(name_node)
        } else if self.enhanced_graph
            && let Some(sym_idx) = self.by_range.get(&range(node)).copied()
        {
            self.symbols[sym_idx].name.clone()
        } else {
            return;
        };
        let is_class = matches!(
            node.kind(),
            "class_declaration" | "abstract_class_declaration" | "class"
        );
        let class_sym = if self.enhanced_graph && is_class {
            self.by_range.get(&range(node)).copied()
        } else {
            None
        };
        if is_class {
            let owner_key = if node.kind() == "class" {
                (
                    node.id(),
                    String::new(),
                    own_class_expr_name.clone().unwrap_or_default(),
                )
            } else {
                (
                    self.current_container_id(),
                    self.active_ns_prefix.join("."),
                    name.clone(),
                )
            };
            self.class_scope_stack.push(owner_key);
            let rel_seg = if node.kind() == "class"
                && let Some(sym_idx) = class_sym
            {
                self.symbols[sym_idx].name.clone()
            } else {
                name.clone()
            };
            let mut cls_rel = String::new();
            for seg in self.scope_stack.iter().skip(1) {
                if !seg.is_empty() {
                    if !cls_rel.is_empty() {
                        cls_rel.push('.');
                    }
                    cls_rel.push_str(seg);
                }
            }
            if !rel_seg.is_empty() {
                if !cls_rel.is_empty() {
                    cls_rel.push('.');
                }
                cls_rel.push_str(&rel_seg);
            }
            self.class_rel_path_stack
                .push(TsClassRelCtx::Named(cls_rel));
        }
        self.push_type_params(node);
        if self.enhanced_graph
            && let Some(ref nm) = own_class_expr_name
        {
            self.blocked_types.push_single_local_type(nm);
            self.push_undo_frame();
            self.clear_local_var_inference(nm);
            self.scoped_shadow_names.push(TsShadowFrame {
                own: HashMap::from([(nm.clone(), true)]),
                shared: None,
            });
        }
        self.scope_stack.push(name);
        self.refresh_state();
        for child in children(node) {
            if child.kind() == "class_body" && class_sym.is_some() {
                let old = self.current;
                self.set_current(class_sym);
                self.visit(child);
                self.set_current(old);
            } else {
                self.visit(child);
            }
        }
        self.scope_stack.pop();
        if self.enhanced_graph && own_class_expr_name.is_some() {
            self.scoped_shadow_names.pop();
            self.pop_undo_frame();
            self.blocked_types.pop();
        }
        self.pop_type_params();
        if is_class {
            self.class_rel_path_stack.pop();
            self.class_scope_stack.pop();
        }
        self.refresh_state();
    }

    fn visit_param_default_exprs(&mut self, params: Node<'_>) {
        for param in children(params) {
            if matches!(
                param.kind(),
                "required_parameter" | "optional_parameter" | "assignment_pattern"
            ) {
                let val = param.child_by_field_name("value").or_else(|| {
                    let mut after_eq = false;
                    for c in children(param) {
                        if c.kind() == "=" {
                            after_eq = true;
                        } else if after_eq && c.is_named() {
                            return Some(c);
                        }
                    }
                    None
                });
                if let Some(v) = val {
                    self.visit(v);
                }
            }
        }
    }

    fn walk_callable_body(&mut self, fn_node: Node<'_>, ref_owner: Option<usize>) {
        self.push_undo_frame();
        self.push_type_params(fn_node);
        self.local_var_bindings.push(HashSet::new());
        self.scoped_shadow_names.push(TsShadowFrame::default());
        let push_this_static = self.enhanced_graph && fn_node.kind() != "arrow_function";
        if push_this_static {
            let is_static_meth = fn_node.kind() == "method_definition"
                && (super::symbols::has_modifier(fn_node, "static")
                    || super::ast::has_child(fn_node, "static"));
            self.this_is_static_stack.push(is_static_meth);
        }
        let push_no_class_this = self.enhanced_graph
            && matches!(
                self.class_rel_path_stack.last(),
                Some(TsClassRelCtx::Expr(_))
            )
            && fn_node.kind() != "arrow_function"
            && !(fn_node.kind() == "method_definition"
                && fn_node.parent().is_some_and(|p| p.kind() == "class_body"));
        if push_no_class_this {
            self.class_rel_path_stack.push(TsClassRelCtx::NoClassThis);
        }
        self.seed_param_bindings(fn_node);
        let params = find_child(fn_node, &["formal_parameters"]);
        if let Some(owner) = ref_owner {
            if let Some(p) = params {
                self.parameter_references(p, owner);
            }
            self.return_type_references(fn_node, owner);
        }
        if let Some(p) = params {
            self.seed_ts_params(p);
        }
        self.fn_depth += 1;
        self.refresh_state();
        if let Some(p) = params {
            self.visit_param_default_exprs(p);
        }
        self.seed_ts_hoisted_fn_locals(fn_node);
        if let Some(body) = find_child(fn_node, &["statement_block"]) {
            if self.enhanced_graph {
                self.visit(body);
            } else {
                for child in children(body) {
                    self.visit(child);
                }
            }
        } else {
            let single_param_id = fn_node.child_by_field_name("parameter").map(|p| p.id());
            for child in children(fn_node) {
                if !matches!(
                    child.kind(),
                    "formal_parameters" | "=>" | "async" | "type_annotation" | "type_parameters"
                ) && Some(child.id()) != single_param_id
                {
                    self.visit(child);
                }
            }
        }
        if push_no_class_this {
            self.class_rel_path_stack.pop();
        }
        if push_this_static {
            self.this_is_static_stack.pop();
        }
        self.fn_depth -= 1;
        self.scoped_shadow_names.pop();
        self.local_var_bindings.pop();
        self.pop_type_params();
        self.pop_undo_frame();
    }

    /// A function declaration or a method: parameter and return-type
    /// references, then the body with the symbol current.
    fn visit_function(&mut self, node: Node<'_>, name_kinds: &[&str]) {
        let name_node = find_child(node, name_kinds);
        if self.enhanced_graph && node.kind() == "method_definition" {
            for child in children(node) {
                if matches!(child.kind(), "decorator" | "computed_property_name") {
                    self.visit(child);
                }
            }
        }
        if !self.enhanced_graph {
            let Some(name_node) = name_node else {
                return;
            };
            let name = self.text(name_node);
            let symbol = self.find_symbol(&self.qualified(&name), &name);
            self.push_type_params(node);
            if let Some(symbol) = symbol {
                if let Some(params) = find_child(node, &["formal_parameters"]) {
                    self.parameter_references(params, symbol);
                }
                self.return_type_references(node, symbol);
            }
            let old = self.current;
            self.set_current(symbol);
            if let Some(body) = find_child(node, &["statement_block"]) {
                for child in children(body) {
                    self.visit(child);
                }
            }
            self.pop_type_params();
            self.set_current(old);
            return;
        }

        let symbol = self.by_range.get(&range(node)).copied();
        let name = name_node
            .map(|n| self.text(n))
            .or_else(|| symbol.map(|idx| self.symbols[idx].name.clone()));
        let old = self.current;
        if let Some(sym_idx) = symbol {
            let saved_scope = if node.kind() == "method_definition"
                && let Some(cp) = self.symbols[sym_idx].parent_symbol.clone()
                && let Some(ref n) = name
            {
                let mut next_scope = vec![cp, n.clone()];
                std::mem::swap(&mut self.scope_stack, &mut next_scope);
                Some(next_scope)
            } else {
                if let Some(ref n) = name {
                    self.scope_stack.push(n.clone());
                }
                None
            };
            self.current = symbol;
            self.walk_callable_body(node, symbol);
            if let Some(prev) = saved_scope {
                self.scope_stack = prev;
            } else if name.is_some() {
                self.scope_stack.pop();
            }
            self.set_current(old);
        } else {
            self.walk_callable_body(node, self.current);
            self.refresh_state();
        }
    }

    fn visit_ts_unclaimed_callable(&mut self, node: Node<'_>) {
        let symbol = self.by_range.get(&range(node)).copied();
        let old = self.current;
        if let Some(sym_idx) = symbol {
            let name = self.symbols[sym_idx].name.clone();
            self.scope_stack.push(name);
            self.current = Some(sym_idx);
            self.walk_callable_body(node, Some(sym_idx));
            self.scope_stack.pop();
            self.set_current(old);
        } else {
            self.walk_callable_body(node, self.current);
            self.refresh_state();
        }
    }

    fn visit_ts_pair_enhanced(&mut self, node: Node<'_>) -> bool {
        let Some(sym_idx) = self.by_range.get(&range(node)).copied() else {
            return false;
        };
        let Some(val) = node.child_by_field_name("value") else {
            return false;
        };
        let Some(callable) = self.unwrap_ts_callable(val) else {
            return false;
        };
        if let Some(key) = node.child_by_field_name("key")
            && key.kind() == "computed_property_name"
        {
            self.visit(key);
        }
        self.claimed_callables.insert(callable.id(), true);
        let old = self.current;
        let sym_name = self.symbols[sym_idx].name.clone();
        let saved_scope = if let Some(cp) = self.symbols[sym_idx].parent_symbol.clone() {
            let mut next_scope = vec![cp, sym_name];
            std::mem::swap(&mut self.scope_stack, &mut next_scope);
            Some(next_scope)
        } else {
            self.scope_stack.push(sym_name);
            None
        };
        self.current = Some(sym_idx);
        self.walk_callable_body(callable, Some(sym_idx));
        if let Some(prev) = saved_scope {
            self.scope_stack = prev;
        } else {
            self.scope_stack.pop();
        }
        self.set_current(old);
        if val.id() != callable.id() {
            self.visit(val);
        }
        true
    }

    fn visit_ts_assignment_enhanced(&mut self, node: Node<'_>) -> bool {
        let Some(sym_idx) = self.by_range.get(&range(node)).copied() else {
            return false;
        };
        let (Some(lhs), Some(rhs)) = (
            node.child_by_field_name("left"),
            node.child_by_field_name("right"),
        ) else {
            return false;
        };
        let Some(callable) = self.unwrap_ts_callable(rhs) else {
            return false;
        };
        self.visit(lhs);
        self.claimed_callables.insert(callable.id(), true);
        let old = self.current;
        let sym_name = self.symbols[sym_idx].name.clone();
        let custom_parent = self.symbols[sym_idx].parent_symbol.clone();
        let saved_scope = if let Some(cp) = custom_parent {
            let mut next_scope = vec![cp, sym_name];
            std::mem::swap(&mut self.scope_stack, &mut next_scope);
            Some(next_scope)
        } else {
            self.scope_stack.push(sym_name);
            None
        };
        self.current = Some(sym_idx);
        self.walk_callable_body(callable, Some(sym_idx));
        if let Some(prev) = saved_scope {
            self.scope_stack = prev;
        } else {
            self.scope_stack.pop();
        }
        self.set_current(old);
        if rhs.id() != callable.id() {
            self.visit(rhs);
        }
        true
    }

    fn visit_ts_default_export_enhanced(&mut self, node: Node<'_>) -> bool {
        let mut val_node = None;
        for c in children(node) {
            if c.is_named() && c.kind() != "comment" {
                val_node = Some(c);
                break;
            }
        }
        let Some(val) = val_node else {
            return false;
        };
        let Some(sym_idx) = self.by_range.get(&range(val)).copied() else {
            return false;
        };
        if self.symbols[sym_idx].symbol_type != SymbolType::Function
            || self.symbols[sym_idx].name != "default"
        {
            return false;
        }
        let callable = if matches!(
            val.kind(),
            "function_declaration" | "generator_function_declaration"
        ) {
            val
        } else {
            let Some(c) = self.unwrap_ts_callable(val) else {
                return false;
            };
            c
        };
        self.claimed_callables.insert(callable.id(), true);
        let old = self.current;
        self.scope_stack.push("default".to_owned());
        self.current = Some(sym_idx);
        self.walk_callable_body(callable, Some(sym_idx));
        self.scope_stack.pop();
        self.set_current(old);
        if val.id() != callable.id() {
            self.visit(val);
        }
        true
    }

    fn collect_object_pattern_prop_bindings(
        &self,
        node: Node<'_>,
        out: &mut Vec<(String, String)>,
    ) {
        if node.kind() != "object_pattern" {
            return;
        }
        for ch in children(node) {
            match ch.kind() {
                "shorthand_property_identifier" | "shorthand_property_identifier_pattern" => {
                    let s = self.text(ch);
                    if !s.is_empty() {
                        out.push((s.clone(), s));
                    }
                }
                "object_assignment_pattern" | "assignment_pattern" => {
                    if let Some(left) = ch
                        .child_by_field_name("left")
                        .or_else(|| children(ch).into_iter().next())
                        && matches!(
                            left.kind(),
                            "shorthand_property_identifier"
                                | "shorthand_property_identifier_pattern"
                                | "identifier"
                        )
                    {
                        let s = self.text(left);
                        if !s.is_empty() {
                            out.push((s.clone(), s));
                        }
                    }
                }
                "pair_pattern" => {
                    let kids = children(ch);
                    let key_node = kids
                        .iter()
                        .find(|c| {
                            matches!(c.kind(), "property_identifier" | "identifier" | "string")
                        })
                        .copied();
                    let val_node = kids.iter().rfind(|c| Some(**c) != key_node && c.is_named());
                    let Some(knode) = key_node else { continue };
                    let prop_name = match knode.kind() {
                        "property_identifier" | "identifier" => self.text(knode),
                        "string" => crate::visit_support::single_unquoted_string_fragment(knode)
                            .map(|f| self.text(f))
                            .unwrap_or_default(),
                        _ => String::new(),
                    };
                    if prop_name.is_empty() {
                        continue;
                    }
                    if let Some(val) = val_node {
                        let bound = match val.kind() {
                            "identifier"
                            | "shorthand_property_identifier"
                            | "shorthand_property_identifier_pattern" => self.text(*val),
                            "assignment_pattern" | "object_assignment_pattern" => val
                                .child_by_field_name("left")
                                .or_else(|| children(*val).into_iter().next())
                                .filter(|l| {
                                    matches!(
                                        l.kind(),
                                        "identifier"
                                            | "shorthand_property_identifier"
                                            | "shorthand_property_identifier_pattern"
                                    )
                                })
                                .map(|l| self.text(l))
                                .unwrap_or_default(),
                            _ => String::new(),
                        };
                        if !bound.is_empty() {
                            out.push((prop_name, bound));
                        }
                    }
                }
                _ => {}
            }
        }
    }

    fn collect_type_prop_map(&self, node: Node<'_>, out: &mut HashMap<String, String>) {
        let Some(ty_node) = super::ts_unwrap_non_nullish_type(node, self.source) else {
            return;
        };
        match ty_node.kind() {
            "object_type" => {
                for ch in children(ty_node) {
                    if ch.kind() == "property_signature"
                        && let Some(id) = find_child(ch, &["property_identifier", "identifier"])
                        && let Some(ann) = find_child(ch, &["type_annotation"])
                        && let Some(prop_ty) =
                            super::ts_single_named_type(ann, self.source, &self.blocked_types)
                    {
                        let prop_name = self.text(id);
                        if !prop_name.is_empty() {
                            out.insert(prop_name, prop_ty);
                        }
                    }
                }
            }
            "intersection_type" => {
                for ch in children(ty_node) {
                    if ch.is_named() {
                        self.collect_type_prop_map(ch, out);
                    }
                }
            }
            "type_identifier" | "nested_type_identifier" | "generic_type" => {
                if let Some(owner) =
                    super::ts_single_named_type(ty_node, self.source, &self.blocked_types)
                    && let Some(props) = self.type_props_by_owner.get(&owner)
                {
                    for (k, v) in props {
                        out.insert(k.clone(), v.clone());
                    }
                }
            }
            _ => {}
        }
    }

    fn infer_new_expr_elem_or_map_type(&self, ne: Node<'_>) -> (Option<String>, Option<String>) {
        if let Some(generic_ty) = find_child(ne, &["generic_type"]) {
            return (
                super::ts_iterable_element_type(generic_ty, self.source, &self.blocked_types),
                super::ts_map_value_type(generic_ty, self.source, &self.blocked_types),
            );
        }
        let Some(base_id) = find_child(ne, &["identifier", "type_identifier"]) else {
            return (None, None);
        };
        let Some(args) = find_child(ne, &["type_arguments"]) else {
            return (None, None);
        };
        let type_args: Vec<Node<'_>> = children(args)
            .into_iter()
            .filter(|c| c.is_named() && !matches!(c.kind(), "<" | ">" | ","))
            .collect();
        match self.text(base_id).as_str() {
            "Array" | "ReadonlyArray" | "Set" | "ReadonlySet" => (
                type_args.first().and_then(|t| {
                    super::ts_single_named_type(*t, self.source, &self.blocked_types)
                }),
                None,
            ),
            "Map" | "ReadonlyMap" => (
                None,
                type_args.get(1).and_then(|t| {
                    super::ts_single_named_type(*t, self.source, &self.blocked_types)
                }),
            ),
            _ => (None, None),
        }
    }

    fn infer_expr_iterable_or_map_types(&self, expr: Node<'_>) -> (Option<String>, Option<String>) {
        let mut val = Self::unwrap_ts_value(expr);
        if val.kind() == "await_expression"
            && let Some(inner) = children(val)
                .into_iter()
                .find(|c| c.is_named() && c.kind() != "await")
        {
            val = Self::unwrap_ts_value(inner);
        }
        if let Some(ty_node) = Self::unwrap_ts_type_assertion(val) {
            return (
                super::ts_iterable_element_type(ty_node, self.source, &self.blocked_types),
                super::ts_map_value_type(ty_node, self.source, &self.blocked_types),
            );
        }
        match val.kind() {
            "new_expression" => self.infer_new_expr_elem_or_map_type(val),
            "identifier" => {
                let nm = self.text(val);
                if self.is_var_shadowed_by_shared(&nm) {
                    (None, None)
                } else {
                    (
                        self.local_iterable_elem_types.get(&nm).cloned(),
                        self.local_map_value_types.get(&nm).cloned(),
                    )
                }
            }
            "call_expression" => {
                let callee = val
                    .child_by_field_name("function")
                    .or_else(|| children(val).into_iter().next());
                if let Some(mem) = callee.filter(|c| c.kind() == "member_expression")
                    && let (Some(obj), Some(prop)) = (
                        mem.child_by_field_name("object"),
                        find_child(mem, &["property_identifier"]),
                    )
                    && obj.kind() == "identifier"
                    && matches!(self.text(prop).as_str(), "values" | "slice" | "filter")
                {
                    let obj_name = self.text(obj);
                    if self.is_var_shadowed_by_shared(&obj_name) {
                        return (None, None);
                    }
                    let elem = self
                        .local_map_value_types
                        .get(&obj_name)
                        .or_else(|| self.local_iterable_elem_types.get(&obj_name))
                        .cloned();
                    return (elem, None);
                }
                (None, None)
            }
            _ => (None, None),
        }
    }

    fn infer_expr_imported_iter(&self, expr: Node<'_>) -> Option<(String, bool)> {
        let mut val = Self::unwrap_ts_value(expr);
        if val.kind() == "await_expression"
            && let Some(inner) = children(val)
                .into_iter()
                .find(|c| c.is_named() && c.kind() != "await")
        {
            val = Self::unwrap_ts_value(inner);
        }
        if Self::unwrap_ts_type_assertion(val).is_some() {
            return None;
        }
        match val.kind() {
            "identifier" => {
                let nm = self.text(val);
                if self.imported_names.contains_key(&nm)
                    && !self.is_shadowed_by_local(&nm)
                    && !self.is_local_binding(&nm)
                {
                    return Some((nm, false));
                }
                if self.is_var_shadowed_by_shared(&nm) {
                    return None;
                }
                self.local_imported_iter_sources.get(&nm).cloned()
            }
            "call_expression" => {
                let callee = val
                    .child_by_field_name("function")
                    .or_else(|| children(val).into_iter().next())?;
                let mem = (callee.kind() == "member_expression").then_some(callee)?;
                let obj = Self::unwrap_ts_value(mem.child_by_field_name("object")?);
                let prop = find_child(mem, &["property_identifier"])?;
                if obj.kind() != "identifier" {
                    return None;
                }
                let obj_name = self.text(obj);
                if !self.imported_names.contains_key(&obj_name)
                    || self.is_shadowed_by_local(&obj_name)
                    || self.is_local_binding(&obj_name)
                {
                    return None;
                }
                match self.text(prop).as_str() {
                    "values" => Some((obj_name, true)),
                    "slice" | "filter" => Some((obj_name, false)),
                    _ => None,
                }
            }
            _ => None,
        }
    }

    fn infer_for_of_element_type(&self, right: Node<'_>) -> Option<String> {
        let (elem, _) = self.infer_expr_iterable_or_map_types(right);
        elem
    }

    fn seed_ts_params(&mut self, params: Node<'_>) {
        for child in children(params) {
            if !matches!(child.kind(), "required_parameter" | "optional_parameter") {
                continue;
            }
            let Some(ann) = find_child(child, &["type_annotation"]) else {
                continue;
            };
            if let Some(id) = find_child(child, &["identifier"]) {
                let name = self.text(id);
                if let Some(ty_node) = children(ann).into_iter().find(|c| c.kind() != ":")
                    && let Some(clean) =
                        super::ts_single_named_type(ty_node, self.source, &self.blocked_types)
                {
                    self.insert_local_var_type(name.clone(), clean);
                }
                if let Some(elem_ty) =
                    super::ts_iterable_element_type(ann, self.source, &self.blocked_types)
                {
                    self.insert_iterable_elem_type(name.clone(), elem_ty);
                }
                if let Some(val_ty) =
                    super::ts_map_value_type(ann, self.source, &self.blocked_types)
                {
                    self.insert_map_value_type(name, val_ty);
                }
            } else if let Some(pat) = child
                .child_by_field_name("pattern")
                .or_else(|| find_child(child, &["object_pattern"]))
                .filter(|p| p.kind() == "object_pattern")
            {
                let mut pairs = Vec::new();
                self.collect_object_pattern_prop_bindings(pat, &mut pairs);
                if !pairs.is_empty() {
                    let mut prop_map = HashMap::new();
                    self.collect_type_prop_map(ann, &mut prop_map);
                    let owner_ty =
                        super::ts_single_named_type(ann, self.source, &self.blocked_types);
                    for (prop_name, bound_ident) in pairs {
                        if let Some(prop_ty) = prop_map.get(&prop_name) {
                            self.insert_local_var_type(bound_ident, prop_ty.clone());
                        } else if let Some(ref owner) = owner_ty {
                            self.insert_local_type_prop(bound_ident, (owner.clone(), prop_name));
                        }
                    }
                }
            }
        }
    }

    fn unwrap_ts_callable<'n>(&self, mut init: Node<'n>) -> Option<Node<'n>> {
        let mut steps = 0usize;
        while steps < 8
            && matches!(
                init.kind(),
                "parenthesized_expression"
                    | "as_expression"
                    | "satisfies_expression"
                    | "type_assertion"
                    | "non_null_expression"
                    | "instantiation_expression"
            )
        {
            let mut next = None;
            for c in children(init) {
                if c.is_named() && !matches!(c.kind(), "type_arguments" | "type_annotation") {
                    next = Some(c);
                    break;
                }
            }
            let Some(n) = next else { break };
            init = n;
            steps += 1;
        }
        if matches!(
            init.kind(),
            "arrow_function" | "function_expression" | "generator_function"
        ) {
            return Some(init);
        }
        if init.kind() != "call_expression" {
            return None;
        }
        let callee = children(init).into_iter().next()?;
        let base = super::ast::callee_leaf_name(self.source, callee)?;
        if !matches!(base, "memo" | "forwardRef" | "useCallback") {
            return None;
        }
        let args = find_child(init, &["arguments"])?;
        for c in children(args) {
            if matches!(
                c.kind(),
                "arrow_function" | "function_expression" | "generator_function"
            ) {
                return Some(c);
            }
        }
        None
    }

    fn unwrap_ts_value(mut node: Node<'_>) -> Node<'_> {
        while matches!(
            node.kind(),
            "parenthesized_expression" | "non_null_expression" | "satisfies_expression"
        ) {
            let next = node.child_by_field_name("expression").or_else(|| {
                children(node)
                    .into_iter()
                    .find(|c| !matches!(c.kind(), "(" | ")" | "!" | "satisfies"))
            });
            let Some(n) = next else {
                break;
            };
            node = n;
        }
        node
    }

    fn unwrap_ts_type_assertion(node: Node<'_>) -> Option<Node<'_>> {
        if matches!(node.kind(), "as_expression" | "type_assertion") {
            node.child_by_field_name("type")
                .or_else(|| children(node).into_iter().rfind(Node::is_named))
        } else {
            None
        }
    }

    fn resolve_new_expr_class_type(&self, new_node: Node<'_>) -> Option<String> {
        if self.blocked_types.is_poisoned() {
            return None;
        }
        let target = new_node
            .child_by_field_name("constructor")
            .or_else(|| find_child(new_node, &["identifier", "type_identifier", "generic_type"]))?;
        let base_node = match target.kind() {
            "identifier" | "type_identifier" => target,
            "generic_type" => find_child(target, &["type_identifier", "identifier"])?,
            _ => return None,
        };
        let base = self.text(base_node);
        if base.is_empty()
            || super::is_ts_excluded_receiver_type(&base)
            || self.blocked_types.has_type_param(&base)
            || self.is_shadowed_by_local(&base)
            || self.is_local_binding(&base)
        {
            return None;
        }
        Some(base)
    }

    fn resolve_callee_member_owner_type(&self, callee: Node<'_>) -> Option<(String, String)> {
        if callee.kind() != "member_expression" {
            return None;
        }
        let raw_obj = callee.child_by_field_name("object")?;
        let obj = Self::unwrap_ts_value(raw_obj);
        let prop = find_child(callee, &["property_identifier"])?;
        let meth_name = self.text(prop);
        if meth_name.is_empty() {
            return None;
        }
        if obj.kind() == "this" {
            let cls = self
                .class_scope_stack
                .last()
                .map(|k| k.2.clone())
                .filter(|c| !c.is_empty())?;
            return Some((cls, meth_name));
        }
        if obj.kind() == "member_expression"
            && let Some(inner_obj) = obj.child_by_field_name("object")
            && Self::unwrap_ts_value(inner_obj).kind() == "this"
            && let Some(field_prop) = find_child(obj, &["property_identifier"])
        {
            let owner_key = self.class_scope_stack.last()?.clone();
            let ft = self
                .class_field_types
                .get(&(owner_key, self.text(field_prop)))?
                .clone();
            return Some((ft, meth_name));
        }
        if obj.kind() == "identifier" {
            let obj_name = self.text(obj);
            if self.is_var_shadowed_by_shared(&obj_name) {
                return None;
            }
            let owner_ty = self.local_var_types.get(&obj_name)?.clone();
            return Some((owner_ty, meth_name));
        }
        None
    }

    #[allow(clippy::too_many_lines)]
    fn visit_ts_var_decl_enhanced(&mut self, node: Node<'_>) {
        for declarator in children(node) {
            if declarator.kind() != "variable_declarator" {
                continue;
            }
            if let Some(identifier) = declarator
                .child_by_field_name("name")
                .filter(|n| n.kind() == "identifier")
                && let Some(val) = declarator.child_by_field_name("value")
                && let Some(arrow) = self.unwrap_ts_callable(val)
            {
                let var_name = self.text(identifier);
                self.claimed_callables.insert(arrow.id(), true);
                let symbol = self.by_range.get(&range(declarator)).copied();
                let old = self.current;
                self.scope_stack.push(var_name);
                if symbol.is_some() {
                    self.current = symbol;
                }
                if let Some(sym) = symbol {
                    self.return_type_references(declarator, sym);
                }
                self.walk_callable_body(arrow, symbol);
                self.scope_stack.pop();
                self.set_current(old);
                if val.id() != arrow.id() {
                    self.visit(val);
                }
                continue;
            }
            if self.enhanced_graph
                && let Some(lhs) = declarator.child_by_field_name("name")
            {
                let mut names = Vec::new();
                self.collect_ts_pattern_idents(lhs, &mut names);
                for nm in names {
                    self.clear_local_var_inference(&nm);
                    if let Some(frame) = self.scoped_shadow_names.last_mut() {
                        frame.own.insert(nm, true);
                    }
                }
            }
            if !self.local_var_bindings.is_empty()
                && !self.by_range.contains_key(&range(declarator))
                && let Some(lhs) = declarator.child_by_field_name("name")
            {
                let mut names = Vec::new();
                self.collect_ts_pattern_idents(lhs, &mut names);
                if let Some(scope) = self.local_var_bindings.last_mut() {
                    for nm in names {
                        scope.insert(nm);
                    }
                }
            }
            if let Some(lhs) = declarator.child_by_field_name("name") {
                if lhs.kind() == "identifier" {
                    let var_name = self.text(lhs);
                    let type_ann = find_child(declarator, &["type_annotation"]);
                    if let Some(ann) = type_ann {
                        if let Some(elem_ty) =
                            super::ts_iterable_element_type(ann, self.source, &self.blocked_types)
                        {
                            self.insert_iterable_elem_type(var_name.clone(), elem_ty);
                        }
                        if let Some(val_ty) =
                            super::ts_map_value_type(ann, self.source, &self.blocked_types)
                        {
                            self.insert_map_value_type(var_name.clone(), val_ty);
                        }
                        if let Some(explicit) =
                            super::ts_single_named_type(ann, self.source, &self.blocked_types)
                        {
                            self.insert_local_var_type(var_name, explicit);
                        }
                    } else if let Some(raw_val) = declarator.child_by_field_name("value") {
                        let (elem_opt, map_val_opt) =
                            self.infer_expr_iterable_or_map_types(raw_val);
                        if let Some(elem_ty) = elem_opt {
                            self.insert_iterable_elem_type(var_name.clone(), elem_ty);
                        }
                        if let Some(val_ty) = map_val_opt {
                            self.insert_map_value_type(var_name.clone(), val_ty);
                        }
                        let mut val = Self::unwrap_ts_value(raw_val);
                        if let Some(ty_node) = Self::unwrap_ts_type_assertion(val) {
                            if let Some(ty) = super::ts_single_named_type(
                                ty_node,
                                self.source,
                                &self.blocked_types,
                            ) {
                                self.insert_local_var_type(var_name, ty);
                            }
                        } else {
                            let is_awaited = val.kind() == "await_expression";
                            if is_awaited
                                && let Some(inner) = children(val)
                                    .into_iter()
                                    .find(|c| c.is_named() && c.kind() != "await")
                            {
                                val = Self::unwrap_ts_value(inner);
                            }
                            if let Some(ty_node) = Self::unwrap_ts_type_assertion(val) {
                                if let Some(ty) = super::ts_single_named_type(
                                    ty_node,
                                    self.source,
                                    &self.blocked_types,
                                ) {
                                    self.insert_local_var_type(var_name, ty);
                                }
                            } else if val.kind() == "new_expression" {
                                if let Some(ty) = self.resolve_new_expr_class_type(val) {
                                    self.insert_local_var_type(var_name, ty);
                                }
                            } else if val.kind() == "call_expression"
                                && let Some(callee) = val
                                    .child_by_field_name("function")
                                    .or_else(|| children(val).into_iter().next())
                            {
                                if let Some((owner_ty, meth_name)) =
                                    self.resolve_callee_member_owner_type(callee)
                                {
                                    self.insert_member_call_source(
                                        var_name,
                                        (owner_ty, meth_name, is_awaited, None),
                                    );
                                } else if let Some(chain) = self.dotted_member_chain(callee) {
                                    self.insert_local_call_source(var_name, (chain, is_awaited));
                                }
                            }
                        }
                    }
                } else if lhs.kind() == "object_pattern" && self.enhanced_graph {
                    let mut pairs = Vec::new();
                    self.collect_object_pattern_prop_bindings(lhs, &mut pairs);
                    if !pairs.is_empty() {
                        if let Some(ann) = find_child(declarator, &["type_annotation"]) {
                            let mut prop_map = HashMap::new();
                            self.collect_type_prop_map(ann, &mut prop_map);
                            let owner_ty =
                                super::ts_single_named_type(ann, self.source, &self.blocked_types);
                            for (prop_name, bound_ident) in pairs {
                                if let Some(prop_ty) = prop_map.get(&prop_name) {
                                    self.insert_local_var_type(bound_ident, prop_ty.clone());
                                } else if let Some(ref owner) = owner_ty {
                                    self.insert_local_type_prop(
                                        bound_ident,
                                        (owner.clone(), prop_name),
                                    );
                                }
                            }
                        } else if let Some(raw_val) = declarator.child_by_field_name("value") {
                            let mut val = Self::unwrap_ts_value(raw_val);
                            if let Some(ty_node) = Self::unwrap_ts_type_assertion(val) {
                                let mut prop_map = HashMap::new();
                                self.collect_type_prop_map(ty_node, &mut prop_map);
                                let owner_ty = super::ts_single_named_type(
                                    ty_node,
                                    self.source,
                                    &self.blocked_types,
                                );
                                for (prop_name, bound_ident) in pairs {
                                    if let Some(prop_ty) = prop_map.get(&prop_name) {
                                        self.insert_local_var_type(bound_ident, prop_ty.clone());
                                    } else if let Some(ref owner) = owner_ty {
                                        self.insert_local_type_prop(
                                            bound_ident,
                                            (owner.clone(), prop_name),
                                        );
                                    }
                                }
                            } else {
                                let is_awaited = val.kind() == "await_expression";
                                if is_awaited
                                    && let Some(inner) = children(val)
                                        .into_iter()
                                        .find(|c| c.is_named() && c.kind() != "await")
                                {
                                    val = Self::unwrap_ts_value(inner);
                                }
                                if let Some(ty_node) = Self::unwrap_ts_type_assertion(val) {
                                    let mut prop_map = HashMap::new();
                                    self.collect_type_prop_map(ty_node, &mut prop_map);
                                    let owner_ty = super::ts_single_named_type(
                                        ty_node,
                                        self.source,
                                        &self.blocked_types,
                                    );
                                    for (prop_name, bound_ident) in pairs {
                                        if let Some(prop_ty) = prop_map.get(&prop_name) {
                                            self.insert_local_var_type(
                                                bound_ident,
                                                prop_ty.clone(),
                                            );
                                        } else if let Some(ref owner) = owner_ty {
                                            self.insert_local_type_prop(
                                                bound_ident,
                                                (owner.clone(), prop_name),
                                            );
                                        }
                                    }
                                } else if val.kind() == "identifier" {
                                    let rhs_name = self.text(val);
                                    if !self.is_var_shadowed_by_shared(&rhs_name)
                                        && let Some(owner_ty) =
                                            self.local_var_types.get(&rhs_name).cloned()
                                    {
                                        if let Some(props) = self.type_props_by_owner.get(&owner_ty)
                                        {
                                            let resolved_props: Vec<(String, String)> = pairs
                                                .into_iter()
                                                .filter_map(|(prop_name, bound_ident)| {
                                                    props.get(&prop_name).map(|prop_ty| {
                                                        (bound_ident, prop_ty.clone())
                                                    })
                                                })
                                                .collect();
                                            for (bound_ident, prop_ty) in resolved_props {
                                                self.insert_local_var_type(bound_ident, prop_ty);
                                            }
                                        } else {
                                            for (prop_name, bound_ident) in pairs {
                                                self.insert_local_type_prop(
                                                    bound_ident,
                                                    (owner_ty.clone(), prop_name),
                                                );
                                            }
                                        }
                                    }
                                } else if val.kind() == "call_expression"
                                    && let Some(callee) = val
                                        .child_by_field_name("function")
                                        .or_else(|| children(val).into_iter().next())
                                {
                                    if let Some((owner_ty, meth_name)) =
                                        self.resolve_callee_member_owner_type(callee)
                                    {
                                        for (prop_name, bound_ident) in pairs {
                                            self.insert_member_call_source(
                                                bound_ident,
                                                (
                                                    owner_ty.clone(),
                                                    meth_name.clone(),
                                                    is_awaited,
                                                    Some(prop_name),
                                                ),
                                            );
                                        }
                                    } else if let Some(chain) = self.dotted_member_chain(callee) {
                                        for (prop_name, bound_ident) in pairs {
                                            self.insert_destructured_call_source(
                                                bound_ident,
                                                (chain.clone(), is_awaited, prop_name),
                                            );
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
            for child in children(declarator) {
                self.visit(child);
            }
        }
    }

    /// `const f = (...) => ...` anywhere (not only at the top level).
    fn visit_lexical_declaration(&mut self, node: Node<'_>) {
        let Some(declarator) = find_child(node, &["variable_declarator"]) else {
            return;
        };
        let Some(arrow) = find_child(declarator, &["arrow_function"]) else {
            return;
        };
        let Some(identifier) = find_child(declarator, &["identifier"]) else {
            return;
        };
        let name = self.text(identifier);
        let symbol = self.find_symbol(&self.qualified(&name), &name);
        if let Some(symbol) = symbol {
            if let Some(params) = find_child(arrow, &["formal_parameters"]) {
                self.parameter_references(params, symbol);
            }
            self.return_type_references(declarator, symbol);
        }
        let old = self.current;
        self.set_current(symbol);
        if let Some(body) = find_child(arrow, &["statement_block"]) {
            for child in children(body) {
                self.visit(child);
            }
        } else {
            for child in children(arrow) {
                if !matches!(child.kind(), "formal_parameters" | "=>" | "async") {
                    self.visit(child);
                }
            }
        }
        self.set_current(old);
    }

    fn dotted_member_chain(&self, mut node: Node<'_>) -> Option<String> {
        while matches!(
            node.kind(),
            "parenthesized_expression" | "non_null_expression"
        ) {
            node = children(node)
                .into_iter()
                .find(|c| c.is_named() && !matches!(c.kind(), "!" | "(" | ")"))?;
        }
        match node.kind() {
            "identifier" | "this" | "super" => Some(self.text(node)),
            "member_expression" => {
                let obj = node.child_by_field_name("object")?;
                let prop = find_child(node, &["property_identifier"])?;
                Some(format!(
                    "{}.{}",
                    self.dotted_member_chain(obj)?,
                    self.text(prop)
                ))
            }
            _ => None,
        }
    }

    #[allow(clippy::too_many_lines)]
    fn visit_call(&mut self, node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let Some(mut function) = children(node).into_iter().next() else {
            return;
        };
        if self.enhanced_graph {
            while matches!(
                function.kind(),
                "instantiation_expression" | "non_null_expression" | "parenthesized_expression"
            ) {
                if let Some(inner) = children(function)
                    .into_iter()
                    .find(|c| !matches!(c.kind(), "(" | ")" | "!"))
                {
                    function = inner;
                } else {
                    break;
                }
            }
        }
        let mut resolved_recv_type: Option<String> = None;
        let mut extra_anns: Vec<(&'static str, String)> = Vec::new();
        let mut called = match function.kind() {
            "identifier" => Some(self.text(function)),
            "member_expression" => {
                if self.enhanced_graph
                    && let Some(prop) = find_child(function, &["property_identifier"])
                {
                    let meth = self.text(prop);
                    let mut out = meth.clone();
                    if let Some(obj) = function.child_by_field_name("object") {
                        let unwrapped_obj = {
                            let mut cur = obj;
                            while matches!(
                                cur.kind(),
                                "parenthesized_expression" | "non_null_expression"
                            ) {
                                if let Some(inner) = children(cur)
                                    .into_iter()
                                    .find(|c| c.is_named() && !matches!(c.kind(), "!" | "(" | ")"))
                                {
                                    cur = inner;
                                } else {
                                    break;
                                }
                            }
                            cur
                        };
                        if matches!(
                            unwrapped_obj.kind(),
                            "as_expression" | "type_assertion" | "satisfies_expression"
                        ) {
                            let ty_node = unwrapped_obj.child_by_field_name("type").or_else(|| {
                                children(unwrapped_obj).into_iter().rfind(Node::is_named)
                            });
                            if let Some(ty) = ty_node.and_then(|t| {
                                super::ts_single_named_type(t, self.source, &self.blocked_types)
                            }) {
                                resolved_recv_type = Some(ty.clone());
                                out = format!("{ty}.{meth}");
                            }
                        } else if unwrapped_obj.kind() == "new_expression" {
                            if let Some(ty) = self.resolve_new_expr_class_type(unwrapped_obj) {
                                resolved_recv_type = Some(ty.clone());
                                out = format!("{ty}.{meth}");
                            }
                        } else if unwrapped_obj.kind() == "call_expression" {
                            let rng = range(unwrapped_obj);
                            extra_anns.push((
                                "_inner_call_key",
                                format!(
                                    "{}:{}:{}:{}",
                                    rng.start.line, rng.start.column, rng.end.line, rng.end.column
                                ),
                            ));
                        } else if unwrapped_obj.kind() == "await_expression"
                            && let Some(inner_call) =
                                find_child(unwrapped_obj, &["call_expression"])
                        {
                            let rng = range(inner_call);
                            extra_anns.push((
                                "_inner_await_call_key",
                                format!(
                                    "{}:{}:{}:{}",
                                    rng.start.line, rng.start.column, rng.end.line, rng.end.column
                                ),
                            ));
                        } else if let Some(chain) = self.dotted_member_chain(unwrapped_obj) {
                            let this_field = (unwrapped_obj.kind() == "member_expression"
                                && unwrapped_obj
                                    .child_by_field_name("object")
                                    .is_some_and(|o| o.kind() == "this"))
                            .then(|| {
                                find_child(unwrapped_obj, &["property_identifier"])
                                    .map(|p| self.text(p))
                            })
                            .flatten();
                            if unwrapped_obj.kind() == "this" {
                                match self.class_rel_path_stack.last() {
                                    Some(TsClassRelCtx::Named(cls_rel)) => {
                                        if cls_rel.is_empty() {
                                            extra_anns.push(("_shadowed_root", "true".to_owned()));
                                        } else {
                                            out = format!("{cls_rel}.{meth}");
                                            if self
                                                .this_is_static_stack
                                                .last()
                                                .copied()
                                                .unwrap_or(false)
                                            {
                                                extra_anns
                                                    .push(("_this_in_static", "true".to_owned()));
                                            }
                                        }
                                    }
                                    Some(TsClassRelCtx::Expr(own_methods)) => {
                                        let is_static = self
                                            .this_is_static_stack
                                            .last()
                                            .copied()
                                            .unwrap_or(false);
                                        if let Some(full_name) =
                                            own_methods.get(&(meth.clone(), is_static))
                                        {
                                            out.clone_from(full_name);
                                            extra_anns
                                                .push(("_this_exact_full", "true".to_owned()));
                                        } else {
                                            extra_anns.push(("_shadowed_root", "true".to_owned()));
                                        }
                                    }
                                    Some(TsClassRelCtx::NoClassThis) => {
                                        extra_anns.push(("_shadowed_root", "true".to_owned()));
                                    }
                                    None => {}
                                }
                            } else if let Some(field_name) = this_field
                                && let Some(owner_key) = self.class_scope_stack.last()
                                && let Some(ft) =
                                    self.class_field_types.get(&(owner_key.clone(), field_name))
                            {
                                resolved_recv_type = Some(ft.clone());
                                out = format!("{ft}.{meth}");
                            } else if unwrapped_obj.kind() == "identifier" {
                                if self.is_var_shadowed_by_shared(&chain) {
                                    out = format!("{chain}.{meth}");
                                } else if let Some(var_ty) = self.local_var_types.get(&chain) {
                                    resolved_recv_type = Some(var_ty.clone());
                                    out = format!("{var_ty}.{meth}");
                                } else {
                                    if let Some((call_src, is_awaited)) =
                                        self.local_var_call_sources.get(&chain)
                                    {
                                        extra_anns
                                            .push(("_receiver_call_source", call_src.clone()));
                                        if *is_awaited {
                                            extra_anns.push((
                                                "_receiver_call_awaited",
                                                "true".to_owned(),
                                            ));
                                        }
                                    } else if let Some((call_src, is_awaited, prop_name)) =
                                        self.local_var_destructured_calls.get(&chain)
                                    {
                                        extra_anns
                                            .push(("_receiver_call_source", call_src.clone()));
                                        extra_anns.push(("_receiver_call_prop", prop_name.clone()));
                                        if *is_awaited {
                                            extra_anns.push((
                                                "_receiver_call_awaited",
                                                "true".to_owned(),
                                            ));
                                        }
                                    } else if let Some((
                                        owner_ty,
                                        meth_name,
                                        is_awaited,
                                        prop_opt,
                                    )) = self.local_var_member_calls.get(&chain)
                                    {
                                        extra_anns.push((
                                            "_receiver_member_type_owner",
                                            owner_ty.clone(),
                                        ));
                                        extra_anns
                                            .push(("_receiver_member_name", meth_name.clone()));
                                        if let Some(prop_name) = prop_opt {
                                            extra_anns
                                                .push(("_receiver_call_prop", prop_name.clone()));
                                        }
                                        if *is_awaited {
                                            extra_anns.push((
                                                "_receiver_call_awaited",
                                                "true".to_owned(),
                                            ));
                                        }
                                    } else if let Some((owner_ty, prop_name)) =
                                        self.local_var_type_props.get(&chain)
                                    {
                                        extra_anns
                                            .push(("_receiver_type_prop_owner", owner_ty.clone()));
                                        extra_anns.push(("_receiver_call_prop", prop_name.clone()));
                                    } else if let Some((imp_name, is_map_val)) =
                                        self.local_imported_iter_sources.get(&chain)
                                    {
                                        extra_anns.push((
                                            if *is_map_val {
                                                "_receiver_imported_map_val"
                                            } else {
                                                "_receiver_imported_iter"
                                            },
                                            imp_name.clone(),
                                        ));
                                    }
                                    out = format!("{chain}.{meth}");
                                }
                            } else {
                                out = format!("{chain}.{meth}");
                            }
                        }
                    }
                    if resolved_recv_type.is_none()
                        && let Some(root_id) = crate::visit_support::member_root_ident(function)
                        && self.is_shadowed_by_local(&self.text(root_id))
                    {
                        extra_anns.push(("_shadowed_root", "true".to_owned()));
                    }
                    Some(out)
                } else {
                    find_child(function, &["property_identifier"]).map(|p| self.text(p))
                }
            }
            _ => None,
        };
        if self.enhanced_graph
            && let Some(ref c) = called
            && let Some((_, tail)) = c.rsplit_once('.')
            && is_non_callable_keyword(tail)
        {
            called = None;
        }
        let allow_call = if self.enhanced_graph {
            called
                .as_ref()
                .filter(|c| !c.is_empty() && !is_non_callable_keyword(c))
                .cloned()
        } else {
            called
                .as_ref()
                .filter(|c| !c.is_empty() && !is_keyword(c))
                .cloned()
        };
        if let Some(called) = allow_call {
            let mut annotations = Map::new();
            if self.enhanced_graph {
                if let Some(rt) = resolved_recv_type {
                    annotations.insert("receiver_type".to_owned(), Value::String(rt));
                } else if function.kind() == "member_expression"
                    && let Some(mut obj) = function.child_by_field_name("object")
                {
                    while matches!(
                        obj.kind(),
                        "parenthesized_expression" | "non_null_expression"
                    ) {
                        if let Some(inner) = children(obj)
                            .into_iter()
                            .find(|c| c.is_named() && !matches!(c.kind(), "!" | "(" | ")"))
                        {
                            obj = inner;
                        } else {
                            break;
                        }
                    }
                    if obj.kind() == "identifier" {
                        let obj_name = self.text(obj);
                        if !self.is_var_shadowed_by_shared(&obj_name)
                            && let Some(obj_ty) = self.local_var_types.get(&obj_name).cloned()
                        {
                            annotations.insert("receiver_type".to_owned(), Value::String(obj_ty));
                        }
                    }
                }
                for (k, v) in extra_anns {
                    annotations.insert(k.to_owned(), Value::String(v));
                }
            }
            if self.call_receivers {
                for (key, value) in self.receiver(function) {
                    annotations.insert(key.to_owned(), Value::String(value));
                }
            }
            self.push(current, called, RelationshipType::Calls, node, annotations);
        }
    }

    /// A call's receiver, as annotations: `receiver` is `none` (`f()`),
    /// `this`, `super`, `name` (`x.f()`, with `receiver_name`), `attribute`
    /// (`this.repo.f()`, with `receiver_path`), `call`, `subscript` or
    /// `other`.
    fn receiver(&self, function: Node<'_>) -> Vec<(&'static str, String)> {
        if function.kind() != "member_expression" {
            return vec![("receiver", "none".to_owned())];
        }
        let Some(mut object) = function.child_by_field_name("object") else {
            return vec![("receiver", "other".to_owned())];
        };
        if self.enhanced_graph {
            while matches!(
                object.kind(),
                "parenthesized_expression" | "non_null_expression"
            ) {
                if let Some(inner) = children(object)
                    .into_iter()
                    .find(|c| c.is_named() && !matches!(c.kind(), "!" | "(" | ")"))
                {
                    object = inner;
                } else {
                    break;
                }
            }
        }
        match object.kind() {
            "this" => vec![("receiver", "this".to_owned())],
            "super" => vec![("receiver", "super".to_owned())],
            "identifier" => vec![
                ("receiver", "name".to_owned()),
                ("receiver_name", self.text(object)),
            ],
            "member_expression" => vec![
                ("receiver", "attribute".to_owned()),
                ("receiver_path", self.text(object)),
            ],
            "call_expression" | "new_expression" => vec![("receiver", "call".to_owned())],
            "await_expression"
                if self.enhanced_graph && find_child(object, &["call_expression"]).is_some() =>
            {
                vec![("receiver", "call".to_owned())]
            }
            "as_expression" | "type_assertion" | "satisfies_expression" if self.enhanced_graph => {
                vec![("receiver", "cast".to_owned())]
            }
            "subscript_expression" => vec![("receiver", "subscript".to_owned())],
            _ => vec![("receiver", "other".to_owned())],
        }
    }

    fn visit_new(&mut self, node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let mut found: Option<(String, Node<'_>)> = None;
        let mut shadowed_member_new = false;
        for child in children(node) {
            match child.kind() {
                "identifier" => {
                    found = Some((self.text(child), child));
                    break;
                }
                "member_expression" => {
                    if self.enhanced_graph
                        && let Some(root_id) = crate::visit_support::member_root_ident(child)
                        && self.is_shadowed_by_local(&self.text(root_id))
                    {
                        shadowed_member_new = true;
                    }
                    found = find_child(child, &["property_identifier"]).map(|p| (self.text(p), p));
                    break;
                }
                "generic_type" => {
                    found = find_child(child, &["type_identifier"]).map(|b| (self.text(b), b));
                    if let Some(args) = find_child(child, &["type_arguments"]) {
                        for arg in children(args) {
                            if !matches!(arg.kind(), "<" | ">" | ",") {
                                self.type_references(arg, current, "constructor_generic_arg");
                            }
                        }
                    }
                    break;
                }
                _ => {}
            }
        }
        if let Some((name, at)) = found.filter(|(n, _)| !n.is_empty() && !is_keyword(n)) {
            let mut annotations = Map::new();
            annotations.insert("creation_type".to_owned(), json!("new"));
            if shadowed_member_new {
                annotations.insert("_shadowed_root".to_owned(), Value::Bool(true));
            }
            self.push(current, name, RelationshipType::Creates, at, annotations);
        }
    }

    /// References from a type alias to its constituent types, and `alias_of`
    /// for `type X = Y` / `type X = G<...>` (G not a builtin generic).
    fn visit_type_alias(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["type_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let Some(symbol) = self.find_symbol(&self.qualified(&name), &name) else {
            return;
        };
        let mut past_equals = false;
        let mut value = None;
        for child in children(node) {
            if child.kind() == "=" {
                past_equals = true;
                continue;
            }
            if past_equals && !matches!(child.kind(), ";" | "type_parameters") {
                value = Some(child);
                break;
            }
        }
        let Some(value) = value else {
            return;
        };
        self.push_type_params(node);
        self.type_references(value, symbol, "type_alias");
        self.pop_type_params();
        let target = match value.kind() {
            "type_identifier" => {
                let target = self.text(value);
                (!target.is_empty() && !is_keyword(&target)).then(|| (target.clone(), target))
            }
            "generic_type" => find_child(value, &["type_identifier"])
                .map(|base| self.text(base))
                .filter(|b| {
                    !b.is_empty() && !is_keyword(b) && !BUILTIN_GENERICS.contains(&b.as_str())
                })
                .map(|b| (b, self.text(value))),
            _ => None,
        };
        if let Some((target, aliased)) = target {
            let mut annotations = Map::new();
            annotations.insert("alias_name".to_owned(), json!(name));
            annotations.insert("aliased_type".to_owned(), json!(aliased));
            self.push(symbol, target, RelationshipType::AliasOf, node, annotations);
        }
    }

    fn visit_type_identifier(&mut self, node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let name = self.text(node);
        if is_keyword(&name) {
            return;
        }
        let mut annotations = Map::new();
        annotations.insert("reference_type".to_owned(), json!("type_usage"));
        self.push(
            current,
            name,
            RelationshipType::References,
            node,
            annotations,
        );
    }

    fn visit_identifier(&mut self, node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let name = self.text(node);
        if is_keyword(&name) || name == self.symbols[current].name {
            return;
        }
        if self.find_symbol(&name, &name).is_some() || starts_upper(&name) {
            self.push(
                current,
                name,
                RelationshipType::References,
                node,
                Map::new(),
            );
        }
    }

    fn jsx_component_reference(&mut self, jsx_node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let Some(identifier) = find_child(jsx_node, &["identifier"]) else {
            return;
        };
        let name = self.text(identifier);
        if name.is_empty() || starts_lower(&name) {
            return;
        }
        let mut annotations = Map::new();
        annotations.insert("reference_type".to_owned(), json!("jsx_component"));
        self.push(
            current,
            name,
            RelationshipType::References,
            jsx_node,
            annotations,
        );
    }

    fn parameter_references(&mut self, params: Node<'_>, symbol: usize) {
        for child in children(params) {
            if matches!(child.kind(), "required_parameter" | "optional_parameter")
                && let Some(annotation) = find_child(child, &["type_annotation"])
            {
                self.annotation_references(annotation, symbol, "parameter_type");
            }
        }
    }

    fn return_type_references(&mut self, node: Node<'_>, symbol: usize) {
        if let Some(annotation) = find_child(node, &["type_annotation"]) {
            self.annotation_references(annotation, symbol, "return_type");
        }
    }

    /// `_extract_type_references`: the type after the annotation's `:`.
    fn annotation_references(&mut self, annotation: Node<'_>, symbol: usize, reference_type: &str) {
        if let Some(value) = children(annotation).into_iter().find(|c| c.kind() != ":") {
            self.type_references(value, symbol, reference_type);
        }
    }

    /// `_extract_type_references_recursive`.
    fn type_references(&mut self, node: Node<'_>, symbol: usize, reference_type: &str) {
        match node.kind() {
            "type_identifier" => {
                let name = self.text(node);
                if !name.is_empty() && !is_keyword(&name) {
                    let mut annotations = Map::new();
                    annotations.insert("reference_type".to_owned(), json!(reference_type));
                    self.push(
                        symbol,
                        name,
                        RelationshipType::References,
                        node,
                        annotations,
                    );
                }
            }
            "generic_type" => {
                if let Some(base) = find_child(node, &["type_identifier"]) {
                    let name = self.text(base);
                    if !BUILTIN_GENERICS.contains(&name.as_str()) {
                        let mut annotations = Map::new();
                        annotations.insert(
                            "reference_type".to_owned(),
                            json!(format!("{reference_type}_generic")),
                        );
                        self.push(
                            symbol,
                            name,
                            RelationshipType::References,
                            base,
                            annotations,
                        );
                    }
                }
                if let Some(args) = find_child(node, &["type_arguments"]) {
                    let nested = format!("{reference_type}_generic_arg");
                    for child in children(args) {
                        if !matches!(child.kind(), "<" | ">" | ",") {
                            self.type_references(child, symbol, &nested);
                        }
                    }
                }
            }
            "union_type" | "intersection_type" => {
                for child in children(node) {
                    if !matches!(child.kind(), "|" | "&") {
                        self.type_references(child, symbol, reference_type);
                    }
                }
            }
            "array_type" => {
                if let Some(element) = children(node).into_iter().next() {
                    self.type_references(element, symbol, &format!("{reference_type}_array"));
                }
            }
            "parenthesized_type" => {
                for child in children(node) {
                    if !matches!(child.kind(), "(" | ")") {
                        self.type_references(child, symbol, reference_type);
                    }
                }
            }
            _ => {}
        }
    }
}

/// `_extract_defines_relationships`: class/interface → its methods,
/// constructors, fields and properties (matched by `parent_symbol` equal to
/// the container's full name), over the raw symbol list.
pub(super) fn defines_relationships(symbols: &[Symbol], file_path: &str) -> Vec<Relationship> {
    let mut by_parent: HashMap<&str, Vec<&Symbol>> = HashMap::new();
    for symbol in symbols {
        if let Some(parent) = symbol.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
            by_parent.entry(parent).or_default().push(symbol);
        }
    }
    let mut relationships = Vec::new();
    for container in symbols {
        if !matches!(
            container.symbol_type,
            SymbolType::Class | SymbolType::Interface
        ) {
            continue;
        }
        let container_name = container
            .full_name
            .clone()
            .filter(|f| !f.is_empty())
            .unwrap_or_else(|| container.name.clone());
        let Some(members) = by_parent.get(container_name.as_str()) else {
            continue;
        };
        for member in members {
            let member_type = match member.symbol_type {
                SymbolType::Method => "method",
                SymbolType::Constructor => "constructor",
                SymbolType::Field => "field",
                SymbolType::Property => "property",
                _ => continue,
            };
            let mut annotations = Map::new();
            annotations.insert("member_type".to_owned(), json!(member_type));
            annotations.insert("is_static".to_owned(), Value::Bool(member.is_static));
            if let Some(visibility) = member.visibility.as_ref().filter(|v| !v.is_empty()) {
                annotations.insert("visibility".to_owned(), json!(visibility));
            }
            if member.is_abstract {
                annotations.insert("is_abstract".to_owned(), Value::Bool(true));
            }
            if truthy(member.metadata.get("is_readonly")) {
                annotations.insert("is_readonly".to_owned(), Value::Bool(true));
            }
            if truthy(member.metadata.get("is_optional")) {
                annotations.insert("is_optional".to_owned(), Value::Bool(true));
            }
            let mut rel = Relationship::new(
                container_name.clone(),
                member.full_name.clone().unwrap_or_default(),
                RelationshipType::Defines,
                file_path,
            );
            rel.source_range = Some(member.range);
            rel.annotations = annotations;
            relationships.push(rel);
        }
    }
    relationships
}

/// Python truthiness of a metadata value (only booleans are stored here).
fn truthy(value: Option<&Value>) -> bool {
    value.is_some_and(|v| v.as_bool().unwrap_or(!v.is_null()))
}

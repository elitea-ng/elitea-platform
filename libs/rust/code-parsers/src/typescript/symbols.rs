//! Pass 1a: the Python `SymbolExtractor` — symbols, plus the relationships
//! the symbol walk itself emits (inheritance, implementation, imports and
//! field composition/aggregation).
//!
//! The walk is the Python visitor's, rule for rule. Its quirks are kept on
//! purpose, because the graph is built from what they produce:
//!
//! * the walk does not enter a class, interface, enum, function, method or
//!   type alias except through its own handler, so nothing inside a
//!   function body or a method body is a symbol — but an arrow function is
//!   walked normally, so declarations inside one ARE symbols, with the
//!   enclosing class (or module) as parent;
//! * a handler that is not one of those still walks its children after it
//!   runs, so an object type nested in an interface property, a variable
//!   annotation or a parameter yields `property` symbols of the enclosing
//!   scope;
//! * decorators are collected as the walk meets them and attached to the
//!   NEXT class, interface, function, method or field — a field's own
//!   decorators are its children, met after the field is made, so they go
//!   to whatever follows it;
//! * only the first declarator of `const a = 1, b = 2` is a symbol; enum
//!   members with an initialiser are not symbols.

use super::ast::{
    annotation_text, callee_leaf_name, children, contains_jsx, find_child,
    first_type_in_annotation, has_child, is_tsx, range, stem, text,
};
use super::source::{Source, py_strip};
use crate::limits;
use crate::model::{Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use crate::visit_support::{
    is_clean_ident_segment, is_clean_member_key, next_scope_ordinal,
    single_unquoted_string_fragment,
};
use serde_json::{Map, Value, json};
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

struct TsRawAssignTarget {
    name: String,
    parent: Option<String>,
    sym_type: SymbolType,
    is_syn: bool,
    recv_range: Option<Range>,
}

impl TsRawAssignTarget {
    fn sym(name: String, sym_type: SymbolType, is_syn: bool) -> Self {
        Self {
            name,
            parent: None,
            sym_type,
            is_syn,
            recv_range: None,
        }
    }

    fn method(name: String, parent: Option<String>, recv_range: Option<Range>) -> Self {
        Self {
            name,
            parent,
            sym_type: SymbolType::Method,
            is_syn: false,
            recv_range,
        }
    }
}

struct TsAssignTarget {
    name: String,
    parent: Option<String>,
    sym_type: SymbolType,
    is_syn: bool,
    recv_loc: Option<String>,
}

/// Handled kinds the Python visitor does not recurse into afterwards.
/// (`arrow_function` and the namespace kinds are listed in Python too, but
/// have no handler, so they are walked normally.)
const NO_RECURSE: &[&str] = &[
    "class_declaration",
    "abstract_class_declaration",
    "interface_declaration",
    "function_declaration",
    "method_definition",
    "enum_declaration",
    "type_alias_declaration",
];

/// Field types that are not a composition/aggregation target.
const PRIMITIVES: &[&str] = &[
    "string", "number", "boolean", "any", "void", "never", "unknown",
];

/// A function parameter as `_extract_parameter_info` returns it.
struct Param {
    name: String,
    ty: Option<String>,
    range: Option<Range>,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum SymParentKind {
    Object,
    TypeMemberContainer,
    Other,
}

impl SymParentKind {
    fn from_kind(kind: &str) -> Self {
        match kind {
            "object" => Self::Object,
            "interface_body" | "class_body" => Self::TypeMemberContainer,
            _ => Self::Other,
        }
    }
}

#[derive(Clone)]
pub(super) struct TsNsMemberFact {
    pub(super) full_name: String,
    pub(super) stripped_name: String,
    pub(super) ns_container_id: usize,
    pub(super) ns_body_id: usize,
    pub(super) is_exported: bool,
    pub(super) is_type: bool,
    pub(super) is_value: bool,
}

#[derive(Clone, PartialEq, Eq)]
pub(super) enum TsRetPropSource {
    NamedType(String),
    Call { callee: String, awaited: bool },
}

type FnTypeReturn = (Option<String>, Option<String>);
type FnTypeAliasEntry = (FnTypeReturn, usize);
type FnTypeAliasUndoFrame = Vec<(String, Option<FnTypeAliasEntry>)>;

pub(super) struct SymbolExtractor<'a> {
    source: &'a Source,
    file_path: &'a str,
    stem: String,
    tsx_mode: bool,
    enhanced_graph: bool,
    reopened_ns: &'a super::TsReopenedNsMaps,
    pub(super) symbols: Vec<Symbol>,
    pub(super) relationships: Vec<Relationship>,
    pub(super) field_receiver_types: HashMap<(super::FieldOwnerKey, String), String>,
    pub(super) type_prop_types: HashMap<(String, String), String>,
    pub(super) exported_iterable_elems: HashMap<String, String>,
    pub(super) exported_map_values: HashMap<String, String>,
    fn_type_aliases: HashMap<String, FnTypeAliasEntry>,
    fn_type_alias_undo: Vec<FnTypeAliasUndoFrame>,
    pub(super) exports_complete: bool,
    pub(super) fn_returns: HashMap<String, Option<String>>,
    pub(super) fn_awaited_returns: HashMap<String, Option<String>>,
    pub(super) fn_obj_returns: HashMap<String, Option<HashMap<String, TsRetPropSource>>>,
    pub(super) fn_awaited_obj_returns: HashMap<String, Option<HashMap<String, TsRetPropSource>>>,
    pub(super) ns_member_facts: Vec<TsNsMemberFact>,
    pub(super) self_typed_interface_consts: HashMap<String, bool>,
    scope_stack: Vec<String>,
    blocked_types: super::TsBlockedTypeScopes,
    current_decorators: Vec<Value>,
    in_non_top_ctx: usize,
    namespace_depth: usize,
    fn_body_depth: usize,
    local_block_depth: usize,
    lexical_container_ids: Vec<usize>,
    active_ns_prefix: Vec<String>,
    saved_ns_prefixes: Vec<Vec<String>>,
    active_direct_ns: Vec<Option<(usize, usize)>>,
    class_owner_stack: Vec<super::FieldOwnerKey>,
    parent_kinds: Vec<(SymParentKind, bool)>,
    stmt_containers: Vec<usize>,
    claimed_callables: HashMap<usize, bool>,
    claimed_object_names: HashMap<usize, String>,
    object_stack: Vec<(usize, String, Option<String>)>,
    anon_cbs_with_decls: HashMap<usize, bool>,
    declared_containers: HashMap<String, bool>,
    fn_impls: HashMap<(usize, String), bool>,
    emitted_fn_sigs: HashMap<(usize, String), bool>,
    scope_ordinals: HashMap<(String, String), usize>,
}

impl<'a> SymbolExtractor<'a> {
    pub(super) fn new(
        source: &'a Source,
        file_path: &'a str,
        enhanced_graph: bool,
        reopened_ns: &'a super::TsReopenedNsMaps,
    ) -> Self {
        Self {
            source,
            file_path,
            stem: stem(file_path),
            tsx_mode: is_tsx(file_path),
            enhanced_graph,
            reopened_ns,
            symbols: Vec::new(),
            relationships: Vec::new(),
            field_receiver_types: HashMap::new(),
            type_prop_types: HashMap::new(),
            exported_iterable_elems: HashMap::new(),
            exported_map_values: HashMap::new(),
            fn_type_aliases: HashMap::new(),
            fn_type_alias_undo: Vec::new(),
            exports_complete: true,
            fn_returns: HashMap::new(),
            fn_awaited_returns: HashMap::new(),
            fn_obj_returns: HashMap::new(),
            fn_awaited_obj_returns: HashMap::new(),
            ns_member_facts: Vec::new(),
            self_typed_interface_consts: HashMap::new(),
            scope_stack: Vec::new(),
            blocked_types: super::TsBlockedTypeScopes::default(),
            current_decorators: Vec::new(),
            in_non_top_ctx: 0,
            namespace_depth: 0,
            fn_body_depth: 0,
            local_block_depth: 0,
            lexical_container_ids: Vec::new(),
            active_ns_prefix: Vec::new(),
            saved_ns_prefixes: Vec::new(),
            active_direct_ns: Vec::new(),
            class_owner_stack: Vec::new(),
            parent_kinds: Vec::new(),
            stmt_containers: Vec::new(),
            claimed_callables: HashMap::new(),
            claimed_object_names: HashMap::new(),
            object_stack: Vec::new(),
            anon_cbs_with_decls: HashMap::new(),
            declared_containers: HashMap::new(),
            fn_impls: HashMap::new(),
            emitted_fn_sigs: HashMap::new(),
            scope_ordinals: HashMap::new(),
        }
    }

    fn current_container_id(&self) -> usize {
        self.lexical_container_ids.last().copied().unwrap_or(0)
    }

    fn relative_scope_name(&self, name: &str) -> String {
        let mut rel_prefix = String::new();
        for seg in self.scope_stack.iter().skip(1) {
            if !seg.is_empty() {
                if !rel_prefix.is_empty() {
                    rel_prefix.push('.');
                }
                rel_prefix.push_str(seg);
            }
        }
        if rel_prefix.is_empty() {
            name.to_owned()
        } else {
            format!("{rel_prefix}.{name}")
        }
    }

    fn record_direct_ns_member(
        &mut self,
        name: &str,
        full_name: &str,
        is_exported: bool,
        is_type: bool,
        is_value: bool,
    ) {
        if self.enhanced_graph
            && !name.is_empty()
            && let Some(Some((ns_container_id, ns_body_id))) = self.active_direct_ns.last().copied()
        {
            let stripped_name = self.relative_scope_name(name);
            self.ns_member_facts.push(TsNsMemberFact {
                full_name: full_name.to_owned(),
                stripped_name,
                ns_container_id,
                ns_body_id,
                is_exported,
                is_type,
                is_value,
            });
        }
    }

    fn record_ns_import_alias(&mut self, node: Node<'_>, is_exported: bool) {
        if let Some(id) = find_child(node, &["identifier", "type_identifier"]) {
            let name = self.text(id);
            let exp = is_exported || has_child(node, "export");
            self.record_direct_ns_member(&name, "", exp, true, true);
        }
    }

    fn top_level_prop_owner(&self, bare_name: &str) -> Option<String> {
        if self.fn_body_depth > 0 || self.local_block_depth > 0 || bare_name.is_empty() {
            return None;
        }
        if self.active_ns_prefix.is_empty() {
            Some(bare_name.to_owned())
        } else {
            Some(format!("{}.{bare_name}", self.active_ns_prefix.join(".")))
        }
    }

    fn parent_kind(&self) -> Option<SymParentKind> {
        self.parent_kinds.last().map(|p| p.0)
    }

    fn parent_is_export(&self) -> bool {
        self.parent_kinds.last().is_some_and(|p| p.1)
    }

    fn grandparent_is_export(&self) -> bool {
        self.parent_kinds.len() >= 2 && self.parent_kinds[self.parent_kinds.len() - 2].1
    }

    fn is_exported_decl(&self, node: Node<'_>) -> bool {
        self.parent_is_export() || has_child(node, "export")
    }

    fn push_fn_type_alias_scope_from_blocked(&mut self) {
        let mut undo = Vec::new();
        for nm in self.blocked_types.current_local_type_names() {
            if let Some(prev) = self.fn_type_aliases.remove(&nm) {
                undo.push((nm, Some(prev)));
            }
        }
        self.fn_type_alias_undo.push(undo);
    }

    fn pop_fn_type_alias_scope(&mut self) {
        if let Some(entries) = self.fn_type_alias_undo.pop() {
            for (k, prev) in entries.into_iter().rev() {
                if let Some(v) = prev {
                    self.fn_type_aliases.insert(k, v);
                } else {
                    self.fn_type_aliases.remove(&k);
                }
            }
        }
    }

    fn visit_children_with_ctx(&mut self, parent: Node<'_>) {
        self.parent_kinds.push((
            SymParentKind::from_kind(parent.kind()),
            has_child(parent, "export"),
        ));
        let pushed_container = !matches!(parent.kind(), "export_statement" | "ambient_declaration");
        if pushed_container {
            self.stmt_containers.push(parent.id());
        }
        let pushed_local_types = self.enhanced_graph
            && ((parent.kind() == "statement_block"
                && !super::is_error_recovered_module_block(parent)
                && !parent.parent().is_some_and(|p| {
                    matches!(
                        p.kind(),
                        "internal_module" | "module" | "ambient_declaration"
                    )
                }))
                || parent.kind() == "switch_body");
        if pushed_local_types {
            self.lexical_container_ids.push(parent.id());
            self.saved_ns_prefixes
                .push(std::mem::take(&mut self.active_ns_prefix));
            self.local_block_depth += 1;
            self.active_direct_ns.push(None);
            self.blocked_types.push_local_types(parent, self.source);
            self.push_fn_type_alias_scope_from_blocked();
        }
        for child in children(parent) {
            self.visit(child);
        }
        if pushed_local_types {
            self.pop_fn_type_alias_scope();
            self.blocked_types.pop();
            self.active_direct_ns.pop();
            self.local_block_depth -= 1;
            if let Some(prev_ns) = self.saved_ns_prefixes.pop() {
                self.active_ns_prefix = prev_ns;
            }
            self.lexical_container_ids.pop();
        }
        if pushed_container {
            self.stmt_containers.pop();
        }
        self.parent_kinds.pop();
    }

    fn record_return_type(&mut self, full_name: &str, type_ann_parent: Node<'_>) {
        if !self.enhanced_graph {
            return;
        }
        let ann = find_child(type_ann_parent, &["type_annotation"]);
        let sync_ret =
            ann.and_then(|a| super::ts_single_named_type(a, self.source, &self.blocked_types));
        let await_ret = ann
            .and_then(|a| super::ts_awaited_single_named_type(a, self.source, &self.blocked_types));
        self.record_return_pair(full_name, sync_ret, await_ret);

        let mut sync_obj = ann.and_then(|a| self.ts_object_type_props(a));
        let mut await_obj = ann.and_then(|a| self.ts_awaited_object_type_props(a));
        if ann.is_none()
            && let Some(inferred) = self.infer_unannotated_fn_return_object_props(type_ann_parent)
        {
            if has_modifier(type_ann_parent, "async") {
                await_obj = Some(inferred);
            } else {
                sync_obj = Some(inferred);
            }
        }
        self.fn_obj_returns
            .entry(full_name.to_owned())
            .and_modify(|e| {
                if e.as_ref() != sync_obj.as_ref() {
                    *e = None;
                }
            })
            .or_insert(sync_obj);
        self.fn_awaited_obj_returns
            .entry(full_name.to_owned())
            .and_modify(|e| {
                if e.as_ref() != await_obj.as_ref() {
                    *e = None;
                }
            })
            .or_insert(await_obj);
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

    fn record_return_pair(
        &mut self,
        full_name: &str,
        sync_ret: Option<String>,
        await_ret: Option<String>,
    ) {
        self.fn_returns
            .entry(full_name.to_owned())
            .and_modify(|e| {
                if e.as_ref() != sync_ret.as_ref() {
                    *e = None;
                }
            })
            .or_insert(sync_ret);
        self.fn_awaited_returns
            .entry(full_name.to_owned())
            .and_modify(|e| {
                if e.as_ref() != await_ret.as_ref() {
                    *e = None;
                }
            })
            .or_insert(await_ret);
    }

    fn ts_object_type_props(&self, node: Node<'_>) -> Option<HashMap<String, TsRetPropSource>> {
        let mut props = HashMap::new();
        self.collect_object_type_props_inner(node, &mut props);
        (!props.is_empty()).then_some(props)
    }

    fn collect_object_type_props_inner(
        &self,
        node: Node<'_>,
        out: &mut HashMap<String, TsRetPropSource>,
    ) {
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
                            out.insert(prop_name, TsRetPropSource::NamedType(prop_ty));
                        }
                    }
                }
            }
            "intersection_type" => {
                for ch in children(ty_node) {
                    if ch.is_named() {
                        self.collect_object_type_props_inner(ch, out);
                    }
                }
            }
            _ => {}
        }
    }

    fn ts_awaited_object_type_props(
        &self,
        node: Node<'_>,
    ) -> Option<HashMap<String, TsRetPropSource>> {
        let ty_node = super::ts_unwrap_non_nullish_type(node, self.source)?;
        if ty_node.kind() != "generic_type" {
            return None;
        }
        let base = find_child(ty_node, &["type_identifier"])?;
        if self.text(base) != "Promise" {
            return None;
        }
        let args = find_child(ty_node, &["type_arguments"])?;
        let first = children(args)
            .into_iter()
            .find(|c| c.is_named() && !matches!(c.kind(), "<" | ">" | ","))?;
        self.ts_object_type_props(first)
    }

    fn unwrap_ts_expr_for_return(mut node: Node<'_>) -> Node<'_> {
        let mut steps = 0usize;
        while steps < 8
            && matches!(
                node.kind(),
                "parenthesized_expression"
                    | "non_null_expression"
                    | "as_expression"
                    | "satisfies_expression"
                    | "type_assertion"
            )
        {
            let next = node.child_by_field_name("expression").or_else(|| {
                children(node).into_iter().find(|c| {
                    c.is_named() && !matches!(c.kind(), "type_arguments" | "type_annotation")
                })
            });
            let Some(n) = next else { break };
            node = n;
            steps += 1;
        }
        node
    }

    fn infer_expr_prop_source(
        &self,
        expr: Node<'_>,
        local_props: &HashMap<String, Option<TsRetPropSource>>,
        local_values: &HashMap<String, bool>,
    ) -> Option<TsRetPropSource> {
        let mut val = expr;
        let mut steps = 0usize;
        while steps < 8
            && matches!(
                val.kind(),
                "parenthesized_expression" | "non_null_expression"
            )
        {
            let mut next = None;
            for c in children(val) {
                if c.is_named() && !matches!(c.kind(), "(" | ")" | "!") {
                    next = Some(c);
                    break;
                }
            }
            let Some(n) = next else { break };
            val = n;
            steps += 1;
        }
        if matches!(
            val.kind(),
            "as_expression" | "type_assertion" | "satisfies_expression"
        ) {
            let mut ty_node = val.child_by_field_name("type");
            if ty_node.is_none() {
                for c in children(val) {
                    if c.is_named() {
                        ty_node = Some(c);
                    }
                }
            }
            if let Some(ty_n) = ty_node {
                return super::ts_single_named_type(ty_n, self.source, &self.blocked_types)
                    .map(TsRetPropSource::NamedType);
            }
        }
        val = Self::unwrap_ts_expr_for_return(val);
        let is_awaited = val.kind() == "await_expression";
        if is_awaited
            && let Some(inner) = children(val)
                .into_iter()
                .find(|c| c.is_named() && c.kind() != "await")
        {
            val = Self::unwrap_ts_expr_for_return(inner);
        }
        match val.kind() {
            "identifier" => local_props.get(&self.text(val)).cloned().flatten(),
            "new_expression" => {
                if self.blocked_types.is_poisoned() {
                    return None;
                }
                let ctor = find_child(val, &["identifier", "type_identifier", "generic_type"])?;
                let base_id = if ctor.kind() == "generic_type" {
                    find_child(ctor, &["type_identifier", "identifier"])?
                } else {
                    ctor
                };
                let base = self.text(base_id);
                if base.is_empty()
                    || super::is_ts_excluded_receiver_type(&base)
                    || local_values.contains_key(&base)
                {
                    return None;
                }
                Some(TsRetPropSource::NamedType(base))
            }
            "call_expression" => val
                .child_by_field_name("function")
                .or_else(|| children(val).into_iter().next())
                .and_then(|callee| self.ts_receiver_chain(callee))
                .map(|callee| TsRetPropSource::Call {
                    callee,
                    awaited: is_awaited,
                }),
            _ => None,
        }
    }

    fn record_return_object_props(
        &self,
        obj: Node<'_>,
        local_props: &HashMap<String, Option<TsRetPropSource>>,
        local_values: &HashMap<String, bool>,
        merged: &mut Option<HashMap<String, TsRetPropSource>>,
    ) {
        let mut cur_map = HashMap::new();
        for ch in children(obj) {
            match ch.kind() {
                "shorthand_property_identifier" => {
                    let name = self.text(ch);
                    if let Some(Some(src)) = local_props.get(&name) {
                        cur_map.insert(name, src.clone());
                    }
                }
                "pair" => {
                    if let (Some(key), Some(val)) = (
                        ch.child_by_field_name("key"),
                        ch.child_by_field_name("value"),
                    ) && let Some(kname) = self.ts_pair_key_name(key)
                        && let Some(src) =
                            self.infer_expr_prop_source(val, local_props, local_values)
                    {
                        cur_map.insert(kname, src);
                    }
                }
                _ => {}
            }
        }
        if let Some(prev) = merged {
            prev.retain(|k, v| cur_map.get(k) == Some(v));
        } else {
            *merged = Some(cur_map);
        }
    }

    #[allow(clippy::too_many_lines)]
    fn infer_unannotated_fn_return_object_props(
        &mut self,
        fn_node: Node<'_>,
    ) -> Option<HashMap<String, TsRetPropSource>> {
        enum WalkStep<'n> {
            Enter(Node<'n>),
            ExitLocalTypes,
        }

        let mut local_values: HashMap<String, bool> = HashMap::new();
        let mut pnames = Vec::new();
        if let Some(params) = find_child(fn_node, &["formal_parameters"]) {
            for p in children(params) {
                self.collect_ts_pattern_idents(p, &mut pnames);
            }
        } else if let Some(p) = fn_node.child_by_field_name("parameter") {
            self.collect_ts_pattern_idents(p, &mut pnames);
        }
        for nm in pnames {
            local_values.insert(nm, true);
        }

        let Some(body) = find_child(fn_node, &["statement_block"]) else {
            let single_param_id = fn_node.child_by_field_name("parameter").map(|p| p.id());
            let expr = children(fn_node).into_iter().find(|c| {
                c.is_named()
                    && !matches!(
                        c.kind(),
                        "formal_parameters" | "type_annotation" | "type_parameters"
                    )
                    && Some(c.id()) != single_param_id
            })?;
            let unwrapped = Self::unwrap_ts_expr_for_return(expr);
            if unwrapped.kind() != "object" {
                return None;
            }
            let empty_locals = HashMap::new();
            let mut merged = None;
            self.record_return_object_props(unwrapped, &empty_locals, &local_values, &mut merged);
            return merged.filter(|m| !m.is_empty());
        };

        let mut local_props: HashMap<String, Option<TsRetPropSource>> = HashMap::new();
        let mut merged_ret: Option<HashMap<String, TsRetPropSource>> = None;
        let mut non_object_ret = false;
        let mut stack = vec![WalkStep::Enter(body)];
        while let Some(step) = stack.pop() {
            match step {
                WalkStep::ExitLocalTypes => {
                    self.blocked_types.pop();
                }
                WalkStep::Enter(cur) => {
                    let is_local_scope = (cur.kind() == "statement_block"
                        && !super::is_error_recovered_module_block(cur)
                        && !cur
                            .parent()
                            .is_some_and(|p| matches!(p.kind(), "internal_module" | "module")))
                        || cur.kind() == "switch_body";
                    if is_local_scope {
                        self.blocked_types.push_local_types(cur, self.source);
                        stack.push(WalkStep::ExitLocalTypes);
                    }
                    let mut to_push = Vec::new();
                    for ch in children(cur) {
                        match ch.kind() {
                            "arrow_function"
                            | "function_expression"
                            | "generator_function"
                            | "class" => {}
                            "function_declaration" | "generator_function_declaration" => {
                                if let Some(id) = find_child(ch, &["identifier"]) {
                                    local_values.insert(self.text(id), true);
                                }
                            }
                            "class_declaration"
                            | "abstract_class_declaration"
                            | "enum_declaration" => {
                                if let Some(id) = ch
                                    .child_by_field_name("name")
                                    .or_else(|| find_child(ch, &["type_identifier", "identifier"]))
                                {
                                    local_values.insert(self.text(id), true);
                                }
                            }
                            "internal_module" | "module" if ch.is_named() => {
                                if let Some(head) =
                                    self.ts_namespace_segments(ch).into_iter().next()
                                {
                                    local_values.insert(head, true);
                                }
                            }
                            "lexical_declaration" | "variable_declaration" => {
                                for decl in children(ch) {
                                    if decl.kind() != "variable_declarator" {
                                        continue;
                                    }
                                    let Some(lhs) = decl.child_by_field_name("name") else {
                                        continue;
                                    };
                                    let mut lhs_names = Vec::new();
                                    self.collect_ts_pattern_idents(lhs, &mut lhs_names);
                                    for nm in &lhs_names {
                                        local_values.insert(nm.clone(), true);
                                    }
                                    if lhs.kind() == "identifier" {
                                        let vname = self.text(lhs);
                                        let explicit = find_child(decl, &["type_annotation"])
                                            .and_then(|a| {
                                                super::ts_single_named_type(
                                                    a,
                                                    self.source,
                                                    &self.blocked_types,
                                                )
                                            })
                                            .map(TsRetPropSource::NamedType);
                                        let inferred = explicit.or_else(|| {
                                            decl.child_by_field_name("value").and_then(|v| {
                                                self.infer_expr_prop_source(
                                                    v,
                                                    &local_props,
                                                    &local_values,
                                                )
                                            })
                                        });
                                        local_props
                                            .entry(vname)
                                            .and_modify(|e| *e = None)
                                            .or_insert(inferred);
                                    } else {
                                        for nm in lhs_names {
                                            local_props.insert(nm, None);
                                        }
                                    }
                                }
                            }
                            "return_statement" => {
                                let expr = children(ch)
                                    .into_iter()
                                    .find(|c| c.is_named() && c.kind() != "return");
                                let Some(expr) = expr else {
                                    non_object_ret = true;
                                    continue;
                                };
                                let unwrapped = Self::unwrap_ts_expr_for_return(expr);
                                if unwrapped.kind() == "object" {
                                    self.record_return_object_props(
                                        unwrapped,
                                        &local_props,
                                        &local_values,
                                        &mut merged_ret,
                                    );
                                } else {
                                    non_object_ret = true;
                                }
                            }
                            _ => to_push.push(ch),
                        }
                    }
                    for ch in to_push.into_iter().rev() {
                        stack.push(WalkStep::Enter(ch));
                    }
                }
            }
        }
        if non_object_ret {
            return None;
        }
        merged_ret.filter(|m| !m.is_empty())
    }

    fn text(&self, node: Node<'_>) -> String {
        text(self.source, node).to_owned()
    }

    /// `'.'.join(scope_stack) if scope_stack else None`.
    fn parent_symbol(&self) -> Option<String> {
        (!self.scope_stack.is_empty()).then(|| self.scope_stack.join("."))
    }

    /// `f"{parent}.{name}" if parent else name` (an empty parent is falsy).
    fn qualify(parent: Option<&String>, name: &str) -> String {
        match parent {
            Some(parent) if !parent.is_empty() => format!("{parent}.{name}"),
            _ => name.to_owned(),
        }
    }

    #[allow(clippy::too_many_lines)]
    pub(super) fn visit(&mut self, node: Node<'_>) {
        if self.enhanced_graph && self.visit_enhanced_special(node) {
            return;
        }
        let kind = node.kind();
        let handled = match kind {
            "program" => {
                if self.enhanced_graph {
                    self.lexical_container_ids.push(node.id());
                    self.collect_ts_fn_impls(node);
                    self.collect_ts_anon_callback_scopes(node);
                    let mut module =
                        self.new_symbol(&self.stem, SymbolType::Module, Scope::Global, node);
                    module.full_name = Some(self.stem.clone());
                    self.symbols.push(module);
                }
                self.scope_stack.push(self.stem.clone());
                true
            }
            "class_declaration" | "abstract_class_declaration" => {
                self.visit_class(node);
                true
            }
            "interface_declaration" => {
                self.visit_interface(node);
                true
            }
            "type_alias_declaration" => {
                self.visit_type_alias(node);
                true
            }
            "enum_declaration" => {
                self.visit_enum(node);
                true
            }
            "function_declaration" => {
                self.visit_function(node);
                true
            }
            "generator_function_declaration" if self.enhanced_graph => {
                self.visit_function(node);
                true
            }
            "function_signature" if self.enhanced_graph => {
                self.visit_function_signature(node);
                true
            }
            "method_definition" => {
                self.visit_method(node);
                true
            }
            "public_field_definition" => {
                self.extract_class_field(node);
                true
            }
            "method_signature" | "abstract_method_signature" => {
                if !self.enhanced_graph
                    || matches!(self.parent_kind(), Some(SymParentKind::TypeMemberContainer))
                {
                    self.visit_method_signature(node);
                }
                true
            }
            "property_signature" => {
                if !self.enhanced_graph
                    || matches!(self.parent_kind(), Some(SymParentKind::TypeMemberContainer))
                {
                    self.visit_property_signature(node);
                }
                true
            }
            "lexical_declaration" => {
                if self.enhanced_graph {
                    self.visit_ts_var_decl_enhanced(node, false);
                } else if self.scope_stack.is_empty() || self.scope_stack[0] == self.stem {
                    self.extract_variable_declaration(node);
                }
                true
            }
            "variable_declaration" => {
                if self.enhanced_graph {
                    self.visit_ts_var_decl_enhanced(node, true);
                } else if self.scope_stack.is_empty() || self.scope_stack[0] == self.stem {
                    self.extract_variable_from_declarator(
                        node,
                        Some("const"),
                        self.grandparent_is_export(),
                    );
                }
                true
            }
            "import_statement" => {
                if self.enhanced_graph {
                    let is_exp = self.is_exported_decl(node);
                    for inner in children(node) {
                        if inner.kind() == "import_alias" {
                            self.record_ns_import_alias(inner, is_exp);
                        }
                    }
                }
                self.visit_import(node);
                true
            }
            "export_statement" if self.enhanced_graph => {
                self.visit_export(node);
                false
            }
            "export_assignment" if self.enhanced_graph => {
                self.exports_complete = false;
                false
            }
            "call_expression" | "expression_statement" if self.enhanced_graph => {
                if kind == "call_expression"
                    && let Some(callee) = node
                        .child_by_field_name("function")
                        .or_else(|| find_child(node, &["member_expression"]))
                    && callee.kind() == "member_expression"
                    && let (Some(obj), Some(prop)) = (
                        callee.child_by_field_name("object"),
                        callee.child_by_field_name("property"),
                    )
                    && obj.kind() == "identifier"
                    && self.text(obj) == "Object"
                    && matches!(prop.kind(), "property_identifier" | "identifier")
                    && matches!(
                        self.text(prop).as_str(),
                        "defineProperty" | "defineProperties" | "assign"
                    )
                    && let Some(args) = find_child(node, &["arguments"])
                    && let Some(first_arg) = children(args).into_iter().find(Node::is_named)
                    && self.is_cjs_exports_target(first_arg)
                {
                    self.exports_complete = false;
                }
                self.visit_children_non_top(node);
                return;
            }
            "decorator" => {
                self.visit_decorator(node);
                true
            }
            _ => false,
        };
        if handled
            && (NO_RECURSE.contains(&kind)
                || (self.enhanced_graph
                    && matches!(
                        kind,
                        "generator_function_declaration"
                            | "function_signature"
                            | "lexical_declaration"
                            | "variable_declaration"
                    )))
        {
            return;
        }
        if self.enhanced_graph && kind == "public_field_definition" {
            self.visit_children_non_top(node);
            return;
        }
        self.visit_children_with_ctx(node);
    }

    fn new_symbol(
        &self,
        name: &str,
        symbol_type: SymbolType,
        scope: Scope,
        node: Node<'_>,
    ) -> Symbol {
        Symbol::new(name, symbol_type, scope, range(node), self.file_path)
    }

    /// Take the pending decorators into `metadata` (and clear them).
    fn take_decorators(&mut self, metadata: &mut Map<String, Value>) {
        if !self.current_decorators.is_empty() {
            metadata.insert(
                "decorators".to_owned(),
                Value::Array(std::mem::take(&mut self.current_decorators)),
            );
        }
    }

    fn generic_metadata(&self, node: Node<'_>, metadata: &mut Map<String, Value>) {
        let generic_params = self.generic_parameters(node);
        if !generic_params.is_empty() {
            metadata.insert("is_generic".to_owned(), Value::Bool(true));
            metadata.insert("generic_params".to_owned(), json!(generic_params));
        }
    }

    fn visit_class(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["type_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_abstract = has_modifier(node, "abstract");
        let is_exported = self.is_exported_decl(node);
        let (extends_types, implements_types) = find_child(node, &["class_heritage"])
            .map(|heritage| self.class_heritage(heritage))
            .unwrap_or_default();

        let scope = if self.scope_stack.is_empty() {
            Scope::Global
        } else {
            Scope::Class
        };
        let mut symbol = self.new_symbol(&name, SymbolType::Class, scope, node);
        symbol.parent_symbol.clone_from(&parent_symbol);
        symbol.full_name = Some(full_name.clone());
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol.is_abstract = is_abstract;
        let mut metadata = Map::new();
        if is_exported {
            metadata.insert("is_exported".to_owned(), Value::Bool(true));
        }
        self.generic_metadata(node, &mut metadata);
        self.take_decorators(&mut metadata);
        let is_react_class = if self.enhanced_graph {
            find_child(node, &["class_heritage"])
                .is_some_and(|heritage| is_react_class_heritage(self.source, heritage))
        } else {
            extends_types
                .iter()
                .any(|base| base.contains("Component") || base.contains("PureComponent"))
        };
        if self.tsx_mode && is_react_class {
            metadata.insert("is_react_component".to_owned(), Value::Bool(true));
            metadata.insert("component_type".to_owned(), json!("class"));
        }
        symbol.metadata = metadata;
        if self.enhanced_graph {
            self.declared_containers.insert(full_name.clone(), true);
        }
        self.record_direct_ns_member(&name, &full_name, is_exported, true, true);
        self.symbols.push(symbol);

        let owner_key = (
            self.current_container_id(),
            self.active_ns_prefix.join("."),
            name.clone(),
        );
        self.push_type_params(node);
        self.class_owner_stack.push(owner_key);
        self.active_direct_ns.push(None);
        self.scope_stack.push(name);
        if let Some(body) = find_child(node, &["class_body"]) {
            self.visit_children_with_ctx(body);
        }
        self.scope_stack.pop();
        self.active_direct_ns.pop();
        self.class_owner_stack.pop();
        self.pop_type_params();

        for (targets, rel_type) in [
            (extends_types, RelationshipType::Inheritance),
            (implements_types, RelationshipType::Implementation),
        ] {
            for target in targets {
                let mut rel =
                    Relationship::new(full_name.clone(), target, rel_type, self.file_path);
                rel.source_range = Some(range(node));
                self.relationships.push(rel);
            }
        }
    }

    fn visit_interface(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["type_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_exported = self.is_exported_decl(node);
        let extends_types = self.interface_extends(node);

        let scope = if truthy(parent_symbol.as_ref()) {
            Scope::Class
        } else {
            Scope::Global
        };
        let mut symbol = self.new_symbol(&name, SymbolType::Interface, scope, node);
        symbol.parent_symbol.clone_from(&parent_symbol);
        symbol.full_name = Some(full_name.clone());
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        let mut metadata = Map::new();
        if is_exported {
            metadata.insert("is_exported".to_owned(), Value::Bool(true));
        }
        self.generic_metadata(node, &mut metadata);
        self.take_decorators(&mut metadata);
        symbol.metadata = metadata;
        self.record_direct_ns_member(&name, &full_name, is_exported, true, false);
        self.symbols.push(symbol);

        self.push_type_params(node);
        self.active_direct_ns.push(None);
        self.scope_stack.push(name);
        if let Some(body) = find_child(node, &["interface_body"]) {
            self.visit_children_with_ctx(body);
        }
        self.scope_stack.pop();
        self.active_direct_ns.pop();
        self.pop_type_params();

        for target in extends_types {
            let mut rel = Relationship::new(
                full_name.clone(),
                target,
                RelationshipType::Inheritance,
                self.file_path,
            );
            rel.source_range = Some(range(node));
            self.relationships.push(rel);
        }
    }

    fn visit_type_alias(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["type_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_exported = self.is_exported_decl(node);
        // Python searches the children for the first of these kinds — and
        // the alias's own name is the first `type_identifier`, so this is
        // almost always the alias's name, not the aliased type.
        let aliased_type = find_child(
            node,
            &[
                "union_type",
                "intersection_type",
                "object_type",
                "type_identifier",
            ],
        )
        .map(|t| self.text(t));
        let generic_params = self.generic_parameters(node);

        let scope = if truthy(parent_symbol.as_ref()) {
            Scope::Class
        } else {
            Scope::Global
        };
        let mut symbol = self.new_symbol(&name, SymbolType::TypeAlias, scope, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type.clone_from(&aliased_type);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        let mut metadata = Map::new();
        metadata.insert("is_type_alias".to_owned(), Value::Bool(true));
        metadata.insert("aliased_type".to_owned(), json!(aliased_type));
        metadata.insert("is_exported".to_owned(), Value::Bool(is_exported));
        metadata.insert(
            "is_generic".to_owned(),
            Value::Bool(!generic_params.is_empty()),
        );
        metadata.insert(
            "generic_params".to_owned(),
            if generic_params.is_empty() {
                Value::Null
            } else {
                json!(generic_params)
            },
        );
        symbol.metadata = metadata;
        self.record_direct_ns_member(&name, &full_name, is_exported, true, false);
        self.symbols.push(symbol);
        if self.enhanced_graph
            && let Some(rhs_node) = Self::unwrap_type_alias_rhs(node)
        {
            let def_depth = self.blocked_types.depth();
            self.push_type_params(node);
            if let Some(prop_owner) = self.top_level_prop_owner(&name) {
                let mut props = HashMap::new();
                self.collect_object_type_props_inner(rhs_node, &mut props);
                for (prop_name, prop_src) in props {
                    if let TsRetPropSource::NamedType(prop_ty) = prop_src {
                        self.type_prop_types
                            .insert((prop_owner.clone(), prop_name), prop_ty);
                    }
                }
            }
            let fn_ret = super::ts_function_type_return(rhs_node, self.source, &self.blocked_types);
            let has_ret = fn_ret.0.is_some() || fn_ret.1.is_some();
            let prev = if has_ret {
                self.fn_type_aliases
                    .insert(name.clone(), (fn_ret, def_depth))
            } else {
                self.fn_type_aliases.remove(&name)
            };
            if let Some(frame) = self.fn_type_alias_undo.last_mut()
                && (prev.is_some() || has_ret)
            {
                frame.push((name, prev));
            }
            self.pop_type_params();
        }
    }

    fn unwrap_type_alias_rhs(node: Node<'_>) -> Option<Node<'_>> {
        let mut past_equals = false;
        for c in children(node) {
            if c.kind() == "=" {
                past_equals = true;
            } else if past_equals && c.is_named() && !matches!(c.kind(), "type_parameters") {
                return Some(c);
            }
        }
        None
    }

    fn visit_enum(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_exported = self.is_exported_decl(node);
        let is_const = has_modifier(node, "const");

        let scope = if self.scope_stack.is_empty() {
            Scope::Global
        } else {
            Scope::Class
        };
        let mut symbol = self.new_symbol(&name, SymbolType::Enum, scope, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        let mut metadata = Map::new();
        metadata.insert("is_enum".to_owned(), Value::Bool(true));
        metadata.insert("is_const_enum".to_owned(), Value::Bool(is_const));
        if is_exported {
            metadata.insert("is_exported".to_owned(), Value::Bool(true));
        }
        symbol.metadata = metadata;
        self.record_direct_ns_member(&name, &full_name, is_exported, true, true);
        self.symbols.push(symbol);

        self.scope_stack.push(name);
        if let Some(body) = find_child(node, &["enum_body"]) {
            // Only bare members: `A = 1` is an `enum_assignment`, skipped.
            for child in children(body) {
                if child.kind() == "property_identifier" {
                    let member = self.text(child);
                    let mut symbol =
                        self.new_symbol(&member, SymbolType::Constant, Scope::Class, child);
                    symbol.full_name = Some(format!("{full_name}.{member}"));
                    symbol.parent_symbol = Some(full_name.clone());
                    symbol
                        .metadata
                        .insert("is_enum_member".to_owned(), Value::Bool(true));
                    self.symbols.push(symbol);
                }
            }
        }
        self.scope_stack.pop();
    }

    fn visit_function(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_exported = self.is_exported_decl(node);
        let is_async = has_modifier(node, "async");
        let parameters = self.function_parameters(node);

        let is_namespace_member =
            self.enhanced_graph && self.namespace_depth > 0 && self.fn_body_depth == 0;
        let sym_type = if is_namespace_member {
            SymbolType::Method
        } else {
            SymbolType::Function
        };
        let mut symbol = self.new_symbol(&name, sym_type, Scope::Function, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type = annotation_text(self.source, node);
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol.is_async = is_async;
        let mut metadata = Map::new();
        if is_exported {
            metadata.insert("is_exported".to_owned(), Value::Bool(true));
        }
        self.generic_metadata(node, &mut metadata);
        self.take_decorators(&mut metadata);
        if self.tsx_mode && children(node).into_iter().any(contains_jsx) {
            metadata.insert("is_react_component".to_owned(), Value::Bool(true));
            metadata.insert("component_type".to_owned(), json!("functional"));
        }
        symbol.metadata = metadata;
        let fallback = symbol.range;
        if self.enhanced_graph {
            self.declared_containers.insert(full_name.clone(), true);
        }
        self.record_direct_ns_member(&name, &full_name, is_exported, false, true);
        self.symbols.push(symbol);
        self.push_type_params(node);
        self.record_return_type(&full_name, node);
        self.push_parameters(&parameters, &full_name, fallback, None);
        if self.enhanced_graph
            && let Some(body) = find_child(node, &["statement_block"])
        {
            self.active_direct_ns.push(None);
            self.scope_stack.push(name);
            self.in_non_top_ctx += 1;
            self.fn_body_depth += 1;
            self.visit_children_with_ctx(body);
            self.fn_body_depth -= 1;
            self.in_non_top_ctx -= 1;
            self.scope_stack.pop();
            self.active_direct_ns.pop();
        }
        self.pop_type_params();
    }

    fn visit_function_signature(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let container_id = self.stmt_containers.last().copied().unwrap_or(0);
        if self.fn_impls.contains_key(&(container_id, name.clone()))
            || self
                .emitted_fn_sigs
                .insert((container_id, name.clone()), true)
                .is_some()
        {
            return;
        }
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_exported = self.is_exported_decl(node);
        let is_async = has_modifier(node, "async");
        let parameters = self.function_parameters(node);
        let is_namespace_member =
            self.enhanced_graph && self.namespace_depth > 0 && self.fn_body_depth == 0;
        let sym_type = if is_namespace_member {
            SymbolType::Method
        } else {
            SymbolType::Function
        };
        let mut symbol = self.new_symbol(&name, sym_type, Scope::Function, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type = annotation_text(self.source, node);
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol.is_async = is_async;
        let mut metadata = Map::new();
        if is_exported {
            metadata.insert("is_exported".to_owned(), Value::Bool(true));
        }
        self.generic_metadata(node, &mut metadata);
        self.take_decorators(&mut metadata);
        symbol.metadata = metadata;
        self.declared_containers.insert(full_name.clone(), true);
        self.record_direct_ns_member(&name, &full_name, is_exported, false, true);
        self.symbols.push(symbol);
        self.push_type_params(node);
        self.record_return_type(&full_name, node);
        self.pop_type_params();
    }

    fn visit_method(&mut self, node: Node<'_>) {
        let is_object_method =
            self.enhanced_graph && self.parent_kind() == Some(SymParentKind::Object);
        let Some(name_node) = find_child(node, &["property_identifier", "identifier"]) else {
            if self.enhanced_graph
                && let Some(body) = find_child(node, &["statement_block"])
            {
                self.in_non_top_ctx += 1;
                self.fn_body_depth += 1;
                self.visit_children_with_ctx(body);
                self.fn_body_depth -= 1;
                self.in_non_top_ctx -= 1;
            }
            return;
        };
        let name = self.text(name_node);
        if name == "constructor" && !is_object_method {
            self.extract_constructor(node);
            return;
        }
        let parent_symbol = if is_object_method {
            Some(self.enclosing_object_parent())
        } else {
            self.parent_symbol()
        };
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let parameters = self.function_parameters(node);
        let sym_type = SymbolType::Method;

        let mut symbol = self.new_symbol(&name, sym_type, Scope::Function, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type = annotation_text(self.source, node);
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol.is_static = has_modifier(node, "static");
        symbol.is_async = has_modifier(node, "async");
        symbol.is_abstract = has_modifier(node, "abstract");
        symbol.visibility = self.access_modifier(node);
        let obj_loc = is_object_method
            .then(|| self.active_anon_object_location())
            .flatten();
        let mut metadata = Map::new();
        self.generic_metadata(node, &mut metadata);
        self.take_decorators(&mut metadata);
        if let Some(ref loc) = obj_loc {
            metadata.insert("source_location".to_owned(), Value::String(loc.clone()));
        }
        symbol.metadata = metadata;
        let fallback = symbol.range;
        self.symbols.push(symbol);
        self.push_type_params(node);
        self.record_return_type(&full_name, node);
        self.push_parameters(&parameters, &full_name, fallback, obj_loc.as_deref());
        if self.enhanced_graph
            && let Some(body) = find_child(node, &["statement_block"])
        {
            let saved_len = self.scope_stack.len();
            if is_object_method {
                self.push_active_object_segments();
            }
            self.active_direct_ns.push(None);
            self.scope_stack.push(name);
            self.in_non_top_ctx += 1;
            self.fn_body_depth += 1;
            self.visit_children_with_ctx(body);
            self.fn_body_depth -= 1;
            self.in_non_top_ctx -= 1;
            self.scope_stack.truncate(saved_len);
            self.active_direct_ns.pop();
        }
        self.pop_type_params();
    }

    fn extract_constructor(&mut self, node: Node<'_>) {
        let parent_symbol = self.parent_symbol();
        let full_name = match &parent_symbol {
            Some(parent) if !parent.is_empty() => format!("{parent}.constructor"),
            _ => "constructor".to_owned(),
        };
        let parameters = self.function_parameters(node);
        let mut symbol = self.new_symbol(
            "constructor",
            SymbolType::Constructor,
            Scope::Function,
            node,
        );
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        let fallback = symbol.range;
        self.symbols.push(symbol);
        self.push_parameters(&parameters, &full_name, fallback, None);
        if self.enhanced_graph
            && let Some(formal) = find_child(node, &["formal_parameters"])
            && let Some(owner_key) = self.class_owner_stack.last().cloned()
        {
            for param in children(formal) {
                if matches!(param.kind(), "required_parameter" | "optional_parameter")
                    && (has_modifier(param, "readonly") || self.access_modifier(param).is_some())
                    && let Some(id) = find_child(param, &["identifier"])
                    && let Some(ann) = find_child(param, &["type_annotation"])
                    && let Some(recv_ty) =
                        super::ts_single_named_type(ann, self.source, &self.blocked_types)
                {
                    let param_name = self.text(id);
                    if !param_name.is_empty() {
                        self.field_receiver_types
                            .insert((owner_key.clone(), param_name.clone()), recv_ty.clone());
                        if let Some(prop_owner) = self.top_level_prop_owner(&owner_key.2) {
                            self.type_prop_types
                                .insert((prop_owner, param_name), recv_ty);
                        }
                    }
                }
            }
        }
        if self.enhanced_graph
            && let Some(body) = find_child(node, &["statement_block"])
        {
            self.active_direct_ns.push(None);
            self.scope_stack.push("constructor".to_owned());
            self.in_non_top_ctx += 1;
            self.fn_body_depth += 1;
            self.visit_children_with_ctx(body);
            self.fn_body_depth -= 1;
            self.in_non_top_ctx -= 1;
            self.scope_stack.pop();
            self.active_direct_ns.pop();
        }
    }

    /// The `parameter` symbols of a function, method or constructor.
    fn push_parameters(
        &mut self,
        parameters: &[Param],
        owner: &str,
        fallback: Range,
        source_location: Option<&str>,
    ) {
        for param in parameters {
            let mut symbol = Symbol::new(
                param.name.clone(),
                SymbolType::Parameter,
                Scope::Function,
                param.range.unwrap_or(fallback),
                self.file_path,
            );
            symbol.parent_symbol = Some(owner.to_owned());
            symbol.full_name = Some(format!("{owner}::{}", param.name));
            symbol.return_type.clone_from(&param.ty);
            if let Some(loc) = source_location {
                symbol
                    .metadata
                    .insert("source_location".to_owned(), Value::String(loc.to_owned()));
            }
            self.symbols.push(symbol);
        }
    }

    fn visit_method_signature(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["property_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let parameters = self.function_parameters(node);
        let mut symbol = self.new_symbol(&name, SymbolType::Method, Scope::Function, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type = annotation_text(self.source, node);
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        symbol.is_abstract = true;
        self.symbols.push(symbol);
        self.push_type_params(node);
        self.record_return_type(&full_name, node);
        self.pop_type_params();
    }

    fn visit_property_signature(&mut self, node: Node<'_>) {
        let Some(name_node) = find_child(node, &["property_identifier"]) else {
            return;
        };
        let name = self.text(name_node);
        let parent_symbol = self.parent_symbol();
        let full_name = Self::qualify(parent_symbol.as_ref(), &name);
        let is_optional = has_child(node, "?");
        let is_readonly = has_modifier(node, "readonly");
        let type_annotation = annotation_text(self.source, node);

        let mut symbol = self.new_symbol(&name, SymbolType::Property, Scope::Class, node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type.clone_from(&type_annotation);
        symbol.source_text =
            limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
        if is_optional {
            symbol
                .metadata
                .insert("is_optional".to_owned(), Value::Bool(true));
        }
        if is_readonly {
            symbol
                .metadata
                .insert("is_readonly".to_owned(), Value::Bool(true));
        }
        self.symbols.push(symbol);
        if let Some(ann) = find_child(node, &["type_annotation"])
            && self.enhanced_graph
        {
            if let Some(owner) = self.scope_stack.last().filter(|o| !o.is_empty())
                && let Some(prop_owner) = self.top_level_prop_owner(owner)
                && let Some(prop_ty) =
                    super::ts_single_named_type(ann, self.source, &self.blocked_types)
            {
                self.type_prop_types
                    .insert((prop_owner, name.clone()), prop_ty);
            }
            let (fn_sync, fn_await) =
                super::ts_function_type_return(ann, self.source, &self.blocked_types);
            if fn_sync.is_some() || fn_await.is_some() {
                self.record_return_pair(&full_name, fn_sync, fn_await);
            }
        }
        if let Some(field_type) = type_annotation.filter(|t| !t.is_empty()) {
            if self.enhanced_graph {
                self.emit_ts_field_types_enhanced(
                    node,
                    is_optional,
                    &full_name,
                    &name,
                    &field_type,
                );
            } else {
                self.field_type_relationship(&field_type, &full_name, &name, node);
            }
        }
    }

    fn extract_class_field(&mut self, node: Node<'_>) {
        if self.scope_stack.is_empty() {
            return;
        }
        // Python takes the first `property_identifier` OR `identifier` child:
        // for `#x = y` that is the initialiser `y`.
        let Some(name_node) = find_child(node, &["property_identifier", "identifier"]) else {
            return;
        };
        let field_name = self.text(name_node);
        let parent_symbol = self.scope_stack.join(".");
        let full_name = format!("{parent_symbol}.{field_name}");
        let is_readonly = has_modifier(node, "readonly");
        let is_optional = has_child(node, "?");
        let field_type = annotation_text(self.source, node);

        let mut symbol = self.new_symbol(&field_name, SymbolType::Field, Scope::Class, node);
        symbol.parent_symbol = Some(parent_symbol);
        symbol.full_name = Some(full_name.clone());
        symbol.return_type.clone_from(&field_type);
        symbol.is_static = has_modifier(node, "static");
        symbol.visibility = self.access_modifier(node);
        let mut metadata = Map::new();
        if is_readonly {
            metadata.insert("is_readonly".to_owned(), Value::Bool(true));
        }
        if is_optional {
            metadata.insert("is_optional".to_owned(), Value::Bool(true));
        }
        self.take_decorators(&mut metadata);
        symbol.metadata = metadata;
        self.symbols.push(symbol);
        if let Some(field_type) = field_type.filter(|t| !t.is_empty()) {
            if self.enhanced_graph {
                self.emit_ts_field_types_enhanced(
                    node,
                    is_optional,
                    &full_name,
                    &field_name,
                    &field_type,
                );
            } else {
                self.field_type_relationship(&field_type, &full_name, &field_name, node);
            }
        }
    }

    fn emit_ts_field_types_enhanced(
        &mut self,
        node: Node<'_>,
        is_optional: bool,
        full_name: &str,
        field_name: &str,
        field_type: &str,
    ) {
        let Some(ann) = find_child(node, &["type_annotation"]) else {
            return;
        };
        if let Some(owner_key) = self.class_owner_stack.last().cloned()
            && let Some(recv_ty) =
                super::ts_single_named_type(ann, self.source, &self.blocked_types)
        {
            self.field_receiver_types
                .insert((owner_key.clone(), field_name.to_owned()), recv_ty.clone());
            if let Some(prop_owner) = self.top_level_prop_owner(&owner_key.2) {
                self.type_prop_types
                    .insert((prop_owner, field_name.to_owned()), recv_ty);
            }
        }
        let (fn_sync, fn_await) =
            super::ts_function_type_return(ann, self.source, &self.blocked_types);
        if fn_sync.is_some() || fn_await.is_some() {
            self.record_return_pair(full_name, fn_sync, fn_await);
        }
        let optional_union = is_optional || ts_type_ann_has_nullish(ann, self.source);
        let rel_type = if optional_union {
            RelationshipType::Aggregation
        } else {
            RelationshipType::Composition
        };
        let mut named_targets = Vec::new();
        self.collect_clean_ts_field_types(ann, &mut named_targets);
        let mut seen = HashSet::new();
        for tgt in named_targets {
            if seen.insert(tgt.clone()) {
                let mut rel =
                    Relationship::new(full_name.to_owned(), tgt, rel_type, self.file_path);
                rel.source_range = Some(range(node));
                rel.annotations
                    .insert("field_name".to_owned(), json!(field_name));
                rel.annotations
                    .insert("field_type".to_owned(), json!(field_type));
                self.relationships.push(rel);
            }
        }
    }

    fn collect_clean_ts_field_types(&self, node: Node<'_>, out: &mut Vec<String>) {
        match node.kind() {
            "type_annotation" => {
                for c in children(node) {
                    if c.kind() != ":" {
                        self.collect_clean_ts_field_types(c, out);
                    }
                }
            }
            "type_identifier" => {
                let name = self.text(node);
                if !super::is_ts_excluded_receiver_type(&name) {
                    out.push(name);
                }
            }
            "nested_type_identifier" => {
                if let Some(name) = super::ts_nested_type_name(node, self.source)
                    .filter(|n| !super::is_ts_excluded_receiver_type(n))
                {
                    out.push(name);
                }
            }
            "generic_type" => {
                if let Some(base) = find_child(node, &["type_identifier", "nested_type_identifier"])
                {
                    let base_name = if base.kind() == "nested_type_identifier" {
                        super::ts_nested_type_name(base, self.source)
                    } else {
                        Some(self.text(base))
                    };
                    if let Some(name) = base_name
                        .filter(|n| !n.is_empty() && !super::is_ts_excluded_receiver_type(n))
                    {
                        out.push(name);
                    }
                }
                if let Some(args) = find_child(node, &["type_arguments"]) {
                    for c in children(args) {
                        if !matches!(c.kind(), "<" | ">" | ",") {
                            self.collect_clean_ts_field_types(c, out);
                        }
                    }
                }
            }
            "union_type" | "intersection_type" | "array_type" | "readonly_type"
            | "parenthesized_type" | "tuple_type" | "optional_type" => {
                for c in children(node) {
                    if !matches!(
                        c.kind(),
                        "|" | "&" | "(" | ")" | "[" | "]" | "readonly" | "?" | ","
                    ) {
                        self.collect_clean_ts_field_types(c, out);
                    }
                }
            }
            _ => {}
        }
    }

    /// `_extract_field_type_relationship`: composition for a required type,
    /// aggregation when the type text mentions `?`, `undefined` or `null`.
    /// The "base type" is the text with those markers and `[]` removed — so
    /// `null` alone yields an empty target, as in Python.
    fn field_type_relationship(
        &mut self,
        field_type: &str,
        field_symbol: &str,
        field_name: &str,
        node: Node<'_>,
    ) {
        let is_optional = field_type.contains('?')
            || field_type.contains("undefined")
            || field_type.contains("null");
        let stripped = field_type
            .replace('?', "")
            .replace("[]", "")
            .replace("undefined", "")
            .replace("null", "");
        let base_type = py_strip(&stripped);
        if PRIMITIVES.contains(&base_type.to_lowercase().as_str()) {
            return;
        }
        let rel_type = if is_optional {
            RelationshipType::Aggregation
        } else {
            RelationshipType::Composition
        };
        let mut rel = Relationship::new(field_symbol, base_type, rel_type, self.file_path);
        rel.source_range = Some(range(node));
        rel.annotations
            .insert("field_name".to_owned(), json!(field_name));
        rel.annotations
            .insert("field_type".to_owned(), json!(field_type));
        self.relationships.push(rel);
    }

    fn extract_variable_declaration(&mut self, node: Node<'_>) {
        let kind = children(node)
            .into_iter()
            .map(|c| c.kind())
            .find(|k| matches!(*k, "const" | "let" | "var"));
        let is_exported = self.is_exported_decl(node);
        if self.enhanced_graph {
            for declarator in children(node) {
                if declarator.kind() == "variable_declarator" {
                    self.extract_variable_from_declarator(declarator, kind, is_exported);
                }
            }
        } else if let Some(declarator) = find_child(node, &["variable_declarator"]) {
            self.extract_variable_from_declarator(declarator, kind, is_exported);
        }
    }

    fn collect_ts_fn_impls(&mut self, root: Node<'_>) {
        let mut stack = vec![(root, 0usize)];
        while let Some((cur, container_id)) = stack.pop() {
            if matches!(
                cur.kind(),
                "function_declaration" | "generator_function_declaration"
            ) && let Some(id) = find_child(cur, &["identifier"])
            {
                let name = self.text(id);
                if !name.is_empty() {
                    self.fn_impls.insert((container_id, name), true);
                }
            }
            let next_container = if matches!(cur.kind(), "export_statement" | "ambient_declaration")
            {
                container_id
            } else {
                cur.id()
            };
            for child in children(cur) {
                stack.push((child, next_container));
            }
        }
    }

    #[allow(clippy::too_many_lines)]
    fn collect_ts_anon_callback_scopes(&mut self, root: Node<'_>) {
        let mut claimed_ids: HashMap<usize, bool> = HashMap::new();
        let mut stack: Vec<(Node<'_>, Option<usize>)> = vec![(root, None)];
        while let Some((cur, enclosing_cb)) = stack.pop() {
            if self.claimed_callables.contains_key(&cur.id()) {
                continue;
            }
            let is_decl_in_cb = self.inspect_ts_cb_decl(cur, &mut claimed_ids);
            if is_decl_in_cb && let Some(cb_id) = enclosing_cb {
                self.anon_cbs_with_decls.insert(cb_id, true);
            }
            let child_cb = match cur.kind() {
                "function_declaration"
                | "generator_function_declaration"
                | "method_definition"
                | "class_declaration"
                | "abstract_class_declaration" => None,
                "arrow_function" | "function_expression" | "generator_function" => {
                    let is_named =
                        matches!(cur.kind(), "function_expression" | "generator_function")
                            && find_child(cur, &["identifier"]).is_some();
                    if is_named || claimed_ids.contains_key(&cur.id()) {
                        None
                    } else {
                        Some(cur.id())
                    }
                }
                _ => enclosing_cb,
            };
            for child in children(cur) {
                stack.push((child, child_cb));
            }
        }
    }

    fn inspect_ts_cb_decl(&self, cur: Node<'_>, claimed_ids: &mut HashMap<usize, bool>) -> bool {
        match cur.kind() {
            "function_declaration"
            | "generator_function_declaration"
            | "function_signature"
            | "enum_declaration" => find_child(cur, &["identifier"]).is_some(),
            "class_declaration"
            | "abstract_class_declaration"
            | "interface_declaration"
            | "type_alias_declaration" => {
                find_child(cur, &["type_identifier", "identifier"]).is_some()
            }
            "internal_module" => !self.ts_namespace_segments(cur).is_empty(),
            "module" if cur.is_named() => !self.ts_namespace_segments(cur).is_empty(),
            "method_definition" => {
                find_child(cur, &["property_identifier", "identifier"]).is_some()
            }
            "function_expression" | "generator_function" => {
                !claimed_ids.contains_key(&cur.id()) && find_child(cur, &["identifier"]).is_some()
            }
            "variable_declarator" => {
                if let Some(lhs) = cur.child_by_field_name("name")
                    && lhs.kind() == "identifier"
                    && let Some(val) = cur.child_by_field_name("value")
                    && let Some(callable) = self.unwrap_callable_initializer(val)
                {
                    claimed_ids.insert(callable.id(), true);
                    true
                } else {
                    false
                }
            }
            "pair" => {
                if cur.parent().is_some_and(|p| p.kind() == "object")
                    && let (Some(key), Some(val)) = (
                        cur.child_by_field_name("key"),
                        cur.child_by_field_name("value"),
                    )
                    && self.ts_pair_key_name(key).is_some()
                    && let Some(callable) = self.unwrap_callable_initializer(val)
                {
                    claimed_ids.insert(callable.id(), true);
                    true
                } else {
                    false
                }
            }
            "assignment_expression" => {
                if let (Some(lhs), Some(rhs)) = (
                    cur.child_by_field_name("left"),
                    cur.child_by_field_name("right"),
                ) && let Some(callable) = self.unwrap_callable_initializer(rhs)
                    && self.has_ts_assignment_callable_target(lhs, callable)
                {
                    claimed_ids.insert(callable.id(), true);
                    true
                } else {
                    false
                }
            }
            "export_statement" if has_child(cur, "default") => {
                if let Some(val) = children(cur)
                    .into_iter()
                    .find(|c| c.is_named() && c.kind() != "comment")
                {
                    if matches!(
                        val.kind(),
                        "function_declaration" | "generator_function_declaration"
                    ) && find_child(val, &["identifier"]).is_none()
                    {
                        claimed_ids.insert(val.id(), true);
                    } else if self.extract_default_export_ident(val, 0).is_none()
                        && let Some(callable) = self.unwrap_callable_initializer(val)
                    {
                        claimed_ids.insert(callable.id(), true);
                    }
                }
                false
            }
            _ => false,
        }
    }

    fn anon_callback_segment_name(&mut self, cb_node: Node<'_>) -> String {
        let mut cur = cb_node;
        for _ in 0..2 {
            let Some(p) = cur.parent() else { break };
            if p.kind() == "parenthesized_expression" {
                cur = p;
            } else {
                break;
            }
        }
        let mut label = "anon".to_owned();
        if let Some(args) = cur.parent()
            && args.kind() == "arguments"
            && let Some(call) = args.parent()
            && call.kind() == "call_expression"
            && let Some(callee) = call
                .child_by_field_name("function")
                .or_else(|| children(call).into_iter().find(Node::is_named))
        {
            let ident_node = match callee.kind() {
                "identifier" => Some(callee),
                "member_expression" => callee
                    .child_by_field_name("property")
                    .filter(|p| matches!(p.kind(), "property_identifier" | "identifier")),
                _ => None,
            };
            if let Some(id_node) = ident_node {
                let s = self.text(id_node);
                if is_clean_ident_segment(&s) {
                    label = s;
                }
            }
        }
        let enclosing = self.parent_symbol().unwrap_or_else(|| self.stem.clone());
        next_scope_ordinal(&mut self.scope_ordinals, enclosing, &label)
    }

    fn enclosing_object_parent(&self) -> String {
        let depth = self.scope_stack.len();
        let mut parts: Vec<String> = self.scope_stack.clone();
        for (sl, seg, _) in &self.object_stack {
            if *sl == depth {
                parts.push(seg.clone());
            }
        }
        parts.join(".")
    }

    fn push_active_object_segments(&mut self) {
        let depth = self.scope_stack.len();
        let active: Vec<String> = self
            .object_stack
            .iter()
            .filter(|(sl, _, _)| *sl == depth)
            .map(|(_, seg, _)| seg.clone())
            .collect();
        self.scope_stack.extend(active);
    }

    fn active_anon_object_location(&self) -> Option<String> {
        let depth = self.scope_stack.len();
        self.object_stack
            .iter()
            .rev()
            .find_map(|(sl, _, loc)| (*sl == depth).then(|| loc.clone()).flatten())
    }

    fn unwrap_object_expr(mut expr: Node<'_>) -> Option<Node<'_>> {
        let mut steps = 0usize;
        while steps < 8
            && matches!(
                expr.kind(),
                "parenthesized_expression"
                    | "as_expression"
                    | "satisfies_expression"
                    | "type_assertion"
                    | "non_null_expression"
                    | "instantiation_expression"
            )
        {
            let mut next = None;
            for c in children(expr) {
                if c.is_named() && !matches!(c.kind(), "type_arguments" | "type_annotation") {
                    next = Some(c);
                    break;
                }
            }
            let Some(n) = next else { break };
            expr = n;
            steps += 1;
        }
        (expr.kind() == "object").then_some(expr)
    }

    fn ts_receiver_chain(&self, node: Node<'_>) -> Option<String> {
        match node.kind() {
            "identifier" => {
                let s = self.text(node);
                (!s.is_empty()).then_some(s)
            }
            "member_expression" => {
                let obj = node.child_by_field_name("object")?;
                let prop = node.child_by_field_name("property")?;
                if !matches!(prop.kind(), "property_identifier" | "identifier") {
                    return None;
                }
                let p = self.text(prop);
                if p.is_empty() {
                    return None;
                }
                if obj.kind() == "identifier" && self.text(obj) == "module" && p == "exports" {
                    return Some("exports".to_owned());
                }
                let o = self.ts_receiver_chain(obj)?;
                Some(format!("{o}.{p}"))
            }
            _ => None,
        }
    }

    fn ts_namespace_segments(&self, node: Node<'_>) -> Vec<String> {
        let Some(name_node) = node.child_by_field_name("name") else {
            return Vec::new();
        };
        match name_node.kind() {
            "identifier" => {
                let s = self.text(name_node);
                if s.is_empty() { Vec::new() } else { vec![s] }
            }
            "nested_identifier" => {
                let mut out = Vec::new();
                collect_nested_ident_parts(self.source, name_node, &mut out);
                out
            }
            "string" => {
                if let Some(frag) = find_child(name_node, &["string_fragment"]) {
                    let clean = sanitize_module_segment(&self.text(frag));
                    if clean.is_empty() {
                        Vec::new()
                    } else {
                        vec![clean]
                    }
                } else {
                    Vec::new()
                }
            }
            _ => Vec::new(),
        }
    }

    fn visit_children_non_top(&mut self, node: Node<'_>) {
        self.in_non_top_ctx += 1;
        self.visit_children_with_ctx(node);
        self.in_non_top_ctx -= 1;
    }

    fn walk_ts_callable_body(&mut self, fn_node: Node<'_>, scope_push: Option<&str>) {
        if let Some(name) = scope_push {
            self.scope_stack.push(name.to_owned());
        }
        self.push_type_params(fn_node);
        self.active_direct_ns.push(None);
        self.in_non_top_ctx += 1;
        self.fn_body_depth += 1;
        if let Some(body) = find_child(fn_node, &["statement_block"]) {
            self.visit_children_with_ctx(body);
        } else {
            self.parent_kinds
                .push((SymParentKind::from_kind(fn_node.kind()), false));
            self.stmt_containers.push(fn_node.id());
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
            self.stmt_containers.pop();
            self.parent_kinds.pop();
        }
        self.fn_body_depth -= 1;
        self.in_non_top_ctx -= 1;
        self.active_direct_ns.pop();
        self.pop_type_params();
        if scope_push.is_some() {
            self.scope_stack.pop();
        }
    }

    fn visit_ts_var_decl_enhanced(&mut self, node: Node<'_>, is_var: bool) {
        let mut kind = None;
        for c in children(node) {
            if matches!(c.kind(), "const" | "let" | "var") {
                kind = Some(c.kind());
                break;
            }
        }
        if is_var && kind.is_none() {
            kind = Some("var");
        }
        let is_exported = self.is_exported_decl(node);
        let emit_non_callable = self.in_non_top_ctx == 0;
        for declarator in children(node) {
            if declarator.kind() != "variable_declarator" {
                continue;
            }
            let lhs = declarator.child_by_field_name("name");
            if let Some(lhs) = lhs
                && lhs.kind() == "identifier"
            {
                let var_name = self.text(lhs);
                let val_node = declarator.child_by_field_name("value");
                if let Some(val) = val_node
                    && let Some(callable) = self.unwrap_callable_initializer(val)
                {
                    let parent_symbol = self.parent_symbol();
                    let full_name = Self::qualify(parent_symbol.as_ref(), &var_name);
                    self.claimed_callables.insert(callable.id(), true);
                    self.extract_arrow_function(
                        declarator,
                        callable,
                        &var_name,
                        &full_name,
                        parent_symbol,
                        is_exported,
                    );
                    continue;
                }
                if let Some(val) = val_node
                    && let Some(obj_node) = Self::unwrap_object_expr(val)
                    && !var_name.is_empty()
                {
                    self.claimed_object_names.insert(obj_node.id(), var_name);
                }
            }
            if emit_non_callable {
                self.extract_variable_from_declarator(declarator, kind, is_exported);
            }
            if let Some(val) = declarator.child_by_field_name("value") {
                self.parent_kinds
                    .push((SymParentKind::from_kind(declarator.kind()), false));
                self.stmt_containers.push(declarator.id());
                self.active_direct_ns.push(None);
                self.in_non_top_ctx += 1;
                self.visit(val);
                self.in_non_top_ctx -= 1;
                self.active_direct_ns.pop();
                self.stmt_containers.pop();
                self.parent_kinds.pop();
            }
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn emit_ts_callable_symbol(
        &mut self,
        span_node: Node<'_>,
        fn_node: Node<'_>,
        name: &str,
        sym_type: SymbolType,
        parent_symbol: Option<String>,
        is_exported: bool,
        synthetic_kind: Option<&'static str>,
    ) -> String {
        let full_name = Self::qualify(parent_symbol.as_ref(), name);
        let parameters = self.function_parameters(fn_node);
        let mut symbol = self.new_symbol(name, sym_type, Scope::Function, span_node);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.clone());
        symbol.return_type = annotation_text(self.source, fn_node);
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text = limits::kept_text(crate::visit_support::byte_len(span_node), || {
            self.text(span_node)
        });
        symbol.is_async = has_modifier(fn_node, "async");
        if is_exported {
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(true));
        }
        self.generic_metadata(fn_node, &mut symbol.metadata);
        if self.tsx_mode && contains_jsx(fn_node) {
            symbol
                .metadata
                .insert("is_react_component".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("component_type".to_owned(), json!("functional"));
        }
        if let Some(sk) = synthetic_kind {
            symbol
                .metadata
                .insert("synthetic".to_owned(), Value::Bool(true));
            symbol.metadata.insert(sk.to_owned(), Value::Bool(true));
        }
        if sym_type == SymbolType::Function {
            self.declared_containers.insert(full_name.clone(), true);
        }
        self.symbols.push(symbol);
        self.push_type_params(fn_node);
        self.record_return_type(&full_name, fn_node);
        self.pop_type_params();
        full_name
    }

    fn ts_pair_key_name(&self, key: Node<'_>) -> Option<String> {
        match key.kind() {
            "property_identifier" | "identifier" | "number" => {
                let s = self.text(key);
                is_clean_member_key(&s).then_some(s)
            }
            "string" => single_unquoted_string_fragment(key).and_then(|frag| {
                let s = self.text(frag);
                is_clean_member_key(&s).then_some(s)
            }),
            _ => None,
        }
    }

    fn resolve_ts_assignment_callable_target(
        &self,
        lhs: Node<'_>,
        callable: Node<'_>,
    ) -> Option<TsRawAssignTarget> {
        let member_result =
            |name: String, recv_opt: Option<String>, fallback_node: Node<'_>| match recv_opt {
                Some(recv) => TsRawAssignTarget::method(
                    name,
                    Some(Self::qualify(self.parent_symbol().as_ref(), &recv)),
                    None,
                ),
                None => TsRawAssignTarget::method(name, None, Some(range(fallback_node))),
            };
        if self.is_cjs_root_target(lhs) {
            if let Some(id) = find_child(callable, &["identifier"]) {
                let s = self.text(id);
                if !s.is_empty() {
                    return Some(TsRawAssignTarget::sym(s, SymbolType::Function, false));
                }
            }
            return Some(TsRawAssignTarget::sym(
                "default".to_owned(),
                SymbolType::Function,
                true,
            ));
        }
        if lhs.kind() == "member_expression" {
            let (o, p) = (
                lhs.child_by_field_name("object")?,
                lhs.child_by_field_name("property")?,
            );
            if !matches!(p.kind(), "property_identifier" | "identifier") {
                return None;
            }
            let prop_name = self.text(p);
            if prop_name.is_empty() {
                return None;
            }
            if o.kind() == "this" {
                let custom_parent = (self.scope_stack.len() <= 1)
                    .then(|| Self::qualify(self.parent_symbol().as_ref(), "this"));
                return Some(TsRawAssignTarget::method(prop_name, custom_parent, None));
            }
            if o.kind() == "member_expression"
                && let (Some(inner_obj), Some(inner_prop)) = (
                    o.child_by_field_name("object"),
                    o.child_by_field_name("property"),
                )
                && matches!(inner_prop.kind(), "property_identifier" | "identifier")
                && self.text(inner_prop) == "prototype"
            {
                return Some(member_result(
                    prop_name,
                    self.ts_receiver_chain(inner_obj),
                    inner_obj,
                ));
            }
            let recv_opt = if self.is_cjs_root_target(o) {
                Some("exports".to_owned())
            } else {
                self.ts_receiver_chain(o)
            };
            return Some(member_result(prop_name, recv_opt, o));
        }
        if lhs.kind() == "subscript_expression"
            && let Some(idx) = lhs.child_by_field_name("index")
            && idx.kind() == "string"
            && let Some(frag) = single_unquoted_string_fragment(idx)
        {
            let s = self.text(frag);
            if !is_clean_member_key(&s) {
                return None;
            }
            let obj_node = lhs.child_by_field_name("object");
            let recv_opt = match obj_node {
                None => Some("exports".to_owned()),
                Some(o) if self.is_cjs_root_target(o) => Some("exports".to_owned()),
                Some(o) => self.ts_receiver_chain(o),
            };
            return Some(member_result(s, recv_opt, obj_node.unwrap_or(lhs)));
        }
        if lhs.kind() == "identifier" {
            let s = self.text(lhs);
            let sym_type = if self.namespace_depth > 0 && self.fn_body_depth == 0 {
                SymbolType::Method
            } else {
                SymbolType::Function
            };
            return (!s.is_empty()).then_some(TsRawAssignTarget::sym(s, sym_type, false));
        }
        None
    }

    fn has_ts_assignment_callable_target(&self, lhs: Node<'_>, callable: Node<'_>) -> bool {
        self.resolve_ts_assignment_callable_target(lhs, callable)
            .is_some()
    }

    fn ts_assignment_callable_target(
        &mut self,
        lhs: Node<'_>,
        callable: Node<'_>,
    ) -> Option<TsAssignTarget> {
        let raw = self.resolve_ts_assignment_callable_target(lhs, callable)?;
        let (parent, recv_loc) = if let Some(r) = raw.recv_range {
            let enclosing = self.parent_symbol().unwrap_or_else(|| self.stem.clone());
            let recv = next_scope_ordinal(&mut self.scope_ordinals, enclosing, "recv");
            (
                Some(Self::qualify(self.parent_symbol().as_ref(), &recv)),
                Some(format!("{}:{}", r.start.line, r.start.column)),
            )
        } else {
            (raw.parent, None)
        };
        Some(TsAssignTarget {
            name: raw.name,
            parent,
            sym_type: raw.sym_type,
            is_syn: raw.is_syn,
            recv_loc,
        })
    }

    #[allow(clippy::too_many_lines)]
    fn visit_enhanced_special(&mut self, node: Node<'_>) -> bool {
        let kind = node.kind();
        if self.in_non_top_ctx > 0
            && matches!(
                kind,
                "type_annotation" | "type_arguments" | "type_parameters"
            )
        {
            return true;
        }
        if self.claimed_callables.contains_key(&node.id()) {
            return true;
        }
        match kind {
            "internal_module" => {
                self.visit_ts_namespace(node);
                true
            }
            "module" if node.is_named() => {
                self.visit_ts_namespace(node);
                true
            }
            "import_alias" => {
                self.record_ns_import_alias(node, self.is_exported_decl(node));
                false
            }
            "ambient_declaration" => {
                if super::is_declare_global(node)
                    && let Some(body) = find_child(node, &["statement_block"])
                {
                    self.active_direct_ns.push(None);
                    self.blocked_types.push_local_types(body, self.source);
                    self.push_fn_type_alias_scope_from_blocked();
                    self.visit_children_with_ctx(body);
                    self.pop_fn_type_alias_scope();
                    self.blocked_types.pop();
                    self.active_direct_ns.pop();
                    return true;
                }
                false
            }
            "object" => {
                let (seg, loc) =
                    if let Some(claimed) = self.claimed_object_names.get(&node.id()).cloned() {
                        (claimed, None)
                    } else {
                        let enclosing = self.enclosing_object_parent();
                        let r = range(node);
                        (
                            next_scope_ordinal(&mut self.scope_ordinals, enclosing, "obj"),
                            Some(format!("{}:{}", r.start.line, r.start.column)),
                        )
                    };
                self.object_stack.push((self.scope_stack.len(), seg, loc));
                self.active_direct_ns.push(None);
                self.visit_children_with_ctx(node);
                self.active_direct_ns.pop();
                self.object_stack.pop();
                true
            }
            "pair" if self.parent_kind() == Some(SymParentKind::Object) => {
                if let (Some(key), Some(val)) = (
                    node.child_by_field_name("key"),
                    node.child_by_field_name("value"),
                ) && let Some(name) = self.ts_pair_key_name(key)
                {
                    if let Some(callable) = self.unwrap_callable_initializer(val) {
                        let parent = Some(self.enclosing_object_parent());
                        let obj_loc = self.active_anon_object_location();
                        self.claimed_callables.insert(callable.id(), true);
                        self.emit_ts_callable_symbol(
                            node,
                            callable,
                            &name,
                            SymbolType::Method,
                            parent,
                            false,
                            None,
                        );
                        if let Some(loc) = obj_loc
                            && let Some(sym) = self.symbols.last_mut()
                        {
                            sym.metadata
                                .insert("source_location".to_owned(), Value::String(loc));
                        }
                        let saved_len = self.scope_stack.len();
                        self.push_active_object_segments();
                        self.walk_ts_callable_body(callable, Some(&name));
                        self.scope_stack.truncate(saved_len);
                        return true;
                    }
                    if let Some(obj_node) = Self::unwrap_object_expr(val) {
                        self.claimed_object_names.insert(obj_node.id(), name);
                    }
                }
                self.visit_children_non_top(node);
                true
            }
            "assignment_expression" => {
                let lhs = node.child_by_field_name("left");
                if let Some(l) = lhs
                    && self.is_cjs_exports_target(l)
                {
                    self.exports_complete = false;
                }
                if let (Some(l), Some(r)) = (lhs, node.child_by_field_name("right")) {
                    if let Some(callable) = self.unwrap_callable_initializer(r)
                        && let Some(TsAssignTarget {
                            name,
                            parent: custom_parent,
                            sym_type,
                            is_syn,
                            recv_loc,
                        }) = self.ts_assignment_callable_target(l, callable)
                    {
                        let parent = custom_parent.clone().or_else(|| self.parent_symbol());
                        let syn = is_syn.then_some("is_cjs_export");
                        self.claimed_callables.insert(callable.id(), true);
                        let is_direct_ns_assign = custom_parent.is_none() && recv_loc.is_none();
                        let fn_name = self.emit_ts_callable_symbol(
                            node, callable, &name, sym_type, parent, false, syn,
                        );
                        if is_direct_ns_assign {
                            self.record_direct_ns_member(&name, &fn_name, false, false, true);
                        }
                        if let Some(loc) = recv_loc
                            && let Some(sym) = self.symbols.last_mut()
                        {
                            sym.metadata
                                .insert("source_location".to_owned(), Value::String(loc));
                        }
                        if let Some(cp) = custom_parent {
                            let saved = std::mem::replace(&mut self.scope_stack, vec![cp, name]);
                            self.walk_ts_callable_body(callable, None);
                            self.scope_stack = saved;
                        } else {
                            self.walk_ts_callable_body(callable, Some(&name));
                        }
                        return true;
                    }
                    if let Some(obj_node) = Self::unwrap_object_expr(r) {
                        let obj_name = if self.is_cjs_root_target(l) {
                            Some("exports".to_owned())
                        } else {
                            self.ts_receiver_chain(l)
                        };
                        if let Some(oname) = obj_name {
                            self.claimed_object_names.insert(obj_node.id(), oname);
                        }
                    }
                }
                self.visit_children_non_top(node);
                true
            }
            "arrow_function" | "function_expression" | "generator_function" => {
                if matches!(kind, "function_expression" | "generator_function")
                    && let Some(id) = find_child(node, &["identifier"])
                {
                    let name = self.text(id);
                    let parent = self.parent_symbol();
                    self.emit_ts_callable_symbol(
                        node,
                        node,
                        &name,
                        SymbolType::Function,
                        parent,
                        false,
                        None,
                    );
                    self.walk_ts_callable_body(node, Some(&name));
                } else if self.anon_cbs_with_decls.contains_key(&node.id()) {
                    let r = range(node);
                    let seg = self.anon_callback_segment_name(node);
                    let parent = self.parent_symbol();
                    let full_name = Self::qualify(parent.as_ref(), &seg);
                    let mut sym =
                        self.new_symbol(&seg, SymbolType::Function, Scope::Function, node);
                    sym.parent_symbol = parent;
                    sym.full_name = Some(full_name);
                    sym.is_async = has_modifier(node, "async");
                    sym.metadata
                        .insert("synthetic".to_owned(), Value::Bool(true));
                    sym.metadata
                        .insert("anonymous_callback".to_owned(), Value::Bool(true));
                    sym.metadata.insert(
                        "source_location".to_owned(),
                        Value::String(format!("{}:{}", r.start.line, r.start.column)),
                    );
                    self.symbols.push(sym);
                    self.walk_ts_callable_body(node, Some(&seg));
                } else {
                    self.walk_ts_callable_body(node, None);
                }
                true
            }
            "class" => {
                let own_name = find_child(node, &["type_identifier", "identifier"])
                    .map(|id| self.text(id))
                    .filter(|s| !s.is_empty());
                self.push_type_params(node);
                if let Some(ref nm) = own_name {
                    self.blocked_types.push_single_local_type(nm);
                }
                self.class_owner_stack.push((
                    node.id(),
                    String::new(),
                    own_name.clone().unwrap_or_default(),
                ));
                self.active_direct_ns.push(None);
                self.visit_children_with_ctx(node);
                self.active_direct_ns.pop();
                self.class_owner_stack.pop();
                if own_name.is_some() {
                    self.blocked_types.pop();
                }
                self.pop_type_params();
                true
            }
            "function_declaration" | "generator_function_declaration" => {
                find_child(node, &["identifier"]).is_none()
            }
            _ => false,
        }
    }

    fn visit_ts_namespace(&mut self, node: Node<'_>) {
        let segs = self.ts_namespace_segments(node);
        if segs.is_empty() {
            if let Some(body) = find_child(node, &["statement_block"]) {
                self.active_direct_ns.push(None);
                self.blocked_types.push_local_types(body, self.source);
                self.visit_children_with_ctx(body);
                self.blocked_types.pop();
                self.active_direct_ns.pop();
            }
            return;
        }
        let is_exported = self.is_exported_decl(node);
        let cid = self.current_container_id();
        let saved_len = self.scope_stack.len();
        let saved_ns_len = self.active_ns_prefix.len();
        let mut extra_blocked = 0usize;
        let last_seg = segs.len().saturating_sub(1);
        for (i, seg) in segs.iter().enumerate() {
            let parent = self.parent_symbol();
            let full_name = Self::qualify(parent.as_ref(), seg);
            if self.enhanced_graph && !seg.is_empty() {
                if i == 0 {
                    self.record_direct_ns_member(seg, &full_name, is_exported, true, true);
                } else {
                    self.ns_member_facts.push(TsNsMemberFact {
                        full_name: full_name.clone(),
                        stripped_name: self.relative_scope_name(seg),
                        ns_container_id: cid,
                        ns_body_id: 0,
                        is_exported: true,
                        is_type: true,
                        is_value: true,
                    });
                }
            }
            let mut sym = self.new_symbol(seg, SymbolType::Namespace, Scope::Global, node);
            sym.parent_symbol = parent;
            sym.full_name = Some(full_name);
            if is_exported {
                sym.metadata
                    .insert("is_exported".to_owned(), Value::Bool(true));
            }
            self.symbols.push(sym);
            self.scope_stack.push(seg.clone());
            self.active_ns_prefix.push(seg.clone());
            if self.enhanced_graph && i < last_seg {
                let prefix_path = self.active_ns_prefix.join(".");
                if let Some(shared) = self.reopened_ns.exported_types.get(&(cid, prefix_path)) {
                    self.blocked_types.push_shared_local_types(shared.clone());
                    extra_blocked += 1;
                }
            }
        }
        if let Some(body) = find_child(node, &["statement_block"]) {
            let shared_types = if self.enhanced_graph {
                let ns_path = self.active_ns_prefix.join(".");
                self.reopened_ns
                    .exported_types
                    .get(&(cid, ns_path))
                    .cloned()
            } else {
                None
            };
            self.active_direct_ns.push(Some((cid, body.id())));
            self.blocked_types
                .push_local_types_with_shared(body, self.source, shared_types);
            self.push_fn_type_alias_scope_from_blocked();
            self.namespace_depth += 1;
            self.visit_children_with_ctx(body);
            self.namespace_depth -= 1;
            self.pop_fn_type_alias_scope();
            self.blocked_types.pop();
            self.active_direct_ns.pop();
        }
        for _ in 0..extra_blocked {
            self.blocked_types.pop();
        }
        self.active_ns_prefix.truncate(saved_ns_len);
        self.scope_stack.truncate(saved_len);
    }

    fn maybe_emit_default_export_symbol(&mut self, kids: &[Node<'_>]) {
        let mut val_node = None;
        for c in kids {
            if c.is_named() && c.kind() != "comment" {
                val_node = Some(*c);
                break;
            }
        }
        let Some(val) = val_node else {
            return;
        };
        if matches!(
            val.kind(),
            "function_declaration" | "generator_function_declaration"
        ) && find_child(val, &["identifier"]).is_none()
        {
            let parent = self.parent_symbol();
            self.claimed_callables.insert(val.id(), true);
            self.emit_ts_callable_symbol(
                val,
                val,
                "default",
                SymbolType::Function,
                parent,
                true,
                Some("is_default_export"),
            );
            self.walk_ts_callable_body(val, Some("default"));
            return;
        }
        if matches!(
            val.kind(),
            "class_declaration" | "abstract_class_declaration" | "class"
        ) && find_child(val, &["type_identifier", "identifier"]).is_none()
        {
            let parent = self.parent_symbol();
            let full_name = Self::qualify(parent.as_ref(), "default");
            let mut symbol = self.new_symbol("default", SymbolType::Class, Scope::Class, val);
            symbol.parent_symbol = parent;
            symbol.full_name = Some(full_name.clone());
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(val), || self.text(val));
            symbol.is_abstract = has_modifier(val, "abstract");
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("synthetic".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("is_default_export".to_owned(), Value::Bool(true));
            self.claimed_callables.insert(val.id(), true);
            self.declared_containers.insert(full_name, true);
            self.symbols.push(symbol);
            if let Some(body) = find_child(val, &["class_body"]) {
                self.push_type_params(val);
                self.class_owner_stack
                    .push((val.id(), String::new(), "default".to_owned()));
                self.scope_stack.push("default".to_owned());
                self.visit_children_with_ctx(body);
                self.scope_stack.pop();
                self.class_owner_stack.pop();
                self.pop_type_params();
            }
            return;
        }
        if self.extract_default_export_ident(val, 0).is_none() {
            if let Some(callable) = self.unwrap_callable_initializer(val) {
                let parent = self.parent_symbol();
                self.claimed_callables.insert(callable.id(), true);
                self.emit_ts_callable_symbol(
                    val,
                    callable,
                    "default",
                    SymbolType::Function,
                    parent,
                    true,
                    Some("is_default_export"),
                );
                self.walk_ts_callable_body(callable, Some("default"));
            } else if let Some(obj_node) = Self::unwrap_object_expr(val) {
                self.claimed_object_names
                    .insert(obj_node.id(), "default".to_owned());
            }
        }
    }

    fn unwrap_callable_initializer<'n>(&self, mut init: Node<'n>) -> Option<Node<'n>> {
        if self.enhanced_graph {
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
        }
        if matches!(init.kind(), "arrow_function" | "function_expression")
            || (self.enhanced_graph && init.kind() == "generator_function")
        {
            return Some(init);
        }
        if !self.enhanced_graph || init.kind() != "call_expression" {
            return None;
        }
        let callee = children(init).into_iter().next()?;
        let base_callee = callee_leaf_name(self.source, callee)?;
        if !matches!(base_callee, "memo" | "forwardRef" | "useCallback") {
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

    fn is_cjs_root_target(&self, node: Node<'_>) -> bool {
        match node.kind() {
            "identifier" => self.text(node) == "exports",
            "member_expression" => {
                let obj = node.child_by_field_name("object");
                let prop = node.child_by_field_name("property");
                obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "module")
                    && prop.is_some_and(|p| {
                        matches!(p.kind(), "property_identifier" | "identifier")
                            && self.text(p) == "exports"
                    })
            }
            _ => false,
        }
    }

    fn is_cjs_exports_target(&self, mut node: Node<'_>) -> bool {
        loop {
            match node.kind() {
                "identifier" => return self.text(node) == "exports",
                "member_expression" => {
                    let obj = node.child_by_field_name("object");
                    let prop = node.child_by_field_name("property");
                    if obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "module")
                        && prop.is_some_and(|p| {
                            matches!(p.kind(), "property_identifier" | "identifier")
                                && self.text(p) == "exports"
                        })
                    {
                        return true;
                    }
                    let Some(obj) = obj else {
                        return false;
                    };
                    node = obj;
                }
                "subscript_expression" => {
                    let Some(obj) = node
                        .child_by_field_name("object")
                        .or_else(|| children(node).into_iter().next())
                    else {
                        return false;
                    };
                    node = obj;
                }
                _ => return false,
            }
        }
    }

    fn extract_default_export_ident(&self, expr: Node<'_>, depth: usize) -> Option<String> {
        if depth > 4 {
            return None;
        }
        match expr.kind() {
            "identifier" => {
                let s = self.text(expr);
                (!s.is_empty()).then_some(s)
            }
            "function_expression" | "generator_function" | "class" => {
                find_child(expr, &["identifier", "type_identifier"]).and_then(|id| {
                    let s = self.text(id);
                    (!s.is_empty()).then_some(s)
                })
            }
            "parenthesized_expression"
            | "as_expression"
            | "satisfies_expression"
            | "type_assertion"
            | "non_null_expression" => children(expr)
                .into_iter()
                .find(Node::is_named)
                .and_then(|inner| self.extract_default_export_ident(inner, depth + 1)),
            "call_expression" => {
                let callee = expr
                    .child_by_field_name("function")
                    .or_else(|| children(expr).into_iter().find(Node::is_named));
                let is_identity_wrapper = callee.is_some_and(|c| match c.kind() {
                    "identifier" => matches!(self.text(c).as_str(), "memo" | "forwardRef"),
                    "member_expression" => {
                        let obj = c.child_by_field_name("object");
                        let prop = c.child_by_field_name("property");
                        obj.is_some_and(|o| o.kind() == "identifier" && self.text(o) == "React")
                            && prop.is_some_and(|p| {
                                matches!(p.kind(), "property_identifier" | "identifier")
                                    && matches!(self.text(p).as_str(), "memo" | "forwardRef")
                            })
                    }
                    _ => false,
                });
                if is_identity_wrapper
                    && let Some(args) = find_child(expr, &["arguments"])
                    && let Some(first_arg) = children(args).into_iter().find(Node::is_named)
                {
                    return self.extract_default_export_ident(first_arg, depth + 1);
                }
                None
            }
            _ => None,
        }
    }

    fn infer_var_container_types(&self, decl: Node<'_>) -> (Option<String>, Option<String>) {
        if let Some(ann) = find_child(decl, &["type_annotation"]) {
            return (
                super::ts_iterable_element_type(ann, self.source, &self.blocked_types),
                super::ts_map_value_type(ann, self.source, &self.blocked_types),
            );
        }
        let Some(ne) = decl.child_by_field_name("value").and_then(|v| {
            if v.kind() == "new_expression" {
                Some(v)
            } else {
                find_child(v, &["new_expression"])
            }
        }) else {
            return (None, None);
        };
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

    #[allow(clippy::too_many_lines)]
    fn extract_variable_from_declarator(
        &mut self,
        node: Node<'_>,
        kind: Option<&str>,
        is_exported: bool,
    ) {
        if !self.enhanced_graph {
            let Some(identifier) = find_child(node, &["identifier"]) else {
                return;
            };
            let var_name = self.text(identifier);
            let parent_symbol = self.parent_symbol();
            let full_name = Self::qualify(parent_symbol.as_ref(), &var_name);
            if let Some(arrow) = find_child(node, &["arrow_function"]) {
                self.extract_arrow_function(
                    node,
                    arrow,
                    &var_name,
                    &full_name,
                    parent_symbol,
                    is_exported,
                );
                return;
            }
            if self.scope_stack.len() <= 1 {
                let (elem_ty, map_val_ty) = self.infer_var_container_types(node);
                if let Some(ty) = elem_ty {
                    self.exported_iterable_elems
                        .insert(full_name.clone(), ty.clone());
                    self.exported_iterable_elems.insert(var_name.clone(), ty);
                }
                if let Some(ty) = map_val_ty {
                    self.exported_map_values
                        .insert(full_name.clone(), ty.clone());
                    self.exported_map_values.insert(var_name.clone(), ty);
                }
            }
            let var_type = annotation_text(self.source, node);
            if find_child(node, &["type_annotation"]).is_some_and(|ann| {
                super::ts_single_named_type(
                    ann,
                    self.source,
                    &super::TsBlockedTypeScopes::default(),
                )
                .as_deref()
                    == Some(var_name.as_str())
            }) {
                self.self_typed_interface_consts
                    .insert(full_name.clone(), true);
            }
            let symbol_type = if kind == Some("const") {
                SymbolType::Constant
            } else {
                SymbolType::Variable
            };
            let scope = if truthy(parent_symbol.as_ref()) {
                Scope::Class
            } else {
                Scope::Global
            };
            let mut symbol = self.new_symbol(&var_name, symbol_type, scope, node);
            symbol.parent_symbol = parent_symbol;
            symbol.full_name = Some(full_name);
            symbol.return_type = var_type;
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
            symbol.metadata.insert("kind".to_owned(), json!(kind));
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(is_exported));
            self.symbols.push(symbol);
            return;
        }
        let Some(lhs) = node.child_by_field_name("name") else {
            return;
        };
        let parent_symbol = self.parent_symbol();
        if lhs.kind() == "identifier" {
            let var_name = self.text(lhs);
            let full_name = Self::qualify(parent_symbol.as_ref(), &var_name);
            for child in children(node) {
                if let Some(callable) = self.unwrap_callable_initializer(child) {
                    self.extract_arrow_function(
                        node,
                        callable,
                        &var_name,
                        &full_name,
                        parent_symbol,
                        is_exported,
                    );
                    return;
                }
            }
            if self.scope_stack.len() <= 1 {
                let (elem_ty, map_val_ty) = self.infer_var_container_types(node);
                if let Some(ty) = elem_ty {
                    self.exported_iterable_elems
                        .insert(full_name.clone(), ty.clone());
                    self.exported_iterable_elems.insert(var_name.clone(), ty);
                }
                if let Some(ty) = map_val_ty {
                    self.exported_map_values
                        .insert(full_name.clone(), ty.clone());
                    self.exported_map_values.insert(var_name.clone(), ty);
                }
            }
            let var_type = annotation_text(self.source, node);
            if find_child(node, &["type_annotation"]).is_some_and(|ann| {
                super::ts_single_named_type(
                    ann,
                    self.source,
                    &super::TsBlockedTypeScopes::default(),
                )
                .as_deref()
                    == Some(var_name.as_str())
            }) {
                self.self_typed_interface_consts
                    .insert(full_name.clone(), true);
            }
            let symbol_type = if kind == Some("const") {
                SymbolType::Constant
            } else {
                SymbolType::Variable
            };
            let scope = if truthy(parent_symbol.as_ref()) {
                Scope::Class
            } else {
                Scope::Global
            };
            let mut symbol = self.new_symbol(&var_name, symbol_type, scope, node);
            self.record_direct_ns_member(&var_name, &full_name, is_exported, false, true);
            symbol.parent_symbol = parent_symbol;
            symbol.full_name = Some(full_name);
            symbol.return_type = var_type;
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
            symbol.metadata.insert("kind".to_owned(), json!(kind));
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(is_exported));
            self.symbols.push(symbol);
            return;
        }
        let mut bound = Vec::new();
        self.collect_ts_pattern_idents(lhs, &mut bound);
        let symbol_type = if kind == Some("const") {
            SymbolType::Constant
        } else {
            SymbolType::Variable
        };
        let scope = if truthy(parent_symbol.as_ref()) {
            Scope::Class
        } else {
            Scope::Global
        };
        for var_name in bound {
            let full_name = Self::qualify(parent_symbol.as_ref(), &var_name);
            self.record_direct_ns_member(&var_name, &full_name, is_exported, false, true);
            let mut symbol = self.new_symbol(&var_name, symbol_type, scope, node);
            symbol.parent_symbol.clone_from(&parent_symbol);
            symbol.full_name = Some(full_name);
            symbol.source_text =
                limits::kept_text(crate::visit_support::byte_len(node), || self.text(node));
            symbol.metadata.insert("kind".to_owned(), json!(kind));
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(is_exported));
            self.symbols.push(symbol);
        }
    }

    fn resolve_decl_arrow_return(
        &self,
        declarator: Node<'_>,
        arrow: Node<'_>,
    ) -> Option<(Option<String>, Option<String>)> {
        if !self.enhanced_graph || find_child(arrow, &["type_annotation"]).is_some() {
            return None;
        }
        let ann = find_child(declarator, &["type_annotation"])?;
        let direct = super::ts_function_type_return(ann, self.source, &self.blocked_types);
        if direct.0.is_some() || direct.1.is_some() {
            return Some(direct);
        }
        let empty = super::TsBlockedTypeScopes::default();
        super::ts_single_named_type(ann, self.source, &empty)
            .filter(|n| !self.blocked_types.is_type_param_or_poisoned(n))
            .and_then(|alias_name| {
                self.fn_type_aliases
                    .get(&alias_name)
                    .filter(|(_, d)| !self.blocked_types.is_blocked_above(&alias_name, *d))
                    .map(|(ret, _)| ret.clone())
            })
    }

    /// `const f = (...) => ...`: a `function` symbol spanning the declarator.
    /// No `parameter` symbols; a `React.FC<Props>` annotation supplies the
    /// parameter types when the arrow has no parenthesised parameters.
    fn extract_arrow_function(
        &mut self,
        declarator: Node<'_>,
        arrow: Node<'_>,
        name: &str,
        full_name: &str,
        parent_symbol: Option<String>,
        is_exported: bool,
    ) {
        let mut return_type = None;
        let mut react_prop_types = Vec::new();
        if let Some(t) =
            find_child(declarator, &["type_annotation"]).and_then(first_type_in_annotation)
        {
            return_type = Some(self.text(t));
            react_prop_types = self.react_fc_prop_types(t);
        }
        let mut parameters = self.function_parameters(arrow);
        if parameters.is_empty() && !react_prop_types.is_empty() {
            parameters = react_prop_types;
        }
        let decl_fn_ret = self.resolve_decl_arrow_return(declarator, arrow);
        self.push_type_params(arrow);
        if let Some((fn_sync, fn_await)) = decl_fn_ret {
            self.record_return_pair(full_name, fn_sync, fn_await);
        } else {
            self.record_return_type(full_name, arrow);
        }
        let is_namespace_member =
            self.enhanced_graph && self.namespace_depth > 0 && self.fn_body_depth == 0;
        let sym_type = if is_namespace_member {
            SymbolType::Method
        } else {
            SymbolType::Function
        };
        let mut symbol = self.new_symbol(name, sym_type, Scope::Function, declarator);
        symbol.parent_symbol = parent_symbol;
        symbol.full_name = Some(full_name.to_owned());
        symbol.return_type = return_type;
        symbol.parameter_types = parameter_types(&parameters);
        symbol.source_text = limits::kept_text(crate::visit_support::byte_len(declarator), || {
            self.text(declarator)
        });
        symbol.is_async = has_modifier(arrow, "async");
        if is_exported {
            symbol
                .metadata
                .insert("is_exported".to_owned(), Value::Bool(true));
        }
        if self.tsx_mode && children(arrow).into_iter().any(contains_jsx) {
            symbol
                .metadata
                .insert("is_react_component".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("component_type".to_owned(), json!("functional"));
        }
        let fallback = symbol.range;
        if self.enhanced_graph {
            self.declared_containers.insert(full_name.to_owned(), true);
        }
        self.record_direct_ns_member(name, full_name, is_exported, false, true);
        self.symbols.push(symbol);
        if self.enhanced_graph {
            self.active_direct_ns.push(None);
            self.scope_stack.push(name.to_owned());
            self.in_non_top_ctx += 1;
            self.fn_body_depth += 1;
            if let Some(body) = find_child(arrow, &["statement_block"]) {
                self.visit_children_with_ctx(body);
            } else {
                self.parent_kinds
                    .push((SymParentKind::from_kind(arrow.kind()), false));
                self.stmt_containers.push(arrow.id());
                for child in children(arrow) {
                    if !matches!(
                        child.kind(),
                        "formal_parameters"
                            | "=>"
                            | "async"
                            | "type_annotation"
                            | "type_parameters"
                    ) {
                        self.visit(child);
                    }
                }
                self.stmt_containers.pop();
                self.parent_kinds.pop();
            }
            self.fn_body_depth -= 1;
            self.in_non_top_ctx -= 1;
            self.scope_stack.pop();
            self.active_direct_ns.pop();
        }
        self.pop_type_params();
        let _ = fallback;
    }

    /// `_extract_react_fc_prop_types`: the props of `React.FC<...>`.
    fn react_fc_prop_types(&self, type_node: Node<'_>) -> Vec<Param> {
        if type_node.kind() != "generic_type" {
            return Vec::new();
        }
        let is_fc = if self.enhanced_graph {
            children(type_node)
                .into_iter()
                .any(|child| match child.kind() {
                    "type_identifier" | "identifier" => matches!(
                        self.text(child).as_str(),
                        "FC" | "FunctionComponent" | "VFC" | "StatelessComponent"
                    ),
                    "nested_type_identifier" | "member_expression" => children(child)
                        .into_iter()
                        .rfind(|c| {
                            matches!(
                                c.kind(),
                                "type_identifier" | "property_identifier" | "identifier"
                            )
                        })
                        .is_some_and(|leaf| {
                            matches!(
                                self.text(leaf).as_str(),
                                "FC" | "FunctionComponent" | "VFC" | "StatelessComponent"
                            )
                        }),
                    _ => false,
                })
        } else {
            children(type_node)
                .into_iter()
                .find_map(|child| {
                    matches!(
                        child.kind(),
                        "type_identifier" | "member_expression" | "nested_type_identifier"
                    )
                    .then(|| self.text(child))
                    .filter(|t| t.contains("FC") || t.contains("FunctionComponent"))
                })
                .is_some()
        };
        if !is_fc {
            return Vec::new();
        }
        let Some(arguments) = find_child(type_node, &["type_arguments"]) else {
            return Vec::new();
        };
        let Some(first) = find_child(
            arguments,
            &["object_type", "type_identifier", "type_reference"],
        ) else {
            return Vec::new();
        };
        if first.kind() != "object_type" {
            return vec![Param {
                name: "props".to_owned(),
                ty: Some(self.text(first)),
                range: None,
            }];
        }
        children(first)
            .into_iter()
            .filter(|c| c.kind() == "property_signature")
            .filter_map(|prop| {
                let name = self.text(find_child(prop, &["property_identifier"])?);
                let ty = annotation_text(self.source, prop).filter(|t| !t.is_empty())?;
                Some(Param {
                    name,
                    ty: Some(ty),
                    range: None,
                })
            })
            .collect()
    }

    fn emit_import_relationship(
        &mut self,
        node: Node<'_>,
        source_module: &str,
        imported_name: &str,
        local_name: &str,
        import_kind: &str,
    ) {
        let mut rel = Relationship::new(
            self.stem.clone(),
            format!("{source_module}::{local_name}"),
            RelationshipType::Imports,
            self.file_path,
        );
        rel.source_range = Some(range(node));
        rel.annotations.insert(
            "import_type".to_owned(),
            json!(if self.enhanced_graph {
                import_kind
            } else {
                "named"
            }),
        );
        rel.annotations
            .insert("source_module".to_owned(), json!(source_module));
        rel.annotations.insert(
            "imported_name".to_owned(),
            json!(if !self.enhanced_graph && import_kind == "default" {
                local_name
            } else {
                imported_name
            }),
        );
        if self.enhanced_graph {
            rel.annotations
                .insert("local_name".to_owned(), json!(local_name));
        }
        self.relationships.push(rel);
    }

    fn visit_import_require(&mut self, node: Node<'_>, req: Node<'_>) {
        let Some(id) = find_child(req, &["identifier"]) else {
            return;
        };
        let Some(src_node) = req
            .child_by_field_name("source")
            .or_else(|| find_child(req, &["string"]))
        else {
            return;
        };
        let Some(frag) = crate::visit_support::single_unquoted_string_fragment(src_node) else {
            return;
        };
        let source_module = self.text(frag);
        let local_name = self.text(id);
        if source_module.is_empty() || local_name.is_empty() {
            return;
        }
        self.emit_import_relationship(node, &source_module, &local_name, &local_name, "namespace");
    }

    fn emit_side_effect_import(&mut self, node: Node<'_>, source_module: &str) {
        if self.enhanced_graph && !source_module.is_empty() {
            let mut rel = Relationship::new(
                self.stem.clone(),
                source_module.to_owned(),
                RelationshipType::Imports,
                self.file_path,
            );
            rel.source_range = Some(range(node));
            rel.annotations
                .insert("import_type".to_owned(), json!("side_effect"));
            rel.annotations
                .insert("source_module".to_owned(), json!(source_module));
            self.relationships.push(rel);
        }
    }

    fn visit_import(&mut self, node: Node<'_>) {
        if self.enhanced_graph
            && let Some(req) = find_child(node, &["import_require_clause"])
        {
            self.visit_import_require(node, req);
            return;
        }
        let Some(source_node) = find_child(node, &["string"]) else {
            return;
        };
        let raw = self.text(source_node);
        let source_module = raw.trim_matches('"').trim_matches('\'').to_owned();
        let Some(clause) = find_child(node, &["import_clause"]) else {
            self.emit_side_effect_import(node, &source_module);
            return;
        };
        let mut imported: Vec<(String, String, &'static str)> = Vec::new();
        if let Some(named) = find_child(clause, &["named_imports"]) {
            for spec in children(named) {
                if spec.kind() == "import_specifier" {
                    let ids: Vec<(String, bool)> = if self.enhanced_graph {
                        children(spec)
                            .into_iter()
                            .filter(|c| matches!(c.kind(), "identifier" | "default" | "string"))
                            .map(|c| {
                                let raw = self.text(c);
                                let text = if c.kind() == "string" {
                                    raw.trim_matches('"').trim_matches('\'').to_owned()
                                } else {
                                    raw
                                };
                                (text, c.kind() == "default")
                            })
                            .collect()
                    } else {
                        children(spec)
                            .into_iter()
                            .filter(|c| c.kind() == "identifier")
                            .map(|c| (self.text(c), false))
                            .collect()
                    };
                    if self.enhanced_graph && ids.len() >= 2 {
                        let (orig, is_def_kw) = &ids[0];
                        let local = &ids[1].0;
                        let is_default = *is_def_kw || orig == "default";
                        imported.push((
                            if is_default {
                                "default".to_owned()
                            } else {
                                orig.clone()
                            },
                            local.clone(),
                            if is_default { "default" } else { "named" },
                        ));
                    } else if let Some((first, is_def_kw)) = ids.into_iter().next() {
                        let is_default = self.enhanced_graph && (is_def_kw || first == "default");
                        imported.push((
                            first.clone(),
                            first,
                            if is_default { "default" } else { "named" },
                        ));
                    }
                }
            }
        }
        if let Some(id) =
            find_child(clause, &["namespace_import"]).and_then(|ns| find_child(ns, &["identifier"]))
        {
            let name = self.text(id);
            imported.push((name.clone(), name, "namespace"));
        }
        if let Some(id) = find_child(clause, &["identifier"]) {
            let name = self.text(id);
            imported.push(("default".to_owned(), name, "default"));
        }
        for (imported_name, local_name, import_kind) in imported {
            self.emit_import_relationship(
                node,
                &source_module,
                &imported_name,
                &local_name,
                import_kind,
            );
        }
    }

    #[allow(clippy::too_many_lines)]
    fn visit_export(&mut self, node: Node<'_>) {
        let kids = children(node);
        if node.has_error() || kids.iter().any(|c| c.kind() == "ERROR") {
            self.exports_complete = false;
        }
        let source_module = find_child(node, &["string"]).map(|s| {
            let raw = self.text(s);
            raw.trim_matches('"').trim_matches('\'').to_owned()
        });
        if let Some(export_clause) = find_child(node, &["export_clause"]) {
            for spec in children(export_clause) {
                if spec.kind() != "export_specifier" {
                    continue;
                }
                let ids: Vec<String> = children(spec)
                    .into_iter()
                    .filter(|c| matches!(c.kind(), "identifier" | "default" | "string"))
                    .map(|c| {
                        let raw = self.text(c);
                        if c.kind() == "string" {
                            raw.trim_matches('"').trim_matches('\'').to_owned()
                        } else {
                            raw
                        }
                    })
                    .filter(|s| !s.is_empty())
                    .collect();
                let Some(local_name) = ids.first().cloned() else {
                    continue;
                };
                let exported_name = ids.get(1).cloned().unwrap_or_else(|| local_name.clone());
                let mut rel = Relationship::new(
                    self.stem.clone(),
                    exported_name.clone(),
                    RelationshipType::Exports,
                    self.file_path,
                );
                rel.source_range = Some(range(spec));
                rel.annotations
                    .insert("exported_name".to_owned(), json!(exported_name));
                rel.annotations
                    .insert("local_name".to_owned(), json!(local_name));
                if let Some(src_mod) = source_module.as_ref() {
                    rel.annotations
                        .insert("source_module".to_owned(), json!(src_mod));
                }
                self.relationships.push(rel);
            }
            return;
        }
        if let Some(ns) = find_child(node, &["namespace_export"])
            && let Some(ref src_mod) = source_module
            && let Some(alias) = children(ns)
                .into_iter()
                .find(|c| matches!(c.kind(), "identifier" | "property_identifier" | "string"))
        {
            let exported_name = self
                .text(alias)
                .trim_matches('"')
                .trim_matches('\'')
                .to_owned();
            if !exported_name.is_empty() {
                let mut rel = Relationship::new(
                    self.stem.clone(),
                    exported_name.clone(),
                    RelationshipType::Exports,
                    self.file_path,
                );
                rel.source_range = Some(range(node));
                rel.annotations
                    .insert("exported_name".to_owned(), json!(exported_name));
                rel.annotations
                    .insert("is_namespace_reexport".to_owned(), Value::Bool(true));
                rel.annotations
                    .insert("source_module".to_owned(), json!(src_mod));
                self.relationships.push(rel);
                return;
            }
        }
        if kids.iter().any(|c| c.kind() == "*")
            && let Some(src_mod) = source_module
        {
            let mut rel = Relationship::new(
                self.stem.clone(),
                format!("{src_mod}::*"),
                RelationshipType::Exports,
                self.file_path,
            );
            rel.source_range = Some(range(node));
            rel.annotations
                .insert("is_wildcard".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("source_module".to_owned(), json!(src_mod));
            self.relationships.push(rel);
            return;
        }
        if has_child(node, "default") {
            let decl_name = kids.iter().find_map(|c| match c.kind() {
                "function_declaration" | "generator_function_declaration" => {
                    find_child(*c, &["identifier"]).map(|id| self.text(id))
                }
                "class_declaration" | "abstract_class_declaration" | "interface_declaration" => {
                    find_child(*c, &["type_identifier", "identifier"]).map(|id| self.text(id))
                }
                _ => None,
            });
            let local_name = decl_name
                .or_else(|| find_child(node, &["identifier"]).map(|id| self.text(id)))
                .or_else(|| {
                    kids.iter()
                        .find(|c| {
                            c.is_named()
                                && !matches!(
                                    c.kind(),
                                    "comment" | "export_clause" | "namespace_export" | "string"
                                )
                        })
                        .and_then(|expr| self.extract_default_export_ident(*expr, 0))
                })
                .unwrap_or_else(|| "default".to_owned());
            let mut rel = Relationship::new(
                self.stem.clone(),
                "default".to_owned(),
                RelationshipType::Exports,
                self.file_path,
            );
            rel.source_range = Some(range(node));
            rel.annotations
                .insert("exported_name".to_owned(), json!("default"));
            rel.annotations
                .insert("local_name".to_owned(), json!(local_name));
            self.relationships.push(rel);
            self.maybe_emit_default_export_symbol(&kids);
            return;
        }
        let recognized_decl = kids.iter().any(|c| {
            matches!(
                c.kind(),
                "class_declaration"
                    | "abstract_class_declaration"
                    | "interface_declaration"
                    | "type_alias_declaration"
                    | "enum_declaration"
                    | "function_declaration"
                    | "generator_function_declaration"
                    | "lexical_declaration"
                    | "variable_declaration"
                    | "ambient_declaration"
                    | "internal_module"
                    | "module"
            )
        });
        if !recognized_decl {
            self.exports_complete = false;
        }
    }

    fn visit_decorator(&mut self, node: Node<'_>) {
        let identifier = match find_child(node, &["call_expression"]) {
            Some(call) => find_child(call, &["identifier"]),
            None => find_child(node, &["identifier"]),
        };
        if let Some(identifier) = identifier {
            let name = self.text(identifier);
            if !name.is_empty() {
                let r = range(node);
                self.current_decorators.push(json!({
                    "name": name,
                    "range": {
                        "start": {"line": r.start.line, "column": r.start.column},
                        "end": {"line": r.end.line, "column": r.end.column},
                    },
                }));
            }
        }
    }

    /// `_get_access_modifier`.
    fn access_modifier(&self, node: Node<'_>) -> Option<String> {
        for child in children(node) {
            match child.kind() {
                kind @ ("public" | "private" | "protected") => return Some(kind.to_owned()),
                "accessibility_modifier" => return Some(self.text(child)),
                _ => {}
            }
        }
        None
    }

    /// `_extract_generic_parameters`.
    fn generic_parameters(&self, node: Node<'_>) -> Vec<String> {
        let Some(params) = find_child(node, &["type_parameters"]) else {
            return Vec::new();
        };
        children(params)
            .into_iter()
            .filter(|c| c.kind() == "type_parameter")
            .filter_map(|c| find_child(c, &["type_identifier"]))
            .map(|n| self.text(n))
            .collect()
    }

    /// `_parse_class_heritage`: one `extends` target, then every distinct
    /// `implements` target.
    fn class_heritage(&self, heritage: Node<'_>) -> (Vec<String>, Vec<String>) {
        let mut extends_types = Vec::new();
        let mut implements_types: Vec<String> = Vec::new();
        for child in children(heritage) {
            match child.kind() {
                "extends_clause" => {
                    if self.enhanced_graph {
                        let target = child.child_by_field_name("value").or_else(|| {
                            find_child(
                                child,
                                &[
                                    "identifier",
                                    "type_identifier",
                                    "generic_type",
                                    "member_expression",
                                    "nested_type_identifier",
                                    "instantiation_expression",
                                    "non_null_expression",
                                    "parenthesized_expression",
                                ],
                            )
                        });
                        if let Some(t) = target
                            && let Some(name) = qualified_heritage_name(self.source, t)
                        {
                            extends_types.push(name);
                        }
                    } else if let Some(t) = find_child(
                        child,
                        &[
                            "identifier",
                            "type_identifier",
                            "generic_type",
                            "member_expression",
                        ],
                    ) {
                        extends_types.push(self.text(t));
                    }
                }
                "implements_clause" => {
                    for sub in children(child) {
                        if matches!(
                            sub.kind(),
                            "type_identifier"
                                | "identifier"
                                | "generic_type"
                                | "nested_type_identifier"
                        ) {
                            let t = if self.enhanced_graph {
                                qualified_heritage_name(self.source, sub).unwrap_or_default()
                            } else if sub.kind() == "nested_type_identifier" {
                                continue;
                            } else {
                                self.text(sub)
                            };
                            if !t.is_empty() && !implements_types.contains(&t) && t != "implements"
                            {
                                implements_types.push(t);
                            }
                        }
                    }
                }
                _ => {}
            }
        }
        (extends_types, implements_types)
    }

    /// `_extract_interface_extends`.
    fn interface_extends(&self, node: Node<'_>) -> Vec<String> {
        let clause = find_child(node, &["extends_type_clause"])
            .or_else(|| find_child(node, &["extends_clause"]));
        clause
            .map(|clause| {
                children(clause)
                    .into_iter()
                    .filter(|c| {
                        matches!(c.kind(), "type_identifier" | "generic_type")
                            || (self.enhanced_graph && c.kind() == "nested_type_identifier")
                    })
                    .filter_map(|c| {
                        if self.enhanced_graph {
                            qualified_heritage_name(self.source, c)
                        } else {
                            Some(self.text(c))
                        }
                    })
                    .collect()
            })
            .unwrap_or_default()
    }

    /// `_extract_function_parameters`: named parameters only — a
    /// destructured, rest or `this` parameter has no `identifier` child.
    fn function_parameters(&self, node: Node<'_>) -> Vec<Param> {
        let Some(formal) = find_child(node, &["formal_parameters"]) else {
            return Vec::new();
        };
        children(formal)
            .into_iter()
            .filter(|c| matches!(c.kind(), "required_parameter" | "optional_parameter"))
            .filter_map(|param| {
                let identifier = find_child(param, &["identifier"])?;
                Some(Param {
                    name: self.text(identifier),
                    ty: annotation_text(self.source, param),
                    range: Some(range(param)),
                })
            })
            .collect()
    }
}

/// `[p['type'] for p in parameters if p.get('type')]`.
fn parameter_types(parameters: &[Param]) -> Vec<String> {
    parameters
        .iter()
        .filter_map(|p| p.ty.clone().filter(|t| !t.is_empty()))
        .collect()
}

/// `bool(value)` for an optional string.
fn truthy(value: Option<&String>) -> bool {
    value.is_some_and(|v| !v.is_empty())
}

/// `_has_modifier`: a direct child of that kind.
pub(super) fn has_modifier(node: Node<'_>, modifier: &str) -> bool {
    has_child(node, modifier)
}

fn ts_type_ann_has_nullish(node: Node<'_>, source: &Source) -> bool {
    match node.kind() {
        "optional_type" => true,
        "predefined_type" | "identifier" => {
            matches!(text(source, node), "null" | "undefined")
        }
        "literal_type" => children(node).into_iter().any(|c| {
            matches!(c.kind(), "null" | "undefined")
                || matches!(text(source, c), "null" | "undefined")
        }),
        "type_annotation" | "union_type" | "parenthesized_type" => children(node)
            .into_iter()
            .any(|c| ts_type_ann_has_nullish(c, source)),
        _ => false,
    }
}

fn unwrap_heritage_wrapper(node: Node<'_>) -> Option<Node<'_>> {
    node.child_by_field_name("function").or_else(|| {
        let mut cursor = node.walk();
        node.named_children(&mut cursor)
            .find(|c| c.kind() != "type_arguments")
    })
}

fn qualified_heritage_name(source: &Source, node: Node<'_>) -> Option<String> {
    match node.kind() {
        "identifier" | "type_identifier" | "property_identifier" => {
            Some(text(source, node).to_owned())
        }
        "member_expression" => {
            let prop = node
                .child_by_field_name("property")
                .or_else(|| callee_leaf_name(source, node).map(|_| node))?;
            if let Some(obj) = node.child_by_field_name("object")
                && let Some(lhs) = qualified_heritage_name(source, obj)
                && let Some(rhs) = callee_leaf_name(source, node)
            {
                return Some(format!("{lhs}.{rhs}"));
            }
            if prop.id() == node.id() {
                callee_leaf_name(source, node).map(str::to_owned)
            } else {
                qualified_heritage_name(source, prop)
            }
        }
        "nested_type_identifier" | "nested_identifier" => {
            let mut cursor = node.walk();
            let parts: Vec<String> = node
                .named_children(&mut cursor)
                .filter_map(|c| qualified_heritage_name(source, c))
                .collect();
            (!parts.is_empty()).then(|| parts.join("."))
        }
        "generic_type" => node
            .child_by_field_name("name")
            .or_else(|| {
                find_child(
                    node,
                    &[
                        "type_identifier",
                        "identifier",
                        "nested_type_identifier",
                        "member_expression",
                    ],
                )
            })
            .and_then(|n| qualified_heritage_name(source, n)),
        "instantiation_expression" | "non_null_expression" | "parenthesized_expression" => {
            unwrap_heritage_wrapper(node).and_then(|n| qualified_heritage_name(source, n))
        }
        _ => None,
    }
}

fn extends_leaf_name<'s>(source: &'s Source, node: Node<'_>) -> Option<&'s str> {
    match node.kind() {
        "identifier" | "type_identifier" | "property_identifier" => Some(text(source, node)),
        "member_expression" => callee_leaf_name(source, node),
        "nested_type_identifier" => node
            .child_by_field_name("name")
            .or_else(|| {
                let mut cursor = node.walk();
                node.named_children(&mut cursor).last()
            })
            .and_then(|n| extends_leaf_name(source, n)),
        "generic_type" => node
            .child_by_field_name("name")
            .or_else(|| {
                find_child(
                    node,
                    &[
                        "type_identifier",
                        "identifier",
                        "nested_type_identifier",
                        "member_expression",
                    ],
                )
            })
            .and_then(|n| extends_leaf_name(source, n)),
        "instantiation_expression" | "non_null_expression" | "parenthesized_expression" => {
            unwrap_heritage_wrapper(node).and_then(|n| extends_leaf_name(source, n))
        }
        _ => None,
    }
}

fn is_react_class_heritage(source: &Source, heritage: Node<'_>) -> bool {
    let Some(extends) = find_child(heritage, &["extends_clause"]) else {
        return false;
    };
    let target = extends.child_by_field_name("value").or_else(|| {
        find_child(
            extends,
            &[
                "identifier",
                "type_identifier",
                "generic_type",
                "member_expression",
                "nested_type_identifier",
                "instantiation_expression",
                "non_null_expression",
                "parenthesized_expression",
            ],
        )
    });
    target
        .and_then(|t| extends_leaf_name(source, t))
        .is_some_and(|leaf| matches!(leaf, "Component" | "PureComponent"))
}

pub(super) fn sanitize_module_segment(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    let mut prev_sep = false;
    for &b in AsRef::<[u8]>::as_ref(raw) {
        if b.is_ascii_alphanumeric() || matches!(b, b'_' | b'$' | b'@') {
            out.push(char::from(b));
            prev_sep = false;
        } else if !prev_sep && !out.is_empty() {
            out.push('_');
            prev_sep = true;
        }
    }
    while let Some(c) = out.pop() {
        if c != '_' {
            out.push(c);
            break;
        }
    }
    out
}

pub(super) fn collect_nested_ident_parts(source: &Source, node: Node<'_>, out: &mut Vec<String>) {
    match node.kind() {
        "identifier" | "type_identifier" | "property_identifier" => {
            let s = text(source, node);
            if !s.is_empty() {
                out.push(s.to_owned());
            }
        }
        "nested_identifier" | "member_expression" => {
            for ch in children(node) {
                collect_nested_ident_parts(source, ch, out);
            }
        }
        _ => {}
    }
}

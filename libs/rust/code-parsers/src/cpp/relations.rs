//! Pass two over a file: the Python `CppEnhancedParser.RelationshipExtractor`.
//!
//! It runs on pass one's symbols BEFORE their names are normalised, so
//! every lookup here uses `::` names, as Python's does.
//!
//! Python quirks kept on purpose (each marked below), among them: a
//! `field_declaration`'s children are visited twice (its visitor visits
//! them and the dispatcher does again; `validate_result` later drops the
//! repeats), a top-level `declaration` is not entered at all, an
//! out-of-class definition's symbol is looked up WITHOUT the enclosing
//! namespaces (so it may resolve by bare name to another symbol), and
//! `#include` edges start at the file PATH (so `validate_result` drops them
//! unless they sit inside a function).

use super::names::{
    TYPE_KINDS, children, clean_cpp_dot_type, collect_qualified_clean, deref_cpp_arrow_type,
    extract_cpp_sequence_element_type, find, find_any, is_cpp_type_trait_metafunction, is_keyword,
    is_pointer_ref_or_array_type, is_primitive_or_keyword, is_raw_pointer_or_array_type,
    is_std_any, is_std_qualified, is_std_short, is_std_unqualified, normalize_cpp_operator_name,
    qualified_parts_from_node, starts_upper,
};
use super::preproc::MacroTable;
use super::source::Source;
use super::symbols::{include_path, template_param_name};
use crate::model::{Relationship, RelationshipType, Symbol, SymbolType};
use indexmap::IndexMap;
use serde_json::{Map, Value, json};
use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

/// Kinds whose visitor handled (or deliberately skipped) the children.
const NO_RECURSE: &[&str] = &[
    "class_specifier",
    "struct_specifier",
    "namespace_definition",
    "declaration",
    "function_definition",
    "translation_unit",
    "template_instantiation",
    "template_declaration",
];

/// Maximum `using` / `typedef` alias hops followed when resolving receiver types.
pub(super) const MAX_CPP_ALIAS_HOPS: usize = 8;

/// Cached local variable types and call-initializer callees per function body node id.
type LocalDeclsCache = (usize, HashMap<String, String>, HashMap<String, String>);

#[allow(
    clippy::too_many_arguments,
    reason = "internal pass entry carrying optional macro table and namespace spans"
)]
pub(super) fn extract_with(
    root: Node<'_>,
    source: &Source,
    file_path: &str,
    stem: &str,
    symbols: &[Symbol],
    enhanced_graph: bool,
    macro_table: Option<&MacroTable>,
    ns_spans: &[(usize, usize, Vec<String>)],
) -> Vec<Relationship> {
    let mut by_name: HashMap<&str, Vec<usize>> = HashMap::new();
    let mut by_full: IndexMap<&str, Vec<usize>> = IndexMap::new();
    let mut by_range: HashMap<(u32, u32, u32, u32), usize> = HashMap::new();
    let mut aliases: HashMap<String, String> = HashMap::new();
    let mut class_fields: HashMap<(String, String), String> = HashMap::new();
    for (index, symbol) in symbols.iter().enumerate() {
        by_name.entry(symbol.name.as_str()).or_default().push(index);
        if let Some(full) = symbol.full_name.as_deref().filter(|f| !f.is_empty()) {
            by_full.entry(full).or_default().push(index);
        }
        if enhanced_graph {
            if matches!(
                symbol.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            ) {
                let loc = &symbol.range;
                by_range
                    .entry((
                        loc.start.line,
                        loc.start.column,
                        loc.end.line,
                        loc.end.column,
                    ))
                    .or_insert(index);
            }
            if symbol.symbol_type == SymbolType::TypeAlias
                && let Some(target) = symbol.return_type.as_deref()
            {
                let trimmed_t = target.trim().to_owned();
                let clean_t = clean_cpp_dot_type(&trimmed_t);
                if !clean_t.is_empty() && !is_cpp_type_trait_metafunction(&clean_t) {
                    aliases.entry(symbol.name.clone()).or_insert(trimmed_t);
                }
            } else if symbol.symbol_type == SymbolType::Field
                && let Some(parent) = symbol.parent_symbol.as_deref()
                && let Some(ft) = symbol.return_type.as_deref()
            {
                let trimmed_ft = ft.trim().to_owned();
                let clean_ft = clean_cpp_dot_type(&trimmed_ft);
                let owner = parent.rsplit("::").next().unwrap_or(parent);
                if !clean_ft.is_empty() && !owner.is_empty() {
                    class_fields.insert((owner.to_owned(), symbol.name.clone()), trimmed_ft);
                }
            }
        }
    }
    let mut extractor = Extractor {
        source,
        file_path,
        stem,
        enhanced_graph,
        macro_table,
        ns_spans,
        symbols,
        by_name,
        by_full,
        by_range,
        aliases,
        class_fields,
        relationships: Vec::new(),
        scope_stack: Vec::new(),
        scope_offsets: Vec::new(),
        class_scope_stack: Vec::new(),
        current: None,
        current_function: None,
        template_params: Vec::new(),
        in_base_clause: false,
        in_friend_decl: false,
        suppressed_macro_calls: HashSet::new(),
        local_types: RefCell::new(None),
    };
    extractor.visit(root, None);
    extractor.relationships
}

struct Extractor<'a, 't> {
    source: &'a Source,
    file_path: &'a str,
    stem: &'a str,
    enhanced_graph: bool,
    macro_table: Option<&'a MacroTable>,
    ns_spans: &'a [(usize, usize, Vec<String>)],
    symbols: &'a [Symbol],
    by_name: HashMap<&'a str, Vec<usize>>,
    /// Insertion-ordered: `defines` edges follow the first appearance of
    /// each full name.
    by_full: IndexMap<&'a str, Vec<usize>>,
    by_range: HashMap<(u32, u32, u32, u32), usize>,
    aliases: HashMap<String, String>,
    class_fields: HashMap<(String, String), String>,
    relationships: Vec<Relationship>,
    scope_stack: Vec<String>,
    scope_offsets: Vec<usize>,
    class_scope_stack: Vec<String>,
    /// `current_symbol`: the symbol whose body is being walked.
    current: Option<usize>,
    /// `current_function_node`.
    current_function: Option<Node<'t>>,
    template_params: Vec<String>,
    /// Whether the nearest `class_specifier`, `struct_specifier`,
    /// `function_definition` or `translation_unit` above the visited node is
    /// reached through a `base_class_clause` (Python climbs the parents).
    in_base_clause: bool,
    in_friend_decl: bool,
    suppressed_macro_calls: HashSet<usize>,
    /// The local declarations of one function (by node id): concrete types and call-init callees.
    local_types: RefCell<Option<LocalDeclsCache>>,
}

impl<'t> Extractor<'_, 't> {
    fn text(&self, node: Node<'_>) -> String {
        self.source.text(node).to_owned()
    }

    fn push_scope(&mut self, name: String, byte_pos: usize) {
        self.scope_stack.push(name);
        self.scope_offsets.push(byte_pos);
    }

    fn pop_scope(&mut self) {
        self.scope_stack.pop();
        self.scope_offsets.pop();
    }

    fn effective_scope_at(&self, byte_pos: usize, skip_trailing_classes: usize) -> Vec<String> {
        let base_len = self
            .scope_stack
            .len()
            .saturating_sub(skip_trailing_classes)
            .max(usize::from(!self.scope_stack.is_empty()));
        if !self.enhanced_graph || self.ns_spans.is_empty() || self.scope_stack.is_empty() {
            return self.scope_stack[..base_len].to_vec();
        }
        let mut out = Vec::with_capacity(base_len + 4);
        out.push(self.scope_stack[0].clone());
        let mut entries: Vec<(usize, usize, Vec<String>)> = Vec::new();
        for (idx, (name, &off)) in self.scope_stack[1..base_len]
            .iter()
            .zip(&self.scope_offsets[1..base_len])
            .enumerate()
        {
            entries.push((off, 1 + idx, vec![name.clone()]));
        }
        for (start, end, segs) in self.ns_spans {
            if *start <= byte_pos && byte_pos < *end {
                entries.push((*start, 0, segs.clone()));
            }
        }
        entries.sort_by_key(|(off, ord, _)| (*off, *ord));
        for (_, _, segs) in entries {
            out.extend(segs);
        }
        out
    }

    fn scope_prefix_string(&self, byte_pos: usize, skip_trailing_classes: usize) -> String {
        self.effective_scope_at(byte_pos, skip_trailing_classes)
            .join("::")
    }

    /// `symbol.full_name or symbol.name`.
    fn name_of(&self, index: usize) -> String {
        let symbol = &self.symbols[index];
        symbol
            .full_name
            .clone()
            .filter(|f| !f.is_empty())
            .unwrap_or_else(|| symbol.name.clone())
    }

    fn current_name(&self) -> Option<String> {
        self.current.map(|i| self.name_of(i))
    }

    fn push(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        range_node: Node<'_>,
        annotations: Map<String, Value>,
    ) {
        self.push_range(
            source,
            target,
            rel_type,
            Source::range(range_node),
            annotations,
        );
    }

    fn push_range(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        range: crate::model::Range,
        annotations: Map<String, Value>,
    ) {
        let mut relationship = Relationship::new(source, target, rel_type, self.file_path);
        relationship.source_range = Some(range);
        relationship.annotations = annotations;
        self.relationships.push(relationship);
    }

    /// `_get_single_symbol`: by full name, else by name, the first.
    fn single(&self, full_name: &str, name: &str) -> Option<usize> {
        self.by_full
            .get(full_name)
            .or_else(|| self.by_name.get(name))
            .and_then(|c| c.first().copied())
    }

    /// Visit each child of `node`.
    fn visit_children(&mut self, node: Node<'t>) {
        let kind = node.kind();
        for child in children(node) {
            self.visit(child, Some(kind));
        }
    }

    /// `visit`; `parent` is the kind of `node`'s parent (`node.parent()`
    /// is a walk from the root, so it is passed down instead).
    fn visit(&mut self, node: Node<'t>, parent: Option<&'t str>) {
        // Whether the nearest enclosing class, function or file is reached
        // through a base-class clause (`template_type` reads it).
        let saved_base_clause = self.in_base_clause;
        match node.kind() {
            "base_class_clause" => self.in_base_clause = true,
            "class_specifier" | "struct_specifier" | "function_definition" | "translation_unit" => {
                self.in_base_clause = false;
            }
            _ => {}
        }
        self.visit_node(node, parent);
        self.in_base_clause = saved_base_clause;
    }

    fn visit_node(&mut self, node: Node<'t>, parent: Option<&'t str>) {
        let kind = node.kind();
        let custom = match kind {
            "translation_unit" => {
                self.translation_unit(node);
                true
            }
            "namespace_definition" => {
                self.namespace(node);
                true
            }
            "friend_declaration" if self.enhanced_graph => {
                let prev = self.in_friend_decl;
                self.in_friend_decl = true;
                if find(node, "compound_statement").is_some()
                    && find_function_declarator_with(node, true).is_some()
                {
                    self.function_definition(node);
                } else {
                    self.visit_children(node);
                }
                self.in_friend_decl = prev;
                true
            }
            "class_specifier" | "struct_specifier" | "union_specifier"
                if kind != "union_specifier"
                    || (self.enhanced_graph
                        && find_any(node, &["type_identifier", "template_type"]).is_some()) =>
            {
                self.class(node);
                true
            }
            "field_declaration" => {
                self.field_declaration(node);
                true
            }
            "function_definition" => {
                self.function_definition(node);
                true
            }
            "call_expression" => {
                self.call(node);
                true
            }
            "declaration" => {
                self.declaration(node);
                true
            }
            "identifier" => {
                self.identifier(node);
                true
            }
            "template_declaration" => {
                self.template_declaration(node);
                true
            }
            "template_type" => {
                self.template_type(node);
                true
            }
            "template_instantiation" => {
                self.template_instantiation(node);
                true
            }
            "preproc_include" => {
                self.include(node);
                true
            }
            "new_expression" => {
                self.new_expression(node);
                true
            }
            "field_initializer_list" => {
                self.field_initializer_list(node);
                true
            }
            "compound_literal_expression" if self.enhanced_graph => {
                self.compound_literal_creation(node);
                false
            }
            "binary_expression"
            | "assignment_expression"
            | "subscript_expression"
            | "unary_expression"
            | "pointer_expression"
            | "update_expression"
                if self.enhanced_graph =>
            {
                self.operator_expression(node);
                false
            }
            "preproc_def" | "preproc_function_def" => true,
            _ => false,
        };
        if kind == "field_expression" && parent.is_some_and(|p| p != "call_expression") {
            self.field_access(node);
        }
        if !custom || !NO_RECURSE.contains(&kind) {
            self.visit_children(node);
        }
    }

    fn translation_unit(&mut self, node: Node<'t>) {
        self.push_scope(self.stem.to_owned(), 0);
        self.visit_children(node);
        self.pop_scope();
    }

    fn namespace(&mut self, node: Node<'t>) {
        let mut pushed = 0_usize;
        if self.enhanced_graph
            && let Some(nested) = find(node, "nested_namespace_specifier")
        {
            let mut parts = Vec::new();
            super::symbols::collect_nested_namespace_parts(nested, self.source, &mut parts, false);
            for (text, _) in parts {
                if !text.is_empty() {
                    self.push_scope(text, node.start_byte());
                    pushed += 1;
                }
            }
        } else if let Some(name) = find(node, "namespace_identifier") {
            let text = self.text(name);
            if !text.is_empty() {
                self.push_scope(text, node.start_byte());
                pushed += 1;
            }
        } else if !self.enhanced_graph {
            return;
        }
        self.visit_children(node);
        for _ in 0..pushed {
            self.pop_scope();
        }
    }

    fn class(&mut self, node: Node<'t>) {
        let name = if let Some(n) = find(node, "type_identifier")
            .map(|n| self.text(n))
            .filter(|n| !n.is_empty())
        {
            n
        } else if self.enhanced_graph
            && let Some(tmpl) = find(node, "template_type")
            && let Some(base) = find(tmpl, "type_identifier")
                .map(|n| self.text(n))
                .filter(|n| !n.is_empty())
        {
            base
        } else {
            return;
        };
        self.push_scope(name.clone(), node.start_byte());
        self.class_scope_stack.push(name);
        self.inheritance(node);
        self.visit_children(node);
        self.defines(node);
        self.class_scope_stack.pop();
        self.pop_scope();
    }

    /// `_extract_inheritance`. Python quirk: a qualified base keeps only
    /// its direct `identifier` / `type_identifier` parts, so `a::Base` is
    /// `Base` and `a::b::Base` is dropped.
    fn inheritance(&mut self, node: Node<'_>) {
        let Some(clause) = find(node, "base_class_clause") else {
            return;
        };
        let source = self.scope_prefix_string(node.start_byte(), 0);
        for child in children(clause) {
            let base = match child.kind() {
                "type_identifier" | "identifier" => Some(self.text(child)),
                "qualified_identifier" => {
                    if self.enhanced_graph {
                        let mut parts = Vec::new();
                        collect_qualified_clean(child, self.source, &mut parts);
                        (!parts.is_empty()).then(|| parts.join("::"))
                    } else {
                        Some(
                            children(child)
                                .into_iter()
                                .filter(|c| matches!(c.kind(), "identifier" | "type_identifier"))
                                .map(|c| self.text(c))
                                .collect::<Vec<_>>()
                                .join("::"),
                        )
                    }
                }
                "template_type" => find(child, "type_identifier").map(|n| self.text(n)),
                _ => None,
            };
            if let Some(base) = base.filter(|b| !b.is_empty()) {
                if self.enhanced_graph {
                    let root_seg = base.split("::").next().unwrap_or("");
                    if root_seg == "std" || self.template_params.iter().any(|tp| tp == root_seg) {
                        continue;
                    }
                }
                self.push(
                    &source,
                    &base,
                    RelationshipType::Inheritance,
                    child,
                    Map::new(),
                );
            }
        }
    }

    /// `_extract_defines_relationships`: every method, constructor and
    /// field of the file whose parent is this class.
    fn defines(&mut self, node: Node<'_>) {
        let class = self.scope_prefix_string(node.start_byte(), 0);
        let mut found = Vec::new();
        for indexes in self.by_full.values() {
            for &index in indexes {
                let symbol = &self.symbols[index];
                if matches!(
                    symbol.symbol_type,
                    SymbolType::Method | SymbolType::Constructor | SymbolType::Field
                ) && symbol.parent_symbol.as_deref() == Some(class.as_str())
                {
                    found.push(index);
                }
            }
        }
        for index in found {
            let symbol = &self.symbols[index];
            let mut annotations = Map::new();
            annotations.insert("member_type".to_owned(), json!(symbol.symbol_type.as_str()));
            let target = self.name_of(index);
            self.push_range(
                &class,
                &target,
                RelationshipType::Defines,
                symbol.range,
                annotations,
            );
        }
    }

    fn field_declaration(&mut self, node: Node<'t>) {
        if self.scope_stack.is_empty() {
            return;
        }
        let parent = self.scope_prefix_string(node.start_byte(), 0);
        for child in children(node) {
            match child.kind() {
                "type_identifier" => {
                    let type_name = self.text(child);
                    if !type_name.is_empty()
                        && !is_keyword(&type_name)
                        && !self.template_params.contains(&type_name)
                    {
                        self.push(
                            &parent,
                            &type_name,
                            RelationshipType::References,
                            child,
                            reference_type("field_type"),
                        );
                    }
                    break;
                }
                "qualified_identifier" => {
                    if let Some(template) = find(child, "template_type") {
                        let type_name = self.qualified_template_name(child, None);
                        if let Some(type_name) = type_name.filter(|t| !is_std_short(t)) {
                            self.push(
                                &parent,
                                &type_name,
                                RelationshipType::References,
                                child,
                                reference_type("field_type"),
                            );
                        }
                        self.template_arguments(template, &parent);
                    } else {
                        let type_name = qualified_parts_from_node(child, self.source).join("::");
                        if !type_name.is_empty() && !is_keyword(&type_name) {
                            self.push(
                                &parent,
                                &type_name,
                                RelationshipType::References,
                                child,
                                reference_type("field_type"),
                            );
                        }
                    }
                    break;
                }
                "template_type" => {
                    self.template_arguments(child, &parent);
                    break;
                }
                _ => {}
            }
        }
        // Python quirk: visited here AND by the dispatcher.
        self.visit_children(node);
    }

    /// The `ns::tmpl` name of a qualified template type: its direct
    /// `namespace_identifier`s and each `template_type`'s name. With a
    /// source, each template's arguments are referenced as they are met.
    fn qualified_template_name(
        &mut self,
        node: Node<'_>,
        arguments_for: Option<&str>,
    ) -> Option<String> {
        let mut parts = Vec::new();
        for child in children(node) {
            match child.kind() {
                "namespace_identifier" => parts.push(self.text(child)),
                "template_type" => {
                    if let Some(name) = find(child, "type_identifier") {
                        parts.push(self.text(name));
                    }
                    if let Some(source) = arguments_for {
                        self.template_arguments(child, source);
                    }
                }
                _ => {}
            }
        }
        (!parts.is_empty()).then(|| parts.join("::"))
    }

    #[allow(clippy::too_many_lines)]
    fn function_definition(&mut self, node: Node<'t>) {
        let Some(declarator) = find_function_declarator_with(node, self.enhanced_graph) else {
            if self.enhanced_graph {
                self.visit_children(node);
            }
            return;
        };
        // Python quirk: unlike pass one, a qualified name is NOT prefixed
        // with the enclosing scopes. Under `enhanced_graph`, Pass 1 and Pass 2
        // use identical scoped clean names + GoogleTest mapping.
        let raw_friend = self.enhanced_graph
            && (self.in_friend_decl
                || children(node)
                    .iter()
                    .any(|c| c.kind() == "friend" || self.source.text(*c) == "friend"));
        let qualified = self.qualified_parts(declarator).filter(|p| p.len() > 1);
        let fn_tail = qualified
            .as_ref()
            .and_then(|p| p.last().cloned())
            .or_else(|| self.function_name(declarator));
        let is_friend_fn = raw_friend
            && !fn_tail
                .as_deref()
                .is_some_and(|n| n.starts_with("operator"));
        let mut pushed_class = false;
        let (name, full) = match qualified {
            Some(parts) if parts.len() > 1 => {
                if self.enhanced_graph {
                    let mut absolute = self.effective_scope_at(
                        node.start_byte(),
                        if is_friend_fn {
                            self.class_scope_stack.len()
                        } else {
                            0
                        },
                    );
                    absolute.extend(parts.iter().cloned());
                    if !is_friend_fn && parts.len() >= 2 && starts_upper(&parts[parts.len() - 2]) {
                        self.class_scope_stack.push(parts[parts.len() - 2].clone());
                        pushed_class = true;
                    }
                    (parts[parts.len() - 1].clone(), absolute.join("::"))
                } else {
                    (parts[parts.len() - 1].clone(), parts.join("::"))
                }
            }
            _ => {
                let Some(raw_name) = self.function_name(declarator).filter(|n| !n.is_empty())
                else {
                    return;
                };
                if self.enhanced_graph
                    && let Some((test_cls, method)) =
                        super::symbols::gtest_class_and_method(&raw_name, declarator, self.source)
                {
                    let cls_prefix = self.scope_prefix_string(node.start_byte(), 0);
                    let cls_full = if cls_prefix.is_empty() {
                        test_cls.clone()
                    } else {
                        format!("{cls_prefix}::{test_cls}")
                    };
                    self.class_scope_stack.push(test_cls);
                    pushed_class = true;
                    (method, format!("{cls_full}::TestBody"))
                } else if self.enhanced_graph
                    && self.macro_table.is_some_and(|mt| mt.is_macro(&raw_name))
                {
                    self.visit_children(node);
                    return;
                } else if is_friend_fn {
                    let ns_prefix =
                        self.scope_prefix_string(node.start_byte(), self.class_scope_stack.len());
                    let full = if ns_prefix.is_empty() {
                        raw_name.clone()
                    } else {
                        format!("{ns_prefix}::{raw_name}")
                    };
                    (raw_name, full)
                } else {
                    let prefix = self.scope_prefix_string(node.start_byte(), 0);
                    let full = if prefix.is_empty() {
                        raw_name.clone()
                    } else {
                        format!("{prefix}::{raw_name}")
                    };
                    (raw_name, full)
                }
            }
        };
        let parameter_types = self.parameter_types(declarator);
        let is_const = is_const_method(declarator, self.source, self.enhanced_graph);
        let symbol = if self.enhanced_graph {
            let loc = Source::range(node);
            self.by_range
                .get(&(
                    loc.start.line,
                    loc.start.column,
                    loc.end.line,
                    loc.end.column,
                ))
                .copied()
                .or_else(|| self.by_signature(&full, &name, &parameter_types, is_const))
        } else {
            self.by_signature(&full, &name, &parameter_types, is_const)
        };
        let saved_class_stack = if is_friend_fn && !self.class_scope_stack.is_empty() {
            Some(std::mem::take(&mut self.class_scope_stack))
        } else {
            None
        };
        if !is_friend_fn
            && self.enhanced_graph
            && !pushed_class
            && let Some(index) = symbol
        {
            let sym = &self.symbols[index];
            if matches!(
                sym.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            ) && let Some(cls) = sym
                .parent_symbol
                .as_deref()
                .and_then(|p| p.rsplit("::").next())
                .filter(|c| !c.is_empty())
            {
                self.class_scope_stack.push(cls.to_owned());
                pushed_class = true;
            }
        }
        let (old_symbol, old_function) = (self.current, self.current_function);
        self.current = symbol;
        self.current_function = Some(node);
        if let Some(index) = symbol {
            self.defines_body(node, index);
            if let Some(list) = parameter_list_of(declarator, self.enhanced_graph) {
                self.parameter_references(list, index);
            }
            self.return_type_references(node, index);
        }
        if let Some(list) = find(node, "field_initializer_list") {
            self.visit(list, Some(node.kind()));
        }
        if let Some(body) = find(node, "compound_statement") {
            self.visit_children(body);
        }
        self.current = old_symbol;
        self.current_function = old_function;
        if pushed_class {
            self.class_scope_stack.pop();
        }
        if let Some(saved) = saved_class_stack {
            self.class_scope_stack = saved;
        }
    }

    /// `_extract_qualified_name_parts` (this extractor's version: no
    /// `template_type`, no `operator_name`). Under `enhanced_graph`, delegates
    /// to `collect_qualified_clean`.
    fn qualified_parts(&self, declarator: Node<'_>) -> Option<Vec<String>> {
        if self.enhanced_graph && declarator.kind() == "operator_cast" {
            let raw = self.text(declarator);
            let head = raw.split('(').next().unwrap_or(&raw).trim();
            if let Some((owner, op_tail)) = head.rsplit_once("::operator") {
                let mut parts: Vec<String> = owner
                    .split("::")
                    .map(|s| s.split('<').next().unwrap_or(s).trim())
                    .filter(|s| !s.is_empty())
                    .map(str::to_owned)
                    .collect();
                parts.push(super::names::normalize_cpp_operator_name(&format!(
                    "operator{op_tail}"
                )));
                return (parts.len() > 1).then_some(parts);
            }
            return None;
        }
        let qualified = find(declarator, "qualified_identifier")?;
        let mut parts = Vec::new();
        if self.enhanced_graph {
            collect_qualified_clean(qualified, self.source, &mut parts);
        } else {
            self.collect_qualified(qualified, &mut parts);
        }
        (!parts.is_empty()).then_some(parts)
    }

    fn collect_qualified(&self, node: Node<'_>, parts: &mut Vec<String>) {
        for child in children(node) {
            match child.kind() {
                "namespace_identifier" | "type_identifier" | "identifier" => {
                    parts.push(self.text(child));
                }
                "qualified_identifier" => self.collect_qualified(child, parts),
                _ => {}
            }
        }
    }

    /// `_extract_function_name` (this extractor's version).
    fn function_name(&self, declarator: Node<'_>) -> Option<String> {
        if self.enhanced_graph && declarator.kind() == "operator_cast" {
            let raw = self.text(declarator);
            let head = raw.split('(').next().unwrap_or(&raw).trim();
            if let Some((_, op_tail)) = head.rsplit_once("::operator") {
                return Some(normalize_cpp_operator_name(&format!("operator{op_tail}")));
            }
            return (!head.is_empty()).then(|| normalize_cpp_operator_name(head));
        }
        for child in children(declarator) {
            match child.kind() {
                "identifier" | "field_identifier" => return Some(self.text(child)),
                "operator_name" | "operator_cast" | "destructor_name" if self.enhanced_graph => {
                    let raw = self.text(child);
                    let head = raw.split('(').next().unwrap_or(&raw).trim();
                    return (!head.is_empty()).then(|| {
                        if head.starts_with("operator") {
                            normalize_cpp_operator_name(head)
                        } else {
                            head.to_owned()
                        }
                    });
                }
                "template_function" if self.enhanced_graph => {
                    if let Some(id) = find_any(child, &["identifier", "operator_name"]) {
                        let txt = self.text(id);
                        return Some(
                            if id.kind() == "operator_name" || txt.starts_with("operator") {
                                normalize_cpp_operator_name(&txt)
                            } else {
                                txt
                            },
                        );
                    }
                }
                "qualified_identifier" => {
                    return qualified_parts_from_node(child, self.source).pop();
                }
                _ => {}
            }
        }
        None
    }

    /// `_extract_parameter_types_from_declarator`.
    fn parameter_types(&self, declarator: Node<'_>) -> Vec<String> {
        let Some(list) = parameter_list_of(declarator, self.enhanced_graph) else {
            return Vec::new();
        };
        children(list)
            .into_iter()
            .filter(|c| {
                c.kind() == "parameter_declaration"
                    || (self.enhanced_graph && c.kind() == "optional_parameter_declaration")
            })
            .filter_map(|c| self.parameter_type(c))
            .collect()
    }

    /// `_extract_type_from_param`.
    fn parameter_type(&self, node: Node<'_>) -> Option<String> {
        let mut type_name: Option<String> = None;
        let mut is_const = false;
        let mut pointer = String::new();
        let mut reference = "";
        for child in children(node) {
            match child.kind() {
                "type_qualifier" => {
                    if self.source.text(child).contains("const") {
                        is_const = true;
                    }
                }
                k if TYPE_KINDS.contains(&k) => type_name = Some(self.text(child)),
                "pointer_declarator" => {
                    let mut parts = String::new();
                    self.pointer_parts(child, &mut parts);
                    pointer = parts;
                }
                "reference_declarator" => {
                    let text = self.source.text(child);
                    if text.contains("&&") {
                        reference = "&&";
                    } else if text.contains('&') {
                        reference = "&";
                    }
                    if type_name.as_deref().is_none_or(str::is_empty)
                        && let Some(base) = find(child, "type_identifier")
                    {
                        type_name = Some(self.text(base));
                    }
                }
                _ => {}
            }
        }
        let mut full = type_name.filter(|t| !t.is_empty())?;
        if is_const {
            full = format!("const {full}");
        }
        full.push_str(&pointer);
        full.push_str(reference);
        Some(full)
    }

    fn pointer_parts(&self, node: Node<'_>, parts: &mut String) {
        for child in children(node) {
            match child.kind() {
                "*" => parts.push('*'),
                "type_qualifier" => {
                    if self.source.text(child).contains("const") {
                        parts.push_str(" const");
                    }
                }
                "pointer_declarator" => self.pointer_parts(child, parts),
                _ => {}
            }
        }
    }

    /// `_find_symbol_by_signature`: one candidate wins outright; else the
    /// first with equal parameter types and const-ness, else the first
    /// non-const with equal parameter types, else the first.
    fn by_signature(
        &self,
        full_name: &str,
        name: &str,
        parameter_types: &[String],
        is_const: bool,
    ) -> Option<usize> {
        let candidates = self
            .by_full
            .get(full_name)
            .or_else(|| self.by_name.get(name))?;
        if candidates.len() == 1 {
            return candidates.first().copied();
        }
        let const_flag = |index: usize| {
            self.symbols[index]
                .metadata
                .get("is_const_method")
                .is_some_and(truthy)
        };
        for &index in candidates {
            let symbol = &self.symbols[index];
            // Python: `metadata and metadata.get(..., False) == is_const`
            // (an empty metadata never matches).
            if symbol.parameter_types == parameter_types
                && !symbol.metadata.is_empty()
                && const_flag(index) == is_const
            {
                return Some(index);
            }
        }
        if self.enhanced_graph
            && let Some(candidates) = self.by_full.get(full_name)
        {
            for &index in candidates {
                if self.symbols[index]
                    .metadata
                    .get("has_body")
                    .is_some_and(truthy)
                    && self.symbols[index].parameter_types == parameter_types
                {
                    return Some(index);
                }
            }
            for &index in candidates {
                if self.symbols[index]
                    .metadata
                    .get("has_body")
                    .is_some_and(truthy)
                {
                    return Some(index);
                }
            }
        }
        for &index in candidates {
            if self.symbols[index].parameter_types == parameter_types
                && !is_const
                && !const_flag(index)
            {
                return Some(index);
            }
        }
        candidates.first().copied()
    }

    /// `_extract_defines_body_relationship`.
    fn defines_body(&mut self, node: Node<'_>, index: usize) {
        if find(node, "compound_statement").is_none() {
            return;
        }
        let symbol = &self.symbols[index];
        let qualified = symbol
            .metadata
            .get("has_qualified_name")
            .is_some_and(truthy);
        let mut annotations = Map::new();
        annotations.insert(
            "implementation_type".to_owned(),
            json!(if qualified { "out_of_line" } else { "inline" }),
        );
        annotations.insert("has_body".to_owned(), Value::Bool(true));
        if !symbol.parameter_types.is_empty() {
            annotations.insert("parameter_types".to_owned(), json!(symbol.parameter_types));
        }
        if symbol.metadata.get("is_const_method").is_some_and(truthy) {
            annotations.insert("is_const_method".to_owned(), Value::Bool(true));
        }
        let name = self.name_of(index);
        let range = symbol.range;
        self.push_range(
            &name,
            &name,
            RelationshipType::DefinesBody,
            range,
            annotations,
        );
    }

    /// `_extract_parameter_references`.
    fn parameter_references(&mut self, list: Node<'_>, index: usize) {
        let source = self.name_of(index);
        for parameter in children(list) {
            if parameter.kind() != "parameter_declaration" {
                continue;
            }
            let mut type_name: Option<String> = None;
            for child in children(parameter) {
                match child.kind() {
                    "type_identifier" => {
                        type_name = Some(self.text(child));
                        break;
                    }
                    "qualified_identifier" => {
                        type_name = if find(child, "template_type").is_some() {
                            self.qualified_template_name(child, Some(&source))
                        } else {
                            Some(qualified_parts_from_node(child, self.source).join("::"))
                        };
                        break;
                    }
                    "struct_specifier" | "class_specifier" | "enum_specifier" => {
                        if let Some(name) = find(child, "type_identifier") {
                            type_name = Some(self.text(name));
                            break;
                        }
                    }
                    "template_type" => {
                        if let Some(name) = find(child, "type_identifier") {
                            type_name = Some(self.text(name));
                            self.template_arguments(child, &source);
                            break;
                        }
                    }
                    _ => {}
                }
            }
            if let Some(type_name) = type_name.filter(|t| !t.is_empty() && !is_keyword(t)) {
                self.push(
                    &source,
                    &type_name,
                    RelationshipType::References,
                    parameter,
                    reference_type("parameter_type"),
                );
            }
        }
    }

    /// `_extract_template_argument_references`: each user-defined type
    /// argument (nested templates first, then their own name).
    fn template_arguments(&mut self, template: Node<'_>, source: &str) {
        let Some(arguments) = find(template, "template_argument_list") else {
            return;
        };
        for argument in children(arguments) {
            if argument.kind() != "type_descriptor" {
                continue;
            }
            let mut type_name: Option<String> = None;
            for child in children(argument) {
                match child.kind() {
                    "type_identifier" => {
                        type_name = Some(self.text(child));
                        break;
                    }
                    "qualified_identifier" => {
                        type_name = if find(child, "template_type").is_some() {
                            self.qualified_template_name(child, Some(source))
                        } else {
                            Some(qualified_parts_from_node(child, self.source).join("::"))
                        };
                        break;
                    }
                    "template_type" => {
                        type_name = find(child, "type_identifier").map(|n| self.text(n));
                        self.template_arguments(child, source);
                        break;
                    }
                    _ => {}
                }
            }
            if let Some(type_name) =
                type_name.filter(|t| !t.is_empty() && !is_keyword(t) && !is_std_any(t))
            {
                self.push(
                    source,
                    &type_name,
                    RelationshipType::References,
                    argument,
                    reference_type("template_argument"),
                );
            }
        }
    }

    /// `_extract_return_type_references`: the FIRST type-like child decides.
    fn return_type_references(&mut self, node: Node<'_>, index: usize) {
        let source = self.name_of(index);
        let node_children = children(node);
        for (position, child) in node_children.iter().enumerate() {
            let child = *child;
            match child.kind() {
                "type_identifier" => {
                    let type_name = self.text(child);
                    if !type_name.is_empty() && !is_keyword(&type_name) {
                        self.push(
                            &source,
                            &type_name,
                            RelationshipType::References,
                            child,
                            reference_type("return_type"),
                        );
                    }
                    return;
                }
                "qualified_identifier" => {
                    if find(child, "template_type").is_some() {
                        let type_name = self.qualified_template_name(child, Some(&source));
                        if let Some(type_name) = type_name.filter(|t| !is_std_short(t)) {
                            self.push(
                                &source,
                                &type_name,
                                RelationshipType::References,
                                child,
                                reference_type("return_type"),
                            );
                        }
                    } else {
                        let type_name = qualified_parts_from_node(child, self.source).join("::");
                        if !type_name.is_empty()
                            && !is_keyword(&type_name)
                            && !is_std_qualified(&type_name)
                        {
                            self.push(
                                &source,
                                &type_name,
                                RelationshipType::References,
                                child,
                                reference_type("return_type"),
                            );
                        }
                    }
                    return;
                }
                "template_type" => {
                    if let Some(name) = find(child, "type_identifier") {
                        let type_name = self.text(name);
                        if !is_std_unqualified(&type_name) {
                            self.push(
                                &source,
                                &type_name,
                                RelationshipType::References,
                                child,
                                reference_type("return_type"),
                            );
                        }
                    }
                    self.template_arguments(child, &source);
                    return;
                }
                // Python: the type BEFORE a pointer / reference declarator.
                // (Unreachable in practice: that type child returned above.)
                "pointer_declarator" | "reference_declarator" => {
                    let Some(previous) = position.checked_sub(1).map(|p| node_children[p]) else {
                        continue;
                    };
                    if matches!(
                        previous.kind(),
                        "type_identifier" | "qualified_identifier" | "template_type"
                    ) {
                        let type_name = self.text(previous);
                        if !type_name.is_empty() && !is_keyword(&type_name) {
                            self.push(
                                &source,
                                &type_name,
                                RelationshipType::References,
                                previous,
                                reference_type("return_type"),
                            );
                        }
                        if previous.kind() != "type_identifier" {
                            self.template_arguments(previous, &source);
                        }
                        return;
                    }
                }
                _ => {}
            }
        }
    }

    fn call_target(
        &mut self,
        function: Node<'t>,
        node: Node<'t>,
        current: &str,
    ) -> Option<(String, Map<String, Value>)> {
        let mut annotations = Map::new();
        let called = match function.kind() {
            "identifier" => Some(self.text(function)),
            "field_expression" => {
                let field_node = find(function, "field_identifier").or_else(|| {
                    self.enhanced_graph
                        .then(|| {
                            find(function, "template_method")
                                .and_then(|tm| find_any(tm, &["field_identifier", "identifier"]))
                        })
                        .flatten()
                });
                field_node.map(|field| {
                    annotations = self.method_call_annotations(function);
                    self.text(field)
                })
            }
            "qualified_identifier" => {
                if let Some(template_function) = find(function, "template_function") {
                    let mut parts = Vec::new();
                    for child in children(function) {
                        match child.kind() {
                            "namespace_identifier" | "identifier" | "type_identifier" => {
                                parts.push(self.text(child));
                            }
                            "qualified_identifier" => {
                                parts.extend(qualified_parts_from_node(child, self.source));
                            }
                            "template_function" => {
                                if let Some(name) = find(child, "identifier") {
                                    parts.push(self.text(name));
                                }
                            }
                            _ => {}
                        }
                    }
                    let name = parts.join("::");
                    if is_smart_pointer_factory(&name, self.enhanced_graph) {
                        self.smart_pointer(template_function, &name, node, current);
                        return None;
                    }
                    Some(name)
                } else {
                    Some(qualified_parts_from_node(function, self.source).join("::"))
                }
            }
            "template_function" => {
                let res = find(function, "identifier")
                    .map(|n| self.text(n))
                    .or_else(|| {
                        self.enhanced_graph
                            .then(|| find(function, "type_identifier").map(|n| self.text(n)))
                            .flatten()
                    })
                    .or_else(|| {
                        find(function, "qualified_identifier")
                            .map(|q| qualified_parts_from_node(q, self.source).join("::"))
                    });
                if let Some(name) = res
                    .as_deref()
                    .filter(|n| is_smart_pointer_factory(n, self.enhanced_graph))
                {
                    let name = name.to_owned();
                    self.smart_pointer(function, &name, node, current);
                }
                res
            }
            "template_type" if self.enhanced_graph => find(function, "type_identifier")
                .map(|n| self.text(n))
                .or_else(|| {
                    find(function, "qualified_identifier")
                        .map(|q| qualified_parts_from_node(q, self.source).join("::"))
                }),
            _ => None,
        };
        called
            .filter(|c| !c.is_empty() && !is_keyword(c))
            .map(|c| (c, annotations))
    }

    fn is_dependent_type_str(&self, ty: &str) -> bool {
        if self.template_params.is_empty() {
            return false;
        }
        let cleaned = clean_cpp_dot_type(ty);
        let base_seg = cleaned
            .split("::")
            .next()
            .unwrap_or("")
            .split('<')
            .next()
            .unwrap_or("")
            .trim();
        !base_seg.is_empty() && self.template_params.iter().any(|tp| tp == base_seg)
    }

    fn record_call_arg_metadata(&self, node: Node<'t>, annotations: &mut Map<String, Value>) {
        let Some(arg_list) = find(node, "argument_list") else {
            return;
        };
        let args: Vec<Node<'_>> = children(arg_list)
            .into_iter()
            .filter(|c| !matches!(c.kind(), "(" | ")" | ","))
            .collect();
        let has_pack = args.iter().any(|a| {
            a.kind() == "parameter_pack_expansion"
                || self.source.text(*a).trim_end().ends_with("...")
        });
        if !has_pack {
            annotations.insert("call_arity".to_owned(), json!(args.len()));
        }
        if !self.template_params.is_empty() {
            annotations.insert("in_template".to_owned(), Value::Bool(true));
            let sym = self.current.map(|i| &self.symbols[i]);
            let has_dep = args.iter().any(|arg| {
                if arg.kind() == "identifier"
                    && let Some(cur_sym) = sym
                    && let Some(ty) = self.resolve_expr_type(&self.text(*arg), cur_sym)
                {
                    let resolved_ty = self.resolve_alias_name(&ty);
                    return self.is_dependent_type_str(&resolved_ty)
                        || self.template_params.iter().any(|tp| {
                            resolved_ty.contains(&format!("<{tp}>"))
                                || resolved_ty.contains(&format!("<{tp},"))
                                || resolved_ty.contains(&format!(" {tp}>"))
                        });
                }
                let raw = self.source.text(*arg);
                self.template_params
                    .iter()
                    .any(|tp| raw.contains(&format!("<{tp}>")) || raw.contains(&format!("{tp}::")))
            });
            if has_dep {
                annotations.insert("has_dependent_arg".to_owned(), Value::Bool(true));
            }
        }
    }

    fn collect_descendant_call_ids(node: Node<'_>, out: &mut HashSet<usize>) {
        let mut stack = vec![node];
        while let Some(cur) = stack.pop() {
            if cur.kind() == "call_expression" {
                out.insert(cur.id());
            }
            for child in children(cur) {
                stack.push(child);
            }
        }
    }

    fn emit_macro_forwarded_member_calls(
        &mut self,
        current: &str,
        macro_name: &str,
        node: Node<'_>,
        member_indices: &HashSet<usize>,
    ) {
        let Some(arg_list) = find(node, "argument_list") else {
            return;
        };
        let args: Vec<Node<'_>> = children(arg_list)
            .into_iter()
            .filter(|c| !matches!(c.kind(), "(" | ")" | ","))
            .collect();
        for (idx, arg) in args.iter().enumerate() {
            if !member_indices.contains(&idx) {
                continue;
            }
            Self::collect_descendant_call_ids(*arg, &mut self.suppressed_macro_calls);
            let inner_call = if arg.kind() == "call_expression" {
                Some(*arg)
            } else {
                find(*arg, "call_expression")
            };
            let target_name = inner_call
                .and_then(|c| children(c).into_iter().next())
                .and_then(|f| match f.kind() {
                    "identifier" | "field_identifier" => Some(self.text(f)),
                    "template_function" | "template_method" => {
                        find_any(f, &["field_identifier", "identifier"]).map(|id| self.text(id))
                    }
                    "field_expression" => find(f, "field_identifier").map(|id| self.text(id)),
                    _ => None,
                });
            if let Some(tname) = target_name.filter(|t| !t.is_empty() && !is_keyword(t)) {
                let mut ann = Map::new();
                ann.insert("unresolved_receiver".to_owned(), Value::Bool(true));
                ann.insert(
                    "receiver_resolution".to_owned(),
                    json!("macro_forwarded_member"),
                );
                ann.insert("macro_expanded".to_owned(), json!(macro_name));
                self.push(current, &tname, RelationshipType::Calls, node, ann);
            }
        }
    }

    #[allow(
        clippy::too_many_lines,
        reason = "handles macro forwarding, template calls, and receiver disambiguation"
    )]
    fn call(&mut self, node: Node<'t>) {
        if self.enhanced_graph && self.suppressed_macro_calls.contains(&node.id()) {
            return;
        }
        let Some(current) = self.current_name() else {
            return;
        };
        let Some(function) = children(node).into_iter().next() else {
            return;
        };
        let Some((mut called, mut annotations)) = self.call_target(function, node, &current) else {
            return;
        };
        if self.enhanced_graph {
            self.record_call_arg_metadata(node, &mut annotations);
            let access_is_arrow =
                annotations.get("access_type").and_then(Value::as_str) == Some("arrow");
            if let Some(resolved_cls) = annotations
                .get("resolved_class")
                .and_then(Value::as_str)
                .map(str::to_owned)
            {
                let resolved_alias = self.resolve_alias_name(&resolved_cls);
                let clean = if access_is_arrow {
                    deref_cpp_arrow_type(&resolved_alias)
                } else {
                    clean_cpp_dot_type(&resolved_alias)
                };
                if !clean.is_empty() {
                    if self.is_dependent_type_str(&clean) {
                        annotations.remove("resolved_class");
                        annotations.insert("unresolved_receiver".to_owned(), Value::Bool(true));
                        annotations
                            .insert("receiver_resolution".to_owned(), json!("dependent_member"));
                    } else {
                        annotations
                            .insert("receiver_type".to_owned(), json!(clean.replace("::", ".")));
                        if !called.contains("::") {
                            called = format!("{clean}::{called}");
                        }
                    }
                }
            } else if !called.contains("::")
                && function.kind() == "identifier"
                && let Some(owner_cls) = self.class_scope_stack.last().filter(|c| !c.is_empty())
            {
                annotations.insert("enclosing_class".to_owned(), json!(owner_cls));
            }
        }
        let target = self.single(&called, &called);
        let dealiased_target = if self.enhanced_graph
            && function.kind() != "field_expression"
            && target.is_none_or(|i| self.symbols[i].symbol_type == SymbolType::TypeAlias)
        {
            let dealiased = self.resolve_alias_name(&called);
            if dealiased == called
                || is_raw_pointer_or_array_type(&dealiased)
                || dealiased.contains('&')
                || dealiased.contains('(')
            {
                None
            } else {
                let clean_dealiased = clean_cpp_dot_type(&dealiased);
                self.single(&clean_dealiased, &clean_dealiased)
                    .filter(|&i| {
                        matches!(
                            self.symbols[i].symbol_type,
                            SymbolType::Class | SymbolType::Struct
                        )
                    })
            }
        } else {
            None
        };
        let resolved_target = dealiased_target.or(target);
        let looks_like_macro = self.enhanced_graph
            && called.len() >= 2
            && !called.contains("::")
            && !called.chars().any(|c| c.is_ascii_lowercase());
        if self.enhanced_graph {
            let member_indices = self
                .macro_table
                .and_then(|mt| mt.member_arg_indices(&called).cloned());
            let is_known_macro = member_indices.is_some()
                || self.macro_table.is_some_and(|mt| mt.is_macro(&called))
                || resolved_target
                    .is_some_and(|i| self.symbols[i].symbol_type == SymbolType::Macro)
                || looks_like_macro;
            if is_known_macro {
                if let Some(ref indices) = member_indices {
                    self.emit_macro_forwarded_member_calls(&current, &called, node, indices);
                }
                self.emit_macro_body_callees(&current, &called, node);
                return;
            }
        }
        let points_to_record = resolved_target.is_some_and(|i| {
            matches!(
                self.symbols[i].symbol_type,
                SymbolType::Class | SymbolType::Struct
            )
        });
        let shadowed_by_enclosing_method = self.enhanced_graph
            && !called.contains("::")
            && self
                .class_scope_stack
                .last()
                .is_some_and(|cls| self.method_in_class(cls, &called));
        let is_constructor = if self.enhanced_graph {
            function.kind() != "field_expression"
                && points_to_record
                && !shadowed_by_enclosing_method
        } else {
            points_to_record
                || (!called.contains("::") && starts_upper(&called) && !looks_like_macro)
        };
        if is_constructor {
            let create_target = dealiased_target.map(|i| self.name_of(i)).unwrap_or(called);
            let mut annotations = Map::new();
            annotations.insert("creation_type".to_owned(), json!("stack"));
            annotations.insert("creation_context".to_owned(), json!("statement"));
            self.push(
                &current,
                &create_target,
                RelationshipType::Creates,
                node,
                annotations,
            );
        } else {
            self.push(
                &current,
                &called,
                RelationshipType::Calls,
                node,
                annotations,
            );
        }
    }

    /// `_resolve_method_call_target`'s annotations; the target stays the
    /// bare method name.
    #[allow(
        clippy::too_many_lines,
        reason = "handles chained fields, subscripts, compound literals, and init callees"
    )]
    fn method_call_annotations(&self, field_expression: Node<'_>) -> Map<String, Value> {
        let mut annotations = Map::new();
        annotations.insert("call_type".to_owned(), json!("method_call"));
        let fe_children = children(field_expression);
        let access = if fe_children.iter().any(|c| c.kind() == "->") {
            "arrow"
        } else {
            "dot"
        };
        annotations.insert("access_type".to_owned(), json!(access));
        let Some(object) = fe_children.first() else {
            return annotations;
        };
        let object_name = self.text(*object);
        annotations.insert("object_name".to_owned(), json!(object_name));
        let Some(current) = self.current else {
            return annotations;
        };
        if self.enhanced_graph
            && object_name == "this"
            && let Some(owner_cls) = self.class_scope_stack.last().filter(|c| !c.is_empty())
        {
            annotations.insert("resolved_class".to_owned(), json!(owner_cls));
            return annotations;
        }
        let current_symbol = &self.symbols[current];
        let mut object_type: Option<String> = None;
        if self.enhanced_graph
            && object.kind() == "field_expression"
            && let Some((base_expr, inner_field, inner_is_arrow)) = self.chained_field(*object)
            && let Some(base_ty) = self.resolve_expr_type(&base_expr, current_symbol)
        {
            let resolved_base = self.resolve_alias_name(&base_ty);
            let clean_base = if inner_is_arrow {
                deref_cpp_arrow_type(&resolved_base)
            } else {
                clean_cpp_dot_type(&resolved_base)
            };
            let owner = clean_base.rsplit("::").next().unwrap_or(&clean_base);
            if let Some(ft) = self.class_fields.get(&(owner.to_owned(), inner_field)) {
                object_type = Some(ft.clone());
            }
        }
        if object_type.is_none()
            && self.enhanced_graph
            && matches!(object.kind(), "call_expression" | "subscript_expression")
        {
            object_type =
                self.chained_call_or_subscript_type(*object, current_symbol, &mut annotations);
        }
        if object_type.is_none()
            && self.enhanced_graph
            && object.kind() == "compound_literal_expression"
            && let Some(ty_node) = find_any(*object, TYPE_KINDS)
        {
            let raw_ty = self.text(ty_node);
            let resolved_ty = self.resolve_alias_name(&raw_ty);
            let clean = clean_cpp_dot_type(&resolved_ty);
            let tail_seg = clean.rsplit("::").next().unwrap_or(&clean);
            if !clean.is_empty()
                && !is_primitive_or_keyword(&clean)
                && !is_primitive_or_keyword(tail_seg)
                && !clean.starts_with("std::")
                && clean != "std"
                && !self.is_dependent_type_str(&clean)
            {
                object_type = Some(raw_ty);
            }
        }
        if object_type.is_none() {
            object_type = self.resolve_expr_type(&object_name, current_symbol);
        }
        if self.enhanced_graph
            && object_type.is_none()
            && annotations.get("receiver_init_callee").is_none()
            && let Some(function) = self.current_function
            && let Some(body) = find(function, "compound_statement")
            && let Some(init_callee) = self.local_init_callee(body, &object_name)
        {
            annotations.insert("receiver_init_callee".to_owned(), json!(init_callee));
        }
        if let Some(object_type) = object_type {
            if self.enhanced_graph {
                let resolved_raw = self.resolve_alias_name(&object_type);
                let cleaned = if access == "arrow" {
                    deref_cpp_arrow_type(&resolved_raw)
                } else {
                    clean_cpp_dot_type(&resolved_raw)
                };
                if !cleaned.is_empty() {
                    if self.is_dependent_type_str(&cleaned) {
                        annotations.insert("unresolved_receiver".to_owned(), Value::Bool(true));
                        annotations
                            .insert("receiver_resolution".to_owned(), json!("dependent_member"));
                    } else {
                        annotations.insert("resolved_class".to_owned(), json!(cleaned));
                    }
                }
            } else {
                // Python quirk kept on !enhanced_graph (`the_golden_fixture_matches_the_python_parser`).
                let cleaned = object_type.replace(['*', '&'], "").replace("const", "");
                annotations.insert(
                    "resolved_class".to_owned(),
                    json!(elitea_engine_core::pystr::strip(&cleaned)),
                );
            }
        }
        if self.enhanced_graph
            && object_name != "this"
            && !annotations.contains_key("resolved_class")
            && !annotations.contains_key("receiver_init_callee")
        {
            annotations.insert("unresolved_receiver".to_owned(), Value::Bool(true));
        }
        annotations
    }

    fn chained_call_or_subscript_type(
        &self,
        object: Node<'_>,
        current_symbol: &Symbol,
        annotations: &mut Map<String, Value>,
    ) -> Option<String> {
        if object.kind() == "subscript_expression" {
            let base = children(object).into_iter().next()?;
            let base_ty = self.resolve_node_type(base, current_symbol)?;
            let dealiased = self.resolve_alias_name(&base_ty);
            return extract_cpp_sequence_element_type(&dealiased);
        }
        if object.kind() != "call_expression" {
            return None;
        }
        let callee = children(object).into_iter().next()?;
        match callee.kind() {
            "field_expression" => {
                let fe_children = children(callee);
                let recv = *fe_children.first()?;
                let field_node = find(callee, "field_identifier")?;
                let method = self.text(field_node);
                let recv_ty = self.resolve_node_type(recv, current_symbol)?;
                let dealiased = self.resolve_alias_name(&recv_ty);
                if matches!(method.as_str(), "front" | "back" | "at") {
                    return extract_cpp_sequence_element_type(&dealiased);
                }
                if method == "get" {
                    let unwrapped = deref_cpp_arrow_type(&dealiased);
                    return (!unwrapped.is_empty()).then_some(unwrapped);
                }
                None
            }
            "identifier" => {
                let name = self.text(callee);
                if !name.is_empty() {
                    annotations.insert("receiver_init_callee".to_owned(), json!(name));
                }
                None
            }
            "qualified_identifier" => {
                let mut parts = Vec::new();
                collect_qualified_clean(callee, self.source, &mut parts);
                if !parts.is_empty() {
                    annotations.insert("receiver_init_callee".to_owned(), json!(parts.join("::")));
                }
                None
            }
            _ => None,
        }
    }

    fn resolve_node_type(&self, node: Node<'_>, current_symbol: &Symbol) -> Option<String> {
        match node.kind() {
            "identifier" => self.resolve_expr_type(&self.text(node), current_symbol),
            "this" => self.class_scope_stack.last().cloned(),
            "field_expression" => {
                let (base_expr, inner_field, inner_is_arrow) = self.chained_field(node)?;
                let base_ty = self.resolve_expr_type(&base_expr, current_symbol)?;
                let resolved_base = self.resolve_alias_name(&base_ty);
                let clean_base = if inner_is_arrow {
                    deref_cpp_arrow_type(&resolved_base)
                } else {
                    clean_cpp_dot_type(&resolved_base)
                };
                let owner = clean_base.rsplit("::").next().unwrap_or(&clean_base);
                self.class_fields
                    .get(&(owner.to_owned(), inner_field))
                    .cloned()
            }
            _ => None,
        }
    }

    fn resolve_expr_type(&self, object_name: &str, current_symbol: &Symbol) -> Option<String> {
        let object_type = self.resolve_non_local_expr_type(object_name, current_symbol);
        if object_type.is_some() {
            return object_type;
        }
        if let Some(function) = self.current_function {
            return find(function, "compound_statement")
                .and_then(|body| self.local_variable_type(body, object_name));
        }
        None
    }

    fn resolve_non_local_expr_type(
        &self,
        object_name: &str,
        current_symbol: &Symbol,
    ) -> Option<String> {
        if self.enhanced_graph && object_name == "this" {
            return self.class_scope_stack.last().cloned();
        }
        let candidates = self.by_name.get(object_name).map_or(&[][..], Vec::as_slice);
        let truthy_type = |index: &usize| {
            self.symbols[*index]
                .return_type
                .clone()
                .filter(|t| !t.is_empty())
        };
        let mut object_type = if self.enhanced_graph
            && let Some(function) = self.current_function
        {
            self.direct_param_type(function, object_name)
        } else {
            None
        };
        if object_type.is_none() {
            object_type = candidates
                .iter()
                .filter(|&&i| {
                    let symbol = &self.symbols[i];
                    symbol.symbol_type == SymbolType::Parameter
                        && (symbol.parent_symbol == current_symbol.full_name
                            || symbol.parent_symbol.as_deref()
                                == Some(current_symbol.name.as_str()))
                })
                .find_map(truthy_type);
        }
        if object_type.is_none() {
            if self.enhanced_graph {
                if let Some(owner_cls) = self.class_scope_stack.last().filter(|c| !c.is_empty()) {
                    let owner_suffix = format!("::{owner_cls}");
                    object_type = candidates
                        .iter()
                        .filter(|&&i| {
                            let sym = &self.symbols[i];
                            sym.symbol_type == SymbolType::Field
                                && sym
                                    .parent_symbol
                                    .as_deref()
                                    .is_some_and(|p| p == owner_cls || p.ends_with(&owner_suffix))
                        })
                        .find_map(truthy_type);
                }
            } else {
                object_type = candidates
                    .iter()
                    .filter(|&&i| self.symbols[i].symbol_type == SymbolType::Field)
                    .find_map(truthy_type);
            }
        }
        object_type
    }

    fn direct_param_type(&self, function: Node<'_>, name: &str) -> Option<String> {
        let declarator = find_function_declarator_with(function, self.enhanced_graph)?;
        let list = parameter_list_of(declarator, self.enhanced_graph)?;
        for param in children(list) {
            if param.kind() != "parameter_declaration"
                && param.kind() != "optional_parameter_declaration"
            {
                continue;
            }
            if parameter_ident_name(param, self.source) == Some(name) {
                return self.parameter_type(param);
            }
        }
        None
    }

    fn chained_field(&self, field_expr: Node<'_>) -> Option<(String, String, bool)> {
        let fe_children = children(field_expr);
        let is_arrow = fe_children.iter().any(|c| c.kind() == "->");
        let base = fe_children.first()?;
        let field = find(field_expr, "field_identifier")?;
        Some((self.text(*base), self.text(field), is_arrow))
    }

    fn resolve_alias_name(&self, name: &str) -> String {
        let mut cur = name.to_owned();
        let mut visited = HashSet::new();
        for _ in 0..MAX_CPP_ALIAS_HOPS {
            let short = cur.rsplit("::").next().unwrap_or(&cur).to_owned();
            if !visited.insert(cur.clone()) {
                break;
            }
            if let Some(next) = self.aliases.get(&cur).or_else(|| self.aliases.get(&short)) {
                cur.clone_from(next);
            } else {
                break;
            }
        }
        cur
    }

    fn method_in_class(&self, class_name: &str, method: &str) -> bool {
        self.by_name.get(method).is_some_and(|idxs| {
            idxs.iter().any(|&i| {
                let sym = &self.symbols[i];
                matches!(
                    sym.symbol_type,
                    SymbolType::Method | SymbolType::Constructor
                ) && sym
                    .parent_symbol
                    .as_deref()
                    .is_some_and(|p| p == class_name || p.ends_with(&format!("::{class_name}")))
            })
        })
    }

    /// `_find_local_variable_type`'s `search_declarations`: depth first,
    /// the first declaration that declares `name` with a type. Python
    /// searched the body again for every call; the body's declarations are
    /// indexed once here (the first declaration of each name wins, in the
    /// same depth-first order), so the answer is the same.
    fn ensure_local_cache(&self, body: Node<'_>) {
        let needs_build = self
            .local_types
            .borrow()
            .as_ref()
            .is_none_or(|(id, _, _)| *id != body.id());
        if needs_build {
            let (types, inits) = self.local_declarations(body);
            *self.local_types.borrow_mut() = Some((body.id(), types, inits));
        }
    }

    fn local_variable_type(&self, body: Node<'_>, name: &str) -> Option<String> {
        self.ensure_local_cache(body);
        self.local_types
            .borrow()
            .as_ref()
            .and_then(|(_, types, _)| types.get(name).cloned())
    }

    fn local_init_callee(&self, body: Node<'_>, name: &str) -> Option<String> {
        self.ensure_local_cache(body);
        self.local_types
            .borrow()
            .as_ref()
            .and_then(|(_, _, inits)| inits.get(name).cloned())
    }

    /// Every name a declaration under `body` declares with a type or call-init callee
    /// (first such declaration in depth-first order).
    fn local_declarations(
        &self,
        body: Node<'_>,
    ) -> (HashMap<String, String>, HashMap<String, String>) {
        let mut types: HashMap<String, String> = HashMap::new();
        let mut inits: HashMap<String, String> = HashMap::new();
        let mut stack = vec![body];
        while let Some(node) = stack.pop() {
            if node.kind() == "declaration" {
                for (name, var_type) in self.declared_types(node) {
                    types.entry(name).or_insert(var_type);
                }
                if self.enhanced_graph {
                    for (name, callee) in self.declared_call_inits(node) {
                        inits.entry(name).or_insert(callee);
                    }
                }
            } else if self.enhanced_graph
                && node.kind() == "for_range_loop"
                && let Some((name, elem_ty)) = self.range_loop_var_type(node, &types)
            {
                types.entry(name).or_insert(elem_ty);
            } else if self.enhanced_graph && node.kind() == "lambda_expression" {
                let param_list = find(node, "lambda_declarator")
                    .and_then(|d| find(d, "parameter_list"))
                    .or_else(|| find(node, "parameter_list"));
                if let Some(list) = param_list {
                    for param in children(list) {
                        if param.kind() == "parameter_declaration"
                            && let Some(name) = parameter_ident_name(param, self.source)
                            && let Some(ty) = self.parameter_type(param)
                            && ty != "auto"
                            && !ty.starts_with("const auto")
                        {
                            types.entry(name.to_owned()).or_insert(ty);
                        }
                    }
                }
            }
            stack.extend(children(node).into_iter().rev());
        }
        (types, inits)
    }

    fn range_loop_var_type(
        &self,
        node: Node<'_>,
        local_types: &HashMap<String, String>,
    ) -> Option<(String, String)> {
        let loop_children = children(node);
        let colon_pos = loop_children.iter().position(|c| c.kind() == ":")?;
        let mut var_name: Option<String> = None;
        let mut var_ty: Option<String> = None;
        let mut is_auto = false;
        for c in &loop_children[..colon_pos] {
            match c.kind() {
                "placeholder_type_specifier" => is_auto = true,
                k if TYPE_KINDS.contains(&k) => var_ty = Some(self.text(*c)),
                "identifier" => var_name = Some(self.text(*c)),
                "reference_declarator" | "pointer_declarator" => {
                    if let Some(id) = find(*c, "identifier") {
                        var_name = Some(self.text(id));
                    }
                }
                _ => {}
            }
        }
        let name = var_name.filter(|n| !n.is_empty())?;
        if !is_auto && let Some(explicit) = var_ty.filter(|t| !t.is_empty()) {
            return Some((name, explicit));
        }
        let range_expr = loop_children[colon_pos + 1..].iter().copied().find(|c| {
            !matches!(
                c.kind(),
                ")" | "compound_statement" | "expression_statement"
            )
        })?;
        let container_ty = match range_expr.kind() {
            "identifier" => {
                let col_name = self.text(range_expr);
                local_types.get(&col_name).cloned().or_else(|| {
                    self.current
                        .and_then(|i| self.resolve_non_local_expr_type(&col_name, &self.symbols[i]))
                })
            }
            "field_expression" => {
                let (base_expr, inner_field, inner_is_arrow) = self.chained_field(range_expr)?;
                let base_ty = local_types.get(&base_expr).cloned().or_else(|| {
                    self.current.and_then(|i| {
                        self.resolve_non_local_expr_type(&base_expr, &self.symbols[i])
                    })
                })?;
                let resolved_base = self.resolve_alias_name(&base_ty);
                let clean_base = if inner_is_arrow {
                    deref_cpp_arrow_type(&resolved_base)
                } else {
                    clean_cpp_dot_type(&resolved_base)
                };
                let owner = clean_base.rsplit("::").next().unwrap_or(&clean_base);
                self.class_fields
                    .get(&(owner.to_owned(), inner_field))
                    .cloned()
            }
            _ => None,
        }?;
        let dealiased = self.resolve_alias_name(&container_ty);
        let elem = extract_cpp_sequence_element_type(&dealiased)?;
        Some((name, elem))
    }

    fn declared_call_inits(&self, node: Node<'_>) -> Vec<(String, String)> {
        let mut out = Vec::new();
        let node_children = children(node);
        let is_auto = node_children
            .iter()
            .any(|c| c.kind() == "placeholder_type_specifier");
        if !is_auto {
            return out;
        }
        for child in node_children {
            if child.kind() != "init_declarator" {
                continue;
            }
            let init_children = children(child);
            let Some(var_id) = init_children.first().and_then(|c| {
                if c.kind() == "identifier" {
                    Some(*c)
                } else {
                    find(*c, "identifier")
                }
            }) else {
                continue;
            };
            let var_name = self.text(var_id);
            if let Some(expr) = init_children.last()
                && let Some(callee) = self.call_init_expr_name(*expr)
            {
                out.push((var_name, callee));
            }
        }
        out
    }

    fn call_init_expr_name(&self, expr: Node<'_>) -> Option<String> {
        match expr.kind() {
            "compound_literal_expression" => self.compound_literal_type_name(expr),
            "new_expression" => find_any(
                expr,
                &["type_identifier", "qualified_identifier", "template_type"],
            )
            .and_then(|n| match n.kind() {
                "type_identifier" => Some(self.text(n)),
                "qualified_identifier" => {
                    let mut parts = Vec::new();
                    collect_qualified_clean(n, self.source, &mut parts);
                    (!parts.is_empty()).then(|| parts.join("::"))
                }
                "template_type" => find(n, "type_identifier").map(|t| self.text(t)),
                _ => None,
            }),
            "call_expression" => {
                let func = children(expr).into_iter().next()?;
                match func.kind() {
                    "identifier" => Some(self.text(func)),
                    "qualified_identifier" => {
                        let mut parts = Vec::new();
                        collect_qualified_clean(func, self.source, &mut parts);
                        (!parts.is_empty()).then(|| parts.join("::"))
                    }
                    "template_function" | "template_type" => {
                        let raw_parts = qualified_parts_from_node(func, self.source);
                        let name = raw_parts.join("::");
                        if is_smart_pointer_factory(&name, true)
                            && let Some(targ) = find(func, "template_argument_list")
                            && let Some(t) = find_any(
                                targ,
                                &["type_descriptor", "type_identifier", "qualified_identifier"],
                            )
                        {
                            if let Some(id) = find(t, "type_identifier") {
                                return Some(self.text(id));
                            }
                            return Some(self.text(t));
                        }
                        find_any(func, &["type_identifier", "identifier"]).map(|t| self.text(t))
                    }
                    _ => None,
                }
            }
            _ => None,
        }
    }

    fn compound_literal_type_name(&self, node: Node<'_>) -> Option<String> {
        let ty = find_any(
            node,
            &["type_identifier", "template_type", "qualified_identifier"],
        )?;
        match ty.kind() {
            "type_identifier" => Some(self.text(ty)),
            "template_type" => find(ty, "type_identifier").map(|t| self.text(t)),
            "qualified_identifier" => {
                let mut parts = Vec::new();
                collect_qualified_clean(ty, self.source, &mut parts);
                (!parts.is_empty()).then(|| parts.join("::"))
            }
            _ => None,
        }
    }

    fn is_known_macro_type_name(&self, name: &str) -> bool {
        if !self.enhanced_graph {
            return false;
        }
        if self.macro_table.is_some_and(|mt| mt.is_macro(name)) {
            return true;
        }
        self.single(name, name).is_some_and(|i| {
            let sym = &self.symbols[i];
            if sym.symbol_type != SymbolType::Macro {
                return false;
            }
            let has_type = self.by_name.get(sym.name.as_str()).is_some_and(|idxs| {
                idxs.iter().any(|&j| {
                    matches!(
                        self.symbols[j].symbol_type,
                        SymbolType::Class
                            | SymbolType::Struct
                            | SymbolType::Enum
                            | SymbolType::TypeAlias
                            | SymbolType::Interface
                    )
                })
            });
            !has_type
        })
    }

    fn compound_literal_creation(&mut self, node: Node<'_>) {
        let Some(current) = self.current_name() else {
            return;
        };
        let Some(ty) = self
            .compound_literal_type_name(node)
            .filter(|t| !t.is_empty() && !is_keyword(t) && !self.is_known_macro_type_name(t))
        else {
            return;
        };
        let mut annotations = Map::new();
        annotations.insert("creation_type".to_owned(), json!("temporary"));
        annotations.insert("creation_context".to_owned(), json!("compound_literal"));
        self.push(&current, &ty, RelationshipType::Creates, node, annotations);
    }

    fn validate_declared_record_type(&self, raw_ty: &str) -> Option<String> {
        let trimmed = raw_ty.trim();
        if trimmed.is_empty()
            || trimmed == "auto"
            || trimmed.starts_with("auto ")
            || is_raw_pointer_or_array_type(trimmed)
        {
            return None;
        }
        let resolved = self.resolve_alias_name(trimmed);
        if is_raw_pointer_or_array_type(&resolved) {
            return None;
        }
        let cleaned = clean_cpp_dot_type(&resolved);
        let tail = cleaned.rsplit("::").next().unwrap_or(&cleaned);
        if cleaned.is_empty()
            || is_primitive_or_keyword(&cleaned)
            || is_primitive_or_keyword(tail)
            || matches!(tail, "string" | "wstring" | "string_view" | "nullptr_t")
            || cleaned.starts_with("std::")
            || cleaned.starts_with("__")
            || cleaned == "std"
            || self.is_dependent_type_str(&cleaned)
        {
            return None;
        }
        Some(cleaned)
    }

    fn is_declared_param_or_local(&self, ident: &str) -> bool {
        let Some(function) = self.current_function else {
            return false;
        };
        if self.direct_param_type(function, ident).is_some() {
            return true;
        }
        find(function, "compound_statement").is_some_and(|body| {
            self.local_variable_type(body, ident).is_some()
                || self.local_init_callee(body, ident).is_some()
        })
    }

    /// Strict declared operand type: `(Some(concrete_record), None)` when the
    /// expression has a known non-pointer, non-primitive, non-`std`,
    /// non-dependent record type in this file; `(None, Some(field_name))` when
    /// it is a bare identifier or `this->f` inside a class body that was NOT
    /// declared locally (allowing `mod.rs` to look up inherited/cross-header
    /// fields); or `None` for literals, pointers, `auto`, or unknown expressions.
    fn strict_declared_operand_type(
        &self,
        mut expr: Node<'_>,
        current_symbol: &Symbol,
    ) -> Option<(Option<String>, Option<String>)> {
        while expr.kind() == "parenthesized_expression" {
            let mut cursor = expr.walk();
            let inner = expr
                .named_children(&mut cursor)
                .find(|c| c.kind() != "comment")?;
            expr = inner;
        }
        match expr.kind() {
            "identifier" => {
                let ident = self.text(expr);
                if ident == "this" {
                    return None;
                }
                if let Some(raw_ty) = self.resolve_expr_type(&ident, current_symbol) {
                    return self
                        .validate_declared_record_type(&raw_ty)
                        .map(|c| (Some(c), None));
                }
                if self.class_scope_stack.last().is_some()
                    && !self.is_declared_param_or_local(&ident)
                {
                    return Some((None, Some(ident)));
                }
                None
            }
            "pointer_expression" => {
                let ch = children(expr);
                if ch.len() == 2 && self.text(ch[0]) == "*" && self.text(ch[1]) == "this" {
                    return self
                        .class_scope_stack
                        .last()
                        .and_then(|c| self.validate_declared_record_type(c))
                        .map(|c| (Some(c), None));
                }
                None
            }
            "field_expression" => {
                let (base_expr, inner_field, inner_is_arrow) = self.chained_field(expr)?;
                if base_expr == "this" {
                    if let Some(owner_cls) = self.class_scope_stack.last().filter(|c| !c.is_empty())
                    {
                        let owner = owner_cls.rsplit("::").next().unwrap_or(owner_cls);
                        if let Some(ft) = self
                            .class_fields
                            .get(&(owner.to_owned(), inner_field.clone()))
                        {
                            return self
                                .validate_declared_record_type(ft)
                                .map(|c| (Some(c), None));
                        }
                        return Some((None, Some(inner_field)));
                    }
                    return None;
                }
                let base_ty = self.resolve_expr_type(&base_expr, current_symbol)?;
                let resolved_base = self.resolve_alias_name(&base_ty);
                let clean_base = if inner_is_arrow {
                    deref_cpp_arrow_type(&resolved_base)
                } else {
                    clean_cpp_dot_type(&resolved_base)
                };
                if clean_base.is_empty() || self.is_dependent_type_str(&clean_base) {
                    return None;
                }
                let owner = clean_base.rsplit("::").next().unwrap_or(&clean_base);
                let ft = self.class_fields.get(&(owner.to_owned(), inner_field))?;
                self.validate_declared_record_type(ft)
                    .map(|c| (Some(c), None))
            }
            "unary_expression" => {
                let ch = children(expr);
                if ch.len() >= 2 && self.text(ch[0]) == "-" {
                    self.strict_declared_operand_type(ch[ch.len() - 1], current_symbol)
                } else {
                    None
                }
            }
            "binary_expression" => {
                let ch = children(expr);
                if ch.len() == 3 && matches!(self.text(ch[1]).as_str(), "+" | "-") {
                    let l = self.strict_declared_operand_type(ch[0], current_symbol)?;
                    let r = self.strict_declared_operand_type(ch[2], current_symbol)?;
                    if let (Some(lt), Some(rt)) = (l.0, r.0)
                        && lt == rt
                    {
                        return Some((Some(lt), None));
                    }
                }
                None
            }
            _ => None,
        }
    }

    fn parse_operator_node(
        &self,
        node: Node<'t>,
    ) -> Option<(String, u16, Option<Node<'t>>, Option<Node<'t>>)> {
        let mut cursor = node.walk();
        let named: Vec<Node<'t>> = node.named_children(&mut cursor).collect();
        let all_ch = children(node);
        match node.kind() {
            "binary_expression" => {
                if all_ch.len() != 3 {
                    return None;
                }
                let op = self.text(all_ch[1]);
                if !matches!(
                    op.as_str(),
                    "+" | "-"
                        | "*"
                        | "/"
                        | "%"
                        | "^"
                        | "&"
                        | "|"
                        | "<<"
                        | ">>"
                        | "=="
                        | "!="
                        | "<"
                        | ">"
                        | "<="
                        | ">="
                        | "<=>"
                ) {
                    return None;
                }
                Some((op, 2, Some(all_ch[0]), Some(all_ch[2])))
            }
            "assignment_expression" => {
                if all_ch.len() != 3 {
                    return None;
                }
                let op = self.text(all_ch[1]);
                if !matches!(
                    op.as_str(),
                    "+=" | "-=" | "*=" | "/=" | "%=" | "|=" | "&=" | "^=" | "<<=" | ">>="
                ) {
                    return None;
                }
                Some((op, 2, Some(all_ch[0]), Some(all_ch[2])))
            }
            "subscript_expression" => {
                let base = named.first().copied()?;
                Some(("[]".to_owned(), 2, Some(base), named.get(1).copied()))
            }
            "unary_expression" => {
                if all_ch.len() < 2 {
                    return None;
                }
                let op = self.text(all_ch[0]);
                if !matches!(op.as_str(), "-" | "~" | "!") {
                    return None;
                }
                Some((op, 1, Some(all_ch[all_ch.len() - 1]), None))
            }
            "pointer_expression" => {
                if all_ch.len() < 2 {
                    return None;
                }
                let op = self.text(all_ch[0]);
                let operand = all_ch[all_ch.len() - 1];
                if op != "*" || self.text(operand) == "this" {
                    return None;
                }
                Some((op, 1, Some(operand), None))
            }
            "update_expression" => {
                if all_ch.len() < 2 {
                    return None;
                }
                let first = self.text(all_ch[0]);
                let last = self.text(all_ch[all_ch.len() - 1]);
                if matches!(first.as_str(), "++" | "--") {
                    Some((first, 1, Some(all_ch[all_ch.len() - 1]), None))
                } else if matches!(last.as_str(), "++" | "--") {
                    Some((last, 1, Some(all_ch[0]), None))
                } else {
                    None
                }
            }
            _ => None,
        }
    }

    fn operator_expression(&mut self, node: Node<'t>) {
        let Some(current_idx) = self.current else {
            return;
        };
        let Some(current) = self.current_name() else {
            return;
        };
        let Some((op_tok, op_arity, lhs_node, rhs_node)) = self.parse_operator_node(node) else {
            return;
        };
        let current_symbol = self.symbols[current_idx].clone();

        let lhs_info = lhs_node.and_then(|n| self.strict_declared_operand_type(n, &current_symbol));
        let rhs_info = rhs_node.and_then(|n| self.strict_declared_operand_type(n, &current_symbol));

        if matches!(
            node.kind(),
            "assignment_expression"
                | "subscript_expression"
                | "unary_expression"
                | "pointer_expression"
                | "update_expression"
        ) && lhs_info.is_none()
        {
            return;
        }
        if lhs_info.is_none() && rhs_info.is_none() {
            return;
        }

        let target = format!("operator{op_tok}");
        let mut annotations = Map::new();
        annotations.insert("call_type".to_owned(), json!("operator_call"));
        annotations.insert("is_operator_call".to_owned(), Value::Bool(true));
        annotations.insert("op_arity".to_owned(), json!(op_arity));
        if let Some((ty, fld)) = lhs_info {
            if let Some(t) = ty {
                annotations.insert("op_lhs_type".to_owned(), json!(t));
            }
            if let Some(f) = fld {
                annotations.insert("op_lhs_field".to_owned(), json!(f));
            }
        }
        if let Some((ty, fld)) = rhs_info {
            if let Some(t) = ty {
                annotations.insert("op_rhs_type".to_owned(), json!(t));
            }
            if let Some(f) = fld {
                annotations.insert("op_rhs_field".to_owned(), json!(f));
            }
        }
        self.push(
            &current,
            &target,
            RelationshipType::Calls,
            node,
            annotations,
        );
    }

    fn emit_macro_body_callees(&mut self, current: &str, macro_name: &str, node: Node<'_>) {
        let Some(callees) = self
            .macro_table
            .map(|mt| mt.callees_of(macro_name).to_vec())
            .filter(|c| !c.is_empty())
        else {
            return;
        };
        for callee in callees {
            let dealiased = self.resolve_alias_name(&callee);
            let target_sym = self
                .single(&dealiased, &dealiased)
                .or_else(|| self.single(&callee, &callee));
            let is_ctor = target_sym.is_some_and(|i| {
                matches!(
                    self.symbols[i].symbol_type,
                    SymbolType::Class | SymbolType::Struct
                )
            });
            let mut annotations = Map::new();
            annotations.insert("macro_expanded".to_owned(), json!(macro_name));
            let rel_type = if is_ctor {
                RelationshipType::Creates
            } else {
                RelationshipType::Calls
            };
            self.push(current, &callee, rel_type, node, annotations);
        }
    }

    /// What `search_declarations` finds in one `declaration` for each name
    /// it declares, in one pass. Python ran the pass once per name: a type
    /// child sets the type for every name, a pointer or reference
    /// declarator then decorates it for its own name only.
    fn declared_types(&self, node: Node<'_>) -> Vec<(String, String)> {
        /// Per name: declared at all, and its own decorated type with the
        /// type child it decorates (by count).
        type Own = (bool, Option<(Option<String>, usize)>);
        let mut base: Option<String> = None;
        let mut epoch = 0usize;
        let mut names: IndexMap<&str, Own> = IndexMap::new();
        let decorate = |own: &mut Own, base: &Option<String>, epoch: usize, suffix: &str| {
            own.0 = true;
            let current = match &own.1 {
                Some((own_type, at)) if *at == epoch => own_type.clone(),
                _ => base.clone(),
            };
            let decorated = current
                .filter(|t| !t.is_empty())
                .map(|t| format!("{t}{suffix}"));
            own.1 = Some((decorated, epoch));
        };
        for child in children(node) {
            match child.kind() {
                "type_identifier"
                | "qualified_identifier"
                | "primitive_type"
                | "template_type"
                | "sized_type_specifier"
                | "placeholder_type_specifier" => {
                    base = Some(self.text(child));
                    epoch += 1;
                }
                "init_declarator" => {
                    let Some(declarator) = children(child).into_iter().next() else {
                        continue;
                    };
                    match declarator.kind() {
                        "pointer_declarator" => {
                            if let Some(id) = find(declarator, "identifier") {
                                let stars =
                                    "*".repeat(self.source.text(declarator).matches('*').count());
                                let own = names.entry(self.source.text(id)).or_default();
                                decorate(own, &base, epoch, &stars);
                            }
                        }
                        "reference_declarator" => {
                            if let Some(id) = find(declarator, "identifier") {
                                let own = names.entry(self.source.text(id)).or_default();
                                decorate(own, &base, epoch, "&");
                            }
                        }
                        "identifier" => {
                            names.entry(self.source.text(declarator)).or_default().0 = true;
                        }
                        _ => {}
                    }
                }
                "identifier" => {
                    names.entry(self.source.text(child)).or_default().0 = true;
                }
                "function_declarator" if self.enhanced_graph => {
                    if let Some(id) = find(child, "identifier") {
                        names.entry(self.source.text(id)).or_default().0 = true;
                    }
                }
                _ => {}
            }
        }
        names
            .into_iter()
            .filter(|(_, (declared, _))| *declared)
            .filter_map(|(name, (_, own))| {
                let var_type = match own {
                    Some((own_type, at)) if at == epoch => own_type,
                    _ => base.clone(),
                };
                var_type
                    .filter(|t| !t.is_empty())
                    .map(|t| (name.to_owned(), t))
            })
            .collect()
    }

    fn field_access(&mut self, node: Node<'_>) {
        let Some(current) = self.current_name() else {
            return;
        };
        let Some(field) = find(node, "field_identifier") else {
            return;
        };
        let field_name = self.text(field);
        let target = self
            .by_name
            .get(field_name.as_str())
            .and_then(|indexes| {
                indexes.iter().find_map(|&i| {
                    let symbol = &self.symbols[i];
                    (symbol.symbol_type == SymbolType::Field)
                        .then(|| symbol.full_name.clone())
                        .flatten()
                        .filter(|f| !f.is_empty())
                })
            })
            .unwrap_or_else(|| field_name.clone());
        let mut annotations = reference_type("field_access");
        annotations.insert("field_name".to_owned(), json!(field_name));
        self.push(
            &current,
            &target,
            RelationshipType::References,
            node,
            annotations,
        );
    }

    fn declaration(&mut self, node: Node<'t>) {
        // Python quirk: outside a function nothing here is visited, not
        // even a class defined in the declaration.
        let Some(current) = self.current_name() else {
            return;
        };
        let node_children = children(node);
        let is_pointer_declaration = node_children
            .iter()
            .any(|c| c.kind() == "pointer_declarator");
        let mut type_name: Option<String> = None;
        let mut is_template_instantiation = false;
        let mut template_args = Vec::new();
        for &child in &node_children {
            match child.kind() {
                "type_identifier" => {
                    let name = self.text(child);
                    if !name.is_empty() && !is_keyword(&name) {
                        self.push(
                            &current,
                            &name,
                            RelationshipType::References,
                            child,
                            Map::new(),
                        );
                    }
                    type_name = Some(name);
                }
                "qualified_identifier" => {
                    if let Some(template) = find(child, "template_type") {
                        is_template_instantiation = true;
                        type_name = self.qualified_template_name(child, None);
                        if let Some(name) = type_name.clone().filter(|n| !n.is_empty()) {
                            self.push(
                                &current,
                                &name,
                                RelationshipType::References,
                                child,
                                reference_type("template_instantiation"),
                            );
                            self.template_arguments(template, &current);
                        }
                    } else {
                        let name = qualified_parts_from_node(child, self.source).join("::");
                        if !name.is_empty() {
                            self.push(
                                &current,
                                &name,
                                RelationshipType::References,
                                child,
                                Map::new(),
                            );
                        }
                        type_name = Some(name);
                    }
                }
                "template_type" => {
                    is_template_instantiation = true;
                    if let Some(name) =
                        self.declared_template(child, &current, is_pointer_declaration)
                    {
                        type_name = Some(name);
                    }
                    if let Some(arguments) = find(child, "template_argument_list") {
                        for argument in children(arguments) {
                            if argument.kind() == "type_descriptor"
                                && let Some(id) = find(argument, "type_identifier")
                            {
                                template_args.push(self.text(id));
                            }
                        }
                    }
                }
                _ => {}
            }
        }
        if let Some(type_name) =
            type_name.filter(|t| !t.is_empty() && !self.is_known_macro_type_name(t))
        {
            let creation = Creation {
                type_name: &type_name,
                is_template: is_template_instantiation,
                template_args: &template_args,
                current: &current,
            };
            self.declared_creations(&node_children, &creation);
        }
        for child in node_children {
            self.visit(child, Some(node.kind()));
        }
    }

    /// A declaration's `Tmpl<Args>` type: `references` the template,
    /// `instantiates` it unless only a pointer is declared, then
    /// `references` its arguments. `None` without a template name.
    fn declared_template(
        &mut self,
        template: Node<'_>,
        current: &str,
        is_pointer_declaration: bool,
    ) -> Option<String> {
        let name = self.text(find(template, "type_identifier")?);
        self.push(
            current,
            &name,
            RelationshipType::References,
            template,
            reference_type("template_instantiation"),
        );
        if !is_pointer_declaration {
            let args = self.instantiation_arguments(template);
            let mut annotations = Map::new();
            if !args.is_empty() {
                annotations.insert("type_args".to_owned(), json!(args));
            }
            self.push(
                current,
                &name,
                RelationshipType::Instantiates,
                template,
                annotations,
            );
        }
        self.template_arguments(template, current);
        Some(name)
    }

    /// The `creates` edges of a declaration of a value: `T x(args)` per
    /// init declarator, else `T x;` (default construction).
    fn declared_creations(&mut self, node_children: &[Node<'_>], creation: &Creation<'_>) {
        let mut has_declarator = false;
        for &child in node_children {
            match child.kind() {
                "init_declarator" => {
                    self.stack_creation(
                        child,
                        creation.type_name,
                        creation.is_template,
                        creation.current,
                    );
                    has_declarator = true;
                }
                "function_declarator" if self.enhanced_graph => {
                    has_declarator = true;
                    let mut annotations = Map::new();
                    annotations.insert("creation_type".to_owned(), json!("stack"));
                    annotations.insert("construction".to_owned(), json!("direct"));
                    annotations.insert("creation_context".to_owned(), json!("statement"));
                    if creation.is_template {
                        annotations.insert("template_instantiation".to_owned(), Value::Bool(true));
                    }
                    self.push(
                        creation.current,
                        creation.type_name,
                        RelationshipType::Creates,
                        child,
                        annotations,
                    );
                }
                "pointer_declarator" => has_declarator = true,
                _ => {}
            }
        }
        if has_declarator {
            return;
        }
        let Some(identifier) = node_children.iter().find(|c| c.kind() == "identifier") else {
            return;
        };
        let mut annotations = Map::new();
        annotations.insert("creation_type".to_owned(), json!("stack"));
        annotations.insert("construction".to_owned(), json!("default"));
        annotations.insert("creation_context".to_owned(), json!("statement"));
        if creation.is_template {
            annotations.insert("template_instantiation".to_owned(), Value::Bool(true));
            if !creation.template_args.is_empty() {
                annotations.insert("template_args".to_owned(), json!(creation.template_args));
            }
        }
        self.push(
            creation.current,
            creation.type_name,
            RelationshipType::Creates,
            *identifier,
            annotations,
        );
    }

    /// The `type_args` of an `instantiates` edge.
    fn instantiation_arguments(&self, template: Node<'_>) -> Vec<String> {
        let Some(arguments) = find(template, "template_argument_list") else {
            return Vec::new();
        };
        let mut args = Vec::new();
        for argument in children(arguments) {
            match argument.kind() {
                "type_identifier" | "qualified_identifier" => args.push(self.text(argument)),
                "type_descriptor" => {
                    let chosen = find(argument, "primitive_type")
                        .or_else(|| find(argument, "type_identifier"))
                        .unwrap_or(argument);
                    args.push(self.text(chosen));
                }
                _ => {}
            }
        }
        args
    }

    /// `_extract_stack_creation`: `T x(args)` / `T x{args}` only.
    fn stack_creation(
        &mut self,
        init: Node<'_>,
        type_name: &str,
        is_template: bool,
        current: &str,
    ) {
        let init_children = children(init);
        if init_children
            .iter()
            .any(|c| matches!(c.kind(), "pointer_declarator" | "reference_declarator"))
        {
            return;
        }
        let explicit = init_children
            .iter()
            .find(|c| {
                matches!(
                    c.kind(),
                    "argument_list" | "initializer_list" | "call_expression" | "new_expression"
                )
            })
            .is_some_and(|c| matches!(c.kind(), "argument_list" | "initializer_list"));
        if explicit {
            let mut annotations = Map::new();
            annotations.insert("creation_type".to_owned(), json!("stack"));
            annotations.insert("construction".to_owned(), json!("explicit"));
            annotations.insert("creation_context".to_owned(), json!("statement"));
            if is_template {
                annotations.insert("template_instantiation".to_owned(), Value::Bool(true));
            }
            self.push(
                current,
                type_name,
                RelationshipType::Creates,
                init,
                annotations,
            );
        }
    }

    fn identifier(&mut self, node: Node<'_>) {
        let Some(current) = self.current else {
            return;
        };
        let name = self.text(node);
        if is_keyword(&name) || name == self.symbols[current].name {
            return;
        }
        if self.single(&name, &name).is_some() || starts_upper(&name) {
            let source = self.name_of(current);
            self.push(
                &source,
                &name,
                RelationshipType::References,
                node,
                Map::new(),
            );
        }
    }

    fn template_declaration(&mut self, node: Node<'t>) {
        let mut params = if self.enhanced_graph {
            self.template_params.clone()
        } else {
            Vec::new()
        };
        if let Some(list) = find(node, "template_parameter_list") {
            for child in children(list) {
                let match_kind = if self.enhanced_graph {
                    matches!(
                        child.kind(),
                        "type_parameter_declaration"
                            | "parameter_declaration"
                            | "optional_type_parameter_declaration"
                            | "variadic_type_parameter_declaration"
                    )
                } else {
                    matches!(
                        child.kind(),
                        "type_parameter_declaration" | "parameter_declaration"
                    )
                };
                if match_kind
                    && let Some(name) = template_param_name(child, self.source)
                    && (!self.enhanced_graph || !params.contains(&name))
                {
                    params.push(name);
                }
            }
        }
        let old = std::mem::replace(&mut self.template_params, params);
        for child in children(node) {
            if !matches!(child.kind(), "template" | "template_parameter_list") {
                self.visit(child, Some(node.kind()));
            }
        }
        self.template_params = old;
    }

    /// `visit_template_type`: `specializes` from the class for a base
    /// template, else `references` from the current symbol; then each
    /// DIRECT type argument.
    fn template_type(&mut self, node: Node<'_>) {
        let Some(name_node) = find(node, "type_identifier") else {
            return;
        };
        let template_name = self.text(name_node);
        let Some(arguments) = find(node, "template_argument_list") else {
            return;
        };
        if self.in_base_clause
            && let Some(class) = self.scope_stack.last().cloned()
        {
            self.push(
                &class,
                &template_name,
                RelationshipType::Specializes,
                node,
                Map::new(),
            );
        } else if let Some(current) = self.current_name() {
            self.push(
                &current,
                &template_name,
                RelationshipType::References,
                node,
                Map::new(),
            );
        }
        let Some(current) = self.current_name() else {
            return;
        };
        let template_params: HashSet<String> = self.template_params.iter().cloned().collect();
        for child in children(arguments) {
            if matches!(child.kind(), "type_identifier" | "qualified_identifier") {
                let argument = self.text(child);
                if !is_keyword(&argument) && !template_params.contains(&argument) {
                    self.push(
                        &current,
                        &argument,
                        RelationshipType::References,
                        child,
                        Map::new(),
                    );
                }
            }
        }
    }

    fn template_instantiation(&mut self, node: Node<'_>) {
        let mut template_name: Option<String> = None;
        let mut type_args = Vec::new();
        self.find_instantiated(node, &mut template_name, &mut type_args);
        let Some(template_name) = template_name.filter(|n| !n.is_empty()) else {
            return;
        };
        let source = self.current_name().unwrap_or_else(|| self.stem.to_owned());
        let mut annotations = Map::new();
        if !type_args.is_empty() {
            annotations.insert("type_args".to_owned(), json!(type_args));
        }
        self.push(
            &source,
            &template_name,
            RelationshipType::Instantiates,
            node,
            annotations,
        );
    }

    /// `_find_template_type`.
    fn find_instantiated(&self, node: Node<'_>, name: &mut Option<String>, args: &mut Vec<String>) {
        for child in children(node) {
            match child.kind() {
                "template_type" => {
                    if let Some(id) = find(child, "type_identifier") {
                        *name = Some(self.text(id));
                    }
                    if let Some(list) = find(child, "template_argument_list") {
                        for argument in children(list) {
                            match argument.kind() {
                                "type_identifier" | "qualified_identifier" => {
                                    args.push(self.text(argument));
                                }
                                "type_descriptor" => {
                                    let chosen =
                                        find(argument, "primitive_type").unwrap_or(argument);
                                    args.push(self.text(chosen));
                                }
                                _ => {}
                            }
                        }
                    }
                    return;
                }
                "class_specifier" | "struct_specifier" => {
                    self.find_instantiated(child, name, args);
                    if name.as_deref().is_some_and(|n| !n.is_empty()) {
                        return;
                    }
                }
                "type_identifier" | "qualified_identifier"
                    if name.as_deref().is_none_or(str::is_empty) =>
                {
                    *name = Some(self.text(child));
                }
                _ => {}
            }
        }
    }

    fn include(&mut self, node: Node<'_>) {
        let Some((path, is_system)) = include_path(node, self.source) else {
            return;
        };
        let fallback_source = if self.enhanced_graph {
            self.stem.to_owned()
        } else {
            self.file_path.to_owned()
        };
        let source = self.current_name().unwrap_or(fallback_source);
        let mut annotations = Map::new();
        annotations.insert("is_system".to_owned(), Value::Bool(is_system));
        annotations.insert("include_path".to_owned(), json!(path));
        annotations.insert(
            "include_type".to_owned(),
            json!(if is_system { "system" } else { "local" }),
        );
        self.push(
            &source,
            &format!("include::{path}"),
            RelationshipType::Imports,
            node,
            annotations,
        );
    }

    fn new_expression(&mut self, node: Node<'_>) {
        let Some(current) = self.current_name() else {
            return;
        };
        let node_children = children(node);
        let is_placement = node_children
            .get(1)
            .is_some_and(|c| c.kind() == "argument_list");
        let mut type_name: Option<String> = None;
        let mut is_array = false;
        for &child in &node_children {
            match child.kind() {
                "type_identifier" => type_name = Some(self.text(child)),
                "qualified_identifier" => {
                    if self.enhanced_graph {
                        let mut parts = Vec::new();
                        collect_qualified_clean(child, self.source, &mut parts);
                        type_name = (!parts.is_empty()).then(|| parts.join("::"));
                    } else {
                        type_name = Some(qualified_parts_from_node(child, self.source).join("::"));
                    }
                }
                "template_type" => {
                    if let Some(name) = find(child, "type_identifier") {
                        type_name = Some(self.text(name));
                    }
                }
                "new_declarator" => is_array = true,
                _ => {}
            }
        }
        let Some(type_name) = type_name
            .filter(|t| !t.is_empty() && !is_keyword(t) && !self.is_known_macro_type_name(t))
        else {
            return;
        };
        let creation = if is_placement {
            "placement_new"
        } else if is_array {
            "new_array"
        } else {
            "new"
        };
        let mut annotations = Map::new();
        annotations.insert("creation_type".to_owned(), json!(creation));
        annotations.insert("creation_context".to_owned(), json!("statement"));
        self.push(
            &current,
            &type_name,
            RelationshipType::Creates,
            node,
            annotations,
        );
    }

    fn field_initializer_list(&mut self, node: Node<'t>) {
        let Some(current) = self.current_name() else {
            return;
        };
        for child in children(node) {
            if child.kind() == "field_initializer" {
                self.field_initializer(child, &current);
            }
        }
    }

    /// `_extract_field_initializer_creation`. Python quirk: the field is
    /// looked up as `<innermost scope>::<field>`, which for an out-of-class
    /// constructor is the namespace, so it usually resolves by bare name —
    /// possibly to a parameter, whose type then names the creation.
    fn field_initializer(&mut self, node: Node<'t>, current: &str) {
        let mut field_name: Option<String> = None;
        let mut has_constructor_call = false;
        for child in children(node) {
            match child.kind() {
                "field_identifier" => field_name = Some(self.text(child)),
                "argument_list" | "initializer_list" => {
                    has_constructor_call = true;
                    if self.enhanced_graph {
                        self.visit_children(child);
                    }
                }
                _ => {}
            }
        }
        let Some(field_name) = field_name.filter(|f| !f.is_empty()) else {
            return;
        };
        if !has_constructor_call {
            return;
        }
        let index = if self.enhanced_graph {
            let owner_parent = self
                .current
                .and_then(|ci| self.symbols[ci].parent_symbol.as_deref());
            let candidates = self
                .by_name
                .get(field_name.as_str())
                .map_or(&[][..], Vec::as_slice);
            let matched = owner_parent
                .and_then(|op| {
                    candidates.iter().copied().find(|&i| {
                        self.symbols[i].symbol_type == SymbolType::Field
                            && self.symbols[i].parent_symbol.as_deref() == Some(op)
                    })
                })
                .or_else(|| {
                    let cls = self.class_scope_stack.last().filter(|c| !c.is_empty())?;
                    let cls_suffix = format!("::{cls}");
                    candidates.iter().copied().find(|&i| {
                        self.symbols[i].symbol_type == SymbolType::Field
                            && self.symbols[i]
                                .parent_symbol
                                .as_deref()
                                .is_some_and(|p| p == cls || p.ends_with(&cls_suffix))
                    })
                });
            let Some(i) = matched else {
                return;
            };
            i
        } else {
            let Some(class) = self.scope_stack.last().filter(|c| !c.is_empty()) else {
                return;
            };
            let Some(index) = self.single(&format!("{class}::{field_name}"), &field_name) else {
                return;
            };
            index
        };
        let Some(return_type) = self.symbols[index]
            .return_type
            .as_deref()
            .filter(|t| !t.is_empty())
        else {
            return;
        };
        if self.enhanced_graph && is_pointer_ref_or_array_type(return_type) {
            return;
        }
        let type_name = if self.enhanced_graph {
            clean_cpp_dot_type(return_type)
        } else {
            let cleaned = return_type.replace(['*', '&'], "");
            elitea_engine_core::pystr::strip(&cleaned).to_owned()
        };
        if type_name.is_empty() || is_keyword(&type_name) {
            return;
        }
        if self.enhanced_graph {
            let dealiased = self.resolve_alias_name(&clean_cpp_dot_type(&type_name));
            if is_keyword(&dealiased)
                || dealiased.contains('(')
                || self
                    .single(&dealiased, &dealiased)
                    .is_some_and(|i| self.symbols[i].symbol_type == SymbolType::Enum)
            {
                return;
            }
        }
        let mut annotations = Map::new();
        annotations.insert("creation_type".to_owned(), json!("initializer_list"));
        annotations.insert("creation_context".to_owned(), json!("initializer_list"));
        annotations.insert("member_name".to_owned(), json!(field_name));
        self.push(
            current,
            &type_name,
            RelationshipType::Creates,
            node,
            annotations,
        );
    }

    /// `_extract_smart_pointer_creation`.
    fn smart_pointer(
        &mut self,
        template_function: Node<'_>,
        called: &str,
        call: Node<'_>,
        current: &str,
    ) {
        let Some(arguments) = find(template_function, "template_argument_list") else {
            return;
        };
        let mut type_name: Option<String> = None;
        for child in children(arguments) {
            match child.kind() {
                "type_identifier" => {
                    type_name = Some(self.text(child));
                    break;
                }
                "type_descriptor" => {
                    if let Some(id) = find(child, "type_identifier") {
                        type_name = Some(self.text(id));
                        break;
                    }
                    // Python quirk: this inner `break` leaves only the inner
                    // loop; a later argument may still set the type.
                    for inner in children(child) {
                        match inner.kind() {
                            "template_type" => {
                                if let Some(name) = find(inner, "type_identifier") {
                                    type_name = Some(self.text(name));
                                }
                                break;
                            }
                            "qualified_identifier" => {
                                type_name = Some(self.text(inner));
                                break;
                            }
                            _ => {}
                        }
                    }
                }
                "qualified_identifier" => {
                    type_name = Some(qualified_parts_from_node(child, self.source).join("::"));
                    break;
                }
                "template_type" => {
                    if let Some(name) = find(child, "type_identifier") {
                        type_name = Some(self.text(name));
                    }
                    break;
                }
                _ => {}
            }
        }
        let Some(type_name) = type_name
            .filter(|t| !t.is_empty() && !is_keyword(t) && !self.is_known_macro_type_name(t))
        else {
            return;
        };
        let creation = if called.contains("shared") {
            "make_shared"
        } else {
            "make_unique"
        };
        let mut annotations = Map::new();
        annotations.insert("creation_type".to_owned(), json!(creation));
        annotations.insert("creation_context".to_owned(), json!("statement"));
        self.push(
            current,
            &type_name,
            RelationshipType::Creates,
            call,
            annotations,
        );
    }
}

/// What a value declaration creates.
struct Creation<'c> {
    type_name: &'c str,
    is_template: bool,
    template_args: &'c [String],
    current: &'c str,
}

fn is_smart_pointer_factory(name: &str, enhanced_graph: bool) -> bool {
    if name.is_empty() {
        return false;
    }
    if enhanced_graph {
        let short = name.rsplit("::").next().unwrap_or(name);
        short.contains("make_unique") || short.contains("make_shared")
    } else {
        name.contains("make_unique") || name.contains("make_shared")
    }
}

/// The function declarator of a definition, directly or under a pointer /
/// reference declarator (plus `operator_cast` when `enhanced_graph` is set).
fn find_function_declarator_with(node: Node<'_>, enhanced_graph: bool) -> Option<Node<'_>> {
    find(node, "function_declarator")
        .or_else(|| {
            children(node)
                .into_iter()
                .filter(|c| matches!(c.kind(), "pointer_declarator" | "reference_declarator"))
                .find_map(|c| find(c, "function_declarator"))
        })
        .or_else(|| {
            enhanced_graph
                .then(|| find(node, "operator_cast"))
                .flatten()
        })
}

fn parameter_list_of(declarator: Node<'_>, enhanced_graph: bool) -> Option<Node<'_>> {
    find(declarator, "parameter_list").or_else(|| {
        enhanced_graph
            .then(|| {
                find(declarator, "abstract_function_declarator")
                    .and_then(|a| find(a, "parameter_list"))
            })
            .flatten()
    })
}

fn parameter_ident_name<'t>(param: Node<'t>, source: &'t Source) -> Option<&'t str> {
    for child in children(param) {
        match child.kind() {
            "identifier" => return Some(source.text(child)),
            "reference_declarator"
            | "pointer_declarator"
            | "parenthesized_declarator"
            | "variadic_declarator"
            | "array_declarator" => {
                if let Some(name) = parameter_ident_name(child, source) {
                    return Some(name);
                }
            }
            _ => {}
        }
    }
    None
}

fn is_const_method(declarator: Node<'_>, source: &Source, enhanced_graph: bool) -> bool {
    if declarator.kind() == "operator_cast" && enhanced_graph {
        return find(declarator, "abstract_function_declarator")
            .into_iter()
            .flat_map(children)
            .chain(children(declarator))
            .any(|c| c.kind() == "type_qualifier" && source.text(c).contains("const"));
    }
    declarator.kind() == "function_declarator"
        && children(declarator)
            .iter()
            .any(|c| c.kind() == "type_qualifier" && source.text(*c).contains("const"))
}

fn reference_type(kind: &str) -> Map<String, Value> {
    let mut annotations = Map::new();
    annotations.insert("reference_type".to_owned(), json!(kind));
    annotations
}

/// Python truthiness of a metadata value.
fn truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(b) => *b,
        Value::Number(n) => n.as_f64().is_some_and(|f| f != 0.0),
        Value::String(s) => !s.is_empty(),
        Value::Array(a) => !a.is_empty(),
        Value::Object(o) => !o.is_empty(),
    }
}

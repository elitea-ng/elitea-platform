//! Pass one over a file: the Python `extract_symbols` (its nested
//! `SymbolExtractor`).
//!
//! It also emits the relationships the Python extractor keeps in
//! `_field_relationships`: `composition` / `aggregation` for fields,
//! `references` for function signatures, `alias_of` and `overrides`.
//! Full names use `::` here; the caller normalises them to `.` after the
//! relationship pass, as Python does.
//!
//! Python quirks kept on purpose (each marked below): an anonymous
//! namespace, a nested `a::b` namespace, an anonymous class and a class
//! named by a template specialisation are skipped with everything inside
//! them; a function body is never entered (local types are invisible), but
//! every other node is recursed into, so a `struct stat` in a parameter
//! list is a (forward-declared) struct of the file.

use super::names::{
    TYPE_KINDS, children, collect_qualified_clean, find, find_any, user_defined_types,
    user_defined_types_from_node, user_defined_types_from_str_ast,
};
use super::source::Source;
use crate::limits;
use crate::model::{Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde_json::{Map, Value, json};
use std::collections::{HashMap, HashSet};
use tree_sitter::Node;

/// Kinds whose visitor already handled the children.
const NO_RECURSE: &[&str] = &[
    "class_specifier",
    "struct_specifier",
    "function_definition",
    "namespace_definition",
    "enum_specifier",
    "template_declaration",
];

/// What pass one found.
pub(super) struct Extracted {
    pub(super) symbols: Vec<Symbol>,
    pub(super) relationships: Vec<Relationship>,
    pub(super) inline_namespaces: HashSet<String>,
    pub(super) using_namespaces: Vec<String>,
    pub(super) using_aliases: Vec<(String, String)>,
}

/// A parameter as `_extract_parameter_info` describes it.
struct Parameter {
    name: String,
    type_name: String,
    range: crate::model::Range,
}

pub(super) fn extract_with(
    root: Node<'_>,
    source: &Source,
    orig_source: &Source,
    file_path: &str,
    stem: &str,
    enhanced_graph: bool,
    ns_spans: &[(usize, usize, Vec<String>)],
) -> Extracted {
    let mut known_namespaces = HashSet::new();
    if enhanced_graph {
        for (_, _, segs) in ns_spans {
            for seg in segs {
                if !seg.is_empty() {
                    known_namespaces.insert(seg.clone());
                }
            }
        }
    }
    let mut extractor = SymbolExtractor {
        source,
        orig_source,
        file_path,
        stem,
        enhanced_graph,
        ns_spans,
        symbols: Vec::new(),
        relationships: Vec::new(),
        scope_stack: Vec::new(),
        scope_offsets: Vec::new(),
        class_scope_stack: Vec::new(),
        in_friend_decl: false,
        template_params: Vec::new(),
        class_bases: HashMap::new(),
        known_records: HashSet::new(),
        known_namespaces,
        inline_namespaces: HashSet::new(),
        using_namespaces: Vec::new(),
        using_aliases: Vec::new(),
    };
    extractor.visit(root);
    Extracted {
        symbols: extractor.symbols,
        relationships: extractor.relationships,
        inline_namespaces: extractor.inline_namespaces,
        using_namespaces: extractor.using_namespaces,
        using_aliases: extractor.using_aliases,
    }
}

struct SymbolExtractor<'s> {
    source: &'s Source,
    orig_source: &'s Source,
    file_path: &'s str,
    stem: &'s str,
    enhanced_graph: bool,
    ns_spans: &'s [(usize, usize, Vec<String>)],
    symbols: Vec<Symbol>,
    relationships: Vec<Relationship>,
    scope_stack: Vec<String>,
    scope_offsets: Vec<usize>,
    class_scope_stack: Vec<String>,
    in_friend_decl: bool,
    /// `current_template_params`; empty reads as Python's falsy `[]`/`None`.
    template_params: Vec<String>,
    /// Class full name → its base names (`class_bases`).
    class_bases: HashMap<String, Vec<String>>,
    /// Declared classes/structs/enums in this file (for `snake_case` out-of-line methods).
    known_records: HashSet<String>,
    /// Declared namespaces in this file.
    known_namespaces: HashSet<String>,
    /// Inline namespace names declared in this file.
    inline_namespaces: HashSet<String>,
    /// Namespace names imported via `using namespace ...;`.
    using_namespaces: Vec<String>,
    /// Symbol aliases imported via `using ns::Sym;`.
    using_aliases: Vec<(String, String)>,
}

impl SymbolExtractor<'_> {
    fn text(&self, node: Node<'_>) -> String {
        self.source.text(node).to_owned()
    }

    fn kept_text(&self, node: Node<'_>) -> Option<String> {
        limits::kept_text(node.byte_range().len(), || {
            self.orig_source.text(node).to_owned()
        })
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

    /// `'::'.join(scope_stack) if scope_stack else None` and the full name
    /// taking balanced macro namespaces into account under `enhanced_graph`.
    fn scoped_at(&self, name: &str, byte_pos: usize) -> (Option<String>, String) {
        let scopes = self.effective_scope_at(byte_pos, 0);
        if scopes.is_empty() {
            (None, name.to_owned())
        } else {
            let parent = scopes.join("::");
            let full = format!("{parent}::{name}");
            (Some(parent), full)
        }
    }

    fn symbol(
        &self,
        name: &str,
        symbol_type: SymbolType,
        scope: Scope,
        node_range: crate::model::Range,
    ) -> Symbol {
        Symbol::new(name, symbol_type, scope, node_range, self.file_path)
    }

    fn template_metadata(&self, metadata: &mut Map<String, Value>) {
        if !self.template_params.is_empty() {
            metadata.insert("is_template".to_owned(), Value::Bool(true));
            metadata.insert("template_params".to_owned(), json!(self.template_params));
        }
    }

    fn relationship(
        &self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        node: Node<'_>,
        annotations: Map<String, Value>,
    ) -> Relationship {
        let mut relationship = Relationship::new(source, target, rel_type, self.file_path);
        relationship.source_range = Some(Source::range(node));
        relationship.annotations = annotations;
        relationship
    }

    fn translation_unit(&mut self, node: Node<'_>) {
        if self.enhanced_graph {
            let mut module = self.symbol(
                self.stem,
                SymbolType::Module,
                Scope::Global,
                Source::range(node),
            );
            module.full_name = Some(self.stem.to_owned());
            self.symbols.push(module);
        }
        self.push_scope(self.stem.to_owned(), 0);
    }

    fn visit(&mut self, node: Node<'_>) {
        let kind = node.kind();
        if self.enhanced_graph && kind == "compound_statement" {
            return;
        }
        let handled = match kind {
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
                if Self::find_function_declarator_with(node, true).is_some()
                    && find(node, "compound_statement").is_some()
                {
                    self.function_definition(node);
                } else {
                    for child in children(node) {
                        self.visit(child);
                    }
                }
                self.in_friend_decl = prev;
                return;
            }
            "class_specifier" | "struct_specifier" | "union_specifier"
                if kind != "union_specifier"
                    || (self.enhanced_graph
                        && find_any(node, &["type_identifier", "template_type"]).is_some()) =>
            {
                let st = if kind == "class_specifier" {
                    SymbolType::Class
                } else {
                    SymbolType::Struct
                };
                self.class_or_struct(node, st);
                if kind == "union_specifier" {
                    return;
                }
                true
            }
            "enum_specifier" => {
                self.enumeration(node);
                true
            }
            "alias_declaration" => {
                self.alias(node);
                true
            }
            "type_definition" => {
                self.typedef(node);
                true
            }
            "template_declaration" => {
                self.template(node);
                true
            }
            "declaration" => {
                self.declaration(node);
                true
            }
            "function_definition" => self.function_definition(node),
            "field_declaration" => {
                self.field_declaration(node);
                true
            }
            "preproc_def" => {
                self.macro_def(node);
                true
            }
            "preproc_function_def" => {
                self.function_macro(node);
                true
            }
            "preproc_include" => {
                self.include(node);
                true
            }
            "using_declaration" if self.enhanced_graph => {
                self.using_declaration(node);
                true
            }
            _ => false,
        };
        if handled && NO_RECURSE.contains(&kind) {
            return;
        }
        for child in children(node) {
            self.visit(child);
        }
    }

    fn using_declaration(&mut self, node: Node<'_>) {
        let is_using_ns = children(node)
            .into_iter()
            .any(|c| !c.is_named() && c.kind() == "namespace");
        let Some(target_node) = find_any(node, &["qualified_identifier", "identifier"]) else {
            return;
        };
        let mut parts = Vec::new();
        if target_node.kind() == "qualified_identifier" {
            collect_qualified_clean(target_node, self.source, &mut parts);
        } else {
            let txt = self.text(target_node);
            if !txt.is_empty() {
                parts.push(txt);
            }
        }
        if parts.is_empty() {
            return;
        }
        let target = parts.join(".");
        if target == "std" || parts.first().map(String::as_str) == Some("std") {
            return;
        }
        if is_using_ns {
            self.using_namespaces.push(target);
        } else if parts.len() >= 2
            && let Some(short) = parts.last()
            && !short.is_empty()
        {
            self.using_aliases.push((short.clone(), target));
        }
    }

    /// Python quirk: only `namespace name { … }` is entered. An anonymous
    /// namespace and `namespace a::b { … }` (a `nested_namespace_specifier`)
    /// are skipped WITH their contents. Under `enhanced_graph`, both are
    /// traversed accurately.
    fn namespace(&mut self, node: Node<'_>) {
        let mut pushed = 0_usize;
        let ns_children = children(node);
        let is_inline = self.enhanced_graph
            && ns_children
                .iter()
                .take_while(|c| c.kind() != "declaration_list")
                .any(|c| c.kind() == "inline" || self.source.text(*c) == "inline");
        if self.enhanced_graph
            && let Some(nested) = find(node, "nested_namespace_specifier")
        {
            let mut parts = Vec::new();
            collect_nested_namespace_parts(nested, self.source, &mut parts, is_inline);
            for (part, part_inline) in parts {
                if !part.is_empty() {
                    self.known_namespaces.insert(part.clone());
                    if part_inline {
                        self.inline_namespaces.insert(part.clone());
                    }
                    self.push_scope(part, node.start_byte());
                    pushed += 1;
                }
            }
        } else if let Some(name_node) = find(node, "namespace_identifier") {
            let name = self.text(name_node);
            if !name.is_empty() {
                self.known_namespaces.insert(name.clone());
                if is_inline {
                    self.inline_namespaces.insert(name.clone());
                }
                self.push_scope(name, node.start_byte());
                pushed += 1;
            }
        } else if !self.enhanced_graph {
            return;
        }
        if let Some(body) = find(node, "declaration_list") {
            for child in children(body) {
                if !matches!(child.kind(), "{" | "}") {
                    self.visit(child);
                }
            }
        }
        for _ in 0..pushed {
            self.pop_scope();
        }
    }

    fn class_or_struct(&mut self, node: Node<'_>, symbol_type: SymbolType) {
        // Python quirk: only `type_identifier` is read; under `enhanced_graph`,
        // template specializations `struct formatter<T>` (`template_type`) are
        // extracted with their base template name and `Specializes` edge.
        let (name, specialization_node) = if let Some(n) = find(node, "type_identifier")
            .map(|n| self.text(n))
            .filter(|n| !n.is_empty())
        {
            (n, None)
        } else if self.enhanced_graph
            && let Some(tmpl) = find(node, "template_type")
            && let Some(base) = find(tmpl, "type_identifier")
                .map(|n| self.text(n))
                .filter(|n| !n.is_empty())
        {
            (base, Some(tmpl))
        } else {
            return;
        };
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let has_body = find(node, "field_declaration_list").is_some();
        let bases = if has_body {
            self.base_classes(node)
        } else {
            Vec::new()
        };
        let scope = if parent.is_none() {
            Scope::Global
        } else {
            Scope::Class
        };
        let mut symbol = self.symbol(&name, symbol_type, scope, Source::range(node));
        symbol.parent_symbol.clone_from(&parent);
        symbol.full_name = Some(full.clone());
        symbol.source_text = self.kept_text(node);
        self.known_records.insert(name.clone());
        self.known_records.insert(full.clone());
        if !has_body {
            symbol
                .metadata
                .insert("is_forward_declaration".to_owned(), Value::Bool(true));
            symbol
                .metadata
                .insert("declaration_kind".to_owned(), json!("forward"));
        }
        if let Some(tmpl) = specialization_node {
            symbol
                .metadata
                .insert("template_specialization".to_owned(), Value::Bool(true));
            if let Some(args_node) = find(tmpl, "template_argument_list") {
                symbol.metadata.insert(
                    "specialization_args".to_owned(),
                    Value::String(self.text(args_node)),
                );
            }
            let mut spec_ann = Map::new();
            spec_ann.insert("specialization".to_owned(), Value::Bool(true));
            let rel =
                self.relationship(&full, &name, RelationshipType::Specializes, tmpl, spec_ann);
            self.relationships.push(rel);
        }
        self.template_metadata(&mut symbol.metadata);
        self.symbols.push(symbol);
        if has_body {
            self.push_scope(name.clone(), node.start_byte());
            self.class_scope_stack.push(name);
            if !bases.is_empty() {
                self.class_bases.insert(full, bases);
            }
            for child in children(node) {
                self.visit(child);
            }
            self.class_scope_stack.pop();
            self.pop_scope();
        }
    }

    fn base_classes(&self, node: Node<'_>) -> Vec<String> {
        let mut bases = Vec::new();
        if let Some(clause) = find(node, "base_class_clause") {
            for child in children(clause) {
                match child.kind() {
                    "type_identifier" | "qualified_identifier" => bases.push(self.text(child)),
                    "template_type" => {
                        if let Some(name) = find(child, "type_identifier") {
                            bases.push(self.text(name));
                        }
                    }
                    _ => {}
                }
            }
        }
        bases
    }

    fn enumeration(&mut self, node: Node<'_>) {
        let name_node = find(node, "type_identifier");
        let is_scoped = children(node).iter().any(|c| c.kind() == "class");
        let named = name_node.map(|n| self.text(n)).filter(|n| !n.is_empty());
        let is_anonymous = named.is_none();
        let name = if let Some(name) = named {
            name
        } else {
            // `enum { a = 1 }` is named after its first enumerator.
            let first = find(node, "enumerator_list").and_then(|list| {
                children(list)
                    .into_iter()
                    .filter(|c| c.kind() == "enumerator")
                    .find_map(|e| find(e, "identifier"))
                    .map(|id| self.text(id))
            });
            match first {
                Some(first) if !first.is_empty() => format!("<anonymous_enum:{first}>"),
                _ => return,
            }
        };
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let mut symbol = self.symbol(&name, SymbolType::Enum, Scope::Class, Source::range(node));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full.clone());
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("is_enum".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("is_scoped_enum".to_owned(), Value::Bool(is_scoped));
        symbol
            .metadata
            .insert("is_anonymous".to_owned(), Value::Bool(is_anonymous));
        self.symbols.push(symbol);
        self.push_scope(name, node.start_byte());
        if let Some(list) = find(node, "enumerator_list") {
            for child in children(list) {
                if child.kind() == "enumerator" {
                    self.enumerator(child, &full);
                }
            }
        }
        self.pop_scope();
    }

    fn enumerator(&mut self, node: Node<'_>, parent: &str) {
        let Some(name_node) = find(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let mut symbol = self.symbol(
            &name,
            SymbolType::Constant,
            Scope::Class,
            Source::range(node),
        );
        symbol.full_name = Some(format!("{parent}::{name}"));
        symbol.parent_symbol = Some(parent.to_owned());
        symbol.source_text = self.kept_text(node);
        self.symbols.push(symbol);
    }

    fn alias(&mut self, node: Node<'_>) {
        let Some(name_node) = find(node, "type_identifier") else {
            return;
        };
        let name = self.text(name_node);
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let aliased_node = find(node, "type_descriptor");
        let aliased = aliased_node
            .map(|t| elitea_engine_core::pystr::strip(self.source.text(t)).to_owned());
        let mut symbol = self.symbol(
            &name,
            SymbolType::TypeAlias,
            Scope::Global,
            Source::range(node),
        );
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full.clone());
        symbol.return_type.clone_from(&aliased);
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("is_type_alias".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("aliased_type".to_owned(), json!(aliased));
        self.symbols.push(symbol);
        if let Some(aliased) = aliased.filter(|a| !a.is_empty()) {
            let udts = if self.enhanced_graph
                && let Some(td) = aliased_node
            {
                user_defined_types_from_node(td, self.source, &self.template_params)
            } else {
                user_defined_types(&aliased, &self.template_params, 0)
            };
            for (target, _) in udts {
                let mut annotations = Map::new();
                annotations.insert("alias_name".to_owned(), json!(name));
                annotations.insert("aliased_type".to_owned(), json!(aliased));
                let relationship =
                    self.relationship(&full, &target, RelationshipType::AliasOf, node, annotations);
                self.relationships.push(relationship);
            }
        }
    }

    fn typedef(&mut self, node: Node<'_>) {
        // The name: the LAST `type_identifier`, or a function-pointer
        // typedef's `(*name)`; a function declarator without that name lets
        // the search continue to earlier children.
        let mut name_node = None;
        for child in children(node).into_iter().rev() {
            match child.kind() {
                "type_identifier" => {
                    name_node = Some(child);
                    break;
                }
                "function_declarator" => {
                    if let Some(found) = find(child, "parenthesized_declarator")
                        .and_then(|p| find(p, "pointer_declarator"))
                        .and_then(|p| find(p, "type_identifier"))
                    {
                        name_node = Some(found);
                        break;
                    }
                }
                _ => {}
            }
        }
        let Some(name_node) = name_node else {
            return;
        };
        let name = self.text(name_node);
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let base_type_node = find_any(
            node,
            &[
                "qualified_identifier",
                "primitive_type",
                "struct_specifier",
                "enum_specifier",
                "type_identifier",
                "template_type",
                "sized_type_specifier",
                "placeholder_type_specifier",
            ],
        );
        let base_type = base_type_node
            .map(|c| elitea_engine_core::pystr::strip(self.source.text(c)).to_owned());
        let mut symbol = self.symbol(
            &name,
            SymbolType::TypeAlias,
            Scope::Global,
            Source::range(node),
        );
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full.clone());
        symbol.return_type.clone_from(&base_type);
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("is_typedef".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("base_type".to_owned(), json!(base_type));
        self.symbols.push(symbol);
        if let Some(base_type) = base_type.filter(|b| !b.is_empty()) {
            let udts = if self.enhanced_graph
                && let Some(bt_node) = base_type_node
            {
                user_defined_types_from_node(bt_node, self.source, &self.template_params)
            } else {
                user_defined_types(&base_type, &self.template_params, 0)
            };
            for (target, _) in udts {
                let mut annotations = Map::new();
                annotations.insert("alias_name".to_owned(), json!(name));
                annotations.insert("base_type".to_owned(), json!(base_type));
                let relationship =
                    self.relationship(&full, &target, RelationshipType::AliasOf, node, annotations);
                self.relationships.push(relationship);
            }
        }
    }

    fn template(&mut self, node: Node<'_>) {
        let mut params = if self.enhanced_graph {
            self.template_params.clone()
        } else {
            Vec::new()
        };
        if let Some(list) = find(node, "template_parameter_list") {
            for child in children(list) {
                if matches!(
                    child.kind(),
                    "type_parameter_declaration"
                        | "parameter_declaration"
                        | "optional_type_parameter_declaration"
                        | "variadic_type_parameter_declaration"
                ) && let Some(name) = template_param_name(child, self.source)
                    && (!self.enhanced_graph || !params.contains(&name))
                {
                    params.push(name);
                }
            }
        }
        let old = std::mem::replace(&mut self.template_params, params);
        for child in children(node) {
            match child.kind() {
                "class_specifier"
                | "struct_specifier"
                | "function_definition"
                | "alias_declaration"
                | "type_definition" => self.visit(child),
                "template_declaration" | "friend_declaration" if self.enhanced_graph => {
                    self.visit(child);
                }
                "declaration" => self.template_method_declaration(child),
                "ERROR" if self.enhanced_graph => {
                    for inner in children(child) {
                        match inner.kind() {
                            "class_specifier"
                            | "struct_specifier"
                            | "function_definition"
                            | "alias_declaration"
                            | "type_definition"
                            | "template_declaration"
                            | "friend_declaration" => self.visit(inner),
                            "declaration" => self.template_method_declaration(inner),
                            _ => {}
                        }
                    }
                }
                _ => {}
            }
        }
        self.template_params = old;
    }

    /// `_handle_template_method_declaration`: no `source_text`, but
    /// parameters and signature relationships.
    fn template_method_declaration(&mut self, node: Node<'_>) {
        let Some(declarator) = (if self.enhanced_graph {
            Self::find_function_declarator_with(node, true)
        } else {
            find(node, "function_declarator")
        }) else {
            return;
        };
        let is_friend_fn = self.enhanced_graph
            && (self.in_friend_decl
                || children(node)
                    .iter()
                    .any(|c| c.kind() == "friend" || self.source.text(*c) == "friend"));
        let (name, parent, full, symbol_type) = if self.enhanced_graph
            && let Some(parts) = self.qualified_parts(declarator).filter(|p| p.len() > 1)
        {
            let name = parts[parts.len() - 1].clone();
            let friend_non_op = is_friend_fn && !name.starts_with("operator");
            let mut absolute = if friend_non_op {
                self.effective_scope_at(node.start_byte(), self.class_scope_stack.len())
            } else {
                self.effective_scope_at(node.start_byte(), 0)
            };
            absolute.extend(parts.iter().cloned());
            let parent = absolute[..absolute.len() - 1].join("::");
            let full = absolute.join("::");
            (name, Some(parent), full, SymbolType::Method)
        } else {
            let Some(name) = self.function_name(declarator).filter(|n| !n.is_empty()) else {
                return;
            };
            if is_friend_fn && !name.starts_with("operator") {
                let ns_scope =
                    self.scope_prefix_string(node.start_byte(), self.class_scope_stack.len());
                if ns_scope.is_empty() {
                    (name.clone(), None, name, SymbolType::Function)
                } else {
                    (
                        name.clone(),
                        Some(ns_scope.clone()),
                        format!("{ns_scope}::{name}"),
                        SymbolType::Function,
                    )
                }
            } else {
                let (parent, full) = self.scoped_at(&name, node.start_byte());
                let symbol_type = if self.class_scope_stack.is_empty() {
                    SymbolType::Function
                } else {
                    SymbolType::Method
                };
                (name, parent, full, symbol_type)
            }
        };
        let return_type = self.return_type(node);
        let parameters = self.parameters(declarator);
        let parameter_types: Vec<String> = parameters.iter().map(|p| p.type_name.clone()).collect();
        let mut symbol = self.symbol(&name, symbol_type, Scope::Function, Source::range(node));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full.clone());
        symbol.return_type.clone_from(&return_type);
        symbol.parameter_types.clone_from(&parameter_types);
        self.template_metadata(&mut symbol.metadata);
        if self.enhanced_graph {
            let (min_arity, max_arity) = self.arity_bounds(declarator);
            symbol
                .metadata
                .insert("min_arity".to_owned(), json!(min_arity));
            symbol
                .metadata
                .insert("max_arity".to_owned(), json!(max_arity));
        }
        self.symbols.push(symbol);
        self.signature_relationships(&full, return_type.as_deref(), &parameter_types, node);
        self.parameter_symbols(&parameters, &full, false);
    }

    /// `_extract_function_name`: the first name-like child.
    fn function_name(&self, declarator: Node<'_>) -> Option<String> {
        if self.enhanced_graph && declarator.kind() == "operator_cast" {
            let raw = self.text(declarator);
            let head = raw.split('(').next().unwrap_or(&raw).trim();
            if let Some((_, op_tail)) = head.rsplit_once("::operator") {
                return Some(super::names::normalize_cpp_operator_name(&format!(
                    "operator{op_tail}"
                )));
            }
            return (!head.is_empty()).then(|| super::names::normalize_cpp_operator_name(head));
        }
        for child in children(declarator) {
            match child.kind() {
                "identifier" | "field_identifier" => return Some(self.text(child)),
                "operator_name" => {
                    let txt = self.text(child);
                    return Some(if self.enhanced_graph {
                        super::names::normalize_cpp_operator_name(&txt)
                    } else {
                        txt
                    });
                }
                "destructor_name" | "operator_cast" if self.enhanced_graph => {
                    let raw = self.text(child);
                    let head = raw.split('(').next().unwrap_or(&raw).trim();
                    return (!head.is_empty()).then(|| {
                        if head.starts_with("operator") {
                            super::names::normalize_cpp_operator_name(head)
                        } else {
                            head.to_owned()
                        }
                    });
                }
                "qualified_identifier" => {
                    let text = self.text(child);
                    let tail = text.rsplit("::").next().unwrap_or("");
                    return Some(if self.enhanced_graph && tail.starts_with("operator") {
                        super::names::normalize_cpp_operator_name(tail)
                    } else {
                        tail.to_owned()
                    });
                }
                _ => {}
            }
        }
        None
    }

    /// `_extract_return_type`: the first type child, unstripped.
    fn return_type(&self, node: Node<'_>) -> Option<String> {
        find_any(node, TYPE_KINDS).map(|c| self.text(c))
    }

    /// `_extract_qualified_name_parts` (the symbol extractor's version: no
    /// `type_identifier`, no `destructor_name`). Under `enhanced_graph`, strips
    /// `<...>` template args and handles `type_identifier` / `destructor_name` /
    /// `template_function` cleanly.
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
                "namespace_identifier" | "template_type" | "identifier" | "operator_name" => {
                    parts.push(self.text(child));
                }
                "qualified_identifier" => self.collect_qualified(child, parts),
                _ => {}
            }
        }
    }

    fn is_const_method(&self, declarator: Node<'_>) -> bool {
        if declarator.kind() == "operator_cast" && self.enhanced_graph {
            return find(declarator, "abstract_function_declarator")
                .into_iter()
                .flat_map(children)
                .chain(children(declarator))
                .any(|c| c.kind() == "type_qualifier" && self.source.text(c).contains("const"));
        }
        declarator.kind() == "function_declarator"
            && children(declarator)
                .iter()
                .any(|c| c.kind() == "type_qualifier" && self.source.text(*c).contains("const"))
    }

    fn is_override(&self, declarator: Node<'_>) -> bool {
        children(declarator)
            .iter()
            .any(|c| c.kind() == "virtual_specifier" && self.source.text(*c) == "override")
    }

    fn parameters(&self, declarator: Node<'_>) -> Vec<Parameter> {
        let param_list = find(declarator, "parameter_list").or_else(|| {
            self.enhanced_graph
                .then(|| {
                    find(declarator, "abstract_function_declarator")
                        .and_then(|a| find(a, "parameter_list"))
                })
                .flatten()
        });
        param_list
            .map(|list| {
                children(list)
                    .into_iter()
                    .filter(|c| c.kind() == "parameter_declaration")
                    .filter_map(|c| self.parameter(c))
                    .collect()
            })
            .unwrap_or_default()
    }

    fn has_variadic_pack(&self, node: Node<'_>) -> bool {
        for child in children(node) {
            if matches!(child.kind(), "template_argument_list" | "parameter_list") {
                continue;
            }
            if matches!(
                child.kind(),
                "variadic_declarator"
                    | "variadic_type_parameter_declaration"
                    | "variadic_parameter_declaration"
            ) || self.source.text(child) == "..."
            {
                return true;
            }
            if self.has_variadic_pack(child) {
                return true;
            }
        }
        false
    }

    fn arity_bounds(&self, declarator: Node<'_>) -> (u16, u16) {
        let param_list = find(declarator, "parameter_list").or_else(|| {
            find(declarator, "abstract_function_declarator").and_then(|a| find(a, "parameter_list"))
        });
        let Some(list) = param_list else {
            return (0, 0);
        };
        let mut min_arity = 0_u16;
        let mut max_arity = 0_u16;
        let mut has_variadic = false;
        let mut param_nodes = Vec::new();
        for child in children(list) {
            match child.kind() {
                "parameter_declaration" | "optional_parameter_declaration" => {
                    param_nodes.push(child);
                }
                "variadic_parameter_declaration" => has_variadic = true,
                _ => {
                    if self.source.text(child) == "..." {
                        has_variadic = true;
                    }
                }
            }
        }
        if param_nodes.len() == 1
            && !has_variadic
            && find(param_nodes[0], "identifier").is_none()
            && self.source.text(param_nodes[0]).trim() == "void"
        {
            return (0, 0);
        }
        for p in &param_nodes {
            let p_children = children(*p);
            let is_pack = self.has_variadic_pack(*p);
            let is_default = p.kind() == "optional_parameter_declaration"
                || p_children.iter().any(|c| c.kind() == "=");
            if is_pack {
                has_variadic = true;
            } else {
                max_arity = max_arity.saturating_add(1);
                if !is_default {
                    min_arity = min_arity.saturating_add(1);
                }
            }
        }
        if has_variadic {
            (min_arity, u16::MAX)
        } else {
            (min_arity, max_arity)
        }
    }

    /// `_extract_parameter_info`: the name and the type with its `const`,
    /// pointer and reference qualifiers; `None` without both.
    fn parameter(&self, node: Node<'_>) -> Option<Parameter> {
        let mut type_name: Option<String> = None;
        let mut name: Option<String> = None;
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
                "identifier" => name = Some(self.text(child)),
                "pointer_declarator" => {
                    let declarator_text = self.source.text(child);
                    for sub in children(child) {
                        if sub.kind() == "identifier" {
                            name = Some(self.text(sub));
                            break;
                        } else if sub.kind() == "pointer_declarator" {
                            name = self.nested_identifier(sub);
                            if name.as_deref().is_some_and(|n| !n.is_empty()) {
                                break;
                            }
                        }
                    }
                    if let Some(found) = name.as_deref().filter(|n| !n.is_empty()) {
                        let before = declarator_text
                            .find(found)
                            .map_or(declarator_text, |at| &declarator_text[..at]);
                        pointer = pointer_qualifier(before);
                    }
                }
                "reference_declarator" => {
                    let text = self.source.text(child);
                    if text.contains("&&") {
                        reference = "&&";
                    } else if text.contains('&') {
                        reference = "&";
                    }
                    for sub in children(child) {
                        if sub.kind() == "identifier" {
                            name = Some(self.text(sub));
                        }
                    }
                }
                _ => {}
            }
        }
        let name = name.filter(|n| !n.is_empty())?;
        let mut full_type = type_name.filter(|t| !t.is_empty())?;
        if is_const {
            full_type = format!("const {full_type}");
        }
        full_type.push_str(&pointer);
        full_type.push_str(reference);
        Some(Parameter {
            name,
            type_name: full_type,
            range: Source::range(node),
        })
    }

    /// `find_identifier`: the first identifier down nested pointers.
    fn nested_identifier(&self, node: Node<'_>) -> Option<String> {
        for child in children(node) {
            if child.kind() == "identifier" {
                return Some(self.text(child));
            }
            if child.kind() == "pointer_declarator"
                && let Some(found) = self.nested_identifier(child).filter(|n| !n.is_empty())
            {
                return Some(found);
            }
        }
        None
    }

    fn declaration(&mut self, node: Node<'_>) {
        if let Some(declarator) = find(node, "function_declarator").or_else(|| {
            self.enhanced_graph
                .then(|| find(node, "operator_cast"))
                .flatten()
        }) {
            self.function_declaration(node, declarator);
            return;
        }
        let mut has_const = false;
        let mut has_extern = false;
        for child in children(node) {
            match child.kind() {
                "type_qualifier" => {
                    has_const |= self.source.text(child).to_lowercase().contains("const");
                }
                "storage_class_specifier" => {
                    has_extern |= self.source.text(child).to_lowercase().contains("extern");
                }
                _ => {}
            }
        }
        if has_const || has_extern {
            self.const_declaration(node);
        }
    }

    fn function_declaration(&mut self, node: Node<'_>, declarator: Node<'_>) {
        let raw_friend = self.enhanced_graph
            && (self.in_friend_decl
                || children(node)
                    .iter()
                    .any(|c| c.kind() == "friend" || self.source.text(*c) == "friend"));
        let (name, parent, full, symbol_type) = match self.qualified_parts(declarator) {
            Some(parts) if parts.len() > 1 => {
                let name = parts[parts.len() - 1].clone();
                if self.enhanced_graph {
                    let friend_non_op = raw_friend && !name.starts_with("operator");
                    let mut absolute = if friend_non_op {
                        self.effective_scope_at(node.start_byte(), self.class_scope_stack.len())
                    } else {
                        self.effective_scope_at(node.start_byte(), 0)
                    };
                    absolute.extend(parts.iter().cloned());
                    let parent = absolute[..absolute.len() - 1].join("::");
                    let full = absolute.join("::");
                    (name, Some(parent), full, SymbolType::Method)
                } else {
                    (
                        name,
                        Some(parts[..parts.len() - 1].join("::")),
                        parts.join("::"),
                        SymbolType::Method,
                    )
                }
            }
            _ => {
                let Some(name) = self.function_name(declarator).filter(|n| !n.is_empty()) else {
                    return;
                };
                if raw_friend && !name.starts_with("operator") {
                    let ns_scope =
                        self.scope_prefix_string(node.start_byte(), self.class_scope_stack.len());
                    if ns_scope.is_empty() {
                        (name.clone(), None, name, SymbolType::Function)
                    } else {
                        (
                            name.clone(),
                            Some(ns_scope.clone()),
                            format!("{ns_scope}::{name}"),
                            SymbolType::Function,
                        )
                    }
                } else {
                    let (parent, full) = self.scoped_at(&name, node.start_byte());
                    let symbol_type = if self.class_scope_stack.is_empty() {
                        SymbolType::Function
                    } else {
                        SymbolType::Method
                    };
                    (name, parent, full, symbol_type)
                }
            }
        };
        let return_type = self.return_type(node);
        let parameters = self.parameters(declarator);
        let mut symbol = self.symbol(&name, symbol_type, Scope::Function, Source::range(node));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full);
        symbol.return_type = return_type;
        symbol.parameter_types = parameters.into_iter().map(|p| p.type_name).collect();
        symbol.source_text = self.kept_text(node);
        self.template_metadata(&mut symbol.metadata);
        if self.enhanced_graph {
            let (min_arity, max_arity) = self.arity_bounds(declarator);
            symbol
                .metadata
                .insert("min_arity".to_owned(), json!(min_arity));
            symbol
                .metadata
                .insert("max_arity".to_owned(), json!(max_arity));
        }
        symbol
            .metadata
            .insert("has_body".to_owned(), Value::Bool(false));
        self.symbols.push(symbol);
    }

    fn const_declaration(&mut self, node: Node<'_>) {
        let const_type = self.return_type(node);
        let mut found_declarators = false;
        let node_children = children(node);
        for child in &node_children {
            if child.kind() != "init_declarator" {
                continue;
            }
            found_declarators = true;
            if let Some(identifier) = find(*child, "identifier") {
                self.constant(&self.text(identifier), *child, node, const_type.as_ref());
            }
        }
        if !found_declarators {
            for child in &node_children {
                if child.kind() == "identifier" {
                    self.constant(&self.text(*child), *child, node, const_type.as_ref());
                }
            }
        }
    }

    fn constant(
        &mut self,
        name: &str,
        at: Node<'_>,
        declaration: Node<'_>,
        type_name: Option<&String>,
    ) {
        let (parent, full) = self.scoped_at(name, declaration.start_byte());
        let scope = if parent.is_some() {
            Scope::Class
        } else {
            Scope::Global
        };
        let mut symbol = self.symbol(name, SymbolType::Constant, scope, Source::range(at));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full);
        symbol.return_type = type_name.cloned();
        symbol.source_text = self.kept_text(declaration);
        self.symbols.push(symbol);
    }

    /// The function declarator of a definition or field, directly or under
    /// a pointer / reference declarator.
    fn find_function_declarator_with(node: Node<'_>, enhanced_graph: bool) -> Option<Node<'_>> {
        find(node, "function_declarator")
            .or_else(|| {
                children(node)
                    .into_iter()
                    .filter(|c| matches!(c.kind(), "reference_declarator" | "pointer_declarator"))
                    .find_map(|c| find(c, "function_declarator"))
            })
            .or_else(|| {
                enhanced_graph
                    .then(|| find(node, "operator_cast"))
                    .flatten()
            })
    }

    fn register_gtest_case(
        &mut self,
        node: Node<'_>,
        raw_name: &str,
        declarator: Node<'_>,
    ) -> Option<(String, Option<String>, String, SymbolType)> {
        let (test_cls, method) = gtest_class_and_method(raw_name, declarator, self.source)?;
        let (cls_parent, cls_full) = self.scoped_at(&test_cls, node.start_byte());
        let mut cls_sym = self.symbol(
            &test_cls,
            SymbolType::Class,
            Scope::Class,
            Source::range(node),
        );
        cls_sym.parent_symbol = cls_parent;
        cls_sym.full_name = Some(cls_full.clone());
        cls_sym
            .metadata
            .insert("is_test".to_owned(), Value::Bool(true));
        self.symbols.push(cls_sym);
        let full = format!("{cls_full}::{method}");
        Some((method, Some(cls_full), full, SymbolType::Method))
    }

    #[allow(
        clippy::too_many_lines,
        reason = "handles macro-guarded C++ function signatures and namespaces"
    )]
    fn function_definition(&mut self, node: Node<'_>) -> bool {
        // Python quirk: `class EXPORT Name {…}` parses as a function
        // definition holding the class; only the class is extracted.
        if let Some(class) = find(node, "class_specifier") {
            self.class_or_struct(class, SymbolType::Class);
            return true;
        }
        if let Some(record) = find(node, "struct_specifier") {
            self.class_or_struct(record, SymbolType::Struct);
            return true;
        }
        let Some(declarator) = Self::find_function_declarator_with(node, self.enhanced_graph)
        else {
            if !self.enhanced_graph {
                return true;
            }
            for child in children(node) {
                self.visit(child);
            }
            return true;
        };
        let parameters = self.parameters(declarator);
        let is_const = self.is_const_method(declarator);
        let qualified = self.qualified_parts(declarator).filter(|p| p.len() > 1);
        let mut is_gtest = false;
        let raw_friend = self.enhanced_graph
            && (self.in_friend_decl
                || children(node)
                    .iter()
                    .any(|c| c.kind() == "friend" || self.source.text(*c) == "friend"));
        let fn_tail = qualified
            .as_ref()
            .and_then(|p| p.last().cloned())
            .or_else(|| self.function_name(declarator));
        let is_friend_fn = raw_friend
            && !fn_tail
                .as_deref()
                .is_some_and(|n| n.starts_with("operator"));
        let (name, parent, full, symbol_type) = if let Some(parts) = &qualified {
            let name = parts[parts.len() - 1].clone();
            let mut absolute = if is_friend_fn {
                self.effective_scope_at(node.start_byte(), self.class_scope_stack.len())
            } else {
                self.effective_scope_at(node.start_byte(), 0)
            };
            absolute.extend(parts.iter().cloned());
            let parent = absolute[..absolute.len() - 1].join("::");
            let full = absolute.join("::");
            let parent_class = &parts[parts.len() - 2];
            let parent_base = parent_class.split('<').next().unwrap_or("");
            let is_impl_ext = std::path::Path::new(self.file_path)
                .extension()
                .is_some_and(|ext| {
                    ext.eq_ignore_ascii_case("cc")
                        || ext.eq_ignore_ascii_case("cpp")
                        || ext.eq_ignore_ascii_case("cxx")
                        || (self.enhanced_graph
                            && (ext.eq_ignore_ascii_case("ipp")
                                || ext.eq_ignore_ascii_case("inl")
                                || ext.eq_ignore_ascii_case("tcc")))
                });
            // Under `enhanced_graph`, also recognize `snake_case` C++ classes
            // (STL/fmt/redpanda) in `.cc` out-of-line defs and declared records.
            let symbol_type = if name == parent_base {
                SymbolType::Constructor
            } else if super::names::starts_upper(parent_class)
                || (self.enhanced_graph
                    && (name.starts_with('~')
                        || self.known_records.contains(parent_base)
                        || (!self.known_namespaces.contains(parent_base)
                            && (is_const || is_impl_ext))))
            {
                SymbolType::Method
            } else {
                SymbolType::Function
            };
            (name, Some(parent), full, symbol_type)
        } else {
            let Some(raw_name) = self.function_name(declarator).filter(|n| !n.is_empty()) else {
                return true;
            };
            if self.enhanced_graph
                && let Some(gtest) = self.register_gtest_case(node, &raw_name, declarator)
            {
                is_gtest = true;
                gtest
            } else if is_friend_fn {
                let ns_scope =
                    self.scope_prefix_string(node.start_byte(), self.class_scope_stack.len());
                if ns_scope.is_empty() {
                    (raw_name.clone(), None, raw_name, SymbolType::Function)
                } else {
                    (
                        raw_name.clone(),
                        Some(ns_scope.clone()),
                        format!("{ns_scope}::{raw_name}"),
                        SymbolType::Function,
                    )
                }
            } else {
                let (parent, full) = self.scoped_at(&raw_name, node.start_byte());
                let symbol_type = match self.class_scope_stack.last() {
                    Some(class) if parent.is_some() && *class == raw_name => {
                        SymbolType::Constructor
                    }
                    Some(_) => SymbolType::Method,
                    None => SymbolType::Function,
                };
                (raw_name, parent, full, symbol_type)
            }
        };
        let return_type = self.return_type(node);
        let is_override = self.is_override(declarator);
        let parameter_types: Vec<String> = parameters.iter().map(|p| p.type_name.clone()).collect();
        let mut symbol = self.symbol(&name, symbol_type, Scope::Function, Source::range(node));
        symbol.parent_symbol.clone_from(&parent);
        symbol.full_name = Some(full.clone());
        symbol.return_type.clone_from(&return_type);
        symbol.parameter_types.clone_from(&parameter_types);
        symbol.source_text = self.kept_text(node);
        self.template_metadata(&mut symbol.metadata);
        if self.enhanced_graph {
            let (min_arity, max_arity) = self.arity_bounds(declarator);
            symbol
                .metadata
                .insert("min_arity".to_owned(), json!(min_arity));
            symbol
                .metadata
                .insert("max_arity".to_owned(), json!(max_arity));
        }
        if is_gtest {
            symbol
                .metadata
                .insert("is_test".to_owned(), Value::Bool(true));
        }
        if is_const {
            symbol
                .metadata
                .insert("is_const_method".to_owned(), Value::Bool(true));
        }
        if is_override {
            symbol
                .metadata
                .insert("is_override".to_owned(), Value::Bool(true));
        }
        symbol
            .metadata
            .insert("has_body".to_owned(), Value::Bool(true));
        symbol.metadata.insert(
            "has_qualified_name".to_owned(),
            Value::Bool(qualified.is_some()),
        );
        self.symbols.push(symbol);
        if is_override {
            self.overrides(parent.as_deref(), &full, &name, node);
        }
        self.signature_relationships(&full, return_type.as_deref(), &parameter_types, node);
        self.parameter_symbols(&parameters, &full, false);
        true
    }

    /// Phase 5: `overrides` to the FIRST base's member of the same name.
    fn overrides(&mut self, parent: Option<&str>, full: &str, name: &str, node: Node<'_>) {
        let Some(parent) = parent.filter(|p| !p.is_empty()) else {
            return;
        };
        let Some(base) = self.class_bases.get(parent).and_then(|b| b.first()) else {
            return;
        };
        let mut annotations = Map::new();
        annotations.insert("override_keyword".to_owned(), json!("override"));
        let relationship = self.relationship(
            full,
            &format!("{base}::{name}"),
            RelationshipType::Overrides,
            node,
            annotations,
        );
        self.relationships.push(relationship);
    }

    /// `PARAMETER` symbols; a method declaration's carry a full name.
    fn parameter_symbols(&mut self, parameters: &[Parameter], parent: &str, with_full_name: bool) {
        for parameter in parameters {
            let mut symbol = self.symbol(
                &parameter.name,
                SymbolType::Parameter,
                Scope::Function,
                parameter.range,
            );
            symbol.parent_symbol = Some(parent.to_owned());
            if with_full_name {
                symbol.full_name = Some(format!("{parent}::{}", parameter.name));
            }
            symbol.return_type = Some(parameter.type_name.clone());
            self.symbols.push(symbol);
        }
    }

    /// `_extract_function_type_relationships`: `references` to the
    /// user-defined types of the return and parameter types.
    fn signature_relationships(
        &mut self,
        function: &str,
        return_type: Option<&str>,
        parameter_types: &[String],
        node: Node<'_>,
    ) {
        if let Some(return_type) = return_type.filter(|r| !r.is_empty()) {
            let udts = if self.enhanced_graph {
                user_defined_types_from_str_ast(return_type, &self.template_params)
            } else {
                user_defined_types(return_type, &self.template_params, 0)
            };
            for (target, _) in udts {
                let mut annotations = Map::new();
                annotations.insert("usage".to_owned(), json!("return_type"));
                annotations.insert("return_type".to_owned(), json!(return_type));
                let relationship = self.relationship(
                    function,
                    &target,
                    RelationshipType::References,
                    node,
                    annotations,
                );
                self.relationships.push(relationship);
            }
        }
        for parameter_type in parameter_types.iter().filter(|p| !p.is_empty()) {
            let udts = if self.enhanced_graph {
                user_defined_types_from_str_ast(parameter_type, &self.template_params)
            } else {
                user_defined_types(parameter_type, &self.template_params, 0)
            };
            for (target, _) in udts {
                let mut annotations = Map::new();
                annotations.insert("usage".to_owned(), json!("parameter_type"));
                annotations.insert("parameter_type".to_owned(), json!(parameter_type));
                let relationship = self.relationship(
                    function,
                    &target,
                    RelationshipType::References,
                    node,
                    annotations,
                );
                self.relationships.push(relationship);
            }
        }
    }

    fn field_declaration(&mut self, node: Node<'_>) {
        if self.scope_stack.is_empty() {
            return;
        }
        if let Some(declarator) = Self::find_function_declarator_with(node, self.enhanced_graph) {
            self.method_declaration(node, declarator);
            return;
        }
        let base_type = find_any(
            node,
            &[
                "primitive_type",
                "type_identifier",
                "qualified_identifier",
                "template_type",
                "sized_type_specifier",
                "enum_specifier",
                "struct_specifier",
                "placeholder_type_specifier",
            ],
        )
        .map(|c| self.text(c));
        // Python: `base + '*' if base else None` (an empty base is None).
        let with_suffix = |suffix: &str| {
            base_type
                .as_ref()
                .filter(|b| !b.is_empty())
                .map(|b| format!("{b}{suffix}"))
        };
        for child in children(node) {
            let mut field_type = base_type.clone();
            let field_name = match child.kind() {
                "field_declarator" => {
                    let name = self.field_name(child);
                    if let Some(pointer) = find(child, "pointer_declarator") {
                        let stars = self.source.text(pointer).matches('*').count();
                        field_type = with_suffix(&"*".repeat(stars));
                    } else if find(child, "reference_declarator").is_some() {
                        field_type = with_suffix("&");
                    }
                    name
                }
                "pointer_declarator" => {
                    let stars = self.source.text(child).matches('*').count();
                    field_type = with_suffix(&"*".repeat(stars));
                    self.declarator_field_name(child)
                }
                "reference_declarator" => {
                    field_type = with_suffix("&");
                    self.declarator_field_name(child)
                }
                "array_declarator" => {
                    let mut inner = child;
                    while let Some(nested) = find(inner, "array_declarator") {
                        inner = nested;
                    }
                    find(inner, "field_identifier").map(|f| self.text(f))
                }
                "field_identifier" => Some(self.text(child)),
                _ => None,
            };
            let Some(field_name) = field_name.filter(|n| !n.is_empty()) else {
                continue;
            };
            let parent = self.scope_prefix_string(node.start_byte(), 0);
            let full = format!("{parent}::{field_name}");
            let mut symbol = self.symbol(
                &field_name,
                SymbolType::Field,
                Scope::Class,
                Source::range(child),
            );
            symbol.parent_symbol = Some(parent);
            symbol.full_name = Some(full.clone());
            symbol.return_type.clone_from(&field_type);
            self.symbols.push(symbol);
            if let Some(field_type) = field_type.filter(|t| !t.is_empty()) {
                let udts = if self.enhanced_graph {
                    user_defined_types_from_node(node, self.source, &self.template_params)
                } else {
                    user_defined_types(&field_type, &self.template_params, 0)
                };
                for (target, by_pointer) in udts {
                    let rel_type = if by_pointer {
                        RelationshipType::Aggregation
                    } else {
                        RelationshipType::Composition
                    };
                    let mut annotations = Map::new();
                    annotations.insert("field_name".to_owned(), json!(field_name));
                    annotations.insert("field_type".to_owned(), json!(field_type));
                    let relationship =
                        self.relationship(&full, &target, rel_type, node, annotations);
                    self.relationships.push(relationship);
                }
            }
        }
    }

    /// `_extract_field_name`: directly, or one pointer / reference down.
    fn field_name(&self, node: Node<'_>) -> Option<String> {
        if let Some(id) = find(node, "field_identifier") {
            return Some(self.text(id));
        }
        children(node)
            .into_iter()
            .filter(|c| matches!(c.kind(), "pointer_declarator" | "reference_declarator"))
            .find_map(|c| find(c, "field_identifier"))
            .map(|id| self.text(id))
    }

    /// `_extract_field_name_from_declarator`: any depth of pointers.
    fn declarator_field_name(&self, node: Node<'_>) -> Option<String> {
        if let Some(id) = find(node, "field_identifier") {
            return Some(self.text(id));
        }
        children(node)
            .into_iter()
            .filter(|c| matches!(c.kind(), "pointer_declarator" | "reference_declarator"))
            .find_map(|c| self.declarator_field_name(c).filter(|n| !n.is_empty()))
    }

    fn method_declaration(&mut self, node: Node<'_>, declarator: Node<'_>) {
        let Some(name) = self.function_name(declarator).filter(|n| !n.is_empty()) else {
            return;
        };
        let is_friend_fn = self.enhanced_graph
            && !name.starts_with("operator")
            && (self.in_friend_decl
                || children(node)
                    .iter()
                    .any(|c| c.kind() == "friend" || self.source.text(*c) == "friend"));
        let (parent, full, symbol_type) = if is_friend_fn {
            let ns_scope =
                self.scope_prefix_string(node.start_byte(), self.class_scope_stack.len());
            (
                ns_scope.clone(),
                format!("{ns_scope}::{name}"),
                SymbolType::Function,
            )
        } else {
            let parent = self.scope_prefix_string(node.start_byte(), 0);
            let full = format!("{parent}::{name}");
            let symbol_type = if self.scope_stack.last() == Some(&name) {
                SymbolType::Constructor
            } else {
                SymbolType::Method
            };
            (parent, full, symbol_type)
        };
        let return_type = self.return_type(node);
        let parameters = self.parameters(declarator);
        let is_const = self.is_const_method(declarator);
        let is_override = self.is_override(declarator);
        let mut symbol = self.symbol(&name, symbol_type, Scope::Function, Source::range(node));
        symbol.parent_symbol = Some(parent.clone());
        symbol.full_name = Some(full.clone());
        symbol.return_type = return_type;
        symbol.parameter_types = parameters.iter().map(|p| p.type_name.clone()).collect();
        symbol.source_text = self.kept_text(node);
        if self.enhanced_graph {
            let (min_arity, max_arity) = self.arity_bounds(declarator);
            symbol
                .metadata
                .insert("min_arity".to_owned(), json!(min_arity));
            symbol
                .metadata
                .insert("max_arity".to_owned(), json!(max_arity));
        }
        if is_const {
            symbol
                .metadata
                .insert("is_const_method".to_owned(), Value::Bool(true));
        }
        if is_override {
            symbol
                .metadata
                .insert("is_override".to_owned(), Value::Bool(true));
        }
        if !self.template_params.is_empty() {
            self.template_metadata(&mut symbol.metadata);
            symbol
                .comments
                .push(format!("TEMPLATE<{}>", self.template_params.join(", ")));
        }
        self.symbols.push(symbol);
        if is_override {
            self.overrides(Some(&parent), &full, &name, node);
        }
        self.parameter_symbols(&parameters, &full, true);
    }

    fn macro_def(&mut self, node: Node<'_>) {
        let Some(name_node) = find(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let value = find(node, "preproc_arg").map(|v| self.text(v));
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let mut symbol = self.symbol(&name, SymbolType::Macro, Scope::Global, Source::range(node));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full);
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("macro".to_owned(), Value::Bool(true));
        symbol.metadata.insert("value".to_owned(), json!(value));
        self.symbols.push(symbol);
    }

    fn function_macro(&mut self, node: Node<'_>) {
        let Some(name_node) = find(node, "identifier") else {
            return;
        };
        let name = self.text(name_node);
        let param_list = find(node, "preproc_params");
        let params: Vec<String> = param_list
            .map(|list| {
                children(list)
                    .into_iter()
                    .filter(|c| c.kind() == "identifier")
                    .map(|c| self.text(c))
                    .collect()
            })
            .unwrap_or_default();
        let body = find(node, "preproc_arg").map(|b| self.text(b));
        let (parent, full) = self.scoped_at(&name, node.start_byte());
        let mut symbol = self.symbol(&name, SymbolType::Macro, Scope::Global, Source::range(node));
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full.clone());
        symbol.parameter_types.clone_from(&params);
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("macro".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("function_macro".to_owned(), Value::Bool(true));
        symbol.metadata.insert("body".to_owned(), json!(body));
        self.symbols.push(symbol);
        if let Some(list) = param_list {
            for (position, param) in params.iter().enumerate() {
                let mut symbol = self.symbol(
                    param,
                    SymbolType::Parameter,
                    Scope::Function,
                    Source::range(list),
                );
                symbol.parent_symbol = Some(full.clone());
                symbol.full_name = Some(format!("{full}::{param}"));
                symbol
                    .metadata
                    .insert("macro_param".to_owned(), Value::Bool(true));
                symbol
                    .metadata
                    .insert("position".to_owned(), json!(position));
                self.symbols.push(symbol);
            }
        }
    }

    fn include(&mut self, node: Node<'_>) {
        let Some((path, is_system)) = include_path(node, self.source) else {
            return;
        };
        let include_name = format!("include::{path}");
        let (parent, full) = self.scoped_at(&include_name, node.start_byte());
        let mut symbol = self.symbol(
            &include_name,
            SymbolType::Variable,
            Scope::Global,
            Source::range(node),
        );
        symbol.parent_symbol = parent;
        symbol.full_name = Some(full);
        symbol.source_text = self.kept_text(node);
        symbol
            .metadata
            .insert("is_include".to_owned(), Value::Bool(true));
        symbol
            .metadata
            .insert("is_system".to_owned(), Value::Bool(is_system));
        symbol
            .metadata
            .insert("include_path".to_owned(), json!(path));
        symbol.metadata.insert(
            "include_type".to_owned(),
            json!(if is_system { "system" } else { "local" }),
        );
        self.symbols.push(symbol);
    }
}

/// Recursively collect namespace segments `(name, is_inline)` from a
/// `nested_namespace_specifier` AST node (`namespace a::inline b::c {`).
pub(super) fn collect_nested_namespace_parts(
    node: Node<'_>,
    source: &Source,
    out: &mut Vec<(String, bool)>,
    outer_inline: bool,
) {
    let mut prev_inline = outer_inline;
    for child in children(node) {
        if child.kind() == "inline" || source.text(child) == "inline" {
            prev_inline = true;
            continue;
        }
        if child.kind() == "nested_namespace_specifier" {
            collect_nested_namespace_parts(child, source, out, prev_inline);
            prev_inline = false;
            continue;
        }
        if matches!(child.kind(), "namespace_identifier" | "identifier") {
            let part = source.text(child);
            if !part.is_empty() {
                out.push((part.to_owned(), prev_inline));
            }
        }
        prev_inline = false;
    }
}

/// `_extract_template_param_name`: the first type identifier or identifier.
pub(super) fn template_param_name(node: Node<'_>, source: &Source) -> Option<String> {
    find_any(node, &["type_identifier", "identifier"])
        .map(|c| source.text(c).to_owned())
        .filter(|n| !n.is_empty())
}

/// If a `function_definition` / declarator is a `GoogleTest` macro
/// `TEST(Suite, Case)` / `TEST_F` / `TEST_P` / `TYPED_TEST`, return the
/// Clang-compatible synthetic `(TestClassName, "TestBody")` pair.
pub(super) fn gtest_class_and_method(
    raw_name: &str,
    declarator: Node<'_>,
    source: &Source,
) -> Option<(String, String)> {
    if !matches!(raw_name, "TEST" | "TEST_F" | "TEST_P" | "TYPED_TEST") {
        return None;
    }
    let list = find(declarator, "parameter_list")?;
    let args: Vec<String> = children(list)
        .into_iter()
        .filter(|c| c.kind() == "parameter_declaration")
        .filter_map(|c| {
            find_any(c, &["type_identifier", "identifier"]).map(|id| source.text(id).to_owned())
        })
        .filter(|s| !s.is_empty())
        .collect();
    if args.len() < 2 {
        return None;
    }
    Some((
        format!("{}_{}_Test", args[0], args[1]),
        "TestBody".to_owned(),
    ))
}

/// An `#include`'s path (`<…>` stripped, or a string's content) and
/// whether it is a system include. `None` when empty.
pub(super) fn include_path(node: Node<'_>, source: &Source) -> Option<(String, bool)> {
    if let Some(system) = find(node, "system_lib_string") {
        let path = source.text(system).trim_matches(['<', '>']).to_owned();
        return (!path.is_empty()).then_some((path, true));
    }
    let content = find(node, "string_literal").and_then(|s| find(s, "string_content"))?;
    let path = source.text(content).to_owned();
    (!path.is_empty()).then_some((path, false))
}

/// The pointer qualifier of a parameter: the declarator text before the
/// name, stripped, whitespace runs collapsed, `* *` → `**` and
/// `* const *` → `* const*` (the Python regex chain; its `\*\s+const`
/// step is the identity once whitespace is collapsed).
fn pointer_qualifier(before: &str) -> String {
    let mut collapsed = String::with_capacity(before.len());
    let mut in_space = false;
    for c in elitea_engine_core::pystr::strip(before).chars() {
        if elitea_engine_core::pystr::is_space(c) {
            if !in_space {
                collapsed.push(' ');
            }
            in_space = true;
        } else {
            collapsed.push(c);
            in_space = false;
        }
    }
    collapsed
        .replace("* *", "**")
        .replace("* const *", "* const*")
}

#[cfg(test)]
mod tests {
    use super::pointer_qualifier;

    #[test]
    fn pointer_qualifiers_normalise_as_the_regex_chain() {
        assert_eq!(pointer_qualifier("*"), "*");
        assert_eq!(pointer_qualifier("* *"), "**");
        assert_eq!(pointer_qualifier("*  const\n *"), "* const*");
        assert_eq!(pointer_qualifier("* * *"), "** *");
    }
}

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
    pub struct_typed_fields: Vec<(
        Vec<String>,
        String,
        String,
        super::ScopedTypeRef,
        super::SurfaceRefForm,
    )>,
    pub typed_fn_returns: Vec<super::TypedFnReturn>,
    pub fn_sig_types: Vec<(String, String, crate::model::Range)>,
    pub rel_facts: Vec<Option<super::AstRelFact>>,
    pub use_facts: Vec<super::AstUseFact>,
    pub inline_modules: Vec<Vec<String>>,
    pub type_defs: HashMap<(Vec<String>, String), super::TypeDefKind>,
    pub duplicate_type_defs: HashMap<(Vec<String>, String), bool>,
    pub value_defs: HashMap<(Vec<String>, String), super::ValueDefKind>,
    pub duplicate_value_defs: HashMap<(Vec<String>, String), bool>,
    pub opaque_scopes: HashMap<super::LexicalScope, bool>,
    pub exported_macro_defs: Vec<String>,
    pub top_macro_defs: Vec<String>,
    pub macro_use_mods: Vec<(Vec<String>, String)>,
    pub scoped_enum_variants: HashMap<(Vec<String>, String, String), bool>,
    pub impl_records: Vec<super::ImplRecord>,
    pub trait_records: Vec<super::TraitRecord>,
    pub extern_crate_facts: Vec<(String, String)>,
    pub derived_defaults: HashMap<(Vec<String>, String), bool>,
    pub copy_types: HashMap<(Vec<String>, String), bool>,
    pub defs_by_inline_mod: HashMap<Vec<String>, Vec<String>>,
    pub type_generic_arity: HashMap<(Vec<String>, String), usize>,
    pub type_alias_targets: Vec<(
        Vec<String>,
        String,
        super::LexicalScope,
        Vec<super::AstPathSeg>,
    )>,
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

fn empty_parsed_rust_file(result: ParseResult) -> ParsedRustFile {
    ParsedRustFile {
        result,
        struct_typed_fields: Vec::new(),
        typed_fn_returns: Vec::new(),
        fn_sig_types: Vec::new(),
        rel_facts: Vec::new(),
        use_facts: Vec::new(),
        inline_modules: Vec::new(),
        type_defs: HashMap::new(),
        duplicate_type_defs: HashMap::new(),
        value_defs: HashMap::new(),
        duplicate_value_defs: HashMap::new(),
        opaque_scopes: HashMap::new(),
        exported_macro_defs: Vec::new(),
        top_macro_defs: Vec::new(),
        macro_use_mods: Vec::new(),
        scoped_enum_variants: HashMap::new(),
        impl_records: Vec::new(),
        trait_records: Vec::new(),
        extern_crate_facts: Vec::new(),
        derived_defaults: HashMap::new(),
        copy_types: HashMap::new(),
        defs_by_inline_mod: HashMap::new(),
        type_generic_arity: HashMap::new(),
        type_alias_targets: Vec::new(),
    }
}

pub(super) fn parse_source_with_facts(
    file_path: &str,
    source: &str,
    enhanced_graph: bool,
) -> ParsedRustFile {
    let mut parser = tree_sitter::Parser::new();
    let language: tree_sitter::Language = tree_sitter_rust::LANGUAGE.into();
    if parser.set_language(&language).is_err() {
        return empty_parsed_rust_file(failed(file_path, "Tree-sitter Rust parser not available"));
    }
    let Some(tree) = parser.parse(source, None) else {
        return empty_parsed_rust_file(failed(
            file_path,
            "Tree-sitter Rust parser returned no tree",
        ));
    };
    if limits::too_deep(tree.root_node()) {
        return empty_parsed_rust_file(failed(file_path, limits::RECURSION_ERROR));
    }
    let mut visitor = Visitor::new(file_path, source);
    visitor.enhanced_graph = enhanced_graph;
    if enhanced_graph {
        visitor.precollect_file_signatures(tree.root_node());
        visitor.local_macro_defs.clear();
    }
    visitor.visit_top_level(tree.root_node());
    if enhanced_graph {
        visitor.dedup_enhanced_relationships();
    }
    visitor.into_parsed_rust_file(file_path)
}

impl Visitor<'_> {
    fn dedup_enhanced_relationships(&mut self) {
        let mut seen = HashSet::new();
        let mut kept_rels = Vec::with_capacity(self.relationships.len());
        let mut kept_facts = Vec::with_capacity(self.rel_facts.len());
        let mut facts_iter = std::mem::take(&mut self.rel_facts).into_iter();
        for r in std::mem::take(&mut self.relationships) {
            let fact = facts_iter.next().flatten();
            let line = r.source_range.map_or(0, |rng| rng.start.line);
            let col = r.source_range.map_or(0, |rng| rng.start.column);
            if seen.insert((
                r.source_symbol.clone(),
                r.target_symbol.clone(),
                r.relationship_type,
                line,
                col,
            )) {
                kept_rels.push(r);
                kept_facts.push(fact);
            }
        }
        self.relationships = kept_rels;
        self.rel_facts = kept_facts;
    }

    fn into_parsed_rust_file(self, file_path: &str) -> ParsedRustFile {
        let result = ParseResult {
            imports: self.imports.values().cloned().collect(),
            symbols: self.symbols,
            relationships: self.relationships,
            ..ParseResult::new(file_path, "rust")
        };
        let mut defs_by_inline_mod: HashMap<Vec<String>, Vec<String>> = HashMap::new();
        if self.enhanced_graph {
            let mut seen_mod_defs: HashSet<(Vec<String>, String)> = HashSet::new();
            for (mod_path, name) in self.type_defs.keys().chain(self.value_defs.keys()) {
                if seen_mod_defs.insert((mod_path.clone(), name.clone())) {
                    defs_by_inline_mod
                        .entry(mod_path.clone())
                        .or_default()
                        .push(name.clone());
                }
            }
            for defs in defs_by_inline_mod.values_mut() {
                defs.sort();
            }
        }
        let mut exported_macro_defs: Vec<String> = if self.enhanced_graph {
            self.exported_macro_defs.keys().cloned().collect()
        } else {
            Vec::new()
        };
        exported_macro_defs.sort();
        let mut top_macro_defs: Vec<String> = if self.enhanced_graph {
            self.top_macro_defs.keys().cloned().collect()
        } else {
            Vec::new()
        };
        top_macro_defs.sort();
        ParsedRustFile {
            result,
            struct_typed_fields: self.struct_typed_fields,
            typed_fn_returns: self.typed_fn_returns,
            fn_sig_types: self.fn_sig_types,
            rel_facts: self.rel_facts,
            use_facts: self.use_facts,
            inline_modules: self.inline_modules,
            type_defs: self.type_defs,
            duplicate_type_defs: self.duplicate_type_defs,
            value_defs: self.value_defs,
            duplicate_value_defs: self.duplicate_value_defs,
            opaque_scopes: self.opaque_scopes,
            exported_macro_defs,
            top_macro_defs,
            macro_use_mods: self.macro_use_mods,
            scoped_enum_variants: self.scoped_enum_variants,
            impl_records: self.impl_records,
            trait_records: self.trait_records,
            extern_crate_facts: self.extern_crate_facts,
            derived_defaults: self.derived_defaults,
            copy_types: self.copy_types,
            defs_by_inline_mod,
            type_generic_arity: self.type_generic_arity,
            type_alias_targets: self.type_alias_targets,
        }
    }
}

/// A result that carries only an error, as every Python failure path builds.
pub(super) fn failed(file_path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(file_path, "rust");
    result.errors.push(error.into());
    result
}

/// Options of `_handle_function_item` for a method.
#[derive(Default, Clone, Copy)]
pub(super) struct MethodContext<'a> {
    pub parent: Option<&'a str>,
    pub impl_kind: Option<&'a str>,
    pub impl_trait: Option<&'a str>,
    pub impl_trait_path: Option<&'a str>,
    pub is_trait_default: bool,
}

pub(super) type FnSignatureInfo = (Option<String>, Option<String>, Option<String>, bool);

/// Per-file visitor state (the Python parser's `_current_*` / `_pending_*`).
pub(super) type ModuleAliasErrMap =
    HashMap<(Vec<String>, String), Option<(super::ScopedTypeRef, String)>>;

#[derive(Clone, Default)]
pub(super) struct BlockTypeAliasFrame {
    pub(super) use_names: HashMap<String, bool>,
    pub(super) type_alias_errs: HashMap<String, Option<(super::ScopedTypeRef, String)>>,
    pub(super) opaque: bool,
}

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
    pub(super) impl_target_segs: Option<Vec<super::AstPathSeg>>,
    pub(super) impl_target_is_allowlisted: bool,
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
    pub(super) local_var_refs: HashMap<String, super::ScopedTypeRef>,
    pub(super) local_surface_forms: HashMap<String, super::SurfaceRefForm>,
    pub(super) local_init_facts: HashMap<String, super::MethodReceiverFact>,
    pub(super) local_bindings: HashSet<String>,
    pub(super) local_var_unqual_macros: HashMap<String, Vec<String>>,
    pub(super) fn_return_types: HashMap<String, FnSignatureInfo>,
    pub(super) poisoned_fn_returns: HashMap<String, bool>,
    pub(super) file_struct_fields: HashMap<(String, String), String>,
    pub(super) struct_typed_fields: Vec<(
        Vec<String>,
        String,
        String,
        super::ScopedTypeRef,
        super::SurfaceRefForm,
    )>,
    pub(super) typed_fn_returns: Vec<super::TypedFnReturn>,
    pub(super) same_file_struct_fields: HashMap<(String, String), super::ScopedTypeRef>,
    pub(super) poisoned_struct_fields: HashMap<(String, String), bool>,
    pub(super) module_type_alias_errs: ModuleAliasErrMap,
    pub(super) module_use_names: HashMap<(Vec<String>, String), bool>,
    pub(super) module_opaque_scopes: HashMap<Vec<String>, bool>,
    pub(super) block_alias_stack: Vec<BlockTypeAliasFrame>,
    pub(super) local_macro_defs: HashMap<String, bool>,
    pub(super) exported_macro_defs: HashMap<String, bool>,
    pub(super) top_macro_defs: HashMap<String, bool>,
    pub(super) macro_use_mods: Vec<(Vec<String>, String)>,
    pub(super) macro_use_depth: usize,
    pub(super) macro_reparse_depth: usize,
    pub(super) macro_row_offset: Option<usize>,
    pub(super) fn_sig_types: Vec<(String, String, crate::model::Range)>,
    pub(super) inline_mod_stack: Vec<String>,
    pub(super) block_scope_stack: Vec<u32>,
    pub(super) next_block_scope_id: u32,
    pub(super) type_param_names: HashMap<String, bool>,
    pub(super) rel_facts: Vec<Option<super::AstRelFact>>,
    pub(super) use_facts: Vec<super::AstUseFact>,
    pub(super) inline_modules: Vec<Vec<String>>,
    pub(super) file_enum_variants: HashMap<(String, String), bool>,
    pub(super) file_tuple_structs: HashMap<String, bool>,
    pub(super) type_defs: HashMap<(Vec<String>, String), super::TypeDefKind>,
    pub(super) duplicate_type_defs: HashMap<(Vec<String>, String), bool>,
    pub(super) value_defs: HashMap<(Vec<String>, String), super::ValueDefKind>,
    pub(super) duplicate_value_defs: HashMap<(Vec<String>, String), bool>,
    pub(super) opaque_scopes: HashMap<super::LexicalScope, bool>,
    pub(super) scoped_enum_variants: HashMap<(Vec<String>, String, String), bool>,
    pub(super) impl_records: Vec<super::ImplRecord>,
    pub(super) trait_records: Vec<super::TraitRecord>,
    pub(super) extern_crate_facts: Vec<(String, String)>,
    pub(super) derived_defaults: HashMap<(Vec<String>, String), bool>,
    pub(super) copy_types: HashMap<(Vec<String>, String), bool>,
    pub(super) type_generic_arity: HashMap<(Vec<String>, String), usize>,
    pub(super) type_alias_targets: Vec<(
        Vec<String>,
        String,
        super::LexicalScope,
        Vec<super::AstPathSeg>,
    )>,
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
            impl_target_segs: None,
            impl_target_is_allowlisted: false,
            pending_derives: Vec::new(),
            pending_attributes: Vec::new(),
            extern_crate_aliases: HashMap::new(),
            enhanced_graph: false,
            in_test_depth: 0,
            active_cfgs: Vec::new(),
            local_vars: HashMap::new(),
            local_inits: HashMap::new(),
            local_var_refs: HashMap::new(),
            local_surface_forms: HashMap::new(),
            local_init_facts: HashMap::new(),
            local_bindings: HashSet::new(),
            local_var_unqual_macros: HashMap::new(),
            fn_return_types: HashMap::new(),
            poisoned_fn_returns: HashMap::new(),
            file_struct_fields: HashMap::new(),
            struct_typed_fields: Vec::new(),
            typed_fn_returns: Vec::new(),
            same_file_struct_fields: HashMap::new(),
            poisoned_struct_fields: HashMap::new(),
            module_type_alias_errs: HashMap::new(),
            module_use_names: HashMap::new(),
            module_opaque_scopes: HashMap::new(),
            block_alias_stack: Vec::new(),
            local_macro_defs: HashMap::new(),
            exported_macro_defs: HashMap::new(),
            top_macro_defs: HashMap::new(),
            macro_use_mods: Vec::new(),
            macro_use_depth: 0,
            macro_reparse_depth: 0,
            macro_row_offset: None,
            fn_sig_types: Vec::new(),
            inline_mod_stack: Vec::new(),
            block_scope_stack: Vec::new(),
            next_block_scope_id: 0,
            type_param_names: HashMap::new(),
            rel_facts: Vec::new(),
            use_facts: Vec::new(),
            inline_modules: Vec::new(),
            file_enum_variants: HashMap::new(),
            file_tuple_structs: HashMap::new(),
            type_defs: HashMap::new(),
            duplicate_type_defs: HashMap::new(),
            value_defs: HashMap::new(),
            duplicate_value_defs: HashMap::new(),
            opaque_scopes: HashMap::new(),
            scoped_enum_variants: HashMap::new(),
            impl_records: Vec::new(),
            trait_records: Vec::new(),
            extern_crate_facts: Vec::new(),
            derived_defaults: HashMap::new(),
            copy_types: HashMap::new(),
            type_generic_arity: HashMap::new(),
            type_alias_targets: Vec::new(),
        }
    }

    pub(super) fn current_lexical_scope(&self) -> super::LexicalScope {
        super::LexicalScope {
            inline_mods: self.inline_mod_stack.clone(),
            block_ids: self.block_scope_stack.clone(),
        }
    }

    fn record_type_def(&mut self, mod_path: Vec<String>, name: String, kind: super::TypeDefKind) {
        let key = (mod_path, name);
        if let Some(prev) = self.type_defs.insert(key.clone(), kind)
            && (prev != kind || kind == super::TypeDefKind::TypeAlias)
        {
            self.duplicate_type_defs.insert(key, true);
        }
    }

    fn record_value_def(&mut self, mod_path: Vec<String>, name: String, kind: super::ValueDefKind) {
        let key = (mod_path, name);
        if let Some(prev) = self.value_defs.insert(key.clone(), kind)
            && prev != kind
        {
            self.duplicate_value_defs.insert(key, true);
        }
    }

    pub(super) fn push_type_param_scope(&mut self, node: Node<'_>) -> HashMap<String, bool> {
        let saved = self.type_param_names.clone();
        if self.enhanced_graph
            && let Some(list) = child_of_kind(node, "type_parameters")
        {
            for child in children(list) {
                if matches!(
                    child.kind(),
                    "type_parameter" | "constrained_type_parameter"
                ) && let Some(tp_node) = child_of_kind(child, "type_identifier")
                {
                    let tp = super::strip_raw_ident(
                        crate::visit_support::ident(self.source, tp_node)
                            .unwrap_or_else(|| self.text(tp_node)),
                    );
                    if !tp.is_empty() {
                        self.type_param_names.insert(tp.to_owned(), true);
                    }
                } else if child.kind() == "type_identifier" {
                    let tp = super::strip_raw_ident(
                        crate::visit_support::ident(self.source, child)
                            .unwrap_or_else(|| self.text(child)),
                    );
                    if !tp.is_empty() {
                        self.type_param_names.insert(tp.to_owned(), true);
                    }
                }
            }
        }
        saved
    }

    pub(super) fn norm_ident<'b>(&self, raw: &'b str) -> &'b str {
        if self.enhanced_graph {
            super::strip_raw_ident(raw)
        } else {
            raw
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
        self.relate_inner(source, target, rel_type, node, annotations, None);
    }

    pub(super) fn relate_with_fact(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        node: Node<'_>,
        annotations: Map<String, Value>,
        fact: Option<super::AstRelFact>,
    ) {
        self.relate_inner(source, target, rel_type, node, annotations, fact);
    }

    fn relate_inner(
        &mut self,
        source: &str,
        target: &str,
        rel_type: RelationshipType,
        node: Node<'_>,
        annotations: Map<String, Value>,
        fact: Option<super::AstRelFact>,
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
        self.rel_facts.push(fact);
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
                "const_item" => self.const_item(child, None),
                "static_item" => self.static_item(child),
                "type_item" => self.type_item(child, None),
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
        let name = self.norm_ident(self.text(name_node));
        let (derives, attributes) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&attributes);
        let type_params = self.type_parameters(node);
        let lifetimes = self.lifetimes(node);

        let mut metadata = Map::new();
        if !type_params.is_empty() {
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
        if self.enhanced_graph {
            let clean_name = super::strip_raw_ident(name).to_owned();
            if derives.iter().any(|d| {
                matches!(
                    d.as_str(),
                    "Default" | "std::default::Default" | "core::default::Default"
                )
            }) {
                self.derived_defaults
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), true);
            }
            if derives.iter().any(|d| {
                matches!(
                    d.as_str(),
                    "Copy" | "std::marker::Copy" | "core::marker::Copy"
                )
            }) {
                self.copy_types
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), true);
            }
            let arity = count_non_lifetime_type_params(node);
            if arity > 0 {
                self.type_generic_arity
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), arity);
            }
            self.record_type_def(
                self.inline_mod_stack.clone(),
                clean_name,
                super::TypeDefKind::Struct,
            );
        }
        if let Some(list) = child_of_kind(node, "field_declaration_list") {
            self.struct_fields(name, list);
        }
        if let Some(list) = child_of_kind(node, "ordered_field_declaration_list") {
            if self.enhanced_graph {
                self.file_tuple_structs.insert(name.to_owned(), true);
                self.record_value_def(
                    self.inline_mod_stack.clone(),
                    super::strip_raw_ident(name).to_owned(),
                    super::ValueDefKind::TupleStruct,
                );
            }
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
            let field_name = self.norm_ident(self.text(name_node));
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
        let name = self.norm_ident(self.text(name_node));
        let (derives, attributes) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&attributes);
        let type_params = self.type_parameters(node);

        let mut metadata = Map::new();
        if !type_params.is_empty() {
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
        if self.enhanced_graph {
            let clean_name = super::strip_raw_ident(name).to_owned();
            if derives.iter().any(|d| {
                matches!(
                    d.as_str(),
                    "Default" | "std::default::Default" | "core::default::Default"
                )
            }) {
                self.derived_defaults
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), true);
            }
            if derives.iter().any(|d| {
                matches!(
                    d.as_str(),
                    "Copy" | "std::marker::Copy" | "core::marker::Copy"
                )
            }) {
                self.copy_types
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), true);
            }
            let arity = count_non_lifetime_type_params(node);
            if arity > 0 {
                self.type_generic_arity
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), arity);
            }
            self.record_type_def(
                self.inline_mod_stack.clone(),
                clean_name,
                super::TypeDefKind::Enum,
            );
        }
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
        let variant_name = self.norm_ident(self.text(name_node));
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
        if self.enhanced_graph {
            self.file_enum_variants
                .insert((enum_name.to_owned(), variant_name.to_owned()), true);
            self.scoped_enum_variants.insert(
                (
                    self.inline_mod_stack.clone(),
                    super::strip_raw_ident(enum_name).to_owned(),
                    super::strip_raw_ident(variant_name).to_owned(),
                ),
                true,
            );
        }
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

    pub(super) fn extract_self_param_kind(&self, fn_node: Node<'_>) -> super::SelfParamKind {
        let Some(params) = child_of_kind(fn_node, "parameters") else {
            return super::SelfParamKind::None;
        };
        let Some(sp) = child_of_kind(params, "self_parameter") else {
            return super::SelfParamKind::None;
        };
        let has_colon = children(sp)
            .iter()
            .any(|c| !c.is_named() && c.kind() == ":");
        if has_colon {
            let mut ty_node = sp.child_by_field_name("type");
            if ty_node.is_none() {
                let mut seen_colon = false;
                for c in children(sp) {
                    if !c.is_named() && c.kind() == ":" {
                        seen_colon = true;
                    } else if seen_colon && c.is_named() {
                        ty_node = Some(c);
                        break;
                    }
                }
            }
            return match ty_node {
                Some(t)
                    if t.kind() == "type_identifier"
                        && super::strip_raw_ident(self.text(t)) == "Self" =>
                {
                    super::SelfParamKind::ByValue
                }
                Some(t)
                    if t.kind() == "reference_type"
                        && t.child_by_field_name("type").is_some_and(|inner| {
                            inner.kind() == "type_identifier"
                                && super::strip_raw_ident(self.text(inner)) == "Self"
                        }) =>
                {
                    if child_of_kind(t, "mutable_specifier").is_some() {
                        super::SelfParamKind::MutRef
                    } else {
                        super::SelfParamKind::SharedRef
                    }
                }
                _ => super::SelfParamKind::Arbitrary,
            };
        }
        let has_amp = children(sp)
            .iter()
            .any(|c| !c.is_named() && c.kind() == "&");
        if has_amp {
            if child_of_kind(sp, "mutable_specifier").is_some() {
                super::SelfParamKind::MutRef
            } else {
                super::SelfParamKind::SharedRef
            }
        } else {
            super::SelfParamKind::ByValue
        }
    }

    fn extract_item_vis(&self, item_node: Node<'_>) -> super::ItemVis {
        let Some(vis) = child_of_kind(item_node, "visibility_modifier") else {
            return super::ItemVis::Private;
        };
        if children(vis)
            .iter()
            .any(|c| !c.is_named() && c.kind() == "in")
        {
            let path_node = children(vis).into_iter().find(|c| {
                c.is_named()
                    && matches!(
                        c.kind(),
                        "identifier" | "scoped_identifier" | "crate" | "super" | "self"
                    )
            });
            let mut segs = Vec::new();
            let mut truncated = false;
            if let Some(p) = path_node {
                self.collect_ast_path_segs(p, &mut segs, &mut truncated);
            }
            if !truncated && !segs.is_empty() {
                return super::ItemVis::PubIn(segs);
            }
            return super::ItemVis::PubIn(Vec::new());
        }
        if child_of_kind(vis, "crate").is_some() {
            super::ItemVis::PubCrate
        } else if child_of_kind(vis, "super").is_some() {
            super::ItemVis::PubSuper
        } else if child_of_kind(vis, "self").is_some() {
            super::ItemVis::Private
        } else {
            super::ItemVis::Pub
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
        let name = self.norm_ident(self.text(name_node));
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let type_params = self.type_parameters(node);

        let mut symbol = self.symbol(name, SymbolType::Trait, Scope::Global, node);
        symbol.full_name = Some(name.to_owned());
        symbol.visibility = Some(self.visibility(node).to_owned());
        symbol.docstring = self.preceding_comment(node);
        symbol.source_text = limits::kept_str(self.text(node));
        symbol.signature = Some(format!("trait {name}{}", generic_suffix(&type_params)));
        if !type_params.is_empty() {
            symbol
                .metadata
                .insert("type_parameters".to_owned(), pairs_value(&type_params));
        }
        self.symbols.push(symbol);

        let saved_tps = self.push_type_param_scope(node);
        if self.enhanced_graph {
            self.record_type_def(
                self.inline_mod_stack.clone(),
                super::strip_raw_ident(name).to_owned(),
                super::TypeDefKind::Trait,
            );
        }
        if let Some(bounds) = child_of_kind(node, "trait_bounds") {
            for bound in children(bounds) {
                if matches!(bound.kind(), "type_identifier" | "scoped_type_identifier") {
                    let supertrait = self.text(bound);
                    if !supertrait.is_empty() && !is_builtin_type(supertrait) {
                        let annotations = object([("supertrait", Value::Bool(true))]);
                        let fact = if self.enhanced_graph {
                            let mut segs = Vec::new();
                            let mut truncated = false;
                            self.collect_ast_path_segs(bound, &mut segs, &mut truncated);
                            (!truncated && !segs.is_empty()).then(|| {
                                let head_is_tp = segs.first().is_some_and(|s| {
                                    self.type_param_names.contains_key(s.as_str())
                                });
                                super::AstRelFact::ScopedPath {
                                    segs,
                                    scope: self.current_lexical_scope(),
                                    via_self: false,
                                    head_is_type_param: head_is_tp,
                                }
                            })
                        } else {
                            None
                        };
                        self.relate_with_fact(
                            name,
                            supertrait,
                            RelationshipType::Inheritance,
                            bound,
                            annotations,
                            fact,
                        );
                    }
                }
            }
        }

        let qualified_trait_path = if self.inline_mod_stack.is_empty() {
            name.to_owned()
        } else {
            let mut parts = self.inline_mod_stack.clone();
            parts.push(name.to_owned());
            parts.join("::")
        };
        let trait_methods = if let Some(list) = child_of_kind(node, "declaration_list") {
            self.visit_trait_members(name, &qualified_trait_path, list)
        } else {
            Vec::new()
        };
        if self.enhanced_graph {
            self.trait_records.push(super::TraitRecord {
                inline_mod: self.inline_mod_stack.clone(),
                trait_name: super::strip_raw_ident(name).to_owned(),
                methods: trait_methods,
            });
        }
        self.type_param_names = saved_tps;
        self.pop_cfgs(cfg_pushed);
    }

    fn visit_trait_members(
        &mut self,
        trait_name: &str,
        trait_path: &str,
        list: Node<'_>,
    ) -> Vec<super::TraitMethodInfo> {
        let mut trait_methods = Vec::new();
        for child in children(list) {
            match child.kind() {
                "function_signature_item" => {
                    if let Some(mn) =
                        child_of_kind(child, "identifier").or_else(|| child_of_kind(child, "name"))
                    {
                        let m = super::strip_raw_ident(self.text(mn));
                        if !m.is_empty() {
                            trait_methods.push(super::TraitMethodInfo {
                                name: m.to_owned(),
                                self_kind: self.extract_self_param_kind(child),
                            });
                        }
                    }
                    self.trait_method_signature(trait_name, trait_path, child);
                }
                "function_item" => {
                    if let Some(mn) = child_of_kind(child, "identifier") {
                        let m = super::strip_raw_ident(self.text(mn));
                        if !m.is_empty() {
                            trait_methods.push(super::TraitMethodInfo {
                                name: m.to_owned(),
                                self_kind: self.extract_self_param_kind(child),
                            });
                        }
                    }
                    self.function_item(
                        child,
                        MethodContext {
                            parent: Some(trait_name),
                            impl_trait: Some(trait_name),
                            impl_trait_path: Some(trait_path),
                            is_trait_default: true,
                            ..MethodContext::default()
                        },
                    );
                }
                "type_item" => self.type_item(child, Some(trait_name)),
                "const_item" => self.const_item(child, Some(trait_name)),
                "attribute_item" => self.attribute(child),
                _ => {}
            }
        }
        trait_methods
    }

    /// `_handle_trait_method_signature`: an abstract method, always public,
    /// with no docstring. It consumes no pending attributes.
    fn trait_method_signature(&mut self, trait_name: &str, trait_path: &str, node: Node<'_>) {
        let Some(name_node) =
            child_of_kind(node, "identifier").or_else(|| child_of_kind(node, "name"))
        else {
            return;
        };
        let method_name = self.norm_ident(self.text(name_node));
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
        if self.enhanced_graph {
            metadata.insert(
                "impl_kind".to_owned(),
                Value::String("trait_decl".to_owned()),
            );
            metadata.insert(
                "impl_trait".to_owned(),
                Value::String(trait_name.to_owned()),
            );
            metadata.insert(
                "impl_trait_path".to_owned(),
                Value::String(trait_path.to_owned()),
            );
        }
        metadata.extend(modifiers);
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

        if !self.enhanced_graph && target.as_deref().is_none_or(str::is_empty) {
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

        let ty_node = node.child_by_field_name("type");
        let saved_tps = self.push_type_param_scope(node);
        let (target_kind, target_ref_kind, ref_inner_segs) =
            self.classify_impl_target_shape(ty_node, trait_name.is_some());
        let inherent_form = if trait_name.is_none() {
            self.classify_inherent_impl_form(node, ty_node)
        } else {
            super::InherentImplForm::ConstrainedOrComplex
        };
        let impl_allowlisted = target_kind == super::ImplTargetKind::Allowlisted;
        let trait_segs = self.extract_impl_trait_segs(node);
        let impl_trait_path = trait_segs
            .as_ref()
            .map(|s| super::segs_join_colon(s))
            .or_else(|| trait_name.clone());
        let saved = self.impl_target.replace(target.clone());
        let saved_allowlisted = self.impl_target_is_allowlisted;
        self.impl_target_is_allowlisted = impl_allowlisted;
        let saved_segs = self.push_impl_target_segs(node, &target);
        let impl_cfg_attrs = self.take_pending_cfg_attributes();
        let cfg_pushed = self.push_cfgs(&impl_cfg_attrs);
        if let Some(trait_name) = trait_name.as_deref() {
            self.emit_impl_trait_edge(node, &target, trait_name);
        }
        let impl_methods = self.collect_impl_body_items(
            node,
            &target,
            trait_name.as_deref(),
            impl_trait_path.as_deref(),
        );
        if self.enhanced_graph
            && (!impl_methods.is_empty() || trait_name.is_some())
            && let Some(target_segs) = ref_inner_segs
                .as_ref()
                .or(self.impl_target_segs.as_ref())
                .filter(|s| !s.is_empty())
        {
            let rec_target_name = ref_inner_segs
                .as_ref()
                .and_then(|s| s.last().map(super::AstPathSeg::as_str))
                .unwrap_or_else(|| super::strip_raw_ident(&target))
                .to_owned();
            self.impl_records.push(super::ImplRecord {
                scope: self.current_lexical_scope(),
                target_name: rec_target_name,
                target_segs: target_segs.clone(),
                trait_segs,
                methods: impl_methods,
                is_trait_impl: trait_name.is_some(),
                target_kind,
                target_ref_kind,
                inherent_form,
            });
        }
        self.pop_cfgs(cfg_pushed);
        self.type_param_names = saved_tps;
        self.impl_target = saved;
        self.impl_target_segs = saved_segs;
        self.impl_target_is_allowlisted = saved_allowlisted;
    }

    fn is_concrete_builtin_trait_target(&self, mut tn: Node<'_>) -> bool {
        for _ in 0..4 {
            match tn.kind() {
                "parenthesized_type" => {
                    let Some(inner) = children(tn).into_iter().find(Node::is_named) else {
                        return false;
                    };
                    tn = inner;
                }
                "reference_type" | "pointer_type" => {
                    let Some(inner) = tn.child_by_field_name("type") else {
                        return false;
                    };
                    tn = inner;
                }
                _ => break,
            }
        }
        match tn.kind() {
            "primitive_type" | "unit_type" | "never_type" => true,
            "type_identifier" => {
                let id = super::strip_raw_ident(self.text(tn));
                !self.type_param_names.contains_key(id)
                    && matches!(id, "String" | "str" | "bool" | "char")
            }
            _ => false,
        }
    }

    #[allow(clippy::too_many_lines, clippy::manual_contains)]
    fn classify_inherent_impl_form(
        &self,
        impl_node: Node<'_>,
        ty_node: Option<Node<'_>>,
    ) -> super::InherentImplForm {
        if !self.enhanced_graph {
            return super::InherentImplForm::ConstrainedOrComplex;
        }
        let mut had_constraints = child_of_kind(impl_node, "where_clause").is_some();
        let mut impl_type_params: Vec<String> = Vec::new();
        if let Some(tp_list) = child_of_kind(impl_node, "type_parameters") {
            for child in children(tp_list) {
                if !child.is_named() {
                    continue;
                }
                match child.kind() {
                    "lifetime_parameter" | "lifetime" => {
                        if child_of_kind(child, "trait_bounds").is_some()
                            || children(child)
                                .iter()
                                .any(|c| !c.is_named() && c.kind() == ":")
                        {
                            had_constraints = true;
                        }
                    }
                    "type_parameter" | "type_identifier" | "constrained_type_parameter" => {
                        if child.kind() == "constrained_type_parameter"
                            || child_of_kind(child, "trait_bounds").is_some()
                            || children(child)
                                .iter()
                                .any(|c| !c.is_named() && c.kind() == ":")
                        {
                            had_constraints = true;
                        }
                        let tp_n = if child.kind() == "type_identifier" {
                            Some(child)
                        } else {
                            child
                                .child_by_field_name("left")
                                .and_then(|n| {
                                    if n.kind() == "type_identifier" {
                                        Some(n)
                                    } else {
                                        child_of_kind(n, "type_identifier")
                                    }
                                })
                                .or_else(|| child_of_kind(child, "type_identifier"))
                        };
                        let Some(tp_n) = tp_n else {
                            return super::InherentImplForm::ConstrainedOrComplex;
                        };
                        let name = super::strip_raw_ident(self.text(tp_n));
                        if name.is_empty() || impl_type_params.iter().any(|p| p == name) {
                            return super::InherentImplForm::ConstrainedOrComplex;
                        }
                        impl_type_params.push(name.to_owned());
                    }
                    _ => return super::InherentImplForm::ConstrainedOrComplex,
                }
            }
        }
        let Some(mut ty) = ty_node else {
            return super::InherentImplForm::ConstrainedOrComplex;
        };
        for _ in 0..4 {
            if ty.kind() == "parenthesized_type"
                && let Some(inner) = children(ty).into_iter().find(Node::is_named)
            {
                ty = inner;
            } else {
                break;
            }
        }
        if ty.kind() == "generic_type" {
            let Some(head) = ty.child_by_field_name("type") else {
                return super::InherentImplForm::ConstrainedOrComplex;
            };
            if !self.is_valid_nominal_core_type_node(head, false, false) {
                return super::InherentImplForm::ConstrainedOrComplex;
            }
            let Some(args_node) = ty.child_by_field_name("type_arguments") else {
                return if impl_type_params.is_empty() {
                    if had_constraints {
                        super::InherentImplForm::Bounded { arity: 0 }
                    } else {
                        super::InherentImplForm::Unconstrained { arity: 0 }
                    }
                } else {
                    super::InherentImplForm::ConstrainedOrComplex
                };
            };
            let type_args = super::body::non_lifetime_type_arg_nodes(args_node);
            if !impl_type_params.is_empty() {
                if type_args.len() != impl_type_params.len() {
                    return super::InherentImplForm::ConstrainedOrComplex;
                }
                let mut seen: Vec<&str> = Vec::new();
                for arg in type_args {
                    if arg.kind() != "type_identifier" {
                        return super::InherentImplForm::ConstrainedOrComplex;
                    }
                    let id = super::strip_raw_ident(self.text(arg));
                    if !impl_type_params.iter().any(|p| p == id) || seen.iter().any(|p| *p == id) {
                        return super::InherentImplForm::ConstrainedOrComplex;
                    }
                    seen.push(id);
                }
                return if had_constraints {
                    super::InherentImplForm::Bounded {
                        arity: impl_type_params.len(),
                    }
                } else {
                    super::InherentImplForm::Unconstrained {
                        arity: impl_type_params.len(),
                    }
                };
            }
            if had_constraints {
                return super::InherentImplForm::ConstrainedOrComplex;
            }
            let Some(concrete) = self.extract_raw_type_args_from_nodes(&type_args) else {
                return super::InherentImplForm::ConstrainedOrComplex;
            };
            if concrete.is_empty() {
                return super::InherentImplForm::Unconstrained { arity: 0 };
            }
            return super::InherentImplForm::Concrete(concrete);
        }
        if impl_type_params.is_empty() && self.is_valid_nominal_core_type_node(ty, false, false) {
            if had_constraints {
                super::InherentImplForm::Bounded { arity: 0 }
            } else {
                super::InherentImplForm::Unconstrained { arity: 0 }
            }
        } else {
            super::InherentImplForm::ConstrainedOrComplex
        }
    }

    fn classify_impl_target_shape(
        &self,
        ty_node: Option<Node<'_>>,
        has_trait: bool,
    ) -> (
        super::ImplTargetKind,
        super::ImplTargetRefKind,
        Option<Vec<super::AstPathSeg>>,
    ) {
        let impl_allowlisted =
            self.enhanced_graph && ty_node.is_some_and(|t| self.is_allowlisted_impl_target_node(t));
        let mut target_ref_kind = if impl_allowlisted {
            super::ImplTargetRefKind::Value
        } else {
            super::ImplTargetRefKind::Other
        };
        let mut target_kind = if impl_allowlisted {
            super::ImplTargetKind::Allowlisted
        } else {
            super::ImplTargetKind::Other
        };
        let mut ref_inner_segs: Option<Vec<super::AstPathSeg>> = None;
        if self.enhanced_graph
            && has_trait
            && let Some(tn) = ty_node
        {
            if tn.kind() == "reference_type" {
                target_ref_kind = if child_of_kind(tn, "mutable_specifier").is_some() {
                    super::ImplTargetRefKind::MutRef
                } else {
                    super::ImplTargetRefKind::SharedRef
                };
                if let Some(inner) = tn.child_by_field_name("type") {
                    if inner.kind() == "type_identifier"
                        && self
                            .type_param_names
                            .contains_key(super::strip_raw_ident(self.text(inner)))
                    {
                        target_kind = super::ImplTargetKind::BlanketTypeParam;
                    } else if matches!(
                        inner.kind(),
                        "generic_type" | "reference_type" | "pointer_type"
                    ) && let Some((core_node, wrappers, false)) =
                        self.unwrap_allowlisted_type_node(inner, false, false, false)
                        && (!wrappers.is_empty()
                            || matches!(inner.kind(), "reference_type" | "pointer_type"))
                    {
                        let mut segs = Vec::new();
                        let mut truncated = false;
                        self.collect_ast_path_segs(core_node, &mut segs, &mut truncated);
                        if !truncated && !segs.is_empty() {
                            ref_inner_segs = Some(segs);
                            target_kind = super::ImplTargetKind::WrappedInnerAllowlisted;
                        }
                    } else if self.is_allowlisted_impl_target_node(inner) {
                        let mut segs = Vec::new();
                        let mut truncated = false;
                        self.collect_ast_path_segs(inner, &mut segs, &mut truncated);
                        if !truncated && !segs.is_empty() {
                            ref_inner_segs = Some(segs);
                            target_kind = super::ImplTargetKind::RefInnerAllowlisted;
                        }
                    } else if self.is_concrete_builtin_trait_target(inner) {
                        target_kind = super::ImplTargetKind::ConcreteBuiltin;
                    }
                }
            } else if tn.kind() == "type_identifier"
                && self
                    .type_param_names
                    .contains_key(super::strip_raw_ident(self.text(tn)))
            {
                target_kind = super::ImplTargetKind::BlanketTypeParam;
                target_ref_kind = super::ImplTargetRefKind::Value;
            } else if target_kind == super::ImplTargetKind::Other {
                if let Some((core_node, wrappers, false)) =
                    self.unwrap_allowlisted_type_node(tn, false, false, false)
                    && (!wrappers.is_empty() || tn.kind() == "pointer_type")
                {
                    let mut segs = Vec::new();
                    let mut truncated = false;
                    self.collect_ast_path_segs(core_node, &mut segs, &mut truncated);
                    if !truncated && !segs.is_empty() {
                        ref_inner_segs = Some(segs);
                        target_kind = super::ImplTargetKind::WrappedInnerAllowlisted;
                    }
                } else if self.is_concrete_builtin_trait_target(tn) {
                    target_kind = super::ImplTargetKind::ConcreteBuiltin;
                }
            }
        }
        (target_kind, target_ref_kind, ref_inner_segs)
    }

    fn extract_impl_trait_segs(&self, node: Node<'_>) -> Option<Vec<super::AstPathSeg>> {
        if !self.enhanced_graph {
            return None;
        }
        node.child_by_field_name("trait").and_then(|tr_node| {
            let mut segs = Vec::new();
            let mut truncated = false;
            self.collect_ast_path_segs(tr_node, &mut segs, &mut truncated);
            (!truncated && !segs.is_empty()).then_some(segs)
        })
    }

    fn collect_impl_body_items(
        &mut self,
        node: Node<'_>,
        target: &str,
        impl_trait: Option<&str>,
        impl_trait_path: Option<&str>,
    ) -> Vec<super::ImplMethodInfo> {
        let mut impl_methods = Vec::new();
        let Some(list) = child_of_kind(node, "declaration_list") else {
            return impl_methods;
        };
        for child in children(list) {
            match child.kind() {
                "function_item" => {
                    if self.enhanced_graph
                        && let Some(mn) = child_of_kind(child, "identifier")
                    {
                        let m = super::strip_raw_ident(self.text(mn));
                        if !m.is_empty() {
                            impl_methods.push(super::ImplMethodInfo {
                                name: m.to_owned(),
                                self_kind: self.extract_self_param_kind(child),
                                vis: self.extract_item_vis(child),
                            });
                        }
                    }
                    self.function_item(
                        child,
                        MethodContext {
                            parent: Some(target),
                            impl_kind: Some(if impl_trait.is_some() {
                                "trait"
                            } else {
                                "inherent"
                            }),
                            impl_trait,
                            impl_trait_path,
                            is_trait_default: false,
                        },
                    );
                }
                "type_item" => self.type_item(child, Some(target)),
                "const_item" => self.const_item(child, Some(target)),
                "attribute_item" => self.attribute(child),
                _ => {}
            }
        }
        impl_methods
    }

    fn push_impl_target_segs(
        &mut self,
        node: Node<'_>,
        target: &str,
    ) -> Option<Vec<super::AstPathSeg>> {
        if !self.enhanced_graph {
            return None;
        }
        let mut segs = Vec::new();
        if let Some(ty_node) = node.child_by_field_name("type") {
            let mut dummy = false;
            self.collect_ast_path_segs(ty_node, &mut segs, &mut dummy);
        }
        if segs.is_empty() {
            segs.push(super::AstPathSeg::simple_ident(target));
        }
        self.impl_target_segs.replace(segs)
    }

    fn emit_impl_trait_edge(&mut self, node: Node<'_>, target: &str, trait_name: &str) {
        let annotations = object([
            ("trait_name", Value::String(trait_name.to_owned())),
            ("target", Value::String(target.to_owned())),
            ("impl_kind", Value::String("trait".to_owned())),
        ]);
        let fact = if self.enhanced_graph {
            node.child_by_field_name("trait").and_then(|tr_node| {
                let mut segs = Vec::new();
                let mut truncated = false;
                self.collect_ast_path_segs(tr_node, &mut segs, &mut truncated);
                (!truncated && !segs.is_empty()).then(|| super::AstRelFact::ScopedPath {
                    segs,
                    scope: self.current_lexical_scope(),
                    via_self: false,
                    head_is_type_param: false,
                })
            })
        } else {
            None
        };
        self.relate_with_fact(
            target,
            trait_name,
            RelationshipType::Implementation,
            node,
            annotations,
            fact,
        );
    }

    fn build_fn_symbol_metadata(
        &self,
        modifiers: &Map<String, Value>,
        type_params: &[(String, String)],
        context: MethodContext<'_>,
        is_static_method: bool,
        is_test_fn: bool,
    ) -> Map<String, Value> {
        let mut metadata = modifiers.clone();
        if !type_params.is_empty() {
            metadata.insert("type_parameters".to_owned(), pairs_value(type_params));
        }
        if let Some(kind) = context.impl_kind {
            metadata.insert("impl_kind".to_owned(), Value::String(kind.to_owned()));
        } else if self.enhanced_graph && context.is_trait_default {
            metadata.insert(
                "impl_kind".to_owned(),
                Value::String("trait_decl".to_owned()),
            );
        }
        if let Some(trait_name) = context.impl_trait
            && (context.impl_kind.is_some() || self.enhanced_graph)
        {
            metadata.insert(
                "impl_trait".to_owned(),
                Value::String(trait_name.to_owned()),
            );
        }
        if self.enhanced_graph
            && let Some(trait_path) = context.impl_trait_path
        {
            metadata.insert(
                "impl_trait_path".to_owned(),
                Value::String(trait_path.to_owned()),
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
        metadata
    }

    /// `_handle_function_item`: a free function, or a method when it has a
    /// parent (impl target or trait). A method is always `public`; one
    /// without a `self` parameter is static.
    pub(super) fn function_item(&mut self, node: Node<'_>, context: MethodContext<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let func_name = self.norm_ident(self.text(name_node));
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let is_test_fn = Self::attrs_mark_test(&pending_attrs);
        let modifiers = self.function_modifiers(node);
        let type_params = self.type_parameters(node);
        let is_method = context.parent.is_some();
        let is_static_method = is_method && !self.has_self_parameter(node);
        let return_type = self.return_type(node);
        let full_name = context
            .parent
            .map_or_else(|| func_name.to_owned(), |p| format!("{p}.{func_name}"));
        let metadata = self.build_fn_symbol_metadata(
            &modifiers,
            &type_params,
            context,
            is_static_method,
            is_test_fn,
        );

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

        let saved_tps = self.push_type_param_scope(node);
        if self.enhanced_graph && context.parent.is_none() && self.block_scope_stack.is_empty() {
            self.record_value_def(
                self.inline_mod_stack.clone(),
                super::strip_raw_ident(func_name).to_owned(),
                super::ValueDefKind::Function,
            );
        }
        self.signature_type_references(&full_name, node);
        if self.enhanced_graph {
            self.collect_fn_sig_type_idents(&full_name, node, sym_range);
        }
        self.walk_function_body(node, &full_name);
        self.type_param_names = saved_tps;
        self.pop_cfgs(cfg_pushed);
    }

    fn walk_function_body(&mut self, node: Node<'_>, full_name: &str) {
        let Some(block) = child_of_kind(node, "block") else {
            return;
        };
        let saved_state = if self.enhanced_graph {
            let saved_locals = std::mem::take(&mut self.local_vars);
            let saved_inits = std::mem::take(&mut self.local_inits);
            let saved_var_refs = std::mem::take(&mut self.local_var_refs);
            let saved_surface_forms = std::mem::take(&mut self.local_surface_forms);
            let saved_init_facts = std::mem::take(&mut self.local_init_facts);
            let saved_bindings = std::mem::take(&mut self.local_bindings);
            let saved_unqual_macros = std::mem::take(&mut self.local_var_unqual_macros);
            self.seed_param_types(node);
            Some((
                saved_locals,
                saved_inits,
                saved_var_refs,
                saved_surface_forms,
                saved_init_facts,
                saved_bindings,
                saved_unqual_macros,
            ))
        } else {
            None
        };
        self.walk_body(block, full_name);
        if let Some((
            saved_locals,
            saved_inits,
            saved_var_refs,
            saved_surface_forms,
            saved_init_facts,
            saved_bindings,
            saved_unqual_macros,
        )) = saved_state
        {
            self.local_vars = saved_locals;
            self.local_inits = saved_inits;
            self.local_var_refs = saved_var_refs;
            self.local_surface_forms = saved_surface_forms;
            self.local_init_facts = saved_init_facts;
            self.local_bindings = saved_bindings;
            self.local_var_unqual_macros = saved_unqual_macros;
        }
    }

    /// `_handle_const_item`.
    fn const_item(&mut self, node: Node<'_>, parent: Option<&str>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.norm_ident(self.text(name_node));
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
        self.symbols.push(symbol);

        if self.enhanced_graph && parent.is_none() {
            let alias_name = super::strip_raw_ident(name).to_owned();
            self.record_type_def(
                self.inline_mod_stack.clone(),
                alias_name.clone(),
                super::TypeDefKind::TypeAlias,
            );
            let target_ty_node = children(node)
                .into_iter()
                .rev()
                .find(|c| ALIAS_TARGET_KINDS.contains(&c.kind()) && *c != name_node);
            if let Some(ty_n) = target_ty_node {
                let saved_alias_tps = self.push_type_param_scope(node);
                if let Some((core_node, _, false)) =
                    self.unwrap_allowlisted_type_node(ty_n, false, true, false)
                {
                    let mut segs = Vec::new();
                    let mut truncated = false;
                    self.collect_ast_path_segs(core_node, &mut segs, &mut truncated);
                    if !truncated && !segs.is_empty() && !alias_name.is_empty() {
                        self.type_alias_targets.push((
                            self.inline_mod_stack.clone(),
                            alias_name,
                            self.current_lexical_scope(),
                            segs,
                        ));
                    }
                }
                self.type_param_names = saved_alias_tps;
            }
        }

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
        let name = self.norm_ident(self.text(name_node));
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
    #[allow(clippy::too_many_lines)]
    fn type_item(&mut self, node: Node<'_>, parent: Option<&str>) {
        let Some(name_node) = child_of_kind(node, "type_identifier") else {
            return;
        };
        let name = self.norm_ident(self.text(name_node));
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
        self.symbols.push(symbol);

        if self.enhanced_graph && parent.is_none() {
            let alias_name = super::strip_raw_ident(name).to_owned();
            self.record_type_def(
                self.inline_mod_stack.clone(),
                alias_name.clone(),
                super::TypeDefKind::TypeAlias,
            );
            let target_ty_node = children(node)
                .into_iter()
                .rev()
                .find(|c| ALIAS_TARGET_KINDS.contains(&c.kind()) && *c != name_node);
            if let Some(ty_n) = target_ty_node {
                let saved_alias_tps = self.push_type_param_scope(node);
                if let Some((core_node, _, false)) =
                    self.unwrap_allowlisted_type_node(ty_n, false, true, false)
                {
                    let mut segs = Vec::new();
                    let mut truncated = false;
                    self.collect_ast_path_segs(core_node, &mut segs, &mut truncated);
                    if !truncated && !segs.is_empty() && !alias_name.is_empty() {
                        self.type_alias_targets.push((
                            self.inline_mod_stack.clone(),
                            alias_name,
                            self.current_lexical_scope(),
                            segs,
                        ));
                    }
                }
                self.type_param_names = saved_alias_tps;
            }
        }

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

    fn attrs_have_exact_path(attrs: &[Value], target: &str) -> bool {
        attrs.iter().any(|attr| {
            if attr.get("name").and_then(Value::as_str) == Some(target) {
                return true;
            }
            let raw = attr.get("text").and_then(Value::as_str).unwrap_or("");
            with_parsed_rust_attribute(raw, |src, attr_node| {
                rust_attribute_path(src, attr_node) == target
            })
            .unwrap_or(false)
        })
    }

    fn mod_item(&mut self, node: Node<'_>) {
        let Some(name_node) = child_of_kind(node, "identifier") else {
            return;
        };
        let name = self.norm_ident(self.text(name_node));
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let is_cfg_test = Self::attrs_mark_test(&pending_attrs) || name == "tests";
        let is_macro_use =
            self.enhanced_graph && Self::attrs_have_exact_path(&pending_attrs, "macro_use");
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
            if is_macro_use {
                let clean_mod = super::strip_raw_ident(name);
                if !clean_mod.is_empty() {
                    self.macro_use_mods
                        .push((self.inline_mod_stack.clone(), clean_mod.to_owned()));
                }
            }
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
            self.inline_mod_stack
                .push(super::strip_raw_ident(name).to_owned());
            self.inline_modules.push(self.inline_mod_stack.clone());
        }
        let saved_macros =
            (self.enhanced_graph && !is_macro_use).then(|| self.local_macro_defs.clone());
        if is_macro_use {
            self.macro_use_depth += 1;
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
                "const_item" => self.const_item(child, None),
                "static_item" => self.static_item(child),
                "type_item" => self.type_item(child, None),
                "mod_item" if self.enhanced_graph => self.mod_item(child),
                "use_declaration" => self.use_declaration(child),
                "macro_definition" => self.macro_definition(child),
                "attribute_item" => self.attribute(child),
                _ => {}
            }
        }
        if is_macro_use {
            self.macro_use_depth = self.macro_use_depth.saturating_sub(1);
        }
        if let Some(prev_macros) = saved_macros {
            self.local_macro_defs = prev_macros;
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
        let name = self.norm_ident(self.text(name_node));
        let (_, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        if self.enhanced_graph {
            let clean_name = super::strip_raw_ident(name);
            if !clean_name.is_empty() {
                let item_free = super::body::macro_def_is_provably_item_free(node, self.source);
                self.local_macro_defs
                    .insert(clean_name.to_owned(), item_free);
                if Self::attrs_have_exact_path(&pending_attrs, "macro_export")
                    || self.macro_use_depth > 0
                {
                    self.exported_macro_defs.insert(clean_name.to_owned(), true);
                } else if self.inline_mod_stack.is_empty() {
                    self.top_macro_defs.insert(clean_name.to_owned(), true);
                }
            }
        }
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
        let name = self.norm_ident(self.text(name_node));
        let (derives, pending_attrs) = self.consume_pending();
        let cfg_pushed = self.push_cfgs(&pending_attrs);
        let mut metadata = object([("is_union", Value::Bool(true))]);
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
        if self.enhanced_graph {
            let is_self_alias =
                alias.is_some() && children(node).iter().any(|c| c.kind() == "self");
            let eff_target = if is_self_alias { "self" } else { crate_name };
            let eff_local =
                super::strip_raw_ident(alias.filter(|a| !a.is_empty()).unwrap_or(eff_target));
            if eff_local != "_" && !eff_local.is_empty() {
                self.extern_crate_facts.push((
                    eff_local.to_owned(),
                    super::strip_raw_ident(eff_target).to_owned(),
                ));
            }
        }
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
        let vis = self.visibility(node);
        let is_pub = vis == "public";
        let is_reexport = vis != "private";
        let use_cfg_attrs = self.take_pending_cfg_attributes();
        let cfg_pushed = self.push_cfgs(&use_cfg_attrs);
        if self.enhanced_graph {
            let mut bound_names = Vec::new();
            super::body::collect_use_bound_names_ast(node, self.source, &mut bound_names);
            for bn in bound_names {
                self.local_macro_defs.remove(&bn);
            }
            for child in children(node) {
                if !child.is_named()
                    || matches!(child.kind(), "attribute_item" | "visibility_modifier")
                {
                    continue;
                }
                self.collect_use_tree_ast(child, &[], is_reexport);
            }
        }
        self.use_paths(node, "", &[], is_pub);
        self.pop_cfgs(cfg_pushed);
    }

    fn import_edge(
        &mut self,
        full_path: &str,
        node: Node<'_>,
        extra: &[(&str, Value)],
        is_pub: bool,
    ) {
        self.import_edge_with_segs(full_path, node, extra, is_pub, None);
    }

    fn import_edge_with_segs(
        &mut self,
        full_path: &str,
        node: Node<'_>,
        extra: &[(&str, Value)],
        is_pub: bool,
        segs: Option<Vec<super::AstPathSeg>>,
    ) {
        let mut annotations = object([("path", Value::String(full_path.to_owned()))]);
        for (key, value) in extra {
            annotations.insert((*key).to_owned(), value.clone());
        }
        annotations.insert("re_export".to_owned(), Value::Bool(is_pub));
        let stem = self.stem.clone();
        let fact = if self.enhanced_graph {
            segs.filter(|s| !s.is_empty())
                .map(|s| super::AstRelFact::ScopedPath {
                    segs: s,
                    scope: self.current_lexical_scope(),
                    via_self: false,
                    head_is_type_param: false,
                })
        } else {
            None
        };
        self.relate_with_fact(
            &stem,
            full_path,
            RelationshipType::Imports,
            node,
            annotations,
            fact,
        );
    }

    pub(super) fn collect_use_tree_ast(
        &mut self,
        node: Node<'_>,
        prefix: &[super::AstPathSeg],
        is_pub: bool,
    ) {
        if prefix.len() >= super::MAX_RUST_PATH_SEGMENTS {
            return;
        }
        match node.kind() {
            "identifier" | "crate" | "super" | "self" | "scoped_identifier" => {
                self.push_simple_use_fact(node, prefix, is_pub);
            }
            "use_as_clause" => {
                if let (Some(path_node), Some(alias_node)) = (
                    node.child_by_field_name("path"),
                    node.child_by_field_name("alias"),
                ) {
                    let alias = crate::visit_support::ident(self.source, alias_node)
                        .map_or("", super::strip_raw_ident)
                        .to_owned();
                    let segs = self.ast_use_segs(path_node, prefix);
                    if alias == "_" && !segs.is_empty() {
                        self.use_facts.push(super::AstUseFact {
                            segs,
                            local_name: None,
                            scope: self.current_lexical_scope(),
                            is_pub,
                            is_glob: false,
                            is_local_mod_shadow: false,
                            is_anon_trait: true,
                        });
                    } else if !alias.is_empty() && alias != "_" && !segs.is_empty() {
                        self.push_use_fact(segs, Some(alias), is_pub, false, false);
                    }
                }
            }
            "scoped_use_list" => {
                let mut next_prefix = prefix.to_vec();
                if let Some(path_node) = node.child_by_field_name("path") {
                    let mut truncated = false;
                    self.collect_ast_path_segs(path_node, &mut next_prefix, &mut truncated);
                    if truncated {
                        return;
                    }
                }
                if let Some(list_node) = node.child_by_field_name("list") {
                    for child in children(list_node) {
                        if child.is_named() {
                            self.collect_use_tree_ast(child, &next_prefix, is_pub);
                        }
                    }
                }
            }
            "use_list" => {
                for child in children(node) {
                    if child.is_named() {
                        self.collect_use_tree_ast(child, prefix, is_pub);
                    }
                }
            }
            "use_wildcard" => {
                let mut segs = prefix.to_vec();
                let mut truncated = false;
                for child in children(node) {
                    if child.is_named() {
                        self.collect_ast_path_segs(child, &mut segs, &mut truncated);
                        break;
                    }
                }
                if !truncated && !segs.is_empty() {
                    self.push_use_fact(segs, None, is_pub, true, false);
                }
            }
            _ => {}
        }
    }

    fn push_simple_use_fact(&mut self, node: Node<'_>, prefix: &[super::AstPathSeg], is_pub: bool) {
        let mut segs = prefix.to_vec();
        let mut truncated = false;
        if node.kind() != "self" || segs.is_empty() {
            self.collect_ast_path_segs(node, &mut segs, &mut truncated);
        }
        if truncated || segs.is_empty() {
            return;
        }
        let local_name = segs
            .last()
            .and_then(super::AstPathSeg::is_ident_without_generics)
            .map(str::to_owned);
        self.push_use_fact(segs, local_name, is_pub, false, false);
    }

    pub(super) fn push_use_fact(
        &mut self,
        segs: Vec<super::AstPathSeg>,
        local_name: Option<String>,
        is_pub: bool,
        is_glob: bool,
        is_local_mod_shadow: bool,
    ) {
        self.use_facts.push(super::AstUseFact {
            segs,
            local_name,
            scope: self.current_lexical_scope(),
            is_pub,
            is_glob,
            is_local_mod_shadow,
            is_anon_trait: false,
        });
    }

    fn ast_use_segs(
        &self,
        node: Node<'_>,
        prefix_segs: &[super::AstPathSeg],
    ) -> Vec<super::AstPathSeg> {
        let mut segs = prefix_segs.to_vec();
        if node.kind() != "self" || segs.is_empty() {
            let mut dummy = false;
            self.collect_ast_path_segs(node, &mut segs, &mut dummy);
        }
        segs
    }

    fn opt_use_segs(
        &self,
        node: Node<'_>,
        prefix_segs: &[super::AstPathSeg],
    ) -> Option<Vec<super::AstPathSeg>> {
        self.enhanced_graph
            .then(|| self.ast_use_segs(node, prefix_segs))
    }

    fn ast_use_wildcard_segs(
        &self,
        wildcard_node: Node<'_>,
        prefix_segs: &[super::AstPathSeg],
        initial: Option<Vec<super::AstPathSeg>>,
    ) -> Option<Vec<super::AstPathSeg>> {
        if !self.enhanced_graph {
            return None;
        }
        let mut s = initial.unwrap_or_else(|| prefix_segs.to_vec());
        if s.len() == prefix_segs.len() {
            for wc_child in children(wildcard_node) {
                if wc_child.is_named() {
                    s = self.ast_use_segs(wc_child, prefix_segs);
                    break;
                }
            }
        }
        Some(s)
    }

    fn use_as_clause_enhanced(
        &mut self,
        child: Node<'_>,
        prefix: &str,
        prefix_segs: &[super::AstPathSeg],
        is_pub: bool,
    ) -> bool {
        let (Some(path_node), Some(alias_node)) = (
            child.child_by_field_name("path"),
            child.child_by_field_name("alias"),
        ) else {
            return false;
        };
        let segs = self.ast_use_segs(path_node, prefix_segs);
        let full_path = if segs.is_empty() {
            format!("{prefix}{}", self.text(path_node))
        } else {
            super::segs_join_colon(&segs)
        };
        let alias = crate::visit_support::ident(self.source, alias_node)
            .unwrap_or_else(|| self.text(alias_node));
        self.imports.insert(alias.to_owned(), full_path.clone());
        self.import_edge_with_segs(
            &full_path,
            child,
            &[("alias", Value::String(alias.to_owned()))],
            is_pub,
            Some(segs),
        );
        true
    }

    /// `_extract_use_paths`, also called on a `use_as_clause` inside a
    /// bracketed list. Python quirks kept:
    ///
    /// * `use a::*;` puts the path INSIDE the `use_wildcard` node, where
    ///   Python does not look, so the target is `::*` (plus any prefix);
    /// * in `{a::b as c}` the recursion records `…a::b` (short name `b`)
    ///   and then `…c`, the alias as if it were a path;
    /// * a bare top-level `use {…}` list skips `a::b` and nested lists.
    fn use_paths(
        &mut self,
        node: Node<'_>,
        prefix: &str,
        prefix_segs: &[super::AstPathSeg],
        is_pub: bool,
    ) {
        let all = children(node);
        for (position, &child) in all.iter().enumerate() {
            match child.kind() {
                "scoped_identifier" => {
                    let path = self.text(child);
                    let full_path = format!("{prefix}{path}");
                    let short = path.rsplit_once("::").map_or(path, |(_, r)| r);
                    self.imports.insert(short.to_owned(), full_path.clone());
                    let segs = self.opt_use_segs(child, prefix_segs);
                    self.import_edge_with_segs(&full_path, child, &[], is_pub, segs);
                }
                "use_as_clause" => {
                    if self.enhanced_graph
                        && self.use_as_clause_enhanced(child, prefix, prefix_segs, is_pub)
                    {
                        continue;
                    }
                    let path_node = child_of_kind(child, "scoped_identifier")
                        .or_else(|| child_of_kind(child, "identifier"));
                    let identifiers = children_of_kind(child, "identifier");
                    if let (Some(path_node), Some(alias_node)) = (path_node, identifiers.last()) {
                        let full_path = format!("{prefix}{}", self.text(path_node));
                        let alias = self.text(*alias_node);
                        self.imports.insert(alias.to_owned(), full_path.clone());
                        let extra = [("alias", Value::String(alias.to_owned()))];
                        self.import_edge(&full_path, child, &extra, is_pub);
                    }
                }
                "use_list" => {
                    let mut scope_path = String::new();
                    let mut scope_segs = prefix_segs.to_vec();
                    for sibling in &all[..position] {
                        if matches!(sibling.kind(), "scoped_identifier" | "identifier") {
                            scope_path = format!("{}::", self.text(*sibling));
                            if self.enhanced_graph {
                                scope_segs = self.ast_use_segs(*sibling, prefix_segs);
                            }
                        }
                    }
                    for item in children(child) {
                        match item.kind() {
                            "identifier" => {
                                let full = format!("{prefix}{scope_path}{}", self.text(item));
                                self.imports
                                    .insert(self.text(item).to_owned(), full.clone());
                                let segs = self.opt_use_segs(item, &scope_segs);
                                self.import_edge_with_segs(&full, item, &[], is_pub, segs);
                            }
                            "self" => self.import_self(prefix, &scope_path),
                            "use_as_clause" => {
                                let pfx = format!("{prefix}{scope_path}");
                                self.use_paths(item, &pfx, &scope_segs, is_pub);
                            }
                            _ => {}
                        }
                    }
                }
                "scoped_use_list" => self.scoped_use_list(child, prefix, prefix_segs, is_pub),
                "use_wildcard" => {
                    let mut path = prefix.trim_end_matches(':');
                    let mut wc_segs = None;
                    for sibling in &all[..position] {
                        if matches!(sibling.kind(), "scoped_identifier" | "identifier") {
                            path = self.text(*sibling);
                            wc_segs = self.opt_use_segs(*sibling, prefix_segs);
                        }
                    }
                    let segs = self.ast_use_wildcard_segs(child, prefix_segs, wc_segs);
                    let glob = format!("{path}::*");
                    self.imports.insert(glob.clone(), glob.clone());
                    let extra = [("glob", Value::Bool(true))];
                    self.import_edge_with_segs(&glob, child, &extra, is_pub, segs);
                }
                "identifier" if position + 1 == all.len() => {
                    let name = self.text(child);
                    if name != "use" && name != "pub" {
                        let full_path = format!("{prefix}{name}");
                        self.imports.insert(name.to_owned(), full_path.clone());
                        let segs = self.opt_use_segs(child, prefix_segs);
                        self.import_edge_with_segs(&full_path, child, &[], is_pub, segs);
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
    fn scoped_use_list(
        &mut self,
        node: Node<'_>,
        prefix: &str,
        prefix_segs: &[super::AstPathSeg],
        is_pub: bool,
    ) {
        let mut parts = Vec::new();
        let mut full_segs = prefix_segs.to_vec();
        let mut use_list = None;
        for child in children(node) {
            match child.kind() {
                "use_list" => use_list = Some(child),
                "identifier" | "scoped_identifier" | "self" | "crate" | "super" => {
                    parts.push(self.text(child));
                    if self.enhanced_graph {
                        let mut dummy = false;
                        self.collect_ast_path_segs(child, &mut full_segs, &mut dummy);
                    }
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
                    let segs = self
                        .enhanced_graph
                        .then(|| self.ast_use_segs(item, &full_segs));
                    self.import_edge_with_segs(&full_path, item, &[], is_pub, segs);
                }
                "scoped_use_list" => {
                    self.scoped_use_list(item, &full_prefix, &full_segs, is_pub);
                }
                "use_as_clause" if self.enhanced_graph => {
                    self.use_paths(item, &full_prefix, &full_segs, is_pub);
                }
                "self" => self.import_self(prefix, &scope_path),
                "use_wildcard" => {
                    let glob = format!("{}::*", full_prefix.trim_end_matches(':'));
                    self.imports.insert(glob.clone(), glob.clone());
                    let segs = self.enhanced_graph.then(|| full_segs.clone());
                    self.import_edge_with_segs(
                        &glob,
                        item,
                        &[("glob", Value::Bool(true))],
                        is_pub,
                        segs,
                    );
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

/// Pairs as Python's JSON writes a list of tuples.
fn pairs_value(pairs: &[Pair]) -> Value {
    Value::Array(
        pairs
            .iter()
            .map(|(n, t)| Value::Array(vec![Value::String(n.clone()), Value::String(t.clone())]))
            .collect(),
    )
}

fn count_non_lifetime_type_params(node: Node<'_>) -> usize {
    let Some(list) = child_of_kind(node, "type_parameters") else {
        return 0;
    };
    children(list)
        .into_iter()
        .filter(|c| {
            matches!(
                c.kind(),
                "type_parameter"
                    | "constrained_type_parameter"
                    | "optional_type_parameter"
                    | "const_parameter"
                    | "type_identifier"
            )
        })
        .count()
}

fn ast_impl_type_name(node: Node<'_>, source: &str) -> Option<String> {
    match node.kind() {
        "type_identifier" | "primitive_type" => crate::visit_support::ident(source, node)
            .map(super::strip_raw_ident)
            .filter(|s| !s.is_empty())
            .map(str::to_owned),
        "scoped_type_identifier" => node
            .child_by_field_name("name")
            .and_then(|n| ast_impl_type_name(n, source)),
        "generic_type" | "reference_type" | "pointer_type" => node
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

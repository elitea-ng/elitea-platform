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
    pub derived_std_traits: HashMap<(Vec<String>, String), u16>,
    pub copy_types: HashMap<(Vec<String>, String), bool>,
    pub defs_by_inline_mod: HashMap<Vec<String>, Vec<String>>,
    pub type_generic_arity: HashMap<(Vec<String>, String), usize>,
    pub type_generic_defaults: HashMap<(Vec<String>, String), Vec<Option<super::RawTypeArg>>>,
    pub type_alias_targets: Vec<super::AstTypeAliasDef>,
    pub macro_trait_fn_names: HashMap<String, bool>,
    pub non_trait_ident_uses: HashMap<String, bool>,
    pub strict_type_non_trait_uses: HashMap<String, bool>,
    pub trait_zone_ident_uses: HashMap<String, bool>,
    pub macro_invoked_idents: HashMap<String, bool>,
    pub invoked_item_macro_names: HashMap<String, bool>,
    pub zero_arg_item_macros: Vec<String>,
    pub has_opaque_impl_macro: bool,
    pub has_file_opaque_impl_macro: bool,
    pub macro_impl_defs: Vec<super::MacroImplDefInfo>,
    pub attr_macro_poisoned_types: Vec<(Vec<String>, String)>,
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
        derived_std_traits: HashMap::new(),
        copy_types: HashMap::new(),
        defs_by_inline_mod: HashMap::new(),
        type_generic_arity: HashMap::new(),
        type_generic_defaults: HashMap::new(),
        type_alias_targets: Vec::new(),
        macro_trait_fn_names: HashMap::new(),
        non_trait_ident_uses: HashMap::new(),
        strict_type_non_trait_uses: HashMap::new(),
        trait_zone_ident_uses: HashMap::new(),
        macro_invoked_idents: HashMap::new(),
        invoked_item_macro_names: HashMap::new(),
        zero_arg_item_macros: Vec::new(),
        has_opaque_impl_macro: false,
        has_file_opaque_impl_macro: false,
        macro_impl_defs: Vec::new(),
        attr_macro_poisoned_types: Vec::new(),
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
        let (macro_fns, non_trait_uses, strict_type_uses, trait_zone_uses) =
            collect_macro_local_traits_and_non_trait_uses(tree.root_node(), source);
        visitor.macro_trait_fn_names = macro_fns;
        visitor.non_trait_ident_uses = non_trait_uses;
        visitor.strict_type_non_trait_uses = strict_type_uses;
        visitor.trait_zone_ident_uses = trait_zone_uses;
        visitor.macro_inherent_facts =
            super::body::collect_macro_inherent_facts(tree.root_node(), source);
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
            derived_std_traits: self.derived_std_traits,
            copy_types: self.copy_types,
            defs_by_inline_mod,
            type_generic_arity: self.type_generic_arity,
            type_generic_defaults: self.type_generic_defaults,
            type_alias_targets: self.type_alias_targets,
            macro_trait_fn_names: self.macro_trait_fn_names,
            non_trait_ident_uses: self.non_trait_ident_uses,
            strict_type_non_trait_uses: self.strict_type_non_trait_uses,
            trait_zone_ident_uses: self.trait_zone_ident_uses,
            macro_invoked_idents: self.macro_inherent_facts.macro_invoked_idents,
            invoked_item_macro_names: self.macro_inherent_facts.invoked_item_macro_names,
            zero_arg_item_macros: self.macro_inherent_facts.zero_arg_item_macros,
            has_opaque_impl_macro: self.macro_inherent_facts.has_opaque_impl_macro,
            has_file_opaque_impl_macro: self.macro_inherent_facts.has_file_opaque_impl_macro,
            macro_impl_defs: self.macro_inherent_facts.macro_impl_defs,
            attr_macro_poisoned_types: self.macro_inherent_facts.attr_macro_poisoned_types,
        }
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
    pub impl_trait_path: Option<&'a str>,
    pub is_trait_default: bool,
    pub inherited_generics: Option<&'a EnhancedGenerics>,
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

struct ImplTargetShape {
    target_kind: super::ImplTargetKind,
    target_ref_kind: super::ImplTargetRefKind,
    ref_inner_segs: Option<Vec<super::AstPathSeg>>,
    target_wrapper: Option<super::SurfaceLayer>,
}

struct ImplRecordFlags {
    is_trait_impl: bool,
    has_macro_body: bool,
    is_unconstrained_blanket: bool,
    inherent_form: super::InherentImplForm,
    trait_target_form: super::TraitImplTargetForm,
}

struct SavedFnBodyState {
    locals: HashMap<String, String>,
    inits: HashMap<String, String>,
    var_refs: HashMap<String, super::ScopedTypeRef>,
    var_raw_types: HashMap<String, (super::LexicalScope, super::RawTypeArg)>,
    surface_forms: HashMap<String, super::SurfaceRefForm>,
    init_facts: HashMap<String, super::MethodReceiverFact>,
    bindings: HashSet<String>,
    unqual_macros: HashMap<String, Vec<String>>,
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
    pub(super) impl_trait_segs: Option<Vec<super::AstPathSeg>>,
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
    pub(super) local_var_raw_types: HashMap<String, (super::LexicalScope, super::RawTypeArg)>,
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
    pub(super) derived_std_traits: HashMap<(Vec<String>, String), u16>,
    pub(super) copy_types: HashMap<(Vec<String>, String), bool>,
    pub(super) type_generic_arity: HashMap<(Vec<String>, String), usize>,
    pub(super) type_generic_defaults:
        HashMap<(Vec<String>, String), Vec<Option<super::RawTypeArg>>>,
    pub(super) type_alias_targets: Vec<super::AstTypeAliasDef>,
    pub(super) macro_trait_fn_names: HashMap<String, bool>,
    pub(super) non_trait_ident_uses: HashMap<String, bool>,
    pub(super) strict_type_non_trait_uses: HashMap<String, bool>,
    pub(super) trait_zone_ident_uses: HashMap<String, bool>,
    pub(super) macro_inherent_facts: super::MacroInherentFileFacts,
    pub(super) block_unqual_macros: Vec<String>,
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
            impl_trait_segs: None,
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
            local_var_raw_types: HashMap::new(),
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
            derived_std_traits: HashMap::new(),
            copy_types: HashMap::new(),
            type_generic_arity: HashMap::new(),
            type_generic_defaults: HashMap::new(),
            type_alias_targets: Vec::new(),
            macro_trait_fn_names: HashMap::new(),
            non_trait_ident_uses: HashMap::new(),
            strict_type_non_trait_uses: HashMap::new(),
            trait_zone_ident_uses: HashMap::new(),
            macro_inherent_facts: super::MacroInherentFileFacts::default(),
            block_unqual_macros: Vec::new(),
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
        const EDGE_FIXED_BYTES: usize = 128;
        if limits::is_exceeded() {
            return;
        }
        let ann_bytes: usize = annotations
            .iter()
            .filter(|(k, _)| !matches!(k.as_str(), "type_parameters" | "const_parameters"))
            .map(|(_, v)| annotation_value_bytes(v))
            .fold(0usize, usize::saturating_add);
        let cfg_bytes = if self.enhanced_graph && !self.active_cfgs.is_empty() {
            self.active_cfgs
                .iter()
                .map(String::len)
                .fold(0usize, usize::saturating_add)
        } else {
            0
        };
        let path_bytes = self.file.len().saturating_mul(2);
        let edge_bytes = source
            .len()
            .saturating_add(target.len())
            .saturating_add(ann_bytes)
            .saturating_add(cfg_bytes)
            .saturating_add(path_bytes)
            .saturating_add(EDGE_FIXED_BYTES);
        if !limits::charge(edge_bytes) {
            return;
        }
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
            if limits::is_exceeded() {
                return;
            }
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
            if limits::is_exceeded() {
                return;
            }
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
        if self.enhanced_graph {
            let clean_name = super::strip_raw_ident(name).to_owned();
            self.record_enhanced_type_derives(&clean_name, &derives);
            if node_has_opaque_macro_attr(self.source, node, false, false) {
                self.macro_inherent_facts
                    .attr_macro_poisoned_types
                    .push((self.inline_mod_stack.clone(), clean_name.clone()));
            }
            let arity = count_non_lifetime_type_params(node);
            if arity > 0 {
                self.type_generic_arity
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), arity);
                if let Some(defaults) = self.extract_type_param_defaults(node) {
                    self.type_generic_defaults.insert(
                        (self.inline_mod_stack.clone(), clean_name.clone()),
                        defaults,
                    );
                }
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
            if limits::is_exceeded() {
                return;
            }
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
            if limits::is_exceeded() {
                return;
            }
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
        if self.enhanced_graph {
            let clean_name = super::strip_raw_ident(name).to_owned();
            self.record_enhanced_type_derives(&clean_name, &derives);
            if node_has_opaque_macro_attr(self.source, node, false, false) {
                self.macro_inherent_facts
                    .attr_macro_poisoned_types
                    .push((self.inline_mod_stack.clone(), clean_name.clone()));
            }
            let arity = count_non_lifetime_type_params(node);
            if arity > 0 {
                self.type_generic_arity
                    .insert((self.inline_mod_stack.clone(), clean_name.clone()), arity);
                if let Some(defaults) = self.extract_type_param_defaults(node) {
                    self.type_generic_defaults.insert(
                        (self.inline_mod_stack.clone(), clean_name.clone()),
                        defaults,
                    );
                }
            }
            self.record_type_def(
                self.inline_mod_stack.clone(),
                clean_name,
                super::TypeDefKind::Enum,
            );
        }
        if let Some(list) = child_of_kind(node, "enum_variant_list") {
            for variant in children_of_kind(list, "enum_variant") {
                if limits::is_exceeded() {
                    break;
                }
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
                if limits::is_exceeded() {
                    return;
                }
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
                if limits::is_exceeded() {
                    return;
                }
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

    pub(super) fn typed_self_param_node(params: Node<'_>) -> Option<Node<'_>> {
        let first = children(params).into_iter().find(|c| {
            c.is_named()
                && !matches!(
                    c.kind(),
                    "attribute_item" | "line_comment" | "block_comment"
                )
        })?;
        if first.kind() == "parameter"
            && first
                .child_by_field_name("pattern")
                .is_some_and(|p| p.kind() == "self")
        {
            Some(first)
        } else {
            None
        }
    }

    fn smart_ptr_self_kind(
        &self,
        ty_node: Node<'_>,
        is_shared_ref: bool,
    ) -> Option<super::SelfParamKind> {
        if ty_node.kind() != "generic_type" {
            return None;
        }
        let type_head = ty_node.child_by_field_name("type")?;
        let name_node = match type_head.kind() {
            "type_identifier" => type_head,
            "scoped_type_identifier" => type_head
                .child_by_field_name("name")
                .filter(|n| n.kind() == "type_identifier")?,
            _ => return None,
        };
        let ptr_name = super::strip_raw_ident(self.text(name_node));
        let args_node = child_of_kind(ty_node, "type_arguments")?;
        let mut non_lt = children(args_node)
            .into_iter()
            .filter(|c| c.is_named() && !matches!(c.kind(), "lifetime" | "use_bounds"));
        let arg = non_lt.next()?;
        if non_lt.next().is_some()
            || arg.kind() != "type_identifier"
            || super::strip_raw_ident(self.text(arg)) != "Self"
        {
            return None;
        }
        match (ptr_name, is_shared_ref) {
            ("Arc", false) => Some(super::SelfParamKind::Arc),
            ("Arc", true) => Some(super::SelfParamKind::RefArc),
            ("Rc", false) => Some(super::SelfParamKind::Rc),
            ("Rc", true) => Some(super::SelfParamKind::RefRc),
            ("Box", false) => Some(super::SelfParamKind::Box),
            ("Box", true) => Some(super::SelfParamKind::RefBox),
            _ => None,
        }
    }

    fn record_enhanced_type_derives(&mut self, clean_name: &str, derives: &[String]) {
        let mut mask = 0u16;
        let mut has_copy = false;
        for d in derives {
            let bit = match d.as_str() {
                "Default" | "std::default::Default" | "core::default::Default" => {
                    super::DERIVE_DEFAULT
                }
                "Clone" | "std::clone::Clone" | "core::clone::Clone" => super::DERIVE_CLONE,
                "Debug" | "std::fmt::Debug" | "core::fmt::Debug" => super::DERIVE_DEBUG,
                "PartialEq" | "std::cmp::PartialEq" | "core::cmp::PartialEq" => {
                    super::DERIVE_PARTIAL_EQ
                }
                "PartialOrd" | "std::cmp::PartialOrd" | "core::cmp::PartialOrd" => {
                    super::DERIVE_PARTIAL_ORD
                }
                "Ord" | "std::cmp::Ord" | "core::cmp::Ord" => super::DERIVE_ORD,
                "Hash" | "std::hash::Hash" | "core::hash::Hash" => super::DERIVE_HASH,
                "Serialize" | "serde::Serialize" | "serde_derive::Serialize" => {
                    super::DERIVE_SERIALIZE
                }
                "Deserialize" | "serde::Deserialize" | "serde_derive::Deserialize" => {
                    super::DERIVE_DESERIALIZE
                }
                "Copy" | "std::marker::Copy" | "core::marker::Copy" => {
                    has_copy = true;
                    0
                }
                _ => 0,
            };
            mask |= bit;
        }
        if mask & super::DERIVE_DEFAULT != 0 {
            self.derived_defaults
                .insert((self.inline_mod_stack.clone(), clean_name.to_owned()), true);
        }
        if mask != 0 {
            *self
                .derived_std_traits
                .entry((self.inline_mod_stack.clone(), clean_name.to_owned()))
                .or_insert(0) |= mask;
        }
        if has_copy {
            self.copy_types
                .insert((self.inline_mod_stack.clone(), clean_name.to_owned()), true);
        }
    }

    fn extract_fn_non_self_raw_param_types(
        &mut self,
        fn_node: Node<'_>,
    ) -> Option<Vec<super::RawTypeArg>> {
        if !self.enhanced_graph {
            return None;
        }
        let saved_tps = self.push_type_param_scope(fn_node);
        let res = (|| -> Option<Vec<super::RawTypeArg>> {
            let Some(params) = child_of_kind(fn_node, "parameters") else {
                return Some(Vec::new());
            };
            let self_param_id = Self::typed_self_param_node(params).map(|n| n.id());
            let mut out = Vec::new();
            for child in children(params) {
                if child.kind() == "variadic_parameter" {
                    return None;
                }
                if child.kind() != "parameter" || self_param_id == Some(child.id()) {
                    continue;
                }
                let ty_node = child.child_by_field_name("type")?;
                out.push(self.extract_raw_type_arg_node(ty_node)?);
            }
            Some(out)
        })();
        self.type_param_names = saved_tps;
        res
    }

    pub(super) fn extract_self_param_kind(&self, fn_node: Node<'_>) -> super::SelfParamKind {
        let Some(params) = child_of_kind(fn_node, "parameters") else {
            return super::SelfParamKind::None;
        };
        let ty_node = if let Some(sp) = child_of_kind(params, "self_parameter") {
            let has_colon = children(sp)
                .iter()
                .any(|c| !c.is_named() && c.kind() == ":");
            if !has_colon {
                let has_amp = children(sp)
                    .iter()
                    .any(|c| !c.is_named() && c.kind() == "&");
                return if has_amp {
                    if child_of_kind(sp, "mutable_specifier").is_some() {
                        super::SelfParamKind::MutRef
                    } else {
                        super::SelfParamKind::SharedRef
                    }
                } else {
                    super::SelfParamKind::ByValue
                };
            }
            let mut tn = sp.child_by_field_name("type");
            if tn.is_none() {
                let mut seen_colon = false;
                for c in children(sp) {
                    if !c.is_named() && c.kind() == ":" {
                        seen_colon = true;
                    } else if seen_colon && c.is_named() {
                        tn = Some(c);
                        break;
                    }
                }
            }
            tn
        } else if let Some(tp) = Self::typed_self_param_node(params) {
            tp.child_by_field_name("type")
        } else {
            return super::SelfParamKind::None;
        };
        match ty_node {
            Some(t)
                if t.kind() == "type_identifier"
                    && super::strip_raw_ident(self.text(t)) == "Self" =>
            {
                super::SelfParamKind::ByValue
            }
            Some(t) if t.kind() == "reference_type" => {
                let Some(inner) = t.child_by_field_name("type") else {
                    return super::SelfParamKind::Arbitrary;
                };
                if child_of_kind(t, "mutable_specifier").is_some() {
                    if inner.kind() == "type_identifier"
                        && super::strip_raw_ident(self.text(inner)) == "Self"
                    {
                        super::SelfParamKind::MutRef
                    } else {
                        super::SelfParamKind::Arbitrary
                    }
                } else if inner.kind() == "type_identifier"
                    && super::strip_raw_ident(self.text(inner)) == "Self"
                {
                    super::SelfParamKind::SharedRef
                } else {
                    self.smart_ptr_self_kind(inner, true)
                        .unwrap_or(super::SelfParamKind::Arbitrary)
                }
            }
            Some(t) => self
                .smart_ptr_self_kind(t, false)
                .unwrap_or(super::SelfParamKind::Arbitrary),
            None => super::SelfParamKind::Arbitrary,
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
                if limits::is_exceeded() {
                    break;
                }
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
                                    guard_macros: Vec::new(),
                                    call_args: None,
                                    enclosing_impl_trait: None,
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
        let inherited = trait_generics.as_ref();
        let (trait_methods, has_macro_body) =
            if let Some(list) = child_of_kind(node, "declaration_list") {
                self.visit_trait_members(name, &qualified_trait_path, list, inherited)
            } else {
                (Vec::new(), false)
            };
        if self.enhanced_graph {
            self.trait_records.push(super::TraitRecord {
                inline_mod: self.inline_mod_stack.clone(),
                trait_name: super::strip_raw_ident(name).to_owned(),
                methods: trait_methods,
                is_private: self.visibility(node) == "private",
                has_macro_body,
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
        inherited_generics: Option<&EnhancedGenerics>,
    ) -> (Vec<super::TraitMethodInfo>, bool) {
        let mut trait_methods = Vec::new();
        let mut has_macro_body = false;
        for child in children(list) {
            if limits::is_exceeded() {
                break;
            }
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
                                has_default_body: false,
                                raw_param_types: None,
                            });
                        }
                    }
                    self.trait_method_signature(trait_name, trait_path, child, inherited_generics);
                }
                "function_item" => {
                    if let Some(mn) = child_of_kind(child, "identifier") {
                        let m = super::strip_raw_ident(self.text(mn));
                        if !m.is_empty() {
                            let raw_param_types = self.extract_fn_non_self_raw_param_types(child);
                            trait_methods.push(super::TraitMethodInfo {
                                name: m.to_owned(),
                                self_kind: self.extract_self_param_kind(child),
                                has_default_body: true,
                                raw_param_types,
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
                            inherited_generics,
                            ..MethodContext::default()
                        },
                    );
                }
                "type_item" => self.type_item(child, Some(trait_name), inherited_generics),
                "const_item" => self.const_item(child, Some(trait_name), inherited_generics),
                "attribute_item" => self.attribute(child),
                "macro_invocation" => has_macro_body = true,
                _ => {}
            }
        }
        (trait_methods, has_macro_body)
    }

    /// `_handle_trait_method_signature`: an abstract method, always public,
    /// with no docstring. It consumes no pending attributes.
    fn trait_method_signature(
        &mut self,
        trait_name: &str,
        trait_path: &str,
        node: Node<'_>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) {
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
        if self.enhanced_graph && !limits::is_exceeded() {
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
        let impl_generics = self
            .enhanced_graph
            .then(|| self.enhanced_own_generics(node));
        let shape = self.classify_impl_target_shape(ty_node, trait_name.is_some());
        let inherent_form = if trait_name.is_none() {
            self.classify_inherent_impl_form(node, ty_node)
        } else {
            super::InherentImplForm::ConstrainedOrComplex
        };
        let trait_target_form = if trait_name.is_some() {
            self.classify_trait_impl_target_form(node, ty_node, shape.target_kind)
        } else {
            super::TraitImplTargetForm::AnyArgs
        };
        let is_unconstrained_blanket = self.enhanced_graph
            && trait_name.is_some()
            && Self::is_unconstrained_blanket_impl(node, shape.target_kind);
        let impl_allowlisted = shape.target_kind == super::ImplTargetKind::Allowlisted;
        let trait_segs = self.extract_impl_trait_segs(node);
        let impl_trait_path = trait_segs
            .as_ref()
            .map(|s| super::segs_join_colon(s))
            .or_else(|| trait_name.clone());
        let saved = self.impl_target.replace(target.clone());
        let saved_allowlisted = self.impl_target_is_allowlisted;
        self.impl_target_is_allowlisted = impl_allowlisted;
        let saved_segs = self.push_impl_target_segs(node, &target);
        let saved_trait_segs = std::mem::replace(&mut self.impl_trait_segs, trait_segs.clone());
        let impl_cfg_attrs = self.take_pending_cfg_attributes();
        let cfg_pushed = self.push_cfgs(&impl_cfg_attrs);
        if let Some(trait_name) = trait_name.as_deref() {
            self.emit_impl_trait_edge(node, &target, trait_name, impl_generics.as_ref());
        }
        let has_opaque_impl_attr = self.enhanced_graph
            && node_has_opaque_macro_attr(self.source, node, true, trait_name.is_some());
        let (impl_methods, has_macro_body) = self.collect_impl_body_items(
            node,
            &target,
            trait_name.as_deref(),
            impl_trait_path.as_deref(),
            impl_generics.as_ref(),
        );
        self.push_enhanced_impl_record(
            &target,
            &shape,
            trait_segs,
            impl_methods,
            ImplRecordFlags {
                is_trait_impl: trait_name.is_some(),
                has_macro_body: has_macro_body || has_opaque_impl_attr,
                is_unconstrained_blanket,
                inherent_form,
                trait_target_form,
            },
        );
        self.pop_cfgs(cfg_pushed);
        self.type_param_names = saved_tps;
        self.impl_target = saved;
        self.impl_target_segs = saved_segs;
        self.impl_trait_segs = saved_trait_segs;
        self.impl_target_is_allowlisted = saved_allowlisted;
    }

    fn push_enhanced_impl_record(
        &mut self,
        target: &str,
        shape: &ImplTargetShape,
        trait_segs: Option<Vec<super::AstPathSeg>>,
        methods: Vec<super::ImplMethodInfo>,
        flags: ImplRecordFlags,
    ) {
        if self.enhanced_graph
            && (!methods.is_empty() || flags.is_trait_impl || flags.has_macro_body)
            && let Some(target_segs) = shape
                .ref_inner_segs
                .as_ref()
                .or(self.impl_target_segs.as_ref())
                .filter(|s| !s.is_empty())
        {
            let rec_target_name = shape
                .ref_inner_segs
                .as_ref()
                .and_then(|s| s.last().map(super::AstPathSeg::as_str))
                .unwrap_or_else(|| super::strip_raw_ident(target))
                .to_owned();
            self.impl_records.push(super::ImplRecord {
                scope: self.current_lexical_scope(),
                target_name: rec_target_name,
                symbol_owner: target.to_owned(),
                target_segs: target_segs.clone(),
                trait_segs,
                methods,
                is_trait_impl: flags.is_trait_impl,
                has_macro_body: flags.has_macro_body,
                is_unconstrained_blanket: flags.is_unconstrained_blanket,
                target_kind: shape.target_kind,
                target_ref_kind: shape.target_ref_kind,
                target_wrapper: shape.target_wrapper,
                inherent_form: flags.inherent_form,
                trait_target_form: flags.trait_target_form,
            });
        }
    }

    fn outer_smart_ptr_layer(&self, node: Node<'_>) -> Option<super::SurfaceLayer> {
        if node.kind() != "generic_type" {
            return None;
        }
        let head = node.child_by_field_name("type")?;
        let name_n = match head.kind() {
            "type_identifier" => head,
            "scoped_type_identifier" => head.child_by_field_name("name")?,
            _ => return None,
        };
        match super::strip_raw_ident(self.text(name_n)) {
            "Box" => Some(super::SurfaceLayer::Box),
            "Rc" => Some(super::SurfaceLayer::Rc),
            "Arc" => Some(super::SurfaceLayer::Arc),
            _ => None,
        }
    }

    fn is_unconstrained_blanket_impl(
        impl_node: Node<'_>,
        target_kind: super::ImplTargetKind,
    ) -> bool {
        if target_kind != super::ImplTargetKind::BlanketTypeParam
            || child_of_kind(impl_node, "where_clause").is_some()
        {
            return false;
        }
        let Some(tp_list) = child_of_kind(impl_node, "type_parameters") else {
            return false;
        };
        children(tp_list)
            .into_iter()
            .filter(Node::is_named)
            .all(|child| match child.kind() {
                "lifetime_parameter" | "lifetime" => {
                    child_of_kind(child, "trait_bounds").is_none()
                        && !children(child)
                            .iter()
                            .any(|c| !c.is_named() && c.kind() == ":")
                }
                "type_identifier" => true,
                "type_parameter" | "constrained_type_parameter" => {
                    child_of_kind(child, "trait_bounds").is_none_or(|tb| {
                        children(tb)
                            .into_iter()
                            .filter(|c| c.is_named() && !Self::is_comment_node(*c))
                            .all(|b| b.kind() == "removed_trait_bound")
                    })
                }
                _ => false,
            })
    }

    fn collect_impl_type_param_names(&self, impl_node: Node<'_>) -> Vec<String> {
        let mut out = Vec::new();
        let Some(tp_list) = child_of_kind(impl_node, "type_parameters") else {
            return out;
        };
        for child in children(tp_list) {
            if !child.is_named() {
                continue;
            }
            let tp_n = match child.kind() {
                "const_parameter" => child
                    .child_by_field_name("name")
                    .or_else(|| child_of_kind(child, "identifier")),
                "type_identifier" => Some(child),
                "type_parameter" | "constrained_type_parameter" => child
                    .child_by_field_name("left")
                    .and_then(|n| {
                        if n.kind() == "type_identifier" {
                            Some(n)
                        } else {
                            child_of_kind(n, "type_identifier")
                        }
                    })
                    .or_else(|| child_of_kind(child, "type_identifier")),
                _ => None,
            };
            if let Some(n) = tp_n {
                let name = super::strip_raw_ident(self.text(n));
                if !name.is_empty() && !out.iter().any(|p| p == name) {
                    out.push(name.to_owned());
                }
            }
        }
        out
    }

    fn classify_trait_impl_target_form(
        &self,
        impl_node: Node<'_>,
        ty_node: Option<Node<'_>>,
        target_kind: super::ImplTargetKind,
    ) -> super::TraitImplTargetForm {
        if !self.enhanced_graph
            || !matches!(
                target_kind,
                super::ImplTargetKind::Allowlisted
                    | super::ImplTargetKind::RefInnerAllowlisted
                    | super::ImplTargetKind::WrappedInnerAllowlisted
            )
        {
            return super::TraitImplTargetForm::AnyArgs;
        }
        let Some(mut ty) = ty_node else {
            return super::TraitImplTargetForm::Complex;
        };
        for _ in 0..4 {
            if ty.kind() == "parenthesized_type"
                && let Some(inner) = children(ty).into_iter().find(Node::is_named)
            {
                ty = inner;
            } else if ty.kind() == "reference_type"
                && let Some(inner) = ty.child_by_field_name("type")
            {
                ty = inner;
            } else {
                break;
            }
        }
        if target_kind == super::ImplTargetKind::WrappedInnerAllowlisted {
            let Some((core_node, _, false)) =
                self.unwrap_allowlisted_type_node(ty, false, false, false)
            else {
                return super::TraitImplTargetForm::Complex;
            };
            ty = core_node;
        }
        let impl_type_params = self.collect_impl_type_param_names(impl_node);
        if ty.kind() == "generic_type" {
            let Some(args_node) = ty.child_by_field_name("type_arguments") else {
                return super::TraitImplTargetForm::AnyArgs;
            };
            let type_args = super::body::non_lifetime_type_arg_nodes(args_node);
            if type_args.is_empty() {
                return super::TraitImplTargetForm::AnyArgs;
            }
            let mut seen = Vec::new();
            let all_distinct_impl_params = type_args.iter().all(|arg| {
                matches!(arg.kind(), "type_identifier" | "identifier") && {
                    let id = super::strip_raw_ident(self.text(*arg));
                    let ok =
                        impl_type_params.iter().any(|p| p == id) && !super::slice_has(&seen, &id);
                    if ok {
                        seen.push(id);
                    }
                    ok
                }
            });
            if all_distinct_impl_params {
                super::TraitImplTargetForm::AnyArgs
            } else if let Some(concrete) = self.extract_raw_type_args_from_nodes(&type_args) {
                super::TraitImplTargetForm::Concrete(concrete)
            } else {
                super::TraitImplTargetForm::Complex
            }
        } else if self.is_valid_nominal_core_type_node(ty, false, false) {
            super::TraitImplTargetForm::AnyArgs
        } else {
            super::TraitImplTargetForm::Complex
        }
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
                    "const_parameter" => {
                        let Some(tp_n) = child
                            .child_by_field_name("name")
                            .or_else(|| child_of_kind(child, "identifier"))
                        else {
                            return super::InherentImplForm::ConstrainedOrComplex;
                        };
                        let name = super::strip_raw_ident(self.text(tp_n));
                        if name.is_empty() || impl_type_params.iter().any(|p| p == name) {
                            return super::InherentImplForm::ConstrainedOrComplex;
                        }
                        impl_type_params.push(name.to_owned());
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
                    if arg.kind() != "type_identifier" && arg.kind() != "identifier" {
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
    ) -> ImplTargetShape {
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
        let mut target_wrapper: Option<super::SurfaceLayer> = None;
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
                            target_wrapper = (wrappers.len() == 1
                                && inner.kind() == "generic_type")
                                .then(|| self.outer_smart_ptr_layer(inner))
                                .flatten();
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
                        target_wrapper = (wrappers.len() == 1 && tn.kind() == "generic_type")
                            .then(|| self.outer_smart_ptr_layer(tn))
                            .flatten();
                    }
                } else if self.is_concrete_builtin_trait_target(tn) {
                    target_kind = super::ImplTargetKind::ConcreteBuiltin;
                }
            }
        }
        ImplTargetShape {
            target_kind,
            target_ref_kind,
            ref_inner_segs,
            target_wrapper,
        }
    }

    fn extract_impl_trait_segs(&self, node: Node<'_>) -> Option<Vec<super::AstPathSeg>> {
        if !self.enhanced_graph {
            return None;
        }
        node.child_by_field_name("trait").and_then(|tr_node| {
            let mut segs = Vec::new();
            let mut saw_turbofish = false;
            self.collect_ast_path_segs(tr_node, &mut segs, &mut saw_turbofish);
            (!segs.is_empty()).then_some(segs)
        })
    }

    fn collect_impl_body_items(
        &mut self,
        node: Node<'_>,
        target: &str,
        impl_trait: Option<&str>,
        impl_trait_path: Option<&str>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) -> (Vec<super::ImplMethodInfo>, bool) {
        let mut impl_methods = Vec::new();
        let mut has_macro_body = false;
        let Some(list) = child_of_kind(node, "declaration_list") else {
            return (impl_methods, has_macro_body);
        };
        for child in children(list) {
            if limits::is_exceeded() {
                break;
            }
            match child.kind() {
                "function_item" => {
                    if self.enhanced_graph
                        && let Some(mn) = child_of_kind(child, "identifier")
                    {
                        let m = super::strip_raw_ident(self.text(mn));
                        if !m.is_empty() {
                            let raw_param_types = if impl_trait.is_some() {
                                self.extract_fn_non_self_raw_param_types(child)
                            } else {
                                None
                            };
                            impl_methods.push(super::ImplMethodInfo {
                                name: m.to_owned(),
                                self_kind: self.extract_self_param_kind(child),
                                vis: self.extract_item_vis(child),
                                range: self.node_range(child),
                                raw_param_types,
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
                            inherited_generics,
                        },
                    );
                }
                "type_item" => self.type_item(child, Some(target), inherited_generics),
                "const_item" => self.const_item(child, Some(target), inherited_generics),
                "attribute_item" => self.attribute(child),
                "macro_invocation" => has_macro_body = true,
                _ => {}
            }
        }
        (impl_methods, has_macro_body)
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

    fn emit_impl_trait_edge(
        &mut self,
        node: Node<'_>,
        target: &str,
        trait_name: &str,
        impl_generics: Option<&EnhancedGenerics>,
    ) {
        let mut annotations = object([
            ("trait_name", Value::String(trait_name.to_owned())),
            ("target", Value::String(target.to_owned())),
            ("impl_kind", Value::String("trait".to_owned())),
        ]);
        if let Some(generics) = impl_generics {
            insert_enhanced_generics(&mut annotations, generics);
        }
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
                    guard_macros: Vec::new(),
                    call_args: None,
                    enclosing_impl_trait: None,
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
        node: Node<'_>,
        context: MethodContext<'_>,
        is_static_method: bool,
        is_test_fn: bool,
    ) -> Map<String, Value> {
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
        let is_method = context.parent.is_some();
        let is_static_method = is_method && !self.has_self_parameter(node);
        let return_type = self.return_type(node);
        let full_name = context
            .parent
            .map_or_else(|| func_name.to_owned(), |p| format!("{p}.{func_name}"));
        let metadata =
            self.build_fn_symbol_metadata(&modifiers, node, context, is_static_method, is_test_fn);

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
        if self.enhanced_graph && !limits::is_exceeded() {
            self.collect_fn_sig_type_idents(&full_name, node, sym_range);
        }
        if !limits::is_exceeded() {
            self.walk_function_body(node, &full_name);
        }
        self.type_param_names = saved_tps;
        self.pop_cfgs(cfg_pushed);
    }

    fn walk_function_body(&mut self, node: Node<'_>, full_name: &str) {
        let Some(block) = child_of_kind(node, "block") else {
            return;
        };
        let saved_state = self.enhanced_graph.then(|| {
            let saved = SavedFnBodyState {
                locals: std::mem::take(&mut self.local_vars),
                inits: std::mem::take(&mut self.local_inits),
                var_refs: std::mem::take(&mut self.local_var_refs),
                var_raw_types: std::mem::take(&mut self.local_var_raw_types),
                surface_forms: std::mem::take(&mut self.local_surface_forms),
                init_facts: std::mem::take(&mut self.local_init_facts),
                bindings: std::mem::take(&mut self.local_bindings),
                unqual_macros: std::mem::take(&mut self.local_var_unqual_macros),
            };
            self.seed_param_types(node);
            saved
        });
        self.walk_body(block, full_name);
        if let Some(saved) = saved_state {
            self.local_vars = saved.locals;
            self.local_inits = saved.inits;
            self.local_var_refs = saved.var_refs;
            self.local_var_raw_types = saved.var_raw_types;
            self.local_surface_forms = saved.surface_forms;
            self.local_init_facts = saved.init_facts;
            self.local_bindings = saved.bindings;
            self.local_var_unqual_macros = saved.unqual_macros;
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
        if self.enhanced_graph
            && let Some(generics) = inherited_generics
        {
            Self::insert_inherited_enhanced_generics(&mut symbol.metadata, generics);
        }
        self.symbols.push(symbol);
        if self.enhanced_graph && parent.is_none() && self.block_scope_stack.is_empty() {
            self.record_value_def(
                self.inline_mod_stack.clone(),
                super::strip_raw_ident(name).to_owned(),
                super::ValueDefKind::ConstOrStatic,
            );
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
        if self.enhanced_graph && self.block_scope_stack.is_empty() {
            self.record_value_def(
                self.inline_mod_stack.clone(),
                super::strip_raw_ident(name).to_owned(),
                super::ValueDefKind::ConstOrStatic,
            );
        }
        self.pop_cfgs(cfg_pushed);
    }

    /// `_handle_type_item`: a `type_alias` symbol, and `alias_of` edges from
    /// the BARE name to the aliased type's core name and, for a generic
    /// target, to each plain type argument that is not one of the alias's
    /// own parameters.
    #[allow(clippy::too_many_lines)]
    fn type_item(
        &mut self,
        node: Node<'_>,
        parent: Option<&str>,
        inherited_generics: Option<&EnhancedGenerics>,
    ) {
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
        if self.enhanced_graph {
            self.merge_and_insert_enhanced_generics(&mut symbol.metadata, inherited_generics, node);
        }
        self.symbols.push(symbol);

        if self.enhanced_graph && parent.is_none() {
            let alias_name = super::strip_raw_ident(name).to_owned();
            self.record_type_def(
                self.inline_mod_stack.clone(),
                alias_name.clone(),
                super::TypeDefKind::TypeAlias,
            );
            let mut alias_type_params = Vec::new();
            if let Some(tp_list) = child_of_kind(node, "type_parameters") {
                for tp in children(tp_list) {
                    if !tp.is_named() {
                        continue;
                    }
                    let tp_name_node = match tp.kind() {
                        "type_identifier" => Some(tp),
                        "const_parameter" => tp
                            .child_by_field_name("name")
                            .or_else(|| child_of_kind(tp, "identifier")),
                        "type_parameter"
                        | "constrained_type_parameter"
                        | "optional_type_parameter" => tp
                            .child_by_field_name("name")
                            .or_else(|| child_of_kind(tp, "type_identifier")),
                        _ => None,
                    };
                    if let Some(n) = tp_name_node {
                        let pn = super::strip_raw_ident(self.text(n));
                        if !pn.is_empty() {
                            alias_type_params.push(pn.to_owned());
                        }
                    }
                }
            }
            let target_ty_node = children(node)
                .into_iter()
                .rev()
                .find(|c| ALIAS_TARGET_KINDS.contains(&c.kind()) && *c != name_node);
            if let Some(ty_n) = target_ty_node
                && !alias_name.is_empty()
            {
                let raw_arg = self.extract_raw_type_arg_node(ty_n);
                let saved_alias_tps = self.push_type_param_scope(node);
                let target = self.scoped_type_ref_from_node(ty_n, None);
                self.type_param_names = saved_alias_tps;
                if target.is_some() || raw_arg.is_some() {
                    self.type_alias_targets.push(super::AstTypeAliasDef {
                        inline_mod: self.inline_mod_stack.clone(),
                        name: alias_name,
                        scope: self.current_lexical_scope(),
                        type_params: alias_type_params,
                        target,
                        raw_arg,
                    });
                }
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
            if limits::is_exceeded() {
                break;
            }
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
                    guard_macros: Vec::new(),
                    call_args: None,
                    enclosing_impl_trait: None,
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

fn attr_path_parts<'a>(src: &'a str, attr_node: Node<'_>) -> Vec<&'a str> {
    for child in children(attr_node) {
        match child.kind() {
            "identifier" | "crate" | "self" | "super" | "unsafe" => {
                return vec![super::strip_raw_ident(slice_src(src, child))];
            }
            "scoped_identifier" => {
                let mut parts = Vec::new();
                collect_scoped_ident_parts(src, child, &mut parts);
                return parts.into_iter().map(super::strip_raw_ident).collect();
            }
            _ => {}
        }
    }
    Vec::new()
}

fn group_path_parts<'a>(src: &'a str, grp: &[Node<'_>]) -> Vec<&'a str> {
    let mut parts = Vec::new();
    for tok in grp {
        match tok.kind() {
            "line_comment" | "block_comment" | "::" => {}
            "identifier" | "type_identifier" | "crate" | "self" | "super" | "unsafe" => {
                parts.push(super::strip_raw_ident(slice_src(src, *tok)));
            }
            "scoped_identifier" | "scoped_type_identifier" => {
                let mut scoped = Vec::new();
                collect_scoped_ident_parts(src, *tok, &mut scoped);
                for seg in scoped {
                    parts.push(super::strip_raw_ident(seg));
                }
            }
            _ => break,
        }
    }
    parts
}

fn is_allowed_trait_only_derive_parts(parts: &[&str]) -> bool {
    match parts {
        [] => false,
        [name] => matches!(
            *name,
            "Clone"
                | "Copy"
                | "Debug"
                | "Default"
                | "PartialEq"
                | "Eq"
                | "PartialOrd"
                | "Ord"
                | "Hash"
                | "Serialize"
                | "Deserialize"
                | "JsonSchema"
        ),
        _ => {
            (matches!(parts.first().copied(), Some("std" | "core"))
                && matches!(
                    parts.last().copied(),
                    Some(
                        "Clone"
                            | "Copy"
                            | "Debug"
                            | "Default"
                            | "PartialEq"
                            | "Eq"
                            | "PartialOrd"
                            | "Ord"
                            | "Hash"
                    )
                ))
                || (parts.len() >= 2
                    && matches!(parts[parts.len() - 2], "serde" | "serde_derive")
                    && matches!(parts[parts.len() - 1], "Serialize" | "Deserialize"))
                || *parts == ["schemars", "JsonSchema"]
                || *parts == ["thiserror", "Error"]
        }
    }
}

fn is_allowed_non_derive_attr_parts(parts: &[&str], is_impl: bool, is_trait_impl: bool) -> bool {
    match parts {
        [] => false,
        [name] => {
            matches!(
                *name,
                "cfg"
                    | "allow"
                    | "warn"
                    | "deny"
                    | "forbid"
                    | "expect"
                    | "doc"
                    | "repr"
                    | "non_exhaustive"
                    | "must_use"
                    | "deprecated"
                    | "inline"
                    | "cold"
                    | "hot"
                    | "track_caller"
                    | "target_feature"
                    | "no_mangle"
                    | "export_name"
                    | "link_name"
                    | "link_section"
                    | "used"
                    | "automatically_derived"
                    | "unsafe"
                    | "test"
                    | "ignore"
                    | "should_panic"
                    | "bench"
                    | "path"
                    | "macro_use"
                    | "macro_export"
            ) || (!is_impl && matches!(*name, "serde" | "schemars"))
                || (is_impl && is_trait_impl && *name == "async_trait")
        }
        _ => {
            parts.first().copied() == Some("diagnostic")
                || (is_impl
                    && is_trait_impl
                    && (*parts == ["async_trait", "async_trait"]
                        || *parts == ["tonic", "async_trait"]))
        }
    }
}

fn derive_tt_has_opaque_derive(src: &str, tt: Node<'_>) -> bool {
    for grp in split_token_tree_groups(tt) {
        let parts = group_path_parts(src, &grp);
        if !is_allowed_trait_only_derive_parts(&parts) {
            return true;
        }
    }
    false
}

fn cfg_attr_tt_has_opaque_attr(
    src: &str,
    tt: Node<'_>,
    is_impl: bool,
    is_trait_impl: bool,
    depth: u8,
) -> bool {
    let groups = split_token_tree_groups(tt);
    for grp in groups.iter().skip(1) {
        let parts = group_path_parts(src, grp);
        if parts.is_empty() {
            return true;
        }
        let nested_tt = grp.iter().find(|n| n.kind() == "token_tree").copied();
        if parts.last().copied() == Some("derive") {
            if is_impl || nested_tt.is_none_or(|n| derive_tt_has_opaque_derive(src, n)) {
                return true;
            }
        } else if parts == ["cfg_attr"] {
            if depth >= 2
                || nested_tt.is_none_or(|n| {
                    cfg_attr_tt_has_opaque_attr(src, n, is_impl, is_trait_impl, depth + 1)
                })
            {
                return true;
            }
        } else if !is_allowed_non_derive_attr_parts(&parts, is_impl, is_trait_impl) {
            return true;
        }
    }
    false
}

fn attr_item_is_opaque(src: &str, attr_item: Node<'_>, is_impl: bool, is_trait_impl: bool) -> bool {
    let Some(attr) = child_of_kind(attr_item, "attribute") else {
        return true;
    };
    let parts = attr_path_parts(src, attr);
    if parts.is_empty() {
        return true;
    }
    if parts.last().copied() == Some("derive") {
        if is_impl {
            return true;
        }
        return attr
            .child_by_field_name("arguments")
            .is_none_or(|tt| derive_tt_has_opaque_derive(src, tt));
    }
    if parts == ["cfg_attr"] {
        return attr
            .child_by_field_name("arguments")
            .is_none_or(|tt| cfg_attr_tt_has_opaque_attr(src, tt, is_impl, is_trait_impl, 0));
    }
    !is_allowed_non_derive_attr_parts(&parts, is_impl, is_trait_impl)
}

fn node_has_opaque_macro_attr(
    src: &str,
    node: Node<'_>,
    is_impl: bool,
    is_trait_impl: bool,
) -> bool {
    let mut cur = node.prev_sibling();
    while let Some(sib) = cur {
        match sib.kind() {
            "line_comment" | "block_comment" => cur = sib.prev_sibling(),
            "attribute_item" => {
                if attr_item_is_opaque(src, sib, is_impl, is_trait_impl) {
                    return true;
                }
                cur = sib.prev_sibling();
            }
            _ => break,
        }
    }
    false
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

const ANNOTATION_ARRAY_ELEM_BYTES: usize = 96;

fn annotation_value_bytes(v: &Value) -> usize {
    match v {
        Value::String(s) => s.len(),
        Value::Array(items) => items
            .iter()
            .map(|item| ANNOTATION_ARRAY_ELEM_BYTES.saturating_add(annotation_value_bytes(item)))
            .fold(0usize, usize::saturating_add),
        Value::Object(map) => map
            .iter()
            .map(|(k, val)| k.len().saturating_add(annotation_value_bytes(val)))
            .fold(0usize, usize::saturating_add),
        Value::Null | Value::Bool(_) | Value::Number(_) => 0,
    }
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

impl Visitor<'_> {
    fn extract_type_param_defaults(
        &self,
        node: Node<'_>,
    ) -> Option<Vec<Option<super::RawTypeArg>>> {
        let list = child_of_kind(node, "type_parameters")?;
        let mut defaults = Vec::new();
        for child in children(list) {
            if !matches!(
                child.kind(),
                "type_parameter"
                    | "constrained_type_parameter"
                    | "optional_type_parameter"
                    | "const_parameter"
                    | "type_identifier"
            ) {
                continue;
            }
            let def_arg = match child.kind() {
                "optional_type_parameter" | "type_parameter" => child
                    .child_by_field_name("default_type")
                    .and_then(|dt| self.extract_raw_type_arg_node(dt)),
                _ => None,
            };
            defaults.push(def_arg);
        }
        defaults.iter().any(Option::is_some).then_some(defaults)
    }
}

fn collect_pattern_bound_idents(root: Node<'_>, source: &str, out: &mut HashSet<String>) {
    let mut stack = vec![root];
    while let Some(node) = stack.pop() {
        let kind = node.kind();
        match kind {
            "identifier" | "shorthand_field_identifier" => {
                let clean = super::strip_raw_ident(
                    crate::visit_support::ident(source, node)
                        .unwrap_or_else(|| crate::visit_support::raw_node_text(source, node)),
                );
                if !clean.is_empty() && !matches!(clean, "Self" | "self" | "super" | "crate" | "_")
                {
                    out.insert(clean.to_owned());
                }
            }
            "tuple_struct_pattern" | "struct_pattern" => {
                let type_child = node.child_by_field_name("type");
                let mut cursor = node.walk();
                for ch in node.named_children(&mut cursor) {
                    if type_child != Some(ch) {
                        stack.push(ch);
                    }
                }
            }
            "field_pattern" => {
                if let Some(pat) = node.child_by_field_name("pattern") {
                    stack.push(pat);
                } else if let Some(sh) = child_of_kind(node, "shorthand_field_identifier") {
                    stack.push(sh);
                }
            }
            "match_pattern" => {
                let skip_cond = node.child_by_field_name("condition");
                let mut cursor = node.walk();
                for ch in node.named_children(&mut cursor) {
                    if skip_cond != Some(ch) {
                        stack.push(ch);
                    }
                }
            }
            "scoped_identifier"
            | "scoped_type_identifier"
            | "type_identifier"
            | "const_block"
            | "range_pattern" => {}
            _ => {
                let mut cursor = node.walk();
                for ch in node.named_children(&mut cursor) {
                    stack.push(ch);
                }
            }
        }
    }
}

fn record_leading_path_non_trait_ident(
    mut cur: Node<'_>,
    source: &str,
    type_non_trait_uses: &mut HashMap<String, bool>,
    strict_type_non_trait_uses: &mut HashMap<String, bool>,
) {
    while let Some(p) = cur.child_by_field_name("path") {
        cur = p;
    }
    let ident_node = match cur.kind() {
        "identifier" | "type_identifier" => Some(cur),
        "generic_type" | "generic_type_with_turbofish" => cur
            .child_by_field_name("type")
            .filter(|t| matches!(t.kind(), "identifier" | "type_identifier")),
        _ => None,
    };
    if let Some(n) = ident_node {
        let clean = super::strip_raw_ident(
            crate::visit_support::ident(source, n)
                .unwrap_or_else(|| crate::visit_support::raw_node_text(source, n)),
        );
        if !clean.is_empty() && !matches!(clean, "Self" | "self" | "super" | "crate" | "_") {
            type_non_trait_uses.insert(clean.to_owned(), true);
            strict_type_non_trait_uses.insert(clean.to_owned(), true);
        }
    }
}

type MacroLocalScanResult = (
    HashMap<String, bool>,
    HashMap<String, bool>,
    HashMap<String, bool>,
    HashMap<String, bool>,
);

#[allow(clippy::too_many_lines)]
fn collect_macro_local_traits_and_non_trait_uses(
    root: Node<'_>,
    source: &str,
) -> MacroLocalScanResult {
    #[derive(Clone, Copy)]
    struct Frame<'a> {
        node: Node<'a>,
        in_trait_zone: bool,
        track_trait_zone: bool,
        in_macro: bool,
    }

    let mut fn_names = HashMap::new();
    let mut type_non_trait_uses = HashMap::new();
    let mut strict_type_non_trait_uses = HashMap::new();
    let mut expr_non_trait_uses = HashMap::new();
    let mut trait_zone_uses: HashMap<String, bool> = HashMap::new();
    let mut local_value_bindings = HashSet::new();

    let record_non_trait = |n: Node<'_>, map: &mut HashMap<String, bool>| {
        let clean = super::strip_raw_ident(
            crate::visit_support::ident(source, n)
                .unwrap_or_else(|| crate::visit_support::raw_node_text(source, n)),
        );
        if !clean.is_empty() && !matches!(clean, "Self" | "self" | "super" | "crate" | "_") {
            map.insert(clean.to_owned(), true);
        }
    };

    let mut stack = vec![Frame {
        node: root,
        in_trait_zone: false,
        track_trait_zone: false,
        in_macro: false,
    }];
    while let Some(frame) = stack.pop() {
        let node = frame.node;
        let kind = node.kind();

        if !frame.in_macro
            && frame.track_trait_zone
            && matches!(kind, "identifier" | "type_identifier")
        {
            let clean = super::strip_raw_ident(
                crate::visit_support::ident(source, node)
                    .unwrap_or_else(|| crate::visit_support::raw_node_text(source, node)),
            );
            if !clean.is_empty() && !matches!(clean, "Self" | "self" | "super" | "crate" | "_") {
                trait_zone_uses.insert(clean.to_owned(), true);
            }
        }

        if frame.in_macro {
            if matches!(kind, "token_tree" | "macro_rule" | "token_repetition") {
                let mut cursor = node.walk();
                let mut prev_fn = false;
                for ch in node.children(&mut cursor) {
                    let ck = ch.kind();
                    if matches!(ck, "line_comment" | "block_comment") {
                        continue;
                    }
                    if prev_fn && ck == "identifier" {
                        let clean = super::strip_raw_ident(
                            crate::visit_support::ident(source, ch)
                                .unwrap_or_else(|| crate::visit_support::raw_node_text(source, ch)),
                        );
                        if !clean.is_empty() {
                            fn_names.insert(clean.to_owned(), true);
                        }
                        prev_fn = false;
                    } else {
                        prev_fn = ck == "fn";
                    }
                }
            }
        } else if kind == "trait_item" {
            if let Some(decl_list) = child_of_kind(node, "declaration_list") {
                let mut cursor = decl_list.walk();
                for ch in decl_list.named_children(&mut cursor) {
                    if matches!(ch.kind(), "function_item" | "function_signature_item")
                        && let Some(nn) = child_of_kind(ch, "identifier")
                            .or_else(|| ch.child_by_field_name("name"))
                    {
                        let clean = super::strip_raw_ident(
                            crate::visit_support::ident(source, nn)
                                .unwrap_or_else(|| crate::visit_support::raw_node_text(source, nn)),
                        );
                        if !clean.is_empty() {
                            fn_names.insert(clean.to_owned(), true);
                        }
                    }
                }
            }
        } else if kind == "attribute_item" {
            if let Some(attr) = child_of_kind(node, "attribute")
                && let Some(head) = attr.named_child(0)
            {
                let head_txt = crate::visit_support::raw_node_text(source, head);
                if !matches!(
                    head_txt,
                    "derive"
                        | "cfg"
                        | "cfg_attr"
                        | "allow"
                        | "warn"
                        | "deny"
                        | "forbid"
                        | "expect"
                        | "deprecated"
                        | "doc"
                        | "inline"
                        | "must_use"
                        | "allow_internal"
                        | "test"
                        | "bench"
                ) {
                    match head.kind() {
                        "identifier" => record_non_trait(head, &mut type_non_trait_uses),
                        "scoped_identifier" => {
                            if let Some(leaf) = head.child_by_field_name("name") {
                                record_non_trait(leaf, &mut type_non_trait_uses);
                            }
                        }
                        _ => {}
                    }
                }
            }
        } else {
            if kind == "scoped_type_identifier"
                && !matches!(
                    node.parent().map(|p| p.kind()),
                    Some("scoped_type_identifier")
                )
                && let Some(path_node) = node.child_by_field_name("path")
            {
                record_leading_path_non_trait_ident(
                    path_node,
                    source,
                    &mut type_non_trait_uses,
                    &mut strict_type_non_trait_uses,
                );
            }
            if !frame.in_trait_zone {
                match kind {
                    "let_declaration" | "parameter" | "for_expression" | "let_condition" => {
                        if let Some(pat) = node.child_by_field_name("pattern") {
                            collect_pattern_bound_idents(pat, source, &mut local_value_bindings);
                        }
                    }
                    "closure_parameters" | "match_pattern" => {
                        collect_pattern_bound_idents(node, source, &mut local_value_bindings);
                    }
                    _ => {}
                }
                match kind {
                    "identifier" => {
                        if let Some(parent) = node.parent()
                            && matches!(
                                parent.kind(),
                                "arguments"
                                    | "binary_expression"
                                    | "unary_expression"
                                    | "reference_expression"
                                    | "parenthesized_expression"
                                    | "await_expression"
                                    | "try_expression"
                                    | "range_expression"
                                    | "expression_statement"
                                    | "tuple_expression"
                                    | "array_expression"
                                    | "return_expression"
                                    | "shorthand_field_initializer"
                                    | "index_expression"
                                    | "assignment_expression"
                                    | "compound_assignment_expr"
                            )
                        {
                            record_non_trait(node, &mut expr_non_trait_uses);
                        } else if let Some(parent) = node.parent()
                            && matches!(
                                parent.kind(),
                                "let_declaration"
                                    | "const_item"
                                    | "static_item"
                                    | "field_initializer"
                                    | "field_expression"
                                    | "match_expression"
                                    | "if_expression"
                                    | "closure_expression"
                            )
                        {
                            let role_is_val = match parent.kind() {
                                "let_declaration" | "const_item" | "static_item"
                                | "field_initializer" | "field_expression" | "match_expression" => {
                                    parent.child_by_field_name("value") == Some(node)
                                }
                                "if_expression" => {
                                    parent.child_by_field_name("condition") == Some(node)
                                }
                                "closure_expression" => {
                                    parent.child_by_field_name("body") == Some(node)
                                }
                                _ => false,
                            };
                            if role_is_val {
                                record_non_trait(node, &mut expr_non_trait_uses);
                            }
                        }
                    }
                    "struct_expression" => {
                        if let Some(nn) = node.child_by_field_name("name") {
                            record_leading_path_non_trait_ident(
                                nn,
                                source,
                                &mut type_non_trait_uses,
                                &mut strict_type_non_trait_uses,
                            );
                        }
                    }
                    "struct_pattern" | "tuple_struct_pattern" => {
                        if let Some(tn) = node.child_by_field_name("type") {
                            record_leading_path_non_trait_ident(
                                tn,
                                source,
                                &mut type_non_trait_uses,
                                &mut strict_type_non_trait_uses,
                            );
                        }
                    }
                    "call_expression" | "generic_function" => {
                        if let Some(f) = node.child_by_field_name("function")
                            && f.kind() == "identifier"
                        {
                            record_non_trait(f, &mut type_non_trait_uses);
                        }
                    }
                    "macro_invocation" => {
                        if let Some(m) = node.child_by_field_name("macro")
                            && m.kind() == "identifier"
                        {
                            record_non_trait(m, &mut type_non_trait_uses);
                        }
                    }
                    "scoped_identifier" | "scoped_type_identifier" => {
                        if !matches!(
                            node.parent().map(|p| p.kind()),
                            Some("scoped_identifier" | "scoped_type_identifier")
                        ) {
                            let in_pattern_pos = kind == "scoped_identifier"
                                && node.parent().is_some_and(|p| {
                                    matches!(
                                        p.kind(),
                                        "match_pattern"
                                            | "or_pattern"
                                            | "tuple_pattern"
                                            | "slice_pattern"
                                            | "ref_pattern"
                                            | "mut_pattern"
                                            | "captured_pattern"
                                    ) || (matches!(p.kind(), "field_pattern" | "let_condition")
                                        && p.child_by_field_name("pattern") == Some(node))
                                });
                            let mut cur = node;
                            while let Some(p) = cur.child_by_field_name("path") {
                                cur = p;
                            }
                            match cur.kind() {
                                "identifier" | "type_identifier" => {
                                    record_non_trait(cur, &mut type_non_trait_uses);
                                    if in_pattern_pos {
                                        record_non_trait(cur, &mut strict_type_non_trait_uses);
                                    }
                                }
                                "generic_type" | "generic_type_with_turbofish" => {
                                    if let Some(t) = cur.child_by_field_name("type")
                                        && matches!(t.kind(), "identifier" | "type_identifier")
                                    {
                                        record_non_trait(t, &mut type_non_trait_uses);
                                        if in_pattern_pos {
                                            record_non_trait(t, &mut strict_type_non_trait_uses);
                                        }
                                    }
                                }
                                _ => {}
                            }
                        }
                    }
                    "type_identifier" => {
                        if let Some(parent) = node.parent()
                            && matches!(
                                parent.kind(),
                                "parameter"
                                    | "parameters"
                                    | "function_type"
                                    | "let_declaration"
                                    | "field_declaration"
                                    | "ordered_field_declaration_list"
                                    | "type_arguments"
                                    | "type_binding"
                                    | "array_type"
                                    | "reference_type"
                                    | "pointer_type"
                                    | "tuple_type"
                                    | "generic_type"
                                    | "generic_type_with_turbofish"
                                    | "bracketed_type"
                                    | "type_cast_expression"
                                    | "impl_item"
                                    | "qualified_type"
                                    | "const_item"
                                    | "static_item"
                                    | "type_item"
                                    | "function_item"
                                    | "function_signature_item"
                                    | "closure_parameters"
                                    | "associated_type"
                                    | "struct_pattern"
                                    | "tuple_struct_pattern"
                            )
                        {
                            record_non_trait(node, &mut type_non_trait_uses);
                            record_non_trait(node, &mut strict_type_non_trait_uses);
                        }
                    }
                    _ => {}
                }
            }
        }

        let next_in_macro =
            frame.in_macro || matches!(kind, "macro_definition" | "macro_invocation");
        let is_derive_attr = kind == "attribute"
            && node
                .named_child(0)
                .is_some_and(|head| crate::visit_support::raw_node_text(source, head) == "derive");
        let trait_node = if kind == "impl_item" {
            node.child_by_field_name("trait")
        } else {
            None
        };
        let qual_alias = if kind == "qualified_type" {
            node.child_by_field_name("alias")
        } else {
            None
        };
        let bounds_child = if matches!(kind, "where_predicate" | "trait_item") {
            node.child_by_field_name("bounds")
                .or_else(|| child_of_kind(node, "trait_bounds"))
        } else {
            None
        };
        let fn_trait_child = if kind == "function_type" {
            node.child_by_field_name("trait")
                .or_else(|| node.child_by_field_name("type"))
        } else {
            None
        };
        let scoped_path_child = if matches!(kind, "scoped_type_identifier" | "scoped_identifier") {
            node.child_by_field_name("path")
        } else {
            None
        };

        let mut cursor = node.walk();
        for ch in node.named_children(&mut cursor) {
            let ck = ch.kind();
            let (child_trait_zone, child_track_trait_zone) = if next_in_macro {
                (true, false)
            } else if (is_derive_attr && ck == "token_tree")
                || matches!(ck, "trait_bounds" | "dynamic_type" | "abstract_type")
            {
                (true, true)
            } else if matches!(ck, "use_declaration" | "attribute_item" | "token_tree") {
                (true, false)
            } else if kind == "function_type" {
                if fn_trait_child == Some(ch) {
                    (frame.in_trait_zone, frame.track_trait_zone)
                } else {
                    (false, false)
                }
            } else if scoped_path_child == Some(ch) {
                (frame.in_trait_zone, false)
            } else if kind == "higher_ranked_trait_bound" && ck == "type_parameters" {
                (true, false)
            } else if kind == "impl_item" {
                if trait_node == Some(ch) {
                    (true, true)
                } else if ck == "type_parameters" {
                    (true, false)
                } else {
                    (frame.in_trait_zone, frame.track_trait_zone)
                }
            } else if kind == "qualified_type" {
                if qual_alias == Some(ch) {
                    (true, true)
                } else {
                    (frame.in_trait_zone, frame.track_trait_zone)
                }
            } else if kind == "trait_item" {
                if bounds_child == Some(ch) {
                    (true, true)
                } else if ck == "type_parameters" {
                    (true, false)
                } else {
                    (frame.in_trait_zone, frame.track_trait_zone)
                }
            } else if kind == "where_predicate" {
                if bounds_child == Some(ch) {
                    (true, true)
                } else {
                    (frame.in_trait_zone, frame.track_trait_zone)
                }
            } else if ck == "type_arguments" {
                (false, false)
            } else {
                (frame.in_trait_zone, frame.track_trait_zone)
            };
            stack.push(Frame {
                node: ch,
                in_trait_zone: child_trait_zone,
                track_trait_zone: child_track_trait_zone,
                in_macro: next_in_macro,
            });
        }
    }

    for name in &local_value_bindings {
        expr_non_trait_uses.remove(name);
    }
    let mut non_trait_uses = type_non_trait_uses;
    for (name, v) in expr_non_trait_uses {
        non_trait_uses.insert(name.clone(), v);
        strict_type_non_trait_uses.insert(name, v);
    }
    for name in trait_zone_uses.keys() {
        non_trait_uses.remove(name);
        strict_type_non_trait_uses.remove(name);
    }

    (
        fn_names,
        non_trait_uses,
        strict_type_non_trait_uses,
        trait_zone_uses,
    )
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

    #[test]
    fn relate_stops_emitting_once_output_budget_refuses() {
        use std::fmt::Write;

        let owner = "S".repeat(1_024);
        let mut struct_src = format!("pub struct {owner} {{\n");
        for i in 0..40 {
            let _ = writeln!(struct_src, "    pub f{i:02}: u8,");
        }
        struct_src.push('}');

        let full_struct =
            limits::with_output_budget(|| parse_source_with("t.rs", &struct_src, true))
                .expect("struct fits full budget");
        assert_eq!(full_struct.symbols.len(), 41);
        assert_eq!(full_struct.relationships.len(), 40);

        let tight_struct_budget = struct_src.len() + 5 * (owner.len() * 2 + 128);
        let res_struct = limits::with_test_output_budget(tight_struct_budget, || {
            parse_source_with("t.rs", &struct_src, true)
        });
        assert!(
            res_struct.is_err(),
            "expected budget exceeded for struct fields"
        );

        let mut fn_src = format!("pub fn {owner}() {{\n");
        for i in 0..40 {
            let _ = writeln!(fn_src, "    c{i:02}();");
        }
        fn_src.push('}');
        let full_fn = limits::with_output_budget(|| parse_source_with("t.rs", &fn_src, true))
            .expect("fn fits full budget");
        assert_eq!(full_fn.relationships.len(), 40);

        let tight_fn_budget = fn_src.len() + 5 * (owner.len() + 128);
        let res_fn = limits::with_test_output_budget(tight_fn_budget, || {
            parse_source_with("t.rs", &fn_src, true)
        });
        assert!(res_fn.is_err(), "expected budget exceeded for fn calls");
    }

    #[test]
    fn annotation_value_bytes_counts_nested_object_keys_and_list_elements() {
        let mut inner = Map::new();
        inner.insert("nested_key".to_owned(), Value::Bool(true));
        inner.insert("inner_text".to_owned(), Value::String("abcde".to_owned()));
        let mut outer = Map::new();
        outer.insert("outer".to_owned(), Value::Object(inner));
        assert_eq!(
            annotation_value_bytes(&Value::Object(outer)),
            "outer".len() + "nested_key".len() + "inner_text".len() + "abcde".len()
        );

        let mut list_item_obj = Map::new();
        list_item_obj.insert("k_inner".to_owned(), Value::String("xy".to_owned()));
        let list = Value::Array(vec![
            Value::Bool(true),
            Value::String("D01".to_owned()),
            Value::Object(list_item_obj),
        ]);
        assert_eq!(
            annotation_value_bytes(&list),
            3 * ANNOTATION_ARRAY_ELEM_BYTES + "D01".len() + "k_inner".len() + "xy".len()
        );
        assert_eq!(annotation_value_bytes(&Value::Array(Vec::new())), 0);
    }
}

//! The Rust parser: the Python `RustVisitorParser` (`rust_visitor_parser.py`).
//!
//! The module is `rust_lang`, not `rust`, so that a path such as
//! `parsers::rust` is never confused with the language or the toolchain.
//!
//! Two passes, as Python's `parse_multiple_files`:
//!
//! 1. every file alone (`visitor` and `body`), in parallel;
//! 2. cross-file linking over the results in the caller's sorted order: the
//!    type, function and method registries, then a `defines` edge for each
//!    method whose type another file defines, then `target_file` for calls
//!    into another file.
//!
//! What this port leaves out, and why the output does not change:
//!
//! * Python's pass 0 (Cargo workspace discovery: `rglob('Cargo.toml')`,
//!   member globs, `tomllib`) runs only when `parse_multiple_files` gets a
//!   `repo_path`. The graph builder never passes one, and even with one the
//!   pass fills only `_crate_map` / `_file_to_crate`, which nothing reads.
//! * `_global_trait_methods`, `_file_type_names`, `_file_trait_names` and
//!   `_file_impl_methods` are written and never read.
//!
//! Python's Rust parser does not call `BaseParser.validate_result`, so
//! neither does this one: duplicate relationships (a call inside a struct
//! literal's field is recorded twice) and orphaned ones are kept.
//!
//! Python fills the registries in `as_completed` order. The reference dump
//! (and this port) uses the caller's sorted order, so the last file in
//! sorted order wins a name that several files define.

mod body;
mod visitor;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::limits;
use super::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use crate::input::Sources;
use indexmap::IndexMap;
use rayon::prelude::*;
use serde_json::{Map, Value};
use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap, VecDeque};

const MAX_CARGO_TOML_BYTES: usize = 262_144;
const MAX_REEXPORT_HOPS: usize = 8;
pub(super) const MAX_RUST_PATH_SEGMENTS: usize = 32;

thread_local! {
    static LAST_RUST_LINK_STEPS: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

#[doc(hidden)]
#[must_use]
pub fn last_link_work_steps() -> usize {
    LAST_RUST_LINK_STEPS.with(std::cell::Cell::get)
}

fn reset_link_work_steps() {
    LAST_RUST_LINK_STEPS.with(|c| c.set(0));
}

fn inc_link_work_steps(delta: usize) {
    LAST_RUST_LINK_STEPS.with(|c| c.set(c.get().saturating_add(delta)));
}

pub(super) fn strip_raw_ident(s: &str) -> &str {
    s.strip_prefix("r#").unwrap_or(s)
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(super) enum RawTypeArg {
    PrimitiveOrStd(String),
    Nominal(Vec<AstPathSeg>),
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum ResolvedTypeArg {
    PrimitiveOrStd(String),
    Nominal(TypeKey),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum InherentImplForm {
    Unconstrained { arity: usize },
    Bounded { arity: usize },
    Concrete(Vec<RawTypeArg>),
    ConstrainedOrComplex,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(super) enum AstPathSeg {
    ExternRoot,
    Crate,
    SelfKw,
    SuperKw,
    Ident {
        name: String,
        has_generics: bool,
        type_args: Option<Vec<RawTypeArg>>,
    },
}

impl AstPathSeg {
    pub(super) fn simple_ident(name: impl Into<String>) -> Self {
        Self::Ident {
            name: name.into(),
            has_generics: false,
            type_args: None,
        }
    }

    pub(super) fn as_str(&self) -> &str {
        match self {
            Self::ExternRoot => "",
            Self::Crate => "crate",
            Self::SelfKw => "self",
            Self::SuperKw => "super",
            Self::Ident { name, .. } => name.as_str(),
        }
    }

    pub(super) fn is_ident_without_generics(&self) -> Option<&str> {
        match self {
            Self::Ident {
                name,
                has_generics: false,
                ..
            } => Some(name.as_str()),
            _ => None,
        }
    }
}

pub(super) fn segs_join_colon(segs: &[AstPathSeg]) -> String {
    let mut out = String::new();
    for (idx, seg) in segs.iter().enumerate() {
        if matches!(seg, AstPathSeg::ExternRoot) {
            out.push_str("::");
            continue;
        }
        if idx > 0 && !matches!(segs.get(idx - 1), Some(AstPathSeg::ExternRoot)) {
            out.push_str("::");
        }
        out.push_str(seg.as_str());
    }
    out
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum TypeDefKind {
    Struct,
    Enum,
    Trait,
    TypeAlias,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum ValueDefKind {
    Function,
    TupleStruct,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash, Default)]
pub(super) struct LexicalScope {
    pub(super) inline_mods: Vec<String>,
    pub(super) block_ids: Vec<u32>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum SelfParamKind {
    None,
    ByValue,
    SharedRef,
    MutRef,
    Arbitrary,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum ItemVis {
    Pub,
    PubCrate,
    PubSuper,
    PubIn(Vec<AstPathSeg>),
    Private,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum ImplTargetKind {
    Allowlisted,
    BlanketTypeParam,
    RefInnerAllowlisted,
    WrappedInnerAllowlisted,
    ConcreteBuiltin,
    Other,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum ImplTargetRefKind {
    Value,
    SharedRef,
    MutRef,
    Other,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum SurfaceRefForm {
    Value { can_mut_borrow: bool },
    SharedRef,
    MutRef,
    Unknown { pat_is_mut: Option<bool> },
}

#[derive(Debug, Clone)]
pub(super) struct ImplMethodInfo {
    pub(super) name: String,
    pub(super) self_kind: SelfParamKind,
    pub(super) vis: ItemVis,
}

#[derive(Debug, Clone)]
pub(super) struct TraitMethodInfo {
    pub(super) name: String,
    pub(super) self_kind: SelfParamKind,
}

#[derive(Debug, Clone)]
pub(super) struct ImplRecord {
    pub(super) scope: LexicalScope,
    pub(super) target_name: String,
    pub(super) target_segs: Vec<AstPathSeg>,
    pub(super) trait_segs: Option<Vec<AstPathSeg>>,
    pub(super) methods: Vec<ImplMethodInfo>,
    pub(super) is_trait_impl: bool,
    pub(super) target_kind: ImplTargetKind,
    pub(super) target_ref_kind: ImplTargetRefKind,
    pub(super) inherent_form: InherentImplForm,
}

#[derive(Debug, Clone)]
pub(super) struct TraitRecord {
    pub(super) inline_mod: Vec<String>,
    pub(super) trait_name: String,
    pub(super) methods: Vec<TraitMethodInfo>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum WrapperKind {
    Option,
    Result,
    Lock,
    Cell,
    SmartPtr,
    Guard,
    LockGuardOrResult,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum UnwrapOp {
    Try,
    OptionOrResult,
    OkToOption,
    ResultErr,
    Lock,
    Borrow,
    Deref,
    AsRef,
    Await,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct ScopedTypeRef {
    pub(super) display_name: String,
    pub(super) segs: Vec<AstPathSeg>,
    pub(super) scope: LexicalScope,
    pub(super) is_type_param: bool,
    pub(super) must_be_trait: bool,
    pub(super) wrappers: Vec<WrapperKind>,
    pub(super) err_inner: Option<Box<ScopedTypeRef>>,
    pub(super) surface_form: SurfaceRefForm,
    pub(super) unwrapped_surface_form: Option<SurfaceRefForm>,
}

#[derive(Debug, Clone)]
pub(super) struct TypedFnReturn {
    pub(super) owner_segs: Option<Vec<AstPathSeg>>,
    pub(super) scope: LexicalScope,
    pub(super) fn_name: String,
    pub(super) val_ty: Option<ScopedTypeRef>,
    pub(super) val_surface_form: SurfaceRefForm,
    pub(super) iter_ty: Option<ScopedTypeRef>,
    pub(super) err_ty: Option<ScopedTypeRef>,
    pub(super) is_async: bool,
    pub(super) is_trait_impl: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum MethodReceiverFact {
    Direct(ScopedTypeRef),
    ValuePath(ScopedTypeRef),
    Field {
        base: Box<MethodReceiverFact>,
        field: String,
    },
    FnCallReturn {
        callee_segs: Vec<AstPathSeg>,
        call_scope: LexicalScope,
        is_iter: bool,
    },
    MethodCallReturn {
        base: Box<MethodReceiverFact>,
        method: String,
        is_iter: bool,
    },
    Unwrap {
        base: Box<MethodReceiverFact>,
        op: UnwrapOp,
        method_name: Option<String>,
    },
    Unresolved,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum AstRelFact {
    ScopedPath {
        segs: Vec<AstPathSeg>,
        scope: LexicalScope,
        via_self: bool,
        head_is_type_param: bool,
    },
    TraitQualified {
        type_segs: Vec<AstPathSeg>,
        trait_segs: Vec<AstPathSeg>,
        member: String,
        scope: LexicalScope,
        via_self: bool,
        type_is_type_param: bool,
    },
    MethodCall {
        caller_scope: LexicalScope,
        method: String,
        receiver: MethodReceiverFact,
        raw_receiver: Option<String>,
        guard_macros: Vec<String>,
        surface_form: SurfaceRefForm,
    },
}

#[derive(Debug, Clone, PartialEq, Eq)]
#[allow(clippy::struct_excessive_bools)]
pub(super) struct AstUseFact {
    pub segs: Vec<AstPathSeg>,
    pub local_name: Option<String>,
    pub scope: LexicalScope,
    pub is_pub: bool,
    pub is_glob: bool,
    pub is_local_mod_shadow: bool,
    pub is_anon_trait: bool,
}

pub(super) struct RustFileSidecar {
    pub struct_typed_fields:
        CountedVec<(Vec<String>, String, String, ScopedTypeRef, SurfaceRefForm)>,
    pub typed_fn_returns: CountedVec<TypedFnReturn>,
    pub fn_sig_types: CountedVec<(String, String, crate::model::Range)>,
    pub rel_facts: CountedVec<Option<AstRelFact>>,
    pub use_facts: CountedVec<AstUseFact>,
    pub inline_modules: CountedVec<Vec<String>>,
    pub type_defs: CountedMap<(Vec<String>, String), TypeDefKind>,
    pub duplicate_type_defs: CountedMap<(Vec<String>, String), bool>,
    pub value_defs: CountedMap<(Vec<String>, String), ValueDefKind>,
    pub duplicate_value_defs: CountedMap<(Vec<String>, String), bool>,
    pub opaque_scopes: CountedMap<LexicalScope, bool>,
    pub exported_macro_defs: CountedVec<String>,
    pub top_macro_defs: CountedVec<String>,
    pub macro_use_mods: CountedVec<(Vec<String>, String)>,
    pub scoped_enum_variants: CountedMap<(Vec<String>, String, String), bool>,
    pub impl_records: CountedVec<ImplRecord>,
    pub trait_records: CountedVec<TraitRecord>,
    pub extern_crate_facts: CountedVec<(String, String)>,
    pub derived_defaults: CountedMap<(Vec<String>, String), bool>,
    pub copy_types: CountedMap<(Vec<String>, String), bool>,
    pub defs_by_inline_mod: CountedMap<Vec<String>, CountedVec<String>>,
    pub type_generic_arity: CountedMap<(Vec<String>, String), usize>,
    pub type_alias_targets: CountedVec<(Vec<String>, String, LexicalScope, Vec<AstPathSeg>)>,
}

/// The Rust [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct RustParser;

/// Worker stack for the recursive body walk. A deeply nested expression
/// needs more than rayon's default stack.
const WORKER_STACK: usize = 64 * 1024 * 1024;

impl LanguageParser for RustParser {
    fn language(&self) -> &'static str {
        "rust"
    }

    fn parse_sources(
        &self,
        files: &[String],
        sources: Sources<'_>,
    ) -> BTreeMap<String, ParseResult> {
        self.parse_with(files, sources, ParseOptions::default())
    }

    fn parse_with(
        &self,
        files: &[String],
        sources: Sources<'_>,
        options: ParseOptions,
    ) -> BTreeMap<String, ParseResult> {
        let parse_all = || -> Vec<visitor::ParsedRustFile> {
            files
                .par_iter()
                .map(|f| parse_path_facts(f, sources, options))
                .collect()
        };
        let parsed_files = match limits::on_worker_pool("Rust", WORKER_STACK, parse_all) {
            Ok(results) => results,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), visitor::failed(f, error.clone())))
                    .collect();
            }
        };
        let mut results = Vec::with_capacity(parsed_files.len());
        let mut sidecars = Vec::with_capacity(parsed_files.len());
        for pf in parsed_files {
            results.push(pf.result);
            let defs_by_inline_mod = pf
                .defs_by_inline_mod
                .into_iter()
                .map(|(k, v)| (k, CountedVec::from_vec(v)))
                .collect();
            sidecars.push(RustFileSidecar {
                struct_typed_fields: CountedVec::from_vec(pf.struct_typed_fields),
                typed_fn_returns: CountedVec::from_vec(pf.typed_fn_returns),
                fn_sig_types: CountedVec::from_vec(pf.fn_sig_types),
                rel_facts: CountedVec::from_vec(pf.rel_facts),
                use_facts: CountedVec::from_vec(pf.use_facts),
                inline_modules: CountedVec::from_vec(pf.inline_modules),
                type_defs: CountedMap::from_map(pf.type_defs),
                duplicate_type_defs: CountedMap::from_map(pf.duplicate_type_defs),
                value_defs: CountedMap::from_map(pf.value_defs),
                duplicate_value_defs: CountedMap::from_map(pf.duplicate_value_defs),
                opaque_scopes: CountedMap::from_map(pf.opaque_scopes),
                exported_macro_defs: CountedVec::from_vec(pf.exported_macro_defs),
                top_macro_defs: CountedVec::from_vec(pf.top_macro_defs),
                macro_use_mods: CountedVec::from_vec(pf.macro_use_mods),
                scoped_enum_variants: CountedMap::from_map(pf.scoped_enum_variants),
                impl_records: CountedVec::from_vec(pf.impl_records),
                trait_records: CountedVec::from_vec(pf.trait_records),
                extern_crate_facts: CountedVec::from_vec(pf.extern_crate_facts),
                derived_defaults: CountedMap::from_map(pf.derived_defaults),
                copy_types: CountedMap::from_map(pf.copy_types),
                defs_by_inline_mod: CountedMap::from_map(defs_by_inline_mod),
                type_generic_arity: CountedMap::from_map(pf.type_generic_arity),
                type_alias_targets: CountedVec::from_vec(pf.type_alias_targets),
            });
        }
        link(files, results, sources, options, &sidecars)
    }
}

/// Read one file as Python's `open(..., errors='replace')` does and parse
/// it. The Rust parser decodes exactly as the Go parser does: invalid bytes
/// become U+FFFD and newlines are normalised; node text is then the true
/// UTF-8 slice (`node.text.decode('utf8')`), so non-ASCII text is not shifted.
fn parse_path_facts(
    path: &str,
    sources: Sources<'_>,
    options: ParseOptions,
) -> visitor::ParsedRustFile {
    let empty_facts = |result: ParseResult| visitor::ParsedRustFile {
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
    };
    match super::go::read_python_text(path, sources) {
        Ok(source) => limits::with_output_budget(|| {
            visitor::parse_source_with_facts(path, &source, options.enhanced_graph)
        })
        .unwrap_or_else(|error| empty_facts(visitor::failed(path, error))),
        Err(error) => empty_facts(visitor::failed(path, error)),
    }
}

/// `RUST_BUILTIN_TYPES`: never a relationship target.
pub(crate) fn is_builtin_type(name: &str) -> bool {
    matches!(
        name,
        "bool"
            | "char"
            | "i8"
            | "i16"
            | "i32"
            | "i64"
            | "i128"
            | "isize"
            | "u8"
            | "u16"
            | "u32"
            | "u64"
            | "u128"
            | "usize"
            | "f32"
            | "f64"
            | "str"
            | "String"
            | "()"
            | "!"
            | "Box"
            | "Rc"
            | "Arc"
            | "Cell"
            | "RefCell"
            | "Mutex"
            | "RwLock"
            | "Vec"
            | "HashMap"
            | "HashSet"
            | "BTreeMap"
            | "BTreeSet"
            | "Option"
            | "Result"
            | "Fn"
            | "FnMut"
            | "FnOnce"
            | "Pin"
            | "Future"
            | "Iterator"
            | "Send"
            | "Sync"
            | "Sized"
            | "Copy"
            | "Clone"
            | "Debug"
            | "Display"
            | "Default"
            | "Drop"
            | "Deref"
            | "DerefMut"
            | "From"
            | "Into"
            | "TryFrom"
            | "TryInto"
            | "AsRef"
            | "AsMut"
            | "PartialEq"
            | "Eq"
            | "PartialOrd"
            | "Ord"
            | "Hash"
            | "ToString"
            | "Self"
    )
}

/// `RUST_BUILTIN_MACROS`: never a call target.
pub(crate) fn is_builtin_macro(name: &str) -> bool {
    matches!(
        name,
        "println"
            | "print"
            | "eprintln"
            | "eprint"
            | "format"
            | "write"
            | "writeln"
            | "vec"
            | "todo"
            | "unimplemented"
            | "unreachable"
            | "panic"
            | "assert"
            | "assert_eq"
            | "assert_ne"
            | "debug_assert"
            | "debug_assert_eq"
            | "debug_assert_ne"
            | "cfg"
            | "env"
            | "option_env"
            | "concat"
            | "stringify"
            | "include"
            | "include_str"
            | "include_bytes"
            | "file"
            | "line"
            | "column"
            | "module_path"
            | "compile_error"
            | "matches"
    )
}

/// `RUST_REFERENCE_WRAPPERS`. Python tests these with `startswith`, so a
/// prefix (`Boxed…`, `RefCell<…>`, `Arcade`) counts too.
pub(crate) const REFERENCE_WRAPPERS: &[&str] = &[
    "Box",
    "Rc",
    "Arc",
    "Weak",
    "Ref",
    "RefMut",
    "MutexGuard",
    "RwLockReadGuard",
    "RwLockWriteGuard",
];

/// Pass 2 over per-file results that are in `files`' order.
pub(crate) fn link(
    files: &[String],
    mut results: Vec<ParseResult>,
    sources: Sources<'_>,
    options: ParseOptions,
    sidecars: &[RustFileSidecar],
) -> BTreeMap<String, ParseResult> {
    if options.enhanced_graph {
        link_enhanced(files, &mut results, sources, sidecars);
        return files.iter().cloned().zip(results).collect();
    }
    let registries = Registries::build(&results);
    link_impl_methods_cross_file(files, &mut results, &registries);
    resolve_cross_file_calls(files, &mut results, &registries);
    files.iter().cloned().zip(results).collect()
}

/// The `_global_*` registries. Values are indexes into the file list.
#[derive(Default)]
struct Registries {
    /// Struct, enum, trait and type alias name → file. Associated types
    /// (`type Output = …` in an impl) are type aliases, so they register too.
    types: HashMap<String, usize>,
    functions: HashMap<String, usize>,
    /// Impl target (or trait) → method name → file, in first-seen order as
    /// Python's dict, a later file overwriting the inner value in place.
    methods: IndexMap<String, IndexMap<String, usize>>,
    /// Method name → the file of the FIRST type in `methods` order that has
    /// it: what Python's linear scan for an `obj.method` call finds.
    first_method: HashMap<String, usize>,
}

impl Registries {
    fn build(results: &[ParseResult]) -> Self {
        let mut registries = Self::default();
        for (index, result) in results.iter().enumerate() {
            for symbol in &result.symbols {
                match symbol.symbol_type {
                    SymbolType::Struct
                    | SymbolType::Enum
                    | SymbolType::Trait
                    | SymbolType::TypeAlias => {
                        registries.types.insert(symbol.name.clone(), index);
                    }
                    SymbolType::Function => {
                        registries.functions.insert(symbol.name.clone(), index);
                    }
                    SymbolType::Method => {
                        if let Some(parent) =
                            symbol.parent_symbol.as_ref().filter(|p| !p.is_empty())
                        {
                            registries
                                .methods
                                .entry(parent.clone())
                                .or_default()
                                .insert(symbol.name.clone(), index);
                        }
                    }
                    _ => {}
                }
            }
        }
        for methods in registries.methods.values() {
            for (name, &file) in methods {
                registries.first_method.entry(name.clone()).or_insert(file);
            }
        }
        registries
    }
}

/// `_link_impl_methods_cross_file`: a `defines` edge, stored with the
/// METHOD's file but with `source_file` the TYPE's file, for every method
/// whose parent the type registry places in another file. Trait methods
/// count too (their parent is the trait).
fn link_impl_methods_cross_file(
    files: &[String],
    results: &mut [ParseResult],
    registries: &Registries,
) {
    for (index, result) in results.iter_mut().enumerate() {
        let mut added = Vec::new();
        for symbol in &result.symbols {
            if symbol.symbol_type != SymbolType::Method {
                continue;
            }
            let Some(parent) = symbol.parent_symbol.as_ref().filter(|p| !p.is_empty()) else {
                continue;
            };
            let Some(&type_file) = registries.types.get(parent) else {
                continue;
            };
            if type_file == index {
                continue;
            }
            let mut relationship = Relationship::new(
                parent.clone(),
                format!("{parent}.{}", symbol.name),
                RelationshipType::Defines,
                files[type_file].clone(),
            );
            relationship.target_file = Some(files[index].clone());
            relationship.source_range = Some(symbol.range);
            let mut annotations = Map::new();
            annotations.insert("member_type".to_owned(), Value::String("method".to_owned()));
            annotations.insert("cross_file".to_owned(), Value::Bool(true));
            annotations.insert(
                "impl_kind".to_owned(),
                symbol
                    .metadata
                    .get("impl_kind")
                    .cloned()
                    .unwrap_or_else(|| Value::String("inherent".to_owned())),
            );
            relationship.annotations = annotations;
            added.push(relationship);
        }
        result.relationships.extend(added);
    }
}

/// `_resolve_cross_file_calls`: point a call's `target_file` at the file
/// that defines it.
///
/// * `Left::right` — the method `right` of type `Left` if `Left` has
///   methods (and nothing when it lacks `right`), else type `Left`'s file;
/// * `expr.method` — Python quirk: the method name is everything after the
///   FIRST dot (`self.a.b` looks up `a.b`), and the first registered type
///   with that method wins;
/// * a bare name — the function registry.
fn resolve_cross_file_calls(
    files: &[String],
    results: &mut [ParseResult],
    registries: &Registries,
) {
    for (index, result) in results.iter_mut().enumerate() {
        let path = &files[index];
        for relationship in &mut result.relationships {
            if relationship.relationship_type != RelationshipType::Calls {
                continue;
            }
            if relationship
                .target_file
                .as_ref()
                .is_some_and(|t| !t.is_empty() && t != path)
            {
                continue;
            }
            let target = relationship.target_symbol.as_str();
            let resolved = if let Some((left, right)) = target.rsplit_once("::") {
                match registries.methods.get(left) {
                    Some(methods) => methods.get(right).copied(),
                    None => registries.types.get(left).copied(),
                }
            } else if let Some((_, method)) = target.split_once('.') {
                registries.first_method.get(method).copied()
            } else {
                registries.functions.get(target).copied()
            };
            if let Some(file) = resolved {
                relationship.target_file = Some(files[file].clone());
            }
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
struct ModLoc {
    cid: usize,
    file_idx: usize,
    inline_mod: Vec<String>,
}

type ModId = (usize, Vec<String>);
type TypeKey = (usize, Vec<String>, String);

#[derive(Debug, Clone)]
pub(super) struct CountedMap<K, V>(HashMap<K, V>);

impl<K, V> Default for CountedMap<K, V> {
    fn default() -> Self {
        Self(HashMap::new())
    }
}

impl<K, V> CountedMap<K, V> {
    fn new() -> Self {
        Self(HashMap::new())
    }

    fn from_map(map: HashMap<K, V>) -> Self {
        Self(map)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct CountedVec<T>(Vec<T>);

impl<T> Default for CountedVec<T> {
    fn default() -> Self {
        Self(Vec::new())
    }
}

impl<T> CountedVec<T> {
    fn new() -> Self {
        Self(Vec::new())
    }

    #[allow(dead_code)]
    fn with_capacity(cap: usize) -> Self {
        Self(Vec::with_capacity(cap))
    }

    fn from_vec(vec: Vec<T>) -> Self {
        Self(vec)
    }

    fn push(&mut self, value: T) {
        inc_link_work_steps(1);
        self.0.push(value);
    }

    #[allow(dead_code)]
    fn pop(&mut self) -> Option<T> {
        inc_link_work_steps(1);
        self.0.pop()
    }

    #[allow(dead_code)]
    fn len(&self) -> usize {
        inc_link_work_steps(1);
        self.0.len()
    }

    #[allow(dead_code)]
    fn is_empty(&self) -> bool {
        inc_link_work_steps(1);
        self.0.is_empty()
    }

    #[allow(dead_code)]
    fn get(&self, idx: usize) -> Option<&T> {
        inc_link_work_steps(1);
        self.0.get(idx)
    }

    fn iter(&self) -> impl Iterator<Item = &T> {
        self.0.iter().inspect(|_| {
            inc_link_work_steps(1);
        })
    }

    fn as_counted_slice(&self) -> CountedSlice<'_, T> {
        CountedSlice::new(&self.0)
    }
}

impl<T> std::ops::Index<usize> for CountedVec<T> {
    type Output = T;

    fn index(&self, index: usize) -> &Self::Output {
        inc_link_work_steps(1);
        &self.0[index]
    }
}

impl<T> std::ops::IndexMut<usize> for CountedVec<T> {
    fn index_mut(&mut self, index: usize) -> &mut Self::Output {
        inc_link_work_steps(1);
        &mut self.0[index]
    }
}

impl<'a, T> IntoIterator for &'a CountedVec<T> {
    type Item = &'a T;
    type IntoIter = std::iter::Map<std::slice::Iter<'a, T>, fn(&'a T) -> &'a T>;

    fn into_iter(self) -> Self::IntoIter {
        fn count_ref<T>(item: &T) -> &T {
            inc_link_work_steps(1);
            item
        }
        self.0.iter().map(count_ref)
    }
}

impl<T> IntoIterator for CountedVec<T> {
    type Item = T;
    type IntoIter = std::iter::Map<std::vec::IntoIter<T>, fn(T) -> T>;

    fn into_iter(self) -> Self::IntoIter {
        fn count_owned<T>(item: T) -> T {
            inc_link_work_steps(1);
            item
        }
        self.0.into_iter().map(count_owned)
    }
}

impl<'a, T> IntoIterator for CountedSlice<'a, T> {
    type Item = &'a T;
    type IntoIter = std::iter::Map<std::slice::Iter<'a, T>, fn(&'a T) -> &'a T>;

    fn into_iter(self) -> Self::IntoIter {
        fn count_ref<T>(item: &T) -> &T {
            inc_link_work_steps(1);
            item
        }
        self.0.iter().map(count_ref)
    }
}

impl<'a, T> IntoIterator for &CountedSlice<'a, T> {
    type Item = &'a T;
    type IntoIter = std::iter::Map<std::slice::Iter<'a, T>, fn(&'a T) -> &'a T>;

    fn into_iter(self) -> Self::IntoIter {
        (*self).into_iter()
    }
}

pub(super) struct CountedSlice<'a, T>(&'a [T]);

impl<T> Clone for CountedSlice<'_, T> {
    fn clone(&self) -> Self {
        *self
    }
}

impl<T> Copy for CountedSlice<'_, T> {}

impl<'a, T> CountedSlice<'a, T> {
    fn new(slice: &'a [T]) -> Self {
        Self(slice)
    }

    #[allow(dead_code)]
    fn len(self) -> usize {
        inc_link_work_steps(1);
        self.0.len()
    }

    #[allow(dead_code)]
    fn get(self, idx: usize) -> Option<&'a T> {
        inc_link_work_steps(1);
        self.0.get(idx)
    }

    #[allow(dead_code)]
    fn iter(self) -> impl Iterator<Item = &'a T> {
        self.0.iter().inspect(|_| {
            inc_link_work_steps(1);
        })
    }
}

impl<T> std::ops::Index<usize> for CountedSlice<'_, T> {
    type Output = T;

    fn index(&self, index: usize) -> &Self::Output {
        inc_link_work_steps(1);
        &self.0[index]
    }
}

impl<K: Eq + std::hash::Hash, V> CountedMap<K, V> {
    fn get<Q>(&self, k: &Q) -> Option<&V>
    where
        K: std::borrow::Borrow<Q>,
        Q: std::hash::Hash + Eq + ?Sized,
    {
        inc_link_work_steps(1);
        self.0.get(k)
    }

    fn contains_key<Q>(&self, k: &Q) -> bool
    where
        K: std::borrow::Borrow<Q>,
        Q: std::hash::Hash + Eq + ?Sized,
    {
        inc_link_work_steps(1);
        self.0.contains_key(k)
    }

    fn insert(&mut self, k: K, v: V) -> Option<V> {
        inc_link_work_steps(1);
        self.0.insert(k, v)
    }

    #[allow(dead_code)]
    #[allow(dead_code)]
    fn with_capacity(cap: usize) -> Self {
        Self(HashMap::with_capacity(cap))
    }

    #[allow(dead_code)]
    fn len(&self) -> usize {
        inc_link_work_steps(1);
        self.0.len()
    }

    #[allow(dead_code)]
    fn values(&self) -> impl Iterator<Item = &V> {
        self.0.values().inspect(|_| {
            inc_link_work_steps(1);
        })
    }

    fn entry(&mut self, k: K) -> std::collections::hash_map::Entry<'_, K, V> {
        inc_link_work_steps(1);
        self.0.entry(k)
    }

    #[allow(dead_code)]
    fn iter(&self) -> impl Iterator<Item = (&K, &V)> {
        self.0.iter().inspect(|_| {
            inc_link_work_steps(1);
        })
    }

    #[allow(dead_code)]
    fn keys(&self) -> impl Iterator<Item = &K> {
        self.0.keys().inspect(|_| {
            inc_link_work_steps(1);
        })
    }
}

impl<'a, K: Eq + std::hash::Hash, V> IntoIterator for &'a CountedMap<K, V> {
    type Item = (&'a K, &'a V);
    type IntoIter = std::iter::Map<
        std::collections::hash_map::Iter<'a, K, V>,
        fn((&'a K, &'a V)) -> (&'a K, &'a V),
    >;

    fn into_iter(self) -> Self::IntoIter {
        fn count_kv<'b, K, V>(kv: (&'b K, &'b V)) -> (&'b K, &'b V) {
            inc_link_work_steps(1);
            kv
        }
        self.0.iter().map(count_kv)
    }
}

struct CrateMeta {
    crate_ident: String,
    has_cargo_toml: bool,
    ws_root: Option<String>,
    dep_aliases: HashMap<String, String>,
    dep_crates: HashMap<String, bool>,
    dep_path_dirs: HashMap<String, String>,
    dep_registry_only: HashMap<String, bool>,
}

struct CargoLayout {
    file_crate: CountedVec<usize>,
    crates: CountedVec<CrateMeta>,
    file_mod_path: CountedVec<Vec<String>>,
    file_unit_mods: CountedVec<CountedVec<(usize, Vec<String>)>>,
    exact_crate_mods: CountedMap<(usize, Vec<String>), ModLoc>,
    lib_by_pkg_dir: CountedMap<String, usize>,
    lib_by_ws_ident: CountedMap<(String, String), Option<usize>>,
    lib_by_no_ws_ident_unique: CountedMap<String, Option<usize>>,
    lib_by_ident_unique: CountedMap<String, Option<usize>>,
    ambiguous_mod_names: CountedMap<(usize, Vec<String>, String), bool>,
}

fn clean_crate_prefix_and_rel(path: &str) -> (String, String) {
    let clean = path.trim_start_matches("./").replace('\\', "/");
    for marker in ["/src/", "/tests/", "/examples/", "/benches/"] {
        if let Some((prefix, rest)) = clean.split_once(marker) {
            return (prefix.to_owned(), rest.to_owned());
        }
    }
    if let Some(rest) = clean.strip_prefix("src/") {
        return (String::new(), rest.to_owned());
    }
    (String::new(), clean)
}

fn rel_path_to_mod_segs(rel: &str) -> Vec<String> {
    let mut segs: Vec<String> = std::path::Path::new(rel)
        .components()
        .filter_map(|c| match c {
            std::path::Component::Normal(os) => os.to_str().map(str::to_owned),
            _ => None,
        })
        .collect();
    if let Some(last) = segs.last_mut()
        && let Some(stem) = last.strip_suffix(".rs")
    {
        *last = stem.to_owned();
    }
    if segs.first().is_some_and(|s| s == "src") {
        segs.remove(0);
    }
    if segs.len() == 1 && matches!(segs[0].as_str(), "lib" | "main") {
        return Vec::new();
    }
    if segs.last().is_some_and(|s| s == "mod") {
        segs.pop();
    }
    segs
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
enum DepSource {
    CratesIo,
    Registry(String),
    Git(String),
}

fn normalize_git_url(url: &str) -> String {
    let bytes = AsRef::<[u8]>::as_ref(url);
    let mut start = 0usize;
    if bytes.first().copied() == Some(b'g')
        && bytes.get(1).copied() == Some(b'i')
        && bytes.get(2).copied() == Some(b't')
        && bytes.get(3).copied() == Some(b'+')
    {
        start = 4;
    }
    let mut end = bytes.len();
    while end > start && bytes.get(end - 1).copied() == Some(b'/') {
        end -= 1;
    }
    if end >= start + 4
        && bytes.get(end - 4).copied() == Some(b'.')
        && bytes.get(end - 3).copied() == Some(b'g')
        && bytes.get(end - 2).copied() == Some(b'i')
        && bytes.get(end - 1).copied() == Some(b't')
    {
        end -= 4;
    }
    while end > start && bytes.get(end - 1).copied() == Some(b'/') {
        end -= 1;
    }
    let mut out = Vec::with_capacity(end.saturating_sub(start));
    for k in start..end {
        if let Some(b) = bytes.get(k).copied() {
            out.push(b);
        }
    }
    String::from_utf8(out).unwrap_or_else(|_| url.to_owned())
}

fn looks_like_git_url(s: &str) -> bool {
    let bytes = AsRef::<[u8]>::as_ref(s);
    bytes.windows(3).any(|w| w == b"://")
        || (bytes.first().copied() == Some(b'g')
            && bytes.get(1).copied() == Some(b'i')
            && bytes.get(2).copied() == Some(b't')
            && bytes.get(3).copied() == Some(b'@'))
}

#[derive(Clone, Default)]
struct ParsedCargoToml {
    has_manifest: bool,
    has_toml: bool,
    has_workspace: bool,
    ws_root: Option<String>,
    ws_members: Option<Vec<String>>,
    ws_exclude: Vec<String>,
    explicit_workspace: Option<String>,
    pkg_name: Option<String>,
    dep_aliases: HashMap<String, String>,
    dep_crates: HashMap<String, bool>,
    dep_sources: HashMap<String, DepSource>,
    dep_rel_paths: HashMap<String, String>,
    patch_rel_paths: HashMap<(DepSource, String), String>,
    ws_dep_aliases: HashMap<String, String>,
    ws_dep_sources: HashMap<String, DepSource>,
    ws_dep_rel_paths: HashMap<String, String>,
    dep_ws_flags: HashMap<String, bool>,
    dep_path_dirs: HashMap<String, String>,
    dep_registry_only: HashMap<String, bool>,
}

fn normalize_manifest_rel_dir(base_dir: &str, rel: &str) -> Option<String> {
    if rel.is_empty() || std::path::Path::new(rel).is_absolute() {
        return None;
    }
    let mut stack: Vec<String> = Vec::new();
    for comp in std::path::Path::new(base_dir)
        .components()
        .chain(std::path::Path::new(rel).components())
    {
        match comp {
            std::path::Component::Normal(os) => {
                let s = os.to_str()?;
                if !s.is_empty() {
                    stack.push(s.to_owned());
                }
            }
            std::path::Component::ParentDir => {
                stack.pop()?;
            }
            std::path::Component::CurDir => {}
            std::path::Component::RootDir | std::path::Component::Prefix(_) => return None,
        }
    }
    Some(stack.join("/"))
}

fn norm_cargo_ident(s: &str) -> String {
    s.replace('-', "_")
}

fn collect_toml_deps(out: &mut ParsedCargoToml, deps: &toml::Table, is_ws: bool) {
    for (dep_key, dep_val) in deps {
        let alias = norm_cargo_ident(dep_key);
        if alias.is_empty() {
            continue;
        }
        let (explicit_pkg, rel_path, uses_ws, dep_source) = if let Some(sub) = dep_val.as_table() {
            let pkg = sub
                .get("package")
                .and_then(toml::Value::as_str)
                .map(norm_cargo_ident)
                .filter(|s| !s.is_empty());
            let path = sub
                .get("path")
                .and_then(toml::Value::as_str)
                .filter(|s| !s.is_empty())
                .map(str::to_owned);
            let ws = !is_ws
                && sub
                    .get("workspace")
                    .and_then(toml::Value::as_bool)
                    .unwrap_or(false);
            let source = if let Some(git_u) = sub
                .get("git")
                .and_then(toml::Value::as_str)
                .filter(|s| !s.is_empty())
            {
                DepSource::Git(normalize_git_url(git_u))
            } else if let Some(reg_n) = sub
                .get("registry")
                .and_then(toml::Value::as_str)
                .filter(|s| !s.is_empty())
            {
                DepSource::Registry(reg_n.to_owned())
            } else if let Some(reg_idx) = sub
                .get("registry-index")
                .and_then(toml::Value::as_str)
                .filter(|s| !s.is_empty())
            {
                DepSource::Git(normalize_git_url(reg_idx))
            } else {
                DepSource::CratesIo
            };
            (pkg, path, ws, source)
        } else {
            (None, None, false, DepSource::CratesIo)
        };
        let target_pkg = explicit_pkg.unwrap_or_else(|| alias.clone());
        if is_ws {
            out.ws_dep_aliases.insert(alias.clone(), target_pkg);
            out.ws_dep_sources.insert(alias.clone(), dep_source);
            if let Some(p) = rel_path {
                out.ws_dep_rel_paths.insert(alias, p);
            }
        } else {
            out.dep_aliases.insert(alias.clone(), target_pkg.clone());
            out.dep_crates.insert(alias.clone(), true);
            out.dep_crates.insert(target_pkg.clone(), true);
            out.dep_sources.insert(alias.clone(), dep_source.clone());
            out.dep_sources.entry(target_pkg).or_insert(dep_source);
            if uses_ws {
                out.dep_ws_flags.insert(alias.clone(), true);
            }
            if let Some(p) = rel_path {
                out.dep_rel_paths.insert(alias, p);
            }
        }
    }
}

fn parse_replace_spec(left: &str) -> (DepSource, String) {
    let bytes = AsRef::<[u8]>::as_ref(left);
    if let Some(hash_idx) = bytes.iter().position(|&b| b == b'#') {
        let mut url_bytes = Vec::with_capacity(hash_idx);
        for k in 0..hash_idx {
            if let Some(b) = bytes.get(k).copied() {
                url_bytes.push(b);
            }
        }
        let mut pkg_bytes = Vec::with_capacity(bytes.len().saturating_sub(hash_idx + 1));
        for k in (hash_idx + 1)..bytes.len() {
            if let Some(b) = bytes.get(k).copied() {
                pkg_bytes.push(b);
            }
        }
        if let (Ok(url_s), Ok(pkg_s)) = (String::from_utf8(url_bytes), String::from_utf8(pkg_bytes))
            && !pkg_s.is_empty()
        {
            let norm_u = normalize_git_url(&url_s);
            let src = if norm_u == "https://github.com/rust-lang/crates.io-index" {
                DepSource::CratesIo
            } else {
                DepSource::Git(norm_u)
            };
            return (src, pkg_s);
        }
    }
    (DepSource::CratesIo, left.to_owned())
}

fn collect_toml_patches(out: &mut ParsedCargoToml, table: &toml::Table) {
    if let Some(patches) = table.get("patch").and_then(toml::Value::as_table) {
        for (source_key, source_val) in patches {
            let Some(source_tbl) = source_val.as_table() else {
                continue;
            };
            let patch_source = if source_key == "crates-io" {
                DepSource::CratesIo
            } else if looks_like_git_url(source_key) {
                DepSource::Git(normalize_git_url(source_key))
            } else {
                DepSource::Registry(source_key.clone())
            };
            for (patch_key, patch_val) in source_tbl {
                let Some(sub) = patch_val.as_table() else {
                    continue;
                };
                let Some(rel_p) = sub
                    .get("path")
                    .and_then(toml::Value::as_str)
                    .filter(|s| !s.is_empty())
                else {
                    continue;
                };
                let pkg = sub
                    .get("package")
                    .and_then(toml::Value::as_str)
                    .map(norm_cargo_ident)
                    .filter(|s| !s.is_empty())
                    .unwrap_or_else(|| norm_cargo_ident(patch_key));
                if !pkg.is_empty() {
                    out.patch_rel_paths
                        .insert((patch_source.clone(), pkg), rel_p.to_owned());
                }
            }
        }
    }
    if let Some(replaces) = table.get("replace").and_then(toml::Value::as_table) {
        for (rep_key, rep_val) in replaces {
            let Some(sub) = rep_val.as_table() else {
                continue;
            };
            let Some(rel_p) = sub
                .get("path")
                .and_then(toml::Value::as_str)
                .filter(|s| !s.is_empty())
            else {
                continue;
            };
            let left = rep_key.split_once(':').map_or(rep_key.as_str(), |(n, _)| n);
            let (rep_src, pkg_raw) = parse_replace_spec(left);
            let pkg = norm_cargo_ident(&pkg_raw);
            if !pkg.is_empty() {
                out.patch_rel_paths.insert((rep_src, pkg), rel_p.to_owned());
            }
        }
    }
}

fn parse_cargo_toml_meta(toml_text: &str) -> ParsedCargoToml {
    let Ok(table) = toml::from_str::<toml::Table>(toml_text) else {
        return ParsedCargoToml::default();
    };
    let ws_tbl = table.get("workspace").and_then(toml::Value::as_table);
    let ws_members = ws_tbl
        .and_then(|ws| ws.get("members"))
        .and_then(toml::Value::as_array)
        .map(|arr| {
            arr.iter()
                .filter_map(toml::Value::as_str)
                .map(str::to_owned)
                .collect()
        });
    let ws_exclude = ws_tbl
        .and_then(|ws| ws.get("exclude"))
        .and_then(toml::Value::as_array)
        .map(|arr| {
            arr.iter()
                .filter_map(toml::Value::as_str)
                .map(str::to_owned)
                .collect()
        })
        .unwrap_or_default();
    let explicit_workspace = table
        .get("package")
        .and_then(toml::Value::as_table)
        .and_then(|t| t.get("workspace"))
        .and_then(toml::Value::as_str)
        .filter(|s| !s.is_empty())
        .map(str::to_owned);
    let mut out = ParsedCargoToml {
        has_workspace: ws_tbl.is_some(),
        ws_members,
        ws_exclude,
        explicit_workspace,
        ..ParsedCargoToml::default()
    };
    let pkg_name = table
        .get("package")
        .and_then(toml::Value::as_table)
        .and_then(|t| t.get("name"))
        .and_then(toml::Value::as_str)
        .map(norm_cargo_ident)
        .filter(|s| !s.is_empty());
    let lib_name = table
        .get("lib")
        .and_then(toml::Value::as_table)
        .and_then(|t| t.get("name"))
        .and_then(toml::Value::as_str)
        .map(norm_cargo_ident)
        .filter(|s| !s.is_empty());

    for section in ["dependencies", "dev-dependencies", "build-dependencies"] {
        if let Some(deps) = table.get(section).and_then(toml::Value::as_table) {
            collect_toml_deps(&mut out, deps, false);
        }
    }
    if let Some(targets) = table.get("target").and_then(toml::Value::as_table) {
        for target_val in targets.values() {
            if let Some(tt) = target_val.as_table() {
                for section in ["dependencies", "dev-dependencies", "build-dependencies"] {
                    if let Some(deps) = tt.get(section).and_then(toml::Value::as_table) {
                        collect_toml_deps(&mut out, deps, false);
                    }
                }
            }
        }
    }
    if let Some(ws_deps) = table
        .get("workspace")
        .and_then(toml::Value::as_table)
        .and_then(|ws| ws.get("dependencies"))
        .and_then(toml::Value::as_table)
    {
        collect_toml_deps(&mut out, ws_deps, true);
    }
    collect_toml_patches(&mut out, &table);

    let resolved_name = lib_name.or(pkg_name);
    out.has_manifest = true;
    out.has_toml = resolved_name.is_some();
    out.pkg_name = resolved_name;
    out
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum UnitKey {
    Lib,
    Bin(String),
    Test(String),
    Example(String),
    Bench(String),
    BuildScript,
    Standalone(String),
}

struct ClassifiedRel {
    unit: Option<UnitKey>,
    is_root: bool,
    initial_mod_path: Vec<String>,
}

fn path_normal_comps(p: &str) -> Vec<String> {
    std::path::Path::new(p)
        .components()
        .filter_map(|c| match c {
            std::path::Component::Normal(os) => os.to_str().map(str::to_owned),
            _ => None,
        })
        .collect()
}

fn classify_rel_components(comps: &[String], pkg_has_lib: bool, has_toml: bool) -> ClassifiedRel {
    let last = comps.last().map_or("", String::as_str);
    let stem = std::path::Path::new(last)
        .file_stem()
        .and_then(|s| s.to_str())
        .unwrap_or(last);
    if comps == ["src", "lib.rs"] || comps == ["lib.rs"] {
        return ClassifiedRel {
            unit: Some(UnitKey::Lib),
            is_root: true,
            initial_mod_path: Vec::new(),
        };
    }
    if comps == ["src", "main.rs"] || comps == ["main.rs"] {
        let unit = if pkg_has_lib {
            UnitKey::Bin("__main".to_owned())
        } else {
            UnitKey::Lib
        };
        return ClassifiedRel {
            unit: Some(unit),
            is_root: true,
            initial_mod_path: Vec::new(),
        };
    }
    if comps == ["build.rs"] {
        return ClassifiedRel {
            unit: Some(UnitKey::BuildScript),
            is_root: true,
            initial_mod_path: Vec::new(),
        };
    }
    if comps.len() >= 3 && comps[0] == "src" && comps[1] == "bin" {
        if comps.len() == 3 && comps[2] != "mod.rs" {
            return ClassifiedRel {
                unit: Some(UnitKey::Bin(stem.to_owned())),
                is_root: true,
                initial_mod_path: Vec::new(),
            };
        }
        if comps.len() >= 4 && comps[3] == "main.rs" {
            return ClassifiedRel {
                unit: Some(UnitKey::Bin(comps[2].clone())),
                is_root: comps.len() == 4,
                initial_mod_path: Vec::new(),
            };
        }
    }
    if let Some((kind_dir, ctor)) = match comps.first().map(String::as_str) {
        Some("tests") => Some(("tests", UnitKey::Test as fn(String) -> UnitKey)),
        Some("examples") => Some(("examples", UnitKey::Example as fn(String) -> UnitKey)),
        Some("benches") => Some(("benches", UnitKey::Bench as fn(String) -> UnitKey)),
        _ => None,
    } && comps.len() >= 2
        && comps[0] == kind_dir
    {
        if comps.len() == 2 && comps[1] != "mod.rs" {
            return ClassifiedRel {
                unit: Some(ctor(stem.to_owned())),
                is_root: true,
                initial_mod_path: Vec::new(),
            };
        }
        if comps.len() == 3 && comps[2] == "main.rs" {
            return ClassifiedRel {
                unit: Some(ctor(comps[1].clone())),
                is_root: true,
                initial_mod_path: Vec::new(),
            };
        }
    }
    if comps.len() == 1 && (has_toml || pkg_has_lib) {
        return ClassifiedRel {
            unit: Some(UnitKey::Standalone(stem.to_owned())),
            is_root: true,
            initial_mod_path: Vec::new(),
        };
    }
    let joined = comps.join("/");
    ClassifiedRel {
        unit: None,
        is_root: false,
        initial_mod_path: rel_path_to_mod_segs(&joined),
    }
}

fn read_pkg_toml_cached(
    dir: &str,
    sources: Sources<'_>,
    cache: &mut HashMap<String, ParsedCargoToml>,
) -> ParsedCargoToml {
    if let Some(hit) = cache.get(dir) {
        return hit.clone();
    }
    let toml_path = if dir.is_empty() {
        "Cargo.toml".to_owned()
    } else {
        format!("{dir}/Cargo.toml")
    };
    let parsed = match sources.read(&toml_path) {
        Ok(bytes) => {
            if bytes.len() <= MAX_CARGO_TOML_BYTES {
                let text = String::from_utf8_lossy(&bytes);
                let mut m = parse_cargo_toml_meta(&text);
                if !m.has_manifest {
                    m.has_manifest = true;
                    m.has_toml = true;
                }
                m
            } else {
                // Fail closed when Cargo.toml exceeds MAX_CARGO_TOML_BYTES: treat
                // as an opaque manifest with empty dependencies.
                ParsedCargoToml {
                    has_manifest: true,
                    has_toml: true,
                    ..ParsedCargoToml::default()
                }
            }
        }
        Err(_) => ParsedCargoToml::default(),
    };
    cache.insert(dir.to_owned(), parsed.clone());
    parsed
}

enum SegTok {
    Star,
    AnyChar,
    Exact(char),
    Class {
        negate: bool,
        ranges: Vec<(char, char)>,
    },
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum WsMembership {
    Member,
    NotMember,
    Undecided,
}

fn has_glob_meta(s: &str) -> bool {
    s.chars().any(|c| matches!(c, '*' | '?' | '['))
}

fn parse_glob_class(pc: &[char], start: usize) -> Result<(SegTok, usize), ()> {
    let mut i = start + 1;
    let negate = if i < pc.len() && matches!(pc[i], '!' | '^') {
        i += 1;
        true
    } else {
        false
    };
    let mut ranges = Vec::new();
    let mut first = true;
    while i < pc.len() {
        if pc[i] == ']' && !first {
            return Ok((SegTok::Class { negate, ranges }, i + 1));
        }
        first = false;
        let lo = pc[i];
        if i + 2 < pc.len() && pc[i + 1] == '-' && pc[i + 2] != ']' {
            let hi = pc[i + 2];
            if lo <= hi {
                ranges.push((lo, hi));
            }
            i += 3;
        } else {
            ranges.push((lo, lo));
            i += 1;
        }
    }
    Err(())
}

fn tokenize_glob_segment(pat: &str) -> Result<Vec<SegTok>, ()> {
    let pc: Vec<char> = pat.chars().collect();
    let mut toks = Vec::new();
    let mut i = 0;
    while i < pc.len() {
        match pc[i] {
            '*' => {
                toks.push(SegTok::Star);
                i += 1;
            }
            '?' => {
                toks.push(SegTok::AnyChar);
                i += 1;
            }
            '[' => {
                let (tok, next_i) = parse_glob_class(&pc, i)?;
                toks.push(tok);
                i = next_i;
            }
            c => {
                toks.push(SegTok::Exact(c));
                i += 1;
            }
        }
    }
    Ok(toks)
}

fn glob_match_segment(pat: &str, seg: &str) -> Result<bool, ()> {
    let toks = tokenize_glob_segment(pat)?;
    let sc: Vec<char> = seg.chars().collect();
    let mut dp = vec![false; sc.len() + 1];
    dp[0] = true;
    for tok in toks {
        match tok {
            SegTok::Star => {
                for j in 1..=sc.len() {
                    dp[j] = dp[j] || dp[j - 1];
                }
            }
            SegTok::AnyChar => {
                let mut next = vec![false; sc.len() + 1];
                for j in 0..sc.len() {
                    if dp[j] {
                        next[j + 1] = true;
                    }
                }
                dp = next;
            }
            SegTok::Exact(ch) => {
                let mut next = vec![false; sc.len() + 1];
                for j in 0..sc.len() {
                    if dp[j] && sc[j] == ch {
                        next[j + 1] = true;
                    }
                }
                dp = next;
            }
            SegTok::Class { negate, ranges } => {
                let mut next = vec![false; sc.len() + 1];
                for j in 0..sc.len() {
                    if dp[j] {
                        let ch = sc[j];
                        let in_set = ranges.iter().any(|&(lo, hi)| lo <= ch && ch <= hi);
                        if in_set != negate {
                            next[j + 1] = true;
                        }
                    }
                }
                dp = next;
            }
        }
    }
    Ok(dp[sc.len()])
}

fn glob_match_segments(pat: &[String], path: &[String]) -> Result<bool, ()> {
    let mut dp = vec![false; path.len() + 1];
    dp[0] = true;
    for pseg in pat {
        if pseg == "**" {
            for j in 1..=path.len() {
                dp[j] = dp[j] || dp[j - 1];
            }
        } else {
            let mut next = vec![false; path.len() + 1];
            for j in 0..path.len() {
                if dp[j] && glob_match_segment(pseg, &path[j])? {
                    next[j + 1] = true;
                }
            }
            dp = next;
        }
    }
    Ok(dp[path.len()])
}

fn is_workspace_member(
    ws_dir: &str,
    ws_meta: &ParsedCargoToml,
    pkg_dir: &str,
    pkg_meta: &ParsedCargoToml,
) -> WsMembership {
    if let Some(exp_ws) = &pkg_meta.explicit_workspace {
        let Some(norm) = normalize_manifest_rel_dir(pkg_dir, exp_ws) else {
            return WsMembership::Undecided;
        };
        return if norm == ws_dir {
            WsMembership::Member
        } else {
            WsMembership::NotMember
        };
    }
    let ws_comps = path_normal_comps(ws_dir);
    let pkg_comps = path_normal_comps(pkg_dir);
    if pkg_comps.len() < ws_comps.len()
        || !ws_comps.iter().zip(pkg_comps.iter()).all(|(a, b)| a == b)
    {
        return WsMembership::NotMember;
    }
    let rel: Vec<String> = pkg_comps.into_iter().skip(ws_comps.len()).collect();
    if rel.is_empty() {
        return WsMembership::Member;
    }
    let Some(members) = ws_meta.ws_members.as_ref() else {
        return WsMembership::NotMember;
    };
    // Explicit non-glob member entries win over `exclude` in Cargo.
    if members.iter().any(|m| {
        !has_glob_meta(m) && {
            let mp = path_normal_comps(m);
            !mp.is_empty() && mp == rel
        }
    }) {
        return WsMembership::Member;
    }
    // Cargo treats `exclude` as literal path prefixes, not globs.
    for ex in &ws_meta.ws_exclude {
        let ex_comps = path_normal_comps(ex);
        if ex_comps.is_empty() {
            if rel.is_empty() {
                return WsMembership::NotMember;
            }
        } else if rel.len() >= ex_comps.len()
            && rel.iter().zip(ex_comps.iter()).all(|(a, b)| a == b)
        {
            return WsMembership::NotMember;
        }
    }
    let mut bad_glob = false;
    for m in members {
        if !has_glob_meta(m) {
            continue;
        }
        let mp = path_normal_comps(m);
        if mp.is_empty() {
            continue;
        }
        match glob_match_segments(&mp, &rel) {
            Ok(true) => return WsMembership::Member,
            Ok(false) => {}
            Err(()) => bad_glob = true,
        }
    }
    if bad_glob {
        WsMembership::Undecided
    } else {
        WsMembership::NotMember
    }
}

fn is_owned_by_ancestor_workspace(
    pkg_dir: &str,
    pkg_meta: &ParsedCargoToml,
    sources: Sources<'_>,
    cache: &mut HashMap<String, ParsedCargoToml>,
) -> WsMembership {
    if pkg_meta.has_workspace {
        return WsMembership::NotMember;
    }
    let comps = path_normal_comps(pkg_dir);
    for anc_depth in (0..comps.len()).rev() {
        let anc_dir = comps
            .iter()
            .take(anc_depth)
            .cloned()
            .collect::<Vec<_>>()
            .join("/");
        let anc_meta = read_pkg_toml_cached(&anc_dir, sources, cache);
        if anc_meta.has_workspace {
            match is_workspace_member(&anc_dir, &anc_meta, pkg_dir, pkg_meta) {
                WsMembership::Member => return WsMembership::Member,
                WsMembership::Undecided => return WsMembership::Undecided,
                WsMembership::NotMember => {
                    if pkg_meta.explicit_workspace.is_none() {
                        return WsMembership::NotMember;
                    }
                }
            }
        }
    }
    WsMembership::NotMember
}

fn apply_patches_to_pkg_meta(
    meta: &mut ParsedCargoToml,
    patch_base_dir: &str,
    patches: &HashMap<(DepSource, String), String>,
) {
    if patches.is_empty() {
        return;
    }
    let dep_names: Vec<String> = meta.dep_crates.keys().cloned().collect();
    for dep in dep_names {
        let target_pkg = meta
            .dep_aliases
            .get(&dep)
            .cloned()
            .unwrap_or_else(|| dep.clone());
        if meta.dep_path_dirs.contains_key(&dep) || meta.dep_path_dirs.contains_key(&target_pkg) {
            continue;
        }
        let dep_src = meta
            .dep_sources
            .get(&dep)
            .cloned()
            .unwrap_or(DepSource::CratesIo);
        if let Some(rel_p) = patches
            .get(&(dep_src.clone(), target_pkg.clone()))
            .or_else(|| patches.get(&(dep_src, dep.clone())))
            && let Some(norm_dir) = normalize_manifest_rel_dir(patch_base_dir, rel_p)
        {
            meta.dep_path_dirs.insert(target_pkg, norm_dir.clone());
            meta.dep_path_dirs.insert(dep, norm_dir);
        }
    }
}

fn inherit_workspace_deps(anc_dir: &str, anc_meta: &ParsedCargoToml, meta: &mut ParsedCargoToml) {
    let dep_names: Vec<String> = meta.dep_crates.keys().cloned().collect();
    for dep in dep_names {
        let uses_ws = meta.dep_ws_flags.get(&dep).copied().unwrap_or(false);
        if uses_ws && let Some(target_pkg) = anc_meta.ws_dep_aliases.get(&dep) {
            meta.dep_aliases.insert(dep.clone(), target_pkg.clone());
            meta.dep_crates.insert(target_pkg.clone(), true);
            if let Some(ws_src) = anc_meta.ws_dep_sources.get(&dep) {
                meta.dep_sources.insert(dep.clone(), ws_src.clone());
                meta.dep_sources.insert(target_pkg.clone(), ws_src.clone());
            }
            if let Some(ws_rel) = anc_meta.ws_dep_rel_paths.get(&dep)
                && let Some(norm_dir) = normalize_manifest_rel_dir(anc_dir, ws_rel)
            {
                meta.dep_path_dirs
                    .insert(target_pkg.clone(), norm_dir.clone());
                meta.dep_path_dirs.insert(dep, norm_dir);
            }
        } else if !meta.dep_aliases.contains_key(&dep)
            && let Some(target_pkg) = anc_meta.ws_dep_aliases.get(&dep)
        {
            meta.dep_aliases.insert(dep, target_pkg.clone());
            meta.dep_crates.insert(target_pkg.clone(), true);
        }
    }
}

fn find_pkg_prefix_for_file(
    path: &str,
    sources: Sources<'_>,
    cache: &mut HashMap<String, ParsedCargoToml>,
) -> (String, Vec<String>, ParsedCargoToml) {
    let comps = path_normal_comps(path);
    let max_dir = comps.len().saturating_sub(1);
    for depth in (0..=max_dir).rev() {
        let dir = comps
            .iter()
            .take(depth)
            .cloned()
            .collect::<Vec<_>>()
            .join("/");
        let mut meta = read_pkg_toml_cached(&dir, sources, cache);
        if meta.has_toml {
            for (dep_key, rel_p) in &meta.dep_rel_paths {
                if let Some(norm_dir) = normalize_manifest_rel_dir(&dir, rel_p) {
                    let target_pkg = meta
                        .dep_aliases
                        .get(dep_key)
                        .cloned()
                        .unwrap_or_else(|| dep_key.clone());
                    meta.dep_path_dirs.insert(target_pkg, norm_dir.clone());
                    meta.dep_path_dirs.insert(dep_key.clone(), norm_dir);
                }
            }
            let own_patches = meta.patch_rel_paths.clone();
            if meta.has_workspace {
                meta.ws_root = Some(dir.clone());
                apply_patches_to_pkg_meta(&mut meta, &dir, &own_patches);
            } else {
                let mut membership_undecided = false;
                for anc_depth in (0..depth).rev() {
                    let anc_dir = comps
                        .iter()
                        .take(anc_depth)
                        .cloned()
                        .collect::<Vec<_>>()
                        .join("/");
                    let anc_meta = read_pkg_toml_cached(&anc_dir, sources, cache);
                    if !anc_meta.has_workspace {
                        continue;
                    }
                    match is_workspace_member(&anc_dir, &anc_meta, &dir, &meta) {
                        WsMembership::Member => {
                            inherit_workspace_deps(&anc_dir, &anc_meta, &mut meta);
                            apply_patches_to_pkg_meta(
                                &mut meta,
                                &anc_dir,
                                &anc_meta.patch_rel_paths,
                            );
                            meta.ws_root = Some(anc_dir);
                            break;
                        }
                        WsMembership::Undecided => {
                            membership_undecided = true;
                            break;
                        }
                        WsMembership::NotMember => {
                            if meta.explicit_workspace.is_none() {
                                break;
                            }
                        }
                    }
                }
                if meta.ws_root.is_none() && !membership_undecided {
                    apply_patches_to_pkg_meta(&mut meta, &dir, &own_patches);
                }
            }
            let dep_names: Vec<String> = meta.dep_crates.keys().cloned().collect();
            for dep in dep_names {
                let target_pkg = meta
                    .dep_aliases
                    .get(&dep)
                    .cloned()
                    .unwrap_or_else(|| dep.clone());
                let has_path = meta.dep_path_dirs.contains_key(&dep)
                    || meta.dep_path_dirs.contains_key(&target_pkg);
                if !has_path {
                    meta.dep_registry_only.insert(dep, true);
                    meta.dep_registry_only.insert(target_pkg, true);
                }
            }
            return (dir, comps.iter().skip(depth).cloned().collect(), meta);
        }
    }
    let (prefix, rel) = clean_crate_prefix_and_rel(path);
    let meta = read_pkg_toml_cached(&prefix, sources, cache);
    (prefix, path_normal_comps(&rel), meta)
}

type FileUnitMounts = CountedVec<CountedVec<(usize, Vec<String>)>>;

fn propagate_declared_mod_ownership(
    links: &[DeclaredModLink],
    unit_keys: &[UnitKey],
    is_unit_root: &[bool],
    file_crate: &mut [usize],
    file_mod_path: &mut [Vec<String>],
) -> (FileUnitMounts, Vec<bool>) {
    const MAX_MOUNTS_PER_FILE: usize = 64;
    let n = file_crate.len();
    let mut outgoing: Vec<Vec<&DeclaredModLink>> = vec![Vec::new(); n];
    for link in links {
        outgoing[link.parent_idx].push(link);
    }
    let mut file_unit_mods: FileUnitMounts = CountedVec::from_vec(vec![CountedVec::new(); n]);
    let mut is_declared_mount = vec![false; n];
    let mut queue: VecDeque<(usize, usize, Vec<String>)> = VecDeque::new();
    for (idx, &root) in is_unit_root.iter().enumerate() {
        if root && !matches!(unit_keys[idx], UnitKey::Standalone(_)) {
            let mount = (file_crate[idx], file_mod_path[idx].clone());
            file_unit_mods[idx].push(mount.clone());
            is_declared_mount[idx] = true;
            queue.push_back((idx, mount.0, mount.1));
        }
    }
    let run_bfs = |q: &mut VecDeque<(usize, usize, Vec<String>)>,
                   mounts: &mut CountedVec<CountedVec<(usize, Vec<String>)>>,
                   declared: &mut [bool]| {
        while let Some((parent_idx, pcid, pmod)) = q.pop_front() {
            for link in &outgoing[parent_idx] {
                let hard_root = is_unit_root[link.child_idx]
                    && !matches!(unit_keys[link.child_idx], UnitKey::Standalone(_));
                if hard_root || mounts[link.child_idx].len() >= MAX_MOUNTS_PER_FILE {
                    continue;
                }
                let mut child_mod = pmod.clone();
                child_mod.extend(link.inline_parents.iter().cloned());
                child_mod.push(link.mod_name.clone());
                let mount = (pcid, child_mod);
                if mounts[link.child_idx]
                    .iter()
                    .any(|existing| existing == &mount)
                {
                    continue;
                }
                mounts[link.child_idx].push(mount.clone());
                declared[link.child_idx] = true;
                q.push_back((link.child_idx, mount.0, mount.1));
            }
        }
    };
    run_bfs(&mut queue, &mut file_unit_mods, &mut is_declared_mount);
    for (idx, outs) in outgoing.iter().enumerate() {
        if !outs.is_empty() && file_unit_mods[idx].is_empty() {
            let mount = (file_crate[idx], file_mod_path[idx].clone());
            file_unit_mods[idx].push(mount.clone());
            queue.push_back((idx, mount.0, mount.1));
        }
    }
    run_bfs(&mut queue, &mut file_unit_mods, &mut is_declared_mount);
    for idx in 0..n {
        if file_unit_mods[idx].is_empty() {
            file_unit_mods[idx].push((file_crate[idx], file_mod_path[idx].clone()));
        } else {
            file_crate[idx] = file_unit_mods[idx][0].0;
            file_mod_path[idx].clone_from(&file_unit_mods[idx][0].1);
        }
    }
    (file_unit_mods, is_declared_mount)
}

fn strip_synthetic_common_dir(
    resolved_pkgs: &mut [(String, Vec<String>, ParsedCargoToml)],
    pkg_has_lib: &mut HashMap<String, bool>,
) {
    let any_toml = resolved_pkgs.iter().any(|(_, _, meta)| meta.has_toml);
    let any_std_dir = resolved_pkgs.iter().any(|(_, rel, _)| {
        rel.first()
            .is_some_and(|s| matches!(s.as_str(), "src" | "tests" | "examples" | "benches"))
    });
    if any_toml || any_std_dir || resolved_pkgs.len() < 2 {
        return;
    }
    let min_dir_len = resolved_pkgs
        .iter()
        .map(|(_, rel, _)| rel.len().saturating_sub(1))
        .min()
        .unwrap_or(0);
    let mut common_k = 0usize;
    for d in 0..min_dir_len {
        let cand = &resolved_pkgs[0].1[d];
        if resolved_pkgs.iter().all(|(_, rel, _)| &rel[d] == cand) {
            common_k = d + 1;
        } else {
            break;
        }
    }
    if common_k == 0 {
        return;
    }
    let common_prefix: Vec<String> = resolved_pkgs[0].1.iter().take(common_k).cloned().collect();
    let common_prefix = common_prefix.join("/");
    for (prefix, rel, _) in &mut *resolved_pkgs {
        prefix.clone_from(&common_prefix);
        *rel = rel.iter().skip(common_k).cloned().collect();
    }
    pkg_has_lib.clear();
    for (prefix, rel, _) in resolved_pkgs {
        if *rel == ["src", "lib.rs"] || *rel == ["lib.rs"] {
            pkg_has_lib.insert(prefix.clone(), true);
        }
    }
}

fn build_unit_crate_meta(
    unit_key: &UnitKey,
    pkg_dir: &str,
    base_ident: String,
    has_lib: bool,
    meta: ParsedCargoToml,
) -> (CrateMeta, Option<String>) {
    let mut unit_deps = meta.dep_crates;
    let mut dep_path_dirs = meta.dep_path_dirs;
    let mut lib_ident = None;
    let link_own_lib = |deps: &mut HashMap<String, bool>, dirs: &mut HashMap<String, String>| {
        if has_lib {
            deps.insert(base_ident.clone(), true);
            dirs.entry(base_ident.clone())
                .or_insert_with(|| pkg_dir.to_owned());
        }
    };
    let crate_ident = match unit_key {
        UnitKey::Lib => {
            lib_ident = Some(base_ident.clone());
            base_ident
        }
        UnitKey::Bin(s) => {
            link_own_lib(&mut unit_deps, &mut dep_path_dirs);
            format!("{base_ident}__bin_{s}")
        }
        UnitKey::Test(s) => {
            link_own_lib(&mut unit_deps, &mut dep_path_dirs);
            format!("{base_ident}__test_{s}")
        }
        UnitKey::Example(s) => {
            link_own_lib(&mut unit_deps, &mut dep_path_dirs);
            format!("{base_ident}__example_{s}")
        }
        UnitKey::Bench(s) => {
            link_own_lib(&mut unit_deps, &mut dep_path_dirs);
            format!("{base_ident}__bench_{s}")
        }
        UnitKey::BuildScript => format!("{base_ident}__build"),
        UnitKey::Standalone(s) => {
            link_own_lib(&mut unit_deps, &mut dep_path_dirs);
            format!("{base_ident}__standalone_{s}")
        }
    };
    let crate_meta = CrateMeta {
        crate_ident,
        has_cargo_toml: meta.has_toml,
        ws_root: meta.ws_root,
        dep_aliases: meta.dep_aliases,
        dep_crates: unit_deps,
        dep_path_dirs,
        dep_registry_only: meta.dep_registry_only,
    };
    (crate_meta, lib_ident)
}

fn build_exact_crate_mods(
    file_unit_mods: &FileUnitMounts,
    is_declared_mount: &[bool],
    sidecars: CountedSlice<'_, RustFileSidecar>,
) -> CountedMap<(usize, Vec<String>), ModLoc> {
    let mut exact_crate_mods: CountedMap<(usize, Vec<String>), ModLoc> = CountedMap::new();
    for pass_declared in [true, false] {
        for (idx, mounts) in file_unit_mods.iter().enumerate() {
            if is_declared_mount[idx] != pass_declared {
                continue;
            }
            for (cid, mod_segs) in mounts {
                exact_crate_mods
                    .entry((*cid, mod_segs.clone()))
                    .or_insert(ModLoc {
                        cid: *cid,
                        file_idx: idx,
                        inline_mod: Vec::new(),
                    });
                for inline in &sidecars[idx].inline_modules {
                    let mut full = mod_segs.clone();
                    full.extend(inline.iter().cloned());
                    exact_crate_mods.entry((*cid, full)).or_insert(ModLoc {
                        cid: *cid,
                        file_idx: idx,
                        inline_mod: inline.clone(),
                    });
                }
            }
        }
    }
    exact_crate_mods
}

fn record_unique_lib<K: Eq + std::hash::Hash>(
    map: &mut CountedMap<K, Option<usize>>,
    key: K,
    cid: usize,
) {
    match map.entry(key) {
        std::collections::hash_map::Entry::Vacant(v) => {
            v.insert(Some(cid));
        }
        std::collections::hash_map::Entry::Occupied(mut o) => {
            if *o.get() != Some(cid) {
                o.insert(None);
            }
        }
    }
}

type InheritedPatchMap = HashMap<String, HashMap<(DepSource, String), Option<String>>>;

fn collect_inherited_host_patches(
    sources: Sources<'_>,
    toml_cache: &mut HashMap<String, ParsedCargoToml>,
    resolved_pkgs: &[(String, Vec<String>, ParsedCargoToml)],
) -> InheritedPatchMap {
    let mut member_dirs_by_ws: HashMap<String, Vec<String>> = HashMap::new();
    for (prefix, _, meta) in resolved_pkgs {
        if let Some(ws_r) = &meta.ws_root
            && prefix != ws_r
        {
            member_dirs_by_ws
                .entry(ws_r.clone())
                .or_default()
                .push(prefix.clone());
        }
    }
    let cache_snapshot: Vec<(String, ParsedCargoToml)> = toml_cache
        .iter()
        .filter(|(_, m)| !m.patch_rel_paths.is_empty())
        .map(|(d, m)| (d.clone(), m.clone()))
        .collect();
    let mut inherited_patches: InheritedPatchMap = HashMap::new();
    for (host_dir, host_toml) in cache_snapshot {
        if is_owned_by_ancestor_workspace(&host_dir, &host_toml, sources, toml_cache)
            != WsMembership::NotMember
        {
            continue;
        }
        let norm_patches: Vec<((DepSource, String), String)> = host_toml
            .patch_rel_paths
            .iter()
            .filter_map(|(key, rel)| {
                normalize_manifest_rel_dir(&host_dir, rel).map(|nd| (key.clone(), nd))
            })
            .collect();
        if norm_patches.is_empty() {
            continue;
        }
        let mut target_dirs: Vec<String> = norm_patches.iter().map(|(_, d)| d.clone()).collect();
        for rel in host_toml.dep_rel_paths.values() {
            if let Some(nd) = normalize_manifest_rel_dir(&host_dir, rel) {
                target_dirs.push(nd);
            }
        }
        for rel in host_toml.ws_dep_rel_paths.values() {
            if let Some(nd) = normalize_manifest_rel_dir(&host_dir, rel) {
                target_dirs.push(nd);
            }
        }
        if let Some(mems) = member_dirs_by_ws.get(&host_dir) {
            for mdir in mems {
                let m_meta = read_pkg_toml_cached(mdir, sources, toml_cache);
                for rel in m_meta.dep_rel_paths.values() {
                    if let Some(nd) = normalize_manifest_rel_dir(mdir, rel) {
                        target_dirs.push(nd);
                    }
                }
            }
        }
        let mut seen_tdirs: std::collections::HashSet<String> =
            target_dirs.iter().cloned().collect();
        let mut frontier = target_dirs.clone();
        for _ in 0..2 {
            let mut next_frontier = Vec::new();
            for cur_dir in frontier {
                let dep_meta = read_pkg_toml_cached(&cur_dir, sources, toml_cache);
                if dep_meta.has_workspace && cur_dir != host_dir {
                    continue;
                }
                for rel in dep_meta.dep_rel_paths.values() {
                    if let Some(nd) = normalize_manifest_rel_dir(&cur_dir, rel)
                        && seen_tdirs.insert(nd.clone())
                    {
                        target_dirs.push(nd.clone());
                        next_frontier.push(nd);
                    }
                }
            }
            if next_frontier.is_empty() {
                break;
            }
            frontier = next_frontier;
        }
        for tdir in target_dirs {
            let entry = inherited_patches.entry(tdir).or_default();
            for ((src_kind, pkg), pdir) in &norm_patches {
                match entry.entry((src_kind.clone(), pkg.clone())) {
                    std::collections::hash_map::Entry::Vacant(v) => {
                        v.insert(Some(pdir.clone()));
                    }
                    std::collections::hash_map::Entry::Occupied(mut o) => {
                        if o.get().as_deref() != Some(pdir.as_str()) {
                            o.insert(None);
                        }
                    }
                }
            }
        }
    }
    inherited_patches
}

fn propagate_host_patches_to_pkgs(
    sources: Sources<'_>,
    toml_cache: &mut HashMap<String, ParsedCargoToml>,
    resolved_pkgs: &mut [(String, Vec<String>, ParsedCargoToml)],
) {
    let inherited_patches = collect_inherited_host_patches(sources, toml_cache, resolved_pkgs);
    for (prefix, _, meta) in resolved_pkgs {
        if !meta.has_toml {
            continue;
        }
        let Some(pkg_patches) = inherited_patches.get(prefix) else {
            continue;
        };
        let dep_names: Vec<String> = meta.dep_crates.keys().cloned().collect();
        let mut changed = false;
        for dep in dep_names {
            let target_pkg = meta
                .dep_aliases
                .get(&dep)
                .cloned()
                .unwrap_or_else(|| dep.clone());
            if meta.dep_path_dirs.contains_key(&dep) || meta.dep_path_dirs.contains_key(&target_pkg)
            {
                continue;
            }
            let dep_src = meta
                .dep_sources
                .get(&dep)
                .cloned()
                .unwrap_or(DepSource::CratesIo);
            if let Some(Some(pdir)) = pkg_patches
                .get(&(dep_src.clone(), target_pkg.clone()))
                .or_else(|| pkg_patches.get(&(dep_src, dep.clone())))
            {
                meta.dep_path_dirs.insert(target_pkg, pdir.clone());
                meta.dep_path_dirs.insert(dep, pdir.clone());
                changed = true;
            }
        }
        if changed {
            meta.dep_registry_only.clear();
            let all_deps: Vec<String> = meta.dep_crates.keys().cloned().collect();
            for dep in all_deps {
                let target_pkg = meta
                    .dep_aliases
                    .get(&dep)
                    .cloned()
                    .unwrap_or_else(|| dep.clone());
                let has_path = meta.dep_path_dirs.contains_key(&dep)
                    || meta.dep_path_dirs.contains_key(&target_pkg);
                if !has_path {
                    meta.dep_registry_only.insert(dep, true);
                    meta.dep_registry_only.insert(target_pkg, true);
                }
            }
        }
    }
}

impl CargoLayout {
    fn discover(
        files: &[String],
        sources: Sources<'_>,
        sidecars: CountedSlice<'_, RustFileSidecar>,
        declared_mod_links: &[DeclaredModLink],
    ) -> Self {
        let mut toml_cache: HashMap<String, ParsedCargoToml> = HashMap::new();
        let mut resolved_pkgs: Vec<(String, Vec<String>, ParsedCargoToml)> =
            Vec::with_capacity(files.len());
        let mut pkg_has_lib: HashMap<String, bool> = HashMap::new();

        for path in files {
            let (prefix, rel_comps, meta) =
                find_pkg_prefix_for_file(path, sources, &mut toml_cache);
            if rel_comps == ["src", "lib.rs"] || rel_comps == ["lib.rs"] {
                pkg_has_lib.insert(prefix.clone(), true);
            }
            resolved_pkgs.push((prefix, rel_comps, meta));
        }

        propagate_host_patches_to_pkgs(sources, &mut toml_cache, &mut resolved_pkgs);
        strip_synthetic_common_dir(&mut resolved_pkgs, &mut pkg_has_lib);

        let mut unit_to_id: HashMap<(String, UnitKey), usize> = HashMap::new();
        let mut crates: Vec<CrateMeta> = Vec::new();
        let mut lib_by_pkg_dir: CountedMap<String, usize> = CountedMap::new();
        let mut lib_by_ws_ident: CountedMap<(String, String), Option<usize>> = CountedMap::new();
        let mut lib_by_no_ws_ident_unique: CountedMap<String, Option<usize>> = CountedMap::new();
        let mut lib_by_ident_unique: CountedMap<String, Option<usize>> = CountedMap::new();
        let mut file_crate: Vec<usize> = Vec::with_capacity(files.len());
        let mut file_mod_path: Vec<Vec<String>> = Vec::with_capacity(files.len());
        let mut file_unit_keys: Vec<UnitKey> = Vec::with_capacity(files.len());
        let mut is_unit_root: Vec<bool> = Vec::with_capacity(files.len());

        for (prefix, rel_comps, meta) in resolved_pkgs {
            let has_lib = pkg_has_lib.get(&prefix).copied().unwrap_or(false);
            let cls = classify_rel_components(&rel_comps, has_lib, meta.has_toml);
            let unit_key = cls.unit.unwrap_or(UnitKey::Lib);
            let fallback_ident = prefix
                .rsplit('/')
                .next()
                .filter(|s| !s.is_empty())
                .unwrap_or("crate")
                .to_owned();
            let base_ident = meta
                .pkg_name
                .clone()
                .unwrap_or(fallback_ident)
                .replace('-', "_");
            let ws_root = meta.ws_root.clone();

            let cid = if let Some(&existing) = unit_to_id.get(&(prefix.clone(), unit_key.clone())) {
                existing
            } else {
                let id = crates.len();
                let (crate_meta, lib_ident) =
                    build_unit_crate_meta(&unit_key, &prefix, base_ident, has_lib, meta);
                if let Some(ident) = lib_ident {
                    lib_by_pkg_dir.entry(prefix.clone()).or_insert(id);
                    if let Some(ws) = ws_root {
                        record_unique_lib(&mut lib_by_ws_ident, (ws, ident.clone()), id);
                    } else {
                        record_unique_lib(&mut lib_by_no_ws_ident_unique, ident.clone(), id);
                    }
                    record_unique_lib(&mut lib_by_ident_unique, ident, id);
                }
                crates.push(crate_meta);
                unit_to_id.insert((prefix, unit_key.clone()), id);
                id
            };
            file_crate.push(cid);
            file_mod_path.push(cls.initial_mod_path);
            file_unit_keys.push(unit_key);
            is_unit_root.push(cls.is_root);
        }

        let (file_unit_mods, is_declared_mount) = propagate_declared_mod_ownership(
            declared_mod_links,
            &file_unit_keys,
            &is_unit_root,
            &mut file_crate,
            &mut file_mod_path,
        );
        let exact_crate_mods =
            build_exact_crate_mods(&file_unit_mods, &is_declared_mount, sidecars);

        let ambiguous_mod_names = collect_ambiguous_mod_names(sidecars, declared_mod_links);

        Self {
            file_crate: CountedVec::from_vec(file_crate),
            crates: CountedVec::from_vec(crates),
            file_mod_path: CountedVec::from_vec(file_mod_path),
            file_unit_mods,
            exact_crate_mods,
            lib_by_pkg_dir,
            lib_by_ws_ident,
            lib_by_no_ws_ident_unique,
            lib_by_ident_unique,
            ambiguous_mod_names,
        }
    }

    fn loc_full_mod_path(&self, loc: &ModLoc) -> Vec<String> {
        let base = self.file_unit_mods[loc.file_idx]
            .iter()
            .find(|(cid, _)| *cid == loc.cid)
            .map_or(&self.file_mod_path[loc.file_idx], |(_, p)| p);
        let mut full = base.clone();
        full.extend(loc.inline_mod.iter().cloned());
        full
    }

    fn dep_crate_for_ident(&self, src_cid: usize, ident: &str) -> Option<usize> {
        let src_meta = &self.crates[src_cid];
        let resolved_ident = src_meta
            .dep_aliases
            .get(ident)
            .map_or(ident, String::as_str);
        let allowed = !src_meta.has_cargo_toml
            || src_meta.dep_crates.contains_key(resolved_ident)
            || src_meta.crate_ident == resolved_ident;
        if !allowed {
            return None;
        }
        if let Some(target_dir) = src_meta
            .dep_path_dirs
            .get(resolved_ident)
            .or_else(|| src_meta.dep_path_dirs.get(ident))
        {
            return self.lib_by_pkg_dir.get(target_dir).copied();
        }
        if src_meta
            .dep_registry_only
            .get(resolved_ident)
            .copied()
            .unwrap_or(false)
            || src_meta
                .dep_registry_only
                .get(ident)
                .copied()
                .unwrap_or(false)
        {
            return None;
        }
        if src_meta.has_cargo_toml && src_meta.ws_root.is_some() {
            return None;
        }
        if let Some(ws) = &src_meta.ws_root {
            if let Some(opt_cid) = self
                .lib_by_ws_ident
                .get(&(ws.clone(), resolved_ident.to_owned()))
            {
                return *opt_cid;
            }
            return self
                .lib_by_no_ws_ident_unique
                .get(resolved_ident)
                .and_then(|opt| *opt);
        }
        self.lib_by_ident_unique
            .get(resolved_ident)
            .and_then(|opt| *opt)
    }

    fn longest_mod_match(
        &self,
        start_cid: usize,
        base: &[String],
        segs: &[AstPathSeg],
        start_at: usize,
        max_consume: usize,
        ctx: &ReexportCtx<'_>,
    ) -> Option<(ModLoc, usize)> {
        let mut cur_cid = start_cid;
        let mut cur_mod = base.to_vec();
        let mut cur_loc = self
            .exact_crate_mods
            .get(&(cur_cid, cur_mod.clone()))
            .cloned();
        let mut best: Option<(ModLoc, usize)> = None;

        for (offset, seg) in segs.iter().skip(start_at).take(max_consume).enumerate() {
            inc_link_work_steps(1);
            let Some(name) = seg.is_ident_without_generics() else {
                break;
            };
            let mut next_mod = cur_mod.clone();
            next_mod.push(name.to_owned());
            if let Some(ploc) = cur_loc.as_ref()
                && self.ambiguous_mod_names.contains_key(&(
                    ploc.file_idx,
                    ploc.inline_mod.clone(),
                    name.to_owned(),
                ))
            {
                break;
            }
            if let Some(loc) = self.exact_crate_mods.get(&(cur_cid, next_mod.clone())) {
                cur_mod = next_mod;
                cur_loc = Some(loc.clone());
                best = Some((loc.clone(), offset + 1));
                continue;
            }
            if let Some(ploc) = cur_loc.as_ref() {
                let mid = (ploc.file_idx, ploc.inline_mod.clone());
                let reexport_mod = match ctx.reexports.get(&mid).and_then(|m| m.get(name)) {
                    Some(UseBinding::Module(next_loc)) => Some(next_loc.clone()),
                    Some(_) => None,
                    None => match lookup_glob_export(&mid, name, ctx) {
                        Some(GlobHit::Reexport(UseBinding::Module(next_loc))) => Some(next_loc),
                        _ => None,
                    },
                };
                if let Some(next_loc) = reexport_mod {
                    cur_cid = next_loc.cid;
                    cur_mod = self.loc_full_mod_path(&next_loc);
                    cur_loc = Some(next_loc.clone());
                    best = Some((next_loc, offset + 1));
                    continue;
                }
            }
            break;
        }
        best
    }
}

#[derive(Debug, Clone)]
enum UseBinding {
    Module(ModLoc),
    Item { loc: ModLoc, item_segs: Vec<String> },
    External,
    LocalShadow,
}

#[derive(Debug, Clone)]
enum GlobHit {
    DirectDef(ModLoc),
    Reexport(UseBinding),
    Ambiguous,
}

#[derive(Debug, Clone)]
enum ReexportOutcome {
    Resolved(ModLoc, Vec<String>),
    Unresolved,
}

type ReexportMap = CountedMap<ModId, CountedMap<String, UseBinding>>;
type GlobEdgeMap = CountedMap<ModId, CountedVec<ModLoc>>;
type GlobMemoMap = RefCell<HashMap<ModId, HashMap<String, GlobHit>>>;

struct ModResolution {
    loc: ModLoc,
    tail: Vec<String>,
    module_path: Option<String>,
}

struct DeclaredModLink {
    parent_idx: usize,
    child_idx: usize,
    mod_name: String,
    inline_parents: Vec<String>,
}

struct ReexportCtx<'a> {
    sidecars: CountedSlice<'a, RustFileSidecar>,
    reexports: &'a ReexportMap,
    pub_glob_edges: &'a GlobEdgeMap,
    glob_memo: &'a GlobMemoMap,
}

#[derive(Debug, Clone)]
struct InherentCandidate {
    impl_file: usize,
    impl_inline_mod: Vec<String>,
    self_kind: SelfParamKind,
    vis: ItemVis,
    is_constrained: bool,
}

#[derive(Debug, Clone)]
enum InherentMethodEntry {
    UniqueUnconstrained(InherentCandidate),
    ConcreteList(Vec<(Vec<ResolvedTypeArg>, InherentCandidate)>),
    Ambiguous,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum TraitCandidateKind {
    ByValue,
    SharedRef,
    MutRef,
    EarlyRefStep,
    Poison,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
struct TraitCandMask(u8);

impl TraitCandMask {
    const BY_VALUE: u8 = 1;
    const SHARED_REF: u8 = 2;
    const MUT_REF: u8 = 4;
    const EARLY_REF_STEP: u8 = 8;
    const POISON: u8 = 16;

    fn from_kind(kind: TraitCandidateKind) -> Self {
        match kind {
            TraitCandidateKind::ByValue => Self(Self::BY_VALUE),
            TraitCandidateKind::SharedRef => Self(Self::SHARED_REF),
            TraitCandidateKind::MutRef => Self(Self::MUT_REF),
            TraitCandidateKind::EarlyRefStep => Self(Self::EARLY_REF_STEP),
            TraitCandidateKind::Poison => Self(Self::POISON),
        }
    }

    fn merge(&mut self, other: Self) {
        self.0 |= other.0;
    }

    fn has(self, bit: u8) -> bool {
        (self.0 & bit) != 0
    }
}

#[derive(Debug, Clone)]
enum ConcreteTraitImplEntry {
    Unique {
        impl_file: usize,
        overridden_methods: HashMap<String, SelfParamKind>,
    },
    Ambiguous,
}

type LocalSelfMethodKey = (usize, Vec<String>, Vec<AstPathSeg>, String);
type TypedStructFieldEntry = Option<(usize, ScopedTypeRef, SurfaceRefForm)>;

fn collect_ambiguous_mod_names(
    sidecars: CountedSlice<'_, RustFileSidecar>,
    declared_mod_links: &[DeclaredModLink],
) -> CountedMap<(usize, Vec<String>, String), bool> {
    let mut declared_child_mods: HashMap<(usize, Vec<String>, String), bool> = HashMap::new();
    for link in declared_mod_links {
        declared_child_mods.insert(
            (
                link.parent_idx,
                link.inline_parents.clone(),
                link.mod_name.clone(),
            ),
            true,
        );
    }
    for (idx, sc) in sidecars.iter().enumerate() {
        for inline in &sc.inline_modules {
            if !inline.is_empty() {
                let parent_inline: Vec<String> =
                    inline.iter().take(inline.len() - 1).cloned().collect();
                let leaf = &inline[inline.len() - 1];
                declared_child_mods.insert((idx, parent_inline, leaf.clone()), true);
            }
        }
    }
    let mut ambiguous_mod_names: CountedMap<(usize, Vec<String>, String), bool> = CountedMap::new();
    for (idx, sc) in sidecars.iter().enumerate() {
        for uf in &sc.use_facts {
            if !uf.is_glob
                && !uf.is_local_mod_shadow
                && !uf.is_anon_trait
                && uf.scope.block_ids.is_empty()
                && let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty())
                && declared_child_mods.contains_key(&(
                    idx,
                    uf.scope.inline_mods.clone(),
                    local.clone(),
                ))
            {
                ambiguous_mod_names
                    .insert((idx, uf.scope.inline_mods.clone(), local.clone()), true);
            }
        }
    }
    ambiguous_mod_names
}

struct LinkTables<'a> {
    layout: &'a CargoLayout,
    sidecars: CountedSlice<'a, RustFileSidecar>,
    inherent_methods: &'a CountedMap<(TypeKey, String), InherentMethodEntry>,
    local_self_methods: &'a CountedMap<LocalSelfMethodKey, InherentMethodEntry>,
    trait_methods: &'a CountedMap<(TypeKey, String), usize>,
    concrete_trait_impls: &'a CountedMap<(TypeKey, TypeKey), ConcreteTraitImplEntry>,
    type_trait_candidates: &'a CountedMap<(TypeKey, String), TraitCandMask>,
    blanket_methods_by_crate: CountedSlice<'a, CountedMap<String, TraitCandMask>>,
    poisoned_types: &'a CountedMap<TypeKey, bool>,
    types_with_unknown_ext_trait: &'a CountedMap<TypeKey, CountedVec<String>>,
    unknown_ext_blanket_crates: &'a CountedMap<usize, bool>,
    trait_has_unkeyed_override: &'a CountedMap<(TypeKey, String), bool>,
    type_defs_unique_in_crate: &'a CountedMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: &'a CountedMap<(usize, String), Option<ModLoc>>,
    crate_macro_defs: &'a CountedMap<(usize, String), bool>,
    scoped_use_bindings: CountedSlice<'a, CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: &'a ReexportMap,
    pub_glob_edges: &'a GlobEdgeMap,
    glob_memo: &'a GlobMemoMap,
    local_mod_globs: CountedSlice<'a, CountedVec<(LexicalScope, ModLoc)>>,
    block_mod_globs: CountedSlice<'a, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    local_enum_globs: CountedSlice<'a, CountedVec<(LexicalScope, ModLoc, String)>>,
    external_globs: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    external_trait_glob_scopes: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    external_trait_names: CountedSlice<'a, CountedMap<(LexicalScope, String), bool>>,
    external_trait_any_unknown: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    resolved_type_aliases: &'a CountedMap<TypeKey, Option<TypeKey>>,
}

fn segs_to_strings<'a>(iter: impl Iterator<Item = &'a AstPathSeg>) -> Vec<String> {
    iter.filter(|s| !matches!(s, AstPathSeg::ExternRoot))
        .map(|s| s.as_str().to_owned())
        .collect()
}

fn is_std_or_prelude_root(name: &str) -> bool {
    matches!(name, "std" | "core" | "alloc" | "proc_macro")
}

fn lookup_use_binding<'a>(
    scoped_bindings: CountedSlice<'a, CountedMap<(LexicalScope, String), UseBinding>>,
    file_idx: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<&'a UseBinding> {
    let map = scoped_bindings.get(file_idx)?;
    let mut cur_blocks = scope.block_ids.clone();
    loop {
        inc_link_work_steps(1);
        let key = LexicalScope {
            inline_mods: scope.inline_mods.clone(),
            block_ids: cur_blocks.clone(),
        };
        if let Some(hit) = map.get(&(key, name.to_owned())) {
            return Some(hit);
        }
        if cur_blocks.pop().is_none() {
            break;
        }
    }
    None
}

fn insert_glob_hit(map: &mut HashMap<String, GlobHit>, name: String, new_hit: GlobHit) {
    use std::collections::hash_map::Entry;
    inc_link_work_steps(1);
    match map.entry(name) {
        Entry::Vacant(v) => {
            v.insert(new_hit);
        }
        Entry::Occupied(mut o) => {
            let same = match (o.get(), &new_hit) {
                (GlobHit::DirectDef(a), GlobHit::DirectDef(b))
                | (
                    GlobHit::Reexport(UseBinding::Module(a)),
                    GlobHit::Reexport(UseBinding::Module(b)),
                ) => a == b,
                (
                    GlobHit::Reexport(UseBinding::Item {
                        loc: la,
                        item_segs: sa,
                    }),
                    GlobHit::Reexport(UseBinding::Item {
                        loc: lb,
                        item_segs: sb,
                    }),
                ) => la == lb && sa == sb,
                (
                    GlobHit::Reexport(UseBinding::External),
                    GlobHit::Reexport(UseBinding::External),
                ) => true,
                _ => false,
            };
            if !same {
                o.insert(GlobHit::Ambiguous);
            }
        }
    }
}

fn compute_glob_exports_for_mod(
    start_id: &ModId,
    ctx: &ReexportCtx<'_>,
) -> HashMap<String, GlobHit> {
    let mut out: HashMap<String, GlobHit> = HashMap::new();
    let mut visited: CountedMap<ModId, bool> = CountedMap::new();
    let mut queue: VecDeque<(ModLoc, usize)> = VecDeque::new();
    visited.insert(start_id.clone(), true);

    if let Some(edges) = ctx.pub_glob_edges.get(start_id) {
        for loc in edges {
            let mid = (loc.file_idx, loc.inline_mod.clone());
            if visited.insert(mid, true).is_none() {
                queue.push_back((loc.clone(), 1));
            }
        }
    }

    while let Some((loc, depth)) = queue.pop_front() {
        inc_link_work_steps(1);
        let sidecar = &ctx.sidecars[loc.file_idx];
        if let Some(defs) = sidecar.defs_by_inline_mod.get(&loc.inline_mod) {
            for name in defs {
                inc_link_work_steps(1);
                insert_glob_hit(&mut out, name.clone(), GlobHit::DirectDef(loc.clone()));
            }
        }
        let mid = (loc.file_idx, loc.inline_mod.clone());
        if let Some(exps) = ctx.reexports.get(&mid) {
            for (name, binding) in exps {
                insert_glob_hit(&mut out, name.clone(), GlobHit::Reexport(binding.clone()));
            }
        }
        if depth < MAX_REEXPORT_HOPS
            && let Some(next_edges) = ctx.pub_glob_edges.get(&mid)
        {
            for nloc in next_edges {
                let nmid = (nloc.file_idx, nloc.inline_mod.clone());
                if visited.insert(nmid, true).is_none() {
                    queue.push_back((nloc.clone(), depth + 1));
                }
            }
        }
    }
    out
}

fn lookup_glob_export(mod_id: &ModId, name: &str, ctx: &ReexportCtx<'_>) -> Option<GlobHit> {
    if !ctx.pub_glob_edges.contains_key(mod_id) {
        return None;
    }
    if let Some(cached_map) = ctx.glob_memo.borrow().get(mod_id) {
        return cached_map.get(name).cloned();
    }
    let built = compute_glob_exports_for_mod(mod_id, ctx);
    let hit = built.get(name).cloned();
    ctx.glob_memo.borrow_mut().insert(mod_id.clone(), built);
    hit
}

fn active_type_def_kind(
    sc: &RustFileSidecar,
    inline_mod: &[String],
    name: &str,
) -> Option<TypeDefKind> {
    let key = (inline_mod.to_vec(), name.to_owned());
    if sc.duplicate_type_defs.contains_key(&key) {
        return None;
    }
    sc.type_defs.get(&key).copied()
}

fn active_value_def_kind(
    sc: &RustFileSidecar,
    inline_mod: &[String],
    name: &str,
) -> Option<ValueDefKind> {
    let key = (inline_mod.to_vec(), name.to_owned());
    if sc.duplicate_value_defs.contains_key(&key) {
        return None;
    }
    sc.value_defs.get(&key).copied()
}

fn mod_loc_defines(sidecars: CountedSlice<'_, RustFileSidecar>, loc: &ModLoc, name: &str) -> bool {
    let sc = &sidecars[loc.file_idx];
    active_type_def_kind(sc, &loc.inline_mod, name).is_some()
        || active_value_def_kind(sc, &loc.inline_mod, name).is_some()
}

fn step_reexport_binding(
    binding: &UseBinding,
    cur_loc: &mut ModLoc,
    cur_segs: &mut Vec<String>,
) -> Option<ReexportOutcome> {
    match binding {
        UseBinding::External | UseBinding::LocalShadow => Some(ReexportOutcome::Unresolved),
        UseBinding::Module(next_loc) => {
            if cur_segs.len() <= 1 {
                Some(ReexportOutcome::Resolved(next_loc.clone(), Vec::new()))
            } else {
                *cur_loc = next_loc.clone();
                cur_segs.remove(0);
                None
            }
        }
        UseBinding::Item {
            loc: next_loc,
            item_segs: target_segs,
        } => {
            if target_segs.is_empty() {
                return Some(ReexportOutcome::Unresolved);
            }
            *cur_loc = next_loc.clone();
            let mut next_segs = target_segs.clone();
            next_segs.extend(cur_segs.iter().skip(1).cloned());
            *cur_segs = next_segs;
            None
        }
    }
}

fn follow_reexport_segs(
    start_loc: &ModLoc,
    item_segs: &[String],
    ctx: &ReexportCtx<'_>,
) -> ReexportOutcome {
    if item_segs.is_empty() {
        return ReexportOutcome::Resolved(start_loc.clone(), Vec::new());
    }
    let mut cur_loc = start_loc.clone();
    let mut cur_segs = item_segs.to_vec();
    let mut seen: HashMap<(usize, Vec<String>, Vec<String>), bool> = HashMap::new();

    for _ in 0..MAX_REEXPORT_HOPS {
        inc_link_work_steps(1);
        let state_key = (
            cur_loc.file_idx,
            cur_loc.inline_mod.clone(),
            cur_segs.clone(),
        );
        if seen.insert(state_key, true).is_some() {
            return ReexportOutcome::Unresolved;
        }
        let Some(head_name) = cur_segs.first() else {
            return ReexportOutcome::Unresolved;
        };
        if mod_loc_defines(ctx.sidecars, &cur_loc, head_name) {
            return ReexportOutcome::Resolved(cur_loc, cur_segs);
        }
        let mod_id = (cur_loc.file_idx, cur_loc.inline_mod.clone());
        if let Some(binding) = ctx.reexports.get(&mod_id).and_then(|m| m.get(head_name)) {
            if let Some(done) = step_reexport_binding(binding, &mut cur_loc, &mut cur_segs) {
                return done;
            }
            continue;
        }
        if let Some(glob_hit) = lookup_glob_export(&mod_id, head_name, ctx) {
            match glob_hit {
                GlobHit::DirectDef(def_loc) => {
                    return ReexportOutcome::Resolved(def_loc, cur_segs);
                }
                GlobHit::Reexport(binding) => {
                    if let Some(done) = step_reexport_binding(&binding, &mut cur_loc, &mut cur_segs)
                    {
                        return done;
                    }
                    continue;
                }
                GlobHit::Ambiguous => return ReexportOutcome::Unresolved,
            }
        }
        return ReexportOutcome::Unresolved;
    }

    ReexportOutcome::Unresolved
}

fn follow_use_binding_chain(binding: UseBinding, ctx: &ReexportCtx<'_>) -> UseBinding {
    match binding {
        UseBinding::External => UseBinding::External,
        UseBinding::LocalShadow => UseBinding::LocalShadow,
        UseBinding::Module(mut loc) => {
            let mut seen: HashMap<(usize, Vec<String>), bool> = HashMap::new();
            for _ in 0..MAX_REEXPORT_HOPS {
                inc_link_work_steps(1);
                let mid = (loc.file_idx, loc.inline_mod.clone());
                if seen.insert(mid.clone(), true).is_some() {
                    break;
                }
                let Some(leaf) = loc.inline_mod.last() else {
                    break;
                };
                if let Some(UseBinding::Module(next_loc)) =
                    ctx.reexports.get(&mid).and_then(|m| m.get(leaf))
                    && next_loc != &loc
                {
                    loc = next_loc.clone();
                    continue;
                }
                break;
            }
            UseBinding::Module(loc)
        }
        UseBinding::Item { loc, item_segs } => match follow_reexport_segs(&loc, &item_segs, ctx) {
            ReexportOutcome::Resolved(final_loc, final_segs) => {
                if final_segs.is_empty() {
                    UseBinding::Module(final_loc)
                } else {
                    UseBinding::Item {
                        loc: final_loc,
                        item_segs: final_segs,
                    }
                }
            }
            ReexportOutcome::Unresolved => UseBinding::External,
        },
    }
}

fn resolve_extern_root_prefix(
    layout: &CargoLayout,
    src_cid: usize,
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    if max_mod_end < 2 {
        return None;
    }
    let head = segs
        .get(1)
        .and_then(AstPathSeg::is_ident_without_generics)?;
    if is_std_or_prelude_root(head) {
        return None;
    }
    let dep_cid = layout.dep_crate_for_ident(src_cid, head)?;
    if let Some((loc, extra)) =
        layout.longest_mod_match(dep_cid, &[], segs, 2, max_mod_end - 2, ctx)
    {
        let consumed = 2 + extra;
        return Some(ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    layout
        .exact_crate_mods
        .get(&(dep_cid, Vec::new()))
        .cloned()
        .map(|loc| ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(2)),
            module_path: Some(head.to_owned()),
        })
}

fn resolve_crate_prefix_segs(
    layout: &CargoLayout,
    src_cid: usize,
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    if let Some((loc, extra)) =
        layout.longest_mod_match(src_cid, &[], segs, 1, max_mod_end - 1, ctx)
    {
        let consumed = 1 + extra;
        return Some(ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    layout
        .exact_crate_mods
        .get(&(src_cid, Vec::new()))
        .cloned()
        .map(|loc| ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(1)),
            module_path: Some("crate".to_owned()),
        })
}

fn resolve_self_super_prefix_segs(
    layout: &CargoLayout,
    src_cid: usize,
    src_base_mod: &[String],
    inline_scope: &[String],
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    let mut cur_mod = src_base_mod.to_vec();
    cur_mod.extend(inline_scope.iter().cloned());
    let mut kw_end = 0usize;
    for seg in segs.iter().take(max_mod_end) {
        match seg {
            AstPathSeg::SelfKw => kw_end += 1,
            AstPathSeg::SuperKw => {
                cur_mod.pop()?;
                kw_end += 1;
            }
            _ => break,
        }
    }
    if kw_end == 0 {
        return None;
    }
    if let Some((loc, extra)) =
        layout.longest_mod_match(src_cid, &cur_mod, segs, kw_end, max_mod_end - kw_end, ctx)
    {
        let consumed = kw_end + extra;
        return Some(ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    layout
        .exact_crate_mods
        .get(&(src_cid, cur_mod))
        .cloned()
        .map(|loc| ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(kw_end)),
            module_path: Some(segs_join_dot_prefix(segs, kw_end)),
        })
}

fn resolve_ident_prefix_segs(
    layout: &CargoLayout,
    src_cid: usize,
    src_base_mod: &[String],
    inline_scope: &[String],
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    let head = segs.first().map_or("", AstPathSeg::as_str);
    if is_std_or_prelude_root(head) {
        return None;
    }
    let mut rel_base = src_base_mod.to_vec();
    rel_base.extend(inline_scope.iter().cloned());
    if let Some((loc, consumed)) =
        layout.longest_mod_match(src_cid, &rel_base, segs, 0, max_mod_end, ctx)
    {
        return Some(ModResolution {
            loc,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    if let Some(dep_cid) = layout.dep_crate_for_ident(src_cid, head) {
        if let Some((loc, extra)) =
            layout.longest_mod_match(dep_cid, &[], segs, 1, max_mod_end - 1, ctx)
        {
            let consumed = 1 + extra;
            return Some(ModResolution {
                loc,
                tail: segs_to_strings(segs.iter().skip(consumed)),
                module_path: Some(segs_join_dot_prefix(segs, consumed)),
            });
        }
        if let Some(dep_root) = layout.exact_crate_mods.get(&(dep_cid, Vec::new())) {
            return Some(ModResolution {
                loc: dep_root.clone(),
                tail: segs_to_strings(segs.iter().skip(1)),
                module_path: Some(head.to_owned()),
            });
        }
    }
    None
}

fn resolve_module_segs_in_unit(
    layout: &CargoLayout,
    src_cid: usize,
    src_base_mod: &[String],
    inline_scope: &[String],
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    match segs.first()? {
        AstPathSeg::ExternRoot => {
            resolve_extern_root_prefix(layout, src_cid, segs, max_mod_end, ctx)
        }
        AstPathSeg::Crate => resolve_crate_prefix_segs(layout, src_cid, segs, max_mod_end, ctx),
        AstPathSeg::SelfKw | AstPathSeg::SuperKw => resolve_self_super_prefix_segs(
            layout,
            src_cid,
            src_base_mod,
            inline_scope,
            segs,
            max_mod_end,
            ctx,
        ),
        AstPathSeg::Ident {
            has_generics: false,
            ..
        } => resolve_ident_prefix_segs(
            layout,
            src_cid,
            src_base_mod,
            inline_scope,
            segs,
            max_mod_end,
            ctx,
        ),
        AstPathSeg::Ident {
            has_generics: true, ..
        } => None,
    }
}

fn resolve_module_segs(
    layout: &CargoLayout,
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    require_item_tail: bool,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    if segs.is_empty() {
        return None;
    }
    let max_mod_end = if require_item_tail {
        segs.len().saturating_sub(1).min(MAX_RUST_PATH_SEGMENTS)
    } else {
        segs.len().min(MAX_RUST_PATH_SEGMENTS)
    };
    if max_mod_end == 0 {
        return None;
    }
    let mounts = &layout.file_unit_mods[src_idx];
    if mounts.len() <= 1 {
        return resolve_module_segs_in_unit(
            layout,
            layout.file_crate[src_idx],
            &layout.file_mod_path[src_idx],
            inline_scope,
            segs,
            max_mod_end,
            ctx,
        );
    }
    let mut chosen: Option<ModResolution> = None;
    for (cid, base_mod) in mounts {
        let Some(res) = resolve_module_segs_in_unit(
            layout,
            *cid,
            base_mod,
            inline_scope,
            segs,
            max_mod_end,
            ctx,
        ) else {
            continue;
        };
        if let Some(prev) = chosen.as_ref() {
            if prev.loc.file_idx != res.loc.file_idx || prev.tail != res.tail {
                return None;
            }
        } else {
            chosen = Some(res);
        }
    }
    chosen
}

fn segs_join_dot_prefix(segs: &[AstPathSeg], count: usize) -> String {
    let mut out = String::new();
    for seg in segs.iter().take(count) {
        if matches!(seg, AstPathSeg::ExternRoot) {
            continue;
        }
        if !out.is_empty() {
            out.push('.');
        }
        out.push_str(seg.as_str());
    }
    out
}

fn combine_cfg_predicates(outer: Option<&str>, inner: Option<&str>) -> Option<String> {
    match (
        outer.filter(|s| !s.is_empty()),
        inner.filter(|s| !s.is_empty()),
    ) {
        (None, None) => None,
        (Some(o), None) => Some(o.to_owned()),
        (None, Some(i)) => Some(i.to_owned()),
        (Some(o), Some(i)) => {
            if o == i || i.split(" && ").any(|part| part.trim() == o) {
                Some(i.to_owned())
            } else if o.split(" && ").any(|part| part.trim() == i) {
                Some(o.to_owned())
            } else {
                Some(format!("{o} && {i}"))
            }
        }
    }
}

fn join_norm_rel(base: &str, rel: &str) -> String {
    let mut parts: Vec<&str> = base.split('/').filter(|s| !s.is_empty()).collect();
    let rel_norm = rel.replace('\\', "/");
    for seg in rel_norm.split('/') {
        match seg {
            "" | "." => {}
            ".." => {
                parts.pop();
            }
            other => parts.push(other),
        }
    }
    parts.join("/")
}

struct ModCfgEdge {
    parent_idx: usize,
    child_idx: usize,
    edge_cfg: Option<String>,
    edge_test: bool,
    mod_name: String,
    inline_parents: Vec<String>,
}

fn collect_module_cfg_edges(files: &[String], results: &[ParseResult]) -> Vec<ModCfgEdge> {
    let norm_files: Vec<String> = files.iter().map(|f| f.replace('\\', "/")).collect();
    let path_to_idx: HashMap<&str, usize> = norm_files
        .iter()
        .enumerate()
        .map(|(i, p)| (p.as_str(), i))
        .collect();

    let mut edges: Vec<ModCfgEdge> = Vec::new();
    for (parent_idx, result) in results.iter().enumerate() {
        let norm = norm_files[parent_idx].as_str();
        let (parent_dir, parent_file) = norm.rsplit_once('/').unwrap_or(("", norm));
        let parent_stem = parent_file.strip_suffix(".rs").unwrap_or(parent_file);
        let is_dir_owner = matches!(parent_file, "lib.rs" | "main.rs" | "mod.rs")
            || matches!(parent_dir, "bin" | "tests" | "examples" | "benches")
            || parent_dir.ends_with("/bin")
            || parent_dir.ends_with("/tests")
            || parent_dir.ends_with("/examples")
            || parent_dir.ends_with("/benches");
        let base_dir = if is_dir_owner {
            parent_dir.to_owned()
        } else if parent_dir.is_empty() {
            parent_stem.to_owned()
        } else {
            format!("{parent_dir}/{parent_stem}")
        };

        for sym in &result.symbols {
            if sym.symbol_type != SymbolType::Module
                || sym.metadata.get("is_inline") != Some(&Value::Bool(false))
            {
                continue;
            }
            let clean_mod_name = strip_raw_ident(&sym.name);
            let mut mod_dir = base_dir.clone();
            let mut inline_parents = Vec::new();
            if let Some(parents) = sym
                .metadata
                .get("inline_mod_parents")
                .and_then(Value::as_array)
            {
                for p in parents.iter().filter_map(Value::as_str) {
                    if !p.is_empty() {
                        let cp = strip_raw_ident(p);
                        inline_parents.push(cp.to_owned());
                        mod_dir = join_norm_rel(&mod_dir, cp);
                    }
                }
            }
            let child_idx =
                if let Some(custom) = sym.metadata.get("mod_path").and_then(Value::as_str) {
                    let cand_mod = join_norm_rel(&mod_dir, custom);
                    let cand_parent = join_norm_rel(parent_dir, custom);
                    path_to_idx
                        .get(cand_mod.as_str())
                        .or_else(|| path_to_idx.get(cand_parent.as_str()))
                        .copied()
                } else {
                    let rs_path = join_norm_rel(&mod_dir, &format!("{clean_mod_name}.rs"));
                    let mod_rs_path = join_norm_rel(&mod_dir, &format!("{clean_mod_name}/mod.rs"));
                    path_to_idx
                        .get(rs_path.as_str())
                        .or_else(|| path_to_idx.get(mod_rs_path.as_str()))
                        .copied()
                };
            let Some(child_idx) = child_idx.filter(|&c| c != parent_idx) else {
                continue;
            };
            let edge_cfg = sym
                .metadata
                .get("cfg")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .map(str::to_owned);
            let edge_test = sym.metadata.get("is_test") == Some(&Value::Bool(true));
            edges.push(ModCfgEdge {
                parent_idx,
                child_idx,
                edge_cfg,
                edge_test,
                mod_name: clean_mod_name.to_owned(),
                inline_parents,
            });
        }
    }
    edges
}

fn stamp_file_cfg_metadata(result: &mut ParseResult, outer_cfg: Option<&str>, is_test: bool) {
    for sym in &mut result.symbols {
        if let Some(outer) = outer_cfg
            && let Some(merged) =
                combine_cfg_predicates(Some(outer), sym.metadata.get("cfg").and_then(Value::as_str))
        {
            sym.metadata
                .insert("cfg_gated".to_owned(), Value::Bool(true));
            sym.metadata.insert("cfg".to_owned(), Value::String(merged));
        }
        if is_test {
            sym.metadata.insert("is_test".to_owned(), Value::Bool(true));
        }
    }
    for rel in &mut result.relationships {
        if let Some(outer) = outer_cfg
            && let Some(merged) = combine_cfg_predicates(
                Some(outer),
                rel.annotations.get("cfg").and_then(Value::as_str),
            )
        {
            rel.annotations
                .insert("cfg_gated".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("cfg".to_owned(), Value::String(merged));
        }
        if is_test {
            rel.annotations
                .insert("is_test".to_owned(), Value::Bool(true));
        }
    }
}

fn propagate_out_of_file_module_cfgs(
    files: &[String],
    results: &mut [ParseResult],
) -> (Vec<Option<String>>, Vec<bool>, Vec<DeclaredModLink>) {
    let edges = collect_module_cfg_edges(files, results);
    let mut file_cfgs: Vec<Option<String>> = vec![None; files.len()];
    let mut file_is_test: Vec<bool> = vec![false; files.len()];
    for _ in 0..=files.len() {
        let mut changed = false;
        for edge in &edges {
            if let Some(eff) = combine_cfg_predicates(
                file_cfgs[edge.parent_idx].as_deref(),
                edge.edge_cfg.as_deref(),
            ) {
                let updated =
                    combine_cfg_predicates(Some(&eff), file_cfgs[edge.child_idx].as_deref());
                if file_cfgs[edge.child_idx] != updated {
                    file_cfgs[edge.child_idx] = updated;
                    changed = true;
                }
            }
            if (file_is_test[edge.parent_idx] || edge.edge_test) && !file_is_test[edge.child_idx] {
                file_is_test[edge.child_idx] = true;
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }

    for (idx, result) in results.iter_mut().enumerate() {
        let fcfg = file_cfgs[idx].as_deref();
        let ftest = file_is_test[idx];
        if fcfg.is_some() || ftest {
            stamp_file_cfg_metadata(result, fcfg, ftest);
        }
    }

    let declared_links = edges
        .into_iter()
        .map(|e| DeclaredModLink {
            parent_idx: e.parent_idx,
            child_idx: e.child_idx,
            mod_name: e.mod_name,
            inline_parents: e.inline_parents,
        })
        .collect();
    (file_cfgs, file_is_test, declared_links)
}

struct UseTables {
    scoped_use_bindings: CountedVec<CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_memo: GlobMemoMap,
    local_mod_globs: CountedVec<CountedVec<(LexicalScope, ModLoc)>>,
    block_mod_globs: CountedVec<CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    local_enum_globs: CountedVec<CountedVec<(LexicalScope, ModLoc, String)>>,
    external_globs: CountedVec<CountedMap<LexicalScope, bool>>,
    external_trait_glob_scopes: CountedVec<CountedMap<LexicalScope, bool>>,
    external_trait_names: CountedVec<CountedMap<(LexicalScope, String), bool>>,
    external_trait_any_unknown: CountedVec<CountedMap<LexicalScope, bool>>,
}

struct UsePassState {
    scoped_use_bindings: CountedVec<CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_seen: HashMap<(ModId, ModLoc), bool>,
    local_mod_globs: CountedVec<CountedVec<(LexicalScope, ModLoc)>>,
    local_glob_seen: Vec<HashMap<(LexicalScope, ModLoc), bool>>,
    pending_enum_globs: Vec<Vec<(LexicalScope, ModLoc, String)>>,
    external_globs: CountedVec<CountedMap<LexicalScope, bool>>,
    external_trait_scopes: CountedVec<CountedVec<(LexicalScope, Option<Vec<AstPathSeg>>)>>,
    pub_external_glob_mods: HashMap<ModId, bool>,
}

fn insert_use_binding_conflict_aware(
    map: &mut CountedMap<(LexicalScope, String), UseBinding>,
    key: (LexicalScope, String),
    binding: UseBinding,
) {
    if let Some(prev) = map.get(&key) {
        if !use_bindings_equal(prev, &binding) {
            map.insert(key, UseBinding::External);
        }
    } else {
        map.insert(key, binding);
    }
}

fn insert_reexport_conflict_aware(
    map: &mut CountedMap<String, UseBinding>,
    key: String,
    binding: UseBinding,
) {
    if let Some(prev) = map.get(&key) {
        if !use_bindings_equal(prev, &binding) {
            map.insert(key, UseBinding::External);
        }
    } else {
        map.insert(key, binding);
    }
}

fn seed_extern_crate_bindings(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    scoped_use_bindings: &mut CountedVec<CountedMap<(LexicalScope, String), UseBinding>>,
) {
    for (idx, sidecar) in sidecars.iter().enumerate() {
        let src_cid = layout.file_crate[idx];
        for (orig, alias) in &sidecar.extern_crate_facts {
            let binding = if orig == "self" {
                layout
                    .exact_crate_mods
                    .get(&(src_cid, Vec::new()))
                    .cloned()
                    .map_or(UseBinding::External, UseBinding::Module)
            } else if let Some(dep_cid) = layout.dep_crate_for_ident(src_cid, orig) {
                layout
                    .exact_crate_mods
                    .get(&(dep_cid, Vec::new()))
                    .cloned()
                    .map_or(UseBinding::External, UseBinding::Module)
            } else {
                UseBinding::External
            };
            scoped_use_bindings[idx].insert((LexicalScope::default(), alias.clone()), binding);
        }
    }
}

fn resolve_use_alias_prefix(
    idx: usize,
    uf: &AstUseFact,
    layout: &CargoLayout,
    empty_ctx: &ReexportCtx<'_>,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
) -> Option<UseBinding> {
    let AstPathSeg::Ident {
        name: head,
        has_generics: false,
        ..
    } = uf.segs.first()?
    else {
        return None;
    };
    if is_std_or_prelude_root(head) {
        return None;
    }
    let head_binding = lookup_use_binding(scoped_use_bindings, idx, &uf.scope, head)?.clone();
    match head_binding {
        UseBinding::Module(base_loc) => {
            if uf.segs.len() == 1 {
                return Some(UseBinding::Module(base_loc));
            }
            let base_mod = layout.loc_full_mod_path(&base_loc);
            if let Some((loc, consumed)) = layout.longest_mod_match(
                base_loc.cid,
                &base_mod,
                &uf.segs,
                1,
                uf.segs.len() - 1,
                empty_ctx,
            ) {
                let tail = segs_to_strings(uf.segs.iter().skip(1 + consumed));
                if tail.is_empty() {
                    Some(UseBinding::Module(loc))
                } else {
                    Some(UseBinding::Item {
                        loc,
                        item_segs: tail,
                    })
                }
            } else {
                Some(UseBinding::Item {
                    loc: base_loc,
                    item_segs: segs_to_strings(uf.segs.iter().skip(1)),
                })
            }
        }
        UseBinding::Item { loc, mut item_segs } => {
            item_segs.extend(segs_to_strings(uf.segs.iter().skip(1)));
            Some(UseBinding::Item { loc, item_segs })
        }
        UseBinding::External | UseBinding::LocalShadow => Some(UseBinding::External),
    }
}

fn register_glob_from_resolution(
    idx: usize,
    uf: &AstUseFact,
    resolved: Option<ModResolution>,
    alias_binding: Option<UseBinding>,
    state: &mut UsePassState,
) {
    if let Some(res) = resolved {
        if res.tail.is_empty() {
            if state.local_glob_seen[idx]
                .insert((uf.scope.clone(), res.loc.clone()), true)
                .is_none()
            {
                state.local_mod_globs[idx].push((uf.scope.clone(), res.loc.clone()));
            }
            if uf.is_pub && uf.scope.block_ids.is_empty() {
                let mid = (idx, uf.scope.inline_mods.clone());
                if state
                    .glob_seen
                    .insert((mid.clone(), res.loc.clone()), true)
                    .is_none()
                {
                    state.pub_glob_edges.entry(mid).or_default().push(res.loc);
                }
            }
        } else if res.tail.len() == 1 {
            state.pending_enum_globs[idx].push((uf.scope.clone(), res.loc, res.tail[0].clone()));
        }
        return;
    }
    if let Some(binding) = alias_binding {
        match binding {
            UseBinding::Module(loc) => {
                if state.local_glob_seen[idx]
                    .insert((uf.scope.clone(), loc.clone()), true)
                    .is_none()
                {
                    state.local_mod_globs[idx].push((uf.scope.clone(), loc.clone()));
                }
                if uf.is_pub && uf.scope.block_ids.is_empty() {
                    let mid = (idx, uf.scope.inline_mods.clone());
                    if state
                        .glob_seen
                        .insert((mid.clone(), loc.clone()), true)
                        .is_none()
                    {
                        state.pub_glob_edges.entry(mid).or_default().push(loc);
                    }
                }
            }
            UseBinding::Item { loc, item_segs } if item_segs.len() == 1 => {
                state.pending_enum_globs[idx].push((uf.scope.clone(), loc, item_segs[0].clone()));
            }
            _ => {
                state.external_globs[idx].insert(uf.scope.clone(), true);
                state.external_trait_scopes[idx].push((uf.scope.clone(), None));
                if uf.is_pub && uf.scope.block_ids.is_empty() {
                    state
                        .pub_external_glob_mods
                        .insert((idx, uf.scope.inline_mods.clone()), true);
                }
            }
        }
        return;
    }
    if !uf
        .segs
        .first()
        .is_some_and(|s| is_std_or_prelude_root(s.as_str()))
    {
        state.external_globs[idx].insert(uf.scope.clone(), true);
        state.external_trait_scopes[idx].push((uf.scope.clone(), None));
        if uf.is_pub && uf.scope.block_ids.is_empty() {
            state
                .pub_external_glob_mods
                .insert((idx, uf.scope.inline_mods.clone()), true);
        }
    }
}

fn is_known_external_non_trait_path(segs: &[AstPathSeg]) -> bool {
    let first = segs.first().map_or("", AstPathSeg::as_str);
    let last = segs.last().map_or("", AstPathSeg::as_str);
    if matches!(first, "std" | "core" | "alloc") {
        return matches!(
            last,
            "Vec"
                | "String"
                | "Box"
                | "Arc"
                | "Rc"
                | "Weak"
                | "Cell"
                | "RefCell"
                | "Mutex"
                | "RwLock"
                | "HashMap"
                | "HashSet"
                | "BTreeMap"
                | "BTreeSet"
                | "VecDeque"
                | "LinkedList"
                | "BinaryHeap"
                | "Path"
                | "PathBuf"
                | "OsStr"
                | "OsString"
                | "CStr"
                | "CString"
                | "Cow"
                | "Pin"
                | "PhantomData"
                | "ManuallyDrop"
                | "MaybeUninit"
                | "NonNull"
                | "Duration"
                | "Instant"
                | "SystemTime"
                | "File"
                | "OpenOptions"
                | "Command"
                | "BufReader"
                | "BufWriter"
                | "Cursor"
                | "AtomicBool"
                | "AtomicUsize"
                | "AtomicU64"
                | "AtomicI64"
                | "OnceLock"
                | "OnceCell"
                | "Ordering"
                | "FmtResult"
                | "Formatter"
                | "Arguments"
                | "Any"
                | "fmt"
                | "io"
                | "fs"
                | "path"
                | "sync"
                | "mem"
                | "ptr"
                | "collections"
                | "time"
                | "thread"
                | "process"
                | "env"
                | "str"
                | "slice"
        );
    }
    matches!(
        (first, last),
        (
            "serde_json",
            "Value"
                | "Map"
                | "Number"
                | "Error"
                | "json"
                | "from_str"
                | "from_slice"
                | "from_value"
                | "to_string"
                | "to_string_pretty"
                | "to_vec"
                | "to_value"
        ) | ("uuid", "Uuid")
            | (
                "tracing",
                "info" | "warn" | "error" | "debug" | "trace" | "instrument" | "Span" | "Level"
            )
            | (
                "anyhow" | "thiserror",
                "Result" | "Error" | "anyhow" | "bail" | "ensure" | "Context"
            )
    )
}

#[allow(clippy::too_many_lines)]
fn register_one_use_fact(
    idx: usize,
    uf: &AstUseFact,
    layout: &CargoLayout,
    empty_ctx: &ReexportCtx<'_>,
    state: &mut UsePassState,
    allow_local_alias: bool,
) -> bool {
    if uf.is_local_mod_shadow {
        if let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty()) {
            state.scoped_use_bindings[idx]
                .insert((uf.scope.clone(), local.clone()), UseBinding::LocalShadow);
        }
        return false;
    }
    let resolved = resolve_module_segs(
        layout,
        idx,
        &uf.scope.inline_mods,
        &uf.segs,
        false,
        empty_ctx,
    );
    if resolved.is_none()
        && !allow_local_alias
        && let Some(AstPathSeg::Ident {
            name: head,
            has_generics: false,
            ..
        }) = uf.segs.first()
        && !is_std_or_prelude_root(head)
        && layout
            .dep_crate_for_ident(layout.file_crate[idx], head)
            .is_none()
    {
        return true;
    }
    let alias_binding = if resolved.is_none() && allow_local_alias {
        resolve_use_alias_prefix(
            idx,
            uf,
            layout,
            empty_ctx,
            state.scoped_use_bindings.as_counted_slice(),
        )
    } else {
        None
    };
    if uf.is_glob {
        register_glob_from_resolution(idx, uf, resolved, alias_binding, state);
        return false;
    }
    if uf.is_anon_trait {
        if resolved.is_none()
            && alias_binding.is_none()
            && !is_known_external_non_trait_path(&uf.segs)
        {
            state.external_trait_scopes[idx].push((uf.scope.clone(), Some(uf.segs.clone())));
        }
        return false;
    }
    let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty()) else {
        return false;
    };
    let mut binding = if uf.scope.block_ids.is_empty()
        && layout.ambiguous_mod_names.contains_key(&(
            idx,
            uf.scope.inline_mods.clone(),
            local.clone(),
        )) {
        UseBinding::External
    } else if let Some(res) = resolved {
        if res.tail.is_empty() {
            UseBinding::Module(res.loc)
        } else {
            UseBinding::Item {
                loc: res.loc,
                item_segs: res.tail,
            }
        }
    } else {
        alias_binding.unwrap_or(UseBinding::External)
    };
    if matches!(binding, UseBinding::External) && !is_known_external_non_trait_path(&uf.segs) {
        state.external_trait_scopes[idx].push((uf.scope.clone(), Some(uf.segs.clone())));
    }
    if uf.scope.block_ids.is_empty()
        && let UseBinding::Module(ref mloc) = binding
        && let Some(leaf) = mloc.inline_mod.last()
        && layout
            .ambiguous_mod_names
            .contains_key(&(mloc.file_idx, Vec::new(), leaf.clone()))
    {
        binding = UseBinding::External;
    }
    if uf.is_pub && uf.scope.block_ids.is_empty() {
        let mid = (idx, uf.scope.inline_mods.clone());
        insert_reexport_conflict_aware(
            state.reexports.entry(mid).or_default(),
            local.clone(),
            binding.clone(),
        );
    }
    insert_use_binding_conflict_aware(
        &mut state.scoped_use_bindings[idx],
        (uf.scope.clone(), local.clone()),
        binding,
    );
    false
}

fn resolve_reexports_map(
    raw_reexports: &ReexportMap,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    pub_glob_edges: &GlobEdgeMap,
) -> ReexportMap {
    let glob_memo = RefCell::new(HashMap::new());
    let ctx = ReexportCtx {
        sidecars,
        reexports: raw_reexports,
        pub_glob_edges,
        glob_memo: &glob_memo,
    };
    let mut out = CountedMap::new();
    for (mid, map) in raw_reexports {
        let mut resolved = CountedMap::new();
        for (name, binding) in map {
            resolved.insert(
                name.clone(),
                follow_use_binding_chain(binding.clone(), &ctx),
            );
        }
        out.insert(mid.clone(), resolved);
    }
    out
}

fn resolve_pending_enum_globs(
    layout: &CargoLayout,
    pending: Vec<Vec<(LexicalScope, ModLoc, String)>>,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    ctx: &ReexportCtx<'_>,
) -> CountedVec<CountedVec<(LexicalScope, ModLoc, String)>> {
    let mut out = vec![CountedVec::new(); pending.len()];
    for (idx, entries) in pending.into_iter().enumerate() {
        for (scope, loc, name) in entries {
            let outcome = follow_reexport_from_caller(
                layout,
                (idx, &scope.inline_mods),
                &loc,
                &[name],
                scoped_use_bindings,
                local_mod_globs,
                ctx,
            );
            if let ReexportOutcome::Resolved(eloc, etail) = outcome
                && etail.len() == 1
                && active_type_def_kind(&ctx.sidecars[eloc.file_idx], &eloc.inline_mod, &etail[0])
                    == Some(TypeDefKind::Enum)
            {
                out[idx].push((scope, eloc, etail[0].clone()));
            }
        }
    }
    CountedVec::from_vec(out)
}

fn ancestor_is_visible(
    layout: &CargoLayout,
    anc_loc: &ModLoc,
    caller_idx: usize,
    caller_inline: &[String],
) -> bool {
    let anc_full = layout.loc_full_mod_path(anc_loc);
    layout.file_unit_mods[caller_idx].iter().any(|(cid, base)| {
        if *cid != anc_loc.cid {
            return false;
        }
        let caller_full_len = base.len() + caller_inline.len();
        if anc_full.len() > caller_full_len {
            return false;
        }
        let mut idx = 0usize;
        for seg in base {
            if idx >= anc_full.len() {
                return true;
            }
            if anc_full[idx] != *seg {
                return false;
            }
            idx += 1;
        }
        for seg in caller_inline {
            if idx >= anc_full.len() {
                return true;
            }
            if anc_full[idx] != *seg {
                return false;
            }
            idx += 1;
        }
        idx == anc_full.len()
    })
}

fn ancestor_private_binding_for_head(
    layout: &CargoLayout,
    caller: (usize, &[String]),
    loc: &ModLoc,
    head_name: &str,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    ctx: &ReexportCtx<'_>,
) -> Option<UseBinding> {
    let (caller_idx, caller_inline) = caller;
    if !ancestor_is_visible(layout, loc, caller_idx, caller_inline) {
        return None;
    }
    let anc_scope = LexicalScope {
        inline_mods: loc.inline_mod.clone(),
        block_ids: Vec::new(),
    };
    if let Some(b) =
        scoped_use_bindings[loc.file_idx].get(&(anc_scope.clone(), head_name.to_owned()))
    {
        return Some(b.clone());
    }
    let gctx = GlobLookupCtx {
        layout,
        ctx,
        scoped_use_bindings,
        local_mod_globs,
        block_mod_globs: CountedSlice::new(&[]),
        external_globs: CountedSlice::new(&[]),
    };
    let mut chosen: Option<UseBinding> = None;
    for (gscope, target_loc) in &local_mod_globs[loc.file_idx] {
        inc_link_work_steps(1);
        if gscope.inline_mods != loc.inline_mod || !gscope.block_ids.is_empty() {
            continue;
        }
        let Some(cand) = candidate_from_glob_target_depth(
            &gctx,
            loc.file_idx,
            &anc_scope,
            target_loc,
            head_name,
            0,
        ) else {
            continue;
        };
        if let Some(prev) = chosen.as_ref() {
            if !use_bindings_equal(prev, &cand) {
                return Some(UseBinding::External);
            }
        } else {
            chosen = Some(cand);
        }
    }
    chosen
}

fn follow_reexport_from_caller(
    layout: &CargoLayout,
    caller: (usize, &[String]),
    start_loc: &ModLoc,
    item_segs: &[String],
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    ctx: &ReexportCtx<'_>,
) -> ReexportOutcome {
    if item_segs.is_empty() {
        return ReexportOutcome::Resolved(start_loc.clone(), Vec::new());
    }
    let mut cur_loc = start_loc.clone();
    let mut cur_segs = item_segs.to_vec();
    let mut seen: HashMap<(usize, Vec<String>, Vec<String>), bool> = HashMap::new();

    for _ in 0..MAX_REEXPORT_HOPS {
        inc_link_work_steps(1);
        let state_key = (
            cur_loc.file_idx,
            cur_loc.inline_mod.clone(),
            cur_segs.clone(),
        );
        if seen.insert(state_key, true).is_some() {
            return ReexportOutcome::Unresolved;
        }
        let Some(head_name) = cur_segs.first() else {
            return ReexportOutcome::Unresolved;
        };
        if layout.ambiguous_mod_names.contains_key(&(
            cur_loc.file_idx,
            cur_loc.inline_mod.clone(),
            head_name.clone(),
        )) {
            return ReexportOutcome::Unresolved;
        }
        if mod_loc_defines(ctx.sidecars, &cur_loc, head_name) {
            return ReexportOutcome::Resolved(cur_loc, cur_segs);
        }
        let mod_id = (cur_loc.file_idx, cur_loc.inline_mod.clone());
        if let Some(binding) = ctx.reexports.get(&mod_id).and_then(|m| m.get(head_name)) {
            if let Some(done) = step_reexport_binding(binding, &mut cur_loc, &mut cur_segs) {
                return done;
            }
            continue;
        }
        if let Some(glob_hit) = lookup_glob_export(&mod_id, head_name, ctx) {
            match glob_hit {
                GlobHit::DirectDef(def_loc) => {
                    return ReexportOutcome::Resolved(def_loc, cur_segs);
                }
                GlobHit::Reexport(binding) => {
                    if let Some(done) = step_reexport_binding(&binding, &mut cur_loc, &mut cur_segs)
                    {
                        return done;
                    }
                    continue;
                }
                GlobHit::Ambiguous => return ReexportOutcome::Unresolved,
            }
        }
        if let Some(binding) = ancestor_private_binding_for_head(
            layout,
            caller,
            &cur_loc,
            head_name,
            scoped_use_bindings,
            local_mod_globs,
            ctx,
        ) {
            if let Some(done) = step_reexport_binding(&binding, &mut cur_loc, &mut cur_segs) {
                return done;
            }
            continue;
        }
        return ReexportOutcome::Unresolved;
    }

    ReexportOutcome::Unresolved
}

fn follow_binding_from_caller(
    layout: &CargoLayout,
    caller_idx: usize,
    caller_inline: &[String],
    binding: UseBinding,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    ctx: &ReexportCtx<'_>,
) -> UseBinding {
    match binding {
        UseBinding::External => UseBinding::External,
        UseBinding::LocalShadow => UseBinding::LocalShadow,
        UseBinding::Module(mut loc) => {
            let mut seen: HashMap<(usize, Vec<String>), bool> = HashMap::new();
            for _ in 0..MAX_REEXPORT_HOPS {
                inc_link_work_steps(1);
                let mid = (loc.file_idx, loc.inline_mod.clone());
                if seen.insert(mid.clone(), true).is_some() {
                    break;
                }
                let Some(leaf) = loc.inline_mod.last() else {
                    break;
                };
                if let Some(UseBinding::Module(next_loc)) =
                    ctx.reexports.get(&mid).and_then(|m| m.get(leaf))
                    && next_loc != &loc
                {
                    loc = next_loc.clone();
                    continue;
                }
                break;
            }
            UseBinding::Module(loc)
        }
        UseBinding::Item { loc, item_segs } => {
            match follow_reexport_from_caller(
                layout,
                (caller_idx, caller_inline),
                &loc,
                &item_segs,
                scoped_use_bindings,
                local_mod_globs,
                ctx,
            ) {
                ReexportOutcome::Resolved(final_loc, final_segs) => {
                    if final_segs.is_empty() {
                        UseBinding::Module(final_loc)
                    } else {
                        UseBinding::Item {
                            loc: final_loc,
                            item_segs: final_segs,
                        }
                    }
                }
                ReexportOutcome::Unresolved => UseBinding::External,
            }
        }
    }
}

#[allow(clippy::too_many_lines)]
fn build_use_binding_tables(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
) -> UseTables {
    let n = files.len();
    let mut state = UsePassState {
        scoped_use_bindings: CountedVec::from_vec(vec![CountedMap::new(); n]),
        reexports: CountedMap::new(),
        pub_glob_edges: CountedMap::new(),
        glob_seen: HashMap::new(),
        local_mod_globs: CountedVec::from_vec(vec![CountedVec::new(); n]),
        local_glob_seen: vec![HashMap::new(); n],
        pending_enum_globs: vec![Vec::new(); n],
        external_globs: CountedVec::from_vec(vec![CountedMap::new(); n]),
        external_trait_scopes: CountedVec::from_vec(vec![CountedVec::new(); n]),
        pub_external_glob_mods: HashMap::new(),
    };
    seed_extern_crate_bindings(layout, sidecars, &mut state.scoped_use_bindings);

    let empty_reexports = CountedMap::new();
    let empty_globs = CountedMap::new();
    let empty_memo = RefCell::new(HashMap::new());
    let empty_ctx = ReexportCtx {
        sidecars,
        reexports: &empty_reexports,
        pub_glob_edges: &empty_globs,
        glob_memo: &empty_memo,
    };

    let mut deferred: Vec<(usize, &AstUseFact)> = Vec::new();
    for (idx, sidecar) in sidecars.iter().enumerate() {
        for uf in &sidecar.use_facts {
            if register_one_use_fact(idx, uf, layout, &empty_ctx, &mut state, false) {
                deferred.push((idx, uf));
            }
        }
    }
    for (idx, uf) in deferred {
        let _ = register_one_use_fact(idx, uf, layout, &empty_ctx, &mut state, true);
    }

    let resolved_reexports =
        resolve_reexports_map(&state.reexports, sidecars, &state.pub_glob_edges);
    let glob_memo = RefCell::new(HashMap::new());
    let ctx = ReexportCtx {
        sidecars,
        reexports: &resolved_reexports,
        pub_glob_edges: &state.pub_glob_edges,
        glob_memo: &glob_memo,
    };

    update_import_edge_targets(
        files,
        results,
        layout,
        sidecars,
        state.scoped_use_bindings.as_counted_slice(),
        state.local_mod_globs.as_counted_slice(),
        &ctx,
    );

    let mut finalized_bindings: Vec<CountedMap<(LexicalScope, String), UseBinding>> =
        Vec::with_capacity(n);
    for (idx, bindings) in state.scoped_use_bindings.iter().enumerate() {
        let mut resolved_map = CountedMap::with_capacity(bindings.len());
        for ((scope, name), binding) in bindings {
            let next = follow_binding_from_caller(
                layout,
                idx,
                &scope.inline_mods,
                binding.clone(),
                state.scoped_use_bindings.as_counted_slice(),
                state.local_mod_globs.as_counted_slice(),
                &ctx,
            );
            resolved_map.insert((scope.clone(), name.clone()), next);
        }
        finalized_bindings.push(resolved_map);
    }
    let finalized_bindings = CountedVec::from_vec(finalized_bindings);
    let local_enum_globs = resolve_pending_enum_globs(
        layout,
        state.pending_enum_globs,
        finalized_bindings.as_counted_slice(),
        state.local_mod_globs.as_counted_slice(),
        &ctx,
    );

    let block_mod_globs = CountedVec::from_vec(
        state
            .local_mod_globs
            .iter()
            .map(|entries| {
                let mut map: CountedMap<LexicalScope, CountedVec<ModLoc>> = CountedMap::new();
                for (gscope, loc) in entries {
                    map.entry(gscope.clone()).or_default().push(loc.clone());
                }
                map
            })
            .collect(),
    );

    let mut pub_ext_mods = state.pub_external_glob_mods;
    let mut changed = true;
    while changed {
        changed = false;
        for (src_mid, targets) in &state.pub_glob_edges {
            if !pub_ext_mods.contains_key(src_mid)
                && targets
                    .iter()
                    .any(|t| pub_ext_mods.contains_key(&(t.file_idx, t.inline_mod.clone())))
            {
                pub_ext_mods.insert(src_mid.clone(), true);
                changed = true;
            }
        }
    }

    let mut external_trait_glob_scopes = state.external_globs.clone();
    let mut external_trait_names: Vec<CountedMap<(LexicalScope, String), bool>> =
        (0..n).map(|_| CountedMap::new()).collect();
    let mut external_trait_any_unknown: Vec<CountedMap<LexicalScope, bool>> =
        state.external_globs.iter().cloned().collect();

    for (idx, entries) in state.local_mod_globs.iter().enumerate() {
        for (gscope, loc) in entries {
            if pub_ext_mods.contains_key(&(loc.file_idx, loc.inline_mod.clone())) {
                external_trait_glob_scopes[idx].insert(gscope.clone(), true);
                external_trait_any_unknown[idx].insert(gscope.clone(), true);
            }
        }
    }
    for (idx, entries) in state.external_trait_scopes.iter().enumerate() {
        for (scope, opt_segs) in entries {
            match opt_segs.as_deref() {
                None => {
                    external_trait_any_unknown[idx].insert(scope.clone(), true);
                }
                Some(segs) if known_external_trait_methods(segs).is_none() => {
                    external_trait_any_unknown[idx].insert(scope.clone(), true);
                    if let Some(last) = segs
                        .last()
                        .map(AstPathSeg::as_str)
                        .filter(|s| !s.is_empty())
                    {
                        external_trait_names[idx].insert((scope.clone(), last.to_owned()), true);
                    }
                }
                Some(_) => {}
            }
        }
    }

    UseTables {
        scoped_use_bindings: finalized_bindings,
        reexports: resolved_reexports,
        pub_glob_edges: state.pub_glob_edges,
        glob_memo,
        local_mod_globs: state.local_mod_globs,
        block_mod_globs,
        local_enum_globs,
        external_globs: state.external_globs,
        external_trait_glob_scopes,
        external_trait_names: CountedVec::from_vec(external_trait_names),
        external_trait_any_unknown: CountedVec::from_vec(external_trait_any_unknown),
    }
}

fn reexport_ctx_from_tables<'a>(tables: &'a LinkTables<'a>) -> ReexportCtx<'a> {
    ReexportCtx {
        sidecars: tables.sidecars,
        reexports: tables.reexports,
        pub_glob_edges: tables.pub_glob_edges,
        glob_memo: tables.glob_memo,
    }
}

fn update_import_edge_targets(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    ctx: &ReexportCtx<'_>,
) {
    for (idx, result) in results.iter_mut().enumerate() {
        for (rel_idx, rel) in result.relationships.iter_mut().enumerate() {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            rel.target_symbol = rel.target_symbol.replace("::", ".");
            let fact = sidecars[idx]
                .rel_facts
                .get(rel_idx)
                .and_then(Option::as_ref);
            if let Some(AstRelFact::ScopedPath { segs, scope, .. }) = fact
                && let Some(res) =
                    resolve_module_segs(layout, idx, &scope.inline_mods, segs, false, ctx)
            {
                let resolved_loc = if res.tail.is_empty() {
                    Some(res.loc)
                } else {
                    match follow_reexport_from_caller(
                        layout,
                        (idx, &scope.inline_mods),
                        &res.loc,
                        &res.tail,
                        scoped_use_bindings,
                        local_mod_globs,
                        ctx,
                    ) {
                        ReexportOutcome::Resolved(floc, _) => Some(floc),
                        ReexportOutcome::Unresolved => None,
                    }
                };
                if let Some(floc) = resolved_loc
                    && floc.file_idx != idx
                {
                    rel.target_file = Some(files[floc.file_idx].clone());
                }
            }
        }
    }
}

fn block_scope_encloses(outer: &[u32], inner: &[u32]) -> bool {
    outer.len() <= inner.len() && outer.iter().zip(inner).all(|(a, b)| a == b)
}

struct GlobLookupCtx<'a> {
    layout: &'a CargoLayout,
    ctx: &'a ReexportCtx<'a>,
    scoped_use_bindings: CountedSlice<'a, CountedMap<(LexicalScope, String), UseBinding>>,
    local_mod_globs: CountedSlice<'a, CountedVec<(LexicalScope, ModLoc)>>,
    block_mod_globs: CountedSlice<'a, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    external_globs: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
}

fn use_bindings_equal(a: &UseBinding, b: &UseBinding) -> bool {
    match (a, b) {
        (UseBinding::Module(la), UseBinding::Module(lb)) => la == lb,
        (
            UseBinding::Item {
                loc: la,
                item_segs: sa,
            },
            UseBinding::Item {
                loc: lb,
                item_segs: sb,
            },
        ) => la == lb && sa == sb,
        (UseBinding::External, UseBinding::External)
        | (UseBinding::LocalShadow, UseBinding::LocalShadow) => true,
        _ => false,
    }
}

fn candidate_from_glob_target_depth(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    target_loc: &ModLoc,
    name: &str,
    depth: usize,
) -> Option<UseBinding> {
    if depth >= 4 {
        return None;
    }
    inc_link_work_steps(1);
    if gctx.layout.ambiguous_mod_names.contains_key(&(
        target_loc.file_idx,
        target_loc.inline_mod.clone(),
        name.to_owned(),
    )) {
        return Some(UseBinding::External);
    }
    let mut child_mod = gctx.layout.loc_full_mod_path(target_loc);
    child_mod.push(name.to_owned());
    if let Some(child_loc) = gctx
        .layout
        .exact_crate_mods
        .get(&(target_loc.cid, child_mod))
    {
        return Some(UseBinding::Module(child_loc.clone()));
    }
    if mod_loc_defines(gctx.ctx.sidecars, target_loc, name) {
        return Some(UseBinding::Item {
            loc: target_loc.clone(),
            item_segs: vec![name.to_owned()],
        });
    }
    let mid = (target_loc.file_idx, target_loc.inline_mod.clone());
    if let Some(b) = gctx.ctx.reexports.get(&mid).and_then(|m| m.get(name)) {
        return Some(follow_binding_from_caller(
            gctx.layout,
            src_idx,
            &scope.inline_mods,
            b.clone(),
            gctx.scoped_use_bindings,
            gctx.local_mod_globs,
            gctx.ctx,
        ));
    }
    if let Some(hit) = lookup_glob_export(&mid, name, gctx.ctx) {
        return match hit {
            GlobHit::DirectDef(dloc) => Some(UseBinding::Item {
                loc: dloc,
                item_segs: vec![name.to_owned()],
            }),
            GlobHit::Reexport(b) => Some(follow_binding_from_caller(
                gctx.layout,
                src_idx,
                &scope.inline_mods,
                b,
                gctx.scoped_use_bindings,
                gctx.local_mod_globs,
                gctx.ctx,
            )),
            GlobHit::Ambiguous => Some(UseBinding::External),
        };
    }
    if ancestor_is_visible(gctx.layout, target_loc, src_idx, &scope.inline_mods) {
        let anc_key = LexicalScope {
            inline_mods: target_loc.inline_mod.clone(),
            block_ids: Vec::new(),
        };
        if let Some(b) =
            gctx.scoped_use_bindings[target_loc.file_idx].get(&(anc_key.clone(), name.to_owned()))
        {
            return Some(b.clone());
        }
        let mut chosen: Option<UseBinding> = None;
        for (gscope, inner_loc) in &gctx.local_mod_globs[target_loc.file_idx] {
            if gscope.inline_mods != target_loc.inline_mod
                || !gscope.block_ids.is_empty()
                || inner_loc == target_loc
            {
                continue;
            }
            let Some(cand) = candidate_from_glob_target_depth(
                gctx,
                target_loc.file_idx,
                &anc_key,
                inner_loc,
                name,
                depth + 1,
            ) else {
                continue;
            };
            if let Some(prev) = chosen.as_ref() {
                if !use_bindings_equal(prev, &cand) {
                    return Some(UseBinding::External);
                }
            } else {
                chosen = Some(cand);
            }
        }
        if chosen.is_some() {
            return chosen;
        }
    }
    None
}

fn candidate_from_glob_target(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    target_loc: &ModLoc,
    name: &str,
) -> Option<UseBinding> {
    candidate_from_glob_target_depth(gctx, src_idx, scope, target_loc, name, 0)
}

fn resolve_ident_through_local_globs(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<UseBinding> {
    let map = gctx.block_mod_globs.get(src_idx)?;
    let mut chosen: Option<UseBinding> = None;
    for depth in (0..=scope.block_ids.len()).rev() {
        let prefix = if depth == scope.block_ids.len() {
            scope.clone()
        } else {
            LexicalScope {
                inline_mods: scope.inline_mods.clone(),
                block_ids: scope.block_ids.iter().take(depth).copied().collect(),
            }
        };
        let Some(targets) = map.get(&prefix) else {
            continue;
        };
        for target_loc in targets {
            inc_link_work_steps(1);
            let Some(cand) = candidate_from_glob_target(gctx, src_idx, scope, target_loc, name)
            else {
                continue;
            };
            if let Some(prev) = chosen.as_ref() {
                if !use_bindings_equal(prev, &cand) {
                    return Some(UseBinding::External);
                }
            } else {
                chosen = Some(cand);
            }
        }
    }
    chosen
}

enum ScopedIdentHit {
    Binding(UseBinding),
    LocalModDef,
    Blocked,
    NotFound,
}

fn scope_has_exact_external_glob(
    external_globs: CountedSlice<'_, CountedMap<LexicalScope, bool>>,
    file_idx: usize,
    scope: &LexicalScope,
) -> bool {
    external_globs
        .get(file_idx)
        .is_some_and(|m| m.contains_key(scope))
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum IdentNs {
    TypeOrMod,
    Value,
}

fn scope_is_glob_or_macro_opaque(
    external_globs: CountedSlice<'_, CountedMap<LexicalScope, bool>>,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    file_idx: usize,
    scope: &LexicalScope,
) -> bool {
    let ext_map = &external_globs[file_idx];
    let sc = &sidecars[file_idx];
    if scope.block_ids.is_empty() {
        return ext_map.contains_key(scope) || sc.opaque_scopes.contains_key(scope);
    }
    for depth in 0..=scope.block_ids.len() {
        inc_link_work_steps(1);
        let s = LexicalScope {
            inline_mods: scope.inline_mods.clone(),
            block_ids: scope.block_ids.iter().take(depth).copied().collect(),
        };
        if ext_map.contains_key(&s) || sc.opaque_scopes.contains_key(&s) {
            return true;
        }
    }
    false
}

fn binding_matches_ns(binding: &UseBinding, ns: IdentNs) -> bool {
    !(ns == IdentNs::Value && matches!(binding, UseBinding::Module(_)))
}

fn resolve_ident_in_block_scope(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    bscope: &LexicalScope,
    name: &str,
    ns: IdentNs,
) -> Option<ScopedIdentHit> {
    let sidecar = &gctx.ctx.sidecars[src_idx];
    if let Some(binding) = gctx
        .scoped_use_bindings
        .get(src_idx)
        .and_then(|m| m.get(&(bscope.clone(), name.to_owned())))
        .filter(|b| binding_matches_ns(b, ns))
    {
        return Some(ScopedIdentHit::Binding(binding.clone()));
    }
    if scope_has_exact_external_glob(gctx.external_globs, src_idx, bscope)
        || sidecar.opaque_scopes.contains_key(bscope)
    {
        return Some(ScopedIdentHit::Blocked);
    }
    let mut chosen: Option<UseBinding> = None;
    if let Some(block_globs) = gctx
        .block_mod_globs
        .get(src_idx)
        .and_then(|m| m.get(bscope))
    {
        for target_loc in block_globs {
            inc_link_work_steps(1);
            if let Some(cand) = candidate_from_glob_target(gctx, src_idx, bscope, target_loc, name)
                .filter(|b| binding_matches_ns(b, ns))
            {
                if let Some(prev) = chosen.as_ref() {
                    if !use_bindings_equal(prev, &cand) {
                        return Some(ScopedIdentHit::Blocked);
                    }
                } else {
                    chosen = Some(cand);
                }
            }
        }
    }
    chosen.map(ScopedIdentHit::Binding)
}

fn resolve_ident_in_scope_chain(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    name: &str,
    ns: IdentNs,
) -> ScopedIdentHit {
    let sidecar = &gctx.ctx.sidecars[src_idx];
    for depth in (1..=scope.block_ids.len()).rev() {
        inc_link_work_steps(1);
        let bscope = LexicalScope {
            inline_mods: scope.inline_mods.clone(),
            block_ids: scope.block_ids.iter().take(depth).copied().collect(),
        };
        if let Some(hit) = resolve_ident_in_block_scope(gctx, src_idx, &bscope, name, ns) {
            return hit;
        }
    }

    let mscope = LexicalScope {
        inline_mods: scope.inline_mods.clone(),
        block_ids: Vec::new(),
    };
    let mkey = (scope.inline_mods.clone(), name.to_owned());
    let (has_dup, has_mod_def) = match ns {
        IdentNs::TypeOrMod => (
            sidecar.duplicate_type_defs.contains_key(&mkey),
            active_type_def_kind(sidecar, &scope.inline_mods, name).is_some(),
        ),
        IdentNs::Value => (
            sidecar.duplicate_value_defs.contains_key(&mkey),
            active_value_def_kind(sidecar, &scope.inline_mods, name).is_some(),
        ),
    };
    if has_dup {
        return ScopedIdentHit::Blocked;
    }
    let mod_use = gctx
        .scoped_use_bindings
        .get(src_idx)
        .and_then(|m| m.get(&(mscope.clone(), name.to_owned())))
        .filter(|b| binding_matches_ns(b, ns));
    if mod_use.is_some() && has_mod_def {
        return ScopedIdentHit::Blocked;
    }
    if let Some(b) = mod_use {
        return ScopedIdentHit::Binding(b.clone());
    }
    if has_mod_def {
        return ScopedIdentHit::LocalModDef;
    }
    if !scope_has_exact_external_glob(gctx.external_globs, src_idx, &mscope)
        && !sidecar.opaque_scopes.contains_key(&mscope)
        && let Some(b) = resolve_ident_through_local_globs(gctx, src_idx, &mscope, name)
            .filter(|b| binding_matches_ns(b, ns))
    {
        return ScopedIdentHit::Binding(b);
    }
    ScopedIdentHit::NotFound
}

struct TypeAndMethodRegistries {
    inherent_methods: CountedMap<(TypeKey, String), InherentMethodEntry>,
    local_self_methods: CountedMap<LocalSelfMethodKey, InherentMethodEntry>,
    trait_methods: CountedMap<(TypeKey, String), usize>,
    trait_all_methods: CountedMap<TypeKey, Vec<TraitMethodInfo>>,
    concrete_trait_impls: CountedMap<(TypeKey, TypeKey), ConcreteTraitImplEntry>,
    type_trait_candidates: CountedMap<(TypeKey, String), TraitCandMask>,
    raw_blanket_trait_methods: CountedMap<String, CountedMap<usize, TraitCandMask>>,
    blanket_methods_by_crate: CountedVec<CountedMap<String, TraitCandMask>>,
    poisoned_types: CountedMap<TypeKey, bool>,
    types_with_unknown_ext_trait: CountedMap<TypeKey, CountedVec<String>>,
    unknown_ext_blanket_crates: CountedMap<usize, bool>,
    trait_has_unkeyed_override: CountedMap<(TypeKey, String), bool>,
    type_defs_unique_in_crate: CountedMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: CountedMap<(usize, String), Option<ModLoc>>,
    typed_struct_fields: CountedMap<(TypeKey, String), TypedStructFieldEntry>,
    typed_free_fn_returns: CountedMap<(usize, Vec<String>, String), Option<TypedFnReturn>>,
    typed_method_returns: CountedMap<(TypeKey, String), Option<(usize, TypedFnReturn)>>,
    crate_macro_defs: CountedMap<(usize, String), bool>,
    resolved_type_aliases: CountedMap<TypeKey, Option<TypeKey>>,
    cross_file_impls: Vec<(usize, usize, String, String)>,
}

fn resolve_type_segs_to_tkey(
    gctx: &GlobLookupCtx<'_>,
    src_file: usize,
    scope: &LexicalScope,
    target_segs: &[AstPathSeg],
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    allow_trait: bool,
) -> Option<TypeKey> {
    if target_segs.is_empty() {
        return None;
    }
    let last_name = target_segs.last().map_or("", AstPathSeg::as_str);
    if last_name.is_empty() || is_builtin_type(last_name) {
        return None;
    }
    let kind_ok = |kind: TypeDefKind| {
        matches!(kind, TypeDefKind::Struct | TypeDefKind::Enum)
            || (allow_trait && kind == TypeDefKind::Trait)
    };
    let sidecars = gctx.ctx.sidecars;
    if target_segs.len() == 1 {
        return match resolve_ident_in_scope_chain(
            gctx,
            src_file,
            scope,
            last_name,
            IdentNs::TypeOrMod,
        ) {
            ScopedIdentHit::LocalModDef => {
                active_type_def_kind(&sidecars[src_file], &scope.inline_mods, last_name)
                    .filter(|k| kind_ok(*k))
                    .map(|_| (src_file, scope.inline_mods.clone(), last_name.to_owned()))
            }
            ScopedIdentHit::Binding(UseBinding::Item { loc, item_segs }) => {
                if let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    gctx.layout,
                    (src_file, &scope.inline_mods),
                    &loc,
                    &item_segs,
                    gctx.scoped_use_bindings,
                    gctx.local_mod_globs,
                    gctx.ctx,
                ) && fsegs.len() == 1
                    && let Some(kind) =
                        active_type_def_kind(&sidecars[floc.file_idx], &floc.inline_mod, &fsegs[0])
                    && kind_ok(kind)
                {
                    Some((floc.file_idx, floc.inline_mod, fsegs[0].clone()))
                } else {
                    None
                }
            }
            ScopedIdentHit::Binding(_) | ScopedIdentHit::Blocked => None,
            ScopedIdentHit::NotFound => {
                let cid = gctx.layout.file_crate[src_file];
                if !gctx.layout.crates[cid].has_cargo_toml
                    && !scope_is_glob_or_macro_opaque(
                        gctx.external_globs,
                        sidecars,
                        src_file,
                        scope,
                    )
                    && let Some(Some(tkey)) = unique_types.get(&(cid, last_name.to_owned()))
                    && let Some(kind) = active_type_def_kind(&sidecars[tkey.0], &tkey.1, &tkey.2)
                    && kind_ok(kind)
                {
                    Some(tkey.clone())
                } else {
                    None
                }
            }
        };
    }

    let (loc, tail) = resolve_qualified_item_segs(gctx, src_file, scope, target_segs)?;
    if tail.len() == 1
        && let Some(kind) = active_type_def_kind(&sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
        && kind_ok(kind)
    {
        return Some((loc.file_idx, loc.inline_mod, tail[0].clone()));
    }
    None
}

fn resolve_owner_type_segs_to_tkey(
    gctx: &GlobLookupCtx<'_>,
    src_file: usize,
    scope: &LexicalScope,
    target_segs: &[AstPathSeg],
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    allow_trait: bool,
) -> Option<TypeKey> {
    if target_segs.len() == 1 {
        let last_name = target_segs[0].as_str();
        let kind_ok = |kind: TypeDefKind| {
            matches!(kind, TypeDefKind::Struct | TypeDefKind::Enum)
                || (allow_trait && kind == TypeDefKind::Trait)
        };
        if !last_name.is_empty()
            && !is_builtin_type(last_name)
            && let Some(kind) =
                active_type_def_kind(&gctx.ctx.sidecars[src_file], &scope.inline_mods, last_name)
            && kind_ok(kind)
        {
            let explicit_other =
                lookup_use_binding(gctx.scoped_use_bindings, src_file, scope, last_name)
                    .is_some_and(|b| match b {
                        UseBinding::Item { loc, item_segs } => {
                            if let ReexportOutcome::Resolved(floc, fsegs) =
                                follow_reexport_from_caller(
                                    gctx.layout,
                                    (src_file, &scope.inline_mods),
                                    loc,
                                    item_segs,
                                    gctx.scoped_use_bindings,
                                    gctx.local_mod_globs,
                                    gctx.ctx,
                                )
                                && fsegs.len() == 1
                            {
                                (floc.file_idx, floc.inline_mod.as_slice(), fsegs[0].as_str())
                                    != (src_file, scope.inline_mods.as_slice(), last_name)
                            } else {
                                false
                            }
                        }
                        _ => false,
                    });
            if !explicit_other {
                return Some((src_file, scope.inline_mods.clone(), last_name.to_owned()));
            }
        }
    }
    resolve_type_segs_to_tkey(
        gctx,
        src_file,
        scope,
        target_segs,
        unique_types,
        allow_trait,
    )
}

fn resolve_impl_target_type_key(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
) -> Option<TypeKey> {
    if rec.target_kind != ImplTargetKind::Allowlisted
        || rec.target_name.is_empty()
        || is_builtin_type(&rec.target_name)
    {
        return None;
    }
    resolve_owner_type_segs_to_tkey(
        gctx,
        impl_file,
        &rec.scope,
        &rec.target_segs,
        unique_types,
        false,
    )
}

fn trait_candidate_kind(
    self_kind: SelfParamKind,
    ref_kind: ImplTargetRefKind,
) -> Option<TraitCandidateKind> {
    if !matches!(ref_kind, ImplTargetRefKind::Value) {
        return (!matches!(self_kind, SelfParamKind::None))
            .then_some(TraitCandidateKind::EarlyRefStep);
    }
    match self_kind {
        SelfParamKind::None => None,
        SelfParamKind::ByValue => Some(TraitCandidateKind::ByValue),
        SelfParamKind::SharedRef => Some(TraitCandidateKind::SharedRef),
        SelfParamKind::MutRef => Some(TraitCandidateKind::MutRef),
        SelfParamKind::Arbitrary => Some(TraitCandidateKind::EarlyRefStep),
    }
}

#[allow(clippy::too_many_lines)]
fn known_external_trait_methods(trait_segs: &[AstPathSeg]) -> Option<&'static [&'static str]> {
    let last = trait_segs.last().map_or("", AstPathSeg::as_str);
    let is_fmt = trait_segs
        .iter()
        .rev()
        .nth(1)
        .is_some_and(|s| s.as_str() == "fmt");
    let is_io = trait_segs
        .iter()
        .rev()
        .nth(1)
        .is_some_and(|s| s.as_str() == "io");
    let is_ops = trait_segs
        .iter()
        .rev()
        .nth(1)
        .is_some_and(|s| s.as_str() == "ops");
    let is_serde = trait_segs
        .first()
        .is_some_and(|s| matches!(s.as_str(), "serde" | "serde_core"));
    match last {
        "Clone" => Some(&["clone", "clone_from"]),
        "Copy" | "Send" | "Sync" | "Sized" | "Unpin" | "Eq" | "FusedIterator" | "ZeroizeOnDrop" => {
            Some(&[])
        }
        "Debug" | "Display" | "LowerHex" | "UpperHex" | "Binary" | "Octal" | "Pointer"
        | "LowerExp" | "UpperExp" => Some(&["fmt"]),
        "Default" => Some(&["default"]),
        "Drop" => Some(&["drop"]),
        "Deref" => Some(&["deref"]),
        "DerefMut" => Some(&["deref_mut"]),
        "AsRef" => Some(&["as_ref"]),
        "AsMut" => Some(&["as_mut"]),
        "Borrow" => Some(&["borrow"]),
        "BorrowMut" => Some(&["borrow_mut"]),
        "From" => Some(&["from"]),
        "Into" => Some(&["into"]),
        "TryFrom" => Some(&["try_from"]),
        "TryInto" => Some(&["try_into"]),
        "ToOwned" => Some(&["to_owned", "clone_into"]),
        "ToString" => Some(&["to_string"]),
        "PartialEq" => Some(&["eq", "ne"]),
        "PartialOrd" => Some(&["partial_cmp", "lt", "le", "gt", "ge"]),
        "Ord" => Some(&["cmp", "max", "min", "clamp"]),
        "Hash" => Some(&["hash", "hash_slice"]),
        "Hasher" => Some(&["finish", "write", "write_u8", "write_usize"]),
        "BuildHasher" => Some(&["build_hasher", "hash_one"]),
        "FromStr" => Some(&["from_str"]),
        "Any" => Some(&["type_id"]),
        "Error" => Some(&["source", "description", "cause"]),
        "Future" => Some(&["poll"]),
        "IntoFuture" => Some(&["into_future"]),
        "IntoIterator" => Some(&["into_iter"]),
        "FromIterator" => Some(&["from_iter"]),
        "Extend" => Some(&["extend", "extend_one", "extend_reserve"]),
        "Iterator" => Some(&[
            "next",
            "size_hint",
            "count",
            "last",
            "nth",
            "step_by",
            "chain",
            "zip",
            "intersperse",
            "map",
            "for_each",
            "filter",
            "filter_map",
            "enumerate",
            "peekable",
            "skip_while",
            "take_while",
            "map_while",
            "skip",
            "take",
            "scan",
            "flat_map",
            "flatten",
            "fuse",
            "inspect",
            "by_ref",
            "collect",
            "partition",
            "try_fold",
            "try_for_each",
            "fold",
            "reduce",
            "all",
            "any",
            "find",
            "find_map",
            "position",
            "rposition",
            "max",
            "min",
            "max_by_key",
            "max_by",
            "min_by_key",
            "min_by",
            "rev",
            "unzip",
            "copied",
            "cloned",
            "cycle",
            "sum",
            "product",
            "cmp",
            "partial_cmp",
            "eq",
            "ne",
            "lt",
            "le",
            "gt",
            "ge",
        ]),
        "DoubleEndedIterator" => Some(&["next_back", "nth_back", "rfold", "try_rfold", "rfind"]),
        "ExactSizeIterator" => Some(&["len"]),
        "Write" if is_fmt || trait_segs.len() == 1 => {
            if is_fmt {
                Some(&["write_str", "write_char", "write_fmt"])
            } else {
                Some(&[
                    "write",
                    "flush",
                    "write_vectored",
                    "write_all",
                    "write_fmt",
                    "by_ref",
                    "write_str",
                    "write_char",
                ])
            }
        }
        "Write" if is_io => Some(&[
            "write",
            "flush",
            "write_vectored",
            "write_all",
            "write_fmt",
            "by_ref",
        ]),
        "Read" => Some(&[
            "read",
            "read_vectored",
            "read_to_end",
            "read_to_string",
            "read_exact",
            "by_ref",
            "bytes",
            "chain",
            "take",
        ]),
        "BufRead" => Some(&[
            "fill_buf",
            "consume",
            "read_until",
            "read_line",
            "split",
            "lines",
        ]),
        "Seek" => Some(&[
            "seek",
            "rewind",
            "stream_len",
            "stream_position",
            "seek_relative",
        ]),
        "Index" | "IndexMut" => Some(&["index", "index_mut"]),
        "Add" | "Sub" | "Mul" | "Div" | "Rem" | "Neg" | "Not" | "BitAnd" | "BitOr" | "BitXor"
        | "Shl" | "Shr"
            if is_ops =>
        {
            Some(&[])
        }
        "Serialize" if is_serde || trait_segs.len() == 1 => Some(&["serialize"]),
        "Deserialize" if is_serde || trait_segs.len() == 1 => Some(&["deserialize"]),
        "Zeroize" => Some(&["zeroize"]),
        _ => None,
    }
}

fn resolve_raw_type_arg_to_resolved(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw: &RawTypeArg,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<TypeKey>>,
) -> Option<ResolvedTypeArg> {
    match raw {
        RawTypeArg::PrimitiveOrStd(s) => Some(ResolvedTypeArg::PrimitiveOrStd(s.clone())),
        RawTypeArg::Nominal(segs) => {
            if let Some(tkey) =
                resolve_type_segs_to_tkey(gctx, file_idx, scope, segs, unique_types, true)
            {
                return Some(ResolvedTypeArg::Nominal(tkey));
            }
            if segs.len() == 1
                && let Some(AstPathSeg::Ident { name, .. }) = segs.first()
                && active_type_def_kind(&gctx.ctx.sidecars[file_idx], &scope.inline_mods, name)
                    == Some(TypeDefKind::TypeAlias)
                && let Some(Some(resolved_tkey)) =
                    resolved_aliases.get(&(file_idx, scope.inline_mods.clone(), name.clone()))
            {
                return Some(ResolvedTypeArg::Nominal(resolved_tkey.clone()));
            }
            if segs.len() >= 2
                && let Some((loc, tail)) = resolve_qualified_item_segs(gctx, file_idx, scope, segs)
                && tail.len() == 1
                && active_type_def_kind(&gctx.ctx.sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
                    == Some(TypeDefKind::TypeAlias)
                && let Some(Some(resolved_tkey)) =
                    resolved_aliases.get(&(loc.file_idx, loc.inline_mod, tail[0].clone()))
            {
                return Some(ResolvedTypeArg::Nominal(resolved_tkey.clone()));
            }
            None
        }
    }
}

fn resolve_raw_type_args_list(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw_args: &[RawTypeArg],
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<TypeKey>>,
) -> Option<Vec<ResolvedTypeArg>> {
    let mut out = Vec::with_capacity(raw_args.len());
    for raw in raw_args {
        out.push(resolve_raw_type_arg_to_resolved(
            gctx,
            file_idx,
            scope,
            raw,
            unique_types,
            resolved_aliases,
        )?);
    }
    Some(out)
}

fn inherent_candidates_equiv(a: &InherentCandidate, b: &InherentCandidate) -> bool {
    a.impl_file == b.impl_file
        && a.impl_inline_mod == b.impl_inline_mod
        && a.self_kind == b.self_kind
        && a.vis == b.vis
        && a.is_constrained == b.is_constrained
}

fn record_inherent_method_unconstrained(
    map: &mut CountedMap<(TypeKey, String), InherentMethodEntry>,
    key: (TypeKey, String),
    cand: InherentCandidate,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(InherentMethodEntry::UniqueUnconstrained(cand));
        }
        Entry::Occupied(mut o) => {
            if !matches!(o.get(), InherentMethodEntry::UniqueUnconstrained(prev) if inherent_candidates_equiv(prev, &cand))
            {
                o.insert(InherentMethodEntry::Ambiguous);
            }
        }
    }
}

fn record_inherent_method_concrete(
    map: &mut CountedMap<(TypeKey, String), InherentMethodEntry>,
    key: (TypeKey, String),
    args: Vec<ResolvedTypeArg>,
    cand: InherentCandidate,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(InherentMethodEntry::ConcreteList(vec![(args, cand)]));
        }
        Entry::Occupied(mut o) => match o.get_mut() {
            InherentMethodEntry::ConcreteList(list) => {
                if let Some((_, prev)) = list.iter().find(|(a, _)| *a == args) {
                    if !inherent_candidates_equiv(prev, &cand) {
                        *o.get_mut() = InherentMethodEntry::Ambiguous;
                    }
                } else {
                    list.push((args, cand));
                }
            }
            InherentMethodEntry::UniqueUnconstrained(_) | InherentMethodEntry::Ambiguous => {
                *o.get_mut() = InherentMethodEntry::Ambiguous;
            }
        },
    }
}

fn record_local_self_method(
    map: &mut CountedMap<LocalSelfMethodKey, InherentMethodEntry>,
    key: LocalSelfMethodKey,
    cand: InherentCandidate,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(InherentMethodEntry::UniqueUnconstrained(cand));
        }
        Entry::Occupied(mut o) => {
            if !matches!(o.get(), InherentMethodEntry::UniqueUnconstrained(prev) if inherent_candidates_equiv(prev, &cand))
            {
                o.insert(InherentMethodEntry::Ambiguous);
            }
        }
    }
}

fn record_concrete_trait_impl(
    map: &mut CountedMap<(TypeKey, TypeKey), ConcreteTraitImplEntry>,
    key: (TypeKey, TypeKey),
    impl_file: usize,
    methods: &[ImplMethodInfo],
) {
    use std::collections::hash_map::Entry;
    let overridden: HashMap<String, SelfParamKind> = methods
        .iter()
        .map(|m| (m.name.clone(), m.self_kind))
        .collect();
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(ConcreteTraitImplEntry::Unique {
                impl_file,
                overridden_methods: overridden,
            });
        }
        Entry::Occupied(mut o) => {
            let same = matches!(
                o.get(),
                ConcreteTraitImplEntry::Unique {
                    impl_file: prev_file,
                    overridden_methods: prev_overridden,
                } if *prev_file == impl_file && *prev_overridden == overridden
            );
            if !same {
                o.insert(ConcreteTraitImplEntry::Ambiguous);
            }
        }
    }
}

fn fn_returns_equiv(prev: &TypedFnReturn, ret: &TypedFnReturn) -> bool {
    let type_ref_equiv = |a: Option<&ScopedTypeRef>, b: Option<&ScopedTypeRef>| -> bool {
        match (a, b) {
            (None, None) => true,
            (Some(ta), Some(tb)) => {
                ta.segs == tb.segs
                    && ta.wrappers == tb.wrappers
                    && ta.must_be_trait == tb.must_be_trait
            }
            _ => false,
        }
    };
    type_ref_equiv(prev.val_ty.as_ref(), ret.val_ty.as_ref())
        && prev.val_surface_form == ret.val_surface_form
        && type_ref_equiv(prev.iter_ty.as_ref(), ret.iter_ty.as_ref())
        && type_ref_equiv(prev.err_ty.as_ref(), ret.err_ty.as_ref())
        && prev.is_async == ret.is_async
}

fn record_typed_method_return(
    map: &mut CountedMap<(TypeKey, String), Option<(usize, TypedFnReturn)>>,
    key: (TypeKey, String),
    impl_file: usize,
    ret: TypedFnReturn,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(Some((impl_file, ret)));
        }
        Entry::Occupied(mut o) => {
            if matches!(o.get(), Some((_, prev)) if prev.is_trait_impl && !ret.is_trait_impl) {
                o.insert(Some((impl_file, ret)));
                return;
            }
            if matches!(o.get(), Some((_, prev)) if !prev.is_trait_impl && ret.is_trait_impl) {
                return;
            }
            let same = matches!(o.get(), Some((_, prev)) if fn_returns_equiv(prev, &ret));
            if !same {
                o.insert(None);
            }
        }
    }
}

fn record_typed_free_fn_return(
    map: &mut CountedMap<(usize, Vec<String>, String), Option<TypedFnReturn>>,
    key: (usize, Vec<String>, String),
    ret: TypedFnReturn,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(Some(ret));
        }
        Entry::Occupied(mut o) => {
            let same = matches!(o.get(), Some(prev) if fn_returns_equiv(prev, &ret));
            if !same {
                o.insert(None);
            }
        }
    }
}

fn record_typed_struct_field(
    map: &mut CountedMap<(TypeKey, String), TypedStructFieldEntry>,
    key: (TypeKey, String),
    idx: usize,
    tref: ScopedTypeRef,
    sf: SurfaceRefForm,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(Some((idx, tref, sf)));
        }
        Entry::Occupied(mut o) => {
            let same = matches!(
                o.get(),
                Some((prev_idx, prev_ref, prev_sf))
                    if *prev_idx == idx
                        && prev_ref.segs == tref.segs
                        && prev_ref.wrappers == tref.wrappers
                        && prev_ref.must_be_trait == tref.must_be_trait
                        && *prev_sf == sf
            );
            if !same {
                o.insert(None);
            }
        }
    }
}

fn index_sidecar_defs_into_registries(
    idx: usize,
    cid: usize,
    sc: &RustFileSidecar,
    reg: &mut TypeAndMethodRegistries,
) {
    for ((inline_mod, name), kind) in &sc.type_defs {
        if matches!(
            kind,
            TypeDefKind::Struct | TypeDefKind::Enum | TypeDefKind::Trait
        ) {
            let key = (inline_mod.clone(), name.clone());
            if sc.duplicate_type_defs.contains_key(&key) {
                reg.type_defs_unique_in_crate
                    .insert((cid, name.clone()), None);
                continue;
            }
            let tkey = (idx, inline_mod.clone(), name.clone());
            match reg.type_defs_unique_in_crate.entry((cid, name.clone())) {
                std::collections::hash_map::Entry::Vacant(v) => {
                    v.insert(Some(tkey));
                }
                std::collections::hash_map::Entry::Occupied(mut o) => {
                    if o.get().as_ref() != Some(&tkey) {
                        o.insert(None);
                    }
                }
            }
        }
    }
    for ((inline_mod, name), kind) in &sc.value_defs {
        if *kind == ValueDefKind::Function {
            let key = (inline_mod.clone(), name.clone());
            if sc.duplicate_value_defs.contains_key(&key) {
                reg.func_defs_unique_in_crate
                    .insert((cid, name.clone()), None);
                continue;
            }
            let mloc = ModLoc {
                cid,
                file_idx: idx,
                inline_mod: inline_mod.clone(),
            };
            match reg.func_defs_unique_in_crate.entry((cid, name.clone())) {
                std::collections::hash_map::Entry::Vacant(v) => {
                    v.insert(Some(mloc));
                }
                std::collections::hash_map::Entry::Occupied(mut o) => {
                    if o.get().as_ref() != Some(&mloc) {
                        o.insert(None);
                    }
                }
            }
        }
    }
    for tr in &sc.trait_records {
        if sc
            .duplicate_type_defs
            .contains_key(&(tr.inline_mod.clone(), tr.trait_name.clone()))
        {
            continue;
        }
        let tkey = (idx, tr.inline_mod.clone(), tr.trait_name.clone());
        for m in &tr.methods {
            reg.trait_methods
                .insert((tkey.clone(), m.name.clone()), idx);
        }
        reg.trait_all_methods.insert(tkey, tr.methods.clone());
    }
    for mname in &sc.exported_macro_defs {
        reg.crate_macro_defs.insert((cid, mname.clone()), true);
    }
}

fn collect_crate_macro_defs(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    reg: &mut TypeAndMethodRegistries,
) {
    let mut seen_macro_use: HashMap<(usize, usize), bool> = HashMap::new();
    let mut queue: Vec<(usize, usize, Vec<String>)> = Vec::new();
    for (idx, sc) in sidecars.iter().enumerate() {
        for &(cid, ref mod_segs) in &layout.file_unit_mods[idx] {
            if mod_segs.is_empty() {
                for mname in &sc.top_macro_defs {
                    reg.crate_macro_defs.insert((cid, mname.clone()), true);
                }
            }
            if !sc.macro_use_mods.is_empty() && seen_macro_use.insert((idx, cid), true).is_none() {
                queue.push((idx, cid, mod_segs.clone()));
            }
        }
    }
    while let Some((cur_idx, cid, cur_mod)) = queue.pop() {
        for (parent_inline, mod_name) in &sidecars[cur_idx].macro_use_mods {
            let mut child_mod = cur_mod.clone();
            child_mod.extend(parent_inline.iter().cloned());
            child_mod.push(mod_name.clone());
            if let Some(child_loc) = layout.exact_crate_mods.get(&(cid, child_mod.clone())) {
                for mname in &sidecars[child_loc.file_idx].top_macro_defs {
                    reg.crate_macro_defs.insert((cid, mname.clone()), true);
                }
                if seen_macro_use
                    .insert((child_loc.file_idx, cid), true)
                    .is_none()
                {
                    queue.push((child_loc.file_idx, cid, child_mod));
                }
            }
        }
    }
}

fn collect_provided_trait_methods(
    rec: &ImplRecord,
    resolved_trait_tkey: Option<&TypeKey>,
    reg: &TypeAndMethodRegistries,
) -> Vec<(String, SelfParamKind)> {
    let mut provided: Vec<(String, SelfParamKind)> = rec
        .methods
        .iter()
        .map(|m| (m.name.clone(), m.self_kind))
        .collect();
    if let Some(tr_tkey) = resolved_trait_tkey
        && let Some(all_tr_methods) = reg.trait_all_methods.get(tr_tkey)
    {
        for tm in all_tr_methods {
            if !rec.methods.iter().any(|m| m.name == tm.name) {
                provided.push((tm.name.clone(), tm.self_kind));
            }
        }
    }
    provided
}

fn resolve_trait_target_tkey_or_alias(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    reg: &TypeAndMethodRegistries,
) -> Option<(TypeKey, bool)> {
    if !matches!(
        rec.target_kind,
        ImplTargetKind::Allowlisted
            | ImplTargetKind::RefInnerAllowlisted
            | ImplTargetKind::WrappedInnerAllowlisted
    ) || rec.target_name.is_empty()
        || is_builtin_type(&rec.target_name)
    {
        return None;
    }
    if let Some(direct) = resolve_owner_type_segs_to_tkey(
        gctx,
        impl_file,
        &rec.scope,
        &rec.target_segs,
        &reg.type_defs_unique_in_crate,
        false,
    ) {
        return Some((direct, false));
    }
    if rec.target_segs.len() == 1 {
        let last_name = rec.target_segs[0].as_str();
        let alias_key = (
            impl_file,
            rec.scope.inline_mods.clone(),
            last_name.to_owned(),
        );
        if active_type_def_kind(
            &gctx.ctx.sidecars[impl_file],
            &rec.scope.inline_mods,
            last_name,
        ) == Some(TypeDefKind::TypeAlias)
            && let Some(Some(target_tkey)) = reg.resolved_type_aliases.get(&alias_key)
        {
            return Some((target_tkey.clone(), true));
        }
    }
    if let Some((loc, tail)) =
        resolve_qualified_item_segs(gctx, impl_file, &rec.scope, &rec.target_segs)
        && tail.len() == 1
        && active_type_def_kind(&gctx.ctx.sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
            == Some(TypeDefKind::TypeAlias)
    {
        let alias_key = (loc.file_idx, loc.inline_mod, tail[0].clone());
        if let Some(Some(target_tkey)) = reg.resolved_type_aliases.get(&alias_key) {
            return Some((target_tkey.clone(), true));
        }
    }
    None
}

fn register_inherent_impl_record(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    reg: &mut TypeAndMethodRegistries,
) {
    if rec.target_ref_kind != ImplTargetRefKind::Value {
        return;
    }
    let resolved_tkey =
        resolve_impl_target_type_key(gctx, impl_file, rec, &reg.type_defs_unique_in_crate);
    let resolved_form = resolved_tkey.as_ref().map(|tkey| {
        let decl_arity = gctx.ctx.sidecars[tkey.0]
            .type_generic_arity
            .get(&(tkey.1.clone(), tkey.2.clone()))
            .copied()
            .unwrap_or(0);
        match &rec.inherent_form {
            InherentImplForm::Unconstrained { arity } if *arity == decl_arity => {
                Some((false, Ok(())))
            }
            InherentImplForm::Bounded { arity } if *arity == decl_arity => Some((true, Ok(()))),
            InherentImplForm::Concrete(raw_args) if raw_args.len() == decl_arity => {
                resolve_raw_type_args_list(
                    gctx,
                    impl_file,
                    &rec.scope,
                    raw_args,
                    &reg.type_defs_unique_in_crate,
                    &reg.resolved_type_aliases,
                )
                .map(|args| (false, Err(args)))
            }
            _ => None,
        }
    });
    let form_constrained = resolved_form
        .as_ref()
        .and_then(|o| o.as_ref().map(|(c, _)| *c))
        .unwrap_or(false);
    for m in &rec.methods {
        let cand = InherentCandidate {
            impl_file,
            impl_inline_mod: rec.scope.inline_mods.clone(),
            self_kind: m.self_kind,
            vis: m.vis.clone(),
            is_constrained: form_constrained,
        };
        if let Some(tkey) = resolved_tkey.as_ref() {
            let mkey = (tkey.clone(), m.name.clone());
            match resolved_form.as_ref().and_then(Option::as_ref) {
                Some((_, Ok(()))) => {
                    record_inherent_method_unconstrained(&mut reg.inherent_methods, mkey, cand);
                }
                Some((_, Err(concrete_args))) => {
                    record_inherent_method_concrete(
                        &mut reg.inherent_methods,
                        mkey,
                        concrete_args.clone(),
                        cand,
                    );
                }
                None => {
                    reg.inherent_methods
                        .insert(mkey, InherentMethodEntry::Ambiguous);
                }
            }
            if tkey.0 != impl_file {
                reg.cross_file_impls
                    .push((tkey.0, impl_file, tkey.2.clone(), m.name.clone()));
            }
        } else if rec.target_kind == ImplTargetKind::Allowlisted {
            if matches!(rec.inherent_form, InherentImplForm::ConstrainedOrComplex) {
                continue;
            }
            record_local_self_method(
                &mut reg.local_self_methods,
                (
                    impl_file,
                    rec.scope.inline_mods.clone(),
                    rec.target_segs.clone(),
                    m.name.clone(),
                ),
                cand,
            );
        }
    }
}

fn push_unique_name(vec: &mut CountedVec<String>, name: &str) {
    if !name.is_empty() && !vec.iter().any(|existing| existing == name) {
        vec.push(name.to_owned());
    }
}

#[allow(clippy::too_many_lines)]
fn register_trait_impl_record(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    reg: &mut TypeAndMethodRegistries,
) {
    let resolved_trait_tkey = rec.trait_segs.as_deref().and_then(|ts| {
        resolve_type_segs_to_tkey(
            gctx,
            impl_file,
            &rec.scope,
            ts,
            &reg.type_defs_unique_in_crate,
            true,
        )
        .filter(|tk| {
            active_type_def_kind(&gctx.ctx.sidecars[tk.0], &tk.1, &tk.2) == Some(TypeDefKind::Trait)
        })
    });
    let known_std = if resolved_trait_tkey.is_none() {
        rec.trait_segs
            .as_deref()
            .and_then(known_external_trait_methods)
    } else {
        None
    };
    let provided_methods = collect_provided_trait_methods(rec, resolved_trait_tkey.as_ref(), reg);
    if rec.target_kind == ImplTargetKind::BlanketTypeParam {
        for &(impl_cid, _) in &gctx.layout.file_unit_mods[impl_file] {
            for (m_name, self_kind) in &provided_methods {
                if let Some(ck) = trait_candidate_kind(*self_kind, rec.target_ref_kind) {
                    reg.raw_blanket_trait_methods
                        .entry(m_name.clone())
                        .or_default()
                        .entry(impl_cid)
                        .or_default()
                        .merge(TraitCandMask::from_kind(ck));
                }
            }
            if let Some(std_methods) = known_std {
                for &m_name in std_methods {
                    if !rec.methods.iter().any(|m| m.name == m_name) {
                        reg.raw_blanket_trait_methods
                            .entry(m_name.to_owned())
                            .or_default()
                            .entry(impl_cid)
                            .or_default()
                            .merge(TraitCandMask::from_kind(TraitCandidateKind::Poison));
                    }
                }
            } else if resolved_trait_tkey.is_none() {
                reg.unknown_ext_blanket_crates.insert(impl_cid, true);
            }
        }
        return;
    }

    let resolved_target = resolve_trait_target_tkey_or_alias(gctx, impl_file, rec, reg);
    if let Some((s_tkey, via_alias)) = resolved_target {
        if rec.target_ref_kind == ImplTargetRefKind::Value && !via_alias {
            for m in &rec.methods {
                if s_tkey.0 != impl_file {
                    reg.cross_file_impls.push((
                        s_tkey.0,
                        impl_file,
                        s_tkey.2.clone(),
                        m.name.clone(),
                    ));
                }
            }
            if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
                record_concrete_trait_impl(
                    &mut reg.concrete_trait_impls,
                    (s_tkey.clone(), tr_tkey.clone()),
                    impl_file,
                    &rec.methods,
                );
            }
        }
        let is_wrapped_or_alias =
            via_alias || rec.target_kind == ImplTargetKind::WrappedInnerAllowlisted;
        for (m_name, self_kind) in &provided_methods {
            let cand_mask = if is_wrapped_or_alias {
                TraitCandMask::from_kind(TraitCandidateKind::Poison)
            } else if let Some(ck) = trait_candidate_kind(*self_kind, rec.target_ref_kind) {
                TraitCandMask::from_kind(ck)
            } else {
                TraitCandMask::default()
            };
            if cand_mask.0 != 0 {
                reg.type_trait_candidates
                    .entry((s_tkey.clone(), m_name.clone()))
                    .or_default()
                    .merge(cand_mask);
            }
        }
        if let Some(std_methods) = known_std {
            let def_mask = TraitCandMask::from_kind(TraitCandidateKind::Poison);
            for &m_name in std_methods {
                if is_wrapped_or_alias || !rec.methods.iter().any(|m| m.name == m_name) {
                    reg.type_trait_candidates
                        .entry((s_tkey.clone(), m_name.to_owned()))
                        .or_default()
                        .merge(def_mask);
                }
            }
        } else if resolved_trait_tkey.is_none() {
            if is_wrapped_or_alias {
                reg.poisoned_types.insert(s_tkey, true);
            } else if let Some(tr_last) = rec
                .trait_segs
                .as_deref()
                .and_then(|ts| ts.last().map(AstPathSeg::as_str))
            {
                let entry = reg.types_with_unknown_ext_trait.entry(s_tkey).or_default();
                push_unique_name(entry, tr_last);
            }
        }
    } else {
        if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
            for m in &rec.methods {
                reg.trait_has_unkeyed_override
                    .insert((tr_tkey.clone(), m.name.clone()), true);
            }
        }
        if rec.target_kind != ImplTargetKind::ConcreteBuiltin {
            let poison = TraitCandMask::from_kind(TraitCandidateKind::Poison);
            for &(impl_cid, _) in &gctx.layout.file_unit_mods[impl_file] {
                for (m_name, _) in &provided_methods {
                    reg.raw_blanket_trait_methods
                        .entry(m_name.clone())
                        .or_default()
                        .entry(impl_cid)
                        .or_default()
                        .merge(poison);
                }
                if let Some(std_methods) = known_std {
                    for &m_name in std_methods {
                        reg.raw_blanket_trait_methods
                            .entry(m_name.to_owned())
                            .or_default()
                            .entry(impl_cid)
                            .or_default()
                            .merge(poison);
                    }
                } else if resolved_trait_tkey.is_none() {
                    reg.unknown_ext_blanket_crates.insert(impl_cid, true);
                }
            }
        }
    }
}

fn register_file_impl_records(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    sc: &RustFileSidecar,
    reg: &mut TypeAndMethodRegistries,
) {
    for rec in &sc.impl_records {
        if rec.is_trait_impl {
            register_trait_impl_record(gctx, impl_file, rec, reg);
        } else {
            register_inherent_impl_record(gctx, impl_file, rec, reg);
        }
    }
}

fn compute_blanket_methods_by_crate(
    layout: &CargoLayout,
    raw_blanket: &CountedMap<String, CountedMap<usize, TraitCandMask>>,
    raw_unknown_crates: &CountedMap<usize, bool>,
) -> (
    CountedVec<CountedMap<String, TraitCandMask>>,
    CountedMap<usize, bool>,
) {
    let n_crates = layout.crates.len();
    let mut adj: Vec<Vec<usize>> = vec![Vec::new(); n_crates];
    for (cid, cm) in layout.crates.iter().enumerate() {
        if !cm.has_cargo_toml {
            continue;
        }
        let mut seen: HashMap<usize, bool> = HashMap::new();
        for ident in cm.dep_crates.keys() {
            if let Some(dep_cid) = layout.dep_crate_for_ident(cid, ident)
                && seen.insert(dep_cid, true).is_none()
            {
                adj[cid].push(dep_cid);
            }
        }
        for path_dir in cm.dep_path_dirs.values() {
            if let Some(&dep_cid) = layout.lib_by_pkg_dir.get(path_dir)
                && seen.insert(dep_cid, true).is_none()
            {
                adj[cid].push(dep_cid);
            }
        }
    }
    let mut reachable: Vec<HashMap<usize, bool>> = Vec::with_capacity(n_crates);
    for cid in 0..n_crates {
        let mut seen: HashMap<usize, bool> = HashMap::new();
        if layout.crates[cid].has_cargo_toml {
            let mut q = VecDeque::new();
            seen.insert(cid, true);
            q.push_back(cid);
            while let Some(cur) = q.pop_front() {
                for &nxt in &adj[cur] {
                    if seen.insert(nxt, true).is_none() {
                        q.push_back(nxt);
                    }
                }
            }
        } else {
            for other in 0..n_crates {
                seen.insert(other, true);
            }
        }
        reachable.push(seen);
    }

    let mut by_crate: Vec<CountedMap<String, TraitCandMask>> =
        (0..n_crates).map(|_| CountedMap::new()).collect();
    for (m_name, per_impl_cid) in raw_blanket {
        for (caller_cid, reach) in reachable.iter().enumerate() {
            let mut mask = TraitCandMask::default();
            for (&impl_cid, &m) in per_impl_cid {
                if reach.contains_key(&impl_cid) {
                    mask.merge(m);
                }
            }
            if mask.0 != 0 {
                by_crate[caller_cid].insert(m_name.clone(), mask);
            }
        }
    }
    let mut unknown_by_crate = CountedMap::new();
    for (caller_cid, reach) in reachable.iter().enumerate() {
        if raw_unknown_crates
            .keys()
            .any(|impl_cid| reach.contains_key(impl_cid))
        {
            unknown_by_crate.insert(caller_cid, true);
        }
    }
    (CountedVec::from_vec(by_crate), unknown_by_crate)
}

fn build_resolved_type_aliases(
    gctx: &GlobLookupCtx<'_>,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
) -> CountedMap<TypeKey, Option<TypeKey>> {
    let mut direct_edges: Vec<(TypeKey, usize, LexicalScope, Vec<AstPathSeg>)> = Vec::new();
    let mut resolved: CountedMap<TypeKey, Option<TypeKey>> = CountedMap::new();
    for (idx, sc) in sidecars.iter().enumerate() {
        for (inline_mod, alias_name, scope, segs) in &sc.type_alias_targets {
            let key = (idx, inline_mod.clone(), alias_name.clone());
            if sc
                .duplicate_type_defs
                .contains_key(&(inline_mod.clone(), alias_name.clone()))
            {
                resolved.insert(key, None);
                continue;
            }
            if let Some(target_tk) =
                resolve_owner_type_segs_to_tkey(gctx, idx, scope, segs, unique_types, false)
            {
                resolved.insert(key, Some(target_tk));
            } else {
                direct_edges.push((key, idx, scope.clone(), segs.clone()));
            }
        }
    }
    for _ in 0..MAX_REEXPORT_HOPS {
        let mut changed = false;
        for (key, idx, scope, segs) in &direct_edges {
            if resolved.contains_key(key) {
                continue;
            }
            let next_alias_key = if segs.len() == 1 {
                Some((*idx, scope.inline_mods.clone(), segs[0].as_str().to_owned()))
            } else if let Some((loc, tail)) = resolve_qualified_item_segs(gctx, *idx, scope, segs)
                && tail.len() == 1
            {
                Some((loc.file_idx, loc.inline_mod, tail[0].clone()))
            } else {
                None
            };
            if let Some(ak) = next_alias_key
                && let Some(Some(target_tk)) = resolved.get(&ak).cloned()
            {
                resolved.insert(key.clone(), Some(target_tk));
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    resolved
}

fn build_type_and_method_registries(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    use_tables: &UseTables,
) -> TypeAndMethodRegistries {
    let mut reg = TypeAndMethodRegistries {
        inherent_methods: CountedMap::new(),
        local_self_methods: CountedMap::new(),
        trait_methods: CountedMap::new(),
        trait_all_methods: CountedMap::new(),
        concrete_trait_impls: CountedMap::new(),
        type_trait_candidates: CountedMap::new(),
        raw_blanket_trait_methods: CountedMap::new(),
        blanket_methods_by_crate: CountedVec::new(),
        poisoned_types: CountedMap::new(),
        types_with_unknown_ext_trait: CountedMap::new(),
        unknown_ext_blanket_crates: CountedMap::new(),
        trait_has_unkeyed_override: CountedMap::new(),
        type_defs_unique_in_crate: CountedMap::new(),
        func_defs_unique_in_crate: CountedMap::new(),
        typed_struct_fields: CountedMap::new(),
        typed_free_fn_returns: CountedMap::new(),
        typed_method_returns: CountedMap::new(),
        crate_macro_defs: CountedMap::new(),
        resolved_type_aliases: CountedMap::new(),
        cross_file_impls: Vec::new(),
    };

    for (idx, sc) in sidecars.iter().enumerate() {
        let mut seen_cids: HashMap<usize, bool> = HashMap::new();
        for &(cid, _) in &layout.file_unit_mods[idx] {
            if seen_cids.insert(cid, true).is_none() {
                index_sidecar_defs_into_registries(idx, cid, sc, &mut reg);
            }
        }
        for (inline_mod, sname, fname, tref, sf) in &sc.struct_typed_fields {
            record_typed_struct_field(
                &mut reg.typed_struct_fields,
                ((idx, inline_mod.clone(), sname.clone()), fname.clone()),
                idx,
                tref.clone(),
                *sf,
            );
        }
    }
    collect_crate_macro_defs(layout, sidecars, &mut reg);

    let rctx = ReexportCtx {
        sidecars,
        reexports: &use_tables.reexports,
        pub_glob_edges: &use_tables.pub_glob_edges,
        glob_memo: &use_tables.glob_memo,
    };
    let gctx = GlobLookupCtx {
        layout,
        ctx: &rctx,
        scoped_use_bindings: use_tables.scoped_use_bindings.as_counted_slice(),
        local_mod_globs: use_tables.local_mod_globs.as_counted_slice(),
        block_mod_globs: use_tables.block_mod_globs.as_counted_slice(),
        external_globs: use_tables.external_globs.as_counted_slice(),
    };

    reg.resolved_type_aliases =
        build_resolved_type_aliases(&gctx, sidecars, &reg.type_defs_unique_in_crate);

    for (impl_file, sc) in sidecars.iter().enumerate() {
        register_file_impl_records(&gctx, impl_file, sc, &mut reg);
        for ret in &sc.typed_fn_returns {
            if let Some(owner_segs) = ret.owner_segs.as_deref() {
                if let Some(tkey) = resolve_owner_type_segs_to_tkey(
                    &gctx,
                    impl_file,
                    &ret.scope,
                    owner_segs,
                    &reg.type_defs_unique_in_crate,
                    true,
                ) {
                    record_typed_method_return(
                        &mut reg.typed_method_returns,
                        (tkey, ret.fn_name.clone()),
                        impl_file,
                        ret.clone(),
                    );
                }
            } else {
                record_typed_free_fn_return(
                    &mut reg.typed_free_fn_returns,
                    (
                        impl_file,
                        ret.scope.inline_mods.clone(),
                        ret.fn_name.clone(),
                    ),
                    ret.clone(),
                );
            }
        }
    }
    let (blankets, unknown_crates) = compute_blanket_methods_by_crate(
        layout,
        &reg.raw_blanket_trait_methods,
        &reg.unknown_ext_blanket_crates,
    );
    reg.blanket_methods_by_crate = blankets;
    reg.unknown_ext_blanket_crates = unknown_crates;

    reg
}

fn emit_cross_file_impl_defines(
    files: &[String],
    results: &mut [ParseResult],
    reg: &TypeAndMethodRegistries,
    file_cfgs: &[Option<String>],
    file_is_test: &[bool],
) {
    let mut emitted: HashMap<(usize, usize, String, String), bool> = HashMap::new();
    for (type_file, impl_file, parent, mname) in &reg.cross_file_impls {
        if emitted
            .insert(
                (*type_file, *impl_file, parent.clone(), mname.clone()),
                true,
            )
            .is_some()
        {
            continue;
        }
        let sym_meta = results[*impl_file].symbols.iter().find(|s| {
            s.symbol_type == SymbolType::Method
                && s.parent_symbol.as_deref() == Some(parent.as_str())
                && s.name == *mname
        });
        let Some(sym) = sym_meta else {
            continue;
        };
        let impl_kind = sym
            .metadata
            .get("impl_kind")
            .and_then(Value::as_str)
            .unwrap_or("inherent")
            .to_owned();
        let range = sym.range;

        let mut rel = Relationship::new(
            parent.clone(),
            format!("{parent}.{mname}"),
            RelationshipType::Defines,
            files[*type_file].clone(),
        );
        rel.target_file = Some(files[*impl_file].clone());
        rel.source_range = Some(range);
        let mut ann = Map::new();
        ann.insert("member_type".to_owned(), Value::String("method".to_owned()));
        ann.insert("cross_file".to_owned(), Value::Bool(true));
        ann.insert("impl_kind".to_owned(), Value::String(impl_kind));
        if let Some(cfg) = combine_cfg_predicates(
            file_cfgs[*type_file].as_deref(),
            file_cfgs[*impl_file].as_deref(),
        ) {
            ann.insert("cfg_gated".to_owned(), Value::Bool(true));
            ann.insert("cfg".to_owned(), Value::String(cfg));
        }
        if file_is_test[*type_file] || file_is_test[*impl_file] {
            ann.insert("is_test".to_owned(), Value::Bool(true));
        }
        rel.annotations = ann;
        results[*impl_file].relationships.push(rel);
    }
}

fn set_module_path_ann(rel: &mut Relationship, module_path: Option<&str>) {
    if let Some(mp) = module_path.filter(|s| !s.is_empty()) {
        rel.annotations
            .insert("module_path".to_owned(), Value::String(mp.to_owned()));
    }
}

fn slice_is_prefix(prefix: &[String], full: &[String]) -> bool {
    prefix.len() <= full.len() && prefix.iter().zip(full).all(|(a, b)| a == b)
}

fn slice_parent_is_prefix(full_mod: &[String], caller_full: &[String]) -> bool {
    !full_mod.is_empty()
        && full_mod.len() - 1 <= caller_full.len()
        && full_mod
            .iter()
            .take(full_mod.len() - 1)
            .zip(caller_full)
            .all(|(a, b)| a == b)
}

fn resolve_pub_in_mod(impl_full: &[String], segs: &[AstPathSeg]) -> Option<Vec<String>> {
    let start_idx = usize::from(
        matches!(segs.first(), Some(AstPathSeg::ExternRoot))
            && matches!(segs.get(1), Some(AstPathSeg::Crate)),
    );
    match segs.get(start_idx)? {
        AstPathSeg::Crate => Some(segs_to_strings(segs.iter().skip(start_idx + 1))),
        AstPathSeg::SelfKw => {
            let mut out = impl_full.to_vec();
            out.extend(segs_to_strings(segs.iter().skip(start_idx + 1)));
            Some(out)
        }
        AstPathSeg::SuperKw => {
            let mut out = impl_full.to_vec();
            let mut idx = start_idx;
            while matches!(segs.get(idx), Some(AstPathSeg::SuperKw)) {
                out.pop()?;
                idx += 1;
            }
            out.extend(segs_to_strings(segs.iter().skip(idx)));
            Some(out)
        }
        AstPathSeg::Ident { .. } | AstPathSeg::ExternRoot => None,
    }
}

fn is_item_visible(
    layout: &CargoLayout,
    cand: &InherentCandidate,
    caller_file: usize,
    caller_inline_mods: &[String],
) -> bool {
    if matches!(cand.vis, ItemVis::Pub) {
        return true;
    }
    for (impl_cid, impl_base) in &layout.file_unit_mods[cand.impl_file] {
        for (caller_cid, caller_base) in &layout.file_unit_mods[caller_file] {
            if impl_cid != caller_cid {
                continue;
            }
            let mut impl_full = impl_base.clone();
            impl_full.extend(cand.impl_inline_mod.iter().cloned());
            let mut caller_full = caller_base.clone();
            caller_full.extend(caller_inline_mods.iter().cloned());
            let visible = match &cand.vis {
                ItemVis::Pub | ItemVis::PubCrate => true,
                ItemVis::Private => slice_is_prefix(&impl_full, &caller_full),
                ItemVis::PubSuper => slice_parent_is_prefix(&impl_full, &caller_full),
                ItemVis::PubIn(segs) => resolve_pub_in_mod(&impl_full, segs).is_some_and(|vis_m| {
                    slice_is_prefix(&vis_m, &impl_full) && slice_is_prefix(&vis_m, &caller_full)
                }),
            };
            if visible {
                return true;
            }
        }
    }
    false
}

fn raw_owner_type_args(segs: &[AstPathSeg]) -> Option<&[RawTypeArg]> {
    if segs.len() < 2 {
        return None;
    }
    match &segs[segs.len() - 2] {
        AstPathSeg::Ident { type_args, .. } => type_args.as_deref(),
        _ => None,
    }
}

fn resolve_seg_type_args(
    tables: &LinkTables<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    seg: Option<&AstPathSeg>,
) -> Option<Vec<ResolvedTypeArg>> {
    let AstPathSeg::Ident {
        type_args: Some(raw),
        ..
    } = seg?
    else {
        return None;
    };
    resolve_raw_type_args_in_tables(tables, file_idx, scope, Some(raw.as_slice()))
}

fn resolve_scoped_type_ref_args(
    tables: &LinkTables<'_>,
    decl_file: usize,
    tref: &ScopedTypeRef,
) -> Option<Vec<ResolvedTypeArg>> {
    resolve_seg_type_args(tables, decl_file, &tref.scope, tref.segs.last())
}

fn resolve_raw_type_args_in_tables(
    tables: &LinkTables<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw_args: Option<&[RawTypeArg]>,
) -> Option<Vec<ResolvedTypeArg>> {
    let raw = raw_args?;
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    resolve_raw_type_args_list(
        &gctx,
        file_idx,
        scope,
        raw,
        tables.type_defs_unique_in_crate,
        tables.resolved_type_aliases,
    )
}

fn select_inherent_candidate<'a>(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    entry: &'a InherentMethodEntry,
    resolved_args: Option<&[ResolvedTypeArg]>,
) -> Option<&'a InherentCandidate> {
    match entry {
        InherentMethodEntry::Ambiguous => None,
        InherentMethodEntry::UniqueUnconstrained(cand) => Some(cand),
        InherentMethodEntry::ConcreteList(list) => {
            let args = resolved_args?;
            let decl_arity = tables.sidecars[tkey.0]
                .type_generic_arity
                .get(&(tkey.1.clone(), tkey.2.clone()))
                .copied()
                .unwrap_or(0);
            if args.len() != decl_arity {
                return None;
            }
            list.iter()
                .find(|(a, _)| a.as_slice() == args)
                .map(|(_, cand)| cand)
        }
    }
}

fn caller_has_unknown_ext_trait_for(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    caller_file: usize,
    caller_scope: &LexicalScope,
    has_unknown_blanket: bool,
) -> bool {
    let unknown_traits = tables.types_with_unknown_ext_trait.get(tkey);
    if !has_unknown_blanket && unknown_traits.is_none() {
        return false;
    }
    let ext_globs = &tables.external_globs[caller_file];
    let ext_trait_globs = &tables.external_trait_glob_scopes[caller_file];
    let ext_any = &tables.external_trait_any_unknown[caller_file];
    let ext_names = &tables.external_trait_names[caller_file];

    for depth in 0..=caller_scope.block_ids.len() {
        inc_link_work_steps(1);
        let s = LexicalScope {
            inline_mods: caller_scope.inline_mods.clone(),
            block_ids: caller_scope.block_ids.iter().take(depth).copied().collect(),
        };
        if ext_globs.contains_key(&s) || ext_trait_globs.contains_key(&s) {
            return true;
        }
        if has_unknown_blanket && ext_any.contains_key(&s) {
            return true;
        }
        if let Some(traits) = unknown_traits {
            if traits.len() > 16 {
                if ext_any.contains_key(&s) {
                    return true;
                }
            } else if traits
                .iter()
                .any(|tr| ext_names.contains_key(&(s.clone(), tr.clone())))
            {
                return true;
            }
        }
    }
    if !tables.local_mod_globs[caller_file].is_empty()
        && let Some(traits) = unknown_traits
        && traits.len() <= 16
    {
        let ctx = reexport_ctx_from_tables(tables);
        let gctx = glob_ctx_from_tables(tables, &ctx);
        if traits.iter().any(|tr| {
            matches!(
                resolve_ident_in_scope_chain(
                    &gctx,
                    caller_file,
                    caller_scope,
                    tr,
                    IdentNs::TypeOrMod
                ),
                ScopedIdentHit::Binding(UseBinding::External) | ScopedIdentHit::Blocked
            )
        }) {
            return true;
        }
    }
    false
}

#[allow(clippy::too_many_arguments)]
fn inherent_method_dispatch_allowed(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    method: &str,
    cand: &InherentCandidate,
    caller_file: usize,
    caller_scope: &LexicalScope,
    eff_surface: SurfaceRefForm,
    behind_deref: bool,
) -> bool {
    if !matches!(
        cand.self_kind,
        SelfParamKind::ByValue | SelfParamKind::SharedRef | SelfParamKind::MutRef
    ) {
        return false;
    }
    if !is_item_visible(tables.layout, cand, caller_file, &caller_scope.inline_mods) {
        return false;
    }
    if tables.poisoned_types.get(tkey).copied().unwrap_or(false) {
        return false;
    }
    let is_copy = tables.sidecars[tkey.0]
        .copy_types
        .contains_key(&(tkey.1.clone(), tkey.2.clone()));

    let mut mask = TraitCandMask::default();
    if let Some(&m) = tables
        .type_trait_candidates
        .get(&(tkey.clone(), method.to_owned()))
    {
        mask.merge(m);
    }
    let mut has_unknown_blanket = false;
    for &(cid, _) in &tables.layout.file_unit_mods[caller_file] {
        if let Some(&m) = tables.blanket_methods_by_crate[cid].get(method) {
            mask.merge(m);
        }
        if tables
            .unknown_ext_blanket_crates
            .get(&cid)
            .copied()
            .unwrap_or(false)
        {
            has_unknown_blanket = true;
        }
    }
    if mask.has(TraitCandMask::POISON) {
        return false;
    }
    if caller_has_unknown_ext_trait_for(
        tables,
        tkey,
        caller_file,
        caller_scope,
        has_unknown_blanket,
    ) {
        return false;
    }
    if cand.is_constrained
        && (mask.0 != 0
            || has_unknown_blanket
            || tables.types_with_unknown_ext_trait.contains_key(tkey))
    {
        return false;
    }
    let has_by_val = mask.has(TraitCandMask::BY_VALUE);
    let has_shared_ref = mask.has(TraitCandMask::SHARED_REF);
    let has_mut_ref = mask.has(TraitCandMask::MUT_REF);
    let has_early_ref_step = mask.has(TraitCandMask::EARLY_REF_STEP);

    match eff_surface {
        SurfaceRefForm::Value { can_mut_borrow } => match cand.self_kind {
            SelfParamKind::ByValue => !behind_deref || is_copy,
            SelfParamKind::SharedRef => !has_by_val,
            SelfParamKind::MutRef => {
                can_mut_borrow && !has_by_val && !has_shared_ref && !has_early_ref_step
            }
            SelfParamKind::None | SelfParamKind::Arbitrary => false,
        },
        SurfaceRefForm::SharedRef => match cand.self_kind {
            SelfParamKind::ByValue => is_copy && !has_early_ref_step && !has_shared_ref,
            SelfParamKind::SharedRef => !has_early_ref_step,
            SelfParamKind::MutRef | SelfParamKind::None | SelfParamKind::Arbitrary => false,
        },
        SurfaceRefForm::MutRef => match cand.self_kind {
            SelfParamKind::ByValue => {
                is_copy && !has_early_ref_step && !has_mut_ref && !has_shared_ref
            }
            SelfParamKind::SharedRef => !has_mut_ref && !has_by_val && !has_early_ref_step,
            SelfParamKind::MutRef => !has_early_ref_step,
            SelfParamKind::None | SelfParamKind::Arbitrary => false,
        },
        SurfaceRefForm::Unknown { pat_is_mut } => match cand.self_kind {
            SelfParamKind::ByValue => {
                is_copy && !has_early_ref_step && !has_shared_ref && !has_mut_ref
            }
            SelfParamKind::SharedRef => !has_by_val && !has_mut_ref && !has_early_ref_step,
            SelfParamKind::MutRef => {
                pat_is_mut == Some(true)
                    && !has_by_val
                    && !has_shared_ref
                    && !has_mut_ref
                    && !has_early_ref_step
            }
            SelfParamKind::None | SelfParamKind::Arbitrary => false,
        },
    }
}

#[allow(clippy::too_many_arguments)]
fn bind_two_seg_item(
    tables: &LinkTables<'_>,
    caller: (usize, &LexicalScope),
    rel: &mut Relationship,
    loc: &ModLoc,
    owner: &str,
    member: &str,
    owner_raw_args: Option<&[RawTypeArg]>,
    module_path: Option<&str>,
) -> Option<usize> {
    rel.target_symbol = format!("{owner}.{member}");
    let sc = &tables.sidecars[loc.file_idx];
    if sc.scoped_enum_variants.contains_key(&(
        loc.inline_mod.clone(),
        owner.to_owned(),
        member.to_owned(),
    )) {
        if rel.relationship_type == RelationshipType::Calls {
            rel.annotations
                .insert("is_constructor".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("variant_of".to_owned(), Value::String(owner.to_owned()));
            if !is_builtin_type(owner) {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(owner.to_owned()));
            }
        }
        set_module_path_ann(rel, module_path);
        return Some(loc.file_idx);
    }

    match active_type_def_kind(sc, &loc.inline_mod, owner) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel.relationship_type == RelationshipType::Calls {
                let tkey = (loc.file_idx, loc.inline_mod.clone(), owner.to_owned());
                let mkey = (tkey.clone(), member.to_owned());
                let resolved_args =
                    resolve_raw_type_args_in_tables(tables, caller.0, caller.1, owner_raw_args);
                match tables.inherent_methods.get(&mkey).and_then(|entry| {
                    select_inherent_candidate(tables, &tkey, entry, resolved_args.as_deref())
                }) {
                    Some(cand)
                        if is_item_visible(
                            tables.layout,
                            cand,
                            caller.0,
                            &caller.1.inline_mods,
                        ) && !(cand.is_constrained
                            && (tables.type_trait_candidates.contains_key(&mkey)
                                || tables.poisoned_types.get(&tkey).copied().unwrap_or(false)
                                || tables.types_with_unknown_ext_trait.contains_key(&tkey))) =>
                    {
                        set_module_path_ann(rel, module_path);
                        if !is_builtin_type(owner) {
                            rel.annotations.insert(
                                "receiver_type".to_owned(),
                                Value::String(owner.to_owned()),
                            );
                        }
                        Some(cand.impl_file)
                    }
                    _ => None,
                }
            } else {
                set_module_path_ann(rel, module_path);
                Some(loc.file_idx)
            }
        }
        Some(TypeDefKind::Trait) => {
            let tkey = (
                (loc.file_idx, loc.inline_mod.clone(), owner.to_owned()),
                member.to_owned(),
            );
            let &tr_file = tables.trait_methods.get(&tkey)?;
            set_module_path_ann(rel, module_path);
            if !is_builtin_type(owner) {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(owner.to_owned()));
            }
            Some(tr_file)
        }
        Some(TypeDefKind::TypeAlias) | None => None,
    }
}

#[allow(clippy::too_many_arguments)]
fn bind_resolved_item(
    tables: &LinkTables<'_>,
    caller: (usize, &LexicalScope),
    rel: &mut Relationship,
    loc: &ModLoc,
    final_tail: &[String],
    owner_raw_args: Option<&[RawTypeArg]>,
    module_path: Option<&str>,
) -> Option<usize> {
    if final_tail.is_empty() || final_tail.len() >= 3 {
        return None;
    }
    if final_tail.len() == 2 {
        return bind_two_seg_item(
            tables,
            caller,
            rel,
            loc,
            &final_tail[0],
            &final_tail[1],
            owner_raw_args,
            module_path,
        );
    }
    let single = &final_tail[0];
    if rel.relationship_type == RelationshipType::Calls {
        match active_value_def_kind(&tables.sidecars[loc.file_idx], &loc.inline_mod, single) {
            Some(ValueDefKind::TupleStruct) => {
                rel.target_symbol.clone_from(single);
                set_module_path_ann(rel, module_path);
                rel.annotations
                    .insert("is_constructor".to_owned(), Value::Bool(true));
                if !is_builtin_type(single) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(single.clone()));
                }
                Some(loc.file_idx)
            }
            Some(ValueDefKind::Function) => {
                rel.target_symbol.clone_from(single);
                set_module_path_ann(rel, module_path);
                Some(loc.file_idx)
            }
            None => None,
        }
    } else if mod_loc_defines(tables.sidecars, loc, single) {
        rel.target_symbol.clone_from(single);
        set_module_path_ann(rel, module_path);
        Some(loc.file_idx)
    } else {
        None
    }
}

fn glob_ctx_from_tables<'a>(
    tables: &'a LinkTables<'a>,
    ctx: &'a ReexportCtx<'a>,
) -> GlobLookupCtx<'a> {
    GlobLookupCtx {
        layout: tables.layout,
        ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
        block_mod_globs: tables.block_mod_globs,
        external_globs: tables.external_globs,
    }
}

fn resolve_qualified_item_segs(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
) -> Option<(ModLoc, Vec<String>)> {
    if segs.len() < 2 {
        return None;
    }
    if let Some(AstPathSeg::Ident {
        name: head,
        has_generics,
        ..
    }) = segs.first()
        && !matches!(head.as_str(), "crate" | "self" | "super")
    {
        match resolve_ident_in_scope_chain(gctx, src_idx, scope, head, IdentNs::TypeOrMod) {
            ScopedIdentHit::Blocked => return None,
            ScopedIdentHit::LocalModDef => {
                if segs.len() == 2 {
                    let here = ModLoc {
                        cid: gctx.layout.file_crate[src_idx],
                        file_idx: src_idx,
                        inline_mod: scope.inline_mods.clone(),
                    };
                    if mod_loc_defines(gctx.ctx.sidecars, &here, head) {
                        return Some((here, segs_to_strings(segs.iter())));
                    }
                }
            }
            ScopedIdentHit::Binding(binding) => {
                return match binding {
                    UseBinding::Module(loc) if !*has_generics => {
                        let base_mod = gctx.layout.loc_full_mod_path(&loc);
                        let (mod_loc, tail_start) = if let Some((sub_loc, k)) =
                            gctx.layout.longest_mod_match(
                                loc.cid,
                                &base_mod,
                                segs,
                                1,
                                segs.len().saturating_sub(2),
                                gctx.ctx,
                            ) {
                            (sub_loc, 1 + k)
                        } else {
                            (loc, 1)
                        };
                        let tail = segs_to_strings(segs.iter().skip(tail_start));
                        match follow_reexport_from_caller(
                            gctx.layout,
                            (src_idx, &scope.inline_mods),
                            &mod_loc,
                            &tail,
                            gctx.scoped_use_bindings,
                            gctx.local_mod_globs,
                            gctx.ctx,
                        ) {
                            ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
                            ReexportOutcome::Unresolved => None,
                        }
                    }
                    UseBinding::Item { loc, item_segs } => {
                        let mut combined = item_segs;
                        combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
                        match follow_reexport_from_caller(
                            gctx.layout,
                            (src_idx, &scope.inline_mods),
                            &loc,
                            &combined,
                            gctx.scoped_use_bindings,
                            gctx.local_mod_globs,
                            gctx.ctx,
                        ) {
                            ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
                            ReexportOutcome::Unresolved => None,
                        }
                    }
                    UseBinding::External | UseBinding::LocalShadow | UseBinding::Module(_) => None,
                };
            }
            ScopedIdentHit::NotFound => {}
        }
    }

    let res = resolve_module_segs(
        gctx.layout,
        src_idx,
        &scope.inline_mods,
        segs,
        true,
        gctx.ctx,
    )?;
    match follow_reexport_from_caller(
        gctx.layout,
        (src_idx, &scope.inline_mods),
        &res.loc,
        &res.tail,
        gctx.scoped_use_bindings,
        gctx.local_mod_globs,
        gctx.ctx,
    ) {
        ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
        ReexportOutcome::Unresolved => None,
    }
}

fn dispatch_use_binding_for_rel(
    tables: &LinkTables<'_>,
    caller: (usize, &LexicalScope),
    binding: &UseBinding,
    segs: &[AstPathSeg],
    has_generics: bool,
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
) -> Option<usize> {
    let caller_inline = (caller.0, caller.1.inline_mods.as_slice());
    let owner_args = raw_owner_type_args(segs);
    match binding {
        UseBinding::External | UseBinding::LocalShadow => None,
        UseBinding::Module(loc) => {
            if has_generics || segs.len() < 2 {
                return None;
            }
            let base_mod = tables.layout.loc_full_mod_path(loc);
            let (mod_loc, tail_start) = if let Some((sub_loc, k)) = tables.layout.longest_mod_match(
                loc.cid,
                &base_mod,
                segs,
                1,
                segs.len().saturating_sub(2),
                ctx,
            ) {
                (sub_loc, 1 + k)
            } else {
                (loc.clone(), 1)
            };
            let tail = segs_to_strings(segs.iter().skip(tail_start));
            let label = tables.layout.loc_full_mod_path(&mod_loc).join(".");
            match follow_reexport_from_caller(
                tables.layout,
                caller_inline,
                &mod_loc,
                &tail,
                tables.scoped_use_bindings,
                tables.local_mod_globs,
                ctx,
            ) {
                ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                    tables,
                    caller,
                    rel,
                    &final_loc,
                    &final_tail,
                    owner_args,
                    (!label.is_empty()).then_some(label.as_str()),
                ),
                ReexportOutcome::Unresolved => {
                    if tail.len() == 2 {
                        rel.target_symbol = format!("{}.{}", tail[0], tail[1]);
                    }
                    None
                }
            }
        }
        UseBinding::Item { loc, item_segs } => {
            let mut combined = item_segs.clone();
            combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
            match follow_reexport_from_caller(
                tables.layout,
                caller_inline,
                loc,
                &combined,
                tables.scoped_use_bindings,
                tables.local_mod_globs,
                ctx,
            ) {
                ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                    tables,
                    caller,
                    rel,
                    &final_loc,
                    &final_tail,
                    owner_args,
                    None,
                ),
                ReexportOutcome::Unresolved => {
                    if combined.len() == 2 {
                        rel.target_symbol = format!("{}.{}", combined[0], combined[1]);
                    }
                    None
                }
            }
        }
    }
}

enum DirectStep {
    Handled(Option<usize>),
    FallThrough,
}

fn try_resolve_self_assoc_rel(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
    rel: &mut Relationship,
) -> DirectStep {
    if segs.len() < 2 {
        return DirectStep::FallThrough;
    }
    let right = segs[segs.len() - 1].as_str();
    let owner_vec: Vec<AstPathSeg> = segs.iter().take(segs.len() - 1).cloned().collect();
    if owner_vec.len() == 1 {
        let left = owner_vec[0].as_str();
        if tables.sidecars[src_idx]
            .scoped_enum_variants
            .contains_key(&(scope.inline_mods.clone(), left.to_owned(), right.to_owned()))
        {
            rel.target_symbol = format!("{left}.{right}");
            if rel.relationship_type == RelationshipType::Calls {
                rel.annotations
                    .insert("is_constructor".to_owned(), Value::Bool(true));
                rel.annotations
                    .insert("variant_of".to_owned(), Value::String(left.to_owned()));
                if !is_builtin_type(left) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
                }
            }
            return DirectStep::Handled(Some(src_idx));
        }
        if let Some(TypeDefKind::Struct | TypeDefKind::Enum) =
            active_type_def_kind(&tables.sidecars[src_idx], &scope.inline_mods, left)
        {
            let tkey = (src_idx, scope.inline_mods.clone(), left.to_owned());
            let mkey = (tkey.clone(), right.to_owned());
            let owner_args = match &owner_vec[0] {
                AstPathSeg::Ident { type_args, .. } => type_args.as_deref(),
                _ => None,
            };
            let resolved_args = resolve_raw_type_args_in_tables(tables, src_idx, scope, owner_args);
            rel.target_symbol = format!("{left}.{right}");
            return match tables.inherent_methods.get(&mkey).and_then(|entry| {
                select_inherent_candidate(tables, &tkey, entry, resolved_args.as_deref())
            }) {
                Some(cand) if is_item_visible(tables.layout, cand, src_idx, &scope.inline_mods) => {
                    if !is_builtin_type(left) {
                        rel.annotations
                            .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
                    }
                    DirectStep::Handled(Some(cand.impl_file))
                }
                _ => DirectStep::Handled(None),
            };
        }
    }
    let last_name = owner_vec.last().map_or("", AstPathSeg::as_str).to_owned();
    let key = (
        src_idx,
        scope.inline_mods.clone(),
        owner_vec,
        right.to_owned(),
    );
    match tables.local_self_methods.get(&key) {
        Some(target) => {
            rel.target_symbol = format!("{last_name}.{right}");
            match target {
                InherentMethodEntry::UniqueUnconstrained(cand)
                    if is_item_visible(tables.layout, cand, src_idx, &scope.inline_mods) =>
                {
                    if !is_builtin_type(&last_name) {
                        rel.annotations
                            .insert("receiver_type".to_owned(), Value::String(last_name));
                    }
                    DirectStep::Handled(Some(cand.impl_file))
                }
                _ => DirectStep::Handled(None),
            }
        }
        None => DirectStep::FallThrough,
    }
}

fn try_resolve_enum_glob_call(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    name: &str,
    rel: &mut Relationship,
) -> DirectStep {
    let Some(entries) = tables.local_enum_globs.get(src_idx) else {
        return DirectStep::FallThrough;
    };
    let mut matched: Option<(&ModLoc, &str)> = None;
    for (gscope, eloc, ename) in entries {
        inc_link_work_steps(1);
        if gscope.inline_mods != scope.inline_mods
            || !block_scope_encloses(&gscope.block_ids, &scope.block_ids)
        {
            continue;
        }
        if !tables.sidecars[eloc.file_idx]
            .scoped_enum_variants
            .contains_key(&(eloc.inline_mod.clone(), ename.clone(), name.to_owned()))
        {
            continue;
        }
        if let Some((prev_loc, prev_name)) = matched {
            if prev_loc != eloc || prev_name != ename.as_str() {
                return DirectStep::Handled(None);
            }
        } else {
            matched = Some((eloc, ename.as_str()));
        }
    }
    let Some((eloc, ename)) = matched else {
        return DirectStep::FallThrough;
    };
    rel.target_symbol = format!("{ename}.{name}");
    if rel.relationship_type == RelationshipType::Calls {
        rel.annotations
            .insert("is_constructor".to_owned(), Value::Bool(true));
        rel.annotations
            .insert("variant_of".to_owned(), Value::String(ename.to_owned()));
        if !is_builtin_type(ename) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(ename.to_owned()));
        }
    }
    DirectStep::Handled(Some(eloc.file_idx))
}

fn try_resolve_scoped_head_in_chain(
    tables: &LinkTables<'_>,
    gctx: &GlobLookupCtx<'_>,
    ctx: &ReexportCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
    rel: &mut Relationship,
) -> DirectStep {
    let Some(AstPathSeg::Ident {
        name: head_name,
        has_generics,
        ..
    }) = segs.first()
    else {
        return DirectStep::FallThrough;
    };
    if matches!(head_name.as_str(), "crate" | "self" | "super") {
        return DirectStep::FallThrough;
    }
    let ns = if segs.len() == 1 && rel.relationship_type == RelationshipType::Calls {
        IdentNs::Value
    } else {
        IdentNs::TypeOrMod
    };
    match resolve_ident_in_scope_chain(gctx, src_idx, scope, head_name, ns) {
        ScopedIdentHit::Blocked => DirectStep::Handled(None),
        ScopedIdentHit::Binding(binding) => DirectStep::Handled(dispatch_use_binding_for_rel(
            tables,
            (src_idx, scope),
            &binding,
            segs,
            *has_generics,
            rel,
            ctx,
        )),
        ScopedIdentHit::LocalModDef => {
            if segs.len() <= 2 {
                let here = ModLoc {
                    cid: tables.layout.file_crate[src_idx],
                    file_idx: src_idx,
                    inline_mod: scope.inline_mods.clone(),
                };
                if mod_loc_defines(tables.sidecars, &here, head_name) {
                    let tail = segs_to_strings(segs.iter());
                    return DirectStep::Handled(bind_resolved_item(
                        tables,
                        (src_idx, scope),
                        rel,
                        &here,
                        &tail,
                        raw_owner_type_args(segs),
                        None,
                    ));
                }
            }
            DirectStep::FallThrough
        }
        ScopedIdentHit::NotFound => {
            if segs.len() == 1 {
                if !*has_generics
                    && !scope_is_glob_or_macro_opaque(
                        tables.external_globs,
                        tables.sidecars,
                        src_idx,
                        scope,
                    )
                    && let DirectStep::Handled(res) =
                        try_resolve_enum_glob_call(tables, src_idx, scope, head_name, rel)
                {
                    return DirectStep::Handled(res);
                }
                return DirectStep::Handled(None);
            }
            DirectStep::FallThrough
        }
    }
}

fn resolve_scoped_rel_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    fact: &AstRelFact,
    rel: &mut Relationship,
) -> Option<usize> {
    inc_link_work_steps(1);
    let AstRelFact::ScopedPath {
        segs,
        scope,
        via_self,
        head_is_type_param,
    } = fact
    else {
        return None;
    };
    if segs.is_empty() {
        return None;
    }
    rel.target_symbol = segs_to_strings(segs.iter()).join(".");
    if segs.len() >= MAX_RUST_PATH_SEGMENTS || *head_is_type_param {
        return None;
    }

    if *via_self
        && let DirectStep::Handled(hit) =
            try_resolve_self_assoc_rel(tables, src_idx, scope, segs, rel)
    {
        return hit;
    }

    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    if let DirectStep::Handled(hit) =
        try_resolve_scoped_head_in_chain(tables, &gctx, &ctx, src_idx, scope, segs, rel)
    {
        return hit;
    }

    if let Some(res) =
        resolve_module_segs(tables.layout, src_idx, &scope.inline_mods, segs, true, &ctx)
    {
        return match follow_reexport_from_caller(
            tables.layout,
            (src_idx, &scope.inline_mods),
            &res.loc,
            &res.tail,
            tables.scoped_use_bindings,
            tables.local_mod_globs,
            &ctx,
        ) {
            ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                tables,
                (src_idx, scope),
                rel,
                &final_loc,
                &final_tail,
                raw_owner_type_args(segs),
                res.module_path.as_deref(),
            ),
            ReexportOutcome::Unresolved => {
                if res.tail.len() == 2 {
                    rel.target_symbol = format!("{}.{}", res.tail[0], res.tail[1]);
                }
                None
            }
        };
    }

    None
}

fn resolve_nominal_path_from_binding(
    tables: &LinkTables<'_>,
    caller: (usize, &[String]),
    binding: UseBinding,
    segs: &[AstPathSeg],
    has_generics: bool,
    last: &str,
    ctx: &ReexportCtx<'_>,
) -> (Option<ModLoc>, String, Option<String>) {
    match binding {
        UseBinding::Module(loc) if !has_generics && segs.len() >= 2 => {
            let base_mod = tables.layout.loc_full_mod_path(&loc);
            let (mod_loc, tail_start) = if let Some((sub_loc, k)) = tables.layout.longest_mod_match(
                loc.cid,
                &base_mod,
                segs,
                1,
                segs.len().saturating_sub(2),
                ctx,
            ) {
                (sub_loc, 1 + k)
            } else {
                (loc, 1)
            };
            let tail = segs_to_strings(segs.iter().skip(tail_start));
            let label = tables.layout.loc_full_mod_path(&mod_loc).join(".");
            if let ReexportOutcome::Resolved(floc, ftail) = follow_reexport_from_caller(
                tables.layout,
                caller,
                &mod_loc,
                &tail,
                tables.scoped_use_bindings,
                tables.local_mod_globs,
                ctx,
            ) && ftail.len() == 1
            {
                return (
                    Some(floc),
                    ftail[0].clone(),
                    (!label.is_empty()).then_some(label),
                );
            }
            (None, last.to_owned(), None)
        }
        UseBinding::Item { loc, item_segs } => {
            let mut combined = item_segs;
            combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
            if let ReexportOutcome::Resolved(floc, ftail) = follow_reexport_from_caller(
                tables.layout,
                caller,
                &loc,
                &combined,
                tables.scoped_use_bindings,
                tables.local_mod_globs,
                ctx,
            ) && ftail.len() == 1
            {
                return (Some(floc), ftail[0].clone(), None);
            }
            (None, last.to_owned(), None)
        }
        UseBinding::External | UseBinding::LocalShadow | UseBinding::Module(_) => {
            (None, last.to_owned(), None)
        }
    }
}

fn resolve_nominal_path(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
) -> (Option<ModLoc>, String, Option<String>) {
    let last = segs.last().map_or("", AstPathSeg::as_str).to_owned();
    if segs.is_empty() {
        return (None, String::new(), None);
    }
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    if let Some(AstPathSeg::Ident {
        name: head_name,
        has_generics,
        ..
    }) = segs.first()
        && !matches!(head_name.as_str(), "crate" | "self" | "super")
    {
        match resolve_ident_in_scope_chain(&gctx, src_idx, scope, head_name, IdentNs::TypeOrMod) {
            ScopedIdentHit::Blocked => return (None, last, None),
            ScopedIdentHit::Binding(binding) => {
                return resolve_nominal_path_from_binding(
                    tables,
                    (src_idx, &scope.inline_mods),
                    binding,
                    segs,
                    *has_generics,
                    &last,
                    &ctx,
                );
            }
            ScopedIdentHit::LocalModDef => {
                if segs.len() == 1 {
                    let here = ModLoc {
                        cid: tables.layout.file_crate[src_idx],
                        file_idx: src_idx,
                        inline_mod: scope.inline_mods.clone(),
                    };
                    if mod_loc_defines(tables.sidecars, &here, &last) {
                        return (Some(here), last, None);
                    }
                    return (None, last, None);
                }
            }
            ScopedIdentHit::NotFound => {
                if segs.len() == 1 {
                    return (None, last, None);
                }
            }
        }
    }
    if let Some(res) =
        resolve_module_segs(tables.layout, src_idx, &scope.inline_mods, segs, true, &ctx)
        && let ReexportOutcome::Resolved(floc, ftail) = follow_reexport_from_caller(
            tables.layout,
            (src_idx, &scope.inline_mods),
            &res.loc,
            &res.tail,
            tables.scoped_use_bindings,
            tables.local_mod_globs,
            &ctx,
        )
        && ftail.len() == 1
    {
        return (Some(floc), ftail[0].clone(), res.module_path);
    }
    (None, last, None)
}

#[allow(clippy::too_many_arguments)]
fn resolve_trait_qualified_concrete_impl(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    type_segs: &[AstPathSeg],
    tr_tkey: &TypeKey,
    member: &str,
    via_self: bool,
    rel: &mut Relationship,
) -> DirectStep {
    let is_builtin = type_segs.len() == 1 && is_builtin_type(type_segs[0].as_str());
    if is_builtin {
        return DirectStep::FallThrough;
    }
    let mut resolved_type = resolve_nominal_path(tables, src_idx, scope, type_segs);
    if resolved_type.0.is_none() && via_self && type_segs.len() == 1 {
        let name = type_segs[0].as_str();
        if active_type_def_kind(&tables.sidecars[src_idx], &scope.inline_mods, name).is_some() {
            resolved_type = (
                Some(ModLoc {
                    cid: tables.layout.file_crate[src_idx],
                    file_idx: src_idx,
                    inline_mod: scope.inline_mods.clone(),
                }),
                name.to_owned(),
                None,
            );
        }
    }
    let (type_loc_opt, type_name, type_mod_opt) = resolved_type;
    let Some(tloc) = type_loc_opt.as_ref() else {
        if tables
            .trait_has_unkeyed_override
            .contains_key(&(tr_tkey.clone(), member.to_owned()))
        {
            rel.target_symbol = if type_name.is_empty() {
                member.to_owned()
            } else {
                format!("{type_name}.{member}")
            };
            return DirectStep::Handled(None);
        }
        return DirectStep::FallThrough;
    };
    if !matches!(
        active_type_def_kind(
            &tables.sidecars[tloc.file_idx],
            &tloc.inline_mod,
            &type_name
        ),
        Some(TypeDefKind::Struct | TypeDefKind::Enum)
    ) {
        return DirectStep::FallThrough;
    }
    let s_tkey = (tloc.file_idx, tloc.inline_mod.clone(), type_name.clone());
    match tables.concrete_trait_impls.get(&(s_tkey, tr_tkey.clone())) {
        Some(ConcreteTraitImplEntry::Unique {
            impl_file,
            overridden_methods,
        }) => {
            if overridden_methods.contains_key(member) {
                rel.target_symbol = format!("{type_name}.{member}");
                if !is_builtin_type(&type_name) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(type_name));
                }
                set_module_path_ann(rel, type_mod_opt.as_deref());
                DirectStep::Handled(Some(*impl_file))
            } else {
                DirectStep::FallThrough
            }
        }
        Some(ConcreteTraitImplEntry::Ambiguous) => {
            rel.target_symbol = format!("{type_name}.{member}");
            DirectStep::Handled(None)
        }
        None => DirectStep::FallThrough,
    }
}

fn resolve_trait_qualified_rel_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    fact: &AstRelFact,
    rel: &mut Relationship,
) -> Option<usize> {
    inc_link_work_steps(1);
    let AstRelFact::TraitQualified {
        type_segs,
        trait_segs,
        member,
        scope,
        via_self,
        type_is_type_param,
    } = fact
    else {
        return None;
    };
    let (trait_loc_opt, trait_name, trait_mod_opt) =
        resolve_nominal_path(tables, src_idx, scope, trait_segs);
    if !trait_name.is_empty() {
        rel.annotations
            .insert("trait_name".to_owned(), Value::String(trait_name.clone()));
    }
    let Some(tr_loc) = trait_loc_opt.as_ref() else {
        rel.target_symbol = if trait_name.is_empty() {
            member.clone()
        } else {
            format!("{trait_name}.{member}")
        };
        return None;
    };
    if active_type_def_kind(
        &tables.sidecars[tr_loc.file_idx],
        &tr_loc.inline_mod,
        &trait_name,
    ) != Some(TypeDefKind::Trait)
    {
        rel.target_symbol = format!("{trait_name}.{member}");
        return None;
    }
    let tr_tkey = (
        tr_loc.file_idx,
        tr_loc.inline_mod.clone(),
        trait_name.clone(),
    );
    let Some(&trait_file) = tables.trait_methods.get(&(tr_tkey.clone(), member.clone())) else {
        rel.target_symbol = format!("{trait_name}.{member}");
        return None;
    };

    if !*type_is_type_param
        && let DirectStep::Handled(hit) = resolve_trait_qualified_concrete_impl(
            tables, src_idx, scope, type_segs, &tr_tkey, member, *via_self, rel,
        )
    {
        return hit;
    }

    rel.target_symbol = format!("{trait_name}.{member}");
    if !trait_name.is_empty() && !is_builtin_type(&trait_name) {
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(trait_name));
    }
    set_module_path_ann(rel, trait_mod_opt.as_deref());
    Some(trait_file)
}

fn resolve_strict_method_or_type(
    tables: &LinkTables<'_>,
    caller: (usize, &[String]),
    loc: &ModLoc,
    owner: &str,
    member: &str,
    rel_type: RelationshipType,
) -> Option<usize> {
    let sc = &tables.sidecars[loc.file_idx];
    if sc.scoped_enum_variants.contains_key(&(
        loc.inline_mod.clone(),
        owner.to_owned(),
        member.to_owned(),
    )) {
        return Some(loc.file_idx);
    }
    match active_type_def_kind(sc, &loc.inline_mod, owner) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel_type == RelationshipType::Calls {
                let tkey = (loc.file_idx, loc.inline_mod.clone(), owner.to_owned());
                let mkey = (tkey.clone(), member.to_owned());
                match tables
                    .inherent_methods
                    .get(&mkey)
                    .and_then(|entry| select_inherent_candidate(tables, &tkey, entry, None))
                {
                    Some(cand) if is_item_visible(tables.layout, cand, caller.0, caller.1) => {
                        Some(cand.impl_file)
                    }
                    _ => None,
                }
            } else {
                Some(loc.file_idx)
            }
        }
        Some(TypeDefKind::Trait) => tables
            .trait_methods
            .get(&(
                (loc.file_idx, loc.inline_mod.clone(), owner.to_owned()),
                member.to_owned(),
            ))
            .copied(),
        Some(TypeDefKind::TypeAlias) | None => None,
    }
}

#[derive(Clone)]
enum ReceiverResolution {
    Known(TypeKey),
    External,
}

fn type_kind_matches_ref(kind: TypeDefKind, must_be_trait: bool) -> bool {
    if must_be_trait {
        kind == TypeDefKind::Trait
    } else {
        matches!(
            kind,
            TypeDefKind::Struct | TypeDefKind::Enum | TypeDefKind::Trait
        )
    }
}

fn resolve_single_ident_type_ref(
    tables: &LinkTables<'_>,
    decl_file_idx: usize,
    tref: &ScopedTypeRef,
    name: &str,
) -> Option<ReceiverResolution> {
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    match resolve_ident_in_scope_chain(&gctx, decl_file_idx, &tref.scope, name, IdentNs::TypeOrMod)
    {
        ScopedIdentHit::LocalModDef => {
            if let Some(kind) = active_type_def_kind(
                &tables.sidecars[decl_file_idx],
                &tref.scope.inline_mods,
                name,
            ) && type_kind_matches_ref(kind, tref.must_be_trait)
            {
                Some(ReceiverResolution::Known((
                    decl_file_idx,
                    tref.scope.inline_mods.clone(),
                    name.to_owned(),
                )))
            } else {
                Some(ReceiverResolution::External)
            }
        }
        ScopedIdentHit::Blocked => Some(ReceiverResolution::External),
        ScopedIdentHit::Binding(binding) => Some(match binding {
            UseBinding::Item { loc, item_segs } => {
                let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    tables.layout,
                    (decl_file_idx, &tref.scope.inline_mods),
                    &loc,
                    &item_segs,
                    tables.scoped_use_bindings,
                    tables.local_mod_globs,
                    &ctx,
                ) else {
                    return Some(ReceiverResolution::External);
                };
                if fsegs.len() == 1
                    && let Some(kind) = active_type_def_kind(
                        &tables.sidecars[floc.file_idx],
                        &floc.inline_mod,
                        &fsegs[0],
                    )
                    && type_kind_matches_ref(kind, tref.must_be_trait)
                {
                    ReceiverResolution::Known((floc.file_idx, floc.inline_mod, fsegs[0].clone()))
                } else {
                    ReceiverResolution::External
                }
            }
            UseBinding::External | UseBinding::LocalShadow | UseBinding::Module(_) => {
                ReceiverResolution::External
            }
        }),
        ScopedIdentHit::NotFound => None,
    }
}

fn resolve_scoped_type_ref(
    tables: &LinkTables<'_>,
    decl_file_idx: usize,
    tref: &ScopedTypeRef,
) -> ReceiverResolution {
    if tref.is_type_param || tref.segs.is_empty() || is_builtin_type(&tref.display_name) {
        return ReceiverResolution::External;
    }
    if tref.segs.len() == 1 {
        let AstPathSeg::Ident { name, .. } = &tref.segs[0] else {
            return ReceiverResolution::External;
        };
        if let Some(hit) = resolve_single_ident_type_ref(tables, decl_file_idx, tref, name) {
            return hit;
        }
        if scope_is_glob_or_macro_opaque(
            tables.external_globs,
            tables.sidecars,
            decl_file_idx,
            &tref.scope,
        ) {
            return ReceiverResolution::External;
        }
        let mut matched: Option<TypeKey> = None;
        for &(cid, _) in &tables.layout.file_unit_mods[decl_file_idx] {
            if tables.layout.crates[cid].has_cargo_toml {
                continue;
            }
            match tables
                .type_defs_unique_in_crate
                .get(&(cid, name.to_owned()))
            {
                Some(Some(tkey)) => {
                    if matched.as_ref().is_some_and(|prev| prev != tkey) {
                        return ReceiverResolution::External;
                    }
                    matched = Some(tkey.clone());
                }
                Some(None) => return ReceiverResolution::External,
                None => {}
            }
        }
        if let Some(tkey) = matched
            && let Some(kind) = active_type_def_kind(&tables.sidecars[tkey.0], &tkey.1, &tkey.2)
            && type_kind_matches_ref(kind, tref.must_be_trait)
        {
            return ReceiverResolution::Known(tkey);
        }
        return ReceiverResolution::External;
    }

    let (tloc_opt, tname, _) = resolve_nominal_path(tables, decl_file_idx, &tref.scope, &tref.segs);
    if let Some(tloc) = tloc_opt
        && let Some(kind) =
            active_type_def_kind(&tables.sidecars[tloc.file_idx], &tloc.inline_mod, &tname)
        && type_kind_matches_ref(kind, tref.must_be_trait)
    {
        return ReceiverResolution::Known((tloc.file_idx, tloc.inline_mod, tname));
    }
    ReceiverResolution::External
}

fn is_smart_ptr_or_blanket_method(method: &str) -> bool {
    matches!(
        method,
        "clone"
            | "clone_from"
            | "as_ref"
            | "as_mut"
            | "as_ptr"
            | "as_mut_ptr"
            | "borrow"
            | "borrow_mut"
            | "deref"
            | "deref_mut"
            | "into_inner"
            | "try_unwrap"
            | "downgrade"
            | "strong_count"
            | "weak_count"
            | "ptr_eq"
            | "make_mut"
            | "get_mut"
            | "into_raw"
            | "from_raw"
            | "into_boxed_slice"
            | "leak"
            | "pin"
            | "to_owned"
            | "into"
            | "try_into"
            | "type_id"
    )
}

fn is_lock_result_method(method: &str) -> bool {
    is_smart_ptr_or_blanket_method(method)
        || matches!(
            method,
            "unwrap"
                | "expect"
                | "ok"
                | "err"
                | "is_ok"
                | "is_err"
                | "unwrap_or"
                | "unwrap_or_else"
                | "unwrap_or_default"
                | "map"
                | "map_err"
                | "and_then"
                | "or_else"
                | "inspect"
                | "inspect_err"
        )
}

fn can_dispatch_through_wrappers(wrappers: &[WrapperKind], method: &str) -> bool {
    if wrappers.is_empty() {
        return true;
    }
    if wrappers.iter().any(|w| {
        matches!(
            w,
            WrapperKind::Option | WrapperKind::Result | WrapperKind::Lock | WrapperKind::Cell
        )
    }) {
        return false;
    }
    if wrappers
        .iter()
        .any(|w| matches!(w, WrapperKind::LockGuardOrResult))
    {
        return !is_lock_result_method(method);
    }
    !is_smart_ptr_or_blanket_method(method)
}

fn resolve_fn_call_callee_loc(
    tables: &LinkTables<'_>,
    src_idx: usize,
    callee_segs: &[AstPathSeg],
    call_scope: &LexicalScope,
) -> Option<(ModLoc, Vec<String>)> {
    if callee_segs.is_empty() || callee_segs.len() >= MAX_RUST_PATH_SEGMENTS {
        return None;
    }
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    if callee_segs.len() >= 2 {
        return resolve_qualified_item_segs(&gctx, src_idx, call_scope, callee_segs);
    }
    let AstPathSeg::Ident { name: fname, .. } = &callee_segs[0] else {
        return None;
    };
    match resolve_ident_in_scope_chain(&gctx, src_idx, call_scope, fname, IdentNs::Value) {
        ScopedIdentHit::Blocked => return None,
        ScopedIdentHit::Binding(binding) => {
            return match binding {
                UseBinding::Item { loc, item_segs } => match follow_reexport_from_caller(
                    tables.layout,
                    (src_idx, &call_scope.inline_mods),
                    &loc,
                    &item_segs,
                    tables.scoped_use_bindings,
                    tables.local_mod_globs,
                    &ctx,
                ) {
                    ReexportOutcome::Resolved(l, s) => Some((l, s)),
                    ReexportOutcome::Unresolved => None,
                },
                UseBinding::External | UseBinding::LocalShadow | UseBinding::Module(_) => None,
            };
        }
        ScopedIdentHit::LocalModDef => {
            let here = ModLoc {
                cid: tables.layout.file_crate[src_idx],
                file_idx: src_idx,
                inline_mod: call_scope.inline_mods.clone(),
            };
            if mod_loc_defines(tables.sidecars, &here, fname) {
                return Some((here, vec![fname.to_owned()]));
            }
            return None;
        }
        ScopedIdentHit::NotFound => {}
    }
    if scope_is_glob_or_macro_opaque(tables.external_globs, tables.sidecars, src_idx, call_scope) {
        return None;
    }
    let cid = tables.layout.file_crate[src_idx];
    if !tables.layout.crates[cid].has_cargo_toml
        && let Some(Some(loc)) = tables
            .func_defs_unique_in_crate
            .get(&(cid, fname.to_owned()))
    {
        return Some((loc.clone(), vec![fname.to_owned()]));
    }
    None
}

#[derive(Clone)]
struct ResolvedRecv {
    display: Option<String>,
    res: ReceiverResolution,
    wrappers: Vec<WrapperKind>,
    err_ref: Option<(usize, ScopedTypeRef)>,
    from_async_fn: bool,
    surface_form: SurfaceRefForm,
    unwrapped_surface_form: Option<SurfaceRefForm>,
    resolved_type_args: Option<Vec<ResolvedTypeArg>>,
    behind_deref: bool,
}

impl ResolvedRecv {
    fn external() -> Self {
        Self {
            display: None,
            res: ReceiverResolution::External,
            wrappers: Vec::new(),
            err_ref: None,
            from_async_fn: false,
            surface_form: SurfaceRefForm::Unknown { pat_is_mut: None },
            unwrapped_surface_form: None,
            resolved_type_args: None,
            behind_deref: false,
        }
    }

    fn from_typed_fn_return(
        tables: &LinkTables<'_>,
        decl_file: usize,
        ret: &TypedFnReturn,
        is_iter: bool,
    ) -> Self {
        let err_ref = (!is_iter)
            .then(|| {
                ret.err_ty.clone().or_else(|| {
                    ret.val_ty
                        .as_ref()
                        .and_then(|t| t.err_inner.as_deref().cloned())
                })
            })
            .flatten()
            .map(|e| (decl_file, e));
        let chosen = if is_iter { &ret.iter_ty } else { &ret.val_ty };
        let from_async_fn = !is_iter && ret.is_async;
        if let Some(tref) = chosen {
            let surface_form = if is_iter {
                SurfaceRefForm::Unknown { pat_is_mut: None }
            } else {
                match ret.val_surface_form {
                    SurfaceRefForm::Value { .. } => SurfaceRefForm::Value {
                        can_mut_borrow: true,
                    },
                    other => other,
                }
            };
            return Self {
                display: (!tref.display_name.is_empty()).then(|| tref.display_name.clone()),
                res: resolve_scoped_type_ref(tables, decl_file, tref),
                wrappers: tref.wrappers.clone(),
                err_ref,
                from_async_fn,
                surface_form,
                unwrapped_surface_form: if is_iter {
                    None
                } else {
                    tref.unwrapped_surface_form
                },
                resolved_type_args: resolve_scoped_type_ref_args(tables, decl_file, tref),
                behind_deref: !tref.wrappers.is_empty(),
            };
        }
        if let Some((ef, et)) = err_ref {
            return Self {
                display: None,
                res: ReceiverResolution::External,
                wrappers: vec![WrapperKind::Result],
                err_ref: Some((ef, et)),
                from_async_fn,
                surface_form: SurfaceRefForm::Unknown { pat_is_mut: None },
                unwrapped_surface_form: None,
                resolved_type_args: None,
                behind_deref: true,
            };
        }
        Self::external()
    }
}

#[allow(clippy::too_many_lines)]
fn resolve_fn_call_return_receiver(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    callee_segs: &[AstPathSeg],
    call_scope: &LexicalScope,
    is_iter: bool,
) -> ResolvedRecv {
    let Some((floc, fsegs)) = resolve_fn_call_callee_loc(tables, src_idx, callee_segs, call_scope)
    else {
        return ResolvedRecv::external();
    };

    if fsegs.len() == 1 {
        let fname = &fsegs[0];
        if let Some(ValueDefKind::TupleStruct) =
            active_value_def_kind(&tables.sidecars[floc.file_idx], &floc.inline_mod, fname)
            && !is_iter
        {
            return ResolvedRecv {
                display: Some(fname.clone()),
                res: ReceiverResolution::Known((floc.file_idx, floc.inline_mod, fname.clone())),
                wrappers: Vec::new(),
                err_ref: None,
                from_async_fn: false,
                surface_form: SurfaceRefForm::Value {
                    can_mut_borrow: true,
                },
                unwrapped_surface_form: None,
                resolved_type_args: resolve_seg_type_args(
                    tables,
                    src_idx,
                    call_scope,
                    callee_segs.last(),
                ),
                behind_deref: false,
            };
        }
        if let Some(Some(ret)) =
            reg.typed_free_fn_returns
                .get(&(floc.file_idx, floc.inline_mod.clone(), fname.clone()))
        {
            return ResolvedRecv::from_typed_fn_return(tables, floc.file_idx, ret, is_iter);
        }
        return ResolvedRecv::external();
    }

    if fsegs.len() == 2 {
        let owner = &fsegs[0];
        let member = &fsegs[1];
        if !is_iter
            && tables.sidecars[floc.file_idx]
                .scoped_enum_variants
                .contains_key(&(floc.inline_mod.clone(), owner.clone(), member.clone()))
        {
            return ResolvedRecv {
                display: Some(owner.clone()),
                res: ReceiverResolution::Known((floc.file_idx, floc.inline_mod, owner.clone())),
                wrappers: Vec::new(),
                err_ref: None,
                from_async_fn: false,
                surface_form: SurfaceRefForm::Value {
                    can_mut_borrow: true,
                },
                unwrapped_surface_form: None,
                resolved_type_args: resolve_seg_type_args(
                    tables,
                    src_idx,
                    call_scope,
                    callee_segs
                        .len()
                        .checked_sub(2)
                        .and_then(|i| callee_segs.get(i)),
                ),
                behind_deref: false,
            };
        }
        let tkey = (floc.file_idx, floc.inline_mod.clone(), owner.clone());
        if let Some(Some((impl_file, ret))) = reg
            .typed_method_returns
            .get(&(tkey.clone(), member.clone()))
        {
            return ResolvedRecv::from_typed_fn_return(tables, *impl_file, ret, is_iter);
        }
        if !is_iter
            && member == "default"
            && tables.sidecars[floc.file_idx]
                .derived_defaults
                .contains_key(&(floc.inline_mod.clone(), owner.clone()))
            && let Some(TypeDefKind::Struct | TypeDefKind::Enum) =
                active_type_def_kind(&tables.sidecars[floc.file_idx], &floc.inline_mod, owner)
        {
            return ResolvedRecv {
                display: Some(owner.clone()),
                res: ReceiverResolution::Known(tkey),
                wrappers: Vec::new(),
                err_ref: None,
                from_async_fn: false,
                surface_form: SurfaceRefForm::Value {
                    can_mut_borrow: true,
                },
                unwrapped_surface_form: None,
                resolved_type_args: resolve_seg_type_args(
                    tables,
                    src_idx,
                    call_scope,
                    callee_segs
                        .len()
                        .checked_sub(2)
                        .and_then(|i| callee_segs.get(i)),
                ),
                behind_deref: false,
            };
        }
    }

    ResolvedRecv::external()
}

fn apply_result_err_unwrap(tables: &LinkTables<'_>, base_recv: &ResolvedRecv) -> ResolvedRecv {
    if (base_recv.wrappers.first() == Some(&WrapperKind::Result)
        || (base_recv.wrappers.is_empty() && base_recv.err_ref.is_some()))
        && let Some((err_file, err_tref)) = base_recv.err_ref.clone()
    {
        return ResolvedRecv {
            display: (!err_tref.display_name.is_empty()).then(|| err_tref.display_name.clone()),
            res: resolve_scoped_type_ref(tables, err_file, &err_tref),
            wrappers: err_tref.wrappers.clone(),
            err_ref: err_tref
                .err_inner
                .as_deref()
                .cloned()
                .map(|e| (err_file, e)),
            from_async_fn: false,
            surface_form: SurfaceRefForm::Unknown { pat_is_mut: None },
            unwrapped_surface_form: err_tref.unwrapped_surface_form,
            resolved_type_args: resolve_scoped_type_ref_args(tables, err_file, &err_tref),
            behind_deref: !err_tref.wrappers.is_empty(),
        };
    }
    ResolvedRecv::external()
}

#[allow(clippy::too_many_lines)]
fn apply_ref_or_guard_unwrap_op(
    base_recv: &mut ResolvedRecv,
    op: UnwrapOp,
    method_name: Option<&str>,
) -> bool {
    let peel_smart_derefs = |ws: &mut Vec<WrapperKind>| {
        while matches!(ws.first(), Some(WrapperKind::SmartPtr | WrapperKind::Guard)) {
            ws.remove(0);
        }
    };
    match op {
        UnwrapOp::Lock => {
            peel_smart_derefs(&mut base_recv.wrappers);
            if !matches!(base_recv.wrappers.first(), Some(WrapperKind::Lock)) {
                return false;
            }
            base_recv.wrappers[0] = WrapperKind::LockGuardOrResult;
            base_recv.err_ref = None;
            base_recv.surface_form = if method_name == Some("read") {
                SurfaceRefForm::SharedRef
            } else {
                SurfaceRefForm::Unknown { pat_is_mut: None }
            };
            base_recv.behind_deref = true;
            true
        }
        UnwrapOp::Borrow => {
            peel_smart_derefs(&mut base_recv.wrappers);
            if !matches!(base_recv.wrappers.first(), Some(WrapperKind::Cell)) {
                return false;
            }
            base_recv.wrappers[0] = WrapperKind::Guard;
            base_recv.err_ref = None;
            base_recv.surface_form = if method_name == Some("borrow") {
                SurfaceRefForm::SharedRef
            } else {
                SurfaceRefForm::Unknown { pat_is_mut: None }
            };
            base_recv.behind_deref = true;
            true
        }
        UnwrapOp::AsRef => {
            if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::SmartPtr | WrapperKind::Guard)
            ) {
                base_recv.wrappers.remove(0);
                base_recv.surface_form = match method_name {
                    Some("as_ref" | "as_deref") => SurfaceRefForm::SharedRef,
                    Some("as_mut" | "as_deref_mut") => SurfaceRefForm::MutRef,
                    _ => SurfaceRefForm::Unknown { pat_is_mut: None },
                };
                base_recv.behind_deref = true;
                true
            } else if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::Option | WrapperKind::Result)
            ) {
                if matches!(method_name, Some("as_deref" | "as_deref_mut"))
                    && matches!(base_recv.wrappers.get(1), Some(WrapperKind::SmartPtr))
                {
                    base_recv.wrappers.remove(1);
                }
                base_recv.unwrapped_surface_form = match method_name {
                    Some("as_ref" | "as_deref") => Some(SurfaceRefForm::SharedRef),
                    Some("as_mut" | "as_deref_mut") => Some(SurfaceRefForm::MutRef),
                    _ => None,
                };
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else {
                false
            }
        }
        UnwrapOp::Deref => {
            if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::SmartPtr | WrapperKind::Guard | WrapperKind::LockGuardOrResult)
            ) {
                base_recv.wrappers.remove(0);
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else if base_recv.wrappers.is_empty() {
                match base_recv.surface_form {
                    SurfaceRefForm::MutRef => {
                        base_recv.surface_form = SurfaceRefForm::Value {
                            can_mut_borrow: true,
                        };
                        base_recv.behind_deref = true;
                    }
                    SurfaceRefForm::SharedRef => {
                        base_recv.surface_form = SurfaceRefForm::Value {
                            can_mut_borrow: false,
                        };
                        base_recv.behind_deref = true;
                    }
                    _ => {}
                }
                true
            } else {
                false
            }
        }
        UnwrapOp::Try
        | UnwrapOp::OptionOrResult
        | UnwrapOp::OkToOption
        | UnwrapOp::ResultErr
        | UnwrapOp::Await => false,
    }
}

fn apply_unwrap_op(
    tables: &LinkTables<'_>,
    base_recv: &mut ResolvedRecv,
    op: UnwrapOp,
    method_name: Option<&str>,
) -> Option<ResolvedRecv> {
    if matches!(op, UnwrapOp::Await) {
        if base_recv.from_async_fn {
            base_recv.from_async_fn = false;
            return Some(base_recv.clone());
        }
        return Some(ResolvedRecv::external());
    }
    if base_recv.from_async_fn {
        return Some(ResolvedRecv::external());
    }
    if matches!(op, UnwrapOp::ResultErr) {
        return Some(apply_result_err_unwrap(tables, base_recv));
    }
    let matched = match op {
        UnwrapOp::Try | UnwrapOp::OptionOrResult => {
            if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::Option | WrapperKind::Result)
            ) {
                base_recv.wrappers.remove(0);
                base_recv.err_ref = None;
                let can_restore = matches!(op, UnwrapOp::Try) || method_name.is_some();
                let popped_all_opt_res = !matches!(
                    base_recv.wrappers.first(),
                    Some(WrapperKind::Option | WrapperKind::Result)
                );
                base_recv.surface_form = if can_restore && popped_all_opt_res {
                    base_recv
                        .unwrapped_surface_form
                        .take()
                        .unwrap_or(SurfaceRefForm::Unknown { pat_is_mut: None })
                } else {
                    if popped_all_opt_res {
                        base_recv.unwrapped_surface_form = None;
                    }
                    SurfaceRefForm::Unknown { pat_is_mut: None }
                };
                base_recv.behind_deref = !base_recv.wrappers.is_empty();
                true
            } else if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::LockGuardOrResult)
            ) {
                base_recv.wrappers[0] = WrapperKind::Guard;
                base_recv.err_ref = None;
                base_recv.unwrapped_surface_form = None;
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else {
                false
            }
        }
        UnwrapOp::OkToOption => {
            if matches!(base_recv.wrappers.first(), Some(WrapperKind::Result)) {
                base_recv.wrappers[0] = WrapperKind::Option;
                base_recv.err_ref = None;
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::LockGuardOrResult)
            ) {
                base_recv.wrappers[0] = WrapperKind::Guard;
                base_recv.wrappers.insert(0, WrapperKind::Option);
                base_recv.err_ref = None;
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else {
                false
            }
        }
        UnwrapOp::Lock | UnwrapOp::Borrow | UnwrapOp::AsRef | UnwrapOp::Deref => {
            apply_ref_or_guard_unwrap_op(base_recv, op, method_name)
        }
        UnwrapOp::Await | UnwrapOp::ResultErr => false,
    };
    base_recv.from_async_fn = false;
    matched.then(|| base_recv.clone())
}

fn resolve_unwrap_receiver_fact(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    base: &MethodReceiverFact,
    op: UnwrapOp,
    method_name: Option<&str>,
    depth: usize,
) -> ResolvedRecv {
    let mut base_recv = resolve_method_receiver_fact(tables, reg, src_idx, base, depth + 1);
    if let Some(next) = apply_unwrap_op(tables, &mut base_recv, op, method_name) {
        return next;
    }
    if base_recv.wrappers.is_empty()
        && let Some(mname) = method_name
        && let ReceiverResolution::Known(base_tkey) = base_recv.res
        && let Some(Some((impl_file, ret))) =
            reg.typed_method_returns.get(&(base_tkey, mname.to_owned()))
    {
        return ResolvedRecv::from_typed_fn_return(tables, *impl_file, ret, false);
    }
    ResolvedRecv::external()
}

fn resolve_value_path_receiver_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    tref: &ScopedTypeRef,
) -> ResolvedRecv {
    if tref.is_type_param
        || tref.must_be_trait
        || tref.segs.is_empty()
        || is_builtin_type(&tref.display_name)
    {
        return ResolvedRecv::external();
    }
    let resolved = if tref.segs.len() == 1 {
        if let AstPathSeg::Ident { name, .. } = &tref.segs[0] {
            resolve_single_ident_type_ref(tables, src_idx, tref, name)
                .unwrap_or(ReceiverResolution::External)
        } else {
            ReceiverResolution::External
        }
    } else {
        let (tloc_opt, tname, _) = resolve_nominal_path(tables, src_idx, &tref.scope, &tref.segs);
        if let Some(tloc) = tloc_opt {
            ReceiverResolution::Known((tloc.file_idx, tloc.inline_mod, tname))
        } else {
            ReceiverResolution::External
        }
    };
    if let ReceiverResolution::Known(tkey) = resolved
        && matches!(
            active_type_def_kind(&tables.sidecars[tkey.0], &tkey.1, &tkey.2),
            Some(TypeDefKind::Struct)
        )
    {
        return ResolvedRecv {
            display: Some(tkey.2.clone()),
            res: ReceiverResolution::Known(tkey),
            wrappers: tref.wrappers.clone(),
            err_ref: tref.err_inner.as_deref().cloned().map(|e| (src_idx, e)),
            from_async_fn: false,
            surface_form: SurfaceRefForm::Value {
                can_mut_borrow: true,
            },
            unwrapped_surface_form: tref.unwrapped_surface_form,
            resolved_type_args: resolve_scoped_type_ref_args(tables, src_idx, tref),
            behind_deref: !tref.wrappers.is_empty(),
        };
    }
    ResolvedRecv::external()
}

fn combine_field_surface_form(
    base_sf: SurfaceRefForm,
    base_has_wrappers: bool,
    base_behind_deref: bool,
    field_sf: SurfaceRefForm,
) -> (SurfaceRefForm, bool) {
    if base_has_wrappers {
        return match field_sf {
            SurfaceRefForm::SharedRef => (SurfaceRefForm::SharedRef, true),
            SurfaceRefForm::Value { .. }
                if matches!(
                    base_sf,
                    SurfaceRefForm::SharedRef
                        | SurfaceRefForm::Value {
                            can_mut_borrow: false
                        }
                        | SurfaceRefForm::Unknown {
                            pat_is_mut: Some(false)
                        }
                ) =>
            {
                (
                    SurfaceRefForm::Value {
                        can_mut_borrow: false,
                    },
                    true,
                )
            }
            _ => (SurfaceRefForm::Unknown { pat_is_mut: None }, true),
        };
    }
    match (base_sf, field_sf) {
        (_, SurfaceRefForm::SharedRef)
        | (
            SurfaceRefForm::SharedRef
            | SurfaceRefForm::Value {
                can_mut_borrow: false,
            }
            | SurfaceRefForm::Unknown {
                pat_is_mut: Some(false),
            },
            SurfaceRefForm::MutRef,
        ) => (SurfaceRefForm::SharedRef, false),
        (
            SurfaceRefForm::MutRef
            | SurfaceRefForm::Value {
                can_mut_borrow: true,
            },
            SurfaceRefForm::MutRef,
        ) => (SurfaceRefForm::MutRef, false),
        (SurfaceRefForm::Value { can_mut_borrow }, SurfaceRefForm::Value { .. }) => {
            (SurfaceRefForm::Value { can_mut_borrow }, base_behind_deref)
        }
        (SurfaceRefForm::SharedRef, SurfaceRefForm::Value { .. })
        | (
            SurfaceRefForm::Unknown {
                pat_is_mut: Some(false),
            },
            SurfaceRefForm::Value { .. },
        ) => (
            SurfaceRefForm::Value {
                can_mut_borrow: false,
            },
            true,
        ),
        (SurfaceRefForm::MutRef, SurfaceRefForm::Value { .. }) => (
            SurfaceRefForm::Value {
                can_mut_borrow: true,
            },
            true,
        ),
        _ => (SurfaceRefForm::Unknown { pat_is_mut: None }, true),
    }
}

#[allow(clippy::too_many_lines)]
fn resolve_method_receiver_fact(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    fact: &MethodReceiverFact,
    depth: usize,
) -> ResolvedRecv {
    if depth > 10 {
        return ResolvedRecv::external();
    }
    match fact {
        MethodReceiverFact::Unresolved => ResolvedRecv::external(),
        MethodReceiverFact::Direct(tref) => ResolvedRecv {
            display: (!tref.display_name.is_empty()).then(|| tref.display_name.clone()),
            res: resolve_scoped_type_ref(tables, src_idx, tref),
            wrappers: tref.wrappers.clone(),
            err_ref: tref.err_inner.as_deref().cloned().map(|e| (src_idx, e)),
            from_async_fn: false,
            surface_form: tref.surface_form,
            unwrapped_surface_form: tref.unwrapped_surface_form,
            resolved_type_args: resolve_scoped_type_ref_args(tables, src_idx, tref),
            behind_deref: !tref.wrappers.is_empty(),
        },
        MethodReceiverFact::ValuePath(tref) => {
            resolve_value_path_receiver_fact(tables, src_idx, tref)
        }
        MethodReceiverFact::Field { base, field } => {
            let base_recv = resolve_method_receiver_fact(tables, reg, src_idx, base, depth + 1);
            if base_recv.from_async_fn
                || !base_recv.wrappers.iter().all(|w| {
                    matches!(
                        w,
                        WrapperKind::SmartPtr | WrapperKind::Guard | WrapperKind::LockGuardOrResult
                    )
                })
            {
                return ResolvedRecv::external();
            }
            let ReceiverResolution::Known(base_tkey) = base_recv.res else {
                return ResolvedRecv::external();
            };
            let Some(Some((decl_file, field_tref, field_sf))) =
                reg.typed_struct_fields.get(&(base_tkey, field.clone()))
            else {
                return ResolvedRecv::external();
            };
            let (combined_sf, combined_deref) = combine_field_surface_form(
                base_recv.surface_form,
                !base_recv.wrappers.is_empty(),
                base_recv.behind_deref,
                *field_sf,
            );
            ResolvedRecv {
                display: (!field_tref.display_name.is_empty())
                    .then(|| field_tref.display_name.clone()),
                res: resolve_scoped_type_ref(tables, *decl_file, field_tref),
                wrappers: field_tref.wrappers.clone(),
                err_ref: field_tref
                    .err_inner
                    .as_deref()
                    .cloned()
                    .map(|e| (*decl_file, e)),
                from_async_fn: false,
                surface_form: combined_sf,
                unwrapped_surface_form: field_tref.unwrapped_surface_form,
                resolved_type_args: resolve_scoped_type_ref_args(tables, *decl_file, field_tref),
                behind_deref: combined_deref || !field_tref.wrappers.is_empty(),
            }
        }
        MethodReceiverFact::FnCallReturn {
            callee_segs,
            call_scope,
            is_iter,
        } => {
            resolve_fn_call_return_receiver(tables, reg, src_idx, callee_segs, call_scope, *is_iter)
        }
        MethodReceiverFact::MethodCallReturn {
            base,
            method,
            is_iter,
        } => {
            let base_recv = resolve_method_receiver_fact(tables, reg, src_idx, base, depth + 1);
            if base_recv.from_async_fn
                || !can_dispatch_through_wrappers(&base_recv.wrappers, method)
            {
                return ResolvedRecv::external();
            }
            let ReceiverResolution::Known(base_tkey) = base_recv.res else {
                return ResolvedRecv::external();
            };
            let Some(Some((impl_file, ret))) =
                reg.typed_method_returns.get(&(base_tkey, method.clone()))
            else {
                return ResolvedRecv::external();
            };
            ResolvedRecv::from_typed_fn_return(tables, *impl_file, ret, *is_iter)
        }
        MethodReceiverFact::Unwrap {
            base,
            op,
            method_name,
        } => resolve_unwrap_receiver_fact(
            tables,
            reg,
            src_idx,
            base,
            *op,
            method_name.as_deref(),
            depth,
        ),
    }
}

fn effective_method_surface_form(
    call_sf: SurfaceRefForm,
    recv_sf: SurfaceRefForm,
) -> SurfaceRefForm {
    match call_sf {
        SurfaceRefForm::Unknown { pat_is_mut } => match recv_sf {
            SurfaceRefForm::Value { can_mut_borrow } => SurfaceRefForm::Value {
                can_mut_borrow: pat_is_mut.unwrap_or(can_mut_borrow),
            },
            SurfaceRefForm::SharedRef => SurfaceRefForm::SharedRef,
            SurfaceRefForm::MutRef => SurfaceRefForm::MutRef,
            SurfaceRefForm::Unknown {
                pat_is_mut: inner_mut,
            } => SurfaceRefForm::Unknown {
                pat_is_mut: pat_is_mut.or(inner_mut),
            },
        },
        explicit => explicit,
    }
}

fn resolve_method_call_rel_fact(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    fact: &AstRelFact,
    rel: &mut Relationship,
) -> Option<usize> {
    inc_link_work_steps(1);
    let AstRelFact::MethodCall {
        caller_scope,
        method,
        receiver,
        guard_macros,
        surface_form,
        ..
    } = fact
    else {
        return None;
    };
    let cid = tables.layout.file_crate[src_idx];
    if guard_macros
        .iter()
        .any(|m| tables.crate_macro_defs.contains_key(&(cid, m.clone())))
    {
        return None;
    }
    let resolved_recv = resolve_method_receiver_fact(tables, reg, src_idx, receiver, 0);
    let dispatch_ok = !resolved_recv.from_async_fn
        && can_dispatch_through_wrappers(&resolved_recv.wrappers, method);
    let disp = resolved_recv
        .display
        .filter(|d| dispatch_ok && !d.is_empty() && !is_builtin_type(d))?;
    let ReceiverResolution::Known(tkey) = resolved_recv.res else {
        return None;
    };
    let eff_surface = effective_method_surface_form(*surface_form, resolved_recv.surface_form);
    let behind_deref = resolved_recv.behind_deref || !resolved_recv.wrappers.is_empty();
    let target_file = match active_type_def_kind(&tables.sidecars[tkey.0], &tkey.1, &tkey.2) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            match tables
                .inherent_methods
                .get(&(tkey.clone(), method.clone()))
                .and_then(|entry| {
                    select_inherent_candidate(
                        tables,
                        &tkey,
                        entry,
                        resolved_recv.resolved_type_args.as_deref(),
                    )
                }) {
                Some(cand)
                    if inherent_method_dispatch_allowed(
                        tables,
                        &tkey,
                        method,
                        cand,
                        src_idx,
                        caller_scope,
                        eff_surface,
                        behind_deref,
                    ) =>
                {
                    Some(cand.impl_file)
                }
                _ => None,
            }
        }
        Some(TypeDefKind::Trait) => tables.trait_methods.get(&(tkey, method.clone())).copied(),
        Some(TypeDefKind::TypeAlias) | None => None,
    }?;
    rel.annotations
        .insert("receiver_type".to_owned(), Value::String(disp.clone()));
    rel.target_symbol = format!("{disp}.{method}");
    rel.annotations.remove("unresolved_receiver");
    Some(target_file)
}

fn resolve_unfactored_dotted(
    tables: &LinkTables<'_>,
    src_idx: usize,
    left: &str,
    right: &str,
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
) -> Option<usize> {
    inc_link_work_steps(1);
    let src_cid = tables.layout.file_crate[src_idx];
    let root_scope = LexicalScope::default();
    let gctx = glob_ctx_from_tables(tables, ctx);
    match resolve_ident_in_scope_chain(&gctx, src_idx, &root_scope, left, IdentNs::TypeOrMod) {
        ScopedIdentHit::Blocked => return None,
        ScopedIdentHit::Binding(binding) => {
            let (use_loc, combined) = match binding {
                UseBinding::External | UseBinding::LocalShadow => return None,
                UseBinding::Module(loc) => (loc, vec![right.to_owned()]),
                UseBinding::Item { loc, mut item_segs } => {
                    item_segs.push(right.to_owned());
                    (loc, item_segs)
                }
            };
            let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                tables.layout,
                (src_idx, &[]),
                &use_loc,
                &combined,
                tables.scoped_use_bindings,
                tables.local_mod_globs,
                ctx,
            ) else {
                return None;
            };
            if fsegs.len() == 2 {
                let joined = format!("{}.{}", fsegs[0], fsegs[1]);
                if joined != rel.target_symbol {
                    rel.target_symbol = joined;
                }
                return resolve_strict_method_or_type(
                    tables,
                    (src_idx, &[]),
                    &floc,
                    &fsegs[0],
                    &fsegs[1],
                    rel.relationship_type,
                );
            }
            if fsegs.len() == 1 {
                if fsegs[0] != rel.target_symbol {
                    rel.target_symbol.clone_from(&fsegs[0]);
                }
                return mod_loc_defines(tables.sidecars, &floc, &fsegs[0]).then_some(floc.file_idx);
            }
            return None;
        }
        ScopedIdentHit::LocalModDef | ScopedIdentHit::NotFound => {}
    }

    let here = ModLoc {
        cid: src_cid,
        file_idx: src_idx,
        inline_mod: Vec::new(),
    };
    if let Some(fidx) = resolve_strict_method_or_type(
        tables,
        (src_idx, &[]),
        &here,
        left,
        right,
        rel.relationship_type,
    ) {
        return Some(fidx);
    }
    if let Some(Some(tkey)) = tables
        .type_defs_unique_in_crate
        .get(&(src_cid, left.to_owned()))
    {
        let uloc = ModLoc {
            cid: src_cid,
            file_idx: tkey.0,
            inline_mod: tkey.1.clone(),
        };
        return resolve_strict_method_or_type(
            tables,
            (src_idx, &[]),
            &uloc,
            &tkey.2,
            right,
            rel.relationship_type,
        );
    }
    None
}

fn resolve_unfactored_rel(
    tables: &LinkTables<'_>,
    src_idx: usize,
    rel: &mut Relationship,
) -> Option<usize> {
    inc_link_work_steps(1);
    let src_cid = tables.layout.file_crate[src_idx];
    let tgt = rel.target_symbol.clone();
    let ctx = reexport_ctx_from_tables(tables);
    if let Some((left, right)) = tgt.split_once('.') {
        return resolve_unfactored_dotted(tables, src_idx, left, right, rel, &ctx);
    }
    let root_scope = LexicalScope::default();
    let gctx = glob_ctx_from_tables(tables, &ctx);
    let ns = if rel.relationship_type == RelationshipType::Calls {
        IdentNs::Value
    } else {
        IdentNs::TypeOrMod
    };
    match resolve_ident_in_scope_chain(&gctx, src_idx, &root_scope, &tgt, ns) {
        ScopedIdentHit::Blocked => return None,
        ScopedIdentHit::Binding(binding) => {
            return match binding {
                UseBinding::External | UseBinding::LocalShadow => None,
                UseBinding::Module(loc) => Some(loc.file_idx),
                UseBinding::Item { loc, item_segs } => {
                    let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                        tables.layout,
                        (src_idx, &[]),
                        &loc,
                        &item_segs,
                        tables.scoped_use_bindings,
                        tables.local_mod_globs,
                        &ctx,
                    ) else {
                        return None;
                    };
                    if fsegs.len() == 1 {
                        if fsegs[0] != rel.target_symbol {
                            rel.target_symbol.clone_from(&fsegs[0]);
                        }
                        return mod_loc_defines(tables.sidecars, &floc, &fsegs[0])
                            .then_some(floc.file_idx);
                    }
                    None
                }
            };
        }
        ScopedIdentHit::LocalModDef => {
            let here = ModLoc {
                cid: src_cid,
                file_idx: src_idx,
                inline_mod: Vec::new(),
            };
            return mod_loc_defines(tables.sidecars, &here, &tgt).then_some(src_idx);
        }
        ScopedIdentHit::NotFound => {}
    }
    if scope_is_glob_or_macro_opaque(tables.external_globs, tables.sidecars, src_idx, &root_scope) {
        return None;
    }
    if rel.relationship_type != RelationshipType::Calls {
        return tables
            .type_defs_unique_in_crate
            .get(&(src_cid, tgt))
            .and_then(|o| o.as_ref().map(|t| t.0));
    }
    if !tables.layout.crates[src_cid].has_cargo_toml
        && let Some(Some(loc)) = tables.func_defs_unique_in_crate.get(&(src_cid, tgt))
    {
        return Some(loc.file_idx);
    }
    None
}

fn resolve_sig_type_file(tables: &LinkTables<'_>, idx: usize, bare: &str) -> Option<usize> {
    let root_scope = LexicalScope::default();
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    match resolve_ident_in_scope_chain(&gctx, idx, &root_scope, bare, IdentNs::TypeOrMod) {
        ScopedIdentHit::Blocked => return None,
        ScopedIdentHit::Binding(b) => {
            return match b {
                UseBinding::Module(loc) | UseBinding::Item { loc, .. } => Some(loc.file_idx),
                UseBinding::External | UseBinding::LocalShadow => None,
            };
        }
        ScopedIdentHit::LocalModDef => {
            if active_type_def_kind(&tables.sidecars[idx], &[], bare).is_some() {
                return Some(idx);
            }
            return None;
        }
        ScopedIdentHit::NotFound => {}
    }
    if scope_is_glob_or_macro_opaque(tables.external_globs, tables.sidecars, idx, &root_scope) {
        return None;
    }
    let mut matched: Option<usize> = None;
    for &(cid, _) in &tables.layout.file_unit_mods[idx] {
        if let Some(Some(tkey)) = tables
            .type_defs_unique_in_crate
            .get(&(cid, bare.to_owned()))
        {
            if matched.is_some_and(|prev| prev != tkey.0) {
                return None;
            }
            matched = Some(tkey.0);
        }
    }
    matched
}

fn collect_own_call_symbols(
    result: &ParseResult,
) -> (HashMap<String, bool>, HashMap<String, bool>) {
    let mut own_full_syms = HashMap::with_capacity(result.symbols.len());
    let mut own_top_callables = HashMap::with_capacity(result.symbols.len());
    for sym in &result.symbols {
        let full = sym.full_name.as_deref().unwrap_or(sym.name.as_str());
        own_full_syms.insert(full.to_owned(), true);
        if sym.parent_symbol.is_none()
            && matches!(sym.symbol_type, SymbolType::Function | SymbolType::Struct)
        {
            own_top_callables.insert(sym.name.clone(), true);
        }
    }
    (own_full_syms, own_top_callables)
}

fn sanitize_unresolved_call_rel(
    rel: &mut Relationship,
    fact: Option<&AstRelFact>,
    own_full_syms: &HashMap<String, bool>,
    own_top_callables: &HashMap<String, bool>,
    always_prefix_unresolved: bool,
) {
    for key in [
        "receiver_type",
        "module_path",
        "is_constructor",
        "variant_of",
        "self_type",
        "self_field",
    ] {
        rel.annotations.remove(key);
    }
    rel.annotations.insert(
        "resolution".to_owned(),
        Value::String("unresolved".to_owned()),
    );
    match fact {
        Some(AstRelFact::MethodCall {
            method,
            raw_receiver,
            ..
        }) => {
            rel.annotations
                .insert("unresolved_receiver".to_owned(), Value::Bool(true));
            if let Some(raw_recv) = raw_receiver {
                let candidate = format!("{raw_recv}.{method}");
                if !own_full_syms.contains_key(&candidate) {
                    rel.target_symbol = candidate;
                    return;
                }
            }
            rel.target_symbol = format!("<unresolved>.{method}");
        }
        Some(AstRelFact::ScopedPath { segs, via_self, .. }) => {
            if let Some(last) = segs.last().map(AstPathSeg::as_str)
                && !last.is_empty()
            {
                if always_prefix_unresolved
                    || *via_self
                    || segs.len() >= 2
                    || own_top_callables.contains_key(last)
                {
                    rel.target_symbol = format!("<unresolved>.{last}");
                    rel.annotations
                        .insert("unresolved_receiver".to_owned(), Value::Bool(true));
                } else {
                    last.clone_into(&mut rel.target_symbol);
                }
            }
        }
        Some(AstRelFact::TraitQualified { member, .. }) => {
            if !member.is_empty() {
                rel.target_symbol = format!("<unresolved>.{member}");
                rel.annotations
                    .insert("unresolved_receiver".to_owned(), Value::Bool(true));
            }
        }
        None => {
            if let Some((_, member)) = rel.target_symbol.rsplit_once('.')
                && !member.is_empty()
            {
                rel.target_symbol = format!("<unresolved>.{member}");
                rel.annotations
                    .insert("unresolved_receiver".to_owned(), Value::Bool(true));
            } else if !rel.target_symbol.is_empty()
                && (always_prefix_unresolved
                    || own_top_callables.contains_key(rel.target_symbol.as_str()))
            {
                rel.target_symbol = format!("<unresolved>.{}", rel.target_symbol);
                rel.annotations
                    .insert("unresolved_receiver".to_owned(), Value::Bool(true));
            }
        }
    }
}

fn link_file_relationships(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    files: &[String],
    sidecars: CountedSlice<'_, RustFileSidecar>,
    idx: usize,
    result: &mut ParseResult,
) {
    let (own_full_syms, own_top_callables) = collect_own_call_symbols(result);
    for (rel_idx, rel) in result.relationships.iter_mut().enumerate() {
        if rel.relationship_type == RelationshipType::Imports {
            continue;
        }

        if !matches!(
            rel.relationship_type,
            RelationshipType::Calls
                | RelationshipType::Creates
                | RelationshipType::References
                | RelationshipType::Implementation
                | RelationshipType::Composition
                | RelationshipType::Aggregation
        ) {
            continue;
        }
        let fact = sidecars[idx]
            .rel_facts
            .get(rel_idx)
            .and_then(Option::as_ref);
        let resolved_file = match fact {
            Some(AstRelFact::ScopedPath { .. }) => {
                let Some(f) = fact else { continue };
                resolve_scoped_rel_fact(tables, idx, f, rel)
            }
            Some(AstRelFact::TraitQualified { .. }) => {
                let Some(f) = fact else { continue };
                resolve_trait_qualified_rel_fact(tables, idx, f, rel)
            }
            Some(AstRelFact::MethodCall { .. }) => {
                let Some(f) = fact else { continue };
                resolve_method_call_rel_fact(tables, reg, idx, f, rel)
            }
            None => {
                if rel.annotations.get("is_macro") == Some(&Value::Bool(true)) {
                    None
                } else {
                    resolve_unfactored_rel(tables, idx, rel)
                }
            }
        };

        if let Some(fidx) = resolved_file {
            rel.target_file = Some(files[fidx].clone());
        } else if rel.relationship_type == RelationshipType::Calls {
            rel.target_file = None;
            sanitize_unresolved_call_rel(rel, fact, &own_full_syms, &own_top_callables, false);
        } else if rel.relationship_type == RelationshipType::Creates {
            rel.target_file = None;
            sanitize_unresolved_call_rel(rel, fact, &own_full_syms, &own_top_callables, true);
        } else if rel.relationship_type == RelationshipType::References {
            rel.target_file = None;
        }
    }
}

fn emit_file_fn_sig_refs(
    tables: &LinkTables<'_>,
    files: &[String],
    sidecars: CountedSlice<'_, RustFileSidecar>,
    idx: usize,
    result: &mut ParseResult,
) {
    let src_path = &files[idx];
    let mut sig_refs = Vec::new();
    let mut sig_cache: HashMap<&str, Option<usize>> = HashMap::new();
    for (src_qual, bare, sym_range) in &sidecars[idx].fn_sig_types {
        let fidx_opt = *sig_cache
            .entry(bare.as_str())
            .or_insert_with(|| resolve_sig_type_file(tables, idx, bare.as_str()));
        if let Some(fidx) = fidx_opt {
            let mut rel = Relationship::new(
                src_qual.clone(),
                bare.clone(),
                RelationshipType::References,
                src_path,
            );
            rel.target_file = Some(files[fidx].clone());
            rel.source_range = Some(*sym_range);
            sig_refs.push(rel);
        }
    }
    result.relationships.extend(sig_refs);
}

fn link_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    sources: Sources<'_>,
    sidecars: &[RustFileSidecar],
) {
    reset_link_work_steps();
    let sidecars = CountedSlice::new(sidecars);
    let (file_cfgs, file_is_test, declared_links) =
        propagate_out_of_file_module_cfgs(files, results);
    let layout = CargoLayout::discover(files, sources, sidecars, &declared_links);
    let use_tables = build_use_binding_tables(files, results, &layout, sidecars);
    let reg = build_type_and_method_registries(&layout, sidecars, &use_tables);
    emit_cross_file_impl_defines(files, results, &reg, &file_cfgs, &file_is_test);

    let tables = LinkTables {
        layout: &layout,
        sidecars,
        inherent_methods: &reg.inherent_methods,
        local_self_methods: &reg.local_self_methods,
        trait_methods: &reg.trait_methods,
        concrete_trait_impls: &reg.concrete_trait_impls,
        type_trait_candidates: &reg.type_trait_candidates,
        blanket_methods_by_crate: reg.blanket_methods_by_crate.as_counted_slice(),
        poisoned_types: &reg.poisoned_types,
        types_with_unknown_ext_trait: &reg.types_with_unknown_ext_trait,
        unknown_ext_blanket_crates: &reg.unknown_ext_blanket_crates,
        trait_has_unkeyed_override: &reg.trait_has_unkeyed_override,
        type_defs_unique_in_crate: &reg.type_defs_unique_in_crate,
        func_defs_unique_in_crate: &reg.func_defs_unique_in_crate,
        scoped_use_bindings: use_tables.scoped_use_bindings.as_counted_slice(),
        reexports: &use_tables.reexports,
        pub_glob_edges: &use_tables.pub_glob_edges,
        glob_memo: &use_tables.glob_memo,
        local_mod_globs: use_tables.local_mod_globs.as_counted_slice(),
        block_mod_globs: use_tables.block_mod_globs.as_counted_slice(),
        local_enum_globs: use_tables.local_enum_globs.as_counted_slice(),
        external_globs: use_tables.external_globs.as_counted_slice(),
        external_trait_glob_scopes: use_tables.external_trait_glob_scopes.as_counted_slice(),
        external_trait_names: use_tables.external_trait_names.as_counted_slice(),
        external_trait_any_unknown: use_tables.external_trait_any_unknown.as_counted_slice(),
        resolved_type_aliases: &reg.resolved_type_aliases,
        crate_macro_defs: &reg.crate_macro_defs,
    };

    for (idx, result) in results.iter_mut().enumerate() {
        for rel in &mut result.relationships {
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            if rel.relationship_type != RelationshipType::Imports {
                rel.target_symbol = rel.target_symbol.replace("::", ".");
            }
        }
        link_file_relationships(&tables, &reg, files, sidecars, idx, result);
        emit_file_fn_sig_refs(&tables, files, sidecars, idx, result);
    }
}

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
    static LAST_RUST_EXT_VIS_ENTRIES: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

#[doc(hidden)]
#[must_use]
pub fn last_link_work_steps() -> usize {
    LAST_RUST_LINK_STEPS.with(std::cell::Cell::get)
}

#[doc(hidden)]
#[must_use]
pub fn last_ext_vis_entries() -> usize {
    LAST_RUST_EXT_VIS_ENTRIES.with(std::cell::Cell::get)
}

fn reset_link_work_steps() {
    LAST_RUST_LINK_STEPS.with(|c| c.set(0));
    LAST_RUST_EXT_VIS_ENTRIES.with(|c| c.set(0));
}

fn inc_link_work_steps(delta: usize) {
    LAST_RUST_LINK_STEPS.with(|c| c.set(c.get().saturating_add(delta)));
}

fn set_ext_vis_entries(total: usize) {
    LAST_RUST_EXT_VIS_ENTRIES.with(|c| c.set(total));
}

pub(super) fn strip_raw_ident(s: &str) -> &str {
    s.strip_prefix("r#").unwrap_or(s)
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(super) enum RawTypeArg {
    PrimitiveOrStd(String),
    ConstVal(String),
    Nominal(Vec<AstPathSeg>),
    Tuple(Vec<RawTypeArg>),
    Ref {
        is_mut: bool,
        inner: Box<RawTypeArg>,
    },
    Array {
        elem: Box<RawTypeArg>,
        len: String,
    },
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum ResolvedTypeArg {
    PrimitiveOrStd(String),
    ConstVal(String),
    Nominal {
        tk: TypeKey,
        args: Vec<ResolvedTypeArg>,
    },
    ExtNominal {
        key: String,
        args: Vec<ResolvedTypeArg>,
    },
    Tuple(Vec<ResolvedTypeArg>),
    Ref {
        is_mut: bool,
        inner: Box<ResolvedTypeArg>,
    },
    Array {
        elem: Box<ResolvedTypeArg>,
        len: String,
    },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub(super) enum SurfaceLayer {
    SharedRef,
    MutRef,
    RawPtr,
    Box,
    Rc,
    Arc,
    Cow,
    Pin,
    Option,
    Result,
    Lock,
    Cell,
    LockResult,
    SharedGuard,
    MutGuard,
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
    ConstOrStatic,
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
    Arc,
    RefArc,
    Rc,
    RefRc,
    Box,
    RefBox,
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

pub(super) const DERIVE_DEFAULT: u16 = 1 << 0;
pub(super) const DERIVE_CLONE: u16 = 1 << 1;
pub(super) const DERIVE_DEBUG: u16 = 1 << 2;
pub(super) const DERIVE_PARTIAL_EQ: u16 = 1 << 3;
pub(super) const DERIVE_PARTIAL_ORD: u16 = 1 << 4;
pub(super) const DERIVE_ORD: u16 = 1 << 5;
pub(super) const DERIVE_HASH: u16 = 1 << 6;
pub(super) const DERIVE_SERIALIZE: u16 = 1 << 7;
pub(super) const DERIVE_DESERIALIZE: u16 = 1 << 8;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum TraitImplTargetForm {
    AnyArgs,
    Concrete(Vec<RawTypeArg>),
    Complex,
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
    pub(super) range: crate::model::Range,
    pub(super) raw_param_types: Option<Vec<RawTypeArg>>,
}

#[derive(Debug, Clone)]
pub(super) struct TraitMethodInfo {
    pub(super) name: String,
    pub(super) self_kind: SelfParamKind,
    pub(super) has_default_body: bool,
    pub(super) raw_param_types: Option<Vec<RawTypeArg>>,
}

#[derive(Debug, Clone)]
pub(super) struct ImplRecord {
    pub(super) scope: LexicalScope,
    pub(super) target_name: String,
    pub(super) symbol_owner: String,
    pub(super) target_segs: Vec<AstPathSeg>,
    pub(super) trait_segs: Option<Vec<AstPathSeg>>,
    pub(super) methods: Vec<ImplMethodInfo>,
    pub(super) is_trait_impl: bool,
    pub(super) has_macro_body: bool,
    pub(super) is_unconstrained_blanket: bool,
    pub(super) target_kind: ImplTargetKind,
    pub(super) target_ref_kind: ImplTargetRefKind,
    pub(super) target_wrapper: Option<SurfaceLayer>,
    pub(super) inherent_form: InherentImplForm,
    pub(super) trait_target_form: TraitImplTargetForm,
}

#[derive(Debug, Clone)]
pub(super) struct TraitRecord {
    pub(super) inline_mod: Vec<String>,
    pub(super) trait_name: String,
    pub(super) methods: Vec<TraitMethodInfo>,
    pub(super) is_private: bool,
    pub(super) has_macro_body: bool,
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
    ReadLock,
    WriteLock,
    Borrow,
    BorrowMut,
    Deref,
    AsRef,
    AsMut,
    OptionTake,
    OptionGetOrInsert,
    OptionAsDeref,
    OptionAsDerefMut,
    RcGetMut,
    RcMakeMut,
    PinGetMut,
    PinIntoInner,
    MatchOptionOrResult,
    MatchResultErr,
    IterElem { force_mut: Option<bool> },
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
    pub(super) layers: Vec<SurfaceLayer>,
    pub(super) layers_proven: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct AstTypeAliasDef {
    pub(super) inline_mod: Vec<String>,
    pub(super) name: String,
    pub(super) scope: LexicalScope,
    pub(super) type_params: Vec<String>,
    pub(super) target: Option<ScopedTypeRef>,
    pub(super) raw_arg: Option<RawTypeArg>,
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
    Ref {
        base: Box<MethodReceiverFact>,
        is_mut: bool,
    },
    Wrap {
        base: Box<MethodReceiverFact>,
        layer: SurfaceLayer,
    },
    Unresolved,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum CallArgTypeFact {
    Expr(MethodReceiverFact),
    Raw {
        scope: LexicalScope,
        raw: RawTypeArg,
    },
    Literal(&'static str),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum AstRelFact {
    ScopedPath {
        segs: Vec<AstPathSeg>,
        scope: LexicalScope,
        via_self: bool,
        head_is_type_param: bool,
        guard_macros: Vec<String>,
        call_args: Option<Box<[Option<CallArgTypeFact>]>>,
        enclosing_impl_trait: Option<Vec<AstPathSeg>>,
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
        call_args: Option<Box<[Option<CallArgTypeFact>]>>,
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

#[derive(Debug, Clone, Default)]
pub(super) struct MacroImplDefInfo {
    pub name: String,
    pub rhs_idents: Vec<String>,
    pub may_synth_any_type: bool,
}

#[derive(Debug, Clone, Default)]
pub(super) struct MacroInherentFileFacts {
    pub macro_invoked_idents: HashMap<String, bool>,
    pub invoked_item_macro_names: HashMap<String, bool>,
    pub zero_arg_item_macros: Vec<String>,
    pub has_opaque_impl_macro: bool,
    pub has_file_opaque_impl_macro: bool,
    pub macro_impl_defs: Vec<MacroImplDefInfo>,
    pub attr_macro_poisoned_types: Vec<(Vec<String>, String)>,
}

#[derive(Default)]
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
    pub derived_std_traits: CountedMap<(Vec<String>, String), u16>,
    pub copy_types: CountedMap<(Vec<String>, String), bool>,
    pub defs_by_inline_mod: CountedMap<Vec<String>, CountedVec<String>>,
    pub type_generic_arity: CountedMap<(Vec<String>, String), usize>,
    pub type_generic_defaults: CountedMap<(Vec<String>, String), Vec<Option<RawTypeArg>>>,
    pub type_alias_targets: CountedVec<AstTypeAliasDef>,
    pub macro_trait_fn_names: CountedMap<String, bool>,
    pub non_trait_ident_uses: CountedMap<String, bool>,
    pub strict_type_non_trait_uses: CountedMap<String, bool>,
    pub trait_zone_ident_uses: CountedMap<String, bool>,
    pub macro_invoked_idents: CountedMap<String, bool>,
    pub invoked_item_macro_names: CountedMap<String, bool>,
    pub zero_arg_item_macros: CountedVec<String>,
    pub has_opaque_impl_macro: bool,
    pub has_file_opaque_impl_macro: bool,
    pub macro_impl_defs: CountedVec<MacroImplDefInfo>,
    pub attr_macro_poisoned_types: CountedVec<(Vec<String>, String)>,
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
                derived_std_traits: CountedMap::from_map(pf.derived_std_traits),
                copy_types: CountedMap::from_map(pf.copy_types),
                defs_by_inline_mod: CountedMap::from_map(defs_by_inline_mod),
                type_generic_arity: CountedMap::from_map(pf.type_generic_arity),
                type_generic_defaults: CountedMap::from_map(pf.type_generic_defaults),
                type_alias_targets: CountedVec::from_vec(pf.type_alias_targets),
                macro_trait_fn_names: CountedMap::from_map(pf.macro_trait_fn_names),
                non_trait_ident_uses: CountedMap::from_map(pf.non_trait_ident_uses),
                strict_type_non_trait_uses: CountedMap::from_map(pf.strict_type_non_trait_uses),
                trait_zone_ident_uses: CountedMap::from_map(pf.trait_zone_ident_uses),
                macro_invoked_idents: CountedMap::from_map(pf.macro_invoked_idents),
                invoked_item_macro_names: CountedMap::from_map(pf.invoked_item_macro_names),
                zero_arg_item_macros: CountedVec::from_vec(pf.zero_arg_item_macros),
                has_opaque_impl_macro: pf.has_opaque_impl_macro,
                has_file_opaque_impl_macro: pf.has_file_opaque_impl_macro,
                macro_impl_defs: CountedVec::from_vec(pf.macro_impl_defs),
                attr_macro_poisoned_types: CountedVec::from_vec(pf.attr_macro_poisoned_types),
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

fn is_primitive_builtin_type(name: &str) -> bool {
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
            | "()"
            | "!"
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

    fn is_empty(&self) -> bool {
        inc_link_work_steps(1);
        self.0.is_empty()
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
    symbol_owner: String,
    self_kind: SelfParamKind,
    vis: ItemVis,
    is_constrained: bool,
}

#[derive(Debug, Clone)]
struct ResolvedAliasEntry {
    target: Option<TypeKey>,
    layers: Vec<SurfaceLayer>,
    layers_proven: bool,
    type_params: Vec<String>,
    raw_args: Option<Vec<RawTypeArg>>,
    raw_args_missing_explicit: bool,
    target_raw_arg: Option<RawTypeArg>,
    target_scope: LexicalScope,
}

#[derive(Debug, Clone)]
enum InherentMethodEntry {
    UniqueUnconstrained(InherentCandidate),
    UniqueBounded(InherentCandidate),
    ConcreteMap(CountedMap<Vec<ResolvedTypeArg>, Option<InherentCandidate>>),
    Ambiguous,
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

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
enum PreludeTrait {
    Default,
    Clone,
    Drop,
    From,
    TryFrom,
    Into,
    TryInto,
    AsRef,
    AsMut,
    FromIterator,
    Iterator,
    IntoIterator,
    Extend,
    ExactSizeIterator,
    DoubleEndedIterator,
    PartialEq,
    Eq,
    PartialOrd,
    Ord,
    ToOwned,
    ToString,
    Fn,
    FnMut,
    FnOnce,
    Future,
    IntoFuture,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum TraitKey {
    Workspace(TypeKey),
    Prelude(PreludeTrait),
    External {
        norm_path: Vec<String>,
        last_name: String,
        is_std: bool,
    },
}

fn normalize_std_ext_path(segs: &[String]) -> Vec<String> {
    if segs.is_empty() {
        return Vec::new();
    }
    let mut out = segs.to_vec();
    if matches!(out[0].as_str(), "core" | "alloc") {
        "std".clone_into(&mut out[0]);
    }
    out
}

fn prelude_trait_by_name(name: &str) -> Option<PreludeTrait> {
    match name {
        "Default" => Some(PreludeTrait::Default),
        "Clone" => Some(PreludeTrait::Clone),
        "Drop" => Some(PreludeTrait::Drop),
        "From" => Some(PreludeTrait::From),
        "TryFrom" => Some(PreludeTrait::TryFrom),
        "Into" => Some(PreludeTrait::Into),
        "TryInto" => Some(PreludeTrait::TryInto),
        "AsRef" => Some(PreludeTrait::AsRef),
        "AsMut" => Some(PreludeTrait::AsMut),
        "FromIterator" => Some(PreludeTrait::FromIterator),
        "Iterator" => Some(PreludeTrait::Iterator),
        "IntoIterator" => Some(PreludeTrait::IntoIterator),
        "Extend" => Some(PreludeTrait::Extend),
        "ExactSizeIterator" => Some(PreludeTrait::ExactSizeIterator),
        "DoubleEndedIterator" => Some(PreludeTrait::DoubleEndedIterator),
        "PartialEq" => Some(PreludeTrait::PartialEq),
        "Eq" => Some(PreludeTrait::Eq),
        "PartialOrd" => Some(PreludeTrait::PartialOrd),
        "Ord" => Some(PreludeTrait::Ord),
        "ToOwned" => Some(PreludeTrait::ToOwned),
        "ToString" => Some(PreludeTrait::ToString),
        "Fn" => Some(PreludeTrait::Fn),
        "FnMut" => Some(PreludeTrait::FnMut),
        "FnOnce" => Some(PreludeTrait::FnOnce),
        "Future" => Some(PreludeTrait::Future),
        "IntoFuture" => Some(PreludeTrait::IntoFuture),
        _ => None,
    }
}

fn std_path_to_prelude_trait(norm: &[String]) -> Option<PreludeTrait> {
    if norm.len() >= 3 && norm[0] == "std" && norm[1] == "prelude" {
        return norm.last().and_then(|s| prelude_trait_by_name(s));
    }
    match norm.len() {
        3 => match (norm[0].as_str(), norm[1].as_str(), norm[2].as_str()) {
            ("std", "default", "Default") => Some(PreludeTrait::Default),
            ("std", "clone", "Clone") => Some(PreludeTrait::Clone),
            ("std", "ops", "Drop") => Some(PreludeTrait::Drop),
            ("std", "convert", "From") => Some(PreludeTrait::From),
            ("std", "convert", "TryFrom") => Some(PreludeTrait::TryFrom),
            ("std", "convert", "Into") => Some(PreludeTrait::Into),
            ("std", "convert", "TryInto") => Some(PreludeTrait::TryInto),
            ("std", "convert", "AsRef") => Some(PreludeTrait::AsRef),
            ("std", "convert", "AsMut") => Some(PreludeTrait::AsMut),
            ("std", "iter", "FromIterator") => Some(PreludeTrait::FromIterator),
            ("std", "iter", "Iterator") => Some(PreludeTrait::Iterator),
            ("std", "iter", "IntoIterator") => Some(PreludeTrait::IntoIterator),
            ("std", "iter", "Extend") => Some(PreludeTrait::Extend),
            ("std", "iter", "ExactSizeIterator") => Some(PreludeTrait::ExactSizeIterator),
            ("std", "iter", "DoubleEndedIterator") => Some(PreludeTrait::DoubleEndedIterator),
            ("std", "cmp", "PartialEq") => Some(PreludeTrait::PartialEq),
            ("std", "cmp", "Eq") => Some(PreludeTrait::Eq),
            ("std", "cmp", "PartialOrd") => Some(PreludeTrait::PartialOrd),
            ("std", "cmp", "Ord") => Some(PreludeTrait::Ord),
            ("std", "borrow", "ToOwned") => Some(PreludeTrait::ToOwned),
            ("std", "string", "ToString") => Some(PreludeTrait::ToString),
            ("std", "ops", "Fn") => Some(PreludeTrait::Fn),
            ("std", "ops", "FnMut") => Some(PreludeTrait::FnMut),
            ("std", "ops", "FnOnce") => Some(PreludeTrait::FnOnce),
            ("std", "future", "Future") => Some(PreludeTrait::Future),
            ("std", "future", "IntoFuture") => Some(PreludeTrait::IntoFuture),
            _ => None,
        },
        4 => match (
            norm[0].as_str(),
            norm[1].as_str(),
            norm[2].as_str(),
            norm[3].as_str(),
        ) {
            ("std", "ops", "function", "Fn") => Some(PreludeTrait::Fn),
            ("std", "ops", "function", "FnMut") => Some(PreludeTrait::FnMut),
            ("std", "ops", "function", "FnOnce") => Some(PreludeTrait::FnOnce),
            _ => None,
        },
        _ => None,
    }
}

fn trait_key_from_norm_ext_path(norm: Vec<String>) -> Option<TraitKey> {
    if norm.is_empty() {
        return None;
    }
    if let Some(pt) = std_path_to_prelude_trait(&norm) {
        return Some(TraitKey::Prelude(pt));
    }
    let is_std = norm[0] == "std";
    let last_name = norm.last().cloned().unwrap_or_default();
    Some(TraitKey::External {
        norm_path: norm,
        last_name,
        is_std,
    })
}

struct DerivedStdTraitSpec {
    bit: u16,
    self_kind: SelfParamKind,
    prelude: Option<PreludeTrait>,
    std_path: &'static [&'static str],
    non_std_name: Option<&'static str>,
}

fn derived_std_trait_specs_for_method(method: &str) -> &'static [DerivedStdTraitSpec] {
    match method {
        "default" => &[DerivedStdTraitSpec {
            bit: DERIVE_DEFAULT,
            self_kind: SelfParamKind::None,
            prelude: Some(PreludeTrait::Default),
            std_path: &[],
            non_std_name: None,
        }],
        "clone" => &[DerivedStdTraitSpec {
            bit: DERIVE_CLONE,
            self_kind: SelfParamKind::SharedRef,
            prelude: Some(PreludeTrait::Clone),
            std_path: &[],
            non_std_name: None,
        }],
        "clone_from" => &[DerivedStdTraitSpec {
            bit: DERIVE_CLONE,
            self_kind: SelfParamKind::MutRef,
            prelude: Some(PreludeTrait::Clone),
            std_path: &[],
            non_std_name: None,
        }],
        "fmt" => &[DerivedStdTraitSpec {
            bit: DERIVE_DEBUG,
            self_kind: SelfParamKind::SharedRef,
            prelude: None,
            std_path: &["std", "fmt", "Debug"],
            non_std_name: None,
        }],
        "eq" | "ne" => &[DerivedStdTraitSpec {
            bit: DERIVE_PARTIAL_EQ,
            self_kind: SelfParamKind::SharedRef,
            prelude: Some(PreludeTrait::PartialEq),
            std_path: &[],
            non_std_name: None,
        }],
        "partial_cmp" | "lt" | "le" | "gt" | "ge" => &[DerivedStdTraitSpec {
            bit: DERIVE_PARTIAL_ORD,
            self_kind: SelfParamKind::SharedRef,
            prelude: Some(PreludeTrait::PartialOrd),
            std_path: &[],
            non_std_name: None,
        }],
        "cmp" => &[DerivedStdTraitSpec {
            bit: DERIVE_ORD,
            self_kind: SelfParamKind::SharedRef,
            prelude: Some(PreludeTrait::Ord),
            std_path: &[],
            non_std_name: None,
        }],
        "max" | "min" | "clamp" => &[DerivedStdTraitSpec {
            bit: DERIVE_ORD,
            self_kind: SelfParamKind::ByValue,
            prelude: Some(PreludeTrait::Ord),
            std_path: &[],
            non_std_name: None,
        }],
        "hash" => &[DerivedStdTraitSpec {
            bit: DERIVE_HASH,
            self_kind: SelfParamKind::SharedRef,
            prelude: None,
            std_path: &["std", "hash", "Hash"],
            non_std_name: None,
        }],
        "hash_slice" => &[DerivedStdTraitSpec {
            bit: DERIVE_HASH,
            self_kind: SelfParamKind::None,
            prelude: None,
            std_path: &["std", "hash", "Hash"],
            non_std_name: None,
        }],
        "serialize" => &[DerivedStdTraitSpec {
            bit: DERIVE_SERIALIZE,
            self_kind: SelfParamKind::SharedRef,
            prelude: None,
            std_path: &[],
            non_std_name: Some("Serialize"),
        }],
        "deserialize" => &[DerivedStdTraitSpec {
            bit: DERIVE_DESERIALIZE,
            self_kind: SelfParamKind::None,
            prelude: None,
            std_path: &[],
            non_std_name: Some("Deserialize"),
        }],
        _ => &[],
    }
}

#[derive(Default)]
struct ExtVisSet {
    visible_paths: CountedMap<Vec<String>, bool>,
    visible_non_std_names: CountedMap<String, bool>,
    visible_glob_prefixes: CountedMap<Vec<String>, bool>,
    non_std_glob_roots: CountedMap<String, bool>,
    has_std_io_prelude_glob: bool,
    has_serde_glob: bool,
}

impl ExtVisSet {
    fn is_empty(&self) -> bool {
        self.visible_paths.is_empty()
            && self.visible_non_std_names.is_empty()
            && self.visible_glob_prefixes.is_empty()
    }

    fn entry_count(&self) -> usize {
        self.visible_paths.0.len()
            + self.visible_non_std_names.0.len()
            + self.visible_glob_prefixes.0.len()
    }

    fn add_visible_ext_path(&mut self, norm: Vec<String>) {
        if norm.is_empty() {
            return;
        }
        if let Some(last) = norm.last()
            && norm[0] != "std"
            && !last.is_empty()
        {
            self.visible_non_std_names.insert(last.clone(), true);
        }
        self.visible_paths.insert(norm, true);
    }

    fn add_visible_glob_prefix(&mut self, prefix: Vec<String>) {
        if prefix.is_empty() {
            return;
        }
        if prefix.len() == 3 && prefix[0] == "std" && prefix[1] == "io" && prefix[2] == "prelude" {
            self.has_std_io_prelude_glob = true;
        }
        if prefix.len() == 1 && prefix[0] == "serde" {
            self.has_serde_glob = true;
        }
        if prefix[0] != "std" && !prefix[0].is_empty() {
            self.non_std_glob_roots.insert(prefix[0].clone(), true);
        }
        self.visible_glob_prefixes.insert(prefix, true);
    }

    fn extend_from(&mut self, other: &Self) {
        for p in other.visible_paths.keys() {
            self.visible_paths.insert(p.clone(), true);
        }
        for nm in other.visible_non_std_names.keys() {
            self.visible_non_std_names.insert(nm.clone(), true);
        }
        for gp in other.visible_glob_prefixes.keys() {
            self.visible_glob_prefixes.insert(gp.clone(), true);
        }
        for root in other.non_std_glob_roots.keys() {
            self.non_std_glob_roots.insert(root.clone(), true);
        }
        self.has_std_io_prelude_glob |= other.has_std_io_prelude_glob;
        self.has_serde_glob |= other.has_serde_glob;
    }

    fn matches_ext_trait(&self, norm_path: &[String], last_name: &str, is_std: bool) -> bool {
        if self.visible_paths.contains_key(norm_path) {
            return true;
        }
        if !is_std && !last_name.is_empty() && self.visible_non_std_names.contains_key(last_name) {
            return true;
        }
        if is_std {
            if self.has_std_io_prelude_glob && is_std_io_prelude_trait(norm_path) {
                return true;
            }
            if !self.visible_glob_prefixes.is_empty() && norm_path.len() > 1 {
                let mut pref = Vec::with_capacity(norm_path.len() - 1);
                for seg in norm_path.iter().take(norm_path.len() - 1) {
                    pref.push(seg.clone());
                    if self.visible_glob_prefixes.contains_key(&pref) {
                        return true;
                    }
                }
            }
        } else if let Some(first) = norm_path.first()
            && self.non_std_glob_roots.contains_key(first)
        {
            return true;
        }
        false
    }

    fn matches_non_std_name(&self, name: &str) -> bool {
        self.visible_non_std_names.contains_key(name) || self.has_serde_glob
    }

    fn collect_up_to_two_glob_prefixes(&self, found: &mut Vec<Vec<String>>) -> bool {
        if self.visible_glob_prefixes.len() > 1 {
            return false;
        }
        for p in self.visible_glob_prefixes.keys() {
            if !slice_has(found, p) {
                found.push(p.clone());
                if found.len() > 1 {
                    return false;
                }
            }
        }
        true
    }
}

const MAX_SHARED_EXT_VIS_IDS: usize = 16;

struct ScopeExtTraits {
    known_methods: Vec<(&'static str, u8)>,
    has_unknown_ext_trait: bool,
    direct_vis: ExtVisSet,
    shared_vis_ids: Vec<usize>,
    shared_vis_seen: HashMap<usize, bool>,
}

impl ScopeExtTraits {
    fn new() -> Self {
        Self {
            known_methods: Vec::new(),
            has_unknown_ext_trait: false,
            direct_vis: ExtVisSet::default(),
            shared_vis_ids: Vec::new(),
            shared_vis_seen: HashMap::new(),
        }
    }

    fn add_known_methods(&mut self, methods: &'static [(&'static str, u8)]) {
        for &(m, mask) in methods {
            if let Some(entry) = self.known_methods.iter_mut().find(|(x, _)| *x == m) {
                entry.1 |= mask;
            } else {
                self.known_methods.push((m, mask));
            }
        }
    }

    fn add_visible_ext_path(&mut self, norm: Vec<String>) {
        self.direct_vis.add_visible_ext_path(norm);
    }

    fn add_visible_glob_prefix(&mut self, prefix: Vec<String>) {
        self.direct_vis.add_visible_glob_prefix(prefix);
    }

    fn add_shared_vis(&mut self, id: usize) {
        inc_link_work_steps(1);
        if self.shared_vis_seen.is_empty() && self.shared_vis_ids.len() < MAX_SHARED_EXT_VIS_IDS {
            if !slice_has(&self.shared_vis_ids, &id) {
                self.shared_vis_ids.push(id);
            }
            return;
        }
        if self.shared_vis_seen.is_empty() {
            for &prev in &self.shared_vis_ids {
                self.shared_vis_seen.insert(prev, true);
            }
        }
        if self.shared_vis_seen.insert(id, true).is_none() {
            self.shared_vis_ids.push(id);
        }
    }
}

#[derive(Default)]
struct ScopeExtTraitTables {
    by_file: CountedVec<CountedMap<LexicalScope, ScopeExtTraits>>,
    shared_vis_sets: CountedVec<ExtVisSet>,
}

impl ScopeExtTraitTables {
    fn has_visible_ext_trait(
        &self,
        file_idx: usize,
        scope: &LexicalScope,
        norm_path: &[String],
        last_name: &str,
        is_std: bool,
    ) -> bool {
        let Some(ext_map) = self.by_file.get(file_idx) else {
            return false;
        };
        for depth in (0..=scope.block_ids.len()).rev() {
            let prefix = LexicalScope {
                inline_mods: scope.inline_mods.clone(),
                block_ids: scope.block_ids.iter().take(depth).copied().collect(),
            };
            let Some(st) = ext_map.get(&prefix) else {
                continue;
            };
            if st
                .direct_vis
                .matches_ext_trait(norm_path, last_name, is_std)
            {
                return true;
            }
            for &vid in &st.shared_vis_ids {
                if self.shared_vis_sets[vid].matches_ext_trait(norm_path, last_name, is_std) {
                    return true;
                }
            }
        }
        false
    }

    fn has_visible_non_std_name(&self, file_idx: usize, scope: &LexicalScope, name: &str) -> bool {
        let Some(ext_map) = self.by_file.get(file_idx) else {
            return false;
        };
        for depth in (0..=scope.block_ids.len()).rev() {
            let prefix = LexicalScope {
                inline_mods: scope.inline_mods.clone(),
                block_ids: scope.block_ids.iter().take(depth).copied().collect(),
            };
            let Some(st) = ext_map.get(&prefix) else {
                continue;
            };
            if st.direct_vis.matches_non_std_name(name) {
                return true;
            }
            for &vid in &st.shared_vis_ids {
                if self.shared_vis_sets[vid].matches_non_std_name(name) {
                    return true;
                }
            }
        }
        false
    }

    fn unique_visible_ext_glob_prefix(
        &self,
        file_idx: usize,
        scope: &LexicalScope,
    ) -> Option<Vec<String>> {
        let map = self.by_file.get(file_idx)?;
        let mut found: Vec<Vec<String>> = Vec::new();
        for depth in (0..=scope.block_ids.len()).rev() {
            let prefix = LexicalScope {
                inline_mods: scope.inline_mods.clone(),
                block_ids: scope.block_ids.iter().take(depth).copied().collect(),
            };
            if let Some(st) = map.get(&prefix) {
                if !st.direct_vis.collect_up_to_two_glob_prefixes(&mut found) {
                    return None;
                }
                for &vid in &st.shared_vis_ids {
                    if !self.shared_vis_sets[vid].collect_up_to_two_glob_prefixes(&mut found) {
                        return None;
                    }
                }
            }
        }
        if found.len() == 1 {
            found.into_iter().next()
        } else {
            None
        }
    }
}

pub(super) fn slice_has<T: PartialEq>(items: &[T], target: &T) -> bool {
    for item in items {
        if item == target {
            return true;
        }
    }
    false
}

const SELF_MASK_NONE: u8 = 1 << 0;
const SELF_MASK_BY_VALUE: u8 = 1 << 1;
const SELF_MASK_SHARED: u8 = 1 << 2;
const SELF_MASK_MUT: u8 = 1 << 3;
const SELF_MASK_PIN: u8 = 1 << 4;
const SELF_MASK_ARBITRARY: u8 = 1 << 5;
const SELF_MASK_ANY_SELF: u8 = SELF_MASK_BY_VALUE | SELF_MASK_SHARED | SELF_MASK_MUT;

fn self_param_kind_mask(kind: SelfParamKind) -> u8 {
    match kind {
        SelfParamKind::None => SELF_MASK_NONE,
        SelfParamKind::ByValue => SELF_MASK_BY_VALUE,
        SelfParamKind::SharedRef => SELF_MASK_SHARED,
        SelfParamKind::MutRef => SELF_MASK_MUT,
        SelfParamKind::Arc
        | SelfParamKind::RefArc
        | SelfParamKind::Rc
        | SelfParamKind::RefRc
        | SelfParamKind::Box
        | SelfParamKind::RefBox
        | SelfParamKind::Arbitrary => SELF_MASK_ARBITRARY,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum TraitCheckMode {
    PathCall,
    MethodCallAnySelf,
    MethodCallStepZeroSharedRef,
    MethodCallStepZeroMutRef,
}

fn self_mask_can_beat(mask: u8, mode: TraitCheckMode) -> bool {
    match mode {
        TraitCheckMode::PathCall => mask != 0,
        TraitCheckMode::MethodCallAnySelf => (mask & !SELF_MASK_NONE) != 0,
        TraitCheckMode::MethodCallStepZeroSharedRef => {
            (mask & (SELF_MASK_BY_VALUE | SELF_MASK_ARBITRARY)) != 0
        }
        TraitCheckMode::MethodCallStepZeroMutRef => {
            (mask & (SELF_MASK_BY_VALUE | SELF_MASK_SHARED | SELF_MASK_ARBITRARY)) != 0
        }
    }
}

#[derive(Default)]
struct ScopeWsTraitMethods {
    direct: CountedMap<String, u8>,
    shared: Vec<usize>,
    merged_sets: HashMap<usize, bool>,
    direct_traits: Vec<usize>,
    trait_bit_sets: Vec<usize>,
}

const MAX_SHARED_WS_TRAIT_SETS: usize = 16;

impl ScopeWsTraitMethods {
    fn add_direct_trait(&mut self, tid: usize) {
        if !slice_has(&self.direct_traits, &tid) {
            self.direct_traits.push(tid);
        }
    }

    fn add_trait_bit_set(&mut self, bs_id: usize) {
        if !slice_has(&self.trait_bit_sets, &bs_id) {
            self.trait_bit_sets.push(bs_id);
        }
    }

    fn add_set(&mut self, set_id: usize, shared_sets: &[CountedMap<String, u8>]) {
        if self.merged_sets.is_empty() {
            for &id in &self.shared {
                if id == set_id {
                    return;
                }
            }
        }
        if self.merged_sets.is_empty() && self.shared.len() < MAX_SHARED_WS_TRAIT_SETS {
            self.shared.push(set_id);
            return;
        }
        if self.merged_sets.is_empty() {
            for prev_id in self.shared.drain(..) {
                if self.merged_sets.insert(prev_id, true).is_none() {
                    for (name, &mask) in &shared_sets[prev_id] {
                        *self.direct.entry(name.clone()).or_insert(0) |= mask;
                    }
                }
            }
        }
        if self.merged_sets.insert(set_id, true).is_none() {
            for (name, &mask) in &shared_sets[set_id] {
                *self.direct.entry(name.clone()).or_insert(0) |= mask;
            }
        }
    }
}

#[derive(Default)]
struct ScopeWsTraitTables {
    shared_sets: Vec<CountedMap<String, u8>>,
    by_file: CountedVec<CountedMap<LexicalScope, ScopeWsTraitMethods>>,
    trait_id_by_key: HashMap<TypeKey, usize>,
    shared_trait_bits: Vec<BitState>,
}

impl ScopeWsTraitTables {
    fn method_mask(&self, file_idx: usize, scope: &LexicalScope, method: &str) -> u8 {
        let Some(entry) = self.by_file[file_idx].get(scope) else {
            return 0;
        };
        let mut mask = entry.direct.get(method).copied().unwrap_or(0);
        for &set_id in &entry.shared {
            if let Some(&m) = self.shared_sets[set_id].get(method) {
                mask |= m;
            }
        }
        mask
    }

    fn has_visible_ws_trait(
        &self,
        file_idx: usize,
        scope: &LexicalScope,
        tr_tkey: &TypeKey,
    ) -> bool {
        let Some(&tid) = self.trait_id_by_key.get(tr_tkey) else {
            return false;
        };
        let Some(file_map) = self.by_file.get(file_idx) else {
            return false;
        };
        for depth in (0..=scope.block_ids.len()).rev() {
            let prefix = LexicalScope {
                inline_mods: scope.inline_mods.clone(),
                block_ids: scope.block_ids.iter().take(depth).copied().collect(),
            };
            let Some(entry) = file_map.get(&prefix) else {
                continue;
            };
            if slice_has(&entry.direct_traits, &tid) {
                return true;
            }
            if entry
                .trait_bit_sets
                .iter()
                .any(|&bs_idx| self.shared_trait_bits[bs_idx].has_bit(tid))
            {
                return true;
            }
        }
        false
    }
}

#[derive(Debug, Clone)]
struct TraitImplMethodCandidate {
    trait_key: TraitKey,
    target_file: usize,
    target_owner: String,
    self_kind: SelfParamKind,
    target_ref_kind: ImplTargetRefKind,
    target_wrapper: Option<SurfaceLayer>,
    is_unconstrained_blanket: bool,
    trait_target_form: TraitImplTargetForm,
    resolved_target_args: Option<Vec<ResolvedTypeArg>>,
    param_types: Option<Vec<Option<ResolvedTypeArg>>>,
}

#[derive(Debug, Clone)]
struct TraitImplOverrideRecord {
    impl_file: usize,
    symbol_owner: String,
    method_name: String,
    range: crate::model::Range,
    trait_file: usize,
    trait_name: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum ExtImportKind {
    NonTrait,
    KnownTrait(&'static [(&'static str, u8)]),
    Unknown,
}

struct LinkTables<'a> {
    layout: &'a CargoLayout,
    sidecars: CountedSlice<'a, RustFileSidecar>,
    inherent_methods: &'a CountedMap<(TypeKey, String), InherentMethodEntry>,
    local_self_methods: &'a CountedMap<LocalSelfMethodKey, InherentMethodEntry>,
    types_with_unknown_inherent_impl: &'a CountedMap<TypeKey, bool>,
    types_with_macro_inherent_impl: &'a CountedMap<TypeKey, bool>,
    trait_methods: &'a CountedMap<(TypeKey, String), usize>,
    concrete_trait_impls: &'a CountedMap<(TypeKey, TypeKey), ConcreteTraitImplEntry>,
    trait_has_unkeyed_override: &'a CountedMap<(TypeKey, String), bool>,
    workspace_trait_fn_names: &'a CountedMap<String, bool>,
    scope_ws_trait_methods: &'a ScopeWsTraitTables,
    scope_ws_macro_body_traits: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    concrete_trait_impl_methods: &'a CountedMap<(TypeKey, String), Vec<TraitImplMethodCandidate>>,
    concrete_trait_macro_impls: &'a CountedMap<TypeKey, Vec<Option<TraitKey>>>,
    concrete_trait_unknown_methods: &'a CountedMap<(TypeKey, String), bool>,
    blanket_trait_impl_methods: &'a CountedMap<String, Vec<TraitImplMethodCandidate>>,
    blanket_trait_macro_impls: &'a [TraitKey],
    type_defs_unique_in_crate: &'a CountedMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: &'a CountedMap<(usize, String), Option<ModLoc>>,
    crate_macro_defs: &'a CountedMap<(usize, String), bool>,
    scoped_use_bindings: CountedSlice<'a, CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: &'a ReexportMap,
    pub_glob_edges: &'a GlobEdgeMap,
    glob_memo: &'a GlobMemoMap,
    block_mod_globs: CountedSlice<'a, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    local_enum_globs: CountedSlice<'a, CountedVec<(LexicalScope, ModLoc, String)>>,
    external_globs: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    refused_poison_scopes: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
    scope_ext_traits: &'a ScopeExtTraitTables,
    ext_binding_paths: CountedSlice<'a, CountedMap<(LexicalScope, String), Vec<String>>>,
    resolved_type_aliases: &'a CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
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

type LocalAnonUseEntry = (LexicalScope, bool, ModLoc, Vec<String>);
type ExtNamedUseMap = HashMap<(LexicalScope, String), (bool, ExtImportKind, ExtPathKey)>;
type ExtAnonUseEntry = (LexicalScope, bool, ExtImportKind, ExtPathKey);

struct UseTables {
    scoped_use_bindings: CountedVec<CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_memo: GlobMemoMap,
    local_mod_globs: CountedVec<CountedVec<(LexicalScope, ModLoc)>>,
    block_mod_globs: CountedVec<CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    local_enum_globs: CountedVec<CountedVec<(LexicalScope, ModLoc, String)>>,
    external_globs: CountedVec<CountedMap<LexicalScope, bool>>,
    refused_poison_scopes: CountedVec<CountedMap<LexicalScope, bool>>,
    scope_ext_traits: ScopeExtTraitTables,
    ext_binding_paths: CountedVec<CountedMap<(LexicalScope, String), Vec<String>>>,
    local_anon_uses: CountedVec<CountedVec<LocalAnonUseEntry>>,
}

#[derive(Clone, PartialEq, Eq, Hash)]
enum ExtPathKey {
    External(Vec<String>),
    LocalUnresolved(usize, Vec<String>, Vec<String>),
    Refused,
}

struct UsePassState {
    scoped_use_bindings: CountedVec<CountedMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_seen: HashMap<(ModId, ModLoc), bool>,
    local_mod_globs: CountedVec<CountedVec<(LexicalScope, ModLoc)>>,
    local_glob_seen: Vec<HashMap<(LexicalScope, ModLoc), bool>>,
    pending_enum_globs: Vec<Vec<(LexicalScope, bool, ModLoc, String)>>,
    external_globs: CountedVec<CountedMap<LexicalScope, bool>>,
    refused_poison_scopes: CountedVec<CountedMap<LexicalScope, bool>>,
    external_named_uses: Vec<ExtNamedUseMap>,
    external_anon_uses: Vec<Vec<ExtAnonUseEntry>>,
    local_anon_uses: Vec<Vec<LocalAnonUseEntry>>,
    pub_external_glob_mods: HashMap<ModId, bool>,
    external_glob_prefixes: Vec<HashMap<LexicalScope, Vec<Vec<String>>>>,
    pub_external_glob_prefixes: HashMap<ModId, Vec<Vec<String>>>,
    refused_pub_globs: HashMap<ModId, bool>,
    refused_priv_globs: HashMap<ModId, bool>,
}

fn mark_refused_glob(idx: usize, scope: &LexicalScope, is_pub: bool, state: &mut UsePassState) {
    state.external_globs[idx].insert(scope.clone(), true);
    state.refused_poison_scopes[idx].insert(scope.clone(), true);
    if scope.block_ids.is_empty() {
        let mid = (idx, scope.inline_mods.clone());
        state.refused_priv_globs.insert(mid.clone(), true);
        if is_pub {
            state.pub_external_glob_mods.insert(mid.clone(), true);
            state.refused_pub_globs.insert(mid, true);
        }
    }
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

fn record_non_refused_external_glob(idx: usize, uf: &AstUseFact, state: &mut UsePassState) {
    state.external_globs[idx].insert(uf.scope.clone(), true);
    if uf.is_pub && uf.scope.block_ids.is_empty() {
        state
            .pub_external_glob_mods
            .insert((idx, uf.scope.inline_mods.clone()), true);
    }
    let mut raw_segs = None;
    if let Some(AstPathSeg::Ident {
        name: head,
        has_generics: false,
        ..
    }) = uf.segs.first()
    {
        for depth in (0..=uf.scope.block_ids.len()).rev() {
            let prefix_scope = LexicalScope {
                inline_mods: uf.scope.inline_mods.clone(),
                block_ids: uf.scope.block_ids.iter().take(depth).copied().collect(),
            };
            if let Some((_, _, ExtPathKey::External(base))) =
                state.external_named_uses[idx].get(&(prefix_scope, head.clone()))
            {
                let mut expanded = base.clone();
                expanded.extend(segs_to_strings(uf.segs.iter().skip(1)));
                raw_segs = Some(expanded);
                break;
            }
        }
    }
    let raw = raw_segs.unwrap_or_else(|| segs_to_strings(uf.segs.iter()));
    let norm = normalize_std_ext_path(&raw);
    if norm.is_empty() || matches!(norm[0].as_str(), "crate" | "self" | "super") {
        return;
    }
    let list = state.external_glob_prefixes[idx]
        .entry(uf.scope.clone())
        .or_default();
    if !slice_has(list, &norm) {
        list.push(norm.clone());
    }
    if uf.is_pub && uf.scope.block_ids.is_empty() {
        let pub_list = state
            .pub_external_glob_prefixes
            .entry((idx, uf.scope.inline_mods.clone()))
            .or_default();
        if !slice_has(pub_list, &norm) {
            pub_list.push(norm);
        }
    }
}

fn register_glob_from_resolution(
    idx: usize,
    uf: &AstUseFact,
    resolved: Option<ModResolution>,
    alias_binding: Option<UseBinding>,
    refused_files: &[bool],
    state: &mut UsePassState,
) {
    let targets_refused_file = resolved
        .as_ref()
        .is_some_and(|res| refused_files[res.loc.file_idx])
        || matches!(
            &alias_binding,
            Some(UseBinding::Module(loc) | UseBinding::Item { loc, .. })
                if refused_files[loc.file_idx]
        );
    if targets_refused_file {
        mark_refused_glob(idx, &uf.scope, uf.is_pub, state);
        return;
    }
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
            state.pending_enum_globs[idx].push((
                uf.scope.clone(),
                uf.is_pub,
                res.loc,
                res.tail[0].clone(),
            ));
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
                state.pending_enum_globs[idx].push((
                    uf.scope.clone(),
                    uf.is_pub,
                    loc,
                    item_segs[0].clone(),
                ));
            }
            _ => {
                record_non_refused_external_glob(idx, uf, state);
            }
        }
        return;
    }
    record_non_refused_external_glob(idx, uf, state);
}

fn ident_has_ext_suffix(name: &str) -> bool {
    name.strip_suffix("Ext").is_some_and(|p| !p.is_empty())
}

fn prelude_trait_method_mask(method: &str) -> u8 {
    match method {
        "default" | "from" | "try_from" | "from_iter" => SELF_MASK_NONE,
        "poll" | "pin_drop" => SELF_MASK_PIN,
        "drop"
        | "call_mut"
        | "clone_from"
        | "as_mut"
        | "extend"
        | "extend_one"
        | "extend_reserve"
        | "extend_one_unchecked"
        | "next"
        | "next_chunk"
        | "advance_by"
        | "nth"
        | "by_ref"
        | "try_collect"
        | "try_fold"
        | "try_for_each"
        | "try_reduce"
        | "all"
        | "any"
        | "find"
        | "find_map"
        | "try_find"
        | "position"
        | "rposition" => SELF_MASK_MUT,
        "call" | "clone" | "as_ref" | "to_owned" | "clone_into" | "to_string" | "size_hint"
        | "len" => SELF_MASK_SHARED,
        "call_once" | "into" | "try_into" | "into_iter" | "into_future" | "max" | "min"
        | "clamp" | "eq" | "ne" | "partial_cmp" | "lt" | "le" | "gt" | "ge" | "cmp" | "eq_by"
        | "cmp_by" | "partial_cmp_by" | "count" | "last" | "step_by" | "chain" | "zip"
        | "intersperse" | "intersperse_with" | "map" | "for_each" | "filter" | "filter_map"
        | "enumerate" | "peekable" | "skip_while" | "take_while" | "map_while" | "skip"
        | "take" | "scan" | "flat_map" | "flatten" | "map_windows" | "fuse" | "inspect"
        | "collect" | "collect_into" | "partition" | "partition_in_place" | "is_partitioned"
        | "fold" | "reduce" | "max_by_key" | "max_by" | "min_by_key" | "min_by" | "rev"
        | "unzip" | "copied" | "cloned" | "cycle" | "array_chunks" | "sum" | "product"
        | "is_sorted" | "is_sorted_by" | "is_sorted_by_key" => SELF_MASK_BY_VALUE,
        _ => 0,
    }
}

#[allow(clippy::too_many_lines, clippy::match_same_arms)]
fn classify_external_use_path(segs: &[AstPathSeg]) -> ExtImportKind {
    let clean: Vec<&str> = segs
        .iter()
        .filter(|s| !matches!(s, AstPathSeg::ExternRoot))
        .map(AstPathSeg::as_str)
        .collect();
    let Some(&root) = clean.first() else {
        return ExtImportKind::Unknown;
    };
    let last = *clean.last().unwrap_or(&"");
    let sub = clean.get(1).copied().unwrap_or("");

    if matches!(root, "std" | "core" | "alloc") {
        if clean.len() == 2
            && matches!(
                last,
                "io" | "fs"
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
                    | "fmt"
                    | "rc"
                    | "cell"
                    | "pin"
                    | "borrow"
                    | "ops"
                    | "marker"
                    | "cmp"
                    | "any"
                    | "hash"
                    | "ffi"
                    | "net"
                    | "future"
                    | "task"
                    | "num"
            )
        {
            return ExtImportKind::NonTrait;
        }
        return match (sub, last) {
            ("any", "Any") => ExtImportKind::KnownTrait(&[("type_id", SELF_MASK_SHARED)]),
            ("any", "TypeId") => ExtImportKind::NonTrait,
            ("borrow", "Borrow") => ExtImportKind::KnownTrait(&[("borrow", SELF_MASK_SHARED)]),
            ("borrow", "BorrowMut") => ExtImportKind::KnownTrait(&[("borrow_mut", SELF_MASK_MUT)]),
            ("hash", "Hash") => ExtImportKind::KnownTrait(&[
                ("hash", SELF_MASK_SHARED),
                ("hash_slice", SELF_MASK_NONE),
            ]),
            ("hash", "Hasher") => ExtImportKind::KnownTrait(&[
                ("finish", SELF_MASK_SHARED),
                ("write", SELF_MASK_MUT),
                ("write_u8", SELF_MASK_MUT),
                ("write_u16", SELF_MASK_MUT),
                ("write_u32", SELF_MASK_MUT),
                ("write_u64", SELF_MASK_MUT),
                ("write_u128", SELF_MASK_MUT),
                ("write_usize", SELF_MASK_MUT),
                ("write_i8", SELF_MASK_MUT),
                ("write_i16", SELF_MASK_MUT),
                ("write_i32", SELF_MASK_MUT),
                ("write_i64", SELF_MASK_MUT),
                ("write_i128", SELF_MASK_MUT),
                ("write_isize", SELF_MASK_MUT),
                ("write_length_prefix", SELF_MASK_MUT),
                ("write_str", SELF_MASK_MUT),
            ]),
            ("hash", "BuildHasher") => ExtImportKind::KnownTrait(&[
                ("build_hasher", SELF_MASK_SHARED),
                ("hash_one", SELF_MASK_SHARED),
            ]),
            (
                "fmt",
                "Display" | "Debug" | "LowerHex" | "UpperHex" | "Octal" | "Binary" | "Pointer"
                | "LowerExp" | "UpperExp",
            ) => ExtImportKind::KnownTrait(&[("fmt", SELF_MASK_SHARED)]),
            ("fmt", "Write") => ExtImportKind::KnownTrait(&[
                ("write_str", SELF_MASK_MUT),
                ("write_char", SELF_MASK_MUT),
                ("write_fmt", SELF_MASK_MUT),
            ]),
            ("io", "Read") => ExtImportKind::KnownTrait(&[
                ("read", SELF_MASK_MUT),
                ("read_vectored", SELF_MASK_MUT),
                ("is_read_vectored", SELF_MASK_SHARED),
                ("read_to_end", SELF_MASK_MUT),
                ("read_to_string", SELF_MASK_MUT),
                ("read_exact", SELF_MASK_MUT),
                ("read_buf", SELF_MASK_MUT),
                ("read_buf_exact", SELF_MASK_MUT),
                ("by_ref", SELF_MASK_MUT),
                ("bytes", SELF_MASK_BY_VALUE),
                ("chain", SELF_MASK_BY_VALUE),
                ("take", SELF_MASK_BY_VALUE),
            ]),
            ("io", "BufRead") => ExtImportKind::KnownTrait(&[
                ("fill_buf", SELF_MASK_MUT),
                ("consume", SELF_MASK_MUT),
                ("read_until", SELF_MASK_MUT),
                ("read_line", SELF_MASK_MUT),
                ("split", SELF_MASK_BY_VALUE),
                ("lines", SELF_MASK_BY_VALUE),
            ]),
            ("io", "Write") => ExtImportKind::KnownTrait(&[
                ("write", SELF_MASK_MUT),
                ("write_vectored", SELF_MASK_MUT),
                ("is_write_vectored", SELF_MASK_SHARED),
                ("flush", SELF_MASK_MUT),
                ("write_all", SELF_MASK_MUT),
                ("write_all_vectored", SELF_MASK_MUT),
                ("write_fmt", SELF_MASK_MUT),
                ("by_ref", SELF_MASK_MUT),
            ]),
            ("io", "Seek") => ExtImportKind::KnownTrait(&[
                ("seek", SELF_MASK_MUT),
                ("rewind", SELF_MASK_MUT),
                ("stream_len", SELF_MASK_MUT),
                ("stream_position", SELF_MASK_MUT),
                ("seek_relative", SELF_MASK_MUT),
            ]),
            ("os", "PermissionsExt") => ExtImportKind::KnownTrait(&[
                ("mode", SELF_MASK_SHARED),
                ("set_mode", SELF_MASK_MUT),
                ("from_mode", SELF_MASK_NONE),
            ]),
            (
                "os",
                "symlink" | "OwnedFd" | "BorrowedFd" | "RawFd" | "RawHandle" | "OwnedHandle"
                | "BorrowedHandle",
            ) => ExtImportKind::NonTrait,
            ("os", "MetadataExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[
                    ("dev", SELF_MASK_SHARED),
                    ("ino", SELF_MASK_SHARED),
                    ("mode", SELF_MASK_SHARED),
                    ("nlink", SELF_MASK_SHARED),
                    ("uid", SELF_MASK_SHARED),
                    ("gid", SELF_MASK_SHARED),
                    ("rdev", SELF_MASK_SHARED),
                    ("size", SELF_MASK_SHARED),
                    ("atime", SELF_MASK_SHARED),
                    ("atime_nsec", SELF_MASK_SHARED),
                    ("mtime", SELF_MASK_SHARED),
                    ("mtime_nsec", SELF_MASK_SHARED),
                    ("ctime", SELF_MASK_SHARED),
                    ("ctime_nsec", SELF_MASK_SHARED),
                    ("blksize", SELF_MASK_SHARED),
                    ("blocks", SELF_MASK_SHARED),
                    ("attrib", SELF_MASK_SHARED),
                ])
            }
            ("os", "FileExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[
                    ("read_at", SELF_MASK_SHARED),
                    ("read_vectored_at", SELF_MASK_SHARED),
                    ("read_exact_at", SELF_MASK_SHARED),
                    ("read_buf_at", SELF_MASK_SHARED),
                    ("read_buf_exact_at", SELF_MASK_SHARED),
                    ("write_at", SELF_MASK_SHARED),
                    ("write_vectored_at", SELF_MASK_SHARED),
                    ("write_all_at", SELF_MASK_SHARED),
                ])
            }
            ("os", "OpenOptionsExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[
                    ("mode", SELF_MASK_MUT),
                    ("custom_flags", SELF_MASK_MUT),
                ])
            }
            ("os", "DirBuilderExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[("mode", SELF_MASK_MUT)])
            }
            ("os", "FileTypeExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[
                    ("is_block_device", SELF_MASK_SHARED),
                    ("is_char_device", SELF_MASK_SHARED),
                    ("is_fifo", SELF_MASK_SHARED),
                    ("is_socket", SELF_MASK_SHARED),
                ])
            }
            ("os", "DirEntryExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[("ino", SELF_MASK_SHARED)])
            }
            ("os", "ExitStatusExt") if clean.get(2).copied() == Some("unix") => {
                ExtImportKind::KnownTrait(&[
                    ("from_raw", SELF_MASK_NONE),
                    ("signal", SELF_MASK_SHARED),
                    ("core_dumped", SELF_MASK_SHARED),
                    ("stopped_signal", SELF_MASK_SHARED),
                    ("continued", SELF_MASK_SHARED),
                    ("into_raw", SELF_MASK_BY_VALUE),
                ])
            }
            ("os", "MetadataExt" | "FileExt") => ExtImportKind::Unknown,
            ("str", "FromStr") => ExtImportKind::KnownTrait(&[("from_str", SELF_MASK_NONE)]),
            ("error", "Error") => ExtImportKind::KnownTrait(&[
                ("source", SELF_MASK_SHARED),
                ("description", SELF_MASK_SHARED),
                ("cause", SELF_MASK_SHARED),
                ("provide", SELF_MASK_SHARED),
            ]),
            ("iter", "ExactSizeIterator") => ExtImportKind::KnownTrait(&[
                ("len", SELF_MASK_SHARED),
                ("is_empty", SELF_MASK_SHARED),
            ]),
            ("iter", "DoubleEndedIterator") => ExtImportKind::KnownTrait(&[
                ("next_back", SELF_MASK_MUT),
                ("nth_back", SELF_MASK_MUT),
                ("try_rfold", SELF_MASK_MUT),
                ("rfold", SELF_MASK_BY_VALUE),
                ("rfind", SELF_MASK_MUT),
                ("advance_back_by", SELF_MASK_MUT),
            ]),
            ("iter", "FusedIterator") => ExtImportKind::KnownTrait(&[]),
            ("ops", "Deref") => ExtImportKind::KnownTrait(&[("deref", SELF_MASK_SHARED)]),
            ("ops", "DerefMut") => ExtImportKind::KnownTrait(&[("deref_mut", SELF_MASK_MUT)]),
            ("ops", "Index") => ExtImportKind::KnownTrait(&[("index", SELF_MASK_SHARED)]),
            ("ops", "IndexMut") => ExtImportKind::KnownTrait(&[("index_mut", SELF_MASK_MUT)]),
            ("ops", "Drop") => ExtImportKind::KnownTrait(&[("drop", SELF_MASK_MUT)]),
            ("ops", "Add") => ExtImportKind::KnownTrait(&[("add", SELF_MASK_BY_VALUE)]),
            ("ops", "Sub") => ExtImportKind::KnownTrait(&[("sub", SELF_MASK_BY_VALUE)]),
            ("ops", "Mul") => ExtImportKind::KnownTrait(&[("mul", SELF_MASK_BY_VALUE)]),
            ("ops", "Div") => ExtImportKind::KnownTrait(&[("div", SELF_MASK_BY_VALUE)]),
            ("ops", "Rem") => ExtImportKind::KnownTrait(&[("rem", SELF_MASK_BY_VALUE)]),
            ("ops", "Neg") => ExtImportKind::KnownTrait(&[("neg", SELF_MASK_BY_VALUE)]),
            ("ops", "Not") => ExtImportKind::KnownTrait(&[("not", SELF_MASK_BY_VALUE)]),
            ("ops", "BitAnd") => ExtImportKind::KnownTrait(&[("bitand", SELF_MASK_BY_VALUE)]),
            ("ops", "BitOr") => ExtImportKind::KnownTrait(&[("bitor", SELF_MASK_BY_VALUE)]),
            ("ops", "BitXor") => ExtImportKind::KnownTrait(&[("bitxor", SELF_MASK_BY_VALUE)]),
            ("ops", "Shl") => ExtImportKind::KnownTrait(&[("shl", SELF_MASK_BY_VALUE)]),
            ("ops", "Shr") => ExtImportKind::KnownTrait(&[("shr", SELF_MASK_BY_VALUE)]),
            ("clone", "Clone") => ExtImportKind::KnownTrait(&[
                ("clone", SELF_MASK_SHARED),
                ("clone_from", SELF_MASK_MUT),
            ]),
            ("default", "Default") => ExtImportKind::KnownTrait(&[("default", SELF_MASK_NONE)]),
            ("convert", "From") => ExtImportKind::KnownTrait(&[("from", SELF_MASK_NONE)]),
            ("convert", "Into") => ExtImportKind::KnownTrait(&[("into", SELF_MASK_BY_VALUE)]),
            ("convert", "TryFrom") => ExtImportKind::KnownTrait(&[("try_from", SELF_MASK_NONE)]),
            ("convert", "TryInto") => {
                ExtImportKind::KnownTrait(&[("try_into", SELF_MASK_BY_VALUE)])
            }
            ("convert", "AsRef") => ExtImportKind::KnownTrait(&[("as_ref", SELF_MASK_SHARED)]),
            ("convert", "AsMut") => ExtImportKind::KnownTrait(&[("as_mut", SELF_MASK_MUT)]),
            ("convert", "Infallible") => ExtImportKind::NonTrait,
            ("future", "Future") => ExtImportKind::KnownTrait(&[("poll", SELF_MASK_PIN)]),
            ("future", "IntoFuture") => {
                ExtImportKind::KnownTrait(&[("into_future", SELF_MASK_BY_VALUE)])
            }
            ("future", "Ready" | "Pending" | "ready" | "pending") => ExtImportKind::NonTrait,
            (
                "mem",
                "take" | "replace" | "swap" | "drop" | "size_of" | "align_of" | "transmute"
                | "MaybeUninit" | "ManuallyDrop",
            ) => ExtImportKind::NonTrait,
            ("ptr", "null" | "null_mut" | "NonNull") => ExtImportKind::NonTrait,
            (
                "num",
                "NonZeroUsize" | "NonZeroU8" | "NonZeroU16" | "NonZeroU32" | "NonZeroU64"
                | "NonZeroU128" | "NonZeroIsize" | "NonZeroI32" | "NonZeroI64",
            ) => ExtImportKind::NonTrait,
            (
                "ops",
                "Range" | "RangeInclusive" | "RangeFrom" | "RangeTo" | "RangeFull" | "Bound"
                | "ControlFlow",
            ) => ExtImportKind::NonTrait,
            ("collections", "Entry" | "VacantEntry" | "OccupiedEntry") => ExtImportKind::NonTrait,
            ("iter", "Empty" | "Once" | "empty" | "once" | "repeat") => ExtImportKind::NonTrait,
            ("task", "Context" | "Poll" | "Waker" | "RawWaker" | "RawWakerVTable") => {
                ExtImportKind::NonTrait
            }
            (
                _,
                "Vec" | "String" | "Box" | "Arc" | "Rc" | "Weak" | "Cell" | "RefCell" | "Mutex"
                | "RwLock" | "MutexGuard" | "RwLockReadGuard" | "RwLockWriteGuard" | "Ref"
                | "RefMut" | "LockResult" | "HashMap" | "HashSet" | "BTreeMap" | "BTreeSet"
                | "VecDeque" | "LinkedList" | "BinaryHeap" | "Path" | "PathBuf" | "OsStr"
                | "OsString" | "CStr" | "CString" | "Cow" | "Pin" | "PhantomData" | "PhantomPinned"
                | "ManuallyDrop" | "MaybeUninit" | "NonNull" | "Duration" | "Instant"
                | "SystemTime" | "UNIX_EPOCH" | "File" | "OpenOptions" | "Metadata" | "Permissions"
                | "DirEntry" | "ReadDir" | "SeekFrom" | "Command" | "Child" | "Output"
                | "ExitStatus" | "ExitCode" | "BufReader" | "BufWriter" | "Cursor" | "AtomicBool"
                | "AtomicUsize" | "AtomicIsize" | "AtomicU32" | "AtomicI32" | "AtomicU64"
                | "AtomicI64" | "OnceLock" | "OnceCell" | "LazyLock" | "Ordering" | "Formatter"
                | "Arguments" | "Result" | "Option" | "Error" | "ErrorKind" | "Condvar" | "Once"
                | "Barrier" | "JoinHandle" | "Thread" | "TcpStream" | "TcpListener" | "UdpSocket"
                | "SocketAddr" | "IpAddr" | "Ipv4Addr" | "Ipv6Addr" | "Backtrace" | "ParseIntError"
                | "TryFromIntError" | "Utf8Error" | "FromUtf8Error",
            ) => ExtImportKind::NonTrait,
            _ => ExtImportKind::Unknown,
        };
    }

    match (root, last) {
        ("async_trait", "async_trait") => ExtImportKind::NonTrait,
        ("serde", "Serialize") => ExtImportKind::KnownTrait(&[("serialize", SELF_MASK_SHARED)]),
        ("serde", "Deserialize") => ExtImportKind::KnownTrait(&[
            ("deserialize", SELF_MASK_NONE),
            ("deserialize_in_place", SELF_MASK_NONE),
        ]),
        ("serde", "DeserializeOwned") => {
            ExtImportKind::KnownTrait(&[("deserialize", SELF_MASK_NONE)])
        }
        ("serde", "Visitor") => ExtImportKind::KnownTrait(&[
            ("expecting", SELF_MASK_SHARED),
            ("visit_bool", SELF_MASK_BY_VALUE),
            ("visit_i8", SELF_MASK_BY_VALUE),
            ("visit_i16", SELF_MASK_BY_VALUE),
            ("visit_i32", SELF_MASK_BY_VALUE),
            ("visit_i64", SELF_MASK_BY_VALUE),
            ("visit_i128", SELF_MASK_BY_VALUE),
            ("visit_u8", SELF_MASK_BY_VALUE),
            ("visit_u16", SELF_MASK_BY_VALUE),
            ("visit_u32", SELF_MASK_BY_VALUE),
            ("visit_u64", SELF_MASK_BY_VALUE),
            ("visit_u128", SELF_MASK_BY_VALUE),
            ("visit_f32", SELF_MASK_BY_VALUE),
            ("visit_f64", SELF_MASK_BY_VALUE),
            ("visit_char", SELF_MASK_BY_VALUE),
            ("visit_str", SELF_MASK_BY_VALUE),
            ("visit_borrowed_str", SELF_MASK_BY_VALUE),
            ("visit_string", SELF_MASK_BY_VALUE),
            ("visit_bytes", SELF_MASK_BY_VALUE),
            ("visit_borrowed_bytes", SELF_MASK_BY_VALUE),
            ("visit_byte_buf", SELF_MASK_BY_VALUE),
            ("visit_none", SELF_MASK_BY_VALUE),
            ("visit_some", SELF_MASK_BY_VALUE),
            ("visit_unit", SELF_MASK_BY_VALUE),
            ("visit_newtype_struct", SELF_MASK_BY_VALUE),
            ("visit_seq", SELF_MASK_BY_VALUE),
            ("visit_map", SELF_MASK_BY_VALUE),
            ("visit_enum", SELF_MASK_BY_VALUE),
            ("__private_visit_untagged_option", SELF_MASK_BY_VALUE),
        ]),
        ("serde", "SeqAccess") => ExtImportKind::KnownTrait(&[
            ("next_element_seed", SELF_MASK_MUT),
            ("next_element", SELF_MASK_MUT),
            ("size_hint", SELF_MASK_SHARED),
        ]),
        ("serde", "MapAccess") => ExtImportKind::KnownTrait(&[
            ("next_key_seed", SELF_MASK_MUT),
            ("next_value_seed", SELF_MASK_MUT),
            ("next_entry_seed", SELF_MASK_MUT),
            ("next_key", SELF_MASK_MUT),
            ("next_value", SELF_MASK_MUT),
            ("next_entry", SELF_MASK_MUT),
            ("size_hint", SELF_MASK_SHARED),
        ]),
        ("serde", "Deserializer") => ExtImportKind::KnownTrait(&[
            ("deserialize_any", SELF_MASK_BY_VALUE),
            ("deserialize_bool", SELF_MASK_BY_VALUE),
            ("deserialize_i8", SELF_MASK_BY_VALUE),
            ("deserialize_i16", SELF_MASK_BY_VALUE),
            ("deserialize_i32", SELF_MASK_BY_VALUE),
            ("deserialize_i64", SELF_MASK_BY_VALUE),
            ("deserialize_i128", SELF_MASK_BY_VALUE),
            ("deserialize_u8", SELF_MASK_BY_VALUE),
            ("deserialize_u16", SELF_MASK_BY_VALUE),
            ("deserialize_u32", SELF_MASK_BY_VALUE),
            ("deserialize_u64", SELF_MASK_BY_VALUE),
            ("deserialize_u128", SELF_MASK_BY_VALUE),
            ("deserialize_f32", SELF_MASK_BY_VALUE),
            ("deserialize_f64", SELF_MASK_BY_VALUE),
            ("deserialize_char", SELF_MASK_BY_VALUE),
            ("deserialize_str", SELF_MASK_BY_VALUE),
            ("deserialize_string", SELF_MASK_BY_VALUE),
            ("deserialize_bytes", SELF_MASK_BY_VALUE),
            ("deserialize_byte_buf", SELF_MASK_BY_VALUE),
            ("deserialize_option", SELF_MASK_BY_VALUE),
            ("deserialize_unit", SELF_MASK_BY_VALUE),
            ("deserialize_unit_struct", SELF_MASK_BY_VALUE),
            ("deserialize_newtype_struct", SELF_MASK_BY_VALUE),
            ("deserialize_seq", SELF_MASK_BY_VALUE),
            ("deserialize_tuple", SELF_MASK_BY_VALUE),
            ("deserialize_tuple_struct", SELF_MASK_BY_VALUE),
            ("deserialize_map", SELF_MASK_BY_VALUE),
            ("deserialize_struct", SELF_MASK_BY_VALUE),
            ("deserialize_enum", SELF_MASK_BY_VALUE),
            ("deserialize_identifier", SELF_MASK_BY_VALUE),
            ("deserialize_ignored_any", SELF_MASK_BY_VALUE),
            ("is_human_readable", SELF_MASK_SHARED),
            ("__deserialize_content_v1", SELF_MASK_BY_VALUE),
        ]),
        ("serde", "Serializer") => ExtImportKind::KnownTrait(&[
            ("serialize_bool", SELF_MASK_BY_VALUE),
            ("serialize_i8", SELF_MASK_BY_VALUE),
            ("serialize_i16", SELF_MASK_BY_VALUE),
            ("serialize_i32", SELF_MASK_BY_VALUE),
            ("serialize_i64", SELF_MASK_BY_VALUE),
            ("serialize_i128", SELF_MASK_BY_VALUE),
            ("serialize_u8", SELF_MASK_BY_VALUE),
            ("serialize_u16", SELF_MASK_BY_VALUE),
            ("serialize_u32", SELF_MASK_BY_VALUE),
            ("serialize_u64", SELF_MASK_BY_VALUE),
            ("serialize_u128", SELF_MASK_BY_VALUE),
            ("serialize_f32", SELF_MASK_BY_VALUE),
            ("serialize_f64", SELF_MASK_BY_VALUE),
            ("serialize_char", SELF_MASK_BY_VALUE),
            ("serialize_str", SELF_MASK_BY_VALUE),
            ("serialize_bytes", SELF_MASK_BY_VALUE),
            ("serialize_none", SELF_MASK_BY_VALUE),
            ("serialize_some", SELF_MASK_BY_VALUE),
            ("serialize_unit", SELF_MASK_BY_VALUE),
            ("serialize_unit_struct", SELF_MASK_BY_VALUE),
            ("serialize_unit_variant", SELF_MASK_BY_VALUE),
            ("serialize_newtype_struct", SELF_MASK_BY_VALUE),
            ("serialize_newtype_variant", SELF_MASK_BY_VALUE),
            ("serialize_seq", SELF_MASK_BY_VALUE),
            ("serialize_tuple", SELF_MASK_BY_VALUE),
            ("serialize_tuple_struct", SELF_MASK_BY_VALUE),
            ("serialize_tuple_variant", SELF_MASK_BY_VALUE),
            ("serialize_map", SELF_MASK_BY_VALUE),
            ("serialize_struct", SELF_MASK_BY_VALUE),
            ("serialize_struct_variant", SELF_MASK_BY_VALUE),
            ("collect_seq", SELF_MASK_BY_VALUE),
            ("collect_map", SELF_MASK_BY_VALUE),
            ("collect_str", SELF_MASK_BY_VALUE),
            ("is_human_readable", SELF_MASK_SHARED),
        ]),
        ("prost", "Message") => ExtImportKind::KnownTrait(&[
            ("encode_raw", SELF_MASK_SHARED),
            ("merge_field", SELF_MASK_MUT),
            ("encoded_len", SELF_MASK_SHARED),
            ("clear", SELF_MASK_MUT),
            ("encode", SELF_MASK_SHARED),
            ("encode_to_vec", SELF_MASK_SHARED),
            ("encode_length_delimited", SELF_MASK_SHARED),
            ("encode_length_delimited_to_vec", SELF_MASK_SHARED),
            ("decode", SELF_MASK_NONE),
            ("decode_length_delimited", SELF_MASK_NONE),
            ("merge", SELF_MASK_MUT),
            ("merge_length_delimited", SELF_MASK_MUT),
        ]),
        ("base64", "Engine") => ExtImportKind::KnownTrait(&[
            ("encode", SELF_MASK_SHARED),
            ("encode_slice", SELF_MASK_SHARED),
            ("encode_string", SELF_MASK_SHARED),
            ("decode", SELF_MASK_SHARED),
            ("decode_slice", SELF_MASK_SHARED),
            ("decode_slice_unchecked", SELF_MASK_SHARED),
            ("decode_vec", SELF_MASK_SHARED),
            ("config", SELF_MASK_SHARED),
            ("internal_encode", SELF_MASK_SHARED),
            ("internal_decode", SELF_MASK_SHARED),
            ("internal_decoded_len_estimate", SELF_MASK_SHARED),
        ]),
        ("base64", "STANDARD" | "URL_SAFE" | "URL_SAFE_NO_PAD" | "general_purpose") => {
            ExtImportKind::NonTrait
        }
        ("anyhow", "Context") => ExtImportKind::KnownTrait(&[
            ("context", SELF_MASK_BY_VALUE),
            ("with_context", SELF_MASK_BY_VALUE),
        ]),
        ("anyhow" | "thiserror", "Result" | "Error" | "anyhow" | "bail" | "ensure") => {
            ExtImportKind::NonTrait
        }
        (
            "serde_json",
            "Value" | "Map" | "Number" | "Error" | "json" | "from_str" | "from_slice"
            | "from_value" | "to_string" | "to_string_pretty" | "to_vec" | "to_value",
        ) => ExtImportKind::NonTrait,
        ("uuid", "Uuid") => ExtImportKind::NonTrait,
        (
            "tracing",
            "info" | "warn" | "error" | "debug" | "trace" | "instrument" | "Span" | "Level"
            | "info_span" | "debug_span" | "warn_span" | "error_span" | "trace_span" | "span",
        ) => ExtImportKind::NonTrait,
        ("tracing" | "tracing_futures", "Instrument") => ExtImportKind::KnownTrait(&[
            ("instrument", SELF_MASK_BY_VALUE),
            ("in_current_span", SELF_MASK_BY_VALUE),
        ]),
        (
            "tokio",
            "sync" | "time" | "task" | "runtime" | "fs" | "net" | "process" | "signal" | "io"
            | "Mutex" | "RwLock" | "Semaphore" | "Notify" | "OnceCell" | "select" | "pin" | "join"
            | "try_join" | "spawn" | "main" | "test" | "sleep" | "mpsc" | "oneshot" | "timeout"
            | "TcpListener" | "TcpStream" | "UnixListener" | "UnixStream" | "BufReader"
            | "BufWriter" | "File" | "Command" | "JoinHandle" | "Runtime" | "Builder" | "Duration"
            | "Instant" | "interval" | "watch" | "broadcast" | "Barrier",
        ) => ExtImportKind::NonTrait,
        ("tokio", "AsyncRead") => ExtImportKind::KnownTrait(&[("poll_read", SELF_MASK_PIN)]),
        ("tokio", "AsyncWrite") => ExtImportKind::KnownTrait(&[
            ("poll_write", SELF_MASK_PIN),
            ("poll_flush", SELF_MASK_PIN),
            ("poll_shutdown", SELF_MASK_PIN),
            ("poll_write_vectored", SELF_MASK_PIN),
            ("is_write_vectored", SELF_MASK_SHARED),
        ]),
        ("tokio", "AsyncBufRead") => ExtImportKind::KnownTrait(&[
            ("poll_fill_buf", SELF_MASK_PIN),
            ("consume", SELF_MASK_PIN),
        ]),
        ("tokio", "AsyncSeek") => ExtImportKind::KnownTrait(&[
            ("start_seek", SELF_MASK_PIN),
            ("poll_complete", SELF_MASK_PIN),
        ]),
        ("tokio", "AsyncReadExt") => ExtImportKind::KnownTrait(&[
            ("read", SELF_MASK_MUT),
            ("read_exact", SELF_MASK_MUT),
            ("read_to_end", SELF_MASK_MUT),
            ("read_to_string", SELF_MASK_MUT),
            ("read_u8", SELF_MASK_MUT),
            ("read_u16", SELF_MASK_MUT),
            ("read_u32", SELF_MASK_MUT),
            ("read_u64", SELF_MASK_MUT),
            ("read_buf", SELF_MASK_MUT),
            ("chain", SELF_MASK_BY_VALUE),
            ("take", SELF_MASK_BY_VALUE),
        ]),
        ("tokio", "AsyncWriteExt") => ExtImportKind::KnownTrait(&[
            ("write", SELF_MASK_MUT),
            ("write_all", SELF_MASK_MUT),
            ("write_u8", SELF_MASK_MUT),
            ("write_u16", SELF_MASK_MUT),
            ("write_u32", SELF_MASK_MUT),
            ("write_u64", SELF_MASK_MUT),
            ("flush", SELF_MASK_MUT),
            ("shutdown", SELF_MASK_MUT),
            ("write_buf", SELF_MASK_MUT),
            ("write_all_buf", SELF_MASK_MUT),
        ]),
        ("tokio", "AsyncBufReadExt") => ExtImportKind::KnownTrait(&[
            ("fill_buf", SELF_MASK_MUT),
            ("consume", SELF_MASK_MUT),
            ("read_until", SELF_MASK_MUT),
            ("read_line", SELF_MASK_MUT),
            ("split", SELF_MASK_BY_VALUE),
            ("lines", SELF_MASK_BY_VALUE),
        ]),
        ("tokio", "AsyncSeekExt") => ExtImportKind::KnownTrait(&[
            ("seek", SELF_MASK_MUT),
            ("rewind", SELF_MASK_MUT),
            ("stream_position", SELF_MASK_MUT),
        ]),
        (
            "futures" | "futures_util" | "futures_core" | "tokio_stream",
            "StreamExt" | "TryStreamExt" | "Stream",
        ) => ExtImportKind::KnownTrait(&[
            ("next", SELF_MASK_MUT),
            ("try_next", SELF_MASK_MUT),
            ("poll_next", SELF_MASK_PIN),
            ("size_hint", SELF_MASK_SHARED),
            ("poll_next_unpin", SELF_MASK_MUT),
            ("map", SELF_MASK_BY_VALUE),
            ("filter", SELF_MASK_BY_VALUE),
            ("filter_map", SELF_MASK_BY_VALUE),
            ("then", SELF_MASK_BY_VALUE),
            ("and_then", SELF_MASK_BY_VALUE),
            ("map_ok", SELF_MASK_BY_VALUE),
            ("map_err", SELF_MASK_BY_VALUE),
            ("collect", SELF_MASK_BY_VALUE),
            ("try_collect", SELF_MASK_BY_VALUE),
            ("fold", SELF_MASK_BY_VALUE),
            ("try_fold", SELF_MASK_BY_VALUE),
            ("for_each", SELF_MASK_BY_VALUE),
            ("try_for_each", SELF_MASK_BY_VALUE),
            ("chain", SELF_MASK_BY_VALUE),
            ("fuse", SELF_MASK_BY_VALUE),
            ("boxed", SELF_MASK_BY_VALUE),
            ("boxed_local", SELF_MASK_BY_VALUE),
            ("chunks", SELF_MASK_BY_VALUE),
            ("ready_chunks", SELF_MASK_BY_VALUE),
            ("take", SELF_MASK_BY_VALUE),
            ("skip", SELF_MASK_BY_VALUE),
            ("zip", SELF_MASK_BY_VALUE),
            ("select_next_some", SELF_MASK_MUT),
            ("by_ref", SELF_MASK_MUT),
            ("inspect", SELF_MASK_BY_VALUE),
            ("enumerate", SELF_MASK_BY_VALUE),
            ("any", SELF_MASK_BY_VALUE),
            ("all", SELF_MASK_BY_VALUE),
            ("count", SELF_MASK_BY_VALUE),
            ("forward", SELF_MASK_BY_VALUE),
            ("split", SELF_MASK_BY_VALUE),
            ("buffer_unordered", SELF_MASK_BY_VALUE),
            ("buffered", SELF_MASK_BY_VALUE),
            ("flatten", SELF_MASK_BY_VALUE),
            ("flat_map", SELF_MASK_BY_VALUE),
            ("take_while", SELF_MASK_BY_VALUE),
            ("take_until", SELF_MASK_BY_VALUE),
            ("peek", SELF_MASK_BY_VALUE),
            ("peekable", SELF_MASK_BY_VALUE),
        ]),
        ("futures" | "futures_util", "FutureExt" | "TryFutureExt") => ExtImportKind::KnownTrait(&[
            ("map", SELF_MASK_BY_VALUE),
            ("then", SELF_MASK_BY_VALUE),
            ("boxed", SELF_MASK_BY_VALUE),
            ("boxed_local", SELF_MASK_BY_VALUE),
            ("now_or_never", SELF_MASK_BY_VALUE),
            ("shared", SELF_MASK_BY_VALUE),
            ("fuse", SELF_MASK_BY_VALUE),
            ("map_ok", SELF_MASK_BY_VALUE),
            ("map_err", SELF_MASK_BY_VALUE),
            ("map_into", SELF_MASK_BY_VALUE),
            ("and_then", SELF_MASK_BY_VALUE),
            ("or_else", SELF_MASK_BY_VALUE),
            ("unwrap_or_else", SELF_MASK_BY_VALUE),
            ("flatten", SELF_MASK_BY_VALUE),
            ("into_stream", SELF_MASK_BY_VALUE),
            ("remote_handle", SELF_MASK_BY_VALUE),
            ("inspect", SELF_MASK_BY_VALUE),
            ("poll_unpin", SELF_MASK_MUT),
        ]),
        ("futures" | "futures_util", "SinkExt" | "Sink") => ExtImportKind::KnownTrait(&[
            ("send", SELF_MASK_MUT),
            ("send_all", SELF_MASK_MUT),
            ("flush", SELF_MASK_MUT),
            ("close", SELF_MASK_MUT),
            ("feed", SELF_MASK_MUT),
            ("poll_ready", SELF_MASK_PIN),
            ("start_send", SELF_MASK_PIN),
            ("poll_flush", SELF_MASK_PIN),
            ("poll_close", SELF_MASK_PIN),
            ("poll_ready_unpin", SELF_MASK_MUT),
            ("start_send_unpin", SELF_MASK_MUT),
            ("poll_flush_unpin", SELF_MASK_MUT),
            ("poll_close_unpin", SELF_MASK_MUT),
        ]),
        ("futures" | "futures_util", "select" | "pin_mut" | "join" | "try_join") => {
            ExtImportKind::NonTrait
        }
        (
            "chrono",
            "DateTime" | "Utc" | "Local" | "NaiveDateTime" | "NaiveDate" | "Duration"
            | "FixedOffset",
        ) => ExtImportKind::NonTrait,
        ("chrono", "TimeZone") => ExtImportKind::KnownTrait(&[
            ("from_utc_datetime", SELF_MASK_SHARED),
            ("from_utc_date", SELF_MASK_SHARED),
            ("from_local_datetime", SELF_MASK_SHARED),
            ("timestamp", SELF_MASK_SHARED),
            ("timestamp_millis", SELF_MASK_SHARED),
            ("timestamp_nanos", SELF_MASK_SHARED),
            ("timestamp_opt", SELF_MASK_SHARED),
            ("timestamp_millis_opt", SELF_MASK_SHARED),
            ("with_ymd_and_hms", SELF_MASK_SHARED),
            ("ymd", SELF_MASK_SHARED),
            ("ymd_opt", SELF_MASK_SHARED),
            ("offset_from_utc_date", SELF_MASK_SHARED),
            ("offset_from_utc_datetime", SELF_MASK_SHARED),
            ("offset_from_local_date", SELF_MASK_SHARED),
            ("offset_from_local_datetime", SELF_MASK_SHARED),
            ("timestamp_micros", SELF_MASK_SHARED),
            ("datetime_from_str", SELF_MASK_SHARED),
            ("from_offset", SELF_MASK_NONE),
            ("from_local_date", SELF_MASK_SHARED),
        ]),
        ("chrono", "Datelike") => ExtImportKind::KnownTrait(&[
            ("year", SELF_MASK_SHARED),
            ("year_ce", SELF_MASK_SHARED),
            ("quarter", SELF_MASK_SHARED),
            ("month", SELF_MASK_SHARED),
            ("month0", SELF_MASK_SHARED),
            ("day", SELF_MASK_SHARED),
            ("day0", SELF_MASK_SHARED),
            ("ordinal", SELF_MASK_SHARED),
            ("ordinal0", SELF_MASK_SHARED),
            ("weekday", SELF_MASK_SHARED),
            ("iso_week", SELF_MASK_SHARED),
            ("with_year", SELF_MASK_SHARED),
            ("with_month", SELF_MASK_SHARED),
            ("with_month0", SELF_MASK_SHARED),
            ("with_day", SELF_MASK_SHARED),
            ("with_day0", SELF_MASK_SHARED),
            ("with_ordinal", SELF_MASK_SHARED),
            ("with_ordinal0", SELF_MASK_SHARED),
            ("num_days_from_ce", SELF_MASK_SHARED),
            ("num_days_in_month", SELF_MASK_SHARED),
        ]),
        ("chrono", "Timelike") => ExtImportKind::KnownTrait(&[
            ("hour", SELF_MASK_SHARED),
            ("hour12", SELF_MASK_SHARED),
            ("minute", SELF_MASK_SHARED),
            ("second", SELF_MASK_SHARED),
            ("nanosecond", SELF_MASK_SHARED),
            ("with_hour", SELF_MASK_SHARED),
            ("with_minute", SELF_MASK_SHARED),
            ("with_second", SELF_MASK_SHARED),
            ("with_nanosecond", SELF_MASK_SHARED),
            ("num_seconds_from_midnight", SELF_MASK_SHARED),
        ]),
        ("rand", "SeedableRng") => ExtImportKind::KnownTrait(&[
            ("from_seed", SELF_MASK_NONE),
            ("seed_from_u64", SELF_MASK_NONE),
            ("from_entropy", SELF_MASK_NONE),
            ("from_os_rng", SELF_MASK_NONE),
            ("from_rng", SELF_MASK_NONE),
            ("try_from_rng", SELF_MASK_NONE),
        ]),
        ("rand", "Rng") => ExtImportKind::KnownTrait(&[
            ("gen", SELF_MASK_MUT),
            ("r#gen", SELF_MASK_MUT),
            ("gen_range", SELF_MASK_MUT),
            ("gen_bool", SELF_MASK_MUT),
            ("gen_ratio", SELF_MASK_MUT),
            ("sample", SELF_MASK_MUT),
            ("sample_iter", SELF_MASK_BY_VALUE),
            ("fill", SELF_MASK_MUT),
            ("try_fill", SELF_MASK_MUT),
            ("random", SELF_MASK_MUT),
            ("random_range", SELF_MASK_MUT),
            ("random_bool", SELF_MASK_MUT),
            ("random_ratio", SELF_MASK_MUT),
            ("random_iter", SELF_MASK_BY_VALUE),
        ]),
        ("rand", "RngCore") => ExtImportKind::KnownTrait(&[
            ("next_u32", SELF_MASK_MUT),
            ("next_u64", SELF_MASK_MUT),
            ("fill_bytes", SELF_MASK_MUT),
            ("try_fill_bytes", SELF_MASK_MUT),
        ]),
        ("rand", "SliceRandom") => ExtImportKind::KnownTrait(&[
            ("choose", SELF_MASK_SHARED),
            ("choose_multiple", SELF_MASK_SHARED),
            ("choose_weighted", SELF_MASK_SHARED),
            ("choose_multiple_weighted", SELF_MASK_SHARED),
            ("choose_mut", SELF_MASK_MUT),
            ("choose_weighted_mut", SELF_MASK_MUT),
            ("shuffle", SELF_MASK_MUT),
            ("partial_shuffle", SELF_MASK_MUT),
            ("choose_multiple_array", SELF_MASK_SHARED),
        ]),
        ("rand", "IndexedRandom") => ExtImportKind::KnownTrait(&[
            ("len", SELF_MASK_SHARED),
            ("is_empty", SELF_MASK_SHARED),
            ("choose", SELF_MASK_SHARED),
            ("choose_iter", SELF_MASK_SHARED),
            ("sample", SELF_MASK_SHARED),
            ("sample_array", SELF_MASK_SHARED),
            ("choose_weighted", SELF_MASK_SHARED),
            ("choose_weighted_iter", SELF_MASK_SHARED),
            ("sample_weighted", SELF_MASK_SHARED),
            ("choose_multiple", SELF_MASK_SHARED),
            ("choose_multiple_array", SELF_MASK_SHARED),
            ("choose_multiple_weighted", SELF_MASK_SHARED),
        ]),
        ("rand", "IndexedMutRandom") => ExtImportKind::KnownTrait(&[
            ("choose_mut", SELF_MASK_MUT),
            ("choose_weighted_mut", SELF_MASK_MUT),
        ]),
        ("subtle", "ConstantTimeEq") => {
            ExtImportKind::KnownTrait(&[("ct_eq", SELF_MASK_SHARED), ("ct_ne", SELF_MASK_SHARED)])
        }
        ("http_body_util", "BodyExt") => ExtImportKind::KnownTrait(&[
            ("frame", SELF_MASK_MUT),
            ("map_frame", SELF_MASK_BY_VALUE),
            ("inspect_frame", SELF_MASK_BY_VALUE),
            ("map_err", SELF_MASK_BY_VALUE),
            ("inspect_err", SELF_MASK_BY_VALUE),
            ("boxed", SELF_MASK_BY_VALUE),
            ("boxed_unsync", SELF_MASK_BY_VALUE),
            ("collect", SELF_MASK_BY_VALUE),
            ("with_trailers", SELF_MASK_BY_VALUE),
            ("into_stream", SELF_MASK_BY_VALUE),
            ("into_data_stream", SELF_MASK_BY_VALUE),
            ("fuse", SELF_MASK_BY_VALUE),
        ]),
        ("rusqlite", "OptionalExtension") => {
            ExtImportKind::KnownTrait(&[("optional", SELF_MASK_BY_VALUE)])
        }
        ("zeroize", "Zeroize") => ExtImportKind::KnownTrait(&[("zeroize", SELF_MASK_MUT)]),
        ("zeroize", "ZeroizeOnDrop") => ExtImportKind::KnownTrait(&[]),
        ("schemars", "JsonSchema") => ExtImportKind::KnownTrait(&[
            ("inline_schema", SELF_MASK_NONE),
            ("schema_name", SELF_MASK_NONE),
            ("schema_id", SELF_MASK_NONE),
            ("json_schema", SELF_MASK_NONE),
            ("is_referenceable", SELF_MASK_NONE),
            ("_schemars_private_non_optional_json_schema", SELF_MASK_NONE),
            ("_schemars_private_is_option", SELF_MASK_NONE),
            ("_schemars_private_non_optional_schema_name", SELF_MASK_NONE),
            ("_schemars_private_optional_schema_name", SELF_MASK_NONE),
        ]),
        ("tauri", "Manager") => ExtImportKind::KnownTrait(&[
            ("app_handle", SELF_MASK_SHARED),
            ("config", SELF_MASK_SHARED),
            ("package_info", SELF_MASK_SHARED),
            ("get_window", SELF_MASK_SHARED),
            ("get_focused_window", SELF_MASK_SHARED),
            ("windows", SELF_MASK_SHARED),
            ("get_webview", SELF_MASK_SHARED),
            ("webviews", SELF_MASK_SHARED),
            ("get_webview_window", SELF_MASK_SHARED),
            ("webview_windows", SELF_MASK_SHARED),
            ("manage", SELF_MASK_SHARED),
            ("unmanage", SELF_MASK_SHARED),
            ("state", SELF_MASK_SHARED),
            ("try_state", SELF_MASK_SHARED),
            ("resources_table", SELF_MASK_SHARED),
            ("env", SELF_MASK_SHARED),
            ("asset_protocol_scope", SELF_MASK_SHARED),
            ("path", SELF_MASK_SHARED),
            ("add_capability", SELF_MASK_SHARED),
        ]),
        ("tauri", "Emitter") => ExtImportKind::KnownTrait(&[
            ("emit", SELF_MASK_SHARED),
            ("emit_str", SELF_MASK_SHARED),
            ("emit_to", SELF_MASK_SHARED),
            ("emit_str_to", SELF_MASK_SHARED),
            ("emit_filter", SELF_MASK_SHARED),
            ("emit_str_filter", SELF_MASK_SHARED),
        ]),
        ("axum" | "axum_core", "IntoResponse") => {
            ExtImportKind::KnownTrait(&[("into_response", SELF_MASK_BY_VALUE)])
        }
        ("axum", "ServiceExt") => ExtImportKind::KnownTrait(&[
            ("into_make_service", SELF_MASK_BY_VALUE),
            ("into_make_service_with_connect_info", SELF_MASK_BY_VALUE),
            ("handle_error", SELF_MASK_BY_VALUE),
        ]),
        ("gix_object", "Write") => ExtImportKind::KnownTrait(&[
            ("write", SELF_MASK_SHARED),
            ("write_buf", SELF_MASK_SHARED),
            ("write_buf_with_known_id", SELF_MASK_SHARED),
            ("write_stream", SELF_MASK_SHARED),
            ("write_stream_with_known_id", SELF_MASK_SHARED),
        ]),
        ("byteorder", "ByteOrder") => ExtImportKind::KnownTrait(&[
            ("read_u16", SELF_MASK_NONE),
            ("read_u24", SELF_MASK_NONE),
            ("read_u32", SELF_MASK_NONE),
            ("read_u48", SELF_MASK_NONE),
            ("read_u64", SELF_MASK_NONE),
            ("read_u128", SELF_MASK_NONE),
            ("read_uint", SELF_MASK_NONE),
            ("read_uint128", SELF_MASK_NONE),
            ("write_u16", SELF_MASK_NONE),
            ("write_u24", SELF_MASK_NONE),
            ("write_u32", SELF_MASK_NONE),
            ("write_u48", SELF_MASK_NONE),
            ("write_u64", SELF_MASK_NONE),
            ("write_u128", SELF_MASK_NONE),
            ("write_uint", SELF_MASK_NONE),
            ("write_uint128", SELF_MASK_NONE),
            ("read_i16", SELF_MASK_NONE),
            ("read_i24", SELF_MASK_NONE),
            ("read_i32", SELF_MASK_NONE),
            ("read_i48", SELF_MASK_NONE),
            ("read_i64", SELF_MASK_NONE),
            ("read_i128", SELF_MASK_NONE),
            ("read_int", SELF_MASK_NONE),
            ("read_int128", SELF_MASK_NONE),
            ("read_f32", SELF_MASK_NONE),
            ("read_f64", SELF_MASK_NONE),
            ("write_i16", SELF_MASK_NONE),
            ("write_i24", SELF_MASK_NONE),
            ("write_i32", SELF_MASK_NONE),
            ("write_i48", SELF_MASK_NONE),
            ("write_i64", SELF_MASK_NONE),
            ("write_i128", SELF_MASK_NONE),
            ("write_int", SELF_MASK_NONE),
            ("write_int128", SELF_MASK_NONE),
            ("write_f32", SELF_MASK_NONE),
            ("write_f64", SELF_MASK_NONE),
            ("read_u16_into", SELF_MASK_NONE),
            ("read_u32_into", SELF_MASK_NONE),
            ("read_u64_into", SELF_MASK_NONE),
            ("read_u128_into", SELF_MASK_NONE),
            ("read_i16_into", SELF_MASK_NONE),
            ("read_i32_into", SELF_MASK_NONE),
            ("read_i64_into", SELF_MASK_NONE),
            ("read_i128_into", SELF_MASK_NONE),
            ("read_f32_into", SELF_MASK_NONE),
            ("read_f32_into_unchecked", SELF_MASK_NONE),
            ("read_f64_into", SELF_MASK_NONE),
            ("read_f64_into_unchecked", SELF_MASK_NONE),
            ("write_u16_into", SELF_MASK_NONE),
            ("write_u32_into", SELF_MASK_NONE),
            ("write_u64_into", SELF_MASK_NONE),
            ("write_u128_into", SELF_MASK_NONE),
            ("write_i8_into", SELF_MASK_NONE),
            ("write_i16_into", SELF_MASK_NONE),
            ("write_i32_into", SELF_MASK_NONE),
            ("write_i64_into", SELF_MASK_NONE),
            ("write_i128_into", SELF_MASK_NONE),
            ("write_f32_into", SELF_MASK_NONE),
            ("write_f64_into", SELF_MASK_NONE),
            ("from_slice_u16", SELF_MASK_NONE),
            ("from_slice_u32", SELF_MASK_NONE),
            ("from_slice_u64", SELF_MASK_NONE),
            ("from_slice_u128", SELF_MASK_NONE),
            ("from_slice_i16", SELF_MASK_NONE),
            ("from_slice_i32", SELF_MASK_NONE),
            ("from_slice_i64", SELF_MASK_NONE),
            ("from_slice_i128", SELF_MASK_NONE),
            ("from_slice_f32", SELF_MASK_NONE),
            ("from_slice_f64", SELF_MASK_NONE),
        ]),
        ("tonic", "Interceptor") => ExtImportKind::KnownTrait(&[("call", SELF_MASK_MUT)]),
        ("tower" | "tower_service", "Service") => {
            ExtImportKind::KnownTrait(&[("poll_ready", SELF_MASK_MUT), ("call", SELF_MASK_MUT)])
        }
        ("tower", "ServiceExt") => ExtImportKind::KnownTrait(&[
            ("ready", SELF_MASK_MUT),
            ("ready_oneshot", SELF_MASK_BY_VALUE),
            ("oneshot", SELF_MASK_BY_VALUE),
            ("call_all", SELF_MASK_BY_VALUE),
            ("and_then", SELF_MASK_BY_VALUE),
            ("map_response", SELF_MASK_BY_VALUE),
            ("map_err", SELF_MASK_BY_VALUE),
            ("map_result", SELF_MASK_BY_VALUE),
            ("map_request", SELF_MASK_BY_VALUE),
            ("filter", SELF_MASK_BY_VALUE),
            ("filter_async", SELF_MASK_BY_VALUE),
            ("then", SELF_MASK_BY_VALUE),
            ("map_future", SELF_MASK_BY_VALUE),
            ("boxed", SELF_MASK_BY_VALUE),
            ("boxed_clone", SELF_MASK_BY_VALUE),
        ]),
        ("tower" | "tower_layer", "Layer") => {
            ExtImportKind::KnownTrait(&[("layer", SELF_MASK_SHARED)])
        }
        ("http_body", "Body") => ExtImportKind::KnownTrait(&[
            ("poll_frame", SELF_MASK_PIN),
            ("is_end_stream", SELF_MASK_SHARED),
            ("size_hint", SELF_MASK_SHARED),
        ]),
        ("http_body", "Frame" | "SizeHint") => ExtImportKind::NonTrait,
        ("indexmap", "IndexMap" | "IndexSet") => ExtImportKind::NonTrait,
        ("zip", "ZipArchive" | "ZipWriter" | "CompressionMethod") => ExtImportKind::NonTrait,
        ("ring", "KeyPair") => ExtImportKind::KnownTrait(&[("public_key", SELF_MASK_SHARED)]),
        (
            "ring",
            "digest" | "hmac" | "aead" | "rand" | "signature" | "ED25519" | "Ed25519KeyPair"
            | "UnparsedPublicKey" | "SystemRandom" | "SHA256" | "SHA384" | "SHA512" | "HMAC_SHA256",
        ) => ExtImportKind::NonTrait,
        (
            "tonic",
            "Code" | "Request" | "Response" | "Status" | "Streaming" | "async_trait" | "transport"
            | "metadata" | "Body" | "Channel" | "Server" | "Endpoint" | "ClientTlsConfig"
            | "ServerTlsConfig" | "Certificate" | "Identity" | "MetadataValue" | "MetadataMap",
        ) => ExtImportKind::NonTrait,
        (
            "rcgen",
            "CertificateParams"
            | "CertifiedIssuer"
            | "BasicConstraints"
            | "IsCa"
            | "KeyPair"
            | "KeyUsagePurpose"
            | "ExtendedKeyUsagePurpose"
            | "SanType"
            | "DistinguishedName"
            | "DnType"
            | "Issuer"
            | "Certificate"
            | "date_time_ymd",
        ) => ExtImportKind::NonTrait,
        ("tokio_util", "CancellationToken" | "TaskTracker" | "ChildCancellationToken") => {
            ExtImportKind::NonTrait
        }
        (
            "axum",
            "Router" | "Json" | "State" | "Path" | "Query" | "Extension" | "HeaderMap"
            | "StatusCode" | "body" | "routing" | "extract" | "response" | "middleware",
        ) => ExtImportKind::NonTrait,
        (
            "hyper",
            "Request" | "Response" | "StatusCode" | "Method" | "Uri" | "HeaderMap" | "HeaderValue"
            | "HeaderName" | "Body",
        ) => ExtImportKind::NonTrait,
        ("sha2" | "sha1" | "md5" | "blake2" | "blake3" | "digest", "Digest") => {
            ExtImportKind::KnownTrait(&[
                ("new", SELF_MASK_NONE),
                ("new_with_prefix", SELF_MASK_NONE),
                ("update", SELF_MASK_MUT),
                ("chain_update", SELF_MASK_BY_VALUE),
                ("finalize", SELF_MASK_BY_VALUE),
                ("finalize_into", SELF_MASK_BY_VALUE),
                ("finalize_reset", SELF_MASK_MUT),
                ("finalize_into_reset", SELF_MASK_MUT),
                ("reset", SELF_MASK_MUT),
                ("output_size", SELF_MASK_NONE),
                ("digest", SELF_MASK_NONE),
            ])
        }
        ("sha2", "Sha256" | "Sha384" | "Sha512" | "Sha224") => ExtImportKind::NonTrait,
        ("tracing_subscriber", "SubscriberExt") => {
            ExtImportKind::KnownTrait(&[("with", SELF_MASK_BY_VALUE)])
        }
        ("tracing_subscriber", "SubscriberInitExt") => ExtImportKind::KnownTrait(&[
            ("try_init", SELF_MASK_BY_VALUE),
            ("init", SELF_MASK_BY_VALUE),
            ("set_default", SELF_MASK_BY_VALUE),
        ]),
        ("tracing_subscriber", "MakeWriter") => ExtImportKind::KnownTrait(&[
            ("make_writer", SELF_MASK_SHARED),
            ("make_writer_for", SELF_MASK_SHARED),
        ]),
        (
            "tracing_subscriber",
            "fmt" | "registry" | "EnvFilter" | "Registry" | "filter" | "layer" | "util",
        ) => ExtImportKind::NonTrait,
        ("sqlx" | "sqlx_core", "Row") => ExtImportKind::KnownTrait(&[
            ("columns", SELF_MASK_SHARED),
            ("column", SELF_MASK_SHARED),
            ("try_column", SELF_MASK_SHARED),
            ("len", SELF_MASK_SHARED),
            ("is_empty", SELF_MASK_SHARED),
            ("try_get", SELF_MASK_SHARED),
            ("try_get_raw", SELF_MASK_SHARED),
            ("try_get_unchecked", SELF_MASK_SHARED),
            ("get", SELF_MASK_SHARED),
            ("get_unchecked", SELF_MASK_SHARED),
        ]),
        ("sqlx" | "sqlx_core", "Type") => ExtImportKind::KnownTrait(&[
            ("type_info", SELF_MASK_NONE),
            ("compatible", SELF_MASK_NONE),
        ]),
        ("sqlx" | "sqlx_core", "Encode") => ExtImportKind::KnownTrait(&[
            ("encode", SELF_MASK_BY_VALUE),
            ("encode_by_ref", SELF_MASK_SHARED),
            ("produces", SELF_MASK_SHARED),
            ("size_hint", SELF_MASK_SHARED),
        ]),
        ("sqlx" | "sqlx_core", "Decode") => {
            ExtImportKind::KnownTrait(&[("decode", SELF_MASK_NONE)])
        }
        ("sqlx" | "sqlx_core", "FromRow") => {
            ExtImportKind::KnownTrait(&[("from_row", SELF_MASK_NONE)])
        }
        ("sqlx" | "sqlx_core", "Connection") => ExtImportKind::KnownTrait(&[
            ("close", SELF_MASK_BY_VALUE),
            ("close_hard", SELF_MASK_BY_VALUE),
            ("ping", SELF_MASK_MUT),
            ("begin", SELF_MASK_MUT),
            ("begin_with", SELF_MASK_MUT),
            ("is_in_transaction", SELF_MASK_SHARED),
            ("transaction", SELF_MASK_MUT),
            ("cached_statements_size", SELF_MASK_SHARED),
            ("clear_cached_statements", SELF_MASK_MUT),
            ("shrink_buffers", SELF_MASK_MUT),
            ("flush", SELF_MASK_MUT),
            ("should_flush", SELF_MASK_SHARED),
            ("connect", SELF_MASK_NONE),
            ("connect_with", SELF_MASK_NONE),
        ]),
        ("sqlx" | "sqlx_core", "ConnectOptions") => ExtImportKind::KnownTrait(&[
            ("from_url", SELF_MASK_NONE),
            ("to_url_lossy", SELF_MASK_SHARED),
            ("connect", SELF_MASK_SHARED),
            ("log_statements", SELF_MASK_BY_VALUE),
            ("log_slow_statements", SELF_MASK_BY_VALUE),
            ("disable_statement_logging", SELF_MASK_BY_VALUE),
            ("__unstable_apply_driver_config", SELF_MASK_BY_VALUE),
        ]),
        ("sqlx" | "sqlx_core", "Executor") => ExtImportKind::KnownTrait(&[
            ("execute", SELF_MASK_BY_VALUE),
            ("execute_many", SELF_MASK_BY_VALUE),
            ("fetch", SELF_MASK_BY_VALUE),
            ("fetch_many", SELF_MASK_BY_VALUE),
            ("fetch_all", SELF_MASK_BY_VALUE),
            ("fetch_one", SELF_MASK_BY_VALUE),
            ("fetch_optional", SELF_MASK_BY_VALUE),
            ("prepare", SELF_MASK_BY_VALUE),
            ("prepare_with", SELF_MASK_BY_VALUE),
            ("describe", SELF_MASK_BY_VALUE),
        ]),
        ("sqlx" | "sqlx_core", "Acquire") => ExtImportKind::KnownTrait(&[
            ("acquire", SELF_MASK_BY_VALUE),
            ("begin", SELF_MASK_BY_VALUE),
        ]),
        ("sqlx" | "sqlx_core", "Statement") => ExtImportKind::KnownTrait(&[
            ("into_sql", SELF_MASK_BY_VALUE),
            ("sql", SELF_MASK_SHARED),
            ("parameters", SELF_MASK_SHARED),
            ("columns", SELF_MASK_SHARED),
            ("column", SELF_MASK_SHARED),
            ("try_column", SELF_MASK_SHARED),
            ("query", SELF_MASK_SHARED),
            ("query_with", SELF_MASK_SHARED),
            ("query_as", SELF_MASK_SHARED),
            ("query_as_with", SELF_MASK_SHARED),
            ("query_scalar", SELF_MASK_SHARED),
            ("query_scalar_with", SELF_MASK_SHARED),
        ]),
        ("sqlx" | "sqlx_core", "IsNull") => ExtImportKind::NonTrait,
        ("bytes" | "sqlx_core", "Buf") => ExtImportKind::KnownTrait(&[
            ("remaining", SELF_MASK_SHARED),
            ("chunk", SELF_MASK_SHARED),
            ("chunks_vectored", SELF_MASK_SHARED),
            ("has_remaining", SELF_MASK_SHARED),
            ("advance", SELF_MASK_MUT),
            ("copy_to_slice", SELF_MASK_MUT),
            ("copy_to_bytes", SELF_MASK_MUT),
            ("get_u8", SELF_MASK_MUT),
            ("get_i8", SELF_MASK_MUT),
            ("get_u16", SELF_MASK_MUT),
            ("get_u16_le", SELF_MASK_MUT),
            ("get_u16_ne", SELF_MASK_MUT),
            ("get_i16", SELF_MASK_MUT),
            ("get_i16_le", SELF_MASK_MUT),
            ("get_i16_ne", SELF_MASK_MUT),
            ("get_u32", SELF_MASK_MUT),
            ("get_u32_le", SELF_MASK_MUT),
            ("get_u32_ne", SELF_MASK_MUT),
            ("get_i32", SELF_MASK_MUT),
            ("get_i32_le", SELF_MASK_MUT),
            ("get_i32_ne", SELF_MASK_MUT),
            ("get_u64", SELF_MASK_MUT),
            ("get_u64_le", SELF_MASK_MUT),
            ("get_u64_ne", SELF_MASK_MUT),
            ("get_i64", SELF_MASK_MUT),
            ("get_i64_le", SELF_MASK_MUT),
            ("get_i64_ne", SELF_MASK_MUT),
            ("get_u128", SELF_MASK_MUT),
            ("get_u128_le", SELF_MASK_MUT),
            ("get_u128_ne", SELF_MASK_MUT),
            ("get_i128", SELF_MASK_MUT),
            ("get_i128_le", SELF_MASK_MUT),
            ("get_i128_ne", SELF_MASK_MUT),
            ("get_uint", SELF_MASK_MUT),
            ("get_uint_le", SELF_MASK_MUT),
            ("get_uint_ne", SELF_MASK_MUT),
            ("get_int", SELF_MASK_MUT),
            ("get_int_le", SELF_MASK_MUT),
            ("get_int_ne", SELF_MASK_MUT),
            ("get_f32", SELF_MASK_MUT),
            ("get_f32_le", SELF_MASK_MUT),
            ("get_f32_ne", SELF_MASK_MUT),
            ("get_f64", SELF_MASK_MUT),
            ("get_f64_le", SELF_MASK_MUT),
            ("get_f64_ne", SELF_MASK_MUT),
            ("try_copy_to_slice", SELF_MASK_MUT),
            ("try_get_u8", SELF_MASK_MUT),
            ("try_get_i8", SELF_MASK_MUT),
            ("try_get_u16", SELF_MASK_MUT),
            ("try_get_u16_le", SELF_MASK_MUT),
            ("try_get_u16_ne", SELF_MASK_MUT),
            ("try_get_i16", SELF_MASK_MUT),
            ("try_get_i16_le", SELF_MASK_MUT),
            ("try_get_i16_ne", SELF_MASK_MUT),
            ("try_get_u32", SELF_MASK_MUT),
            ("try_get_u32_le", SELF_MASK_MUT),
            ("try_get_u32_ne", SELF_MASK_MUT),
            ("try_get_i32", SELF_MASK_MUT),
            ("try_get_i32_le", SELF_MASK_MUT),
            ("try_get_i32_ne", SELF_MASK_MUT),
            ("try_get_u64", SELF_MASK_MUT),
            ("try_get_u64_le", SELF_MASK_MUT),
            ("try_get_u64_ne", SELF_MASK_MUT),
            ("try_get_i64", SELF_MASK_MUT),
            ("try_get_i64_le", SELF_MASK_MUT),
            ("try_get_i64_ne", SELF_MASK_MUT),
            ("try_get_u128", SELF_MASK_MUT),
            ("try_get_u128_le", SELF_MASK_MUT),
            ("try_get_u128_ne", SELF_MASK_MUT),
            ("try_get_i128", SELF_MASK_MUT),
            ("try_get_i128_le", SELF_MASK_MUT),
            ("try_get_i128_ne", SELF_MASK_MUT),
            ("try_get_uint", SELF_MASK_MUT),
            ("try_get_uint_le", SELF_MASK_MUT),
            ("try_get_uint_ne", SELF_MASK_MUT),
            ("try_get_int", SELF_MASK_MUT),
            ("try_get_int_le", SELF_MASK_MUT),
            ("try_get_int_ne", SELF_MASK_MUT),
            ("try_get_f32", SELF_MASK_MUT),
            ("try_get_f32_le", SELF_MASK_MUT),
            ("try_get_f32_ne", SELF_MASK_MUT),
            ("try_get_f64", SELF_MASK_MUT),
            ("try_get_f64_le", SELF_MASK_MUT),
            ("try_get_f64_ne", SELF_MASK_MUT),
            ("take", SELF_MASK_BY_VALUE),
            ("chain", SELF_MASK_BY_VALUE),
            ("reader", SELF_MASK_BY_VALUE),
        ]),
        ("bytes" | "sqlx_core", "BufMut") => ExtImportKind::KnownTrait(&[
            ("remaining_mut", SELF_MASK_SHARED),
            ("has_remaining_mut", SELF_MASK_SHARED),
            ("advance_mut", SELF_MASK_MUT),
            ("chunk_mut", SELF_MASK_MUT),
            ("put", SELF_MASK_MUT),
            ("put_slice", SELF_MASK_MUT),
            ("put_bytes", SELF_MASK_MUT),
            ("put_u8", SELF_MASK_MUT),
            ("put_i8", SELF_MASK_MUT),
            ("put_u16", SELF_MASK_MUT),
            ("put_u16_le", SELF_MASK_MUT),
            ("put_u16_ne", SELF_MASK_MUT),
            ("put_i16", SELF_MASK_MUT),
            ("put_i16_le", SELF_MASK_MUT),
            ("put_i16_ne", SELF_MASK_MUT),
            ("put_u32", SELF_MASK_MUT),
            ("put_u32_le", SELF_MASK_MUT),
            ("put_u32_ne", SELF_MASK_MUT),
            ("put_i32", SELF_MASK_MUT),
            ("put_i32_le", SELF_MASK_MUT),
            ("put_i32_ne", SELF_MASK_MUT),
            ("put_u64", SELF_MASK_MUT),
            ("put_u64_le", SELF_MASK_MUT),
            ("put_u64_ne", SELF_MASK_MUT),
            ("put_i64", SELF_MASK_MUT),
            ("put_i64_le", SELF_MASK_MUT),
            ("put_i64_ne", SELF_MASK_MUT),
            ("put_u128", SELF_MASK_MUT),
            ("put_u128_le", SELF_MASK_MUT),
            ("put_u128_ne", SELF_MASK_MUT),
            ("put_i128", SELF_MASK_MUT),
            ("put_i128_le", SELF_MASK_MUT),
            ("put_i128_ne", SELF_MASK_MUT),
            ("put_uint", SELF_MASK_MUT),
            ("put_uint_le", SELF_MASK_MUT),
            ("put_uint_ne", SELF_MASK_MUT),
            ("put_int", SELF_MASK_MUT),
            ("put_int_le", SELF_MASK_MUT),
            ("put_int_ne", SELF_MASK_MUT),
            ("put_f32", SELF_MASK_MUT),
            ("put_f32_le", SELF_MASK_MUT),
            ("put_f32_ne", SELF_MASK_MUT),
            ("put_f64", SELF_MASK_MUT),
            ("put_f64_le", SELF_MASK_MUT),
            ("put_f64_ne", SELF_MASK_MUT),
            ("limit", SELF_MASK_BY_VALUE),
            ("writer", SELF_MASK_BY_VALUE),
            ("chain_mut", SELF_MASK_BY_VALUE),
        ]),
        ("rustls" | "rustls_pki_types", "PemObject") => ExtImportKind::KnownTrait(&[
            ("from_pem_slice", SELF_MASK_NONE),
            ("pem_slice_iter", SELF_MASK_NONE),
            ("from_pem_file", SELF_MASK_NONE),
            ("pem_file_iter", SELF_MASK_NONE),
            ("from_pem_reader", SELF_MASK_NONE),
            ("pem_reader_iter", SELF_MASK_NONE),
            ("from_pem", SELF_MASK_NONE),
        ]),
        (
            "sqlx",
            "PgPool" | "PgConnection" | "PgPoolOptions" | "Pool" | "Postgres" | "MySql" | "Sqlite"
            | "Error" | "Transaction" | "QueryBuilder" | "query" | "query_as" | "query_scalar"
            | "postgres" | "mysql" | "sqlite",
        ) => ExtImportKind::NonTrait,
        (
            "quick_xml",
            "Event" | "Reader" | "Writer" | "BytesStart" | "BytesEnd" | "BytesText" | "BytesDecl"
            | "Error",
        ) => ExtImportKind::NonTrait,
        (
            "calamine",
            "Data" | "Range" | "Xlsx" | "Xls" | "Xlsb" | "Ods" | "Error" | "open_workbook"
            | "open_workbook_auto",
        ) => ExtImportKind::NonTrait,
        ("calamine", "Reader") => ExtImportKind::KnownTrait(&[
            ("sheet_names", SELF_MASK_ANY_SELF),
            ("worksheets", SELF_MASK_ANY_SELF),
            ("worksheet_range", SELF_MASK_ANY_SELF),
            ("worksheet_range_at", SELF_MASK_ANY_SELF),
            ("worksheet_formula", SELF_MASK_ANY_SELF),
            ("defined_names", SELF_MASK_ANY_SELF),
            ("sheets_metadata", SELF_MASK_ANY_SELF),
            ("headers", SELF_MASK_ANY_SELF),
        ]),
        (
            "tree_sitter",
            "Node" | "Parser" | "Tree" | "TreeCursor" | "Language" | "Point" | "Range" | "Query"
            | "QueryCursor" | "InputEdit",
        ) => ExtImportKind::NonTrait,
        ("regex", "Regex" | "RegexSet" | "Captures" | "Match") => ExtImportKind::NonTrait,
        ("bytes", "Bytes" | "BytesMut") => ExtImportKind::NonTrait,
        ("url", "Url") => ExtImportKind::NonTrait,
        (
            "http" | "reqwest",
            "Request" | "Response" | "StatusCode" | "HeaderMap" | "HeaderValue" | "HeaderName"
            | "Method" | "Uri" | "Client" | "AUTHORIZATION" | "CONTENT_TYPE" | "ACCEPT"
            | "USER_AGENT" | "Url" | "header" | "ClientBuilder" | "Body" | "Error" | "Proxy"
            | "redirect" | "Certificate" | "Identity",
        ) => ExtImportKind::NonTrait,
        _ => ExtImportKind::Unknown,
    }
}

#[allow(clippy::too_many_lines)]
fn register_one_use_fact(
    idx: usize,
    uf: &AstUseFact,
    layout: &CargoLayout,
    empty_ctx: &ReexportCtx<'_>,
    refused_files: &[bool],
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
        register_glob_from_resolution(idx, uf, resolved, alias_binding, refused_files, state);
        return false;
    }
    if uf.is_anon_trait {
        let anon_refused = resolved
            .as_ref()
            .is_some_and(|res| refused_files[res.loc.file_idx])
            || matches!(
                &alias_binding,
                Some(UseBinding::Module(loc) | UseBinding::Item { loc, .. })
                    if refused_files[loc.file_idx]
            );
        if anon_refused {
            state.refused_poison_scopes[idx].insert(uf.scope.clone(), true);
            state.external_anon_uses[idx].push((
                uf.scope.clone(),
                uf.is_pub,
                ExtImportKind::Unknown,
                ExtPathKey::Refused,
            ));
        } else if let Some(res) = resolved {
            state.local_anon_uses[idx].push((uf.scope.clone(), uf.is_pub, res.loc, res.tail));
        } else if let Some(UseBinding::Item { loc, item_segs }) = alias_binding {
            state.local_anon_uses[idx].push((uf.scope.clone(), uf.is_pub, loc, item_segs));
        } else if alias_binding.is_none() {
            let ek = classify_external_use_path(&uf.segs);
            if ek != ExtImportKind::NonTrait {
                state.external_anon_uses[idx].push((
                    uf.scope.clone(),
                    uf.is_pub,
                    ek,
                    ExtPathKey::External(segs_to_strings(uf.segs.iter())),
                ));
            }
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
    let mut refused_target = false;
    if matches!(&binding, UseBinding::Item { loc, .. } if refused_files[loc.file_idx]) {
        binding = UseBinding::External;
        refused_target = true;
        state.refused_poison_scopes[idx].insert(uf.scope.clone(), true);
    }
    if matches!(binding, UseBinding::External) && !refused_target {
        let ek = classify_external_use_path(&uf.segs);
        state.external_named_uses[idx].insert(
            (uf.scope.clone(), local.clone()),
            (
                uf.is_pub,
                ek,
                ExtPathKey::External(segs_to_strings(uf.segs.iter())),
            ),
        );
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
    refused_files: &[bool],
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
            let mut next = follow_use_binding_chain(binding.clone(), &ctx);
            if matches!(&next, UseBinding::Item { loc, .. } if refused_files[loc.file_idx]) {
                next = UseBinding::External;
            }
            resolved.insert(name.clone(), next);
        }
        out.insert(mid.clone(), resolved);
    }
    out
}

struct EnumGlobResolution {
    resolved: CountedVec<CountedVec<(LexicalScope, ModLoc, String)>>,
    refused: Vec<(usize, LexicalScope, bool)>,
}

fn resolve_pending_enum_globs(
    layout: &CargoLayout,
    pending: Vec<Vec<(LexicalScope, bool, ModLoc, String)>>,
    refused_files: &[bool],
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    ctx: &ReexportCtx<'_>,
) -> EnumGlobResolution {
    let mut out = vec![CountedVec::new(); pending.len()];
    let mut refused_hits = Vec::new();
    for (idx, entries) in pending.into_iter().enumerate() {
        for (scope, is_pub, loc, name) in entries {
            if refused_files[loc.file_idx] {
                refused_hits.push((idx, scope, is_pub));
                continue;
            }
            let outcome = follow_reexport_from_caller(
                layout,
                (idx, &scope.inline_mods),
                &loc,
                &[name],
                scoped_use_bindings,
                block_mod_globs,
                ctx,
            );
            if let ReexportOutcome::Resolved(eloc, etail) = outcome {
                if refused_files[eloc.file_idx] {
                    refused_hits.push((idx, scope, is_pub));
                } else if etail.len() == 1
                    && active_type_def_kind(
                        &ctx.sidecars[eloc.file_idx],
                        &eloc.inline_mod,
                        &etail[0],
                    ) == Some(TypeDefKind::Enum)
                {
                    out[idx].push((scope, eloc, etail[0].clone()));
                }
            }
        }
    }
    EnumGlobResolution {
        resolved: CountedVec::from_vec(out),
        refused: refused_hits,
    }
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
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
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
        block_mod_globs,
        external_globs: CountedSlice::new(&[]),
    };
    let targets = block_mod_globs
        .get(loc.file_idx)
        .and_then(|m| m.get(&anc_scope))?;
    let mut chosen: Option<UseBinding> = None;
    for target_loc in targets {
        inc_link_work_steps(1);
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
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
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
            block_mod_globs,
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
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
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
                block_mod_globs,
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

struct GlobGraph {
    target_mods: HashMap<ModId, usize>,
    pub_edges: Vec<Vec<usize>>,
    uncond_edges: Vec<Vec<usize>>,
    all_anc_edges: Vec<Vec<usize>>,
}

#[derive(Clone, Default)]
struct BitState {
    words: Vec<u64>,
    flag: bool,
}

impl BitState {
    fn has_bit(&self, bit: usize) -> bool {
        let word_idx = bit / 64;
        self.words
            .get(word_idx)
            .is_some_and(|w| (*w & (1u64 << (bit % 64))) != 0)
    }

    fn set_bit(&mut self, bit: usize) {
        let word_idx = bit / 64;
        if self.words.len() <= word_idx {
            self.words.resize(word_idx + 1, 0);
        }
        self.words[word_idx] |= 1u64 << (bit % 64);
    }

    fn or_with(&mut self, other: &Self) -> bool {
        inc_link_work_steps(other.words.len().max(1));
        let mut changed = false;
        if other.flag && !self.flag {
            self.flag = true;
            changed = true;
        }
        if self.words.len() < other.words.len() {
            self.words.resize(other.words.len(), 0);
        }
        for (dst_w, &src_w) in self.words.iter_mut().zip(&other.words) {
            let next = *dst_w | src_w;
            if next != *dst_w {
                *dst_w = next;
                changed = true;
            }
        }
        changed
    }
}

fn iter_bit_ids(state: &BitState, mut visit: impl FnMut(usize)) {
    for (word_idx, &word) in state.words.iter().enumerate() {
        let mut w = word;
        while w != 0 {
            let bit = w.trailing_zeros() as usize;
            visit(word_idx * 64 + bit);
            w &= w - 1;
        }
    }
}

fn build_glob_graph(
    layout: &CargoLayout,
    pub_glob_edges: &GlobEdgeMap,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
) -> GlobGraph {
    let mut target_mods: HashMap<ModId, usize> = HashMap::new();
    let mut intern = |mid: ModId| {
        let next_id = target_mods.len();
        *target_mods.entry(mid).or_insert(next_id)
    };
    for targets in pub_glob_edges.values() {
        for loc in targets {
            intern((loc.file_idx, loc.inline_mod.clone()));
        }
    }
    for entries in local_mod_globs {
        for (_, loc) in entries {
            intern((loc.file_idx, loc.inline_mod.clone()));
        }
    }
    let k = target_mods.len();
    let mut pub_edges = vec![Vec::new(); k];
    for (src_mid, targets) in pub_glob_edges {
        if let Some(&src_id) = target_mods.get(src_mid) {
            for loc in targets {
                if let Some(&t_id) = target_mods.get(&(loc.file_idx, loc.inline_mod.clone()))
                    && t_id != src_id
                {
                    pub_edges[src_id].push(t_id);
                }
            }
        }
    }
    let mut uncond_edges = vec![Vec::new(); k];
    let mut all_anc_edges = vec![Vec::new(); k];
    for (p_idx, entries) in local_mod_globs.iter().enumerate() {
        for (gscope, loc) in entries {
            if !gscope.block_ids.is_empty() {
                continue;
            }
            let parent_mod_key = (p_idx, gscope.inline_mods.clone());
            let Some(&p_id) = target_mods.get(&parent_mod_key) else {
                continue;
            };
            let Some(&t_id) = target_mods.get(&(loc.file_idx, loc.inline_mod.clone())) else {
                continue;
            };
            if ancestor_is_visible(layout, loc, p_idx, &gscope.inline_mods) {
                if t_id != p_id {
                    all_anc_edges[p_id].push(t_id);
                }
            } else {
                uncond_edges[p_id].push(t_id);
            }
        }
    }
    GlobGraph {
        target_mods,
        pub_edges,
        uncond_edges,
        all_anc_edges,
    }
}

fn propagate_bitset(read_edges: &[Vec<usize>], states: &mut [BitState]) {
    let n = read_edges.len();
    if n == 0 {
        return;
    }
    let mut color = vec![0u8; n];
    let mut order = Vec::with_capacity(n);
    let mut stack: Vec<(usize, usize)> = Vec::new();
    for start in 0..n {
        if color[start] != 0 {
            continue;
        }
        color[start] = 1;
        stack.push((start, 0));
        while let Some((node, edge_idx)) = stack.last_mut() {
            let u = *node;
            if *edge_idx < read_edges[u].len() {
                let v = read_edges[u][*edge_idx];
                *edge_idx += 1;
                if color[v] == 0 {
                    color[v] = 1;
                    stack.push((v, 0));
                }
            } else {
                color[u] = 2;
                order.push(u);
                stack.pop();
            }
        }
    }
    let mut pos = vec![0usize; n];
    for (idx, &u) in order.iter().enumerate() {
        pos[u] = idx;
    }
    for &u in &order {
        let mut acc = std::mem::take(&mut states[u]);
        for &v in &read_edges[u] {
            if v != u {
                acc.or_with(&states[v]);
            }
        }
        states[u] = acc;
    }
    let has_cycle = read_edges
        .iter()
        .enumerate()
        .any(|(u, edges)| edges.iter().any(|&v| v != u && pos[v] >= pos[u]));
    if !has_cycle {
        return;
    }
    let mut dependents = vec![Vec::new(); n];
    for (u, edges) in read_edges.iter().enumerate() {
        for &v in edges {
            if u != v {
                dependents[v].push(u);
            }
        }
    }
    let mut queue: VecDeque<usize> = VecDeque::new();
    let mut in_queue = vec![false; n];
    for u in 0..n {
        if states[u].flag || !states[u].words.is_empty() {
            queue.push_back(u);
            in_queue[u] = true;
        }
    }
    while let Some(v) = queue.pop_front() {
        in_queue[v] = false;
        let snapshot = states[v].clone();
        for &u in &dependents[v] {
            if states[u].or_with(&snapshot) && !in_queue[u] {
                in_queue[u] = true;
                queue.push_back(u);
            }
        }
    }
}

fn propagate_two_phase_glob_bits(
    graph: &GlobGraph,
    pub_states: &mut [BitState],
    all_states: &mut [BitState],
) {
    propagate_bitset(&graph.pub_edges, pub_states);
    for (all_s, pub_s) in all_states.iter_mut().zip(pub_states.iter()) {
        all_s.or_with(pub_s);
    }
    for (p_id, targets) in graph.uncond_edges.iter().enumerate() {
        if targets.is_empty() {
            continue;
        }
        let mut acc = std::mem::take(&mut all_states[p_id]);
        for &t_id in targets {
            acc.or_with(&pub_states[t_id]);
        }
        all_states[p_id] = acc;
    }
    propagate_bitset(&graph.all_anc_edges, all_states);
}

#[derive(Default)]
struct ModOwnExtSet {
    known_slices: Vec<&'static [(&'static str, u8)]>,
    unknown_names: Vec<String>,
    vis: ExtVisSet,
}

impl ModOwnExtSet {
    fn is_empty(&self) -> bool {
        self.known_slices.is_empty() && self.unknown_names.is_empty() && self.vis.is_empty()
    }

    fn push_known(&mut self, slice: &'static [(&'static str, u8)]) {
        if !self
            .known_slices
            .iter()
            .any(|s| std::ptr::eq(s.as_ptr(), slice.as_ptr()))
        {
            self.known_slices.push(slice);
        }
    }

    fn push_visible_path(&mut self, path: Vec<String>) {
        self.vis.add_visible_ext_path(path);
    }

    fn push_glob_prefix(&mut self, prefix: Vec<String>) {
        self.vis.add_visible_glob_prefix(prefix);
    }
}

fn trace_ext_kind(
    state: &UsePassState,
    orig_idx: usize,
    orig_scope: &LexicalScope,
    orig_local: &str,
) -> (ExtImportKind, Option<ExtPathKey>) {
    let mut cur_idx = orig_idx;
    let mut cur_mods = orig_scope.inline_mods.clone();
    let mut cur_name = orig_local.to_owned();
    let mut cur_scope = orig_scope.clone();
    let mut tail_segs: Vec<String> = Vec::new();
    let mut last_local_unresolved: Option<(usize, Vec<String>, Vec<String>)> = None;
    for _ in 0..MAX_REEXPORT_HOPS {
        if let Some((_, ek, pkey)) =
            state.external_named_uses[cur_idx].get(&(cur_scope.clone(), cur_name.clone()))
        {
            if tail_segs.is_empty() {
                return (*ek, Some(pkey.clone()));
            }
            if let ExtPathKey::External(base_segs) = pkey {
                let mut full_segs = base_segs.clone();
                full_segs.extend(tail_segs.iter().cloned());
                let ast_segs: Vec<AstPathSeg> = full_segs
                    .iter()
                    .map(|s| AstPathSeg::simple_ident(s.clone()))
                    .collect();
                let next_ek = classify_external_use_path(&ast_segs);
                return (next_ek, Some(ExtPathKey::External(full_segs)));
            }
            return (*ek, Some(pkey.clone()));
        }
        let b = state.scoped_use_bindings[cur_idx]
            .get(&(cur_scope.clone(), cur_name.clone()))
            .or_else(|| {
                state
                    .reexports
                    .get(&(cur_idx, cur_mods.clone()))
                    .and_then(|m| m.get(&cur_name))
            });
        match b {
            Some(UseBinding::Item { loc, item_segs }) if !item_segs.is_empty() => {
                let mut combined = item_segs.clone();
                combined.extend(tail_segs.iter().cloned());
                last_local_unresolved = Some((loc.file_idx, loc.inline_mod.clone(), combined));
                let mut next_tail: Vec<String> = item_segs.iter().skip(1).cloned().collect();
                next_tail.extend(tail_segs);
                tail_segs = next_tail;
                cur_idx = loc.file_idx;
                cur_mods = loc.inline_mod.clone();
                cur_scope = LexicalScope {
                    inline_mods: cur_mods.clone(),
                    block_ids: Vec::new(),
                };
                cur_name = item_segs[0].clone();
            }
            Some(UseBinding::Module(loc)) if !tail_segs.is_empty() => {
                let next_name = tail_segs.remove(0);
                let mut combined = vec![next_name.clone()];
                combined.extend(tail_segs.iter().cloned());
                last_local_unresolved = Some((loc.file_idx, loc.inline_mod.clone(), combined));
                cur_idx = loc.file_idx;
                cur_mods = loc.inline_mod.clone();
                cur_scope = LexicalScope {
                    inline_mods: cur_mods.clone(),
                    block_ids: Vec::new(),
                };
                cur_name = next_name;
            }
            _ => break,
        }
    }
    let fallback_key = last_local_unresolved.map(|(f, m, s)| ExtPathKey::LocalUnresolved(f, m, s));
    (ExtImportKind::Unknown, fallback_key)
}

struct ExtPathProofs {
    seen_in_trait_zone: HashMap<ExtPathKey, bool>,
    proven_type: HashMap<ExtPathKey, bool>,
}

fn collect_ext_path_type_proofs(
    sidecars: CountedSlice<'_, RustFileSidecar>,
    state: &UsePassState,
    finalized_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
) -> ExtPathProofs {
    let mut seen_in_trait_zone: HashMap<ExtPathKey, bool> = HashMap::new();
    let mut proven_type: HashMap<ExtPathKey, bool> = HashMap::new();
    for idx in 0..sidecars.len() {
        for (_scope, _is_pub, _ek, pkey) in &state.external_anon_uses[idx] {
            seen_in_trait_zone.insert(pkey.clone(), true);
        }
        for ((scope, local), binding) in finalized_bindings[idx].iter() {
            if !matches!(binding, UseBinding::External) {
                continue;
            }
            let (_ek, pkey_opt) = trace_ext_kind(state, idx, scope, local);
            if let Some(pkey) = pkey_opt {
                if sidecars[idx].trait_zone_ident_uses.contains_key(local) {
                    seen_in_trait_zone.insert(pkey, true);
                } else if !ident_has_ext_suffix(local)
                    && sidecars[idx].strict_type_non_trait_uses.contains_key(local)
                {
                    proven_type.insert(pkey, true);
                }
            }
        }
    }
    ExtPathProofs {
        seen_in_trait_zone,
        proven_type,
    }
}

fn classify_effective_ext_kind(
    sidecar: &RustFileSidecar,
    local: &str,
    ek: ExtImportKind,
    pkey_opt: Option<&ExtPathKey>,
    proofs: &ExtPathProofs,
    st: &mut ScopeExtTraits,
) -> ExtImportKind {
    match ek {
        ExtImportKind::NonTrait => ExtImportKind::NonTrait,
        ExtImportKind::KnownTrait(methods) => {
            st.add_known_methods(methods);
            ExtImportKind::KnownTrait(methods)
        }
        ExtImportKind::Unknown => {
            let repo_proven_type = !ident_has_ext_suffix(local)
                && pkey_opt.is_some_and(|k| {
                    proofs.proven_type.contains_key(k) && !proofs.seen_in_trait_zone.contains_key(k)
                });
            let local_proven =
                !ident_has_ext_suffix(local) && sidecar.non_trait_ident_uses.contains_key(local);
            let local_strict_type = !ident_has_ext_suffix(local)
                && sidecar.strict_type_non_trait_uses.contains_key(local);
            if !local_proven && !repo_proven_type {
                st.has_unknown_ext_trait = true;
            }
            if repo_proven_type
                || (local_strict_type
                    && pkey_opt.is_none_or(|k| !proofs.seen_in_trait_zone.contains_key(k)))
            {
                ExtImportKind::NonTrait
            } else {
                ExtImportKind::Unknown
            }
        }
    }
}

struct ModOwnExtAccum {
    own_pub: Vec<ModOwnExtSet>,
    own_priv: Vec<ModOwnExtSet>,
    seen_pub_unknown: Vec<HashMap<String, bool>>,
    seen_priv_unknown: Vec<HashMap<String, bool>>,
    pub_uncond: Vec<bool>,
    priv_uncond: Vec<bool>,
}

impl ModOwnExtAccum {
    fn new(k: usize) -> Self {
        Self {
            own_pub: (0..k).map(|_| ModOwnExtSet::default()).collect(),
            own_priv: (0..k).map(|_| ModOwnExtSet::default()).collect(),
            seen_pub_unknown: vec![HashMap::new(); k],
            seen_priv_unknown: vec![HashMap::new(); k],
            pub_uncond: vec![false; k],
            priv_uncond: vec![false; k],
        }
    }

    fn record_kind(&mut self, mid_id: usize, is_pub: bool, ek: ExtImportKind, local: Option<&str>) {
        match ek {
            ExtImportKind::NonTrait => {}
            ExtImportKind::KnownTrait(methods) => {
                if is_pub {
                    self.own_pub[mid_id].push_known(methods);
                } else {
                    self.own_priv[mid_id].push_known(methods);
                }
            }
            ExtImportKind::Unknown => match local {
                Some(nm) if !ident_has_ext_suffix(nm) => {
                    if is_pub {
                        if self.seen_pub_unknown[mid_id]
                            .insert(nm.to_owned(), true)
                            .is_none()
                        {
                            self.own_pub[mid_id].unknown_names.push(nm.to_owned());
                        }
                    } else if self.seen_priv_unknown[mid_id]
                        .insert(nm.to_owned(), true)
                        .is_none()
                    {
                        self.own_priv[mid_id].unknown_names.push(nm.to_owned());
                    }
                }
                _ => {
                    if is_pub {
                        self.pub_uncond[mid_id] = true;
                    } else {
                        self.priv_uncond[mid_id] = true;
                    }
                }
            },
        }
    }

    fn record_visible_path(&mut self, mid_id: usize, is_pub: bool, norm: Vec<String>) {
        if is_pub {
            self.own_pub[mid_id].push_visible_path(norm);
        } else {
            self.own_priv[mid_id].push_visible_path(norm);
        }
    }

    fn record_glob_prefix(&mut self, mid_id: usize, is_pub: bool, prefix: Vec<String>) {
        if is_pub {
            self.own_pub[mid_id].push_glob_prefix(prefix);
        } else {
            self.own_priv[mid_id].push_glob_prefix(prefix);
        }
    }

    fn into_sets_and_states(self) -> (Vec<ModOwnExtSet>, Vec<BitState>, Vec<BitState>) {
        let mut sets: Vec<ModOwnExtSet> = Vec::new();
        let mut pub_states: Vec<BitState> = self
            .pub_uncond
            .into_iter()
            .map(|flag| BitState {
                words: Vec::new(),
                flag,
            })
            .collect();
        let mut all_states: Vec<BitState> = self
            .priv_uncond
            .into_iter()
            .map(|flag| BitState {
                words: Vec::new(),
                flag,
            })
            .collect();
        for (mid_id, (pub_s, priv_s)) in self.own_pub.into_iter().zip(self.own_priv).enumerate() {
            if !pub_s.is_empty() {
                let sid = sets.len();
                sets.push(pub_s);
                pub_states[mid_id].set_bit(sid);
            }
            if !priv_s.is_empty() {
                let sid = sets.len();
                sets.push(priv_s);
                all_states[mid_id].set_bit(sid);
            }
        }
        (sets, pub_states, all_states)
    }
}

struct TargetExtSummary {
    uncond_unknown: bool,
    known_slices: Vec<&'static [(&'static str, u8)]>,
    unknown_names: Vec<String>,
    vis_set_id: Option<usize>,
}

fn build_target_ext_summary(
    sets: &[ModOwnExtSet],
    set_vis_ids: &[Option<usize>],
    shared_vis_sets: &mut Vec<ExtVisSet>,
    state_bits: &BitState,
) -> TargetExtSummary {
    let mut known_slices: Vec<&'static [(&'static str, u8)]> = Vec::new();
    let mut unknown_names: Vec<String> = Vec::new();
    let mut seen_names: HashMap<&str, bool> = HashMap::new();
    let mut vis_ids: Vec<usize> = Vec::new();
    iter_bit_ids(state_bits, |set_id| {
        inc_link_work_steps(1);
        let set = &sets[set_id];
        for &methods in &set.known_slices {
            if !known_slices
                .iter()
                .any(|s| std::ptr::eq(s.as_ptr(), methods.as_ptr()))
            {
                known_slices.push(methods);
            }
        }
        for nm in &set.unknown_names {
            if seen_names.insert(nm.as_str(), true).is_none() {
                inc_link_work_steps(1);
                unknown_names.push(nm.clone());
            }
        }
        if let Some(vid) = set_vis_ids[set_id] {
            vis_ids.push(vid);
        }
    });
    let vis_set_id = if vis_ids.is_empty() {
        None
    } else if vis_ids.len() == 1 {
        Some(vis_ids[0])
    } else {
        let mut merged = ExtVisSet::default();
        for vid in vis_ids {
            inc_link_work_steps(1);
            let other = &shared_vis_sets[vid];
            merged.extend_from(other);
        }
        let new_id = shared_vis_sets.len();
        shared_vis_sets.push(merged);
        Some(new_id)
    };
    TargetExtSummary {
        uncond_unknown: state_bits.flag,
        known_slices,
        unknown_names,
        vis_set_id,
    }
}

struct ExtGlobPropag<'a> {
    sets: &'a [ModOwnExtSet],
    pub_states: &'a [BitState],
    all_states: &'a [BitState],
    set_vis_ids: &'a [Option<usize>],
}

fn apply_ext_glob_traits(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    local_mod_globs: CountedSlice<'_, CountedVec<(LexicalScope, ModLoc)>>,
    graph: &GlobGraph,
    propag: &ExtGlobPropag<'_>,
    shared_vis_sets: &mut Vec<ExtVisSet>,
    scope_ext_traits: &mut [CountedMap<LexicalScope, ScopeExtTraits>],
) {
    let mut summary_cache: HashMap<(usize, bool), TargetExtSummary> = HashMap::new();
    for (idx, entries) in local_mod_globs.iter().enumerate() {
        let sc_non_trait = &sidecars[idx].non_trait_ident_uses;
        let mut checked_target: HashMap<(usize, bool), bool> = HashMap::new();
        for (gscope, loc) in entries {
            inc_link_work_steps(1);
            let Some(&t_id) = graph
                .target_mods
                .get(&(loc.file_idx, loc.inline_mod.clone()))
            else {
                continue;
            };
            let is_anc = ancestor_is_visible(layout, loc, idx, &gscope.inline_mods);
            let state_bits = if is_anc {
                &propag.all_states[t_id]
            } else {
                &propag.pub_states[t_id]
            };
            if !state_bits.flag && state_bits.words.is_empty() {
                continue;
            }
            let st = scope_ext_traits[idx]
                .entry(gscope.clone())
                .or_insert_with(ScopeExtTraits::new);
            let summary = summary_cache.entry((t_id, is_anc)).or_insert_with(|| {
                build_target_ext_summary(
                    propag.sets,
                    propag.set_vis_ids,
                    shared_vis_sets,
                    state_bits,
                )
            });
            if let Some(vis_id) = summary.vis_set_id {
                st.add_shared_vis(vis_id);
            }
            if st.has_unknown_ext_trait {
                continue;
            }
            if summary.uncond_unknown {
                st.has_unknown_ext_trait = true;
                continue;
            }
            for &methods in &summary.known_slices {
                st.add_known_methods(methods);
            }
            if !summary.unknown_names.is_empty() {
                let missing = *checked_target.entry((t_id, is_anc)).or_insert_with(|| {
                    summary.unknown_names.len() > sc_non_trait.len()
                        || summary.unknown_names.iter().any(|nm| {
                            inc_link_work_steps(1);
                            !sc_non_trait.contains_key(nm)
                        })
                });
                if missing {
                    st.has_unknown_ext_trait = true;
                }
            }
        }
    }
}

fn seed_ext_anon_and_glob_prefixes(
    state: &UsePassState,
    graph: &GlobGraph,
    scope_ext_traits: &mut [CountedMap<LexicalScope, ScopeExtTraits>],
    accum: &mut ModOwnExtAccum,
) {
    for (idx, anon_list) in state.external_anon_uses.iter().enumerate() {
        for (scope, is_pub, ek, pkey) in anon_list {
            let st = scope_ext_traits[idx]
                .entry(scope.clone())
                .or_insert_with(ScopeExtTraits::new);
            match *ek {
                ExtImportKind::NonTrait => {}
                ExtImportKind::KnownTrait(methods) => st.add_known_methods(methods),
                ExtImportKind::Unknown => {
                    st.has_unknown_ext_trait = true;
                }
            }
            if let ExtPathKey::External(segs) = pkey
                && *ek != ExtImportKind::NonTrait
            {
                let norm = normalize_std_ext_path(segs);
                if !norm.is_empty() {
                    st.add_visible_ext_path(norm.clone());
                    if scope.block_ids.is_empty()
                        && let Some(&mid_id) =
                            graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                    {
                        accum.record_visible_path(mid_id, *is_pub, norm);
                    }
                }
            }
            if scope.block_ids.is_empty()
                && let Some(&mid_id) = graph.target_mods.get(&(idx, scope.inline_mods.clone()))
            {
                accum.record_kind(mid_id, *is_pub, *ek, None);
            }
        }
    }
    for (idx, pref_map) in state.external_glob_prefixes.iter().enumerate() {
        for (scope, prefixes) in pref_map {
            let st = scope_ext_traits[idx]
                .entry(scope.clone())
                .or_insert_with(ScopeExtTraits::new);
            for p in prefixes {
                st.add_visible_glob_prefix(p.clone());
            }
            if scope.block_ids.is_empty()
                && let Some(&mid_id) = graph.target_mods.get(&(idx, scope.inline_mods.clone()))
            {
                let mid = (idx, scope.inline_mods.clone());
                let pub_set: HashMap<&[String], bool> = state
                    .pub_external_glob_prefixes
                    .get(&mid)
                    .map(|v| v.iter().map(|x| (x.as_slice(), true)).collect())
                    .unwrap_or_default();
                for p in prefixes {
                    let is_pub = pub_set.contains_key(p.as_slice());
                    accum.record_glob_prefix(mid_id, is_pub, p.clone());
                }
            }
        }
    }
    for (mid, prefixes) in &state.pub_external_glob_prefixes {
        if let Some(&mid_id) = graph.target_mods.get(mid) {
            for p in prefixes {
                accum.record_glob_prefix(mid_id, true, p.clone());
            }
        }
    }
}

fn extract_shared_vis_sets(sets: &mut [ModOwnExtSet]) -> (Vec<ExtVisSet>, Vec<Option<usize>>) {
    let mut shared_vis_sets: Vec<ExtVisSet> = Vec::new();
    let mut set_vis_ids: Vec<Option<usize>> = Vec::with_capacity(sets.len());
    for set in sets {
        if set.vis.is_empty() {
            set_vis_ids.push(None);
        } else {
            let vid = shared_vis_sets.len();
            shared_vis_sets.push(std::mem::take(&mut set.vis));
            set_vis_ids.push(Some(vid));
        }
    }
    (shared_vis_sets, set_vis_ids)
}

fn count_total_ext_vis_entries(
    scope_ext_traits: &[CountedMap<LexicalScope, ScopeExtTraits>],
    shared_vis_sets: &[ExtVisSet],
) -> usize {
    let direct: usize = scope_ext_traits
        .iter()
        .map(|file_map| {
            file_map
                .0
                .values()
                .map(|st| st.direct_vis.entry_count())
                .sum::<usize>()
        })
        .sum();
    let shared: usize = shared_vis_sets.iter().map(ExtVisSet::entry_count).sum();
    direct + shared
}

type ExtBindingPathsPerFile = CountedVec<CountedMap<(LexicalScope, String), Vec<String>>>;

struct DirectExtSeedOut {
    accum: ModOwnExtAccum,
    scope_ext_traits: Vec<CountedMap<LexicalScope, ScopeExtTraits>>,
    ext_binding_paths: Vec<CountedMap<(LexicalScope, String), Vec<String>>>,
}

fn seed_direct_ext_bindings(
    sidecars: CountedSlice<'_, RustFileSidecar>,
    state: &UsePassState,
    resolved_reexports: &ReexportMap,
    finalized_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    proofs: &ExtPathProofs,
    graph: &GlobGraph,
    out: &mut DirectExtSeedOut,
) {
    for idx in 0..sidecars.len() {
        for ((scope, local), binding) in finalized_bindings[idx].iter() {
            if !matches!(binding, UseBinding::External) {
                continue;
            }
            let (ek, pkey_opt) = trace_ext_kind(state, idx, scope, local);
            let is_pub = state.external_named_uses[idx]
                .get(&(scope.clone(), local.clone()))
                .is_some_and(|(p, _, _)| *p)
                || (scope.block_ids.is_empty()
                    && matches!(
                        resolved_reexports
                            .get(&(idx, scope.inline_mods.clone()))
                            .and_then(|m| m.get(local)),
                        Some(UseBinding::External)
                    ));
            let st = out.scope_ext_traits[idx]
                .entry(scope.clone())
                .or_insert_with(ScopeExtTraits::new);
            let effective_ek = classify_effective_ext_kind(
                &sidecars[idx],
                local,
                ek,
                pkey_opt.as_ref(),
                proofs,
                st,
            );
            if let Some(ExtPathKey::External(segs)) = pkey_opt.as_ref() {
                let norm = normalize_std_ext_path(segs);
                if !norm.is_empty() {
                    out.ext_binding_paths[idx].insert((scope.clone(), local.clone()), norm.clone());
                    if effective_ek != ExtImportKind::NonTrait {
                        st.add_visible_ext_path(norm.clone());
                        if scope.block_ids.is_empty()
                            && let Some(&mid_id) =
                                graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                        {
                            out.accum.record_visible_path(mid_id, is_pub, norm);
                        }
                    }
                }
            }
            if scope.block_ids.is_empty()
                && let Some(&mid_id) = graph.target_mods.get(&(idx, scope.inline_mods.clone()))
            {
                out.accum
                    .record_kind(mid_id, is_pub, effective_ek, Some(local));
            }
        }
    }
}

fn build_scope_ext_traits(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    state: &UsePassState,
    resolved_reexports: &ReexportMap,
    finalized_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
) -> (ScopeExtTraitTables, ExtBindingPathsPerFile) {
    let n = sidecars.len();
    let proofs = collect_ext_path_type_proofs(sidecars, state, finalized_bindings);
    let graph = build_glob_graph(
        layout,
        &state.pub_glob_edges,
        state.local_mod_globs.as_counted_slice(),
    );
    let mut seed_out = DirectExtSeedOut {
        accum: ModOwnExtAccum::new(graph.target_mods.len()),
        scope_ext_traits: (0..n).map(|_| CountedMap::new()).collect(),
        ext_binding_paths: (0..n).map(|_| CountedMap::new()).collect(),
    };
    seed_direct_ext_bindings(
        sidecars,
        state,
        resolved_reexports,
        finalized_bindings,
        &proofs,
        &graph,
        &mut seed_out,
    );
    seed_ext_anon_and_glob_prefixes(
        state,
        &graph,
        &mut seed_out.scope_ext_traits,
        &mut seed_out.accum,
    );
    for mid in state.pub_external_glob_mods.keys() {
        if let Some(&mid_id) = graph.target_mods.get(mid) {
            seed_out.accum.pub_uncond[mid_id] = true;
        }
    }
    for (idx, ext_map) in state.external_globs.iter().enumerate() {
        for gscope in ext_map.keys() {
            if gscope.block_ids.is_empty()
                && let Some(&mid_id) = graph.target_mods.get(&(idx, gscope.inline_mods.clone()))
            {
                seed_out.accum.priv_uncond[mid_id] = true;
            }
        }
    }

    let (mut sets, mut pub_states, mut all_states) = seed_out.accum.into_sets_and_states();
    propagate_two_phase_glob_bits(&graph, &mut pub_states, &mut all_states);
    let (mut shared_vis_sets, set_vis_ids) = extract_shared_vis_sets(&mut sets);
    let propag = ExtGlobPropag {
        sets: &sets,
        pub_states: &pub_states,
        all_states: &all_states,
        set_vis_ids: &set_vis_ids,
    };
    apply_ext_glob_traits(
        layout,
        sidecars,
        state.local_mod_globs.as_counted_slice(),
        &graph,
        &propag,
        &mut shared_vis_sets,
        &mut seed_out.scope_ext_traits,
    );
    set_ext_vis_entries(count_total_ext_vis_entries(
        &seed_out.scope_ext_traits,
        &shared_vis_sets,
    ));
    (
        ScopeExtTraitTables {
            by_file: CountedVec::from_vec(seed_out.scope_ext_traits),
            shared_vis_sets: CountedVec::from_vec(shared_vis_sets),
        },
        CountedVec::from_vec(seed_out.ext_binding_paths),
    )
}

fn finalize_scoped_use_bindings(
    layout: &CargoLayout,
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    ctx: &ReexportCtx<'_>,
    refused_files: &[bool],
    mut poison_scopes: Option<&mut [CountedMap<LexicalScope, bool>]>,
) -> CountedVec<CountedMap<(LexicalScope, String), UseBinding>> {
    let mut finalized = Vec::with_capacity(scoped_use_bindings.len());
    for (idx, bindings) in scoped_use_bindings.iter().enumerate() {
        let mut resolved_map = CountedMap::with_capacity(bindings.len());
        for ((scope, name), binding) in bindings {
            let mut next = follow_binding_from_caller(
                layout,
                idx,
                &scope.inline_mods,
                binding.clone(),
                scoped_use_bindings,
                block_mod_globs,
                ctx,
            );
            if matches!(&next, UseBinding::Item { loc, .. } if refused_files[loc.file_idx]) {
                next = UseBinding::External;
            }
            if let Some(poison) = poison_scopes.as_deref_mut()
                && matches!(binding, UseBinding::Item { .. })
                && matches!(next, UseBinding::External)
            {
                poison[idx].insert(scope.clone(), true);
            }
            resolved_map.insert((scope.clone(), name.clone()), next);
        }
        finalized.push(resolved_map);
    }
    CountedVec::from_vec(finalized)
}

fn collect_refused_local_anon_uses(
    layout: &CargoLayout,
    local_anon_uses: &mut [Vec<LocalAnonUseEntry>],
    scoped_use_bindings: CountedSlice<'_, CountedMap<(LexicalScope, String), UseBinding>>,
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
    ctx: &ReexportCtx<'_>,
    refused_files: &[bool],
    poison_scopes: &mut [CountedMap<LexicalScope, bool>],
) -> Vec<(usize, ExtAnonUseEntry)> {
    let mut demoted = Vec::new();
    for (idx, entries) in local_anon_uses.iter_mut().enumerate() {
        let orig = std::mem::take(entries);
        for (scope, is_pub, loc, item_segs) in orig {
            let refused = refused_files[loc.file_idx]
                || match follow_reexport_from_caller(
                    layout,
                    (idx, &scope.inline_mods),
                    &loc,
                    &item_segs,
                    scoped_use_bindings,
                    block_mod_globs,
                    ctx,
                ) {
                    ReexportOutcome::Resolved(floc, _) => refused_files[floc.file_idx],
                    ReexportOutcome::Unresolved => true,
                };
            if refused {
                poison_scopes[idx].insert(scope.clone(), true);
                demoted.push((
                    idx,
                    (scope, is_pub, ExtImportKind::Unknown, ExtPathKey::Refused),
                ));
            } else {
                entries.push((scope, is_pub, loc, item_segs));
            }
        }
    }
    demoted
}

fn propagate_refused_globs(layout: &CargoLayout, state: &mut UsePassState) {
    if state.refused_pub_globs.is_empty() && state.refused_priv_globs.is_empty() {
        return;
    }
    let graph = build_glob_graph(
        layout,
        &state.pub_glob_edges,
        state.local_mod_globs.as_counted_slice(),
    );
    let mut pub_states = vec![BitState::default(); graph.target_mods.len()];
    let mut all_states = vec![BitState::default(); graph.target_mods.len()];
    for (mid, &mid_id) in &graph.target_mods {
        if state.refused_pub_globs.contains_key(mid) {
            pub_states[mid_id].flag = true;
        }
        if state.refused_priv_globs.contains_key(mid) {
            all_states[mid_id].flag = true;
        }
    }
    propagate_two_phase_glob_bits(&graph, &mut pub_states, &mut all_states);
    for (idx, entries) in state.local_mod_globs.iter().enumerate() {
        for (gscope, loc) in entries {
            let Some(&t_id) = graph
                .target_mods
                .get(&(loc.file_idx, loc.inline_mod.clone()))
            else {
                continue;
            };
            let state_bits = if ancestor_is_visible(layout, loc, idx, &gscope.inline_mods) {
                &all_states[t_id]
            } else {
                &pub_states[t_id]
            };
            if state_bits.flag {
                state.external_globs[idx].insert(gscope.clone(), true);
                state.refused_poison_scopes[idx].insert(gscope.clone(), true);
            }
        }
    }
}

fn scope_is_refused_poisoned(
    poison_scopes: CountedSlice<'_, CountedMap<LexicalScope, bool>>,
    file_idx: usize,
    scope: &LexicalScope,
) -> bool {
    let Some(map) = poison_scopes.get(file_idx) else {
        return false;
    };
    if map.is_empty() {
        return false;
    }
    if scope.block_ids.is_empty() {
        return map.contains_key(scope);
    }
    for depth in 0..=scope.block_ids.len() {
        let prefix = LexicalScope {
            inline_mods: scope.inline_mods.clone(),
            block_ids: scope.block_ids.iter().take(depth).copied().collect(),
        };
        if map.contains_key(&prefix) {
            return true;
        }
    }
    false
}

fn group_block_mod_globs(
    local_mod_globs: &CountedVec<CountedVec<(LexicalScope, ModLoc)>>,
) -> CountedVec<CountedMap<LexicalScope, CountedVec<ModLoc>>> {
    CountedVec::from_vec(
        local_mod_globs
            .iter()
            .map(|entries| {
                let mut map: CountedMap<LexicalScope, CountedVec<ModLoc>> = CountedMap::new();
                for (gscope, loc) in entries {
                    map.entry(gscope.clone()).or_default().push(loc.clone());
                }
                map
            })
            .collect(),
    )
}

fn collect_initial_use_state(
    n: usize,
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    refused_files: &[bool],
) -> UsePassState {
    let mut state = UsePassState {
        scoped_use_bindings: CountedVec::from_vec(vec![CountedMap::new(); n]),
        reexports: CountedMap::new(),
        pub_glob_edges: CountedMap::new(),
        glob_seen: HashMap::new(),
        local_mod_globs: CountedVec::from_vec(vec![CountedVec::new(); n]),
        local_glob_seen: vec![HashMap::new(); n],
        pending_enum_globs: vec![Vec::new(); n],
        external_globs: CountedVec::from_vec(vec![CountedMap::new(); n]),
        refused_poison_scopes: CountedVec::from_vec(vec![CountedMap::new(); n]),
        external_named_uses: vec![HashMap::new(); n],
        external_anon_uses: vec![Vec::new(); n],
        local_anon_uses: vec![Vec::new(); n],
        pub_external_glob_mods: HashMap::new(),
        external_glob_prefixes: vec![HashMap::new(); n],
        pub_external_glob_prefixes: HashMap::new(),
        refused_pub_globs: HashMap::new(),
        refused_priv_globs: HashMap::new(),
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
            if register_one_use_fact(
                idx,
                uf,
                layout,
                &empty_ctx,
                refused_files,
                &mut state,
                false,
            ) {
                deferred.push((idx, uf));
            }
        }
    }
    for (idx, uf) in deferred {
        let _ = register_one_use_fact(idx, uf, layout, &empty_ctx, refused_files, &mut state, true);
    }
    state
}

fn build_use_binding_tables(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
) -> UseTables {
    let refused_files: Vec<bool> = results.iter().map(|r| !r.errors.is_empty()).collect();
    let has_refused_files = refused_files.iter().any(|&b| b);
    let mut state = collect_initial_use_state(files.len(), layout, sidecars, &refused_files);

    let block_mod_globs = group_block_mod_globs(&state.local_mod_globs);
    let resolved_reexports = resolve_reexports_map(
        &state.reexports,
        sidecars,
        &state.pub_glob_edges,
        &refused_files,
    );
    let glob_memo = RefCell::new(HashMap::new());
    let (finalized_bindings, enum_globs, demoted_local_anons) = {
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
            block_mod_globs.as_counted_slice(),
            &ctx,
        );
        let finalized_bindings = finalize_scoped_use_bindings(
            layout,
            state.scoped_use_bindings.as_counted_slice(),
            block_mod_globs.as_counted_slice(),
            &ctx,
            &refused_files,
            has_refused_files.then_some(state.refused_poison_scopes.0.as_mut_slice()),
        );
        let pending_enum_globs = std::mem::take(&mut state.pending_enum_globs);
        let enum_globs = resolve_pending_enum_globs(
            layout,
            pending_enum_globs,
            &refused_files,
            finalized_bindings.as_counted_slice(),
            block_mod_globs.as_counted_slice(),
            &ctx,
        );
        let demoted_local_anons = if has_refused_files {
            collect_refused_local_anon_uses(
                layout,
                &mut state.local_anon_uses,
                finalized_bindings.as_counted_slice(),
                block_mod_globs.as_counted_slice(),
                &ctx,
                &refused_files,
                state.refused_poison_scopes.0.as_mut_slice(),
            )
        } else {
            Vec::new()
        };
        (finalized_bindings, enum_globs, demoted_local_anons)
    };
    for (idx, scope, is_pub) in enum_globs.refused {
        mark_refused_glob(idx, &scope, is_pub, &mut state);
    }
    for (idx, entry) in demoted_local_anons {
        state.external_anon_uses[idx].push(entry);
    }
    if has_refused_files {
        propagate_refused_globs(layout, &mut state);
    }
    let (scope_ext_traits, ext_binding_paths) = build_scope_ext_traits(
        layout,
        sidecars,
        &state,
        &resolved_reexports,
        finalized_bindings.as_counted_slice(),
    );

    UseTables {
        scoped_use_bindings: finalized_bindings,
        reexports: resolved_reexports,
        pub_glob_edges: state.pub_glob_edges,
        glob_memo,
        local_mod_globs: state.local_mod_globs,
        block_mod_globs,
        local_enum_globs: enum_globs.resolved,
        external_globs: state.external_globs,
        refused_poison_scopes: state.refused_poison_scopes,
        scope_ext_traits,
        ext_binding_paths,
        local_anon_uses: CountedVec::from_vec(
            state
                .local_anon_uses
                .into_iter()
                .map(CountedVec::from_vec)
                .collect(),
        ),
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
    block_mod_globs: CountedSlice<'_, CountedMap<LexicalScope, CountedVec<ModLoc>>>,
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
                        block_mod_globs,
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
            gctx.block_mod_globs,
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
                gctx.block_mod_globs,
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
        if let Some(targets) = gctx
            .block_mod_globs
            .get(target_loc.file_idx)
            .and_then(|m| m.get(&anc_key))
        {
            for inner_loc in targets {
                if inner_loc == target_loc {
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
    types_with_unknown_inherent_impl: CountedMap<TypeKey, bool>,
    types_with_macro_inherent_impl: CountedMap<TypeKey, bool>,
    trait_methods: CountedMap<(TypeKey, String), usize>,
    trait_all_methods: CountedMap<TypeKey, Vec<TraitMethodInfo>>,
    concrete_trait_impls: CountedMap<(TypeKey, TypeKey), ConcreteTraitImplEntry>,
    trait_has_unkeyed_override: CountedMap<(TypeKey, String), bool>,
    workspace_trait_fn_names: CountedMap<String, bool>,
    scope_ws_trait_methods: ScopeWsTraitTables,
    scope_ws_macro_body_traits: CountedVec<CountedMap<LexicalScope, bool>>,
    macro_body_traits: HashMap<TypeKey, bool>,
    concrete_trait_impl_methods: CountedMap<(TypeKey, String), Vec<TraitImplMethodCandidate>>,
    concrete_trait_macro_impls: CountedMap<TypeKey, Vec<Option<TraitKey>>>,
    concrete_trait_unknown_methods: CountedMap<(TypeKey, String), bool>,
    blanket_trait_impl_methods: CountedMap<String, Vec<TraitImplMethodCandidate>>,
    blanket_trait_macro_impls: Vec<TraitKey>,
    trait_impl_method_overrides: Vec<TraitImplOverrideRecord>,
    type_defs_unique_in_crate: CountedMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: CountedMap<(usize, String), Option<ModLoc>>,
    typed_struct_fields: CountedMap<(TypeKey, String), TypedStructFieldEntry>,
    typed_free_fn_returns: CountedMap<(usize, Vec<String>, String), Option<TypedFnReturn>>,
    typed_method_returns: CountedMap<(TypeKey, String), Option<(usize, TypedFnReturn)>>,
    crate_macro_defs: CountedMap<(usize, String), bool>,
    resolved_type_aliases: CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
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
    if last_name.is_empty() || is_primitive_builtin_type(last_name) {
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
                    gctx.block_mod_globs,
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
                    && !is_builtin_type(last_name)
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
            && !is_primitive_builtin_type(last_name)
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
                                    gctx.block_mod_globs,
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
        || is_primitive_builtin_type(&rec.target_name)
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

fn substitute_raw_type_arg(
    raw: &RawTypeArg,
    params: &[String],
    substs: &[RawTypeArg],
) -> RawTypeArg {
    match raw {
        RawTypeArg::PrimitiveOrStd(_) | RawTypeArg::ConstVal(_) => raw.clone(),
        RawTypeArg::Tuple(elems) => RawTypeArg::Tuple(
            elems
                .iter()
                .map(|e| substitute_raw_type_arg(e, params, substs))
                .collect(),
        ),
        RawTypeArg::Ref { is_mut, inner } => RawTypeArg::Ref {
            is_mut: *is_mut,
            inner: Box::new(substitute_raw_type_arg(inner, params, substs)),
        },
        RawTypeArg::Array { elem, len } => RawTypeArg::Array {
            elem: Box::new(substitute_raw_type_arg(elem, params, substs)),
            len: len.clone(),
        },
        RawTypeArg::Nominal(segs) => {
            if segs.len() == 1
                && let AstPathSeg::Ident {
                    name,
                    has_generics: false,
                    type_args: None,
                } = &segs[0]
                && let Some(pos) = params.iter().position(|p| p == name)
                && let Some(rep) = substs.get(pos)
            {
                return rep.clone();
            }
            let mapped = segs
                .iter()
                .map(|s| match s {
                    AstPathSeg::Ident {
                        name,
                        has_generics,
                        type_args: Some(targs),
                    } => AstPathSeg::Ident {
                        name: name.clone(),
                        has_generics: *has_generics,
                        type_args: Some(
                            targs
                                .iter()
                                .map(|a| substitute_raw_type_arg(a, params, substs))
                                .collect(),
                        ),
                    },
                    other => other.clone(),
                })
                .collect();
            RawTypeArg::Nominal(mapped)
        }
    }
}

fn canonical_ext_nominal_key(segs: &[AstPathSeg]) -> String {
    let slice = match segs {
        [AstPathSeg::ExternRoot, rest @ ..] => rest,
        _ => segs,
    };
    let clean = segs_join_colon(slice);
    match clean.as_str() {
        "String" | "std::string::String" | "alloc::string::String" => {
            "std::string::String".to_owned()
        }
        "Vec" | "std::vec::Vec" | "alloc::vec::Vec" => "std::vec::Vec".to_owned(),
        "Option" | "std::option::Option" | "core::option::Option" => {
            "std::option::Option".to_owned()
        }
        "Result" | "std::result::Result" | "core::result::Result" => {
            "std::result::Result".to_owned()
        }
        "Box" | "std::boxed::Box" | "alloc::boxed::Box" => "std::boxed::Box".to_owned(),
        other => other.to_owned(),
    }
}

fn resolve_nominal_alias_key<'a>(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    segs: &'a [AstPathSeg],
) -> Option<(TypeKey, Option<&'a [RawTypeArg]>)> {
    let tail_args = segs.last().and_then(|s| match s {
        AstPathSeg::Ident { type_args, .. } => type_args.as_deref(),
        _ => None,
    });
    if segs.len() == 1 {
        let name = segs[0].as_str();
        match resolve_ident_in_scope_chain(gctx, file_idx, scope, name, IdentNs::TypeOrMod) {
            ScopedIdentHit::LocalModDef => {
                if active_type_def_kind(&gctx.ctx.sidecars[file_idx], &scope.inline_mods, name)
                    == Some(TypeDefKind::TypeAlias)
                {
                    return Some((
                        (file_idx, scope.inline_mods.clone(), name.to_owned()),
                        tail_args,
                    ));
                }
            }
            ScopedIdentHit::Binding(UseBinding::Item { loc, item_segs }) => {
                if let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    gctx.layout,
                    (file_idx, &scope.inline_mods),
                    &loc,
                    &item_segs,
                    gctx.scoped_use_bindings,
                    gctx.block_mod_globs,
                    gctx.ctx,
                ) && fsegs.len() == 1
                    && active_type_def_kind(
                        &gctx.ctx.sidecars[floc.file_idx],
                        &floc.inline_mod,
                        &fsegs[0],
                    ) == Some(TypeDefKind::TypeAlias)
                {
                    return Some((
                        (floc.file_idx, floc.inline_mod, fsegs[0].clone()),
                        tail_args,
                    ));
                }
            }
            _ => {}
        }
        return None;
    }
    if let Some((loc, tail)) = resolve_qualified_item_segs(gctx, file_idx, scope, segs)
        && tail.len() == 1
        && active_type_def_kind(&gctx.ctx.sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
            == Some(TypeDefKind::TypeAlias)
    {
        return Some(((loc.file_idx, loc.inline_mod, tail[0].clone()), tail_args));
    }
    None
}

#[allow(clippy::too_many_arguments, clippy::too_many_lines)]
fn resolve_raw_type_arg_to_resolved_depth(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw: &RawTypeArg,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
    depth: usize,
) -> Option<ResolvedTypeArg> {
    if depth >= MAX_REEXPORT_HOPS {
        return None;
    }
    match raw {
        RawTypeArg::PrimitiveOrStd(s) => Some(ResolvedTypeArg::PrimitiveOrStd(s.clone())),
        RawTypeArg::ConstVal(s) => Some(ResolvedTypeArg::ConstVal(s.clone())),
        RawTypeArg::Tuple(elems) => {
            let mut out = Vec::with_capacity(elems.len());
            for e in elems {
                out.push(resolve_raw_type_arg_to_resolved_depth(
                    gctx,
                    file_idx,
                    scope,
                    e,
                    unique_types,
                    resolved_aliases,
                    depth + 1,
                )?);
            }
            Some(ResolvedTypeArg::Tuple(out))
        }
        RawTypeArg::Ref { is_mut, inner } => Some(ResolvedTypeArg::Ref {
            is_mut: *is_mut,
            inner: Box::new(resolve_raw_type_arg_to_resolved_depth(
                gctx,
                file_idx,
                scope,
                inner,
                unique_types,
                resolved_aliases,
                depth + 1,
            )?),
        }),
        RawTypeArg::Array { elem, len } => Some(ResolvedTypeArg::Array {
            elem: Box::new(resolve_raw_type_arg_to_resolved_depth(
                gctx,
                file_idx,
                scope,
                elem,
                unique_types,
                resolved_aliases,
                depth + 1,
            )?),
            len: len.clone(),
        }),
        RawTypeArg::Nominal(segs) => {
            let tail_args = segs.last().and_then(|s| match s {
                AstPathSeg::Ident { type_args, .. } => type_args.as_deref(),
                _ => None,
            });
            let resolve_args = |raw_opt: Option<&[RawTypeArg]>| -> Option<Vec<ResolvedTypeArg>> {
                match raw_opt {
                    None => Some(Vec::new()),
                    Some(raws) => resolve_raw_type_args_list_depth(
                        gctx,
                        file_idx,
                        scope,
                        raws,
                        unique_types,
                        resolved_aliases,
                        depth + 1,
                    ),
                }
            };
            if let Some(tkey) =
                resolve_type_segs_to_tkey(gctx, file_idx, scope, segs, unique_types, true)
            {
                let args = resolve_args(tail_args)?;
                return Some(ResolvedTypeArg::Nominal { tk: tkey, args });
            }
            if let Some((alias_tkey, alias_call_args)) =
                resolve_nominal_alias_key(gctx, file_idx, scope, segs)
                && let Some(Some(alias_entry)) = resolved_aliases.get(&alias_tkey)
                && let Some(ref target_raw) = alias_entry.target_raw_arg
            {
                let effective_raw = if alias_entry.type_params.is_empty() {
                    target_raw.clone()
                } else {
                    let call_raw = alias_call_args?;
                    if call_raw.len() != alias_entry.type_params.len() {
                        return None;
                    }
                    substitute_raw_type_arg(target_raw, &alias_entry.type_params, call_raw)
                };
                return resolve_raw_type_arg_to_resolved_depth(
                    gctx,
                    alias_tkey.0,
                    &alias_entry.target_scope,
                    &effective_raw,
                    unique_types,
                    resolved_aliases,
                    depth + 1,
                );
            }
            let resolved_ext = if segs.len() == 1 {
                match resolve_ident_in_scope_chain(
                    gctx,
                    file_idx,
                    scope,
                    segs[0].as_str(),
                    IdentNs::TypeOrMod,
                ) {
                    ScopedIdentHit::Binding(UseBinding::External) => true,
                    ScopedIdentHit::NotFound => !scope_is_glob_or_macro_opaque(
                        gctx.external_globs,
                        gctx.ctx.sidecars,
                        file_idx,
                        scope,
                    ),
                    _ => false,
                }
            } else {
                true
            };
            if resolved_ext {
                let args = resolve_args(tail_args)?;
                let mut key_segs = segs.clone();
                if let Some(AstPathSeg::Ident {
                    has_generics,
                    type_args,
                    ..
                }) = key_segs.last_mut()
                {
                    *has_generics = false;
                    *type_args = None;
                }
                return Some(ResolvedTypeArg::ExtNominal {
                    key: canonical_ext_nominal_key(&key_segs),
                    args,
                });
            }
            None
        }
    }
}

fn resolve_raw_type_arg_to_resolved(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw: &RawTypeArg,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
) -> Option<ResolvedTypeArg> {
    resolve_raw_type_arg_to_resolved_depth(
        gctx,
        file_idx,
        scope,
        raw,
        unique_types,
        resolved_aliases,
        0,
    )
}

fn resolve_raw_type_args_list_depth(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw_args: &[RawTypeArg],
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
    depth: usize,
) -> Option<Vec<ResolvedTypeArg>> {
    let mut out = Vec::with_capacity(raw_args.len());
    for raw in raw_args {
        out.push(resolve_raw_type_arg_to_resolved_depth(
            gctx,
            file_idx,
            scope,
            raw,
            unique_types,
            resolved_aliases,
            depth,
        )?);
    }
    Some(out)
}

fn resolve_raw_type_args_list(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw_args: &[RawTypeArg],
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
    resolved_aliases: &CountedMap<TypeKey, Option<ResolvedAliasEntry>>,
) -> Option<Vec<ResolvedTypeArg>> {
    resolve_raw_type_args_list_depth(
        gctx,
        file_idx,
        scope,
        raw_args,
        unique_types,
        resolved_aliases,
        0,
    )
}

fn inherent_candidates_equiv(a: &InherentCandidate, b: &InherentCandidate) -> bool {
    a.impl_file == b.impl_file
        && a.impl_inline_mod == b.impl_inline_mod
        && a.symbol_owner == b.symbol_owner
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

fn record_inherent_method_bounded(
    map: &mut CountedMap<(TypeKey, String), InherentMethodEntry>,
    key: (TypeKey, String),
    cand: InherentCandidate,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(InherentMethodEntry::UniqueBounded(cand));
        }
        Entry::Occupied(mut o) => {
            if !matches!(o.get(), InherentMethodEntry::UniqueBounded(prev) if inherent_candidates_equiv(prev, &cand))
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
            let mut inner = CountedMap::new();
            inner.insert(args, Some(cand));
            v.insert(InherentMethodEntry::ConcreteMap(inner));
        }
        Entry::Occupied(mut o) => match o.get_mut() {
            InherentMethodEntry::ConcreteMap(inner) => match inner.entry(args) {
                Entry::Vacant(iv) => {
                    iv.insert(Some(cand));
                }
                Entry::Occupied(mut io) => {
                    if !matches!(io.get(), Some(prev) if inherent_candidates_equiv(prev, &cand)) {
                        io.insert(None);
                    }
                }
            },
            InherentMethodEntry::UniqueUnconstrained(_)
            | InherentMethodEntry::UniqueBounded(_)
            | InherentMethodEntry::Ambiguous => {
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
                    && ta.layers == tb.layers
                    && ta.layers_proven == tb.layers_proven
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
                        && prev_ref.layers == tref.layers
                        && prev_ref.layers_proven == tref.layers_proven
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
            reg.workspace_trait_fn_names.insert(m.name.clone(), true);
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
        || is_primitive_builtin_type(&rec.target_name)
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
            && let Some(Some(entry)) = reg.resolved_type_aliases.get(&alias_key)
            && let Some(target_tkey) = entry.target.clone()
        {
            return Some((target_tkey, true));
        }
    }
    if let Some((loc, tail)) =
        resolve_qualified_item_segs(gctx, impl_file, &rec.scope, &rec.target_segs)
        && tail.len() == 1
        && active_type_def_kind(&gctx.ctx.sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
            == Some(TypeDefKind::TypeAlias)
    {
        let alias_key = (loc.file_idx, loc.inline_mod, tail[0].clone());
        if let Some(Some(entry)) = reg.resolved_type_aliases.get(&alias_key)
            && let Some(target_tkey) = entry.target.clone()
        {
            return Some((target_tkey, true));
        }
    }
    None
}

fn resolve_type_alias_key(
    gctx: &GlobLookupCtx<'_>,
    src_file: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
) -> Option<TypeKey> {
    if segs.is_empty() {
        return None;
    }
    let sidecars = gctx.ctx.sidecars;
    if segs.len() == 1 {
        let last_name = segs[0].as_str();
        if last_name.is_empty() || is_primitive_builtin_type(last_name) {
            return None;
        }
        return match resolve_ident_in_scope_chain(
            gctx,
            src_file,
            scope,
            last_name,
            IdentNs::TypeOrMod,
        ) {
            ScopedIdentHit::LocalModDef => {
                (active_type_def_kind(&sidecars[src_file], &scope.inline_mods, last_name)
                    == Some(TypeDefKind::TypeAlias))
                .then(|| (src_file, scope.inline_mods.clone(), last_name.to_owned()))
            }
            ScopedIdentHit::Binding(UseBinding::Item { loc, item_segs }) => {
                if let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    gctx.layout,
                    (src_file, &scope.inline_mods),
                    &loc,
                    &item_segs,
                    gctx.scoped_use_bindings,
                    gctx.block_mod_globs,
                    gctx.ctx,
                ) && fsegs.len() == 1
                    && active_type_def_kind(&sidecars[floc.file_idx], &floc.inline_mod, &fsegs[0])
                        == Some(TypeDefKind::TypeAlias)
                {
                    Some((floc.file_idx, floc.inline_mod, fsegs[0].clone()))
                } else {
                    None
                }
            }
            ScopedIdentHit::Binding(_) | ScopedIdentHit::Blocked | ScopedIdentHit::NotFound => None,
        };
    }
    let (loc, tail) = resolve_qualified_item_segs(gctx, src_file, scope, segs)?;
    if tail.len() == 1
        && active_type_def_kind(&sidecars[loc.file_idx], &loc.inline_mod, &tail[0])
            == Some(TypeDefKind::TypeAlias)
    {
        return Some((loc.file_idx, loc.inline_mod, tail[0].clone()));
    }
    None
}

fn fill_default_raw_args_for_tkey(
    sidecars: CountedSlice<'_, RustFileSidecar>,
    tkey: &TypeKey,
    provided: &[RawTypeArg],
) -> Option<Vec<RawTypeArg>> {
    let decl_arity = sidecars[tkey.0]
        .type_generic_arity
        .get(&(tkey.1.clone(), tkey.2.clone()))
        .copied()
        .unwrap_or(0);
    if provided.len() == decl_arity {
        return Some(provided.to_vec());
    }
    if provided.len() > decl_arity {
        return None;
    }
    let defaults = sidecars[tkey.0]
        .type_generic_defaults
        .get(&(tkey.1.clone(), tkey.2.clone()))?;
    let mut out = provided.to_vec();
    for idx in provided.len()..decl_arity {
        let def = defaults.get(idx)?.as_ref()?;
        out.push(def.clone());
    }
    Some(out)
}

#[allow(clippy::too_many_lines)]
fn register_inherent_impl_record(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    reg: &mut TypeAndMethodRegistries,
) {
    if rec.target_ref_kind != ImplTargetRefKind::Value {
        if let Some((tkey, _)) = resolve_trait_target_tkey_or_alias(gctx, impl_file, rec, reg) {
            reg.types_with_unknown_inherent_impl.insert(tkey, true);
        }
        return;
    }
    let direct_tkey =
        resolve_impl_target_type_key(gctx, impl_file, rec, &reg.type_defs_unique_in_crate);
    let (resolved_tkey, via_alias_entry) = if let Some(tk) = direct_tkey {
        (Some(tk), None)
    } else if rec.target_kind == ImplTargetKind::Allowlisted
        && let Some(ak) = resolve_type_alias_key(gctx, impl_file, &rec.scope, &rec.target_segs)
        && let Some(Some(entry)) = reg.resolved_type_aliases.get(&ak)
        && entry.layers.is_empty()
        && let Some(base_tk) = entry.target.clone()
    {
        (Some(base_tk), Some(entry.clone()))
    } else {
        (None, None)
    };
    if rec.has_macro_body
        && let Some(tkey) = resolved_tkey.clone().or_else(|| {
            resolve_trait_target_tkey_or_alias(gctx, impl_file, rec, reg).map(|(tk, _)| tk)
        })
    {
        reg.types_with_macro_inherent_impl.insert(tkey, true);
    }
    let resolved_form = resolved_tkey.as_ref().map(|tkey| {
        let decl_arity = gctx.ctx.sidecars[tkey.0]
            .type_generic_arity
            .get(&(tkey.1.clone(), tkey.2.clone()))
            .copied()
            .unwrap_or(0);
        if let Some(entry) = via_alias_entry.as_ref() {
            let alias_arity = entry.type_params.len();
            let padded_alias_raw = fill_default_raw_args_for_tkey(
                gctx.ctx.sidecars,
                tkey,
                entry.raw_args.as_deref().unwrap_or(&[]),
            );
            return match &rec.inherent_form {
                InherentImplForm::Unconstrained { arity } if *arity == alias_arity => {
                    if decl_arity == 0 {
                        Some((false, Ok(())))
                    } else if let Some(raw_list) = padded_alias_raw.as_deref() {
                        resolve_raw_type_args_list(
                            gctx,
                            tkey.0,
                            &entry.target_scope,
                            raw_list,
                            &reg.type_defs_unique_in_crate,
                            &reg.resolved_type_aliases,
                        )
                        .map(|args| (false, Err(args)))
                    } else {
                        Some((alias_arity > 0, Ok(())))
                    }
                }
                InherentImplForm::Bounded { arity } if *arity == alias_arity => {
                    Some((true, Ok(())))
                }
                InherentImplForm::Concrete(raw_args) if raw_args.len() == alias_arity => {
                    if let Some(raw_list) = padded_alias_raw.as_deref() {
                        let subst: Vec<RawTypeArg> = raw_list
                            .iter()
                            .map(|r| substitute_raw_type_arg(r, &entry.type_params, raw_args))
                            .collect();
                        resolve_raw_type_args_list(
                            gctx,
                            impl_file,
                            &rec.scope,
                            &subst,
                            &reg.type_defs_unique_in_crate,
                            &reg.resolved_type_aliases,
                        )
                        .or_else(|| {
                            resolve_raw_type_args_list(
                                gctx,
                                tkey.0,
                                &entry.target_scope,
                                &subst,
                                &reg.type_defs_unique_in_crate,
                                &reg.resolved_type_aliases,
                            )
                        })
                        .map(|args| (false, Err(args)))
                    } else {
                        None
                    }
                }
                _ => None,
            };
        }
        match &rec.inherent_form {
            InherentImplForm::Unconstrained { arity } if *arity == decl_arity => {
                Some((false, Ok(())))
            }
            InherentImplForm::Bounded { arity } if *arity == decl_arity => Some((true, Ok(()))),
            InherentImplForm::Concrete(raw_args) => {
                let padded = fill_default_raw_args_for_tkey(gctx.ctx.sidecars, tkey, raw_args)?;
                resolve_raw_type_args_list(
                    gctx,
                    impl_file,
                    &rec.scope,
                    &padded,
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
            symbol_owner: rec.symbol_owner.clone(),
            self_kind: m.self_kind,
            vis: m.vis.clone(),
            is_constrained: form_constrained,
        };
        if let Some(tkey) = resolved_tkey.as_ref() {
            let mkey = (tkey.clone(), m.name.clone());
            match resolved_form.as_ref().and_then(Option::as_ref) {
                Some((true, Ok(()))) => {
                    record_inherent_method_bounded(&mut reg.inherent_methods, mkey, cand);
                }
                Some((false, Ok(()))) => {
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
                    reg.types_with_unknown_inherent_impl
                        .insert(tkey.clone(), true);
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

fn lookup_ext_binding_path(
    ext_binding_paths: CountedSlice<'_, CountedMap<(LexicalScope, String), Vec<String>>>,
    file_idx: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<Vec<String>> {
    let map = ext_binding_paths.get(file_idx)?;
    for depth in (0..=scope.block_ids.len()).rev() {
        let prefix = LexicalScope {
            inline_mods: scope.inline_mods.clone(),
            block_ids: scope.block_ids.iter().take(depth).copied().collect(),
        };
        if let Some(norm) = map.get(&(prefix, name.to_owned())) {
            return Some(norm.clone());
        }
    }
    None
}

fn synthesize_glob_trait_key(prefix: Vec<String>, name: &str) -> Option<TraitKey> {
    let mut raw = prefix;
    raw.push(name.to_owned());
    let norm = normalize_std_ext_path(&raw);
    trait_key_from_norm_ext_path(norm)
}

struct TraitScopeTables<'a> {
    ext_binding_paths: CountedSlice<'a, CountedMap<(LexicalScope, String), Vec<String>>>,
    scope_ext_traits: &'a ScopeExtTraitTables,
    refused_poison_scopes: CountedSlice<'a, CountedMap<LexicalScope, bool>>,
}

fn resolve_single_seg_non_ws_trait_key(
    gctx: &GlobLookupCtx<'_>,
    stables: &TraitScopeTables<'_>,
    impl_file: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<TraitKey> {
    if name.is_empty() {
        return None;
    }
    match resolve_ident_in_scope_chain(gctx, impl_file, scope, name, IdentNs::TypeOrMod) {
        ScopedIdentHit::Binding(UseBinding::External) => {
            lookup_ext_binding_path(stables.ext_binding_paths, impl_file, scope, name)
                .and_then(trait_key_from_norm_ext_path)
        }
        ScopedIdentHit::NotFound => {
            if let Some(pt) = prelude_trait_by_name(name) {
                Some(TraitKey::Prelude(pt))
            } else if !scope_is_refused_poisoned(stables.refused_poison_scopes, impl_file, scope) {
                stables
                    .scope_ext_traits
                    .unique_visible_ext_glob_prefix(impl_file, scope)
                    .and_then(|p| synthesize_glob_trait_key(p, name))
            } else {
                None
            }
        }
        ScopedIdentHit::Blocked => {
            if scope_is_refused_poisoned(stables.refused_poison_scopes, impl_file, scope) {
                return None;
            }
            let sc = &gctx.ctx.sidecars[impl_file];
            let local_def = active_type_def_kind(sc, &scope.inline_mods, name).is_some()
                || sc
                    .duplicate_type_defs
                    .contains_key(&(scope.inline_mods.clone(), name.to_owned()));
            let has_non_ext_use =
                lookup_use_binding(gctx.scoped_use_bindings, impl_file, scope, name)
                    .is_some_and(|b| !matches!(b, UseBinding::External));
            if local_def || has_non_ext_use {
                return None;
            }
            if let Some(pt) = prelude_trait_by_name(name) {
                Some(TraitKey::Prelude(pt))
            } else {
                stables
                    .scope_ext_traits
                    .unique_visible_ext_glob_prefix(impl_file, scope)
                    .and_then(|p| synthesize_glob_trait_key(p, name))
            }
        }
        ScopedIdentHit::LocalModDef | ScopedIdentHit::Binding(_) => None,
    }
}

fn resolve_multi_seg_non_ws_trait_key(
    gctx: &GlobLookupCtx<'_>,
    stables: &TraitScopeTables<'_>,
    impl_file: usize,
    scope: &LexicalScope,
    trait_segs: &[AstPathSeg],
) -> Option<TraitKey> {
    let clean: Vec<&AstPathSeg> = trait_segs
        .iter()
        .filter(|s| !matches!(s, AstPathSeg::ExternRoot))
        .collect();
    let first = *clean.first()?;
    if matches!(
        first,
        AstPathSeg::Crate | AstPathSeg::SelfKw | AstPathSeg::SuperKw
    ) {
        return None;
    }
    let AstPathSeg::Ident {
        name: head,
        has_generics: false,
        ..
    } = first
    else {
        return None;
    };
    let rest: Vec<String> = clean
        .iter()
        .skip(1)
        .map(|s| s.as_str().to_owned())
        .collect();
    if rest.is_empty() {
        return None;
    }
    match resolve_ident_in_scope_chain(gctx, impl_file, scope, head, IdentNs::TypeOrMod) {
        ScopedIdentHit::Binding(UseBinding::External) => {
            let mut full =
                lookup_ext_binding_path(stables.ext_binding_paths, impl_file, scope, head)?;
            full.extend(rest);
            let norm = normalize_std_ext_path(&full);
            trait_key_from_norm_ext_path(norm)
        }
        ScopedIdentHit::LocalModDef | ScopedIdentHit::Binding(_) => None,
        ScopedIdentHit::NotFound | ScopedIdentHit::Blocked => {
            if !is_std_or_prelude_root(head)
                && gctx.layout.file_unit_mods[impl_file]
                    .iter()
                    .any(|(cid, _)| gctx.layout.dep_crate_for_ident(*cid, head).is_some())
            {
                return None;
            }
            let mut raw = vec![head.clone()];
            raw.extend(rest);
            let norm = normalize_std_ext_path(&raw);
            trait_key_from_norm_ext_path(norm)
        }
    }
}

fn resolve_non_ws_trait_segs_key(
    gctx: &GlobLookupCtx<'_>,
    stables: &TraitScopeTables<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    trait_segs: &[AstPathSeg],
) -> Option<TraitKey> {
    if trait_segs.is_empty() {
        return None;
    }
    if trait_segs.len() == 1 {
        resolve_single_seg_non_ws_trait_key(gctx, stables, file_idx, scope, trait_segs[0].as_str())
    } else {
        resolve_multi_seg_non_ws_trait_key(gctx, stables, file_idx, scope, trait_segs)
    }
}

fn resolve_impl_trait_key(
    gctx: &GlobLookupCtx<'_>,
    use_tables: &UseTables,
    impl_file: usize,
    rec: &ImplRecord,
    resolved_trait_tkey: Option<&TypeKey>,
) -> Option<TraitKey> {
    if let Some(tr_tkey) = resolved_trait_tkey {
        return Some(TraitKey::Workspace(tr_tkey.clone()));
    }
    let trait_segs = rec.trait_segs.as_deref()?;
    let stables = TraitScopeTables {
        ext_binding_paths: use_tables.ext_binding_paths.as_counted_slice(),
        scope_ext_traits: &use_tables.scope_ext_traits,
        refused_poison_scopes: use_tables.refused_poison_scopes.as_counted_slice(),
    };
    resolve_non_ws_trait_segs_key(gctx, &stables, impl_file, &rec.scope, trait_segs)
}

fn resolve_method_raw_param_types(
    gctx: &GlobLookupCtx<'_>,
    file_idx: usize,
    scope: &LexicalScope,
    raw_params: Option<&[RawTypeArg]>,
    reg: &TypeAndMethodRegistries,
) -> Option<Vec<Option<ResolvedTypeArg>>> {
    raw_params.map(|params| {
        params
            .iter()
            .map(|raw| {
                resolve_raw_type_arg_to_resolved(
                    gctx,
                    file_idx,
                    scope,
                    raw,
                    &reg.type_defs_unique_in_crate,
                    &reg.resolved_type_aliases,
                )
            })
            .collect()
    })
}

fn push_trait_impl_override_records(
    impl_file: usize,
    rec: &ImplRecord,
    tr_tkey: &TypeKey,
    reg: &mut TypeAndMethodRegistries,
) {
    for m in &rec.methods {
        if reg
            .trait_methods
            .contains_key(&(tr_tkey.clone(), m.name.clone()))
        {
            reg.trait_impl_method_overrides
                .push(TraitImplOverrideRecord {
                    impl_file,
                    symbol_owner: rec.symbol_owner.clone(),
                    method_name: m.name.clone(),
                    range: m.range,
                    trait_file: tr_tkey.0,
                    trait_name: tr_tkey.2.clone(),
                });
        }
    }
}

fn record_blanket_trait_impl(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    trait_key: Option<&TraitKey>,
    reg: &mut TypeAndMethodRegistries,
) {
    let Some(tk) = trait_key else {
        return;
    };
    let tr_tkey_opt = match tk {
        TraitKey::Workspace(tr_tk) => Some(tr_tk),
        _ => None,
    };
    if rec.has_macro_body
        || tr_tkey_opt.is_some_and(|tr_tk| reg.macro_body_traits.contains_key(tr_tk))
    {
        reg.blanket_trait_macro_impls.push(tk.clone());
    }
    let is_unconstrained =
        rec.is_unconstrained_blanket && rec.target_ref_kind == ImplTargetRefKind::Value;
    let mut overridden_names: HashMap<&str, bool> = HashMap::new();
    for m in &rec.methods {
        overridden_names.insert(m.name.as_str(), true);
        let param_types = resolve_method_raw_param_types(
            gctx,
            impl_file,
            &rec.scope,
            m.raw_param_types.as_deref(),
            reg,
        );
        reg.blanket_trait_impl_methods
            .entry(m.name.clone())
            .or_default()
            .push(TraitImplMethodCandidate {
                trait_key: tk.clone(),
                target_file: impl_file,
                target_owner: rec.symbol_owner.clone(),
                self_kind: m.self_kind,
                target_ref_kind: rec.target_ref_kind,
                target_wrapper: None,
                is_unconstrained_blanket: is_unconstrained,
                trait_target_form: TraitImplTargetForm::AnyArgs,
                resolved_target_args: None,
                param_types,
            });
    }
    if let Some(tr_tkey) = tr_tkey_opt
        && !rec.has_macro_body
        && let Some(all_tm) = reg.trait_all_methods.get(tr_tkey).cloned()
    {
        let tr_scope = LexicalScope {
            inline_mods: tr_tkey.1.clone(),
            block_ids: Vec::new(),
        };
        for tm in &all_tm {
            if !tm.has_default_body || overridden_names.contains_key(tm.name.as_str()) {
                continue;
            }
            let param_types = resolve_method_raw_param_types(
                gctx,
                tr_tkey.0,
                &tr_scope,
                tm.raw_param_types.as_deref(),
                reg,
            );
            reg.blanket_trait_impl_methods
                .entry(tm.name.clone())
                .or_default()
                .push(TraitImplMethodCandidate {
                    trait_key: tk.clone(),
                    target_file: tr_tkey.0,
                    target_owner: tr_tkey.2.clone(),
                    self_kind: tm.self_kind,
                    target_ref_kind: rec.target_ref_kind,
                    target_wrapper: None,
                    is_unconstrained_blanket: is_unconstrained,
                    trait_target_form: TraitImplTargetForm::AnyArgs,
                    resolved_target_args: None,
                    param_types,
                });
        }
    }
}

struct ConcreteTargetShapeSpec {
    ref_kind: ImplTargetRefKind,
    wrapper: Option<SurfaceLayer>,
    form: TraitImplTargetForm,
    resolved_args: Option<Vec<ResolvedTypeArg>>,
}

fn resolve_alias_trait_target_spec(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    s_tkey: &TypeKey,
    reg: &TypeAndMethodRegistries,
) -> ConcreteTargetShapeSpec {
    let complex = |ref_kind, wrapper| ConcreteTargetShapeSpec {
        ref_kind,
        wrapper,
        form: TraitImplTargetForm::Complex,
        resolved_args: None,
    };
    let Some(ak) = resolve_type_alias_key(gctx, impl_file, &rec.scope, &rec.target_segs) else {
        return complex(rec.target_ref_kind, rec.target_wrapper);
    };
    let Some(Some(entry)) = reg.resolved_type_aliases.get(&ak) else {
        return complex(rec.target_ref_kind, rec.target_wrapper);
    };
    if !entry.layers_proven {
        return complex(rec.target_ref_kind, rec.target_wrapper);
    }
    let (eff_ref, eff_wrap) =
        if rec.target_ref_kind == ImplTargetRefKind::Value && rec.target_wrapper.is_none() {
            match entry.layers.as_slice() {
                [] => (ImplTargetRefKind::Value, None),
                [SurfaceLayer::SharedRef] => (ImplTargetRefKind::SharedRef, None),
                [SurfaceLayer::MutRef] => (ImplTargetRefKind::MutRef, None),
                [w @ (SurfaceLayer::Box | SurfaceLayer::Rc | SurfaceLayer::Arc)] => {
                    (ImplTargetRefKind::Value, Some(*w))
                }
                _ => return complex(rec.target_ref_kind, rec.target_wrapper),
            }
        } else if entry.layers.is_empty() {
            (rec.target_ref_kind, rec.target_wrapper)
        } else {
            return complex(rec.target_ref_kind, rec.target_wrapper);
        };
    let decl_arity = gctx.ctx.sidecars[s_tkey.0]
        .type_generic_arity
        .get(&(s_tkey.1.clone(), s_tkey.2.clone()))
        .copied()
        .unwrap_or(0);
    if entry.raw_args_missing_explicit {
        return complex(eff_ref, eff_wrap);
    }
    if decl_arity == 0 {
        return ConcreteTargetShapeSpec {
            ref_kind: eff_ref,
            wrapper: eff_wrap,
            form: TraitImplTargetForm::AnyArgs,
            resolved_args: None,
        };
    }
    if matches!(rec.trait_target_form, TraitImplTargetForm::AnyArgs)
        && entry.type_params.is_empty()
        && let Some(raw_args) = entry.raw_args.as_deref()
        && let Some(padded) = fill_default_raw_args_for_tkey(gctx.ctx.sidecars, s_tkey, raw_args)
        && let Some(resolved) = resolve_raw_type_args_list(
            gctx,
            ak.0,
            &entry.target_scope,
            &padded,
            &reg.type_defs_unique_in_crate,
            &reg.resolved_type_aliases,
        )
    {
        return ConcreteTargetShapeSpec {
            ref_kind: eff_ref,
            wrapper: eff_wrap,
            form: TraitImplTargetForm::Concrete(padded),
            resolved_args: Some(resolved),
        };
    }
    complex(eff_ref, eff_wrap)
}

fn resolve_concrete_trait_target_spec(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    s_tkey: &TypeKey,
    via_alias: bool,
    reg: &TypeAndMethodRegistries,
) -> ConcreteTargetShapeSpec {
    if via_alias {
        return resolve_alias_trait_target_spec(gctx, impl_file, rec, s_tkey, reg);
    }
    match &rec.trait_target_form {
        TraitImplTargetForm::AnyArgs => ConcreteTargetShapeSpec {
            ref_kind: rec.target_ref_kind,
            wrapper: rec.target_wrapper,
            form: TraitImplTargetForm::AnyArgs,
            resolved_args: None,
        },
        TraitImplTargetForm::Concrete(raw_args) => {
            if let Some(padded) =
                fill_default_raw_args_for_tkey(gctx.ctx.sidecars, s_tkey, raw_args)
                && let Some(resolved) = resolve_raw_type_args_list(
                    gctx,
                    impl_file,
                    &rec.scope,
                    &padded,
                    &reg.type_defs_unique_in_crate,
                    &reg.resolved_type_aliases,
                )
            {
                ConcreteTargetShapeSpec {
                    ref_kind: rec.target_ref_kind,
                    wrapper: rec.target_wrapper,
                    form: TraitImplTargetForm::Concrete(raw_args.clone()),
                    resolved_args: Some(resolved),
                }
            } else {
                ConcreteTargetShapeSpec {
                    ref_kind: rec.target_ref_kind,
                    wrapper: rec.target_wrapper,
                    form: TraitImplTargetForm::Complex,
                    resolved_args: None,
                }
            }
        }
        TraitImplTargetForm::Complex => ConcreteTargetShapeSpec {
            ref_kind: rec.target_ref_kind,
            wrapper: rec.target_wrapper,
            form: TraitImplTargetForm::Complex,
            resolved_args: None,
        },
    }
}

fn record_concrete_trait_impl_methods(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    s_tkey: &TypeKey,
    via_alias: bool,
    trait_key: Option<&TraitKey>,
    reg: &mut TypeAndMethodRegistries,
) {
    let Some(tk) = trait_key else {
        for m in &rec.methods {
            reg.concrete_trait_unknown_methods
                .insert((s_tkey.clone(), m.name.clone()), true);
        }
        if rec.has_macro_body {
            reg.concrete_trait_macro_impls
                .entry(s_tkey.clone())
                .or_default()
                .push(None);
        }
        return;
    };
    let tr_tkey_opt = match tk {
        TraitKey::Workspace(tr_tk) => Some(tr_tk),
        _ => None,
    };
    if rec.has_macro_body
        || tr_tkey_opt.is_some_and(|tr_tk| reg.macro_body_traits.contains_key(tr_tk))
    {
        reg.concrete_trait_macro_impls
            .entry(s_tkey.clone())
            .or_default()
            .push(Some(tk.clone()));
    }
    let spec = resolve_concrete_trait_target_spec(gctx, impl_file, rec, s_tkey, via_alias, reg);
    let mut overridden_names: HashMap<&str, bool> = HashMap::new();
    for m in &rec.methods {
        overridden_names.insert(m.name.as_str(), true);
        let param_types = resolve_method_raw_param_types(
            gctx,
            impl_file,
            &rec.scope,
            m.raw_param_types.as_deref(),
            reg,
        );
        reg.concrete_trait_impl_methods
            .entry((s_tkey.clone(), m.name.clone()))
            .or_default()
            .push(TraitImplMethodCandidate {
                trait_key: tk.clone(),
                target_file: impl_file,
                target_owner: rec.symbol_owner.clone(),
                self_kind: m.self_kind,
                target_ref_kind: spec.ref_kind,
                target_wrapper: spec.wrapper,
                is_unconstrained_blanket: false,
                trait_target_form: spec.form.clone(),
                resolved_target_args: spec.resolved_args.clone(),
                param_types,
            });
    }
    if let Some(tr_tkey) = tr_tkey_opt
        && !rec.has_macro_body
        && let Some(all_tm) = reg.trait_all_methods.get(tr_tkey).cloned()
    {
        let tr_scope = LexicalScope {
            inline_mods: tr_tkey.1.clone(),
            block_ids: Vec::new(),
        };
        for tm in &all_tm {
            if !tm.has_default_body || overridden_names.contains_key(tm.name.as_str()) {
                continue;
            }
            let param_types = resolve_method_raw_param_types(
                gctx,
                tr_tkey.0,
                &tr_scope,
                tm.raw_param_types.as_deref(),
                reg,
            );
            reg.concrete_trait_impl_methods
                .entry((s_tkey.clone(), tm.name.clone()))
                .or_default()
                .push(TraitImplMethodCandidate {
                    trait_key: tk.clone(),
                    target_file: tr_tkey.0,
                    target_owner: tr_tkey.2.clone(),
                    self_kind: tm.self_kind,
                    target_ref_kind: spec.ref_kind,
                    target_wrapper: spec.wrapper,
                    is_unconstrained_blanket: false,
                    trait_target_form: spec.form.clone(),
                    resolved_target_args: spec.resolved_args.clone(),
                    param_types,
                });
        }
    }
}

fn register_trait_impl_record(
    gctx: &GlobLookupCtx<'_>,
    use_tables: &UseTables,
    impl_file: usize,
    rec: &ImplRecord,
    reg: &mut TypeAndMethodRegistries,
) {
    for m in &rec.methods {
        reg.workspace_trait_fn_names.insert(m.name.clone(), true);
    }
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
    if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
        push_trait_impl_override_records(impl_file, rec, tr_tkey, reg);
    }
    let trait_key = resolve_impl_trait_key(
        gctx,
        use_tables,
        impl_file,
        rec,
        resolved_trait_tkey.as_ref(),
    );
    if rec.target_kind == ImplTargetKind::BlanketTypeParam {
        if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
            for m in &rec.methods {
                reg.trait_has_unkeyed_override
                    .insert((tr_tkey.clone(), m.name.clone()), true);
            }
        }
        record_blanket_trait_impl(gctx, impl_file, rec, trait_key.as_ref(), reg);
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
        } else if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
            for m in &rec.methods {
                reg.trait_has_unkeyed_override
                    .insert((tr_tkey.clone(), m.name.clone()), true);
            }
        }
        record_concrete_trait_impl_methods(
            gctx,
            impl_file,
            rec,
            &s_tkey,
            via_alias,
            trait_key.as_ref(),
            reg,
        );
    } else if let Some(tr_tkey) = resolved_trait_tkey.as_ref() {
        for m in &rec.methods {
            reg.trait_has_unkeyed_override
                .insert((tr_tkey.clone(), m.name.clone()), true);
        }
    }
}

fn register_file_impl_records(
    gctx: &GlobLookupCtx<'_>,
    use_tables: &UseTables,
    impl_file: usize,
    sc: &RustFileSidecar,
    reg: &mut TypeAndMethodRegistries,
) {
    for rec in &sc.impl_records {
        if rec.is_trait_impl {
            register_trait_impl_record(gctx, use_tables, impl_file, rec, reg);
        } else {
            register_inherent_impl_record(gctx, impl_file, rec, reg);
        }
    }
}

fn alias_last_raw_args(segs: &[AstPathSeg]) -> Option<Vec<RawTypeArg>> {
    match segs.last() {
        Some(AstPathSeg::Ident {
            type_args: Some(args),
            ..
        }) => Some(args.clone()),
        _ => None,
    }
}

#[allow(clippy::too_many_lines)]
fn build_resolved_type_aliases(
    gctx: &GlobLookupCtx<'_>,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    unique_types: &CountedMap<(usize, String), Option<TypeKey>>,
) -> CountedMap<TypeKey, Option<ResolvedAliasEntry>> {
    let mut direct_edges: Vec<(TypeKey, usize, AstTypeAliasDef)> = Vec::new();
    let mut resolved: CountedMap<TypeKey, Option<ResolvedAliasEntry>> = CountedMap::new();
    for (idx, sc) in sidecars.iter().enumerate() {
        for def in &sc.type_alias_targets {
            let key = (idx, def.inline_mod.clone(), def.name.clone());
            if sc
                .duplicate_type_defs
                .contains_key(&(def.inline_mod.clone(), def.name.clone()))
            {
                resolved.insert(key, None);
                continue;
            }
            if let Some(ref tref) = def.target {
                let direct_raw_args = match def.raw_arg.as_ref() {
                    Some(RawTypeArg::Nominal(rsegs)) => alias_last_raw_args(rsegs),
                    _ => None,
                }
                .or_else(|| alias_last_raw_args(&tref.segs));
                let tref_has_generics = tref.segs.last().is_some_and(|s| {
                    matches!(
                        s,
                        AstPathSeg::Ident {
                            has_generics: true,
                            ..
                        }
                    )
                });
                if let Some(target_tk) = resolve_owner_type_segs_to_tkey(
                    gctx,
                    idx,
                    &tref.scope,
                    &tref.segs,
                    unique_types,
                    false,
                ) {
                    resolved.insert(
                        key,
                        Some(ResolvedAliasEntry {
                            target: Some(target_tk),
                            layers: tref.layers.clone(),
                            layers_proven: tref.layers_proven,
                            type_params: def.type_params.clone(),
                            raw_args_missing_explicit: tref_has_generics
                                && direct_raw_args.is_none(),
                            raw_args: direct_raw_args,
                            target_raw_arg: def.raw_arg.clone(),
                            target_scope: tref.scope.clone(),
                        }),
                    );
                } else {
                    direct_edges.push((key, idx, def.clone()));
                }
            } else if def.raw_arg.is_some() {
                resolved.insert(
                    key,
                    Some(ResolvedAliasEntry {
                        target: None,
                        layers: Vec::new(),
                        layers_proven: true,
                        type_params: def.type_params.clone(),
                        raw_args: None,
                        raw_args_missing_explicit: false,
                        target_raw_arg: def.raw_arg.clone(),
                        target_scope: def.scope.clone(),
                    }),
                );
            }
        }
    }
    for _ in 0..MAX_REEXPORT_HOPS {
        let mut changed = false;
        for (key, idx, def) in &direct_edges {
            if resolved.contains_key(key) {
                continue;
            }
            let Some(ref tref) = def.target else {
                continue;
            };
            let next_alias_key = resolve_type_alias_key(gctx, *idx, &tref.scope, &tref.segs);
            if let Some(ak) = next_alias_key
                && let Some(Some(next_entry)) = resolved.get(&ak).cloned()
            {
                let outer_args = match def.raw_arg.as_ref() {
                    Some(RawTypeArg::Nominal(rsegs)) => alias_last_raw_args(rsegs),
                    _ => None,
                }
                .or_else(|| alias_last_raw_args(&tref.segs));
                let outer_has_generics = tref.segs.last().is_some_and(|s| {
                    matches!(
                        s,
                        AstPathSeg::Ident {
                            has_generics: true,
                            ..
                        }
                    )
                });
                let substs = outer_args.as_deref().unwrap_or(&[]);
                let mut combined_layers = tref.layers.clone();
                combined_layers.extend(next_entry.layers);
                let combined_raw_args = next_entry.raw_args.as_ref().map(|ra| {
                    ra.iter()
                        .map(|r| substitute_raw_type_arg(r, &next_entry.type_params, substs))
                        .collect()
                });
                let combined_target_raw = next_entry
                    .target_raw_arg
                    .as_ref()
                    .map(|r| substitute_raw_type_arg(r, &next_entry.type_params, substs));
                resolved.insert(
                    key.clone(),
                    Some(ResolvedAliasEntry {
                        target: next_entry.target,
                        layers: combined_layers,
                        layers_proven: tref.layers_proven && next_entry.layers_proven,
                        type_params: def.type_params.clone(),
                        raw_args: combined_raw_args,
                        raw_args_missing_explicit: next_entry.raw_args_missing_explicit
                            || (outer_has_generics && outer_args.is_none()),
                        target_raw_arg: combined_target_raw,
                        target_scope: next_entry.target_scope,
                    }),
                );
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    resolved
}

#[allow(clippy::too_many_lines)]
fn build_type_and_method_registries(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    use_tables: &UseTables,
) -> TypeAndMethodRegistries {
    let mut reg = TypeAndMethodRegistries {
        inherent_methods: CountedMap::new(),
        local_self_methods: CountedMap::new(),
        types_with_unknown_inherent_impl: CountedMap::new(),
        types_with_macro_inherent_impl: CountedMap::new(),
        trait_methods: CountedMap::new(),
        trait_all_methods: CountedMap::new(),
        concrete_trait_impls: CountedMap::new(),
        trait_has_unkeyed_override: CountedMap::new(),
        workspace_trait_fn_names: CountedMap::new(),
        scope_ws_trait_methods: ScopeWsTraitTables::default(),
        scope_ws_macro_body_traits: CountedVec::new(),
        macro_body_traits: HashMap::new(),
        concrete_trait_impl_methods: CountedMap::new(),
        concrete_trait_macro_impls: CountedMap::new(),
        concrete_trait_unknown_methods: CountedMap::new(),
        blanket_trait_impl_methods: CountedMap::new(),
        blanket_trait_macro_impls: Vec::new(),
        trait_impl_method_overrides: Vec::new(),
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
        for mname in sc.macro_trait_fn_names.keys() {
            reg.workspace_trait_fn_names.insert(mname.clone(), true);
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
        block_mod_globs: use_tables.block_mod_globs.as_counted_slice(),
        external_globs: use_tables.external_globs.as_counted_slice(),
    };

    reg.resolved_type_aliases =
        build_resolved_type_aliases(&gctx, sidecars, &reg.type_defs_unique_in_crate);

    let (scope_ws_trait_methods, scope_ws_macro_body_traits, macro_body_traits) =
        build_scope_ws_trait_methods(layout, sidecars, use_tables, &rctx, &reg.trait_all_methods);
    reg.scope_ws_trait_methods = scope_ws_trait_methods;
    reg.scope_ws_macro_body_traits = scope_ws_macro_body_traits;
    reg.macro_body_traits = macro_body_traits;

    for (impl_file, sc) in sidecars.iter().enumerate() {
        register_file_impl_records(&gctx, use_tables, impl_file, sc, &mut reg);
        for ret in &sc.typed_fn_returns {
            if let Some(owner_segs) = ret.owner_segs.as_deref() {
                let target_tkey = resolve_owner_type_segs_to_tkey(
                    &gctx,
                    impl_file,
                    &ret.scope,
                    owner_segs,
                    &reg.type_defs_unique_in_crate,
                    true,
                )
                .or_else(|| {
                    resolve_type_alias_key(&gctx, impl_file, &ret.scope, owner_segs)
                        .and_then(|ak| reg.resolved_type_aliases.get(&ak))
                        .and_then(Option::as_ref)
                        .filter(|e| e.layers.is_empty())
                        .and_then(|e| e.target.clone())
                });
                if let Some(tkey) = target_tkey {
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

    populate_macro_inherent_impl_poisons(layout, sidecars, &mut reg);

    reg
}

fn populate_macro_inherent_impl_poisons(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    reg: &mut TypeAndMethodRegistries,
) {
    let mut macro_impl_defs_by_name: HashMap<String, Vec<&MacroImplDefInfo>> = HashMap::new();
    for sc in sidecars {
        for def in &sc.macro_impl_defs {
            macro_impl_defs_by_name
                .entry(def.name.clone())
                .or_default()
                .push(def);
        }
    }

    let mut crate_macro_idents: HashMap<usize, CountedMap<String, bool>> = HashMap::new();
    let mut crate_opaque: HashMap<usize, bool> = HashMap::new();
    for (idx, sc) in sidecars.iter().enumerate() {
        let mut seen_cids: HashMap<usize, bool> = HashMap::new();
        for &(cid, _) in &layout.file_unit_mods[idx] {
            if seen_cids.insert(cid, true).is_some() {
                continue;
            }
            if sc.has_opaque_impl_macro {
                crate_opaque.insert(cid, true);
            }
            for zname in &sc.zero_arg_item_macros {
                if !macro_impl_defs_by_name.contains_key(zname) {
                    crate_opaque.insert(cid, true);
                }
            }
            let ident_map = crate_macro_idents.entry(cid).or_default();
            for id in sc.macro_invoked_idents.keys() {
                ident_map.insert(id.clone(), true);
            }
            for mname in sc.invoked_item_macro_names.keys() {
                if let Some(defs) = macro_impl_defs_by_name.get(mname) {
                    for def in defs {
                        if def.may_synth_any_type {
                            crate_opaque.insert(cid, true);
                        }
                        for rhs_id in &def.rhs_idents {
                            ident_map.insert(rhs_id.clone(), true);
                        }
                    }
                }
            }
        }
    }

    let mut alias_names_for_tkey: HashMap<TypeKey, Vec<(usize, String)>> = HashMap::new();
    for (ak, entry_opt) in &reg.resolved_type_aliases {
        if let Some(entry) = entry_opt
            && let Some(ref tk) = entry.target
        {
            alias_names_for_tkey
                .entry(tk.clone())
                .or_default()
                .push((ak.0, ak.2.clone()));
        }
    }

    let mut file_cids: Vec<HashMap<usize, bool>> = Vec::with_capacity(sidecars.len());
    for um in &layout.file_unit_mods {
        let mut set = HashMap::new();
        for &(cid, _) in um {
            set.insert(cid, true);
        }
        file_cids.push(set);
    }

    for (idx, sc) in sidecars.iter().enumerate() {
        for (inline_mod, name) in &sc.attr_macro_poisoned_types {
            reg.types_with_macro_inherent_impl
                .insert((idx, inline_mod.clone(), name.clone()), true);
        }
        for ((inline_mod, name), kind) in &sc.type_defs {
            if !matches!(kind, TypeDefKind::Struct | TypeDefKind::Enum) {
                continue;
            }
            let tkey = (idx, inline_mod.clone(), name.clone());
            let mut poison = sc.has_file_opaque_impl_macro;
            for &cid in file_cids[idx].keys() {
                if crate_opaque.contains_key(&cid)
                    || crate_macro_idents
                        .get(&cid)
                        .is_some_and(|m| m.contains_key(name))
                    || alias_names_for_tkey.get(&tkey).is_some_and(|aliases| {
                        crate_macro_idents.get(&cid).is_some_and(|m| {
                            aliases.iter().any(|(a_file, a_name)| {
                                file_cids[*a_file].contains_key(&cid) && m.contains_key(a_name)
                            })
                        })
                    })
                {
                    poison = true;
                    break;
                }
            }
            if poison {
                reg.types_with_macro_inherent_impl.insert(tkey, true);
            }
        }
    }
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

#[derive(PartialEq, Eq, Hash)]
struct OverrideEmitKey {
    impl_file: usize,
    symbol_owner: String,
    method_name: String,
    trait_file: usize,
    trait_name: String,
    start_line: u32,
    start_col: u32,
}

fn emit_trait_impl_method_overrides(
    files: &[String],
    results: &mut [ParseResult],
    reg: &TypeAndMethodRegistries,
    file_cfgs: &[Option<String>],
    file_is_test: &[bool],
) {
    let mut emitted: HashMap<OverrideEmitKey, bool> = HashMap::new();
    for rec in &reg.trait_impl_method_overrides {
        let key = OverrideEmitKey {
            impl_file: rec.impl_file,
            symbol_owner: rec.symbol_owner.clone(),
            method_name: rec.method_name.clone(),
            trait_file: rec.trait_file,
            trait_name: rec.trait_name.clone(),
            start_line: rec.range.start.line,
            start_col: rec.range.start.column,
        };
        if emitted.insert(key, true).is_some() {
            continue;
        }
        let has_method_symbol = results[rec.impl_file].symbols.iter().any(|s| {
            s.symbol_type == SymbolType::Method
                && s.parent_symbol.as_deref() == Some(rec.symbol_owner.as_str())
                && s.name == rec.method_name
        });
        if !has_method_symbol {
            continue;
        }
        let mut rel = Relationship::new(
            format!("{}.{}", rec.symbol_owner, rec.method_name),
            format!("{}.{}", rec.trait_name, rec.method_name),
            RelationshipType::Overrides,
            files[rec.impl_file].clone(),
        );
        rel.target_file = Some(files[rec.trait_file].clone());
        rel.source_range = Some(rec.range);
        let mut ann = Map::new();
        ann.insert("impl_kind".to_owned(), Value::String("trait".to_owned()));
        ann.insert(
            "trait_name".to_owned(),
            Value::String(rec.trait_name.clone()),
        );
        if rec.impl_file != rec.trait_file {
            ann.insert("cross_file".to_owned(), Value::Bool(true));
        }
        if let Some(cfg) = combine_cfg_predicates(
            file_cfgs[rec.impl_file].as_deref(),
            file_cfgs[rec.trait_file].as_deref(),
        ) {
            ann.insert("cfg_gated".to_owned(), Value::Bool(true));
            ann.insert("cfg".to_owned(), Value::String(cfg));
        }
        if file_is_test[rec.impl_file] || file_is_test[rec.trait_file] {
            ann.insert("is_test".to_owned(), Value::Bool(true));
        }
        rel.annotations = ann;
        results[rec.impl_file].relationships.push(rel);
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

fn raw_owner_type_args_with_flag(segs: &[AstPathSeg]) -> (Option<&[RawTypeArg]>, bool) {
    if segs.len() < 2 {
        return (None, false);
    }
    match &segs[segs.len() - 2] {
        AstPathSeg::Ident {
            type_args,
            has_generics,
            ..
        } => (type_args.as_deref(), *has_generics),
        _ => (None, false),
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

type ScopeMacroBodyTraitFlags = CountedVec<CountedMap<LexicalScope, bool>>;

fn merge_ws_methods_into(dst: &mut CountedMap<String, u8>, methods: &[TraitMethodInfo]) {
    for m in methods {
        *dst.entry(m.name.clone()).or_insert(0) |= self_param_kind_mask(m.self_kind);
    }
}

#[allow(clippy::too_many_lines)]
fn build_scope_ws_trait_methods(
    layout: &CargoLayout,
    sidecars: CountedSlice<'_, RustFileSidecar>,
    use_tables: &UseTables,
    rctx: &ReexportCtx<'_>,
    trait_all_methods: &CountedMap<TypeKey, Vec<TraitMethodInfo>>,
) -> (
    ScopeWsTraitTables,
    ScopeMacroBodyTraitFlags,
    HashMap<TypeKey, bool>,
) {
    let n = sidecars.len();
    let mut by_file: Vec<CountedMap<LexicalScope, ScopeWsTraitMethods>> =
        (0..n).map(|_| CountedMap::new()).collect();
    let mut macro_body_out: Vec<CountedMap<LexicalScope, bool>> =
        (0..n).map(|_| CountedMap::new()).collect();

    let mut trait_id_by_key: HashMap<TypeKey, usize> = HashMap::new();
    for tkey in trait_all_methods.keys() {
        let next_id = trait_id_by_key.len();
        trait_id_by_key.entry(tkey.clone()).or_insert(next_id);
    }

    let graph = build_glob_graph(
        layout,
        &use_tables.pub_glob_edges,
        use_tables.local_mod_globs.as_counted_slice(),
    );
    let k = graph.target_mods.len();
    let mut own_pub_traits = vec![CountedMap::<String, u8>::new(); k];
    let mut own_priv_traits = vec![CountedMap::<String, u8>::new(); k];
    let mut trait_has_macro_body: HashMap<TypeKey, bool> = HashMap::new();
    let mut pub_macro_body = vec![false; k];
    let mut priv_macro_body = vec![false; k];
    let mut pub_trait_bits = vec![BitState::default(); k];
    let mut all_trait_bits = vec![BitState::default(); k];

    for (idx, sc) in sidecars.iter().enumerate() {
        for tr in &sc.trait_records {
            let tkey = (idx, tr.inline_mod.clone(), tr.trait_name.clone());
            let scope = LexicalScope {
                inline_mods: tr.inline_mod.clone(),
                block_ids: Vec::new(),
            };
            let tid_opt = trait_id_by_key.get(&tkey).copied();
            if let Some(methods) = trait_all_methods.get(&tkey) {
                let entry = by_file[idx].entry(scope.clone()).or_default();
                merge_ws_methods_into(&mut entry.direct, methods);
                if let Some(tid) = tid_opt {
                    entry.add_direct_trait(tid);
                }
            }
            if tr.has_macro_body {
                trait_has_macro_body.insert(tkey, true);
                macro_body_out[idx].insert(scope, true);
            }
            if let Some(&mid_id) = graph.target_mods.get(&(idx, tr.inline_mod.clone())) {
                if tr.is_private {
                    merge_ws_methods_into(&mut own_priv_traits[mid_id], &tr.methods);
                    if let Some(tid) = tid_opt {
                        all_trait_bits[mid_id].set_bit(tid);
                    }
                    if tr.has_macro_body {
                        priv_macro_body[mid_id] = true;
                    }
                } else {
                    merge_ws_methods_into(&mut own_pub_traits[mid_id], &tr.methods);
                    if let Some(tid) = tid_opt {
                        pub_trait_bits[mid_id].set_bit(tid);
                    }
                    if tr.has_macro_body {
                        pub_macro_body[mid_id] = true;
                    }
                }
            }
        }
    }
    for (&(src_idx, ref inline_mod), reexp_map) in &use_tables.reexports {
        let Some(&mid_id) = graph.target_mods.get(&(src_idx, inline_mod.clone())) else {
            continue;
        };
        for binding in reexp_map.values() {
            if let UseBinding::Item { loc, item_segs } = binding
                && let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    layout,
                    (src_idx, inline_mod),
                    loc,
                    item_segs,
                    use_tables.scoped_use_bindings.as_counted_slice(),
                    use_tables.block_mod_globs.as_counted_slice(),
                    rctx,
                )
                && fsegs.len() == 1
            {
                let tkey = (floc.file_idx, floc.inline_mod, fsegs[0].clone());
                if let Some(methods) = trait_all_methods.get(&tkey) {
                    merge_ws_methods_into(&mut own_pub_traits[mid_id], methods);
                }
                if let Some(&tid) = trait_id_by_key.get(&tkey) {
                    pub_trait_bits[mid_id].set_bit(tid);
                }
                if trait_has_macro_body.contains_key(&tkey) {
                    pub_macro_body[mid_id] = true;
                }
            }
        }
    }
    for idx in 0..n {
        for ((scope, _), binding) in &use_tables.scoped_use_bindings[idx] {
            if let UseBinding::Item { loc, item_segs } = binding
                && let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                    layout,
                    (idx, &scope.inline_mods),
                    loc,
                    item_segs,
                    use_tables.scoped_use_bindings.as_counted_slice(),
                    use_tables.block_mod_globs.as_counted_slice(),
                    rctx,
                )
                && fsegs.len() == 1
            {
                let tkey = (floc.file_idx, floc.inline_mod, fsegs[0].clone());
                let tid_opt = trait_id_by_key.get(&tkey).copied();
                if let Some(methods) = trait_all_methods.get(&tkey) {
                    let entry = by_file[idx].entry(scope.clone()).or_default();
                    merge_ws_methods_into(&mut entry.direct, methods);
                    if let Some(tid) = tid_opt {
                        entry.add_direct_trait(tid);
                    }
                    if scope.block_ids.is_empty()
                        && let Some(&mid_id) =
                            graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                    {
                        merge_ws_methods_into(&mut own_priv_traits[mid_id], methods);
                        if let Some(tid) = tid_opt {
                            all_trait_bits[mid_id].set_bit(tid);
                        }
                    }
                }
                if trait_has_macro_body.contains_key(&tkey) {
                    macro_body_out[idx].insert(scope.clone(), true);
                    if scope.block_ids.is_empty()
                        && let Some(&mid_id) =
                            graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                    {
                        priv_macro_body[mid_id] = true;
                    }
                }
            }
        }
        for (scope, _is_pub, loc, item_segs) in &use_tables.local_anon_uses[idx] {
            if let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_from_caller(
                layout,
                (idx, &scope.inline_mods),
                loc,
                item_segs,
                use_tables.scoped_use_bindings.as_counted_slice(),
                use_tables.block_mod_globs.as_counted_slice(),
                rctx,
            ) && fsegs.len() == 1
            {
                let tkey = (floc.file_idx, floc.inline_mod, fsegs[0].clone());
                let tid_opt = trait_id_by_key.get(&tkey).copied();
                if let Some(methods) = trait_all_methods.get(&tkey) {
                    let entry = by_file[idx].entry(scope.clone()).or_default();
                    merge_ws_methods_into(&mut entry.direct, methods);
                    if let Some(tid) = tid_opt {
                        entry.add_direct_trait(tid);
                    }
                    if scope.block_ids.is_empty()
                        && let Some(&mid_id) =
                            graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                    {
                        merge_ws_methods_into(&mut own_priv_traits[mid_id], methods);
                        if let Some(tid) = tid_opt {
                            all_trait_bits[mid_id].set_bit(tid);
                        }
                    }
                }
                if trait_has_macro_body.contains_key(&tkey) {
                    macro_body_out[idx].insert(scope.clone(), true);
                    if scope.block_ids.is_empty()
                        && let Some(&mid_id) =
                            graph.target_mods.get(&(idx, scope.inline_mods.clone()))
                    {
                        priv_macro_body[mid_id] = true;
                    }
                }
            }
        }
    }

    let mut shared_sets: Vec<CountedMap<String, u8>> = Vec::new();
    let mut pub_states: Vec<BitState> = pub_macro_body
        .into_iter()
        .map(|flag| BitState {
            words: Vec::new(),
            flag,
        })
        .collect();
    let mut all_states: Vec<BitState> = priv_macro_body
        .into_iter()
        .map(|flag| BitState {
            words: Vec::new(),
            flag,
        })
        .collect();
    for (mid_id, (pub_map, priv_map)) in own_pub_traits.into_iter().zip(own_priv_traits).enumerate()
    {
        if !pub_map.is_empty() {
            let sid = shared_sets.len();
            shared_sets.push(pub_map);
            pub_states[mid_id].set_bit(sid);
        }
        if !priv_map.is_empty() {
            let sid = shared_sets.len();
            shared_sets.push(priv_map);
            all_states[mid_id].set_bit(sid);
        }
    }
    propagate_two_phase_glob_bits(&graph, &mut pub_states, &mut all_states);
    propagate_two_phase_glob_bits(&graph, &mut pub_trait_bits, &mut all_trait_bits);

    let mut merged_target_sets: HashMap<(usize, bool), usize> = HashMap::new();
    let mut shared_trait_bits: Vec<BitState> = Vec::new();
    let mut cached_trait_bits: HashMap<(usize, bool), usize> = HashMap::new();
    for idx in 0..n {
        for (gscope, loc) in &use_tables.local_mod_globs[idx] {
            inc_link_work_steps(1);
            let Some(&loc_id) = graph
                .target_mods
                .get(&(loc.file_idx, loc.inline_mod.clone()))
            else {
                continue;
            };
            let is_anc = ancestor_is_visible(layout, loc, idx, &gscope.inline_mods);
            let state_bits = if is_anc {
                &all_states[loc_id]
            } else {
                &pub_states[loc_id]
            };
            if state_bits.flag {
                macro_body_out[idx].insert(gscope.clone(), true);
            }
            if !state_bits.words.is_empty() {
                let bit_count: u32 = state_bits.words.iter().map(|w| w.count_ones()).sum();
                if bit_count == 1 {
                    let entry = by_file[idx].entry(gscope.clone()).or_default();
                    iter_bit_ids(state_bits, |set_id| {
                        entry.add_set(set_id, &shared_sets);
                    });
                } else if bit_count > 1 {
                    let merged_id =
                        if let Some(&cached_id) = merged_target_sets.get(&(loc_id, is_anc)) {
                            cached_id
                        } else {
                            let mut merged = CountedMap::new();
                            iter_bit_ids(state_bits, |set_id| {
                                inc_link_work_steps(1);
                                for (name, &mask) in &shared_sets[set_id] {
                                    *merged.entry(name.clone()).or_insert(0) |= mask;
                                }
                            });
                            let new_id = shared_sets.len();
                            shared_sets.push(merged);
                            merged_target_sets.insert((loc_id, is_anc), new_id);
                            new_id
                        };
                    let entry = by_file[idx].entry(gscope.clone()).or_default();
                    entry.add_set(merged_id, &shared_sets);
                }
            }
            let trait_bits = if is_anc {
                &all_trait_bits[loc_id]
            } else {
                &pub_trait_bits[loc_id]
            };
            if !trait_bits.words.is_empty() {
                let bs_id = if let Some(&cached) = cached_trait_bits.get(&(loc_id, is_anc)) {
                    cached
                } else {
                    let new_id = shared_trait_bits.len();
                    shared_trait_bits.push(trait_bits.clone());
                    cached_trait_bits.insert((loc_id, is_anc), new_id);
                    new_id
                };
                let entry = by_file[idx].entry(gscope.clone()).or_default();
                entry.add_trait_bit_set(bs_id);
            }
        }
    }
    (
        ScopeWsTraitTables {
            shared_sets,
            by_file: CountedVec::from_vec(by_file),
            trait_id_by_key,
            shared_trait_bits,
        },
        CountedVec::from_vec(macro_body_out),
        trait_has_macro_body,
    )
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

fn resolve_owner_args_with_defaults(
    tables: &LinkTables<'_>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    tkey: &TypeKey,
    owner_raw_args: Option<&[RawTypeArg]>,
    owner_has_generics: bool,
) -> Option<Vec<ResolvedTypeArg>> {
    if owner_has_generics && owner_raw_args.is_none() {
        return None;
    }
    let provided = owner_raw_args.unwrap_or(&[]);
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    let mut resolved = Vec::new();
    for raw in provided {
        resolved.push(resolve_raw_type_arg_to_resolved(
            &gctx,
            caller_file,
            caller_scope,
            raw,
            tables.type_defs_unique_in_crate,
            tables.resolved_type_aliases,
        )?);
    }
    let decl_arity = tables.sidecars[tkey.0]
        .type_generic_arity
        .get(&(tkey.1.clone(), tkey.2.clone()))
        .copied()
        .unwrap_or(0);
    if resolved.len() == decl_arity {
        return Some(resolved);
    }
    if resolved.len() > decl_arity {
        return None;
    }
    let defaults = tables.sidecars[tkey.0]
        .type_generic_defaults
        .get(&(tkey.1.clone(), tkey.2.clone()))?;
    let tkey_scope = LexicalScope {
        inline_mods: tkey.1.clone(),
        block_ids: Vec::new(),
    };
    for idx in resolved.len()..decl_arity {
        let def_raw = defaults.get(idx)?.as_ref()?;
        resolved.push(resolve_raw_type_arg_to_resolved(
            &gctx,
            tkey.0,
            &tkey_scope,
            def_raw,
            tables.type_defs_unique_in_crate,
            tables.resolved_type_aliases,
        )?);
    }
    Some(resolved)
}

fn select_inherent_candidate<'a>(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    entry: &'a InherentMethodEntry,
    resolved_args: Option<&[ResolvedTypeArg]>,
) -> Option<&'a InherentCandidate> {
    match entry {
        InherentMethodEntry::Ambiguous => None,
        InherentMethodEntry::UniqueUnconstrained(cand)
        | InherentMethodEntry::UniqueBounded(cand) => Some(cand),
        InherentMethodEntry::ConcreteMap(map) => {
            let decl_arity = tables.sidecars[tkey.0]
                .type_generic_arity
                .get(&(tkey.1.clone(), tkey.2.clone()))
                .copied()
                .unwrap_or(0);
            let args = resolved_args?;
            if args.len() == decl_arity {
                return map.get(args).and_then(Option::as_ref);
            }
            if args.len() < decl_arity
                && let Some(defaults) = tables.sidecars[tkey.0]
                    .type_generic_defaults
                    .get(&(tkey.1.clone(), tkey.2.clone()))
            {
                let mut padded = args.to_vec();
                let ctx = reexport_ctx_from_tables(tables);
                let gctx = glob_ctx_from_tables(tables, &ctx);
                let tkey_scope = LexicalScope {
                    inline_mods: tkey.1.clone(),
                    block_ids: Vec::new(),
                };
                for idx in args.len()..decl_arity {
                    let def_raw = defaults.get(idx)?.as_ref()?;
                    padded.push(resolve_raw_type_arg_to_resolved(
                        &gctx,
                        tkey.0,
                        &tkey_scope,
                        def_raw,
                        tables.type_defs_unique_in_crate,
                        tables.resolved_type_aliases,
                    )?);
                }
                return map.get(&padded).and_then(Option::as_ref);
            }
            None
        }
    }
}

fn may_trait_method_be_visible(
    tables: &LinkTables<'_>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    method: &str,
    mode: TraitCheckMode,
) -> bool {
    if self_mask_can_beat(prelude_trait_method_mask(method), mode) {
        return true;
    }
    let has_ws_method_anywhere = tables.workspace_trait_fn_names.contains_key(method);
    if has_ws_method_anywhere
        && tables.sidecars[caller_file]
            .macro_trait_fn_names
            .contains_key(method)
    {
        return true;
    }
    let ext_traits = &tables.scope_ext_traits.by_file[caller_file];
    let ext_globs = &tables.external_globs[caller_file];
    let opaque_scopes = &tables.sidecars[caller_file].opaque_scopes;

    for depth in (0..=caller_scope.block_ids.len()).rev() {
        inc_link_work_steps(1);
        let s = LexicalScope {
            inline_mods: caller_scope.inline_mods.clone(),
            block_ids: caller_scope.block_ids.iter().take(depth).copied().collect(),
        };
        if let Some(st) = ext_traits.get(&s)
            && (st.has_unknown_ext_trait
                || st
                    .known_methods
                    .iter()
                    .any(|&(m, mask)| m == method && self_mask_can_beat(mask, mode)))
        {
            return true;
        }
        if ext_globs.contains_key(&s) || opaque_scopes.contains_key(&s) {
            return true;
        }
        if has_ws_method_anywhere
            && (self_mask_can_beat(
                tables
                    .scope_ws_trait_methods
                    .method_mask(caller_file, &s, method),
                mode,
            ) || tables.scope_ws_macro_body_traits[caller_file].contains_key(&s))
        {
            return true;
        }
    }
    false
}

fn has_only_optional_smart_ptr(recv_wrappers: &[WrapperKind]) -> bool {
    recv_wrappers.len() <= 1 && recv_wrappers.iter().all(|w| *w == WrapperKind::SmartPtr)
}

#[allow(clippy::too_many_arguments)]
fn is_rule_a_step_zero(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    cand: &InherentCandidate,
    caller_file: usize,
    caller_scope: &LexicalScope,
    recv_layers: &[SurfaceLayer],
    recv_wrappers: &[WrapperKind],
    layers_proven: bool,
) -> bool {
    if !layers_proven
        || cand.is_constrained
        || tables.types_with_unknown_inherent_impl.contains_key(tkey)
        || !is_item_visible(tables.layout, cand, caller_file, &caller_scope.inline_mods)
    {
        return false;
    }
    let smart_ptr_only = has_only_optional_smart_ptr(recv_wrappers);
    match cand.self_kind {
        SelfParamKind::ByValue => recv_layers.is_empty() && recv_wrappers.is_empty(),
        SelfParamKind::SharedRef => recv_layers == [SurfaceLayer::SharedRef],
        SelfParamKind::MutRef => recv_layers == [SurfaceLayer::MutRef],
        SelfParamKind::Arc => recv_layers == [SurfaceLayer::Arc] && smart_ptr_only,
        SelfParamKind::RefArc => recv_layers == [SurfaceLayer::SharedRef, SurfaceLayer::Arc],
        SelfParamKind::Rc => recv_layers == [SurfaceLayer::Rc] && smart_ptr_only,
        SelfParamKind::RefRc => recv_layers == [SurfaceLayer::SharedRef, SurfaceLayer::Rc],
        SelfParamKind::Box => recv_layers == [SurfaceLayer::Box] && smart_ptr_only,
        SelfParamKind::RefBox => recv_layers == [SurfaceLayer::SharedRef, SurfaceLayer::Box],
        SelfParamKind::None | SelfParamKind::Arbitrary => false,
    }
}

fn is_refs_then_smart_ptr(layers: &[SurfaceLayer], ptr: SurfaceLayer) -> bool {
    layers.last() == Some(&ptr)
        && layers
            .iter()
            .take(layers.len().saturating_sub(1))
            .all(|l| matches!(l, SurfaceLayer::SharedRef | SurfaceLayer::MutRef))
}

#[allow(
    clippy::too_many_arguments,
    clippy::too_many_lines,
    clippy::fn_params_excessive_bools
)]
fn layers_compatible_with_inherent_deref(
    recv_layers: &[SurfaceLayer],
    recv_wrappers: &[WrapperKind],
    layers_proven: bool,
    eff_surface: SurfaceRefForm,
    behind_deref: bool,
    can_mut_borrow: bool,
    is_copy: bool,
    self_kind: SelfParamKind,
) -> bool {
    let smart_ptr_only = has_only_optional_smart_ptr(recv_wrappers);
    match self_kind {
        SelfParamKind::Arc => {
            return layers_proven && recv_layers == [SurfaceLayer::Arc] && smart_ptr_only;
        }
        SelfParamKind::Rc => {
            return layers_proven && recv_layers == [SurfaceLayer::Rc] && smart_ptr_only;
        }
        SelfParamKind::Box => {
            return layers_proven && recv_layers == [SurfaceLayer::Box] && smart_ptr_only;
        }
        SelfParamKind::RefArc => {
            return layers_proven && is_refs_then_smart_ptr(recv_layers, SurfaceLayer::Arc);
        }
        SelfParamKind::RefRc => {
            return layers_proven && is_refs_then_smart_ptr(recv_layers, SurfaceLayer::Rc);
        }
        SelfParamKind::RefBox => {
            return layers_proven && is_refs_then_smart_ptr(recv_layers, SurfaceLayer::Box);
        }
        _ => {}
    }
    if !layers_proven {
        return match eff_surface {
            SurfaceRefForm::Value {
                can_mut_borrow: sf_mut,
            } => match self_kind {
                SelfParamKind::ByValue => !behind_deref || is_copy,
                SelfParamKind::SharedRef => true,
                SelfParamKind::MutRef => can_mut_borrow && sf_mut,
                _ => false,
            },
            SurfaceRefForm::SharedRef => match self_kind {
                SelfParamKind::ByValue => is_copy,
                SelfParamKind::SharedRef => true,
                _ => false,
            },
            SurfaceRefForm::MutRef => match self_kind {
                SelfParamKind::ByValue => is_copy && !behind_deref,
                SelfParamKind::SharedRef | SelfParamKind::MutRef => true,
                _ => false,
            },
            SurfaceRefForm::Unknown { pat_is_mut } => match self_kind {
                SelfParamKind::ByValue => is_copy,
                SelfParamKind::SharedRef => true,
                SelfParamKind::MutRef => pat_is_mut == Some(true) || can_mut_borrow,
                _ => false,
            },
        };
    }

    let mut mut_allowed = if recv_layers.is_empty() {
        can_mut_borrow
            || matches!(
                eff_surface,
                SurfaceRefForm::MutRef
                    | SurfaceRefForm::Value {
                        can_mut_borrow: true
                    }
                    | SurfaceRefForm::Unknown {
                        pat_is_mut: Some(true)
                    }
            )
    } else {
        true
    };
    let mut saw_deref = behind_deref;
    for (idx, layer) in recv_layers.iter().enumerate() {
        match layer {
            SurfaceLayer::SharedRef
            | SurfaceLayer::Rc
            | SurfaceLayer::Arc
            | SurfaceLayer::Cow
            | SurfaceLayer::Pin
            | SurfaceLayer::SharedGuard => {
                mut_allowed = false;
                saw_deref = true;
            }
            SurfaceLayer::MutRef | SurfaceLayer::MutGuard => {
                saw_deref = true;
            }
            SurfaceLayer::Box => {
                if idx == 0 && !can_mut_borrow {
                    mut_allowed = false;
                }
                saw_deref = true;
            }
            SurfaceLayer::RawPtr
            | SurfaceLayer::Option
            | SurfaceLayer::Result
            | SurfaceLayer::Lock
            | SurfaceLayer::Cell
            | SurfaceLayer::LockResult => {
                return false;
            }
        }
    }
    match self_kind {
        SelfParamKind::ByValue => !saw_deref || is_copy,
        SelfParamKind::SharedRef => true,
        SelfParamKind::MutRef => mut_allowed,
        _ => false,
    }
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
    recv_layers: &[SurfaceLayer],
    recv_wrappers: &[WrapperKind],
    layers_proven: bool,
    behind_deref: bool,
    can_mut_borrow: bool,
) -> bool {
    if matches!(
        cand.self_kind,
        SelfParamKind::None | SelfParamKind::Arbitrary
    ) || !is_item_visible(tables.layout, cand, caller_file, &caller_scope.inline_mods)
        || tables.types_with_unknown_inherent_impl.contains_key(tkey)
    {
        return false;
    }
    if is_rule_a_step_zero(
        tables,
        tkey,
        cand,
        caller_file,
        caller_scope,
        recv_layers,
        recv_wrappers,
        layers_proven,
    ) {
        return true;
    }
    let smart_ptr_only = has_only_optional_smart_ptr(recv_wrappers);
    let check_mode = if !cand.is_constrained && layers_proven {
        if recv_layers.is_empty() && recv_wrappers.is_empty() {
            match cand.self_kind {
                SelfParamKind::SharedRef => TraitCheckMode::MethodCallStepZeroSharedRef,
                SelfParamKind::MutRef => TraitCheckMode::MethodCallStepZeroMutRef,
                _ => TraitCheckMode::MethodCallAnySelf,
            }
        } else if smart_ptr_only
            && ((cand.self_kind == SelfParamKind::RefArc && recv_layers == [SurfaceLayer::Arc])
                || (cand.self_kind == SelfParamKind::RefRc && recv_layers == [SurfaceLayer::Rc])
                || (cand.self_kind == SelfParamKind::RefBox && recv_layers == [SurfaceLayer::Box]))
        {
            TraitCheckMode::MethodCallStepZeroSharedRef
        } else {
            TraitCheckMode::MethodCallAnySelf
        }
    } else {
        TraitCheckMode::MethodCallAnySelf
    };
    if may_trait_method_be_visible(tables, caller_file, caller_scope, method, check_mode) {
        return false;
    }
    let is_copy = tables.sidecars[tkey.0]
        .copy_types
        .contains_key(&(tkey.1.clone(), tkey.2.clone()));
    layers_compatible_with_inherent_deref(
        recv_layers,
        recv_wrappers,
        layers_proven,
        eff_surface,
        behind_deref,
        can_mut_borrow,
        is_copy,
        cand.self_kind,
    )
}

fn expand_type_alias_target_and_args(
    tables: &LinkTables<'_>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    loc: &ModLoc,
    owner: &str,
    owner_raw_args: Option<&[RawTypeArg]>,
    owner_has_generics: bool,
) -> Option<(TypeKey, Option<Vec<ResolvedTypeArg>>)> {
    let sc = &tables.sidecars[loc.file_idx];
    match active_type_def_kind(sc, &loc.inline_mod, owner) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum | TypeDefKind::Trait) => {
            let tkey = (loc.file_idx, loc.inline_mod.clone(), owner.to_owned());
            let resolved_args = resolve_owner_args_with_defaults(
                tables,
                caller_file,
                caller_scope,
                &tkey,
                owner_raw_args,
                owner_has_generics,
            );
            Some((tkey, resolved_args))
        }
        Some(TypeDefKind::TypeAlias) => {
            let alias_key = (loc.file_idx, loc.inline_mod.clone(), owner.to_owned());
            let entry = tables.resolved_type_aliases.get(&alias_key)?.as_ref()?;
            if !entry.layers.is_empty()
                || entry.raw_args_missing_explicit
                || (owner_has_generics && owner_raw_args.is_none())
            {
                return None;
            }
            let target_tkey = entry.target.clone()?;
            let provided = owner_raw_args.unwrap_or(&[]);
            if provided.len() > entry.type_params.len() {
                return None;
            }
            let ctx = reexport_ctx_from_tables(tables);
            let gctx = glob_ctx_from_tables(tables, &ctx);
            let resolved_args = if let Some(ref alias_raw) = entry.raw_args {
                let mut subst_raw: Vec<RawTypeArg> = Vec::with_capacity(alias_raw.len());
                for r in alias_raw {
                    subst_raw.push(substitute_raw_type_arg(r, &entry.type_params, provided));
                }
                if let Some(padded) =
                    fill_default_raw_args_for_tkey(tables.sidecars, &target_tkey, &subst_raw)
                {
                    resolve_raw_type_args_list(
                        &gctx,
                        caller_file,
                        caller_scope,
                        &padded,
                        tables.type_defs_unique_in_crate,
                        tables.resolved_type_aliases,
                    )
                    .or_else(|| {
                        resolve_raw_type_args_list(
                            &gctx,
                            loc.file_idx,
                            &entry.target_scope,
                            &padded,
                            tables.type_defs_unique_in_crate,
                            tables.resolved_type_aliases,
                        )
                    })
                } else {
                    None
                }
            } else {
                resolve_owner_args_with_defaults(
                    tables,
                    caller_file,
                    caller_scope,
                    &target_tkey,
                    None,
                    false,
                )
            };
            Some((target_tkey, resolved_args))
        }
        None => None,
    }
}

fn resolve_assoc_method_rule_c<'a>(
    tables: &LinkTables<'a>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    target_tkey: &TypeKey,
    member: &str,
    resolved_args: Option<&[ResolvedTypeArg]>,
) -> Option<&'a InherentCandidate> {
    if tables
        .types_with_unknown_inherent_impl
        .contains_key(target_tkey)
    {
        return None;
    }
    let mkey = (target_tkey.clone(), member.to_owned());
    let entry = tables.inherent_methods.get(&mkey)?;
    let cand = select_inherent_candidate(tables, target_tkey, entry, resolved_args)?;
    if !is_item_visible(tables.layout, cand, caller_file, &caller_scope.inline_mods) {
        return None;
    }
    if cand.is_constrained
        && may_trait_method_be_visible(
            tables,
            caller_file,
            caller_scope,
            member,
            TraitCheckMode::PathCall,
        )
    {
        return None;
    }
    Some(cand)
}

struct ScopedCallExtra<'a> {
    reg: &'a TypeAndMethodRegistries,
    call_args: Option<&'a [Option<CallArgTypeFact>]>,
    enclosing_impl_trait: Option<&'a [AstPathSeg]>,
}

struct MethodTraitDispatchCtx<'a> {
    recv_layers: &'a [SurfaceLayer],
    recv_wrappers: &'a [WrapperKind],
    layers_proven: bool,
    eff_surface: SurfaceRefForm,
    behind_deref: bool,
    can_mut_borrow: bool,
    resolved_type_args: Option<&'a [ResolvedTypeArg]>,
    call_args: Option<&'a [Option<CallArgTypeFact>]>,
}

struct TraitImplQueryCtx<'a> {
    caller_file: usize,
    caller_scope: &'a LexicalScope,
    tkey: &'a TypeKey,
    method: &'a str,
    resolved_type_args: Option<&'a [ResolvedTypeArg]>,
    call_args: Option<&'a [Option<CallArgTypeFact>]>,
    enclosing_trait: Option<TraitKey>,
    method_ctx: Option<&'a MethodTraitDispatchCtx<'a>>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum TraitMethodMatch {
    Tier0Wrapper,
    Compatible,
    OuterLayerStdBlocked,
    Incompatible,
}

fn is_std_io_prelude_trait(norm: &[String]) -> bool {
    norm.len() == 3
        && norm[0] == "std"
        && norm[1] == "io"
        && matches!(norm[2].as_str(), "Read" | "Write" | "BufRead" | "Seek")
}

fn resolve_enclosing_impl_trait_key(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    caller_file: usize,
    caller_scope: &LexicalScope,
    segs_opt: Option<&[AstPathSeg]>,
) -> Option<TraitKey> {
    let segs = segs_opt?;
    if segs.is_empty() {
        return None;
    }
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    if let Some(tr_tkey) = resolve_type_segs_to_tkey(
        &gctx,
        caller_file,
        caller_scope,
        segs,
        &reg.type_defs_unique_in_crate,
        true,
    )
    .filter(|tk| {
        active_type_def_kind(&tables.sidecars[tk.0], &tk.1, &tk.2) == Some(TypeDefKind::Trait)
    }) {
        return Some(TraitKey::Workspace(tr_tkey));
    }
    let stables = TraitScopeTables {
        ext_binding_paths: tables.ext_binding_paths,
        scope_ext_traits: tables.scope_ext_traits,
        refused_poison_scopes: tables.refused_poison_scopes,
    };
    resolve_non_ws_trait_segs_key(&gctx, &stables, caller_file, caller_scope, segs)
}

fn is_trait_key_visible_in_scope(
    tables: &LinkTables<'_>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    trait_key: &TraitKey,
    enclosing_trait: Option<&TraitKey>,
) -> bool {
    if enclosing_trait == Some(trait_key) {
        return true;
    }
    match trait_key {
        TraitKey::Prelude(_) => true,
        TraitKey::Workspace(tr_tkey) => {
            tables
                .scope_ws_trait_methods
                .has_visible_ws_trait(caller_file, caller_scope, tr_tkey)
        }
        TraitKey::External {
            norm_path,
            last_name,
            is_std,
        } => tables.scope_ext_traits.has_visible_ext_trait(
            caller_file,
            caller_scope,
            norm_path,
            last_name,
            *is_std,
        ),
    }
}

fn is_non_std_name_visible_in_scope(
    tables: &LinkTables<'_>,
    caller_file: usize,
    caller_scope: &LexicalScope,
    name: &str,
    enclosing_trait: Option<&TraitKey>,
) -> bool {
    if let Some(TraitKey::External {
        is_std: false,
        last_name,
        ..
    }) = enclosing_trait
        && last_name == name
    {
        return true;
    }
    tables
        .scope_ext_traits
        .has_visible_non_std_name(caller_file, caller_scope, name)
}

fn has_visible_derived_std_trait_for_method(
    tables: &LinkTables<'_>,
    qctx: &TraitImplQueryCtx<'_>,
    require_self: bool,
) -> bool {
    let Some(&mask) = tables.sidecars[qctx.tkey.0]
        .derived_std_traits
        .get(&(qctx.tkey.1.clone(), qctx.tkey.2.clone()))
    else {
        return false;
    };
    if mask == 0 {
        return false;
    }
    for spec in derived_std_trait_specs_for_method(qctx.method) {
        if (mask & spec.bit) == 0 || (require_self && spec.self_kind == SelfParamKind::None) {
            continue;
        }
        if let Some(pt) = spec.prelude {
            if is_trait_key_visible_in_scope(
                tables,
                qctx.caller_file,
                qctx.caller_scope,
                &TraitKey::Prelude(pt),
                qctx.enclosing_trait.as_ref(),
            ) {
                return true;
            }
        } else if !spec.std_path.is_empty() {
            let norm: Vec<String> = spec.std_path.iter().map(|s| (*s).to_owned()).collect();
            let last_name = norm.last().cloned().unwrap_or_default();
            let tk = TraitKey::External {
                norm_path: norm,
                last_name,
                is_std: true,
            };
            if is_trait_key_visible_in_scope(
                tables,
                qctx.caller_file,
                qctx.caller_scope,
                &tk,
                qctx.enclosing_trait.as_ref(),
            ) {
                return true;
            }
        } else if let Some(non_std) = spec.non_std_name
            && is_non_std_name_visible_in_scope(
                tables,
                qctx.caller_file,
                qctx.caller_scope,
                non_std,
                qctx.enclosing_trait.as_ref(),
            )
        {
            return true;
        }
    }
    false
}

fn has_blocking_macro_body_impl(tables: &LinkTables<'_>, qctx: &TraitImplQueryCtx<'_>) -> bool {
    if let Some(entries) = tables.concrete_trait_macro_impls.get(qctx.tkey) {
        for tk_opt in entries {
            let Some(tk) = tk_opt else {
                return true;
            };
            if is_trait_key_visible_in_scope(
                tables,
                qctx.caller_file,
                qctx.caller_scope,
                tk,
                qctx.enclosing_trait.as_ref(),
            ) {
                return true;
            }
        }
    }
    tables.blanket_trait_macro_impls.iter().any(|tk| {
        is_trait_key_visible_in_scope(
            tables,
            qctx.caller_file,
            qctx.caller_scope,
            tk,
            qctx.enclosing_trait.as_ref(),
        )
    })
}

fn pad_resolved_args_for_tkey(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    args: &[ResolvedTypeArg],
) -> Option<Vec<ResolvedTypeArg>> {
    let decl_arity = tables.sidecars[tkey.0]
        .type_generic_arity
        .get(&(tkey.1.clone(), tkey.2.clone()))
        .copied()
        .unwrap_or(0);
    if args.len() == decl_arity {
        return Some(args.to_vec());
    }
    if args.len() > decl_arity {
        return None;
    }
    let defaults = tables.sidecars[tkey.0]
        .type_generic_defaults
        .get(&(tkey.1.clone(), tkey.2.clone()))?;
    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    let tkey_scope = LexicalScope {
        inline_mods: tkey.1.clone(),
        block_ids: Vec::new(),
    };
    let mut padded = args.to_vec();
    for idx in args.len()..decl_arity {
        let def_raw = defaults.get(idx)?.as_ref()?;
        padded.push(resolve_raw_type_arg_to_resolved(
            &gctx,
            tkey.0,
            &tkey_scope,
            def_raw,
            tables.type_defs_unique_in_crate,
            tables.resolved_type_aliases,
        )?);
    }
    Some(padded)
}

fn candidate_matches_generic_target(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    cand: &TraitImplMethodCandidate,
    recv_args: Option<&[ResolvedTypeArg]>,
) -> bool {
    match &cand.trait_target_form {
        TraitImplTargetForm::AnyArgs | TraitImplTargetForm::Complex => true,
        TraitImplTargetForm::Concrete(_) => {
            let Some(cand_args) = cand.resolved_target_args.as_deref() else {
                return false;
            };
            let Some(raw_recv_args) = recv_args else {
                return false;
            };
            let Some(padded) = pad_resolved_args_for_tkey(tables, tkey, raw_recv_args) else {
                return false;
            };
            padded.as_slice() == cand_args
        }
    }
}

fn is_outer_layer_std_trait_method(
    tables: &LinkTables<'_>,
    recv_layers: &[SurfaceLayer],
    recv_wrappers: &[WrapperKind],
    trait_key: &TraitKey,
    method: &str,
) -> bool {
    let ref_count = recv_layers
        .iter()
        .filter(|l| matches!(l, SurfaceLayer::SharedRef | SurfaceLayer::MutRef))
        .count();
    let has_deref_wrapper = recv_layers.iter().any(|l| {
        matches!(
            l,
            SurfaceLayer::Box
                | SurfaceLayer::Arc
                | SurfaceLayer::Rc
                | SurfaceLayer::Cow
                | SurfaceLayer::Pin
                | SurfaceLayer::SharedGuard
                | SurfaceLayer::MutGuard
        )
    }) || slice_has(recv_wrappers, &WrapperKind::SmartPtr);
    if ref_count < 2 && !has_deref_wrapper {
        return false;
    }
    match trait_key {
        TraitKey::Prelude(_) => true,
        TraitKey::External { is_std, .. } => *is_std,
        TraitKey::Workspace(tr_tkey) => tables
            .trait_has_unkeyed_override
            .contains_key(&(tr_tkey.clone(), method.to_owned())),
    }
}

fn wrapper_impl_matches_receiver(
    wrapper: SurfaceLayer,
    self_kind: SelfParamKind,
    mctx: &MethodTraitDispatchCtx<'_>,
) -> bool {
    if !mctx.layers_proven {
        return false;
    }
    if mctx.recv_layers == [wrapper] && has_only_optional_smart_ptr(mctx.recv_wrappers) {
        return match self_kind {
            SelfParamKind::ByValue | SelfParamKind::SharedRef => true,
            SelfParamKind::MutRef => mctx.can_mut_borrow,
            _ => false,
        };
    }
    if mctx.recv_layers.len() >= 2 && is_refs_then_smart_ptr(mctx.recv_layers, wrapper) {
        return match self_kind {
            SelfParamKind::SharedRef => true,
            SelfParamKind::MutRef => mctx
                .recv_layers
                .iter()
                .take(mctx.recv_layers.len() - 1)
                .all(|l| *l == SurfaceLayer::MutRef),
            _ => false,
        };
    }
    false
}

fn ref_impl_matches_receiver(
    target_ref: ImplTargetRefKind,
    self_kind: SelfParamKind,
    mctx: &MethodTraitDispatchCtx<'_>,
) -> bool {
    if !mctx.layers_proven {
        return false;
    }
    match target_ref {
        ImplTargetRefKind::SharedRef => {
            matches!(self_kind, SelfParamKind::ByValue | SelfParamKind::SharedRef)
                && (mctx.recv_layers == [SurfaceLayer::SharedRef] || mctx.recv_layers.is_empty())
        }
        ImplTargetRefKind::MutRef => {
            matches!(
                self_kind,
                SelfParamKind::ByValue | SelfParamKind::SharedRef | SelfParamKind::MutRef
            ) && (mctx.recv_layers == [SurfaceLayer::MutRef]
                || (mctx.recv_layers.is_empty() && mctx.can_mut_borrow))
        }
        _ => false,
    }
}

fn trait_impl_method_match(
    tables: &LinkTables<'_>,
    tkey: &TypeKey,
    method: &str,
    cand: &TraitImplMethodCandidate,
    mctx: &MethodTraitDispatchCtx<'_>,
) -> TraitMethodMatch {
    if matches!(
        cand.self_kind,
        SelfParamKind::None | SelfParamKind::Arbitrary
    ) {
        return TraitMethodMatch::Incompatible;
    }
    if let Some(wrapper) = cand.target_wrapper {
        return if wrapper_impl_matches_receiver(wrapper, cand.self_kind, mctx) {
            TraitMethodMatch::Tier0Wrapper
        } else {
            TraitMethodMatch::Incompatible
        };
    }
    if matches!(
        cand.target_ref_kind,
        ImplTargetRefKind::SharedRef | ImplTargetRefKind::MutRef
    ) {
        return if ref_impl_matches_receiver(cand.target_ref_kind, cand.self_kind, mctx) {
            TraitMethodMatch::Compatible
        } else {
            TraitMethodMatch::Incompatible
        };
    }
    if is_outer_layer_std_trait_method(
        tables,
        mctx.recv_layers,
        mctx.recv_wrappers,
        &cand.trait_key,
        method,
    ) {
        return TraitMethodMatch::OuterLayerStdBlocked;
    }
    let is_copy = tables.sidecars[tkey.0]
        .copy_types
        .contains_key(&(tkey.1.clone(), tkey.2.clone()));
    if layers_compatible_with_inherent_deref(
        mctx.recv_layers,
        mctx.recv_wrappers,
        mctx.layers_proven,
        mctx.eff_surface,
        mctx.behind_deref,
        mctx.can_mut_borrow,
        is_copy,
        cand.self_kind,
    ) {
        TraitMethodMatch::Compatible
    } else {
        TraitMethodMatch::Incompatible
    }
}

fn resolve_call_arg_type(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    caller_file: usize,
    caller_scope: &LexicalScope,
    arg: &CallArgTypeFact,
) -> Option<ResolvedTypeArg> {
    match arg {
        CallArgTypeFact::Literal("&str") => Some(ResolvedTypeArg::Ref {
            is_mut: false,
            inner: Box::new(ResolvedTypeArg::PrimitiveOrStd("str".to_owned())),
        }),
        CallArgTypeFact::Literal(prim) => Some(ResolvedTypeArg::PrimitiveOrStd((*prim).to_owned())),
        CallArgTypeFact::Raw { scope, raw } => {
            let ctx = reexport_ctx_from_tables(tables);
            let gctx = glob_ctx_from_tables(tables, &ctx);
            resolve_raw_type_arg_to_resolved(
                &gctx,
                caller_file,
                scope,
                raw,
                tables.type_defs_unique_in_crate,
                tables.resolved_type_aliases,
            )
        }
        CallArgTypeFact::Expr(mrf) => {
            let rr = resolve_method_receiver_fact(tables, reg, caller_file, caller_scope, mrf, 0);
            if !rr.layers_proven
                || !rr.wrappers.is_empty()
                || !rr
                    .layers
                    .iter()
                    .all(|l| matches!(l, SurfaceLayer::SharedRef | SurfaceLayer::MutRef))
            {
                return None;
            }
            let ReceiverResolution::Known(tk) = rr.res else {
                return None;
            };
            let mut ty = ResolvedTypeArg::Nominal {
                tk,
                args: rr.resolved_type_args.unwrap_or_default(),
            };
            for layer in rr.layers.iter().rev() {
                let is_mut = matches!(layer, SurfaceLayer::MutRef);
                ty = ResolvedTypeArg::Ref {
                    is_mut,
                    inner: Box::new(ty),
                };
            }
            Some(ty)
        }
    }
}

fn is_canonical_std_ext_key(key: &str) -> bool {
    matches!(
        key,
        "std::string::String"
            | "std::vec::Vec"
            | "std::option::Option"
            | "std::result::Result"
            | "std::boxed::Box"
    )
}

fn arg_definitely_incompatible_with_param(arg: &ResolvedTypeArg, param: &ResolvedTypeArg) -> bool {
    match (arg, param) {
        (
            ResolvedTypeArg::Nominal { tk: ta, args: aa },
            ResolvedTypeArg::Nominal { tk: tb, args: ab },
        ) => {
            ta != tb
                || (!aa.is_empty()
                    && aa.len() == ab.len()
                    && aa
                        .iter()
                        .zip(ab.iter())
                        .any(|(xa, xb)| arg_definitely_incompatible_with_param(xa, xb)))
        }
        (
            ResolvedTypeArg::Nominal { .. },
            ResolvedTypeArg::Ref { .. }
            | ResolvedTypeArg::PrimitiveOrStd(_)
            | ResolvedTypeArg::Tuple(_)
            | ResolvedTypeArg::Array { .. }
            | ResolvedTypeArg::ExtNominal { .. },
        )
        | (
            ResolvedTypeArg::Ref { .. },
            ResolvedTypeArg::Nominal { .. }
            | ResolvedTypeArg::PrimitiveOrStd(_)
            | ResolvedTypeArg::Tuple(_)
            | ResolvedTypeArg::Array { .. }
            | ResolvedTypeArg::ExtNominal { .. },
        )
        | (
            ResolvedTypeArg::PrimitiveOrStd(_),
            ResolvedTypeArg::Nominal { .. }
            | ResolvedTypeArg::Ref { .. }
            | ResolvedTypeArg::Tuple(_)
            | ResolvedTypeArg::Array { .. }
            | ResolvedTypeArg::ExtNominal { .. },
        )
        | (
            ResolvedTypeArg::Tuple(_) | ResolvedTypeArg::Array { .. },
            ResolvedTypeArg::Nominal { .. }
            | ResolvedTypeArg::Ref { .. }
            | ResolvedTypeArg::PrimitiveOrStd(_),
        ) => true,
        (
            ResolvedTypeArg::Ref {
                is_mut: arg_mut,
                inner: arg_in,
            },
            ResolvedTypeArg::Ref {
                is_mut: param_mut,
                inner: param_in,
            },
        ) => {
            (!*arg_mut && *param_mut)
                || (matches!(arg_in.as_ref(), ResolvedTypeArg::PrimitiveOrStd(s) if s == "str")
                    && matches!(param_in.as_ref(), ResolvedTypeArg::Nominal { .. }))
        }
        (ResolvedTypeArg::PrimitiveOrStd(a), ResolvedTypeArg::PrimitiveOrStd(b)) => a != b,
        (
            ResolvedTypeArg::ExtNominal { key: ka, .. },
            ResolvedTypeArg::ExtNominal { key: kb, .. },
        ) => is_canonical_std_ext_key(ka) && is_canonical_std_ext_key(kb) && ka != kb,
        (
            ResolvedTypeArg::ExtNominal { key, .. },
            ResolvedTypeArg::Nominal { .. }
            | ResolvedTypeArg::PrimitiveOrStd(_)
            | ResolvedTypeArg::Tuple(_)
            | ResolvedTypeArg::Array { .. }
            | ResolvedTypeArg::Ref { .. },
        )
        | (
            ResolvedTypeArg::Tuple(_) | ResolvedTypeArg::Array { .. },
            ResolvedTypeArg::ExtNominal { key, .. },
        ) => is_canonical_std_ext_key(key),
        _ => false,
    }
}

fn disambiguate_by_call_args<'a>(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    qctx: &TraitImplQueryCtx<'_>,
    cands: Vec<&'a TraitImplMethodCandidate>,
) -> Vec<&'a TraitImplMethodCandidate> {
    let Some(call_args) = qctx.call_args else {
        return cands;
    };
    let resolved_args: Vec<Option<ResolvedTypeArg>> = call_args
        .iter()
        .map(|opt| {
            opt.as_ref().and_then(|a| {
                resolve_call_arg_type(tables, reg, qctx.caller_file, qctx.caller_scope, a)
            })
        })
        .collect();
    cands
        .into_iter()
        .filter(|cand| {
            let Some(params) = cand.param_types.as_deref() else {
                return true;
            };
            let skip_self =
                usize::from(qctx.method_ctx.is_none() && cand.self_kind != SelfParamKind::None);
            if skip_self > resolved_args.len() {
                return false;
            }
            if resolved_args.len() - skip_self != params.len() {
                return false;
            }
            !resolved_args
                .iter()
                .skip(skip_self)
                .zip(params.iter())
                .any(|(a, p)| {
                    a.as_ref()
                        .zip(p.as_ref())
                        .is_some_and(|(ra, rp)| arg_definitely_incompatible_with_param(ra, rp))
                })
        })
        .collect()
}

fn conversion_arg_matches_param(
    tables: &LinkTables<'_>,
    arg: &ResolvedTypeArg,
    param: &ResolvedTypeArg,
) -> bool {
    match (arg, param) {
        (
            ResolvedTypeArg::Nominal { tk: ta, args: aa },
            ResolvedTypeArg::Nominal { tk: tb, args: ab },
        ) => {
            if ta != tb || aa.len() != ab.len() {
                return false;
            }
            let decl_arity = tables.sidecars[ta.0]
                .type_generic_arity
                .get(&(ta.1.clone(), ta.2.clone()))
                .copied()
                .unwrap_or(0);
            if decl_arity > 0 && aa.len() != decl_arity {
                return false;
            }
            aa.iter()
                .zip(ab.iter())
                .all(|(xa, xb)| conversion_arg_matches_param(tables, xa, xb))
        }
        (ResolvedTypeArg::PrimitiveOrStd(a), ResolvedTypeArg::PrimitiveOrStd(b)) => {
            a == b && a != "!"
        }
        (
            ResolvedTypeArg::Ref {
                is_mut: am,
                inner: ai,
            },
            ResolvedTypeArg::Ref {
                is_mut: pm,
                inner: pi,
            },
        ) => am == pm && conversion_arg_matches_param(tables, ai, pi),
        (ResolvedTypeArg::Tuple(aa), ResolvedTypeArg::Tuple(ab)) => {
            aa.len() == ab.len()
                && aa
                    .iter()
                    .zip(ab.iter())
                    .all(|(xa, xb)| conversion_arg_matches_param(tables, xa, xb))
        }
        (
            ResolvedTypeArg::Array { elem: ea, len: la },
            ResolvedTypeArg::Array { elem: eb, len: lb },
        ) => la == lb && conversion_arg_matches_param(tables, ea, eb),
        (
            ResolvedTypeArg::ExtNominal { key: ka, args: aa },
            ResolvedTypeArg::ExtNominal { key: kb, args: ab },
        ) => {
            is_canonical_std_ext_key(ka)
                && ka == kb
                && aa.len() == ab.len()
                && aa
                    .iter()
                    .zip(ab.iter())
                    .all(|(xa, xb)| conversion_arg_matches_param(tables, xa, xb))
        }
        _ => false,
    }
}

fn passes_conversion_trait_guard(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    qctx: &TraitImplQueryCtx<'_>,
    cand: &TraitImplMethodCandidate,
) -> bool {
    match (&cand.trait_key, qctx.method) {
        (TraitKey::Prelude(PreludeTrait::Into), "into")
        | (TraitKey::Prelude(PreludeTrait::TryInto), "try_into") => false,
        (TraitKey::Prelude(PreludeTrait::From), "from")
        | (TraitKey::Prelude(PreludeTrait::TryFrom), "try_from") => {
            let skip_self =
                usize::from(qctx.method_ctx.is_none() && cand.self_kind != SelfParamKind::None);
            if skip_self != 0 {
                return false;
            }
            let Some(args) = qctx.call_args else {
                return false;
            };
            if args.len() != 1 {
                return false;
            }
            let Some(arg_fact) = args[0].as_ref() else {
                return false;
            };
            let Some(arg_ty) =
                resolve_call_arg_type(tables, reg, qctx.caller_file, qctx.caller_scope, arg_fact)
            else {
                return false;
            };
            let Some([Some(param_ty)]) = cand.param_types.as_deref() else {
                return false;
            };
            conversion_arg_matches_param(tables, &arg_ty, param_ty)
        }
        _ => true,
    }
}

fn trait_impl_preconditions_ok(tables: &LinkTables<'_>, qctx: &TraitImplQueryCtx<'_>) -> bool {
    let mkey = (qctx.tkey.clone(), qctx.method.to_owned());
    if tables
        .types_with_unknown_inherent_impl
        .contains_key(qctx.tkey)
        || tables
            .types_with_macro_inherent_impl
            .contains_key(qctx.tkey)
        || tables.inherent_methods.contains_key(&mkey)
        || scope_is_refused_poisoned(
            tables.refused_poison_scopes,
            qctx.caller_file,
            qctx.caller_scope,
        )
        || tables.concrete_trait_unknown_methods.contains_key(&mkey)
        || has_blocking_macro_body_impl(tables, qctx)
    {
        return false;
    }
    !has_visible_derived_std_trait_for_method(tables, qctx, qctx.method_ctx.is_some())
}

fn collect_matching_trait_impl_cands<'a>(
    tables: &'a LinkTables<'a>,
    qctx: &TraitImplQueryCtx<'_>,
) -> Option<Vec<&'a TraitImplMethodCandidate>> {
    let mkey = (qctx.tkey.clone(), qctx.method.to_owned());
    let mut tier0_wrappers: Vec<&'a TraitImplMethodCandidate> = Vec::new();
    let mut compatible: Vec<&'a TraitImplMethodCandidate> = Vec::new();
    let mut blocked_outer_std = false;

    let mut visit_cand = |cand: &'a TraitImplMethodCandidate, is_blanket: bool| {
        if !is_trait_key_visible_in_scope(
            tables,
            qctx.caller_file,
            qctx.caller_scope,
            &cand.trait_key,
            qctx.enclosing_trait.as_ref(),
        ) {
            return;
        }
        if !is_blanket
            && !candidate_matches_generic_target(tables, qctx.tkey, cand, qctx.resolved_type_args)
        {
            return;
        }
        if let Some(mctx) = qctx.method_ctx {
            match trait_impl_method_match(tables, qctx.tkey, qctx.method, cand, mctx) {
                TraitMethodMatch::Tier0Wrapper => tier0_wrappers.push(cand),
                TraitMethodMatch::Compatible => compatible.push(cand),
                TraitMethodMatch::OuterLayerStdBlocked => blocked_outer_std = true,
                TraitMethodMatch::Incompatible => {}
            }
        } else if cand.target_ref_kind == ImplTargetRefKind::Value && cand.target_wrapper.is_none()
        {
            compatible.push(cand);
        }
    };

    if let Some(list) = tables.concrete_trait_impl_methods.get(&mkey) {
        for cand in list {
            visit_cand(cand, false);
        }
    }
    if let Some(list) = tables.blanket_trait_impl_methods.get(qctx.method) {
        for cand in list {
            visit_cand(cand, true);
        }
    }
    if !tier0_wrappers.is_empty() {
        Some(tier0_wrappers)
    } else if blocked_outer_std {
        None
    } else {
        Some(compatible)
    }
}

fn select_trait_impl_candidate_core(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    qctx: &TraitImplQueryCtx<'_>,
) -> Option<(usize, String)> {
    if !trait_impl_preconditions_ok(tables, qctx) {
        return None;
    }
    let mut cands = collect_matching_trait_impl_cands(tables, qctx)?;
    if cands.is_empty() {
        return None;
    }
    cands = disambiguate_by_call_args(tables, reg, qctx, cands);
    if cands.len() != 1 {
        return None;
    }
    let chosen = cands[0];
    if matches!(chosen.trait_target_form, TraitImplTargetForm::Complex) {
        return None;
    }
    let is_from_blanket = tables
        .blanket_trait_impl_methods
        .get(qctx.method)
        .is_some_and(|list| list.iter().any(|c| std::ptr::eq(c, chosen)));
    if is_from_blanket && !chosen.is_unconstrained_blanket {
        return None;
    }
    if !passes_conversion_trait_guard(tables, reg, qctx, chosen) {
        return None;
    }
    Some((chosen.target_file, chosen.target_owner.clone()))
}

fn select_trait_impl_path_candidate(
    tables: &LinkTables<'_>,
    extra: &ScopedCallExtra<'_>,
    caller: (usize, &LexicalScope),
    tkey: &TypeKey,
    method: &str,
    resolved_args: Option<&[ResolvedTypeArg]>,
) -> Option<(usize, String)> {
    let enclosing_trait = resolve_enclosing_impl_trait_key(
        tables,
        extra.reg,
        caller.0,
        caller.1,
        extra.enclosing_impl_trait,
    );
    let qctx = TraitImplQueryCtx {
        caller_file: caller.0,
        caller_scope: caller.1,
        tkey,
        method,
        resolved_type_args: resolved_args,
        call_args: extra.call_args,
        enclosing_trait,
        method_ctx: None,
    };
    select_trait_impl_candidate_core(tables, extra.reg, &qctx)
}

fn select_trait_impl_method_candidate(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    caller_file: usize,
    caller_scope: &LexicalScope,
    tkey: &TypeKey,
    method: &str,
    mctx: &MethodTraitDispatchCtx<'_>,
) -> Option<(usize, String)> {
    let qctx = TraitImplQueryCtx {
        caller_file,
        caller_scope,
        tkey,
        method,
        resolved_type_args: mctx.resolved_type_args,
        call_args: mctx.call_args,
        enclosing_trait: None,
        method_ctx: Some(mctx),
    };
    select_trait_impl_candidate_core(tables, reg, &qctx)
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
    owner_has_generics: bool,
    module_path: Option<&str>,
    extra: &ScopedCallExtra<'_>,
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

    let (tkey, resolved_args) = expand_type_alias_target_and_args(
        tables,
        caller.0,
        caller.1,
        loc,
        owner,
        owner_raw_args,
        owner_has_generics,
    )?;
    let target_sc = &tables.sidecars[tkey.0];
    if target_sc.scoped_enum_variants.contains_key(&(
        tkey.1.clone(),
        tkey.2.clone(),
        member.to_owned(),
    )) {
        if rel.relationship_type == RelationshipType::Calls {
            rel.annotations
                .insert("is_constructor".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("variant_of".to_owned(), Value::String(tkey.2.clone()));
            if !is_builtin_type(&tkey.2) {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(tkey.2.clone()));
            }
        }
        rel.target_symbol = format!("{}.{member}", tkey.2);
        set_module_path_ann(rel, module_path);
        return Some(tkey.0);
    }

    match active_type_def_kind(target_sc, &tkey.1, &tkey.2) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel.relationship_type == RelationshipType::Calls {
                let (target_file, target_owner) = if let Some(cand) = resolve_assoc_method_rule_c(
                    tables,
                    caller.0,
                    caller.1,
                    &tkey,
                    member,
                    resolved_args.as_deref(),
                ) {
                    (cand.impl_file, cand.symbol_owner.clone())
                } else {
                    select_trait_impl_path_candidate(
                        tables,
                        extra,
                        caller,
                        &tkey,
                        member,
                        resolved_args.as_deref(),
                    )?
                };
                rel.target_symbol = format!("{target_owner}.{member}");
                set_module_path_ann(rel, module_path);
                if !is_builtin_type(&tkey.2) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(tkey.2));
                }
                Some(target_file)
            } else {
                rel.target_symbol = format!("{}.{member}", tkey.2);
                set_module_path_ann(rel, module_path);
                Some(tkey.0)
            }
        }
        Some(TypeDefKind::Trait) => {
            let tr_key = (tkey, member.to_owned());
            let &tr_file = tables.trait_methods.get(&tr_key)?;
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
    owner_has_generics: bool,
    module_path: Option<&str>,
    extra: &ScopedCallExtra<'_>,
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
            owner_has_generics,
            module_path,
            extra,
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
            Some(ValueDefKind::ConstOrStatic) | None => None,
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
                            gctx.block_mod_globs,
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
                            gctx.block_mod_globs,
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
        gctx.block_mod_globs,
        gctx.ctx,
    ) {
        ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
        ReexportOutcome::Unresolved => None,
    }
}

fn dispatch_use_binding_for_rel(
    tables: &LinkTables<'_>,
    caller: (usize, &LexicalScope),
    target_info: (&UseBinding, &[AstPathSeg], bool),
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
    extra: &ScopedCallExtra<'_>,
) -> Option<usize> {
    let (binding, segs, has_generics) = target_info;
    let caller_inline = (caller.0, caller.1.inline_mods.as_slice());
    let (owner_args, owner_has_generics) = raw_owner_type_args_with_flag(segs);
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
                tables.block_mod_globs,
                ctx,
            ) {
                ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                    tables,
                    caller,
                    rel,
                    &final_loc,
                    &final_tail,
                    owner_args,
                    owner_has_generics,
                    (!label.is_empty()).then_some(label.as_str()),
                    extra,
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
                tables.block_mod_globs,
                ctx,
            ) {
                ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                    tables,
                    caller,
                    rel,
                    &final_loc,
                    &final_tail,
                    owner_args,
                    owner_has_generics,
                    None,
                    extra,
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

#[allow(clippy::too_many_lines)]
fn try_resolve_self_assoc_rel(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
    rel: &mut Relationship,
    extra: &ScopedCallExtra<'_>,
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
        if matches!(
            active_type_def_kind(&tables.sidecars[src_idx], &scope.inline_mods, left),
            Some(TypeDefKind::Struct | TypeDefKind::Enum | TypeDefKind::TypeAlias)
        ) {
            let here_loc = ModLoc {
                cid: tables.layout.file_crate[src_idx],
                file_idx: src_idx,
                inline_mod: scope.inline_mods.clone(),
            };
            let (owner_args, owner_has_generics) = match &owner_vec[0] {
                AstPathSeg::Ident {
                    type_args,
                    has_generics,
                    ..
                } => (type_args.as_deref(), *has_generics),
                _ => (None, false),
            };
            let Some((tkey, resolved_args)) = expand_type_alias_target_and_args(
                tables,
                src_idx,
                scope,
                &here_loc,
                left,
                owner_args,
                owner_has_generics,
            ) else {
                return DirectStep::Handled(None);
            };
            if tables.sidecars[tkey.0].scoped_enum_variants.contains_key(&(
                tkey.1.clone(),
                tkey.2.clone(),
                right.to_owned(),
            )) {
                rel.target_symbol = format!("{}.{right}", tkey.2);
                if rel.relationship_type == RelationshipType::Calls {
                    rel.annotations
                        .insert("is_constructor".to_owned(), Value::Bool(true));
                    rel.annotations
                        .insert("variant_of".to_owned(), Value::String(tkey.2.clone()));
                    if !is_builtin_type(&tkey.2) {
                        rel.annotations
                            .insert("receiver_type".to_owned(), Value::String(tkey.2));
                    }
                }
                return DirectStep::Handled(Some(tkey.0));
            }
            return if let Some(cand) = resolve_assoc_method_rule_c(
                tables,
                src_idx,
                scope,
                &tkey,
                right,
                resolved_args.as_deref(),
            ) {
                rel.target_symbol = format!("{}.{right}", cand.symbol_owner);
                if !is_builtin_type(&tkey.2) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(tkey.2));
                }
                DirectStep::Handled(Some(cand.impl_file))
            } else if rel.relationship_type == RelationshipType::Calls
                && let Some((target_file, target_owner)) = select_trait_impl_path_candidate(
                    tables,
                    extra,
                    (src_idx, scope),
                    &tkey,
                    right,
                    resolved_args.as_deref(),
                )
            {
                rel.target_symbol = format!("{target_owner}.{right}");
                if !is_builtin_type(&tkey.2) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(tkey.2));
                }
                DirectStep::Handled(Some(target_file))
            } else {
                rel.target_symbol = format!("{}.{right}", tkey.2);
                DirectStep::Handled(None)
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
        Some(target) => match target {
            InherentMethodEntry::UniqueUnconstrained(cand)
                if is_item_visible(tables.layout, cand, src_idx, &scope.inline_mods) =>
            {
                rel.target_symbol = format!("{}.{right}", cand.symbol_owner);
                if !is_builtin_type(&last_name) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(last_name));
                }
                DirectStep::Handled(Some(cand.impl_file))
            }
            InherentMethodEntry::UniqueBounded(cand)
                if is_item_visible(tables.layout, cand, src_idx, &scope.inline_mods)
                    && !may_trait_method_be_visible(
                        tables,
                        src_idx,
                        scope,
                        right,
                        TraitCheckMode::PathCall,
                    ) =>
            {
                rel.target_symbol = format!("{}.{right}", cand.symbol_owner);
                if !is_builtin_type(&last_name) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(last_name));
                }
                DirectStep::Handled(Some(cand.impl_file))
            }
            _ => {
                rel.target_symbol = format!("{last_name}.{right}");
                DirectStep::Handled(None)
            }
        },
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
    caller: (usize, &LexicalScope),
    segs: &[AstPathSeg],
    rel: &mut Relationship,
    extra: &ScopedCallExtra<'_>,
) -> DirectStep {
    let (src_idx, scope) = caller;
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
            (&binding, segs, *has_generics),
            rel,
            ctx,
            extra,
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
                    let (owner_args, owner_has_generics) = raw_owner_type_args_with_flag(segs);
                    return DirectStep::Handled(bind_resolved_item(
                        tables,
                        (src_idx, scope),
                        rel,
                        &here,
                        &tail,
                        owner_args,
                        owner_has_generics,
                        None,
                        extra,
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
    reg: &TypeAndMethodRegistries,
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
        guard_macros,
        call_args,
        enclosing_impl_trait,
    } = fact
    else {
        return None;
    };
    if segs.is_empty() {
        return None;
    }
    let cid = tables.layout.file_crate[src_idx];
    if guard_macros
        .iter()
        .any(|m| tables.crate_macro_defs.contains_key(&(cid, m.clone())))
    {
        return None;
    }
    rel.target_symbol = segs_to_strings(segs.iter()).join(".");
    if segs.len() >= MAX_RUST_PATH_SEGMENTS || *head_is_type_param {
        return None;
    }

    let extra = ScopedCallExtra {
        reg,
        call_args: call_args.as_deref(),
        enclosing_impl_trait: enclosing_impl_trait.as_deref(),
    };
    if *via_self
        && let DirectStep::Handled(hit) =
            try_resolve_self_assoc_rel(tables, src_idx, scope, segs, rel, &extra)
    {
        return hit;
    }

    let ctx = reexport_ctx_from_tables(tables);
    let gctx = glob_ctx_from_tables(tables, &ctx);
    if let DirectStep::Handled(hit) =
        try_resolve_scoped_head_in_chain(tables, &gctx, &ctx, (src_idx, scope), segs, rel, &extra)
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
            tables.block_mod_globs,
            &ctx,
        ) {
            ReexportOutcome::Resolved(final_loc, final_tail) => {
                let (owner_args, owner_has_generics) = raw_owner_type_args_with_flag(segs);
                bind_resolved_item(
                    tables,
                    (src_idx, scope),
                    rel,
                    &final_loc,
                    &final_tail,
                    owner_args,
                    owner_has_generics,
                    res.module_path.as_deref(),
                    &extra,
                )
            }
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
                tables.block_mod_globs,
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
                tables.block_mod_globs,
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
            tables.block_mod_globs,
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
    let caller_scope = LexicalScope {
        inline_mods: caller.1.to_vec(),
        block_ids: Vec::new(),
    };
    let (tkey, resolved_args) = expand_type_alias_target_and_args(
        tables,
        caller.0,
        &caller_scope,
        loc,
        owner,
        None,
        false,
    )?;
    let target_sc = &tables.sidecars[tkey.0];
    if target_sc.scoped_enum_variants.contains_key(&(
        tkey.1.clone(),
        tkey.2.clone(),
        member.to_owned(),
    )) {
        return Some(tkey.0);
    }
    match active_type_def_kind(target_sc, &tkey.1, &tkey.2) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel_type == RelationshipType::Calls {
                resolve_assoc_method_rule_c(
                    tables,
                    caller.0,
                    &caller_scope,
                    &tkey,
                    member,
                    resolved_args.as_deref(),
                )
                .map(|cand| cand.impl_file)
            } else {
                Some(tkey.0)
            }
        }
        Some(TypeDefKind::Trait) => tables
            .trait_methods
            .get(&(tkey, member.to_owned()))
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
                    tables.block_mod_globs,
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
                    tables.block_mod_globs,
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

#[allow(clippy::struct_excessive_bools)]
#[derive(Clone)]
struct ResolvedRecv {
    res: ReceiverResolution,
    wrappers: Vec<WrapperKind>,
    err_ref: Option<(usize, ScopedTypeRef)>,
    from_async_fn: bool,
    surface_form: SurfaceRefForm,
    unwrapped_surface_form: Option<SurfaceRefForm>,
    resolved_type_args: Option<Vec<ResolvedTypeArg>>,
    layers: Vec<SurfaceLayer>,
    layers_proven: bool,
    behind_deref: bool,
    can_mut_borrow: bool,
}

impl ResolvedRecv {
    fn external() -> Self {
        Self {
            res: ReceiverResolution::External,
            wrappers: Vec::new(),
            err_ref: None,
            from_async_fn: false,
            surface_form: SurfaceRefForm::Unknown { pat_is_mut: None },
            unwrapped_surface_form: None,
            resolved_type_args: None,
            layers: Vec::new(),
            layers_proven: false,
            behind_deref: false,
            can_mut_borrow: false,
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
                layers: tref.layers.clone(),
                layers_proven: !is_iter && tref.layers_proven,
                behind_deref: !tref.wrappers.is_empty(),
                can_mut_borrow: !is_iter,
            };
        }
        if let Some((ef, et)) = err_ref {
            return Self {
                res: ReceiverResolution::External,
                wrappers: vec![WrapperKind::Result],
                err_ref: Some((ef, et)),
                from_async_fn,
                surface_form: SurfaceRefForm::Unknown { pat_is_mut: None },
                unwrapped_surface_form: None,
                resolved_type_args: None,
                layers: Vec::new(),
                layers_proven: false,
                behind_deref: true,
                can_mut_borrow: !is_iter,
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
                layers: Vec::new(),
                layers_proven: true,
                behind_deref: false,
                can_mut_borrow: true,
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
                layers: Vec::new(),
                layers_proven: true,
                behind_deref: false,
                can_mut_borrow: true,
            };
        }
        let (callee_args, callee_has_generics) = raw_owner_type_args_with_flag(callee_segs);
        let Some((target_tkey, resolved_args)) = expand_type_alias_target_and_args(
            tables,
            src_idx,
            call_scope,
            &floc,
            owner,
            callee_args,
            callee_has_generics,
        ) else {
            return ResolvedRecv::external();
        };
        if !is_iter
            && tables.sidecars[target_tkey.0]
                .scoped_enum_variants
                .contains_key(&(target_tkey.1.clone(), target_tkey.2.clone(), member.clone()))
        {
            return ResolvedRecv {
                res: ReceiverResolution::Known(target_tkey),
                wrappers: Vec::new(),
                err_ref: None,
                from_async_fn: false,
                surface_form: SurfaceRefForm::Value {
                    can_mut_borrow: true,
                },
                unwrapped_surface_form: None,
                resolved_type_args: resolved_args,
                layers: Vec::new(),
                layers_proven: true,
                behind_deref: false,
                can_mut_borrow: true,
            };
        }
        if resolve_assoc_method_rule_c(
            tables,
            src_idx,
            call_scope,
            &target_tkey,
            member,
            resolved_args.as_deref(),
        )
        .is_some()
            && let Some(Some((impl_file, ret))) = reg
                .typed_method_returns
                .get(&(target_tkey.clone(), member.clone()))
        {
            return ResolvedRecv::from_typed_fn_return(tables, *impl_file, ret, is_iter);
        }
        if !is_iter
            && member == "default"
            && tables.sidecars[target_tkey.0]
                .derived_defaults
                .contains_key(&(target_tkey.1.clone(), target_tkey.2.clone()))
            && let Some(TypeDefKind::Struct | TypeDefKind::Enum) = active_type_def_kind(
                &tables.sidecars[target_tkey.0],
                &target_tkey.1,
                &target_tkey.2,
            )
        {
            return ResolvedRecv {
                res: ReceiverResolution::Known(target_tkey),
                wrappers: Vec::new(),
                err_ref: None,
                from_async_fn: false,
                surface_form: SurfaceRefForm::Value {
                    can_mut_borrow: true,
                },
                unwrapped_surface_form: None,
                resolved_type_args: resolved_args,
                layers: Vec::new(),
                layers_proven: true,
                behind_deref: false,
                can_mut_borrow: true,
            };
        }
    }

    ResolvedRecv::external()
}

fn wrap_layer_to_wrapper_kind(layer: SurfaceLayer) -> Option<WrapperKind> {
    match layer {
        SurfaceLayer::Box
        | SurfaceLayer::Rc
        | SurfaceLayer::Arc
        | SurfaceLayer::Cow
        | SurfaceLayer::Pin => Some(WrapperKind::SmartPtr),
        SurfaceLayer::Option => Some(WrapperKind::Option),
        SurfaceLayer::Result => Some(WrapperKind::Result),
        SurfaceLayer::Lock => Some(WrapperKind::Lock),
        SurfaceLayer::Cell => Some(WrapperKind::Cell),
        SurfaceLayer::LockResult => Some(WrapperKind::LockGuardOrResult),
        SurfaceLayer::SharedGuard | SurfaceLayer::MutGuard => Some(WrapperKind::Guard),
        SurfaceLayer::SharedRef | SurfaceLayer::MutRef | SurfaceLayer::RawPtr => None,
    }
}

fn peel_leading_deref_layers(base_recv: &mut ResolvedRecv) -> bool {
    if !base_recv.layers_proven {
        while matches!(
            base_recv.wrappers.first(),
            Some(WrapperKind::SmartPtr | WrapperKind::Guard)
        ) {
            base_recv.wrappers.remove(0);
        }
        return matches!(
            base_recv.surface_form,
            SurfaceRefForm::MutRef
                | SurfaceRefForm::Value {
                    can_mut_borrow: true
                }
                | SurfaceRefForm::Unknown {
                    pat_is_mut: Some(true)
                }
        );
    }
    let mut allows_mut = if base_recv.layers.is_empty() {
        base_recv.can_mut_borrow
    } else {
        true
    };
    let mut idx = 0usize;
    while let Some(&layer) = base_recv.layers.first() {
        if !matches!(
            layer,
            SurfaceLayer::SharedRef
                | SurfaceLayer::MutRef
                | SurfaceLayer::Box
                | SurfaceLayer::Rc
                | SurfaceLayer::Arc
                | SurfaceLayer::Cow
                | SurfaceLayer::Pin
                | SurfaceLayer::SharedGuard
                | SurfaceLayer::MutGuard
        ) {
            break;
        }
        base_recv.layers.remove(0);
        match layer {
            SurfaceLayer::SharedRef
            | SurfaceLayer::Rc
            | SurfaceLayer::Arc
            | SurfaceLayer::Cow
            | SurfaceLayer::Pin
            | SurfaceLayer::SharedGuard => allows_mut = false,
            SurfaceLayer::Box if idx == 0 && !base_recv.can_mut_borrow => {
                allows_mut = false;
            }
            _ => {}
        }
        if let Some(wk) = wrap_layer_to_wrapper_kind(layer)
            && base_recv.wrappers.first() == Some(&wk)
        {
            base_recv.wrappers.remove(0);
        }
        idx += 1;
    }
    allows_mut
}

fn peel_ref_layers(base_recv: &mut ResolvedRecv) -> bool {
    let mut allows_mut = if base_recv.layers.is_empty()
        || matches!(
            base_recv.layers.first(),
            Some(
                SurfaceLayer::Option
                    | SurfaceLayer::Result
                    | SurfaceLayer::Box
                    | SurfaceLayer::Cell
                    | SurfaceLayer::Lock
            )
        ) {
        base_recv.can_mut_borrow
    } else {
        true
    };
    while let Some(&layer) = base_recv.layers.first() {
        match layer {
            SurfaceLayer::SharedRef => {
                base_recv.layers.remove(0);
                allows_mut = false;
            }
            SurfaceLayer::MutRef => {
                base_recv.layers.remove(0);
            }
            _ => break,
        }
    }
    allows_mut
}

fn apply_result_err_unwrap(tables: &LinkTables<'_>, base_recv: &ResolvedRecv) -> ResolvedRecv {
    if (base_recv.wrappers.first() == Some(&WrapperKind::Result)
        || base_recv.layers.first() == Some(&SurfaceLayer::Result)
        || (base_recv.wrappers.is_empty() && base_recv.err_ref.is_some()))
        && let Some((err_file, err_tref)) = base_recv.err_ref.clone()
    {
        return ResolvedRecv {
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
            layers: err_tref.layers.clone(),
            layers_proven: err_tref.layers_proven,
            behind_deref: !err_tref.wrappers.is_empty(),
            can_mut_borrow: true,
        };
    }
    ResolvedRecv::external()
}

fn apply_as_ref_or_mut_op(base_recv: &mut ResolvedRecv, is_as_mut: bool) -> bool {
    if !base_recv.layers_proven {
        if matches!(
            base_recv.wrappers.first(),
            Some(WrapperKind::SmartPtr | WrapperKind::Guard)
        ) {
            base_recv.wrappers.remove(0);
            base_recv.surface_form = if is_as_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            };
            base_recv.behind_deref = true;
            return true;
        }
        if matches!(
            base_recv.wrappers.first(),
            Some(WrapperKind::Option | WrapperKind::Result)
        ) {
            base_recv.unwrapped_surface_form = Some(if is_as_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            });
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            return true;
        }
        return false;
    }
    let allows_mut = peel_ref_layers(base_recv);
    if is_as_mut && !allows_mut {
        return false;
    }
    let ref_layer = if is_as_mut {
        SurfaceLayer::MutRef
    } else {
        SurfaceLayer::SharedRef
    };
    match base_recv.layers.first().copied() {
        Some(SurfaceLayer::Option | SurfaceLayer::Result) => {
            base_recv.layers.insert(1, ref_layer);
            base_recv.unwrapped_surface_form = Some(if is_as_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            });
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = true;
            true
        }
        Some(SurfaceLayer::Box) => {
            base_recv.layers[0] = ref_layer;
            if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                base_recv.wrappers.remove(0);
            }
            base_recv.surface_form = if is_as_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = is_as_mut;
            true
        }
        Some(SurfaceLayer::Rc | SurfaceLayer::Arc | SurfaceLayer::Cow) if !is_as_mut => {
            base_recv.layers[0] = SurfaceLayer::SharedRef;
            if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                base_recv.wrappers.remove(0);
            }
            base_recv.surface_form = SurfaceRefForm::SharedRef;
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = false;
            true
        }
        _ => false,
    }
}

fn apply_option_as_deref_op(base_recv: &mut ResolvedRecv, is_mut: bool) -> bool {
    if !base_recv.layers_proven {
        if matches!(
            base_recv.wrappers.first(),
            Some(WrapperKind::Option | WrapperKind::Result)
        ) {
            if matches!(base_recv.wrappers.get(1), Some(WrapperKind::SmartPtr)) {
                base_recv.wrappers.remove(1);
            }
            base_recv.unwrapped_surface_form = Some(if is_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            });
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            return true;
        }
        return false;
    }
    let allows_mut = peel_ref_layers(base_recv);
    if is_mut && !allows_mut {
        return false;
    }
    if !matches!(
        base_recv.layers.first(),
        Some(SurfaceLayer::Option | SurfaceLayer::Result)
    ) {
        return false;
    }
    match (is_mut, base_recv.layers.get(1).copied()) {
        (true, Some(SurfaceLayer::Box)) => {
            base_recv.layers[1] = SurfaceLayer::MutRef;
            if matches!(base_recv.wrappers.get(1), Some(WrapperKind::SmartPtr)) {
                base_recv.wrappers.remove(1);
            }
        }
        (true, Some(SurfaceLayer::MutRef)) => {}
        (
            false,
            Some(SurfaceLayer::Box | SurfaceLayer::Rc | SurfaceLayer::Arc | SurfaceLayer::Cow),
        ) => {
            base_recv.layers[1] = SurfaceLayer::SharedRef;
            if matches!(base_recv.wrappers.get(1), Some(WrapperKind::SmartPtr)) {
                base_recv.wrappers.remove(1);
            }
        }
        (false, Some(SurfaceLayer::SharedRef | SurfaceLayer::MutRef)) => {
            base_recv.layers[1] = SurfaceLayer::SharedRef;
        }
        _ => return false,
    }
    base_recv.unwrapped_surface_form = Some(if is_mut {
        SurfaceRefForm::MutRef
    } else {
        SurfaceRefForm::SharedRef
    });
    base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
    base_recv.behind_deref = true;
    base_recv.can_mut_borrow = true;
    true
}

fn apply_deref_unwrap_op(base_recv: &mut ResolvedRecv) -> bool {
    if !base_recv.layers_proven {
        if matches!(
            base_recv.wrappers.first(),
            Some(WrapperKind::SmartPtr | WrapperKind::Guard | WrapperKind::LockGuardOrResult)
        ) {
            base_recv.wrappers.remove(0);
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            return true;
        }
        if base_recv.wrappers.is_empty() {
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
            return true;
        }
        return false;
    }
    let Some(first) = base_recv.layers.first().copied() else {
        return false;
    };
    match first {
        SurfaceLayer::MutRef | SurfaceLayer::MutGuard => {
            base_recv.layers.remove(0);
            if matches!(
                wrap_layer_to_wrapper_kind(first),
                Some(wk) if base_recv.wrappers.first() == Some(&wk)
            ) || base_recv.wrappers.first() == Some(&WrapperKind::LockGuardOrResult)
            {
                base_recv.wrappers.remove(0);
            }
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = true;
            true
        }
        SurfaceLayer::SharedRef
        | SurfaceLayer::Rc
        | SurfaceLayer::Arc
        | SurfaceLayer::Cow
        | SurfaceLayer::Pin
        | SurfaceLayer::SharedGuard => {
            base_recv.layers.remove(0);
            if matches!(
                wrap_layer_to_wrapper_kind(first),
                Some(wk) if base_recv.wrappers.first() == Some(&wk)
            ) || base_recv.wrappers.first() == Some(&WrapperKind::LockGuardOrResult)
            {
                base_recv.wrappers.remove(0);
            }
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = false;
            true
        }
        SurfaceLayer::Box => {
            base_recv.layers.remove(0);
            if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                base_recv.wrappers.remove(0);
            }
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            true
        }
        SurfaceLayer::RawPtr
        | SurfaceLayer::Option
        | SurfaceLayer::Result
        | SurfaceLayer::Lock
        | SurfaceLayer::Cell
        | SurfaceLayer::LockResult => false,
    }
}

#[allow(clippy::too_many_lines)]
fn apply_ref_or_guard_unwrap_op(base_recv: &mut ResolvedRecv, op: UnwrapOp) -> bool {
    match op {
        UnwrapOp::Lock | UnwrapOp::ReadLock | UnwrapOp::WriteLock => {
            let _ = peel_leading_deref_layers(base_recv);
            let is_lock = if base_recv.layers_proven {
                base_recv.layers.first() == Some(&SurfaceLayer::Lock)
            } else {
                base_recv.wrappers.first() == Some(&WrapperKind::Lock)
            };
            if !is_lock {
                return false;
            }
            let guard_layer = if matches!(op, UnwrapOp::ReadLock) {
                SurfaceLayer::SharedGuard
            } else {
                SurfaceLayer::MutGuard
            };
            if base_recv.layers_proven {
                base_recv.layers[0] = SurfaceLayer::Result;
                base_recv.layers.insert(1, guard_layer);
            }
            base_recv.wrappers[0] = WrapperKind::LockGuardOrResult;
            base_recv.err_ref = None;
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = true;
            true
        }
        UnwrapOp::Borrow | UnwrapOp::BorrowMut => {
            let _ = peel_leading_deref_layers(base_recv);
            let is_cell = if base_recv.layers_proven {
                base_recv.layers.first() == Some(&SurfaceLayer::Cell)
            } else {
                base_recv.wrappers.first() == Some(&WrapperKind::Cell)
            };
            if !is_cell {
                return false;
            }
            let is_shared = matches!(op, UnwrapOp::Borrow);
            if base_recv.layers_proven {
                base_recv.layers[0] = if is_shared {
                    SurfaceLayer::SharedGuard
                } else {
                    SurfaceLayer::MutGuard
                };
            }
            base_recv.wrappers[0] = WrapperKind::Guard;
            base_recv.err_ref = None;
            base_recv.surface_form = if is_shared {
                SurfaceRefForm::SharedRef
            } else {
                SurfaceRefForm::Unknown { pat_is_mut: None }
            };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = !is_shared;
            true
        }
        UnwrapOp::AsRef => apply_as_ref_or_mut_op(base_recv, false),
        UnwrapOp::AsMut => apply_as_ref_or_mut_op(base_recv, true),
        UnwrapOp::OptionAsDeref => apply_option_as_deref_op(base_recv, false),
        UnwrapOp::OptionAsDerefMut => apply_option_as_deref_op(base_recv, true),
        UnwrapOp::Deref => apply_deref_unwrap_op(base_recv),
        UnwrapOp::RcGetMut | UnwrapOp::RcMakeMut => {
            if !base_recv.layers_proven
                || !matches!(
                    (base_recv.layers.first(), base_recv.layers.get(1)),
                    (
                        Some(SurfaceLayer::MutRef),
                        Some(SurfaceLayer::Rc | SurfaceLayer::Arc)
                    )
                )
            {
                return false;
            }
            if matches!(op, UnwrapOp::RcGetMut) {
                base_recv.layers[0] = SurfaceLayer::Option;
                base_recv.layers[1] = SurfaceLayer::MutRef;
                if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                    base_recv.wrappers[0] = WrapperKind::Option;
                } else {
                    base_recv.wrappers.insert(0, WrapperKind::Option);
                }
            } else {
                base_recv.layers.remove(1);
                if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                    base_recv.wrappers.remove(0);
                }
            }
            base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
            base_recv.behind_deref = true;
            base_recv.can_mut_borrow = true;
            true
        }
        UnwrapOp::PinGetMut => {
            if !base_recv.layers_proven {
                return false;
            }
            if matches!(
                (base_recv.layers.first(), base_recv.layers.get(1)),
                (Some(SurfaceLayer::Pin), Some(SurfaceLayer::MutRef))
            ) {
                base_recv.layers.remove(0);
                if base_recv.wrappers.first() == Some(&WrapperKind::SmartPtr) {
                    base_recv.wrappers.remove(0);
                }
                base_recv.surface_form = SurfaceRefForm::MutRef;
                base_recv.behind_deref = true;
                base_recv.can_mut_borrow = true;
                return true;
            }
            let allows_mut = peel_leading_deref_layers(base_recv);
            if !allows_mut {
                return false;
            }
            match base_recv.layers.first().copied() {
                Some(SurfaceLayer::Cell) => {
                    base_recv.layers[0] = SurfaceLayer::MutRef;
                    if base_recv.wrappers.first() == Some(&WrapperKind::Cell) {
                        base_recv.wrappers.remove(0);
                    }
                    base_recv.surface_form = SurfaceRefForm::MutRef;
                    base_recv.behind_deref = true;
                    base_recv.can_mut_borrow = true;
                    true
                }
                Some(SurfaceLayer::Lock) => {
                    base_recv.layers[0] = SurfaceLayer::Result;
                    base_recv.layers.insert(1, SurfaceLayer::MutRef);
                    if base_recv.wrappers.first() == Some(&WrapperKind::Lock) {
                        base_recv.wrappers[0] = WrapperKind::Result;
                    }
                    base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                    base_recv.behind_deref = true;
                    base_recv.can_mut_borrow = true;
                    true
                }
                _ => false,
            }
        }
        UnwrapOp::PinIntoInner => {
            if !base_recv.layers_proven {
                return false;
            }
            match base_recv.layers.first().copied() {
                Some(SurfaceLayer::Pin | SurfaceLayer::Cell | SurfaceLayer::Box) => {
                    let layer = base_recv.layers.remove(0);
                    if matches!(
                        wrap_layer_to_wrapper_kind(layer),
                        Some(wk) if base_recv.wrappers.first() == Some(&wk)
                    ) {
                        base_recv.wrappers.remove(0);
                    }
                    base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                    base_recv.behind_deref = true;
                    base_recv.can_mut_borrow = true;
                    true
                }
                Some(SurfaceLayer::Lock) => {
                    base_recv.layers[0] = SurfaceLayer::Result;
                    if base_recv.wrappers.first() == Some(&WrapperKind::Lock) {
                        base_recv.wrappers[0] = WrapperKind::Result;
                    }
                    base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                    base_recv.behind_deref = true;
                    base_recv.can_mut_borrow = true;
                    true
                }
                _ => false,
            }
        }
        _ => false,
    }
}

#[allow(clippy::too_many_lines)]
fn apply_unwrap_op(
    tables: &LinkTables<'_>,
    base_recv: &mut ResolvedRecv,
    op: UnwrapOp,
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
    if matches!(op, UnwrapOp::ResultErr | UnwrapOp::MatchResultErr) {
        return Some(apply_result_err_unwrap(tables, base_recv));
    }
    if let UnwrapOp::IterElem { force_mut } = op {
        if base_recv.layers_proven {
            match force_mut {
                Some(true) => {
                    base_recv.layers.insert(0, SurfaceLayer::MutRef);
                    base_recv.surface_form = SurfaceRefForm::MutRef;
                    base_recv.can_mut_borrow = true;
                }
                Some(false) => {
                    base_recv.layers.insert(0, SurfaceLayer::SharedRef);
                    base_recv.surface_form = SurfaceRefForm::SharedRef;
                    base_recv.can_mut_borrow = false;
                }
                None => {}
            }
        } else {
            match force_mut {
                Some(true) => base_recv.surface_form = SurfaceRefForm::MutRef,
                Some(false) => base_recv.surface_form = SurfaceRefForm::SharedRef,
                None => {}
            }
        }
        base_recv.from_async_fn = false;
        return Some(base_recv.clone());
    }
    let matched = match op {
        UnwrapOp::Try | UnwrapOp::OptionOrResult | UnwrapOp::MatchOptionOrResult => {
            let match_erg_ref = matches!(op, UnwrapOp::MatchOptionOrResult)
                && base_recv.layers_proven
                && matches!(
                    (base_recv.layers.first(), base_recv.layers.get(1)),
                    (
                        Some(SurfaceLayer::SharedRef | SurfaceLayer::MutRef),
                        Some(SurfaceLayer::Option | SurfaceLayer::Result)
                    )
                );
            if match_erg_ref {
                let is_mut = base_recv.layers[0] == SurfaceLayer::MutRef;
                base_recv.layers.remove(1);
                if matches!(
                    base_recv.wrappers.first(),
                    Some(WrapperKind::Option | WrapperKind::Result)
                ) {
                    base_recv.wrappers.remove(0);
                }
                base_recv.err_ref = None;
                base_recv.unwrapped_surface_form = None;
                base_recv.surface_form = if is_mut {
                    SurfaceRefForm::MutRef
                } else {
                    SurfaceRefForm::SharedRef
                };
                base_recv.behind_deref = true;
                base_recv.can_mut_borrow = is_mut;
                true
            } else if (!base_recv.layers_proven
                || matches!(
                    base_recv.layers.first(),
                    Some(SurfaceLayer::Option | SurfaceLayer::Result)
                ))
                && matches!(
                    base_recv.wrappers.first(),
                    Some(WrapperKind::Option | WrapperKind::Result)
                )
            {
                if base_recv.layers_proven && !base_recv.layers.is_empty() {
                    base_recv.layers.remove(0);
                }
                base_recv.wrappers.remove(0);
                base_recv.err_ref = None;
                let popped_all_opt_res = !matches!(
                    base_recv.wrappers.first(),
                    Some(WrapperKind::Option | WrapperKind::Result)
                );
                base_recv.surface_form = if popped_all_opt_res {
                    base_recv
                        .unwrapped_surface_form
                        .take()
                        .unwrap_or(SurfaceRefForm::Unknown { pat_is_mut: None })
                } else {
                    SurfaceRefForm::Unknown { pat_is_mut: None }
                };
                base_recv.behind_deref = !base_recv.wrappers.is_empty();
                base_recv.can_mut_borrow = true;
                true
            } else if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::LockGuardOrResult)
            ) && (!base_recv.layers_proven
                || base_recv.layers.first() == Some(&SurfaceLayer::Result))
            {
                if base_recv.layers_proven && !base_recv.layers.is_empty() {
                    base_recv.layers.remove(0);
                }
                base_recv.wrappers[0] = WrapperKind::Guard;
                base_recv.err_ref = None;
                base_recv.unwrapped_surface_form = None;
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                base_recv.can_mut_borrow = true;
                true
            } else {
                false
            }
        }
        UnwrapOp::OkToOption => {
            if matches!(base_recv.wrappers.first(), Some(WrapperKind::Result))
                && (!base_recv.layers_proven
                    || base_recv.layers.first() == Some(&SurfaceLayer::Result))
            {
                if base_recv.layers_proven && !base_recv.layers.is_empty() {
                    base_recv.layers[0] = SurfaceLayer::Option;
                }
                base_recv.wrappers[0] = WrapperKind::Option;
                base_recv.err_ref = None;
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = true;
                true
            } else if matches!(
                base_recv.wrappers.first(),
                Some(WrapperKind::LockGuardOrResult)
            ) && (!base_recv.layers_proven
                || base_recv.layers.first() == Some(&SurfaceLayer::Result))
            {
                if base_recv.layers_proven && !base_recv.layers.is_empty() {
                    base_recv.layers[0] = SurfaceLayer::Option;
                }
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
        UnwrapOp::OptionTake => {
            if !base_recv.layers_proven {
                return None;
            }
            let allows_mut = peel_ref_layers(base_recv);
            if allows_mut && base_recv.layers.first() == Some(&SurfaceLayer::Option) {
                base_recv.surface_form = SurfaceRefForm::Unknown { pat_is_mut: None };
                base_recv.behind_deref = !base_recv.wrappers.is_empty();
                base_recv.can_mut_borrow = true;
                true
            } else {
                false
            }
        }
        UnwrapOp::OptionGetOrInsert => {
            if !base_recv.layers_proven {
                return None;
            }
            let allows_mut = peel_ref_layers(base_recv);
            if allows_mut && base_recv.layers.first() == Some(&SurfaceLayer::Option) {
                base_recv.layers[0] = SurfaceLayer::MutRef;
                if base_recv.wrappers.first() == Some(&WrapperKind::Option) {
                    base_recv.wrappers.remove(0);
                }
                base_recv.surface_form = SurfaceRefForm::MutRef;
                base_recv.behind_deref = true;
                base_recv.can_mut_borrow = true;
                true
            } else {
                false
            }
        }
        _ => apply_ref_or_guard_unwrap_op(base_recv, op),
    };
    base_recv.from_async_fn = false;
    matched.then(|| base_recv.clone())
}

#[allow(clippy::too_many_arguments)]
fn resolve_method_return_type(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    caller_scope: &LexicalScope,
    base_recv: &ResolvedRecv,
    base_tkey: &TypeKey,
    method: &str,
    is_iter: bool,
) -> Option<ResolvedRecv> {
    let is_trait_recv = matches!(
        active_type_def_kind(&tables.sidecars[base_tkey.0], &base_tkey.1, &base_tkey.2),
        Some(TypeDefKind::Trait)
    );
    if !is_trait_recv {
        let cand = tables
            .inherent_methods
            .get(&(base_tkey.clone(), method.to_owned()))
            .and_then(|entry| {
                select_inherent_candidate(
                    tables,
                    base_tkey,
                    entry,
                    base_recv.resolved_type_args.as_deref(),
                )
            })?;
        if !inherent_method_dispatch_allowed(
            tables,
            base_tkey,
            method,
            cand,
            src_idx,
            caller_scope,
            base_recv.surface_form,
            &base_recv.layers,
            &base_recv.wrappers,
            base_recv.layers_proven,
            base_recv.behind_deref || !base_recv.wrappers.is_empty(),
            base_recv.can_mut_borrow,
        ) {
            return None;
        }
    }
    let Some(Some((impl_file, ret))) = reg
        .typed_method_returns
        .get(&(base_tkey.clone(), method.to_owned()))
    else {
        return None;
    };
    Some(ResolvedRecv::from_typed_fn_return(
        tables, *impl_file, ret, is_iter,
    ))
}

#[allow(clippy::too_many_arguments)]
fn resolve_unwrap_receiver_fact(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    src_idx: usize,
    caller_scope: &LexicalScope,
    base: &MethodReceiverFact,
    op: UnwrapOp,
    method_name: Option<&str>,
    depth: usize,
) -> ResolvedRecv {
    let mut base_recv =
        resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, base, depth + 1);
    if let Some(next) = apply_unwrap_op(tables, &mut base_recv, op) {
        return next;
    }
    if base_recv.wrappers.is_empty()
        && let Some(mname) = method_name
        && let ReceiverResolution::Known(base_tkey) = base_recv.res.clone()
        && let Some(ret_recv) = resolve_method_return_type(
            tables,
            reg,
            src_idx,
            caller_scope,
            &base_recv,
            &base_tkey,
            mname,
            false,
        )
    {
        return ret_recv;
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
        || is_primitive_builtin_type(&tref.display_name)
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
            res: ReceiverResolution::Known(tkey),
            wrappers: tref.wrappers.clone(),
            err_ref: tref.err_inner.as_deref().cloned().map(|e| (src_idx, e)),
            from_async_fn: false,
            surface_form: SurfaceRefForm::Value {
                can_mut_borrow: true,
            },
            unwrapped_surface_form: tref.unwrapped_surface_form,
            resolved_type_args: resolve_scoped_type_ref_args(tables, src_idx, tref),
            layers: tref.layers.clone(),
            layers_proven: tref.layers.is_empty() || tref.layers_proven,
            behind_deref: !tref.wrappers.is_empty(),
            can_mut_borrow: true,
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
    caller_scope: &LexicalScope,
    fact: &MethodReceiverFact,
    depth: usize,
) -> ResolvedRecv {
    if depth > 10 {
        return ResolvedRecv::external();
    }
    match fact {
        MethodReceiverFact::Unresolved => ResolvedRecv::external(),
        MethodReceiverFact::Direct(tref) => ResolvedRecv {
            res: resolve_scoped_type_ref(tables, src_idx, tref),
            wrappers: tref.wrappers.clone(),
            err_ref: tref.err_inner.as_deref().cloned().map(|e| (src_idx, e)),
            from_async_fn: false,
            surface_form: tref.surface_form,
            unwrapped_surface_form: tref.unwrapped_surface_form,
            resolved_type_args: resolve_scoped_type_ref_args(tables, src_idx, tref),
            layers: tref.layers.clone(),
            layers_proven: tref.layers_proven,
            behind_deref: !tref.wrappers.is_empty(),
            can_mut_borrow: matches!(
                tref.surface_form,
                SurfaceRefForm::MutRef
                    | SurfaceRefForm::Value {
                        can_mut_borrow: true
                    }
                    | SurfaceRefForm::Unknown {
                        pat_is_mut: Some(true)
                    }
            ),
        },
        MethodReceiverFact::ValuePath(tref) => {
            resolve_value_path_receiver_fact(tables, src_idx, tref)
        }
        MethodReceiverFact::Ref { base, is_mut } => {
            let mut inner =
                resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, base, depth + 1);
            if inner.from_async_fn {
                return ResolvedRecv::external();
            }
            if inner.layers_proven {
                inner.layers.insert(
                    0,
                    if *is_mut {
                        SurfaceLayer::MutRef
                    } else {
                        SurfaceLayer::SharedRef
                    },
                );
            }
            inner.surface_form = if *is_mut {
                SurfaceRefForm::MutRef
            } else {
                SurfaceRefForm::SharedRef
            };
            inner.behind_deref = false;
            inner.can_mut_borrow = *is_mut;
            inner
        }
        MethodReceiverFact::Wrap { base, layer } => {
            let mut inner =
                resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, base, depth + 1);
            if inner.from_async_fn {
                return ResolvedRecv::external();
            }
            if inner.layers_proven {
                inner.layers.insert(0, *layer);
            }
            if let Some(wk) = wrap_layer_to_wrapper_kind(*layer) {
                inner.wrappers.insert(0, wk);
            }
            inner.surface_form = match layer {
                SurfaceLayer::Rc | SurfaceLayer::Arc => SurfaceRefForm::SharedRef,
                _ => SurfaceRefForm::Unknown { pat_is_mut: None },
            };
            inner.behind_deref = !inner.layers_proven;
            inner.can_mut_borrow = true;
            inner
        }
        MethodReceiverFact::Field { base, field } => {
            let base_recv =
                resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, base, depth + 1);
            let base_layers_derefable = base_recv.layers.iter().all(|l| {
                matches!(
                    l,
                    SurfaceLayer::SharedRef
                        | SurfaceLayer::MutRef
                        | SurfaceLayer::Box
                        | SurfaceLayer::Rc
                        | SurfaceLayer::Arc
                        | SurfaceLayer::Cow
                        | SurfaceLayer::Pin
                        | SurfaceLayer::SharedGuard
                        | SurfaceLayer::MutGuard
                )
            });
            if base_recv.from_async_fn
                || !base_layers_derefable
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
            let base_has_shared_layer = if base_recv.layers_proven {
                base_recv.layers.iter().any(|l| {
                    matches!(
                        l,
                        SurfaceLayer::SharedRef
                            | SurfaceLayer::Rc
                            | SurfaceLayer::Arc
                            | SurfaceLayer::Cow
                            | SurfaceLayer::Pin
                            | SurfaceLayer::SharedGuard
                    )
                })
            } else {
                matches!(base_recv.surface_form, SurfaceRefForm::SharedRef)
            };
            let base_allows_mut = if base_recv.layers_proven {
                (base_recv.can_mut_borrow
                    || (!base_recv.layers.is_empty()
                        && base_recv.layers.first() != Some(&SurfaceLayer::Box)))
                    && !base_has_shared_layer
            } else {
                base_recv.can_mut_borrow
                    || matches!(
                        base_recv.surface_form,
                        SurfaceRefForm::MutRef
                            | SurfaceRefForm::Value {
                                can_mut_borrow: true
                            }
                            | SurfaceRefForm::Unknown {
                                pat_is_mut: Some(true)
                            }
                    )
            };
            let mut field_layers = field_tref.layers.clone();
            if base_has_shared_layer && field_layers.first() == Some(&SurfaceLayer::MutRef) {
                field_layers[0] = SurfaceLayer::SharedRef;
            }
            let field_behind_deref = (base_recv.layers_proven && !base_recv.layers.is_empty())
                || combined_deref
                || !field_tref.wrappers.is_empty();
            ResolvedRecv {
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
                layers: field_layers,
                layers_proven: base_recv.layers_proven && field_tref.layers_proven,
                behind_deref: field_behind_deref,
                can_mut_borrow: base_allows_mut,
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
            let base_recv =
                resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, base, depth + 1);
            if base_recv.from_async_fn
                || !can_dispatch_through_wrappers(&base_recv.wrappers, method)
            {
                return ResolvedRecv::external();
            }
            let ReceiverResolution::Known(base_tkey) = base_recv.res.clone() else {
                return ResolvedRecv::external();
            };
            resolve_method_return_type(
                tables,
                reg,
                src_idx,
                caller_scope,
                &base_recv,
                &base_tkey,
                method,
                *is_iter,
            )
            .unwrap_or_else(ResolvedRecv::external)
        }
        MethodReceiverFact::Unwrap {
            base,
            op,
            method_name,
        } => resolve_unwrap_receiver_fact(
            tables,
            reg,
            src_idx,
            caller_scope,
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

struct MethodTargetQuery<'a> {
    src_idx: usize,
    caller_scope: &'a LexicalScope,
    tkey: &'a TypeKey,
    target_type: &'a str,
    method: &'a str,
    eff_surface: SurfaceRefForm,
    behind_deref: bool,
    eff_can_mut_borrow: bool,
    call_args: Option<&'a [Option<CallArgTypeFact>]>,
}

fn resolve_method_call_target(
    tables: &LinkTables<'_>,
    reg: &TypeAndMethodRegistries,
    q: &MethodTargetQuery<'_>,
    resolved_recv: &ResolvedRecv,
) -> Option<(usize, String)> {
    match active_type_def_kind(&tables.sidecars[q.tkey.0], &q.tkey.1, &q.tkey.2) {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            match tables
                .inherent_methods
                .get(&(q.tkey.clone(), q.method.to_owned()))
                .and_then(|entry| {
                    select_inherent_candidate(
                        tables,
                        q.tkey,
                        entry,
                        resolved_recv.resolved_type_args.as_deref(),
                    )
                }) {
                Some(cand)
                    if inherent_method_dispatch_allowed(
                        tables,
                        q.tkey,
                        q.method,
                        cand,
                        q.src_idx,
                        q.caller_scope,
                        q.eff_surface,
                        &resolved_recv.layers,
                        &resolved_recv.wrappers,
                        resolved_recv.layers_proven,
                        q.behind_deref,
                        q.eff_can_mut_borrow,
                    ) =>
                {
                    Some((cand.impl_file, cand.symbol_owner.clone()))
                }
                _ => select_trait_impl_method_candidate(
                    tables,
                    reg,
                    q.src_idx,
                    q.caller_scope,
                    q.tkey,
                    q.method,
                    &MethodTraitDispatchCtx {
                        recv_layers: &resolved_recv.layers,
                        recv_wrappers: &resolved_recv.wrappers,
                        layers_proven: resolved_recv.layers_proven,
                        eff_surface: q.eff_surface,
                        behind_deref: q.behind_deref,
                        can_mut_borrow: q.eff_can_mut_borrow,
                        resolved_type_args: resolved_recv.resolved_type_args.as_deref(),
                        call_args: q.call_args,
                    },
                ),
            }
        }
        Some(TypeDefKind::Trait) => tables
            .trait_methods
            .get(&(q.tkey.clone(), q.method.to_owned()))
            .copied()
            .map(|f| (f, q.target_type.to_owned())),
        Some(TypeDefKind::TypeAlias) | None => None,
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
        call_args,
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
    let resolved_recv =
        resolve_method_receiver_fact(tables, reg, src_idx, caller_scope, receiver, 0);
    let dispatch_ok = !resolved_recv.from_async_fn
        && can_dispatch_through_wrappers(&resolved_recv.wrappers, method);
    if !dispatch_ok {
        return None;
    }
    let ReceiverResolution::Known(tkey) = resolved_recv.res.clone() else {
        return None;
    };
    let target_type = tkey.2.clone();
    if target_type.is_empty() || is_builtin_type(&target_type) {
        return None;
    }
    let eff_surface = effective_method_surface_form(*surface_form, resolved_recv.surface_form);
    let behind_deref = resolved_recv.behind_deref || !resolved_recv.wrappers.is_empty();
    let eff_can_mut_borrow = match eff_surface {
        SurfaceRefForm::Value { can_mut_borrow } => can_mut_borrow,
        SurfaceRefForm::SharedRef => false,
        SurfaceRefForm::MutRef => true,
        SurfaceRefForm::Unknown {
            pat_is_mut: Some(m),
        } => m,
        SurfaceRefForm::Unknown { pat_is_mut: None } => resolved_recv.can_mut_borrow,
    };
    let (target_file, target_owner) = resolve_method_call_target(
        tables,
        reg,
        &MethodTargetQuery {
            src_idx,
            caller_scope,
            tkey: &tkey,
            target_type: &target_type,
            method,
            eff_surface,
            behind_deref,
            eff_can_mut_borrow,
            call_args: call_args.as_deref(),
        },
        &resolved_recv,
    )?;
    rel.annotations
        .insert("receiver_type".to_owned(), Value::String(target_type));
    rel.target_symbol = format!("{target_owner}.{method}");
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
                tables.block_mod_globs,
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
                        tables.block_mod_globs,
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
                resolve_scoped_rel_fact(tables, reg, idx, f, rel)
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
    emit_trait_impl_method_overrides(files, results, &reg, &file_cfgs, &file_is_test);

    let tables = LinkTables {
        layout: &layout,
        sidecars,
        inherent_methods: &reg.inherent_methods,
        local_self_methods: &reg.local_self_methods,
        types_with_unknown_inherent_impl: &reg.types_with_unknown_inherent_impl,
        types_with_macro_inherent_impl: &reg.types_with_macro_inherent_impl,
        trait_methods: &reg.trait_methods,
        concrete_trait_impls: &reg.concrete_trait_impls,
        trait_has_unkeyed_override: &reg.trait_has_unkeyed_override,
        workspace_trait_fn_names: &reg.workspace_trait_fn_names,
        scope_ws_trait_methods: &reg.scope_ws_trait_methods,
        scope_ws_macro_body_traits: reg.scope_ws_macro_body_traits.as_counted_slice(),
        concrete_trait_impl_methods: &reg.concrete_trait_impl_methods,
        concrete_trait_macro_impls: &reg.concrete_trait_macro_impls,
        concrete_trait_unknown_methods: &reg.concrete_trait_unknown_methods,
        blanket_trait_impl_methods: &reg.blanket_trait_impl_methods,
        blanket_trait_macro_impls: &reg.blanket_trait_macro_impls,
        type_defs_unique_in_crate: &reg.type_defs_unique_in_crate,
        func_defs_unique_in_crate: &reg.func_defs_unique_in_crate,
        crate_macro_defs: &reg.crate_macro_defs,
        scoped_use_bindings: use_tables.scoped_use_bindings.as_counted_slice(),
        reexports: &use_tables.reexports,
        pub_glob_edges: &use_tables.pub_glob_edges,
        glob_memo: &use_tables.glob_memo,
        block_mod_globs: use_tables.block_mod_globs.as_counted_slice(),
        local_enum_globs: use_tables.local_enum_globs.as_counted_slice(),
        external_globs: use_tables.external_globs.as_counted_slice(),
        refused_poison_scopes: use_tables.refused_poison_scopes.as_counted_slice(),
        scope_ext_traits: &use_tables.scope_ext_traits,
        ext_binding_paths: use_tables.ext_binding_paths.as_counted_slice(),
        resolved_type_aliases: &reg.resolved_type_aliases,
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

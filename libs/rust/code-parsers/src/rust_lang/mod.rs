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

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum AstPathSeg {
    ExternRoot,
    Crate,
    SelfKw,
    SuperKw,
    Ident { name: String, has_generics: bool },
}

impl AstPathSeg {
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

#[derive(Debug, Clone)]
pub(super) struct ImplRecord {
    pub(super) scope: LexicalScope,
    pub(super) target_name: String,
    pub(super) target_segs: Vec<AstPathSeg>,
    pub(super) methods: Vec<String>,
}

#[derive(Debug, Clone)]
pub(super) struct TraitRecord {
    pub(super) inline_mod: Vec<String>,
    pub(super) trait_name: String,
    pub(super) methods: Vec<String>,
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
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct AstUseFact {
    pub segs: Vec<AstPathSeg>,
    pub local_name: Option<String>,
    pub scope: LexicalScope,
    pub is_pub: bool,
    pub is_glob: bool,
    pub is_local_mod_shadow: bool,
}

pub(super) struct RustFileSidecar {
    pub fn_returns: HashMap<String, FnReturnPair>,
    pub struct_fields: HashMap<(String, String), String>,
    pub fn_sig_types: Vec<(String, String, crate::model::Range)>,
    pub rel_facts: Vec<Option<AstRelFact>>,
    pub use_facts: Vec<AstUseFact>,
    pub inline_modules: Vec<Vec<String>>,
    pub type_defs: HashMap<(Vec<String>, String), TypeDefKind>,
    pub value_defs: HashMap<(Vec<String>, String), ValueDefKind>,
    pub scoped_enum_variants: HashMap<(Vec<String>, String, String), bool>,
    pub impl_records: Vec<ImplRecord>,
    pub trait_records: Vec<TraitRecord>,
    pub extern_crate_facts: Vec<(String, String)>,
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
            sidecars.push(RustFileSidecar {
                fn_returns: pf.fn_returns,
                struct_fields: pf.struct_fields,
                fn_sig_types: pf.fn_sig_types,
                rel_facts: pf.rel_facts,
                use_facts: pf.use_facts,
                inline_modules: pf.inline_modules,
                type_defs: pf.type_defs,
                value_defs: pf.value_defs,
                scoped_enum_variants: pf.scoped_enum_variants,
                impl_records: pf.impl_records,
                trait_records: pf.trait_records,
                extern_crate_facts: pf.extern_crate_facts,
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
        fn_returns: HashMap::new(),
        struct_fields: HashMap::new(),
        fn_sig_types: Vec::new(),
        rel_facts: Vec::new(),
        use_facts: Vec::new(),
        inline_modules: Vec::new(),
        type_defs: HashMap::new(),
        value_defs: HashMap::new(),
        scoped_enum_variants: HashMap::new(),
        impl_records: Vec::new(),
        trait_records: Vec::new(),
        extern_crate_facts: Vec::new(),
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

struct CrateMeta {
    crate_ident: String,
    has_cargo_toml: bool,
    dep_aliases: HashMap<String, String>,
    dep_crates: HashMap<String, bool>,
}

struct CargoLayout {
    file_crate: Vec<usize>,
    crates: Vec<CrateMeta>,
    file_mod_path: Vec<Vec<String>>,
    exact_crate_mods: HashMap<(usize, Vec<String>), ModLoc>,
    by_ident: HashMap<String, usize>,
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

type ParsedCargoToml = (
    bool,
    Option<String>,
    HashMap<String, String>,
    HashMap<String, bool>,
);

fn parse_cargo_toml_meta(
    toml_text: &str,
) -> (
    Option<String>,
    HashMap<String, String>,
    HashMap<String, bool>,
) {
    let mut pkg_name: Option<String> = None;
    let mut lib_name: Option<String> = None;
    let mut dep_aliases: HashMap<String, String> = HashMap::new();
    let mut dep_crates: HashMap<String, bool> = HashMap::new();
    let mut section = String::new();

    for raw_line in toml_text.lines() {
        let line = raw_line.split('#').next().unwrap_or("").trim();
        if line.is_empty() {
            continue;
        }
        if line.starts_with('[') && line.ends_with(']') {
            line[1..line.len() - 1].trim().clone_into(&mut section);
            continue;
        }
        let Some((lhs, rhs)) = line.split_once('=') else {
            continue;
        };
        let key = lhs.trim().trim_matches('"');
        let val = rhs.trim();
        match section.as_str() {
            "package" if key == "name" => {
                pkg_name = Some(val.trim_matches('"').replace('-', "_"));
            }
            "lib" if key == "name" => {
                lib_name = Some(val.trim_matches('"').replace('-', "_"));
            }
            sec if sec == "dependencies"
                || sec == "dev-dependencies"
                || sec == "build-dependencies"
                || sec.ends_with(".dependencies") =>
            {
                let alias = key.replace('-', "_");
                if let Some((_, pkg_tail)) = val.split_once("package") {
                    let after_eq = pkg_tail.trim_start().strip_prefix('=').unwrap_or(pkg_tail);
                    let target_pkg = after_eq
                        .trim_start()
                        .trim_start_matches('"')
                        .split('"')
                        .next()
                        .unwrap_or("")
                        .replace('-', "_");
                    if !target_pkg.is_empty() {
                        dep_aliases.insert(alias, target_pkg.clone());
                        dep_crates.insert(target_pkg, true);
                        continue;
                    }
                }
                dep_crates.insert(alias, true);
            }
            _ => {}
        }
    }
    (lib_name.or(pkg_name), dep_aliases, dep_crates)
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
enum UnitKey {
    Lib,
    Bin(String),
    Test(String),
    Example(String),
    Bench(String),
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

fn classify_rel_components(comps: &[String], pkg_has_lib: bool) -> ClassifiedRel {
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
    let parsed = sources
        .read(&toml_path)
        .ok()
        .and_then(|bytes| {
            (bytes.len() <= MAX_CARGO_TOML_BYTES)
                .then(|| String::from_utf8_lossy(&bytes).into_owned())
        })
        .map_or((false, None, HashMap::new(), HashMap::new()), |text| {
            let (name, aliases, deps) = parse_cargo_toml_meta(&text);
            (name.is_some(), name, aliases, deps)
        });
    cache.insert(dir.to_owned(), parsed.clone());
    parsed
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
        let meta = read_pkg_toml_cached(&dir, sources, cache);
        if meta.0 {
            return (dir, comps.iter().skip(depth).cloned().collect(), meta);
        }
    }
    let (prefix, rel) = clean_crate_prefix_and_rel(path);
    let meta = read_pkg_toml_cached(&prefix, sources, cache);
    (prefix, path_normal_comps(&rel), meta)
}

fn propagate_declared_mod_ownership(
    links: &[DeclaredModLink],
    is_unit_root: &[bool],
    file_crate: &mut [usize],
    file_mod_path: &mut [Vec<String>],
) {
    let n = file_crate.len();
    let mut outgoing: Vec<Vec<&DeclaredModLink>> = vec![Vec::new(); n];
    for link in links {
        outgoing[link.parent_idx].push(link);
    }
    let mut assigned = is_unit_root.to_vec();
    let mut queue = VecDeque::new();
    for (idx, &root) in is_unit_root.iter().enumerate() {
        if root {
            queue.push_back(idx);
        }
    }
    let mut run_bfs = |q: &mut VecDeque<usize>, assigned: &mut [bool]| {
        while let Some(parent_idx) = q.pop_front() {
            for link in &outgoing[parent_idx] {
                if is_unit_root[link.child_idx] || assigned[link.child_idx] {
                    continue;
                }
                assigned[link.child_idx] = true;
                file_crate[link.child_idx] = file_crate[parent_idx];
                let mut child_mod = file_mod_path[parent_idx].clone();
                child_mod.extend(link.inline_parents.iter().cloned());
                child_mod.push(link.mod_name.clone());
                file_mod_path[link.child_idx] = child_mod;
                q.push_back(link.child_idx);
            }
        }
    };
    run_bfs(&mut queue, &mut assigned);
    for (idx, outs) in outgoing.iter().enumerate() {
        if !outs.is_empty() && !assigned[idx] {
            assigned[idx] = true;
            queue.push_back(idx);
        }
    }
    run_bfs(&mut queue, &mut assigned);
}

fn strip_synthetic_common_dir(
    resolved_pkgs: &mut [(String, Vec<String>, ParsedCargoToml)],
    pkg_has_lib: &mut HashMap<String, bool>,
) {
    let any_toml = resolved_pkgs.iter().any(|(_, _, meta)| meta.0);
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
    base_ident: String,
    has_lib: bool,
    has_toml: bool,
    dep_aliases: HashMap<String, String>,
    mut unit_deps: HashMap<String, bool>,
) -> (CrateMeta, Option<String>) {
    let mut lib_ident = None;
    let crate_ident = match unit_key {
        UnitKey::Lib => {
            lib_ident = Some(base_ident.clone());
            base_ident
        }
        UnitKey::Bin(s) => {
            if has_lib {
                unit_deps.insert(base_ident.clone(), true);
            }
            format!("{base_ident}__bin_{s}")
        }
        UnitKey::Test(s) => {
            if has_lib {
                unit_deps.insert(base_ident.clone(), true);
            }
            format!("{base_ident}__test_{s}")
        }
        UnitKey::Example(s) => {
            if has_lib {
                unit_deps.insert(base_ident.clone(), true);
            }
            format!("{base_ident}__example_{s}")
        }
        UnitKey::Bench(s) => {
            if has_lib {
                unit_deps.insert(base_ident.clone(), true);
            }
            format!("{base_ident}__bench_{s}")
        }
    };
    let meta = CrateMeta {
        crate_ident,
        has_cargo_toml: has_toml,
        dep_aliases,
        dep_crates: unit_deps,
    };
    (meta, lib_ident)
}

impl CargoLayout {
    fn discover(
        files: &[String],
        sources: Sources<'_>,
        sidecars: &[RustFileSidecar],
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

        strip_synthetic_common_dir(&mut resolved_pkgs, &mut pkg_has_lib);

        let mut unit_to_id: HashMap<(String, UnitKey), usize> = HashMap::new();
        let mut crates: Vec<CrateMeta> = Vec::new();
        let mut by_ident: HashMap<String, usize> = HashMap::new();
        let mut file_crate: Vec<usize> = Vec::with_capacity(files.len());
        let mut file_mod_path: Vec<Vec<String>> = Vec::with_capacity(files.len());
        let mut is_unit_root: Vec<bool> = Vec::with_capacity(files.len());

        for (prefix, rel_comps, (has_toml, toml_name, dep_aliases, dep_crates)) in resolved_pkgs {
            let has_lib = pkg_has_lib.get(&prefix).copied().unwrap_or(false);
            let cls = classify_rel_components(&rel_comps, has_lib);
            let unit_key = cls.unit.unwrap_or(UnitKey::Lib);
            let fallback_ident = prefix
                .rsplit('/')
                .next()
                .filter(|s| !s.is_empty())
                .unwrap_or("crate")
                .to_owned();
            let base_ident = toml_name.unwrap_or(fallback_ident).replace('-', "_");

            let cid = if let Some(&existing) = unit_to_id.get(&(prefix.clone(), unit_key.clone())) {
                existing
            } else {
                let id = crates.len();
                let (meta, lib_ident) = build_unit_crate_meta(
                    &unit_key,
                    base_ident,
                    has_lib,
                    has_toml,
                    dep_aliases,
                    dep_crates,
                );
                if let Some(ident) = lib_ident {
                    by_ident.insert(ident, id);
                }
                crates.push(meta);
                unit_to_id.insert((prefix, unit_key), id);
                id
            };
            file_crate.push(cid);
            file_mod_path.push(cls.initial_mod_path);
            is_unit_root.push(cls.is_root);
        }

        propagate_declared_mod_ownership(
            declared_mod_links,
            &is_unit_root,
            &mut file_crate,
            &mut file_mod_path,
        );

        let mut exact_crate_mods: HashMap<(usize, Vec<String>), ModLoc> = HashMap::new();
        for (idx, mod_segs) in file_mod_path.iter().enumerate() {
            let cid = file_crate[idx];
            exact_crate_mods
                .entry((cid, mod_segs.clone()))
                .or_insert(ModLoc {
                    cid,
                    file_idx: idx,
                    inline_mod: Vec::new(),
                });
            for inline in &sidecars[idx].inline_modules {
                let mut full = mod_segs.clone();
                full.extend(inline.iter().cloned());
                exact_crate_mods.entry((cid, full)).or_insert(ModLoc {
                    cid,
                    file_idx: idx,
                    inline_mod: inline.clone(),
                });
            }
        }

        Self {
            file_crate,
            crates,
            file_mod_path,
            exact_crate_mods,
            by_ident,
        }
    }

    fn loc_full_mod_path(&self, loc: &ModLoc) -> Vec<String> {
        let mut full = self.file_mod_path[loc.file_idx].clone();
        full.extend(loc.inline_mod.iter().cloned());
        full
    }

    fn dep_crate_for_ident(&self, src_cid: usize, ident: &str) -> Option<usize> {
        let resolved_ident = self.crates[src_cid]
            .dep_aliases
            .get(ident)
            .map_or(ident, String::as_str);
        let &dep_cid = self.by_ident.get(resolved_ident)?;
        let allowed = !self.crates[src_cid].has_cargo_toml
            || self.crates[src_cid].dep_crates.contains_key(resolved_ident)
            || self.crates[src_cid].crate_ident == resolved_ident;
        allowed.then_some(dep_cid)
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

type FnReturnPair = (Option<String>, Option<String>);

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

type ReexportMap = HashMap<ModId, HashMap<String, UseBinding>>;
type GlobEdgeMap = HashMap<ModId, Vec<ModLoc>>;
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
    sidecars: &'a [RustFileSidecar],
    reexports: &'a ReexportMap,
    pub_glob_edges: &'a GlobEdgeMap,
    glob_memo: &'a GlobMemoMap,
}

#[derive(Debug, Clone, Copy)]
enum MethodImplTarget {
    Unique(usize),
    Ambiguous,
}

struct LinkTables<'a> {
    layout: &'a CargoLayout,
    sidecars: &'a [RustFileSidecar],
    type_methods: &'a HashMap<(TypeKey, String), MethodImplTarget>,
    local_self_methods: &'a HashMap<(usize, Vec<String>, String, String), MethodImplTarget>,
    trait_methods: &'a HashMap<(TypeKey, String), usize>,
    type_defs_unique_in_crate: &'a HashMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: &'a HashMap<(usize, String), Option<ModLoc>>,
    scoped_use_bindings: &'a [HashMap<(LexicalScope, String), UseBinding>],
    reexports: &'a ReexportMap,
    pub_glob_edges: &'a GlobEdgeMap,
    glob_memo: &'a GlobMemoMap,
    local_mod_globs: &'a [Vec<(LexicalScope, ModLoc)>],
    local_enum_globs: &'a [Vec<(LexicalScope, ModLoc, String)>],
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
    scoped_bindings: &'a [HashMap<(LexicalScope, String), UseBinding>],
    file_idx: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<&'a UseBinding> {
    let map = &scoped_bindings[file_idx];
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
    let mut visited: HashMap<ModId, bool> = HashMap::new();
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
        for (inline_mod, name) in sidecar.type_defs.keys() {
            if inline_mod == &loc.inline_mod {
                insert_glob_hit(&mut out, name.clone(), GlobHit::DirectDef(loc.clone()));
            }
        }
        for (inline_mod, name) in sidecar.value_defs.keys() {
            if inline_mod == &loc.inline_mod {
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

fn mod_loc_defines(sidecars: &[RustFileSidecar], loc: &ModLoc, name: &str) -> bool {
    let sc = &sidecars[loc.file_idx];
    let key = (loc.inline_mod.clone(), name.to_owned());
    sc.type_defs.contains_key(&key) || sc.value_defs.contains_key(&key)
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
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    let src_cid = layout.file_crate[src_idx];
    let mut cur_mod = layout.file_mod_path[src_idx].clone();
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
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    max_mod_end: usize,
    ctx: &ReexportCtx<'_>,
) -> Option<ModResolution> {
    let head = segs.first().map_or("", AstPathSeg::as_str);
    if is_std_or_prelude_root(head) {
        return None;
    }
    let src_cid = layout.file_crate[src_idx];
    let mut rel_base = layout.file_mod_path[src_idx].clone();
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
    let src_cid = layout.file_crate[src_idx];
    let max_mod_end = if require_item_tail {
        segs.len().saturating_sub(1).min(MAX_RUST_PATH_SEGMENTS)
    } else {
        segs.len().min(MAX_RUST_PATH_SEGMENTS)
    };
    if max_mod_end == 0 {
        return None;
    }

    match segs.first()? {
        AstPathSeg::ExternRoot => {
            resolve_extern_root_prefix(layout, src_cid, segs, max_mod_end, ctx)
        }
        AstPathSeg::Crate => resolve_crate_prefix_segs(layout, src_cid, segs, max_mod_end, ctx),
        AstPathSeg::SelfKw | AstPathSeg::SuperKw => {
            resolve_self_super_prefix_segs(layout, src_idx, inline_scope, segs, max_mod_end, ctx)
        }
        AstPathSeg::Ident {
            has_generics: false,
            ..
        } => resolve_ident_prefix_segs(layout, src_idx, inline_scope, segs, max_mod_end, ctx),
        AstPathSeg::Ident {
            has_generics: true, ..
        } => None,
    }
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
    scoped_use_bindings: Vec<HashMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_memo: GlobMemoMap,
    local_mod_globs: Vec<Vec<(LexicalScope, ModLoc)>>,
    local_enum_globs: Vec<Vec<(LexicalScope, ModLoc, String)>>,
}

struct UsePassState {
    scoped_use_bindings: Vec<HashMap<(LexicalScope, String), UseBinding>>,
    reexports: ReexportMap,
    pub_glob_edges: GlobEdgeMap,
    glob_seen: HashMap<(ModId, ModLoc), bool>,
    local_mod_globs: Vec<Vec<(LexicalScope, ModLoc)>>,
    local_glob_seen: Vec<HashMap<(LexicalScope, ModLoc), bool>>,
    pending_enum_globs: Vec<Vec<(LexicalScope, ModLoc, String)>>,
}

fn seed_extern_crate_bindings(
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
    scoped_use_bindings: &mut [HashMap<(LexicalScope, String), UseBinding>],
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

fn register_one_use_fact(
    idx: usize,
    uf: &AstUseFact,
    layout: &CargoLayout,
    empty_ctx: &ReexportCtx<'_>,
    state: &mut UsePassState,
) {
    if uf.is_local_mod_shadow {
        if let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty()) {
            state.scoped_use_bindings[idx]
                .insert((uf.scope.clone(), local.clone()), UseBinding::LocalShadow);
        }
        return;
    }
    let resolved = resolve_module_segs(
        layout,
        idx,
        &uf.scope.inline_mods,
        &uf.segs,
        false,
        empty_ctx,
    );
    if uf.is_glob {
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
                    res.loc,
                    res.tail[0].clone(),
                ));
            }
        }
        return;
    }
    let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty()) else {
        return;
    };
    let binding = match resolved {
        Some(res) if res.tail.is_empty() => UseBinding::Module(res.loc),
        Some(res) => UseBinding::Item {
            loc: res.loc,
            item_segs: res.tail,
        },
        None => UseBinding::External,
    };
    if uf.is_pub && uf.scope.block_ids.is_empty() {
        let mid = (idx, uf.scope.inline_mods.clone());
        state
            .reexports
            .entry(mid)
            .or_default()
            .insert(local.clone(), binding.clone());
    }
    state.scoped_use_bindings[idx].insert((uf.scope.clone(), local.clone()), binding);
}

fn resolve_reexports_map(
    raw_reexports: &ReexportMap,
    sidecars: &[RustFileSidecar],
    pub_glob_edges: &GlobEdgeMap,
) -> ReexportMap {
    let glob_memo = RefCell::new(HashMap::new());
    let ctx = ReexportCtx {
        sidecars,
        reexports: raw_reexports,
        pub_glob_edges,
        glob_memo: &glob_memo,
    };
    let mut out = HashMap::new();
    for (mid, map) in raw_reexports {
        let mut resolved = HashMap::new();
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
    pending: Vec<Vec<(LexicalScope, ModLoc, String)>>,
    sidecars: &[RustFileSidecar],
    ctx: &ReexportCtx<'_>,
) -> Vec<Vec<(LexicalScope, ModLoc, String)>> {
    let mut out = vec![Vec::new(); pending.len()];
    for (idx, entries) in pending.into_iter().enumerate() {
        for (scope, loc, name) in entries {
            if let ReexportOutcome::Resolved(eloc, etail) = follow_reexport_segs(&loc, &[name], ctx)
                && etail.len() == 1
                && let Some(TypeDefKind::Enum) = sidecars[eloc.file_idx]
                    .type_defs
                    .get(&(eloc.inline_mod.clone(), etail[0].clone()))
            {
                out[idx].push((scope, eloc, etail[0].clone()));
            }
        }
    }
    out
}

fn build_use_binding_tables(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
) -> UseTables {
    let n = files.len();
    let mut state = UsePassState {
        scoped_use_bindings: vec![HashMap::new(); n],
        reexports: HashMap::new(),
        pub_glob_edges: HashMap::new(),
        glob_seen: HashMap::new(),
        local_mod_globs: vec![Vec::new(); n],
        local_glob_seen: vec![HashMap::new(); n],
        pending_enum_globs: vec![Vec::new(); n],
    };
    seed_extern_crate_bindings(layout, sidecars, &mut state.scoped_use_bindings);

    let empty_reexports = HashMap::new();
    let empty_globs = HashMap::new();
    let empty_memo = RefCell::new(HashMap::new());
    let empty_ctx = ReexportCtx {
        sidecars,
        reexports: &empty_reexports,
        pub_glob_edges: &empty_globs,
        glob_memo: &empty_memo,
    };

    for (idx, sidecar) in sidecars.iter().enumerate() {
        for uf in &sidecar.use_facts {
            register_one_use_fact(idx, uf, layout, &empty_ctx, &mut state);
        }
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

    update_import_edge_targets(files, results, layout, sidecars, &ctx);

    for bindings in &mut state.scoped_use_bindings {
        for binding in bindings.values_mut() {
            let next = follow_use_binding_chain(binding.clone(), &ctx);
            *binding = next;
        }
    }
    let local_enum_globs = resolve_pending_enum_globs(state.pending_enum_globs, sidecars, &ctx);

    UseTables {
        scoped_use_bindings: state.scoped_use_bindings,
        reexports: resolved_reexports,
        pub_glob_edges: state.pub_glob_edges,
        glob_memo,
        local_mod_globs: state.local_mod_globs,
        local_enum_globs,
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
    sidecars: &[RustFileSidecar],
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
                    match follow_reexport_segs(&res.loc, &res.tail, ctx) {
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

fn mod_prefix_proper(anc: &[String], desc: &[String]) -> bool {
    anc.len() < desc.len() && anc.iter().zip(desc).all(|(a, b)| a == b)
}

struct GlobLookupCtx<'a> {
    layout: &'a CargoLayout,
    ctx: &'a ReexportCtx<'a>,
    scoped_use_bindings: &'a [HashMap<(LexicalScope, String), UseBinding>],
    local_mod_globs: &'a [Vec<(LexicalScope, ModLoc)>],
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

fn candidate_from_glob_target(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    target_loc: &ModLoc,
    name: &str,
) -> Option<UseBinding> {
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
        return Some(follow_use_binding_chain(b.clone(), gctx.ctx));
    }
    if let Some(hit) = lookup_glob_export(&mid, name, gctx.ctx) {
        return match hit {
            GlobHit::DirectDef(dloc) => Some(UseBinding::Item {
                loc: dloc,
                item_segs: vec![name.to_owned()],
            }),
            GlobHit::Reexport(b) => Some(follow_use_binding_chain(b, gctx.ctx)),
            GlobHit::Ambiguous => Some(UseBinding::External),
        };
    }
    let caller_cid = gctx.layout.file_crate[src_idx];
    let target_full = gctx.layout.loc_full_mod_path(target_loc);
    let mut caller_full = gctx.layout.file_mod_path[src_idx].clone();
    caller_full.extend(scope.inline_mods.iter().cloned());
    if target_loc.cid == caller_cid && mod_prefix_proper(&target_full, &caller_full) {
        let anc_key = LexicalScope {
            inline_mods: target_loc.inline_mod.clone(),
            block_ids: Vec::new(),
        };
        if let Some(b) =
            gctx.scoped_use_bindings[target_loc.file_idx].get(&(anc_key, name.to_owned()))
        {
            return Some(b.clone());
        }
    }
    None
}

fn resolve_ident_through_local_globs(
    gctx: &GlobLookupCtx<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    name: &str,
) -> Option<UseBinding> {
    let globs = gctx.local_mod_globs.get(src_idx)?;
    let mut chosen: Option<UseBinding> = None;
    for (gscope, target_loc) in globs {
        if gscope.inline_mods != scope.inline_mods
            || !block_scope_encloses(&gscope.block_ids, &scope.block_ids)
        {
            continue;
        }
        let Some(cand) = candidate_from_glob_target(gctx, src_idx, scope, target_loc, name) else {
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

struct TypeAndMethodRegistries {
    type_methods: HashMap<(TypeKey, String), MethodImplTarget>,
    local_self_methods: HashMap<(usize, Vec<String>, String, String), MethodImplTarget>,
    trait_methods: HashMap<(TypeKey, String), usize>,
    type_defs_unique_in_crate: HashMap<(usize, String), Option<TypeKey>>,
    func_defs_unique_in_crate: HashMap<(usize, String), Option<ModLoc>>,
    crate_enum_variants_unique: HashMap<(usize, String, String), Option<ModLoc>>,
    fn_returns: HashMap<(usize, String), FnReturnPair>,
    struct_fields: HashMap<(String, String), String>,
    cross_file_impls: Vec<(usize, usize, String, String)>,
}

fn resolve_impl_target_type_key(
    gctx: &GlobLookupCtx<'_>,
    impl_file: usize,
    rec: &ImplRecord,
    unique_types: &HashMap<(usize, String), Option<TypeKey>>,
) -> Option<TypeKey> {
    if rec.target_name.is_empty() || is_builtin_type(&rec.target_name) {
        return None;
    }
    let sidecars = gctx.ctx.sidecars;
    if rec.target_segs.len() <= 1 {
        let local_key = (rec.scope.inline_mods.clone(), rec.target_name.clone());
        if let Some(kind) = sidecars[impl_file].type_defs.get(&local_key) {
            return matches!(kind, TypeDefKind::Struct | TypeDefKind::Enum).then(|| {
                (
                    impl_file,
                    rec.scope.inline_mods.clone(),
                    rec.target_name.clone(),
                )
            });
        }
        let binding = lookup_use_binding(
            gctx.scoped_use_bindings,
            impl_file,
            &rec.scope,
            &rec.target_name,
        )
        .cloned()
        .or_else(|| {
            resolve_ident_through_local_globs(gctx, impl_file, &rec.scope, &rec.target_name)
        });
        if let Some(b) = binding {
            if let UseBinding::Item { loc, item_segs } = b
                && item_segs.len() == 1
                && let Some(TypeDefKind::Struct | TypeDefKind::Enum) = sidecars[loc.file_idx]
                    .type_defs
                    .get(&(loc.inline_mod.clone(), item_segs[0].clone()))
            {
                return Some((loc.file_idx, loc.inline_mod, item_segs[0].clone()));
            }
            return None;
        }
        let cid = gctx.layout.file_crate[impl_file];
        if !gctx.layout.crates[cid].has_cargo_toml
            && let Some(Some(tkey)) = unique_types.get(&(cid, rec.target_name.clone()))
            && let Some(TypeDefKind::Struct | TypeDefKind::Enum) = sidecars[tkey.0]
                .type_defs
                .get(&(tkey.1.clone(), tkey.2.clone()))
        {
            return Some(tkey.clone());
        }
        return None;
    }

    let (loc, tail) = resolve_qualified_item_segs(gctx, impl_file, &rec.scope, &rec.target_segs)?;
    if tail.len() == 1
        && let Some(TypeDefKind::Struct | TypeDefKind::Enum) = sidecars[loc.file_idx]
            .type_defs
            .get(&(loc.inline_mod.clone(), tail[0].clone()))
    {
        return Some((loc.file_idx, loc.inline_mod, tail[0].clone()));
    }
    None
}

fn record_method_target(
    map: &mut HashMap<(TypeKey, String), MethodImplTarget>,
    key: (TypeKey, String),
    impl_file: usize,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(MethodImplTarget::Unique(impl_file));
        }
        Entry::Occupied(mut o) => {
            o.insert(MethodImplTarget::Ambiguous);
        }
    }
}

fn record_local_self_method(
    map: &mut HashMap<(usize, Vec<String>, String, String), MethodImplTarget>,
    key: (usize, Vec<String>, String, String),
    impl_file: usize,
) {
    use std::collections::hash_map::Entry;
    match map.entry(key) {
        Entry::Vacant(v) => {
            v.insert(MethodImplTarget::Unique(impl_file));
        }
        Entry::Occupied(mut o) => {
            o.insert(MethodImplTarget::Ambiguous);
        }
    }
}

fn index_sidecar_defs_into_registries(
    idx: usize,
    cid: usize,
    sc: &RustFileSidecar,
    reg: &mut TypeAndMethodRegistries,
) {
    for (k, pair) in &sc.fn_returns {
        reg.fn_returns
            .entry((cid, k.clone()))
            .or_insert_with(|| pair.clone());
    }
    for (k, v) in &sc.struct_fields {
        reg.struct_fields.insert(k.clone(), v.clone());
    }
    for ((inline_mod, name), kind) in &sc.type_defs {
        if matches!(
            kind,
            TypeDefKind::Struct | TypeDefKind::Enum | TypeDefKind::Trait
        ) {
            let tkey = (idx, inline_mod.clone(), name.clone());
            match reg.type_defs_unique_in_crate.entry((cid, name.clone())) {
                std::collections::hash_map::Entry::Vacant(v) => {
                    v.insert(Some(tkey));
                }
                std::collections::hash_map::Entry::Occupied(mut o) => {
                    o.insert(None);
                }
            }
        }
    }
    for ((inline_mod, name), kind) in &sc.value_defs {
        if *kind == ValueDefKind::Function {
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
                    o.insert(None);
                }
            }
        }
    }
    for (inline_mod, ename, vname) in sc.scoped_enum_variants.keys() {
        let mloc = ModLoc {
            cid,
            file_idx: idx,
            inline_mod: inline_mod.clone(),
        };
        let vkey = (cid, ename.clone(), vname.clone());
        match reg.crate_enum_variants_unique.entry(vkey) {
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
    for tr in &sc.trait_records {
        let tkey = (idx, tr.inline_mod.clone(), tr.trait_name.clone());
        for m in &tr.methods {
            reg.trait_methods.insert((tkey.clone(), m.clone()), idx);
        }
    }
}

fn build_type_and_method_registries(
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
    use_tables: &UseTables,
) -> TypeAndMethodRegistries {
    let mut reg = TypeAndMethodRegistries {
        type_methods: HashMap::new(),
        local_self_methods: HashMap::new(),
        trait_methods: HashMap::new(),
        type_defs_unique_in_crate: HashMap::new(),
        func_defs_unique_in_crate: HashMap::new(),
        crate_enum_variants_unique: HashMap::new(),
        fn_returns: HashMap::new(),
        struct_fields: HashMap::new(),
        cross_file_impls: Vec::new(),
    };

    for (idx, sc) in sidecars.iter().enumerate() {
        index_sidecar_defs_into_registries(idx, layout.file_crate[idx], sc, &mut reg);
    }

    let rctx = ReexportCtx {
        sidecars,
        reexports: &use_tables.reexports,
        pub_glob_edges: &use_tables.pub_glob_edges,
        glob_memo: &use_tables.glob_memo,
    };
    let gctx = GlobLookupCtx {
        layout,
        ctx: &rctx,
        scoped_use_bindings: &use_tables.scoped_use_bindings,
        local_mod_globs: &use_tables.local_mod_globs,
    };

    for (impl_file, sc) in sidecars.iter().enumerate() {
        for rec in &sc.impl_records {
            let resolved_tkey =
                resolve_impl_target_type_key(&gctx, impl_file, rec, &reg.type_defs_unique_in_crate);
            for m in &rec.methods {
                record_local_self_method(
                    &mut reg.local_self_methods,
                    (
                        impl_file,
                        rec.scope.inline_mods.clone(),
                        rec.target_name.clone(),
                        m.clone(),
                    ),
                    impl_file,
                );
                if let Some(tkey) = resolved_tkey.as_ref() {
                    record_method_target(
                        &mut reg.type_methods,
                        (tkey.clone(), m.clone()),
                        impl_file,
                    );
                    if tkey.0 != impl_file {
                        reg.cross_file_impls
                            .push((tkey.0, impl_file, tkey.2.clone(), m.clone()));
                    }
                }
            }
        }
    }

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

fn apply_receiver_field_or_init_hints(
    layout: &CargoLayout,
    rel: &mut Relationship,
    src_cid: usize,
    struct_fields: &HashMap<(String, String), String>,
    fn_returns: &HashMap<(usize, String), FnReturnPair>,
    crate_enum_variants_unique: &HashMap<(usize, String, String), Option<ModLoc>>,
) {
    if let (Some(self_ty), Some(self_fld)) = (
        rel.annotations
            .get("self_type")
            .and_then(Value::as_str)
            .map(str::to_owned),
        rel.annotations
            .get("self_field")
            .and_then(Value::as_str)
            .map(str::to_owned),
    ) && let Some(field_ty) = struct_fields.get(&(self_ty, self_fld))
    {
        let method = rel
            .target_symbol
            .rsplit_once('.')
            .map_or(rel.target_symbol.as_str(), |(_, m)| m)
            .to_owned();
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(field_ty.clone()));
        rel.target_symbol = format!("{field_ty}.{method}");
    } else if let Some(init) = rel
        .annotations
        .get("receiver_init")
        .and_then(Value::as_str)
        .map(str::to_owned)
        && let Some(recv_ty) = resolve_init_type(
            layout,
            src_cid,
            &init,
            struct_fields,
            fn_returns,
            crate_enum_variants_unique,
        )
    {
        let method = rel
            .target_symbol
            .rsplit_once('.')
            .map_or(rel.target_symbol.as_str(), |(_, m)| m)
            .to_owned();
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(recv_ty.clone()));
        rel.target_symbol = format!("{recv_ty}.{method}");
    }
}

fn set_module_path_ann(rel: &mut Relationship, module_path: Option<&str>) {
    if let Some(mp) = module_path.filter(|s| !s.is_empty()) {
        rel.annotations
            .insert("module_path".to_owned(), Value::String(mp.to_owned()));
    }
}

fn bind_two_seg_item(
    tables: &LinkTables<'_>,
    rel: &mut Relationship,
    loc: &ModLoc,
    owner: &str,
    member: &str,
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

    match sc
        .type_defs
        .get(&(loc.inline_mod.clone(), owner.to_owned()))
    {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel.relationship_type == RelationshipType::Calls {
                let mkey = (
                    (loc.file_idx, loc.inline_mod.clone(), owner.to_owned()),
                    member.to_owned(),
                );
                match tables.type_methods.get(&mkey) {
                    Some(MethodImplTarget::Unique(impl_file)) => {
                        set_module_path_ann(rel, module_path);
                        if !is_builtin_type(owner) {
                            rel.annotations.insert(
                                "receiver_type".to_owned(),
                                Value::String(owner.to_owned()),
                            );
                        }
                        Some(*impl_file)
                    }
                    Some(MethodImplTarget::Ambiguous) | None => None,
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

fn bind_resolved_item(
    tables: &LinkTables<'_>,
    rel: &mut Relationship,
    loc: &ModLoc,
    final_tail: &[String],
    module_path: Option<&str>,
) -> Option<usize> {
    if final_tail.is_empty() || final_tail.len() >= 3 {
        return None;
    }
    if final_tail.len() == 2 {
        return bind_two_seg_item(
            tables,
            rel,
            loc,
            &final_tail[0],
            &final_tail[1],
            module_path,
        );
    }
    let single = &final_tail[0];
    if rel.relationship_type == RelationshipType::Calls {
        match tables.sidecars[loc.file_idx]
            .value_defs
            .get(&(loc.inline_mod.clone(), single.clone()))
        {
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
        has_generics: false,
    }) = segs.first()
        && let Some(binding) = lookup_use_binding(gctx.scoped_use_bindings, src_idx, scope, head)
            .cloned()
            .or_else(|| resolve_ident_through_local_globs(gctx, src_idx, scope, head))
    {
        match binding {
            UseBinding::Module(loc) => {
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
                return match follow_reexport_segs(&mod_loc, &tail, gctx.ctx) {
                    ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
                    ReexportOutcome::Unresolved => None,
                };
            }
            UseBinding::Item { loc, item_segs } => {
                let mut combined = item_segs;
                combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
                return match follow_reexport_segs(&loc, &combined, gctx.ctx) {
                    ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
                    ReexportOutcome::Unresolved => None,
                };
            }
            UseBinding::External | UseBinding::LocalShadow => return None,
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
    match follow_reexport_segs(&res.loc, &res.tail, gctx.ctx) {
        ReexportOutcome::Resolved(floc, ftail) => Some((floc, ftail)),
        ReexportOutcome::Unresolved => None,
    }
}

fn dispatch_use_binding_for_rel(
    tables: &LinkTables<'_>,
    binding: &UseBinding,
    segs: &[AstPathSeg],
    has_generics: bool,
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
) -> Option<usize> {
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
            match follow_reexport_segs(&mod_loc, &tail, ctx) {
                ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                    tables,
                    rel,
                    &final_loc,
                    &final_tail,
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
            match follow_reexport_segs(loc, &combined, ctx) {
                ReexportOutcome::Resolved(final_loc, final_tail) => {
                    bind_resolved_item(tables, rel, &final_loc, &final_tail, None)
                }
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
    if segs.len() != 2 {
        return DirectStep::FallThrough;
    }
    let left = segs[0].as_str();
    let right = segs[1].as_str();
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
    let key = (
        src_idx,
        scope.inline_mods.clone(),
        left.to_owned(),
        right.to_owned(),
    );
    match tables.local_self_methods.get(&key) {
        Some(MethodImplTarget::Unique(f)) => {
            rel.target_symbol = format!("{left}.{right}");
            if !is_builtin_type(left) {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
            }
            DirectStep::Handled(Some(*f))
        }
        Some(MethodImplTarget::Ambiguous) => {
            rel.target_symbol = format!("{left}.{right}");
            DirectStep::Handled(None)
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

fn try_resolve_local_or_glob_head(
    tables: &LinkTables<'_>,
    src_idx: usize,
    scope: &LexicalScope,
    segs: &[AstPathSeg],
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
) -> DirectStep {
    let Some(AstPathSeg::Ident {
        name: head_name,
        has_generics,
    }) = segs.first()
    else {
        return DirectStep::FallThrough;
    };
    if segs.len() <= 2 {
        let here = ModLoc {
            cid: tables.layout.file_crate[src_idx],
            file_idx: src_idx,
            inline_mod: scope.inline_mods.clone(),
        };
        if mod_loc_defines(tables.sidecars, &here, head_name) {
            let tail = segs_to_strings(segs.iter());
            return DirectStep::Handled(bind_resolved_item(tables, rel, &here, &tail, None));
        }
    }
    if segs.len() == 1
        && !has_generics
        && let DirectStep::Handled(res) =
            try_resolve_enum_glob_call(tables, src_idx, scope, head_name, rel)
    {
        return DirectStep::Handled(res);
    }
    let gctx = GlobLookupCtx {
        layout: tables.layout,
        ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
    };
    if let Some(binding) = resolve_ident_through_local_globs(&gctx, src_idx, scope, head_name) {
        return DirectStep::Handled(dispatch_use_binding_for_rel(
            tables,
            &binding,
            segs,
            *has_generics,
            rel,
            ctx,
        ));
    }
    DirectStep::FallThrough
}

fn resolve_scoped_rel_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    fact: &AstRelFact,
    rel: &mut Relationship,
) -> Option<usize> {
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
    if let Some(AstPathSeg::Ident {
        name: head_name,
        has_generics,
    }) = segs.first()
        && let Some(binding) =
            lookup_use_binding(tables.scoped_use_bindings, src_idx, scope, head_name)
    {
        return dispatch_use_binding_for_rel(tables, binding, segs, *has_generics, rel, &ctx);
    }

    if let DirectStep::Handled(hit) =
        try_resolve_local_or_glob_head(tables, src_idx, scope, segs, rel, &ctx)
    {
        return hit;
    }

    if let Some(res) =
        resolve_module_segs(tables.layout, src_idx, &scope.inline_mods, segs, true, &ctx)
    {
        return match follow_reexport_segs(&res.loc, &res.tail, &ctx) {
            ReexportOutcome::Resolved(final_loc, final_tail) => bind_resolved_item(
                tables,
                rel,
                &final_loc,
                &final_tail,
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
    let gctx = GlobLookupCtx {
        layout: tables.layout,
        ctx: &ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
    };
    if let Some(AstPathSeg::Ident {
        name: head_name,
        has_generics,
    }) = segs.first()
        && let Some(binding) =
            lookup_use_binding(tables.scoped_use_bindings, src_idx, scope, head_name)
                .cloned()
                .or_else(|| resolve_ident_through_local_globs(&gctx, src_idx, scope, head_name))
    {
        match binding {
            UseBinding::Module(loc) if !*has_generics && segs.len() >= 2 => {
                let base_mod = tables.layout.loc_full_mod_path(&loc);
                let (mod_loc, tail_start) = if let Some((sub_loc, k)) =
                    tables.layout.longest_mod_match(
                        loc.cid,
                        &base_mod,
                        segs,
                        1,
                        segs.len().saturating_sub(2),
                        &ctx,
                    ) {
                    (sub_loc, 1 + k)
                } else {
                    (loc, 1)
                };
                let tail = segs_to_strings(segs.iter().skip(tail_start));
                let label = tables.layout.loc_full_mod_path(&mod_loc).join(".");
                if let ReexportOutcome::Resolved(floc, ftail) =
                    follow_reexport_segs(&mod_loc, &tail, &ctx)
                    && ftail.len() == 1
                {
                    return (
                        Some(floc),
                        ftail[0].clone(),
                        (!label.is_empty()).then_some(label),
                    );
                }
                return (None, last, None);
            }
            UseBinding::Item { loc, item_segs } => {
                let mut combined = item_segs;
                combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
                if let ReexportOutcome::Resolved(floc, ftail) =
                    follow_reexport_segs(&loc, &combined, &ctx)
                    && let Some(name) = ftail.last().cloned()
                {
                    return (Some(floc), name, None);
                }
                return (None, last, None);
            }
            UseBinding::External | UseBinding::LocalShadow | UseBinding::Module(_) => {
                return (None, last, None);
            }
        }
    }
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
    if let Some(res) =
        resolve_module_segs(tables.layout, src_idx, &scope.inline_mods, segs, true, &ctx)
        && let ReexportOutcome::Resolved(floc, ftail) =
            follow_reexport_segs(&res.loc, &res.tail, &ctx)
        && ftail.len() == 1
    {
        return (Some(floc), ftail[0].clone(), res.module_path);
    }
    (None, last, None)
}

fn resolve_trait_qualified_rel_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    fact: &AstRelFact,
    rel: &mut Relationship,
) -> Option<usize> {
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
    if !*type_is_type_param {
        if *via_self && type_segs.len() == 1 {
            let tname = type_segs[0].as_str();
            let lkey = (
                src_idx,
                scope.inline_mods.clone(),
                tname.to_owned(),
                member.clone(),
            );
            if let Some(MethodImplTarget::Unique(f)) = tables.local_self_methods.get(&lkey) {
                rel.target_symbol = format!("{tname}.{member}");
                if !is_builtin_type(tname) {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(tname.to_owned()));
                }
                return Some(*f);
            }
        }
        let (type_loc_opt, type_name, type_mod_opt) =
            resolve_nominal_path(tables, src_idx, scope, type_segs);
        if let Some(tloc) = type_loc_opt.as_ref()
            && let Some(TypeDefKind::Struct | TypeDefKind::Enum) = tables.sidecars[tloc.file_idx]
                .type_defs
                .get(&(tloc.inline_mod.clone(), type_name.clone()))
        {
            let mkey = (
                (tloc.file_idx, tloc.inline_mod.clone(), type_name.clone()),
                member.clone(),
            );
            match tables.type_methods.get(&mkey) {
                Some(MethodImplTarget::Unique(impl_file)) => {
                    rel.target_symbol = format!("{type_name}.{member}");
                    if !is_builtin_type(&type_name) {
                        rel.annotations
                            .insert("receiver_type".to_owned(), Value::String(type_name));
                    }
                    set_module_path_ann(rel, type_mod_opt.as_deref());
                    return Some(*impl_file);
                }
                Some(MethodImplTarget::Ambiguous) => {
                    rel.target_symbol = format!("{type_name}.{member}");
                    return None;
                }
                None => {}
            }
        }
    }
    if let Some(tr_loc) = trait_loc_opt.as_ref()
        && let Some(&tr_file) = tables.trait_methods.get(&(
            (
                tr_loc.file_idx,
                tr_loc.inline_mod.clone(),
                trait_name.clone(),
            ),
            member.clone(),
        ))
    {
        rel.target_symbol = format!("{trait_name}.{member}");
        if !trait_name.is_empty() && !is_builtin_type(&trait_name) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(trait_name));
        }
        set_module_path_ann(rel, trait_mod_opt.as_deref());
        return Some(tr_file);
    }
    if trait_name.is_empty() {
        rel.target_symbol.clone_from(member);
    } else {
        rel.target_symbol = format!("{trait_name}.{member}");
    }
    None
}

fn resolve_strict_method_or_type(
    tables: &LinkTables<'_>,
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
    match sc
        .type_defs
        .get(&(loc.inline_mod.clone(), owner.to_owned()))
    {
        Some(TypeDefKind::Struct | TypeDefKind::Enum) => {
            if rel_type == RelationshipType::Calls {
                let mkey = (
                    (loc.file_idx, loc.inline_mod.clone(), owner.to_owned()),
                    member.to_owned(),
                );
                match tables.type_methods.get(&mkey) {
                    Some(MethodImplTarget::Unique(f)) => Some(*f),
                    Some(MethodImplTarget::Ambiguous) | None => None,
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

fn resolve_unique_dep_receiver_method(
    tables: &LinkTables<'_>,
    src_cid: usize,
    left: &str,
    right: &str,
    rel_type: RelationshipType,
) -> Option<usize> {
    if tables
        .type_defs_unique_in_crate
        .contains_key(&(src_cid, left.to_owned()))
    {
        return None;
    }
    let mut matched: Option<&TypeKey> = None;
    for dep_ident in tables.layout.crates[src_cid].dep_crates.keys() {
        let Some(&dep_cid) = tables.layout.by_ident.get(dep_ident) else {
            continue;
        };
        if dep_cid == src_cid {
            continue;
        }
        match tables
            .type_defs_unique_in_crate
            .get(&(dep_cid, left.to_owned()))
        {
            None => {}
            Some(None) => return None,
            Some(Some(tkey)) => {
                if matched.is_some_and(|prev| prev != tkey) {
                    return None;
                }
                matched = Some(tkey);
            }
        }
    }
    let tkey = matched?;
    let uloc = ModLoc {
        cid: tables.layout.file_crate[tkey.0],
        file_idx: tkey.0,
        inline_mod: tkey.1.clone(),
    };
    resolve_strict_method_or_type(tables, &uloc, &tkey.2, right, rel_type)
}

fn resolve_unfactored_dotted(
    tables: &LinkTables<'_>,
    src_idx: usize,
    left: &str,
    right: &str,
    rel: &mut Relationship,
    ctx: &ReexportCtx<'_>,
) -> Option<usize> {
    let src_cid = tables.layout.file_crate[src_idx];
    let root_scope = LexicalScope::default();
    let gctx = GlobLookupCtx {
        layout: tables.layout,
        ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
    };
    if let Some(binding) =
        lookup_use_binding(tables.scoped_use_bindings, src_idx, &root_scope, left)
            .cloned()
            .or_else(|| resolve_ident_through_local_globs(&gctx, src_idx, &root_scope, left))
    {
        let (use_loc, combined) = match binding {
            UseBinding::External | UseBinding::LocalShadow => return None,
            UseBinding::Module(loc) => (loc, vec![right.to_owned()]),
            UseBinding::Item { loc, mut item_segs } => {
                item_segs.push(right.to_owned());
                (loc, item_segs)
            }
        };
        let ReexportOutcome::Resolved(floc, fsegs) = follow_reexport_segs(&use_loc, &combined, ctx)
        else {
            return None;
        };
        if fsegs.len() == 2 {
            let joined = format!("{}.{}", fsegs[0], fsegs[1]);
            if joined != rel.target_symbol {
                rel.target_symbol = joined;
            }
            return resolve_strict_method_or_type(
                tables,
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

    let here = ModLoc {
        cid: src_cid,
        file_idx: src_idx,
        inline_mod: Vec::new(),
    };
    if let Some(fidx) =
        resolve_strict_method_or_type(tables, &here, left, right, rel.relationship_type)
    {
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
        return resolve_strict_method_or_type(tables, &uloc, &tkey.2, right, rel.relationship_type);
    }
    if rel.annotations.contains_key("receiver_type") {
        return resolve_unique_dep_receiver_method(
            tables,
            src_cid,
            left,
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
    let src_cid = tables.layout.file_crate[src_idx];
    let tgt = rel.target_symbol.clone();
    let ctx = reexport_ctx_from_tables(tables);
    if let Some((left, right)) = tgt.split_once('.') {
        return resolve_unfactored_dotted(tables, src_idx, left, right, rel, &ctx);
    }
    let root_scope = LexicalScope::default();
    let gctx = GlobLookupCtx {
        layout: tables.layout,
        ctx: &ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
    };
    if let Some(binding) =
        lookup_use_binding(tables.scoped_use_bindings, src_idx, &root_scope, &tgt)
            .cloned()
            .or_else(|| resolve_ident_through_local_globs(&gctx, src_idx, &root_scope, &tgt))
    {
        return match binding {
            UseBinding::External | UseBinding::LocalShadow => None,
            UseBinding::Module(loc) => Some(loc.file_idx),
            UseBinding::Item { loc, item_segs } => {
                let ReexportOutcome::Resolved(floc, fsegs) =
                    follow_reexport_segs(&loc, &item_segs, &ctx)
                else {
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
    let here = ModLoc {
        cid: src_cid,
        file_idx: src_idx,
        inline_mod: Vec::new(),
    };
    if mod_loc_defines(tables.sidecars, &here, &tgt) {
        return Some(src_idx);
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
    let gctx = GlobLookupCtx {
        layout: tables.layout,
        ctx: &ctx,
        scoped_use_bindings: tables.scoped_use_bindings,
        local_mod_globs: tables.local_mod_globs,
    };
    if let Some(b) = lookup_use_binding(tables.scoped_use_bindings, idx, &root_scope, bare)
        .cloned()
        .or_else(|| resolve_ident_through_local_globs(&gctx, idx, &root_scope, bare))
    {
        return match b {
            UseBinding::Module(loc) | UseBinding::Item { loc, .. } => Some(loc.file_idx),
            UseBinding::External | UseBinding::LocalShadow => None,
        };
    }
    if tables.sidecars[idx]
        .type_defs
        .contains_key(&(Vec::new(), bare.to_owned()))
    {
        return Some(idx);
    }
    let src_cid = tables.layout.file_crate[idx];
    tables
        .type_defs_unique_in_crate
        .get(&(src_cid, bare.to_owned()))
        .and_then(|o| o.as_ref().map(|t| t.0))
}

fn link_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    sources: Sources<'_>,
    sidecars: &[RustFileSidecar],
) {
    reset_link_work_steps();
    let (file_cfgs, file_is_test, declared_links) =
        propagate_out_of_file_module_cfgs(files, results);
    let layout = CargoLayout::discover(files, sources, sidecars, &declared_links);
    let use_tables = build_use_binding_tables(files, results, &layout, sidecars);
    let reg = build_type_and_method_registries(&layout, sidecars, &use_tables);
    emit_cross_file_impl_defines(files, results, &reg, &file_cfgs, &file_is_test);

    let tables = LinkTables {
        layout: &layout,
        sidecars,
        type_methods: &reg.type_methods,
        local_self_methods: &reg.local_self_methods,
        trait_methods: &reg.trait_methods,
        type_defs_unique_in_crate: &reg.type_defs_unique_in_crate,
        func_defs_unique_in_crate: &reg.func_defs_unique_in_crate,
        scoped_use_bindings: &use_tables.scoped_use_bindings,
        reexports: &use_tables.reexports,
        pub_glob_edges: &use_tables.pub_glob_edges,
        glob_memo: &use_tables.glob_memo,
        local_mod_globs: &use_tables.local_mod_globs,
        local_enum_globs: &use_tables.local_enum_globs,
    };

    for (idx, result) in results.iter_mut().enumerate() {
        let src_path = &files[idx];
        let src_cid = layout.file_crate[idx];
        for (rel_idx, rel) in result.relationships.iter_mut().enumerate() {
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            if rel.relationship_type == RelationshipType::Imports {
                continue;
            }
            apply_receiver_field_or_init_hints(
                &layout,
                rel,
                src_cid,
                &reg.struct_fields,
                &reg.fn_returns,
                &reg.crate_enum_variants_unique,
            );
            rel.target_symbol = rel.target_symbol.replace("::", ".");

            if matches!(
                rel.relationship_type,
                RelationshipType::Calls
                    | RelationshipType::Creates
                    | RelationshipType::References
                    | RelationshipType::Implementation
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            ) {
                let fact = sidecars[idx]
                    .rel_facts
                    .get(rel_idx)
                    .and_then(Option::as_ref);
                let resolved_file = match fact {
                    Some(AstRelFact::ScopedPath { .. }) => {
                        let Some(f) = fact else { continue };
                        resolve_scoped_rel_fact(&tables, idx, f, rel)
                    }
                    Some(AstRelFact::TraitQualified { .. }) => {
                        let Some(f) = fact else { continue };
                        resolve_trait_qualified_rel_fact(&tables, idx, f, rel)
                    }
                    None => resolve_unfactored_rel(&tables, idx, rel),
                };

                if let Some(fidx) = resolved_file {
                    rel.target_file = Some(files[fidx].clone());
                } else if matches!(
                    rel.relationship_type,
                    RelationshipType::Calls | RelationshipType::References
                ) {
                    rel.target_file = None;
                }
            }
        }

        let mut sig_refs = Vec::new();
        for (src_qual, bare, sym_range) in &sidecars[idx].fn_sig_types {
            if let Some(fidx) = resolve_sig_type_file(&tables, idx, bare.as_str()) {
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
}

fn lookup_fn_return_in_crate_or_deps<'a>(
    layout: &CargoLayout,
    src_cid: usize,
    key: &str,
    fn_returns: &'a HashMap<(usize, String), FnReturnPair>,
) -> Option<&'a FnReturnPair> {
    if let Some(pair) = fn_returns.get(&(src_cid, key.to_owned())) {
        return Some(pair);
    }
    let mut matched: Option<&FnReturnPair> = None;
    for dep_ident in layout.crates[src_cid].dep_crates.keys() {
        let Some(&dep_cid) = layout.by_ident.get(dep_ident) else {
            continue;
        };
        if dep_cid == src_cid {
            continue;
        }
        if let Some(pair) = fn_returns.get(&(dep_cid, key.to_owned())) {
            if matched.is_some_and(|prev| prev != pair) {
                return None;
            }
            matched = Some(pair);
        }
    }
    matched
}

fn has_unique_enum_variant_in_crate_or_deps(
    layout: &CargoLayout,
    src_cid: usize,
    ename: &str,
    vname: &str,
    variants: &HashMap<(usize, String, String), Option<ModLoc>>,
) -> bool {
    let key = (src_cid, ename.to_owned(), vname.to_owned());
    if let Some(entry) = variants.get(&key) {
        return entry.is_some();
    }
    let mut matched = None;
    for dep_ident in layout.crates[src_cid].dep_crates.keys() {
        let Some(&dep_cid) = layout.by_ident.get(dep_ident) else {
            continue;
        };
        if dep_cid == src_cid {
            continue;
        }
        let dkey = (dep_cid, ename.to_owned(), vname.to_owned());
        match variants.get(&dkey) {
            None => {}
            Some(None) => return false,
            Some(Some(loc)) => {
                if matched.is_some_and(|prev| prev != loc) {
                    return false;
                }
                matched = Some(loc);
            }
        }
    }
    matched.is_some()
}

fn resolve_init_type(
    layout: &CargoLayout,
    cid: usize,
    init: &str,
    struct_fields: &HashMap<(String, String), String>,
    fn_returns: &HashMap<(usize, String), FnReturnPair>,
    crate_enum_variants_unique: &HashMap<(usize, String, String), Option<ModLoc>>,
) -> Option<String> {
    if let Some(rest) = init.strip_prefix("iter:") {
        let key = rest.strip_prefix("call:").unwrap_or(rest);
        return lookup_fn_return_in_crate_or_deps(layout, cid, key, fn_returns)
            .and_then(|(_, it)| it.clone());
    }
    if let Some(fld) = init.strip_prefix("field:")
        && let Some((owner, field)) = fld.split_once('.')
    {
        return struct_fields
            .get(&(owner.to_owned(), field.to_owned()))
            .cloned();
    }
    if let Some(call) = init.strip_prefix("call:") {
        if let Some((val, _)) = lookup_fn_return_in_crate_or_deps(layout, cid, call, fn_returns) {
            return val.clone();
        }
        if let Some((ename, vname)) = call.split_once('.')
            && has_unique_enum_variant_in_crate_or_deps(
                layout,
                cid,
                ename,
                vname,
                crate_enum_variants_unique,
            )
        {
            return Some(ename.to_owned());
        }
    }
    None
}

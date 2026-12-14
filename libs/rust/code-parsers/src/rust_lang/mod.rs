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
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};

const MAX_CARGO_TOML_BYTES: usize = 262_144;
const MAX_REEXPORT_HOPS: usize = 4;
pub(super) const MAX_RUST_PATH_SEGMENTS: usize = 32;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum AstPathSeg {
    Crate,
    SelfKw,
    SuperKw,
    Ident { name: String, has_generics: bool },
}

impl AstPathSeg {
    pub(super) fn as_str(&self) -> &str {
        match self {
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
        if idx > 0 {
            out.push_str("::");
        }
        out.push_str(seg.as_str());
    }
    out
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum AstRelFact {
    ScopedPath {
        segs: Vec<AstPathSeg>,
        inline_scope: Vec<String>,
        via_self: bool,
    },
    TraitQualified {
        type_segs: Vec<AstPathSeg>,
        trait_segs: Vec<AstPathSeg>,
        member: String,
        inline_scope: Vec<String>,
        via_self: bool,
    },
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct AstUseFact {
    pub segs: Vec<AstPathSeg>,
    pub local_name: Option<String>,
    pub inline_scope: Vec<String>,
    pub is_pub: bool,
    pub is_glob: bool,
}

pub(super) struct RustFileSidecar {
    pub fn_returns: HashMap<String, FnReturnPair>,
    pub struct_fields: HashMap<(String, String), String>,
    pub fn_sig_types: Vec<(String, String, crate::model::Range)>,
    pub rel_facts: Vec<Option<AstRelFact>>,
    pub use_facts: Vec<AstUseFact>,
    pub inline_modules: Vec<Vec<String>>,
    pub enum_variants: HashMap<(String, String), bool>,
    pub tuple_structs: HashMap<String, bool>,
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
                enum_variants: pf.enum_variants,
                tuple_structs: pf.tuple_structs,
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
        enum_variants: HashMap::new(),
        tuple_structs: HashMap::new(),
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

struct CrateMeta {
    crate_ident: String,
    dep_aliases: HashMap<String, String>,
    dep_crates: HashSet<String>,
}

struct CargoLayout {
    file_crate: Vec<usize>,
    crates: Vec<CrateMeta>,
    file_mod_path: Vec<Vec<String>>,
    exact_crate_mods: HashMap<(usize, Vec<String>), usize>,
    unique_mod_suffix: HashMap<(usize, String), Option<usize>>,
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

fn is_lib_rs_rel(rel: &str) -> bool {
    std::path::Path::new(rel)
        .file_name()
        .and_then(|n| n.to_str())
        == Some("lib.rs")
}

fn parse_cargo_toml_meta(
    toml_text: &str,
) -> (Option<String>, HashMap<String, String>, HashSet<String>) {
    let mut pkg_name: Option<String> = None;
    let mut lib_name: Option<String> = None;
    let mut dep_aliases: HashMap<String, String> = HashMap::new();
    let mut dep_crates: HashSet<String> = HashSet::new();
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
                        dep_crates.insert(target_pkg);
                        continue;
                    }
                }
                dep_crates.insert(alias);
            }
            _ => {}
        }
    }
    (lib_name.or(pkg_name), dep_aliases, dep_crates)
}

impl CargoLayout {
    fn discover(
        files: &[String],
        sources: Sources<'_>,
        sidecars: &[RustFileSidecar],
        declared_mod_links: &[DeclaredModLink],
    ) -> Self {
        let mut prefix_to_id: HashMap<String, usize> = HashMap::new();
        let mut crates: Vec<CrateMeta> = Vec::new();
        let mut file_crate: Vec<usize> = Vec::with_capacity(files.len());
        let mut rel_paths: Vec<String> = Vec::with_capacity(files.len());

        for path in files {
            let (prefix, rel) = clean_crate_prefix_and_rel(path);
            let cid = if let Some(&existing) = prefix_to_id.get(&prefix) {
                existing
            } else {
                let toml_path = if prefix.is_empty() {
                    "Cargo.toml".to_owned()
                } else {
                    format!("{prefix}/Cargo.toml")
                };
                let (toml_name, dep_aliases, dep_crates) = sources
                    .read(&toml_path)
                    .ok()
                    .and_then(|bytes| {
                        (bytes.len() <= MAX_CARGO_TOML_BYTES)
                            .then(|| String::from_utf8_lossy(&bytes).into_owned())
                    })
                    .map(|text| parse_cargo_toml_meta(&text))
                    .unwrap_or_default();
                let fallback_ident = prefix
                    .rsplit('/')
                    .next()
                    .filter(|s| !s.is_empty())
                    .unwrap_or("crate")
                    .replace('-', "_");
                let crate_ident = toml_name.unwrap_or(fallback_ident);
                let id = crates.len();
                crates.push(CrateMeta {
                    crate_ident,
                    dep_aliases,
                    dep_crates,
                });
                prefix_to_id.insert(prefix, id);
                id
            };
            file_crate.push(cid);
            rel_paths.push(rel);
        }

        let mut by_ident: HashMap<String, usize> = HashMap::new();
        for (cid, meta) in crates.iter().enumerate() {
            by_ident.insert(meta.crate_ident.clone(), cid);
        }

        let file_mod_path: Vec<Vec<String>> =
            rel_paths.iter().map(|r| rel_path_to_mod_segs(r)).collect();
        let mut exact_crate_mods: HashMap<(usize, Vec<String>), usize> = HashMap::new();
        let mut unique_mod_suffix: HashMap<(usize, String), Option<usize>> = HashMap::new();

        for (idx, rel) in rel_paths.iter().enumerate() {
            let cid = file_crate[idx];
            let mod_segs = &file_mod_path[idx];
            let is_root = mod_segs.is_empty();
            if is_root {
                if is_lib_rs_rel(rel) || !exact_crate_mods.contains_key(&(cid, Vec::new())) {
                    exact_crate_mods.insert((cid, Vec::new()), idx);
                }
            } else {
                exact_crate_mods
                    .entry((cid, mod_segs.clone()))
                    .or_insert(idx);
            }
            for inline in &sidecars[idx].inline_modules {
                let mut full = mod_segs.clone();
                full.extend(inline.iter().cloned());
                exact_crate_mods.entry((cid, full)).or_insert(idx);
            }
        }

        for link in declared_mod_links {
            let cid = file_crate[link.parent_idx];
            let mut full = file_mod_path[link.parent_idx].clone();
            full.extend(link.inline_parents.iter().cloned());
            full.push(link.mod_name.clone());
            exact_crate_mods
                .entry((cid, full))
                .or_insert(link.child_idx);
        }

        for (&(cid, ref mod_path), &fidx) in &exact_crate_mods {
            if let Some(leaf) = mod_path.last() {
                unique_mod_suffix
                    .entry((cid, leaf.clone()))
                    .and_modify(|slot| {
                        if slot.is_some_and(|prev| prev != fidx) {
                            *slot = None;
                        }
                    })
                    .or_insert(Some(fidx));
            }
        }

        Self {
            file_crate,
            crates,
            file_mod_path,
            exact_crate_mods,
            unique_mod_suffix,
            by_ident,
        }
    }

    fn dep_crate_for_ident(&self, src_cid: usize, ident: &str) -> Option<usize> {
        let resolved_ident = self.crates[src_cid]
            .dep_aliases
            .get(ident)
            .map_or(ident, String::as_str);
        let &dep_cid = self.by_ident.get(resolved_ident)?;
        let allowed = self.crates[src_cid].dep_crates.is_empty()
            || self.crates[src_cid].dep_crates.contains(resolved_ident)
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
        reexports: &[HashMap<String, UseBinding>],
    ) -> Option<(usize, usize, Vec<String>, usize)> {
        let mut cur_cid = start_cid;
        let mut cur_mod = base.to_vec();
        let mut cur_file = self
            .exact_crate_mods
            .get(&(cur_cid, cur_mod.clone()))
            .copied();
        let mut best: Option<(usize, usize, Vec<String>, usize)> = None;

        for (offset, seg) in segs.iter().skip(start_at).take(max_consume).enumerate() {
            let Some(name) = seg.is_ident_without_generics() else {
                break;
            };
            let mut next_mod = cur_mod.clone();
            next_mod.push(name.to_owned());
            if let Some(&fidx) = self.exact_crate_mods.get(&(cur_cid, next_mod.clone())) {
                cur_mod = next_mod;
                cur_file = Some(fidx);
                best = Some((cur_cid, fidx, cur_mod.clone(), offset + 1));
                continue;
            }
            if let Some(pf) = cur_file
                && let Some(UseBinding::Module {
                    cid,
                    mod_path,
                    file_idx,
                }) = reexports[pf].get(name)
            {
                cur_cid = *cid;
                cur_mod.clone_from(mod_path);
                cur_file = Some(*file_idx);
                best = Some((cur_cid, *file_idx, cur_mod.clone(), offset + 1));
                continue;
            }
            break;
        }
        best
    }
}

type FnReturnPair = (Option<String>, Option<String>);

#[derive(Debug, Clone)]
enum UseBinding {
    Module {
        cid: usize,
        mod_path: Vec<String>,
        file_idx: usize,
    },
    Item {
        file_idx: usize,
        item_segs: Vec<String>,
        mod_path: Vec<String>,
    },
}

struct ModResolution {
    file_idx: usize,
    tail: Vec<String>,
    module_path: Option<String>,
}

struct DeclaredModLink {
    parent_idx: usize,
    child_idx: usize,
    mod_name: String,
    inline_parents: Vec<String>,
}

struct LinkTables<'a> {
    layout: &'a CargoLayout,
    crate_types: &'a HashMap<(usize, String), usize>,
    crate_functions: &'a HashMap<(usize, String), usize>,
    crate_methods: &'a HashMap<(usize, String, String), usize>,
    file_methods: &'a HashMap<(usize, String, String), bool>,
    crate_enum_variants: &'a HashMap<(usize, String, String), bool>,
    crate_tuple_structs: &'a HashMap<(usize, String), bool>,
    type_crate_owners: &'a HashMap<String, Vec<usize>>,
    file_symbols: &'a [HashMap<String, String>],
    scoped_use_bindings: &'a [HashMap<(Vec<String>, String), UseBinding>],
    reexports: &'a [HashMap<String, UseBinding>],
    glob_reexports: &'a [Vec<usize>],
}

fn segs_to_strings<'a>(iter: impl Iterator<Item = &'a AstPathSeg>) -> Vec<String> {
    iter.map(|s| s.as_str().to_owned()).collect()
}

fn lookup_use_binding<'a>(
    scoped_bindings: &'a [HashMap<(Vec<String>, String), UseBinding>],
    file_idx: usize,
    inline_scope: &[String],
    name: &str,
) -> Option<&'a UseBinding> {
    let map = &scoped_bindings[file_idx];
    if !inline_scope.is_empty() {
        let mut scope = inline_scope.to_vec();
        loop {
            if let Some(hit) = map.get(&(scope.clone(), name.to_owned())) {
                return Some(hit);
            }
            if scope.pop().is_none() {
                break;
            }
        }
    }
    map.get(&(Vec::new(), name.to_owned()))
}

fn follow_reexport_segs(
    start_file: usize,
    item_segs: &[String],
    reexports: &[HashMap<String, UseBinding>],
    glob_reexports: &[Vec<usize>],
    file_symbols: &[HashMap<String, String>],
) -> (usize, Vec<String>) {
    let Some(first) = item_segs.first() else {
        return (start_file, Vec::new());
    };
    if item_segs.len() == 1 && file_symbols[start_file].contains_key(first) {
        return (start_file, item_segs.to_vec());
    }
    if item_segs.len() >= 2 && file_symbols[start_file].contains_key(first) {
        return (start_file, item_segs.to_vec());
    }
    let mut cur_file = start_file;
    let mut cur_head = vec![first.clone()];
    let mut seen: HashSet<(usize, Vec<String>)> = HashSet::new();

    for _ in 0..MAX_REEXPORT_HOPS {
        if !seen.insert((cur_file, cur_head.clone())) {
            break;
        }
        let Some(head_name) = cur_head.first() else {
            break;
        };
        if file_symbols[cur_file].contains_key(head_name) {
            let mut final_segs = cur_head;
            final_segs.extend(item_segs.iter().skip(1).cloned());
            return (cur_file, final_segs);
        }
        if let Some(binding) = reexports[cur_file].get(head_name) {
            match binding {
                UseBinding::Item {
                    file_idx,
                    item_segs: target_segs,
                    ..
                } => {
                    cur_file = *file_idx;
                    if !target_segs.is_empty() {
                        cur_head.clone_from(target_segs);
                    }
                    continue;
                }
                UseBinding::Module { file_idx, .. } => {
                    if cur_head.len() == 1 {
                        let mut final_segs = Vec::new();
                        final_segs.extend(item_segs.iter().skip(1).cloned());
                        return (*file_idx, final_segs);
                    }
                    cur_file = *file_idx;
                    continue;
                }
            }
        }
        let mut q = VecDeque::new();
        let mut vglob = HashSet::new();
        vglob.insert(cur_file);
        for &g in &glob_reexports[cur_file] {
            if vglob.insert(g) {
                q.push_back((g, 1usize));
            }
        }
        let mut found_glob: Option<usize> = None;
        while let Some((gf, depth)) = q.pop_front() {
            if file_symbols[gf].contains_key(head_name) || reexports[gf].contains_key(head_name) {
                found_glob = Some(gf);
                break;
            }
            if depth < MAX_REEXPORT_HOPS {
                for &ng in &glob_reexports[gf] {
                    if vglob.insert(ng) {
                        q.push_back((ng, depth + 1));
                    }
                }
            }
        }
        if let Some(gf) = found_glob {
            cur_file = gf;
            continue;
        }
        break;
    }

    (start_file, item_segs.to_vec())
}

fn follow_use_binding_chain(
    binding: UseBinding,
    reexports: &[HashMap<String, UseBinding>],
    glob_reexports: &[Vec<usize>],
    file_symbols: &[HashMap<String, String>],
) -> UseBinding {
    match binding {
        UseBinding::Module {
            mut cid,
            mut mod_path,
            mut file_idx,
        } => {
            let mut seen = HashSet::new();
            for _ in 0..MAX_REEXPORT_HOPS {
                let Some(leaf) = mod_path.last() else {
                    break;
                };
                if !seen.insert((file_idx, leaf.clone())) {
                    break;
                }
                if let Some(UseBinding::Module {
                    cid: nc,
                    mod_path: nm,
                    file_idx: nf,
                }) = reexports[file_idx].get(leaf)
                    && *nf != file_idx
                {
                    cid = *nc;
                    mod_path.clone_from(nm);
                    file_idx = *nf;
                    continue;
                }
                break;
            }
            UseBinding::Module {
                cid,
                mod_path,
                file_idx,
            }
        }
        UseBinding::Item {
            file_idx,
            item_segs,
            mod_path,
        } => {
            let (final_file, final_segs) = follow_reexport_segs(
                file_idx,
                &item_segs,
                reexports,
                glob_reexports,
                file_symbols,
            );
            UseBinding::Item {
                file_idx: final_file,
                item_segs: final_segs,
                mod_path,
            }
        }
    }
}

fn resolve_crate_prefix_segs(
    layout: &CargoLayout,
    src_cid: usize,
    segs: &[AstPathSeg],
    max_mod_end: usize,
    reexports: &[HashMap<String, UseBinding>],
) -> Option<ModResolution> {
    if let Some((_, mod_idx, _, extra)) =
        layout.longest_mod_match(src_cid, &[], segs, 1, max_mod_end - 1, reexports)
    {
        let consumed = 1 + extra;
        return Some(ModResolution {
            file_idx: mod_idx,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    layout
        .exact_crate_mods
        .get(&(src_cid, Vec::new()))
        .copied()
        .map(|root_idx| ModResolution {
            file_idx: root_idx,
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
    reexports: &[HashMap<String, UseBinding>],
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
    if let Some((_, mod_idx, _, extra)) = layout.longest_mod_match(
        src_cid,
        &cur_mod,
        segs,
        kw_end,
        max_mod_end - kw_end,
        reexports,
    ) {
        let consumed = kw_end + extra;
        return Some(ModResolution {
            file_idx: mod_idx,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    layout
        .exact_crate_mods
        .get(&(src_cid, cur_mod))
        .copied()
        .map(|mod_idx| ModResolution {
            file_idx: mod_idx,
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
    reexports: &[HashMap<String, UseBinding>],
    file_symbols: &[HashMap<String, String>],
) -> Option<ModResolution> {
    let head = segs.first().map_or("", AstPathSeg::as_str);
    let src_cid = layout.file_crate[src_idx];
    let mut rel_base = layout.file_mod_path[src_idx].clone();
    rel_base.extend(inline_scope.iter().cloned());
    if !rel_base.is_empty()
        && let Some((_, mod_idx, _, consumed)) =
            layout.longest_mod_match(src_cid, &rel_base, segs, 0, max_mod_end, reexports)
    {
        return Some(ModResolution {
            file_idx: mod_idx,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    if let Some(dep_cid) = layout.dep_crate_for_ident(src_cid, head) {
        if let Some((_, mod_idx, _, extra)) =
            layout.longest_mod_match(dep_cid, &[], segs, 1, max_mod_end - 1, reexports)
        {
            let consumed = 1 + extra;
            return Some(ModResolution {
                file_idx: mod_idx,
                tail: segs_to_strings(segs.iter().skip(consumed)),
                module_path: Some(segs_join_dot_prefix(segs, consumed)),
            });
        }
        if let Some(&dep_root) = layout.exact_crate_mods.get(&(dep_cid, Vec::new())) {
            return Some(ModResolution {
                file_idx: dep_root,
                tail: segs_to_strings(segs.iter().skip(1)),
                module_path: Some(head.to_owned()),
            });
        }
    }
    if let Some((_, mod_idx, _, consumed)) =
        layout.longest_mod_match(src_cid, &[], segs, 0, max_mod_end, reexports)
    {
        return Some(ModResolution {
            file_idx: mod_idx,
            tail: segs_to_strings(segs.iter().skip(consumed)),
            module_path: Some(segs_join_dot_prefix(segs, consumed)),
        });
    }
    if !file_symbols[src_idx].contains_key(head)
        && let Some(&Some(mod_idx)) = layout.unique_mod_suffix.get(&(src_cid, head.to_owned()))
    {
        return Some(ModResolution {
            file_idx: mod_idx,
            tail: segs_to_strings(segs.iter().skip(1)),
            module_path: Some(head.to_owned()),
        });
    }
    None
}

fn resolve_module_segs(
    layout: &CargoLayout,
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    require_item_tail: bool,
    reexports: &[HashMap<String, UseBinding>],
    file_symbols: &[HashMap<String, String>],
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
        AstPathSeg::Crate => {
            resolve_crate_prefix_segs(layout, src_cid, segs, max_mod_end, reexports)
        }
        AstPathSeg::SelfKw | AstPathSeg::SuperKw => resolve_self_super_prefix_segs(
            layout,
            src_idx,
            inline_scope,
            segs,
            max_mod_end,
            reexports,
        ),
        AstPathSeg::Ident {
            has_generics: false,
            ..
        } => resolve_ident_prefix_segs(
            layout,
            src_idx,
            inline_scope,
            segs,
            max_mod_end,
            reexports,
            file_symbols,
        ),
        AstPathSeg::Ident {
            has_generics: true, ..
        } => None,
    }
}

fn segs_join_dot_prefix(segs: &[AstPathSeg], count: usize) -> String {
    let mut out = String::new();
    for (idx, seg) in segs.iter().take(count).enumerate() {
        if idx > 0 {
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
            let mut mod_dir = base_dir.clone();
            let mut inline_parents = Vec::new();
            if let Some(parents) = sym
                .metadata
                .get("inline_mod_parents")
                .and_then(Value::as_array)
            {
                for p in parents.iter().filter_map(Value::as_str) {
                    if !p.is_empty() {
                        inline_parents.push(p.to_owned());
                        mod_dir = join_norm_rel(&mod_dir, p);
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
                    let rs_path = join_norm_rel(&mod_dir, &format!("{}.rs", sym.name));
                    let mod_rs_path = join_norm_rel(&mod_dir, &format!("{}/mod.rs", sym.name));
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
                mod_name: sym.name.clone(),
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

struct BuiltRegistries {
    crate_types: HashMap<(usize, String), usize>,
    crate_functions: HashMap<(usize, String), usize>,
    crate_methods: HashMap<(usize, String, String), usize>,
    file_methods: HashMap<(usize, String, String), bool>,
    crate_enum_variants: HashMap<(usize, String, String), bool>,
    crate_tuple_structs: HashMap<(usize, String), bool>,
    type_crate_owners: HashMap<String, Vec<usize>>,
    fn_returns: HashMap<(usize, String), FnReturnPair>,
    struct_fields: HashMap<(String, String), String>,
    file_symbols: Vec<HashMap<String, String>>,
    impl_method_files: Vec<(usize, String, String, String, crate::model::Range)>,
}

fn build_crate_registries(
    files: &[String],
    results: &[ParseResult],
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
) -> BuiltRegistries {
    let mut reg = BuiltRegistries {
        crate_types: HashMap::new(),
        crate_functions: HashMap::new(),
        crate_methods: HashMap::new(),
        file_methods: HashMap::new(),
        crate_enum_variants: HashMap::new(),
        crate_tuple_structs: HashMap::new(),
        type_crate_owners: HashMap::new(),
        fn_returns: HashMap::new(),
        struct_fields: HashMap::new(),
        file_symbols: vec![HashMap::new(); files.len()],
        impl_method_files: Vec::new(),
    };

    for (idx, result) in results.iter().enumerate() {
        let cid = layout.file_crate[idx];
        for (k, pair) in &sidecars[idx].fn_returns {
            reg.fn_returns
                .entry((cid, k.clone()))
                .or_insert_with(|| pair.clone());
        }
        for (k, v) in &sidecars[idx].struct_fields {
            reg.struct_fields.insert(k.clone(), v.clone());
        }
        for (ename, vname) in sidecars[idx].enum_variants.keys() {
            reg.crate_enum_variants
                .insert((cid, ename.clone(), vname.clone()), true);
        }
        for tname in sidecars[idx].tuple_structs.keys() {
            reg.crate_tuple_structs.insert((cid, tname.clone()), true);
        }
        for sym in &result.symbols {
            if let Some(full) = sym.full_name.as_deref().filter(|f| !f.is_empty()) {
                reg.file_symbols[idx]
                    .entry(full.to_owned())
                    .or_insert_with(|| full.to_owned());
            }
            if !matches!(sym.symbol_type, SymbolType::Method | SymbolType::Field) {
                reg.file_symbols[idx]
                    .entry(sym.name.clone())
                    .or_insert_with(|| sym.qualified_name());
            }
            match sym.symbol_type {
                SymbolType::Struct
                | SymbolType::Enum
                | SymbolType::Trait
                | SymbolType::TypeAlias => {
                    reg.crate_types.insert((cid, sym.name.clone()), idx);
                    reg.type_crate_owners
                        .entry(sym.name.clone())
                        .or_default()
                        .push(idx);
                }
                SymbolType::Function => {
                    reg.crate_functions.insert((cid, sym.name.clone()), idx);
                }
                SymbolType::Method => {
                    if let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
                        reg.crate_methods
                            .insert((cid, parent.to_owned(), sym.name.clone()), idx);
                        reg.file_methods
                            .insert((idx, parent.to_owned(), sym.name.clone()), true);
                        let impl_kind = sym
                            .metadata
                            .get("impl_kind")
                            .and_then(Value::as_str)
                            .unwrap_or("inherent")
                            .to_owned();
                        reg.impl_method_files.push((
                            idx,
                            parent.to_owned(),
                            sym.name.clone(),
                            impl_kind,
                            sym.range,
                        ));
                    }
                }
                _ => {}
            }
        }
    }
    reg
}

fn emit_cross_file_impl_defines(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    reg: &BuiltRegistries,
    file_cfgs: &[Option<String>],
    file_is_test: &[bool],
) {
    for (idx, parent, mname, impl_kind, range) in &reg.impl_method_files {
        let cid = layout.file_crate[*idx];
        let Some(&type_file) = reg.crate_types.get(&(cid, parent.clone())) else {
            continue;
        };
        if type_file == *idx {
            continue;
        }
        let mut rel = Relationship::new(
            parent.clone(),
            format!("{parent}.{mname}"),
            RelationshipType::Defines,
            files[type_file].clone(),
        );
        rel.target_file = Some(files[*idx].clone());
        rel.source_range = Some(*range);
        let mut ann = Map::new();
        ann.insert("member_type".to_owned(), Value::String("method".to_owned()));
        ann.insert("cross_file".to_owned(), Value::Bool(true));
        ann.insert("impl_kind".to_owned(), Value::String(impl_kind.clone()));
        if let Some(cfg) =
            combine_cfg_predicates(file_cfgs[type_file].as_deref(), file_cfgs[*idx].as_deref())
        {
            ann.insert("cfg_gated".to_owned(), Value::Bool(true));
            ann.insert("cfg".to_owned(), Value::String(cfg));
        }
        if file_is_test[type_file] || file_is_test[*idx] {
            ann.insert("is_test".to_owned(), Value::Bool(true));
        }
        rel.annotations = ann;
        results[*idx].relationships.push(rel);
    }
}

type UseBindingTables = (
    Vec<HashMap<(Vec<String>, String), UseBinding>>,
    Vec<HashMap<String, UseBinding>>,
    Vec<Vec<usize>>,
);

fn build_use_binding_tables(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
    file_symbols: &[HashMap<String, String>],
) -> UseBindingTables {
    let n = files.len();
    let mut scoped_use_bindings: Vec<HashMap<(Vec<String>, String), UseBinding>> =
        vec![HashMap::new(); n];
    let mut reexports: Vec<HashMap<String, UseBinding>> = vec![HashMap::new(); n];
    let mut glob_reexports: Vec<Vec<usize>> = vec![Vec::new(); n];
    let empty_reexports: Vec<HashMap<String, UseBinding>> = vec![HashMap::new(); n];

    // Pass A: populate direct `use` bindings and `pub use` re-exports from AST `use_facts`
    for idx in 0..n {
        for uf in &sidecars[idx].use_facts {
            let Some(res) = resolve_module_segs(
                layout,
                idx,
                &uf.inline_scope,
                &uf.segs,
                false,
                &empty_reexports,
                file_symbols,
            ) else {
                continue;
            };
            if uf.is_glob {
                if uf.is_pub && !glob_reexports[idx].contains(&res.file_idx) {
                    glob_reexports[idx].push(res.file_idx);
                }
                continue;
            }
            let Some(local) = uf.local_name.as_ref().filter(|s| !s.is_empty()) else {
                continue;
            };
            let binding = if res.tail.is_empty() {
                let mut mod_path = layout.file_mod_path[res.file_idx].clone();
                if mod_path.is_empty()
                    && let Some(mp) = res.module_path
                {
                    let cid = layout.file_crate[res.file_idx];
                    if cid != layout.file_crate[idx] && mp == layout.crates[cid].crate_ident {
                        mod_path = Vec::new();
                    }
                }
                UseBinding::Module {
                    cid: layout.file_crate[res.file_idx],
                    mod_path,
                    file_idx: res.file_idx,
                }
            } else {
                UseBinding::Item {
                    file_idx: res.file_idx,
                    item_segs: res.tail,
                    mod_path: layout.file_mod_path[res.file_idx].clone(),
                }
            };
            if uf.is_pub && uf.inline_scope.is_empty() {
                reexports[idx].insert(local.clone(), binding.clone());
            }
            scoped_use_bindings[idx].insert((uf.inline_scope.clone(), local.clone()), binding);
        }
    }

    update_import_edge_targets(
        files,
        results,
        layout,
        sidecars,
        file_symbols,
        &reexports,
        &glob_reexports,
    );

    // Pass C: transitively follow `pub use` chains on every `scoped_use_bindings` entry
    for bindings in &mut scoped_use_bindings {
        for binding in bindings.values_mut() {
            let next = follow_use_binding_chain(
                binding.clone(),
                &reexports,
                &glob_reexports,
                file_symbols,
            );
            *binding = next;
        }
    }

    (scoped_use_bindings, reexports, glob_reexports)
}

fn update_import_edge_targets(
    files: &[String],
    results: &mut [ParseResult],
    layout: &CargoLayout,
    sidecars: &[RustFileSidecar],
    file_symbols: &[HashMap<String, String>],
    reexports: &[HashMap<String, UseBinding>],
    glob_reexports: &[Vec<usize>],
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
            if let Some(AstRelFact::ScopedPath {
                segs, inline_scope, ..
            }) = fact
                && let Some(res) = resolve_module_segs(
                    layout,
                    idx,
                    inline_scope,
                    segs,
                    false,
                    reexports,
                    file_symbols,
                )
            {
                let (final_file, _) = if res.tail.is_empty() {
                    (res.file_idx, Vec::new())
                } else {
                    follow_reexport_segs(
                        res.file_idx,
                        &res.tail,
                        reexports,
                        glob_reexports,
                        file_symbols,
                    )
                };
                if final_file != idx {
                    rel.target_file = Some(files[final_file].clone());
                }
            }
        }
    }
}

fn apply_receiver_field_or_init_hints(
    rel: &mut Relationship,
    src_cid: usize,
    struct_fields: &HashMap<(String, String), String>,
    fn_returns: &HashMap<(usize, String), FnReturnPair>,
    crate_enum_variants: &HashMap<(usize, String, String), bool>,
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
            src_cid,
            &init,
            struct_fields,
            fn_returns,
            crate_enum_variants,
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

fn finalize_resolved_tail(
    tables: &LinkTables<'_>,
    rel: &mut Relationship,
    final_file: usize,
    final_tail: &[String],
    module_path: Option<&str>,
    mark_type_receiver: bool,
) -> Option<usize> {
    if final_tail.is_empty() {
        return Some(final_file);
    }
    let final_cid = tables.layout.file_crate[final_file];
    if let Some(mp) = module_path.filter(|s| !s.is_empty()) {
        rel.annotations
            .insert("module_path".to_owned(), Value::String(mp.to_owned()));
    }
    if final_tail.len() >= 2 {
        let member = &final_tail[final_tail.len() - 1];
        let type_name = &final_tail[final_tail.len() - 2];
        rel.target_symbol = format!("{type_name}.{member}");
        if tables
            .crate_enum_variants
            .contains_key(&(final_cid, type_name.clone(), member.clone()))
        {
            if rel.relationship_type == RelationshipType::Calls {
                rel.annotations
                    .insert("is_constructor".to_owned(), Value::Bool(true));
                rel.annotations
                    .insert("variant_of".to_owned(), Value::String(type_name.clone()));
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(type_name.clone()));
            }
            if tables.file_symbols[final_file].contains_key(type_name) {
                return Some(final_file);
            }
            return tables
                .crate_types
                .get(&(final_cid, type_name.clone()))
                .copied()
                .or(Some(final_file));
        }
        if mark_type_receiver && !is_builtin_type(type_name) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(type_name.clone()));
        }
        if tables
            .file_methods
            .contains_key(&(final_file, type_name.clone(), member.clone()))
        {
            return Some(final_file);
        }
        if let Some(&mfile) =
            tables
                .crate_methods
                .get(&(final_cid, type_name.clone(), member.clone()))
        {
            return Some(mfile);
        }
        if tables.file_symbols[final_file].contains_key(type_name) {
            return Some(final_file);
        }
        return tables
            .crate_types
            .get(&(final_cid, type_name.clone()))
            .copied()
            .or(Some(final_file));
    }

    let single = &final_tail[0];
    rel.target_symbol.clone_from(single);
    if rel.relationship_type == RelationshipType::Calls
        && tables
            .crate_tuple_structs
            .contains_key(&(final_cid, single.clone()))
    {
        rel.annotations
            .insert("is_constructor".to_owned(), Value::Bool(true));
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(single.clone()));
    }
    Some(final_file)
}

enum ScopedUseOutcome {
    Matched(Option<usize>),
    Unmatched,
}

fn resolve_scoped_via_use_binding(
    tables: &LinkTables<'_>,
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    rel: &mut Relationship,
) -> ScopedUseOutcome {
    let Some(head_name) = segs.first().and_then(AstPathSeg::is_ident_without_generics) else {
        return ScopedUseOutcome::Unmatched;
    };
    let Some(binding) =
        lookup_use_binding(tables.scoped_use_bindings, src_idx, inline_scope, head_name)
    else {
        return ScopedUseOutcome::Unmatched;
    };
    match binding {
        UseBinding::Module {
            cid,
            mod_path,
            file_idx,
        } if segs.len() >= 2 => {
            let (mod_file, tail_start, full_mod_path) = if let Some((_, sub_file, sub_mod, k)) =
                tables.layout.longest_mod_match(
                    *cid,
                    mod_path,
                    segs,
                    1,
                    segs.len() - 2,
                    tables.reexports,
                ) {
                (sub_file, 1 + k, sub_mod)
            } else {
                (*file_idx, 1, mod_path.clone())
            };
            let tail = segs_to_strings(segs.iter().skip(tail_start));
            let (final_file, final_tail) = follow_reexport_segs(
                mod_file,
                &tail,
                tables.reexports,
                tables.glob_reexports,
                tables.file_symbols,
            );
            let mod_label = if full_mod_path.is_empty() {
                tables.layout.file_mod_path[final_file].join(".")
            } else {
                full_mod_path.join(".")
            };
            ScopedUseOutcome::Matched(finalize_resolved_tail(
                tables,
                rel,
                final_file,
                &final_tail,
                (!mod_label.is_empty()).then_some(mod_label.as_str()),
                true,
            ))
        }
        UseBinding::Item {
            file_idx,
            item_segs,
            ..
        } => {
            let mut combined = item_segs.clone();
            combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
            let (final_file, final_tail) = follow_reexport_segs(
                *file_idx,
                &combined,
                tables.reexports,
                tables.glob_reexports,
                tables.file_symbols,
            );
            ScopedUseOutcome::Matched(finalize_resolved_tail(
                tables,
                rel,
                final_file,
                &final_tail,
                None,
                true,
            ))
        }
        UseBinding::Module { .. } => ScopedUseOutcome::Unmatched,
    }
}

fn resolve_two_seg_in_src_crate(
    tables: &LinkTables<'_>,
    src_idx: usize,
    left: &str,
    right: &str,
    rel: &mut Relationship,
) -> Option<usize> {
    let src_cid = tables.layout.file_crate[src_idx];
    if tables
        .crate_enum_variants
        .contains_key(&(src_cid, left.to_owned(), right.to_owned()))
    {
        if rel.relationship_type == RelationshipType::Calls {
            rel.annotations
                .insert("is_constructor".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("variant_of".to_owned(), Value::String(left.to_owned()));
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
        }
        if tables.file_symbols[src_idx].contains_key(left) {
            return Some(src_idx);
        }
        return tables
            .crate_types
            .get(&(src_cid, left.to_owned()))
            .copied()
            .or(Some(src_idx));
    }
    if tables
        .file_methods
        .contains_key(&(src_idx, left.to_owned(), right.to_owned()))
    {
        if !is_builtin_type(left) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
        }
        return Some(src_idx);
    }
    if let Some(&mfile) = tables
        .crate_methods
        .get(&(src_cid, left.to_owned(), right.to_owned()))
    {
        if !is_builtin_type(left) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
        }
        return Some(mfile);
    }
    if tables.file_symbols[src_idx].contains_key(left) {
        return Some(src_idx);
    }
    if let Some(&tfile) = tables.crate_types.get(&(src_cid, left.to_owned())) {
        if !is_builtin_type(left) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(left.to_owned()));
        }
        return Some(tfile);
    }
    None
}

fn resolve_scoped_via_local_or_crate(
    tables: &LinkTables<'_>,
    src_idx: usize,
    segs: &[AstPathSeg],
    any_generics: bool,
    rel: &mut Relationship,
) -> Option<usize> {
    let src_cid = tables.layout.file_crate[src_idx];
    let seg_names = segs_to_strings(segs.iter());
    rel.target_symbol = seg_names.join(".");
    if seg_names.len() == 2 {
        let left = &seg_names[0];
        let right = &seg_names[1];
        if any_generics && !is_builtin_type(left) {
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(left.clone()));
        }
        if let Some(found) = resolve_two_seg_in_src_crate(tables, src_idx, left, right, rel) {
            return Some(found);
        }
        if let Some(owners) = tables.type_crate_owners.get(left)
            && let Some(&fidx) = owners.iter().find(|&&f| {
                let cid = tables.layout.file_crate[f];
                let ident = &tables.layout.crates[cid].crate_ident;
                cid == src_cid
                    || tables.layout.crates[src_cid].dep_crates.is_empty()
                    || tables.layout.crates[src_cid].dep_crates.contains(ident)
            })
        {
            let dep_cid = tables.layout.file_crate[fidx];
            return tables
                .crate_methods
                .get(&(dep_cid, left.clone(), right.clone()))
                .copied()
                .or(Some(fidx));
        }
        return None;
    }

    if seg_names.len() == 1 {
        let single = &seg_names[0];
        if rel.relationship_type == RelationshipType::Calls
            && tables
                .crate_tuple_structs
                .contains_key(&(src_cid, single.clone()))
        {
            rel.annotations
                .insert("is_constructor".to_owned(), Value::Bool(true));
            rel.annotations
                .insert("receiver_type".to_owned(), Value::String(single.clone()));
        }
        if tables.file_symbols[src_idx].contains_key(single) {
            return Some(src_idx);
        }
        if let Some(&ffile) = tables.crate_functions.get(&(src_cid, single.clone())) {
            return Some(ffile);
        }
        if let Some(&tfile) = tables.crate_types.get(&(src_cid, single.clone())) {
            return Some(tfile);
        }
    }

    None
}

fn resolve_scoped_rel_fact(
    tables: &LinkTables<'_>,
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
    rel: &mut Relationship,
) -> Option<usize> {
    if segs.is_empty() {
        return None;
    }
    let any_generics = segs.iter().any(|s| {
        matches!(
            s,
            AstPathSeg::Ident {
                has_generics: true,
                ..
            }
        )
    });

    if let ScopedUseOutcome::Matched(found) =
        resolve_scoped_via_use_binding(tables, src_idx, inline_scope, segs, rel)
    {
        return found;
    }

    if let Some(res) = resolve_module_segs(
        tables.layout,
        src_idx,
        inline_scope,
        segs,
        true,
        tables.reexports,
        tables.file_symbols,
    ) {
        let (final_file, final_tail) = follow_reexport_segs(
            res.file_idx,
            &res.tail,
            tables.reexports,
            tables.glob_reexports,
            tables.file_symbols,
        );
        return finalize_resolved_tail(
            tables,
            rel,
            final_file,
            &final_tail,
            res.module_path.as_deref(),
            true,
        );
    }

    if let Some(crate_ident) = rel
        .annotations
        .get("resolved_crate")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(str::to_owned)
        && segs.len() >= 2
        && let Some(&dep_cid) = tables.layout.by_ident.get(&crate_ident)
    {
        let (mod_file, consumed_extra, mod_label) = if let Some((_, f, mpath, k)) = tables
            .layout
            .longest_mod_match(dep_cid, &[], segs, 1, segs.len() - 2, tables.reexports)
        {
            (f, 1 + k, format!("{crate_ident}.{}", mpath.join(".")))
        } else if let Some(&root_f) = tables.layout.exact_crate_mods.get(&(dep_cid, Vec::new())) {
            (root_f, 1, crate_ident)
        } else {
            return None;
        };
        let tail = segs_to_strings(segs.iter().skip(consumed_extra));
        let (final_file, final_tail) = follow_reexport_segs(
            mod_file,
            &tail,
            tables.reexports,
            tables.glob_reexports,
            tables.file_symbols,
        );
        return finalize_resolved_tail(
            tables,
            rel,
            final_file,
            &final_tail,
            Some(mod_label.as_str()),
            true,
        );
    }

    resolve_scoped_via_local_or_crate(tables, src_idx, segs, any_generics, rel)
}

fn resolve_type_or_trait_path(
    tables: &LinkTables<'_>,
    src_idx: usize,
    inline_scope: &[String],
    segs: &[AstPathSeg],
) -> (Option<usize>, String, Option<String>) {
    if segs.is_empty() {
        return (None, String::new(), None);
    }
    let src_cid = tables.layout.file_crate[src_idx];
    if let Some(head_name) = segs.first().and_then(AstPathSeg::is_ident_without_generics)
        && let Some(binding) =
            lookup_use_binding(tables.scoped_use_bindings, src_idx, inline_scope, head_name)
    {
        match binding {
            UseBinding::Module {
                cid,
                mod_path,
                file_idx,
            } if segs.len() >= 2 => {
                let (mod_file, tail_start, full_mod_path) = if let Some((_, sub_file, sub_mod, k)) =
                    tables.layout.longest_mod_match(
                        *cid,
                        mod_path,
                        segs,
                        1,
                        segs.len() - 2,
                        tables.reexports,
                    ) {
                    (sub_file, 1 + k, sub_mod)
                } else {
                    (*file_idx, 1, mod_path.clone())
                };
                let tail = segs_to_strings(segs.iter().skip(tail_start));
                let (final_file, final_tail) = follow_reexport_segs(
                    mod_file,
                    &tail,
                    tables.reexports,
                    tables.glob_reexports,
                    tables.file_symbols,
                );
                let ty_name = final_tail.last().cloned().unwrap_or_default();
                let mod_label = if full_mod_path.is_empty() {
                    tables.layout.file_mod_path[final_file].join(".")
                } else {
                    full_mod_path.join(".")
                };
                return (
                    Some(final_file),
                    ty_name,
                    (!mod_label.is_empty()).then_some(mod_label),
                );
            }
            UseBinding::Item {
                file_idx,
                item_segs,
                ..
            } => {
                let mut combined = item_segs.clone();
                combined.extend(segs.iter().skip(1).map(|s| s.as_str().to_owned()));
                let (final_file, final_tail) = follow_reexport_segs(
                    *file_idx,
                    &combined,
                    tables.reexports,
                    tables.glob_reexports,
                    tables.file_symbols,
                );
                let ty_name = final_tail.last().cloned().unwrap_or_default();
                return (Some(final_file), ty_name, None);
            }
            UseBinding::Module { .. } => {}
        }
    }
    if let Some(res) = resolve_module_segs(
        tables.layout,
        src_idx,
        inline_scope,
        segs,
        true,
        tables.reexports,
        tables.file_symbols,
    ) {
        let (final_file, final_tail) = follow_reexport_segs(
            res.file_idx,
            &res.tail,
            tables.reexports,
            tables.glob_reexports,
            tables.file_symbols,
        );
        let ty_name = final_tail.last().cloned().unwrap_or_default();
        return (Some(final_file), ty_name, res.module_path);
    }

    let last = segs.last().map_or("", AstPathSeg::as_str).to_owned();
    if segs.len() == 1 {
        if tables.file_symbols[src_idx].contains_key(&last) {
            return (Some(src_idx), last, None);
        }
        if let Some(&f) = tables.crate_types.get(&(src_cid, last.clone())) {
            return (Some(f), last, None);
        }
    }
    (None, last, None)
}

fn lookup_trait_or_impl_method(
    tables: &LinkTables<'_>,
    file_idx: usize,
    owner: &str,
    member: &str,
    mod_opt: Option<&str>,
    rel: &mut Relationship,
) -> Option<usize> {
    let resolved = tables
        .file_methods
        .contains_key(&(file_idx, owner.to_owned(), member.to_owned()))
        .then_some(file_idx)
        .or_else(|| {
            tables
                .crate_methods
                .get(&(
                    tables.layout.file_crate[file_idx],
                    owner.to_owned(),
                    member.to_owned(),
                ))
                .copied()
        })?;
    rel.target_symbol = format!("{owner}.{member}");
    if !is_builtin_type(owner) {
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(owner.to_owned()));
    }
    if let Some(mp) = mod_opt {
        rel.annotations
            .insert("module_path".to_owned(), Value::String(mp.to_owned()));
    }
    Some(resolved)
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
        inline_scope,
        ..
    } = fact
    else {
        return None;
    };
    let (type_file_opt, type_name, type_mod_opt) =
        resolve_type_or_trait_path(tables, src_idx, inline_scope, type_segs);
    let (trait_file_opt, trait_name, trait_mod_opt) =
        resolve_type_or_trait_path(tables, src_idx, inline_scope, trait_segs);

    if !trait_name.is_empty() {
        rel.annotations
            .insert("trait_name".to_owned(), Value::String(trait_name.clone()));
    }

    if let Some(tf) = type_file_opt
        && let Some(impl_file) = lookup_trait_or_impl_method(
            tables,
            tf,
            &type_name,
            member,
            type_mod_opt.as_deref(),
            rel,
        )
    {
        return Some(impl_file);
    }

    if let Some(trf) = trait_file_opt
        && let Some(tr_method_file) = lookup_trait_or_impl_method(
            tables,
            trf,
            &trait_name,
            member,
            trait_mod_opt.as_deref(),
            rel,
        )
    {
        return Some(tr_method_file);
    }

    if !type_name.is_empty()
        && !is_builtin_type(&type_name)
        && (type_file_opt.is_some() || trait_file_opt.is_none())
    {
        rel.target_symbol = format!("{type_name}.{member}");
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(type_name));
        if let Some(mp) = type_mod_opt {
            rel.annotations
                .insert("module_path".to_owned(), Value::String(mp));
        }
        return type_file_opt;
    }

    rel.target_symbol = if trait_name.is_empty() {
        member.clone()
    } else {
        format!("{trait_name}.{member}")
    };
    if !trait_name.is_empty() && !is_builtin_type(&trait_name) {
        rel.annotations
            .insert("receiver_type".to_owned(), Value::String(trait_name));
    }
    if let Some(mp) = trait_mod_opt {
        rel.annotations
            .insert("module_path".to_owned(), Value::String(mp));
    }
    trait_file_opt
}

fn resolve_unfactored_rel(
    tables: &LinkTables<'_>,
    src_idx: usize,
    rel: &mut Relationship,
) -> Option<usize> {
    let src_cid = tables.layout.file_crate[src_idx];
    let tgt = rel.target_symbol.as_str();
    let mut normalized: Option<String> = None;
    let mut resolved_file: Option<usize> = None;

    if let Some((left, right)) = tgt.split_once('.')
        && let Some(binding) = lookup_use_binding(tables.scoped_use_bindings, src_idx, &[], left)
    {
        let (use_file, combined) = match binding {
            UseBinding::Module { file_idx, .. } => (*file_idx, vec![right.to_owned()]),
            UseBinding::Item {
                file_idx,
                item_segs,
                ..
            } => {
                let mut v = item_segs.clone();
                v.push(right.to_owned());
                (*file_idx, v)
            }
        };
        let (final_file, final_segs) = follow_reexport_segs(
            use_file,
            &combined,
            tables.reexports,
            tables.glob_reexports,
            tables.file_symbols,
        );
        resolved_file = Some(final_file);
        let joined = final_segs.join(".");
        if !joined.is_empty() && joined != tgt {
            normalized = Some(joined);
        }
    }

    if resolved_file.is_none()
        && let Some(binding) = lookup_use_binding(tables.scoped_use_bindings, src_idx, &[], tgt)
        && let UseBinding::Item {
            file_idx,
            item_segs,
            ..
        } = binding
    {
        let (final_file, final_segs) = follow_reexport_segs(
            *file_idx,
            item_segs,
            tables.reexports,
            tables.glob_reexports,
            tables.file_symbols,
        );
        resolved_file = Some(final_file);
        let joined = final_segs.join(".");
        if !joined.is_empty() && joined != tgt {
            normalized = Some(joined);
        }
    }

    let cur_tgt = normalized.as_deref().unwrap_or(tgt);
    if resolved_file.is_none() && tables.file_symbols[src_idx].contains_key(cur_tgt) {
        resolved_file = Some(src_idx);
    }

    if resolved_file.is_none() {
        if let Some((left, right)) = cur_tgt.split_once('.') {
            if let Some(&file) =
                tables
                    .crate_methods
                    .get(&(src_cid, left.to_owned(), right.to_owned()))
            {
                resolved_file = Some(file);
            } else if let Some(&file) = tables.crate_types.get(&(src_cid, left.to_owned())) {
                resolved_file = Some(file);
            }
        } else if let Some(&file) = tables.crate_functions.get(&(src_cid, cur_tgt.to_owned())) {
            resolved_file = Some(file);
        } else if let Some(&file) = tables.crate_types.get(&(src_cid, cur_tgt.to_owned())) {
            resolved_file = Some(file);
        }
    }

    if resolved_file.is_none()
        && let Some((left, right)) = cur_tgt.split_once('.')
        && let Some(owners) = tables.type_crate_owners.get(left)
        && let Some(&fidx) = owners.iter().find(|&&f| {
            let cid = tables.layout.file_crate[f];
            let ident = &tables.layout.crates[cid].crate_ident;
            cid == src_cid
                || tables.layout.crates[src_cid].dep_crates.is_empty()
                || tables.layout.crates[src_cid].dep_crates.contains(ident)
        })
    {
        let dep_cid = tables.layout.file_crate[fidx];
        resolved_file = tables
            .crate_methods
            .get(&(dep_cid, left.to_owned(), right.to_owned()))
            .copied()
            .or(Some(fidx));
    }

    if let Some(norm) = normalized {
        rel.target_symbol = norm;
    }
    resolved_file
}

fn link_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    sources: Sources<'_>,
    sidecars: &[RustFileSidecar],
) {
    let (file_cfgs, file_is_test, declared_links) =
        propagate_out_of_file_module_cfgs(files, results);
    let layout = CargoLayout::discover(files, sources, sidecars, &declared_links);
    let reg = build_crate_registries(files, results, &layout, sidecars);
    emit_cross_file_impl_defines(files, results, &layout, &reg, &file_cfgs, &file_is_test);

    let (scoped_use_bindings, reexports, glob_reexports) =
        build_use_binding_tables(files, results, &layout, sidecars, &reg.file_symbols);

    let tables = LinkTables {
        layout: &layout,
        crate_types: &reg.crate_types,
        crate_functions: &reg.crate_functions,
        crate_methods: &reg.crate_methods,
        file_methods: &reg.file_methods,
        crate_enum_variants: &reg.crate_enum_variants,
        crate_tuple_structs: &reg.crate_tuple_structs,
        type_crate_owners: &reg.type_crate_owners,
        file_symbols: &reg.file_symbols,
        scoped_use_bindings: &scoped_use_bindings,
        reexports: &reexports,
        glob_reexports: &glob_reexports,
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
                rel,
                src_cid,
                &reg.struct_fields,
                &reg.fn_returns,
                &reg.crate_enum_variants,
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
                    Some(AstRelFact::ScopedPath {
                        segs, inline_scope, ..
                    }) => resolve_scoped_rel_fact(&tables, idx, inline_scope, segs, rel),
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
            let target_fidx = lookup_use_binding(&scoped_use_bindings, idx, &[], bare.as_str())
                .map(|b| match b {
                    UseBinding::Module { file_idx, .. } | UseBinding::Item { file_idx, .. } => {
                        *file_idx
                    }
                })
                .or_else(|| reg.crate_types.get(&(src_cid, bare.clone())).copied());
            if let Some(fidx) = target_fidx {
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

fn resolve_init_type(
    cid: usize,
    init: &str,
    struct_fields: &HashMap<(String, String), String>,
    fn_returns: &HashMap<(usize, String), FnReturnPair>,
    crate_enum_variants: &HashMap<(usize, String, String), bool>,
) -> Option<String> {
    if let Some(rest) = init.strip_prefix("iter:") {
        let key = rest.strip_prefix("call:").unwrap_or(rest);
        return fn_returns
            .get(&(cid, key.to_owned()))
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
        if let Some((val, _)) = fn_returns.get(&(cid, call.to_owned())) {
            return val.clone();
        }
        if let Some((ename, vname)) = call.split_once('.')
            && crate_enum_variants.contains_key(&(cid, ename.to_owned(), vname.to_owned()))
        {
            return Some(ename.to_owned());
        }
    }
    None
}

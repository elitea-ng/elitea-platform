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
        let parse_all = || -> Vec<ParseResult> {
            files
                .par_iter()
                .map(|f| parse_path(f, sources, options))
                .collect()
        };
        let results = match limits::on_worker_pool("Rust", WORKER_STACK, parse_all) {
            Ok(results) => results,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), visitor::failed(f, error.clone())))
                    .collect();
            }
        };
        link(files, results, sources, options)
    }
}

/// Read one file as Python's `open(..., errors='replace')` does and parse
/// it. The Rust parser decodes exactly as the Go parser does: invalid bytes
/// become U+FFFD and newlines are normalised; node text is then the true
/// UTF-8 slice (`node.text.decode('utf8')`), so non-ASCII text is not shifted.
fn parse_path(path: &str, sources: Sources<'_>, options: ParseOptions) -> ParseResult {
    match super::go::read_python_text(path, sources) {
        Ok(source) => limits::with_output_budget(|| {
            visitor::parse_source_with(path, &source, options.enhanced_graph)
        })
        .unwrap_or_else(|error| visitor::failed(path, error)),
        Err(error) => visitor::failed(path, error),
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
) -> BTreeMap<String, ParseResult> {
    if options.enhanced_graph {
        link_enhanced(files, &mut results, sources);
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

fn strip_rust_type_wrappers(raw: &str) -> String {
    let mut s = raw.trim();
    while s.starts_with('&') || s.starts_with('*') {
        s = s.trim_start_matches(['&', '*']).trim();
        if let Some(after_lt) = s.strip_prefix('\'') {
            s = after_lt
                .split_once(char::is_whitespace)
                .map_or("", |(_, tail)| tail.trim());
        }
        if let Some(rest) = s.strip_prefix("mut ") {
            s = rest.trim();
        }
    }
    if let Some(open) = s.find('<') {
        let outer = s[..open].trim();
        let outer_short = outer.rsplit_once("::").map_or(outer, |(_, r)| r);
        if matches!(
            outer_short,
            "Box"
                | "Arc"
                | "Rc"
                | "Cell"
                | "RefCell"
                | "Mutex"
                | "RwLock"
                | "Option"
                | "Result"
                | "Pin"
        ) && let Some(close) = s.rfind('>')
            && close > open
        {
            return strip_rust_type_wrappers(s[open + 1..close].split(',').next().unwrap_or(""));
        }
        return outer.rsplit_once("::").map_or(outer, |(_, r)| r).to_owned();
    }
    s.rsplit_once("::").map_or(s, |(_, r)| r).to_owned()
}

struct CrateMeta {
    crate_ident: String,
    dep_aliases: HashMap<String, String>,
    dep_crates: HashSet<String>,
}

struct CargoLayout {
    file_crate: Vec<usize>,
    crates: Vec<CrateMeta>,
    crate_mod_to_file: HashMap<(usize, String), usize>,
    extern_mod_to_file: HashMap<String, usize>,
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
    fn discover(files: &[String], sources: Sources<'_>) -> Self {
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

        let mut crate_mod_to_file: HashMap<(usize, String), usize> = HashMap::new();
        let mut extern_mod_to_file: HashMap<String, usize> = HashMap::new();
        for (idx, rel) in rel_paths.iter().enumerate() {
            let cid = file_crate[idx];
            let crate_ident = &crates[cid].crate_ident;
            let no_ext = rel.strip_suffix(".rs").unwrap_or(rel);
            let trimmed = no_ext.strip_prefix("src/").unwrap_or(no_ext);
            if trimmed == "lib" || trimmed == "main" {
                if trimmed == "lib" || !crate_mod_to_file.contains_key(&(cid, "crate".to_owned())) {
                    crate_mod_to_file.insert((cid, "crate".to_owned()), idx);
                }
                if trimmed == "lib" || !extern_mod_to_file.contains_key(crate_ident) {
                    extern_mod_to_file.insert(crate_ident.clone(), idx);
                }
            } else {
                let dot = trimmed
                    .strip_suffix("/mod")
                    .unwrap_or(trimmed)
                    .replace('/', ".");
                crate_mod_to_file.entry((cid, dot.clone())).or_insert(idx);
                crate_mod_to_file
                    .entry((cid, format!("crate.{dot}")))
                    .or_insert(idx);
                if let Some(last) = dot.rsplit('.').next() {
                    crate_mod_to_file
                        .entry((cid, last.to_owned()))
                        .or_insert(idx);
                }
                extern_mod_to_file
                    .entry(format!("{crate_ident}.{dot}"))
                    .or_insert(idx);
            }
        }

        Self {
            file_crate,
            crates,
            crate_mod_to_file,
            extern_mod_to_file,
            by_ident,
        }
    }

    fn resolve_module_path(&self, src_idx: usize, clean_mod: &str) -> Option<(usize, String)> {
        let src_cid = self.file_crate[src_idx];
        let mut candidates: Vec<(Option<usize>, String)> = Vec::new();

        // 1. Explicit `crate::` / `self::` inside `src_cid`
        if clean_mod == "crate" || clean_mod.starts_with("crate.") {
            candidates.push((Some(src_cid), clean_mod.to_owned()));
        } else {
            // 2. External crate prefix or `[dependencies]` package rename (`alias::foo` -> `pkg::foo`)
            let (head, rest) = clean_mod
                .split_once('.')
                .map_or((clean_mod, ""), |(h, r)| (h, r));
            let resolved_ident = self.crates[src_cid]
                .dep_aliases
                .get(head)
                .map_or(head, String::as_str);
            if self.by_ident.contains_key(resolved_ident)
                && (self.crates[src_cid].dep_crates.is_empty()
                    || self.crates[src_cid].dep_crates.contains(resolved_ident)
                    || self.crates[src_cid].crate_ident == resolved_ident)
            {
                let normalized = if rest.is_empty() {
                    resolved_ident.to_owned()
                } else {
                    format!("{resolved_ident}.{rest}")
                };
                candidates.push((None, normalized));
            }
            // 3. Same-crate relative module (`mod_name.item`)
            candidates.push((Some(src_cid), clean_mod.to_owned()));
        }

        for (maybe_cid, expr) in candidates {
            let mut prefix = expr.as_str();
            loop {
                let hit = if let Some(cid) = maybe_cid {
                    self.crate_mod_to_file
                        .get(&(cid, prefix.to_owned()))
                        .copied()
                } else {
                    self.extern_mod_to_file.get(prefix).copied()
                };
                if let Some(mod_idx) = hit {
                    let tail = expr
                        .strip_prefix(prefix)
                        .unwrap_or("")
                        .trim_start_matches('.');
                    return Some((mod_idx, tail.to_owned()));
                }
                let Some((head, _)) = prefix.rsplit_once('.') else {
                    break;
                };
                prefix = head;
            }
        }
        None
    }
}

type FnReturnPair = (Option<String>, Option<String>);

fn clean_ret_str(raw: &str) -> FnReturnPair {
    let mut s = raw.trim();
    while s.starts_with('&') || s.starts_with('*') {
        s = s.trim_start_matches(['&', '*']).trim();
        if let Some(after_lt) = s.strip_prefix('\'') {
            s = after_lt
                .split_once(char::is_whitespace)
                .map_or("", |(_, tail)| tail.trim());
        }
        if let Some(rest) = s.strip_prefix("mut ") {
            s = rest.trim();
        }
    }
    let val_str = strip_rust_type_wrappers(s);
    let val_opt = (!val_str.is_empty() && !is_builtin_type(&val_str)).then_some(val_str);
    // Unwrap outer Option/Result then Vec/VecDeque/slice for `iter_elem_ty`
    let mut cur = s;
    for _ in 0..4 {
        cur = cur.trim();
        if let Some(open) = cur.find('<')
            && let Some(close) = cur.rfind('>')
            && close > open
        {
            let outer = cur[..open]
                .trim()
                .rsplit_once("::")
                .map_or(cur[..open].trim(), |(_, r)| r);
            if matches!(
                outer,
                "Option"
                    | "Result"
                    | "Box"
                    | "Arc"
                    | "Rc"
                    | "Pin"
                    | "Vec"
                    | "VecDeque"
                    | "HashSet"
                    | "BTreeSet"
            ) {
                cur = cur[open + 1..close].split(',').next().unwrap_or("");
                continue;
            }
        }
        break;
    }
    let iter_str = strip_rust_type_wrappers(cur);
    let iter_opt = (!iter_str.is_empty() && !is_builtin_type(&iter_str)).then_some(iter_str);
    (val_opt, iter_opt)
}

fn follow_reexport(
    start_file: usize,
    item_path: &str,
    reexports: &[HashMap<String, (usize, String)>],
    glob_reexports: &[Vec<usize>],
    file_symbols: &[HashMap<String, String>],
) -> (usize, String) {
    if item_path.is_empty() || file_symbols[start_file].contains_key(item_path) {
        return (start_file, item_path.to_owned());
    }
    let first = item_path.split('.').next().unwrap_or(item_path);
    let rest = item_path
        .strip_prefix(first)
        .unwrap_or("")
        .trim_start_matches('.');
    let mut cur_file = start_file;
    let mut cur_item = first.to_owned();
    let mut seen = HashSet::new();

    for _ in 0..MAX_REEXPORT_HOPS {
        if !seen.insert((cur_file, cur_item.clone())) {
            break;
        }
        if file_symbols[cur_file].contains_key(&cur_item) {
            let final_item = if rest.is_empty() {
                cur_item
            } else {
                format!("{cur_item}.{rest}")
            };
            return (cur_file, final_item);
        }
        if let Some((next_file, next_item)) = reexports[cur_file].get(&cur_item) {
            cur_file = *next_file;
            if !next_item.is_empty() {
                cur_item.clone_from(next_item);
            }
            continue;
        }
        // Check bounded BFS across `pub use sub::*;` glob re-exports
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
            if file_symbols[gf].contains_key(&cur_item) || reexports[gf].contains_key(&cur_item) {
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

    (start_file, item_path.to_owned())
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

fn collect_module_cfg_edges(
    files: &[String],
    results: &[ParseResult],
) -> Vec<(usize, usize, Option<String>, bool)> {
    let norm_files: Vec<String> = files.iter().map(|f| f.replace('\\', "/")).collect();
    let path_to_idx: HashMap<&str, usize> = norm_files
        .iter()
        .enumerate()
        .map(|(i, p)| (p.as_str(), i))
        .collect();

    let mut edges: Vec<(usize, usize, Option<String>, bool)> = Vec::new();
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
            if let Some(parents) = sym
                .metadata
                .get("inline_mod_parents")
                .and_then(Value::as_array)
            {
                for p in parents.iter().filter_map(Value::as_str) {
                    if !p.is_empty() {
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
            edges.push((parent_idx, child_idx, edge_cfg, edge_test));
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
) -> (Vec<Option<String>>, Vec<bool>) {
    let edges = collect_module_cfg_edges(files, results);
    let mut file_cfgs: Vec<Option<String>> = vec![None; files.len()];
    let mut file_is_test: Vec<bool> = vec![false; files.len()];
    for _ in 0..=files.len() {
        let mut changed = false;
        for (p, c, edge_cfg, edge_test) in &edges {
            if let Some(eff) = combine_cfg_predicates(file_cfgs[*p].as_deref(), edge_cfg.as_deref())
            {
                let updated = combine_cfg_predicates(Some(&eff), file_cfgs[*c].as_deref());
                if file_cfgs[*c] != updated {
                    file_cfgs[*c] = updated;
                    changed = true;
                }
            }
            if (file_is_test[*p] || *edge_test) && !file_is_test[*c] {
                file_is_test[*c] = true;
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

    (file_cfgs, file_is_test)
}

#[allow(clippy::too_many_lines)]
fn link_enhanced(files: &[String], results: &mut [ParseResult], sources: Sources<'_>) {
    let (file_cfgs, file_is_test) = propagate_out_of_file_module_cfgs(files, results);
    let layout = CargoLayout::discover(files, sources);

    // Crate-scoped symbol registries + cross-file struct fields / return types
    let mut crate_types: HashMap<(usize, String), usize> = HashMap::new();
    let mut crate_functions: HashMap<(usize, String), usize> = HashMap::new();
    let mut crate_methods: HashMap<(usize, String, String), usize> = HashMap::new();
    let mut type_crate_owners: HashMap<String, Vec<usize>> = HashMap::new();
    let mut fn_returns: HashMap<(usize, String), (Option<String>, Option<String>)> = HashMap::new();
    let mut struct_fields: HashMap<(String, String), String> = HashMap::new();
    let mut file_symbols: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut impl_method_files: Vec<(usize, String, String, String, crate::model::Range)> =
        Vec::new();

    for (idx, result) in results.iter().enumerate() {
        let cid = layout.file_crate[idx];
        for sym in &result.symbols {
            if let Some(full) = sym.full_name.as_deref().filter(|f| !f.is_empty()) {
                file_symbols[idx]
                    .entry(full.to_owned())
                    .or_insert_with(|| full.to_owned());
            }
            if !matches!(sym.symbol_type, SymbolType::Method | SymbolType::Field) {
                file_symbols[idx]
                    .entry(sym.name.clone())
                    .or_insert_with(|| sym.qualified_name());
            }
            match sym.symbol_type {
                SymbolType::Struct
                | SymbolType::Enum
                | SymbolType::Trait
                | SymbolType::TypeAlias => {
                    crate_types.insert((cid, sym.name.clone()), idx);
                    type_crate_owners
                        .entry(sym.name.clone())
                        .or_default()
                        .push(idx);
                }
                SymbolType::Function => {
                    crate_functions.insert((cid, sym.name.clone()), idx);
                    if let Some(ret) = sym.return_type.as_deref() {
                        let parsed = clean_ret_str(ret);
                        fn_returns.entry((cid, sym.name.clone())).or_insert(parsed);
                    }
                }
                SymbolType::Method => {
                    if let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
                        crate_methods.insert((cid, parent.to_owned(), sym.name.clone()), idx);
                        if let Some(ret) = sym.return_type.as_deref() {
                            let parsed = clean_ret_str(ret);
                            fn_returns
                                .entry((cid, format!("{parent}.{}", sym.name)))
                                .or_insert(parsed);
                        }
                        let impl_kind = sym
                            .metadata
                            .get("impl_kind")
                            .and_then(Value::as_str)
                            .unwrap_or("inherent")
                            .to_owned();
                        impl_method_files.push((
                            idx,
                            parent.to_owned(),
                            sym.name.clone(),
                            impl_kind,
                            sym.range,
                        ));
                    }
                }
                SymbolType::Field => {
                    if let Some(owner) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
                        && let Some(ft) = sym.metadata.get("field_type").and_then(Value::as_str)
                    {
                        let clean = strip_rust_type_wrappers(ft);
                        if !clean.is_empty() && !is_builtin_type(&clean) {
                            struct_fields.insert((owner.to_owned(), sym.name.clone()), clean);
                        }
                    }
                }
                _ => {}
            }
        }
    }

    // Crate-local cross-file `impl Type { fn m }` defines edges (matching same crate first)
    for (idx, parent, mname, impl_kind, range) in impl_method_files {
        let cid = layout.file_crate[idx];
        let Some(&type_file) = crate_types.get(&(cid, parent.clone())) else {
            continue;
        };
        if type_file == idx {
            continue;
        }
        let mut rel = Relationship::new(
            parent.clone(),
            format!("{parent}.{mname}"),
            RelationshipType::Defines,
            files[type_file].clone(),
        );
        rel.target_file = Some(files[idx].clone());
        rel.source_range = Some(range);
        let mut ann = Map::new();
        ann.insert("member_type".to_owned(), Value::String("method".to_owned()));
        ann.insert("cross_file".to_owned(), Value::Bool(true));
        ann.insert("impl_kind".to_owned(), Value::String(impl_kind));
        if let Some(cfg) =
            combine_cfg_predicates(file_cfgs[type_file].as_deref(), file_cfgs[idx].as_deref())
        {
            ann.insert("cfg_gated".to_owned(), Value::Bool(true));
            ann.insert("cfg".to_owned(), Value::String(cfg));
        }
        if file_is_test[type_file] || file_is_test[idx] {
            ann.insert("is_test".to_owned(), Value::Bool(true));
        }
        rel.annotations = ann;
        results[idx].relationships.push(rel);
    }

    // Per-file `use` bindings and `pub use` re-exports
    let mut file_use_bindings: Vec<HashMap<String, (usize, String)>> =
        vec![HashMap::new(); files.len()];
    let mut reexports: Vec<HashMap<String, (usize, String)>> = vec![HashMap::new(); files.len()];
    let mut glob_reexports: Vec<Vec<usize>> = vec![Vec::new(); files.len()];

    for (idx, result) in results.iter_mut().enumerate() {
        for rel in &mut result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            let dot_path = rel.target_symbol.replace("::", ".");
            let is_reexport = rel
                .annotations
                .get("re_export")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            let is_glob = rel
                .annotations
                .get("glob")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            let local_name = rel
                .annotations
                .get("alias")
                .and_then(Value::as_str)
                .map_or_else(
                    || {
                        dot_path
                            .rsplit_once('.')
                            .map_or_else(|| dot_path.clone(), |(_, r)| r.to_owned())
                    },
                    str::to_owned,
                );
            let clean_mod = dot_path
                .trim_start_matches("super.")
                .trim_start_matches("self.");
            if let Some((tgt_idx, rest)) = layout.resolve_module_path(idx, clean_mod) {
                if tgt_idx != idx {
                    rel.target_file = Some(files[tgt_idx].clone());
                }
                if is_reexport {
                    if is_glob {
                        glob_reexports[idx].push(tgt_idx);
                    } else {
                        reexports[idx].insert(local_name.clone(), (tgt_idx, rest.clone()));
                    }
                }
                file_use_bindings[idx].insert(local_name, (tgt_idx, rest));
            }
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            rel.target_symbol = dot_path;
        }
    }

    // Resolve `pub use` chains on every `file_use_bindings` entry once globally
    for bindings in &mut file_use_bindings {
        for (tgt_idx, rest) in bindings.values_mut() {
            let (final_file, final_item) =
                follow_reexport(*tgt_idx, rest, &reexports, &glob_reexports, &file_symbols);
            *tgt_idx = final_file;
            *rest = final_item;
        }
    }

    // Resolve `self.field`, `receiver_init`, `::` -> `.`, and crate-scoped cross-file targets
    for (idx, result) in results.iter_mut().enumerate() {
        let src_path = &files[idx];
        let src_cid = layout.file_crate[idx];
        for rel in &mut result.relationships {
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            if rel.relationship_type == RelationshipType::Imports {
                continue;
            }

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
                && let Some(recv_ty) =
                    resolve_init_type(src_cid, &init, &struct_fields, &fn_returns)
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

            let dot_target = rel.target_symbol.replace("::", ".");
            rel.target_symbol = dot_target;

            if matches!(
                rel.relationship_type,
                RelationshipType::Calls
                    | RelationshipType::Creates
                    | RelationshipType::References
                    | RelationshipType::Implementation
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            ) {
                let tgt = rel.target_symbol.as_str();
                let mut resolved_file: Option<usize> = None;
                let mut normalized_tgt: Option<String> = None;

                // 1. Explicit module prefix (`crate.foo.Bar`, `dep_crate.Mod.Fn`)
                let segments: Vec<&str> = tgt.split('.').collect();
                if segments.len() >= 2 {
                    for split_at in (1..segments.len()).rev() {
                        let mod_cand = segments[..split_at].join(".");
                        if let Some((mod_idx, _)) = layout.resolve_module_path(idx, &mod_cand) {
                            let item_tail = segments[split_at..].join(".");
                            let (final_file, final_item) = follow_reexport(
                                mod_idx,
                                &item_tail,
                                &reexports,
                                &glob_reexports,
                                &file_symbols,
                            );
                            resolved_file = Some(final_file);
                            normalized_tgt = Some(final_item);
                            break;
                        }
                    }
                }

                // 2. `use` bindings (for `Alias::method`, `Type::method`, or `func`)
                if resolved_file.is_none()
                    && let Some((left, right)) = tgt.split_once('.')
                    && let Some((use_file, use_item)) = file_use_bindings[idx].get(left)
                {
                    let combined = if use_item.is_empty() {
                        right.to_owned()
                    } else if use_item != left {
                        format!("{use_item}.{right}")
                    } else {
                        format!("{left}.{right}")
                    };
                    let (final_file, final_item) = follow_reexport(
                        *use_file,
                        &combined,
                        &reexports,
                        &glob_reexports,
                        &file_symbols,
                    );
                    resolved_file = Some(final_file);
                    if final_item != tgt {
                        normalized_tgt = Some(final_item);
                    }
                }
                if resolved_file.is_none()
                    && let Some((use_file, use_item)) = file_use_bindings[idx].get(tgt)
                {
                    let (final_file, final_item) = follow_reexport(
                        *use_file,
                        use_item,
                        &reexports,
                        &glob_reexports,
                        &file_symbols,
                    );
                    resolved_file = Some(final_file);
                    if !final_item.is_empty() && final_item != tgt {
                        normalized_tgt = Some(final_item);
                    }
                }

                // 3. Same-file definitions BEFORE any crate-wide lookup
                let cur_tgt = normalized_tgt.as_deref().unwrap_or(tgt);
                if resolved_file.is_none() && file_symbols[idx].contains_key(cur_tgt) {
                    resolved_file = Some(idx);
                }

                // 4. Same-crate registries `(src_cid, Type.method)` / `(src_cid, Type)` / `(src_cid, fn)`
                if resolved_file.is_none() {
                    if let Some((left, right)) = cur_tgt.split_once('.') {
                        if let Some(&file) =
                            crate_methods.get(&(src_cid, left.to_owned(), right.to_owned()))
                        {
                            resolved_file = Some(file);
                        } else if let Some(&file) = crate_types.get(&(src_cid, left.to_owned())) {
                            resolved_file = Some(file);
                        }
                    } else if let Some(&file) = crate_functions.get(&(src_cid, cur_tgt.to_owned()))
                    {
                        resolved_file = Some(file);
                    } else if let Some(&file) = crate_types.get(&(src_cid, cur_tgt.to_owned())) {
                        resolved_file = Some(file);
                    }
                }

                // 5. Cross-crate typed method/type lookup ONLY when target is in a declared dependency crate
                // (never guess untyped `vec.push()` across files!)
                if resolved_file.is_none()
                    && let Some((left, right)) = cur_tgt.split_once('.')
                    && let Some(owners) = type_crate_owners.get(left)
                {
                    let is_dep_file = |fidx: usize| -> bool {
                        let cid = layout.file_crate[fidx];
                        let ident = &layout.crates[cid].crate_ident;
                        cid == src_cid
                            || layout.crates[src_cid].dep_crates.is_empty()
                            || layout.crates[src_cid].dep_crates.contains(ident)
                    };
                    if let Some(&fidx) = owners.iter().find(|&&f| is_dep_file(f)) {
                        let dep_cid = layout.file_crate[fidx];
                        resolved_file = crate_methods
                            .get(&(dep_cid, left.to_owned(), right.to_owned()))
                            .copied()
                            .or(Some(fidx));
                    }
                }

                if let Some(norm) = normalized_tgt {
                    rel.target_symbol = norm;
                }
                if let Some(fidx) = resolved_file {
                    rel.target_file = Some(files[fidx].clone());
                } else if rel.relationship_type == RelationshipType::Calls {
                    rel.target_file = None;
                }
            }
        }

        // Emit `References` for corpus type names in Function/Method parameter & return signatures.
        let mut sig_refs = Vec::new();
        for sym in &result.symbols {
            if !matches!(sym.symbol_type, SymbolType::Function | SymbolType::Method) {
                continue;
            }
            let src_qual = sym.qualified_name();
            for ty_str in sym.parameter_types.iter().chain(sym.return_type.iter()) {
                for raw_tok in
                    ty_str.split(|c: char| !c.is_ascii_alphanumeric() && c != '_' && c != ':')
                {
                    let dot_tok = raw_tok.replace("::", ".");
                    let bare = dot_tok.rsplit('.').next().unwrap_or(&dot_tok);
                    if bare.is_empty()
                        || !bare.chars().next().is_some_and(|c| c.is_ascii_uppercase())
                        || matches!(
                            bare,
                            "Self"
                                | "Option"
                                | "Result"
                                | "Vec"
                                | "Box"
                                | "Arc"
                                | "Rc"
                                | "String"
                                | "Ok"
                                | "Err"
                        )
                    {
                        continue;
                    }
                    let target_fidx = file_use_bindings[idx]
                        .get(bare)
                        .map(|(f, _)| *f)
                        .or_else(|| crate_types.get(&(src_cid, bare.to_owned())).copied());
                    if let Some(fidx) = target_fidx {
                        let mut rel = Relationship::new(
                            src_qual.clone(),
                            bare.to_owned(),
                            RelationshipType::References,
                            src_path,
                        );
                        rel.target_file = Some(files[fidx].clone());
                        rel.source_range = Some(sym.range);
                        sig_refs.push(rel);
                    }
                }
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
        return fn_returns
            .get(&(cid, call.to_owned()))
            .and_then(|(val, _)| val.clone());
    }
    None
}

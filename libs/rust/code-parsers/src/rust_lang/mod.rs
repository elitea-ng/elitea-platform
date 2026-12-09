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
use std::collections::{BTreeMap, HashMap};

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
        link(files, results, options)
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
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    if options.enhanced_graph {
        link_enhanced(files, &mut results);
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

fn rust_module_keys(path: &str) -> Vec<String> {
    let clean = path.trim_start_matches("./").replace('\\', "/");
    let no_ext = clean.strip_suffix(".rs").unwrap_or(&clean);
    let trimmed = no_ext.strip_prefix("src/").unwrap_or(no_ext);
    let mut keys = Vec::new();
    if trimmed == "lib" || trimmed == "main" {
        keys.push("crate".to_owned());
    } else if let Some(mod_dir) = trimmed.strip_suffix("/mod") {
        let dot = mod_dir.replace('/', ".");
        keys.push(dot.clone());
        keys.push(format!("crate.{dot}"));
        if let Some(last) = dot.rsplit('.').next() {
            keys.push(last.to_owned());
        }
    } else {
        let dot = trimmed.replace('/', ".");
        keys.push(dot.clone());
        keys.push(format!("crate.{dot}"));
        if let Some(last) = dot.rsplit('.').next() {
            keys.push(last.to_owned());
        }
    }
    keys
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

#[allow(clippy::too_many_lines)]
fn link_enhanced(files: &[String], results: &mut [ParseResult]) {
    let registries = Registries::build(results);
    link_impl_methods_cross_file(files, results, &registries);

    // Module index: `crate.domain` / `domain` -> file index
    let mut mod_to_file: HashMap<String, usize> = HashMap::new();
    for (idx, path) in files.iter().enumerate() {
        for key in rust_module_keys(path) {
            mod_to_file.entry(key).or_insert(idx);
        }
    }

    // Cross-file struct fields: `(StructName, field_name) -> FieldType`
    let mut struct_fields: HashMap<(String, String), String> = HashMap::new();
    // Per-file known dotted symbols
    let mut file_symbols: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    for (idx, result) in results.iter().enumerate() {
        for sym in &result.symbols {
            if let Some(full) = sym.full_name.as_deref().filter(|f| !f.is_empty()) {
                file_symbols[idx]
                    .entry(full.to_owned())
                    .or_insert_with(|| full.to_owned());
            }
            file_symbols[idx]
                .entry(sym.name.clone())
                .or_insert_with(|| sym.qualified_name());
            if sym.symbol_type == SymbolType::Field
                && let Some(owner) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
                && let Some(ft) = sym.metadata.get("field_type").and_then(Value::as_str)
            {
                let clean = strip_rust_type_wrappers(ft);
                if !clean.is_empty() && !is_builtin_type(&clean) {
                    struct_fields.insert((owner.to_owned(), sym.name.clone()), clean);
                }
            }
        }
    }

    // Per-file `use` bindings: `local_name -> (target_file, target_item)`
    let mut file_use_bindings: Vec<HashMap<String, (usize, String)>> =
        vec![HashMap::new(); files.len()];
    for (idx, result) in results.iter_mut().enumerate() {
        for rel in &mut result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            let dot_path = rel.target_symbol.replace("::", ".");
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
            // Strip `super.` / `self.` and try longest prefix in `mod_to_file`
            let clean_mod = dot_path
                .trim_start_matches("super.")
                .trim_start_matches("self.");
            let mut matched_mod: Option<(usize, String)> = None;
            let mut prefix = clean_mod;
            loop {
                if let Some(&mod_idx) = mod_to_file.get(prefix) {
                    let rest = clean_mod
                        .strip_prefix(prefix)
                        .unwrap_or("")
                        .trim_start_matches('.');
                    matched_mod = Some((mod_idx, rest.to_owned()));
                    break;
                }
                let Some((head, _)) = prefix.rsplit_once('.') else {
                    break;
                };
                prefix = head;
            }
            if let Some((tgt_idx, rest)) = matched_mod {
                if tgt_idx != idx {
                    rel.target_file = Some(files[tgt_idx].clone());
                }
                file_use_bindings[idx].insert(local_name, (tgt_idx, rest));
            }
            rel.source_symbol = rel.source_symbol.replace("::", ".");
            rel.target_symbol = dot_path;
        }
    }

    // Resolve `self.field.method`, normalize `::` -> `.`, and resolve cross-file targets
    for (idx, result) in results.iter_mut().enumerate() {
        let src_path = &files[idx];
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
                // Strip leading module path prefix (`crate.domain.validate_sku` / `domain.Item`)
                let mut resolved_file: Option<usize> = None;
                let mut normalized_tgt: Option<String> = None;

                if let Some((mod_part, item_part)) = tgt.rsplit_once('.')
                    && let Some(&mod_idx) = mod_to_file.get(mod_part)
                {
                    resolved_file = Some(mod_idx);
                    normalized_tgt = Some(item_part.to_owned());
                } else {
                    let segments: Vec<&str> = tgt.split('.').collect();
                    if segments.len() >= 3 {
                        for split_at in (1..segments.len()).rev() {
                            let mod_cand = segments[..split_at].join(".");
                            if let Some(&mod_idx) = mod_to_file.get(&mod_cand) {
                                resolved_file = Some(mod_idx);
                                normalized_tgt = Some(segments[split_at..].join("."));
                                break;
                            }
                        }
                    }
                }

                if resolved_file.is_none() {
                    let mut next_norm: Option<String> = None;
                    if let Some((left, right)) =
                        normalized_tgt.as_deref().unwrap_or(tgt).split_once('.')
                    {
                        if let Some((use_file, use_item)) = file_use_bindings[idx].get(left) {
                            resolved_file = Some(*use_file);
                            if use_item.is_empty() {
                                // `use crate::repo as r; r::OrderStore::new()` -> `OrderStore.new`
                                next_norm = Some(right.to_owned());
                            } else if use_item != left {
                                next_norm = Some(format!("{use_item}.{right}"));
                            }
                        } else if let Some(&file) = registries
                            .methods
                            .get(left)
                            .and_then(|methods| methods.get(right))
                        {
                            resolved_file = Some(file);
                        } else if let Some(&file) = registries.types.get(left) {
                            resolved_file = Some(file);
                        }
                    }
                    if let Some(n) = next_norm {
                        normalized_tgt = Some(n);
                    }
                }
                if resolved_file.is_none() {
                    let mut next_norm: Option<String> = None;
                    {
                        let lookup_tgt = normalized_tgt.as_deref().unwrap_or(tgt);
                        if let Some((use_file, use_item)) = file_use_bindings[idx].get(lookup_tgt) {
                            resolved_file = Some(*use_file);
                            if !use_item.is_empty() && use_item != lookup_tgt {
                                next_norm = Some(use_item.clone());
                            }
                        } else if let Some(&file) = registries.functions.get(lookup_tgt) {
                            resolved_file = Some(file);
                        } else if let Some(&file) = registries.types.get(lookup_tgt) {
                            resolved_file = Some(file);
                        } else if let Some((_, method)) = lookup_tgt.rsplit_once('.')
                            && let Some(&file) = registries.first_method.get(method)
                        {
                            resolved_file = Some(file);
                        }
                    }
                    if let Some(n) = next_norm {
                        normalized_tgt = Some(n);
                    }
                }

                if let Some(norm) = normalized_tgt {
                    rel.target_symbol = norm;
                }
                if let Some(fidx) = resolved_file {
                    if files[fidx] == *src_path {
                        rel.target_file = Some(src_path.clone());
                    } else {
                        rel.target_file = Some(files[fidx].clone());
                    }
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
                        .or_else(|| registries.types.get(bare).copied());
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

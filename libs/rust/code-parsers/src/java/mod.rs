//! The Java parser: the Python `JavaVisitorParser`
//! (`java_visitor_parser.py`).
//!
//! Two passes, as Python's `parse_multiple_files`:
//!
//! 1. every file alone (`visitor`), in parallel;
//! 2. over the files that produced symbols, in the caller's sorted order:
//!    fill `_global_class_locations` (class and interface name → file, the
//!    LAST file wins) and `_global_method_locations` (method name → every
//!    `(class, file)` whose class name is a SUBSTRING of the method's
//!    parent), then point `calls`, `creates`, `inheritance`,
//!    `implementation`, `imports` and `references` at another file when the
//!    registry places their target there.
//!
//! The registries are keyed by the bare name (no package), so two packages
//! that define `Owner` share one entry — the Python behaviour, kept because
//! the graph gate compares with it. A file that parsed without any symbol
//! (a `package-info.java`, a parse error) is left out of both steps, so
//! its `imports` keep their own file as target.
//!
//! Python's Java parser does not call `BaseParser.validate_result`, so
//! neither does this one: duplicate relationships are kept.
//!
//! One difference is deliberate: Python walks the tree recursively under
//! its default recursion limit (1000 frames), so a file nested some 500
//! levels deep (a long string concatenation or call chain) fails whole with
//! `maximum recursion depth exceeded` and no symbols. The exact depth
//! depends on the caller's own stack (a thread-pool worker in production,
//! inline in the reference dump), so it cannot be reproduced; this parser
//! parses such a file normally, on a large worker stack, up to
//! `limits::MAX_TREE_DEPTH` tree levels (deeper, the file fails alone with
//! `maximum recursion depth exceeded`).

/// Shared with the C# and JavaScript parsers, whose Python originals read
/// and position files the same way.
pub(super) mod source;
mod visitor;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::limits;
use super::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use crate::input::Sources;
use rayon::prelude::*;
use serde_json::Value;
use source::Source;
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use visitor::{JavaCallHint, JavaFieldRecvHint};

/// Maximum inheritance/interface hops followed when resolving inherited Java methods.
pub const MAX_INHERITANCE_HOPS: usize = 8;

/// The Java [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct JavaParser;

/// Worker stack for the recursive walk: a long call chain or string
/// concatenation nests the tree deeply (3000 levels were checked in the
/// parity run).
const WORKER_STACK: usize = 64 * 1024 * 1024;

impl LanguageParser for JavaParser {
    fn language(&self) -> &'static str {
        "java"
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
        let parse_all = || -> Vec<visitor::ParsedJavaFile> {
            files
                .par_iter()
                .map(|f| parse_path_facts(f, sources, options))
                .collect()
        };
        let parsed = match limits::on_worker_pool("java", WORKER_STACK, parse_all) {
            Ok(parsed) => parsed,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), visitor::failed(f, error.clone())))
                    .collect();
            }
        };
        let mut results: Vec<ParseResult> = Vec::with_capacity(parsed.len());
        let mut method_returns: Vec<Vec<(String, String, Option<String>)>> =
            Vec::with_capacity(parsed.len());
        let mut class_fields: Vec<Vec<(String, String, String)>> = Vec::with_capacity(parsed.len());
        let mut call_hints: Vec<HashMap<usize, JavaCallHint>> = Vec::with_capacity(parsed.len());
        for p in parsed {
            results.push(p.result);
            method_returns.push(p.method_returns);
            class_fields.push(p.class_fields);
            call_hints.push(p.call_hints);
        }
        resolve_cross_file(
            files,
            &mut results,
            &method_returns,
            &class_fields,
            &call_hints,
            options.enhanced_graph,
        );
        files.iter().cloned().zip(results).collect()
    }
}

fn parse_path_facts(
    path: &str,
    sources: Sources<'_>,
    options: ParseOptions,
) -> visitor::ParsedJavaFile {
    let bytes = match sources.read(path) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            return visitor::ParsedJavaFile {
                result: visitor::failed(path, format!("File not found: {path}")),
                method_returns: Vec::new(),
                class_fields: Vec::new(),
                call_hints: HashMap::new(),
            };
        }
        Err(error) => {
            return visitor::ParsedJavaFile {
                result: visitor::failed(path, os_error_text(&error, path)),
                method_returns: Vec::new(),
                class_fields: Vec::new(),
                call_hints: HashMap::new(),
            };
        }
    };
    match Source::decode_with(&bytes, options.exact_offsets) {
        Ok(source) => limits::with_output_budget(|| {
            visitor::parse_source_with_facts(
                path,
                &source,
                options.call_receivers,
                options.enhanced_graph,
            )
        })
        .unwrap_or_else(|error| visitor::ParsedJavaFile {
            result: visitor::failed(path, error),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
        }),
        Err(error) => visitor::ParsedJavaFile {
            result: visitor::failed(path, error),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
            call_hints: HashMap::new(),
        },
    }
}

/// `str(OSError)` for a read failure: `[Errno 13] Permission denied:
/// 'path'` (Python's `repr` of the path is approximated by plain quotes).
pub(super) fn os_error_text(error: &std::io::Error, path: &str) -> String {
    let text = error.to_string();
    match error.raw_os_error() {
        Some(code) => {
            let suffix = format!(" (os error {code})");
            let message = text.strip_suffix(&suffix).unwrap_or(&text);
            format!("[Errno {code}] {message}: '{path}'")
        }
        None => text,
    }
}

/// The two cross-file registries. Values are indexes into the file list.
#[derive(Default)]
struct Registries<'r> {
    /// Class (records included) and interface name → file; last wins.
    classes: HashMap<&'r str, usize>,
    /// Method name → `(class name, file)`, in registration order, with
    /// repeats.
    methods: HashMap<&'r str, Vec<(&'r str, usize)>>,
}

/// `_extract_global_symbols` then `_enhance_cross_file_relationships` over
/// `results`, which are in `files`' order.
fn resolve_cross_file(
    files: &[String],
    results: &mut [ParseResult],
    method_returns: &[Vec<(String, String, Option<String>)>],
    class_fields: &[Vec<(String, String, String)>],
    call_hints: &[HashMap<usize, JavaCallHint>],
    enhanced_graph: bool,
) {
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results, method_returns, class_fields, call_hints);
        return;
    }
    let mut registries = Registries::default();
    for (index, result) in results.iter().enumerate() {
        for symbol in &result.symbols {
            if !matches!(
                symbol.symbol_type,
                SymbolType::Class | SymbolType::Interface
            ) {
                continue;
            }
            registries.classes.insert(symbol.name.as_str(), index);
            // Python quirk: `symbol.name in parent_symbol` is a substring
            // test, so `Owner`'s methods include `OwnerController`'s, and a
            // class whose name occurs in the package claims every method.
            for method in &result.symbols {
                if method.symbol_type == SymbolType::Method
                    && method
                        .parent_symbol
                        .as_deref()
                        .is_some_and(|p| !p.is_empty() && p.contains(symbol.name.as_str()))
                {
                    registries
                        .methods
                        .entry(method.name.as_str())
                        .or_default()
                        .push((symbol.name.as_str(), index));
                }
            }
        }
    }

    let updates: Vec<Vec<Option<Update>>> = results
        .iter()
        .enumerate()
        .map(|(index, result)| {
            if result.symbols.is_empty() {
                return Vec::new();
            }
            let imports = imported_names(result);
            result
                .relationships
                .iter()
                .map(|r| enhance(r, index, &imports, &registries))
                .collect()
        })
        .collect();
    for (result, updates) in results.iter_mut().zip(updates) {
        for (relationship, update) in result.relationships.iter_mut().zip(updates) {
            if let Some(update) = update {
                update.apply(relationship, files);
            }
        }
    }
}

/// The simple names this file imports: the last segment of every dotted
/// `imports` target (a wildcard import contributes its package's last
/// segment).
fn imported_names(result: &ParseResult) -> std::collections::HashSet<&str> {
    result
        .relationships
        .iter()
        .filter(|r| r.relationship_type == RelationshipType::Imports)
        .filter_map(|r| r.target_symbol.rsplit_once('.').map(|(_, last)| last))
        .collect()
}

/// What `_enhance_relationship` changes on one relationship.
struct Update {
    target_file: usize,
    /// A bare call resolved to `Class.method`.
    target_symbol: Option<String>,
    /// Python rebuilds the relationship without its annotations (for
    /// `references`, the parameter context is lost).
    clear_annotations: bool,
}

impl Update {
    fn apply(self, relationship: &mut Relationship, files: &[String]) {
        relationship.target_file = Some(files[self.target_file].clone());
        if let Some(target) = self.target_symbol {
            relationship.target_symbol = target;
        }
        if self.clear_annotations {
            relationship.annotations.clear();
        }
    }
}

/// `_enhance_relationship`: the change, if the target resolves to ANOTHER
/// file. Python rebuilds the relationship with default confidence and no
/// annotations except for `creates`; only `references` carries any
/// annotation (or confidence) that this loses.
///
/// The Python `if name in imports` branches look up the same registry as
/// their `else` branches, so whether a name is imported never matters —
/// except for which class a bare method call picks.
fn enhance(
    relationship: &Relationship,
    index: usize,
    imports: &std::collections::HashSet<&str>,
    registries: &Registries<'_>,
) -> Option<Update> {
    let other_file = |name: &str| {
        registries
            .classes
            .get(name)
            .copied()
            .filter(|&f| f != index)
    };
    let plain = |file: usize, clear_annotations: bool| Update {
        target_file: file,
        target_symbol: None,
        clear_annotations,
    };
    let target = relationship.target_symbol.as_str();
    match relationship.relationship_type {
        RelationshipType::Creates
        | RelationshipType::Inheritance
        | RelationshipType::Implementation => other_file(target).map(|f| plain(f, false)),
        RelationshipType::References => other_file(target).map(|f| plain(f, true)),
        RelationshipType::Imports => target
            .rsplit_once('.')
            .and_then(|(_, class)| other_file(class))
            .map(|f| plain(f, false)),
        RelationshipType::Calls => {
            if target.contains('.') {
                // Only `Class.method` (exactly two parts) is looked up.
                let mut parts = target.split('.');
                match (parts.next(), parts.next(), parts.next()) {
                    (Some(class), Some(_), None) => other_file(class).map(|f| plain(f, false)),
                    _ => None,
                }
            } else {
                // `_find_best_method_target`: the first location whose class
                // is imported, else the first registered.
                let locations = registries.methods.get(target)?;
                let &(class, file) = locations
                    .iter()
                    .find(|(class, _)| imports.contains(class))
                    .or_else(|| locations.first())?;
                (file != index).then(|| Update {
                    target_file: file,
                    target_symbol: Some(format!("{class}.{target}")),
                    clear_annotations: false,
                })
            }
        }
        _ => None,
    }
}

fn parent_matches_type(parent: &str, type_name: &str) -> bool {
    parent == type_name || parent.ends_with(&format!(".{type_name}"))
}

fn qual_type_id(pkg: &str, nested: &str) -> String {
    if pkg.is_empty()
        || nested
            .strip_prefix(pkg)
            .is_some_and(|rest| rest.starts_with('.'))
    {
        nested.to_owned()
    } else {
        format!("{pkg}.{nested}")
    }
}

fn strip_pkg_or_stem<'a>(sym_name: &'a str, pkg: &str, stem: &str) -> &'a str {
    let prefix = if pkg.is_empty() { stem } else { pkg };
    if !prefix.is_empty()
        && let Some(rest) = sym_name
            .strip_prefix(prefix)
            .and_then(|r| r.strip_prefix('.'))
    {
        return rest;
    }
    sym_name
}

fn nested_type_in_file<'a>(full: &'a str, pkg: &str, stem: &str) -> &'a str {
    strip_pkg_or_stem(full, pkg, stem)
}

fn enclosing_java_nested_in_file(
    source_symbol: &str,
    pkg: &str,
    stem: &str,
    file_nested_types: &HashSet<String>,
) -> Option<String> {
    let stripped = strip_pkg_or_stem(source_symbol, pkg, stem);
    let mut parts: Vec<&str> = stripped.split('.').collect();
    while !parts.is_empty() {
        let joined = parts.join(".");
        if file_nested_types.contains(&joined) {
            return Some(joined);
        }
        parts.pop();
    }
    None
}

fn is_clean_dotted_java_ident(s: &str) -> bool {
    !s.is_empty()
        && s.split('.').all(|seg| {
            !seg.is_empty()
                && seg
                    .chars()
                    .next()
                    .is_some_and(|c| c.is_alphabetic() || c == '_' || c == '$')
                && seg
                    .chars()
                    .all(|c| c.is_alphanumeric() || c == '_' || c == '$')
        })
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    method_returns: &[Vec<(String, String, Option<String>)>],
    class_fields: &[Vec<(String, String, String)>],
    call_hints: &[HashMap<usize, JavaCallHint>],
) {
    type MethodReturnMap = HashMap<(String, String), Option<(usize, String, String)>>;
    type CallSpanReturnMap = HashMap<(u32, u32, u32, u32), (String, String, usize)>;
    let file_stems: Vec<String> = files.iter().map(|p| visitor::file_stem(p)).collect();
    let mut file_packages: Vec<String> = vec![String::new(); files.len()];
    let mut pkg_types: HashMap<(String, String), usize> = HashMap::new();
    let mut fq_types: HashMap<String, usize> = HashMap::new();
    let mut fq_nested: HashMap<String, String> = HashMap::new();
    let mut file_type_names: Vec<HashSet<String>> = vec![HashSet::new(); files.len()];
    let mut class_methods: HashMap<(String, String), (String, usize)> = HashMap::new();
    let mut unique_method_returns: MethodReturnMap = HashMap::new();
    let mut all_class_fields: HashMap<(String, String), (usize, String, String)> = HashMap::new();

    for (idx, result) in results.iter().enumerate() {
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Enum
            ) {
                let pkg = sym.parent_symbol.as_deref().unwrap_or("");
                if file_packages[idx].is_empty()
                    && sym.scope == super::model::Scope::Class
                    && !pkg.is_empty()
                    && pkg != file_stems[idx]
                    && sym
                        .full_name
                        .as_deref()
                        .is_some_and(|f| f == format!("{pkg}.{}", sym.name))
                {
                    pkg.clone_into(&mut file_packages[idx]);
                }
            }
        }
        if file_packages[idx].is_empty()
            && let Some(imp) = result
                .relationships
                .iter()
                .find(|r| r.relationship_type == RelationshipType::Imports)
            && imp.source_symbol != file_stems[idx]
        {
            file_packages[idx].clone_from(&imp.source_symbol);
        }
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Enum
            ) {
                let nested = sym.full_name.as_deref().map_or(sym.name.as_str(), |f| {
                    nested_type_in_file(f, &file_packages[idx], &file_stems[idx])
                });
                let fq = qual_type_id(&file_packages[idx], nested);
                file_type_names[idx].insert(nested.to_owned());
                pkg_types.insert((file_packages[idx].clone(), nested.to_owned()), idx);
                fq_types.insert(fq.clone(), idx);
                fq_nested.insert(fq, nested.to_owned());
            }
        }
    }

    for (idx, ((result, fields), rets)) in results
        .iter()
        .zip(class_fields.iter())
        .zip(method_returns.iter())
        .enumerate()
    {
        let own_pkg = &file_packages[idx];
        for (owner_nested, fname, ftype) in fields {
            let owner_fq = qual_type_id(own_pkg, owner_nested);
            all_class_fields
                .entry((owner_fq, fname.clone()))
                .or_insert_with(|| (idx, owner_nested.clone(), ftype.clone()));
        }
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            ) && let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
            {
                let mut candidates: Vec<&str> = file_type_names[idx]
                    .iter()
                    .map(String::as_str)
                    .filter(|n| parent_matches_type(parent, n))
                    .collect();
                candidates.sort_by_key(|c| std::cmp::Reverse(c.len()));
                if let Some(&canonical) = candidates.first() {
                    let owner_fq = qual_type_id(own_pkg, canonical);
                    class_methods
                        .entry((owner_fq, sym.name.clone()))
                        .or_insert_with(|| (canonical.to_owned(), idx));
                }
            }
        }
        for (owner_nested, meth, ret_opt) in rets {
            let owner_fq = qual_type_id(own_pkg, owner_nested);
            let val = ret_opt
                .as_ref()
                .map(|r| (idx, owner_nested.clone(), r.clone()));
            unique_method_returns
                .entry((owner_fq, meth.clone()))
                .and_modify(|existing| {
                    let same = match (existing.as_ref(), val.as_ref()) {
                        (Some((_, _, a)), Some((_, _, b))) => a == b,
                        (None, None) => true,
                        _ => false,
                    };
                    if !same {
                        *existing = None;
                    }
                })
                .or_insert(val);
        }
    }

    // Per-file explicit, wildcard & static member imports (JLS §6.5).
    let mut explicit_type_imports: Vec<HashMap<String, (String, usize)>> =
        vec![HashMap::new(); files.len()];
    let mut wildcard_pkgs: Vec<Vec<String>> = vec![Vec::new(); files.len()];
    let mut static_member_imports: Vec<HashMap<String, (String, usize)>> =
        vec![HashMap::new(); files.len()];
    let mut static_wildcard_types: Vec<Vec<(String, usize)>> = vec![Vec::new(); files.len()];
    for (idx, result) in results.iter().enumerate() {
        for rel in &result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            let tgt = rel.target_symbol.trim_end_matches(".*");
            let is_wild = rel
                .annotations
                .get("wildcard")
                .or_else(|| rel.annotations.get("is_wildcard"))
                .and_then(Value::as_bool)
                .unwrap_or(false)
                || rel.target_symbol.ends_with(".*");
            let is_static = rel
                .annotations
                .get("is_static")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            if is_static {
                if is_wild {
                    if let Some(&fidx) = fq_types.get(tgt) {
                        static_wildcard_types[idx].push((tgt.to_owned(), fidx));
                    }
                } else if let Some((owner_fq, member)) = tgt.rsplit_once('.') {
                    if let Some(&type_fidx) = fq_types.get(tgt) {
                        explicit_type_imports[idx]
                            .insert(member.to_owned(), (tgt.to_owned(), type_fidx));
                    }
                    if let Some(&owner_fidx) = fq_types.get(owner_fq) {
                        static_member_imports[idx]
                            .insert(member.to_owned(), (owner_fq.to_owned(), owner_fidx));
                    }
                }
                continue;
            }
            if is_wild {
                wildcard_pkgs[idx].push(tgt.to_owned());
            } else if let Some(&fidx) = fq_types.get(tgt) {
                let short = tgt.rsplit('.').next().unwrap_or(tgt);
                explicit_type_imports[idx].insert(short.to_owned(), (tgt.to_owned(), fidx));
            } else if let Some((owner_fq, _member)) = tgt.rsplit_once('.') {
                if let Some(&owner_fidx) = fq_types.get(owner_fq) {
                    let owner_short = owner_fq.rsplit('.').next().unwrap_or(owner_fq);
                    explicit_type_imports[idx]
                        .insert(owner_short.to_owned(), (owner_fq.to_owned(), owner_fidx));
                }
                wildcard_pkgs[idx].push(tgt.to_owned());
            }
        }
    }

    let lookup_fq_hit = |fq: &str| -> Option<(String, String, usize)> {
        let &fidx = fq_types.get(fq)?;
        let nested = fq_nested.get(fq)?.clone();
        Some((fq.to_owned(), nested, fidx))
    };

    let resolve_java_type_fq = |src_idx: usize,
                                enclosing_nested: Option<&str>,
                                type_name: &str|
     -> Option<(String, String, usize)> {
        if let Some(hit) = lookup_fq_hit(type_name) {
            return Some(hit);
        }
        let own_pkg = &file_packages[src_idx];

        let resolve_head_simple = |simple: &str| -> Option<(String, String, usize)> {
            if let Some(enc) = enclosing_nested {
                let mut parts: Vec<&str> = enc.split('.').collect();
                while !parts.is_empty() {
                    let prefix = parts.join(".");
                    let member_nested = format!("{prefix}.{simple}");
                    let cand_fq = qual_type_id(own_pkg, &member_nested);
                    if let Some(hit) = lookup_fq_hit(&cand_fq) {
                        return Some(hit);
                    }
                    if parts.last().copied() == Some(simple) {
                        let self_fq = qual_type_id(own_pkg, &prefix);
                        if let Some(hit) = lookup_fq_hit(&self_fq) {
                            return Some(hit);
                        }
                    }
                    parts.pop();
                }
            }
            if let Some((fq, fidx)) = explicit_type_imports[src_idx].get(simple)
                && let Some(nested) = fq_nested.get(fq)
            {
                return Some((fq.clone(), nested.clone(), *fidx));
            }
            let same_pkg_fq = qual_type_id(own_pkg, simple);
            if let Some(hit) = lookup_fq_hit(&same_pkg_fq) {
                return Some(hit);
            }
            let mut static_hits: Vec<(String, String, usize)> = Vec::new();
            for (outer_fq, _) in &static_wildcard_types[src_idx] {
                let cand = format!("{outer_fq}.{simple}");
                if let Some(hit) = lookup_fq_hit(&cand)
                    && !static_hits.iter().any(|(f, _, _)| f == &hit.0)
                {
                    static_hits.push(hit);
                }
            }
            if static_hits.len() == 1 {
                return static_hits.into_iter().next();
            }
            let mut wild_hits: Vec<(String, String, usize)> = Vec::new();
            for wpkg in &wildcard_pkgs[src_idx] {
                let cand = qual_type_id(wpkg, simple);
                if let Some(hit) = lookup_fq_hit(&cand)
                    && !wild_hits.iter().any(|(f, _, _)| f == &hit.0)
                {
                    wild_hits.push(hit);
                }
            }
            if wild_hits.len() == 1 {
                return wild_hits.into_iter().next();
            }
            None
        };

        if let Some((head, tail)) = type_name.split_once('.') {
            if let Some((head_fq, _, _)) = resolve_head_simple(head) {
                let joined = format!("{head_fq}.{tail}");
                if let Some(hit) = lookup_fq_hit(&joined) {
                    return Some(hit);
                }
            }
            for wpkg in &wildcard_pkgs[src_idx] {
                let cand = qual_type_id(wpkg, type_name);
                if let Some(hit) = lookup_fq_hit(&cand) {
                    return Some(hit);
                }
            }
            return None;
        }

        resolve_head_simple(type_name)
    };

    // Build qualified class inheritance map `sub_fq -> Vec<base_fq>`.
    let mut class_bases_fq: HashMap<String, Vec<String>> = HashMap::new();
    for (idx, result) in results.iter().enumerate() {
        let own_pkg = &file_packages[idx];
        for rel in &result.relationships {
            if matches!(
                rel.relationship_type,
                RelationshipType::Inheritance | RelationshipType::Implementation
            ) {
                let sub_nested = strip_pkg_or_stem(&rel.source_symbol, own_pkg, &file_stems[idx]);
                let sub_fq = qual_type_id(own_pkg, sub_nested);
                if let Some((base_fq, _, _)) =
                    resolve_java_type_fq(idx, Some(sub_nested), &rel.target_symbol)
                    && base_fq != sub_fq
                {
                    let entry = class_bases_fq.entry(sub_fq).or_default();
                    if !entry.iter().any(|b| b == &base_fq) {
                        entry.push(base_fq);
                    }
                }
            }
        }
    }

    let collect_supertypes_fq = |start_fq: &str| -> Vec<String> {
        let mut bases = Vec::new();
        let mut seen = HashSet::new();
        let mut queue = VecDeque::new();
        seen.insert(start_fq.to_owned());
        queue.push_back(start_fq.to_owned());
        for _ in 0..MAX_INHERITANCE_HOPS {
            let level = queue.len();
            if level == 0 {
                break;
            }
            for _ in 0..level {
                if let Some(cur) = queue.pop_front()
                    && let Some(parents) = class_bases_fq.get(&cur)
                {
                    for p in parents {
                        if seen.insert(p.clone()) {
                            bases.push(p.clone());
                            queue.push_back(p.clone());
                        }
                    }
                }
            }
        }
        bases
    };

    let lookup_return_type_fq =
        |owner_fq: &str, meth_name: &str| -> Option<(String, String, usize)> {
            let check = |cls_fq: &str| -> Option<(String, String, usize)> {
                if let Some(Some((decl_idx, decl_nested, raw_ret))) =
                    unique_method_returns.get(&(cls_fq.to_owned(), meth_name.to_owned()))
                {
                    return resolve_java_type_fq(*decl_idx, Some(decl_nested), raw_ret)
                        .or_else(|| Some((raw_ret.clone(), raw_ret.clone(), *decl_idx)));
                }
                None
            };
            if let Some(hit) = check(owner_fq) {
                return Some(hit);
            }
            for sup_fq in collect_supertypes_fq(owner_fq) {
                if let Some(hit) = check(&sup_fq) {
                    return Some(hit);
                }
            }
            None
        };

    let lookup_field_type_fq =
        |owner_fq: &str, field_name: &str| -> Option<(String, String, usize)> {
            let check = |cls_fq: &str| -> Option<(String, String, usize)> {
                if let Some((decl_idx, decl_nested, raw_ft)) =
                    all_class_fields.get(&(cls_fq.to_owned(), field_name.to_owned()))
                {
                    return resolve_java_type_fq(*decl_idx, Some(decl_nested), raw_ft)
                        .or_else(|| Some((raw_ft.clone(), raw_ft.clone(), *decl_idx)));
                }
                None
            };
            if let Some(hit) = check(owner_fq) {
                return Some(hit);
            }
            for sup_fq in collect_supertypes_fq(owner_fq) {
                if let Some(hit) = check(&sup_fq) {
                    return Some(hit);
                }
            }
            None
        };

    for (src_idx, result) in results.iter_mut().enumerate() {
        if result.symbols.is_empty() {
            continue;
        }
        let src_is_test = crate::linkers::tests::is_test_path(&files[src_idx]);
        let own_pkg = file_packages[src_idx].clone();
        let own_stem = file_stems[src_idx].clone();
        for rel in &mut result.relationships {
            if rel.annotations.get("local").and_then(Value::as_bool) == Some(true) {
                rel.target_file = None;
                continue;
            }
            let src_nested = enclosing_java_nested_in_file(
                &rel.source_symbol,
                &own_pkg,
                &own_stem,
                &file_type_names[src_idx],
            );
            let tgt = rel.target_symbol.clone();
            if matches!(
                rel.relationship_type,
                RelationshipType::Creates
                    | RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::References
                    | RelationshipType::Imports
            ) && let Some((_, _, fidx)) =
                resolve_java_type_fq(src_idx, src_nested.as_deref(), &tgt)
                && fidx != src_idx
            {
                rel.target_file = Some(files[fidx].clone());
            }
        }

        let mut call_indices: Vec<usize> = result
            .relationships
            .iter()
            .enumerate()
            .filter_map(|(i, r)| (r.relationship_type == RelationshipType::Calls).then_some(i))
            .collect();
        call_indices.sort_by_key(|&i| {
            let r = result.relationships[i].source_range.unwrap_or_default();
            (r.end.line, r.end.column, r.start.line, r.start.column)
        });
        let mut call_return_by_span: CallSpanReturnMap = HashMap::new();
        for ri in call_indices {
            let hint = call_hints[src_idx].get(&ri).cloned().unwrap_or_default();
            let rel = &mut result.relationships[ri];
            let tgt = rel.target_symbol.clone();
            let recv_kind = rel
                .annotations
                .get("receiver")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_owned();
            let recv_prefix = rel
                .annotations
                .get("receiver_name")
                .or_else(|| rel.annotations.get("receiver_path"))
                .and_then(Value::as_str)
                .map(str::to_owned);
            let src_nested = enclosing_java_nested_in_file(
                &rel.source_symbol,
                &own_pkg,
                &own_stem,
                &file_type_names[src_idx],
            );
            let src_cls_fq = src_nested.as_deref().map(|n| qual_type_id(&own_pkg, n));
            let mut recv_resolved: Option<(String, String, usize)> = rel
                .annotations
                .get("receiver_type")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .map(|raw_ty| {
                    resolve_java_type_fq(src_idx, src_nested.as_deref(), raw_ty)
                        .unwrap_or_else(|| (raw_ty.to_owned(), raw_ty.to_owned(), src_idx))
                })
                .or_else(|| {
                    rel.annotations
                        .get("receiver_name")
                        .and_then(Value::as_str)
                        .and_then(|n| resolve_java_type_fq(src_idx, src_nested.as_deref(), n))
                });

            if recv_resolved.is_none()
                && !tgt.contains('.')
                && let Some(span_key) = hint.inner_call_span
                && let Some(ret_hit) = call_return_by_span.get(&span_key)
            {
                recv_resolved = Some(ret_hit.clone());
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(ret_hit.1.clone()));
            }
            if recv_resolved.is_none()
                && !tgt.contains('.')
                && let Some(ref field_hint) = hint.field_recv
            {
                let found = match field_hint {
                    JavaFieldRecvHint::This(fname) => src_cls_fq
                        .as_deref()
                        .and_then(|sc| lookup_field_type_fq(sc, fname)),
                    JavaFieldRecvHint::Super(fname) => src_cls_fq.as_deref().and_then(|sc| {
                        collect_supertypes_fq(sc)
                            .into_iter()
                            .find_map(|sup| lookup_field_type_fq(&sup, fname))
                    }),
                    JavaFieldRecvHint::TypedObj { base_type, field } => {
                        resolve_java_type_fq(src_idx, src_nested.as_deref(), base_type)
                            .and_then(|(bfq, _, _)| lookup_field_type_fq(&bfq, field))
                    }
                    JavaFieldRecvHint::IdentObj { base_ident, field } => {
                        let base_fq = src_cls_fq
                            .as_deref()
                            .and_then(|sc| lookup_field_type_fq(sc, base_ident))
                            .or_else(|| {
                                static_member_imports[src_idx]
                                    .get(base_ident)
                                    .and_then(|(oc_fq, _)| lookup_field_type_fq(oc_fq, base_ident))
                            })
                            .or_else(|| {
                                static_wildcard_types[src_idx]
                                    .iter()
                                    .find_map(|(oc_fq, _)| lookup_field_type_fq(oc_fq, base_ident))
                            })
                            .or_else(|| {
                                resolve_java_type_fq(src_idx, src_nested.as_deref(), base_ident)
                            });
                        base_fq.and_then(|(bfq, _, _)| lookup_field_type_fq(&bfq, field))
                    }
                };
                if let Some(hit) = found {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(hit.1.clone()));
                    recv_resolved = Some(hit);
                }
            }
            if recv_resolved.is_none()
                && recv_kind == "name"
                && let Some(rname) = recv_prefix.as_deref()
            {
                let found = src_cls_fq
                    .as_deref()
                    .and_then(|sc| lookup_field_type_fq(sc, rname))
                    .or_else(|| {
                        static_member_imports[src_idx]
                            .get(rname)
                            .and_then(|(oc_fq, _)| lookup_field_type_fq(oc_fq, rname))
                    })
                    .or_else(|| {
                        static_wildcard_types[src_idx]
                            .iter()
                            .find_map(|(oc_fq, _)| lookup_field_type_fq(oc_fq, rname))
                    });
                if let Some(hit) = found {
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(hit.1.clone()));
                    recv_resolved = Some(hit);
                }
            }

            if let Some((_, ref nested_rt, _)) = recv_resolved
                && rel.annotations.contains_key("receiver_type")
            {
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(nested_rt.clone()));
            }

            let mut resolved_in_linker = false;
            let mut resolved_owner_fq: Option<String> = None;
            let mut resolved_meth_name: Option<String> = None;

            let lookup_cls_method_fq =
                |owner_fq: &str, meth: &str| -> Option<(String, String, usize)> {
                    if let Some((def_nested, fidx)) =
                        class_methods.get(&(owner_fq.to_owned(), meth.to_owned()))
                        && (src_is_test || !crate::linkers::tests::is_test_path(&files[*fidx]))
                    {
                        return Some((owner_fq.to_owned(), def_nested.clone(), *fidx));
                    }
                    for sup_fq in collect_supertypes_fq(owner_fq) {
                        if let Some((def_nested, fidx)) =
                            class_methods.get(&(sup_fq.clone(), meth.to_owned()))
                            && (src_is_test || !crate::linkers::tests::is_test_path(&files[*fidx]))
                        {
                            return Some((sup_fq, def_nested.clone(), *fidx));
                        }
                    }
                    None
                };

            if let Some((left, meth)) = tgt.rsplit_once('.') {
                let owner_hit = recv_resolved
                    .clone()
                    .or_else(|| resolve_java_type_fq(src_idx, src_nested.as_deref(), left));
                if let Some((owner_fq, _, fidx_type)) = owner_hit {
                    if let Some((def_fq, def_nested, fidx)) = lookup_cls_method_fq(&owner_fq, meth)
                    {
                        rel.target_symbol = format!("{def_nested}.{meth}");
                        if fidx != src_idx {
                            rel.target_file = Some(files[fidx].clone());
                        }
                        resolved_in_linker = true;
                        resolved_owner_fq = Some(def_fq);
                        resolved_meth_name = Some(meth.to_owned());
                    } else if src_is_test || !crate::linkers::tests::is_test_path(&files[fidx_type])
                    {
                        let left_tail = left.rsplit('.').next().unwrap_or(left);
                        if left_tail == meth {
                            if let Some(nested) = fq_nested.get(&owner_fq) {
                                rel.target_symbol.clone_from(nested);
                            }
                            if fidx_type != src_idx {
                                rel.target_file = Some(files[fidx_type].clone());
                            }
                            resolved_in_linker = true;
                        }
                    }
                }
            } else if let Some(ref cls_fq) = recv_resolved
                .as_ref()
                .map(|(fq, _, _)| fq.clone())
                .or_else(|| {
                    if recv_kind == "super"
                        && let Some(ref qsup) = hint.qualified_super
                    {
                        resolve_java_type_fq(src_idx, src_nested.as_deref(), qsup)
                            .map(|(fq, _, _)| fq)
                    } else {
                        matches!(recv_kind.as_str(), "" | "none" | "this" | "super")
                            .then_some(src_cls_fq.clone())
                            .flatten()
                    }
                })
            {
                let resolved_call = if recv_kind == "super" {
                    collect_supertypes_fq(cls_fq)
                        .into_iter()
                        .find_map(|sup_fq| {
                            class_methods
                                .get(&(sup_fq.clone(), tgt.clone()))
                                .filter(|(_, f)| {
                                    src_is_test || !crate::linkers::tests::is_test_path(&files[*f])
                                })
                                .map(|(def_nested, f)| (sup_fq, def_nested.clone(), *f))
                        })
                } else {
                    lookup_cls_method_fq(cls_fq, &tgt)
                        .or_else(|| {
                            (recv_kind == "none")
                                .then(|| static_member_imports[src_idx].get(&tgt).cloned())
                                .flatten()
                                .and_then(|(oc_fq, _)| lookup_cls_method_fq(&oc_fq, &tgt))
                        })
                        .or_else(|| {
                            (recv_kind == "none")
                                .then(|| {
                                    static_wildcard_types[src_idx]
                                        .iter()
                                        .find_map(|(oc_fq, _)| lookup_cls_method_fq(oc_fq, &tgt))
                                })
                                .flatten()
                        })
                };
                if let Some((def_fq, def_nested, fidx)) = resolved_call {
                    rel.target_symbol = format!("{def_nested}.{tgt}");
                    if fidx != src_idx {
                        rel.target_file = Some(files[fidx].clone());
                    }
                    resolved_in_linker = true;
                    resolved_owner_fq = Some(def_fq);
                    resolved_meth_name = Some(tgt.clone());
                }
            } else if recv_kind == "none"
                && !tgt.contains('.')
                && let Some((def_fq, def_nested, fidx)) = static_member_imports[src_idx]
                    .get(&tgt)
                    .and_then(|(oc_fq, _)| lookup_cls_method_fq(oc_fq, &tgt))
                    .or_else(|| {
                        static_wildcard_types[src_idx]
                            .iter()
                            .find_map(|(oc_fq, _)| lookup_cls_method_fq(oc_fq, &tgt))
                    })
            {
                rel.target_symbol = format!("{def_nested}.{tgt}");
                if fidx != src_idx {
                    rel.target_file = Some(files[fidx].clone());
                }
                resolved_in_linker = true;
                resolved_owner_fq = Some(def_fq);
                resolved_meth_name = Some(tgt.clone());
            }

            if !resolved_in_linker && !matches!(recv_kind.as_str(), "" | "none" | "this") {
                rel.target_file = None;
                rel.annotations
                    .insert("unresolved_receiver".to_owned(), Value::Bool(true));
                if !rel.target_symbol.contains('.') {
                    if let Some((_, ref nested_ty, _)) = recv_resolved {
                        rel.target_symbol = format!("{nested_ty}.{tgt}");
                    } else if recv_kind != "super"
                        && let Some(pfx) = recv_prefix
                            .as_deref()
                            .filter(|p| is_clean_dotted_java_ident(p))
                    {
                        rel.target_symbol = format!("{pfx}.{tgt}");
                    }
                }
            }

            if let (Some(def_fq), Some(meth), Some(rng)) =
                (resolved_owner_fq, resolved_meth_name, rel.source_range)
                && let Some(ret_hit) = lookup_return_type_fq(&def_fq, &meth)
            {
                call_return_by_span.insert(
                    (
                        rng.start.line,
                        rng.start.column,
                        rng.end.line,
                        rng.end.column,
                    ),
                    ret_hit,
                );
            }
        }
        let mut seen = HashSet::new();
        result.relationships.retain(|r| {
            let line = r.source_range.map_or(0, |rng| rng.start.line);
            let col = r.source_range.map_or(0, |rng| rng.start.column);
            seen.insert((
                r.relationship_type,
                r.source_symbol.clone(),
                r.target_symbol.clone(),
                r.target_file.clone(),
                line,
                col,
            ))
        });
    }
}

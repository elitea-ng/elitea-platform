//! The C++ parser: the Python `CppEnhancedParser`
//! (`cpp_enhanced_parser.py`).
//!
//! Per file (`parse_file`), in parallel:
//!
//! 1. `symbols` — the `SymbolExtractor` pass, with the field, signature,
//!    alias and override relationships it keeps aside;
//! 2. `relations` — the `RelationshipExtractor` pass over those symbols;
//! 3. its relationships, then pass one's, have every `::` in a full name,
//!    parent, source and target replaced by `.`;
//! 4. `BaseParser.validate_result`: duplicates dropped (first wins), then
//!    every relationship whose source and target are both unknown to the
//!    file (a file-stem source counts as known).
//!
//! Then `parse_multiple_files`' two cross-file passes over the files that
//! produced symbols, in the caller's sorted order (Python's thread pool
//! collects `as_completed`; the reference dump makes that submission order):
//! registries of class, function and other symbol names → file, where the
//! FIRST file wins unless a later one is a header (`.h`, `.hpp`, `.hxx`,
//! `.h++` — not `.hh`), which always overwrites; then `inheritance`,
//! `calls`, `references`, `creates` and `defines_body` targets get the
//! registered file when it is another one.
//!
//! The registries hold names AFTER normalisation, so Python's extra
//! `Class::method` registration (guarded by `'::' in full_name`) never
//! fires and is not ported.
//!
//! One difference is deliberate: Python walks the tree recursively under
//! its default recursion limit (1000 frames), so a function body nested
//! some 450 levels deep fails the whole file with `Parse error: maximum
//! recursion depth exceeded`. The exact depth depends on the caller's
//! stack, so it cannot be reproduced; this parser parses such a file
//! normally, on a large worker stack, up to
//! `limits::MAX_TREE_DEPTH` tree levels (deeper, the file fails alone with
//! `maximum recursion depth exceeded`).

mod names;
mod preproc;
mod relations;
mod source;
mod symbols;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::limits;
use super::model::{ParseResult, RelationshipType, SymbolType};
use crate::input::Sources;
use elitea_engine_core::pystr::stem;
use rayon::prelude::*;
use serde_json::Value;
use source::Source;
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};

/// Maximum `#include` hops followed when scoping C++ cross-file lookups.
pub const MAX_CPP_INCLUDE_HOPS: usize = 6;

/// Maximum inheritance hops followed when resolving C++ base-class methods.
pub const MAX_CPP_INHERITANCE_HOPS: usize = 8;

/// The C++ [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct CppParser;

/// Worker stack for the recursive walks: a debug build's frames overflow a
/// 2 MiB stack on a deeply nested expression.
const WORKER_STACK: usize = 64 * 1024 * 1024;

impl LanguageParser for CppParser {
    fn language(&self) -> &'static str {
        "cpp"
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
        let macro_table = options
            .enhanced_graph
            .then(|| preproc::MacroTable::collect(files, sources));
        let parse_all = || -> Vec<ParseResult> {
            files
                .par_iter()
                .map(|f| parse_path(f, sources, options, macro_table.as_ref()))
                .collect()
        };
        let mut results = match limits::on_worker_pool("C++", WORKER_STACK, parse_all) {
            Ok(results) => results,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), failed(f, error.clone())))
                    .collect();
            }
        };
        resolve_cross_file(files, &mut results, options.enhanced_graph);
        files.iter().cloned().zip(results).collect()
    }
}

/// `parse_file(path)`: a read failure is `Parse error: <OSError>`; bytes
/// never fail (`errors='ignore'`).
fn parse_path(
    path: &str,
    sources: Sources<'_>,
    options: ParseOptions,
    macro_table: Option<&preproc::MacroTable>,
) -> ParseResult {
    match sources.read(path) {
        Ok(bytes) => {
            let source = Source::decode_with(&bytes, options.exact_offsets);
            limits::with_output_budget(|| parse_source_with(path, &source, options, macro_table))
                .unwrap_or_else(|error| failed(path, error.to_owned()))
        }
        Err(error) => failed(
            path,
            format!("Parse error: {}", os_error_text(&error, path)),
        ),
    }
}

fn failed(path: &str, error: String) -> ParseResult {
    let mut result = ParseResult::new(path, "cpp");
    result.errors.push(error);
    result
}

/// `str(OSError)`: `[Errno 2] No such file or directory: 'path'`.
fn os_error_text(error: &std::io::Error, path: &str) -> String {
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

/// One file's text through both passes, normalisation and validation (`ParseOptions::default()`).
#[cfg(test)]
fn parse_source(path: &str, source: &Source) -> ParseResult {
    parse_source_with(path, source, ParseOptions::default(), None)
}

fn parse_source_with(
    path: &str,
    source: &Source,
    options: ParseOptions,
    macro_table: Option<&preproc::MacroTable>,
) -> ParseResult {
    let mut parser = tree_sitter::Parser::new();
    if parser
        .set_language(&tree_sitter_cpp::LANGUAGE.into())
        .is_err()
    {
        return failed(path, "Tree-sitter parser not available".to_owned());
    }
    let neutralized_source;
    let ast_source = if let Some(table) = macro_table {
        let neutralized = table.neutralize(source.as_str());
        debug_assert_eq!(neutralized.len(), source.as_str().len());
        neutralized_source = Source::from_text_with(neutralized, options.exact_offsets);
        &neutralized_source
    } else {
        source
    };
    let Some(tree) = parser.parse(ast_source.bytes(), None) else {
        return failed(path, "Failed to parse C++ file".to_owned());
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        return failed(path, format!("Parse error: {}", limits::RECURSION_ERROR));
    }
    let file_stem = stem(path);
    let extracted = symbols::extract_with(
        root,
        ast_source,
        source,
        path,
        file_stem,
        options.enhanced_graph,
    );
    let mut symbols = extracted.symbols;
    let mut relationships = relations::extract_with(
        root,
        ast_source,
        path,
        file_stem,
        &symbols,
        options.enhanced_graph,
    );
    relationships.extend(extracted.relationships);
    for symbol in &mut symbols {
        normalise(&mut symbol.full_name);
        normalise(&mut symbol.parent_symbol);
    }
    for relationship in &mut relationships {
        relationship.source_symbol = relationship.source_symbol.replace("::", ".");
        if !(options.enhanced_graph
            && relationship.relationship_type == RelationshipType::Imports
            && relationship.target_symbol.starts_with("include::"))
        {
            relationship.target_symbol = relationship.target_symbol.replace("::", ".");
        }
    }
    let mut result = ParseResult::new(path, "cpp");
    result.symbols = symbols;
    result.relationships = relationships;
    result.validate();
    result
}

/// `_normalize_full_name`: `::` → `.`.
fn normalise(name: &mut Option<String>) {
    if let Some(text) = name.as_mut().filter(|t| t.contains("::")) {
        *text = text.replace("::", ".");
    }
}

/// The three cross-file registries; values index the file list.
#[derive(Default)]
struct Registries {
    classes: HashMap<String, usize>,
    functions: HashMap<String, usize>,
    symbols: HashMap<String, usize>,
}

/// `name not in registry or is_header`: the first file wins, a header
/// always overwrites.
fn register(registry: &mut HashMap<String, usize>, name: &str, file: usize, is_header: bool) {
    if is_header || !registry.contains_key(name) {
        registry.insert(name.to_owned(), file);
    }
}

/// `_extract_global_symbols` then `_enhance_cross_file_relationships`.
fn resolve_cross_file(files: &[String], results: &mut [ParseResult], enhanced_graph: bool) {
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results);
        return;
    }
    let mut registries = Registries::default();
    for (index, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        if result.symbols.is_empty() {
            continue;
        }
        let is_header = [".h", ".hpp", ".hxx", ".h++"]
            .iter()
            .any(|suffix| path.ends_with(suffix));
        for symbol in &result.symbols {
            let full = symbol.full_name.as_deref().filter(|f| !f.is_empty());
            match symbol.symbol_type {
                SymbolType::Class | SymbolType::Struct => {
                    register(&mut registries.classes, &symbol.name, index, is_header);
                    if let Some(full) = full {
                        register(&mut registries.classes, full, index, is_header);
                        register(&mut registries.symbols, full, index, is_header);
                    }
                    register(&mut registries.symbols, &symbol.name, index, is_header);
                }
                SymbolType::Function | SymbolType::Method => {
                    register(&mut registries.functions, &symbol.name, index, is_header);
                    if let Some(full) = full {
                        register(&mut registries.functions, full, index, is_header);
                        register(&mut registries.symbols, full, index, is_header);
                    }
                    register(&mut registries.symbols, &symbol.name, index, is_header);
                }
                SymbolType::Constant | SymbolType::Macro => {
                    register(&mut registries.symbols, &symbol.name, index, is_header);
                    if let Some(full) = full {
                        register(&mut registries.symbols, full, index, is_header);
                    }
                }
                _ => {}
            }
        }
    }
    for result in results.iter_mut() {
        if result.symbols.is_empty() {
            continue;
        }
        for relationship in &mut result.relationships {
            let target = relationship.target_symbol.as_str();
            let other = |file: usize| (files[file] != relationship.source_file).then_some(file);
            let found = match relationship.relationship_type {
                RelationshipType::Inheritance
                | RelationshipType::Calls
                | RelationshipType::References
                | RelationshipType::Creates => registries
                    .classes
                    .get(target)
                    .or_else(|| registries.functions.get(target))
                    .or_else(|| registries.symbols.get(target))
                    .and_then(|&file| other(file)),
                RelationshipType::DefinesBody => registries
                    .functions
                    .get(target)
                    .and_then(|&file| other(file))
                    .or_else(|| registries.symbols.get(target).and_then(|&file| other(file))),
                _ => None,
            };
            if let Some(file) = found {
                relationship.target_file = Some(files[file].clone());
            }
        }
    }
}

fn is_header_path(path: &str) -> bool {
    [".h", ".hpp", ".hxx", ".h++", ".hh"]
        .iter()
        .any(|suffix| path.ends_with(suffix))
}

fn is_cpp_test_path(path: &str) -> bool {
    path.starts_with("test/")
        || path.contains("/test/")
        || path.contains("/tests/")
        || path.ends_with("_test.cc")
        || path.ends_with("-test.cc")
        || path.ends_with("_test.cpp")
}

fn resolve_include_file(src_path: &str, include_path: &str, files: &[String]) -> Option<usize> {
    let clean = include_path.trim_start_matches("./").replace('\\', "/");
    let src_dir = src_path.rsplit_once('/').map_or("", |(d, _)| d);
    if !src_dir.is_empty() {
        let relative = format!("{src_dir}/{clean}");
        if let Some(idx) = files.iter().position(|f| f == &relative) {
            return Some(idx);
        }
    }
    let suffix = format!("/{clean}");
    files
        .iter()
        .enumerate()
        .filter(|(_, f)| *f == &clean || f.ends_with(&suffix))
        .min_by_key(|(_, f)| f.len())
        .map(|(i, _)| i)
}

fn strip_cpp_stem<'a>(full: &'a str, file_stem: &str) -> &'a str {
    let prefix = format!("{file_stem}.");
    full.strip_prefix(&prefix).unwrap_or(full)
}

fn strip_leading_ns(name: &str) -> &str {
    let mut s = name;
    for prefix in ["fmt.", "v10.", "v11."] {
        if let Some(rest) = s.strip_prefix(prefix) {
            s = rest;
        }
    }
    s
}

#[derive(Clone)]
#[allow(clippy::struct_excessive_bools)]
struct CrossFileEntry {
    file: usize,
    has_body: bool,
    is_decl: bool,
    is_header: bool,
    is_specialization: bool,
    symbol_type: SymbolType,
    full_name: String,
}

fn pick_cross_file_entry<'a>(
    entries: &'a [CrossFileEntry],
    files: &[String],
    src_is_test: bool,
    src_full: &str,
    check_self: bool,
    is_specializes: bool,
) -> Option<&'a CrossFileEntry> {
    let iter = entries.iter().filter(|e| {
        !(check_self && e.full_name == src_full)
            && (src_is_test || !is_cpp_test_path(&files[e.file]))
    });
    if is_specializes {
        iter.min_by_key(|e| {
            (
                usize::from(e.is_specialization),
                usize::from(!matches!(
                    e.symbol_type,
                    SymbolType::Class | SymbolType::Struct
                )),
                usize::from(!e.is_header),
                usize::from(!e.has_body),
                e.file,
            )
        })
    } else {
        iter.min_by_key(|e| {
            (
                usize::from(e.symbol_type == SymbolType::TypeAlias),
                usize::from(!e.is_header),
                usize::from(!e.has_body),
                e.file,
            )
        })
    }
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(files: &[String], results: &mut [ParseResult]) {
    let mut direct_includes: Vec<Vec<usize>> = vec![Vec::new(); files.len()];
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        for rel in &mut result.relationships {
            if rel.relationship_type == RelationshipType::Imports
                && let Some(inc_path) = rel
                    .annotations
                    .get("include_path")
                    .and_then(Value::as_str)
                    .or_else(|| rel.target_symbol.strip_prefix("include::"))
                && let Some(target_idx) = resolve_include_file(path, inc_path, files)
                && target_idx != idx
            {
                rel.target_file = Some(files[target_idx].clone());
                direct_includes[idx].push(target_idx);
            }
        }
    }

    // Companion header <-> impl links (e.g. `src/os.cc` <-> `include/fmt/os.h`)
    let mut by_stem: HashMap<&str, Vec<usize>> = HashMap::new();
    for (idx, path) in files.iter().enumerate() {
        by_stem.entry(stem(path)).or_default().push(idx);
    }

    // Transitive #include closure + companion headers per file (bounded)
    let mut reachable_order: Vec<Vec<usize>> = Vec::with_capacity(files.len());
    for src_idx in 0..files.len() {
        let mut seen = HashSet::new();
        let mut order = Vec::new();
        let mut queue: VecDeque<(usize, usize)> = VecDeque::new();
        seen.insert(src_idx);
        if let Some(companions) = by_stem.get(stem(&files[src_idx])) {
            for &comp in companions {
                if seen.insert(comp) {
                    order.push(comp);
                    queue.push_back((comp, 1));
                }
            }
        }
        for &inc in &direct_includes[src_idx] {
            if seen.insert(inc) {
                order.push(inc);
                queue.push_back((inc, 1));
            }
        }
        while let Some((cur, depth)) = queue.pop_front() {
            if depth >= MAX_CPP_INCLUDE_HOPS {
                continue;
            }
            for &next in &direct_includes[cur] {
                if seen.insert(next) {
                    order.push(next);
                    queue.push_back((next, depth + 1));
                }
            }
        }
        reachable_order.push(order);
    }

    // Index symbols: (exact_full, stem_stripped, ns_stripped, bare_name) -> Vec<CrossFileEntry>
    let mut decl_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut sym_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut per_file_entries: Vec<HashMap<String, Vec<CrossFileEntry>>> =
        vec![HashMap::new(); files.len()];
    let mut class_bases: HashMap<String, Vec<String>> = HashMap::new();
    let mut alias_map: HashMap<String, String> = HashMap::new();

    for (index, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        let fstem = stem(path);
        let is_header = is_header_path(path);
        for symbol in &result.symbols {
            if matches!(
                symbol.symbol_type,
                SymbolType::Module
                    | SymbolType::Variable
                    | SymbolType::Parameter
                    | SymbolType::Namespace
            ) {
                continue;
            }
            if symbol.symbol_type == SymbolType::TypeAlias
                && let Some(ret) = symbol.return_type.as_deref()
            {
                let unwrapped = names::unwrap_cpp_wrapper_type(ret).replace("::", ".");
                let target = strip_leading_ns(&unwrapped).to_owned();
                if !target.is_empty() && !names::is_cpp_type_trait_metafunction(&target) {
                    alias_map
                        .entry(symbol.name.clone())
                        .or_insert_with(|| target.clone());
                    if let Some(full) = symbol.full_name.as_deref() {
                        let s = strip_leading_ns(strip_cpp_stem(full, fstem)).to_owned();
                        alias_map.entry(s).or_insert(target);
                    }
                }
            }
            let full = symbol
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
                .unwrap_or(&symbol.name)
                .to_owned();
            let stripped = strip_cpp_stem(&full, fstem).to_owned();
            let ns_stripped = strip_leading_ns(&stripped).to_owned();
            let has_body = symbol
                .metadata
                .get("has_body")
                .is_some_and(|v| v == &Value::Bool(true));
            let is_decl = symbol
                .metadata
                .get("has_body")
                .is_some_and(|v| v == &Value::Bool(false));
            let is_specialization = symbol
                .metadata
                .get("specialization_args")
                .is_some_and(|v| !v.is_null());

            let entry = CrossFileEntry {
                file: index,
                has_body,
                is_decl,
                is_header,
                is_specialization,
                symbol_type: symbol.symbol_type,
                full_name: full.clone(),
            };
            let mut keys = Vec::with_capacity(4);
            keys.push(full.clone());
            if stripped != full {
                keys.push(stripped.clone());
            }
            if ns_stripped != stripped {
                keys.push(ns_stripped.clone());
            }
            if symbol.name != full && symbol.name != stripped {
                keys.push(symbol.name.clone());
            }
            for k in &keys {
                per_file_entries[index]
                    .entry(k.clone())
                    .or_default()
                    .push(entry.clone());
                sym_by_key.entry(k.clone()).or_default().push(entry.clone());
                if is_decl || (is_header && !has_body) {
                    decl_by_key
                        .entry(k.clone())
                        .or_default()
                        .push(entry.clone());
                }
            }
        }
        for rel in &result.relationships {
            if matches!(
                rel.relationship_type,
                RelationshipType::Inheritance | RelationshipType::Specializes
            ) {
                let sub = strip_leading_ns(strip_cpp_stem(&rel.source_symbol, fstem)).to_owned();
                let sup = strip_leading_ns(strip_cpp_stem(&rel.target_symbol, fstem)).to_owned();
                if !sub.is_empty() && !sup.is_empty() && sub != sup {
                    class_bases.entry(sub).or_default().push(sup);
                }
            }
        }
    }

    let resolve_alias = |start_cls: &str| -> String {
        let mut cur = strip_leading_ns(start_cls).to_owned();
        let mut seen = HashSet::new();
        for _ in 0..relations::MAX_CPP_ALIAS_HOPS {
            if !seen.insert(cur.clone()) {
                break;
            }
            let short = cur.rsplit('.').next().unwrap_or(&cur).to_owned();
            if let Some(next) = alias_map.get(&cur).or_else(|| alias_map.get(&short)) {
                cur.clone_from(next);
            } else {
                break;
            }
        }
        cur
    };

    let collect_bases = |start_cls: &str| -> Vec<String> {
        let mut bases = Vec::new();
        let mut seen = HashSet::new();
        let mut queue = VecDeque::new();
        seen.insert(start_cls.to_owned());
        queue.push_back((start_cls.to_owned(), 0_usize));
        while let Some((cur, depth)) = queue.pop_front() {
            if depth >= MAX_CPP_INHERITANCE_HOPS || seen.len() >= 256 {
                continue;
            }
            if let Some(parents) = class_bases.get(&cur) {
                for p in parents {
                    if seen.insert(p.clone()) {
                        bases.push(p.clone());
                        queue.push_back((p.clone(), depth + 1));
                    }
                }
            }
        }
        bases
    };

    for (src_idx, (src_path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        if result.symbols.is_empty() {
            continue;
        }
        let src_stem = stem(src_path);
        let src_is_test = is_cpp_test_path(src_path);
        let reachable_set: HashSet<usize> = reachable_order[src_idx].iter().copied().collect();

        for rel in &mut result.relationships {
            match rel.relationship_type {
                RelationshipType::DefinesBody => {
                    let target = strip_cpp_stem(&rel.target_symbol, src_stem);
                    let ns_t = strip_leading_ns(target);
                    let found = decl_by_key
                        .get(target)
                        .or_else(|| decl_by_key.get(ns_t))
                        .and_then(|cands| {
                            cands
                                .iter()
                                .filter(|e| e.file != src_idx && (!e.has_body || e.is_decl))
                                .min_by_key(|e| {
                                    (
                                        usize::from(!reachable_set.contains(&e.file)),
                                        usize::from(!e.is_header),
                                        e.file,
                                    )
                                })
                        });
                    if let Some(entry) = found {
                        rel.target_file = Some(files[entry.file].clone());
                        rel.target_symbol.clone_from(&entry.full_name);
                    }
                }
                RelationshipType::Calls
                | RelationshipType::Creates
                | RelationshipType::Inheritance
                | RelationshipType::Specializes
                | RelationshipType::Instantiates
                | RelationshipType::AliasOf
                | RelationshipType::References => {
                    let raw_t = rel.target_symbol.as_str();
                    let t_clean = strip_leading_ns(raw_t);
                    let t_dealiased = resolve_alias(t_clean);
                    let is_specializes = rel.relationship_type == RelationshipType::Specializes;
                    let mut candidate_keys = Vec::new();
                    let prefer_dealiased = matches!(
                        rel.relationship_type,
                        RelationshipType::Creates | RelationshipType::Calls
                    ) && t_dealiased != t_clean;
                    if prefer_dealiased {
                        candidate_keys.push(t_dealiased.clone());
                    }
                    candidate_keys.push(raw_t.to_owned());
                    if t_clean != raw_t {
                        candidate_keys.push(t_clean.to_owned());
                    }
                    if t_dealiased != t_clean && !prefer_dealiased {
                        candidate_keys.push(t_dealiased.clone());
                    }
                    // For unqualified calls inside `Class.method`, also try Class.target & BaseClass.target
                    if !raw_t.contains('.')
                        && let Some((cls, _)) =
                            strip_cpp_stem(&rel.source_symbol, src_stem).rsplit_once('.')
                    {
                        let real_cls = resolve_alias(cls);
                        candidate_keys.push(format!("{real_cls}.{raw_t}"));
                        for base in collect_bases(&real_cls) {
                            candidate_keys.push(format!("{base}.{raw_t}"));
                        }
                    } else if let Some((cls, meth)) = raw_t.split_once('.') {
                        let clean_cls = strip_leading_ns(cls);
                        let real_cls = resolve_alias(clean_cls);
                        if real_cls != cls {
                            candidate_keys.push(format!("{real_cls}.{meth}"));
                        }
                        if clean_cls != cls && clean_cls != real_cls {
                            candidate_keys.push(format!("{clean_cls}.{meth}"));
                        }
                        for base in collect_bases(&real_cls) {
                            candidate_keys.push(format!("{base}.{meth}"));
                        }
                    }

                    // 1. Check same-file qualified/canonical symbol (when not already exact)
                    let mut chosen: Option<(usize, Option<String>, SymbolType)> = None;
                    for ck in &candidate_keys {
                        if let Some(entries) = per_file_entries[src_idx].get(ck)
                            && let Some(entry) = pick_cross_file_entry(
                                entries,
                                files,
                                src_is_test,
                                &rel.source_symbol,
                                is_specializes,
                                is_specializes,
                            )
                        {
                            if raw_t != entry.full_name
                                && (ck.contains('.')
                                    || matches!(
                                        rel.relationship_type,
                                        RelationshipType::Calls | RelationshipType::Specializes
                                    ))
                            {
                                chosen = Some((
                                    src_idx,
                                    Some(entry.full_name.clone()),
                                    entry.symbol_type,
                                ));
                            } else {
                                chosen = Some((src_idx, None, entry.symbol_type));
                            }
                            break;
                        }
                    }
                    // 2. Check #include-reachable headers/companions in include order
                    if chosen.is_none() {
                        'reach: for &tgt_idx in &reachable_order[src_idx] {
                            if !src_is_test && is_cpp_test_path(&files[tgt_idx]) {
                                continue;
                            }
                            for ck in &candidate_keys {
                                if let Some(entries) = per_file_entries[tgt_idx].get(ck)
                                    && let Some(entry) = pick_cross_file_entry(
                                        entries,
                                        files,
                                        src_is_test,
                                        &rel.source_symbol,
                                        false,
                                        is_specializes,
                                    )
                                {
                                    chosen = Some((
                                        tgt_idx,
                                        Some(entry.full_name.clone()),
                                        entry.symbol_type,
                                    ));
                                    break 'reach;
                                }
                            }
                        }
                    }
                    // 3. Bounded corpus fallback: prefer header definition when not in test file
                    if chosen.is_none() {
                        for ck in &candidate_keys {
                            if !reachable_order[src_idx].is_empty()
                                && !ck.contains('.')
                                && rel.relationship_type == RelationshipType::Calls
                            {
                                continue;
                            }
                            if let Some(entries) = sym_by_key.get(ck)
                                && let Some(best) = pick_cross_file_entry(
                                    entries,
                                    files,
                                    src_is_test,
                                    &rel.source_symbol,
                                    is_specializes,
                                    is_specializes,
                                )
                                && (best.file != src_idx
                                    || (is_specializes && best.full_name != rel.source_symbol))
                            {
                                chosen = Some((
                                    best.file,
                                    Some(best.full_name.clone()),
                                    best.symbol_type,
                                ));
                                break;
                            }
                        }
                    }

                    if let Some((tgt_idx, new_sym, chosen_type)) = chosen {
                        if tgt_idx != src_idx {
                            rel.target_file = Some(files[tgt_idx].clone());
                        }
                        if let Some(new_s) = new_sym {
                            rel.target_symbol = new_s;
                        }
                        if rel.relationship_type == RelationshipType::Calls
                            && matches!(chosen_type, SymbolType::Class | SymbolType::Struct)
                        {
                            rel.relationship_type = RelationshipType::Creates;
                        }
                    }
                }
                _ => {}
            }
        }
    }
}

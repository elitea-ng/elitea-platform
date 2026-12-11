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

/// Maximum `#include`-reachable files inspected per translation unit.
pub const MAX_CPP_INCLUDE_FILES: usize = 128;

/// Maximum inheritance hops followed when resolving C++ base-class methods.
pub const MAX_CPP_INHERITANCE_HOPS: usize = 8;

/// Namespace / `using` metadata collected during Pass 1 for cross-file resolution.
#[derive(Default, Clone)]
struct FileNamespaceMeta {
    inline_namespaces: HashSet<String>,
    using_namespaces: Vec<String>,
    using_aliases: Vec<(String, String)>,
}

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
        if !options.enhanced_graph {
            let parse_all = || -> Vec<ParseResult> {
                files
                    .par_iter()
                    .map(|f| parse_path(f, sources, options, None))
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
            resolve_cross_file(files, &mut results, false);
            return files.iter().cloned().zip(results).collect();
        }

        // Single-read parallel pipeline under `enhanced_graph`: read & decode each
        // file once in parallel, build `MacroTable` from memory, then parse ASTs.
        let decoded: Vec<Result<Source, String>> = files
            .par_iter()
            .map(|path| match sources.read(path) {
                Ok(bytes) => Ok(Source::decode_with(&bytes, options.exact_offsets)),
                Err(error) => Err(format!("Parse error: {}", os_error_text(&error, path))),
            })
            .collect();
        let macro_table = preproc::MacroTable::collect_from_texts(
            files
                .iter()
                .zip(decoded.iter())
                .filter_map(|(path, src)| src.as_ref().ok().map(|s| (path.as_str(), s.as_str()))),
        );
        let parse_all = || -> Vec<(ParseResult, FileNamespaceMeta)> {
            files
                .par_iter()
                .zip(decoded.par_iter())
                .map(|(path, src_res)| match src_res {
                    Ok(source) => limits::with_output_budget(|| {
                        parse_source_meta(path, source, options, Some(&macro_table))
                    })
                    .unwrap_or_else(|error| {
                        (failed(path, error.to_owned()), FileNamespaceMeta::default())
                    }),
                    Err(error) => (failed(path, error.clone()), FileNamespaceMeta::default()),
                })
                .collect()
        };
        let parsed = match limits::on_worker_pool("C++", WORKER_STACK, parse_all) {
            Ok(parsed) => parsed,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), failed(f, error.clone())))
                    .collect();
            }
        };
        let (mut results, metas): (Vec<ParseResult>, Vec<FileNamespaceMeta>) =
            parsed.into_iter().unzip();
        resolve_cross_file_enhanced(files, &mut results, &metas, macro_table.inline_namespaces());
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
    parse_source_meta(path, source, options, macro_table).0
}

#[allow(clippy::too_many_lines)]
fn parse_source_meta(
    path: &str,
    source: &Source,
    options: ParseOptions,
    macro_table: Option<&preproc::MacroTable>,
) -> (ParseResult, FileNamespaceMeta) {
    let mut parser = tree_sitter::Parser::new();
    if parser
        .set_language(&tree_sitter_cpp::LANGUAGE.into())
        .is_err()
    {
        return (
            failed(path, "Tree-sitter parser not available".to_owned()),
            FileNamespaceMeta::default(),
        );
    }
    let mut ns_spans: Vec<(usize, usize, Vec<String>)> = Vec::new();
    let neutralized_source;
    let ast_source = if let Some(table) = macro_table {
        let neutralized = table.neutralize_with_spans(source.as_str());
        debug_assert_eq!(neutralized.text.len(), source.as_str().len());
        ns_spans = neutralized.ns_spans;
        neutralized_source = Source::from_text_with(neutralized.text, options.exact_offsets);
        &neutralized_source
    } else {
        source
    };
    let Some(mut tree) = parser.parse(ast_source.bytes(), None) else {
        return (
            failed(path, "Failed to parse C++ file".to_owned()),
            FileNamespaceMeta::default(),
        );
    };
    if options.enhanced_graph {
        let mut exclusions: Vec<(usize, usize)> = Vec::new();
        for _ in 0..2 {
            let new_excls =
                preproc::collect_shape_macro_exclusions(tree.root_node(), ast_source.bytes());
            if new_excls.is_empty() {
                break;
            }
            let prev_len = exclusions.len();
            exclusions.extend(new_excls);
            exclusions.sort_unstable();
            exclusions.dedup();
            if exclusions.len() == prev_len && prev_len > 0 {
                break;
            }
            let ranges = preproc::included_ranges_excluding(ast_source.bytes(), &exclusions);
            if ranges.is_empty() || parser.set_included_ranges(&ranges).is_err() {
                let _ = parser.set_included_ranges(&[]);
                break;
            }
            let Some(reparsed) = parser.parse(ast_source.bytes(), None) else {
                let _ = parser.set_included_ranges(&[]);
                break;
            };
            tree = reparsed;
        }
        let _ = parser.set_included_ranges(&[]);
    }
    let root = tree.root_node();
    if limits::too_deep(root) {
        return (
            failed(path, format!("Parse error: {}", limits::RECURSION_ERROR)),
            FileNamespaceMeta::default(),
        );
    }
    let file_stem = stem(path);
    let extracted = symbols::extract_with(
        root,
        ast_source,
        source,
        path,
        file_stem,
        options.enhanced_graph,
        &ns_spans,
    );
    let mut symbols = extracted.symbols;
    let mut relationships = relations::extract_with(
        root,
        ast_source,
        path,
        file_stem,
        &symbols,
        options.enhanced_graph,
        macro_table,
        &ns_spans,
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
    let meta = FileNamespaceMeta {
        inline_namespaces: extracted.inline_namespaces,
        using_namespaces: extracted.using_namespaces,
        using_aliases: extracted.using_aliases,
    };
    (result, meta)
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
        let empty_metas = vec![FileNamespaceMeta::default(); files.len()];
        let empty_inline = HashSet::new();
        resolve_cross_file_enhanced(files, results, &empty_metas, &empty_inline);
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

/// Elide repository-declared `inline namespace` segments from a `.`-joined
/// qualified name (without mutating its final member segment).
fn elide_inline_ns(name: &str, inline_ns: &HashSet<String>) -> Option<String> {
    if inline_ns.is_empty() || !name.contains('.') {
        return None;
    }
    let parts: Vec<&str> = name.split('.').collect();
    if parts.len() < 2 {
        return None;
    }
    let mut kept = Vec::with_capacity(parts.len());
    let mut changed = false;
    for (idx, &seg) in parts.iter().enumerate() {
        if idx + 1 < parts.len() && inline_ns.contains(seg) {
            changed = true;
            continue;
        }
        kept.push(seg);
    }
    if changed && !kept.is_empty() {
        Some(kept.join("."))
    } else {
        None
    }
}

/// Collect enclosing namespace prefixes (most specific first) of `source_sym`,
/// excluding `source_sym` itself and filtering by known namespaces or records
/// when helpful.
fn enclosing_scope_prefixes(stripped_source: &str) -> Vec<String> {
    let parts: Vec<&str> = stripped_source.split('.').collect();
    if parts.len() <= 1 {
        return Vec::new();
    }
    let mut prefixes = Vec::with_capacity(parts.len() - 1);
    for end in (1..parts.len()).rev() {
        prefixes.push(parts[..end].join("."));
    }
    prefixes
}

fn entry_priority(e: &CrossFileEntry, rank: EntryRank) -> (usize, usize, usize, usize, usize) {
    match rank {
        EntryRank::Specializes => (
            usize::from(e.is_specialization),
            usize::from(!matches!(
                e.symbol_type,
                SymbolType::Class | SymbolType::Struct
            )),
            usize::from(!e.is_header),
            usize::from(!e.has_body),
            e.file,
        ),
        EntryRank::Call => (
            usize::from(!e.has_body),
            usize::from(e.symbol_type == SymbolType::TypeAlias),
            usize::from(!e.is_header),
            0,
            e.file,
        ),
        EntryRank::General => (
            usize::from(e.symbol_type == SymbolType::TypeAlias),
            usize::from(!e.has_body),
            usize::from(!e.is_header),
            0,
            e.file,
        ),
    }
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
    stripped_name: String,
    min_arity: u16,
    max_arity: u16,
    param_records: Vec<String>,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum EntryRank {
    General,
    Call,
    Specializes,
}

fn is_std_specialization(e: &CrossFileEntry, files: &[String]) -> bool {
    e.is_specialization && strip_cpp_stem(&e.full_name, stem(&files[e.file])).starts_with("std.")
}

fn arity_compatible(entry: &CrossFileEntry, call_arity: Option<u16>) -> bool {
    let Some(arity) = call_arity else {
        return true;
    };
    if !matches!(
        entry.symbol_type,
        SymbolType::Function | SymbolType::Method | SymbolType::Constructor
    ) {
        return true;
    }
    arity >= entry.min_arity && arity <= entry.max_arity
}

fn canonical_entity_key(entry: &CrossFileEntry) -> &str {
    if entry.symbol_type == SymbolType::Constructor
        && let Some((prefix, last)) = entry.stripped_name.rsplit_once('.')
        && prefix.rsplit('.').next() == Some(last)
    {
        return prefix;
    }
    &entry.stripped_name
}

fn mark_unresolved_cpp_edge(rel: &mut super::model::Relationship, reason: Option<&str>) {
    let raw = rel.target_symbol.as_str();
    let tail = raw.rsplit('.').next().unwrap_or(raw).to_owned();
    rel.target_file = None;
    rel.annotations.remove("receiver_type");
    if let Some(r) = reason {
        rel.annotations
            .insert("unresolved_reason".to_owned(), Value::String(r.to_owned()));
    }
    if !tail.is_empty() {
        rel.annotations
            .insert("unresolved_name".to_owned(), Value::String(tail.clone()));
        rel.target_symbol = format!("<unresolved>.{tail}");
    }
}

fn method_call_allows_symbol(st: SymbolType) -> bool {
    matches!(
        st,
        SymbolType::Method
            | SymbolType::Function
            | SymbolType::Field
            | SymbolType::Property
            | SymbolType::Variable
    )
}

#[allow(clippy::too_many_arguments)]
fn pick_cross_file_entry<'a>(
    entries: &'a [CrossFileEntry],
    files: &[String],
    src_is_test: bool,
    src_full: &str,
    check_self: bool,
    rank: EntryRank,
    call_arity: Option<u16>,
    reject_type_target: bool,
) -> Option<&'a CrossFileEntry> {
    entries
        .iter()
        .filter(|e| {
            !(check_self && e.full_name == src_full)
                && (check_self || !is_std_specialization(e, files))
                && (src_is_test || !is_cpp_test_path(&files[e.file]))
                && (!reject_type_target || method_call_allows_symbol(e.symbol_type))
        })
        .min_by_key(|e| (!arity_compatible(e, call_arity), entry_priority(e, rank)))
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    file_metas: &[FileNamespaceMeta],
    macro_inline_ns: &HashSet<String>,
) {
    let mut inline_ns: HashSet<String> = macro_inline_ns.clone();
    for meta in file_metas {
        inline_ns.extend(meta.inline_namespaces.iter().cloned());
    }

    let is_textual_impl_include = |p: &str| {
        std::path::Path::new(p).extension().is_some_and(|e| {
            e.eq_ignore_ascii_case("ipp")
                || e.eq_ignore_ascii_case("inl")
                || e.eq_ignore_ascii_case("tcc")
        }) || p.contains("/impl/")
    };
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
                if is_textual_impl_include(&files[target_idx])
                    && !direct_includes[target_idx].contains(&idx)
                {
                    direct_includes[target_idx].push(idx);
                }
            }
        }
    }

    // Companion header <-> impl links (e.g. `src/os.cc` <-> `include/demo/os.h`)
    let mut by_stem: HashMap<&str, Vec<usize>> = HashMap::new();
    for (idx, path) in files.iter().enumerate() {
        by_stem.entry(stem(path)).or_default().push(idx);
    }

    // Transitive #include closure + companion headers per file (bounded by hops and MAX_CPP_INCLUDE_FILES)
    let mut reachable_order: Vec<Vec<usize>> = Vec::with_capacity(files.len());
    let mut reach_rank: Vec<HashMap<usize, u16>> = Vec::with_capacity(files.len());
    for src_idx in 0..files.len() {
        let mut seen = HashSet::new();
        let mut order = Vec::new();
        let mut rank_map = HashMap::new();
        let mut queue: VecDeque<(usize, usize)> = VecDeque::new();
        let mut truncated = false;
        seen.insert(src_idx);
        if let Some(companions) = by_stem.get(stem(&files[src_idx])) {
            for &comp in companions {
                if !seen.contains(&comp) && order.len() >= MAX_CPP_INCLUDE_FILES {
                    truncated = true;
                    break;
                }
                if seen.insert(comp) {
                    rank_map.insert(comp, u16::try_from(order.len()).unwrap_or(u16::MAX));
                    order.push(comp);
                    queue.push_back((comp, 1));
                }
            }
        }
        for &inc in &direct_includes[src_idx] {
            if !seen.contains(&inc) && order.len() >= MAX_CPP_INCLUDE_FILES {
                truncated = true;
                break;
            }
            if seen.insert(inc) {
                rank_map.insert(inc, u16::try_from(order.len()).unwrap_or(u16::MAX));
                order.push(inc);
                queue.push_back((inc, 1));
            }
        }
        while let Some((cur, depth)) = queue.pop_front() {
            if depth >= MAX_CPP_INCLUDE_HOPS {
                continue;
            }
            if order.len() >= MAX_CPP_INCLUDE_FILES {
                if direct_includes[cur].iter().any(|next| !seen.contains(next)) {
                    truncated = true;
                    break;
                }
                continue;
            }
            for &next in &direct_includes[cur] {
                if !seen.contains(&next) && order.len() >= MAX_CPP_INCLUDE_FILES {
                    truncated = true;
                    break;
                }
                if seen.insert(next) {
                    rank_map.insert(next, u16::try_from(order.len()).unwrap_or(u16::MAX));
                    order.push(next);
                    queue.push_back((next, depth + 1));
                }
            }
            if truncated {
                break;
            }
        }
        if truncated {
            results[src_idx].warnings.push(
                "cpp_include_cap_truncated: transitive #include closure capped at 128 files"
                    .to_owned(),
            );
            if let Some(mod_sym) = results[src_idx]
                .symbols
                .iter_mut()
                .find(|s| s.symbol_type == SymbolType::Module)
            {
                mod_sym
                    .metadata
                    .insert("include_cap_truncated".to_owned(), Value::Bool(true));
                mod_sym.metadata.insert(
                    "include_cap_limit".to_owned(),
                    serde_json::json!(MAX_CPP_INCLUDE_FILES),
                );
            }
        }
        reachable_order.push(order);
        reach_rank.push(rank_map);
    }

    // Pre-pass: collect declared record identities & class template parameters so nested
    // types (`Reader::Token` vs `OurReader::Token`) never leak under bare global names.
    let mut known_records: HashSet<String> = HashSet::new();
    let mut known_records_scoped: HashSet<String> = HashSet::new();
    let mut record_template_params: HashMap<String, HashSet<String>> = HashMap::new();
    for (path, result) in files.iter().zip(results.iter()) {
        let fstem = stem(path);
        for symbol in &result.symbols {
            if matches!(symbol.symbol_type, SymbolType::Class | SymbolType::Struct) {
                let full = symbol
                    .full_name
                    .as_deref()
                    .filter(|f| !f.is_empty())
                    .unwrap_or(&symbol.name);
                let stripped = strip_cpp_stem(full, fstem);
                let elided = elide_inline_ns(stripped, &inline_ns);
                known_records.insert(full.to_owned());
                known_records.insert(stripped.to_owned());
                known_records_scoped.insert(full.to_owned());
                known_records_scoped.insert(stripped.to_owned());
                if let Some(ref el) = elided {
                    known_records.insert(el.clone());
                    known_records_scoped.insert(el.clone());
                }
                known_records.insert(symbol.name.clone());
                if let Some(tps) = symbol
                    .metadata
                    .get("template_params")
                    .and_then(Value::as_array)
                {
                    let set: HashSet<String> = tps
                        .iter()
                        .filter_map(Value::as_str)
                        .map(str::to_owned)
                        .collect();
                    if !set.is_empty() {
                        for key in [
                            elided.as_deref(),
                            Some(stripped),
                            Some(symbol.name.as_str()),
                        ]
                        .into_iter()
                        .flatten()
                        {
                            record_template_params
                                .entry(key.to_owned())
                                .or_default()
                                .extend(set.iter().cloned());
                        }
                    }
                }
            }
        }
    }

    // Index symbols: (exact_full, stem_stripped, inline_elided, short_member, bare_name) -> Vec<CrossFileEntry>
    let mut decl_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut sym_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut per_file_entries: Vec<HashMap<String, Vec<CrossFileEntry>>> =
        vec![HashMap::new(); files.len()];
    let mut class_bases: HashMap<String, Vec<String>> = HashMap::new();
    // Preserve raw C++ type strings (`::`) in alias_map & fn_return_types so
    // dot vs arrow unwrapping respects `->` vs `.` faithfully.
    let mut alias_raw_map: HashMap<String, String> = HashMap::new();
    let mut per_file_aliases: Vec<HashMap<String, Option<String>>> =
        vec![HashMap::new(); files.len()];
    let mut ambiguous_file_aliases: Vec<HashSet<String>> = vec![HashSet::new(); files.len()];
    let mut fn_return_types: HashMap<String, String> = HashMap::new();
    let mut record_body_def_counts: HashMap<String, usize> = HashMap::new();
    let mut cross_class_fields: HashMap<(String, String), Vec<(usize, String)>> = HashMap::new();
    let mut alias_target_by_sym: HashMap<(usize, String), String> = HashMap::new();
    let mut type_full_names: HashSet<(usize, String)> = HashSet::new();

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
            let has_record_parent = symbol.parent_symbol.as_deref().is_some_and(|p| {
                let ps = strip_cpp_stem(p, fstem);
                let pe = elide_inline_ns(ps, &inline_ns);
                known_records_scoped.contains(p)
                    || known_records_scoped.contains(ps)
                    || pe
                        .as_deref()
                        .is_some_and(|e| known_records_scoped.contains(e))
            });
            let full = symbol
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
                .unwrap_or(&symbol.name)
                .to_owned();
            if matches!(
                symbol.symbol_type,
                SymbolType::Class
                    | SymbolType::Struct
                    | SymbolType::Enum
                    | SymbolType::TypeAlias
                    | SymbolType::Interface
            ) {
                type_full_names.insert((index, full.clone()));
            }
            if symbol.symbol_type == SymbolType::TypeAlias
                && let Some(ret) = symbol.return_type.as_deref()
            {
                let trimmed_raw = ret.trim().to_owned();
                if !trimmed_raw.is_empty() {
                    alias_target_by_sym.insert((index, full.clone()), trimmed_raw.clone());
                }
                let cleaned_check = names::deref_cpp_arrow_type(&trimmed_raw).replace("::", ".");
                if !trimmed_raw.is_empty()
                    && !cleaned_check.is_empty()
                    && !names::is_cpp_type_trait_metafunction(&cleaned_check)
                {
                    let mut a_keys = Vec::new();
                    if !has_record_parent {
                        a_keys.push(symbol.name.clone());
                    }
                    if let Some(full) = symbol.full_name.as_deref() {
                        let s = strip_cpp_stem(full, fstem).to_owned();
                        if let Some(elided) = elide_inline_ns(&s, &inline_ns) {
                            a_keys.push(elided);
                        }
                        if has_record_parent
                            && let Some((owner_chain, tail)) = s.rsplit_once('.')
                            && let Some((_, short_owner)) = owner_chain.rsplit_once('.')
                        {
                            a_keys.push(format!("{short_owner}.{tail}"));
                        }
                        a_keys.push(s);
                    }
                    for ak in a_keys {
                        let norm_tgt = trimmed_raw.replace("::", ".");
                        match per_file_aliases[index].get(&ak) {
                            None => {
                                per_file_aliases[index].insert(ak.clone(), Some(norm_tgt));
                                alias_raw_map
                                    .entry(ak)
                                    .or_insert_with(|| trimmed_raw.clone());
                            }
                            Some(Some(prev)) if prev != &norm_tgt => {
                                per_file_aliases[index].insert(ak.clone(), None);
                                ambiguous_file_aliases[index].insert(ak.clone());
                                if !has_record_parent && symbol.name == ak {
                                    ambiguous_file_aliases[index].insert(symbol.name.clone());
                                }
                            }
                            _ => {}
                        }
                    }
                }
            }
            let stripped = strip_cpp_stem(&full, fstem).to_owned();
            let inline_elided = elide_inline_ns(&stripped, &inline_ns);
            if symbol.symbol_type == SymbolType::Field
                && let Some(parent) = symbol.parent_symbol.as_deref()
                && let Some(ft) = symbol.return_type.as_deref()
            {
                let trimmed_ft = ft.trim();
                let clean_check = names::clean_cpp_dot_type(trimmed_ft);
                if !clean_check.is_empty() && !is_cpp_test_path(path) {
                    let parent_stripped = strip_cpp_stem(parent, fstem);
                    let parent_key = elide_inline_ns(parent_stripped, &inline_ns)
                        .unwrap_or_else(|| parent_stripped.to_owned());
                    cross_class_fields
                        .entry((parent_key.clone(), symbol.name.clone()))
                        .or_default()
                        .push((index, trimmed_ft.to_owned()));
                    if let Some((_, short_owner)) = parent_key.rsplit_once('.') {
                        cross_class_fields
                            .entry((short_owner.to_owned(), symbol.name.clone()))
                            .or_default()
                            .push((index, trimmed_ft.to_owned()));
                    }
                }
            }
            if matches!(
                symbol.symbol_type,
                SymbolType::Function | SymbolType::Method
            ) && let Some(ret) = symbol.return_type.as_deref()
            {
                let trimmed_ret = ret.trim().to_owned();
                let ret_check = names::clean_cpp_dot_type(&trimmed_ret);
                if !ret_check.is_empty() && !matches!(ret_check.as_str(), "void" | "auto") {
                    for fk in [inline_elided.as_ref(), Some(&stripped), Some(&symbol.name)]
                        .into_iter()
                        .flatten()
                    {
                        if !fk.is_empty() {
                            fn_return_types
                                .entry(fk.clone())
                                .or_insert_with(|| trimmed_ret.clone());
                        }
                    }
                }
            }
            let is_forward_decl =
                symbol.metadata.get("is_forward_declaration") == Some(&Value::Bool(true));
            let (has_body, is_decl) = if matches!(
                symbol.symbol_type,
                SymbolType::Class | SymbolType::Struct | SymbolType::Enum
            ) {
                (!is_forward_decl, is_forward_decl)
            } else {
                (
                    symbol
                        .metadata
                        .get("has_body")
                        .is_some_and(|v| v == &Value::Bool(true)),
                    symbol
                        .metadata
                        .get("has_body")
                        .is_some_and(|v| v == &Value::Bool(false)),
                )
            };
            let is_specialization = symbol
                .metadata
                .get("specialization_args")
                .is_some_and(|v| !v.is_null());
            let min_arity = symbol
                .metadata
                .get("min_arity")
                .and_then(Value::as_u64)
                .and_then(|v| u16::try_from(v).ok())
                .unwrap_or(0);
            let max_arity = symbol
                .metadata
                .get("max_arity")
                .and_then(Value::as_u64)
                .and_then(|v| u16::try_from(v).ok())
                .unwrap_or(u16::MAX);
            let canonical_stripped = inline_elided.clone().unwrap_or_else(|| stripped.clone());
            let param_records = if symbol.name.starts_with("operator") {
                symbol
                    .parameter_types
                    .iter()
                    .map(|pt| {
                        if names::is_raw_pointer_or_array_type(pt) {
                            "*".to_owned()
                        } else {
                            let c = names::clean_cpp_dot_type(pt).replace("::", ".");
                            let c = elide_inline_ns(&c, &inline_ns).unwrap_or(c);
                            let tail = c.rsplit('.').next().unwrap_or(&c);
                            if c.is_empty()
                                || names::is_primitive_or_keyword(&c)
                                || names::is_primitive_or_keyword(tail)
                                || matches!(
                                    tail,
                                    "string" | "wstring" | "string_view" | "nullptr_t"
                                )
                                || c.starts_with("std.")
                                || c.starts_with("__")
                                || c == "std"
                            {
                                String::new()
                            } else {
                                c
                            }
                        }
                    })
                    .collect()
            } else {
                Vec::new()
            };

            let entry = CrossFileEntry {
                file: index,
                has_body,
                is_decl,
                is_header,
                is_specialization,
                symbol_type: symbol.symbol_type,
                full_name: full.clone(),
                stripped_name: canonical_stripped,
                min_arity,
                max_arity,
                param_records,
            };
            let is_member_fn = matches!(
                symbol.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            );
            let mut keys = Vec::with_capacity(6);
            keys.push(full.clone());
            if stripped != full {
                keys.push(stripped.clone());
            }
            if let Some(ref elided) = inline_elided
                && elided != &stripped
                && elided != &full
            {
                keys.push(elided.clone());
            }
            let base_key = inline_elided.as_deref().unwrap_or(&stripped);
            if has_body
                && matches!(
                    symbol.symbol_type,
                    SymbolType::Class | SymbolType::Struct | SymbolType::Enum
                )
                && !is_cpp_test_path(path)
            {
                *record_body_def_counts
                    .entry(base_key.to_owned())
                    .or_insert(0) += 1;
            }
            if (is_member_fn || has_record_parent)
                && let Some((owner_chain, tail)) = base_key.rsplit_once('.')
                && let Some((_, short_owner)) = owner_chain.rsplit_once('.')
            {
                keys.push(format!("{short_owner}.{tail}"));
            }
            if !(is_member_fn
                || has_record_parent
                || symbol.name == full
                || symbol.name == stripped
                || stripped.starts_with("std.")
                || (is_specialization && stripped.starts_with("fmt.")))
            {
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
                let derived = strip_cpp_stem(&rel.source_symbol, fstem).to_owned();
                let parent = strip_cpp_stem(&rel.target_symbol, fstem).to_owned();
                let derived_key = elide_inline_ns(&derived, &inline_ns).unwrap_or(derived);
                let parent_key = elide_inline_ns(&parent, &inline_ns).unwrap_or(parent);
                if !derived_key.is_empty() && !parent_key.is_empty() && derived_key != parent_key {
                    class_bases.entry(derived_key).or_default().push(parent_key);
                }
            }
        }
    }

    let mut entity_arity: HashMap<String, (u16, u16)> = HashMap::new();
    for entries in sym_by_key.values() {
        for e in entries {
            if matches!(
                e.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            ) {
                let ck = canonical_entity_key(e).to_owned();
                entity_arity
                    .entry(ck)
                    .and_modify(|(mn, mx)| {
                        *mn = (*mn).min(e.min_arity);
                        *mx = (*mx).max(e.max_arity);
                    })
                    .or_insert((e.min_arity, e.max_arity));
            }
        }
    }
    for map in &mut per_file_entries {
        for entries in map.values_mut() {
            for e in entries {
                if let Some(&(mn, mx)) = entity_arity.get(canonical_entity_key(e)) {
                    e.min_arity = mn;
                    e.max_arity = mx;
                }
            }
        }
    }
    for entries in sym_by_key.values_mut() {
        for e in entries {
            if let Some(&(mn, mx)) = entity_arity.get(canonical_entity_key(e)) {
                e.min_arity = mn;
                e.max_arity = mx;
            }
        }
    }
    for entries in decl_by_key.values_mut() {
        for e in entries {
            if let Some(&(mn, mx)) = entity_arity.get(canonical_entity_key(e)) {
                e.min_arity = mn;
                e.max_arity = mx;
            }
        }
    }

    let resolve_raw_alias = |start_raw: &str| -> String {
        let mut cur = start_raw.trim().to_owned();
        let mut seen = HashSet::new();
        for _ in 0..relations::MAX_CPP_ALIAS_HOPS {
            let dot = cur.replace("::", ".");
            if !seen.insert(dot.clone()) {
                break;
            }
            let short = dot.rsplit('.').next().unwrap_or(&dot);
            let next_opt = alias_raw_map
                .get(&dot)
                .or_else(|| elide_inline_ns(&dot, &inline_ns).and_then(|e| alias_raw_map.get(&e)))
                .or_else(|| {
                    (!dot.contains('.'))
                        .then(|| alias_raw_map.get(short))
                        .flatten()
                });
            if let Some(next) = next_opt {
                cur.clone_from(next);
            } else {
                break;
            }
        }
        cur
    };

    let resolve_alias = |start_cls: &str, is_arrow: bool| -> String {
        let raw = resolve_raw_alias(start_cls);
        let cleaned = if is_arrow {
            names::deref_cpp_arrow_type(&raw)
        } else {
            names::clean_cpp_dot_type(&raw)
        };
        let norm = cleaned.replace("::", ".");
        elide_inline_ns(&norm, &inline_ns).unwrap_or(norm)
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
        let src_meta = file_metas
            .get(src_idx)
            .cloned()
            .unwrap_or_else(FileNamespaceMeta::default);
        let using_alias_map: HashMap<&str, &str> = src_meta
            .using_aliases
            .iter()
            .map(|(k, v)| (k.as_str(), v.as_str()))
            .collect();

        for rel in &mut result.relationships {
            match rel.relationship_type {
                RelationshipType::DefinesBody => {
                    let target = strip_cpp_stem(&rel.target_symbol, src_stem);
                    let elided = elide_inline_ns(target, &inline_ns);
                    let found = decl_by_key
                        .get(target)
                        .or_else(|| elided.as_deref().and_then(|e| decl_by_key.get(e)))
                        .and_then(|cands| {
                            cands
                                .iter()
                                .filter(|e| e.file != src_idx && (!e.has_body || e.is_decl))
                                .min_by_key(|e| {
                                    (
                                        usize::from(!reach_rank[src_idx].contains_key(&e.file)),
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
                    let is_method_call = rel.annotations.get("call_type").and_then(Value::as_str)
                        == Some("method_call");
                    if is_method_call
                        && let Some(rcls) = rel
                            .annotations
                            .get("resolved_class")
                            .and_then(Value::as_str)
                        && (rcls.starts_with("std::") || rcls.starts_with("std."))
                    {
                        rel.target_file = None;
                        continue;
                    }
                    let obj_name = rel
                        .annotations
                        .get("object_name")
                        .and_then(Value::as_str)
                        .unwrap_or("");
                    let is_arrow_call =
                        rel.annotations.get("access_type").and_then(Value::as_str) == Some("arrow");
                    let is_callable_rel = matches!(
                        rel.relationship_type,
                        RelationshipType::Calls | RelationshipType::Creates
                    );
                    let raw_t_initial = rel.target_symbol.as_str();
                    if is_callable_rel
                        && (raw_t_initial.starts_with("std.") || raw_t_initial == "std")
                    {
                        rel.target_file = None;
                        continue;
                    }
                    if rel.annotations.get("is_operator_call") == Some(&Value::Bool(true)) {
                        let op_name = raw_t_initial.to_owned();
                        let op_arity = rel
                            .annotations
                            .get("op_arity")
                            .and_then(Value::as_u64)
                            .and_then(|v| u16::try_from(v).ok())
                            .unwrap_or(2);
                        let src_stripped = strip_cpp_stem(&rel.source_symbol, src_stem);
                        let caller_prefixes = enclosing_scope_prefixes(src_stripped);
                        let owner_raw = src_stripped.rsplit_once('.').map(|(o, _)| o);
                        let mut owner_tparams: HashSet<String> = HashSet::new();
                        if let Some(o_raw) = owner_raw {
                            let o_res = resolve_alias(o_raw, false);
                            let mut o_cands = vec![o_res.clone()];
                            if let Some(sh) = o_res.rsplit('.').next()
                                && sh != o_res
                            {
                                o_cands.push(sh.to_owned());
                            }
                            for b in collect_bases(&o_res) {
                                if !o_cands.contains(&b) {
                                    o_cands.push(b);
                                }
                            }
                            for oc in &o_cands {
                                if let Some(tps) = record_template_params.get(oc) {
                                    owner_tparams.extend(tps.iter().cloned());
                                }
                            }
                        }

                        let lookup_field_type = |field_name: &str| -> Option<String> {
                            let o_raw = owner_raw?;
                            let o_res = resolve_alias(o_raw, false);
                            let mut o_cands = vec![o_res.clone()];
                            if let Some(sh) = o_res.rsplit('.').next()
                                && sh != o_res
                            {
                                o_cands.push(sh.to_owned());
                            }
                            for b in collect_bases(&o_res) {
                                if !o_cands.contains(&b) {
                                    o_cands.push(b);
                                }
                            }
                            for oc in &o_cands {
                                if let Some(cands) =
                                    cross_class_fields.get(&(oc.clone(), field_name.to_owned()))
                                    && let Some((_, ft)) = cands
                                        .iter()
                                        .filter(|(fidx, _)| {
                                            *fidx == src_idx
                                                || reach_rank[src_idx].contains_key(fidx)
                                        })
                                        .min_by_key(|(fidx, _)| {
                                            reach_rank[src_idx].get(fidx).copied().unwrap_or(0)
                                        })
                                {
                                    return Some(ft.clone());
                                }
                            }
                            None
                        };

                        let validate_op_cls = |raw_opt: Option<String>| -> Option<String> {
                            let raw_ty = raw_opt?;
                            let dealias_raw = resolve_raw_alias(&raw_ty);
                            if names::is_raw_pointer_or_array_type(&dealias_raw) {
                                return None;
                            }
                            let cls = resolve_alias(&dealias_raw, false);
                            let tail = cls.rsplit('.').next().unwrap_or(&cls);
                            let root = cls
                                .split('.')
                                .next()
                                .unwrap_or("")
                                .split('<')
                                .next()
                                .unwrap_or("");
                            if cls.is_empty()
                                || names::is_primitive_or_keyword(&cls)
                                || names::is_primitive_or_keyword(tail)
                                || matches!(
                                    tail,
                                    "string" | "wstring" | "string_view" | "nullptr_t"
                                )
                                || cls.starts_with("std.")
                                || cls.starts_with("__")
                                || cls == "std"
                                || owner_tparams.contains(root)
                            {
                                None
                            } else {
                                Some(cls)
                            }
                        };

                        let lhs_raw = rel
                            .annotations
                            .get("op_lhs_type")
                            .and_then(Value::as_str)
                            .map(str::to_owned)
                            .or_else(|| {
                                rel.annotations
                                    .get("op_lhs_field")
                                    .and_then(Value::as_str)
                                    .and_then(lookup_field_type)
                            });
                        let rhs_raw = rel
                            .annotations
                            .get("op_rhs_type")
                            .and_then(Value::as_str)
                            .map(str::to_owned)
                            .or_else(|| {
                                rel.annotations
                                    .get("op_rhs_field")
                                    .and_then(Value::as_str)
                                    .and_then(lookup_field_type)
                            });

                        let lhs_cls = validate_op_cls(lhs_raw);
                        let rhs_cls = validate_op_cls(rhs_raw);
                        rel.annotations.remove("is_operator_call");
                        rel.annotations.remove("op_arity");
                        rel.annotations.remove("op_lhs_type");
                        rel.annotations.remove("op_lhs_field");
                        rel.annotations.remove("op_rhs_type");
                        rel.annotations.remove("op_rhs_field");

                        if lhs_cls.is_none() && rhs_cls.is_none() {
                            rel.annotations
                                .insert("_drop_unresolved_op".to_owned(), Value::Bool(true));
                            continue;
                        }

                        let record_matches = |arg_cls: &str, param_rec: &str| -> bool {
                            if arg_cls == param_rec
                                || arg_cls.ends_with(&format!(".{param_rec}"))
                                || param_rec.ends_with(&format!(".{arg_cls}"))
                            {
                                return true;
                            }
                            collect_bases(arg_cls).iter().any(|b| {
                                b == param_rec
                                    || b.ends_with(&format!(".{param_rec}"))
                                    || param_rec.ends_with(&format!(".{b}"))
                            })
                        };

                        let is_reachable = |e: &CrossFileEntry| {
                            (e.file == src_idx || reach_rank[src_idx].contains_key(&e.file))
                                && (src_is_test || !is_cpp_test_path(&files[e.file]))
                                && !is_std_specialization(e, files)
                        };

                        let mut op_candidates: Vec<&CrossFileEntry> = Vec::new();

                        let match_param_slot = |param_rec: &str, arg_opt: Option<&str>| -> bool {
                            if param_rec == "*" {
                                return false;
                            }
                            if param_rec.is_empty() {
                                return arg_opt.is_none();
                            }
                            arg_opt.is_some_and(|ac| record_matches(ac, param_rec))
                        };

                        // 1. Member / hidden-friend operators on `lhs_cls` and its bases
                        if let Some(ref lcls) = lhs_cls {
                            let mut owner_keys = Vec::new();
                            owner_keys.push(format!("{lcls}.{op_name}"));
                            for pfx in &caller_prefixes {
                                owner_keys.push(format!("{pfx}.{lcls}.{op_name}"));
                            }
                            for base in collect_bases(lcls) {
                                owner_keys.push(format!("{base}.{op_name}"));
                                for pfx in &caller_prefixes {
                                    owner_keys.push(format!("{pfx}.{base}.{op_name}"));
                                }
                            }
                            for k in &owner_keys {
                                if let Some(entries) = sym_by_key.get(k) {
                                    for e in entries {
                                        if !is_reachable(e) {
                                            continue;
                                        }
                                        let matches_sig = match e.symbol_type {
                                            SymbolType::Method => {
                                                if op_arity == 1 {
                                                    e.min_arity == 0
                                                        || (e.min_arity == 1
                                                            && e.param_records.len() == 1
                                                            && e.param_records[0].is_empty())
                                                } else {
                                                    let arity_hit =
                                                        e.min_arity <= 1 && e.max_arity >= 1;
                                                    let rhs_ok = if op_name == "operator[]" {
                                                        rhs_cls.as_deref().is_none_or(|rc| {
                                                            e.param_records.first().is_none_or(
                                                                |p| {
                                                                    p.is_empty()
                                                                        || p == "*"
                                                                        || record_matches(rc, p)
                                                                },
                                                            )
                                                        })
                                                    } else if let Some(p0) = e.param_records.first()
                                                    {
                                                        if e.param_records.len() == 1 {
                                                            match_param_slot(p0, rhs_cls.as_deref())
                                                        } else {
                                                            rhs_cls.is_none() || !p0.is_empty()
                                                        }
                                                    } else {
                                                        false
                                                    };
                                                    arity_hit && rhs_ok
                                                }
                                            }
                                            SymbolType::Function => {
                                                e.param_records.len() == usize::from(op_arity)
                                                    && if op_arity == 1 {
                                                        !e.param_records[0].is_empty()
                                                            && match_param_slot(
                                                                &e.param_records[0],
                                                                lhs_cls.as_deref(),
                                                            )
                                                    } else {
                                                        match_param_slot(
                                                            &e.param_records[0],
                                                            lhs_cls.as_deref(),
                                                        ) && match_param_slot(
                                                            &e.param_records[1],
                                                            rhs_cls.as_deref(),
                                                        )
                                                    }
                                            }
                                            _ => false,
                                        };
                                        if matches_sig {
                                            op_candidates.push(e);
                                        }
                                    }
                                }
                            }
                        }

                        // 2. Free-function operator overloads reachable from caller/operand namespaces
                        let mut free_keys: Vec<String> = Vec::new();
                        for pfx in &caller_prefixes {
                            free_keys.push(format!("{pfx}.{op_name}"));
                        }
                        if let Some(ref lcls) = lhs_cls
                            && let Some((ns, _)) = lcls.rsplit_once('.')
                        {
                            free_keys.push(format!("{ns}.{op_name}"));
                        }
                        if let Some(ref rcls) = rhs_cls
                            && let Some((ns, _)) = rcls.rsplit_once('.')
                        {
                            free_keys.push(format!("{ns}.{op_name}"));
                        }
                        free_keys.push(op_name.clone());
                        free_keys.sort();
                        free_keys.dedup();

                        for k in &free_keys {
                            if let Some(entries) = sym_by_key.get(k) {
                                for e in entries {
                                    if !is_reachable(e) || e.symbol_type != SymbolType::Function {
                                        continue;
                                    }
                                    if e.param_records.len() != usize::from(op_arity) {
                                        continue;
                                    }
                                    let slots_ok = if op_arity == 1 {
                                        !e.param_records[0].is_empty()
                                            && match_param_slot(
                                                &e.param_records[0],
                                                lhs_cls.as_deref(),
                                            )
                                    } else {
                                        let any_record_param = !e.param_records[0].is_empty()
                                            || !e.param_records[1].is_empty();
                                        any_record_param
                                            && match_param_slot(
                                                &e.param_records[0],
                                                lhs_cls.as_deref(),
                                            )
                                            && match_param_slot(
                                                &e.param_records[1],
                                                rhs_cls.as_deref(),
                                            )
                                    };
                                    if slots_ok {
                                        op_candidates.push(e);
                                    }
                                }
                            }
                        }

                        let mut distinct_ops: HashSet<&str> = HashSet::new();
                        for e in &op_candidates {
                            distinct_ops.insert(canonical_entity_key(e));
                        }
                        if distinct_ops.len() == 1
                            && let Some(best) = op_candidates
                                .into_iter()
                                .min_by_key(|e| entry_priority(e, EntryRank::Call))
                        {
                            let global_collides_with_member = best.symbol_type
                                == SymbolType::Function
                                && !best.stripped_name.contains('.')
                                && {
                                    let suffix = format!(".{op_name}");
                                    per_file_entries[best.file].values().flatten().any(|e| {
                                        e.symbol_type == SymbolType::Method
                                            && e.stripped_name.ends_with(&suffix)
                                    })
                                };
                            if global_collides_with_member {
                                rel.annotations
                                    .insert("_drop_unresolved_op".to_owned(), Value::Bool(true));
                            } else {
                                rel.target_symbol.clone_from(&best.full_name);
                                if best.file != src_idx {
                                    rel.target_file = Some(files[best.file].clone());
                                }
                            }
                        } else {
                            rel.annotations
                                .insert("_drop_unresolved_op".to_owned(), Value::Bool(true));
                        }
                        continue;
                    }
                    if is_callable_rel
                        && rel.annotations.get("unresolved_receiver") == Some(&Value::Bool(true))
                        && rel.annotations.contains_key("receiver_resolution")
                    {
                        mark_unresolved_cpp_edge(rel, None);
                        continue;
                    }
                    let raw_t = raw_t_initial;

                    let src_stripped = strip_cpp_stem(&rel.source_symbol, src_stem);
                    let caller_prefixes = enclosing_scope_prefixes(src_stripped);

                    let mut recv_is_std = false;
                    let init_cls_opt = if is_method_call && !raw_t.contains('.') {
                        rel.annotations
                            .get("receiver_init_callee")
                            .and_then(Value::as_str)
                            .and_then(|callee| {
                                let norm = callee.replace("::", ".");
                                let elided = elide_inline_ns(&norm, &inline_ns);
                                let clean = elided.as_deref().unwrap_or(&norm);
                                let dealiased = resolve_alias(clean, is_arrow_call);
                                if known_records.contains(&dealiased) {
                                    Some(dealiased)
                                } else if known_records.contains(clean) {
                                    Some(clean.to_owned())
                                } else {
                                    let found_ret = if clean.contains('.') {
                                        None
                                    } else {
                                        caller_prefixes.iter().find_map(|pfx| {
                                            fn_return_types.get(&format!("{pfx}.{clean}"))
                                        })
                                    };
                                    found_ret
                                        .or_else(|| fn_return_types.get(clean))
                                        .or_else(|| fn_return_types.get(&norm))
                                        .and_then(|ret_raw| {
                                            let cls = resolve_alias(ret_raw, is_arrow_call);
                                            if cls.starts_with("std.") || cls == "std" {
                                                recv_is_std = true;
                                                None
                                            } else {
                                                (!cls.is_empty()).then_some(cls)
                                            }
                                        })
                                }
                            })
                    } else {
                        None
                    };
                    if recv_is_std {
                        rel.target_file = None;
                        let tail = raw_t.rsplit('.').next().unwrap_or(raw_t);
                        if !raw_t.starts_with("std.") {
                            rel.target_symbol = format!("std.{tail}");
                        }
                        continue;
                    }
                    let mut owner_record_tparams: Option<HashSet<String>> = None;
                    let field_cls_opt = if init_cls_opt.is_none()
                        && is_method_call
                        && !raw_t.contains('.')
                        && obj_name != "this"
                        && !obj_name.is_empty()
                        && obj_name
                            .bytes()
                            .all(|b| b.is_ascii_alphanumeric() || b == b'_')
                        && let Some((owner_raw, _)) = src_stripped.rsplit_once('.')
                    {
                        let owner_resolved = resolve_alias(owner_raw, false);
                        let mut owner_cands = vec![owner_resolved.clone()];
                        if let Some(short) = owner_resolved.rsplit('.').next()
                            && short != owner_resolved
                        {
                            owner_cands.push(short.to_owned());
                        }
                        for base in collect_bases(&owner_resolved) {
                            if !owner_cands.contains(&base) {
                                owner_cands.push(base);
                            }
                        }
                        for oc in &owner_cands {
                            if let Some(tps) = record_template_params.get(oc) {
                                owner_record_tparams
                                    .get_or_insert_with(HashSet::new)
                                    .extend(tps.iter().cloned());
                            }
                        }
                        let mut matched_field_type: Option<String> = None;
                        'owner_loop: for oc in &owner_cands {
                            if let Some(cands) =
                                cross_class_fields.get(&(oc.clone(), obj_name.to_owned()))
                                && let Some((_, ft)) = cands
                                    .iter()
                                    .filter(|(fidx, _)| {
                                        *fidx == src_idx || reach_rank[src_idx].contains_key(fidx)
                                    })
                                    .min_by_key(|(fidx, _)| {
                                        reach_rank[src_idx].get(fidx).copied().unwrap_or(0)
                                    })
                            {
                                matched_field_type = Some(ft.clone());
                                break 'owner_loop;
                            }
                        }
                        matched_field_type.and_then(|ft| {
                            let cls = resolve_alias(&ft, is_arrow_call);
                            if cls.starts_with("std.") || cls == "std" {
                                recv_is_std = true;
                                None
                            } else {
                                (!cls.is_empty()).then_some(cls)
                            }
                        })
                    } else {
                        None
                    };
                    if recv_is_std {
                        rel.target_file = None;
                        let tail = raw_t.rsplit('.').next().unwrap_or(raw_t);
                        if !raw_t.starts_with("std.") {
                            rel.target_symbol = format!("std.{tail}");
                        }
                        continue;
                    }
                    let recv_cls_opt = init_cls_opt.or(field_cls_opt);
                    if is_callable_rel
                        && let Some(ref rcls) = recv_cls_opt
                        && let Some(ref tps) = owner_record_tparams
                    {
                        let base_rcls = rcls
                            .split('.')
                            .next()
                            .unwrap_or("")
                            .split('<')
                            .next()
                            .unwrap_or("");
                        if !base_rcls.is_empty() && tps.contains(base_rcls) {
                            rel.annotations
                                .insert("unresolved_receiver".to_owned(), Value::Bool(true));
                            rel.annotations.insert(
                                "receiver_resolution".to_owned(),
                                Value::String("dependent_member".to_owned()),
                            );
                            mark_unresolved_cpp_edge(rel, Some("dependent_member"));
                            continue;
                        }
                    }
                    let unresolved_recv = recv_cls_opt.is_none()
                        && (rel.annotations.get("unresolved_receiver") == Some(&Value::Bool(true))
                            || (is_method_call && !raw_t.contains('.') && obj_name != "this"));
                    if unresolved_recv {
                        if is_callable_rel {
                            mark_unresolved_cpp_edge(rel, Some("unresolved_receiver"));
                        }
                        continue;
                    }

                    // Reject conflicting `#if`-branch typedefs (e.g. pugixml `decoder::process`).
                    let alias_prefix_ambiguous = if let Some((alias_head, _)) =
                        raw_t.rsplit_once('.')
                    {
                        let first_seg = raw_t.split('.').next().unwrap_or("");
                        let check_scoped = caller_prefixes.iter().any(|pfx| {
                            ambiguous_file_aliases[src_idx].contains(&format!("{pfx}.{alias_head}"))
                        });
                        ambiguous_file_aliases[src_idx].contains(alias_head)
                            || ambiguous_file_aliases[src_idx].contains(first_seg)
                            || check_scoped
                    } else {
                        ambiguous_file_aliases[src_idx].contains(raw_t)
                    };
                    if is_callable_rel && alias_prefix_ambiguous {
                        rel.annotations
                            .insert("unresolved_owner".to_owned(), Value::Bool(true));
                        mark_unresolved_cpp_edge(rel, Some("ambiguous_alias"));
                        continue;
                    }

                    let call_arity_opt = rel
                        .annotations
                        .get("call_arity")
                        .and_then(Value::as_u64)
                        .and_then(|v| u16::try_from(v).ok());
                    let in_template =
                        rel.annotations.get("in_template") == Some(&Value::Bool(true));
                    let has_dep_arg =
                        rel.annotations.get("has_dependent_arg") == Some(&Value::Bool(true));

                    let mut scoped_keys: Vec<String> = Vec::new();
                    let mut class_key_indices: HashSet<usize> = HashSet::new();
                    let mut ns_key_indices: HashSet<usize> = HashSet::new();
                    let mut bare_key: Option<String> = None;

                    let push_scoped =
                        |k: String,
                         is_cls: bool,
                         is_ns: bool,
                         scoped: &mut Vec<String>,
                         c_set: &mut HashSet<usize>,
                         n_set: &mut HashSet<usize>| {
                            if k.is_empty() {
                                return;
                            }
                            let pos = if let Some(p) = scoped.iter().position(|x| x == &k) {
                                p
                            } else {
                                let p = scoped.len();
                                scoped.push(k);
                                p
                            };
                            if is_cls {
                                c_set.insert(pos);
                            }
                            if is_ns {
                                n_set.insert(pos);
                            }
                        };

                    let is_specializes = rel.relationship_type == RelationshipType::Specializes;
                    let is_call = rel.relationship_type == RelationshipType::Calls;
                    let upgrade_allowed = matches!(
                        rel.relationship_type,
                        RelationshipType::Calls
                            | RelationshipType::Creates
                            | RelationshipType::Inheritance
                            | RelationshipType::Specializes
                            | RelationshipType::Instantiates
                            | RelationshipType::AliasOf
                            | RelationshipType::References
                    );

                    if let Some(ref icls) = recv_cls_opt {
                        push_scoped(
                            format!("{icls}.{raw_t}"),
                            true,
                            false,
                            &mut scoped_keys,
                            &mut class_key_indices,
                            &mut ns_key_indices,
                        );
                        for pfx in &caller_prefixes {
                            push_scoped(
                                format!("{pfx}.{icls}.{raw_t}"),
                                true,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for base in collect_bases(icls) {
                            push_scoped(
                                format!("{base}.{raw_t}"),
                                true,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                    }

                    let allow_dealias = !is_method_call || raw_t.contains('.');
                    let t_dealiased = resolve_alias(raw_t, is_arrow_call);
                    let prefer_dealiased = allow_dealias
                        && matches!(
                            rel.relationship_type,
                            RelationshipType::Creates | RelationshipType::Calls
                        )
                        && !t_dealiased.is_empty()
                        && t_dealiased != raw_t;
                    if prefer_dealiased {
                        if t_dealiased.contains('.') {
                            push_scoped(
                                t_dealiased.clone(),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        } else {
                            bare_key = Some(t_dealiased.clone());
                        }
                    }

                    if !is_method_call && let Some(&aliased) = using_alias_map.get(raw_t) {
                        push_scoped(
                            aliased.to_owned(),
                            false,
                            true,
                            &mut scoped_keys,
                            &mut class_key_indices,
                            &mut ns_key_indices,
                        );
                        if let Some(elided) = elide_inline_ns(aliased, &inline_ns) {
                            push_scoped(
                                elided,
                                false,
                                true,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                    }

                    let enclosing_class_ann = rel
                        .annotations
                        .get("enclosing_class")
                        .and_then(Value::as_str);
                    let in_enclosing_class = enclosing_class_ann.is_some();

                    // For unqualified calls/creations inside `Class.method` or namespaces
                    if !raw_t.contains('.') && (!is_method_call || obj_name == "this") {
                        let mut owner_prefix_matched: Option<String> = None;
                        if let Some((cls, _)) = src_stripped.rsplit_once('.')
                            && (in_enclosing_class
                                || is_method_call
                                || known_records_scoped.contains(cls))
                        {
                            owner_prefix_matched = Some(cls.to_owned());
                            let real_cls = resolve_alias(cls, false);
                            push_scoped(
                                format!("{real_cls}.{raw_t}"),
                                true,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                            for base in collect_bases(&real_cls) {
                                push_scoped(
                                    format!("{base}.{raw_t}"),
                                    true,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                            }
                        } else if let Some(enc_cls) = enclosing_class_ann {
                            for pfx in &caller_prefixes {
                                let candidate = format!("{pfx}.{enc_cls}");
                                if known_records_scoped.contains(&candidate) {
                                    push_scoped(
                                        format!("{candidate}.{raw_t}"),
                                        true,
                                        false,
                                        &mut scoped_keys,
                                        &mut class_key_indices,
                                        &mut ns_key_indices,
                                    );
                                    for base in collect_bases(&candidate) {
                                        push_scoped(
                                            format!("{base}.{raw_t}"),
                                            true,
                                            false,
                                            &mut scoped_keys,
                                            &mut class_key_indices,
                                            &mut ns_key_indices,
                                        );
                                    }
                                }
                            }
                        }
                        for pfx in &caller_prefixes {
                            if owner_prefix_matched.as_deref() == Some(pfx.as_str()) {
                                continue;
                            }
                            let pfx_is_record = known_records_scoped.contains(pfx);
                            push_scoped(
                                format!("{pfx}.{raw_t}"),
                                pfx_is_record,
                                !pfx_is_record,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for uns in &src_meta.using_namespaces {
                            push_scoped(
                                format!("{uns}.{raw_t}"),
                                false,
                                true,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        if bare_key.is_none() {
                            bare_key = Some(raw_t.to_owned());
                        }
                    } else if let Some((cls, tail)) = raw_t.rsplit_once('.') {
                        let real_cls = resolve_alias(cls, is_arrow_call);
                        if real_cls != cls {
                            push_scoped(
                                format!("{real_cls}.{tail}"),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for pfx in &caller_prefixes {
                            let scoped_alias =
                                resolve_alias(&format!("{pfx}.{cls}"), is_arrow_call);
                            push_scoped(
                                format!("{scoped_alias}.{tail}"),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                            if real_cls != cls {
                                push_scoped(
                                    format!("{pfx}.{real_cls}.{tail}"),
                                    false,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                            }
                            push_scoped(
                                format!("{pfx}.{raw_t}"),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for uns in &src_meta.using_namespaces {
                            push_scoped(
                                format!("{uns}.{raw_t}"),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                            if real_cls != cls {
                                push_scoped(
                                    format!("{uns}.{real_cls}.{tail}"),
                                    false,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                            }
                        }
                        push_scoped(
                            raw_t.to_owned(),
                            false,
                            false,
                            &mut scoped_keys,
                            &mut class_key_indices,
                            &mut ns_key_indices,
                        );
                        if let Some(elided) = elide_inline_ns(raw_t, &inline_ns) {
                            push_scoped(
                                elided,
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for base in collect_bases(&real_cls) {
                            push_scoped(
                                format!("{base}.{tail}"),
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        }
                        for pfx in &caller_prefixes {
                            for base in collect_bases(&format!("{pfx}.{real_cls}")) {
                                push_scoped(
                                    format!("{pfx}.{base}.{tail}"),
                                    false,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                                push_scoped(
                                    format!("{base}.{tail}"),
                                    false,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                            }
                        }
                        if real_cls != cls {
                            for base in collect_bases(cls) {
                                push_scoped(
                                    format!("{base}.{tail}"),
                                    false,
                                    false,
                                    &mut scoped_keys,
                                    &mut class_key_indices,
                                    &mut ns_key_indices,
                                );
                            }
                            for pfx in &caller_prefixes {
                                for base in collect_bases(&format!("{pfx}.{cls}")) {
                                    push_scoped(
                                        format!("{pfx}.{base}.{tail}"),
                                        false,
                                        false,
                                        &mut scoped_keys,
                                        &mut class_key_indices,
                                        &mut ns_key_indices,
                                    );
                                    push_scoped(
                                        format!("{base}.{tail}"),
                                        false,
                                        false,
                                        &mut scoped_keys,
                                        &mut class_key_indices,
                                        &mut ns_key_indices,
                                    );
                                }
                            }
                        }
                    } else if !is_method_call && bare_key.is_none() {
                        bare_key = Some(raw_t.to_owned());
                    }

                    if allow_dealias && !t_dealiased.is_empty() && t_dealiased != raw_t {
                        if t_dealiased.contains('.') {
                            push_scoped(
                                t_dealiased,
                                false,
                                false,
                                &mut scoped_keys,
                                &mut class_key_indices,
                                &mut ns_key_indices,
                            );
                        } else if bare_key.is_none() {
                            bare_key = Some(t_dealiased);
                        }
                    }

                    let rank = if is_specializes {
                        EntryRank::Specializes
                    } else if is_call {
                        EntryRank::Call
                    } else {
                        EntryRank::General
                    };

                    let mut candidate_keys = scoped_keys.clone();
                    if let Some(ref bare) = bare_key {
                        candidate_keys.push(bare.clone());
                    }

                    // For unqualified calls inside a class method (not `this->m()`), check if both
                    // a compatible-arity class/base method and a compatible-arity enclosing-namespace
                    // free function match -> ambiguous owner, mark unresolved rather than guessing.
                    let mut chosen: Option<(usize, Option<String>, SymbolType, bool)> = None;
                    let check_class_vs_ns_ambiguity = is_call
                        && !is_method_call
                        && !raw_t.contains('.')
                        && !class_key_indices.is_empty()
                        && !ns_key_indices.is_empty();
                    if check_class_vs_ns_ambiguity {
                        let collect_group = |idx_set: &HashSet<usize>, fn_only: bool| {
                            let mut hits: Vec<(usize, &CrossFileEntry, u16)> = Vec::new();
                            for (ck_idx, ck) in scoped_keys.iter().enumerate() {
                                if !idx_set.contains(&ck_idx) {
                                    continue;
                                }
                                let Some(entries) = sym_by_key.get(ck) else {
                                    continue;
                                };
                                for entry in entries {
                                    if entry.file != src_idx
                                        && !reach_rank[src_idx].contains_key(&entry.file)
                                    {
                                        continue;
                                    }
                                    if fn_only && entry.symbol_type != SymbolType::Function {
                                        continue;
                                    }
                                    if !src_is_test && is_cpp_test_path(&files[entry.file]) {
                                        continue;
                                    }
                                    if is_std_specialization(entry, files) {
                                        continue;
                                    }
                                    if !arity_compatible(entry, call_arity_opt) {
                                        continue;
                                    }
                                    let r_rank = if entry.file == src_idx {
                                        0
                                    } else {
                                        reach_rank[src_idx][&entry.file] + 1
                                    };
                                    hits.push((ck_idx, entry, r_rank));
                                }
                            }
                            hits
                        };
                        let cls_hits = collect_group(&class_key_indices, false);
                        let ns_hits = collect_group(&ns_key_indices, true);
                        let best_cls = cls_hits
                            .iter()
                            .min_by_key(|(ck, e, rr)| (*ck, entry_priority(e, rank), *rr));
                        let best_ns = ns_hits
                            .iter()
                            .min_by_key(|(ck, e, rr)| (*ck, entry_priority(e, rank), *rr));
                        if let (Some((_, ce, _)), Some((_, ne, _))) = (best_cls, best_ns)
                            && canonical_entity_key(ce) != canonical_entity_key(ne)
                        {
                            rel.annotations
                                .insert("unresolved_owner".to_owned(), Value::Bool(true));
                            mark_unresolved_cpp_edge(rel, Some("ambiguous_owner"));
                            continue;
                        }
                    }

                    // 1. Check same-file scoped keys first, then #include-reachable scoped keys,
                    // BEFORE ever falling back to bare unqualified keys (`Token` vs `Reader::Token`).
                    let entry_arity = is_call.then_some(call_arity_opt).flatten();
                    let reject_method_type_target = is_method_call && is_call;
                    for ck in &scoped_keys {
                        if let Some(entries) = per_file_entries[src_idx].get(ck)
                            && let Some(entry) = pick_cross_file_entry(
                                entries,
                                files,
                                src_is_test,
                                &rel.source_symbol,
                                is_specializes,
                                rank,
                                entry_arity,
                                reject_method_type_target,
                            )
                        {
                            chosen = Some((
                                src_idx,
                                Some(entry.full_name.clone()),
                                entry.symbol_type,
                                entry.has_body,
                            ));
                            break;
                        }
                    }

                    // 2. Check #include-reachable headers/companions for scoped keys
                    let needs_upgrade = chosen
                        .as_ref()
                        .is_some_and(|c| !c.3 || c.2 == SymbolType::TypeAlias);
                    if (chosen.is_none() || (upgrade_allowed && needs_upgrade))
                        && !scoped_keys.is_empty()
                    {
                        let upgrade_only = chosen.is_some();
                        let chosen_tail = chosen
                            .as_ref()
                            .and_then(|c| c.1.as_deref())
                            .unwrap_or(raw_t);
                        let chosen_short = chosen_tail.rsplit('.').next().unwrap_or(chosen_tail);
                        let mut best_reach: Option<(usize, &CrossFileEntry, u16)> = None;
                        for (ck_idx, ck) in scoped_keys.iter().enumerate() {
                            let Some(entries) = sym_by_key.get(ck) else {
                                continue;
                            };
                            for entry in entries {
                                if entry.file == src_idx {
                                    continue;
                                }
                                let Some(&r_rank) = reach_rank[src_idx].get(&entry.file) else {
                                    continue;
                                };
                                if !src_is_test && is_cpp_test_path(&files[entry.file]) {
                                    continue;
                                }
                                if is_specializes && entry.full_name == rel.source_symbol {
                                    continue;
                                }
                                if !is_specializes && is_std_specialization(entry, files) {
                                    continue;
                                }
                                if reject_method_type_target
                                    && !method_call_allows_symbol(entry.symbol_type)
                                {
                                    continue;
                                }
                                let arity_mismatch =
                                    is_call && !arity_compatible(entry, call_arity_opt);
                                if upgrade_only {
                                    if !entry.has_body || entry.symbol_type == SymbolType::TypeAlias
                                    {
                                        continue;
                                    }
                                    let entry_short = entry
                                        .full_name
                                        .rsplit('.')
                                        .next()
                                        .unwrap_or(&entry.full_name);
                                    if entry_short != chosen_short {
                                        continue;
                                    }
                                }
                                let cand_score =
                                    (ck_idx, arity_mismatch, entry_priority(entry, rank), r_rank);
                                if best_reach.is_none_or(|(b_ck, b_ent, b_rank)| {
                                    let b_mismatch =
                                        is_call && !arity_compatible(b_ent, call_arity_opt);
                                    cand_score
                                        < (b_ck, b_mismatch, entry_priority(b_ent, rank), b_rank)
                                }) {
                                    best_reach = Some((ck_idx, entry, r_rank));
                                }
                            }
                        }
                        if let Some((_, entry, _)) = best_reach {
                            chosen = Some((
                                entry.file,
                                Some(entry.full_name.clone()),
                                entry.symbol_type,
                                entry.has_body,
                            ));
                        }
                    }

                    // 2b. Bare unqualified fallback across same-file + #include-reachable files
                    if chosen.is_none()
                        && let Some(ref bare) = bare_key
                    {
                        let mut bare_hits: Vec<(&CrossFileEntry, u16)> = Vec::new();
                        if let Some(entries) = sym_by_key.get(bare) {
                            for entry in entries {
                                let r_rank = if entry.file == src_idx {
                                    0
                                } else if let Some(&rr) = reach_rank[src_idx].get(&entry.file) {
                                    rr + 1
                                } else {
                                    continue;
                                };
                                if !src_is_test && is_cpp_test_path(&files[entry.file]) {
                                    continue;
                                }
                                if is_specializes && entry.full_name == rel.source_symbol {
                                    continue;
                                }
                                if !is_specializes && is_std_specialization(entry, files) {
                                    continue;
                                }
                                if reject_method_type_target
                                    && !method_call_allows_symbol(entry.symbol_type)
                                {
                                    continue;
                                }
                                bare_hits.push((entry, r_rank));
                            }
                        }
                        let is_callable_sym = |e: &CrossFileEntry| {
                            !is_call
                                || matches!(
                                    e.symbol_type,
                                    SymbolType::Function
                                        | SymbolType::Method
                                        | SymbolType::Constructor
                                        | SymbolType::Class
                                        | SymbolType::Struct
                                )
                        };
                        let compat_hits: Vec<(&CrossFileEntry, u16)> = bare_hits
                            .iter()
                            .copied()
                            .filter(|(e, _)| !is_call || arity_compatible(e, call_arity_opt))
                            .collect();
                        let distinct_all: HashSet<&str> = bare_hits
                            .iter()
                            .filter(|(e, _)| is_callable_sym(e))
                            .map(|(e, _)| canonical_entity_key(e))
                            .collect();
                        let distinct_compat: HashSet<&str> = compat_hits
                            .iter()
                            .filter(|(e, _)| is_callable_sym(e))
                            .map(|(e, _)| canonical_entity_key(e))
                            .collect();
                        let picked_hits: &[(&CrossFileEntry, u16)] =
                            if is_call && distinct_all.len() > 1 {
                                if distinct_compat.len() == 1 {
                                    &compat_hits
                                } else {
                                    rel.annotations
                                        .insert("unresolved_owner".to_owned(), Value::Bool(true));
                                    mark_unresolved_cpp_edge(rel, Some("ambiguous_owner"));
                                    continue;
                                }
                            } else {
                                &bare_hits
                            };
                        if let Some((best_ent, _)) = picked_hits
                            .iter()
                            .min_by_key(|(e, rr)| (*rr > 0, entry_priority(e, rank), *rr))
                        {
                            let keep_sym = if (raw_t != best_ent.full_name
                                && matches!(
                                    rel.relationship_type,
                                    RelationshipType::Calls | RelationshipType::Specializes
                                ))
                                || best_ent.file != src_idx
                            {
                                Some(best_ent.full_name.clone())
                            } else {
                                None
                            };
                            chosen = Some((
                                best_ent.file,
                                keep_sym,
                                best_ent.symbol_type,
                                best_ent.has_body,
                            ));
                        }
                    }

                    // 3. Bounded corpus fallback (requires include connectivity & matching qualifier on upgrade_only)
                    let still_needs_upgrade = chosen
                        .as_ref()
                        .is_some_and(|c| !c.3 || c.2 == SymbolType::TypeAlias);
                    if chosen.is_none() || (upgrade_allowed && still_needs_upgrade) {
                        if let Some((
                            chosen_file,
                            ref chosen_name_opt,
                            chosen_sym_type,
                            chosen_has_body,
                        )) = chosen
                        {
                            let chosen_file_stem = stem(&files[chosen_file]);
                            let cname = chosen_name_opt.as_deref().unwrap_or(raw_t);
                            let cs_raw = strip_cpp_stem(cname, chosen_file_stem);
                            let cs = elide_inline_ns(cs_raw, &inline_ns)
                                .unwrap_or_else(|| cs_raw.to_owned());
                            let is_record_fwd = !chosen_has_body
                                && matches!(
                                    chosen_sym_type,
                                    SymbolType::Class | SymbolType::Struct | SymbolType::Enum
                                );
                            for ck in &candidate_keys {
                                let Some(entries) = sym_by_key.get(ck) else {
                                    continue;
                                };
                                let best = entries
                                    .iter()
                                    .filter(|e| {
                                        e.has_body
                                            && e.symbol_type != SymbolType::TypeAlias
                                            && e.file != chosen_file
                                            && (src_is_test || !is_cpp_test_path(&files[e.file]))
                                            && (is_specializes || !is_std_specialization(e, files))
                                            && !(is_specializes && e.full_name == rel.source_symbol)
                                            && (!reject_method_type_target
                                                || method_call_allows_symbol(e.symbol_type))
                                    })
                                    .filter(|e| {
                                        let bs = strip_cpp_stem(&e.full_name, stem(&files[e.file]));
                                        let bs_elided = elide_inline_ns(bs, &inline_ns);
                                        let bs_cmp = bs_elided.as_deref().unwrap_or(bs);
                                        let compat = if cs.contains('.') {
                                            bs_cmp == cs || bs_cmp.ends_with(&format!(".{cs}"))
                                        } else {
                                            bs_cmp == cs
                                        };
                                        let connected = reach_rank[src_idx].contains_key(&e.file)
                                            || reach_rank[e.file].contains_key(&src_idx)
                                            || reach_rank[e.file].contains_key(&chosen_file)
                                            || (is_record_fwd
                                                && bs_cmp == cs
                                                && matches!(
                                                    e.symbol_type,
                                                    SymbolType::Class
                                                        | SymbolType::Struct
                                                        | SymbolType::Enum
                                                )
                                                && record_body_def_counts.get(bs_cmp).copied()
                                                    == Some(1));
                                        compat && connected
                                    })
                                    .min_by_key(|e| {
                                        (
                                            is_call && !arity_compatible(e, call_arity_opt),
                                            entry_priority(e, rank),
                                        )
                                    });
                                if let Some(best) = best {
                                    chosen = Some((
                                        best.file,
                                        Some(best.full_name.clone()),
                                        best.symbol_type,
                                        best.has_body,
                                    ));
                                    break;
                                }
                            }
                        } else {
                            let mut flagged_ambig = false;
                            for ck in &candidate_keys {
                                if !reachable_order[src_idx].is_empty()
                                    && !ck.contains('.')
                                    && is_call
                                {
                                    continue;
                                }
                                if let Some(entries) = sym_by_key.get(ck) {
                                    if !ck.contains('.') && is_call {
                                        let all_distinct: HashSet<&str> = entries
                                            .iter()
                                            .filter(|e| {
                                                (src_is_test || !is_cpp_test_path(&files[e.file]))
                                                    && !is_std_specialization(e, files)
                                            })
                                            .map(canonical_entity_key)
                                            .collect();
                                        if all_distinct.len() > 1 {
                                            let compat_distinct: HashSet<&str> = entries
                                                .iter()
                                                .filter(|e| {
                                                    (src_is_test
                                                        || !is_cpp_test_path(&files[e.file]))
                                                        && !is_std_specialization(e, files)
                                                        && arity_compatible(e, call_arity_opt)
                                                })
                                                .map(canonical_entity_key)
                                                .collect();
                                            if compat_distinct.len() != 1 {
                                                flagged_ambig = true;
                                                break;
                                            }
                                        }
                                    }
                                    if let Some(best) = pick_cross_file_entry(
                                        entries,
                                        files,
                                        src_is_test,
                                        &rel.source_symbol,
                                        is_specializes,
                                        rank,
                                        entry_arity,
                                        reject_method_type_target,
                                    ) && (best.file != src_idx
                                        || (is_specializes && best.full_name != rel.source_symbol))
                                    {
                                        chosen = Some((
                                            best.file,
                                            Some(best.full_name.clone()),
                                            best.symbol_type,
                                            best.has_body,
                                        ));
                                        break;
                                    }
                                }
                            }
                            if flagged_ambig {
                                rel.annotations
                                    .insert("unresolved_owner".to_owned(), Value::Bool(true));
                                mark_unresolved_cpp_edge(rel, Some("ambiguous_owner"));
                                continue;
                            }
                        }
                    }

                    if chosen.is_none() && is_method_call && is_callable_rel {
                        if let Some(ref rcls) = recv_cls_opt {
                            if !rel.target_symbol.contains('.') {
                                rel.target_symbol = format!("{rcls}.{}", rel.target_symbol);
                            }
                            rel.target_file = None;
                        } else {
                            mark_unresolved_cpp_edge(rel, Some("external_or_unindexed_receiver"));
                        }
                        continue;
                    }

                    if chosen.is_none()
                        && is_callable_rel
                        && in_template
                        && has_dep_arg
                        && !raw_t.contains('.')
                    {
                        rel.annotations
                            .insert("unresolved_owner".to_owned(), Value::Bool(true));
                        mark_unresolved_cpp_edge(rel, Some("adl_dependent"));
                        continue;
                    }

                    if let Some((mut tgt_idx, mut new_sym, mut chosen_type, _)) = chosen {
                        if recv_cls_opt.is_some() {
                            rel.annotations.remove("unresolved_receiver");
                        }
                        if is_callable_rel
                            && !is_method_call
                            && chosen_type == SymbolType::TypeAlias
                        {
                            let mut cur_file = tgt_idx;
                            let mut cur_full =
                                new_sym.clone().unwrap_or_else(|| rel.target_symbol.clone());
                            let mut visited_aliases: HashSet<(usize, String)> = HashSet::new();
                            for _ in 0..relations::MAX_CPP_ALIAS_HOPS {
                                if !visited_aliases.insert((cur_file, cur_full.clone())) {
                                    break;
                                }
                                let Some(raw_target) =
                                    alias_target_by_sym.get(&(cur_file, cur_full.clone()))
                                else {
                                    break;
                                };
                                if raw_target.is_empty()
                                    || names::is_raw_pointer_or_array_type(raw_target)
                                    || raw_target.contains('&')
                                    || raw_target.contains('(')
                                {
                                    break;
                                }
                                let cleaned_check =
                                    names::clean_cpp_dot_type(raw_target).replace("::", ".");
                                let clean = elide_inline_ns(&cleaned_check, &inline_ns)
                                    .unwrap_or(cleaned_check);
                                let tail_seg = clean.rsplit('.').next().unwrap_or(&clean);
                                if clean.is_empty()
                                    || clean == "std"
                                    || clean.starts_with("std.")
                                    || names::is_primitive_or_keyword(&clean)
                                    || names::is_primitive_or_keyword(tail_seg)
                                    || names::is_cpp_type_trait_metafunction(&clean)
                                {
                                    break;
                                }
                                let alias_stripped =
                                    strip_cpp_stem(&cur_full, stem(&files[cur_file]));
                                let mut cands = Vec::new();
                                for pfx in enclosing_scope_prefixes(alias_stripped) {
                                    let sc = format!("{pfx}.{clean}");
                                    if let Some(el) = elide_inline_ns(&sc, &inline_ns)
                                        && !cands.contains(&el)
                                    {
                                        cands.push(el);
                                    }
                                    if !cands.contains(&sc) {
                                        cands.push(sc);
                                    }
                                }
                                if !cands.contains(&clean) {
                                    cands.push(clean.clone());
                                }
                                let mut best_target: Option<&CrossFileEntry> = None;
                                for ck in &cands {
                                    let Some(entries) = sym_by_key.get(ck) else {
                                        continue;
                                    };
                                    if let Some(hit) = entries
                                        .iter()
                                        .filter(|e| {
                                            matches!(
                                                e.symbol_type,
                                                SymbolType::Class
                                                    | SymbolType::Struct
                                                    | SymbolType::TypeAlias
                                            ) && (src_is_test || !is_cpp_test_path(&files[e.file]))
                                                && !is_std_specialization(e, files)
                                                && (e.file == cur_file
                                                    || e.file == src_idx
                                                    || reach_rank[cur_file].contains_key(&e.file)
                                                    || reach_rank[src_idx].contains_key(&e.file)
                                                    || reach_rank[e.file].contains_key(&cur_file))
                                        })
                                        .min_by_key(|e| {
                                            (
                                                usize::from(e.symbol_type == SymbolType::TypeAlias),
                                                usize::from(!e.has_body),
                                                usize::from(e.file != cur_file),
                                                reach_rank[cur_file]
                                                    .get(&e.file)
                                                    .copied()
                                                    .unwrap_or(999),
                                                usize::from(!e.is_header),
                                                e.file,
                                            )
                                        })
                                    {
                                        best_target = Some(hit);
                                        break;
                                    }
                                }
                                match best_target {
                                    Some(hit)
                                        if matches!(
                                            hit.symbol_type,
                                            SymbolType::Class | SymbolType::Struct
                                        ) =>
                                    {
                                        tgt_idx = hit.file;
                                        new_sym = Some(hit.full_name.clone());
                                        chosen_type = hit.symbol_type;
                                        rel.relationship_type = RelationshipType::Creates;
                                        break;
                                    }
                                    Some(hit) if hit.symbol_type == SymbolType::TypeAlias => {
                                        cur_file = hit.file;
                                        cur_full.clone_from(&hit.full_name);
                                    }
                                    _ => break,
                                }
                            }
                        }
                        if tgt_idx != src_idx {
                            rel.target_file = Some(files[tgt_idx].clone());
                        }
                        if let Some(new_s) = new_sym {
                            rel.target_symbol = new_s;
                        }
                        if rel.relationship_type == RelationshipType::Creates
                            && chosen_type == SymbolType::Enum
                            && rel.annotations.get("creation_type").and_then(Value::as_str)
                                == Some("initializer_list")
                        {
                            rel.annotations
                                .insert("_drop_enum_init".to_owned(), Value::Bool(true));
                        } else if matches!(
                            rel.relationship_type,
                            RelationshipType::Calls | RelationshipType::Creates
                        ) && chosen_type == SymbolType::Constructor
                        {
                            rel.relationship_type = RelationshipType::Creates;
                            if let Some((prefix, last)) = rel.target_symbol.rsplit_once('.')
                                && prefix.rsplit('.').next() == Some(last)
                            {
                                rel.target_symbol = prefix.to_owned();
                            }
                            let cls_key = strip_cpp_stem(&rel.target_symbol, stem(&files[tgt_idx]));
                            if let Some(cls_entry) = sym_by_key
                                .get(cls_key)
                                .into_iter()
                                .flatten()
                                .filter(|e| {
                                    matches!(e.symbol_type, SymbolType::Class | SymbolType::Struct)
                                        && (src_is_test || !is_cpp_test_path(&files[e.file]))
                                })
                                .min_by_key(|e| {
                                    (
                                        usize::from(
                                            e.file != src_idx
                                                && !reach_rank[src_idx].contains_key(&e.file)
                                                && !reach_rank[e.file].contains_key(&src_idx),
                                        ),
                                        usize::from(!e.has_body),
                                        usize::from(!e.is_header),
                                        e.file,
                                    )
                                })
                            {
                                rel.target_symbol.clone_from(&cls_entry.full_name);
                                rel.target_file = (cls_entry.file != src_idx)
                                    .then(|| files[cls_entry.file].clone());
                                chosen_type = cls_entry.symbol_type;
                                tgt_idx = cls_entry.file;
                            }
                        } else if !is_method_call
                            && rel.relationship_type == RelationshipType::Calls
                            && matches!(chosen_type, SymbolType::Class | SymbolType::Struct)
                        {
                            rel.relationship_type = RelationshipType::Creates;
                        }
                        if rel.relationship_type == RelationshipType::Creates
                            && !matches!(
                                chosen_type,
                                SymbolType::Class
                                    | SymbolType::Struct
                                    | SymbolType::Enum
                                    | SymbolType::TypeAlias
                                    | SymbolType::Interface
                                    | SymbolType::Constructor
                            )
                            && !type_full_names.contains(&(tgt_idx, rel.target_symbol.clone()))
                        {
                            rel.annotations
                                .insert("_drop_non_type_creates".to_owned(), Value::Bool(true));
                        }
                    }
                }
                _ => {}
            }
        }
        result.relationships.retain(|r| {
            r.annotations.get("_drop_enum_init") != Some(&Value::Bool(true))
                && r.annotations.get("_drop_unresolved_op") != Some(&Value::Bool(true))
                && r.annotations.get("_drop_non_type_creates") != Some(&Value::Bool(true))
        });
    }
}

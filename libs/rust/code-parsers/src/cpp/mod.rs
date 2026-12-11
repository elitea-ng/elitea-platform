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
        return (
            failed(path, "Failed to parse C++ file".to_owned()),
            FileNamespaceMeta::default(),
        );
    };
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

fn pick_cross_file_entry<'a>(
    entries: &'a [CrossFileEntry],
    files: &[String],
    src_is_test: bool,
    src_full: &str,
    check_self: bool,
    rank: EntryRank,
) -> Option<&'a CrossFileEntry> {
    entries
        .iter()
        .filter(|e| {
            !(check_self && e.full_name == src_full)
                && (check_self || !is_std_specialization(e, files))
                && (src_is_test || !is_cpp_test_path(&files[e.file]))
        })
        .min_by_key(|e| entry_priority(e, rank))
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

    // Index symbols: (exact_full, stem_stripped, inline_elided, short_member, bare_name) -> Vec<CrossFileEntry>
    let mut decl_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut sym_by_key: HashMap<String, Vec<CrossFileEntry>> = HashMap::new();
    let mut per_file_entries: Vec<HashMap<String, Vec<CrossFileEntry>>> =
        vec![HashMap::new(); files.len()];
    let mut class_bases: HashMap<String, Vec<String>> = HashMap::new();
    // Preserve raw C++ type strings (`::`) in alias_map & fn_return_types so
    // dot vs arrow unwrapping respects `->` vs `.` faithfully.
    let mut alias_raw_map: HashMap<String, String> = HashMap::new();
    let mut known_records: HashSet<String> = HashSet::new();
    let mut fn_return_types: HashMap<String, String> = HashMap::new();
    let mut record_body_def_counts: HashMap<String, usize> = HashMap::new();
    let mut cross_class_fields: HashMap<(String, String), Vec<(usize, String)>> = HashMap::new();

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
                let trimmed_raw = ret.trim().to_owned();
                let cleaned_check = names::deref_cpp_arrow_type(&trimmed_raw).replace("::", ".");
                if !trimmed_raw.is_empty()
                    && !cleaned_check.is_empty()
                    && !names::is_cpp_type_trait_metafunction(&cleaned_check)
                {
                    alias_raw_map
                        .entry(symbol.name.clone())
                        .or_insert_with(|| trimmed_raw.clone());
                    if let Some(full) = symbol.full_name.as_deref() {
                        let s = strip_cpp_stem(full, fstem).to_owned();
                        if let Some(elided) = elide_inline_ns(&s, &inline_ns) {
                            alias_raw_map
                                .entry(elided)
                                .or_insert_with(|| trimmed_raw.clone());
                        }
                        alias_raw_map.entry(s).or_insert(trimmed_raw);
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
            let inline_elided = elide_inline_ns(&stripped, &inline_ns);
            if matches!(symbol.symbol_type, SymbolType::Class | SymbolType::Struct) {
                known_records.insert(full.clone());
                known_records.insert(stripped.clone());
                if let Some(ref elided) = inline_elided {
                    known_records.insert(elided.clone());
                }
                known_records.insert(symbol.name.clone());
            }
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

            let entry = CrossFileEntry {
                file: index,
                has_body,
                is_decl,
                is_header,
                is_specialization,
                symbol_type: symbol.symbol_type,
                full_name: full.clone(),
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
            if is_member_fn
                && let Some((owner_chain, tail)) = base_key.rsplit_once('.')
                && let Some((_, short_owner)) = owner_chain.rsplit_once('.')
            {
                keys.push(format!("{short_owner}.{tail}"));
            }
            if !is_member_fn
                && symbol.name != full
                && symbol.name != stripped
                && !stripped.starts_with("std.")
                && !(is_specialization && stripped.starts_with("fmt."))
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
                        continue;
                    }
                    let obj_name = rel
                        .annotations
                        .get("object_name")
                        .and_then(Value::as_str)
                        .unwrap_or("");
                    let is_arrow_call =
                        rel.annotations.get("access_type").and_then(Value::as_str) == Some("arrow");
                    let raw_t = rel.target_symbol.as_str();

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
                                    fn_return_types
                                        .get(clean)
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
                        continue;
                    }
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
                        continue;
                    }
                    let recv_cls_opt = init_cls_opt.or(field_cls_opt);
                    let unresolved_recv = recv_cls_opt.is_none()
                        && (rel.annotations.get("unresolved_receiver") == Some(&Value::Bool(true))
                            || (is_method_call && !raw_t.contains('.') && obj_name != "this"));
                    if unresolved_recv {
                        continue;
                    }

                    let mut candidate_keys = Vec::new();
                    let mut push_key = |k: String| {
                        if !k.is_empty() && !candidate_keys.contains(&k) {
                            candidate_keys.push(k);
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
                        push_key(format!("{icls}.{raw_t}"));
                        for pfx in &caller_prefixes {
                            push_key(format!("{pfx}.{icls}.{raw_t}"));
                        }
                        for base in collect_bases(icls) {
                            push_key(format!("{base}.{raw_t}"));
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
                        push_key(t_dealiased.clone());
                    }

                    if !is_method_call && let Some(&aliased) = using_alias_map.get(raw_t) {
                        push_key(aliased.to_owned());
                        if let Some(elided) = elide_inline_ns(aliased, &inline_ns) {
                            push_key(elided);
                        }
                    }

                    // For unqualified calls/creations inside `Class.method` or namespaces
                    if !raw_t.contains('.') && (!is_method_call || obj_name == "this") {
                        if let Some((cls, _)) = src_stripped.rsplit_once('.') {
                            let real_cls = resolve_alias(cls, false);
                            push_key(format!("{real_cls}.{raw_t}"));
                            for base in collect_bases(&real_cls) {
                                push_key(format!("{base}.{raw_t}"));
                            }
                        }
                        for pfx in &caller_prefixes {
                            push_key(format!("{pfx}.{raw_t}"));
                        }
                        for uns in &src_meta.using_namespaces {
                            push_key(format!("{uns}.{raw_t}"));
                        }
                        push_key(raw_t.to_owned());
                    } else if let Some((cls, tail)) = raw_t.rsplit_once('.') {
                        // Honour explicit `ns::` / `Class::` qualifiers: NEVER drop to bare `tail`!
                        let real_cls = resolve_alias(cls, is_arrow_call);
                        if real_cls != cls {
                            push_key(format!("{real_cls}.{tail}"));
                        }
                        for pfx in &caller_prefixes {
                            let scoped_alias =
                                resolve_alias(&format!("{pfx}.{cls}"), is_arrow_call);
                            push_key(format!("{scoped_alias}.{tail}"));
                            if real_cls != cls {
                                push_key(format!("{pfx}.{real_cls}.{tail}"));
                            }
                            push_key(format!("{pfx}.{raw_t}"));
                        }
                        for uns in &src_meta.using_namespaces {
                            push_key(format!("{uns}.{raw_t}"));
                            if real_cls != cls {
                                push_key(format!("{uns}.{real_cls}.{tail}"));
                            }
                        }
                        push_key(raw_t.to_owned());
                        if let Some(elided) = elide_inline_ns(raw_t, &inline_ns) {
                            push_key(elided);
                        }
                        for base in collect_bases(&real_cls) {
                            push_key(format!("{base}.{tail}"));
                        }
                        for pfx in &caller_prefixes {
                            for base in collect_bases(&format!("{pfx}.{real_cls}")) {
                                push_key(format!("{pfx}.{base}.{tail}"));
                                push_key(format!("{base}.{tail}"));
                            }
                        }
                        if real_cls != cls {
                            for base in collect_bases(cls) {
                                push_key(format!("{base}.{tail}"));
                            }
                            for pfx in &caller_prefixes {
                                for base in collect_bases(&format!("{pfx}.{cls}")) {
                                    push_key(format!("{pfx}.{base}.{tail}"));
                                    push_key(format!("{base}.{tail}"));
                                }
                            }
                        }
                    } else {
                        push_key(raw_t.to_owned());
                    }

                    if allow_dealias && !t_dealiased.is_empty() && t_dealiased != raw_t {
                        push_key(t_dealiased);
                    }

                    let rank = if is_specializes {
                        EntryRank::Specializes
                    } else if is_call {
                        EntryRank::Call
                    } else {
                        EntryRank::General
                    };

                    // 1. Check same-file qualified/canonical symbol
                    let mut chosen: Option<(usize, Option<String>, SymbolType, bool)> = None;
                    for ck in &candidate_keys {
                        if let Some(entries) = per_file_entries[src_idx].get(ck)
                            && let Some(entry) = pick_cross_file_entry(
                                entries,
                                files,
                                src_is_test,
                                &rel.source_symbol,
                                is_specializes,
                                rank,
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
                                    entry.has_body,
                                ));
                            } else {
                                chosen = Some((src_idx, None, entry.symbol_type, entry.has_body));
                            }
                            break;
                        }
                    }

                    // 2. Check #include-reachable headers/companions via O(1) sym_by_key + reach_rank
                    let needs_upgrade = chosen
                        .as_ref()
                        .is_some_and(|c| !c.3 || c.2 == SymbolType::TypeAlias);
                    if chosen.is_none() || (upgrade_allowed && needs_upgrade) {
                        let upgrade_only = chosen.is_some();
                        let chosen_tail = chosen
                            .as_ref()
                            .and_then(|c| c.1.as_deref())
                            .unwrap_or(raw_t);
                        let chosen_short = chosen_tail.rsplit('.').next().unwrap_or(chosen_tail);
                        let mut best_reach: Option<(usize, &CrossFileEntry, u16)> = None;
                        for (ck_idx, ck) in candidate_keys.iter().enumerate() {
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
                                let cand_score = (ck_idx, entry_priority(entry, rank), r_rank);
                                if best_reach.is_none_or(|(b_ck, b_ent, b_rank)| {
                                    cand_score < (b_ck, entry_priority(b_ent, rank), b_rank)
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
                                    .min_by_key(|e| entry_priority(e, rank));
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
                            for ck in &candidate_keys {
                                if !reachable_order[src_idx].is_empty()
                                    && !ck.contains('.')
                                    && is_call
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
                                        rank,
                                    )
                                    && (best.file != src_idx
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
                    }

                    if let Some((tgt_idx, new_sym, chosen_type, _)) = chosen {
                        if recv_cls_opt.is_some() {
                            rel.annotations.remove("unresolved_receiver");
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
                            }
                        } else if rel.relationship_type == RelationshipType::Calls
                            && matches!(chosen_type, SymbolType::Class | SymbolType::Struct)
                        {
                            rel.relationship_type = RelationshipType::Creates;
                        }
                    }
                }
                _ => {}
            }
        }
        result
            .relationships
            .retain(|r| r.annotations.get("_drop_enum_init") != Some(&Value::Bool(true)));
    }
}

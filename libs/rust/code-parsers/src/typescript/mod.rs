//! The TypeScript / TSX parser: a port of the Python engine's
//! `parsers/typescript_enhanced_parser.py` (`TypeScriptEnhancedParser`).
//!
//! A file whose path ends in `.tsx` (case-sensitive, as Python's
//! `endswith`) is parsed with the TSX grammar and gets the React-component
//! metadata; every other file with the TypeScript grammar.
//!
//! [`TypeScriptParser::parse_files`] is `parse_multiple_files`:
//!
//! 1. every file is parsed on its own (`parse_file`) — in parallel here;
//! 2. the cross-file registries (`_global_class_locations`, interface,
//!    function, type-alias and the general symbol registry) are filled from
//!    the files that produced symbols, in the caller's order, a later file
//!    overwriting an earlier one;
//! 3. `inheritance`, `implementation`, `calls`, `references`, `creates` and
//!    `imports` relationships whose target name is registered to ANOTHER
//!    file get that file as `target_file`.
//!
//! The Python parser fills no `imports`, `exports`, `dependencies`,
//! `module_docstring`, `docstring`, `comments` or `signature`; neither does
//! this one.

pub(crate) mod ast;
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
use rayon::prelude::*;
use serde_json::Value;
use source::Source;
use std::collections::{BTreeMap, HashMap, HashSet};

/// Maximum barrel re-export (`export ... from`) hops followed in TS/JS.
pub const MAX_BARREL_HOPS: usize = 6;

pub(super) fn is_ts_excluded_receiver_type(name: &str) -> bool {
    matches!(
        name.to_ascii_lowercase().as_str(),
        "string"
            | "number"
            | "boolean"
            | "any"
            | "void"
            | "never"
            | "unknown"
            | "null"
            | "undefined"
            | "object"
            | "symbol"
            | "bigint"
            | "typeof"
            | "keyof"
            | "readonly"
            | "this"
            | "array"
            | "readonlyarray"
            | "promise"
            | "map"
            | "readonlymap"
            | "set"
            | "readonlyset"
            | "weakmap"
            | "weakset"
            | "record"
            | "partial"
            | "required"
            | "pick"
            | "omit"
            | "int8array"
            | "uint8array"
            | "uint8clampedarray"
            | "int16array"
            | "uint16array"
            | "int32array"
            | "uint32array"
            | "float32array"
            | "float64array"
            | "bigint64array"
            | "biguint64array"
            | "arraybuffer"
            | "sharedarraybuffer"
            | "dataview"
    )
}

pub(in crate::typescript) fn ts_nested_type_name(
    node: tree_sitter::Node<'_>,
    source: &Source,
) -> Option<String> {
    let mut parts = Vec::new();
    for ch in ast::children(node) {
        match ch.kind() {
            "identifier" | "type_identifier" => {
                let s = ast::text(source, ch);
                if !s.is_empty() {
                    parts.push(s.to_owned());
                }
            }
            "nested_type_identifier" => {
                if let Some(inner) = ts_nested_type_name(ch, source) {
                    parts.push(inner);
                }
            }
            _ => {}
        }
    }
    (!parts.is_empty()).then(|| parts.join("."))
}

fn collect_ts_union_arms<'n>(node: tree_sitter::Node<'n>, out: &mut Vec<tree_sitter::Node<'n>>) {
    for ch in ast::children(node) {
        if !ch.is_named() {
            continue;
        }
        if ch.kind() == "union_type" {
            collect_ts_union_arms(ch, out);
        } else {
            out.push(ch);
        }
    }
}

fn is_ts_nullish_type_node(node: tree_sitter::Node<'_>, source: &Source) -> bool {
    match node.kind() {
        "predefined_type" | "identifier" => {
            matches!(ast::text(source, node), "null" | "undefined" | "void")
        }
        "literal_type" => ast::children(node).into_iter().any(|c| {
            matches!(c.kind(), "null" | "undefined")
                || matches!(ast::text(source, c), "null" | "undefined")
        }),
        "parenthesized_type" => ast::children(node)
            .into_iter()
            .find(tree_sitter::Node::is_named)
            .is_some_and(|inner| is_ts_nullish_type_node(inner, source)),
        _ => false,
    }
}

pub(in crate::typescript) fn ts_single_named_type(
    node: tree_sitter::Node<'_>,
    source: &Source,
) -> Option<String> {
    match node.kind() {
        "type_annotation" => ast::children(node)
            .into_iter()
            .find(|c| c.kind() != ":")
            .and_then(|c| ts_single_named_type(c, source)),
        "parenthesized_type" => ast::children(node)
            .into_iter()
            .find(tree_sitter::Node::is_named)
            .and_then(|c| ts_single_named_type(c, source)),
        "readonly_type" => {
            let inner = ast::children(node)
                .into_iter()
                .find(|c| c.is_named() && c.kind() != "readonly")?;
            if matches!(inner.kind(), "array_type" | "tuple_type") {
                None
            } else {
                ts_single_named_type(inner, source)
            }
        }
        "union_type" => {
            let mut arms = Vec::new();
            collect_ts_union_arms(node, &mut arms);
            let non_nullish: Vec<_> = arms
                .into_iter()
                .filter(|a| !is_ts_nullish_type_node(*a, source))
                .collect();
            if let [only] = non_nullish[..] {
                ts_single_named_type(only, source)
            } else {
                None
            }
        }
        "generic_type" => ast::find_child(
            node,
            &["type_identifier", "nested_type_identifier", "identifier"],
        )
        .and_then(|b| ts_single_named_type(b, source)),
        "type_identifier" | "identifier" => {
            let s = ast::text(source, node);
            (!s.is_empty() && !is_ts_excluded_receiver_type(s)).then(|| s.to_owned())
        }
        "nested_type_identifier" => {
            let joined = ts_nested_type_name(node, source)?;
            (!is_ts_excluded_receiver_type(&joined)).then_some(joined)
        }
        _ => None,
    }
}

/// Resolve a TypeScript/JavaScript import specifier (`./`, `../`, `@/...`, `~/...`)
/// against a corpus file map, trying TS/JS extensions and `index.*` barrels.
pub(crate) fn resolve_module_specifier(
    from_file: &str,
    specifier: &str,
    file_to_idx: &HashMap<&str, usize>,
    files: &[String],
) -> Option<usize> {
    const EXTS: &[&str] = &[".ts", ".tsx", ".d.ts", ".js", ".jsx", ".mjs", ".cjs"];
    const INDEX_EXTS: &[&str] = &["/index.ts", "/index.tsx", "/index.js", "/index.jsx"];

    let try_candidates = |raw_base: &str| -> Option<usize> {
        let base = raw_base.trim_end_matches('/');
        if let Some(&idx) = file_to_idx.get(base) {
            return Some(idx);
        }
        let stem_base = EXTS
            .iter()
            .find_map(|ext| base.strip_suffix(ext))
            .unwrap_or(base);
        for ext in EXTS {
            let cand = format!("{stem_base}{ext}");
            if let Some(&idx) = file_to_idx.get(cand.as_str()) {
                return Some(idx);
            }
        }
        for idx_ext in INDEX_EXTS {
            let cand = format!("{base}{idx_ext}");
            if let Some(&idx) = file_to_idx.get(cand.as_str()) {
                return Some(idx);
            }
        }
        None
    };

    if specifier.starts_with("./") || specifier.starts_with("../") {
        let mut parts: Vec<&str> = from_file
            .rsplit_once('/')
            .map_or("", |(d, _)| d)
            .split('/')
            .filter(|s| !s.is_empty())
            .collect();
        for seg in specifier.split('/') {
            match seg {
                "" | "." => {}
                ".." => {
                    parts.pop();
                }
                _ => parts.push(seg),
            }
        }
        let collapsed = parts.join("/");
        return try_candidates(&collapsed);
    }

    if let Some(alias_rest) = specifier
        .strip_prefix("@/")
        .or_else(|| specifier.strip_prefix("~/"))
    {
        let alias_rest = alias_rest.trim_end_matches('/');
        if alias_rest.is_empty() {
            return None;
        }
        for prefix in ["", "src/", "app/"] {
            if let Some(hit) = try_candidates(&format!("{prefix}{alias_rest}")) {
                return Some(hit);
            }
        }
        // Shortest suffix match across corpus files
        let mut suffix_cands = Vec::new();
        for ext in EXTS {
            suffix_cands.push(format!("/{alias_rest}{ext}"));
        }
        for idx_ext in INDEX_EXTS {
            suffix_cands.push(format!("/{alias_rest}{idx_ext}"));
        }
        return files
            .iter()
            .enumerate()
            .filter(|(_, f)| *f == alias_rest || suffix_cands.iter().any(|s| f.ends_with(s)))
            .min_by_key(|(_, f)| f.len())
            .map(|(i, _)| i);
    }

    None
}

/// The TypeScript language parser.
#[derive(Debug, Default, Clone, Copy)]
pub struct TypeScriptParser;

/// Worker stack for the recursive walks. Python ran them under its own
/// recursion limit; a deeply nested file needs more than rayon's default.
const WORKER_STACK: usize = 64 * 1024 * 1024;

struct ParsedTsFile {
    result: ParseResult,
    exports_complete: bool,
}

impl LanguageParser for TypeScriptParser {
    fn language(&self) -> &'static str {
        "typescript"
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
        let parse_all = || -> Vec<ParsedTsFile> {
            files
                .par_iter()
                .map(|f| parse_path_with_meta(f, sources, options))
                .collect()
        };
        let parsed = match limits::on_worker_pool("TypeScript", WORKER_STACK, parse_all) {
            Ok(parsed) => parsed,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| {
                        (f.clone(), {
                            let mut result = ParseResult::new(f, "typescript");
                            result.errors.push(error.clone());
                            result
                        })
                    })
                    .collect();
            }
        };
        let mut results: Vec<ParseResult> = Vec::with_capacity(parsed.len());
        let mut exports_complete: Vec<bool> = Vec::with_capacity(parsed.len());
        for p in parsed {
            results.push(p.result);
            exports_complete.push(p.exports_complete);
        }
        resolve_cross_file(
            files,
            &mut results,
            &exports_complete,
            options.enhanced_graph,
        );
        files.iter().cloned().zip(results).collect()
    }
}

/// Read and parse one file; a read failure is an `errors` entry, as the
/// Python `parse_file`'s exception handler records it.
fn parse_path_with_meta(path: &str, sources: Sources<'_>, options: ParseOptions) -> ParsedTsFile {
    match sources.read(path) {
        Ok(bytes) => {
            let source = Source::decode_with(&bytes, options.exact_offsets);
            limits::with_output_budget(|| parse_file_with_meta(path, &source, options))
                .unwrap_or_else(|error| {
                    let mut result = ParseResult::new(path, "typescript");
                    result.errors.push(error.to_owned());
                    ParsedTsFile {
                        result,
                        exports_complete: false,
                    }
                })
        }
        Err(error) => {
            let mut result = ParseResult::new(path, "typescript");
            result.errors.push(format!("Parse error: {error}"));
            ParsedTsFile {
                result,
                exports_complete: false,
            }
        }
    }
}

/// `TypeScriptEnhancedParser.parse_file` for already-decoded text (`ParseOptions::default()`, test helper).
#[cfg(test)]
fn parse_file(path: &str, source: &Source, call_receivers: bool) -> ParseResult {
    let opts = ParseOptions {
        call_receivers,
        ..ParseOptions::default()
    };
    parse_file_with(path, source, opts)
}

#[cfg(test)]
fn parse_file_with(path: &str, source: &Source, options: ParseOptions) -> ParseResult {
    parse_file_with_meta(path, source, options).result
}

/// `TypeScriptEnhancedParser.parse_file` for already-decoded text with full options.
fn parse_file_with_meta(path: &str, source: &Source, options: ParseOptions) -> ParsedTsFile {
    let mut result = ParseResult::new(path, "typescript");
    let language = if ast::is_tsx(path) {
        tree_sitter_typescript::LANGUAGE_TSX
    } else {
        tree_sitter_typescript::LANGUAGE_TYPESCRIPT
    };
    let mut parser = tree_sitter::Parser::new();
    if parser.set_language(&language.into()).is_err() {
        result
            .errors
            .push("Tree-sitter parser not available".to_owned());
        return ParsedTsFile {
            result,
            exports_complete: false,
        };
    }
    let Some(tree) = parser.parse(source.bytes(), None) else {
        result
            .errors
            .push("Failed to parse TypeScript file".to_owned());
        return ParsedTsFile {
            result,
            exports_complete: false,
        };
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        result
            .errors
            .push(format!("Parse error: {}", limits::RECURSION_ERROR));
        return ParsedTsFile {
            result,
            exports_complete: false,
        };
    }

    let mut symbol_walk = symbols::SymbolExtractor::new(source, path, options.enhanced_graph);
    symbol_walk.visit(root);
    let symbols = std::mem::take(&mut symbol_walk.symbols);
    let field_relationships = std::mem::take(&mut symbol_walk.relationships);
    let field_receiver_types = std::mem::take(&mut symbol_walk.field_receiver_types);
    let exports_complete = symbol_walk.exports_complete;

    let mut relationship_walk = relations::RelationshipExtractor::new(
        source,
        path,
        &symbols,
        options.enhanced_graph,
        field_receiver_types,
    );
    relationship_walk.call_receivers = options.call_receivers;
    relationship_walk.visit(root);
    let mut relationships = std::mem::take(&mut relationship_walk.relationships);
    relationships.extend(relations::defines_relationships(&symbols, path));
    relationships.extend(field_relationships);

    result.symbols = symbols;
    result.relationships = relationships;
    result.validate();
    let exports_complete = exports_complete && result.errors.is_empty();
    ParsedTsFile {
        result,
        exports_complete,
    }
}

/// Passes 2 and 3 of `parse_multiple_files`. `results` is in the caller's
/// order; the registries are filled in that order so the last file to
/// register a name wins, as in Python.
fn resolve_cross_file(
    files: &[String],
    results: &mut [ParseResult],
    exports_complete: &[bool],
    enhanced_graph: bool,
) {
    #[derive(Default)]
    struct Registries<'r> {
        class: HashMap<&'r str, usize>,
        interface: HashMap<&'r str, usize>,
        function: HashMap<&'r str, usize>,
        type_alias: HashMap<&'r str, usize>,
        symbol: HashMap<&'r str, usize>,
    }
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results, exports_complete);
        return;
    }

    let mut registries = Registries::default();
    for (index, result) in results.iter().enumerate() {
        for symbol in &result.symbols {
            let registry = match symbol.symbol_type {
                SymbolType::Class => Some(&mut registries.class),
                SymbolType::Interface => Some(&mut registries.interface),
                SymbolType::Function | SymbolType::Method => Some(&mut registries.function),
                SymbolType::TypeAlias => Some(&mut registries.type_alias),
                SymbolType::Constant => None,
                _ => continue,
            };
            let full = symbol.full_name.as_deref().filter(|f| !f.is_empty());
            if let Some(registry) = registry {
                registry.insert(symbol.name.as_str(), index);
                if let Some(full) = full {
                    registry.insert(full, index);
                }
            }
            if let Some(full) = full {
                registries.symbol.insert(full, index);
            }
            registries.symbol.insert(symbol.name.as_str(), index);
        }
    }

    let lookup = |target: &str| -> Option<usize> {
        registries
            .class
            .get(target)
            .or_else(|| registries.interface.get(target))
            .or_else(|| registries.function.get(target))
            .or_else(|| registries.type_alias.get(target))
            .or_else(|| registries.symbol.get(target))
            .copied()
    };
    let resolved: Vec<Vec<Option<usize>>> = results
        .iter()
        .map(|result| {
            if result.symbols.is_empty() {
                return Vec::new();
            }
            result
                .relationships
                .iter()
                .map(|rel| {
                    matches!(
                        rel.relationship_type,
                        RelationshipType::Inheritance
                            | RelationshipType::Implementation
                            | RelationshipType::Calls
                            | RelationshipType::References
                            | RelationshipType::Creates
                            | RelationshipType::Imports
                    )
                    .then(|| lookup(&rel.target_symbol))
                    .flatten()
                })
                .collect()
        })
        .collect();
    let paths: Vec<String> = results.iter().map(|r| r.file_path.clone()).collect();
    for (result, targets) in results.iter_mut().zip(resolved) {
        for (rel, target) in result.relationships.iter_mut().zip(targets) {
            if let Some(target) = target
                && paths[target] != rel.source_file
            {
                rel.target_file = Some(paths[target].clone());
            }
        }
    }
}

#[derive(Clone)]
struct TsBarrelEdge {
    exported_name: String,
    local_name: String,
    source_file: Option<usize>,
    has_source_module: bool,
    is_wildcard: bool,
    is_namespace_reexport: bool,
}

#[derive(Clone)]
struct TsImportBinding {
    local_name: String,
    imported_name: String,
    is_namespace: bool,
    target_file: usize,
    resolved_symbol: String,
}

#[derive(Clone)]
enum TsExportRes {
    Found(usize, String),
    Namespace(usize),
    Ambiguous,
    Missing,
}

#[derive(Clone)]
enum TsBindingEntry {
    Resolved(TsImportBinding),
    Ambiguous,
}

#[allow(clippy::too_many_arguments, clippy::too_many_lines)]
fn resolve_ts_export_step(
    current: usize,
    sym_name: &str,
    hop: usize,
    file_exported_locals: &[HashMap<String, String>],
    file_locals: &[HashMap<String, String>],
    file_barrels: &[Vec<TsBarrelEdge>],
    file_exports_complete: &[bool],
    visited: &mut HashSet<(usize, String)>,
    saw_incomplete: &mut bool,
) -> TsExportRes {
    if !file_exports_complete[current] {
        *saw_incomplete = true;
    }
    if !visited.insert((current, sym_name.to_owned())) {
        return TsExportRes::Missing;
    }
    if sym_name != "default"
        && let Some(canon) = file_exported_locals[current].get(sym_name)
    {
        return TsExportRes::Found(current, canon.clone());
    }
    if sym_name == "default"
        && let Some(def_edge) = file_barrels[current]
            .iter()
            .find(|e| e.exported_name == "default" && !e.has_source_module)
    {
        if let Some(canon) = file_locals[current].get(&def_edge.local_name) {
            return TsExportRes::Found(current, canon.clone());
        }
        return TsExportRes::Found(current, def_edge.local_name.clone());
    }
    if let Some(local_edge) = file_barrels[current]
        .iter()
        .find(|e| e.exported_name == sym_name && !e.is_wildcard && !e.has_source_module)
    {
        if let Some(canon) = file_locals[current].get(&local_edge.local_name) {
            return TsExportRes::Found(current, canon.clone());
        }
        return TsExportRes::Found(current, local_edge.local_name.clone());
    }
    if hop >= MAX_BARREL_HOPS {
        *saw_incomplete = true;
        return TsExportRes::Missing;
    }
    if let Some(reexp) = file_barrels[current]
        .iter()
        .find(|e| e.exported_name == sym_name && !e.is_wildcard && e.has_source_module)
    {
        if reexp.is_namespace_reexport {
            if let Some(next_file) = reexp.source_file {
                return TsExportRes::Namespace(next_file);
            }
            *saw_incomplete = true;
            return TsExportRes::Missing;
        }
        if let Some(next_file) = reexp.source_file {
            return resolve_ts_export_step(
                next_file,
                &reexp.local_name,
                hop + 1,
                file_exported_locals,
                file_locals,
                file_barrels,
                file_exports_complete,
                visited,
                saw_incomplete,
            );
        }
        *saw_incomplete = true;
        return TsExportRes::Missing;
    }
    if sym_name != "default" {
        let mut found: Option<(usize, String)> = None;
        let mut seen_targets: HashSet<(usize, String)> = HashSet::new();
        for wild in file_barrels[current]
            .iter()
            .filter(|e| e.is_wildcard && e.has_source_module)
        {
            let Some(next_file) = wild.source_file else {
                *saw_incomplete = true;
                continue;
            };
            let mut branch_visited = visited.clone();
            match resolve_ts_export_step(
                next_file,
                sym_name,
                hop + 1,
                file_exported_locals,
                file_locals,
                file_barrels,
                file_exports_complete,
                &mut branch_visited,
                saw_incomplete,
            ) {
                TsExportRes::Ambiguous => return TsExportRes::Ambiguous,
                TsExportRes::Found(f, s) => {
                    if seen_targets.insert((f, s.clone())) {
                        if seen_targets.len() > 1 {
                            return TsExportRes::Ambiguous;
                        }
                        found = Some((f, s));
                    }
                }
                TsExportRes::Namespace(f) => {
                    if seen_targets.insert((f, "*".to_owned())) {
                        if seen_targets.len() > 1 {
                            return TsExportRes::Ambiguous;
                        }
                        found = Some((f, "*".to_owned()));
                    }
                }
                TsExportRes::Missing => {}
            }
        }
        if let Some((f, s)) = found {
            return if s == "*" {
                TsExportRes::Namespace(f)
            } else {
                TsExportRes::Found(f, s)
            };
        }
    }
    TsExportRes::Missing
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(
    files: &[String],
    results: &mut [ParseResult],
    file_exports_complete: &[bool],
) {
    let file_to_idx: HashMap<&str, usize> = files
        .iter()
        .enumerate()
        .map(|(i, p)| (p.as_str(), i))
        .collect();

    // Per-file local declared symbol map + type-only map + exported symbol map + barrel re-exports
    let mut file_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_type_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_exported_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
    let mut file_barrels: Vec<Vec<TsBarrelEdge>> = vec![Vec::new(); files.len()];
    for (idx, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        let fstem = ast::stem(path);
        let stem_prefix = format!("{fstem}.");
        for sym in &result.symbols {
            if matches!(sym.symbol_type, SymbolType::Module | SymbolType::Parameter) {
                continue;
            }
            let full = sym
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
                .unwrap_or(&sym.name);
            let stripped = full.strip_prefix(&stem_prefix).unwrap_or(full).to_owned();
            let is_top_decl = (sym.parent_symbol.as_deref() == Some(fstem.as_str())
                || sym.parent_symbol.is_none())
                && !matches!(
                    sym.symbol_type,
                    SymbolType::Method
                        | SymbolType::Field
                        | SymbolType::Property
                        | SymbolType::Constructor
                );
            let is_type_sym = matches!(
                sym.symbol_type,
                SymbolType::Class
                    | SymbolType::Interface
                    | SymbolType::TypeAlias
                    | SymbolType::Enum
            );
            let is_exported = sym
                .metadata
                .get("is_exported")
                .and_then(Value::as_bool)
                .unwrap_or(false);
            if is_top_decl {
                file_locals[idx]
                    .entry(sym.name.clone())
                    .or_insert_with(|| full.to_owned());
                if is_type_sym {
                    file_type_locals[idx]
                        .entry(sym.name.clone())
                        .or_insert_with(|| full.to_owned());
                }
                if is_exported {
                    file_exported_locals[idx]
                        .entry(sym.name.clone())
                        .or_insert_with(|| full.to_owned());
                }
            }
            file_locals[idx]
                .entry(stripped.clone())
                .or_insert_with(|| full.to_owned());
            if is_type_sym {
                file_type_locals[idx]
                    .entry(stripped.clone())
                    .or_insert_with(|| full.to_owned());
            }
            if is_exported {
                file_exported_locals[idx]
                    .entry(stripped)
                    .or_insert_with(|| full.to_owned());
            }
        }
        for rel in &result.relationships {
            if rel.relationship_type == RelationshipType::Exports {
                let src_mod = rel.annotations.get("source_module").and_then(Value::as_str);
                let src_file =
                    src_mod.and_then(|s| resolve_module_specifier(path, s, &file_to_idx, files));
                let has_source_module = src_mod.is_some();
                let is_wildcard = rel
                    .annotations
                    .get("is_wildcard")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                let is_namespace_reexport = rel
                    .annotations
                    .get("is_namespace_reexport")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                let exported_name = rel
                    .annotations
                    .get("exported_name")
                    .and_then(Value::as_str)
                    .unwrap_or(&rel.target_symbol)
                    .to_owned();
                let local_name = rel
                    .annotations
                    .get("local_name")
                    .and_then(Value::as_str)
                    .unwrap_or(&exported_name)
                    .to_owned();
                if !has_source_module && !is_wildcard {
                    let canon = file_locals[idx]
                        .get(&local_name)
                        .cloned()
                        .unwrap_or_else(|| local_name.clone());
                    file_exported_locals[idx]
                        .entry(exported_name.clone())
                        .or_insert(canon);
                }
                file_barrels[idx].push(TsBarrelEdge {
                    exported_name,
                    local_name,
                    source_file: src_file,
                    has_source_module,
                    is_wildcard,
                    is_namespace_reexport,
                });
            }
        }
    }

    let resolve_export = |start_file: usize, wanted: &str| -> (TsExportRes, bool) {
        let mut visited = HashSet::new();
        let mut saw_incomplete = false;
        let res = resolve_ts_export_step(
            start_file,
            wanted,
            0,
            &file_exported_locals,
            &file_locals,
            &file_barrels,
            file_exports_complete,
            &mut visited,
            &mut saw_incomplete,
        );
        (res, saw_incomplete)
    };

    // Resolve per-file `Imports` + collect import bindings
    let mut per_file_bindings: Vec<HashMap<String, TsBindingEntry>> =
        vec![HashMap::new(); files.len()];
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        for rel in &mut result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            let Some(spec) = rel.annotations.get("source_module").and_then(Value::as_str) else {
                continue;
            };
            let Some(init_file) = resolve_module_specifier(path, spec, &file_to_idx, files) else {
                continue;
            };
            let import_type = rel
                .annotations
                .get("import_type")
                .and_then(Value::as_str)
                .unwrap_or("named");
            let imported_name = rel
                .annotations
                .get("imported_name")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_owned();
            let local_name = rel
                .annotations
                .get("local_name")
                .and_then(Value::as_str)
                .unwrap_or(&imported_name)
                .to_owned();
            if import_type == "namespace" {
                if init_file != idx {
                    rel.target_file = Some(files[init_file].clone());
                }
                per_file_bindings[idx].insert(
                    local_name.clone(),
                    TsBindingEntry::Resolved(TsImportBinding {
                        local_name: local_name.clone(),
                        imported_name,
                        is_namespace: true,
                        target_file: init_file,
                        resolved_symbol: local_name,
                    }),
                );
            } else {
                let (res, saw_incomplete) = resolve_export(init_file, &imported_name);
                match res {
                    TsExportRes::Found(final_file, resolved_sym) => {
                        if final_file != idx {
                            rel.target_file = Some(files[final_file].clone());
                        }
                        per_file_bindings[idx].insert(
                            local_name.clone(),
                            TsBindingEntry::Resolved(TsImportBinding {
                                local_name,
                                imported_name,
                                is_namespace: false,
                                target_file: final_file,
                                resolved_symbol: resolved_sym,
                            }),
                        );
                    }
                    TsExportRes::Namespace(final_file) => {
                        if final_file != idx {
                            rel.target_file = Some(files[final_file].clone());
                        }
                        per_file_bindings[idx].insert(
                            local_name.clone(),
                            TsBindingEntry::Resolved(TsImportBinding {
                                local_name: local_name.clone(),
                                imported_name,
                                is_namespace: true,
                                target_file: final_file,
                                resolved_symbol: local_name,
                            }),
                        );
                    }
                    TsExportRes::Ambiguous => {
                        rel.annotations
                            .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        per_file_bindings[idx].insert(local_name, TsBindingEntry::Ambiguous);
                    }
                    TsExportRes::Missing => {
                        if !saw_incomplete {
                            rel.annotations
                                .insert("unexported".to_owned(), Value::Bool(true));
                        }
                    }
                }
            }
        }
    }

    // Resolve Calls / Creates / Inheritance / Implementation / References / Composition / Aggregation strictly via bindings & same-file symbols
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let bindings = &per_file_bindings[idx];
        let locals = &file_locals[idx];
        let type_locals = &file_type_locals[idx];
        let stem_prefix = format!("{}.", ast::stem(path));
        for rel in &mut result.relationships {
            if !matches!(
                rel.relationship_type,
                RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::Calls
                    | RelationshipType::References
                    | RelationshipType::Creates
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            ) {
                continue;
            }
            let type_only_rel = matches!(
                rel.relationship_type,
                RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
            );
            let same_file_map = if type_only_rel { type_locals } else { locals };
            let raw = rel.target_symbol.as_str();
            if let Some((head, tail)) = raw.split_once('.') {
                match bindings.get(head) {
                    Some(TsBindingEntry::Resolved(binding)) => {
                        if binding.is_namespace {
                            let (res, saw_incomplete) = resolve_export(binding.target_file, tail);
                            match res {
                                TsExportRes::Found(tgt_file, resolved_sym) => {
                                    if tgt_file != idx {
                                        rel.target_file = Some(files[tgt_file].clone());
                                    }
                                    rel.target_symbol = resolved_sym;
                                }
                                TsExportRes::Namespace(tgt_file) => {
                                    if tgt_file != idx {
                                        rel.target_file = Some(files[tgt_file].clone());
                                    }
                                }
                                TsExportRes::Ambiguous => {
                                    rel.annotations
                                        .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                                }
                                TsExportRes::Missing => {
                                    if !saw_incomplete {
                                        rel.annotations
                                            .insert("unexported".to_owned(), Value::Bool(true));
                                    }
                                }
                            }
                        } else {
                            if binding.target_file != idx {
                                rel.target_file = Some(files[binding.target_file].clone());
                            }
                            let base_name = if binding.imported_name == "default" {
                                binding
                                    .resolved_symbol
                                    .rsplit('.')
                                    .next()
                                    .unwrap_or(&binding.local_name)
                            } else {
                                binding.imported_name.as_str()
                            };
                            let cand = format!("{base_name}.{tail}");
                            let tgt_map = if type_only_rel {
                                &file_type_locals[binding.target_file]
                            } else {
                                &file_locals[binding.target_file]
                            };
                            if let Some(canon) = tgt_map.get(&cand) {
                                rel.target_symbol.clone_from(canon);
                            } else {
                                rel.target_symbol = cand;
                            }
                        }
                    }
                    Some(TsBindingEntry::Ambiguous) => {
                        rel.annotations
                            .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                    }
                    None => {
                        if let Some(canon) = same_file_map.get(raw) {
                            rel.target_symbol.clone_from(canon);
                        }
                    }
                }
            } else {
                if rel.relationship_type == RelationshipType::Calls
                    && rel
                        .annotations
                        .get("receiver")
                        .and_then(Value::as_str)
                        .is_some_and(|r| r != "none")
                {
                    continue;
                }
                let scoped_hit = if type_only_rel {
                    None
                } else {
                    let src_scope = rel
                        .source_symbol
                        .strip_prefix(&stem_prefix)
                        .unwrap_or(rel.source_symbol.as_str());
                    let mut hit: Option<&String> = None;
                    let mut cur = src_scope;
                    while !cur.is_empty() {
                        let cand = format!("{cur}.{raw}");
                        if let Some(canon) = locals.get(&cand) {
                            hit = Some(canon);
                            break;
                        }
                        cur = cur.rsplit_once('.').map_or("", |(p, _)| p);
                    }
                    hit
                };
                if let Some(canon) = scoped_hit {
                    rel.target_symbol.clone_from(canon);
                } else {
                    match bindings.get(raw) {
                        Some(TsBindingEntry::Resolved(binding)) => {
                            if binding.target_file != idx {
                                rel.target_file = Some(files[binding.target_file].clone());
                            }
                            if !binding.resolved_symbol.is_empty()
                                && binding.resolved_symbol != "default"
                            {
                                rel.target_symbol.clone_from(&binding.resolved_symbol);
                            }
                        }
                        Some(TsBindingEntry::Ambiguous) => {
                            rel.annotations
                                .insert("ambiguous_reexport".to_owned(), Value::Bool(true));
                        }
                        None => {
                            if let Some(canon) = same_file_map.get(raw) {
                                rel.target_symbol.clone_from(canon);
                            }
                        }
                    }
                }
            }
        }
    }
}

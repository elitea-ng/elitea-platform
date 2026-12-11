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

pub(super) fn clean_ts_type(raw: &str) -> String {
    let chosen = raw
        .split('|')
        .map(str::trim)
        .find(|arm| !matches!(*arm, "" | "null" | "undefined" | "void"))
        .unwrap_or("")
        .trim();
    let mut s = chosen;
    while let Some(rest) = s.strip_prefix("readonly ") {
        s = rest.trim_start();
    }
    let cleaned = s.replace(['?', '[', ']'], "");
    let base = cleaned.split('<').next().unwrap_or(&cleaned).trim();
    if base.is_empty()
        || base.starts_with('.')
        || base.ends_with('.')
        || base.as_bytes()[0].is_ascii_digit()
        || !base
            .chars()
            .all(|c| c.is_alphanumeric() || c == '_' || c == '$' || c == '.')
    {
        return String::new();
    }
    if matches!(
        base.to_ascii_lowercase().as_str(),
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
            | "record"
            | "partial"
            | "required"
            | "pick"
            | "omit"
    ) {
        String::new()
    } else {
        base.to_owned()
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

    let try_candidates = |base: &str| -> Option<usize> {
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
        let parse_all = || -> Vec<ParseResult> {
            files
                .par_iter()
                .map(|f| parse_path(f, sources, options))
                .collect()
        };
        let mut results = match limits::on_worker_pool("TypeScript", WORKER_STACK, parse_all) {
            Ok(results) => results,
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
        resolve_cross_file(files, &mut results, options.enhanced_graph);
        files.iter().cloned().zip(results).collect()
    }
}

/// Read and parse one file; a read failure is an `errors` entry, as the
/// Python `parse_file`'s exception handler records it.
fn parse_path(path: &str, sources: Sources<'_>, options: ParseOptions) -> ParseResult {
    match sources.read(path) {
        Ok(bytes) => {
            let source = Source::decode_with(&bytes, options.exact_offsets);
            limits::with_output_budget(|| parse_file_with(path, &source, options)).unwrap_or_else(
                |error| {
                    let mut result = ParseResult::new(path, "typescript");
                    result.errors.push(error.to_owned());
                    result
                },
            )
        }
        Err(error) => {
            let mut result = ParseResult::new(path, "typescript");
            result.errors.push(format!("Parse error: {error}"));
            result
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

/// `TypeScriptEnhancedParser.parse_file` for already-decoded text with full options.
fn parse_file_with(path: &str, source: &Source, options: ParseOptions) -> ParseResult {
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
        return result;
    }
    let Some(tree) = parser.parse(source.bytes(), None) else {
        result
            .errors
            .push("Failed to parse TypeScript file".to_owned());
        return result;
    };
    let root = tree.root_node();
    if limits::too_deep(root) {
        result
            .errors
            .push(format!("Parse error: {}", limits::RECURSION_ERROR));
        return result;
    }

    let mut symbol_walk = symbols::SymbolExtractor::new(source, path, options.enhanced_graph);
    symbol_walk.visit(root);
    let symbols = std::mem::take(&mut symbol_walk.symbols);
    let field_relationships = std::mem::take(&mut symbol_walk.relationships);

    let mut relationship_walk =
        relations::RelationshipExtractor::new(source, path, &symbols, options.enhanced_graph);
    relationship_walk.call_receivers = options.call_receivers;
    relationship_walk.visit(root);
    let mut relationships = std::mem::take(&mut relationship_walk.relationships);
    relationships.extend(relations::defines_relationships(&symbols, path));
    relationships.extend(field_relationships);

    result.symbols = symbols;
    result.relationships = relationships;
    result.validate();
    result
}

/// Passes 2 and 3 of `parse_multiple_files`. `results` is in the caller's
/// order; the registries are filled in that order so the last file to
/// register a name wins, as in Python.
fn resolve_cross_file(files: &[String], results: &mut [ParseResult], enhanced_graph: bool) {
    #[derive(Default)]
    struct Registries<'r> {
        class: HashMap<&'r str, usize>,
        interface: HashMap<&'r str, usize>,
        function: HashMap<&'r str, usize>,
        type_alias: HashMap<&'r str, usize>,
        symbol: HashMap<&'r str, usize>,
    }
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results);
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
    is_wildcard: bool,
}

#[derive(Clone)]
struct TsImportBinding {
    local_name: String,
    imported_name: String,
    is_namespace: bool,
    target_file: usize,
    resolved_symbol: String,
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(files: &[String], results: &mut [ParseResult]) {
    let file_to_idx: HashMap<&str, usize> = files
        .iter()
        .enumerate()
        .map(|(i, p)| (p.as_str(), i))
        .collect();

    // Per-file local declared symbol map + exported symbol names + barrel re-exports
    let mut file_locals: Vec<HashMap<String, String>> = vec![HashMap::new(); files.len()];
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
            if is_top_decl {
                file_locals[idx]
                    .entry(sym.name.clone())
                    .or_insert_with(|| full.to_owned());
            }
            file_locals[idx]
                .entry(stripped.clone())
                .or_insert_with(|| full.to_owned());
        }
        for rel in &result.relationships {
            if rel.relationship_type == RelationshipType::Exports {
                let src_file = rel
                    .annotations
                    .get("source_module")
                    .and_then(Value::as_str)
                    .and_then(|s| resolve_module_specifier(path, s, &file_to_idx, files));
                let is_wildcard = rel
                    .annotations
                    .get("is_wildcard")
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
                file_barrels[idx].push(TsBarrelEdge {
                    exported_name,
                    local_name,
                    source_file: src_file,
                    is_wildcard,
                });
            }
        }
    }

    // Cycle-safe bounded barrel resolver (up to `MAX_BARREL_HOPS`)
    let resolve_export = |start_file: usize, wanted: &str| -> (usize, String) {
        let mut current = start_file;
        let mut sym_name = wanted.to_owned();
        let mut visited = HashSet::new();
        for _ in 0..MAX_BARREL_HOPS {
            if !visited.insert((current, sym_name.clone())) {
                break;
            }
            if sym_name != "default" && file_locals[current].contains_key(&sym_name) {
                let canon = file_locals[current]
                    .get(&sym_name)
                    .cloned()
                    .unwrap_or_else(|| sym_name.clone());
                return (current, canon);
            }
            if sym_name == "default"
                && let Some(def_edge) = file_barrels[current]
                    .iter()
                    .find(|e| e.exported_name == "default" && e.source_file.is_none())
            {
                if let Some(canon) = file_locals[current].get(&def_edge.local_name) {
                    return (current, canon.clone());
                }
                return (current, def_edge.local_name.clone());
            }
            if let Some(reexp) = file_barrels[current]
                .iter()
                .find(|e| e.exported_name == sym_name && e.source_file.is_some())
                && let Some(next_file) = reexp.source_file
            {
                sym_name.clone_from(&reexp.local_name);
                current = next_file;
                continue;
            }
            if let Some(wild) = file_barrels[current]
                .iter()
                .find(|e| e.is_wildcard && e.source_file.is_some())
                && let Some(next_file) = wild.source_file
            {
                current = next_file;
                continue;
            }
            break;
        }
        (current, sym_name)
    };

    // Resolve per-file `Imports` + collect import bindings
    let mut per_file_bindings: Vec<HashMap<String, TsImportBinding>> =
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
            let (final_file, resolved_sym) = if import_type == "namespace" {
                (init_file, local_name.clone())
            } else {
                resolve_export(init_file, &imported_name)
            };
            if final_file != idx {
                rel.target_file = Some(files[final_file].clone());
            }
            per_file_bindings[idx].insert(
                local_name.clone(),
                TsImportBinding {
                    local_name,
                    imported_name,
                    is_namespace: import_type == "namespace",
                    target_file: final_file,
                    resolved_symbol: resolved_sym,
                },
            );
        }
    }

    // Resolve Calls / Creates / Inheritance / Implementation / References strictly via bindings & same-file symbols
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let bindings = &per_file_bindings[idx];
        let locals = &file_locals[idx];
        let stem_prefix = format!("{}.", ast::stem(path));
        for rel in &mut result.relationships {
            if !matches!(
                rel.relationship_type,
                RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::Calls
                    | RelationshipType::References
                    | RelationshipType::Creates
            ) {
                continue;
            }
            let raw = rel.target_symbol.as_str();
            if let Some((head, tail)) = raw.split_once('.') {
                if let Some(binding) = bindings.get(head) {
                    if binding.is_namespace {
                        let (tgt_file, resolved_sym) = resolve_export(binding.target_file, tail);
                        if tgt_file != idx {
                            rel.target_file = Some(files[tgt_file].clone());
                        }
                        rel.target_symbol = resolved_sym;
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
                        if let Some(canon) = file_locals[binding.target_file].get(&cand) {
                            rel.target_symbol.clone_from(canon);
                        } else {
                            rel.target_symbol = cand;
                        }
                    }
                } else if let Some(canon) = locals.get(raw) {
                    rel.target_symbol.clone_from(canon);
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
                let src_scope = rel
                    .source_symbol
                    .strip_prefix(&stem_prefix)
                    .unwrap_or(rel.source_symbol.as_str());
                let mut scoped_hit: Option<&String> = None;
                let mut cur = src_scope;
                while !cur.is_empty() {
                    let cand = format!("{cur}.{raw}");
                    if let Some(canon) = locals.get(&cand) {
                        scoped_hit = Some(canon);
                        break;
                    }
                    cur = cur.rsplit_once('.').map_or("", |(p, _)| p);
                }
                if let Some(canon) = scoped_hit {
                    rel.target_symbol.clone_from(canon);
                } else if let Some(binding) = bindings.get(raw) {
                    if binding.target_file != idx {
                        rel.target_file = Some(files[binding.target_file].clone());
                    }
                    if !binding.resolved_symbol.is_empty() && binding.resolved_symbol != "default" {
                        rel.target_symbol.clone_from(&binding.resolved_symbol);
                    }
                } else if let Some(canon) = locals.get(raw) {
                    rel.target_symbol.clone_from(canon);
                }
            }
        }
    }
}

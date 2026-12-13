//! The Python parser: the Python engine's `PythonParser`
//! (`python_parser.py`), which walks the stdlib `ast` module.
//!
//! The Python parser does not use tree-sitter, so this port parses with
//! tree-sitter-python and first rebuilds the tree Python 3.12's `ast`
//! would build (`lower` → `ast`); the visitors (`extract`) are then
//! the Python visitors over that tree, `ast.unparse` included (`unparse`).
//!
//! `parse_multiple_files`, as Python runs it:
//!
//! 1. every file alone (`parse_file`), in parallel: symbols, relationships
//!    with only the file's own classes known, fields, module info, then
//!    `validate_result`;
//! 2. the registries, filled from the files that produced symbols in the
//!    caller's sorted order — a name defined twice resolves to the LAST
//!    file, as Python's dict assignment;
//! 3. for each such file, relationships extracted AGAIN with every class
//!    of the repository known (a call of another file's class becomes
//!    `creates`) and NOT validated — Python quirk: duplicates, orphans and
//!    the field `defines` edges at `0:0` stay — then cross-file `target_file`
//!    for inheritance, calls and references.
//!
//! `_global_symbol_registry` is written but never read by the Python
//! parser, so it is not built here.

mod ast;
mod extract;
mod facts;
mod lower;
pub mod text;
mod unparse;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::input::Sources;
use super::limits;
use super::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use rayon::prelude::*;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet};

/// The Python [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct PythonParser;

impl LanguageParser for PythonParser {
    fn language(&self) -> &'static str {
        "python"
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
        let run = || {
            let parsed: Vec<Parsed> = files
                .par_iter()
                .map(|path| parse_path(path, sources))
                .collect();
            link(files, parsed, options)
        };
        // Lowering and the visitors recurse once per tree level; files may
        // nest up to `limits::MAX_TREE_DEPTH` levels, more than a default
        // 2 MiB thread stack holds.
        limits::on_worker_pool("Python", STACK_SIZE, run).unwrap_or_else(|error| {
            files
                .iter()
                .map(|path| (path.clone(), failed(path, error.clone())))
                .collect()
        })
    }
}

/// The stack of each parsing thread (address space; only touched pages
/// are committed).
const STACK_SIZE: usize = limits::LARGEST_PARSER_STACK;

/// One file after pass 1, with its tree kept for the re-extraction.
pub(crate) struct Parsed {
    result: ParseResult,
    module: Option<Vec<ast::Stmt>>,
}

/// Read and parse one file as `PythonParser.parse_file`.
fn parse_path(path: &str, sources: Sources<'_>) -> Parsed {
    match read_python_text(path, sources) {
        Ok(source) => {
            limits::with_output_budget(|| parse_source(path, &source)).unwrap_or_else(|error| {
                Parsed {
                    result: failed(path, error),
                    module: None,
                }
            })
        }
        Err(error) => Parsed {
            result: failed(path, format!("Parse error: {error}")),
            module: None,
        },
    }
}

/// `parse_file` on decoded text.
pub(crate) fn parse_source(path: &str, source: &str) -> Parsed {
    match lower::parse_module(source) {
        Ok(module) => {
            if recursion_limit_hit(&module) {
                return Parsed {
                    result: failed(path, "Parse error: maximum recursion depth exceeded"),
                    module: None,
                };
            }
            Parsed {
                result: extract::extract_file(path, source, &module),
                module: Some(module),
            }
        }
        Err(error) if error.too_deep => Parsed {
            result: failed(path, format!("Parse error: {}", error.message)),
            module: None,
        },
        Err(error) => {
            let message = match error.line {
                Some(line) => format!(
                    "Syntax error: {} ({}, line {line})",
                    error.message,
                    basename(path)
                ),
                None => format!("Syntax error: {}", error.message),
            };
            Parsed {
                result: failed(path, message),
                module: None,
            }
        }
    }
}

fn basename(path: &str) -> &str {
    path.rsplit('/').next().unwrap_or(path)
}

fn failed(path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(path, "python");
    result.errors.push(error.into());
    result
}

/// Read a file as `open(path, 'r', encoding='utf-8').read()`: STRICT UTF-8
/// (Python quirk: unlike the tree-sitter parsers there is no
/// `errors='replace'`, so a bad byte fails the file) and universal newlines
/// (`\r\n` and a lone `\r` become `\n`, which moves byte columns).
fn read_python_text(path: &str, sources: Sources<'_>) -> Result<String, String> {
    let bytes = sources.read(path).map_err(|error| match error.kind() {
        std::io::ErrorKind::NotFound => {
            format!("[Errno 2] No such file or directory: '{path}'")
        }
        _ => error.to_string(),
    })?;
    let text = match String::from_utf8(bytes.into_owned()) {
        Ok(text) => text,
        Err(error) => {
            let utf8 = error.utf8_error();
            let position = utf8.valid_up_to();
            let byte = error.as_bytes().get(position).copied().unwrap_or(0);
            let reason = match utf8.error_len() {
                None => "unexpected end of data",
                Some(_) if (0x80..0xc2).contains(&byte) || byte >= 0xf5 => "invalid start byte",
                Some(_) => "invalid continuation byte",
            };
            return Err(format!(
                "'utf-8' codec can't decode byte 0x{byte:02x} in position {position}: {reason}"
            ));
        }
    };
    if text.contains('\r') {
        Ok(text.replace("\r\n", "\n").replace('\r', "\n"))
    } else {
        Ok(text)
    }
}

/// Python's visitors recurse, and Python raises `RecursionError` past
/// 1000 frames; `parse_file` reports it as a parse error with no symbols.
/// The deepest frame stack each visitor reaches is modelled here node by
/// node, calibrated on the reference run (`x = 1 + … + 1` passes with 492
/// terms, `return a.b…b` with 326 attributes).
fn recursion_limit_hit(module: &[ast::Stmt]) -> bool {
    let symbols = module
        .iter()
        .map(|s| frames(ast::Node::Stmt(s), Visitor::Symbols))
        .max()
        .unwrap_or(0)
        + 3;
    let relationships = module
        .iter()
        .map(|s| frames(ast::Node::Stmt(s), Visitor::Relationships))
        .max()
        .unwrap_or(0)
        + 2;
    symbols.max(relationships) > MAX_FRAMES
}

/// The visitor whose frames [`frames`] counts.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Visitor {
    Symbols,
    Relationships,
}

/// The most frames visiting `node` stacks: `visit` + `generic_visit` (2),
/// one more for a `visit_X` that calls `generic_visit` (3), `_visit_function`
/// one more again (4); a context or operator object is itself visited (2).
fn frames(node: ast::Node<'_>, visitor: Visitor) -> usize {
    use ast::{ExprKind, Node, StmtKind};
    let (own, leaf) = match node {
        Node::Stmt(stmt) => match (&stmt.kind, visitor) {
            (StmtKind::FunctionDef(_), _) => (4, 0),
            (StmtKind::ClassDef(_), _)
            | (StmtKind::Assign { .. } | StmtKind::AnnAssign { .. }, Visitor::Symbols)
            | (StmtKind::Import(_) | StmtKind::ImportFrom { .. }, Visitor::Relationships) => (3, 2),
            (StmtKind::Import(_) | StmtKind::ImportFrom { .. } | StmtKind::AugAssign { .. }, _) => {
                (2, 2)
            }
            _ => (2, 0),
        },
        Node::Expr(expr) => {
            let own = match (&expr.kind, visitor) {
                (
                    ExprKind::Call { .. } | ExprKind::Attribute { .. } | ExprKind::Name { .. },
                    Visitor::Relationships,
                ) => 3,
                _ => 2,
            };
            let leaf = match &expr.kind {
                ExprKind::Name { .. }
                | ExprKind::Attribute { .. }
                | ExprKind::Subscript { .. }
                | ExprKind::Starred { .. }
                | ExprKind::List { .. }
                | ExprKind::Tuple { .. }
                | ExprKind::BoolOp { .. }
                | ExprKind::BinOp { .. }
                | ExprKind::UnaryOp { .. }
                | ExprKind::Compare { .. } => 2,
                _ => 0,
            };
            (own, leaf)
        }
        _ => (2, 0),
    };
    let mut deepest = leaf;
    ast::for_each_child(node, &mut |child| {
        deepest = deepest.max(frames(child, visitor));
    });
    own + deepest
}

/// The frame budget left to the visitors under the reference run.
const MAX_FRAMES: usize = 991;

/// `_global_class_locations` and `_global_function_locations`: name →
/// index of the defining file (last file in sorted order wins).
#[derive(Default)]
struct Registries {
    classes: HashMap<String, usize>,
    functions: HashMap<String, usize>,
    prod_classes: HashMap<String, usize>,
    prod_functions: HashMap<String, usize>,
    abs_mod_to_files: HashMap<String, Vec<usize>>,
    rel_path_to_files: HashMap<String, Vec<usize>>,
    py_inits: HashSet<String>,
    file_defs: Vec<HashSet<String>>,
    file_class_methods: Vec<HashMap<(String, String), String>>,
}

const MAX_REEXPORT_HOPS: usize = 2;

#[derive(Clone)]
struct RawImportBinding {
    orig_name: String,
    level: u32,
    base_mod: Option<String>,
    is_from: bool,
}

#[derive(Clone, Default)]
struct ResolvedImport {
    orig_name: String,
    module_files: Vec<usize>,
    origin_files: Vec<usize>,
}

fn strip_py_ext(path: &str) -> &str {
    path.strip_suffix(".py")
        .or_else(|| path.strip_suffix(".pyi"))
        .unwrap_or(path)
}

fn normalized_py_mod_path(path: &str) -> String {
    let no_ext = strip_py_ext(path);
    if no_ext == "__init__" {
        String::new()
    } else if let Some(pkg) = no_ext.strip_suffix("/__init__") {
        pkg.to_owned()
    } else {
        no_ext.to_owned()
    }
}

fn index_python_module_paths(files: &[String], registries: &mut Registries) {
    for path in files {
        if path == "__init__.py" || path.ends_with("/__init__.py") {
            registries.py_inits.insert(path.clone());
        }
    }
    for (index, path) in files.iter().enumerate() {
        let mod_path = normalized_py_mod_path(path);
        push_mod_file(&mut registries.rel_path_to_files, &mod_path, index);
        if mod_path.is_empty() {
            continue;
        }
        let parts: Vec<&str> = mod_path.split('/').filter(|p| !p.is_empty()).collect();
        for start in 0..parts.len() {
            if start > 0 {
                let prefix = parts[..start].join("/");
                if registries
                    .py_inits
                    .contains(&format!("{prefix}/__init__.py"))
                {
                    continue;
                }
            }
            push_mod_file(
                &mut registries.abs_mod_to_files,
                &parts[start..].join("."),
                index,
            );
        }
    }
}

fn push_mod_file(map: &mut HashMap<String, Vec<usize>>, key: &str, idx: usize) {
    if key.is_empty() {
        return;
    }
    let list = map.entry(key.to_owned()).or_default();
    if !list.contains(&idx) {
        list.push(idx);
    }
}

fn collect_file_resolved_imports(
    files: &[String],
    parsed: &[Parsed],
    registries: &Registries,
    enabled: bool,
) -> Vec<HashMap<String, ResolvedImport>> {
    if !enabled {
        return vec![HashMap::new(); files.len()];
    }
    let raw_by_file: Vec<HashMap<String, RawImportBinding>> = parsed
        .iter()
        .map(|file| {
            file.module
                .as_deref()
                .map_or_else(HashMap::new, collect_raw_import_bindings)
        })
        .collect();
    raw_by_file
        .iter()
        .enumerate()
        .map(|(index, bindings)| {
            bindings
                .keys()
                .map(|local| {
                    let resolved =
                        resolve_import_binding(files, index, local, &raw_by_file, registries);
                    (local.clone(), resolved)
                })
                .collect()
        })
        .collect()
}

/// Passes 2 and 3 over per-file results in `files`' order.
/// With [`ParseOptions::call_receivers`] (or `enhanced_graph`), each file's
/// receiver/assignment facts ([`facts`]) are added before cross-file enhancement.
#[allow(clippy::too_many_lines)]
pub(crate) fn link(
    files: &[String],
    mut parsed: Vec<Parsed>,
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let mut registries = Registries {
        file_defs: vec![HashSet::new(); files.len()],
        file_class_methods: vec![HashMap::new(); files.len()],
        ..Registries::default()
    };
    index_python_module_paths(files, &mut registries);

    for (index, path) in files.iter().enumerate() {
        let file = &parsed[index];
        if file.result.symbols.is_empty() {
            continue;
        }
        let is_test = crate::linkers::tests::is_test_path(path);
        for symbol in &file.result.symbols {
            match symbol.symbol_type {
                SymbolType::Class => {
                    registries.classes.insert(symbol.name.clone(), index);
                    if !is_test {
                        registries.prod_classes.insert(symbol.name.clone(), index);
                    }
                    registries.file_defs[index].insert(symbol.name.clone());
                }
                SymbolType::Function => {
                    registries.functions.insert(symbol.name.clone(), index);
                    if !is_test {
                        registries.prod_functions.insert(symbol.name.clone(), index);
                    }
                    registries.file_defs[index].insert(symbol.name.clone());
                }
                SymbolType::Method | SymbolType::Constructor => {
                    if let Some(parent) = symbol.parent_symbol.as_deref()
                        && let Some(cls) = parent.rsplit('.').next()
                    {
                        let fq = format!("{cls}.{}", symbol.name);
                        registries.file_class_methods[index]
                            .insert((cls.to_owned(), symbol.name.clone()), fq);
                    }
                }
                _ => {}
            }
        }
    }
    let resolved_imports_by_file =
        collect_file_resolved_imports(files, &parsed, &registries, options.enhanced_graph);
    let global_classes: HashSet<String> = registries.classes.keys().cloned().collect();
    let mut all_file_func_returns: Vec<HashMap<String, Option<String>>> =
        vec![HashMap::new(); files.len()];
    let mut unique_func_returns: HashMap<String, Option<String>> = HashMap::new();
    let mut class_method_returns: HashMap<(String, String), Option<String>> = HashMap::new();
    let mut class_field_types: HashMap<(String, String), Option<String>> = HashMap::new();
    let mut per_file_same_bases: Vec<HashMap<String, Vec<String>>> =
        vec![HashMap::new(); files.len()];
    if options.enhanced_graph {
        for (index, file) in parsed.iter().enumerate() {
            if let Some(module) = file.module.as_deref() {
                facts::collect_file_return_and_field_facts(
                    module,
                    &global_classes,
                    &mut all_file_func_returns[index],
                    &mut unique_func_returns,
                    &mut class_method_returns,
                    &mut class_field_types,
                );
                for stmt in module {
                    if let ast::StmtKind::ClassDef(cls) = &stmt.kind {
                        let bases: Vec<String> = cls
                            .bases
                            .iter()
                            .filter_map(|b| match &b.kind {
                                ast::ExprKind::Name { id, .. } => Some(id.clone()),
                                ast::ExprKind::Attribute { attr, .. } => Some(attr.clone()),
                                _ => None,
                            })
                            .collect();
                        if !bases.is_empty() {
                            per_file_same_bases[index].insert(cls.name.clone(), bases);
                        }
                    }
                }
            }
        }
    }
    parsed.par_iter_mut().enumerate().for_each(|(index, file)| {
        if file.result.symbols.is_empty() {
            return;
        }
        let Some(module) = file.module.take() else {
            return;
        };
        reextract(&files[index], &module, &mut file.result, &global_classes);
        if options.enhanced_graph {
            let ctx = facts::EnhancedFactsContext {
                file_index: index,
                global_classes: &global_classes,
                resolved_imports: &resolved_imports_by_file[index],
                all_file_func_returns: &all_file_func_returns,
                unique_func_returns: &unique_func_returns,
                class_method_returns: &class_method_returns,
                class_field_types: &class_field_types,
                same_file_bases: &per_file_same_bases[index],
            };
            facts::add_enhanced(&module, &mut file.result, &ctx);
        } else if options.call_receivers {
            facts::add(&module, &mut file.result);
        }
        if options.enhanced_graph {
            extend_decorated_symbol_ranges(&module, &mut file.result.symbols);
        }
        enhance(
            files,
            index,
            &mut file.result,
            &registries,
            &resolved_imports_by_file[index],
            options.enhanced_graph,
        );
    });
    files
        .iter()
        .cloned()
        .zip(parsed.into_iter().map(|p| p.result))
        .collect()
}

/// Extend decorated Python function/class start positions to cover leading
/// `@decorator` lines so `ViaHop` provenance encompasses decorator calls.
fn extend_decorated_symbol_ranges(module: &[ast::Stmt], symbols: &mut [crate::model::Symbol]) {
    let mut dec_starts: HashMap<(u32, String), (u32, u32)> = HashMap::new();
    ast::walk_module(module, &mut |node| {
        let ast::Node::Stmt(stmt) = node else {
            return;
        };
        let (name, decorators) = match &stmt.kind {
            ast::StmtKind::FunctionDef(def) => (def.name.as_str(), def.decorators.as_slice()),
            ast::StmtKind::ClassDef(cls) => (cls.name.as_str(), cls.decorators.as_slice()),
            _ => return,
        };
        let Some(min_pos) = decorators.iter().map(|d| (d.loc.line, d.loc.col)).min() else {
            return;
        };
        if min_pos.0 < stmt.loc.line {
            dec_starts.insert((stmt.loc.line, name.to_owned()), min_pos);
        }
    });
    if dec_starts.is_empty() {
        return;
    }
    for sym in symbols {
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor | SymbolType::Class
        ) && let Some(&(dec_line, dec_col)) =
            dec_starts.get(&(sym.range.start.line, sym.name.clone()))
        {
            sym.range.start.line = dec_line;
            sym.range.start.column = dec_col;
        }
    }
}

fn collect_raw_import_bindings(module: &[ast::Stmt]) -> HashMap<String, RawImportBinding> {
    let mut out = HashMap::new();
    ast::walk_module(module, &mut |node| {
        let ast::Node::Stmt(stmt) = node else {
            return;
        };
        match &stmt.kind {
            ast::StmtKind::Import(names) => {
                for alias in names {
                    let local = alias.asname.clone().unwrap_or_else(|| {
                        alias
                            .name
                            .split('.')
                            .next()
                            .unwrap_or(&alias.name)
                            .to_owned()
                    });
                    out.insert(
                        local,
                        RawImportBinding {
                            orig_name: alias.name.clone(),
                            level: 0,
                            base_mod: None,
                            is_from: false,
                        },
                    );
                }
            }
            ast::StmtKind::ImportFrom {
                module: mod_name,
                level,
                names,
            } => {
                for alias in names {
                    if alias.name == "*" {
                        continue;
                    }
                    let local = alias.asname.clone().unwrap_or_else(|| alias.name.clone());
                    out.insert(
                        local,
                        RawImportBinding {
                            orig_name: alias.name.clone(),
                            level: *level,
                            base_mod: mod_name.clone(),
                            is_from: true,
                        },
                    );
                }
            }
            _ => {}
        }
    });
    out
}

fn resolve_raw_targets(
    src_path: &str,
    raw: &RawImportBinding,
    registries: &Registries,
) -> (Vec<usize>, Vec<usize>) {
    if !raw.is_from {
        let mut submod = registries
            .abs_mod_to_files
            .get(&raw.orig_name)
            .cloned()
            .unwrap_or_default();
        if submod.is_empty() && !raw.orig_name.contains('.') {
            let src_dir = src_path.rsplit_once('/').map_or("", |(d, _)| d);
            let dir_has_init = !src_dir.is_empty()
                && registries
                    .py_inits
                    .contains(&format!("{src_dir}/__init__.py"));
            if !dir_has_init {
                let rel_key = if src_dir.is_empty() {
                    raw.orig_name.clone()
                } else {
                    format!("{src_dir}/{}", raw.orig_name)
                };
                if let Some(hits) = registries.rel_path_to_files.get(&rel_key) {
                    submod.clone_from(hits);
                }
            }
        }
        return (submod, Vec::new());
    }

    if raw.level > 0 {
        let src_dir = src_path.rsplit_once('/').map_or("", |(d, _)| d);
        let dir_parts: Vec<&str> = src_dir.split('/').filter(|p| !p.is_empty()).collect();
        let up = usize::try_from(raw.level).unwrap_or(1).saturating_sub(1);
        if up > dir_parts.len() {
            return (Vec::new(), Vec::new());
        }
        let mut base_parts = dir_parts[..dir_parts.len() - up].to_vec();
        if let Some(bm) = raw.base_mod.as_deref().filter(|s| !s.is_empty()) {
            base_parts.extend(bm.split('.').filter(|s| !s.is_empty()));
        }
        let origin_key = base_parts.join("/");
        let origin_files = registries
            .rel_path_to_files
            .get(&origin_key)
            .cloned()
            .unwrap_or_default();
        base_parts.push(raw.orig_name.as_str());
        let submod_key = base_parts.join("/");
        let submod_files = registries
            .rel_path_to_files
            .get(&submod_key)
            .cloned()
            .unwrap_or_default();
        return (submod_files, origin_files);
    }

    let base_mod = raw.base_mod.as_deref().unwrap_or("");
    let submod_key = if base_mod.is_empty() {
        raw.orig_name.clone()
    } else {
        format!("{base_mod}.{}", raw.orig_name)
    };
    let submod_files = registries
        .abs_mod_to_files
        .get(&submod_key)
        .cloned()
        .unwrap_or_default();
    let origin_files = if base_mod.is_empty() {
        Vec::new()
    } else {
        registries
            .abs_mod_to_files
            .get(base_mod)
            .cloned()
            .unwrap_or_default()
    };
    (submod_files, origin_files)
}

fn resolve_import_binding(
    files: &[String],
    file_idx: usize,
    local_name: &str,
    raw_imports_by_file: &[HashMap<String, RawImportBinding>],
    registries: &Registries,
) -> ResolvedImport {
    let mut cur_file = file_idx;
    let mut cur_name = local_name.to_owned();
    let mut visited = HashSet::new();
    for hop in 0..=MAX_REEXPORT_HOPS {
        if !visited.insert((cur_file, cur_name.clone())) {
            break;
        }
        let Some(raw) = raw_imports_by_file[cur_file].get(&cur_name) else {
            break;
        };
        let (submod_files, origin_files) = resolve_raw_targets(&files[cur_file], raw, registries);
        if !submod_files.is_empty()
            || origin_files
                .iter()
                .any(|&fidx| registries.file_defs[fidx].contains(&raw.orig_name))
        {
            return ResolvedImport {
                orig_name: raw.orig_name.clone(),
                module_files: submod_files,
                origin_files,
            };
        }
        if hop < MAX_REEXPORT_HOPS
            && let Some(&init_idx) = origin_files.iter().find(|&&fidx| {
                files[fidx] == "__init__.py" || files[fidx].ends_with("/__init__.py")
            })
            && raw_imports_by_file[init_idx].contains_key(&raw.orig_name)
        {
            cur_file = init_idx;
            cur_name.clone_from(&raw.orig_name);
            continue;
        }
        return ResolvedImport {
            orig_name: raw.orig_name.clone(),
            module_files: submod_files,
            origin_files,
        };
    }
    ResolvedImport::default()
}

/// The re-extraction of `parse_multiple_files`: new relationships replace
/// the validated ones; field symbols are added when their full name is new.
fn reextract(
    path: &str,
    module: &[ast::Stmt],
    result: &mut ParseResult,
    global_classes: &HashSet<String>,
) {
    let (relationships, fields) =
        extract::extract_relationships(path, module, &result.symbols, global_classes);
    let mut known: HashSet<String> = result
        .symbols
        .iter()
        .filter_map(|s| s.full_name.clone().filter(|f| !f.is_empty()))
        .collect();
    for field in fields {
        if let Some(full) = field.full_name.clone().filter(|f| !f.is_empty())
            && known.insert(full)
        {
            result.symbols.push(field);
        }
    }
    result.relationships = relationships;
}

/// The imports map of `_enhance_cross_file_relationships`: the last dotted
/// part (or the whole name) of every `imports` target → the target.
fn imports_map(relationships: &[Relationship]) -> HashMap<String, String> {
    let mut imports = HashMap::new();
    for relationship in relationships {
        if relationship.relationship_type != RelationshipType::Imports {
            continue;
        }
        let target = &relationship.target_symbol;
        let key = target.rsplit('.').next().unwrap_or(target);
        imports.insert(key.to_owned(), target.clone());
    }
    imports
}

struct PyLineSpanTree {
    items: Vec<(u32, u32, usize)>,
    max_end: Vec<u32>,
}

impl PyLineSpanTree {
    fn build(raw: impl IntoIterator<Item = (u32, u32, usize)>) -> Self {
        let mut items: Vec<(u32, u32, usize)> =
            raw.into_iter().filter(|&(s, e, _)| s <= e).collect();
        items.sort_by_key(|&(s, _, idx)| (s, idx));
        let len = items.len();
        let mut tree = Self {
            items,
            max_end: vec![0; len.saturating_mul(4)],
        };
        if len > 0 {
            tree.build_node(0, 0, len);
        }
        tree
    }

    fn build_node(&mut self, node: usize, lo: usize, hi: usize) -> u32 {
        if hi - lo == 1 {
            let end = self.items[lo].1;
            self.max_end[node] = end;
            return end;
        }
        let mid = lo + (hi - lo) / 2;
        let left_max = self.build_node(node * 2 + 1, lo, mid);
        let right_max = self.build_node(node * 2 + 2, mid, hi);
        let max_end = left_max.max(right_max);
        self.max_end[node] = max_end;
        max_end
    }

    fn visit_containing(
        &self,
        node: usize,
        lo: usize,
        hi: usize,
        limit: usize,
        line: u32,
        visit: &mut impl FnMut(u32, usize),
    ) {
        if lo >= hi || lo >= limit || self.max_end[node] < line {
            return;
        }
        if hi - lo == 1 {
            let (start, end, idx) = self.items[lo];
            visit(end.saturating_sub(start), idx);
            return;
        }
        let mid = lo + (hi - lo) / 2;
        self.visit_containing(node * 2 + 1, lo, mid, limit, line, visit);
        if mid < limit {
            self.visit_containing(node * 2 + 2, mid, hi, limit, line, visit);
        }
    }

    fn for_each_containing(&self, line: u32, mut visit: impl FnMut(u32, usize)) {
        if self.items.is_empty() {
            return;
        }
        let limit = self.items.partition_point(|&(start, _, _)| start <= line);
        if limit == 0 {
            return;
        }
        self.visit_containing(0, 0, self.items.len(), limit, line, &mut visit);
    }
}

struct PySymbolIndex<'a> {
    symbols: &'a [crate::model::Symbol],
    class_spans: PyLineSpanTree,
    first_non_class_parent_by_name: HashMap<&'a str, &'a str>,
    callable_spans: PyLineSpanTree,
    nested_by_parent_and_name: HashMap<(&'a str, &'a str), usize>,
    params_by_parent_and_name: HashSet<(&'a str, &'a str)>,
    nested_names_elsewhere: HashSet<&'a str>,
}

fn build_py_symbol_index<'a>(
    symbols: &'a [crate::model::Symbol],
    own_mod: &str,
) -> PySymbolIndex<'a> {
    let mut class_items = Vec::new();
    let mut callable_items = Vec::new();
    let mut first_non_class_parent_by_name: HashMap<&'a str, &'a str> = HashMap::new();
    let mut nested_by_parent_and_name: HashMap<(&'a str, &'a str), usize> = HashMap::new();
    let mut params_by_parent_and_name: HashSet<(&'a str, &'a str)> = HashSet::new();
    let mut nested_names_elsewhere: HashSet<&'a str> = HashSet::new();

    for (idx, sym) in symbols.iter().enumerate() {
        let start = sym.range.start.line;
        let end = sym.range.end.line;
        if sym.symbol_type == SymbolType::Class {
            class_items.push((start, end, idx));
        } else if let Some(tail) = sym
            .parent_symbol
            .as_deref()
            .and_then(|p| p.rsplit('.').next())
            .filter(|&p| p != own_mod)
        {
            first_non_class_parent_by_name
                .entry(sym.name.as_str())
                .or_insert(tail);
        }
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor
        ) && start > 0
        {
            callable_items.push((start, end, idx));
        }
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Class
        ) && let Some(parent) = sym.parent_symbol.as_deref()
        {
            nested_by_parent_and_name
                .entry((parent, sym.name.as_str()))
                .or_insert(idx);
            if parent.contains('.') {
                nested_names_elsewhere.insert(sym.name.as_str());
            }
        }
        if sym.symbol_type == SymbolType::Parameter
            && let Some(parent) = sym.parent_symbol.as_deref()
        {
            params_by_parent_and_name.insert((parent, sym.name.as_str()));
        }
    }

    PySymbolIndex {
        symbols,
        class_spans: PyLineSpanTree::build(class_items),
        first_non_class_parent_by_name,
        callable_spans: PyLineSpanTree::build(callable_items),
        nested_by_parent_and_name,
        params_by_parent_and_name,
        nested_names_elsewhere,
    }
}

fn find_enclosing_py_class<'a>(rel: &Relationship, index: &PySymbolIndex<'a>) -> Option<&'a str> {
    if let Some(line) = rel.source_range.map(|r| r.start.line) {
        let mut best: Option<(u32, usize)> = None;
        index.class_spans.for_each_containing(line, |span, idx| {
            if best.is_none_or(|(b_span, b_idx)| (span, idx) < (b_span, b_idx)) {
                best = Some((span, idx));
            }
        });
        if let Some((_, idx)) = best {
            return Some(index.symbols[idx].name.as_str());
        }
    }
    index
        .first_non_class_parent_by_name
        .get(rel.source_symbol.as_str())
        .copied()
}

fn enhance_nested_or_local_python_call(
    relationship: &mut Relationship,
    target: &str,
    index: &PySymbolIndex<'_>,
    local_syms: &HashSet<String>,
    resolved_imports: &HashMap<String, ResolvedImport>,
) -> bool {
    if !matches!(
        relationship.relationship_type,
        RelationshipType::Calls | RelationshipType::Creates
    ) {
        return false;
    }
    let Some(call_line) = relationship.source_range.map(|r| r.start.line) else {
        return false;
    };
    let mut enclosing: Vec<(u32, usize)> = Vec::new();
    index
        .callable_spans
        .for_each_containing(call_line, |span, idx| {
            enclosing.push((span, idx));
        });
    enclosing.sort_unstable();

    for &(_, enc_idx) in &enclosing {
        let enc = &index.symbols[enc_idx];
        let enc_full = enc.full_name.as_deref().unwrap_or("");
        let hit_full = index
            .nested_by_parent_and_name
            .get(&(enc_full, target))
            .copied();
        let hit_name = index
            .nested_by_parent_and_name
            .get(&(enc.name.as_str(), target))
            .copied();
        let nested_idx = match (hit_full, hit_name) {
            (Some(a), Some(b)) => Some(a.min(b)),
            (a, b) => a.or(b),
        };
        if let Some(idx) = nested_idx {
            if let Some(fq) = index.symbols[idx]
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
            {
                fq.clone_into(&mut relationship.target_symbol);
            }
            return true;
        }
    }

    if local_syms.contains(target) || resolved_imports.contains_key(target) {
        return false;
    }
    let shadowed_by_param = enclosing.iter().any(|&(_, enc_idx)| {
        let enc = &index.symbols[enc_idx];
        let enc_full = enc.full_name.as_deref().unwrap_or("");
        index
            .params_by_parent_and_name
            .contains(&(enc_full, target))
            || index
                .params_by_parent_and_name
                .contains(&(enc.name.as_str(), target))
    });
    let nested_elsewhere = index.nested_names_elsewhere.contains(target);
    if shadowed_by_param || nested_elsewhere {
        relationship.target_symbol = format!("<local>.{target}");
        return true;
    }
    false
}

/// `_enhance_cross_file_relationships` / `_enhance_relationship`.
///
/// Python quirks kept for `ParseOptions::default()`: inheritance resolves only a base that is
/// also an imported name, and gets a `target_file` even when that is this file; a call or
/// reference whose target is a class of THIS file is never tried as a function; `creates` is
/// never resolved. Under `enhanced_graph`, enforces package-scoped import/module resolution,
/// prod->test blocking, `self`/`cls`/`super` method qualification, nested scope qualification,
/// and dynamic receiver isolation.
#[allow(clippy::too_many_lines, reason = "cross-file python call resolution")]
fn enhance(
    files: &[String],
    index: usize,
    result: &mut ParseResult,
    registries: &Registries,
    resolved_imports: &HashMap<String, ResolvedImport>,
    enhanced_graph: bool,
) {
    let imports = imports_map(&result.relationships);
    let source_file = &files[index];
    let src_is_test = crate::linkers::tests::is_test_path(source_file);
    let own_mod = extract::stem(source_file);
    let local_syms: HashSet<String> = if enhanced_graph {
        result
            .symbols
            .iter()
            .filter(|s| {
                matches!(s.symbol_type, SymbolType::Class | SymbolType::Function)
                    && s.parent_symbol
                        .as_deref()
                        .is_none_or(|p| p.is_empty() || p == own_mod)
            })
            .map(|s| s.name.clone())
            .collect()
    } else {
        HashSet::new()
    };
    let same_file_bases: HashMap<String, Vec<String>> = if enhanced_graph {
        let mut bases: HashMap<String, Vec<String>> = HashMap::new();
        for r in &result.relationships {
            if r.relationship_type == RelationshipType::Inheritance {
                let sub = r
                    .source_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&r.source_symbol)
                    .to_owned();
                let sup = r
                    .target_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&r.target_symbol)
                    .to_owned();
                bases.entry(sub).or_default().push(sup);
            }
        }
        bases
    } else {
        HashMap::new()
    };
    let sym_index = enhanced_graph.then(|| build_py_symbol_index(&result.symbols, &own_mod));

    for relationship in &mut result.relationships {
        let target = relationship.target_symbol.clone();
        match relationship.relationship_type {
            RelationshipType::Inheritance => {
                if enhanced_graph {
                    if let Some(binding) = resolved_imports.get(target.as_str())
                        && let Some(&file) = binding.origin_files.iter().find(|&&fidx| {
                            (src_is_test || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&binding.orig_name)
                        })
                    {
                        relationship.target_file = Some(files[file].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                        if let Some(import_path) = imports.get(target.as_str()) {
                            relationship.annotations.insert(
                                "import_path".to_owned(),
                                Value::String(import_path.clone()),
                            );
                        }
                    }
                } else if let (Some(import_path), Some(&file)) = (
                    imports.get(target.as_str()),
                    registries.classes.get(target.as_str()),
                ) {
                    relationship.target_file = Some(files[file].clone());
                    relationship
                        .annotations
                        .insert("cross_file".to_owned(), Value::Bool(true));
                    relationship
                        .annotations
                        .insert("import_path".to_owned(), Value::String(import_path.clone()));
                }
            }
            RelationshipType::Calls | RelationshipType::References | RelationshipType::Creates => {
                if !enhanced_graph && relationship.relationship_type == RelationshipType::Creates {
                    continue;
                }
                if enhanced_graph {
                    if relationship
                        .annotations
                        .get("local")
                        .and_then(Value::as_bool)
                        == Some(true)
                    {
                        relationship.target_file = None;
                        continue;
                    }
                    let recv = relationship
                        .annotations
                        .get("receiver")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_owned();
                    let recv_name = relationship
                        .annotations
                        .get("receiver_name")
                        .and_then(Value::as_str)
                        .map(str::to_owned);
                    let recv_path = relationship
                        .annotations
                        .get("receiver_path")
                        .and_then(Value::as_str)
                        .map(str::to_owned);

                    // 1. Handle `self.m()` / `cls.m()` / `super().m()`.
                    if matches!(recv.as_str(), "self" | "cls" | "super") && !target.contains('.') {
                        if let Some(idx) = sym_index.as_ref()
                            && let Some(cls) = find_enclosing_py_class(relationship, idx)
                        {
                            let mut qualified = None;
                            if recv != "super"
                                && let Some(fq) = registries.file_class_methods[index]
                                    .get(&(cls.to_owned(), target.clone()))
                            {
                                qualified = Some((index, fq.clone()));
                            }
                            if qualified.is_none()
                                && let Some(bases) = same_file_bases.get(cls)
                            {
                                for base in bases {
                                    if let Some(fq) = registries.file_class_methods[index]
                                        .get(&(base.clone(), target.clone()))
                                    {
                                        qualified = Some((index, fq.clone()));
                                        break;
                                    }
                                    if let Some(binding) = resolved_imports.get(base.as_str())
                                        && let Some((b_file, fq)) =
                                            binding.origin_files.iter().find_map(|&fidx| {
                                                (src_is_test
                                                    || !crate::linkers::tests::is_test_path(
                                                        &files[fidx],
                                                    ))
                                                .then(|| {
                                                    registries.file_class_methods[fidx]
                                                        .get(&(
                                                            binding.orig_name.clone(),
                                                            target.clone(),
                                                        ))
                                                        .map(|fq| (fidx, fq.clone()))
                                                })
                                                .flatten()
                                            })
                                    {
                                        qualified = Some((b_file, fq));
                                        break;
                                    }
                                }
                            }
                            if let Some((fidx, fq)) = qualified {
                                relationship.target_symbol = fq;
                                if fidx != index {
                                    relationship.target_file = Some(files[fidx].clone());
                                    relationship
                                        .annotations
                                        .insert("cross_file".to_owned(), Value::Bool(true));
                                }
                                continue;
                            }
                        }
                        if matches!(
                            relationship.relationship_type,
                            RelationshipType::Calls | RelationshipType::Creates
                        ) {
                            relationship.target_symbol = format!("{recv}.{target}");
                        }
                        continue;
                    }

                    // 2. Imported module alias / dotted module receiver or same-file Class static call.
                    if recv == "name"
                        && !target.contains('.')
                        && let Some(rname) = recv_name.as_deref()
                    {
                        if let Some(binding) = resolved_imports.get(rname) {
                            if let Some(&fidx) = binding.module_files.iter().find(|&&fidx| {
                                fidx != index
                                    && (src_is_test
                                        || !crate::linkers::tests::is_test_path(&files[fidx]))
                                    && registries.file_defs[fidx].contains(&target)
                            }) {
                                relationship.target_file = Some(files[fidx].clone());
                                relationship
                                    .annotations
                                    .insert("cross_file".to_owned(), Value::Bool(true));
                                continue;
                            }
                            if let Some((cidx, fq)) =
                                binding.origin_files.iter().find_map(|&fidx| {
                                    (fidx != index
                                        && (src_is_test
                                            || !crate::linkers::tests::is_test_path(&files[fidx])))
                                    .then(|| {
                                        registries.file_class_methods[fidx]
                                            .get(&(binding.orig_name.clone(), target.clone()))
                                            .map(|fq| (fidx, fq))
                                    })
                                    .flatten()
                                })
                            {
                                relationship.target_symbol.clone_from(fq);
                                relationship.target_file = Some(files[cidx].clone());
                                relationship
                                    .annotations
                                    .insert("cross_file".to_owned(), Value::Bool(true));
                                continue;
                            }
                            // Imported external/unresolved name: never bleed into another package.
                            if matches!(
                                relationship.relationship_type,
                                RelationshipType::Calls | RelationshipType::Creates
                            ) {
                                relationship.target_symbol = format!("{rname}.{target}");
                            }
                            continue;
                        }
                        // Same-file class static method (`MyClass.create()`).
                        if let Some(fq) = registries.file_class_methods[index]
                            .get(&(rname.to_owned(), target.clone()))
                        {
                            relationship.target_symbol.clone_from(fq);
                            continue;
                        }
                    }

                    // Dotted module import path (`runtime_pkg.core.tools.env.get_var()`).
                    if recv == "attribute"
                        && !target.contains('.')
                        && let Some(rpath) = recv_path.as_deref()
                        && let Some(head) = rpath.split('.').next()
                        && resolved_imports.contains_key(head)
                        && let Some(fidxs) = registries.abs_mod_to_files.get(rpath)
                        && let Some(&fidx) = fidxs.iter().find(|&&fidx| {
                            fidx != index
                                && (src_is_test
                                    || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&target)
                        })
                    {
                        relationship.target_file = Some(files[fidx].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                        continue;
                    }

                    // 3. Isolate unresolved dynamic receiver calls (`row.get()`, `self._rows.get()`, `make().run()`).
                    if !target.contains('.')
                        && !matches!(recv.as_str(), "" | "none" | "self" | "cls" | "super")
                    {
                        let prefix = recv_name
                            .as_deref()
                            .or(recv_path.as_deref())
                            .unwrap_or("<expr>");
                        relationship.target_symbol = format!("{prefix}.{target}");
                        continue;
                    }

                    // 4. Same-file nested function qualification and sibling-nested/param isolation.
                    if !target.contains('.')
                        && let Some(idx) = sym_index.as_ref()
                        && enhance_nested_or_local_python_call(
                            relationship,
                            &target,
                            idx,
                            &local_syms,
                            resolved_imports,
                        )
                    {
                        continue;
                    }

                    // 5. Bare local symbol defined in this file stays local unless shadowed by import alias.
                    if local_syms.contains(target.as_str())
                        && !resolved_imports.contains_key(target.as_str())
                    {
                        continue;
                    }

                    // 6. Direct imported callable (`helper()` / `TaskNode()`): ONLY via exact imported binding.
                    if let Some(binding) = resolved_imports.get(target.as_str())
                        && let Some(&file) = binding.origin_files.iter().find(|&&fidx| {
                            fidx != index
                                && (src_is_test
                                    || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&binding.orig_name)
                        })
                    {
                        if binding.orig_name != target {
                            binding
                                .orig_name
                                .clone_into(&mut relationship.target_symbol);
                        }
                        relationship.target_file = Some(files[file].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                    }
                    continue;
                }

                let file = if let Some(&file) = registries.classes.get(target.as_str()) {
                    Some(file)
                } else if relationship.relationship_type != RelationshipType::Creates {
                    registries.functions.get(target.as_str()).copied()
                } else {
                    None
                };
                if let Some(file) = file
                    && &files[file] != source_file
                {
                    relationship.target_file = Some(files[file].clone());
                    relationship
                        .annotations
                        .insert("cross_file".to_owned(), Value::Bool(true));
                }
            }
            _ => {}
        }
    }
}

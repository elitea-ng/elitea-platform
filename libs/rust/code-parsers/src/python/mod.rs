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
    mod_to_files: HashMap<String, Vec<usize>>,
    file_defs: Vec<HashSet<String>>,
    file_class_methods: Vec<HashMap<(String, String), String>>,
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

/// Passes 2 and 3 over per-file results in `files`' order.
/// With [`ParseOptions::call_receivers`] (or `enhanced_graph`), each file's
/// receiver/assignment facts ([`facts`]) are added before cross-file enhancement.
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
    for (index, path) in files.iter().enumerate() {
        let stem = extract::stem(path);
        push_mod_file(&mut registries.mod_to_files, &stem, index);
        let no_ext = path.rsplit_once('.').map_or(path.as_str(), |(h, _)| h);
        let dotted = no_ext.replace('/', ".");
        let parts: Vec<&str> = dotted.split('.').collect();
        for start in 0..parts.len() {
            push_mod_file(
                &mut registries.mod_to_files,
                &parts[start..].join("."),
                index,
            );
        }
        if let Some(pkg) = dotted.strip_suffix(".__init__") {
            let pkg_parts: Vec<&str> = pkg.split('.').collect();
            for start in 0..pkg_parts.len() {
                push_mod_file(
                    &mut registries.mod_to_files,
                    &pkg_parts[start..].join("."),
                    index,
                );
            }
        }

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
    let global_classes: HashSet<String> = registries.classes.keys().cloned().collect();
    parsed.par_iter_mut().enumerate().for_each(|(index, file)| {
        if file.result.symbols.is_empty() {
            return;
        }
        let Some(module) = file.module.take() else {
            return;
        };
        reextract(&files[index], &module, &mut file.result, &global_classes);
        if options.call_receivers || options.enhanced_graph {
            facts::add(&module, &mut file.result);
        }
        if options.enhanced_graph {
            extend_decorated_symbol_ranges(&module, &mut file.result.symbols);
        }
        enhance(
            files,
            index,
            &module,
            &mut file.result,
            &registries,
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

#[derive(Clone)]
struct ImportAlias {
    mod_candidates: Vec<String>,
    orig_name: String,
}

fn collect_import_aliases(module: &[ast::Stmt]) -> HashMap<String, ImportAlias> {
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
                    let last = alias
                        .name
                        .rsplit('.')
                        .next()
                        .unwrap_or(&alias.name)
                        .to_owned();
                    let mut cands = vec![alias.name.clone()];
                    if last != alias.name {
                        cands.push(last);
                    }
                    out.insert(
                        local,
                        ImportAlias {
                            mod_candidates: cands,
                            orig_name: alias.name.clone(),
                        },
                    );
                }
            }
            ast::StmtKind::ImportFrom {
                module: mod_name,
                names,
            } => {
                let base_mod = mod_name.as_deref().unwrap_or("");
                for alias in names {
                    if alias.name == "*" {
                        continue;
                    }
                    let local = alias.asname.clone().unwrap_or_else(|| alias.name.clone());
                    let mut cands = Vec::new();
                    if base_mod.is_empty() {
                        cands.push(alias.name.clone());
                    } else {
                        cands.push(format!("{base_mod}.{}", alias.name));
                        cands.push(alias.name.clone());
                        cands.push(base_mod.to_owned());
                        if let Some(last) = base_mod.rsplit('.').next()
                            && last != base_mod
                        {
                            cands.push(last.to_owned());
                        }
                    }
                    out.insert(
                        local,
                        ImportAlias {
                            mod_candidates: cands,
                            orig_name: alias.name.clone(),
                        },
                    );
                }
            }
            _ => {}
        }
    });
    out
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

fn find_enclosing_py_class<'a>(
    rel: &Relationship,
    symbols: &'a [crate::model::Symbol],
    own_mod: &str,
) -> Option<&'a str> {
    if let Some(line) = rel.source_range.map(|r| r.start.line) {
        let mut best: Option<(u32, &'a str)> = None;
        for sym in symbols {
            if sym.symbol_type == SymbolType::Class
                && sym.range.start.line <= line
                && line <= sym.range.end.line
            {
                let span = sym.range.end.line.saturating_sub(sym.range.start.line);
                if best.is_none_or(|(b, _)| span < b) {
                    best = Some((span, sym.name.as_str()));
                }
            }
        }
        if let Some((_, cls)) = best {
            return Some(cls);
        }
    }
    symbols.iter().find_map(|s| {
        if s.name == rel.source_symbol && s.symbol_type != SymbolType::Class {
            s.parent_symbol
                .as_deref()
                .and_then(|p| p.rsplit('.').next())
                .filter(|&p| p != own_mod)
        } else {
            None
        }
    })
}

/// `_enhance_cross_file_relationships` / `_enhance_relationship`.
///
/// Python quirks kept for `ParseOptions::default()`: inheritance resolves only a base that is
/// also an imported name, and gets a `target_file` even when that is this file; a call or
/// reference whose target is a class of THIS file is never tried as a function; `creates` is
/// never resolved. Under `enhanced_graph`, enforces prod->test blocking, import/module receiver
/// resolution, `self`/`cls`/`super` method qualification, and dynamic receiver isolation.
#[allow(clippy::too_many_lines, reason = "cross-file python call resolution")]
fn enhance(
    files: &[String],
    index: usize,
    module: &[ast::Stmt],
    result: &mut ParseResult,
    registries: &Registries,
    enhanced_graph: bool,
) {
    let imports = imports_map(&result.relationships);
    let import_aliases = if enhanced_graph {
        collect_import_aliases(module)
    } else {
        HashMap::new()
    };
    let source_file = &files[index];
    let src_is_test = crate::linkers::tests::is_test_path(source_file);
    let own_mod = extract::stem(source_file);
    let local_syms: HashSet<String> = if enhanced_graph {
        result
            .symbols
            .iter()
            .filter(|s| {
                matches!(s.symbol_type, SymbolType::Class | SymbolType::Function)
                    && s.parent_symbol.as_deref().is_some_and(|p| !p.contains('.'))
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
    let symbol_snapshot = if enhanced_graph {
        result.symbols.clone()
    } else {
        Vec::new()
    };

    for relationship in &mut result.relationships {
        let target = relationship.target_symbol.clone();
        match relationship.relationship_type {
            RelationshipType::Inheritance => {
                if let (Some(import_path), Some(&file)) = (
                    imports.get(target.as_str()),
                    registries.classes.get(target.as_str()),
                ) && (!enhanced_graph
                    || src_is_test
                    || !crate::linkers::tests::is_test_path(&files[file]))
                {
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
                        if let Some(cls) =
                            find_enclosing_py_class(relationship, &symbol_snapshot, &own_mod)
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
                                    if let Some(&b_file) = (if src_is_test {
                                        registries.classes.get(base)
                                    } else {
                                        registries.prod_classes.get(base)
                                    }) && imports.contains_key(base)
                                        && let Some(fq) = registries.file_class_methods[b_file]
                                            .get(&(base.clone(), target.clone()))
                                    {
                                        qualified = Some((b_file, fq.clone()));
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

                    // 2. Imported module alias receiver (`cs.diff()` -> `changeset.py :: diff`) or static Class call.
                    if recv == "name"
                        && !target.contains('.')
                        && let Some(rname) = recv_name.as_deref()
                    {
                        if let Some(binding) = import_aliases.get(rname) {
                            let mut hit_file: Option<usize> = None;
                            'cand: for cand in &binding.mod_candidates {
                                if let Some(fidxs) = registries.mod_to_files.get(cand) {
                                    for &fidx in fidxs {
                                        if fidx == index
                                            || (!src_is_test
                                                && crate::linkers::tests::is_test_path(
                                                    &files[fidx],
                                                ))
                                        {
                                            continue;
                                        }
                                        if registries.file_defs[fidx].contains(&target) {
                                            hit_file = Some(fidx);
                                            break 'cand;
                                        }
                                    }
                                }
                            }
                            if let Some(fidx) = hit_file {
                                relationship.target_file = Some(files[fidx].clone());
                                relationship
                                    .annotations
                                    .insert("cross_file".to_owned(), Value::Bool(true));
                                continue;
                            }
                        }
                        // Same-file or imported class static method (`MyClass.create()`).
                        if let Some(fq) = registries.file_class_methods[index]
                            .get(&(rname.to_owned(), target.clone()))
                        {
                            relationship.target_symbol.clone_from(fq);
                            continue;
                        }
                        if let Some(&cidx) = (if src_is_test {
                            registries.classes.get(rname)
                        } else {
                            registries.prod_classes.get(rname)
                        }) && imports.contains_key(rname)
                            && cidx != index
                            && let Some(fq) = registries.file_class_methods[cidx]
                                .get(&(rname.to_owned(), target.clone()))
                        {
                            relationship.target_symbol.clone_from(fq);
                            relationship.target_file = Some(files[cidx].clone());
                            relationship
                                .annotations
                                .insert("cross_file".to_owned(), Value::Bool(true));
                            continue;
                        }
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

                    // 4. Bare local symbol defined in this file stays local unless shadowed by import alias.
                    if local_syms.contains(target.as_str())
                        && !imports.contains_key(target.as_str())
                        && !import_aliases.contains_key(target.as_str())
                    {
                        continue;
                    }
                }

                let lookup_name = if enhanced_graph {
                    import_aliases
                        .get(target.as_str())
                        .map_or(target.as_str(), |a| a.orig_name.as_str())
                } else {
                    target.as_str()
                };
                let (cls_reg, fn_reg) = if enhanced_graph && !src_is_test {
                    (&registries.prod_classes, &registries.prod_functions)
                } else {
                    (&registries.classes, &registries.functions)
                };
                let file = if let Some(&file) = cls_reg.get(lookup_name) {
                    Some(file)
                } else if relationship.relationship_type != RelationshipType::Creates {
                    fn_reg.get(lookup_name).copied()
                } else {
                    None
                };
                if let Some(file) = file
                    && &files[file] != source_file
                    && (!enhanced_graph
                        || imports.contains_key(target.as_str())
                        || import_aliases.contains_key(target.as_str()))
                {
                    if lookup_name != target {
                        lookup_name.clone_into(&mut relationship.target_symbol);
                    }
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

//! The Go parser: the Python `GoVisitorParser` (`go_visitor_parser.py`).
//!
//! Two passes, as Python's `parse_multiple_files`:
//!
//! 1. every file alone (`visitor`), in parallel;
//! 2. cross-file linking over the results in the caller's sorted order:
//!    the type, function, method and interface registries, then `defines`
//!    edges for methods declared away from their type, implicit interface
//!    `implementation` edges, and `target_file` for calls into another file.
//!
//! The registries are keyed by the bare name (no package), so two packages
//! that define `Config` share one entry and the LAST file in sorted order
//! wins — the Python behaviour, kept because the graph gate compares with it.
//!
//! Python's Go parser does not call `BaseParser.validate_result`, so neither
//! does this one: duplicate and orphaned relationships are kept.

mod gomod;
mod visitor;

#[cfg(test)]
mod tests;

use super::input::Sources;
use super::limits;
use super::model::{ParseResult, Range, Relationship, RelationshipType, SymbolType};
use super::{LanguageParser, ParseOptions};
use indexmap::IndexMap;
use rayon::prelude::*;
use serde_json::{Map, Value};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};

/// `GO_BUILTIN_TYPES`: never relationship targets.
pub(crate) const BUILTIN_TYPES: &[&str] = &[
    "int",
    "int8",
    "int16",
    "int32",
    "int64",
    "uint",
    "uint8",
    "uint16",
    "uint32",
    "uint64",
    "uintptr",
    "float32",
    "float64",
    "complex64",
    "complex128",
    "string",
    "byte",
    "rune",
    "bool",
    "error",
    "any",
    "comparable",
];

/// `GO_BUILTIN_FUNCTIONS`: never call targets, also as the last segment of a
/// selector (`x.append(…)` is dropped too).
pub(crate) const BUILTIN_FUNCTIONS: &[&str] = &[
    "make", "new", "len", "cap", "append", "copy", "delete", "close", "panic", "recover", "print",
    "println", "complex", "real", "imag", "clear", "min", "max",
];

/// The Go [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct GoParser;

impl LanguageParser for GoParser {
    fn language(&self) -> &'static str {
        "go"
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
        parse_with_inner(files, sources, options, None)
    }
}

fn parse_with_inner(
    files: &[String],
    sources: Sources<'_>,
    options: ParseOptions,
    pkg_steps: Option<&mut usize>,
) -> BTreeMap<String, ParseResult> {
    let parsed_files: Vec<visitor::ParsedGoFile> = files
        .par_iter()
        .map(|path| match read_python_text(path, sources) {
            Ok(source) => limits::with_output_budget(|| {
                visitor::parse_source_with_facts(path, &source, options.enhanced_graph)
            })
            .unwrap_or_else(|error| visitor::ParsedGoFile {
                result: visitor::failed(path, error),
                package_name: None,
                build_ignored: is_go_ignored_filename(path),
                func_returns: HashMap::new(),
                method_returns: HashMap::new(),
                struct_fields: HashMap::new(),
                fn_sig_types: HashMap::new(),
            }),
            Err(error) => visitor::ParsedGoFile {
                result: visitor::failed(path, error),
                package_name: None,
                build_ignored: is_go_ignored_filename(path),
                func_returns: HashMap::new(),
                method_returns: HashMap::new(),
                struct_fields: HashMap::new(),
                fn_sig_types: HashMap::new(),
            },
        })
        .collect();
    let mut results: Vec<ParseResult> = Vec::with_capacity(parsed_files.len());
    let mut package_names: Vec<Option<String>> = Vec::with_capacity(parsed_files.len());
    let mut build_ignored: Vec<bool> = Vec::with_capacity(parsed_files.len());
    let mut ast_func_returns: Vec<HashMap<String, String>> = Vec::with_capacity(parsed_files.len());
    let mut ast_method_returns: Vec<HashMap<(String, String), String>> =
        Vec::with_capacity(parsed_files.len());
    let mut ast_struct_fields: Vec<HashMap<(String, String), String>> =
        Vec::with_capacity(parsed_files.len());
    let mut ast_fn_sig_types: Vec<HashMap<String, Vec<String>>> =
        Vec::with_capacity(parsed_files.len());
    for pf in parsed_files {
        results.push(pf.result);
        package_names.push(pf.package_name);
        build_ignored.push(pf.build_ignored);
        ast_func_returns.push(pf.func_returns);
        ast_method_returns.push(pf.method_returns);
        ast_struct_fields.push(pf.struct_fields);
        ast_fn_sig_types.push(pf.fn_sig_types);
    }
    if options.enhanced_graph {
        let mut ignored_steps = 0usize;
        let steps_ref = pkg_steps.unwrap_or(&mut ignored_steps);
        link_enhanced(
            files,
            sources,
            &mut results,
            &package_names,
            &build_ignored,
            &ast_func_returns,
            &ast_method_returns,
            &ast_struct_fields,
            &ast_fn_sig_types,
            steps_ref,
        );
        return files.iter().cloned().zip(results).collect();
    }
    let registries = Registries::build(&results);
    link_methods_cross_file(files, &mut results, &registries);
    detect_implicit_interfaces(files, &mut results, &registries);
    resolve_cross_file_calls(files, &mut results, &registries);
    files.iter().cloned().zip(results).collect()
}

#[cfg(test)]
pub(super) fn parse_with_pkg_steps(
    files: &[String],
    sources: Sources<'_>,
) -> (BTreeMap<String, ParseResult>, usize) {
    let mut pkg_steps = 0usize;
    let res = parse_with_inner(files, sources, ParseOptions::ekg_v2(), Some(&mut pkg_steps));
    (res, pkg_steps)
}

/// Read a file as Python's `open(path, encoding='utf-8', errors='replace')`
/// does: invalid bytes become U+FFFD and universal newlines turn `\r\n` and
/// a lone `\r` into `\n` — which moves byte columns, so it matters here.
pub(crate) fn read_python_text(path: &str, sources: Sources<'_>) -> Result<String, String> {
    let bytes = sources.read(path).map_err(|error| match error.kind() {
        std::io::ErrorKind::NotFound => format!("File not found: {path}"),
        _ => error.to_string(),
    })?;
    let text = String::from_utf8_lossy(&bytes);
    if text.contains('\r') {
        Ok(text.replace("\r\n", "\n").replace('\r', "\n"))
    } else {
        Ok(text.into_owned())
    }
}

/// Pass 2 helper over per-file results in `files`' order (`ParseOptions::default()` tests).
#[cfg(test)]
pub(crate) fn link(
    files: &[String],
    mut results: Vec<ParseResult>,
    _options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let registries = Registries::build(&results);
    link_methods_cross_file(files, &mut results, &registries);
    detect_implicit_interfaces(files, &mut results, &registries);
    resolve_cross_file_calls(files, &mut results, &registries);
    files.iter().cloned().zip(results).collect()
}

/// The `_global_*` registries. Values are indexes into the file list.
#[derive(Default)]
struct Registries {
    /// Struct, interface, enum group and type alias name → file.
    types: HashMap<String, usize>,
    functions: HashMap<String, usize>,
    /// Receiver (or interface) name → method name → file, in first-seen
    /// order, as Python's dict.
    methods: IndexMap<String, IndexMap<String, usize>>,
    /// Interface name → its abstract method names, in first-seen order.
    interface_methods: IndexMap<String, BTreeSet<String>>,
}

impl Registries {
    fn build(results: &[ParseResult]) -> Self {
        let mut registries = Self::default();
        for (index, result) in results.iter().enumerate() {
            // Abstract methods per interface in this file.
            let mut abstract_methods: HashMap<&str, BTreeSet<String>> = HashMap::new();
            for symbol in &result.symbols {
                if symbol.symbol_type == SymbolType::Method
                    && symbol.metadata.get("is_abstract").is_some_and(truthy)
                    && let Some(parent) = symbol.parent_symbol.as_deref()
                {
                    abstract_methods
                        .entry(parent)
                        .or_default()
                        .insert(symbol.name.clone());
                }
            }
            for symbol in &result.symbols {
                match symbol.symbol_type {
                    SymbolType::Struct
                    | SymbolType::Interface
                    | SymbolType::Enum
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
                if symbol.symbol_type == SymbolType::Interface
                    && let Some(methods) = abstract_methods.get(symbol.name.as_str())
                {
                    registries
                        .interface_methods
                        .insert(symbol.name.clone(), methods.clone());
                }
            }
        }
        registries
    }
}

/// Python truthiness for the JSON values metadata holds.
fn truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(b) => *b,
        Value::Number(n) => n.as_f64().is_some_and(|f| f != 0.0),
        Value::String(s) => !s.is_empty(),
        Value::Array(a) => !a.is_empty(),
        Value::Object(o) => !o.is_empty(),
    }
}

/// `_link_methods_to_structs_cross_file`: a `defines` edge, stored with the
/// METHOD's file but with `source_file` the TYPE's file, for every method
/// whose type the registry places in another file. Interface methods count
/// too (their parent is the interface), which only matters when another
/// file defines a type of the same name.
fn link_methods_cross_file(files: &[String], results: &mut [ParseResult], registries: &Registries) {
    for (index, result) in results.iter_mut().enumerate() {
        let mut added = Vec::new();
        for symbol in &result.symbols {
            if symbol.symbol_type != SymbolType::Method {
                continue;
            }
            let Some(receiver) = symbol.parent_symbol.as_ref().filter(|p| !p.is_empty()) else {
                continue;
            };
            let Some(&type_file) = registries.types.get(receiver) else {
                continue;
            };
            if type_file == index {
                continue;
            }
            let mut relationship = Relationship::new(
                receiver.clone(),
                format!("{receiver}.{}", symbol.name),
                RelationshipType::Defines,
                files[type_file].clone(),
            );
            relationship.target_file = Some(files[index].clone());
            relationship.source_range = Some(symbol.range);
            let mut annotations = Map::new();
            annotations.insert("member_type".to_owned(), Value::String("method".to_owned()));
            annotations.insert("cross_file".to_owned(), Value::Bool(true));
            annotations.insert(
                "is_pointer_receiver".to_owned(),
                symbol
                    .metadata
                    .get("is_pointer_receiver")
                    .cloned()
                    .unwrap_or(Value::Bool(false)),
            );
            relationship.annotations = annotations;
            added.push(relationship);
        }
        result.relationships.extend(added);
    }
}

/// `_detect_implicit_interfaces`: a type whose method set contains every
/// EXPORTED method of an interface implements it — one type-level edge and
/// one edge per shared method, all at `1:0` with confidence 0.9, stored in
/// the type's file. The "types" include interfaces (their abstract methods
/// are in the method registry), so an interface whose methods cover another
/// interface's "implements" it as well.
fn detect_implicit_interfaces(
    files: &[String],
    results: &mut [ParseResult],
    registries: &Registries,
) {
    for (iface_name, iface_methods) in &registries.interface_methods {
        let exported: Vec<&String> = iface_methods
            .iter()
            .filter(|m| visitor::visibility(m) == "public")
            .collect();
        if exported.is_empty() {
            continue;
        }
        let iface_file = registries.types.get(iface_name).map(|&i| files[i].clone());
        for (type_name, methods) in &registries.methods {
            if type_name == iface_name || !exported.iter().all(|m| methods.contains_key(*m)) {
                continue;
            }
            let Some(&type_file) = registries.types.get(type_name) else {
                continue;
            };
            let edge = |source: String, target: String, method_level: bool| {
                let mut relationship = Relationship::new(
                    source,
                    target,
                    RelationshipType::Implementation,
                    files[type_file].clone(),
                );
                relationship.target_file.clone_from(&iface_file);
                relationship.source_range = Some(Range::new(1, 0, 1, 0));
                relationship.confidence = 0.9;
                relationship
                    .annotations
                    .insert("implicit".to_owned(), Value::Bool(true));
                if method_level {
                    relationship
                        .annotations
                        .insert("method_level".to_owned(), Value::Bool(true));
                }
                relationship
            };
            let relationships = &mut results[type_file].relationships;
            relationships.push(edge(type_name.clone(), iface_name.clone(), false));
            for method in &exported {
                relationships.push(edge(
                    format!("{type_name}.{method}"),
                    format!("{iface_name}.{method}"),
                    true,
                ));
            }
        }
    }
}

/// `_resolve_cross_file_calls`: point a call's `target_file` at the file
/// that defines a bare function, or the method `Left.right` when `Left` is
/// a registered receiver name. Python quirk: `Left` is the receiver
/// EXPRESSION's text (`s.store.Get` splits as `s` / `store.Get`), so only
/// calls spelled with the type name itself resolve.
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
            let resolved = match relationship.target_symbol.split_once('.') {
                Some((left, right)) => registries
                    .methods
                    .get(left)
                    .and_then(|methods| methods.get(right)),
                None => registries.functions.get(&relationship.target_symbol),
            };
            if let Some(&file) = resolved {
                relationship.target_file = Some(files[file].clone());
            }
        }
    }
}

fn go_pkg_dir(path: &str) -> &str {
    path.rsplit_once('/').map_or("", |(d, _)| d)
}

pub(super) fn is_go_ignored_filename(path: &str) -> bool {
    let Some(name) = std::path::Path::new(path)
        .file_name()
        .and_then(|s| s.to_str())
    else {
        return false;
    };
    name.starts_with('_') || name.starts_with('.')
}

fn is_go_test_file(path: &str) -> bool {
    let Some(name) = std::path::Path::new(path)
        .file_name()
        .and_then(|s| s.to_str())
    else {
        return false;
    };
    !is_go_ignored_filename(path) && name.ends_with("_test.go")
}

fn is_external_test_pkg(pkg: &str) -> bool {
    pkg.strip_suffix("_test")
        .is_some_and(|prefix| !prefix.is_empty())
}

struct GoPkgIndex<'a> {
    by_dir: HashMap<&'a str, Vec<usize>>,
    steps: usize,
}

impl<'a> GoPkgIndex<'a> {
    fn new() -> Self {
        Self {
            by_dir: HashMap::new(),
            steps: 0,
        }
    }

    fn insert(&mut self, dir: &'a str, idx: usize) {
        self.steps += 1;
        self.by_dir.entry(dir).or_default().push(idx);
    }

    fn get(&mut self, dir: &str) -> Option<&Vec<usize>> {
        self.steps += 1;
        self.by_dir.get(dir)
    }

    fn len(&self) -> usize {
        self.by_dir.len()
    }

    fn iter(&self) -> impl Iterator<Item = (&'a str, &Vec<usize>)> {
        self.by_dir.iter().map(|(&dir, files)| (dir, files))
    }
}

#[allow(clippy::too_many_lines, clippy::too_many_arguments)]
fn link_enhanced(
    files: &[String],
    sources: Sources<'_>,
    results: &mut [ParseResult],
    package_names: &[Option<String>],
    build_ignored: &[bool],
    ast_func_returns: &[HashMap<String, String>],
    ast_method_returns: &[HashMap<(String, String), String>],
    ast_struct_fields: &[HashMap<(String, String), String>],
    ast_fn_sig_types: &[HashMap<String, Vec<String>>],
    pkg_steps: &mut usize,
) {
    let registries = Registries::build(results);
    let mut pkg_files = GoPkgIndex::new();
    let mut pkg_types: HashMap<(String, String), usize> = HashMap::new();
    let mut pkg_type_aliases: HashSet<(String, String)> = HashSet::new();
    let mut pkg_funcs: HashMap<(String, String), usize> = HashMap::new();
    let mut pkg_func_returns: HashMap<(String, String), String> = HashMap::new();
    let mut pkg_methods: HashMap<(String, String, String), usize> = HashMap::new();
    let mut pkg_method_returns: HashMap<(String, String, String), String> = HashMap::new();
    let mut struct_fields: HashMap<(String, String, String), String> = HashMap::new();
    let mut type_locations: HashMap<String, Vec<usize>> = HashMap::new();
    let mut func_locations: HashMap<String, Vec<usize>> = HashMap::new();
    let mut method_locations: HashMap<(String, String), Vec<usize>> = HashMap::new();

    for (idx, (path, result)) in files.iter().zip(results.iter()).enumerate() {
        let dir = go_pkg_dir(path);
        pkg_files.insert(dir, idx);
        for (fname, ret) in &ast_func_returns[idx] {
            pkg_func_returns.insert((dir.to_owned(), fname.clone()), ret.clone());
        }
        for ((recv, mname), ret) in &ast_method_returns[idx] {
            pkg_method_returns.insert((dir.to_owned(), recv.clone(), mname.clone()), ret.clone());
        }
        for ((owner, field), ft) in &ast_struct_fields[idx] {
            let short = ft.rsplit_once('.').map_or(ft.as_str(), |(_, r)| r);
            if !short.is_empty() && !BUILTIN_TYPES.contains(&short) {
                struct_fields.insert(
                    (dir.to_owned(), owner.clone(), field.clone()),
                    short.to_owned(),
                );
            }
        }
        for sym in &result.symbols {
            match sym.symbol_type {
                SymbolType::TypeAlias => {
                    pkg_types.insert((dir.to_owned(), sym.name.clone()), idx);
                    pkg_type_aliases.insert((dir.to_owned(), sym.name.clone()));
                    type_locations
                        .entry(sym.name.clone())
                        .or_default()
                        .push(idx);
                }
                SymbolType::Struct | SymbolType::Interface | SymbolType::Enum => {
                    pkg_types.insert((dir.to_owned(), sym.name.clone()), idx);
                    type_locations
                        .entry(sym.name.clone())
                        .or_default()
                        .push(idx);
                }
                SymbolType::Function => {
                    pkg_funcs.insert((dir.to_owned(), sym.name.clone()), idx);
                    func_locations
                        .entry(sym.name.clone())
                        .or_default()
                        .push(idx);
                }
                SymbolType::Method => {
                    if let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
                        pkg_methods
                            .insert((dir.to_owned(), parent.to_owned(), sym.name.clone()), idx);
                        method_locations
                            .entry((parent.to_owned(), sym.name.clone()))
                            .or_default()
                            .push(idx);
                    }
                }
                _ => {}
            }
        }
    }

    let mut pkg_expected_pkg: HashMap<&str, Option<&str>> = HashMap::with_capacity(pkg_files.len());
    for (dir, dir_files) in pkg_files.iter() {
        let mut found: Option<&str> = None;
        let mut ambiguous = false;
        for &f in dir_files {
            if build_ignored[f] || is_go_test_file(&files[f]) {
                continue;
            }
            if let Some(pkg) = package_names[f].as_deref().filter(|p| !p.is_empty()) {
                match found {
                    None => found = Some(pkg),
                    Some(prev) if prev == pkg => {}
                    Some(_) => {
                        ambiguous = true;
                        break;
                    }
                }
            }
        }
        pkg_expected_pkg.insert(dir, (!ambiguous).then_some(found).flatten());
    }

    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let is_test = is_go_test_file(path);
        if let Some(pkg) = package_names[idx].as_ref().filter(|p| !p.is_empty()) {
            result
                .metadata
                .insert("package_name".to_owned(), Value::String(pkg.clone()));
        }
        result
            .metadata
            .insert("build_ignored".to_owned(), Value::Bool(build_ignored[idx]));
        result
            .metadata
            .insert("is_test".to_owned(), Value::Bool(is_test));
        result.metadata.insert(
            "is_external_test".to_owned(),
            Value::Bool(
                is_test
                    && package_names[idx]
                        .as_deref()
                        .is_some_and(is_external_test_pkg),
            ),
        );
    }

    // Resolve `Imports` specifiers via `go.mod` module prefix & local `replace` directives
    let workspace = gomod::GoWorkspace::discover(files, sources);
    let mut file_imported_pkgs: Vec<std::collections::BTreeMap<String, String>> =
        vec![std::collections::BTreeMap::new(); files.len()];
    for (idx, result) in results.iter_mut().enumerate() {
        for rel in &mut result.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            rel.target_file = None;
            let imp_path = rel.target_symbol.clone();
            let res = workspace.resolve_import(idx, &imp_path);
            rel.annotations
                .insert("in_module".to_owned(), Value::Bool(res.in_module));
            if let Some(mod_path) = res.module_path {
                rel.annotations
                    .insert("module_path".to_owned(), Value::String(mod_path));
            }
            if let Some(mod_root) = res.module_root {
                rel.annotations
                    .insert("module_root".to_owned(), Value::String(mod_root));
            }
            if let Some(in_dir) = res.in_module_dir {
                rel.annotations
                    .insert("in_module_dir".to_owned(), Value::String(in_dir));
            }
            if res.replaced {
                rel.annotations
                    .insert("replaced".to_owned(), Value::Bool(true));
            }
            if let Some(dir) = res.resolved_dir
                && let Some(dir_files) = pkg_files.get(dir.as_str())
            {
                rel.annotations
                    .insert("resolved_dir".to_owned(), Value::String(dir.clone()));
                if let Some(Some(exp_pkg)) = pkg_expected_pkg.get(dir.as_str()) {
                    rel.annotations.insert(
                        "target_package".to_owned(),
                        Value::String((*exp_pkg).to_owned()),
                    );
                }
                let local = rel
                    .annotations
                    .get("alias")
                    .and_then(Value::as_str)
                    .filter(|a| !a.is_empty())
                    .map_or_else(
                        || {
                            imp_path
                                .rsplit_once('/')
                                .map_or_else(|| imp_path.clone(), |(_, r)| r.to_owned())
                        },
                        str::to_owned,
                    );
                file_imported_pkgs[idx].insert(local, dir);
                let target_idx = dir_files
                    .iter()
                    .copied()
                    .find(|&f| {
                        f != idx
                            && !crate::linkers::tests::is_test_path(&files[f])
                            && !build_ignored[f]
                            && package_names[f]
                                .as_deref()
                                .is_some_and(|p| p != "main" && !p.ends_with("_test"))
                    })
                    .or_else(|| {
                        dir_files.iter().copied().find(|&f| {
                            f != idx
                                && !crate::linkers::tests::is_test_path(&files[f])
                                && !build_ignored[f]
                        })
                    })
                    .or_else(|| {
                        dir_files
                            .iter()
                            .copied()
                            .find(|&f| f != idx && !build_ignored[f])
                    })
                    .or_else(|| dir_files.iter().copied().find(|&f| f != idx));
                if let Some(fidx) = target_idx {
                    rel.target_file = Some(files[fidx].clone());
                }
            }
        }
    }

    // Link cross-file receiver methods within the SAME package first, else registries
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let dir = go_pkg_dir(path);
        let mut added = Vec::new();
        for symbol in &result.symbols {
            if symbol.symbol_type != SymbolType::Method {
                continue;
            }
            let Some(receiver) = symbol.parent_symbol.as_ref().filter(|p| !p.is_empty()) else {
                continue;
            };
            let type_file = pkg_types
                .get(&(dir.to_owned(), receiver.clone()))
                .copied()
                .or_else(|| registries.types.get(receiver).copied());
            let Some(type_file) = type_file else {
                continue;
            };
            if type_file == idx {
                continue;
            }
            let mut relationship = Relationship::new(
                receiver.clone(),
                format!("{receiver}.{}", symbol.name),
                RelationshipType::Defines,
                files[type_file].clone(),
            );
            relationship.target_file = Some(files[idx].clone());
            relationship.source_range = Some(symbol.range);
            let mut annotations = Map::new();
            annotations.insert("member_type".to_owned(), Value::String("method".to_owned()));
            annotations.insert("cross_file".to_owned(), Value::Bool(true));
            annotations.insert(
                "is_pointer_receiver".to_owned(),
                symbol
                    .metadata
                    .get("is_pointer_receiver")
                    .cloned()
                    .unwrap_or(Value::Bool(false)),
            );
            relationship.annotations = annotations;
            added.push(relationship);
        }
        result.relationships.extend(added);
    }

    detect_implicit_interfaces(files, results, &registries);

    // Resolve `Calls`, `Creates`, and `References` with package & import scoping
    for (idx, (path, result)) in files.iter().zip(results.iter_mut()).enumerate() {
        let src_dir = go_pkg_dir(path).to_owned();
        let is_test = path.ends_with("_test.go");
        let imports = &file_imported_pkgs[idx];
        for rel in &mut result.relationships {
            if !matches!(
                rel.relationship_type,
                RelationshipType::Calls
                    | RelationshipType::Creates
                    | RelationshipType::References
                    | RelationshipType::Composition
                    | RelationshipType::Aggregation
                    | RelationshipType::AliasOf
            ) {
                continue;
            }
            if rel.annotations.get("local").and_then(Value::as_bool) == Some(true) {
                rel.target_file = None;
                continue;
            }
            let mut tgt = rel.target_symbol.clone();
            if rel.relationship_type == RelationshipType::Calls
                && let Some(call_src) = rel
                    .annotations
                    .get("receiver_from_call")
                    .and_then(Value::as_str)
                    .map(str::to_owned)
            {
                let meth = tgt
                    .rsplit_once('.')
                    .map_or(tgt.as_str(), |(_, m)| m)
                    .to_owned();
                let mut resolved_ret: Option<String> = None;
                if let Some((left, right)) = call_src.split_once('.') {
                    if let Some(imp_dir) = imports.get(left) {
                        resolved_ret = pkg_func_returns
                            .get(&(imp_dir.clone(), right.to_owned()))
                            .cloned()
                            .or_else(|| {
                                pkg_types
                                    .contains_key(&(imp_dir.clone(), right.to_owned()))
                                    .then(|| right.to_owned())
                            });
                    }
                    if resolved_ret.is_none() {
                        resolved_ret = pkg_method_returns
                            .get(&(src_dir.clone(), left.to_owned(), right.to_owned()))
                            .cloned();
                    }
                } else {
                    resolved_ret = pkg_func_returns
                        .get(&(src_dir.clone(), call_src.clone()))
                        .cloned()
                        .or_else(|| {
                            pkg_types
                                .contains_key(&(src_dir.clone(), call_src.clone()))
                                .then(|| call_src.clone())
                        });
                }
                if let Some(ret_ty) = resolved_ret {
                    let ret_short = ret_ty.rsplit('.').next().unwrap_or(&ret_ty).to_owned();
                    tgt = format!("{ret_short}.{meth}");
                    tgt.clone_into(&mut rel.target_symbol);
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(ret_short));
                }
            }
            if let Some(recv_ty) = rel
                .annotations
                .get("receiver_type")
                .and_then(Value::as_str)
                .map(|s| s.rsplit_once('.').map_or(s, |(_, r)| r).to_owned())
            {
                let method = tgt
                    .rsplit_once('.')
                    .map_or(tgt.as_str(), |(_, m)| m)
                    .to_owned();
                let found = pkg_methods
                    .get(&(src_dir.clone(), recv_ty.clone(), method.clone()))
                    .copied()
                    .or_else(|| {
                        imports.values().find_map(|d| {
                            pkg_methods
                                .get(&(d.clone(), recv_ty.clone(), method.clone()))
                                .copied()
                        })
                    })
                    .or_else(|| {
                        method_locations
                            .get(&(recv_ty, method))
                            .and_then(|v| (v.len() == 1).then(|| v[0]))
                    });
                if let Some(fidx) = found {
                    rel.target_file = Some(files[fidx].clone());
                    continue;
                }
            }

            if let Some((left, right)) = tgt.split_once('.') {
                if let Some(imp_dir) = imports.get(left) {
                    if let Some(&fidx) = pkg_funcs.get(&(imp_dir.clone(), right.to_owned())) {
                        rel.target_file = Some(files[fidx].clone());
                        right.clone_into(&mut rel.target_symbol);
                        continue;
                    }
                    if let Some(&fidx) = pkg_types.get(&(imp_dir.clone(), right.to_owned())) {
                        rel.target_file = Some(files[fidx].clone());
                        right.clone_into(&mut rel.target_symbol);
                        if rel.relationship_type == RelationshipType::Calls
                            && pkg_type_aliases.contains(&(imp_dir.clone(), right.to_owned()))
                        {
                            rel.relationship_type = RelationshipType::References;
                            rel.annotations
                                .insert("type_conversion".to_owned(), Value::Bool(true));
                        }
                        continue;
                    }
                    if let Some((ty, meth)) = right.split_once('.')
                        && let Some(&fidx) =
                            pkg_methods.get(&(imp_dir.clone(), ty.to_owned(), meth.to_owned()))
                    {
                        rel.target_file = Some(files[fidx].clone());
                        rel.target_symbol = format!("{ty}.{meth}");
                        continue;
                    }
                }
                if let Some((obj, fld, meth)) = {
                    let parts: Vec<&str> = tgt.split('.').collect();
                    (parts.len() == 3).then(|| (parts[0], parts[1], parts[2]))
                } {
                    let owner_cls = obj.rsplit_once('.').map_or(obj, |(_, r)| r).to_owned();
                    if let Some(ft) =
                        struct_fields.get(&(src_dir.clone(), owner_cls, fld.to_owned()))
                        && let Some(&fidx) =
                            pkg_methods.get(&(src_dir.clone(), ft.clone(), meth.to_owned()))
                    {
                        rel.target_file = Some(files[fidx].clone());
                        rel.target_symbol = format!("{ft}.{meth}");
                        continue;
                    }
                }
                if let Some(&fidx) = pkg_methods
                    .get(&(src_dir.clone(), left.to_owned(), right.to_owned()))
                    .or_else(|| {
                        registries
                            .methods
                            .get(left)
                            .and_then(|m| m.get(right))
                            .filter(|&&f| is_test || !files[f].ends_with("_test.go"))
                    })
                {
                    rel.target_file = Some(files[fidx].clone());
                }
            } else {
                if rel.relationship_type == RelationshipType::Calls
                    && rel
                        .annotations
                        .get("is_method_call")
                        .and_then(Value::as_bool)
                        .unwrap_or(false)
                {
                    continue;
                }
                let found = pkg_funcs
                    .get(&(src_dir.clone(), tgt.clone()))
                    .or_else(|| pkg_types.get(&(src_dir.clone(), tgt.clone())))
                    .copied()
                    .or_else(|| {
                        let cands = func_locations
                            .get(&tgt)
                            .or_else(|| type_locations.get(&tgt))?;
                        let unique: Vec<usize> = cands
                            .iter()
                            .copied()
                            .filter(|&f| is_test || !files[f].ends_with("_test.go"))
                            .collect();
                        let unique_dirs: HashSet<&str> =
                            unique.iter().map(|&f| go_pkg_dir(&files[f])).collect();
                        (unique_dirs.len() == 1).then(|| unique[0])
                    });
                if let Some(fidx) = found {
                    rel.target_file = Some(files[fidx].clone());
                    let tgt_dir = go_pkg_dir(&files[fidx]).to_owned();
                    if rel.relationship_type == RelationshipType::Calls
                        && pkg_type_aliases.contains(&(tgt_dir, tgt))
                    {
                        rel.relationship_type = RelationshipType::References;
                        rel.annotations
                            .insert("type_conversion".to_owned(), Value::Bool(true));
                    }
                }
            }
        }

        // Emit `References` for corpus types appearing in Go function/method parameter & return signatures.
        let mut sig_refs = Vec::new();
        for sym in &result.symbols {
            if !matches!(sym.symbol_type, SymbolType::Function | SymbolType::Method) {
                continue;
            }
            let src_qual = sym.qualified_name();
            let fn_type_params: HashSet<&str> = sym
                .metadata
                .get("type_parameters")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter_map(|pair| {
                    pair.as_array()
                        .and_then(|a| a.first())
                        .and_then(Value::as_str)
                })
                .collect();
            let mut seen_toks = HashSet::new();
            if let Some(ast_types) = ast_fn_sig_types[idx].get(&src_qual) {
                for clean in ast_types {
                    if clean.is_empty()
                        || fn_type_params.contains(clean.as_str())
                        || !seen_toks.insert(clean.as_str())
                    {
                        continue;
                    }
                    let (found_fidx, sym_name) = if let Some((left, right)) = clean.split_once('.')
                    {
                        if let Some(imp_dir) = imports.get(left) {
                            (
                                pkg_types.get(&(imp_dir.clone(), right.to_owned())).copied(),
                                right.to_owned(),
                            )
                        } else {
                            (None, String::new())
                        }
                    } else {
                        (
                            pkg_types.get(&(src_dir.clone(), clean.to_owned())).copied(),
                            clean.to_owned(),
                        )
                    };
                    if let Some(fidx) = found_fidx {
                        let mut rel = Relationship::new(
                            src_qual.clone(),
                            sym_name,
                            RelationshipType::References,
                            path,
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
    *pkg_steps += pkg_files.steps;
}

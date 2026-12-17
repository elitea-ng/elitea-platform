//! The multi-file pass of `parse_multiple_files`: the global export index,
//! the method index, the symbol registry, and `_enhance_file_relationships`
//! with its `_resolve_import_path`.
//!
//! The enhancement of one file reads only what every file's first pass
//! produced (exports, symbols), never another file's enhanced
//! relationships, so files are enhanced in parallel; every registry is
//! filled and searched in the caller's order, as Python's dicts are.

use super::visitor::{
    ExportEntry, FileOutput, ImportBinding, JsReExport, JsReExportKind, file_stem,
};
use crate::input::Sources;
use crate::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use crate::typescript::tsconfig::{self, TsConfigIndex};
use indexmap::IndexMap;
use rayon::prelude::*;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::ops::Bound;

/// The read-only cross-file state every file's enhancement uses.
struct Index<'a> {
    files: &'a [String],
    enhanced_graph: bool,
    /// Where a relative import's module is looked up.
    exists: Exists<'a>,
    /// File path → index (`target_file in per_file_exports`).
    by_path: HashMap<&'a str, usize>,
    /// `per_file_exports`.
    exports: &'a [Vec<ExportEntry>],
    /// `exports_complete`: per-file flag that no CJS/dynamic/error export construct exists.
    exports_complete: &'a [bool],
    /// `imports_by_file`: per-file import bindings for wrapper barrel resolution.
    imports_by_file: &'a [IndexMap<String, ImportBinding>],
    /// `reexports`: per-file `export ... from '...'` edges.
    reexports: &'a [Vec<JsReExport>],
    /// `declared_top`: per-file top-level `Class | Function | Constant | Variable` bare names.
    declared_top: Vec<HashSet<String>>,
    declared_top_map: Vec<HashMap<String, bool>>,
    has_default_symbol: Vec<bool>,
    default_members: Vec<HashMap<String, bool>>,
    declared_classes: Vec<HashMap<String, bool>>,
    static_class_members: Vec<HashMap<String, bool>>,
    non_static_class_members: Vec<HashMap<String, bool>>,
    local_containers: Vec<HashMap<String, bool>>,
    callable_members: Vec<HashMap<String, bool>>,
    nested_class_names: Vec<HashMap<String, bool>>,
    scope_parent: Vec<HashMap<String, String>>,
    /// `global_exports`: export name → `(file, entry)`, file order.
    global_exports: HashMap<&'a str, Vec<(usize, usize)>>,
    /// `per_file_method_index`: per file, class name → method names.
    methods: Vec<HashMap<String, HashSet<String>>>,
    /// The files with a non-empty method index, in order (the dict's keys).
    method_files: Vec<usize>,
    /// `global_symbol_registry`: top-level name → first file.
    registry: HashMap<String, usize>,
    /// Discovered `tsconfig.json` / `jsconfig.json` path rules under `enhanced_graph`.
    ts_configs: Option<TsConfigIndex>,
}

impl Index<'_> {
    fn has_method(&self, file: usize, class: &str, member: &str) -> bool {
        self.methods[file]
            .get(class)
            .is_some_and(|m| m.contains(member))
    }

    fn is_instance_only_class_member(&self, file: usize, class_sym: &str, member: &str) -> bool {
        let cls_name = if class_sym == super::visitor::DEFAULT_EXPORT {
            "default"
        } else {
            class_sym
        };
        if cls_name.is_empty() {
            return false;
        }
        let stem = file_stem(&self.files[file]);
        let cls_full = format!("{stem}.{cls_name}");
        if !self.declared_classes[file].contains_key(&cls_full) {
            return false;
        }
        let mem_full = format!("{cls_full}.{member}");
        self.non_static_class_members[file].contains_key(&mem_full)
            && !self.static_class_members[file].contains_key(&mem_full)
    }

    fn has_valid_local_container_call(
        &self,
        file: usize,
        source_symbol: &str,
        root: &str,
        member: &str,
    ) -> bool {
        let stem = file_stem(&self.files[file]);
        let mut cur = source_symbol;
        for _ in 0..64 {
            if cur.is_empty() || cur == stem {
                break;
            }
            let container = format!("{cur}.{root}");
            if self.local_containers[file].contains_key(&container) {
                let candidate = format!("{container}.{member}");
                if self.declared_classes[file].contains_key(&container) {
                    return self.static_class_members[file].contains_key(&candidate);
                }
                return self.callable_members[file].contains_key(&candidate);
            }
            let Some(parent) = self.scope_parent[file].get(cur) else {
                break;
            };
            cur = parent.as_str();
        }
        false
    }
}

/// Where a relative import's module is looked up.
pub(super) enum Exists<'a> {
    /// On disk, inside the deepest directory holding every file of the pass
    /// (`None`: relative paths, or no files; nothing is found).
    Disk(Option<String>),
    /// Among the paths passed in, which are all the files there are
    /// ([`crate::Sources::MemoryOnly`]).
    Listed(&'a BTreeMap<String, &'a [u8]>),
}

impl Exists<'_> {
    fn is_file(&self, path: &str) -> bool {
        match self {
            Self::Disk(Some(root)) => lstat_within(root, path).is_some_and(|m| m.is_file()),
            Self::Disk(None) => false,
            Self::Listed(files) => files.contains_key(path),
        }
    }

    fn is_dir(&self, path: &str) -> bool {
        match self {
            Self::Disk(Some(root)) => lstat_within(root, path).is_some_and(|m| m.is_dir()),
            Self::Disk(None) => false,
            Self::Listed(files) => {
                let prefix = format!("{path}/");
                files
                    .range::<str, _>((Bound::Included(prefix.as_str()), Bound::Unbounded))
                    .next()
                    .is_some_and(|(file, _)| file.starts_with(&prefix))
            }
        }
    }

    /// A joined path's resolved form: `..` collapsed by name. On disk only
    /// for an absolute path, as Python's `realpath`; among listed paths for a
    /// relative one too, since the listed paths never hold `..`.
    fn collapsed(&self, path: &str) -> Option<String> {
        match self {
            Self::Disk(_) => collapse_parents(path),
            Self::Listed(_) => collapse_parents(path).or_else(|| collapse_relative(path)),
        }
    }
}

/// Run the multi-file pass; results come back in `files`' order. `listing`:
/// the paths that are all the files there are ([`crate::Sources::MemoryOnly`]),
/// else the disk says which modules exist.
#[allow(clippy::too_many_lines)]
pub(super) fn resolve_cross_file(
    files: &[String],
    sources: Sources<'_>,
    outputs: Vec<FileOutput>,
    listing: Option<&BTreeMap<String, &[u8]>>,
    enhanced_graph: bool,
) -> Vec<ParseResult> {
    let mut results = Vec::with_capacity(outputs.len());
    let mut imports = Vec::with_capacity(outputs.len());
    let mut exports = Vec::with_capacity(outputs.len());
    let mut reexports = Vec::with_capacity(outputs.len());
    let mut exports_complete = Vec::with_capacity(outputs.len());
    let mut scope_parent: Vec<HashMap<String, String>> = Vec::with_capacity(outputs.len());
    for output in outputs {
        results.push(output.result);
        imports.push(output.imports);
        exports.push(output.exports);
        reexports.push(output.reexports);
        exports_complete.push(output.exports_complete);
        scope_parent.push(output.anon_scope_parents);
    }

    let mut declared_top: Vec<HashSet<String>> = Vec::with_capacity(results.len());
    let mut declared_top_map: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut has_default_symbol: Vec<bool> = Vec::with_capacity(results.len());
    let mut default_members: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut declared_classes_all: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut static_class_members: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut non_static_class_members: Vec<HashMap<String, bool>> =
        Vec::with_capacity(results.len());
    let mut local_containers: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut callable_members: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    let mut nested_class_names: Vec<HashMap<String, bool>> = Vec::with_capacity(results.len());
    for (file_idx, result) in results.iter().enumerate() {
        let stem = file_stem(&result.file_path);
        let prefix = format!("{stem}.");
        let default_parent = format!("{stem}.default");
        let mut names = HashSet::new();
        let mut names_map = HashMap::new();
        let mut has_def = false;
        let mut def_members = HashMap::new();
        let mut cls_map = HashMap::new();
        let mut static_cls_map = HashMap::new();
        let mut non_static_cls_map = HashMap::new();
        let mut local_cont_map = HashMap::new();
        let mut call_mem_map = HashMap::new();
        let mut nested_cls_map = HashMap::new();
        if enhanced_graph {
            for symbol in &result.symbols {
                if symbol.symbol_type == SymbolType::Class {
                    let full = symbol.full_name.as_deref().unwrap_or(symbol.name.as_str());
                    cls_map.insert(full.to_owned(), true);
                }
            }
        }
        for symbol in &result.symbols {
            let is_anon_cb = symbol
                .metadata
                .get("anonymous_callback")
                .and_then(Value::as_bool)
                == Some(true);
            if enhanced_graph
                && let (Some(full), Some(parent)) = (
                    symbol.full_name.as_deref().filter(|f| !f.is_empty()),
                    symbol.parent_symbol.as_deref().filter(|p| !p.is_empty()),
                )
                && full != parent
            {
                scope_parent[file_idx].insert(full.to_owned(), parent.to_owned());
            }
            if is_anon_cb {
                continue;
            }
            if enhanced_graph {
                let full = symbol.full_name.as_deref().unwrap_or(symbol.name.as_str());
                if matches!(
                    symbol.symbol_type,
                    SymbolType::Method | SymbolType::Function
                ) {
                    call_mem_map.insert(full.to_owned(), true);
                }
                if let Some(parent) = symbol.parent_symbol.as_deref().filter(|p| !p.is_empty()) {
                    if parent != stem.as_str()
                        && matches!(
                            symbol.symbol_type,
                            SymbolType::Class | SymbolType::Function | SymbolType::Variable
                        )
                    {
                        local_cont_map.insert(full.to_owned(), true);
                        if symbol.symbol_type == SymbolType::Class {
                            nested_cls_map.insert(symbol.name.clone(), true);
                        }
                    }
                    if symbol.symbol_type == SymbolType::Method && cls_map.contains_key(parent) {
                        if symbol.is_static {
                            static_cls_map.insert(full.to_owned(), true);
                        } else {
                            non_static_cls_map.insert(full.to_owned(), true);
                        }
                    }
                }
            }
            if enhanced_graph
                && symbol.symbol_type == SymbolType::Method
                && symbol.parent_symbol.as_deref() == Some(default_parent.as_str())
            {
                def_members.insert(symbol.name.clone(), true);
            }
            if matches!(
                symbol.symbol_type,
                SymbolType::Class
                    | SymbolType::Function
                    | SymbolType::Constant
                    | SymbolType::Variable
            ) && symbol
                .full_name
                .as_deref()
                .and_then(|f| f.strip_prefix(&prefix))
                == Some(symbol.name.as_str())
            {
                if symbol.name == "default" {
                    has_def = true;
                }
                names.insert(symbol.name.clone());
                names_map.insert(symbol.name.clone(), true);
            }
        }
        declared_top.push(names);
        declared_top_map.push(names_map);
        has_default_symbol.push(has_def);
        default_members.push(def_members);
        declared_classes_all.push(cls_map);
        static_class_members.push(static_cls_map);
        non_static_class_members.push(non_static_cls_map);
        local_containers.push(local_cont_map);
        callable_members.push(call_mem_map);
        nested_class_names.push(nested_cls_map);
    }

    let mut global_exports: HashMap<&str, Vec<(usize, usize)>> = HashMap::new();
    for (file, entries) in exports.iter().enumerate() {
        for (entry, export) in entries.iter().enumerate() {
            global_exports
                .entry(export.name.as_str())
                .or_default()
                .push((file, entry));
        }
    }

    let mut methods = Vec::with_capacity(results.len());
    let mut method_files = Vec::new();
    let mut registry: HashMap<String, usize> = HashMap::new();
    for (file, result) in results.iter().enumerate() {
        let mut classes: HashMap<String, HashSet<String>> = HashMap::new();
        let declared_classes: HashMap<&str, bool> = if enhanced_graph {
            result
                .symbols
                .iter()
                .filter(|s| s.symbol_type == SymbolType::Class)
                .map(|s| (s.full_name.as_deref().unwrap_or(s.name.as_str()), true))
                .collect()
        } else {
            HashMap::new()
        };
        for symbol in &result.symbols {
            if symbol.symbol_type == SymbolType::Method
                && let Some(parent) = symbol.parent_symbol.as_deref().filter(|p| !p.is_empty())
                && (!enhanced_graph || declared_classes.contains_key(parent))
            {
                let class = parent.rsplit('.').next().unwrap_or_default();
                classes
                    .entry(class.to_owned())
                    .or_default()
                    .insert(symbol.name.clone());
            }
        }
        if !classes.is_empty() {
            method_files.push(file);
        }
        methods.push(classes);

        let prefix = format!("{}.", file_stem(&result.file_path));
        for symbol in &result.symbols {
            if symbol
                .metadata
                .get("anonymous_callback")
                .and_then(Value::as_bool)
                == Some(true)
            {
                continue;
            }
            if matches!(
                symbol.symbol_type,
                SymbolType::Class | SymbolType::Function | SymbolType::Constant
            ) && symbol
                .full_name
                .as_deref()
                .and_then(|f| f.strip_prefix(&prefix))
                == Some(symbol.name.as_str())
            {
                registry.entry(symbol.name.clone()).or_insert(file);
            }
        }
    }

    let index = Index {
        files,
        enhanced_graph,
        exists: listing.map_or_else(|| Exists::Disk(common_directory(files)), Exists::Listed),
        by_path: files
            .iter()
            .enumerate()
            .map(|(i, f)| (f.as_str(), i))
            .collect(),
        exports: &exports,
        exports_complete: &exports_complete,
        imports_by_file: &imports,
        reexports: &reexports,
        declared_top,
        declared_top_map,
        has_default_symbol,
        default_members,
        declared_classes: declared_classes_all,
        static_class_members,
        non_static_class_members,
        local_containers,
        callable_members,
        nested_class_names,
        scope_parent,
        global_exports,
        methods,
        method_files,
        registry,
        ts_configs: enhanced_graph.then(|| TsConfigIndex::discover(files, sources)),
    };
    results
        .par_iter_mut()
        .zip(imports.par_iter())
        .enumerate()
        .for_each(|(file, (result, bindings))| enhance(file, result, bindings, &index));
    results
}

/// One resolved export candidate: its file and entry.
type Candidate<'a> = (usize, &'a ExportEntry);

/// `resolved_import_targets`: import local name → its export candidates.
fn resolve_bindings<'a>(
    file: usize,
    bindings: &'a IndexMap<String, ImportBinding>,
    index: &'a Index<'a>,
) -> HashMap<&'a str, Vec<Candidate<'a>>> {
    let mut resolved = HashMap::new();
    for (local, binding) in bindings {
        let target = resolve_import_path(&index.files[file], &binding.source_path, &index.exists)
            .and_then(|t| index.by_path.get(t.as_str()).copied());
        let candidates: Vec<Candidate<'a>> = if let Some(target) = target {
            let entries = index.exports[target].iter().map(|e| (target, e));
            if binding.is_namespace {
                entries.collect()
            } else if binding.is_default {
                entries.filter(|(_, e)| e.is_default).collect()
            } else {
                let wanted = binding
                    .imported
                    .as_deref()
                    .filter(|i| !i.is_empty())
                    .unwrap_or(local);
                entries.filter(|(_, e)| e.name == wanted).collect()
            }
        } else {
            // Not a file of this pass (a package, an unresolvable path):
            // a name exported by exactly one file anywhere.
            let key = binding
                .imported
                .as_deref()
                .filter(|i| !i.is_empty())
                .unwrap_or(local);
            match index.global_exports.get(key) {
                Some(entries) if entries.len() == 1 => entries
                    .iter()
                    .map(|&(f, e)| (f, &index.exports[f][e]))
                    .collect(),
                _ => Vec::new(),
            }
        };
        if !candidates.is_empty() {
            resolved.insert(local.as_str(), candidates);
        }
    }
    resolved
}

fn annotate(rel: &mut Relationship, key: &str, value: impl Into<Value>) {
    rel.annotations.insert(key.to_owned(), value.into());
}

/// `annotations.setdefault(key, value)`.
fn annotate_default(rel: &mut Relationship, key: &str, value: &str) {
    rel.annotations
        .entry(key.to_owned())
        .or_insert_with(|| Value::from(value));
}

const MAX_BARREL_VISITS: usize = 64;

#[derive(Debug, Clone, PartialEq, Eq)]
enum ResolvedJsBinding {
    Symbol {
        file: usize,
        symbol: String,
        is_default: bool,
    },
    Namespace {
        file: usize,
    },
    Ambiguous,
}

fn resolve_js_spec(from_file: usize, spec: &str, index: &Index<'_>) -> Option<usize> {
    let cfg = index
        .ts_configs
        .as_ref()
        .and_then(|cfgs| cfgs.for_file(from_file));
    let hit = tsconfig::resolve_module_specifier_with_config(
        &index.files[from_file],
        spec,
        &index.by_path,
        cfg,
    )?;
    if matches!(index.exists, Exists::Disk(_)) && !index.exists.is_file(&index.files[hit]) {
        return None;
    }
    Some(hit)
}

fn resolve_explicit_reexport(
    file_idx: usize,
    wanted: &str,
    is_def: bool,
    index: &Index<'_>,
    visited: &mut HashSet<(usize, String)>,
    budget: &mut usize,
    saw_incomplete: &mut bool,
) -> Option<ResolvedJsBinding> {
    for re in &index.reexports[file_idx] {
        match &re.kind {
            JsReExportKind::Named { exported, imported } => {
                let matches = if is_def {
                    exported == "default" || exported == super::visitor::DEFAULT_EXPORT
                } else {
                    exported == wanted
                };
                if !matches {
                    continue;
                }
                let Some(next_file) = resolve_js_spec(file_idx, &re.source_path, index) else {
                    *saw_incomplete = true;
                    continue;
                };
                if imported == "*" {
                    return Some(ResolvedJsBinding::Namespace { file: next_file });
                }
                let next_wanted = if imported == "default" {
                    super::visitor::DEFAULT_EXPORT
                } else {
                    imported.as_str()
                };
                if let Some(hit) = resolve_export_in_file(
                    next_file,
                    next_wanted,
                    index,
                    visited,
                    budget,
                    saw_incomplete,
                ) {
                    return Some(match hit {
                        ResolvedJsBinding::Symbol {
                            file,
                            mut symbol,
                            is_default,
                        } => {
                            if !is_def
                                && (symbol.is_empty()
                                    || symbol == "default"
                                    || symbol == super::visitor::DEFAULT_EXPORT)
                            {
                                symbol.clone_from(exported);
                            }
                            ResolvedJsBinding::Symbol {
                                file,
                                symbol,
                                is_default,
                            }
                        }
                        other @ (ResolvedJsBinding::Namespace { .. }
                        | ResolvedJsBinding::Ambiguous) => other,
                    });
                }
                return None;
            }
            JsReExportKind::Namespace { exported } => {
                if !is_def && exported == wanted {
                    if let Some(next_file) = resolve_js_spec(file_idx, &re.source_path, index) {
                        return Some(ResolvedJsBinding::Namespace { file: next_file });
                    }
                    *saw_incomplete = true;
                }
            }
            JsReExportKind::Wildcard => {}
        }
    }
    None
}

#[allow(clippy::too_many_lines)]
fn resolve_export_in_file(
    file_idx: usize,
    wanted: &str,
    index: &Index<'_>,
    visited: &mut HashSet<(usize, String)>,
    budget: &mut usize,
    saw_incomplete: &mut bool,
) -> Option<ResolvedJsBinding> {
    if !index.exports_complete[file_idx] {
        *saw_incomplete = true;
    }
    if *budget == 0 {
        *saw_incomplete = true;
        return None;
    }
    if !visited.insert((file_idx, wanted.to_owned())) {
        return None;
    }
    *budget -= 1;

    if wanted == "*" {
        return Some(ResolvedJsBinding::Namespace { file: file_idx });
    }
    let is_def = wanted == super::visitor::DEFAULT_EXPORT || wanted == "default";

    // Step A: explicit re-exports (`export ... from '...'`) before local exports
    if let Some(hit) = resolve_explicit_reexport(
        file_idx,
        wanted,
        is_def,
        index,
        visited,
        budget,
        saw_incomplete,
    ) {
        return Some(hit);
    }

    // Step B: direct exports recorded in `file_idx`
    if let Some(e) = index.exports[file_idx].iter().find(|e| {
        if is_def {
            e.is_default
        } else {
            e.name == wanted
        }
    }) {
        let internal = if e.internal_symbol.is_empty() {
            e.name.as_str()
        } else {
            e.internal_symbol.as_str()
        };
        if !index.declared_top[file_idx].contains(internal)
            && let Some(imp) = index.imports_by_file[file_idx].get(internal)
        {
            let Some(next_file) = resolve_js_spec(file_idx, &imp.source_path, index) else {
                *saw_incomplete = true;
                return None;
            };
            if imp.is_namespace {
                return Some(ResolvedJsBinding::Namespace { file: next_file });
            }
            let nw = if imp.is_default {
                super::visitor::DEFAULT_EXPORT
            } else {
                imp.imported
                    .as_deref()
                    .filter(|s| !s.is_empty())
                    .unwrap_or(&imp.local)
            };
            return resolve_export_in_file(next_file, nw, index, visited, budget, saw_incomplete);
        }
        return Some(ResolvedJsBinding::Symbol {
            file: file_idx,
            symbol: internal.to_owned(),
            is_default: e.is_default,
        });
    }

    // Step C: wildcard re-exports (`export * from './sub'`); collect all distinct hits and fail ambiguous
    if !is_def {
        let mut found: Option<ResolvedJsBinding> = None;
        let mut seen_targets: HashSet<(usize, String)> = HashSet::new();
        for re in &index.reexports[file_idx] {
            if matches!(re.kind, JsReExportKind::Wildcard) {
                let Some(next_file) = resolve_js_spec(file_idx, &re.source_path, index) else {
                    *saw_incomplete = true;
                    continue;
                };
                let mut branch_visited = visited.clone();
                if let Some(hit) = resolve_export_in_file(
                    next_file,
                    wanted,
                    index,
                    &mut branch_visited,
                    budget,
                    saw_incomplete,
                ) {
                    let key = match &hit {
                        ResolvedJsBinding::Ambiguous => return Some(ResolvedJsBinding::Ambiguous),
                        ResolvedJsBinding::Symbol { file, symbol, .. } => (*file, symbol.clone()),
                        ResolvedJsBinding::Namespace { file } => (*file, "*".to_owned()),
                    };
                    if seen_targets.insert(key) {
                        if seen_targets.len() > 1 {
                            return Some(ResolvedJsBinding::Ambiguous);
                        }
                        found = Some(hit);
                    }
                }
            }
        }
        if let Some(hit) = found {
            return Some(hit);
        }
    }

    None
}

fn apply_dotted_js_binding(
    file: usize,
    rel: &mut Relationship,
    hit: &ResolvedJsBinding,
    ns: &str,
    member: &str,
    is_call: bool,
    index: &Index<'_>,
) {
    match hit {
        ResolvedJsBinding::Namespace { file: ns_file } => {
            let mut visited = HashSet::new();
            let mut budget = MAX_BARREL_VISITS;
            let mut saw_incomplete = false;
            match resolve_export_in_file(
                *ns_file,
                member,
                index,
                &mut visited,
                &mut budget,
                &mut saw_incomplete,
            ) {
                Some(ResolvedJsBinding::Symbol {
                    file: tf, symbol, ..
                }) => {
                    if tf != file {
                        rel.target_file = Some(index.files[tf].clone());
                    }
                    annotate(rel, "resolved_member", member.to_owned());
                    annotate(rel, "namespace", ns.to_owned());
                    annotate(rel, "resolution", "namespace_member");
                    if is_call {
                        annotate(rel, "call_kind", "namespace_function");
                    }
                    rel.target_symbol = if !symbol.is_empty()
                        && (symbol != "default"
                            || (index.enhanced_graph && index.has_default_symbol[tf]))
                        && symbol != super::visitor::DEFAULT_EXPORT
                    {
                        symbol
                    } else {
                        member.to_owned()
                    };
                }
                Some(ResolvedJsBinding::Namespace { file: tf }) => {
                    if tf != file {
                        rel.target_file = Some(index.files[tf].clone());
                    }
                }
                Some(ResolvedJsBinding::Ambiguous) => {
                    annotate(rel, "ambiguous_reexport", true);
                }
                None => {
                    if !saw_incomplete {
                        annotate(rel, "unexported", true);
                    }
                }
            }
        }
        ResolvedJsBinding::Symbol {
            file: tf, symbol, ..
        } => {
            if index.enhanced_graph
                && is_call
                && index.is_instance_only_class_member(*tf, symbol, member)
            {
                annotate(rel, "local", true);
                return;
            }
            if *tf != file {
                rel.target_file = Some(index.files[*tf].clone());
            }
            if index.enhanced_graph
                && (symbol == "default" || symbol == super::visitor::DEFAULT_EXPORT)
                && index.default_members[*tf].contains_key(member)
            {
                rel.target_symbol = format!("default.{member}");
            } else if !symbol.is_empty()
                && symbol != "default"
                && symbol != super::visitor::DEFAULT_EXPORT
                && *symbol != ns
            {
                rel.target_symbol = format!("{symbol}.{member}");
            }
        }
        ResolvedJsBinding::Ambiguous => {
            annotate(rel, "ambiguous_reexport", true);
        }
    }
}

fn apply_js_binding_to_rel(
    file: usize,
    rel: &mut Relationship,
    resolved: &HashMap<&str, ResolvedJsBinding>,
    index: &Index<'_>,
) {
    if index.enhanced_graph
        && (rel.annotations.get("local").and_then(Value::as_bool) == Some(true)
            || rel
                .annotations
                .get("_shadowed_root")
                .and_then(Value::as_bool)
                == Some(true))
    {
        return;
    }
    let root = rel.target_symbol.split('.').next().unwrap_or_default();
    let Some(hit) = resolved.get(root) else {
        return;
    };
    let is_call = rel.relationship_type == RelationshipType::Calls;
    let owned_pair = if rel.target_symbol.contains('.') {
        let parts: Vec<&str> = rel.target_symbol.split('.').collect();
        if let [ns, member] = parts[..] {
            Some((ns.to_owned(), member.to_owned()))
        } else {
            return;
        }
    } else {
        None
    };

    if let Some((ns, member)) = owned_pair {
        apply_dotted_js_binding(file, rel, hit, &ns, &member, is_call, index);
    } else {
        match hit {
            ResolvedJsBinding::Symbol {
                file: tf,
                symbol,
                is_default,
            } => {
                if *tf != file {
                    rel.target_file = Some(index.files[*tf].clone());
                }
                annotate(rel, "resolution", "import_binding");
                annotate(rel, "resolved_symbol", symbol.clone());
                if *is_default {
                    annotate(rel, "default_export", true);
                }
                if is_call {
                    annotate(rel, "call_kind", "imported_function");
                }
                if !symbol.is_empty()
                    && (symbol != "default"
                        || (index.enhanced_graph && index.has_default_symbol[*tf]))
                    && symbol != super::visitor::DEFAULT_EXPORT
                {
                    rel.target_symbol.clone_from(symbol);
                }
            }
            ResolvedJsBinding::Namespace { file: tf } => {
                if *tf != file {
                    rel.target_file = Some(index.files[*tf].clone());
                }
            }
            ResolvedJsBinding::Ambiguous => {
                annotate(rel, "ambiguous_reexport", true);
            }
        }
    }
}

fn enhance_js_import_rel(
    file: usize,
    rel: &mut Relationship,
    resolved: &HashMap<&str, ResolvedJsBinding>,
    unexported: &HashSet<&str>,
    index: &Index<'_>,
    cfg: Option<&tsconfig::ResolvedTsConfig>,
) {
    let spec = rel
        .annotations
        .get("source_module")
        .and_then(Value::as_str)
        .map(str::to_owned);
    if let Some(spec_str) = spec.as_deref() {
        let kind = tsconfig::classify_specifier(spec_str, cfg);
        annotate(rel, "specifier_kind", kind.as_str());
        if let Some(init_file) = resolve_js_spec(file, spec_str, index)
            && init_file != file
        {
            annotate(rel, "module_file", index.files[init_file].clone());
            if rel.annotations.get("import_type").and_then(Value::as_str) == Some("side_effect") {
                rel.target_file = Some(index.files[init_file].clone());
                return;
            }
        } else if rel.annotations.get("import_type").and_then(Value::as_str) == Some("side_effect")
        {
            return;
        }
    }
    if let Some(hit) = resolved.get(rel.target_symbol.as_str()) {
        match hit {
            ResolvedJsBinding::Symbol { file: f, .. }
            | ResolvedJsBinding::Namespace { file: f } => {
                rel.target_file = Some(index.files[*f].clone());
            }
            ResolvedJsBinding::Ambiguous => {
                annotate(rel, "ambiguous_reexport", true);
            }
        }
    } else if unexported.contains(rel.target_symbol.as_str()) {
        annotate(rel, "unexported", true);
    }
}

fn enhance_with_bindings(
    file: usize,
    result: &mut ParseResult,
    bindings: &IndexMap<String, ImportBinding>,
    index: &Index<'_>,
) {
    let mut resolved: HashMap<&str, ResolvedJsBinding> = HashMap::new();
    let mut unexported: HashSet<&str> = HashSet::new();
    for (local, binding) in bindings {
        let Some(target_file) = resolve_js_spec(file, &binding.source_path, index) else {
            continue;
        };
        if binding.is_namespace {
            resolved.insert(
                local.as_str(),
                ResolvedJsBinding::Namespace { file: target_file },
            );
            continue;
        }
        let wanted = if binding.is_default {
            super::visitor::DEFAULT_EXPORT
        } else {
            binding
                .imported
                .as_deref()
                .filter(|s| !s.is_empty())
                .unwrap_or(local)
        };
        let mut visited = HashSet::new();
        let mut budget = MAX_BARREL_VISITS;
        let mut saw_incomplete = false;
        if let Some(hit) = resolve_export_in_file(
            target_file,
            wanted,
            index,
            &mut visited,
            &mut budget,
            &mut saw_incomplete,
        ) {
            resolved.insert(local.as_str(), hit);
        } else if !saw_incomplete {
            unexported.insert(local.as_str());
        }
    }

    let cfg = index
        .ts_configs
        .as_ref()
        .and_then(|cfgs| cfgs.for_file(file));
    for rel in &mut result.relationships {
        match rel.relationship_type {
            RelationshipType::Imports => {
                enhance_js_import_rel(file, rel, &resolved, &unexported, index, cfg);
            }
            RelationshipType::References
            | RelationshipType::Calls
            | RelationshipType::Creates
            | RelationshipType::Inheritance => {
                apply_js_binding_to_rel(file, rel, &resolved, index);
            }
            _ => {}
        }
    }

    // Deduplicate on (type, source, target, target file, source range) so every call site keeps its evidence.
    let mut seen = HashSet::new();
    result.relationships.retain(|r| {
        seen.insert((
            r.relationship_type,
            r.source_symbol.clone(),
            r.target_symbol.clone(),
            r.target_file.clone(),
            r.source_range,
        ))
    });

    resolve_method_calls(file, result, bindings, index);
}

/// `_enhance_file_relationships` for one file.
fn enhance(
    file: usize,
    result: &mut ParseResult,
    bindings: &IndexMap<String, ImportBinding>,
    index: &Index<'_>,
) {
    if index.enhanced_graph {
        enhance_with_bindings(file, result, bindings, index);
        return;
    }
    let path = index.files[file].as_str();
    let resolved = resolve_bindings(file, bindings, index);
    let file_of = |c: &Candidate<'_>| index.files[c.0].clone();

    for rel in &mut result.relationships {
        match rel.relationship_type {
            RelationshipType::Imports => {
                if let Some(candidates) = resolved.get(rel.target_symbol.as_str()) {
                    rel.target_file = Some(file_of(&candidates[0]));
                }
            }
            RelationshipType::References
            | RelationshipType::Calls
            | RelationshipType::Inheritance => {
                let root = rel.target_symbol.split('.').next().unwrap_or_default();
                let Some(candidates) = resolved.get(root) else {
                    continue;
                };
                rel.target_file = Some(file_of(&candidates[0]));
                let is_call = rel.relationship_type == RelationshipType::Calls;
                if rel.target_symbol.contains('.') {
                    let parts: Vec<&str> = rel.target_symbol.split('.').collect();
                    if let [ns, member] = parts[..] {
                        let is_namespace =
                            bindings.values().any(|b| b.local == ns && b.is_namespace);
                        let exported = candidates.iter().any(|(_, e)| e.name == member);
                        if is_namespace || exported {
                            let (ns, member) = (ns.to_owned(), member.to_owned());
                            annotate(rel, "resolved_member", member.clone());
                            annotate(rel, "namespace", ns);
                            annotate(rel, "resolution", "namespace_member");
                            if is_call {
                                annotate(rel, "call_kind", "namespace_function");
                                if index.enhanced_graph {
                                    rel.target_symbol = member;
                                }
                            }
                        }
                    }
                } else {
                    let first = candidates[0].1;
                    annotate(rel, "resolution", "import_binding");
                    let symbol = if first.internal_symbol.is_empty() {
                        first.name.clone()
                    } else {
                        first.internal_symbol.clone()
                    };
                    annotate(rel, "resolved_symbol", symbol.clone());
                    if first.is_default {
                        annotate(rel, "default_export", true);
                    }
                    if is_call {
                        annotate(rel, "call_kind", "imported_function");
                        if index.enhanced_graph && !symbol.is_empty() && symbol != "default" {
                            rel.target_symbol = symbol;
                        }
                    }
                }
            }
            _ => {}
        }
    }

    // The global registry catches a bare reference no binding resolved.
    if !index.registry.is_empty() {
        for rel in &mut result.relationships {
            if rel.relationship_type == RelationshipType::References
                && rel.target_file.is_none()
                && !rel.target_symbol.contains('.')
                && let Some(&found) = index.registry.get(&rel.target_symbol)
                && index.files[found] != path
            {
                rel.target_file = Some(index.files[found].clone());
                annotate(rel, "resolution", "global_registry");
            }
        }
    }

    // Deduplicate on (type, source, target, target file); first wins.
    let mut seen = HashSet::new();
    result.relationships.retain(|r| {
        seen.insert((
            r.relationship_type,
            r.source_symbol.clone(),
            r.target_symbol.clone(),
            r.target_file.clone(),
        ))
    });

    resolve_method_calls(file, result, bindings, index);
}

fn resolve_js_enhanced_method_guard(
    index: &Index<'_>,
    file: usize,
    bindings: &IndexMap<String, ImportBinding>,
    rel: &mut Relationship,
    shadowed_root: bool,
    target: (&str, &str),
) -> bool {
    let (root, member) = target;
    if shadowed_root {
        if !index.has_valid_local_container_call(file, &rel.source_symbol, root, member) {
            annotate(rel, "local", true);
        }
        return true;
    }
    if bindings.contains_key(root) {
        return true;
    }
    if !rel.annotations.contains_key("receiver_type")
        && (index.is_instance_only_class_member(file, root, member)
            || (!index.declared_top_map[file].contains_key(root)
                && index.nested_class_names[file].contains_key(root)))
    {
        annotate(rel, "local", true);
        return true;
    }
    false
}

/// The second pass of `_enhance_file_relationships`: dotted calls against
/// the class → method index.
///
/// Python quirk: for `this.m()` and `super.m()` the class is the FIRST
/// segment of the call's source — the module name, not the class — so they
/// resolve only in a file named after its class (`Dog.js` with
/// `class Dog`).
fn resolve_method_calls(
    file: usize,
    result: &mut ParseResult,
    bindings: &IndexMap<String, ImportBinding>,
    index: &Index<'_>,
) {
    let path = index.files[file].as_str();
    let mut inheritance: HashMap<String, String> = HashMap::new();
    for rel in &result.relationships {
        if rel.relationship_type == RelationshipType::Inheritance && rel.source_file == path {
            inheritance.insert(rel.source_symbol.clone(), rel.target_symbol.clone());
        }
    }
    let all_files = 0..index.files.len();
    for rel in &mut result.relationships {
        let shadowed_root = rel.annotations.remove("_shadowed_root") == Some(Value::Bool(true));
        if rel.relationship_type != RelationshipType::Calls {
            continue;
        }
        if index.enhanced_graph
            && rel.annotations.get("local").and_then(Value::as_bool) == Some(true)
        {
            continue;
        }
        let Some((root, member)) = rel.target_symbol.split_once('.') else {
            continue;
        };
        let (root, member) = (root.to_owned(), member.to_owned());
        let class = if index.enhanced_graph {
            rel.source_symbol
                .rsplit('.')
                .nth(1)
                .unwrap_or_else(|| rel.source_symbol.split('.').next().unwrap_or_default())
                .to_owned()
        } else {
            rel.source_symbol
                .split('.')
                .next()
                .unwrap_or_default()
                .to_owned()
        };
        let mark = |rel: &mut Relationship, kind: &str, class: &str| {
            annotate_default(rel, "resolution", kind);
            annotate(rel, "call_kind", kind);
            annotate(rel, "resolved_member", member.clone());
            annotate(rel, "resolved_class", class.to_owned());
        };
        match root.as_str() {
            "this" => {
                if index.has_method(file, &class, &member) {
                    mark(rel, "instance_method", &class);
                } else if let Some(base) = inheritance.get(&class)
                    && let Some(found) = all_files
                        .clone()
                        .find(|&f| f != file && index.has_method(f, base, &member))
                {
                    mark(rel, "inherited_method", base);
                    rel.target_file = Some(index.files[found].clone());
                }
            }
            "super" => {
                if let Some(base) = inheritance.get(&class)
                    && let Some(found) = all_files
                        .clone()
                        .find(|&f| index.has_method(f, base, &member))
                {
                    mark(rel, "super_method", base);
                    rel.target_file = Some(index.files[found].clone());
                }
            }
            _ => {
                if index.enhanced_graph
                    && resolve_js_enhanced_method_guard(
                        index,
                        file,
                        bindings,
                        rel,
                        shadowed_root,
                        (&root, &member),
                    )
                {
                    continue;
                }
                if index.has_method(file, &root, &member) {
                    mark(rel, "class_method", &root);
                } else if let Some(&found) = index
                    .method_files
                    .iter()
                    .find(|&&f| index.has_method(f, &root, &member))
                {
                    mark(rel, "class_method", &root);
                    if rel.target_file.is_none() {
                        rel.target_file = Some(index.files[found].clone());
                    }
                }
            }
        }
    }
}

/// A path as `pathlib.PurePosixPath` holds it: no empty or `.` segments,
/// `..` kept.
#[derive(Debug, Clone, PartialEq, Eq)]
struct PyPath {
    absolute: bool,
    parts: Vec<String>,
}

impl PyPath {
    fn parse(text: &str) -> Self {
        Self {
            absolute: text.starts_with('/'),
            parts: text
                .split('/')
                .filter(|p| !p.is_empty() && *p != ".")
                .map(str::to_owned)
                .collect(),
        }
    }

    /// `str(path)`.
    fn render(&self) -> String {
        let joined = self.parts.join("/");
        if self.absolute {
            format!("/{joined}")
        } else if joined.is_empty() {
            ".".to_owned()
        } else {
            joined
        }
    }

    /// `path.parent`.
    fn parent(&self) -> Self {
        let mut parent = self.clone();
        parent.parts.pop();
        parent
    }

    /// `path / other`.
    fn join(&self, other: &str) -> Self {
        let other = Self::parse(other);
        if other.absolute {
            return other;
        }
        let mut joined = self.clone();
        joined.parts.extend(other.parts);
        joined
    }

    /// Python 3.12's `with_suffix(ext)`: the suffix is the name from its
    /// last dot, unless that dot leads or ends the name. `None` where Python
    /// raises (an empty name).
    fn with_suffix(&self, ext: &str) -> Option<String> {
        let name = self.parts.last()?;
        let stem = match name.rfind('.') {
            Some(i) if i > 0 && i < name.len() - 1 => &name[..i],
            _ => name.as_str(),
        };
        let mut changed = self.clone();
        *changed.parts.last_mut()? = format!("{stem}{ext}");
        Some(changed.render())
    }
}

/// `_resolve_import_path`: a relative specifier (`./`, `../`) as a file
/// that exists, trying the path itself, then `.js`, `.jsx`, `.mjs`, `.cjs`
/// in place of its suffix, then `index.js` / `index.jsx` in it as a
/// directory — first on the joined path, then on its resolved form.
///
/// Python quirk: the joined path keeps `..` (pathlib does not collapse it),
/// so `../x` is found as `dir/../x.js`, a string no file of the pass has;
/// such an import resolves only through the global export index.
///
/// Deliberate difference: Python asks the file system about any path,
/// following symlinks (`is_file`, `realpath`). Here a path is looked up
/// only inside `root` (the directory of the pass's files; `None` finds
/// nothing), one component at a time without following a symlink, and the
/// resolved form collapses `..` by name. Where no symlink is involved and
/// the path stays inside `root`, the answer is Python's; any other path is
/// not a file of the pass, so its import resolves through the global
/// export index as before.
///
/// With listed paths ([`Exists::Listed`]) a module exists when it is one of
/// them (a directory when one of them is under it), and a relative path's
/// `..` collapses too, so `../x` finds `x.js`: the listed paths never hold
/// `..`. Without a `..`, the answer is the one the disk gives for the same
/// files.
pub(super) fn resolve_import_path(
    from_file: &str,
    source_path: &str,
    exists: &Exists<'_>,
) -> Option<String> {
    if !(source_path.starts_with("./") || source_path.starts_with("../")) {
        return None;
    }
    if matches!(exists, Exists::Disk(None)) {
        return None;
    }
    let candidate = PyPath::parse(from_file).parent().join(source_path);
    let raw = candidate.render();
    let mut variants = vec![raw.clone()];
    if let Some(resolved) = exists.collapsed(&raw)
        && resolved != raw
    {
        variants.push(resolved);
    }
    for variant in variants {
        if exists.is_file(&variant) {
            return Some(variant);
        }
        let path = PyPath::parse(&variant);
        for ext in [".js", ".jsx", ".mjs", ".cjs"] {
            if let Some(p) = path.with_suffix(ext)
                && exists.is_file(&p)
            {
                return Some(p);
            }
        }
        if exists.is_dir(&variant) {
            for ext in [".js", ".jsx"] {
                let p = path.join(&format!("index{ext}")).render();
                if exists.is_file(&p) {
                    return Some(p);
                }
            }
        }
    }
    None
}

/// A relative path with `.` and `..` collapsed by name; `None` for an
/// absolute one, or one that climbs above its start.
fn collapse_relative(path: &str) -> Option<String> {
    if path.starts_with('/') {
        return None;
    }
    let mut parts: Vec<&str> = Vec::new();
    for name in path.split('/') {
        match name {
            "" | "." => {}
            ".." => {
                parts.pop()?;
            }
            _ => parts.push(name),
        }
    }
    Some(parts.join("/"))
}

/// The deepest directory that holds every one of `files` (absolute paths),
/// or `None` for no files or relative ones.
fn common_directory(files: &[String]) -> Option<String> {
    let mut common: Option<Vec<&str>> = None;
    for file in files {
        let directory = file
            .strip_prefix('/')?
            .rsplit_once('/')
            .map_or("", |(d, _)| d);
        let parts: Vec<&str> = directory.split('/').filter(|p| !p.is_empty()).collect();
        common = Some(match common {
            None => parts,
            Some(previous) => previous
                .iter()
                .zip(&parts)
                .take_while(|(a, b)| a == b)
                .map(|(a, _)| *a)
                .collect(),
        });
    }
    common.map(|parts| format!("/{}", parts.join("/")))
}

/// What the file system says about `path`, walked from `root` one name at a
/// time as the kernel would (`..` leaves a directory, a missing or
/// non-directory step fails), but never through a symlink and never above
/// `root`. `None` when the path is outside `root`, missing, or reached
/// through a symlink.
fn lstat_within(root: &str, path: &str) -> Option<std::fs::Metadata> {
    let rest = if root == "/" {
        path.strip_prefix('/')?
    } else {
        path.strip_prefix(root)?.strip_prefix('/')?
    };
    let mut current = std::path::PathBuf::from(root);
    let mut depth = 0usize;
    let mut meta = std::fs::symlink_metadata(&current).ok()?;
    if meta.file_type().is_symlink() {
        return None;
    }
    for name in rest.split('/') {
        match name {
            "" | "." => {}
            ".." => {
                // Leaving a directory: the step must be one, and inside root.
                if !meta.is_dir() || depth == 0 {
                    return None;
                }
                current.pop();
                depth -= 1;
                meta = std::fs::symlink_metadata(&current).ok()?;
            }
            _ => {
                if !meta.is_dir() {
                    return None;
                }
                current.push(name);
                depth += 1;
                meta = std::fs::symlink_metadata(&current).ok()?;
                if meta.file_type().is_symlink() {
                    return None;
                }
            }
        }
    }
    Some(meta)
}

/// `os.path.realpath` of an absolute path with no symlink on it: `.` and
/// `..` collapsed by name (`/..` is `/`). `None` for a relative path (its
/// resolved form is never a file of the pass).
fn collapse_parents(path: &str) -> Option<String> {
    let rest = path.strip_prefix('/')?;
    let mut parts: Vec<&str> = Vec::new();
    for name in rest.split('/') {
        match name {
            "" | "." => {}
            ".." => {
                parts.pop();
            }
            _ => parts.push(name),
        }
    }
    Some(format!("/{}", parts.join("/")))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pathlib_joins_and_suffixes() {
        let base = PyPath::parse("/a//b/./c.js").parent();
        assert_eq!(base.render(), "/a/b");
        assert_eq!(base.join("./x").render(), "/a/b/x");
        assert_eq!(base.join("../x/").render(), "/a/b/../x");
        assert_eq!(
            base.join("./x").with_suffix(".js").as_deref(),
            Some("/a/b/x.js")
        );
        assert_eq!(
            base.join("./x.min").with_suffix(".js").as_deref(),
            Some("/a/b/x.js")
        );
        assert_eq!(
            base.join("./.env").with_suffix(".js").as_deref(),
            Some("/a/b/.env.js")
        );
        assert_eq!(
            base.join("./x.").with_suffix(".js").as_deref(),
            Some("/a/b/x..js")
        );
        assert_eq!(
            base.join("..").with_suffix(".js").as_deref(),
            Some("/a/b/...js")
        );
        assert_eq!(PyPath::parse("/").with_suffix(".js"), None);
    }

    #[test]
    fn parent_segments_collapse_by_name() {
        assert_eq!(
            collapse_parents("/nonexistent-dwjs/a/../b").as_deref(),
            Some("/nonexistent-dwjs/b")
        );
        assert_eq!(collapse_parents("/..").as_deref(), Some("/"));
        assert_eq!(collapse_parents("a/../b"), None);
        assert_eq!(collapse_relative("a/./b/../c").as_deref(), Some("a/c"));
        assert_eq!(collapse_relative("a/../.."), None, "above its start");
        assert_eq!(collapse_relative("/a/b"), None);
    }

    /// Listed paths: a file is one of them, a directory holds one of them;
    /// nothing else exists, whatever the disk holds.
    #[test]
    fn listed_paths_are_all_that_exist() {
        let files = BTreeMap::from([
            ("src/a.js".to_owned(), b"".as_slice()),
            ("src/ui/index.js".to_owned(), b"".as_slice()),
            ("src/uix.js".to_owned(), b"".as_slice()),
        ]);
        let exists = Exists::Listed(&files);
        assert!(exists.is_file("src/a.js"));
        assert!(!exists.is_file("src/b.js"));
        assert!(exists.is_dir("src/ui"));
        assert!(exists.is_dir("src"));
        assert!(!exists.is_dir("src/u"), "a name prefix is no directory");
        assert!(!exists.is_dir("src/a.js"));
        assert!(!exists.is_file("Cargo.toml"), "the disk is never asked");
    }

    #[test]
    fn the_common_directory_of_the_files() {
        let files = |list: &[&str]| list.iter().map(|f| (*f).to_owned()).collect::<Vec<_>>();
        assert_eq!(
            common_directory(&files(&["/r/a/x.js", "/r/a/b/y.js", "/r/a/c/z.js"])).as_deref(),
            Some("/r/a")
        );
        assert_eq!(common_directory(&files(&["/x.js"])).as_deref(), Some("/"));
        assert_eq!(
            common_directory(&files(&["/r/a/x.js", "/s/y.js"])).as_deref(),
            Some("/")
        );
        assert_eq!(common_directory(&files(&["rel/x.js"])), None);
        assert_eq!(common_directory(&[]), None);
    }
}

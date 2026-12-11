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
        for p in parsed {
            results.push(p.result);
            method_returns.push(p.method_returns);
            class_fields.push(p.class_fields);
        }
        resolve_cross_file(
            files,
            &mut results,
            &method_returns,
            &class_fields,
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
            };
        }
        Err(error) => {
            return visitor::ParsedJavaFile {
                result: visitor::failed(path, os_error_text(&error, path)),
                method_returns: Vec::new(),
                class_fields: Vec::new(),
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
        }),
        Err(error) => visitor::ParsedJavaFile {
            result: visitor::failed(path, error),
            method_returns: Vec::new(),
            class_fields: Vec::new(),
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
    enhanced_graph: bool,
) {
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results, method_returns, class_fields);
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

fn enclosing_java_class<'a>(
    source_symbol: &'a str,
    known_classes: &HashSet<String>,
) -> Option<&'a str> {
    let mut parts: Vec<&str> = source_symbol.split('.').collect();
    while !parts.is_empty() {
        let last = parts.pop()?;
        if known_classes.contains(last) {
            return Some(last);
        }
    }
    None
}

fn nested_type_in_pkg<'a>(full_or_parent: &'a str, pkg: &str) -> Option<&'a str> {
    let stripped = if pkg.is_empty() {
        full_or_parent
    } else {
        full_or_parent
            .strip_prefix(pkg)
            .and_then(|rest| rest.strip_prefix('.'))?
    };
    stripped.contains('.').then_some(stripped)
}

#[allow(clippy::too_many_lines)]
fn strip_pkg_prefix<'a>(sym_name: &'a str, pkg: &str) -> &'a str {
    if !pkg.is_empty()
        && let Some(rest) = sym_name.strip_prefix(pkg).and_then(|r| r.strip_prefix('.'))
    {
        return rest;
    }
    sym_name
}

fn enclosing_java_type(
    source_symbol: &str,
    pkg: &str,
    known_classes: &HashSet<String>,
) -> Option<String> {
    let stripped = strip_pkg_prefix(source_symbol, pkg);
    let mut parts: Vec<&str> = stripped.split('.').collect();
    while !parts.is_empty() {
        let joined = parts.join(".");
        if known_classes.contains(&joined) {
            return Some(joined);
        }
        if let Some(last) = parts.last()
            && known_classes.contains(*last)
        {
            return Some((*last).to_owned());
        }
        parts.pop();
    }
    enclosing_java_class(source_symbol, known_classes).map(str::to_owned)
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
) {
    let mut file_packages: Vec<String> = vec![String::new(); files.len()];
    let mut pkg_types: HashMap<(String, String), usize> = HashMap::new();
    let mut bare_types: HashMap<String, Vec<usize>> = HashMap::new();
    let mut known_classes: HashSet<String> = HashSet::new();
    let mut class_methods: HashMap<(String, String), (String, usize)> = HashMap::new();
    let mut class_bases: HashMap<String, Vec<String>> = HashMap::new();
    let mut unique_method_returns: HashMap<(String, String), Option<String>> = HashMap::new();
    let mut all_class_fields: HashMap<(String, String), String> = HashMap::new();

    for (idx, (result, fields)) in results.iter().zip(class_fields.iter()).enumerate() {
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Enum
            ) {
                known_classes.insert(sym.name.clone());
                let pkg = sym.parent_symbol.as_deref().unwrap_or("");
                if file_packages[idx].is_empty()
                    && sym.scope == super::model::Scope::Class
                    && !pkg.is_empty()
                    && sym
                        .full_name
                        .as_deref()
                        .is_some_and(|f| f == format!("{pkg}.{}", sym.name))
                {
                    pkg.clone_into(&mut file_packages[idx]);
                }
                if !pkg.is_empty() {
                    pkg_types.insert((pkg.to_owned(), sym.name.clone()), idx);
                }
                bare_types.entry(sym.name.clone()).or_default().push(idx);
            }
        }
        if file_packages[idx].is_empty()
            && let Some(imp) = result
                .relationships
                .iter()
                .find(|r| r.relationship_type == RelationshipType::Imports)
        {
            file_packages[idx].clone_from(&imp.source_symbol);
        }
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Enum
            ) && let Some(full) = sym.full_name.as_deref()
                && !file_packages[idx].is_empty()
                && let Some(nested) = nested_type_in_pkg(full, &file_packages[idx])
            {
                known_classes.insert(nested.to_owned());
                pkg_types.insert((file_packages[idx].clone(), nested.to_owned()), idx);
            }
        }
        for (owner, fname, ftype) in fields {
            all_class_fields
                .entry((owner.clone(), fname.clone()))
                .or_insert_with(|| ftype.clone());
            let short = owner.rsplit('.').next().unwrap_or(owner);
            if short != owner {
                all_class_fields
                    .entry((short.to_owned(), fname.clone()))
                    .or_insert_with(|| ftype.clone());
            }
        }
    }

    let mut fq_types: HashMap<String, usize> = HashMap::new();
    for ((pkg, cls), &fidx) in &pkg_types {
        if !pkg.is_empty() {
            fq_types.insert(format!("{pkg}.{cls}"), fidx);
        }
    }

    for (idx, (result, rets)) in results.iter().zip(method_returns.iter()).enumerate() {
        let mut file_classes: Vec<&str> = result
            .symbols
            .iter()
            .filter(|s| {
                matches!(
                    s.symbol_type,
                    SymbolType::Class | SymbolType::Interface | SymbolType::Enum
                )
            })
            .map(|s| s.name.as_str())
            .collect();
        file_classes.sort_by_key(|c| std::cmp::Reverse(c.len()));
        for sym in &result.symbols {
            if matches!(
                sym.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            ) && let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
                && let Some(&cls) = file_classes
                    .iter()
                    .find(|&&c| parent_matches_type(parent, c))
            {
                let canonical = nested_type_in_pkg(parent, &file_packages[idx]).unwrap_or(cls);
                class_methods
                    .entry((canonical.to_owned(), sym.name.clone()))
                    .or_insert_with(|| (canonical.to_owned(), idx));
                class_methods
                    .entry((parent.to_owned(), sym.name.clone()))
                    .or_insert_with(|| (canonical.to_owned(), idx));
                if canonical == cls {
                    class_methods.insert((cls.to_owned(), sym.name.clone()), (cls.to_owned(), idx));
                } else {
                    class_methods
                        .entry((cls.to_owned(), sym.name.clone()))
                        .or_insert_with(|| (canonical.to_owned(), idx));
                }
            }
        }
        for (cls, meth, ret_opt) in rets {
            unique_method_returns
                .entry((cls.clone(), meth.clone()))
                .and_modify(|existing| {
                    if existing.as_ref() != ret_opt.as_ref() {
                        *existing = None;
                    }
                })
                .or_insert_with(|| ret_opt.clone());
            let short = cls.rsplit('.').next().unwrap_or(cls);
            if short != cls {
                unique_method_returns
                    .entry((short.to_owned(), meth.clone()))
                    .and_modify(|existing| {
                        if existing.as_ref() != ret_opt.as_ref() {
                            *existing = None;
                        }
                    })
                    .or_insert_with(|| ret_opt.clone());
            }
        }
        for rel in &result.relationships {
            if matches!(
                rel.relationship_type,
                RelationshipType::Inheritance | RelationshipType::Implementation
            ) {
                let sub_canon = strip_pkg_prefix(&rel.source_symbol, &file_packages[idx]);
                let sub_short = rel
                    .source_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&rel.source_symbol);
                let base_full = rel.target_symbol.as_str();
                let base_tail = base_full.rsplit('.').next().unwrap_or(base_full);
                for sub_key in [sub_canon, sub_short] {
                    if !sub_key.is_empty() && sub_key != base_full && sub_key != base_tail {
                        let entry = class_bases.entry(sub_key.to_owned()).or_default();
                        if !base_full.is_empty() && !entry.iter().any(|s| s == base_full) {
                            entry.push(base_full.to_owned());
                        }
                        if !base_tail.is_empty() && !entry.iter().any(|s| s == base_tail) {
                            entry.push(base_tail.to_owned());
                        }
                    }
                }
            }
        }
    }

    let collect_supertypes = |start: &str| -> Vec<String> {
        let mut bases = Vec::new();
        let mut seen = HashSet::new();
        let mut queue = VecDeque::new();
        seen.insert(start.to_owned());
        queue.push_back(start.to_owned());
        for _ in 0..MAX_INHERITANCE_HOPS {
            let level = queue.len();
            if level == 0 {
                break;
            }
            for _ in 0..level {
                if let Some(cur) = queue.pop_front()
                    && let Some(parents) = class_bases.get(&cur)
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

    // Per-file explicit, wildcard & static member imports
    let mut explicit_imports: Vec<HashMap<String, usize>> = vec![HashMap::new(); files.len()];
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
                let find_fq_cls = |fq: &str| -> Option<(String, usize)> {
                    if let Some(&fidx) = fq_types.get(fq) {
                        return Some((strip_pkg_prefix(fq, &file_packages[fidx]).to_owned(), fidx));
                    }
                    if let Some((pkg, cls)) = fq.rsplit_once('.')
                        && let Some(&fidx) = pkg_types.get(&(pkg.to_owned(), cls.to_owned()))
                    {
                        return Some((strip_pkg_prefix(fq, &file_packages[fidx]).to_owned(), fidx));
                    }
                    None
                };
                if is_wild {
                    if let Some((cls_in_pkg, fidx)) = find_fq_cls(tgt) {
                        static_wildcard_types[idx].push((cls_in_pkg, fidx));
                    }
                } else if let Some((owner_fq, member)) = tgt.rsplit_once('.')
                    && let Some((cls_in_pkg, fidx)) = find_fq_cls(owner_fq)
                {
                    static_member_imports[idx].insert(member.to_owned(), (cls_in_pkg, fidx));
                }
                continue;
            }
            if is_wild {
                wildcard_pkgs[idx].push(tgt.to_owned());
            } else if let Some((pkg, cls)) = tgt.rsplit_once('.') {
                if let Some(&fidx) = pkg_types.get(&(pkg.to_owned(), cls.to_owned())) {
                    explicit_imports[idx].insert(cls.to_owned(), fidx);
                } else {
                    // Static import `pkg.Cls.member` or package wildcard without `*`
                    if let Some((outer_pkg, outer_cls)) = pkg.rsplit_once('.')
                        && let Some(&fidx) =
                            pkg_types.get(&(outer_pkg.to_owned(), outer_cls.to_owned()))
                    {
                        explicit_imports[idx].insert(outer_cls.to_owned(), fidx);
                    }
                    wildcard_pkgs[idx].push(tgt.to_owned());
                }
            }
        }
    }

    let resolve_type_in_scope = |src_idx: usize, type_name: &str| -> Option<usize> {
        let own_pkg = &file_packages[src_idx];
        if !own_pkg.is_empty()
            && let Some(&fidx) = pkg_types.get(&(own_pkg.clone(), type_name.to_owned()))
        {
            return Some(fidx);
        }
        if let Some(&fidx) = fq_types.get(type_name) {
            return Some(fidx);
        }
        if let Some((pkg, cls)) = type_name.rsplit_once('.')
            && let Some(&fidx) = pkg_types.get(&(pkg.to_owned(), cls.to_owned()))
        {
            return Some(fidx);
        }
        for wpkg in &wildcard_pkgs[src_idx] {
            if let Some(&fidx) = pkg_types.get(&(wpkg.clone(), type_name.to_owned())) {
                return Some(fidx);
            }
        }
        if let Some((head, tail)) = type_name.split_once('.')
            && let Some(&fidx) = explicit_imports[src_idx].get(head)
            && !file_packages[fidx].is_empty()
        {
            let nested_pkg = format!("{}.{head}", file_packages[fidx]);
            if let Some(&nested_fidx) = pkg_types.get(&(nested_pkg, tail.to_owned())) {
                return Some(nested_fidx);
            }
        }
        let bare = type_name.rsplit('.').next().unwrap_or(type_name);
        if let Some(&fidx) = explicit_imports[src_idx].get(bare) {
            return Some(fidx);
        }
        if !own_pkg.is_empty()
            && let Some(&fidx) = pkg_types.get(&(own_pkg.clone(), bare.to_owned()))
        {
            return Some(fidx);
        }
        for wpkg in &wildcard_pkgs[src_idx] {
            if let Some(&fidx) = pkg_types.get(&(wpkg.clone(), bare.to_owned())) {
                return Some(fidx);
            }
        }
        let _ = &bare_types;
        None
    };

    let lookup_return_type = |cls_name: &str, meth_name: &str| -> Option<String> {
        if let Some(Some(ret)) =
            unique_method_returns.get(&(cls_name.to_owned(), meth_name.to_owned()))
        {
            return Some(ret.clone());
        }
        for sup in collect_supertypes(cls_name) {
            if let Some(Some(ret)) = unique_method_returns.get(&(sup, meth_name.to_owned())) {
                return Some(ret.clone());
            }
        }
        None
    };

    let lookup_field_type = |cls_name: &str, field_name: &str| -> Option<String> {
        if let Some(ft) = all_class_fields.get(&(cls_name.to_owned(), field_name.to_owned())) {
            return Some(ft.clone());
        }
        let short = cls_name.rsplit('.').next().unwrap_or(cls_name);
        if short != cls_name
            && let Some(ft) = all_class_fields.get(&(short.to_owned(), field_name.to_owned()))
        {
            return Some(ft.clone());
        }
        for sup in collect_supertypes(cls_name) {
            if let Some(ft) = all_class_fields.get(&(sup, field_name.to_owned())) {
                return Some(ft.clone());
            }
        }
        None
    };

    for (src_idx, result) in results.iter_mut().enumerate() {
        if result.symbols.is_empty() {
            continue;
        }
        let src_is_test = crate::linkers::tests::is_test_path(&files[src_idx]);
        for rel in &mut result.relationships {
            if rel.annotations.get("local").and_then(Value::as_bool) == Some(true) {
                rel.target_file = None;
                continue;
            }
            let tgt = rel.target_symbol.clone();
            if matches!(
                rel.relationship_type,
                RelationshipType::Creates
                    | RelationshipType::Inheritance
                    | RelationshipType::Implementation
                    | RelationshipType::References
                    | RelationshipType::Imports
            ) && let Some(fidx) = resolve_type_in_scope(src_idx, &tgt)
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
        let mut call_return_by_span: HashMap<String, String> = HashMap::new();
        for ri in call_indices {
            let rel = &mut result.relationships[ri];
            let inner_key = rel
                .annotations
                .remove("_inner_call_key")
                .and_then(|v| v.as_str().map(str::to_owned));
            let this_or_super_field = rel
                .annotations
                .remove("_this_or_super_field")
                .and_then(|v| v.as_str().map(str::to_owned));
            let field_recv_base = rel
                .annotations
                .remove("_field_recv_base")
                .and_then(|v| v.as_str().map(str::to_owned));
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
            let src_cls =
                enclosing_java_type(&rel.source_symbol, &file_packages[src_idx], &known_classes);
            let mut recv_cls_ann = rel
                .annotations
                .get("receiver_type")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .or_else(|| {
                    rel.annotations
                        .get("receiver_name")
                        .and_then(Value::as_str)
                        .filter(|s| known_classes.contains(*s))
                        .map(str::to_owned)
                });
            if recv_cls_ann.is_none()
                && !tgt.contains('.')
                && let Some(ref key) = inner_key
                && let Some(ret_ty) = call_return_by_span.get(key)
            {
                recv_cls_ann = Some(ret_ty.clone());
                rel.annotations
                    .insert("receiver_type".to_owned(), Value::String(ret_ty.clone()));
            }
            if recv_cls_ann.is_none()
                && !tgt.contains('.')
                && let Some(ref fld) = this_or_super_field
                && let Some(ref sc) = src_cls
            {
                let found = if let Some(super_fld) = fld.strip_prefix("super:") {
                    collect_supertypes(sc)
                        .into_iter()
                        .find_map(|sup| lookup_field_type(&sup, super_fld))
                } else {
                    lookup_field_type(sc, fld)
                };
                if let Some(fty) = found {
                    recv_cls_ann = Some(fty.clone());
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(fty));
                }
            }
            if recv_cls_ann.is_none()
                && !tgt.contains('.')
                && let Some(ref spec) = field_recv_base
            {
                let found = if let Some(rest) = spec.strip_prefix("@ident:")
                    && let Some((base_ident, fname)) = rest.split_once(':')
                {
                    let base_ty = src_cls
                        .as_deref()
                        .and_then(|sc| lookup_field_type(sc, base_ident))
                        .or_else(|| {
                            static_member_imports[src_idx]
                                .get(base_ident)
                                .and_then(|(oc, _)| lookup_field_type(oc, base_ident))
                        })
                        .or_else(|| {
                            static_wildcard_types[src_idx]
                                .iter()
                                .find_map(|(oc, _)| lookup_field_type(oc, base_ident))
                        })
                        .or_else(|| {
                            known_classes
                                .contains(base_ident)
                                .then(|| base_ident.to_owned())
                        });
                    base_ty.and_then(|bt| lookup_field_type(&bt, fname))
                } else if let Some((base_ty, fname)) = spec.split_once(':') {
                    lookup_field_type(base_ty, fname)
                } else {
                    None
                };
                if let Some(fty) = found {
                    recv_cls_ann = Some(fty.clone());
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(fty));
                }
            }
            if recv_cls_ann.is_none()
                && recv_kind == "name"
                && let Some(rname) = recv_prefix.as_deref()
            {
                let found = src_cls
                    .as_deref()
                    .and_then(|sc| lookup_field_type(sc, rname))
                    .or_else(|| {
                        static_member_imports[src_idx]
                            .get(rname)
                            .and_then(|(oc, _)| lookup_field_type(oc, rname))
                    })
                    .or_else(|| {
                        static_wildcard_types[src_idx]
                            .iter()
                            .find_map(|(oc, _)| lookup_field_type(oc, rname))
                    });
                if let Some(fty) = found {
                    recv_cls_ann = Some(fty.clone());
                    rel.annotations
                        .insert("receiver_type".to_owned(), Value::String(fty));
                }
            }

            let mut resolved_in_linker = false;
            let mut resolved_owner_cls: Option<String> = None;
            let mut resolved_meth_name: Option<String> = None;

            let lookup_cls_method = |cls_cand: &str, meth: &str| -> Option<(String, usize)> {
                let allowed_direct = resolve_type_in_scope(src_idx, cls_cand);
                let tail_cls = cls_cand.rsplit('.').next().unwrap_or(cls_cand);
                let direct_hit = class_methods
                    .get(&(cls_cand.to_owned(), meth.to_owned()))
                    .filter(|(_, f)| {
                        (allowed_direct.is_none_or(|af| *f == af) || *f == src_idx)
                            && (src_is_test || !crate::linkers::tests::is_test_path(&files[*f]))
                    })
                    .cloned()
                    .or_else(|| {
                        (!cls_cand.contains('.') && tail_cls == cls_cand).then_some(())?;
                        None
                    })
                    .or_else(|| {
                        (tail_cls != cls_cand)
                            .then(|| class_methods.get(&(tail_cls.to_owned(), meth.to_owned())))
                            .flatten()
                            .filter(|(_, f)| {
                                (allowed_direct.is_none_or(|af| *f == af) || *f == src_idx)
                                    && (src_is_test
                                        || !crate::linkers::tests::is_test_path(&files[*f]))
                            })
                            .cloned()
                    });
                if direct_hit.is_some() {
                    return direct_hit;
                }
                for sup in collect_supertypes(cls_cand) {
                    if let Some(hit) = class_methods
                        .get(&(sup, meth.to_owned()))
                        .filter(|(_, f)| {
                            src_is_test || !crate::linkers::tests::is_test_path(&files[*f])
                        })
                        .cloned()
                    {
                        return Some(hit);
                    }
                }
                if tail_cls != cls_cand {
                    for sup in collect_supertypes(tail_cls) {
                        if let Some(hit) = class_methods
                            .get(&(sup, meth.to_owned()))
                            .filter(|(_, f)| {
                                src_is_test || !crate::linkers::tests::is_test_path(&files[*f])
                            })
                            .cloned()
                        {
                            return Some(hit);
                        }
                    }
                }
                None
            };

            if let Some((left, meth)) = tgt.rsplit_once('.') {
                let cls_cand = recv_cls_ann.as_deref().unwrap_or(left);
                if let Some((def_cls, fidx)) = lookup_cls_method(cls_cand, meth) {
                    rel.target_symbol = format!("{def_cls}.{meth}");
                    if fidx != src_idx {
                        rel.target_file = Some(files[fidx].clone());
                    }
                    resolved_in_linker = true;
                    resolved_owner_cls = Some(def_cls);
                    resolved_meth_name = Some(meth.to_owned());
                } else if let Some(fidx) = resolve_type_in_scope(src_idx, cls_cand)
                    && (src_is_test || !crate::linkers::tests::is_test_path(&files[fidx]))
                {
                    if left == meth {
                        left.clone_into(&mut rel.target_symbol);
                    }
                    if fidx != src_idx {
                        rel.target_file = Some(files[fidx].clone());
                    }
                    resolved_in_linker = true;
                }
            } else if let Some(ref cls) = recv_cls_ann.clone().or_else(|| {
                matches!(recv_kind.as_str(), "" | "none" | "this" | "super")
                    .then_some(src_cls.clone())
                    .flatten()
            }) {
                let hit = if recv_kind == "super" {
                    collect_supertypes(cls).into_iter().find_map(|sup| {
                        class_methods
                            .get(&(sup, tgt.clone()))
                            .filter(|(_, f)| {
                                src_is_test || !crate::linkers::tests::is_test_path(&files[*f])
                            })
                            .cloned()
                    })
                } else {
                    lookup_cls_method(cls, &tgt)
                        .or_else(|| {
                            (recv_kind == "none")
                                .then(|| static_member_imports[src_idx].get(&tgt).cloned())
                                .flatten()
                                .and_then(|(oc, _)| lookup_cls_method(&oc, &tgt))
                        })
                        .or_else(|| {
                            (recv_kind == "none")
                                .then(|| {
                                    static_wildcard_types[src_idx]
                                        .iter()
                                        .find_map(|(oc, _)| lookup_cls_method(oc, &tgt))
                                })
                                .flatten()
                        })
                };
                if let Some((def_cls, fidx)) = hit {
                    rel.target_symbol = format!("{def_cls}.{tgt}");
                    if fidx != src_idx {
                        rel.target_file = Some(files[fidx].clone());
                    }
                    resolved_in_linker = true;
                    resolved_owner_cls = Some(def_cls);
                    resolved_meth_name = Some(tgt.clone());
                }
            } else if recv_kind == "none"
                && !tgt.contains('.')
                && let Some((def_cls, fidx)) = static_member_imports[src_idx]
                    .get(&tgt)
                    .and_then(|(oc, _)| lookup_cls_method(oc, &tgt))
                    .or_else(|| {
                        static_wildcard_types[src_idx]
                            .iter()
                            .find_map(|(oc, _)| lookup_cls_method(oc, &tgt))
                    })
            {
                rel.target_symbol = format!("{def_cls}.{tgt}");
                if fidx != src_idx {
                    rel.target_file = Some(files[fidx].clone());
                }
                resolved_in_linker = true;
                resolved_owner_cls = Some(def_cls);
                resolved_meth_name = Some(tgt.clone());
            }

            if !resolved_in_linker
                && recv_cls_ann.is_none()
                && !matches!(recv_kind.as_str(), "" | "none" | "this" | "super")
            {
                rel.target_file = None;
                rel.annotations
                    .insert("unresolved_receiver".to_owned(), Value::Bool(true));
                if !rel.target_symbol.contains('.')
                    && let Some(pfx) = recv_prefix
                        .as_deref()
                        .filter(|p| is_clean_dotted_java_ident(p))
                {
                    rel.target_symbol = format!("{pfx}.{tgt}");
                }
            }

            if let (Some(def_cls), Some(meth), Some(rng)) =
                (resolved_owner_cls, resolved_meth_name, rel.source_range)
                && let Some(ret_ty) = lookup_return_type(&def_cls, &meth)
            {
                call_return_by_span.insert(
                    format!(
                        "{}:{}:{}:{}",
                        rng.start.line, rng.start.column, rng.end.line, rng.end.column
                    ),
                    ret_ty,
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

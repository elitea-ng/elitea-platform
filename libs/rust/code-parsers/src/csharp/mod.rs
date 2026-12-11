//! The C# parser: the Python `CSharpVisitorParser`
//! (`csharp_visitor_parser.py`).
//!
//! A file is read as the Java parser reads it — strict UTF-8 (one invalid
//! byte fails the whole file), universal newlines, and positions that count
//! newlines by code point but columns by byte — so it shares
//! `java::source::Source`.
//!
//! Two passes, as Python's `parse_multiple_files`:
//!
//! 1. every file alone (`visitor`), in parallel;
//! 2. over the files that produced symbols, in the caller's sorted order:
//!    fill `_global_class_locations` (class, interface, struct and enum
//!    name → file, the LAST file wins) and `_global_method_locations`
//!    (method name → every `(type, file)` whose type name is a SUBSTRING of
//!    the method's parent), then point `calls`, `creates`, `inheritance`,
//!    `implementation`, `imports` and `references` at another file when the
//!    registry places their target there.
//!
//! The registries are keyed by the bare name (no namespace), so a partial
//! class split over files is registered to its last file, and two
//! namespaces that define `Result` share one entry — the Python behaviour,
//! kept because the graph gate compares with it.
//!
//! Python's C# parser does not call `BaseParser.validate_result`, so
//! neither does this one: duplicate relationships are kept.
//!
//! One difference is deliberate, as for Java: Python walks the tree
//! recursively under its default recursion limit (1000 frames), so a file
//! nested some 450 levels deep (a long string concatenation) fails whole
//! with `maximum recursion depth exceeded` and no symbols. The exact depth
//! depends on the caller's own stack, so it cannot be reproduced; this
//! parser parses such a file normally, on a large worker stack, up to
//! `limits::MAX_TREE_DEPTH` tree levels (deeper, the file fails alone with
//! `maximum recursion depth exceeded`).
//!
//! The grammar is the language pack's, but the runtime is not: the pinned
//! `tree-sitter` 0.27 recovers from some syntax errors differently from the
//! runtime Python uses (the change is in 0.26.13; 0.26.12 gives Python's
//! trees). Where an `#if` splits a statement into an ERROR node, a call
//! whose "callee" is a stretch of recovered text can differ — one file of
//! Newtonsoft.Json's 951.

mod visitor;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::java::os_error_text;
use super::java::source::Source;
use super::limits;
use super::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use crate::input::Sources;
use rayon::prelude::*;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};

/// Maximum inheritance/interface hops followed when resolving inherited C# methods.
pub const MAX_INHERITANCE_HOPS: usize = 8;

/// The C# [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct CSharpParser;

/// Worker stack for the recursive walk: a long string concatenation nests
/// the tree deeply.
const WORKER_STACK: usize = 64 * 1024 * 1024;

impl LanguageParser for CSharpParser {
    fn language(&self) -> &'static str {
        "csharp"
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
        let mut results = match limits::on_worker_pool("C#", WORKER_STACK, parse_all) {
            Ok(results) => results,
            Err(error) => {
                return files
                    .iter()
                    .map(|f| (f.clone(), visitor::failed(f, error.clone())))
                    .collect();
            }
        };
        resolve_cross_file(files, &mut results, options.enhanced_graph);
        files.iter().cloned().zip(results).collect()
    }
}

/// Read and parse one file as `parse_file` does: a missing file is
/// `File not found: …`, any other failure (an invalid UTF-8 byte above all)
/// is the exception text.
fn parse_path(path: &str, sources: Sources<'_>, options: ParseOptions) -> ParseResult {
    let bytes = match sources.read(path) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            return visitor::failed(path, format!("File not found: {path}"));
        }
        Err(error) => return visitor::failed(path, os_error_text(&error, path)),
    };
    match Source::decode_with(&bytes, options.exact_offsets) {
        Ok(source) => limits::with_output_budget(|| {
            visitor::parse_source_with(path, &source, options.enhanced_graph)
        })
        .unwrap_or_else(|error| visitor::failed(path, error)),
        Err(error) => visitor::failed(path, error),
    }
}

/// The two cross-file registries. Values are indexes into the file list.
#[derive(Default)]
struct Registries<'r> {
    /// Type name → file; last wins.
    classes: HashMap<&'r str, usize>,
    /// Method name → `(type name, file)`, in registration order, with
    /// repeats.
    methods: HashMap<&'r str, Vec<(&'r str, usize)>>,
}

/// `_extract_global_symbols` then `_enhance_cross_file_relationships` over
/// `results`, which are in `files`' order.
fn resolve_cross_file(files: &[String], results: &mut [ParseResult], enhanced_graph: bool) {
    if enhanced_graph {
        resolve_cross_file_enhanced(files, results);
        return;
    }
    let mut registries = Registries::default();
    for (index, result) in results.iter().enumerate() {
        for symbol in &result.symbols {
            if !matches!(
                symbol.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Struct | SymbolType::Enum
            ) {
                continue;
            }
            registries.classes.insert(symbol.name.as_str(), index);
            // Python quirk: `sym.name in s.parent_symbol` is a substring
            // test, so `Todo`'s methods include `TodoItem`'s, and a type
            // whose name occurs in the namespace claims every method.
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
            result
                .relationships
                .iter()
                .map(|r| enhance(r, index, &registries))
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

/// What `_enhance_relationship` changes on one relationship.
struct Update {
    target_file: usize,
    /// A bare call resolved to `Type.method`.
    target_symbol: Option<String>,
    /// Python rebuilds `calls`, `imports` and `references` without their
    /// annotations (a constructor chain, a `global` or alias import, a
    /// parameter context are lost); confidence and weight are 1 for all of
    /// them before and after.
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
/// file. Python looks up the target's FIRST dotted segment for creations,
/// supertypes and references, the LAST for imports, and everything before
/// the last dot for a dotted call (so `a.B.C` looks up `a.B` and finds
/// nothing). A bare call takes the first registered type in another file —
/// not the imported one, unlike Java.
fn enhance(
    relationship: &Relationship,
    index: usize,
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
    let first_segment = target.split('.').next().unwrap_or(target);
    match relationship.relationship_type {
        RelationshipType::Creates
        | RelationshipType::Inheritance
        | RelationshipType::Implementation => other_file(first_segment).map(|f| plain(f, false)),
        RelationshipType::References => other_file(first_segment).map(|f| plain(f, true)),
        RelationshipType::Imports => target
            .rsplit_once('.')
            .and_then(|(_, class)| other_file(class))
            .map(|f| plain(f, true)),
        RelationshipType::Calls => {
            if let Some((class, _)) = target.rsplit_once('.') {
                return other_file(class).map(|f| plain(f, true));
            }
            let &(class, file) = registries
                .methods
                .get(target)?
                .iter()
                .find(|&&(_, file)| file != index)?;
            Some(Update {
                target_file: file,
                target_symbol: Some(format!("{class}.{target}")),
                clear_annotations: true,
            })
        }
        _ => None,
    }
}

fn parent_matches_type(parent: &str, type_name: &str) -> bool {
    parent == type_name || parent.ends_with(&format!(".{type_name}"))
}

fn clean_cs_type_name(raw: &str) -> &str {
    let base = raw.split('<').next().unwrap_or(raw).trim();
    base.trim_end_matches('?').trim_end_matches("[]").trim()
}

fn enclosing_cs_class<'a>(
    source_symbol: &'a str,
    known_types: &HashSet<String>,
) -> Option<&'a str> {
    let mut parts: Vec<&str> = source_symbol.split('.').collect();
    while !parts.is_empty() {
        let last = parts.pop()?;
        if known_types.contains(last) {
            return Some(last);
        }
    }
    None
}

#[derive(Clone)]
struct ExtMethodEntry {
    ext_cls: String,
    ext_ns: String,
    recv_param_type: String,
    file_idx: usize,
}

fn is_generic_type_param_name(ty: &str) -> bool {
    !ty.is_empty()
        && ty.starts_with('T')
        && (ty.len() == 1 || ty.as_bytes().get(1).is_some_and(u8::is_ascii_uppercase))
}

fn is_ext_ns_in_scope(
    ext_ns: &str,
    src_ns: &str,
    file_usings: &[String],
    global_usings: &[String],
) -> bool {
    if ext_ns.is_empty() {
        return true;
    }
    if src_ns == ext_ns || src_ns.starts_with(&format!("{ext_ns}.")) {
        return true;
    }
    file_usings.iter().any(|u| u == ext_ns) || global_usings.iter().any(|u| u == ext_ns)
}

fn collect_reachable_types(start: &str, graph: &HashMap<String, Vec<String>>) -> Vec<String> {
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
                && let Some(parents) = graph.get(&cur)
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
}

#[allow(clippy::too_many_lines)]
fn resolve_cross_file_enhanced(files: &[String], results: &mut [ParseResult]) {
    let mut file_namespaces: Vec<String> = vec![String::new(); files.len()];
    let mut ns_types: HashMap<(String, String), Vec<usize>> = HashMap::new();
    let mut known_types: HashSet<String> = HashSet::new();
    let mut concrete_classes: HashSet<String> = HashSet::new();
    let mut interface_types: HashSet<String> = HashSet::new();
    let mut class_methods: HashMap<(String, String), (String, usize)> = HashMap::new();
    let mut class_base_classes: HashMap<String, Vec<String>> = HashMap::new();
    let mut class_all_supertypes: HashMap<String, Vec<String>> = HashMap::new();
    let mut property_types: HashMap<(String, String), String> = HashMap::new();
    let mut method_return_types: HashMap<(String, String), String> = HashMap::new();
    let mut extension_methods: HashMap<String, Vec<ExtMethodEntry>> = HashMap::new();
    let mut global_usings: Vec<String> = Vec::new();
    let mut file_usings: Vec<Vec<String>> = vec![Vec::new(); files.len()];

    for (idx, result) in results.iter().enumerate() {
        for sym in &result.symbols {
            if sym.symbol_type == SymbolType::Namespace && file_namespaces[idx].is_empty() {
                let ns = sym.full_name.as_deref().unwrap_or(&sym.name);
                if !ns.is_empty() {
                    ns.clone_into(&mut file_namespaces[idx]);
                }
            }
            if matches!(
                sym.symbol_type,
                SymbolType::Class | SymbolType::Interface | SymbolType::Struct | SymbolType::Enum
            ) {
                known_types.insert(sym.name.clone());
                if matches!(sym.symbol_type, SymbolType::Class | SymbolType::Struct) {
                    concrete_classes.insert(sym.name.clone());
                } else if sym.symbol_type == SymbolType::Interface {
                    interface_types.insert(sym.name.clone());
                }
                let ns = sym.parent_symbol.as_deref().unwrap_or("");
                if file_namespaces[idx].is_empty()
                    && !ns.is_empty()
                    && sym
                        .full_name
                        .as_deref()
                        .is_some_and(|f| f == format!("{ns}.{}", sym.name))
                {
                    ns.clone_into(&mut file_namespaces[idx]);
                }
                ns_types
                    .entry((ns.to_owned(), sym.name.clone()))
                    .or_default()
                    .push(idx);
            }
        }
        for rel in &result.relationships {
            if rel.relationship_type == RelationshipType::Imports {
                let is_global = rel
                    .annotations
                    .get("global")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                if is_global {
                    global_usings.push(rel.target_symbol.clone());
                } else {
                    file_usings[idx].push(rel.target_symbol.clone());
                }
            }
        }
    }

    for (idx, result) in results.iter().enumerate() {
        let mut file_classes: Vec<&str> = result
            .symbols
            .iter()
            .filter(|s| {
                matches!(
                    s.symbol_type,
                    SymbolType::Class
                        | SymbolType::Interface
                        | SymbolType::Struct
                        | SymbolType::Enum
                )
            })
            .map(|s| s.name.as_str())
            .collect();
        file_classes.sort_by_key(|c| std::cmp::Reverse(c.len()));

        for sym in &result.symbols {
            if matches!(sym.symbol_type, SymbolType::Property | SymbolType::Field)
                && let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
                && let Some(&cls) = file_classes
                    .iter()
                    .find(|&&c| parent_matches_type(parent, c))
                && let Some(ret) = sym
                    .metadata
                    .get("unwrapped_return_type")
                    .and_then(Value::as_str)
                    .or(sym.return_type.as_deref())
            {
                let clean = clean_cs_type_name(ret);
                if !clean.is_empty() {
                    property_types
                        .entry((cls.to_owned(), sym.name.clone()))
                        .or_insert_with(|| clean.to_owned());
                }
            }
            if matches!(
                sym.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            ) && let Some(parent) = sym.parent_symbol.as_deref().filter(|p| !p.is_empty())
                && let Some(&cls) = file_classes
                    .iter()
                    .find(|&&c| parent_matches_type(parent, c))
            {
                let is_explicit = sym
                    .metadata
                    .get("is_explicit_iface_impl")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                let meth_name = if sym.symbol_type == SymbolType::Constructor {
                    cls.to_owned()
                } else {
                    sym.name.clone()
                };
                if !is_explicit {
                    class_methods
                        .entry((cls.to_owned(), meth_name.clone()))
                        .or_insert_with(|| (cls.to_owned(), idx));
                }
                if sym.symbol_type == SymbolType::Method
                    && let Some(ret) = sym
                        .metadata
                        .get("unwrapped_return_type")
                        .and_then(Value::as_str)
                        .or(sym.return_type.as_deref())
                {
                    let clean = clean_cs_type_name(ret);
                    if !clean.is_empty() && clean != "void" && clean != "Task" {
                        method_return_types
                            .entry((cls.to_owned(), meth_name))
                            .or_insert_with(|| clean.to_owned());
                    }
                }
                if sym.symbol_type == SymbolType::Method
                    && sym
                        .metadata
                        .get("is_extension")
                        .and_then(Value::as_bool)
                        .unwrap_or(false)
                {
                    let recv_param = sym
                        .metadata
                        .get("extension_receiver_type")
                        .and_then(Value::as_str)
                        .map_or("", clean_cs_type_name)
                        .to_owned();
                    let ext_ns = parent
                        .strip_suffix(&format!(".{cls}"))
                        .unwrap_or("")
                        .to_owned();
                    extension_methods
                        .entry(sym.name.clone())
                        .or_default()
                        .push(ExtMethodEntry {
                            ext_cls: cls.to_owned(),
                            ext_ns,
                            recv_param_type: recv_param,
                            file_idx: idx,
                        });
                }
            }
        }
        for rel in &result.relationships {
            if matches!(
                rel.relationship_type,
                RelationshipType::Inheritance | RelationshipType::Implementation
            ) {
                let sub = clean_cs_type_name(
                    rel.source_symbol
                        .rsplit('.')
                        .next()
                        .unwrap_or(&rel.source_symbol),
                )
                .to_owned();
                let sup = clean_cs_type_name(
                    rel.target_symbol
                        .rsplit('.')
                        .next()
                        .unwrap_or(&rel.target_symbol),
                )
                .to_owned();
                if !sub.is_empty() && !sup.is_empty() && sub != sup {
                    if rel.relationship_type == RelationshipType::Inheritance {
                        class_base_classes
                            .entry(sub.clone())
                            .or_default()
                            .push(sup.clone());
                    }
                    class_all_supertypes.entry(sub).or_default().push(sup);
                }
            }
        }
    }

    let collect_base_classes =
        |start: &str| -> Vec<String> { collect_reachable_types(start, &class_base_classes) };
    let collect_supertypes =
        |start: &str| -> Vec<String> { collect_reachable_types(start, &class_all_supertypes) };

    let resolve_cs_type =
        |src_idx: usize, src_cls: Option<&str>, raw_type: &str| -> Option<usize> {
            let cleaned = clean_cs_type_name(raw_type);
            if cleaned.is_empty() {
                return None;
            }
            let pick = |files_list: &[usize]| -> Option<usize> {
                files_list
                    .iter()
                    .copied()
                    .find(|&f| f != src_idx)
                    .or_else(|| files_list.first().copied())
            };
            if let Some((ns, cls)) = cleaned.rsplit_once('.')
                && let Some(list) = ns_types.get(&(ns.to_owned(), cls.to_owned()))
            {
                return pick(list);
            }
            let bare = cleaned.rsplit('.').next().unwrap_or(cleaned);
            // 0. Enclosing class nested types (e.g. `SelectTryResult` inside `LinqSelectExtensions`)
            if let Some(cls) = src_cls
                && !file_namespaces[src_idx].is_empty()
                && let Some(list) = ns_types.get(&(
                    format!("{}.{cls}", file_namespaces[src_idx]),
                    bare.to_owned(),
                ))
            {
                return pick(list);
            }
            // 1. Walk own namespace and enclosing parent namespaces (C# lexical scoping)
            let mut cur_ns = file_namespaces[src_idx].as_str();
            while !cur_ns.is_empty() {
                if let Some(list) = ns_types.get(&(cur_ns.to_owned(), bare.to_owned())) {
                    return pick(list);
                }
                cur_ns = cur_ns.rsplit_once('.').map_or("", |(head, _)| head);
            }
            // 2. Explicit `using Ns;` in this file
            for ns in &file_usings[src_idx] {
                if let Some(list) = ns_types.get(&(ns.clone(), bare.to_owned())) {
                    return pick(list);
                }
            }
            // 3. Corpus-wide `global using Ns;`
            for ns in &global_usings {
                if let Some(list) = ns_types.get(&(ns.clone(), bare.to_owned())) {
                    return pick(list);
                }
            }
            // 4. Global (namespace-less) types (e.g. `OrderServices`)
            if let Some(list) = ns_types.get(&(String::new(), bare.to_owned())) {
                return pick(list);
            }
            None
        };

    for (src_idx, result) in results.iter_mut().enumerate() {
        if result.symbols.is_empty() {
            continue;
        }
        let is_test = files[src_idx].ends_with("Tests.cs") || files[src_idx].ends_with("Test.cs");
        for rel in &mut result.relationships {
            let mut tgt = rel.target_symbol.clone();
            let src_cls = enclosing_cs_class(&rel.source_symbol, &known_types).map(str::to_owned);
            match rel.relationship_type {
                RelationshipType::Creates
                | RelationshipType::Inheritance
                | RelationshipType::Implementation
                | RelationshipType::Composition
                | RelationshipType::Aggregation
                | RelationshipType::References => {
                    let first = clean_cs_type_name(tgt.split('.').next().unwrap_or(&tgt));
                    if let Some(fidx) = resolve_cs_type(src_idx, src_cls.as_deref(), &tgt)
                        .or_else(|| resolve_cs_type(src_idx, src_cls.as_deref(), first))
                        && (fidx != src_idx
                            || matches!(
                                rel.relationship_type,
                                RelationshipType::Composition | RelationshipType::Aggregation
                            ))
                        && (is_test || !files[fidx].ends_with("Tests.cs"))
                    {
                        rel.target_file = Some(files[fidx].clone());
                    }
                }
                RelationshipType::Imports => {
                    if let Some((ns, cls)) = tgt.rsplit_once('.')
                        && let Some(list) = ns_types.get(&(ns.to_owned(), cls.to_owned()))
                        && let Some(&fidx) = list.iter().find(|&&f| f != src_idx)
                    {
                        rel.target_file = Some(files[fidx].clone());
                    }
                }
                RelationshipType::Calls => {
                    if rel
                        .annotations
                        .get("unresolved_receiver")
                        .and_then(Value::as_bool)
                        .unwrap_or(false)
                    {
                        rel.target_file = None;
                        continue;
                    }
                    // Rewrite 2-hop property chains (`services.Queries.GetOrderAsync` or
                    // `_orderRepository.UnitOfWork.SaveEntitiesAsync`) and call-return `var` locals.
                    if let (Some(chain_base), Some(chain_member)) = (
                        rel.annotations
                            .get("receiver_chain_base")
                            .and_then(Value::as_str)
                            .map(str::to_owned),
                        rel.annotations
                            .get("receiver_chain_member")
                            .and_then(Value::as_str)
                            .map(str::to_owned),
                    ) {
                        let prop_ty = property_types
                            .get(&(chain_base.clone(), chain_member.clone()))
                            .cloned()
                            .or_else(|| {
                                collect_supertypes(&chain_base).into_iter().find_map(|sup| {
                                    property_types.get(&(sup, chain_member.clone())).cloned()
                                })
                            });
                        if let Some(pt) = prop_ty
                            && let Some((_, meth)) = tgt.rsplit_once('.')
                        {
                            tgt = format!("{pt}.{meth}");
                            rel.target_symbol.clone_from(&tgt);
                        }
                    } else if let Some(init_call) = rel
                        .annotations
                        .get("receiver_init_call")
                        .and_then(Value::as_str)
                        .map(str::to_owned)
                    {
                        let ret_ty = if let Some((c, m)) = init_call.rsplit_once('.') {
                            method_return_types
                                .get(&(c.to_owned(), m.to_owned()))
                                .cloned()
                                .or_else(|| {
                                    collect_supertypes(c).into_iter().find_map(|sup| {
                                        method_return_types.get(&(sup, m.to_owned())).cloned()
                                    })
                                })
                        } else if let Some(cls) = src_cls.as_deref() {
                            let search_bases = if concrete_classes.contains(cls)
                                && !interface_types.contains(cls)
                            {
                                collect_base_classes(cls)
                            } else {
                                collect_supertypes(cls)
                            };
                            method_return_types
                                .get(&(cls.to_owned(), init_call.clone()))
                                .cloned()
                                .or_else(|| {
                                    search_bases.into_iter().find_map(|sup| {
                                        method_return_types.get(&(sup, init_call.clone())).cloned()
                                    })
                                })
                        } else {
                            None
                        };
                        if let Some(rt) = ret_ty
                            && let Some((_, meth)) = tgt.rsplit_once('.')
                        {
                            tgt = format!("{rt}.{meth}");
                            rel.target_symbol.clone_from(&tgt);
                        }
                    }

                    let chain = rel
                        .annotations
                        .get("constructor_chain")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_owned();

                    if chain == "base"
                        && let Some(cls) = src_cls.as_deref()
                        && let Some(base) = collect_base_classes(cls).into_iter().next()
                        && let Some((def_cls, fidx)) =
                            class_methods.get(&(base.clone(), base.clone()))
                    {
                        rel.target_symbol = format!("{def_cls}.{def_cls}");
                        if *fidx != src_idx {
                            rel.target_file = Some(files[*fidx].clone());
                        }
                        continue;
                    }

                    let is_member_access = rel
                        .annotations
                        .get("is_member_access")
                        .and_then(Value::as_bool)
                        .unwrap_or(false);

                    if let Some((left, meth)) = tgt.rsplit_once('.') {
                        if matches!(left, "this" | "base") {
                            if let Some(cls) = src_cls.as_deref() {
                                let mut hit = if left == "base" {
                                    None
                                } else {
                                    class_methods
                                        .get(&(cls.to_owned(), meth.to_owned()))
                                        .cloned()
                                };
                                if hit.is_none() {
                                    let bases = if left == "base" {
                                        collect_base_classes(cls)
                                    } else {
                                        collect_supertypes(cls)
                                    };
                                    for sup in bases {
                                        if let Some(m) = class_methods.get(&(sup, meth.to_owned()))
                                        {
                                            hit = Some(m.clone());
                                            break;
                                        }
                                    }
                                }
                                if let Some((def_cls, fidx)) = hit {
                                    rel.target_symbol = format!("{def_cls}.{meth}");
                                    if fidx != src_idx {
                                        rel.target_file = Some(files[fidx].clone());
                                    }
                                } else if left == "base" {
                                    rel.target_file = None;
                                    rel.target_symbol = format!("<external_base>.{meth}");
                                }
                            } else if left == "base" {
                                rel.target_file = None;
                                rel.target_symbol = format!("<external_base>.{meth}");
                            }
                            continue;
                        }
                        let mut matched_method: Option<(String, usize)> = None;
                        if let Some(af) = resolve_cs_type(src_idx, src_cls.as_deref(), left) {
                            matched_method = class_methods
                                .get(&(left.to_owned(), meth.to_owned()))
                                .filter(|(_, f)| *f == af || *f == src_idx)
                                .cloned();
                            if matched_method.is_none() {
                                // Concrete classes inherit implementation from base classes ONLY,
                                // never from unimplemented interfaces (`OrderingContext : DbContext, IUnitOfWork`).
                                let search_bases = if concrete_classes.contains(left)
                                    && !interface_types.contains(left)
                                {
                                    collect_base_classes(left)
                                } else {
                                    collect_supertypes(left)
                                };
                                for sup in search_bases {
                                    if let Some(m) = class_methods.get(&(sup, meth.to_owned())) {
                                        matched_method = Some(m.clone());
                                        break;
                                    }
                                }
                            }
                        } else if class_methods
                            .get(&(left.to_owned(), meth.to_owned()))
                            .is_some_and(|(_, f)| *f == src_idx)
                        {
                            matched_method = Some((left.to_owned(), src_idx));
                        }

                        if let Some((def_cls, fidx)) = matched_method {
                            rel.target_symbol = format!("{def_cls}.{meth}");
                            if fidx != src_idx {
                                rel.target_file = Some(files[fidx].clone());
                            }
                        } else if is_member_access
                            && let Some(ext_cands) = extension_methods.get(meth)
                        {
                            let src_ns = file_namespaces[src_idx].as_str();
                            let left_supertypes: Vec<String> = if known_types.contains(left) {
                                collect_supertypes(left)
                            } else {
                                Vec::new()
                            };
                            let allow_external_recv =
                                !known_types.contains(left) && !visitor::is_builtin_type(left);
                            let in_scope: Vec<&ExtMethodEntry> = ext_cands
                                .iter()
                                .filter(|e| {
                                    is_ext_ns_in_scope(
                                        &e.ext_ns,
                                        src_ns,
                                        &file_usings[src_idx],
                                        &global_usings,
                                    )
                                })
                                .collect();
                            let best_ext = in_scope
                                .iter()
                                .filter_map(|&e| {
                                    let rank = if e.recv_param_type == left
                                        || left_supertypes.iter().any(|s| s == &e.recv_param_type)
                                    {
                                        0u8
                                    } else if matches!(
                                        e.recv_param_type.as_str(),
                                        "object" | "Object"
                                    ) || is_generic_type_param_name(&e.recv_param_type)
                                    {
                                        1u8
                                    } else if allow_external_recv
                                        && !known_types.contains(&e.recv_param_type)
                                        && !visitor::is_builtin_type(&e.recv_param_type)
                                        && in_scope.len() == 1
                                    {
                                        2u8
                                    } else {
                                        return None;
                                    };
                                    Some((rank, e))
                                })
                                .min_by_key(|(rank, e)| (*rank, e.file_idx));
                            if let Some((_, ext)) = best_ext {
                                rel.target_symbol = format!("{}.{meth}", ext.ext_cls);
                                if ext.file_idx != src_idx {
                                    rel.target_file = Some(files[ext.file_idx].clone());
                                }
                            }
                        }
                    } else if !is_member_access && let Some(cls) = src_cls {
                        // Look on `cls` (including partial class peers) then supertypes
                        let mut hit = if tgt == "base" {
                            None
                        } else {
                            class_methods.get(&(cls.clone(), tgt.clone())).cloned()
                        };
                        if hit.is_none() {
                            let search_bases = if concrete_classes.contains(&cls)
                                && !interface_types.contains(&cls)
                            {
                                collect_base_classes(&cls)
                            } else {
                                collect_supertypes(&cls)
                            };
                            for sup in search_bases {
                                if let Some(m) = class_methods.get(&(sup, tgt.clone())) {
                                    hit = Some(m.clone());
                                    break;
                                }
                            }
                        }
                        if let Some((def_cls, fidx)) = hit {
                            rel.target_symbol = format!("{def_cls}.{tgt}");
                            if fidx != src_idx {
                                rel.target_file = Some(files[fidx].clone());
                            }
                        }
                    }
                }
                _ => {}
            }
        }
        // Emit `Composition` / `References` for corpus types inside generic properties, fields,
        // and method/constructor parameters & return types (`IReadOnlyCollection<OrderItem>`, etc.).
        let src_path = files[src_idx].clone();
        let mut type_refs = Vec::new();
        for sym in &result.symbols {
            let is_member_var = matches!(sym.symbol_type, SymbolType::Field | SymbolType::Property);
            let is_callable = matches!(
                sym.symbol_type,
                SymbolType::Method | SymbolType::Constructor
            );
            if !is_member_var && !is_callable {
                continue;
            }
            let sig_header = sym
                .source_text
                .as_deref()
                .map_or("", |s| s.split(['{', ';']).next().unwrap_or(s));
            let src_qual = sym.qualified_name();
            let owner_cls = sym
                .parent_symbol
                .as_deref()
                .map(|p| p.rsplit('.').next().unwrap_or(p));
            for src_str in sym
                .parameter_types
                .iter()
                .map(String::as_str)
                .chain(sym.return_type.iter().map(String::as_str))
                .chain(std::iter::once(sig_header))
            {
                for raw_tok in src_str.split(|c: char| !c.is_ascii_alphanumeric() && c != '_') {
                    if raw_tok.is_empty()
                        || !raw_tok
                            .chars()
                            .next()
                            .is_some_and(|c| c.is_ascii_uppercase())
                        || matches!(
                            raw_tok,
                            "Task"
                                | "ValueTask"
                                | "List"
                                | "IList"
                                | "IReadOnlyCollection"
                                | "IReadOnlyList"
                                | "IEnumerable"
                                | "ICollection"
                                | "Dictionary"
                                | "IDictionary"
                                | "CancellationToken"
                                | "String"
                                | "Object"
                                | "Guid"
                                | "DateTime"
                        )
                    {
                        continue;
                    }
                    if let Some(fidx) = resolve_cs_type(src_idx, None, raw_tok)
                        && (is_test || !files[fidx].ends_with("Tests.cs"))
                    {
                        if is_member_var {
                            if let Some(parent_full) = sym.parent_symbol.as_deref()
                                && owner_cls != Some(raw_tok)
                            {
                                let mut rel = Relationship::new(
                                    parent_full.to_owned(),
                                    raw_tok.to_owned(),
                                    RelationshipType::Composition,
                                    &src_path,
                                );
                                rel.target_file = Some(files[fidx].clone());
                                rel.source_range = Some(sym.range);
                                type_refs.push(rel);
                            }
                        } else if !is_callable || sym.name != raw_tok {
                            let mut rel = Relationship::new(
                                src_qual.clone(),
                                raw_tok.to_owned(),
                                RelationshipType::References,
                                &src_path,
                            );
                            rel.target_file = Some(files[fidx].clone());
                            rel.source_range = Some(sym.range);
                            type_refs.push(rel);
                        }
                    }
                }
            }
        }
        result.relationships.extend(type_refs);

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

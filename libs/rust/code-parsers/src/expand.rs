//! DeepWiki-compatible cross-file node augmentation, bounded alias chain
//! resolution, and priority-tiered bidirectional graph expansion.
//!
//! Ported from `DeepWiki`'s `expansion_engine.py` and `shared_expansion.py` onto
//! [`ContractedGraph`] and [`ParseResult`]:
//!
//! * [`augment_repository`]: attaches out-of-line C++ `.cc` bodies (`defines_body`),
//!   Go cross-file receiver methods (`defines`), and Rust cross-file `impl` methods
//!   (`defines`) onto their declaring header / struct / enum / trait symbols.
//! * [`resolve_alias_chain`]: follows [`RelationshipType::AliasOf`] edges up to
//!   [`MAX_ALIAS_CHAIN_HOPS`] to locate the concrete non-alias type node.
//! * [`expand_smart`]: expands seed nodes bidirectionally in P0 → P1 → P2 order
//!   with deterministic caps and optional test-symbol filtering.

use crate::contract::{ContractedEdge, ContractedGraph, NodeKey};
use crate::model::{ParseResult, RelationshipType, SymbolType};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};

/// Maximum `alias_of` hops traversed when resolving type aliases to a concrete type.
pub const MAX_ALIAS_CHAIN_HOPS: usize = 5;

/// Default maximum expansion neighbors added per seed symbol.
pub const DEFAULT_PER_SYMBOL_CAP: usize = 10;

/// Default maximum total expansion neighbors added across all seeds.
pub const DEFAULT_GLOBAL_EXPANSION_CAP: usize = 50;

/// One cross-file implementation or receiver method attached to a declaration node.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct MemberImplAttachment {
    pub member_name: String,
    pub impl_file: String,
    pub impl_qualified_name: String,
    pub start_line: u32,
    pub end_line: u32,
    pub impl_kind: Option<String>,
}

/// Out-of-line / cross-file augmentation attached to a primary symbol.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct NodeAugmentation {
    pub target: NodeKey,
    pub impl_files: BTreeSet<String>,
    pub attachments: Vec<MemberImplAttachment>,
}

/// Configuration for [`expand_smart`].
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ExpandOptions {
    pub per_symbol_cap: usize,
    pub global_cap: usize,
    pub exclude_tests: bool,
}

impl Default for ExpandOptions {
    fn default() -> Self {
        Self {
            per_symbol_cap: DEFAULT_PER_SYMBOL_CAP,
            global_cap: DEFAULT_GLOBAL_EXPANSION_CAP,
            exclude_tests: false,
        }
    }
}

/// Result of [`expand_smart`]: original seeds plus bounded priority neighbors.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExpansionResult {
    pub expanded_nodes: BTreeSet<NodeKey>,
    pub expansion_reasons: BTreeMap<NodeKey, String>,
}

/// Follow [`RelationshipType::AliasOf`] edges from `start` up to `max_hops`
/// (capped at [`MAX_ALIAS_CHAIN_HOPS`]) until a concrete non-`TypeAlias` node
/// is reached. Returns `None` if no concrete target is reached within the hop
/// budget or if a cycle is encountered.
#[must_use]
pub fn resolve_alias_chain(
    graph: &ContractedGraph,
    start: &NodeKey,
    max_hops: usize,
) -> Option<NodeKey> {
    let budget = max_hops.min(MAX_ALIAS_CHAIN_HOPS);
    if budget == 0 {
        return None;
    }
    let mut visited: HashSet<NodeKey> = HashSet::new();
    visited.insert(start.clone());
    let mut current = start.clone();

    for _ in 0..budget {
        let next = graph
            .edges
            .iter()
            .filter(|e| e.source == current && e.relationship_type == RelationshipType::AliasOf)
            .map(|e| &e.target)
            .min()?;

        if !visited.insert(next.clone()) {
            return None;
        }
        let target_node = graph.nodes.get(next)?;
        if target_node.symbol_type == SymbolType::TypeAlias {
            current = next.clone();
        } else {
            return Some(next.clone());
        }
    }
    None
}

type SymSpanInfo<'a> = (Option<&'a str>, SymbolType, u32, u32);

fn push_attachment(
    out: &mut BTreeMap<NodeKey, NodeAugmentation>,
    target: NodeKey,
    att: MemberImplAttachment,
) {
    let entry = out
        .entry(target.clone())
        .or_insert_with(|| NodeAugmentation {
            target,
            impl_files: BTreeSet::new(),
            attachments: Vec::new(),
        });
    entry.impl_files.insert(att.impl_file.clone());
    if !entry.attachments.contains(&att) {
        entry.attachments.push(att);
    }
}

fn attach_cpp_body(
    out: &mut BTreeMap<NodeKey, NodeAugmentation>,
    path: &str,
    rel: &crate::model::Relationship,
    sym_info: &HashMap<(&str, &str), SymSpanInfo<'_>>,
    file_classes_by_name: &HashMap<(&str, &str), &str>,
) {
    let Some(decl_file) = rel
        .target_file
        .as_deref()
        .filter(|f| !f.is_empty() && *f != rel.source_file)
    else {
        return;
    };
    let (impl_start, impl_end) = sym_info
        .get(&(path, rel.source_symbol.as_str()))
        .map_or_else(
            || {
                let r = rel.source_range.unwrap_or_default();
                (r.start.line, r.end.line)
            },
            |&(_, _, s, e)| (s, e),
        );
    let member_short = rel
        .source_symbol
        .rsplit('.')
        .next()
        .unwrap_or(&rel.source_symbol)
        .to_owned();
    let att = MemberImplAttachment {
        member_name: member_short,
        impl_file: rel.source_file.clone(),
        impl_qualified_name: rel.source_symbol.clone(),
        start_line: impl_start,
        end_line: impl_end,
        impl_kind: rel
            .annotations
            .get("implementation_type")
            .and_then(Value::as_str)
            .map(str::to_owned),
    };
    push_attachment(
        out,
        NodeKey {
            file_path: decl_file.to_owned(),
            qualified_name: rel.target_symbol.clone(),
        },
        att.clone(),
    );
    if let Some((Some(decl_parent), _, _, _)) =
        sym_info.get(&(decl_file, rel.target_symbol.as_str()))
        && let Some(&cls_full) = file_classes_by_name
            .get(&(decl_file, *decl_parent))
            .or_else(|| {
                decl_parent
                    .rsplit('.')
                    .next()
                    .and_then(|short| file_classes_by_name.get(&(decl_file, short)))
            })
    {
        push_attachment(
            out,
            NodeKey {
                file_path: decl_file.to_owned(),
                qualified_name: cls_full.to_owned(),
            },
            att,
        );
    }
}

fn attach_cross_file_member(
    out: &mut BTreeMap<NodeKey, NodeAugmentation>,
    rel: &crate::model::Relationship,
    sym_info: &HashMap<(&str, &str), SymSpanInfo<'_>>,
) {
    let Some(impl_file) = rel
        .target_file
        .as_deref()
        .filter(|f| !f.is_empty() && *f != rel.source_file)
    else {
        return;
    };
    let (m_start, m_end) = sym_info
        .get(&(impl_file, rel.target_symbol.as_str()))
        .map_or_else(
            || {
                let r = rel.source_range.unwrap_or_default();
                (r.start.line, r.end.line)
            },
            |&(_, _, s, e)| (s, e),
        );
    let member_short = rel
        .target_symbol
        .rsplit('.')
        .next()
        .unwrap_or(&rel.target_symbol)
        .to_owned();
    let att = MemberImplAttachment {
        member_name: member_short,
        impl_file: impl_file.to_owned(),
        impl_qualified_name: rel.target_symbol.clone(),
        start_line: m_start,
        end_line: m_end,
        impl_kind: rel
            .annotations
            .get("impl_kind")
            .and_then(Value::as_str)
            .map(str::to_owned),
    };
    push_attachment(
        out,
        NodeKey {
            file_path: rel.source_file.clone(),
            qualified_name: rel.source_symbol.clone(),
        },
        att,
    );
}

/// Pair cross-file implementations with primary declarations across a parsed
/// repository (C++ `defines_body` `.h` ↔ `.cc`, Go cross-file receiver methods,
/// and Rust cross-file inherent/trait `impl` methods).
#[must_use]
pub fn augment_repository(
    results: &BTreeMap<String, ParseResult>,
) -> BTreeMap<NodeKey, NodeAugmentation> {
    let mut out: BTreeMap<NodeKey, NodeAugmentation> = BTreeMap::new();
    let mut sym_info: HashMap<(&str, &str), SymSpanInfo<'_>> = HashMap::new();
    let mut file_classes_by_name: HashMap<(&str, &str), &str> = HashMap::new();

    for (path, result) in results {
        for sym in &result.symbols {
            let full = sym
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
                .unwrap_or(&sym.name);
            sym_info.insert(
                (path.as_str(), full),
                (
                    sym.parent_symbol.as_deref(),
                    sym.symbol_type,
                    sym.range.start.line,
                    sym.range.end.line,
                ),
            );
            if matches!(
                sym.symbol_type,
                SymbolType::Class
                    | SymbolType::Struct
                    | SymbolType::Interface
                    | SymbolType::Trait
                    | SymbolType::Enum
            ) {
                file_classes_by_name.insert((path.as_str(), sym.name.as_str()), full);
                file_classes_by_name.insert((path.as_str(), full), full);
            }
        }
    }

    for (path, result) in results {
        let lang = result.language.as_str();
        for rel in &result.relationships {
            if lang == "cpp" && rel.relationship_type == RelationshipType::DefinesBody {
                attach_cpp_body(&mut out, path, rel, &sym_info, &file_classes_by_name);
            } else if matches!(lang, "go" | "rust")
                && rel.relationship_type == RelationshipType::Defines
                && rel
                    .annotations
                    .get("cross_file")
                    .and_then(Value::as_bool)
                    .unwrap_or(false)
            {
                attach_cross_file_member(&mut out, rel, &sym_info);
            }
        }
    }
    out
}

fn rel_priority(rel_type: RelationshipType) -> Option<u8> {
    match rel_type {
        RelationshipType::Inheritance
        | RelationshipType::Implementation
        | RelationshipType::DefinesBody
        | RelationshipType::Creates
        | RelationshipType::Instantiates => Some(0),
        RelationshipType::Composition
        | RelationshipType::Aggregation
        | RelationshipType::AliasOf
        | RelationshipType::Specializes => Some(1),
        RelationshipType::Calls | RelationshipType::References => Some(2),
        _ => None,
    }
}

fn is_valid_expansion_node(graph: &ContractedGraph, key: &NodeKey, exclude_tests: bool) -> bool {
    let Some(node) = graph.nodes.get(key) else {
        return false;
    };
    if exclude_tests
        && node
            .metadata
            .get("is_test")
            .and_then(Value::as_bool)
            .unwrap_or(false)
    {
        return false;
    }
    true
}

/// Expand `seeds` bidirectionally on `graph` in priority order (`P0` inheritance /
/// implementation / `defines_body` / `creates` / `instantiates`, `P1` composition /
/// aggregation / `alias_of` / `specializes`, `P2` `calls` / `references`).
#[must_use]
pub fn expand_smart(
    graph: &ContractedGraph,
    seeds: &[NodeKey],
    options: ExpandOptions,
) -> ExpansionResult {
    let mut expanded_nodes: BTreeSet<NodeKey> = seeds
        .iter()
        .filter(|k| graph.nodes.contains_key(*k))
        .cloned()
        .collect();
    let mut expansion_reasons: BTreeMap<NodeKey, String> = BTreeMap::new();
    let mut total_added = 0_usize;

    for seed in seeds {
        if total_added >= options.global_cap {
            break;
        }
        if !graph.nodes.contains_key(seed) {
            continue;
        }

        let mut candidates: Vec<(u8, bool, NodeKey, String)> = Vec::new();
        for edge in &graph.edges {
            let Some(prio) = rel_priority(edge.relationship_type) else {
                continue;
            };
            let (neighbor, direction): (&NodeKey, &str) = if &edge.source == seed {
                (&edge.target, "out")
            } else if &edge.target == seed {
                (&edge.source, "in")
            } else {
                continue;
            };
            if neighbor == seed {
                continue;
            }
            if direction == "out"
                && edge.relationship_type == RelationshipType::AliasOf
                && let Some(resolved) = resolve_alias_chain(graph, seed, MAX_ALIAS_CHAIN_HOPS)
                && is_valid_expansion_node(graph, &resolved, options.exclude_tests)
            {
                candidates.push((prio, false, resolved, "alias chain target".to_owned()));
            }
            if is_valid_expansion_node(graph, neighbor, options.exclude_tests) {
                let reason = format!(
                    "{} via {}",
                    if direction == "out" {
                        "target"
                    } else {
                        "referenced by"
                    },
                    edge.relationship_type.as_str()
                );
                candidates.push((prio, direction != "out", neighbor.clone(), reason));
            }
        }
        candidates.sort_by(|a, b| a.0.cmp(&b.0).then(a.1.cmp(&b.1)).then(a.2.cmp(&b.2)));

        let mut per_seed_added = 0_usize;
        for (_, _, neighbor, reason) in candidates {
            if per_seed_added >= options.per_symbol_cap || total_added >= options.global_cap {
                break;
            }
            if expanded_nodes.insert(neighbor.clone()) {
                expansion_reasons.entry(neighbor).or_insert(reason);
                per_seed_added += 1;
                total_added += 1;
            }
        }
    }

    let _ = ContractedEdge::format_summary;
    ExpansionResult {
        expanded_nodes,
        expansion_reasons,
    }
}

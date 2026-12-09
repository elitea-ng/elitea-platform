//! Architectural code-graph contraction with structured `via` provenance
//! and container-level rollup edges.
//!
//! Raw AST graphs are dominated by intra-method noise (`parameter`,
//! `variable`, `field`, `property`, local constants) and method-to-method
//! plumbing that obscures type-level architecture in UI explorers and search.
//! [`contract_repository`] performs two deterministic passes over parsed
//! files:
//!
//! 1. **Noise contraction**: drops noise nodes and rewires any relationship
//!    touching them onto the innermost enclosing architectural node, recording
//!    each collapsed endpoint in [`ViaHop`] (`symbol_name`, `symbol_kind`,
//!    `start_line..=end_line`, and call/instantiation `site_line`). Resulting
//!    self-loops are dropped.
//! 2. **Container rollup**: for cross-container architectural relations
//!    (`creates`, `calls`, `uses_type`, `reads`, `writes`, `consumes`,
//!    `references`), keeps the member edge *and* emits a deduplicated
//!    container-to-container rollup edge carrying the invoking method's
//!    `[start_line..end_line]` as `ViaHop { role: SourceMember, .. }`.
//!    Example: `"Order created in OrderService via method create [L42..L78]"`.

use crate::model::{ParseResult, Range, Relationship, RelationshipType, Scope, Symbol, SymbolType};
use serde::{Deserialize, Serialize};
use serde_json::Map;
use serde_json::Value;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::fmt::Write as _;

/// Maximum depth when walking `parent_symbol` chains during contraction.
pub const MAX_PARENT_WALK_DEPTH: usize = 16;

/// Maximum structured [`ViaHop`] entries retained per edge before incrementing
/// `via_truncated`.
pub const MAX_VIA_HOPS_PER_EDGE: usize = 64;

/// Maximum distinct cross-file target matches resolved per bare/qualified name.
pub const MAX_TARGET_MATCHES: usize = 5;

/// Architectural tier of a symbol in the contracted graph.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SymbolTier {
    /// Contracted away as standalone node; preserved via [`ViaHop`].
    Noise,
    /// Intra-container member kept as callable/member node and rolled up to its
    /// owning container.
    ArchMember,
    /// Primary top-level architectural anchor (`class`, `struct`, `interface`,
    /// `trait`, `enum`, `module`, `contract`, `sql_table`, `sql_view`, free `function`).
    ArchContainer,
}

/// Which end or layer a collapsed symbol belonged to.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ViaRole {
    /// Collapsed noise variable/field/parameter on the source side.
    SourceNoise,
    /// Collapsed noise variable/field/parameter on the target side.
    TargetNoise,
    /// Owning method/constructor on the source container for a rollup edge.
    SourceMember,
    /// Invoked method/constructor on the target container for a rollup edge.
    TargetMember,
}

/// Structured provenance of a contracted or rolled-up relationship edge.
#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct ViaHop {
    pub role: ViaRole,
    pub symbol_name: String,
    pub symbol_kind: SymbolType,
    pub start_line: u32,
    pub end_line: u32,
    pub site_line: Option<u32>,
}

/// Path-exact node identity `(file_path, qualified_name)`.
#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub struct NodeKey {
    pub file_path: String,
    pub qualified_name: String,
}

/// Surviving node in the contracted architectural graph.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ContractedNode {
    pub key: NodeKey,
    pub name: String,
    pub symbol_type: SymbolType,
    pub tier: SymbolTier,
    pub range: Range,
    pub language: String,
    pub parent_symbol: Option<String>,
    pub metadata: Map<String, Value>,
}

/// Surviving or rolled-up edge in the contracted architectural graph.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ContractedEdge {
    pub source: NodeKey,
    pub source_kind: SymbolType,
    pub target: NodeKey,
    pub target_kind: SymbolType,
    pub relationship_type: RelationshipType,
    pub source_range: Option<Range>,
    pub is_container_rollup: bool,
    pub via: Vec<ViaHop>,
    pub via_truncated: usize,
    pub annotations: Map<String, Value>,
}

impl ContractedEdge {
    /// Human-readable summary matching architectural exploration queries, e.g.
    /// `"Order creates via method create_order [L42..L78]"`.
    #[must_use]
    pub fn format_summary(&self) -> String {
        let src = self
            .source
            .qualified_name
            .rsplit('.')
            .next()
            .unwrap_or(self.source.qualified_name.as_str());
        let dst = self
            .target
            .qualified_name
            .rsplit('.')
            .next()
            .unwrap_or(self.target.qualified_name.as_str());
        let mut out = format!("{dst} <--{}-- {src}", self.relationship_type.as_str());
        if let Some(first) = self.via.first() {
            let _ = write!(
                out,
                " via {} {} [L{}..L{}]",
                first.symbol_kind.as_str(),
                first.symbol_name,
                first.start_line,
                first.end_line
            );
            if let Some(site) = first.site_line {
                let _ = write!(out, " @L{site}");
            }
            if self.via.len() > 1 {
                let _ = write!(out, " (+{} more)", self.via.len() - 1);
            }
        }
        out
    }
}

/// Metrics describing the contraction and rollup pass.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ContractionStats {
    pub nodes_before: usize,
    pub nodes_after: usize,
    pub noise_nodes_removed: usize,
    pub edges_input: usize,
    pub edges_rewritten: usize,
    pub self_loops_dropped: usize,
    pub container_rollups_added: usize,
    pub via_hops_truncated: usize,
    pub by_language: BTreeMap<String, usize>,
}

/// Output of [`contract_repository`].
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct ContractedGraph {
    pub nodes: BTreeMap<NodeKey, ContractedNode>,
    pub edges: Vec<ContractedEdge>,
    pub stats: ContractionStats,
}

impl ContractedGraph {
    /// Convenience filter: return container-level rollup edges touching a target
    /// or source bare/qualified name.
    #[must_use]
    pub fn rollups_for(&self, symbol_name: &str) -> Vec<&ContractedEdge> {
        self.edges
            .iter()
            .filter(|e| {
                e.is_container_rollup
                    && (e.source.qualified_name == symbol_name
                        || e.target.qualified_name == symbol_name
                        || e.source.qualified_name.rsplit('.').next() == Some(symbol_name)
                        || e.target.qualified_name.rsplit('.').next() == Some(symbol_name))
            })
            .collect()
    }
}

#[derive(Clone)]
struct RawEntry {
    key: NodeKey,
    symbol: Symbol,
    language: String,
    tier: SymbolTier,
}

fn own_module_name(path: &str) -> &str {
    let file = path.rsplit('/').next().unwrap_or(path);
    file.rsplit_once('.').map_or(file, |(stem, _)| stem)
}

fn canonical_qualified(symbol: &Symbol) -> String {
    symbol.qualified_name()
}

fn is_container_type(kind: SymbolType) -> bool {
    matches!(
        kind,
        SymbolType::Module
            | SymbolType::Namespace
            | SymbolType::Class
            | SymbolType::Interface
            | SymbolType::Struct
            | SymbolType::Enum
            | SymbolType::Trait
            | SymbolType::Contract
            | SymbolType::SqlSchema
            | SymbolType::SqlTable
            | SymbolType::SqlView
    )
}

fn is_strict_noise(kind: SymbolType) -> bool {
    matches!(
        kind,
        SymbolType::Parameter | SymbolType::Variable | SymbolType::Field | SymbolType::Property
    )
}

fn encloses(outer: Range, inner: Range) -> bool {
    outer.start.line > 0
        && outer.end.line >= outer.start.line
        && inner.start.line >= outer.start.line
        && inner.end.line <= outer.end.line
}

fn line_span(range: Range) -> u32 {
    range.end.line.saturating_sub(range.start.line)
}

fn resolve_via_parent<'a>(
    entry: &RawEntry,
    by_file_qual: &HashMap<(&'a str, &'a str), usize>,
    _entries: &'a [RawEntry],
) -> Option<usize> {
    let file = entry.key.file_path.as_str();
    let parent = entry.symbol.parent_symbol.as_deref().map_or("", str::trim);
    if !parent.is_empty()
        && let Some(&idx) = by_file_qual.get(&(file, parent))
    {
        return Some(idx);
    }
    if let Some((_, tail)) = parent.rsplit_once('.')
        && let Some(&idx) = by_file_qual.get(&(file, tail))
    {
        return Some(idx);
    }
    None
}

fn resolve_enclosing_arch(
    start_idx: usize,
    entries: &[RawEntry],
    by_file_qual: &HashMap<(&str, &str), usize>,
    by_file: &HashMap<&str, Vec<usize>>,
) -> Option<usize> {
    let mut cur = start_idx;
    let mut visited = HashSet::new();
    for _ in 0..MAX_PARENT_WALK_DEPTH {
        if !visited.insert(cur) {
            break;
        }
        if entries[cur].tier != SymbolTier::Noise {
            return Some(cur);
        }
        if let Some(next) = resolve_via_parent(&entries[cur], by_file_qual, entries) {
            cur = next;
            continue;
        }
        break;
    }
    // Lexical innermost non-noise fallback within the same file.
    let origin = &entries[start_idx];
    let file_indices = by_file.get(origin.key.file_path.as_str())?;
    let mut best: Option<(u32, usize)> = None;
    for &idx in file_indices {
        if idx == start_idx || entries[idx].tier == SymbolTier::Noise {
            continue;
        }
        let cand_range = entries[idx].symbol.range;
        if encloses(cand_range, origin.symbol.range) {
            let span = line_span(cand_range);
            if best.is_none_or(|(best_span, _)| span < best_span) {
                best = Some((span, idx));
            }
        }
    }
    best.map(|(_, idx)| idx)
}

fn find_owning_container(
    member_idx: usize,
    entries: &[RawEntry],
    by_file_qual: &HashMap<(&str, &str), usize>,
    by_file: &HashMap<&str, Vec<usize>>,
) -> Option<usize> {
    let mut cur = member_idx;
    let mut visited = HashSet::new();
    for _ in 0..MAX_PARENT_WALK_DEPTH {
        if !visited.insert(cur) {
            break;
        }
        if cur != member_idx && is_container_type(entries[cur].symbol.symbol_type) {
            return Some(cur);
        }
        if let Some(next) = resolve_via_parent(&entries[cur], by_file_qual, entries) {
            cur = next;
            continue;
        }
        break;
    }
    let member = &entries[member_idx];
    let file_indices = by_file.get(member.key.file_path.as_str())?;
    let mut best: Option<(u32, usize)> = None;
    for &idx in file_indices {
        if idx == member_idx || !is_container_type(entries[idx].symbol.symbol_type) {
            continue;
        }
        if encloses(entries[idx].symbol.range, member.symbol.range) {
            let span = line_span(entries[idx].symbol.range);
            if best.is_none_or(|(best_span, _)| span < best_span) {
                best = Some((span, idx));
            }
        }
    }
    best.map(|(_, idx)| idx)
}

fn is_rollup_relation(rel: RelationshipType) -> bool {
    matches!(
        rel,
        RelationshipType::Creates
            | RelationshipType::Calls
            | RelationshipType::UsesType
            | RelationshipType::Composition
            | RelationshipType::Aggregation
            | RelationshipType::Reads
            | RelationshipType::Writes
            | RelationshipType::Consumes
            | RelationshipType::References
    )
}

#[allow(clippy::too_many_arguments)]
fn lookup_symbol_index<'a>(
    name: &str,
    preferred_file: Option<&str>,
    call_line: Option<u32>,
    entries: &'a [RawEntry],
    by_file_qual: &HashMap<(&'a str, &'a str), usize>,
    by_file_bare: &HashMap<(&'a str, &'a str), Vec<usize>>,
    global_qual: &HashMap<&'a str, Vec<usize>>,
    global_bare: &HashMap<&'a str, Vec<usize>>,
) -> Option<usize> {
    if name.is_empty() {
        return None;
    }
    let pick_by_line = |indices: &[usize]| -> Option<usize> {
        if indices.is_empty() {
            return None;
        }
        if indices.len() == 1 {
            return Some(indices[0]);
        }
        if let Some(line) = call_line {
            let mut best: Option<(u32, usize)> = None;
            for &idx in indices {
                let r = entries[idx].symbol.range;
                if r.start.line <= line && line <= r.end.line {
                    let span = line_span(r);
                    if best.is_none_or(|(b, _)| span < b) {
                        best = Some((span, idx));
                    }
                }
            }
            if let Some((_, idx)) = best {
                return Some(idx);
            }
        }
        if indices.len() <= MAX_TARGET_MATCHES {
            // Prefer non-noise architectural symbol when disambiguating.
            indices
                .iter()
                .copied()
                .find(|&idx| entries[idx].tier != SymbolTier::Noise)
                .or(Some(indices[0]))
        } else {
            None
        }
    };

    if let Some(file) = preferred_file {
        if let Some(&idx) = by_file_qual.get(&(file, name)) {
            return Some(idx);
        }
        if let Some(list) = by_file_bare.get(&(file, name))
            && let Some(idx) = pick_by_line(list)
        {
            return Some(idx);
        }
        let stem = own_module_name(file);
        let mod_qual = format!("{stem}.{name}");
        if let Some(&idx) = by_file_qual.get(&(file, mod_qual.as_str())) {
            return Some(idx);
        }
    }

    if let Some(list) = global_qual.get(name)
        && list.len() == 1
    {
        return Some(list[0]);
    }
    if let Some(list) = global_bare.get(name)
        && list.len() == 1
    {
        return Some(list[0]);
    }
    None
}

fn push_via_hop(edge: &mut ContractedEdge, hop: ViaHop, truncated_total: &mut usize) {
    if edge.via.contains(&hop) {
        return;
    }
    if edge.via.len() < MAX_VIA_HOPS_PER_EDGE {
        edge.via.push(hop);
    } else {
        edge.via_truncated += 1;
        *truncated_total += 1;
    }
}

/// Contract noise symbols (`parameter`, `variable`, `field`, `property`, local
/// constants) onto architectural anchors with structured [`ViaHop`] metadata and
/// emit container-level architectural rollup edges (`Class B --creates/calls-->
/// Class A via method m [Lstart..Lend]`).
#[must_use]
#[allow(
    clippy::too_many_lines,
    reason = "two-pass contraction and rollup pipeline"
)]
pub fn contract_repository(results: &BTreeMap<String, ParseResult>) -> ContractedGraph {
    type EdgeDedupKey = (NodeKey, NodeKey, RelationshipType, bool);
    let mut raw_entries: Vec<RawEntry> = Vec::new();
    let mut seen_raw: HashSet<(String, String)> = HashSet::new();

    for (file_path, result) in results {
        let own_mod = own_module_name(file_path);
        for sym in &result.symbols {
            let mut qual = canonical_qualified(sym);
            if qual.is_empty() {
                qual.clone_from(&sym.name);
            }
            if !seen_raw.insert((file_path.clone(), qual.clone())) {
                continue;
            }
            let tier = if is_strict_noise(sym.symbol_type) {
                SymbolTier::Noise
            } else if is_container_type(sym.symbol_type)
                || (sym.symbol_type == SymbolType::Function
                    && sym
                        .parent_symbol
                        .as_deref()
                        .is_none_or(|p| p.is_empty() || p == own_mod))
            {
                SymbolTier::ArchContainer
            } else {
                SymbolTier::ArchMember
            };
            raw_entries.push(RawEntry {
                key: NodeKey {
                    file_path: file_path.clone(),
                    qualified_name: qual,
                },
                symbol: sym.clone(),
                language: result.language.clone(),
                tier,
            });
        }
    }

    // Refine `Constant` inside callable ranges as `Noise` (local const clutter).
    let callable_ranges: HashMap<String, Vec<Range>> = {
        let mut map: HashMap<String, Vec<Range>> = HashMap::new();
        for entry in &raw_entries {
            if matches!(
                entry.symbol.symbol_type,
                SymbolType::Function | SymbolType::Method | SymbolType::Constructor
            ) {
                map.entry(entry.key.file_path.clone())
                    .or_default()
                    .push(entry.symbol.range);
            }
        }
        map
    };
    for entry in &mut raw_entries {
        if entry.symbol.symbol_type == SymbolType::Constant
            && entry.symbol.scope != Scope::Class
            && let Some(ranges) = callable_ranges.get(entry.key.file_path.as_str())
            && ranges.iter().any(|r| {
                encloses(*r, entry.symbol.range) && line_span(*r) > line_span(entry.symbol.range)
            })
        {
            entry.tier = SymbolTier::Noise;
        }
    }

    let mut by_file_qual: HashMap<(&str, &str), usize> = HashMap::new();
    let mut by_file_bare: HashMap<(&str, &str), Vec<usize>> = HashMap::new();
    let mut by_file: HashMap<&str, Vec<usize>> = HashMap::new();
    let mut global_qual: HashMap<&str, Vec<usize>> = HashMap::new();
    let mut global_bare: HashMap<&str, Vec<usize>> = HashMap::new();

    for (idx, entry) in raw_entries.iter().enumerate() {
        let file = entry.key.file_path.as_str();
        let qual = entry.key.qualified_name.as_str();
        let bare = entry.symbol.name.as_str();
        by_file_qual.insert((file, qual), idx);
        by_file_bare.entry((file, bare)).or_default().push(idx);
        by_file.entry(file).or_default().push(idx);
        global_qual.entry(qual).or_default().push(idx);
        global_bare.entry(bare).or_default().push(idx);
    }

    let mut stats = ContractionStats {
        nodes_before: raw_entries.len(),
        ..ContractionStats::default()
    };

    // Map each noise index to its resolved enclosing non-noise index.
    let mut noise_target: HashMap<usize, usize> = HashMap::new();
    for (idx, entry) in raw_entries.iter().enumerate() {
        if entry.tier != SymbolTier::Noise {
            continue;
        }
        if let Some(arch_idx) = resolve_enclosing_arch(idx, &raw_entries, &by_file_qual, &by_file)
            && arch_idx != idx
        {
            noise_target.insert(idx, arch_idx);
            *stats.by_language.entry(entry.language.clone()).or_default() += 1;
        }
    }
    stats.noise_nodes_removed = noise_target.len();

    // Build surviving nodes map (including any unresolved noise fallback, though
    // module/lexical fallback usually resolves everything).
    let mut nodes: BTreeMap<NodeKey, ContractedNode> = BTreeMap::new();
    for (idx, entry) in raw_entries.iter().enumerate() {
        if noise_target.contains_key(&idx) {
            continue;
        }
        nodes.insert(
            entry.key.clone(),
            ContractedNode {
                key: entry.key.clone(),
                name: entry.symbol.name.clone(),
                symbol_type: entry.symbol.symbol_type,
                tier: entry.tier,
                range: entry.symbol.range,
                language: entry.language.clone(),
                parent_symbol: entry.symbol.parent_symbol.clone(),
                metadata: entry.symbol.metadata.clone(),
            },
        );
    }
    stats.nodes_after = nodes.len();

    // Precompute owning container index for every ArchMember.
    let mut member_container: HashMap<usize, usize> = HashMap::new();
    for (idx, entry) in raw_entries.iter().enumerate() {
        if entry.tier == SymbolTier::ArchMember
            && let Some(c_idx) = find_owning_container(idx, &raw_entries, &by_file_qual, &by_file)
            && !noise_target.contains_key(&c_idx)
        {
            member_container.insert(idx, c_idx);
        }
    }

    // Index edges by `(source_key, target_key, rel_type, is_rollup)` to merge `via` cleanly.
    let mut edges_map: BTreeMap<EdgeDedupKey, ContractedEdge> = BTreeMap::new();

    for (file_path, result) in results {
        for rel in &result.relationships {
            stats.edges_input += 1;
            let call_line = rel.source_range.map(|r| r.start.line);
            let Some(raw_src_idx) = lookup_symbol_index(
                &rel.source_symbol,
                Some(file_path.as_str()),
                call_line,
                &raw_entries,
                &by_file_qual,
                &by_file_bare,
                &global_qual,
                &global_bare,
            ) else {
                continue;
            };
            let target_file = rel.target_file.as_deref().or(Some(file_path.as_str()));
            let Some(raw_dst_idx) = lookup_symbol_index(
                &rel.target_symbol,
                target_file,
                None,
                &raw_entries,
                &by_file_qual,
                &by_file_bare,
                &global_qual,
                &global_bare,
            ) else {
                continue;
            };

            let src_idx = noise_target
                .get(&raw_src_idx)
                .copied()
                .unwrap_or(raw_src_idx);
            let dst_idx = noise_target
                .get(&raw_dst_idx)
                .copied()
                .unwrap_or(raw_dst_idx);
            let touched_noise = src_idx != raw_src_idx || dst_idx != raw_dst_idx;
            if touched_noise {
                stats.edges_rewritten += 1;
            }
            if src_idx == dst_idx {
                if touched_noise {
                    stats.self_loops_dropped += 1;
                }
                continue;
            }

            let src_entry = &raw_entries[src_idx];
            let dst_entry = &raw_entries[dst_idx];
            let site_line = rel.source_range.map(|r| r.start.line);

            let mut base_via: Vec<ViaHop> = Vec::new();
            if src_idx != raw_src_idx {
                let s = &raw_entries[raw_src_idx].symbol;
                base_via.push(ViaHop {
                    role: ViaRole::SourceNoise,
                    symbol_name: s.name.clone(),
                    symbol_kind: s.symbol_type,
                    start_line: s.range.start.line,
                    end_line: s.range.end.line,
                    site_line,
                });
            }
            if dst_idx != raw_dst_idx {
                let s = &raw_entries[raw_dst_idx].symbol;
                base_via.push(ViaHop {
                    role: ViaRole::TargetNoise,
                    symbol_name: s.name.clone(),
                    symbol_kind: s.symbol_type,
                    start_line: s.range.start.line,
                    end_line: s.range.end.line,
                    site_line,
                });
            }

            // 1. Insert / merge direct contracted edge.
            let direct_key = (
                src_entry.key.clone(),
                dst_entry.key.clone(),
                rel.relationship_type,
                false,
            );
            let direct_edge = edges_map
                .entry(direct_key)
                .or_insert_with(|| ContractedEdge {
                    source: src_entry.key.clone(),
                    source_kind: src_entry.symbol.symbol_type,
                    target: dst_entry.key.clone(),
                    target_kind: dst_entry.symbol.symbol_type,
                    relationship_type: rel.relationship_type,
                    source_range: rel.source_range,
                    is_container_rollup: false,
                    via: Vec::new(),
                    via_truncated: 0,
                    annotations: rel.annotations.clone(),
                });
            for hop in &base_via {
                push_via_hop(direct_edge, hop.clone(), &mut stats.via_hops_truncated);
            }

            // 2. Emit / merge container-level architectural rollup if applicable.
            if !is_rollup_relation(rel.relationship_type) {
                continue;
            }
            let src_container_idx = if is_container_type(src_entry.symbol.symbol_type) {
                src_idx
            } else if let Some(&c_idx) = member_container.get(&src_idx) {
                c_idx
            } else {
                continue;
            };
            let dst_container_idx = if is_container_type(dst_entry.symbol.symbol_type) {
                dst_idx
            } else if let Some(&c_idx) = member_container.get(&dst_idx) {
                c_idx
            } else {
                dst_idx
            };

            if src_container_idx == dst_container_idx
                || (src_container_idx == src_idx && dst_container_idx == dst_idx)
            {
                continue;
            }

            let src_c = &raw_entries[src_container_idx];
            let dst_c = &raw_entries[dst_container_idx];
            let rollup_key = (
                src_c.key.clone(),
                dst_c.key.clone(),
                rel.relationship_type,
                true,
            );
            let is_new = !edges_map.contains_key(&rollup_key);
            let rollup_edge = edges_map
                .entry(rollup_key)
                .or_insert_with(|| ContractedEdge {
                    source: src_c.key.clone(),
                    source_kind: src_c.symbol.symbol_type,
                    target: dst_c.key.clone(),
                    target_kind: dst_c.symbol.symbol_type,
                    relationship_type: rel.relationship_type,
                    source_range: rel.source_range,
                    is_container_rollup: true,
                    via: Vec::new(),
                    via_truncated: 0,
                    annotations: rel.annotations.clone(),
                });
            if is_new {
                stats.container_rollups_added += 1;
            }
            if src_container_idx != src_idx {
                push_via_hop(
                    rollup_edge,
                    ViaHop {
                        role: ViaRole::SourceMember,
                        symbol_name: src_entry.symbol.name.clone(),
                        symbol_kind: src_entry.symbol.symbol_type,
                        start_line: src_entry.symbol.range.start.line,
                        end_line: src_entry.symbol.range.end.line,
                        site_line,
                    },
                    &mut stats.via_hops_truncated,
                );
            }
            if dst_container_idx != dst_idx {
                push_via_hop(
                    rollup_edge,
                    ViaHop {
                        role: ViaRole::TargetMember,
                        symbol_name: dst_entry.symbol.name.clone(),
                        symbol_kind: dst_entry.symbol.symbol_type,
                        start_line: dst_entry.symbol.range.start.line,
                        end_line: dst_entry.symbol.range.end.line,
                        site_line,
                    },
                    &mut stats.via_hops_truncated,
                );
            }
            for hop in base_via {
                push_via_hop(rollup_edge, hop, &mut stats.via_hops_truncated);
            }
        }
    }

    ContractedGraph {
        nodes,
        edges: edges_map.into_values().collect(),
        stats,
    }
}

/// Apply contracted architectural nodes and rollup `Relationship`s (carrying
/// structured `annotations["via"]` + `annotations["is_container_rollup"]`) back
/// into a deterministic `BTreeMap<String, ParseResult>` suitable for downstream
/// consumers that still consume `ParseResult` directly.
#[must_use]
pub fn apply_contraction_to_results(
    results: &BTreeMap<String, ParseResult>,
) -> (BTreeMap<String, ParseResult>, ContractionStats) {
    let contracted = contract_repository(results);
    let mut out: BTreeMap<String, ParseResult> = results
        .iter()
        .map(|(path, res)| {
            let mut copy = ParseResult::new(path, &res.language);
            copy.imports.clone_from(&res.imports);
            copy.exports.clone_from(&res.exports);
            copy.dependencies.clone_from(&res.dependencies);
            copy.module_docstring.clone_from(&res.module_docstring);
            copy.errors.clone_from(&res.errors);
            copy.warnings.clone_from(&res.warnings);
            (path.clone(), copy)
        })
        .collect();

    let mut kept_by_file: HashMap<String, BTreeSet<String>> = HashMap::new();
    for node in contracted.nodes.values() {
        kept_by_file
            .entry(node.key.file_path.clone())
            .or_default()
            .insert(node.key.qualified_name.clone());
    }

    for (path, orig) in results {
        if let Some(target) = out.get_mut(path) {
            let kept_names = kept_by_file.get(path);
            for sym in &orig.symbols {
                let q = canonical_qualified(sym);
                if kept_names.is_some_and(|set| set.contains(&q)) {
                    target.symbols.push(sym.clone());
                }
            }
        }
    }

    for edge in &contracted.edges {
        let Some(src_res) = out.get_mut(&edge.source.file_path) else {
            continue;
        };
        let mut rel = Relationship::new(
            edge.source.qualified_name.clone(),
            edge.target.qualified_name.clone(),
            edge.relationship_type,
            edge.source.file_path.clone(),
        );
        rel.target_file = Some(edge.target.file_path.clone());
        rel.source_range = edge.source_range;
        rel.annotations.clone_from(&edge.annotations);
        rel.annotations.insert(
            "is_container_rollup".to_owned(),
            Value::Bool(edge.is_container_rollup),
        );
        if let Ok(via_val) = serde_json::to_value(&edge.via) {
            rel.annotations.insert("via".to_owned(), via_val);
        }
        src_res.relationships.push(rel);
    }

    (out, contracted.stats)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sym(name: &str, kind: SymbolType, scope: Scope, file: &str, start: u32, end: u32) -> Symbol {
        Symbol::new(name, kind, scope, Range::new(start, 0, end, 0), file)
    }

    #[test]
    #[allow(clippy::too_many_lines, reason = "multi-fixture contraction test")]
    fn contracts_noise_and_emits_class_creates_via_method_with_line_range() {
        let mut results = BTreeMap::new();

        let mut order_res = ParseResult::new("src/order.py", "python");
        order_res.symbols.push(sym(
            "Order",
            SymbolType::Class,
            Scope::Class,
            "src/order.py",
            1,
            12,
        ));

        let mut svc_res = ParseResult::new("src/service.py", "python");
        let svc_cls = sym(
            "OrderService",
            SymbolType::Class,
            Scope::Class,
            "src/service.py",
            1,
            80,
        );
        let mut method = sym(
            "create_order",
            SymbolType::Method,
            Scope::Function,
            "src/service.py",
            20,
            45,
        );
        method.parent_symbol = Some("OrderService".to_owned());
        method.full_name = Some("OrderService.create_order".to_owned());

        let mut local_var = sym(
            "draft",
            SymbolType::Variable,
            Scope::Local,
            "src/service.py",
            25,
            25,
        );
        local_var.parent_symbol = Some("OrderService.create_order".to_owned());
        local_var.full_name = Some("OrderService.create_order.draft".to_owned());

        let mut field = sym(
            "default_order",
            SymbolType::Field,
            Scope::Class,
            "src/service.py",
            3,
            3,
        );
        field.parent_symbol = Some("OrderService".to_owned());
        field.full_name = Some("OrderService.default_order".to_owned());

        svc_res.symbols.push(svc_cls);
        svc_res.symbols.push(method);
        svc_res.symbols.push(local_var);
        svc_res.symbols.push(field);

        // Method -> local -> drops; local -> Order -> rewires via SourceNoise to method, then rolls up to OrderService!
        let mut self_plumbing = Relationship::new(
            "OrderService.create_order",
            "draft",
            RelationshipType::Assigns,
            "src/service.py",
        );
        self_plumbing.source_range = Some(Range::new(25, 0, 25, 10));

        let mut creates = Relationship::new(
            "OrderService.create_order",
            "Order",
            RelationshipType::Creates,
            "src/service.py",
        );
        creates.target_file = Some("src/order.py".to_owned());
        creates.source_range = Some(Range::new(26, 4, 26, 20));

        let mut uses_via_field = Relationship::new(
            "OrderService.default_order",
            "Order",
            RelationshipType::UsesType,
            "src/service.py",
        );
        uses_via_field.target_file = Some("src/order.py".to_owned());
        uses_via_field.source_range = Some(Range::new(3, 4, 3, 20));

        svc_res.relationships = vec![self_plumbing, creates, uses_via_field];
        results.insert("src/order.py".to_owned(), order_res);
        results.insert("src/service.py".to_owned(), svc_res);

        let contracted = contract_repository(&results);

        assert_eq!(contracted.stats.noise_nodes_removed, 2);
        assert_eq!(contracted.stats.self_loops_dropped, 1);
        assert!(
            contracted
                .nodes
                .values()
                .all(|n| n.tier != SymbolTier::Noise)
        );

        let rollup = contracted
            .edges
            .iter()
            .find(|e| {
                e.is_container_rollup
                    && e.source.qualified_name == "OrderService"
                    && e.target.qualified_name == "Order"
                    && e.relationship_type == RelationshipType::Creates
            })
            .expect("missing OrderService --creates--> Order rollup");

        assert_eq!(
            rollup.via,
            vec![ViaHop {
                role: ViaRole::SourceMember,
                symbol_name: "create_order".to_owned(),
                symbol_kind: SymbolType::Method,
                start_line: 20,
                end_line: 45,
                site_line: Some(26),
            }]
        );
        assert!(
            rollup
                .format_summary()
                .contains("via method create_order [L20..L45] @L26")
        );

        let uses_type = contracted
            .edges
            .iter()
            .find(|e| {
                e.source.qualified_name == "OrderService"
                    && e.target.qualified_name == "Order"
                    && e.relationship_type == RelationshipType::UsesType
            })
            .expect("field UsesType rewired onto OrderService");
        assert_eq!(uses_type.via[0].role, ViaRole::SourceNoise);
        assert_eq!(uses_type.via[0].symbol_name, "default_order");
        assert_eq!(uses_type.via[0].symbol_kind, SymbolType::Field);
    }

    #[test]
    fn via_hops_are_strictly_bounded_at_limit() {
        let mut results = BTreeMap::new();
        let mut target_res = ParseResult::new("target.py", "python");
        target_res.symbols.push(sym(
            "Target",
            SymbolType::Class,
            Scope::Class,
            "target.py",
            1,
            10,
        ));

        let mut caller_res = ParseResult::new("caller.py", "python");
        caller_res.symbols.push(sym(
            "Caller",
            SymbolType::Class,
            Scope::Class,
            "caller.py",
            1,
            500,
        ));

        for i in 0..=(MAX_VIA_HOPS_PER_EDGE + 5) {
            let line = u32::try_from(i).unwrap_or(0) + 10;
            let mut m = sym(
                &format!("m_{i}"),
                SymbolType::Method,
                Scope::Function,
                "caller.py",
                line,
                line,
            );
            m.parent_symbol = Some("Caller".to_owned());
            m.full_name = Some(format!("Caller.m_{i}"));
            caller_res.symbols.push(m);
            let mut rel = Relationship::new(
                format!("Caller.m_{i}"),
                "Target",
                RelationshipType::Creates,
                "caller.py",
            );
            rel.target_file = Some("target.py".to_owned());
            rel.source_range = Some(Range::new(line, 0, line, 5));
            caller_res.relationships.push(rel);
        }

        results.insert("caller.py".to_owned(), caller_res);
        results.insert("target.py".to_owned(), target_res);

        let contracted = contract_repository(&results);
        let rollup = contracted
            .edges
            .iter()
            .find(|e| e.is_container_rollup && e.relationship_type == RelationshipType::Creates)
            .expect("rollup");
        assert_eq!(rollup.via.len(), MAX_VIA_HOPS_PER_EDGE);
        assert_eq!(rollup.via_truncated, 6);
        assert_eq!(contracted.stats.via_hops_truncated, 6);
    }
}

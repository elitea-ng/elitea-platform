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

#[derive(Default)]
struct NameBucket {
    indices: Vec<usize>,
    non_noise_sample: Vec<usize>,
    tree: Option<FileIntervalTree>,
}

impl NameBucket {
    fn push(&mut self, idx: usize, tier: SymbolTier) {
        self.indices.push(idx);
        if tier != SymbolTier::Noise && self.non_noise_sample.len() <= MAX_TARGET_MATCHES {
            self.non_noise_sample.push(idx);
        }
    }

    fn finalize(&mut self, entries: &[RawEntry]) {
        if self.indices.len() > 16 {
            self.tree = Some(FileIntervalTree::build(
                self.indices.iter().map(|&i| (entries[i].symbol.range, i)),
            ));
        }
    }

    fn pick_enclosing_or_first(
        &self,
        self_idx: usize,
        target_range: Range,
        entries: &[RawEntry],
    ) -> Option<usize> {
        if let Some(tree) = &self.tree {
            let best =
                tree.best_enclosing(target_range, Some(self_idx), |r, idx| (line_span(r), idx));
            return best.or_else(|| self.indices.iter().copied().find(|&i| i != self_idx));
        }
        pick_enclosing_or_first(&self.indices, self_idx, target_range, entries)
    }

    fn pick_containing_line(
        &self,
        entries: &[RawEntry],
        line: u32,
        prefer_non_noise: bool,
    ) -> Option<usize> {
        if let Some(tree) = &self.tree {
            return tree.best_enclosing(Range::new(line, 0, line, 0), None, |r, idx| {
                (
                    u8::from(prefer_non_noise && entries[idx].tier == SymbolTier::Noise),
                    line_span(r),
                    idx,
                )
            });
        }
        pick_containing_line(&self.indices, entries, line, prefer_non_noise)
    }

    fn pick_arch_fallback(&self, entries: &[RawEntry]) -> Option<usize> {
        pick_arch_fallback(&self.indices, entries)
    }

    fn select_best(
        &self,
        rel_type: RelationshipType,
        reject_noise: bool,
        entries: &[RawEntry],
    ) -> Option<usize> {
        let mut filtered: Vec<usize> = if reject_noise {
            self.non_noise_sample.clone()
        } else {
            self.indices
                .iter()
                .copied()
                .take(MAX_TARGET_MATCHES + 1)
                .collect()
        };
        if filtered.is_empty() || filtered.len() > MAX_TARGET_MATCHES {
            return None;
        }
        if rel_type == RelationshipType::Creates
            && let Some(pos) = filtered
                .iter()
                .position(|&i| is_container_type(entries[i].symbol.symbol_type))
        {
            return Some(filtered[pos]);
        }
        filtered.sort_by_key(|&i| {
            let s = &entries[i].symbol;
            (
                u8::from(s.symbol_type == SymbolType::Constructor),
                s.range.start.line,
            )
        });
        filtered.first().copied()
    }
}

fn index_dot_suffixes<'a>(
    file: &'a str,
    qual: &'a str,
    bare: &str,
    idx: usize,
    tier: SymbolTier,
    map: &mut HashMap<(&'a str, &'a str), NameBucket>,
) {
    if !qual.contains('.') || qual.rsplit('.').next() != Some(bare) {
        return;
    }
    map.entry((file, qual)).or_default().push(idx, tier);
    let mut rest = qual;
    while let Some((_, tail)) = rest.split_once('.') {
        if !tail.contains('.') {
            break;
        }
        map.entry((file, tail)).or_default().push(idx, tier);
        rest = tail;
    }
}

fn pick_enclosing_or_first(
    candidates: &[usize],
    self_idx: usize,
    target_range: Range,
    entries: &[RawEntry],
) -> Option<usize> {
    let mut best: Option<(u32, usize)> = None;
    let mut fallback: Option<usize> = None;
    for &idx in candidates {
        if idx == self_idx {
            continue;
        }
        fallback.get_or_insert(idx);
        let cand_range = entries[idx].symbol.range;
        if encloses(cand_range, target_range) {
            let span = line_span(cand_range);
            if best.is_none_or(|(b, _)| span < b) {
                best = Some((span, idx));
            }
        }
    }
    best.map(|(_, idx)| idx).or(fallback)
}

fn resolve_via_parent<'a>(
    self_idx: usize,
    entry: &RawEntry,
    by_file_qual: &HashMap<(&'a str, &'a str), NameBucket>,
    entries: &'a [RawEntry],
) -> Option<usize> {
    let file = entry.key.file_path.as_str();
    let parent = entry.symbol.parent_symbol.as_deref().map_or("", str::trim);
    if !parent.is_empty()
        && let Some(cands) = by_file_qual.get(&(file, parent))
        && let Some(idx) = cands.pick_enclosing_or_first(self_idx, entry.symbol.range, entries)
    {
        return Some(idx);
    }
    if let Some((_, tail)) = parent.rsplit_once('.')
        && let Some(cands) = by_file_qual.get(&(file, tail))
        && let Some(idx) = cands.pick_enclosing_or_first(self_idx, entry.symbol.range, entries)
    {
        return Some(idx);
    }
    None
}

struct FileIntervalTree {
    items: Vec<(Range, usize)>,
    max_end: Vec<u32>,
}

impl FileIntervalTree {
    fn build(raw: impl IntoIterator<Item = (Range, usize)>) -> Self {
        let mut items: Vec<(Range, usize)> = raw
            .into_iter()
            .filter(|(r, _)| r.start.line > 0 && r.end.line >= r.start.line)
            .collect();
        items.sort_by_key(|&(r, idx)| (r.start.line, idx));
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
            let end = self.items[lo].0.end.line;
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

    fn visit_range(
        &self,
        node: usize,
        lo: usize,
        hi: usize,
        limit: usize,
        end_line: u32,
        visit: &mut impl FnMut(Range, usize) -> bool,
    ) -> bool {
        if lo >= hi || lo >= limit || self.max_end[node] < end_line {
            return false;
        }
        if hi - lo == 1 {
            let (r, idx) = self.items[lo];
            return visit(r, idx);
        }
        let mid = lo + (hi - lo) / 2;
        if self.visit_range(node * 2 + 1, lo, mid, limit, end_line, visit) {
            return true;
        }
        if mid < limit {
            return self.visit_range(node * 2 + 2, mid, hi, limit, end_line, visit);
        }
        false
    }

    fn for_each_enclosing(
        &self,
        start_line: u32,
        end_line: u32,
        mut visit: impl FnMut(Range, usize) -> bool,
    ) -> bool {
        if start_line == 0 || self.items.is_empty() {
            return false;
        }
        let limit = self
            .items
            .partition_point(|&(r, _)| r.start.line <= start_line);
        if limit == 0 {
            return false;
        }
        self.visit_range(0, 0, self.items.len(), limit, end_line, &mut visit)
    }

    fn best_enclosing<K: Ord>(
        &self,
        target: Range,
        exclude_idx: Option<usize>,
        mut rank: impl FnMut(Range, usize) -> K,
    ) -> Option<usize> {
        let mut best: Option<(K, usize)> = None;
        let _ = self.for_each_enclosing(target.start.line, target.end.line, |r, idx| {
            if exclude_idx == Some(idx) {
                return false;
            }
            let key = rank(r, idx);
            if best.as_ref().is_none_or(|(best_key, _)| &key < best_key) {
                best = Some((key, idx));
            }
            false
        });
        best.map(|(_, idx)| idx)
    }
}

fn enclosing_spans(start_line: u32, end_line: u32) -> (u32, u32) {
    (start_line, end_line)
}

fn resolve_enclosing_arch(
    start_idx: usize,
    entries: &[RawEntry],
    by_file_qual: &HashMap<(&str, &str), NameBucket>,
    non_noise_trees: &HashMap<&str, FileIntervalTree>,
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
        if let Some(next) = resolve_via_parent(cur, &entries[cur], by_file_qual, entries) {
            cur = next;
            continue;
        }
        break;
    }
    // Lexical innermost non-noise fallback within the same file.
    let origin = &entries[start_idx];
    let tree = non_noise_trees.get(origin.key.file_path.as_str())?;
    tree.best_enclosing(origin.symbol.range, Some(start_idx), |r, idx| {
        (line_span(r), idx)
    })
}

fn find_owning_container(
    member_idx: usize,
    entries: &[RawEntry],
    by_file_qual: &HashMap<(&str, &str), NameBucket>,
    container_trees: &HashMap<&str, FileIntervalTree>,
) -> Option<usize> {
    let mut cur = member_idx;
    let mut visited = HashSet::new();
    for _ in 0..MAX_PARENT_WALK_DEPTH {
        if !visited.insert(cur) {
            break;
        }
        if cur != member_idx && entries[cur].tier == SymbolTier::ArchContainer {
            return Some(cur);
        }
        if let Some(next) = resolve_via_parent(cur, &entries[cur], by_file_qual, entries) {
            cur = next;
            continue;
        }
        break;
    }
    let member = &entries[member_idx];
    let tree = container_trees.get(member.key.file_path.as_str())?;
    tree.best_enclosing(member.symbol.range, Some(member_idx), |r, idx| {
        (line_span(r), idx)
    })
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

fn is_contract_or_sql(kind: SymbolType) -> bool {
    matches!(
        kind,
        SymbolType::Contract | SymbolType::SqlTable | SymbolType::SqlView | SymbolType::SqlSchema
    )
}

fn is_callable_kind(kind: SymbolType) -> bool {
    matches!(
        kind,
        SymbolType::Function | SymbolType::Method | SymbolType::Constructor
    )
}

struct SymbolIndices<'a> {
    entries: &'a [RawEntry],
    by_file_qual: &'a HashMap<(&'a str, &'a str), NameBucket>,
    by_file_bare: &'a HashMap<(&'a str, &'a str), NameBucket>,
    by_file_dot_suffix: &'a HashMap<(&'a str, &'a str), NameBucket>,
    callable_trees: &'a HashMap<String, FileIntervalTree>,
    global_qual: &'a HashMap<&'a str, Vec<usize>>,
    allowed_files: &'a HashMap<&'a str, HashSet<&'a str>>,
}

fn pick_containing_line(
    indices: &[usize],
    entries: &[RawEntry],
    line: u32,
    prefer_non_noise: bool,
) -> Option<usize> {
    let mut best: Option<(u8, u32, usize)> = None;
    for &idx in indices {
        let r = entries[idx].symbol.range;
        if r.start.line > 0 && r.start.line <= line && line <= r.end.line {
            let noise_rank = u8::from(prefer_non_noise && entries[idx].tier == SymbolTier::Noise);
            let span = line_span(r);
            let key = (noise_rank, span);
            if best.is_none_or(|(br, bs, _)| key < (br, bs)) {
                best = Some((noise_rank, span, idx));
            }
        }
    }
    best.map(|(_, _, idx)| idx)
}

fn pick_arch_fallback(indices: &[usize], entries: &[RawEntry]) -> Option<usize> {
    if indices.is_empty() || indices.len() > MAX_TARGET_MATCHES {
        return None;
    }
    indices
        .iter()
        .copied()
        .find(|&idx| entries[idx].tier != SymbolTier::Noise)
        .or_else(|| indices.first().copied())
}

fn lookup_source_index(
    name: &str,
    file: &str,
    call_line: Option<u32>,
    idx_map: &SymbolIndices<'_>,
) -> Option<usize> {
    if name.is_empty() {
        return None;
    }
    let stem = own_module_name(file);
    let mod_qual = format!("{stem}.{name}");
    let bare_tail = name.rsplit('.').next().unwrap_or(name);

    let qual_list = idx_map.by_file_qual.get(&(file, name));
    let mod_list = idx_map.by_file_qual.get(&(file, mod_qual.as_str()));
    let bare_list = idx_map.by_file_bare.get(&(file, bare_tail));

    if let Some(line) = call_line {
        for list in [qual_list, mod_list, bare_list].into_iter().flatten() {
            if let Some(hit) = list.pick_containing_line(idx_map.entries, line, false) {
                return Some(hit);
            }
        }
        // If named declarations don't enclose `line` (e.g. C++ out-of-line macro/specialization
        // or decorated body), pick innermost enclosing callable in `file` before falling back.
        if let Some(tree) = idx_map.callable_trees.get(file)
            && let Some(hit) = tree.best_enclosing(Range::new(line, 0, line, 0), None, |r, idx| {
                (
                    u8::from(idx_map.entries[idx].tier == SymbolTier::Noise),
                    line_span(r),
                    idx,
                )
            })
        {
            return Some(hit);
        }
    }

    for list in [qual_list, mod_list, bare_list].into_iter().flatten() {
        if let Some(hit) = list.pick_arch_fallback(idx_map.entries) {
            return Some(hit);
        }
    }
    None
}

fn pick_target_in_file(
    file: &str,
    name: &str,
    rel_type: RelationshipType,
    reject_noise: bool,
    idx_map: &SymbolIndices<'_>,
) -> Option<usize> {
    if let Some(bucket) = idx_map.by_file_qual.get(&(file, name))
        && let Some(hit) = bucket.select_best(rel_type, reject_noise, idx_map.entries)
    {
        return Some(hit);
    }
    let stem = own_module_name(file);
    let mod_qual = format!("{stem}.{name}");
    if let Some(bucket) = idx_map.by_file_qual.get(&(file, mod_qual.as_str()))
        && let Some(hit) = bucket.select_best(rel_type, reject_noise, idx_map.entries)
    {
        return Some(hit);
    }
    if name.contains('.') {
        if let Some(bucket) = idx_map.by_file_dot_suffix.get(&(file, name))
            && let Some(hit) = bucket.select_best(rel_type, reject_noise, idx_map.entries)
        {
            return Some(hit);
        }
    } else if let Some(tail) = name.rsplit('.').next()
        && let Some(bucket) = idx_map.by_file_bare.get(&(file, tail))
        && let Some(hit) = bucket.select_best(rel_type, reject_noise, idx_map.entries)
    {
        return Some(hit);
    }
    None
}

fn lookup_target_index(
    src_file: &str,
    src_lang: &str,
    rel: &Relationship,
    idx_map: &SymbolIndices<'_>,
) -> Option<usize> {
    let name = rel.target_symbol.as_str();
    if name.is_empty() {
        return None;
    }
    let is_callable_rel = matches!(
        rel.relationship_type,
        RelationshipType::Calls | RelationshipType::Creates
    );
    let src_is_test = crate::linkers::tests::is_test_path(src_file);

    // Block production code from contracting Calls/Creates onto test targets, and block
    // unresolved Python/Java receiver calls when `target_file` wasn't resolved by the parser.
    if rel.target_file.is_none() {
        let recv = rel
            .annotations
            .get("receiver")
            .and_then(Value::as_str)
            .unwrap_or("");
        if is_callable_rel
            && src_lang == "python"
            && !matches!(recv, "" | "none" | "self" | "cls" | "super")
        {
            return None;
        }
        if is_callable_rel && src_lang == "java" && recv == "call" && !name.contains('.') {
            return None;
        }
        if src_lang == "cpp"
            && is_callable_rel
            && (name.starts_with("std.")
                || name.starts_with("<unresolved>.")
                || rel.annotations.get("unresolved_receiver") == Some(&Value::Bool(true))
                || rel.annotations.get("unresolved_owner") == Some(&Value::Bool(true)))
        {
            return None;
        }
        if is_callable_rel && !name.contains('.') {
            let unresolved_cpp_method = src_lang == "cpp"
                && rel.annotations.get("call_type").and_then(Value::as_str) == Some("method_call")
                && rel
                    .annotations
                    .get("object_name")
                    .and_then(Value::as_str)
                    .is_some_and(|o| !o.is_empty() && o != "this");
            if unresolved_cpp_method {
                return None;
            }
        }
    }

    let target_allowed_by_test_rule = |cand_file: &str| -> bool {
        !is_callable_rel || src_is_test || !crate::linkers::tests::is_test_path(cand_file)
    };

    if let Some(tf) = rel.target_file.as_deref() {
        if !target_allowed_by_test_rule(tf) {
            return None;
        }
        return pick_target_in_file(tf, name, rel.relationship_type, is_callable_rel, idx_map);
    }

    // Search own file first.
    if let Some(hit) = pick_target_in_file(
        src_file,
        name,
        rel.relationship_type,
        is_callable_rel,
        idx_map,
    ) {
        return Some(hit);
    }

    // In Python, cross-file `Calls` / `Creates` / `References` are resolved by `python::mod::link`
    // (`target_file: Some(...)`), except explicit `Imports` module edges; avoid guessing by bare name
    // across aliased `allowed_files`.
    if src_lang == "python" && rel.relationship_type != RelationshipType::Imports {
        return None;
    }

    // Search ONLY imported / same-package / same-module sibling files (`allowed_files`).
    if let Some(allowed) = idx_map.allowed_files.get(src_file) {
        let mut scope_hits: Vec<usize> = Vec::new();
        for &cand_file in allowed {
            if cand_file == src_file || !target_allowed_by_test_rule(cand_file) {
                continue;
            }
            if let Some(hit) = pick_target_in_file(
                cand_file,
                name,
                rel.relationship_type,
                is_callable_rel,
                idx_map,
            ) {
                scope_hits.push(hit);
            }
        }
        if scope_hits.len() == 1 {
            return scope_hits.first().copied();
        }
    }

    // Global lookup ONLY for explicit synthetic contracts / SQL tables/views/schemas.
    if let Some(list) = idx_map.global_qual.get(name) {
        let contract_hits: Vec<usize> = list
            .iter()
            .copied()
            .filter(|&i| is_contract_or_sql(idx_map.entries[i].symbol.symbol_type))
            .take(2)
            .collect();
        if contract_hits.len() == 1 {
            return contract_hits.first().copied();
        }
    }
    None
}

fn push_mod_index<'a>(map: &mut HashMap<String, Vec<&'a str>>, key: &str, file: &'a str) {
    if key.is_empty() {
        return;
    }
    let entry = map.entry(key.to_owned()).or_default();
    if !entry.contains(&file) {
        entry.push(file);
    }
}

struct ScopeIndices<'a> {
    mod_to_files: HashMap<String, Vec<&'a str>>,
    dir_to_go_files: HashMap<&'a str, Vec<&'a str>>,
    pkg_to_files: HashMap<(&'a str, String), Vec<&'a str>>,
    cpp_stem_to_files: HashMap<String, Vec<&'a str>>,
    file_pkgs: HashMap<&'a str, Vec<String>>,
}

fn build_scope_indices(results: &BTreeMap<String, ParseResult>) -> ScopeIndices<'_> {
    let mut out = ScopeIndices {
        mod_to_files: HashMap::new(),
        dir_to_go_files: HashMap::new(),
        pkg_to_files: HashMap::new(),
        cpp_stem_to_files: HashMap::new(),
        file_pkgs: HashMap::new(),
    };
    let py_inits: HashSet<&str> = results
        .keys()
        .map(String::as_str)
        .filter(|p| *p == "__init__.py" || p.ends_with("/__init__.py"))
        .collect();
    for (file_path, res) in results {
        let f = file_path.as_str();
        let stem = own_module_name(f);
        let no_ext = f.rsplit_once('.').map_or(f, |(head, _)| head);
        if res.language == "python" {
            let mod_path = if no_ext == "__init__" {
                ""
            } else {
                no_ext.strip_suffix("/__init__").unwrap_or(no_ext)
            };
            if !mod_path.is_empty() {
                let parts: Vec<&str> = mod_path.split('/').filter(|p| !p.is_empty()).collect();
                for start in 0..parts.len() {
                    if start > 0 {
                        let prefix = parts[..start].join("/");
                        if py_inits.contains(format!("{prefix}/__init__.py").as_str()) {
                            continue;
                        }
                    }
                    push_mod_index(&mut out.mod_to_files, &parts[start..].join("."), f);
                }
            }
        } else {
            push_mod_index(&mut out.mod_to_files, stem, f);
            let dotted = no_ext.replace('/', ".");
            let parts: Vec<&str> = dotted.split('.').collect();
            for start in 0..parts.len() {
                push_mod_index(&mut out.mod_to_files, &parts[start..].join("."), f);
            }
        }
        if res.language == "go" {
            let dir = f.rsplit_once('/').map_or("", |(d, _)| d);
            out.dir_to_go_files.entry(dir).or_default().push(f);
        }
        if res.language == "cpp" {
            push_mod_index(&mut out.cpp_stem_to_files, stem, f);
        }
        for sym in &res.symbols {
            if matches!(sym.symbol_type, SymbolType::Namespace | SymbolType::Module)
                && !sym.name.is_empty()
            {
                let pkg = sym.name.trim().to_owned();
                if res.language != "python" {
                    push_mod_index(&mut out.mod_to_files, &pkg, f);
                }
                if matches!(res.language.as_str(), "java" | "csharp") {
                    out.pkg_to_files
                        .entry((res.language.as_str(), pkg.clone()))
                        .or_default()
                        .push(f);
                    out.file_pkgs.entry(f).or_default().push(pkg);
                }
            }
        }
    }
    out
}

fn add_python_import_targets<'a>(
    src_file: &str,
    tsym: &str,
    results: &'a BTreeMap<String, ParseResult>,
    mod_to_files: &HashMap<String, Vec<&'a str>>,
    set: &mut HashSet<&'a str>,
) {
    let trimmed = tsym.trim();
    if trimmed.is_empty() {
        return;
    }
    if trimmed.contains('.') && !trimmed.starts_with('.') {
        let head = trimmed.rsplit_once('.').map_or(trimmed, |(h, _)| h);
        for key in [trimmed, head] {
            if let Some(hits) = mod_to_files.get(key) {
                for &h in hits {
                    set.insert(h);
                }
            }
        }
        return;
    }
    let clean = trimmed.trim_start_matches('.');
    if clean.is_empty() {
        return;
    }
    if let Some(hits) = mod_to_files.get(clean) {
        for &h in hits {
            set.insert(h);
        }
    }
    let src_dir = src_file.rsplit_once('/').map_or("", |(d, _)| d);
    let sub = clean.replace('.', "/");
    for cand in [
        if src_dir.is_empty() {
            format!("{sub}.py")
        } else {
            format!("{src_dir}/{sub}.py")
        },
        if src_dir.is_empty() {
            format!("{sub}/__init__.py")
        } else {
            format!("{src_dir}/{sub}/__init__.py")
        },
    ] {
        if let Some((k, _)) = results.get_key_value(cand.as_str()) {
            set.insert(k.as_str());
        }
    }
}

fn build_allowed_target_files<'a>(
    results: &'a BTreeMap<String, ParseResult>,
) -> HashMap<&'a str, HashSet<&'a str>> {
    let idx = build_scope_indices(results);
    let mod_to_files = idx.mod_to_files;
    let dir_to_go_files = idx.dir_to_go_files;
    let pkg_to_files = idx.pkg_to_files;
    let cpp_stem_to_files = idx.cpp_stem_to_files;
    let file_pkgs = idx.file_pkgs;

    let mut allowed: HashMap<&'a str, HashSet<&'a str>> = HashMap::new();
    for (file_path, res) in results {
        let f = file_path.as_str();
        let set = allowed.entry(f).or_default();
        set.insert(f);

        for rel in &res.relationships {
            if rel.relationship_type != RelationshipType::Imports {
                continue;
            }
            if let Some(tf) = rel.target_file.as_deref()
                && let Some((k, _)) = results.get_key_value(tf)
            {
                set.insert(k.as_str());
            }
            if res.language == "python" {
                add_python_import_targets(f, &rel.target_symbol, results, &mod_to_files, set);
            } else {
                let tsym = rel.target_symbol.trim();
                let head = tsym.rsplit_once('.').map_or(tsym, |(h, _)| h);
                let tail = tsym.rsplit('.').next().unwrap_or(tsym);
                let tail_stem = tail.rsplit_once('/').map_or(tail, |(_, s)| s);
                let tail_no_ext = tail_stem.rsplit_once('.').map_or(tail_stem, |(s, _)| s);
                for key in [tsym, head, tail, tail_no_ext] {
                    if let Some(hits) = mod_to_files.get(key) {
                        for &h in hits {
                            set.insert(h);
                        }
                    }
                }
            }
        }
        for imp in &res.imports {
            if res.language == "python" {
                add_python_import_targets(f, imp, results, &mod_to_files, set);
            } else {
                let cand = imp.trim().trim_start_matches("./");
                let cand_dotted = cand
                    .rsplit_once('.')
                    .map_or(cand, |(h, _)| h)
                    .replace('/', ".");
                for key in [cand, cand_dotted.as_str()] {
                    if let Some(hits) = mod_to_files.get(key) {
                        for &h in hits {
                            set.insert(h);
                        }
                    }
                }
            }
        }

        if res.language == "go" {
            let dir = f.rsplit_once('/').map_or("", |(d, _)| d);
            if let Some(peers) = dir_to_go_files.get(dir) {
                for &p in peers {
                    set.insert(p);
                }
            }
        }
        if matches!(res.language.as_str(), "java" | "csharp")
            && let Some(pkgs) = file_pkgs.get(f)
        {
            for pkg in pkgs {
                if let Some(peers) = pkg_to_files.get(&(res.language.as_str(), pkg.clone())) {
                    for &p in peers {
                        set.insert(p);
                    }
                }
            }
        }
        if res.language == "cpp"
            && let Some(peers) = cpp_stem_to_files.get(own_module_name(f))
        {
            for &p in peers {
                set.insert(p);
            }
        }
    }
    allowed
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
    let mut seen_raw: HashSet<(String, String, u32, u32)> = HashSet::new();

    for (file_path, result) in results {
        let own_mod = own_module_name(file_path);
        for sym in &result.symbols {
            let mut qual = canonical_qualified(sym);
            if qual.is_empty() {
                qual.clone_from(&sym.name);
            }
            if !seen_raw.insert((
                file_path.clone(),
                qual.clone(),
                sym.range.start.line,
                sym.range.end.line,
            )) {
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
    let callable_trees: HashMap<String, FileIntervalTree> = {
        let mut by_file_callables: HashMap<String, Vec<(Range, usize)>> = HashMap::new();
        for (idx, entry) in raw_entries.iter().enumerate() {
            if is_callable_kind(entry.symbol.symbol_type) {
                by_file_callables
                    .entry(entry.key.file_path.clone())
                    .or_default()
                    .push((entry.symbol.range, idx));
            }
        }
        by_file_callables
            .into_iter()
            .map(|(file, items)| (file, FileIntervalTree::build(items)))
            .collect()
    };
    for entry in &mut raw_entries {
        if entry.symbol.symbol_type == SymbolType::Constant
            && entry.symbol.scope != Scope::Class
            && entry.symbol.range.end.line >= entry.symbol.range.start.line
            && let Some(tree) = callable_trees.get(entry.key.file_path.as_str())
        {
            let inner = entry.symbol.range;
            let inner_span = line_span(inner);
            let (s_line, e_line) = enclosing_spans(inner.start.line, inner.end.line);
            if tree.for_each_enclosing(s_line, e_line, |r, _| line_span(r) > inner_span) {
                entry.tier = SymbolTier::Noise;
            }
        }
    }

    let mut by_file_qual: HashMap<(&str, &str), NameBucket> = HashMap::new();
    let mut by_file_bare: HashMap<(&str, &str), NameBucket> = HashMap::new();
    let mut by_file_dot_suffix: HashMap<(&str, &str), NameBucket> = HashMap::new();
    let mut by_file_non_noise: HashMap<&str, Vec<(Range, usize)>> = HashMap::new();
    let mut by_file_containers: HashMap<&str, Vec<(Range, usize)>> = HashMap::new();
    let mut global_qual: HashMap<&str, Vec<usize>> = HashMap::new();

    for (idx, entry) in raw_entries.iter().enumerate() {
        let file = entry.key.file_path.as_str();
        let qual = entry.key.qualified_name.as_str();
        let bare = entry.symbol.name.as_str();
        by_file_qual
            .entry((file, qual))
            .or_default()
            .push(idx, entry.tier);
        by_file_bare
            .entry((file, bare))
            .or_default()
            .push(idx, entry.tier);
        index_dot_suffixes(file, qual, bare, idx, entry.tier, &mut by_file_dot_suffix);
        if entry.tier != SymbolTier::Noise {
            by_file_non_noise
                .entry(file)
                .or_default()
                .push((entry.symbol.range, idx));
        }
        if entry.tier == SymbolTier::ArchContainer {
            by_file_containers
                .entry(file)
                .or_default()
                .push((entry.symbol.range, idx));
        }
        global_qual.entry(qual).or_default().push(idx);
    }
    for bucket in by_file_qual.values_mut() {
        bucket.finalize(&raw_entries);
    }
    for bucket in by_file_bare.values_mut() {
        bucket.finalize(&raw_entries);
    }
    let non_noise_trees: HashMap<&str, FileIntervalTree> = by_file_non_noise
        .into_iter()
        .map(|(file, items)| (file, FileIntervalTree::build(items)))
        .collect();
    let container_trees: HashMap<&str, FileIntervalTree> = by_file_containers
        .into_iter()
        .map(|(file, items)| (file, FileIntervalTree::build(items)))
        .collect();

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
        if let Some(arch_idx) =
            resolve_enclosing_arch(idx, &raw_entries, &by_file_qual, &non_noise_trees)
            && arch_idx != idx
        {
            noise_target.insert(idx, arch_idx);
            *stats.by_language.entry(entry.language.clone()).or_default() += 1;
        }
    }
    stats.noise_nodes_removed = noise_target.len();

    // Build surviving nodes map (deduped by NodeKey while raw_entries keeps per-overload spans).
    let mut nodes: BTreeMap<NodeKey, ContractedNode> = BTreeMap::new();
    for (idx, entry) in raw_entries.iter().enumerate() {
        if noise_target.contains_key(&idx) {
            continue;
        }
        nodes
            .entry(entry.key.clone())
            .or_insert_with(|| ContractedNode {
                key: entry.key.clone(),
                name: entry.symbol.name.clone(),
                symbol_type: entry.symbol.symbol_type,
                tier: entry.tier,
                range: entry.symbol.range,
                language: entry.language.clone(),
                parent_symbol: entry.symbol.parent_symbol.clone(),
                metadata: entry.symbol.metadata.clone(),
            });
    }
    stats.nodes_after = nodes.len();

    // Precompute owning container index for every ArchMember.
    let mut member_container: HashMap<usize, usize> = HashMap::new();
    for (idx, entry) in raw_entries.iter().enumerate() {
        if entry.tier == SymbolTier::ArchMember
            && let Some(c_idx) =
                find_owning_container(idx, &raw_entries, &by_file_qual, &container_trees)
            && !noise_target.contains_key(&c_idx)
        {
            member_container.insert(idx, c_idx);
        }
    }

    let allowed_files = build_allowed_target_files(results);
    let idx_map = SymbolIndices {
        entries: &raw_entries,
        by_file_qual: &by_file_qual,
        by_file_bare: &by_file_bare,
        by_file_dot_suffix: &by_file_dot_suffix,
        callable_trees: &callable_trees,
        global_qual: &global_qual,
        allowed_files: &allowed_files,
    };

    // Index edges by `(source_key, target_key, rel_type, is_rollup)` to merge `via` cleanly.
    let mut edges_map: BTreeMap<EdgeDedupKey, ContractedEdge> = BTreeMap::new();

    for (file_path, result) in results {
        for rel in &result.relationships {
            stats.edges_input += 1;
            let call_line = rel.source_range.map(|r| r.start.line);
            let Some(raw_src_idx) =
                lookup_source_index(&rel.source_symbol, file_path.as_str(), call_line, &idx_map)
            else {
                continue;
            };
            let Some(raw_dst_idx) =
                lookup_target_index(file_path.as_str(), &result.language, rel, &idx_map)
            else {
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
            let src_container_idx = if src_entry.tier == SymbolTier::ArchContainer {
                src_idx
            } else if let Some(&c_idx) = member_container.get(&src_idx) {
                c_idx
            } else {
                continue;
            };
            let dst_container_idx = if dst_entry.tier == SymbolTier::ArchContainer {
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

    fn explicit_iface_case(
        explicit_line: u32,
        plain_line: Option<u32>,
        target: &str,
    ) -> Vec<String> {
        let mut res = ParseResult::new("Handler.cs", "csharp");
        let mut caller = sym(
            "Run",
            SymbolType::Method,
            Scope::Function,
            "Handler.cs",
            30,
            35,
        );
        caller.parent_symbol = Some("Ordering.Caller".to_owned());
        caller.full_name = Some("Ordering.Caller.Run".to_owned());
        res.symbols.push(caller);

        let mut explicit = sym(
            "IIntegrationEventHandler.Handle",
            SymbolType::Method,
            Scope::Function,
            "Handler.cs",
            explicit_line,
            explicit_line + 2,
        );
        explicit.parent_symbol = Some("Ordering.OrderHandler".to_owned());
        explicit.full_name =
            Some("Ordering.OrderHandler.IIntegrationEventHandler.Handle".to_owned());
        res.symbols.push(explicit);

        if let Some(pl) = plain_line {
            let mut plain = sym(
                "Handle",
                SymbolType::Method,
                Scope::Function,
                "Handler.cs",
                pl,
                pl + 2,
            );
            plain.parent_symbol = Some("Ordering.IIntegrationEventHandler".to_owned());
            plain.full_name = Some("Ordering.IIntegrationEventHandler.Handle".to_owned());
            res.symbols.push(plain);
        }

        let mut rel = Relationship::new(
            "Ordering.Caller.Run",
            target,
            RelationshipType::Calls,
            "Handler.cs",
        );
        rel.target_file = Some("Handler.cs".to_owned());
        rel.source_range = Some(Range::new(32, 0, 32, 10));
        res.relationships.push(rel);

        let results = BTreeMap::from([("Handler.cs".to_owned(), res)]);
        let contracted = contract_repository(&results);
        let mut targets: Vec<String> = contracted
            .edges
            .into_iter()
            .filter(|e| !e.is_container_rollup && e.relationship_type == RelationshipType::Calls)
            .map(|e| e.target.qualified_name)
            .collect();
        targets.sort();
        targets
    }

    #[test]
    fn dot_suffix_lookup_skips_explicit_interface_impl_in_both_orders() {
        assert_eq!(
            explicit_iface_case(5, Some(12), "IIntegrationEventHandler.Handle"),
            vec!["Ordering.IIntegrationEventHandler.Handle".to_owned()],
        );
        assert_eq!(
            explicit_iface_case(20, Some(12), "IIntegrationEventHandler.Handle"),
            vec!["Ordering.IIntegrationEventHandler.Handle".to_owned()],
        );
        assert_eq!(
            explicit_iface_case(5, None, "IIntegrationEventHandler.Handle"),
            Vec::<String>::new(),
        );
        assert_eq!(
            explicit_iface_case(
                5,
                None,
                "Ordering.OrderHandler.IIntegrationEventHandler.Handle",
            ),
            vec!["Ordering.OrderHandler.IIntegrationEventHandler.Handle".to_owned()],
        );
    }
}

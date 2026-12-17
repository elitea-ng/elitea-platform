//! `get_subgraph` (#3970): a bounded neighbourhood for the graph canvas.
//!
//! `get_entity_neighbors` expands one seed with no node cap, so depth 2–3 of
//! a dense graph answers thousands of nodes. This tool takes several seeds
//! (or a search that finds them), walks at most three hops in both
//! directions, and answers at most `max_nodes` (default 500, never more than
//! 2,000). What it keeps when it must cut is the nearest and most connected:
//! the seeds first, in the order named (or found), then the reached nodes by
//! hop distance, then by degree (most edges first), then by id. It answers only the edges between the nodes it
//! returns, and says how many nodes were reachable before the cut.
//!
//! The view it reads is the caller's (ADR-0028 D3): the runner hands every
//! read tool the view the caller may see, so a hidden document's entities
//! are neither seeds nor reached.

use super::inventory_tools::{int_param, public_row, str_param, truthy_str};
use super::paging::degree;
use super::query::{self, SearchFilters, cited_by, edge_row, search, text, type_layer};
use super::view::GraphView;
use elitea_engine_core::errors::EngineError;
use elitea_engine_core::pyjson::dumps;
use elitea_engine_core::pyvalue::py_str;
use indexmap::{IndexMap, IndexSet};
use serde_json::{Map, Value, json};
use std::cmp::Reverse;
use std::fmt::Write as _;

/// The node cap when the caller names none.
pub const DEFAULT_MAX_NODES: i64 = 500;

/// The node cap no caller can exceed: a larger `max_nodes` is clamped.
pub const MAX_NODES_CAP: i64 = 2_000;

/// The deepest walk (`depth` is clamped to 1..=3, as
/// `get_entity_neighbors`'s).
const MAX_DEPTH: i64 = 3;

/// The `max_nodes` parameter, clamped to `1..=MAX_NODES_CAP`.
///
/// # Errors
///
/// A `ValueError` for a value that is not a number.
pub fn max_nodes_param(params: &Map<String, Value>) -> Result<usize, EngineError> {
    let wanted = int_param(params, "max_nodes", DEFAULT_MAX_NODES)?.clamp(1, MAX_NODES_CAP);
    Ok(usize::try_from(wanted).unwrap_or(1))
}

/// A list parameter: a JSON array's items as text, or a comma-separated
/// string's trimmed parts; empty items dropped.
fn list_param(params: &Map<String, Value>, key: &str) -> Vec<String> {
    let items: Vec<String> = match params.get(key) {
        Some(Value::Array(items)) => items.iter().map(py_str).collect(),
        Some(Value::String(text)) => text.split(',').map(str::to_owned).collect(),
        _ => Vec::new(),
    };
    items
        .into_iter()
        .map(|item| item.trim().to_owned())
        .filter(|item| !item.is_empty())
        .collect()
}

fn lowered_set(items: Vec<String>) -> IndexSet<String> {
    items.into_iter().map(|item| item.to_lowercase()).collect()
}

/// The node filters: `entity_types`, `layers`, `source_toolkit`.
struct NodeFilter {
    types: IndexSet<String>,
    layers: IndexSet<String>,
    source: Option<String>,
}

impl NodeFilter {
    fn admits(&self, view: &GraphView, id: &str) -> bool {
        let Some(node) = view.node(id) else {
            return false;
        };
        let kind = text(node, "type").to_lowercase();
        if !self.types.is_empty() && !self.types.contains(&kind) {
            return false;
        }
        if !self.layers.is_empty() {
            let layer = text(node, "layer").to_lowercase();
            if !self.layers.contains(&layer) && !self.layers.contains(type_layer(&kind)) {
                return false;
            }
        }
        self.source
            .as_deref()
            .is_none_or(|source| cited_by(node, source))
    }
}

/// Whether an edge's `relation_type` (any case; `RELATED` when it has none)
/// is one the caller asked for (every type when none was).
fn relation_admitted(relation_types: &IndexSet<String>, attributes: &Map<String, Value>) -> bool {
    relation_types.is_empty()
        || relation_types.contains(
            &attributes
                .get("relation_type")
                .and_then(Value::as_str)
                .unwrap_or("RELATED")
                .to_lowercase(),
        )
}

/// The seeds: the named ids the view holds (in the order named), else the
/// hits of a search over `query`, as `search_graph` finds them (its `top_k`,
/// default 10), admitted by the node filters.
fn seeds_of(
    view: &GraphView,
    params: &Map<String, Value>,
    filter: &NodeFilter,
) -> Result<(IndexSet<String>, Vec<String>), EngineError> {
    let named = list_param(params, "seeds");
    if !named.is_empty() {
        let (found, missing): (Vec<String>, Vec<String>) =
            named.into_iter().partition(|id| view.node(id).is_some());
        return Ok((found.into_iter().collect(), missing));
    }
    let query_text = str_param(params, "query", "");
    if query_text.trim().is_empty() {
        return Ok((IndexSet::new(), Vec::new()));
    }
    let top_k = int_param(params, "top_k", 10)?;
    let entity_type = truthy_str(params, "entity_type");
    let hits = search(
        view,
        &query_text,
        i64::MAX,
        SearchFilters {
            entity_type: entity_type.as_deref(),
            ..SearchFilters::default()
        },
    );
    let admitted: Vec<String> = hits
        .into_iter()
        .map(|hit| hit.id)
        .filter(|id| filter.admits(view, id))
        .collect();
    let kept = query::head_len(admitted.len(), top_k);
    Ok((admitted.into_iter().take(kept).collect(), Vec::new()))
}

/// The bounded neighbourhood.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Subgraph {
    /// The returned ids, ranked (seeds in order, then hop, degree
    /// descending, id), with their hop.
    pub nodes: Vec<(String, usize)>,
    /// The nodes reachable within the depth, before the cap.
    pub reachable_total: usize,
    /// The seeds returned.
    pub seeds: Vec<String>,
    /// The seeds the cap cut (only when `max_nodes` is below their count).
    pub dropped_seeds: Vec<String>,
    /// Named seeds the caller's view does not hold.
    pub missing: Vec<String>,
    /// The cap applied: `max_nodes` clamped to `1..=MAX_NODES_CAP`.
    pub max_nodes: usize,
}

impl Subgraph {
    /// Whether the cap cut nodes off.
    #[must_use]
    pub fn truncated(&self) -> bool {
        self.reachable_total > self.nodes.len()
    }
}

/// Walk `depth` hops out from `seeds` in both directions over the admitted
/// relations, keeping the nodes the filter admits (a seed is always kept):
/// every reached id with its hop, the seeds first in their order, then the
/// rest by hop, then degree (most edges first), then id.
#[must_use]
pub fn walk(
    view: &GraphView,
    seeds: &IndexSet<String>,
    depth: usize,
    admits: impl Fn(&str) -> bool,
    relation_types: &IndexSet<String>,
) -> Vec<(String, usize)> {
    let mut hops: IndexMap<String, usize> = seeds.iter().map(|id| (id.clone(), 0)).collect();
    let mut frontier: Vec<String> = seeds.iter().cloned().collect();
    for hop in 1..=depth {
        let mut next = Vec::new();
        for id in &frontier {
            let neighbours = view
                .out_edges(id)
                .chain(view.in_edges(id))
                .filter(|(_, attributes)| relation_admitted(relation_types, attributes))
                .map(|(other, _)| other);
            for other in neighbours {
                if !hops.contains_key(other) && admits(other) {
                    hops.insert(other.to_owned(), hop);
                    next.push(other.to_owned());
                }
            }
        }
        if next.is_empty() {
            break;
        }
        frontier = next;
    }
    let mut ranked: Vec<(String, usize)> = hops.into_iter().collect();
    ranked.sort_by_cached_key(|(id, hop)| {
        let seed = seeds.get_index_of(id).unwrap_or(usize::MAX);
        (*hop, seed, Reverse(degree(view, id)), id.clone())
    });
    ranked
}

/// `get_subgraph`'s computation, without the answer's shape.
///
/// # Errors
///
/// A non-numeric `depth`, `max_nodes` or `top_k`.
pub fn subgraph(view: &GraphView, params: &Map<String, Value>) -> Result<Subgraph, EngineError> {
    let depth = usize::try_from(int_param(params, "depth", 1)?.clamp(1, MAX_DEPTH)).unwrap_or(1);
    let max_nodes = max_nodes_param(params)?;
    let filter = NodeFilter {
        types: lowered_set(list_param(params, "entity_types")),
        layers: lowered_set(list_param(params, "layers")),
        source: truthy_str(params, "source_toolkit"),
    };
    let relation_types = lowered_set(list_param(params, "relation_types"));
    let (seeds, missing) = seeds_of(view, params, &filter)?;
    let mut ranked = walk(
        view,
        &seeds,
        depth,
        |id| filter.admits(view, id),
        &relation_types,
    );
    let reachable_total = ranked.len();
    ranked.truncate(max_nodes);
    let (kept, dropped_seeds): (Vec<String>, Vec<String>) = seeds
        .into_iter()
        .partition(|seed| ranked.iter().any(|(id, _)| id == seed));
    Ok(Subgraph {
        nodes: ranked,
        reachable_total,
        seeds: kept,
        dropped_seeds,
        missing,
        max_nodes,
    })
}

/// `get_subgraph`: JSON unless `output_format` is `text`.
///
/// # Errors
///
/// A non-numeric `depth`, `max_nodes` or `top_k`.
pub fn get_subgraph(view: &GraphView, params: &Map<String, Value>) -> Result<String, EngineError> {
    let json = params
        .get("output_format")
        .and_then(Value::as_str)
        .is_none_or(|format| !format.trim().eq_ignore_ascii_case("text"));
    let named = !list_param(params, "seeds").is_empty();
    if !named && str_param(params, "query", "").trim().is_empty() {
        let message = "get_subgraph needs seeds (entity ids) or a query";
        return Ok(if json {
            dumps(&json!({"nodes": [], "edges": [], "error": message}))
        } else {
            message.to_owned()
        });
    }
    let relation_types = lowered_set(list_param(params, "relation_types"));
    let found = subgraph(view, params)?;
    let kept: IndexSet<&str> = found.nodes.iter().map(|(id, _)| id.as_str()).collect();
    let mut edges = Vec::new();
    for id in &kept {
        for (target, attributes) in view.out_edges(id) {
            if kept.contains(target) && relation_admitted(&relation_types, attributes) {
                edges.push(edge_row(id, target, attributes));
            }
        }
    }
    if json {
        let nodes: Vec<Value> = found
            .nodes
            .iter()
            .map(|(id, _)| public_row(view, id))
            .collect();
        let hops: Map<String, Value> = found
            .nodes
            .iter()
            .map(|(id, hop)| (id.clone(), json!(hop)))
            .collect();
        return Ok(dumps(&json!({
            "nodes": nodes,
            "edges": edges,
            "hops": hops,
            "seeds": found.seeds,
            "dropped_seeds": found.dropped_seeds,
            "missing": found.missing,
            "max_nodes": found.max_nodes,
            "truncated": found.truncated(),
            "reachable_total": found.reachable_total,
            "total_nodes": found.nodes.len(),
            "total_edges": edges.len(),
            "revision": view.revision,
        })));
    }
    let mut output = format!(
        "Subgraph of {} node(s) and {} edge(s) around {} seed(s)",
        found.nodes.len(),
        edges.len(),
        found.seeds.len()
    );
    if found.truncated() {
        let _ = write!(
            output,
            " (cut from {} reachable; raise max_nodes or narrow the filters)",
            found.reachable_total
        );
    }
    output.push_str(":\n\n");
    for (id, hop) in &found.nodes {
        let node = view.node(id).cloned().unwrap_or_default();
        let _ = writeln!(
            output,
            "- **{}** ({}) hop {hop}",
            text(&node, "name"),
            text(&node, "type")
        );
    }
    Ok(output)
}

//! Paging and ordering of the graph listings (#3970): `search_graph`'s JSON
//! form and `list_entities_by_{type,layer,source}`.
//!
//! A listing reads one [`GraphView`], which is a snapshot of one stored
//! revision, so an `offset` walks the same ordered list from page to page;
//! every order ends in the entity id, so it is total. The JSON answers
//! report the revision a page was read at: a client that sees it change
//! starts again from the first page.

use super::inventory_tools::int_param;
use super::query::text;
use super::view::GraphView;
use elitea_engine_core::errors::{EngineError, ErrorType};
use serde_json::{Map, Value};
use std::cmp::Reverse;
use std::collections::HashMap;
use std::hash::BuildHasher;

/// The orders a listing takes (`sort`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Sort {
    /// Name (any case), then id.
    Name,
    /// Type (any case), then name, then id.
    Type,
    /// Edges in and out, most first, then id.
    Degree,
    /// Search score, highest first, then name, then id. A listing without
    /// a query has no score, and orders by name.
    Score,
}

impl Sort {
    /// The `sort` parameter; `None` when absent or empty, which keeps the
    /// listing's own order (search score for a query, graph order for a
    /// list — the order the frozen parity answers were recorded in).
    ///
    /// # Errors
    ///
    /// A `ValueError` naming the accepted values.
    pub fn from_params(params: &Map<String, Value>) -> Result<Option<Self>, EngineError> {
        let Some(raw) = params.get("sort").and_then(Value::as_str).map(str::trim) else {
            return match params.get("sort") {
                None | Some(Value::Null) => Ok(None),
                Some(_) => Err(Self::refusal()),
            };
        };
        match raw.to_ascii_lowercase().as_str() {
            "" => Ok(None),
            "name" => Ok(Some(Self::Name)),
            "type" => Ok(Some(Self::Type)),
            "degree" => Ok(Some(Self::Degree)),
            "score" => Ok(Some(Self::Score)),
            _ => Err(Self::refusal()),
        }
    }

    fn refusal() -> EngineError {
        EngineError::new(
            ErrorType::Value,
            "sort must be one of: name, type, degree, score",
        )
    }
}

/// The `offset` parameter: absent is 0, a negative one is 0.
///
/// # Errors
///
/// A `ValueError` for a value that is not a number.
pub fn offset_param(params: &Map<String, Value>) -> Result<usize, EngineError> {
    let offset = int_param(params, "offset", 0)?;
    Ok(usize::try_from(offset).unwrap_or(0))
}

/// How many edges touch `id`, both directions.
#[must_use]
pub fn degree(view: &GraphView, id: &str) -> usize {
    view.out_edges(id).count() + view.in_edges(id).count()
}

fn lowered(view: &GraphView, id: &str, key: &str) -> String {
    view.node(id)
        .map_or_else(String::new, |node| text(node, key).to_lowercase())
}

/// Order `ids` by `sort`; `scores` are a search's (absent ids score 0).
/// Each id's key is read once.
pub fn sort_ids<S: BuildHasher>(
    view: &GraphView,
    ids: &mut [String],
    sort: Sort,
    scores: Option<&HashMap<String, f64, S>>,
) {
    match (sort, scores) {
        (Sort::Name, _) | (Sort::Score, None) => {
            ids.sort_by_cached_key(|id| (lowered(view, id, "name"), id.clone()));
        }
        (Sort::Type, _) => ids.sort_by_cached_key(|id| {
            (
                lowered(view, id, "type"),
                lowered(view, id, "name"),
                id.clone(),
            )
        }),
        (Sort::Degree, _) => {
            ids.sort_by_cached_key(|id| (Reverse(degree(view, id)), id.clone()));
        }
        (Sort::Score, Some(scores)) => {
            let mut keyed: Vec<(f64, String, String)> = ids
                .iter()
                .map(|id| {
                    let score = scores.get(id).copied().unwrap_or(0.0);
                    (score, lowered(view, id, "name"), id.clone())
                })
                .collect();
            keyed.sort_by(|a, b| {
                b.0.total_cmp(&a.0)
                    .then_with(|| a.1.cmp(&b.1))
                    .then_with(|| a.2.cmp(&b.2))
            });
            for (slot, (_, _, id)) in ids.iter_mut().zip(keyed) {
                *slot = id;
            }
        }
    }
}

/// One page of an ordered listing.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Page<T> {
    /// The page's items.
    pub items: Vec<T>,
    /// The matches before the page was cut.
    pub total: usize,
    pub offset: usize,
    pub limit: i64,
}

/// `items[offset:][:limit]`, with the listing's own reading of `limit`:
/// `zero_is_all` is the list tools' `if limit:` (0 lists everything), else
/// Python's slice (`search_graph`'s `[:top_k]`, where 0 is nothing). A
/// negative limit counts from the end of what is left, as Python's slice.
#[must_use]
pub fn page<T>(items: Vec<T>, offset: usize, limit: i64, zero_is_all: bool) -> Page<T> {
    let total = items.len();
    let mut rest: Vec<T> = items.into_iter().skip(offset).collect();
    if !(zero_is_all && limit == 0) {
        rest.truncate(super::query::head_len(rest.len(), limit));
    }
    Page {
        items: rest,
        total,
        offset,
        limit,
    }
}

/// The paging keys a JSON listing appends: `total`, `offset`, `limit` and
/// the `revision` the page was read at.
pub fn append_paging<T>(document: &mut Map<String, Value>, page: &Page<T>, view: &GraphView) {
    document.insert("total".to_owned(), Value::from(page.total));
    document.insert("offset".to_owned(), Value::from(page.offset));
    document.insert("limit".to_owned(), Value::from(page.limit));
    document.insert("revision".to_owned(), Value::from(view.revision));
}

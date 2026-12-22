use std::collections::{HashMap, HashSet};
use std::hash::{BuildHasher as _, RandomState};
use std::rc::Rc;

use serde_json::{Map, Value};

use super::client::{
    PostmanClientError, PostmanClientErrorCode, invalid_input, invalid_response, item_id, quoted,
    resource_exhausted,
};

const MAX_TREE_DEPTH: usize = 64;
const MAX_TREE_ITEMS: usize = 4_096;
const MAX_TREE_PATH_BYTES: usize = 4 * 1_024;
/// The most matches an ambiguous path names in its error.
const MAX_NAMED_MATCHES: usize = 5;

#[derive(Clone, Copy)]
pub(super) enum TreeKind {
    Folder,
    Request,
}

impl TreeKind {
    const fn noun(self) -> &'static str {
        match self {
            Self::Folder => "Folder",
            Self::Request => "Request",
        }
    }

    fn matches(self, item: &Value) -> bool {
        item.get(match self {
            Self::Folder => "item",
            Self::Request => "request",
        })
        .is_some()
    }
}

/// The name that tells an item apart from a sibling of the same name (#4248):
/// Postman lets siblings share a name, and only the ID is unique.
fn name_with_id(name: &str, item: &Value) -> Option<String> {
    item_id(item).ok().map(|id| format!("{name} (id: {id})"))
}

fn item_name(item: &Value) -> Result<&str, PostmanClientError> {
    item.get("name")
        .and_then(Value::as_str)
        .ok_or_else(invalid_response)
}

pub(super) fn path_parts(path: &str) -> Vec<&str> {
    path.split('/')
        .map(str::trim)
        .filter(|part| !part.is_empty())
        .collect()
}

/// The items of a collection in order, each with its own path: a name that
/// siblings share, ignoring case as path lookup does, is written with the
/// item's ID. No two items get the same path.
pub(super) struct TreeWalk<'a> {
    stack: Vec<(Rc<str>, usize, &'a Value, bool)>,
    /// Hashes of the paths given so far: a tree can hold many long paths.
    seen: HashSet<u64>,
    hasher: RandomState,
}

impl<'a> TreeWalk<'a> {
    pub(super) fn new(items: &'a [Value]) -> Result<Self, PostmanClientError> {
        let mut walk = Self {
            stack: Vec::new(),
            seen: HashSet::new(),
            hasher: RandomState::new(),
        };
        walk.push(&Rc::from(""), items)?;
        Ok(walk)
    }

    /// The item at `indexes` and everything below it.
    pub(super) fn below(items: &'a [Value], indexes: &[usize]) -> Result<Self, PostmanClientError> {
        let mut walk = Self::new(items)?;
        for (depth, index) in indexes.iter().enumerate() {
            let entry = walk
                .stack
                .iter()
                .find(|entry| entry.1 == *index)
                .cloned()
                .ok_or_else(invalid_response)?;
            walk.stack = vec![entry];
            if depth + 1 < indexes.len() {
                walk.next_item()?.ok_or_else(invalid_response)?;
            }
        }
        Ok(walk)
    }

    fn push(&mut self, parent: &Rc<str>, items: &'a [Value]) -> Result<(), PostmanClientError> {
        let mut counts = HashMap::<String, usize>::new();
        for item in items {
            *counts
                .entry(item_name(item)?.to_ascii_lowercase())
                .or_default() += 1;
        }
        for (index, item) in items.iter().enumerate().rev() {
            let shared = counts
                .get(&item_name(item)?.to_ascii_lowercase())
                .is_some_and(|count| *count > 1);
            self.stack.push((Rc::clone(parent), index, item, shared));
        }
        Ok(())
    }

    pub(super) fn next_item(&mut self) -> Result<Option<(String, &'a Value)>, PostmanClientError> {
        let Some((parent, index, item, shared)) = self.stack.pop() else {
            return Ok(None);
        };
        let name = item_name(item)?;
        let joined = |name: &str| {
            if parent.is_empty() {
                name.to_owned()
            } else {
                format!("{parent}/{name}")
            }
        };
        let with_id =
            || name_with_id(name, item).unwrap_or_else(|| format!("{name} (#{})", index + 1));
        let mut path = if shared {
            joined(&with_id())
        } else {
            joined(name)
        };
        if !self.is_new(&path) {
            path = joined(&with_id());
            while !self.is_new(&path) {
                path.push('\'');
            }
        }
        if path.len() > MAX_TREE_PATH_BYTES {
            return Err(resource_exhausted());
        }
        if let Some(children) = item.get("item") {
            let children = children.as_array().ok_or_else(invalid_response)?;
            self.push(&Rc::from(path.as_str()), children)?;
        }
        Ok(Some((path, item)))
    }

    fn is_new(&mut self, path: &str) -> bool {
        self.seen
            .insert(self.hasher.hash_one(path.to_ascii_lowercase()))
    }
}

/// The items a path names, as `(indexes, path with the last ID)`.
struct Matches {
    kind: TreeKind,
    found: Vec<(Vec<usize>, String)>,
}

impl Matches {
    /// Each item is one of its own name or its name with the ID, so an
    /// ambiguous path has one unambiguous form per match. A name may itself
    /// hold a `/`, so it can take more than one part of the path.
    fn collect(
        &mut self,
        items: &[Value],
        parts: &[&str],
        indexes: &mut Vec<usize>,
        parent: &str,
    ) -> Result<(), PostmanClientError> {
        for (index, item) in items.iter().enumerate() {
            let name = item_name(item)?;
            let with_id = name_with_id(name, item);
            for label in std::iter::once(name).chain(with_id.as_deref()) {
                let label_parts = path_parts(label);
                let taken = label_parts.len();
                let is_prefix = taken > 0
                    && taken <= parts.len()
                    && label_parts
                        .iter()
                        .zip(parts)
                        .all(|(left, right)| left.eq_ignore_ascii_case(right));
                if !is_prefix {
                    continue;
                }
                indexes.push(index);
                let own = with_id.as_deref().unwrap_or(name);
                let path = if parent.is_empty() {
                    own.to_owned()
                } else {
                    format!("{parent}/{own}")
                };
                if taken == parts.len() {
                    if self.kind.matches(item) {
                        self.found.push((indexes.clone(), path));
                    }
                } else if let Some(children) = item.get("item").and_then(Value::as_array) {
                    self.collect(
                        children,
                        parts.get(taken..).unwrap_or_default(),
                        indexes,
                        &path,
                    )?;
                }
                indexes.pop();
                break;
            }
        }
        Ok(())
    }
}

/// The one item of `kind` that `path` names, `None` when there is none, and a
/// conflict that names the choices when there are several.
pub(super) fn resolve_indices(
    collection: &Map<String, Value>,
    path: &str,
    kind: TreeKind,
) -> Result<Option<Vec<usize>>, PostmanClientError> {
    let parts = path_parts(path);
    if parts.is_empty() || parts.len() > MAX_TREE_DEPTH {
        return Err(invalid_input());
    }
    let items = collection
        .get("item")
        .and_then(Value::as_array)
        .ok_or_else(invalid_response)?;
    let mut matches = Matches {
        kind,
        found: Vec::new(),
    };
    matches.collect(items, &parts, &mut Vec::new(), "")?;
    let count = matches.found.len();
    if count > 1 {
        let choices = matches
            .found
            .iter()
            .take(MAX_NAMED_MATCHES)
            .map(|(_, path)| quoted(path))
            .collect::<Vec<_>>()
            .join(", ");
        let more = if count > MAX_NAMED_MATCHES {
            " and others"
        } else {
            ""
        };
        return Err(PostmanClientError::explained(
            PostmanClientErrorCode::Conflict,
            format!(
                "The path {} matches {count} items of the type {}. Repeat the call with one of these paths: {choices}{more}.",
                quoted(path),
                kind.noun().to_ascii_lowercase()
            ),
        ));
    }
    Ok(matches.found.pop().map(|(indexes, _)| indexes))
}

/// [`resolve_indices`], with an error that names the missing path.
pub(super) fn require_indices(
    collection: &Map<String, Value>,
    path: &str,
    kind: TreeKind,
) -> Result<Vec<usize>, PostmanClientError> {
    resolve_indices(collection, path, kind)?.ok_or_else(|| {
        PostmanClientError::explained(
            PostmanClientErrorCode::NotFound,
            format!(
                "{} {} was not found in the collection. Give the full path from the collection root, for example Folder/Name. To see the paths, use get_collection or search_requests.",
                kind.noun(),
                quoted(path)
            ),
        )
    })
}

pub(super) fn require_item<'a>(
    collection: &'a Map<String, Value>,
    path: &str,
    kind: TreeKind,
) -> Result<&'a Value, PostmanClientError> {
    item_at(collection, &require_indices(collection, path, kind)?)
}

/// Where the item at `target` is after the item at `removed` is taken out.
pub(super) fn indexes_after_removal(removed: &[usize], mut target: Vec<usize>) -> Vec<usize> {
    if let Some((last, parent)) = removed.split_last()
        && target.starts_with(parent)
        && let Some(index) = target.get_mut(parent.len())
        && *index > *last
    {
        *index -= 1;
    }
    target
}

/// The items directly in a folder, or at the collection root.
pub(super) fn children_at<'a>(
    collection: &'a Map<String, Value>,
    parent: Option<&[usize]>,
) -> Result<&'a [Value], PostmanClientError> {
    let items = match parent {
        Some(indexes) => item_at(collection, indexes)?.get("item"),
        None => collection.get("item"),
    };
    items
        .and_then(Value::as_array)
        .map(Vec::as_slice)
        .ok_or_else(invalid_response)
}

pub(super) fn item_at<'a>(
    collection: &'a Map<String, Value>,
    indexes: &[usize],
) -> Result<&'a Value, PostmanClientError> {
    let items = collection
        .get("item")
        .and_then(Value::as_array)
        .ok_or_else(invalid_response)?;
    item_at_slice(items, indexes)
}

fn item_at_slice<'a>(
    items: &'a [Value],
    indexes: &[usize],
) -> Result<&'a Value, PostmanClientError> {
    let (index, rest) = indexes.split_first().ok_or_else(invalid_input)?;
    let item = items.get(*index).ok_or_else(invalid_response)?;
    if rest.is_empty() {
        return Ok(item);
    }
    let children = item
        .get("item")
        .and_then(Value::as_array)
        .ok_or_else(invalid_response)?;
    item_at_slice(children, rest)
}

pub(super) fn remove_at(
    collection: &mut Map<String, Value>,
    indexes: &[usize],
) -> Result<Value, PostmanClientError> {
    let items = collection
        .get_mut("item")
        .and_then(Value::as_array_mut)
        .ok_or_else(invalid_response)?;
    remove_from_slice(items, indexes)
}

fn remove_from_slice(
    items: &mut Vec<Value>,
    indexes: &[usize],
) -> Result<Value, PostmanClientError> {
    let (index, rest) = indexes.split_first().ok_or_else(invalid_input)?;
    if rest.is_empty() {
        if *index >= items.len() {
            return Err(invalid_response());
        }
        return Ok(items.remove(*index));
    }
    let item = items.get_mut(*index).ok_or_else(invalid_response)?;
    let children = item
        .get_mut("item")
        .and_then(Value::as_array_mut)
        .ok_or_else(invalid_response)?;
    remove_from_slice(children, rest)
}

pub(super) fn append_at(
    collection: &mut Map<String, Value>,
    parent: Option<&[usize]>,
    value: Value,
) -> Result<(), PostmanClientError> {
    if let Some(indexes) = parent {
        let items = collection
            .get_mut("item")
            .and_then(Value::as_array_mut)
            .ok_or_else(invalid_response)?;
        let folder = item_mut_at_slice(items, indexes)?;
        let children = folder
            .get_mut("item")
            .and_then(Value::as_array_mut)
            .ok_or_else(invalid_response)?;
        if children.len() >= MAX_TREE_ITEMS {
            return Err(resource_exhausted());
        }
        children.push(value);
        return Ok(());
    }
    let items = collection
        .get_mut("item")
        .and_then(Value::as_array_mut)
        .ok_or_else(invalid_response)?;
    if items.len() >= MAX_TREE_ITEMS {
        return Err(resource_exhausted());
    }
    items.push(value);
    Ok(())
}

fn item_mut_at_slice<'a>(
    items: &'a mut [Value],
    indexes: &[usize],
) -> Result<&'a mut Value, PostmanClientError> {
    let (index, rest) = indexes.split_first().ok_or_else(invalid_input)?;
    let item = items.get_mut(*index).ok_or_else(invalid_response)?;
    if rest.is_empty() {
        return Ok(item);
    }
    let children = item
        .get_mut("item")
        .and_then(Value::as_array_mut)
        .ok_or_else(invalid_response)?;
    item_mut_at_slice(children, rest)
}

pub(super) fn strip_ids(value: &mut Value) -> Result<(), PostmanClientError> {
    let root = value.as_object_mut().ok_or_else(invalid_response)?;
    let is_collection = root.contains_key("collection") || root.contains_key("info");
    let collection_or_item = if root.contains_key("collection") {
        root.get_mut("collection")
            .and_then(Value::as_object_mut)
            .ok_or_else(invalid_response)?
    } else {
        root
    };
    let mut stack = Vec::new();
    if is_collection {
        if let Some(info) = collection_or_item
            .get_mut("info")
            .and_then(Value::as_object_mut)
        {
            info.remove("_postman_id");
            info.remove("id");
            info.remove("uid");
        }
        if let Some(items) = collection_or_item
            .get_mut("item")
            .and_then(Value::as_array_mut)
        {
            stack.extend(items.iter_mut());
        }
    } else {
        collection_or_item.remove("id");
        collection_or_item.remove("uid");
        collection_or_item.remove("_postman_id");
        if let Some(items) = collection_or_item
            .get_mut("item")
            .and_then(Value::as_array_mut)
        {
            stack.extend(items.iter_mut());
        }
    }
    let mut nodes = 0usize;
    while let Some(node) = stack.pop() {
        nodes = nodes.checked_add(1).ok_or_else(resource_exhausted)?;
        if nodes > MAX_TREE_ITEMS * MAX_TREE_DEPTH {
            return Err(resource_exhausted());
        }
        let object = node.as_object_mut().ok_or_else(invalid_response)?;
        object.remove("id");
        object.remove("uid");
        object.remove("_postman_id");
        if let Some(children) = object.get_mut("item").and_then(Value::as_array_mut) {
            stack.extend(children.iter_mut());
        }
    }
    Ok(())
}

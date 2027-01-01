//! Mail folders: how a call names one, and the list of them.
//!
//! A folder is named by a well-known name (`inbox`), an id, a path
//! (`Inbox/Projects`) or its display name. A path is followed one level at a
//! time; a bare name that is not a top-level folder must match one folder of
//! the whole mailbox.

use std::collections::VecDeque;

use serde_json::{Map, Value, json};

use super::mail::{MAX_SCAN, Mail, PAGE_SIZE, READ, is_all_folders};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::graph::{field, is_id};
use crate::toolkits::families::microsoft_delegated::toolset::Failure;
use crate::toolkits::families::microsoft_graph_common::Collected;

const WELL_KNOWN: [&str; 11] = [
    "inbox",
    "sentitems",
    "drafts",
    "deleteditems",
    "archive",
    "junkemail",
    "outbox",
    "clutter",
    "conversationhistory",
    "msgfolderroot",
    "scheduled",
];
const FOLDER_FIELDS: &str =
    "id,displayName,parentFolderId,childFolderCount,totalItemCount,unreadItemCount";
/// A display name of this length or more is read as an id.
const MIN_ID_CHARS: usize = 40;
const MAX_DEPTH: usize = 32;
/// Every folder with children costs one request.
const MAX_WALK_REQUESTS: usize = 200;
const MAX_AMBIGUOUS_SHOWN: usize = 10;
const DELETED_ITEMS: &str = "deleteditems";
const IS_A_DELETE: &str = "destination_folder is Deleted Items or a folder in it, so this would delete the message. Use delete_message, which asks the person first";
const NOT_IN_THE_TREE: &str =
    "destination_folder is not one of the folders that list_folders shows, so nothing was moved";

struct Folder {
    id: String,
    path: String,
}

impl Mail {
    /// The id (or well-known name) of the folder a call names.
    pub(super) async fn resolve_folder(&self, folder: &str) -> Result<String, Failure> {
        match direct_reference(folder) {
            Some(reference) => Ok(reference),
            None => self.find_folder(folder).await.map(|found| found.id),
        }
    }

    /// The folders below `parent`, or the top-level ones.
    async fn children(&self, parent: Option<&str>, limit: usize) -> Result<Collected, Failure> {
        let path = match parent {
            Some(parent) => vec!["mailFolders", parent, "childFolders"],
            None => vec!["mailFolders"],
        };
        let url = self.graph.url(
            &path,
            &[("$top", &PAGE_SIZE.to_string()), ("$select", FOLDER_FIELDS)],
        )?;
        self.graph
            .collect(url, &[], READ, (limit, limit), None)
            .await
    }

    async fn find_folder(&self, folder: &str) -> Result<Folder, Failure> {
        let shown: String = folder.trim().chars().take(100).collect();
        let not_found = || {
            Failure::NotFound(format!(
                "folder '{shown}' was not found. Use list_folders to see the folders"
            ))
        };
        let names: Vec<String> = folder
            .split('/')
            .map(|name| name.trim().to_lowercase())
            .filter(|name| !name.is_empty())
            .collect();
        if names.is_empty() || names.len() > MAX_DEPTH {
            return Err(not_found());
        }
        let mut found: Option<Folder> = None;
        for name in &names {
            let parent = found.as_ref().map(|folder| folder.id.as_str());
            let level = self.children(parent, MAX_SCAN).await?;
            let next = level
                .items
                .iter()
                .find(|item| display_name(item).to_lowercase() == *name);
            let Some((item, id)) = next.and_then(|item| Some((item, folder_id(item)?))) else {
                found = None;
                break;
            };
            found = Some(Folder {
                path: join(
                    found.as_ref().map_or("", |folder| folder.path.as_str()),
                    display_name(item),
                ),
                id: id.to_owned(),
            });
        }
        if let Some(found) = found {
            return Ok(found);
        }
        let [name] = names.as_slice() else {
            return Err(not_found());
        };
        let (folders, _) = self.walk(None, "", None).await?;
        let mut matches = folders
            .iter()
            .filter(|item| display_name(item).to_lowercase() == *name);
        let Some(first) = matches.next() else {
            return Err(not_found());
        };
        let others: Vec<&Value> = matches.collect();
        if others.is_empty() {
            return Ok(Folder {
                id: folder_id(first).ok_or_else(not_found)?.to_owned(),
                path: path_of(first).to_owned(),
            });
        }
        let paths: Vec<String> = std::iter::once(first)
            .chain(others)
            .take(MAX_AMBIGUOUS_SHOWN)
            .map(|item| format!("'{}'", path_of(item)))
            .collect();
        Err(Failure::Input(format!(
            "more than one folder is named '{shown}': use the full path or the id. Matches: {}",
            paths.join(", ")
        )))
    }

    /// Every folder below `root`, level by level, and whether some were left
    /// out.
    async fn walk(
        &self,
        root: Option<&str>,
        root_path: &str,
        depth: Option<usize>,
    ) -> Result<(Vec<Value>, bool), Failure> {
        let mut folders: Vec<Value> = Vec::new();
        let mut waiting =
            VecDeque::from([(root.map(str::to_owned), root_path.to_owned(), 1_usize)]);
        let mut capped = false;
        let mut requests = 0_usize;
        while let Some((parent, parent_path, level)) = waiting.pop_front() {
            if folders.len() >= MAX_SCAN || requests >= MAX_WALK_REQUESTS {
                return Ok((folders, true));
            }
            requests += 1;
            let found = self
                .children(parent.as_deref(), MAX_SCAN - folders.len())
                .await?;
            capped |= found.has_more;
            for item in &found.items {
                let path = join(&parent_path, display_name(item));
                let has_children = count(item, "childFolderCount") > 0;
                if has_children
                    && depth.is_none_or(|depth| level < depth)
                    && let Some(id) = folder_id(item)
                {
                    waiting.push_back((Some(id.to_owned()), path.clone(), level + 1));
                }
                folders.push(json!({
                    "id": field(item, "id"),
                    "displayName": field(item, "displayName"),
                    "path": path,
                    "childFolderCount": field(item, "childFolderCount"),
                    "totalItemCount": field(item, "totalItemCount"),
                    "unreadItemCount": field(item, "unreadItemCount"),
                }));
            }
        }
        Ok((folders, capped))
    }

    async fn folder(&self, id: &str) -> Result<Map<String, Value>, Failure> {
        let url = self.graph.url(
            &["mailFolders", id],
            &[("$select", "id,displayName,parentFolderId")],
        )?;
        self.graph.get(url, &[], READ).await
    }

    /// Refuse a folder in which a message counts as deleted. A move does not
    /// ask the person, and a delete does. The folder is climbed to the root by
    /// the ids Graph returns, so its name or language does not matter. The
    /// recoverable items are not below the root, so they are refused too.
    pub(super) async fn check_not_deleted(&self, folder: &str) -> Result<(), Failure> {
        let is_a_delete = || Failure::Input(IS_A_DELETE.to_owned());
        let not_in_the_tree = || Failure::Input(NOT_IN_THE_TREE.to_owned());
        if folder == DELETED_ITEMS {
            return Err(is_a_delete());
        }
        let deleted = Value::Object(self.folder(DELETED_ITEMS).await?);
        let deleted = folder_id(&deleted).ok_or_else(not_in_the_tree)?;
        let root = Value::Object(self.folder("msgfolderroot").await?);
        let root = folder_id(&root).ok_or_else(not_in_the_tree)?;
        let mut current = folder.to_owned();
        for _ in 0..MAX_DEPTH {
            let node = Value::Object(self.folder(&current).await?);
            let parent = node.get("parentFolderId").and_then(Value::as_str);
            let here = [folder_id(&node), parent];
            if here.contains(&Some(deleted)) {
                return Err(is_a_delete());
            }
            if here.contains(&Some(root)) {
                return Ok(());
            }
            match parent {
                Some(parent) if is_id(parent) => parent.clone_into(&mut current),
                _ => break,
            }
        }
        Err(not_in_the_tree())
    }

    /// The path of a folder known by id, found by climbing to the root.
    async fn folder_path(&self, id: &str) -> Result<String, Failure> {
        let root = self.folder("msgfolderroot").await?;
        let root = root.get("id").and_then(Value::as_str);
        let mut names = Vec::new();
        let mut current = id.to_owned();
        for _ in 0..MAX_DEPTH {
            let node = Value::Object(self.folder(&current).await?);
            names.push(display_name(&node).to_owned());
            match node.get("parentFolderId").and_then(Value::as_str) {
                Some(parent) if Some(parent) != root && is_id(parent) => {
                    parent.clone_into(&mut current);
                }
                _ => break,
            }
        }
        names.reverse();
        Ok(names.join("/"))
    }

    pub(super) async fn list_folders(&self, arguments: &Arguments) -> Result<Value, Failure> {
        let start = match arguments
            .text("parent")
            .filter(|parent| !is_all_folders(parent))
        {
            None => None,
            Some(parent) => Some(match direct_reference(parent) {
                Some(id) => Folder {
                    path: self.folder_path(&id).await?,
                    id,
                },
                None => self.find_folder(parent).await?,
            }),
        };
        let (mut folders, capped) = self
            .walk(
                start.as_ref().map(|folder| folder.id.as_str()),
                start.as_ref().map_or("", |folder| folder.path.as_str()),
                arguments.optional_count("depth"),
            )
            .await?;
        if let Some(needle) = arguments.text("name_contains") {
            let needle = needle.trim().to_lowercase();
            folders.retain(|folder| path_of(folder).to_lowercase().contains(&needle));
        }
        folders.sort_by_cached_key(|folder| path_of(folder).to_lowercase());
        let largest = match arguments.text("sort_by") {
            Some("unread") => Some("unreadItemCount"),
            Some("total") => Some("totalItemCount"),
            _ => None,
        };
        if let Some(name) = largest {
            // The sort is stable: equal counts stay in the order of the paths.
            folders.sort_by_key(|folder| std::cmp::Reverse(count(folder, name)));
        }
        let total = folders.len();
        let limit = arguments.count("limit");
        folders.truncate(limit);
        let truncated = capped || total > limit;
        let mut answer = Map::new();
        answer.insert("folders".to_owned(), Value::Array(folders));
        answer.insert("total".to_owned(), json!(total));
        answer.insert("truncated".to_owned(), json!(truncated));
        if truncated {
            let more = if capped {
                "the mailbox has more folders than one call looks at; "
            } else {
                ""
            };
            answer.insert(
                "hint".to_owned(),
                json!(format!(
                    "Showing {} of {total} matching folders; {more}narrow with parent, depth or name_contains, or raise limit.",
                    limit.min(total)
                )),
            );
        }
        Ok(Value::Object(answer))
    }
}

/// What Graph takes as it is: a well-known name or an id.
fn direct_reference(folder: &str) -> Option<String> {
    let folder = folder.trim();
    let lower = folder.to_lowercase();
    if WELL_KNOWN.contains(&lower.as_str()) {
        Some(lower)
    } else if folder.len() >= MIN_ID_CHARS && is_id(folder) {
        Some(folder.to_owned())
    } else {
        None
    }
}

/// A folder's id, when it can go into a path.
fn folder_id(item: &Value) -> Option<&str> {
    item.get("id")
        .and_then(Value::as_str)
        .filter(|id| is_id(id))
}

fn display_name(item: &Value) -> &str {
    item.get("displayName")
        .and_then(Value::as_str)
        .unwrap_or_default()
}

fn path_of(folder: &Value) -> &str {
    folder
        .get("path")
        .and_then(Value::as_str)
        .unwrap_or_default()
}

fn count(item: &Value, name: &str) -> u64 {
    item.get(name).and_then(Value::as_u64).unwrap_or(0)
}

fn join(parent: &str, name: &str) -> String {
    if parent.is_empty() {
        name.to_owned()
    } else {
        format!("{parent}/{name}")
    }
}

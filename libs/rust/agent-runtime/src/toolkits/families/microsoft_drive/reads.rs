//! The file tools that change nothing in the drive: search, the facts of one
//! item, and the original file into the project's files.

use adk_core::AdkError;
use futures::{FutureExt as _, StreamExt as _};
use reqwest::{Method, Url};
use serde_json::{Map, Value, json};

use super::files::{
    DriveSpace, Failure, ITEM_FIELDS, Item, Kind, Located, Look, Opened, Place, SHARED_PREFIX,
    Spelling, existing_folder, locate, look, open, refusal, shared_path,
};
use super::text;
use super::transfer::{json_object, validate_file_name};
use super::wire::{
    DriveError, GraphCall, graph_url, invalid_response, require_success, required_values,
    set_query, validate_output,
};
use crate::toolkits::families::attachment_host::{
    AttachmentError, AttachmentHost, MAX_ATTACH_BYTES, detect_media_type,
};
use crate::toolkits::families::office_host::SharedOfficeToolHost;

/// How many libraries, or found items, are asked for at once.
const CONCURRENCY: usize = 8;

/// The facts of an item in the words a person knows.
fn facts(path: &str, item: &Item) -> Value {
    let mut shown = Map::new();
    let mut put = |name: &str, value: Option<Value>| {
        if let Some(value) = value.filter(|value| !value.is_null()) {
            shown.insert(name.to_owned(), value);
        }
    };
    let text = |name: &str| item.facts.get(name).cloned();
    let person = |name: &str| {
        let who = item.facts.get(name)?;
        let who = who.get("user").or_else(|| who.get("application"))?;
        who.get("displayName").or_else(|| who.get("email")).cloned()
    };
    put("path", Some(json!(path)));
    if path.starts_with(SHARED_PREFIX) {
        put("name", text("name"));
    }
    put(
        "kind",
        Some(json!(match item.kind {
            Kind::File => "file",
            Kind::Folder => "folder",
            Kind::Other => "other",
        })),
    );
    put("size", text("size"));
    put(
        "media_type",
        item.facts
            .get("file")
            .and_then(|file| file.get("mimeType"))
            .cloned(),
    );
    put("direct_children", item.direct_children().map(Value::from));
    put("created", text("createdDateTime"));
    put("created_by", person("createdBy"));
    put("modified", text("lastModifiedDateTime"));
    put("modified_by", person("lastModifiedBy"));
    put("link", text("webUrl"));
    put("id", Some(json!(item.id)));
    Value::Object(shown)
}

pub(super) async fn file_info(space: &dyn DriveSpace, path: &str) -> Result<Value, Failure> {
    let opened = open(space, path).await?;
    Ok(facts(&opened.path, &opened.item))
}

/// A folder path of Graph as a person reads it. Graph documents it as
/// percent-encoded and does not always encode it: a path with a character
/// that an encoded one cannot have is taken as it is.
fn readable(path: &str) -> String {
    let encoded = path.bytes().all(|byte| byte.is_ascii_graphic());
    match percent_encoding::percent_decode_str(path).decode_utf8() {
        Ok(decoded) if encoded => decoded.into_owned(),
        _ => path.to_owned(),
    }
}

/// The path of a found item, from the folder Graph says it is in.
fn found_path(place: &Place, item: &Item) -> Option<String> {
    let parent = item.facts.get("parentReference")?.get("path")?.as_str()?;
    let (_, folder) = parent.split_once("root:")?;
    let folder = Located {
        place: place.clone(),
        relative: readable(folder.trim_matches('/')),
    };
    Some(folder.child(&item.name).path())
}

/// The ids one library found, and whether it has more.
async fn found_in(
    space: &dyn DriveSpace,
    place: &Place,
    folder: Option<&str>,
    words: &str,
    limit: usize,
) -> Result<(Vec<String>, bool), DriveError> {
    let call = format!("search(q='{}')", words.replace('\'', "''"));
    let mut url = match folder {
        Some(folder) => graph_url(&["drives", &place.drive_id, "items", folder, &call])?,
        None => graph_url(&["drives", &place.drive_id, "root", &call])?,
    };
    set_query(
        &mut url,
        &[
            ("$top", limit.to_string().as_str()),
            ("$select", "id,remoteItem,parentReference"),
        ],
    );
    let answer = space.wire().get_json(url).await?;
    let more = answer.contains_key("@odata.nextLink");
    let mut ids = Vec::new();
    for hit in required_values(&answer)? {
        let home = hit
            .get("parentReference")
            .and_then(|parent| parent.get("driveId"))
            .and_then(Value::as_str);
        // A search can answer with what a shortcut leads to.
        if hit
            .get("remoteItem")
            .is_some_and(|remote| !remote.is_null())
            || home.is_some_and(|home| home != place.drive_id)
        {
            continue;
        }
        if let Some(id) = hit.get("id").and_then(Value::as_str) {
            ids.push(id.to_owned());
        }
    }
    Ok((ids, more))
}

/// The facts of a found item, `None` when it is gone or kept elsewhere.
async fn found_item(
    space: &dyn DriveSpace,
    place: &Place,
    id: &str,
) -> Result<Option<Value>, DriveError> {
    let url = graph_url(&["drives", &place.drive_id, "items", id])?;
    Ok(match look(space, &place.drive_id, url).await? {
        Look::Item(item) => found_path(place, &item).map(|path| facts(&path, &item)),
        Look::Missing | Look::Elsewhere => None,
    })
}

/// Find items by words in their name or content. An answer of the search does
/// not say where an item is, so each one is read again; that also proves
/// that it is in a library of the space.
pub(super) async fn search_files(
    space: &dyn DriveSpace,
    query: &str,
    folder: Option<&str>,
    limit: usize,
) -> Result<Value, Failure> {
    // A slash would end the address of the search; it separates words anyway.
    let words = query.replace(['/', '\\'], " ");
    let words = words.trim();
    if words.is_empty() {
        return Err(refusal("query must have at least one word"));
    }
    let (places, within) = match folder {
        None => (space.places().await?, None),
        Some(folder) => {
            let at = locate(space, folder, Spelling::Any).await?;
            let within = if at.relative.is_empty() {
                None
            } else {
                Some(existing_folder(space, &at).await?.id)
            };
            (vec![at.place], within)
        }
    };
    let within = within.as_deref();
    let mut asked = Vec::with_capacity(places.len());
    for place in &places {
        asked.push(found_in(space, place, within, words, limit).boxed());
    }
    let answers: Vec<_> = futures::stream::iter(asked)
        .buffered(CONCURRENCY)
        .collect()
        .await;
    let mut more = false;
    let mut lists = Vec::with_capacity(answers.len());
    for answer in answers {
        let (ids, has_more) = answer?;
        more |= has_more;
        lists.push(ids);
    }
    // The best hits of every library first, so none hides the others.
    let longest = lists.iter().map(Vec::len).max().unwrap_or(0);
    let mut hits: Vec<(&Place, &str)> = Vec::new();
    for rank in 0..longest {
        for (place, ids) in places.iter().zip(&lists) {
            if let Some(id) = ids.get(rank) {
                hits.push((place, id));
            }
        }
    }
    more |= hits.len() > limit;
    hits.truncate(limit);
    let mut asked = Vec::with_capacity(hits.len());
    for (place, id) in hits {
        asked.push(found_item(space, place, id).boxed());
    }
    let looks: Vec<_> = futures::stream::iter(asked)
        .buffered(CONCURRENCY)
        .collect()
        .await;
    let results = looks
        .into_iter()
        .filter_map(Result::transpose)
        .collect::<Result<Vec<Value>, DriveError>>()?;
    let answer = json!({"results": results, "more": more});
    validate_output(&answer)?;
    Ok(answer)
}

fn content_url(opened: &Opened) -> Result<Url, DriveError> {
    graph_url(&[
        "drives",
        &opened.drive_id,
        "items",
        &opened.item.id,
        "content",
    ])
}

/// Copy the original bytes of a file into the project's files.
pub(super) async fn save_file(
    space: &dyn DriveSpace,
    host: &AttachmentHost,
    path: &str,
    bucket: &str,
    filename: Option<&str>,
) -> Result<Value, Failure> {
    let opened = open(space, path).await?;
    let item = &opened.item;
    if item.kind != Kind::File {
        return Err(refusal(format!(
            "'{}' is not a file; only a file can be saved",
            opened.path
        )));
    }
    let size = item.facts.get("size").and_then(Value::as_u64);
    if size.is_some_and(|size| size > MAX_ATTACH_BYTES) {
        return Err(AdkError::from(AttachmentError::TooLarge(MAX_ATTACH_BYTES)).into());
    }
    let name = filename.unwrap_or(&item.name);
    validate_file_name(name).map_err(|_| refusal("filename is not a name that a file can have"))?;
    let cap = usize::try_from(MAX_ATTACH_BYTES).unwrap_or(usize::MAX);
    let content = content_url(&opened)?;
    let bytes = space.wire().fetch_content(content, cap).await?;
    let media_type = detect_media_type(&bytes, name);
    let stored = host
        .write_artifact(bucket, name, media_type, bytes)
        .await
        .map_err(AdkError::from)?;
    Ok(json!({
        "filepath": format!("/{}/{}", stored.bucket, stored.key),
        "size": stored.byte_length,
        "media_type": media_type,
        "source": opened.path,
    }))
}

/// What is directly in a folder, by name.
pub(in crate::toolkits::families) async fn list_folder(
    space: &dyn DriveSpace,
    folder: &str,
    limit: usize,
) -> Result<Value, Failure> {
    let opened = open(space, folder).await?;
    if opened.item.kind != Kind::Folder {
        return Err(refusal(format!("'{}' is not a folder", opened.path)));
    }
    let mut url = graph_url(&[
        "drives",
        &opened.drive_id,
        "items",
        &opened.item.id,
        "children",
    ])?;
    set_query(
        &mut url,
        &[
            ("$top", limit.to_string().as_str()),
            ("$orderby", "name"),
            ("$select", ITEM_FIELDS),
        ],
    );
    let answer = space.wire().get_json(url).await?;
    let mut entries = Vec::new();
    for entry in required_values(&answer)? {
        let entry = entry.as_object().ok_or_else(invalid_response)?;
        if let Some(shown) = listed(space, &opened, entry)? {
            entries.push(shown);
        }
    }
    let more = answer.contains_key("@odata.nextLink") || entries.len() > limit;
    entries.truncate(limit);
    let answer = json!({"folder": opened.path, "entries": entries, "more": more});
    validate_output(&answer)?;
    Ok(answer)
}

/// One entry of a folder. A shortcut shows what it leads to, which is a file
/// or folder of another drive.
fn listed(
    space: &dyn DriveSpace,
    folder: &Opened,
    entry: &Map<String, Value>,
) -> Result<Option<Value>, DriveError> {
    if let Some(remote) = entry.get("remoteItem").and_then(Value::as_object) {
        let Some(home) = home_drive(remote).filter(|_| space.opens_shared()) else {
            return Ok(None);
        };
        let mut target = remote.clone();
        // The shortcut has the name that the person sees in the folder.
        if let Some(name) = entry.get("name") {
            target.insert("name".to_owned(), name.clone());
        }
        let item = Item::of(target)?;
        return Ok(Some(facts(&shared_path(home, &item.id), &item)));
    }
    let item = Item::of(entry.clone())?;
    let path = match &folder.at {
        Some(at) => at.child(&item.name).path(),
        None => shared_path(&folder.drive_id, &item.id),
    };
    Ok(Some(facts(&path, &item)))
}

fn home_drive(item: &Map<String, Value>) -> Option<&str> {
    item.get("parentReference")?
        .get("driveId")?
        .as_str()
        .filter(|id| !id.is_empty())
}

/// The text of a file, or of some of its lines.
pub(in crate::toolkits::families) async fn read_file(
    space: &dyn DriveSpace,
    host: &SharedOfficeToolHost,
    path: &str,
    lines: (Option<usize>, Option<usize>),
) -> Result<Value, Failure> {
    let opened = open(space, path).await?;
    let name = &opened.item.name;
    if opened.item.kind != Kind::File {
        return Err(refusal(format!("'{}' is not a file", opened.path)));
    }
    if text::is_blocked_binary(name) {
        return Err(refusal(text::UNSUPPORTED_BLOCKED));
    }
    // The reader and the size are checked before a byte is downloaded.
    text::check_readable(host, name)?;
    let size = opened.item.facts.get("size").and_then(Value::as_u64);
    if size.is_some_and(|size| size > text::MAX_READ_BYTES as u64) {
        return Err(refusal(
            "the file is larger than the 20 MB this tool reads; save_file_to_artifacts takes up to 50 MB",
        ));
    }
    let bytes = space
        .wire()
        .fetch_content(content_url(&opened)?, text::MAX_READ_BYTES)
        .await?;
    let full = text::extract(host, name, bytes).await?;
    Ok(text::bound_text(&full, &opened.path, lines.0, lines.1)?)
}

/// The words of a query as Microsoft Search takes them: each one quoted, so
/// none is read as an operator or a property.
fn search_words(query: &str) -> String {
    let plain = |c: char| c.is_alphanumeric() || matches!(c, '-' | '_' | '.' | '\'' | '&' | '+');
    query
        .split(|c| !plain(c))
        .filter(|word| word.chars().any(char::is_alphanumeric))
        .map(|word| format!("\"{word}\""))
        .collect::<Vec<_>>()
        .join(" ")
}

/// Find files that the person may open and that are not in the toolkit's own
/// drives: what other people and sites share. Microsoft retired the list
/// "shared with me" and names no other one, so this is a search.
pub(in crate::toolkits::families) async fn search_shared_files(
    space: &dyn DriveSpace,
    query: &str,
    limit: usize,
) -> Result<Value, Failure> {
    let words = search_words(query);
    if words.is_empty() {
        return Err(refusal("query must have at least one word"));
    }
    let own = space.places().await?;
    let body = json!({"requests": [{
        "entityTypes": ["driveItem"],
        "query": {"queryString": format!("({words}) AND isDocument=true")},
        "from": 0,
        // The person's own files are found too and are left out here.
        "size": (limit * 2).min(100),
    }]});
    let bytes = serde_json::to_vec(&body).map_err(|_| invalid_response())?;
    let call = GraphCall::new(
        Method::POST,
        graph_url(&["search", "query"])?,
        "application/json",
    )
    .body("application/json", bytes);
    let response = space.wire().send(call).await?;
    require_success(response.status)?;
    let answer = json_object(&response)?;
    let container = required_values(&answer)?
        .first()
        .and_then(|answer| answer.get("hitsContainers"))
        .and_then(Value::as_array)
        .and_then(|containers| containers.first())
        .ok_or_else(invalid_response)?;
    let mut more = container
        .get("moreResultsAvailable")
        .and_then(Value::as_bool)
        .unwrap_or(false);
    let mut results = Vec::new();
    let hits = container.get("hits").and_then(Value::as_array);
    for hit in hits.into_iter().flatten() {
        let Some(found) = hit.get("resource").and_then(Value::as_object) else {
            continue;
        };
        let Some(home) = home_drive(found)
            .filter(|home| own.iter().all(|place| place.drive_id != *home))
            .map(str::to_owned)
        else {
            continue;
        };
        let mut found = found.clone();
        // The id of a hit is the id of its item; not every hit repeats it.
        if !found.contains_key("id") {
            found.insert(
                "id".to_owned(),
                hit.get("hitId").cloned().unwrap_or_default(),
            );
        }
        // Only documents were asked for, and a hit does not say so.
        found.entry("file").or_insert_with(|| json!({}));
        if let Ok(item) = Item::of(found) {
            results.push(facts(&shared_path(&home, &item.id), &item));
        }
    }
    more |= results.len() > limit;
    results.truncate(limit);
    let answer = json!({"results": results, "more": more});
    validate_output(&answer)?;
    Ok(answer)
}

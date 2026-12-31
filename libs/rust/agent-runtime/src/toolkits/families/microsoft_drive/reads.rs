//! The file tools that change nothing in the drive: search, the facts of one
//! item, and the original file into the project's files.

use adk_core::AdkError;
use futures::{FutureExt as _, StreamExt as _};
use serde_json::{Map, Value, json};

use super::files::{
    DriveSpace, Failure, Item, Kind, Located, Look, Place, Spelling, existing, existing_folder,
    locate, look, refusal,
};
use super::transfer::validate_file_name;
use super::wire::{DriveError, graph_url, required_values, set_query, validate_output};
use crate::toolkits::families::attachment_host::{
    AttachmentError, AttachmentHost, MAX_ATTACH_BYTES, detect_media_type,
};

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

/// The path with the item's own spelling of its name.
fn spelled(at: &Located, item: &Item) -> String {
    match at.split() {
        Some((parent, _)) if !item.name.is_empty() => parent.child(&item.name).path(),
        _ => at.path(),
    }
}

pub(super) async fn file_info(space: &dyn DriveSpace, path: &str) -> Result<Value, Failure> {
    let at = locate(space, path, Spelling::Any).await?;
    let item = existing(space, &at).await?;
    Ok(facts(&spelled(&at, &item), &item))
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

/// Copy the original bytes of a file into the project's files.
pub(super) async fn save_file(
    space: &dyn DriveSpace,
    host: &AttachmentHost,
    path: &str,
    bucket: &str,
    filename: Option<&str>,
) -> Result<Value, Failure> {
    let at = locate(space, path, Spelling::Any).await?;
    let item = existing(space, &at).await?;
    if item.kind != Kind::File {
        return Err(refusal(format!(
            "'{}' is not a file; only a file can be saved",
            at.path()
        )));
    }
    let size = item.facts.get("size").and_then(Value::as_u64);
    if size.is_some_and(|size| size > MAX_ATTACH_BYTES) {
        return Err(AdkError::from(AttachmentError::TooLarge(MAX_ATTACH_BYTES)).into());
    }
    let name = filename.unwrap_or(&item.name);
    validate_file_name(name).map_err(|_| refusal("filename is not a name that a file can have"))?;
    let cap = usize::try_from(MAX_ATTACH_BYTES).unwrap_or(usize::MAX);
    let content = graph_url(&["drives", &at.place.drive_id, "items", &item.id, "content"])?;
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
        "source": spelled(&at, &item),
    }))
}

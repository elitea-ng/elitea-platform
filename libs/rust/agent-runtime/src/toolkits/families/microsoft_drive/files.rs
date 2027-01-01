//! A path a person can read, and the item of a drive it stands for.
//!
//! A path starts with a library of the toolkit's own space and is taken as it
//! is written: it is never decoded, so what a person approved is what is
//! used. Everything that could lead out of the space is refused: `..`, an
//! encoded separator, another site, and a shortcut to another drive.

use adk_core::{AdkError, ErrorCategory, ErrorComponent};
use async_trait::async_trait;
use reqwest::Url;
use serde_json::{Map, Value};

use super::transfer::drive_item_url;
use super::wire::{
    DriveError, DriveErrorCode, GraphWire, graph_url, invalid_input, invalid_response,
    optional_json_text, required_json_text, set_query, validate_segment,
};

const MAX_PATH_BYTES: usize = 8 * 1_024;
const MAX_ID_BYTES: usize = 4 * 1_024;
const MAX_NAME_BYTES: usize = 8 * 1_024;
/// More libraries than this are not listed in a sentence.
const MAX_LISTED_PLACES: usize = 20;
/// What the tools read of an item.
pub(super) const ITEM_FIELDS: &str = "id,name,size,eTag,file,folder,package,root,remoteItem,webUrl,createdDateTime,lastModifiedDateTime,createdBy,lastModifiedBy,parentReference";

/// Why a tool failed: Graph (which may mean a token to renew), or a refusal
/// the tool words itself.
#[derive(Debug)]
pub(in crate::toolkits) enum Failure {
    Client(DriveError),
    Tool(AdkError),
}

impl From<DriveError> for Failure {
    fn from(error: DriveError) -> Self {
        Self::Client(error)
    }
}

impl From<AdkError> for Failure {
    fn from(error: AdkError) -> Self {
        Self::Tool(error)
    }
}

/// The call cannot be made as it is written; nothing was changed.
pub(in crate::toolkits::families) fn refusal(sentence: impl Into<String>) -> Failure {
    Failure::Tool(AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::InvalidInput,
        "microsoft_drive.request.refused",
        sentence,
    ))
}

pub(super) fn missing(sentence: impl Into<String>) -> Failure {
    Failure::Tool(AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::NotFound,
        "microsoft_drive.item.not_found",
        sentence,
    ))
}

/// One drive a toolkit may use.
#[derive(Clone, Debug)]
pub(in crate::toolkits) struct Place {
    pub(in crate::toolkits) drive_id: String,
    /// What a path starts with; empty when the space has one drive only.
    pub(in crate::toolkits) label: String,
    /// The other name a path can start with.
    pub(in crate::toolkits) title: String,
}

impl Place {
    /// The readable path of something in this drive.
    pub(super) fn path(&self, relative: &str) -> String {
        if self.label.is_empty() && relative.is_empty() {
            "/".to_owned()
        } else if self.label.is_empty() || relative.is_empty() {
            format!("{}{relative}", self.label)
        } else {
            format!("{}/{relative}", self.label)
        }
    }
}

/// The drives a toolkit may use, and nothing else.
#[async_trait]
pub(in crate::toolkits) trait DriveSpace: Send + Sync {
    fn wire(&self) -> &GraphWire;

    /// What may stand before the library in a path (`sites/Marketing`), or
    /// an empty text.
    fn address_prefix(&self) -> &str;

    async fn places(&self) -> Result<Vec<Place>, DriveError>;

    /// Whether a reading tool also opens a file of another drive, by the
    /// [`shared_path`] that a search gave. Nothing is changed there.
    fn opens_shared(&self) -> bool {
        false
    }
}

/// What the path of a file in another drive starts with. No name can have a
/// colon, so no path in the toolkit's own drives looks like it.
pub(in crate::toolkits::families) const SHARED_PREFIX: &str = "shared:/";

/// The path of a file that is kept in another drive: Graph gives no readable
/// one that leads back to it.
pub(super) fn shared_path(drive_id: &str, item_id: &str) -> String {
    format!("{SHARED_PREFIX}{drive_id}/{item_id}")
}

/// A path, resolved to a drive of the space. The item may not exist.
#[derive(Clone, Debug)]
pub(super) struct Located {
    pub(super) place: Place,
    /// The path inside the drive; empty for the library itself.
    pub(super) relative: String,
}

impl Located {
    pub(super) fn path(&self) -> String {
        self.place.path(&self.relative)
    }

    /// The path of an entry of this folder.
    /// What the top of this drive is to a person.
    pub(super) fn top(&self) -> &'static str {
        if self.place.label.is_empty() {
            "the top of the OneDrive"
        } else {
            "a whole document library"
        }
    }

    pub(super) fn child(&self, name: &str) -> Self {
        Self {
            place: self.place.clone(),
            relative: if self.relative.is_empty() {
                name.to_owned()
            } else {
                format!("{}/{name}", self.relative)
            },
        }
    }

    /// The folder this is in, and its name; `None` for the library itself.
    pub(super) fn split(&self) -> Option<(Self, &str)> {
        if self.relative.is_empty() {
            return None;
        }
        let (parent, name) = self
            .relative
            .rsplit_once('/')
            .unwrap_or(("", &self.relative));
        Some((
            Self {
                place: self.place.clone(),
                relative: parent.to_owned(),
            },
            name,
        ))
    }

    /// Whether this is `folder` or something inside it.
    pub(super) fn is_within(&self, folder: &Self) -> bool {
        self.place.drive_id == folder.place.drive_id
            && leading(&parts(&self.relative), &folder.relative).is_some()
    }
}

/// Which spellings of a path a tool takes.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(super) enum Spelling {
    /// Only what a person can read: the question before a change shows it.
    Readable,
    /// Also `/drives/{id}/root:/...`, as `get_files_list` returns it.
    Any,
}

fn parts(path: &str) -> Vec<&str> {
    path.split('/').filter(|part| !part.is_empty()).collect()
}

/// How many of `path`'s parts `prefix` takes up, when it starts with it. Names
/// are compared without case, as the service compares them.
fn leading(path: &[&str], prefix: &str) -> Option<usize> {
    let prefix = parts(prefix);
    (path.len() >= prefix.len()
        && prefix
            .iter()
            .zip(path)
            .all(|(a, b)| a.to_lowercase() == b.to_lowercase()))
    .then_some(prefix.len())
}

/// Characters that are not seen, or that change the order in which the text
/// around them is shown: a person could approve another path than the one used.
const fn is_deceptive(c: char) -> bool {
    matches!(c, '\u{200b}' | '\u{200e}' | '\u{200f}' | '\u{202a}'..='\u{202e}' | '\u{2060}'..='\u{2069}' | '\u{feff}')
}

/// The parts of a path, as written.
fn literal_parts(path: &str) -> Result<Vec<&str>, Failure> {
    if path.len() > MAX_PATH_BYTES {
        return Err(refusal("the path is too long"));
    }
    if path.contains("://") {
        return Err(refusal(
            "the path is a link; give the path of the file or folder instead",
        ));
    }
    if path.chars().any(|c| {
        c.is_control()
            || is_deceptive(c)
            || matches!(c, '\\' | ':' | '"' | '*' | '<' | '>' | '?' | '|')
    }) {
        return Err(refusal(
            "the path has a character that the name of a file or folder cannot have",
        ));
    }
    let lowered = path.to_lowercase();
    if ["%2f", "%5c", "%2e"]
        .iter()
        .any(|code| lowered.contains(code))
    {
        return Err(refusal(
            "the path has an encoded separator or dot; write the path as it is shown, without % codes",
        ));
    }
    let parts = parts(path);
    if parts.iter().any(|part| matches!(part.trim(), "." | "..")) {
        return Err(refusal("the path must not contain . or .. as a part"));
    }
    Ok(parts)
}

/// `drives/{id}/root:/{path}` as `get_files_list` returns a file's `Path`; the
/// path is literal (it was never encoded), so a name with `%20` in it stays
/// as written. `None` for any other form.
pub(in crate::toolkits::families) fn graph_drive_path(
    path: &str,
) -> Result<Option<(String, String)>, DriveError> {
    let trimmed = path.strip_prefix('/').unwrap_or(path);
    let Some(rest) = trimmed.strip_prefix("drives/") else {
        return Ok(None);
    };
    let Some((drive, after)) = rest.split_once('/') else {
        return Ok(None);
    };
    let Some(relative) = after.strip_prefix("root:") else {
        return Ok(None);
    };
    validate_segment(drive)?;
    let relative = relative.trim_matches('/');
    if relative.split('/').any(|part| matches!(part, "." | "..")) {
        return Err(invalid_input());
    }
    Ok(Some((drive.to_owned(), relative.to_owned())))
}

/// The drive and the path inside it that `path` names.
pub(super) async fn locate(
    space: &dyn DriveSpace,
    path: &str,
    spelling: Spelling,
) -> Result<Located, Failure> {
    if path.starts_with(SHARED_PREFIX) {
        return Err(refusal(
            "the path is a file that is shared from another drive; it can be read and saved, not changed or used as a folder",
        ));
    }
    if let Some((drive_id, relative)) = graph_drive_path(path)? {
        if spelling == Spelling::Readable {
            return Err(refusal(
                "a person must be able to read the path; give it as get_file_info returns it",
            ));
        }
        let relative = literal_parts(&relative)?.join("/");
        let place = space
            .places()
            .await?
            .into_iter()
            .find(|place| place.drive_id == drive_id)
            .ok_or_else(|| refusal("the path names a drive that this toolkit does not use"))?;
        return Ok(Located { place, relative });
    }
    let parts = literal_parts(path)?;
    let prefix = space.address_prefix();
    // With the site's address in front, the library is named by its address.
    let addressed = (!prefix.is_empty())
        .then(|| leading(&parts, prefix))
        .flatten();
    let rest = &parts[addressed.unwrap_or(0)..];
    let places = space.places().await?;
    let mut found: Vec<Located> = Vec::new();
    for place in &places {
        let taken = leading(rest, &place.label).or_else(|| {
            (addressed.is_none() && !place.title.is_empty())
                .then(|| leading(rest, &place.title))
                .flatten()
        });
        if let Some(taken) = taken {
            found.push(Located {
                place: place.clone(),
                relative: rest[taken..].join("/"),
            });
        }
    }
    if found.len() > 1 {
        return Err(refusal(format!(
            "the path can mean more than one library; write it with the address of the site, for example /{prefix}/{}",
            found[0].path()
        )));
    }
    found.pop().ok_or_else(|| {
        if path.starts_with('/')
            && addressed.is_none()
            && parts
                .first()
                .is_some_and(|first| matches!(*first, "sites" | "teams" | "personal"))
        {
            return refusal(format!(
                "the path names another site; this toolkit works only in /{prefix}"
            ));
        }
        let mut labels: Vec<&str> = places
            .iter()
            .map(|place| place.label.as_str())
            .take(MAX_LISTED_PLACES)
            .collect();
        if places.len() > MAX_LISTED_PLACES {
            labels.push("and more");
        }
        refusal(format!(
            "the path does not start with a document library of this site. The libraries are: {}",
            labels.join(", ")
        ))
    })
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(super) enum Kind {
    File,
    Folder,
    /// Something a drive shows that is neither, such as a notebook.
    Other,
}

/// An item of a drive, as Graph has it now.
#[derive(Debug)]
pub(super) struct Item {
    pub(super) id: String,
    pub(super) name: String,
    pub(super) kind: Kind,
    pub(super) is_root: bool,
    pub(super) facts: Map<String, Value>,
}

impl Item {
    pub(super) fn of(facts: Map<String, Value>) -> Result<Self, DriveError> {
        let has = |facet: &str| facts.get(facet).is_some_and(|value| !value.is_null());
        let kind = if has("package") {
            Kind::Other
        } else if has("folder") {
            Kind::Folder
        } else if has("file") {
            Kind::File
        } else {
            Kind::Other
        };
        Ok(Self {
            id: required_json_text(&facts, "id", MAX_ID_BYTES)?.to_owned(),
            name: optional_json_text(&facts, "name", MAX_NAME_BYTES)?.to_owned(),
            kind,
            is_root: has("root"),
            facts,
        })
    }

    pub(super) fn text(&self, name: &str) -> Option<&str> {
        self.facts.get(name).and_then(Value::as_str)
    }

    /// How many entries a folder has itself, without those of its folders.
    pub(super) fn direct_children(&self) -> Option<u64> {
        self.facts.get("folder")?.get("childCount")?.as_u64()
    }
}

/// What a look at one address of a drive gave.
#[derive(Debug)]
pub(super) enum Look {
    Item(Item),
    Missing,
    /// The item is kept in another drive.
    Elsewhere,
}

pub(super) async fn look(
    space: &dyn DriveSpace,
    drive_id: &str,
    mut url: Url,
) -> Result<Look, DriveError> {
    set_query(&mut url, &[("$select", ITEM_FIELDS)]);
    let facts = match space.wire().get_json(url).await {
        Ok(facts) => facts,
        Err(error) if error.code() == DriveErrorCode::NotFound => return Ok(Look::Missing),
        Err(error) => return Err(error),
    };
    if facts
        .get("remoteItem")
        .is_some_and(|remote| !remote.is_null())
    {
        return Ok(Look::Elsewhere);
    }
    let home = facts
        .get("parentReference")
        .and_then(|parent| parent.get("driveId"))
        .and_then(Value::as_str)
        .ok_or_else(invalid_response)?;
    if home != drive_id {
        return Ok(Look::Elsewhere);
    }
    Ok(Look::Item(Item::of(facts)?))
}

/// The item a path names, `None` when nothing is there.
pub(super) async fn find(space: &dyn DriveSpace, at: &Located) -> Result<Option<Item>, Failure> {
    let url = if at.relative.is_empty() {
        graph_url(&["drives", &at.place.drive_id, "root"])?
    } else {
        drive_item_url(&at.place.drive_id, &at.relative, None)?
    };
    match look(space, &at.place.drive_id, url).await? {
        Look::Item(item) => Ok(Some(item)),
        Look::Missing => Ok(None),
        Look::Elsewhere => Err(refusal(format!(
            "'{}' is a shortcut to another drive, which this toolkit does not use",
            at.path()
        ))),
    }
}

pub(super) async fn existing(space: &dyn DriveSpace, at: &Located) -> Result<Item, Failure> {
    find(space, at)
        .await?
        .ok_or_else(|| missing(format!("there is no file or folder '{}'", at.path())))
}

/// The folder something is to be put in.
pub(super) async fn existing_folder(space: &dyn DriveSpace, at: &Located) -> Result<Item, Failure> {
    let item = find(space, at).await?.ok_or_else(|| {
        missing(format!(
            "the folder '{}' does not exist; create it with create_folder first",
            at.path()
        ))
    })?;
    if item.kind != Kind::Folder {
        return Err(refusal(format!("'{}' is not a folder", at.path())));
    }
    Ok(item)
}

/// What a reading tool was asked for.
pub(super) struct Opened {
    /// As the caller knows it, with the item's own spelling of its name.
    pub(super) path: String,
    pub(super) drive_id: String,
    /// `None` for an item of another drive.
    pub(super) at: Option<Located>,
    pub(super) item: Item,
}

/// The item a reading tool names: in the toolkit's own drives, or shared from
/// another one.
pub(super) async fn open(space: &dyn DriveSpace, path: &str) -> Result<Opened, Failure> {
    if let Some(reference) = path
        .strip_prefix(SHARED_PREFIX)
        .filter(|_| space.opens_shared())
    {
        return open_shared(space, path, reference).await;
    }
    let at = locate(space, path, Spelling::Any).await?;
    let item = existing(space, &at).await?;
    let path = match at.split() {
        Some((parent, _)) if !item.name.is_empty() => parent.child(&item.name).path(),
        _ => at.path(),
    };
    Ok(Opened {
        path,
        drive_id: at.place.drive_id.clone(),
        at: Some(at),
        item,
    })
}

async fn open_shared(
    space: &dyn DriveSpace,
    path: &str,
    reference: &str,
) -> Result<Opened, Failure> {
    let (drive_id, id) = reference
        .split_once('/')
        .filter(|(drive_id, id)| !drive_id.is_empty() && !id.is_empty() && !id.contains('/'))
        .ok_or_else(|| {
            refusal("the path of a shared file must be the one that search_shared_files returned")
        })?;
    // The own drive tells which organization the toolkit works in; a file of
    // another one is not fetched.
    space.places().await?;
    let url = graph_url(&["drives", drive_id, "items", id])?;
    match look(space, drive_id, url).await? {
        Look::Item(item) => Ok(Opened {
            path: path.to_owned(),
            drive_id: drive_id.to_owned(),
            at: None,
            item,
        }),
        Look::Missing | Look::Elsewhere => Err(missing(
            "the shared file does not exist, or the signed-in person may not open it; search again",
        )),
    }
}

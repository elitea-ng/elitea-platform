//! The file tools that change something: a new folder, a move or a new name,
//! a copy, a deletion.
//!
//! A change is sent once. It never replaces a file: the target is looked at
//! first, for a clear sentence, and Graph is told to fail when the name was
//! taken in between. A change of a known item carries its version, so an item
//! that somebody changed in between is left alone.

use std::time::Duration;

use reqwest::header::{HeaderValue, IF_MATCH};
use reqwest::{Method, Url};
use serde_json::{Value, json};
use tokio::time::Instant;

use super::files::{
    DriveSpace, Failure, Item, Kind, Located, Spelling, existing, existing_folder, find, locate,
    refusal,
};
use super::transfer::{confirmed_echo, json_object, validate_file_name};
use super::wire::{
    DriveError, DriveHttpResponse, GraphCall, graph_url, invalid_input, require_effect_success,
};

/// How long a tool waits for a copy, which Microsoft makes in the background.
const COPY_WAIT: Duration = Duration::from_secs(30);
const COPY_FIRST_PAUSE: Duration = Duration::from_secs(1);
const COPY_LONGEST_PAUSE: Duration = Duration::from_secs(5);
const COPY_LOOK_TIMEOUT: Duration = Duration::from_secs(10);
const STILL_COPYING: &str = "Microsoft accepted the copy and still works on it. This is not a failure, so do not copy again. Look with get_file_info later.";

/// Send one change, once.
async fn change(
    space: &dyn DriveSpace,
    method: Method,
    url: Url,
    body: Option<&Value>,
    version_of: Option<&Item>,
) -> Result<DriveHttpResponse, DriveError> {
    let mut call = GraphCall::new(method, url, "application/json").tolerate_oversize();
    if let Some(body) = body {
        let bytes = serde_json::to_vec(body).map_err(|_| invalid_input())?;
        call = call.body("application/json", bytes);
    }
    if let Some(version) = version_of
        .and_then(|item| item.text("eTag"))
        .and_then(|version| HeaderValue::from_str(version).ok())
    {
        call.headers.push((IF_MATCH, version));
    }
    let response = space
        .wire()
        .send(call)
        .await
        .map_err(DriveError::for_effect)?;
    require_effect_success(response.status)?;
    Ok(response)
}

/// What Graph answered about the item, under the path the caller knows.
fn changed(response: &DriveHttpResponse, path: &str) -> Value {
    let mut answer = confirmed_echo(response, |item| {
        json!({
            "id": item.get("id").cloned().unwrap_or(Value::Null),
            "link": item.get("webUrl").cloned().unwrap_or(Value::Null),
        })
    });
    answer["path"] = json!(path);
    answer
}

fn checked_name(argument: &str, name: &str) -> Result<(), Failure> {
    validate_file_name(name).map_err(|_| {
        refusal(format!(
            "{argument} is not a name that a file or folder can have"
        ))
    })
}

fn taken(at: &Located) -> Failure {
    refusal(format!(
        "'{}' exists already and is not replaced; choose another name or folder",
        at.path()
    ))
}

pub(super) async fn create_folder(space: &dyn DriveSpace, path: &str) -> Result<Value, Failure> {
    let at = locate(space, path, Spelling::Readable).await?;
    let Some((parent, name)) = at.split() else {
        return Err(refusal(format!(
            "the path names {}; add the name of the new folder",
            at.top()
        )));
    };
    checked_name("the last part of path", name)?;
    let folder = existing_folder(space, &parent).await?;
    if find(space, &at).await?.is_some() {
        return Err(taken(&at));
    }
    let url = graph_url(&[
        "drives",
        &at.place.drive_id,
        "items",
        &folder.id,
        "children",
    ])?;
    let body = json!({
        "name": name,
        "folder": {},
        "@microsoft.graph.conflictBehavior": "fail",
    });
    let response = change(space, Method::POST, url, Some(&body), None).await?;
    Ok(changed(&response, &at.path()))
}

/// The file or folder a move or a copy starts from.
async fn source(space: &dyn DriveSpace, path: &str) -> Result<(Located, Item), Failure> {
    let at = locate(space, path, Spelling::Readable).await?;
    if at.relative.is_empty() {
        return Err(refusal(format!(
            "the path names {}, which cannot be moved, copied or deleted",
            at.top()
        )));
    }
    let item = existing(space, &at).await?;
    if item.is_root {
        return Err(refusal(format!("{} cannot be changed", at.top())));
    }
    if item.kind == Kind::Other {
        return Err(refusal(format!(
            "'{}' is neither a file nor a folder (it can be a notebook), so this tool does not change it",
            at.path()
        )));
    }
    Ok((at, item))
}

/// The folder a move or a copy goes to.
async fn destination(
    space: &dyn DriveSpace,
    from: &Located,
    item: &Item,
    folder: &str,
) -> Result<(Located, Item), Failure> {
    let at = locate(space, folder, Spelling::Readable).await?;
    if item.kind == Kind::Folder && at.is_within(from) {
        return Err(refusal("a folder cannot be put into itself"));
    }
    let folder = existing_folder(space, &at).await?;
    Ok((at, folder))
}

/// Refuse a target that is taken. The item itself is no obstacle: a new name
/// can differ in case only.
async fn free(
    space: &dyn DriveSpace,
    target: &Located,
    itself: Option<&Item>,
) -> Result<(), Failure> {
    match find(space, target).await? {
        Some(there) if itself.is_none_or(|item| item.id != there.id) => Err(taken(target)),
        _ => Ok(()),
    }
}

pub(super) async fn move_file(
    space: &dyn DriveSpace,
    path: &str,
    destination_folder: Option<&str>,
    new_name: Option<&str>,
) -> Result<Value, Failure> {
    if destination_folder.is_none() && new_name.is_none() {
        return Err(refusal(
            "give destination_folder to move, new_name to rename, or both",
        ));
    }
    if let Some(name) = new_name {
        checked_name("new_name", name)?;
    }
    let (from, item) = source(space, path).await?;
    let mut body = json!({"@microsoft.graph.conflictBehavior": "fail"});
    let parent = match destination_folder {
        Some(folder) => {
            let (at, folder) = destination(space, &from, &item, folder).await?;
            if at.place.drive_id != from.place.drive_id {
                return Err(refusal(
                    "Microsoft cannot move between document libraries; copy it with copy_file and then delete the original",
                ));
            }
            body["parentReference"] = json!({"id": folder.id});
            at
        }
        None => from
            .split()
            .map_or_else(|| from.clone(), |(parent, _)| parent),
    };
    let name = new_name.unwrap_or(&item.name);
    if new_name.is_some() {
        body["name"] = json!(name);
    }
    let target = parent.child(name);
    if target.relative == from.relative {
        return Err(refusal(format!("'{}' is there already", target.path())));
    }
    free(space, &target, Some(&item)).await?;
    let url = graph_url(&["drives", &from.place.drive_id, "items", &item.id])?;
    let response = change(space, Method::PATCH, url, Some(&body), Some(&item)).await?;
    Ok(changed(&response, &target.path()))
}

pub(super) async fn copy_file(
    space: &dyn DriveSpace,
    path: &str,
    destination_folder: &str,
    new_name: Option<&str>,
) -> Result<Value, Failure> {
    if let Some(name) = new_name {
        checked_name("new_name", name)?;
    }
    let (from, item) = source(space, path).await?;
    let (parent, folder) = destination(space, &from, &item, destination_folder).await?;
    let name = new_name.unwrap_or(&item.name);
    let target = parent.child(name);
    free(space, &target, None).await?;
    let mut url = graph_url(&["drives", &from.place.drive_id, "items", &item.id, "copy"])?;
    url.set_query(Some("@microsoft.graph.conflictBehavior=fail"));
    let body = json!({
        "parentReference": {"driveId": parent.place.drive_id, "id": folder.id},
        "name": name,
    });
    let response = change(space, Method::POST, url, Some(&body), None).await?;
    follow_copy(space, &response, &target).await
}

/// Wait for a copy, for a limited time. The address that tells how far it is
/// needs no sign-in, so the token is not sent there, and it is only asked on
/// a host of the organization. A look that fails says nothing about the copy.
async fn follow_copy(
    space: &dyn DriveSpace,
    accepted: &DriveHttpResponse,
    target: &Located,
) -> Result<Value, Failure> {
    let running = || json!({"status": "in_progress", "path": target.path(), "note": STILL_COPYING});
    let Some(monitor) = accepted
        .location
        .as_deref()
        .and_then(|address| Url::parse(address).ok())
        .filter(|address| space.wire().require_transfer_url(address).is_ok())
    else {
        return Ok(running());
    };
    let deadline = Instant::now() + COPY_WAIT;
    let mut pause = COPY_FIRST_PAUSE;
    while Instant::now() + pause < deadline {
        tokio::time::sleep(pause).await;
        pause = (pause * 2).min(COPY_LONGEST_PAUSE);
        let call = GraphCall::get(monitor.clone(), "application/json").timeout(COPY_LOOK_TIMEOUT);
        let Ok(answer) = space.wire().send_transfer(call).await else {
            continue;
        };
        // It can end with the way to the new item instead of a status.
        if answer.status.is_redirection() {
            return Ok(json!({"status": "completed", "path": target.path()}));
        }
        let Ok(progress) = json_object(&answer) else {
            continue;
        };
        match progress.get("status").and_then(Value::as_str) {
            Some("completed") => {
                let mut done = json!({"status": "completed", "path": target.path()});
                if let Some(id) = progress.get("resourceId") {
                    done["id"] = id.clone();
                }
                return Ok(done);
            }
            Some("failed") => return Err(copy_failed(&progress, target)),
            _ => {}
        }
    }
    Ok(running())
}

fn copy_failed(progress: &serde_json::Map<String, Value>, target: &Located) -> Failure {
    let code = progress
        .get("error")
        .and_then(|error| error.get("code"))
        .and_then(Value::as_str)
        .filter(|code| code.len() <= 64 && code.bytes().all(|byte| byte.is_ascii_alphanumeric()));
    if code == Some("nameAlreadyExists") {
        return taken(target);
    }
    refusal(format!(
        "Microsoft could not finish the copy to '{}'{}. A part of a folder can be there, so look before you copy again",
        target.path(),
        code.map_or_else(String::new, |code| format!(" ({code})"))
    ))
}

/// Put a file or a folder in the recycle bin. The caller says what it is and
/// how much is in it, because a person reads that before they approve; it must
/// be true.
pub(super) async fn delete_file(
    space: &dyn DriveSpace,
    path: &str,
    is_folder: bool,
    direct_children: u64,
) -> Result<Value, Failure> {
    let (at, item) = source(space, path).await?;
    let real = if item.kind == Kind::Folder {
        let children = item
            .direct_children()
            .ok_or_else(super::wire::invalid_response)?;
        (true, children)
    } else {
        (false, 0)
    };
    if real != (is_folder, direct_children) {
        let what = if real.0 {
            format!(
                "a folder with {} direct children, and all that is in it would be deleted",
                real.1
            )
        } else {
            "a file".to_owned()
        };
        return Err(refusal(format!(
            "nothing was deleted: '{}' is {what}. If the person wants that, call again with is_folder {} and direct_children {}",
            at.path(),
            real.0,
            real.1
        )));
    }
    let url = graph_url(&["drives", &at.place.drive_id, "items", &item.id])?;
    change(space, Method::DELETE, url, None, Some(&item)).await?;
    Ok(json!({
        "path": at.path(),
        "deleted": true,
        "note": "Microsoft moved it to the recycle bin. Whether and how long a person can restore it depends on the settings there.",
    }))
}

/// What a new file is made of.
pub(in crate::toolkits::families) struct NewFile<'a> {
    pub(in crate::toolkits::families) folder: &'a str,
    pub(in crate::toolkits::families) name: &'a str,
    pub(in crate::toolkits::families) bytes: Vec<u8>,
    /// Take the place of a file of that name. Without it such a file stays.
    pub(in crate::toolkits::families) replace: bool,
}

pub(in crate::toolkits::families) async fn upload_file(
    space: &dyn DriveSpace,
    file: NewFile<'_>,
) -> Result<Value, Failure> {
    checked_name("filename", file.name)?;
    let folder = locate(space, file.folder, Spelling::Readable).await?;
    existing_folder(space, &folder).await?;
    let target = folder.child(file.name);
    match find(space, &target).await? {
        Some(there) if !file.replace || there.kind != Kind::File => return Err(taken(&target)),
        _ => {}
    }
    let mut answer = space
        .wire()
        .upload(
            &folder.place.drive_id,
            &folder.relative,
            file.name,
            file.bytes,
            file.replace,
        )
        .await?;
    answer["path"] = json!(target.path());
    Ok(answer)
}

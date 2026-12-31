//! The bytes of a file in a drive: an upload and a download.

use std::time::Duration;

use reqwest::header::{HeaderName, HeaderValue};
use reqwest::{Method, Url};
use serde_json::{Map, Value, json};

use super::wire::{
    DriveError, DriveErrorCode, DriveHttpResponse, GRAPH_BASE, GraphCall, GraphWire,
    dependency_unavailable, invalid_configuration, invalid_input, invalid_response,
    require_content_type, require_effect_success, require_success, resource_exhausted, set_query,
    upload_incomplete, validate_output, validate_segment,
};

/// The most bytes one upload sends.
pub(in crate::toolkits) const MAX_UPLOAD_BYTES: usize = 50 * 1_024 * 1_024;
/// Files up to this size are one `PUT` (the SDK's threshold, inclusive).
const SMALL_UPLOAD_BYTES: usize = 4 * 1_024 * 1_024;
/// One resumable-upload chunk: a multiple of 320 KiB, as Graph requires.
const UPLOAD_CHUNK_BYTES: usize = 5 * 1_024 * 1_024;
pub(in crate::toolkits::families) const TRANSFER_TIMEOUT: Duration = Duration::from_mins(2);
const MAX_FILE_NAME_BYTES: usize = 255;
/// How many times a session that still asks for bytes is fed them again.
const MAX_RANGE_REPAIRS: usize = 3;
const APPLIED_TOO_LARGE: &str = "applied; the response was too large to show";
const APPLIED_UNREADABLE: &str = "applied; the response could not be read";

/// The media type an upload is sent as, by extension (the SDK sniffs the
/// bytes first; Graph keeps its own record of the type either way).
pub(in crate::toolkits) fn detect_media_type(bytes: &[u8], file_name: &str) -> &'static str {
    if bytes.starts_with(b"\x89PNG\r\n\x1a\n") {
        return "image/png";
    }
    if bytes.starts_with(&[0xff, 0xd8, 0xff]) {
        return "image/jpeg";
    }
    if bytes.starts_with(b"GIF87a") || bytes.starts_with(b"GIF89a") {
        return "image/gif";
    }
    if bytes.starts_with(b"%PDF-") {
        return "application/pdf";
    }
    let extension = file_name
        .rsplit_once('.')
        .map(|(_, extension)| extension.to_ascii_lowercase())
        .unwrap_or_default();
    match extension.as_str() {
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "gif" => "image/gif",
        "bmp" => "image/bmp",
        "webp" => "image/webp",
        "svg" => "image/svg+xml",
        "pdf" => "application/pdf",
        "doc" | "docx" => "application/msword",
        "xls" | "xlsx" => "application/vnd.ms-excel",
        "ppt" | "pptx" => "application/vnd.ms-powerpoint",
        "txt" | "log" => "text/plain",
        "csv" => "text/csv",
        "html" | "htm" => "text/html",
        "json" => "application/json",
        "xml" => "application/xml",
        "zip" => "application/zip",
        _ => "application/octet-stream",
    }
}

impl GraphWire {
    /// One file into a folder of a drive (an empty folder is the drive's
    /// root): `{id, webUrl, path, size, mime_type, replaced}`. `replaced` says
    /// whether a file was there: Graph answers both cases with the same status,
    /// so it is looked at before.
    pub(in crate::toolkits::families) async fn upload(
        &self,
        drive_id: &str,
        folder: &str,
        file_name: &str,
        bytes: Vec<u8>,
        replace: bool,
    ) -> Result<Value, DriveError> {
        validate_file_name(file_name)?;
        if bytes.len() > MAX_UPLOAD_BYTES {
            return Err(resource_exhausted());
        }
        let item_path = if folder.is_empty() {
            file_name.to_owned()
        } else {
            format!("{folder}/{file_name}")
        };
        let replaced = replace && self.is_taken(drive_id, &item_path).await?;
        let conflict = if replace { "replace" } else { "fail" };
        let media_type = detect_media_type(&bytes, file_name);
        let size = bytes.len();
        let response = if size <= SMALL_UPLOAD_BYTES {
            self.upload_small(drive_id, &item_path, conflict, media_type, bytes)
                .await?
        } else {
            self.upload_in_chunks(drive_id, &item_path, conflict, bytes)
                .await?
        };
        let mut answer = confirmed_echo(&response, |item| {
            let parent = item
                .get("parentReference")
                .and_then(Value::as_object)
                .and_then(|parent| parent.get("path"))
                .and_then(Value::as_str)
                .unwrap_or_default();
            let name = item
                .get("name")
                .and_then(Value::as_str)
                .unwrap_or(file_name);
            json!({
                "id": item.get("id").and_then(Value::as_str).unwrap_or_default(),
                "webUrl": item.get("webUrl").and_then(Value::as_str).unwrap_or_default(),
                "path": format!("{parent}/{name}"),
                "size": item.get("size").and_then(Value::as_u64).unwrap_or(size as u64),
                "mime_type": item
                    .get("file")
                    .and_then(Value::as_object)
                    .and_then(|file| file.get("mimeType"))
                    .and_then(Value::as_str)
                    .unwrap_or(media_type),
            })
        });
        answer["replaced"] = json!(replaced);
        Ok(answer)
    }

    async fn is_taken(&self, drive_id: &str, item_path: &str) -> Result<bool, DriveError> {
        let mut url = drive_item_url(drive_id, item_path, None)?;
        set_query(&mut url, &[("$select", "id,file")]);
        match self.get_json(url).await {
            Ok(_) => Ok(true),
            Err(error) if error.code() == DriveErrorCode::NotFound => Ok(false),
            Err(error) => Err(error),
        }
    }

    async fn upload_small(
        &self,
        drive_id: &str,
        item_path: &str,
        conflict: &str,
        media_type: &'static str,
        bytes: Vec<u8>,
    ) -> Result<DriveHttpResponse, DriveError> {
        let mut url = drive_item_url(drive_id, item_path, Some("content"))?;
        url.set_query(Some(&format!(
            "@microsoft.graph.conflictBehavior={conflict}"
        )));
        let response = self
            .send(
                GraphCall::new(Method::PUT, url, "application/json")
                    .body(media_type, bytes)
                    .timeout(TRANSFER_TIMEOUT)
                    .tolerate_oversize(),
            )
            .await
            .map_err(DriveError::for_effect)?;
        require_effect_success(response.status)?;
        Ok(response)
    }

    /// A resumable upload, driven by what the session says it still needs.
    /// Nothing is committed before the last byte lands, so every failure but a
    /// lost answer to the last chunk is a plain one; any failure cancels the
    /// session. A session that still asks for bytes after the last chunk is
    /// repaired a few times, then reported as a definite failure.
    async fn upload_in_chunks(
        &self,
        drive_id: &str,
        item_path: &str,
        conflict: &str,
        bytes: Vec<u8>,
    ) -> Result<DriveHttpResponse, DriveError> {
        // Opening a session changes nothing a person can see: a failure here
        // is a plain failure.
        let url = drive_item_url(drive_id, item_path, Some("createUploadSession"))?;
        let body = serde_json::to_vec(&json!({
            "item": {"@microsoft.graph.conflictBehavior": conflict}
        }))
        .map_err(|_| invalid_input())?;
        let response = self
            .send(
                GraphCall::new(Method::POST, url, "application/json")
                    .body("application/json", body),
            )
            .await?;
        require_effect_success(response.status).map_err(demote_unknown)?;
        let session = json_object(&response)?;
        let upload_url = session
            .get("uploadUrl")
            .and_then(Value::as_str)
            .filter(|value| value.len() <= 16 * 1_024 && !value.contains('\\'))
            .and_then(|value| Url::parse(value).ok())
            .ok_or_else(invalid_response)?;
        self.require_transfer_url(&upload_url)?;

        let total = bytes.len();
        let mut offset = 0_usize;
        let mut repairs = 0_usize;
        loop {
            let end = offset.saturating_add(UPLOAD_CHUNK_BYTES).min(total);
            let last = end == total;
            let range = HeaderValue::from_str(&format!("bytes {offset}-{}/{total}", end - 1))
                .map_err(|_| invalid_input())?;
            let mut call = GraphCall::new(Method::PUT, upload_url.clone(), "application/json")
                .body("application/octet-stream", bytes[offset..end].to_vec())
                .timeout(TRANSFER_TIMEOUT)
                .tolerate_oversize();
            call.headers
                .push((HeaderName::from_static("content-range"), range));
            let sent = self.send_transfer(call).await.and_then(|response| {
                require_effect_success(response.status)?;
                Ok(response)
            });
            let response = match sent {
                Ok(response) => response,
                Err(error) => {
                    self.cancel_upload_session(&upload_url).await;
                    return Err(settle_chunk_failure(error, last));
                }
            };
            match response.status.as_u16() {
                200 | 201 if last => return Ok(response),
                202 => {
                    let wanted = next_expected_start(&response).filter(|start| *start < total);
                    let next = match wanted {
                        Some(start) => start,
                        None if !last => end,
                        None => {
                            self.cancel_upload_session(&upload_url).await;
                            return Err(upload_incomplete());
                        }
                    };
                    if next != end {
                        repairs += 1;
                    }
                    if (last && next >= total) || repairs > MAX_RANGE_REPAIRS {
                        self.cancel_upload_session(&upload_url).await;
                        return Err(upload_incomplete());
                    }
                    offset = next;
                }
                // Done before the last byte was sent (not what was asked), or a
                // status the protocol does not use here.
                _ => {
                    self.cancel_upload_session(&upload_url).await;
                    return Err(invalid_response());
                }
            }
        }
    }

    /// Ends an abandoned upload session so it holds no space. Best effort.
    async fn cancel_upload_session(&self, upload_url: &Url) {
        let call = GraphCall::new(Method::DELETE, upload_url.clone(), "application/json")
            .timeout(Duration::from_secs(10));
        drop(self.send_transfer(call).await);
    }

    /// The bytes behind a Graph content address: Graph answers with one
    /// redirect to a pre-authenticated `SharePoint` URL (fetched without the
    /// bearer), or with the bytes themselves. The cap applies to whichever
    /// answers, before the bytes are buffered.
    pub(in crate::toolkits::families) async fn fetch_content(
        &self,
        url: Url,
        max_bytes: usize,
    ) -> Result<Vec<u8>, DriveError> {
        let first = self
            .send(
                GraphCall::get(url, "application/octet-stream")
                    .max_body(max_bytes)
                    .timeout(TRANSFER_TIMEOUT),
            )
            .await?;
        let response = if first.status.is_redirection() {
            let target = redirect_target(&first)?;
            drop(first);
            self.send_transfer(
                GraphCall::get(target, "application/octet-stream")
                    .max_body(max_bytes)
                    .timeout(TRANSFER_TIMEOUT),
            )
            .await?
        } else {
            first
        };
        require_success(response.status)?;
        Ok(response.body)
    }
}

/// `drives/{id}/root:/{path}[:/{suffix}]`, each path part one encoded
/// segment, so a name with a space, `#`, `?` or `%` in it reaches Graph as
/// the name it is.
pub(in crate::toolkits::families) fn drive_item_url(
    drive_id: &str,
    path: &str,
    suffix: Option<&str>,
) -> Result<Url, DriveError> {
    let parts = path
        .split('/')
        .filter(|part| !part.is_empty())
        .collect::<Vec<_>>();
    if parts.is_empty() || parts.iter().any(|part| matches!(*part, "." | "..")) {
        return Err(invalid_input());
    }
    let mut url = Url::parse(GRAPH_BASE).map_err(|_| invalid_configuration())?;
    {
        let mut segments = url
            .path_segments_mut()
            .map_err(|()| invalid_configuration())?;
        segments.pop_if_empty();
        validate_segment(drive_id)?;
        segments.push("drives").push(drive_id).push("root:");
        for (index, part) in parts.iter().enumerate() {
            validate_segment(part)?;
            if part.contains(':') {
                return Err(invalid_input());
            }
            if index + 1 == parts.len() && suffix.is_some() {
                segments.push(&format!("{part}:"));
            } else {
                segments.push(part);
            }
        }
        if let Some(suffix) = suffix {
            segments.push(suffix);
        }
    }
    Ok(url)
}

/// A name `SharePoint` can store and a path can carry unchanged.
pub(in crate::toolkits::families) fn validate_file_name(name: &str) -> Result<(), DriveError> {
    let trimmed = name.trim();
    if trimmed.is_empty()
        || trimmed != name
        || name.len() > MAX_FILE_NAME_BYTES
        || matches!(name, "." | "..")
        || name.ends_with('.')
        || name.chars().any(|c| {
            c.is_control() || matches!(c, '"' | '*' | ':' | '<' | '>' | '?' | '/' | '\\' | '|')
        })
    {
        return Err(invalid_input());
    }
    Ok(())
}

/// The target of a redirect, or an invalid answer when it names none.
fn redirect_target(response: &DriveHttpResponse) -> Result<Url, DriveError> {
    response
        .location
        .as_deref()
        .filter(|value| !value.contains('\\'))
        .and_then(|value| Url::parse(value).ok())
        .ok_or_else(invalid_response)
}

/// The answer's JSON object.
pub(in crate::toolkits::families) fn json_object(
    response: &DriveHttpResponse,
) -> Result<Map<String, Value>, DriveError> {
    require_content_type(response.content_type.as_deref(), "application/json")?;
    serde_json::from_slice::<Value>(&response.body)
        .map_err(|_| invalid_response())?
        .as_object()
        .cloned()
        .ok_or_else(invalid_response)
}

/// An unknown outcome before anything was committed is a plain, retryable
/// failure.
fn demote_unknown(error: DriveError) -> DriveError {
    if error.code() == DriveErrorCode::OutcomeUnknown {
        dependency_unavailable()
    } else {
        error
    }
}

/// What a failed chunk is told as. A refusal (a 4xx: 410 the session is gone,
/// 416 the range is wrong, ...) is definite whichever chunk it was: the session
/// is cancelled and nothing was saved. A lost answer or a 5xx is unknown only
/// for the LAST chunk (the one that commits); before it nothing is committed,
/// so it is a plain failure. A rejected token stays a rejected token.
fn settle_chunk_failure(error: DriveError, last: bool) -> DriveError {
    match error.code() {
        DriveErrorCode::Authentication => error,
        DriveErrorCode::InvalidInput
        | DriveErrorCode::Authorization
        | DriveErrorCode::NotFound
        | DriveErrorCode::Conflict
        | DriveErrorCode::ResourceExhausted => upload_incomplete(),
        _ if last => error.for_effect(),
        _ => demote_unknown(error),
    }
}

/// The first byte a session still needs (`nextExpectedRanges`: `"5242880-"`).
fn next_expected_start(response: &DriveHttpResponse) -> Option<usize> {
    json_object(response)
        .ok()?
        .get("nextExpectedRanges")?
        .as_array()?
        .first()?
        .as_str()?
        .split('-')
        .next()?
        .parse()
        .ok()
}

/// What a change that `SharePoint` confirmed with a 2xx answers, whatever its
/// body looks like: the projection of the item, or, when the answer is
/// oversize, unreadable or its projection is over the output cap, a
/// statement that the change was applied. A confirmed change is never
/// reported as a failure.
pub(in crate::toolkits::families) fn confirmed_echo(
    response: &DriveHttpResponse,
    project: impl FnOnce(&Map<String, Value>) -> Value,
) -> Value {
    if response.oversize {
        return applied_without_echo(APPLIED_TOO_LARGE, None);
    }
    let Ok(object) = json_object(response) else {
        return applied_without_echo(APPLIED_UNREADABLE, None);
    };
    let echo = project(&object);
    if validate_output(&echo).is_ok() {
        echo
    } else {
        applied_without_echo(APPLIED_TOO_LARGE, object.get("id").cloned())
    }
}

fn applied_without_echo(note: &'static str, id: Option<Value>) -> Value {
    let mut value = json!({"applied": true, "note": note});
    if let Some(id) = id {
        value["id"] = id;
    }
    value
}

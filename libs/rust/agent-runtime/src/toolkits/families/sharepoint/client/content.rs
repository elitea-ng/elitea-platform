//! Files and list items over Graph: a document's bytes, an upload, a new
//! list item.
//!
//! Reads fetch bytes only under a cap that is checked before the bytes are
//! buffered. Changes are sent once on a transport that never retries; a
//! change whose answer was lost, or whose answer cannot be read, is reported
//! as an unknown outcome and never as a failure that is safe to repeat.

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;

use futures::StreamExt as _;

use super::{
    GraphCall, Map, Method, ReadableCheck, SharePointClient, SharePointClientError,
    SharePointClientErrorCode, Url, Value, drive_library_path, file_refused, graph_url,
    invalid_input, invalid_response, json, normalize_folder_path, not_found, require_content_type,
    require_effect_success, require_success, required_json_text, resource_exhausted, set_query,
    strip_path_prefix, strip_site_prefix,
};
use crate::toolkits::families::microsoft_drive::files::graph_drive_path;
use crate::toolkits::families::microsoft_drive::transfer::{
    MAX_UPLOAD_BYTES, TRANSFER_TIMEOUT, confirmed_echo, drive_item_url, json_object,
    validate_file_name,
};

/// The most bytes of a file the readers fetch (the SDK's sharing-link cap).
pub(in crate::toolkits) use crate::toolkits::families::microsoft_drive::text::MAX_READ_BYTES;
const MAX_PATH_BYTES: usize = 8 * 1_024;
const MAX_SHARING_URL_BYTES: usize = 8 * 1_024;
/// How many libraries are probed at once for a path that names none.
const PROBE_CONCURRENCY: usize = 8;

const NOT_A_FILE: &str = "the path does not point to a file: it names a document library or a folder; include the file name";
const TOO_LARGE: &str = "the file is larger than the 20 MB this tool reads";
const IMAGES_NOT_SUPPORTED: &str = "images are not supported by this tool: it reads the text of documents, and describes no picture";
// The sentences above spell the limit; this ties them to it.
const _: () = assert!(MAX_READ_BYTES == 20 * 1_024 * 1_024);
const NO_EXTENSION: &str = "the file has no extension, so its type cannot be determined";
const DOUBLE_EXTENSION: &str = "the file name has a suspicious double extension (an archive, media or executable type before the last one)";
const UNSUPPORTED_TYPE: &str = "the file type is not supported: documents (PDF, DOCX, XLSX, PPTX), text files (TXT, MD, CSV, JSON, HTML, XML), images and common code files are; archives (ZIP, RAR), media (MP4, MP3) and executables are not";
const DANGEROUS_INTERMEDIATE: [&str; 18] = [
    "zip", "rar", "7z", "tar", "gz", "exe", "msi", "bat", "cmd", "sh", "mp4", "avi", "mov", "mp3",
    "wav", "dll", "so", "bin",
];

/// The refusal for a path that names a library or a folder, not a file.
pub(in crate::toolkits) fn not_a_file() -> SharePointClientError {
    file_refused(NOT_A_FILE)
}

/// Whether a path, from its spelling alone, names no file: it ends in `/`,
/// its last segment is empty, or it ends at a Graph `root:` (a library root).
pub(in crate::toolkits) fn names_no_file(path: &str) -> bool {
    let last = path.rsplit('/').next().unwrap_or_default();
    last.is_empty() || last.ends_with(':')
}

/// A file read from `SharePoint`.
pub(in crate::toolkits) struct SharePointFile {
    pub(in crate::toolkits) name: String,
    pub(in crate::toolkits) bytes: Vec<u8>,
}

/// One upload.
pub(in crate::toolkits) struct SharePointUpload {
    /// A server-relative folder path including the library, as the SDK's
    /// `folder_path`.
    pub(in crate::toolkits) folder_path: String,
    pub(in crate::toolkits) file_name: String,
    pub(in crate::toolkits) bytes: Vec<u8>,
    /// True replaces a file of that name; false refuses (a conflict).
    pub(in crate::toolkits) replace: bool,
}

impl SharePointClient {
    pub(super) async fn create_list_item_impl(
        &self,
        list_title: &str,
        fields: &Map<String, Value>,
    ) -> Result<Value, SharePointClientError> {
        if fields.is_empty() {
            return Err(invalid_input());
        }
        let site_id = self.resolve_site_id().await?;
        let list_id = self.resolve_list_id(list_title).await?;
        let url = graph_url(&["sites", site_id, "lists", &list_id, "items"])?;
        let body = serde_json::to_vec(&json!({ "fields": fields })).map_err(|_| invalid_input())?;
        let response = self
            .wire
            .send(
                GraphCall::new(Method::POST, url, "application/json")
                    .body("application/json", body)
                    .tolerate_oversize(),
            )
            .await
            .map_err(SharePointClientError::for_effect)?;
        require_effect_success(response.status)?;
        // The item exists once Graph answered 2xx, whatever its answer looks
        // like: never report a failure for it.
        Ok(confirmed_echo(&response, |created| {
            json!({
                "id": created.get("id").cloned().unwrap_or_else(|| Value::String(String::new())),
                "fields": created.get("fields").cloned().unwrap_or_else(|| json!({})),
                "webUrl": created.get("webUrl").cloned().unwrap_or_else(|| Value::String(String::new())),
            })
        }))
    }

    pub(super) async fn upload_file_impl(
        &self,
        upload: SharePointUpload,
    ) -> Result<Value, SharePointClientError> {
        let SharePointUpload {
            folder_path,
            file_name,
            bytes,
            replace,
        } = upload;
        validate_file_name(&file_name)?;
        if bytes.len() > MAX_UPLOAD_BYTES {
            return Err(resource_exhausted());
        }
        let (drive_id, folder) = self
            .resolve_drive_and_folder(&folder_path)
            .await?
            .into_iter()
            .next()
            .ok_or_else(not_found)?;
        self.wire
            .upload(&drive_id, &folder, &file_name, bytes, replace)
            .await
    }

    pub(super) async fn download_document_impl(
        &self,
        path: &str,
        max_bytes: usize,
    ) -> Result<SharePointFile, SharePointClientError> {
        if path.is_empty() || path.len() > MAX_PATH_BYTES || path.chars().any(char::is_control) {
            return Err(invalid_input());
        }
        let (drive_id, relative) = match graph_drive_path(path)? {
            Some((drive_id, relative)) => {
                self.require_site_drive(&drive_id).await?;
                (drive_id, relative)
            }
            None => self.locate_by_server_path(path).await?,
        };
        if relative.is_empty() {
            return Err(file_refused(NOT_A_FILE));
        }
        let name = relative.rsplit('/').next().unwrap_or_default().to_owned();
        let url = drive_item_url(&drive_id, &relative, Some("content"))?;
        let bytes = self.wire.fetch_content(url, max_bytes).await?;
        Ok(SharePointFile { name, bytes })
    }

    /// A Graph drive path names its drive, and the toolkit reads the libraries
    /// of its own site only: a drive the site does not list is not found,
    /// whatever id the caller was handed.
    async fn require_site_drive(&self, drive_id: &str) -> Result<(), SharePointClientError> {
        let listed = self.list_drives().await?.iter().any(|drive| {
            drive
                .as_object()
                .and_then(|drive| drive.get("id"))
                .and_then(Value::as_str)
                == Some(drive_id)
        });
        listed.then_some(()).ok_or_else(not_found)
    }

    /// The drive and drive-relative path of a server-relative file path. A bare
    /// path found in several libraries is read from the default one.
    async fn locate_by_server_path(
        &self,
        path: &str,
    ) -> Result<(String, String), SharePointClientError> {
        let mut matches = self.resolve_drive_and_folder(path).await?;
        if matches.len() > 1 {
            let default = self.default_drive_id().await?;
            let chosen = matches
                .iter()
                .position(|(drive, _)| *drive == default)
                .unwrap_or(0);
            return Ok(matches.swap_remove(chosen));
        }
        matches.pop().ok_or_else(not_found)
    }

    pub(super) async fn download_shared_file_impl(
        &self,
        sharing_url: &str,
        readable: &ReadableCheck,
    ) -> Result<SharePointFile, SharePointClientError> {
        let share_url = sharing_url.trim();
        if share_url.len() > MAX_SHARING_URL_BYTES
            || share_url.chars().any(char::is_control)
            || !share_url.starts_with("https://")
            || Url::parse(share_url).is_err()
        {
            return Err(invalid_input());
        }
        // The link is only ever encoded into a Graph address; it is never
        // fetched, so it cannot name a host this process reaches.
        let share_id = format!("u!{}", URL_SAFE_NO_PAD.encode(share_url.as_bytes()));
        let item_url = graph_url(&["shares", &share_id, "driveItem"])?;
        let mut call = GraphCall::get(item_url, "application/json");
        call.prefer = Some("redeemSharingLinkIfNecessary");
        let response = self.wire.send(call).await?;
        require_success(response.status)?;
        require_content_type(response.content_type.as_deref(), "application/json")?;
        let item = json_object(&response)?;

        if item.contains_key("folder") || !item.contains_key("file") {
            return Err(file_refused(NOT_A_FILE));
        }
        let name = item
            .get("name")
            .and_then(Value::as_str)
            .filter(|name| !name.is_empty() && name.len() <= 4 * 1_024)
            .ok_or_else(invalid_response)?
            .to_owned();
        let size = item.get("size").and_then(Value::as_u64);
        let limit = validate_shared_file(&name, size)?;
        // The reader is asked before the file is: a file nothing here can
        // read is not downloaded.
        if let Some(reason) = readable(&name) {
            return Err(file_refused(reason));
        }

        let bytes = if let Some(download) = item
            .get("@microsoft.graph.downloadUrl")
            .and_then(Value::as_str)
            .filter(|value| value.len() <= 16 * 1_024 && !value.contains('\\'))
        {
            let download = Url::parse(download).map_err(|_| invalid_response())?;
            let response = self
                .wire
                .send_transfer(
                    GraphCall::get(download, "application/octet-stream")
                        .max_body(limit)
                        .timeout(TRANSFER_TIMEOUT),
                )
                .await?;
            require_success(response.status)?;
            response.body
        } else {
            let content = graph_url(&["shares", &share_id, "driveItem", "content"])?;
            self.wire.fetch_content(content, limit).await?
        };
        if bytes.is_empty() {
            return Err(file_refused("the file is empty"));
        }
        Ok(SharePointFile { name, bytes })
    }

    /// The drive the site's default library lives on.
    async fn default_drive_id(&self) -> Result<String, SharePointClientError> {
        self.default_drive
            .get_or_try_init(|| async {
                let site_id = self.resolve_site_id().await?;
                let object = self
                    .wire
                    .get_json(graph_url(&["sites", site_id, "drive"])?)
                    .await?;
                required_json_text(&object, "id", 4 * 1_024).map(str::to_owned)
            })
            .await
            .cloned()
    }

    /// A server-relative folder (or file) path as `(drive id, path relative
    /// to the drive)` pairs, as the SDK's `_resolve_drive_and_folder`: the
    /// library named by the path's first segment; else every library that
    /// holds that relative path; else the default library with the path as
    /// written.
    ///
    /// Unlike the SDK, a probe that fails for any reason but "not there" is
    /// an error: skipping a library that could not be asked would send a
    /// write to the wrong one.
    pub(super) async fn resolve_drive_and_folder(
        &self,
        folder_path: &str,
    ) -> Result<Vec<(String, String)>, SharePointClientError> {
        let cleaned = normalize_folder_path(folder_path)?;
        let cleaned = strip_site_prefix(&cleaned, &self.config.site_path).to_owned();
        let drives = self.list_drives().await?;
        let mut matched = Vec::new();
        for drive in drives {
            let drive = drive.as_object().ok_or_else(invalid_response)?;
            let id = required_json_text(drive, "id", 4 * 1_024)?;
            let Some(library) =
                drive_library_path(drive, &self.config.site_hostname, &self.config.site_path)?
            else {
                continue;
            };
            if let Some(remainder) = strip_path_prefix(&cleaned, &library) {
                matched.push((id.to_owned(), remainder.to_owned()));
            }
        }
        if !matched.is_empty() {
            return Ok(matched);
        }
        // No library is named: the path must exist as a folder (or file)
        // somewhere. Nothing is created, and nothing falls back to the
        // default library.
        if cleaned.is_empty() {
            return Err(not_found());
        }
        let mut ids = Vec::new();
        for drive in drives {
            ids.push(
                drive
                    .as_object()
                    .ok_or_else(invalid_response)
                    .and_then(|drive| required_json_text(drive, "id", 4 * 1_024))?
                    .to_owned(),
            );
        }
        // The default library is asked first, so it wins a tie.
        let default = self.default_drive_id().await?;
        if let Some(at) = ids.iter().position(|id| *id == default) {
            ids.swap(0, at);
        }
        let cleaned_ref = cleaned.as_str();
        let mut probes = Box::pin(
            futures::stream::iter(ids.into_iter().map(|id| async move {
                let mut url = drive_item_url(&id, cleaned_ref, None)?;
                set_query(&mut url, &[("$select", "id,folder")]);
                match self.wire.get_json(url).await {
                    Ok(_) => Ok(Some(id)),
                    Err(error) if error.code() == SharePointClientErrorCode::NotFound => Ok(None),
                    Err(error) => Err(error),
                }
            }))
            .buffered(PROBE_CONCURRENCY),
        );
        // In drive order; the rest are dropped at the first match.
        while let Some(probed) = probes.next().await {
            if let Some(id) = probed? {
                return Ok(vec![(id, cleaned.clone())]);
            }
        }
        Err(not_found())
    }
}

/// A sharing-link file before any of it is fetched: its size against the cap
/// of its type, an extension, no archive or executable before the last one.
/// Returns the byte cap to download under.
fn validate_shared_file(name: &str, size: Option<u64>) -> Result<usize, SharePointClientError> {
    let extension = name
        .rsplit_once('.')
        .map(|(_, extension)| extension.to_ascii_lowercase())
        .filter(|extension| !extension.is_empty() && !name.starts_with('.'));
    if size.is_some_and(|size| size > MAX_READ_BYTES as u64) {
        return Err(file_refused(TOO_LARGE));
    }
    let Some(extension) = extension else {
        return Err(file_refused(NO_EXTENSION));
    };
    let lowered = name.to_ascii_lowercase();
    let parts = lowered.split('.').collect::<Vec<_>>();
    if parts.len() > 2
        && parts[1..parts.len() - 1]
            .iter()
            .any(|part| DANGEROUS_INTERMEDIATE.contains(part))
    {
        return Err(file_refused(DOUBLE_EXTENSION));
    }
    // Pictures are not read by this tool (it describes none), so they are
    // refused for what they are, not for their size.
    if matches!(
        extension.as_str(),
        "png" | "jpg" | "jpeg" | "gif" | "webp" | "bmp" | "tif" | "tiff" | "svg" | "ico" | "heic"
    ) {
        return Err(file_refused(IMAGES_NOT_SUPPORTED));
    }
    if matches!(
        extension.as_str(),
        "zip"
            | "rar"
            | "7z"
            | "tar"
            | "gz"
            | "exe"
            | "msi"
            | "bat"
            | "cmd"
            | "dll"
            | "so"
            | "bin"
            | "mp4"
            | "avi"
            | "mov"
            | "mp3"
            | "wav"
            | "iso"
            | "dmg"
            | "apk"
    ) {
        return Err(file_refused(UNSUPPORTED_TYPE));
    }
    Ok(MAX_READ_BYTES)
}

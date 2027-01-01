use std::collections::{BTreeSet, VecDeque};
#[cfg(test)]
use std::sync::Arc;

use async_trait::async_trait;
use percent_encoding::percent_decode_str;
use reqwest::{Method, Url};
use serde_json::{Map, Value, json};

use crate::toolkits::DelegatedAuthorizationRequirement;
use crate::toolkits::families::microsoft_drive::files::{DriveSpace, Place};
pub(crate) use crate::toolkits::families::microsoft_drive::wire::{
    DriveError as SharePointClientError, DriveErrorCode as SharePointClientErrorCode,
};
#[cfg(test)]
pub(in crate::toolkits) use crate::toolkits::families::microsoft_drive::wire::{
    DriveHttpResponse as SharePointHttpResponse, DriveTransport as SharePointTransport,
    plain_http_transport,
};
use crate::toolkits::families::microsoft_drive::wire::{
    GRAPH_BASE, GraphCall, GraphWire, MAX_OUTPUT_BYTES, file_refused, graph_url,
    invalid_configuration, invalid_input, invalid_response, not_found, optional_json_text,
    parse_next_link, require_content_type, require_effect_success, require_html, require_success,
    required_json_text, required_values, resource_exhausted, set_owned_query, set_query,
    validate_output, validate_segment,
};
use crate::toolkits::mcp_error::McpErrorRedaction;

use super::config::SharePointClientConfig;

mod content;
mod onenote_ops;

pub(in crate::toolkits) use content::{
    MAX_READ_BYTES, SharePointFile, SharePointUpload, names_no_file, not_a_file,
};

/// The most raw markup of a `OneNote` page the readers take (they cut the text
/// at their own limit; only a page over this is refused).
const MAX_PAGE_MARKUP_BYTES: usize = 8 * 1_024 * 1_024;
const MAX_PAGES: usize = 64;
const MAX_DRIVES: usize = 64;
const MAX_FOLDER_REQUESTS: usize = 512;
const MAX_LIST_ITEMS: usize = 1_000;
pub(in crate::toolkits) const MAX_FILES: usize = 1_000;
pub(in crate::toolkits) const MAX_ONENOTE_PAGES: usize = 100;

#[derive(Clone)]
pub(in crate::toolkits) struct SharePointFileListOptions {
    pub(in crate::toolkits) folder_name: Option<String>,
    pub(in crate::toolkits) form_name: Option<String>,
    pub(in crate::toolkits) limit: usize,
    pub(in crate::toolkits) include_patterns: Vec<String>,
    pub(in crate::toolkits) skip_patterns: Vec<String>,
}

#[async_trait]
pub(in crate::toolkits) trait SharePointApi: Send + Sync {
    fn authorization(&self) -> &DelegatedAuthorizationRequirement;

    /// The credential values an error sentence must never carry. A client
    /// that holds none (a fixture) redacts by pattern only.
    fn redaction(&self) -> McpErrorRedaction {
        McpErrorRedaction::default()
    }

    async fn read_list(
        &self,
        list_title: &str,
        limit: usize,
    ) -> Result<Value, SharePointClientError>;
    async fn get_lists(&self) -> Result<Value, SharePointClientError>;
    async fn get_list_columns(&self, list_title: &str) -> Result<Value, SharePointClientError>;
    async fn get_files_list(
        &self,
        options: SharePointFileListOptions,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_get_notebooks(
        &self,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_get_sections(
        &self,
        notebook_id: &str,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_get_pages(
        &self,
        section_id: &str,
        limit: usize,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_get_page_content(&self, page_id: &str)
    -> Result<Value, SharePointClientError>;

    /// The page's markup for the readers, up to a raw cap well above what
    /// `onenote_get_page_content` hands the model; the reader cuts the TEXT
    /// at its own limit. Over the raw cap is the only refusal.
    async fn onenote_page_markup(&self, page_id: &str) -> Result<String, SharePointClientError>;

    /// A new item of one exact list: `{id, fields, webUrl}`.
    async fn create_list_item(
        &self,
        list_title: &str,
        fields: &Map<String, Value>,
    ) -> Result<Value, SharePointClientError>;
    /// One file into a document library folder: `{id, webUrl, path, size,
    /// mime_type}`.
    async fn upload_file(&self, upload: SharePointUpload) -> Result<Value, SharePointClientError>;
    /// The bytes of one file by server-relative or Graph drive path, bounded
    /// by `max_bytes` before they are buffered.
    async fn download_document(
        &self,
        path: &str,
        max_bytes: usize,
    ) -> Result<SharePointFile, SharePointClientError>;
    /// The bytes of the file a sharing link names, resolved by Graph (the
    /// link itself is never fetched).
    async fn download_shared_file(
        &self,
        sharing_url: &str,
        readable: &ReadableCheck,
    ) -> Result<SharePointFile, SharePointClientError>;
    /// One `OneNote` embedded resource (an image or an attachment) of this
    /// site, by its resource id.
    async fn onenote_download_resource(
        &self,
        resource_id: &str,
        max_bytes: usize,
    ) -> Result<Vec<u8>, SharePointClientError>;
    /// The canonical content address of an embedded `OneNote` resource named by
    /// the address a page carries (shown to the model; never fetched from
    /// here). An address that is no `OneNote` resource comes back unchanged.
    async fn onenote_resource_url(&self, src: &str) -> Result<String, SharePointClientError>;
    /// The resource id inside an address a page carries, only when that
    /// address is a Graph `OneNote` resource of THIS site; `None` for anything
    /// else (a CDN picture, another site's resource), which is never fetched.
    async fn onenote_resource_id(&self, src: &str)
    -> Result<Option<String>, SharePointClientError>;
    async fn onenote_create_notebook(
        &self,
        display_name: &str,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_create_section(
        &self,
        notebook_id: &str,
        display_name: &str,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_create_page(
        &self,
        section_id: &str,
        html_content: &str,
    ) -> Result<Value, SharePointClientError>;
    async fn onenote_update_page(
        &self,
        page_id: &str,
        patch_commands: &[Value],
    ) -> Result<(), SharePointClientError>;
    async fn onenote_delete_page(&self, page_id: &str) -> Result<(), SharePointClientError>;

    /// The document libraries of the site, for the file tools that every
    /// Microsoft drive shares.
    fn files(&self) -> &dyn DriveSpace;
}

/// Whether the host can read a file of this name: `None`, or the sentence of
/// the refusal. Explicitly higher-ranked (an elided lifetime would be bound
/// to the method by `async_trait`).
pub(in crate::toolkits) type ReadableCheck =
    dyn for<'name> Fn(&'name str) -> Option<&'static str> + Send + Sync;

pub(crate) struct SharePointClient {
    config: SharePointClientConfig,
    wire: GraphWire,
    site_id: tokio::sync::OnceCell<String>,
    drives: tokio::sync::OnceCell<Vec<Value>>,
    default_drive: tokio::sync::OnceCell<String>,
}

impl SharePointClient {
    pub(crate) fn new(config: SharePointClientConfig) -> Result<Self, SharePointClientError> {
        let wire = GraphWire::new(config.access_token.clone())?;
        Ok(Self::with_wire(config, wire))
    }

    #[cfg(test)]
    pub(in crate::toolkits) fn with_transport(
        config: SharePointClientConfig,
        transport: Arc<dyn SharePointTransport>,
    ) -> Self {
        let wire = GraphWire::over(config.access_token.clone(), transport);
        Self::with_wire(config, wire)
    }

    fn with_wire(config: SharePointClientConfig, wire: GraphWire) -> Self {
        wire.trust_tenant_of(&config.site_hostname);
        Self {
            config,
            wire,
            site_id: tokio::sync::OnceCell::new(),
            drives: tokio::sync::OnceCell::new(),
            default_drive: tokio::sync::OnceCell::new(),
        }
    }

    async fn resolve_site_id(&self) -> Result<&str, SharePointClientError> {
        self.site_id
            .get_or_try_init(|| async {
                let mut segments = vec!["sites", self.config.site_hostname.as_ref()];
                segments.extend(
                    self.config
                        .site_path
                        .split('/')
                        .filter(|segment| !segment.is_empty()),
                );
                let mut url = graph_url(&segments)?;
                let hostname_segment = format!("{}:", self.config.site_hostname);
                replace_path_segment(&mut url, 2, &hostname_segment)?;
                let object = self.wire.get_json(url).await?;
                required_json_text(&object, "id", 4 * 1_024).map(str::to_owned)
            })
            .await
            .map(String::as_str)
    }

    async fn list_drives(&self) -> Result<&[Value], SharePointClientError> {
        self.drives
            .get_or_try_init(|| async {
                let site_id = self.resolve_site_id().await?;
                let mut url = graph_url(&["sites", site_id, "drives"])?;
                set_query(&mut url, &[("$select", "id,name,webUrl"), ("$top", "64")]);
                let object = self.wire.get_json(url).await?;
                let values = required_values(&object)?;
                if values.len() > MAX_DRIVES {
                    return Err(resource_exhausted());
                }
                Ok(values.to_vec())
            })
            .await
            .map(Vec::as_slice)
    }

    async fn resolve_list_id(&self, list_title: &str) -> Result<String, SharePointClientError> {
        let site_id = self.resolve_site_id().await?;
        let mut url = graph_url(&["sites", site_id, "lists"])?;
        set_query(
            &mut url,
            &[("$select", "id,displayName,name"), ("$top", "999")],
        );
        let object = self.wire.get_json(url).await?;
        for list in required_values(&object)? {
            let list = list.as_object().ok_or_else(invalid_response)?;
            let display = list
                .get("displayName")
                .or_else(|| list.get("name"))
                .and_then(Value::as_str)
                .unwrap_or_default();
            if display.eq_ignore_ascii_case(list_title) {
                return required_json_text(list, "id", 4 * 1_024).map(str::to_owned);
            }
        }
        Err(not_found())
    }

    async fn page_values(
        &self,
        mut url: Url,
        limit: usize,
        project_fields: bool,
    ) -> Result<Vec<Value>, SharePointClientError> {
        let mut output = Vec::with_capacity(limit.min(64));
        for _ in 0..MAX_PAGES {
            let object = self.wire.get_json(url).await?;
            for item in required_values(&object)? {
                if project_fields {
                    let fields = item
                        .as_object()
                        .and_then(|item| item.get("fields"))
                        .and_then(Value::as_object)
                        .cloned()
                        .ok_or_else(invalid_response)?;
                    output.push(Value::Object(fields));
                } else {
                    output.push(item.clone());
                }
                if output.len() >= limit {
                    validate_output(&Value::Array(output.clone()))?;
                    return Ok(output);
                }
            }
            let Some(next) = object.get("@odata.nextLink").and_then(Value::as_str) else {
                validate_output(&Value::Array(output.clone()))?;
                return Ok(output);
            };
            url = parse_next_link(next)?;
        }
        Err(resource_exhausted())
    }

    async fn onenote_prefix(&self) -> Result<Vec<String>, SharePointClientError> {
        Ok(vec![
            "sites".to_owned(),
            self.resolve_site_id().await?.to_owned(),
            "onenote".to_owned(),
        ])
    }

    async fn onenote_collection(
        &self,
        tail: &[&str],
        select: Option<&[String]>,
        default_select: &str,
        limit: Option<usize>,
    ) -> Result<Value, SharePointClientError> {
        let mut segments = self.onenote_prefix().await?;
        segments.extend(tail.iter().map(|segment| (*segment).to_owned()));
        let refs = segments.iter().map(String::as_str).collect::<Vec<_>>();
        let mut url = graph_url(&refs)?;
        let mut query = Vec::new();
        if let Some(limit) = limit {
            query.push(("$top", limit.to_string()));
        }
        match select {
            None => query.push(("$select", default_select.to_owned())),
            Some(fields) if !fields.is_empty() => {
                let selected = fields
                    .iter()
                    .filter(|field| field.as_str() != "contentUrl")
                    .cloned()
                    .collect::<Vec<_>>()
                    .join(",");
                if !selected.is_empty() {
                    query.push(("$select", selected));
                }
            }
            Some(_) => {}
        }
        set_owned_query(&mut url, &query);
        let object = self.wire.get_json(url).await?;
        let result = Value::Array(required_values(&object)?.to_vec());
        validate_output(&result)?;
        Ok(result)
    }

    fn file_walk_seeds(
        &self,
        drives: &[Value],
        folder_name: Option<&str>,
        form_name: Option<&str>,
    ) -> Result<Vec<(String, Option<String>)>, SharePointClientError> {
        let folder = folder_name
            .map(normalize_folder_path)
            .transpose()?
            .filter(|folder| !folder.is_empty());
        let mut candidates = Vec::new();
        for drive in drives {
            let drive = drive.as_object().ok_or_else(invalid_response)?;
            let drive_id = required_json_text(drive, "id", 4 * 1_024)?;
            let library =
                drive_library_path(drive, &self.config.site_hostname, &self.config.site_path)?;
            if form_name
                .is_some_and(|expected| !drive_name_matches(drive, library.as_deref(), expected))
            {
                continue;
            }
            candidates.push((drive_id.to_owned(), library));
        }
        if candidates.is_empty() {
            return Err(not_found());
        }

        let Some(folder) = folder else {
            return Ok(candidates
                .into_iter()
                .map(|(drive_id, _)| (drive_id, None))
                .collect());
        };
        if form_name.is_some() {
            return Ok(candidates
                .into_iter()
                .map(|(drive_id, _)| (drive_id, Some(folder.clone())))
                .collect());
        }

        let folder = strip_site_prefix(&folder, &self.config.site_path);
        if folder.is_empty() {
            return Ok(candidates
                .into_iter()
                .map(|(drive_id, _)| (drive_id, None))
                .collect());
        }
        let matched = candidates
            .iter()
            .filter_map(|(drive_id, library)| {
                let library = library.as_deref()?;
                strip_path_prefix(folder, library).map(|remainder| {
                    (
                        drive_id.clone(),
                        (!remainder.is_empty()).then(|| remainder.to_owned()),
                    )
                })
            })
            .collect::<Vec<_>>();
        if !matched.is_empty() {
            return Ok(matched);
        }

        // A bare folder name can exist in more than one library. Walking the
        // same relative path in every admitted drive combines the SDK's probe
        // and subsequent list request without downloading any content.
        Ok(candidates
            .into_iter()
            .map(|(drive_id, _)| (drive_id, Some(folder.to_owned())))
            .collect())
    }
}

#[async_trait]
impl SharePointApi for SharePointClient {
    fn authorization(&self) -> &DelegatedAuthorizationRequirement {
        &self.config.authorization
    }

    fn redaction(&self) -> McpErrorRedaction {
        self.wire.redaction()
    }

    async fn read_list(
        &self,
        list_title: &str,
        limit: usize,
    ) -> Result<Value, SharePointClientError> {
        if limit == 0 || limit > MAX_LIST_ITEMS {
            return Err(invalid_input());
        }
        let site_id = self.resolve_site_id().await?;
        let list_id = self.resolve_list_id(list_title).await?;
        let mut url = graph_url(&["sites", site_id, "lists", &list_id, "items"])?;
        let top = limit.min(999).to_string();
        set_query(&mut url, &[("$top", &top), ("$expand", "fields")]);
        self.page_values(url, limit, true).await.map(Value::Array)
    }

    async fn get_lists(&self) -> Result<Value, SharePointClientError> {
        let site_id = self.resolve_site_id().await?;
        let mut url = graph_url(&["sites", site_id, "lists"])?;
        set_query(
            &mut url,
            &[("$select", "id,displayName,description,list,createdDateTime")],
        );
        let object = self.wire.get_json(url).await?;
        let mut output = Vec::new();
        for list in required_values(&object)? {
            let list = list.as_object().ok_or_else(invalid_response)?;
            let metadata = list
                .get("list")
                .and_then(Value::as_object)
                .ok_or_else(invalid_response)?;
            if metadata
                .get("hidden")
                .and_then(Value::as_bool)
                .unwrap_or(false)
                || matches!(
                    metadata.get("template").and_then(Value::as_str),
                    Some("documentLibrary" | "webPageLibrary")
                )
            {
                continue;
            }
            output.push(json!({
                "Title": optional_json_text(list, "displayName", 8 * 1_024)?,
                "Id": required_json_text(list, "id", 4 * 1_024)?,
                "Description": optional_json_text(list, "description", 64 * 1_024)?,
                "ItemCount": metadata.get("itemCount").and_then(Value::as_u64).unwrap_or(0),
                "BaseTemplate": optional_json_text(metadata, "template", 1_024)?,
            }));
        }
        let result = Value::Array(output);
        validate_output(&result)?;
        Ok(result)
    }

    async fn get_list_columns(&self, list_title: &str) -> Result<Value, SharePointClientError> {
        let site_id = self.resolve_site_id().await?;
        let list_id = self.resolve_list_id(list_title).await?;
        let url = graph_url(&["sites", site_id, "lists", &list_id, "columns"])?;
        let object = self.wire.get_json(url).await?;
        let mut output = Vec::new();
        for column in required_values(&object)? {
            let column = column.as_object().ok_or_else(invalid_response)?;
            if column
                .get("hidden")
                .and_then(Value::as_bool)
                .unwrap_or(false)
                || column
                    .get("readOnly")
                    .and_then(Value::as_bool)
                    .unwrap_or(false)
                || column.contains_key("lookup")
            {
                continue;
            }
            let column_type = if column.contains_key("number") || column.contains_key("currency") {
                "number"
            } else if column.contains_key("boolean") {
                "boolean"
            } else if column.contains_key("dateTime") {
                "dateTime"
            } else if column.contains_key("choice") {
                "choice"
            } else {
                "text"
            };
            let name = required_json_text(column, "name", 4 * 1_024)?;
            let mut item = json!({
                "name": name,
                "displayName": optional_json_text(column, "displayName", 8 * 1_024)?.to_owned(),
                "columnType": column_type,
                "required": column.get("required").and_then(Value::as_bool).unwrap_or(false),
            });
            if item["displayName"] == "" {
                item["displayName"] = Value::String(name.to_owned());
            }
            if column_type == "choice"
                && let Some(choices) = column
                    .get("choice")
                    .and_then(Value::as_object)
                    .and_then(|choice| choice.get("choices"))
                    .and_then(Value::as_array)
            {
                item["choice"] = json!({"choices": choices});
            }
            output.push(item);
        }
        let result = Value::Array(output);
        validate_output(&result)?;
        Ok(result)
    }

    async fn get_files_list(
        &self,
        options: SharePointFileListOptions,
    ) -> Result<Value, SharePointClientError> {
        if options.limit == 0 || options.limit > MAX_FILES {
            return Err(invalid_input());
        }
        let drives = self.list_drives().await?;
        let mut queue = VecDeque::new();
        for (drive_id, folder) in self.file_walk_seeds(
            drives,
            options.folder_name.as_deref(),
            options.form_name.as_deref(),
        )? {
            let url = match folder {
                Some(folder) => drive_folder_children_url(&drive_id, &folder)?,
                None => graph_url(&["drives", &drive_id, "root", "children"])?,
            };
            queue.push_back((drive_id, url));
        }

        let mut output = Vec::with_capacity(options.limit.min(64));
        let mut visited = BTreeSet::new();
        let mut requests = 0usize;
        while let Some((drive_id, mut url)) = queue.pop_front() {
            if !visited.insert(url.as_str().to_owned()) {
                continue;
            }
            loop {
                requests = requests.checked_add(1).ok_or_else(resource_exhausted)?;
                if requests > MAX_FOLDER_REQUESTS {
                    return Err(resource_exhausted());
                }
                if url.query().is_none() {
                    set_query(
                        &mut url,
                        &[
                            ("$top", "999"),
                            (
                                "$select",
                                "id,name,file,folder,webUrl,createdDateTime,lastModifiedDateTime,parentReference,size",
                            ),
                        ],
                    );
                }
                let object = match self.wire.get_json(url.clone()).await {
                    Ok(object) => object,
                    Err(error) if error.code() == SharePointClientErrorCode::NotFound => break,
                    Err(error) => return Err(error),
                };
                for item in required_values(&object)? {
                    let item = item.as_object().ok_or_else(invalid_response)?;
                    let item_id = required_json_text(item, "id", 4 * 1_024)?;
                    if item.contains_key("folder") {
                        queue.push_back((
                            drive_id.clone(),
                            graph_url(&["drives", &drive_id, "items", item_id, "children"])?,
                        ));
                        continue;
                    }
                    if !item.contains_key("file") {
                        continue;
                    }
                    let name = required_json_text(item, "name", 8 * 1_024)?;
                    if matches_any(name, &options.skip_patterns)
                        || (!options.include_patterns.is_empty()
                            && !matches_any(name, &options.include_patterns))
                    {
                        continue;
                    }
                    let parent = item
                        .get("parentReference")
                        .and_then(Value::as_object)
                        .and_then(|parent| parent.get("path"))
                        .and_then(Value::as_str)
                        .unwrap_or_default();
                    output.push(json!({
                        "Name": name,
                        "Path": format!("{parent}/{name}"),
                        "Created": optional_json_text(item, "createdDateTime", 8 * 1_024)?,
                        "Modified": optional_json_text(item, "lastModifiedDateTime", 8 * 1_024)?,
                        "Link": optional_json_text(item, "webUrl", 16 * 1_024)?,
                        "id": item_id,
                    }));
                    if output.len() >= options.limit {
                        let result = Value::Array(output);
                        validate_output(&result)?;
                        return Ok(result);
                    }
                }
                let Some(next) = object.get("@odata.nextLink").and_then(Value::as_str) else {
                    break;
                };
                url = parse_next_link(next)?;
            }
        }
        if output.is_empty() {
            return Err(not_found());
        }
        let result = Value::Array(output);
        validate_output(&result)?;
        Ok(result)
    }

    async fn onenote_get_notebooks(
        &self,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError> {
        self.onenote_collection(
            &["notebooks"],
            select,
            "id,displayName,createdDateTime,lastModifiedDateTime,links,isDefault,isShared",
            None,
        )
        .await
    }

    async fn onenote_get_sections(
        &self,
        notebook_id: &str,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError> {
        self.onenote_collection(
            &["notebooks", notebook_id, "sections"],
            select,
            "id,displayName,createdDateTime,lastModifiedDateTime,pagesUrl,isDefault",
            None,
        )
        .await
    }

    async fn onenote_get_pages(
        &self,
        section_id: &str,
        limit: usize,
        select: Option<&[String]>,
    ) -> Result<Value, SharePointClientError> {
        if limit == 0 || limit > MAX_ONENOTE_PAGES {
            return Err(invalid_input());
        }
        self.onenote_collection(
            &["sections", section_id, "pages"],
            select,
            "id,title,createdDateTime,lastModifiedDateTime",
            Some(limit),
        )
        .await
    }

    async fn onenote_get_page_content(
        &self,
        page_id: &str,
    ) -> Result<Value, SharePointClientError> {
        let mut segments = self.onenote_prefix().await?;
        segments.extend(["pages".to_owned(), page_id.to_owned(), "content".to_owned()]);
        let refs = segments.iter().map(String::as_str).collect::<Vec<_>>();
        let response = self.wire.execute(graph_url(&refs)?, "text/html").await?;
        require_success(response.status)?;
        require_html(response.content_type.as_deref())?;
        if response.body.len() > MAX_OUTPUT_BYTES {
            return Err(resource_exhausted());
        }
        String::from_utf8(response.body)
            .map(Value::String)
            .map_err(|_| invalid_response())
    }

    async fn onenote_page_markup(&self, page_id: &str) -> Result<String, SharePointClientError> {
        let mut segments = self.onenote_prefix().await?;
        segments.extend(["pages".to_owned(), page_id.to_owned(), "content".to_owned()]);
        let refs = segments.iter().map(String::as_str).collect::<Vec<_>>();
        let response = self
            .wire
            .send(GraphCall::get(graph_url(&refs)?, "text/html").max_body(MAX_PAGE_MARKUP_BYTES))
            .await?;
        require_success(response.status)?;
        require_html(response.content_type.as_deref())?;
        String::from_utf8(response.body).map_err(|_| invalid_response())
    }

    async fn create_list_item(
        &self,
        list_title: &str,
        fields: &Map<String, Value>,
    ) -> Result<Value, SharePointClientError> {
        self.create_list_item_impl(list_title, fields).await
    }

    async fn upload_file(&self, upload: SharePointUpload) -> Result<Value, SharePointClientError> {
        self.upload_file_impl(upload).await
    }

    async fn download_document(
        &self,
        path: &str,
        max_bytes: usize,
    ) -> Result<SharePointFile, SharePointClientError> {
        self.download_document_impl(path, max_bytes).await
    }

    async fn download_shared_file(
        &self,
        sharing_url: &str,
        readable: &ReadableCheck,
    ) -> Result<SharePointFile, SharePointClientError> {
        self.download_shared_file_impl(sharing_url, readable).await
    }

    async fn onenote_download_resource(
        &self,
        resource_id: &str,
        max_bytes: usize,
    ) -> Result<Vec<u8>, SharePointClientError> {
        self.onenote_download_resource_impl(resource_id, max_bytes)
            .await
    }

    async fn onenote_resource_id(
        &self,
        src: &str,
    ) -> Result<Option<String>, SharePointClientError> {
        let site_id = self.resolve_site_id().await?;
        Ok(super::html::resource_id(src, site_id))
    }

    async fn onenote_resource_url(&self, src: &str) -> Result<String, SharePointClientError> {
        match self.onenote_resource_id(src).await? {
            Some(resource) => Ok(format!(
                "{GRAPH_BASE}sites/{}/onenote/resources/{resource}/content",
                self.resolve_site_id().await?
            )),
            None => Ok(src.to_owned()),
        }
    }

    async fn onenote_create_notebook(
        &self,
        display_name: &str,
    ) -> Result<Value, SharePointClientError> {
        self.onenote_create_notebook_impl(display_name).await
    }

    async fn onenote_create_section(
        &self,
        notebook_id: &str,
        display_name: &str,
    ) -> Result<Value, SharePointClientError> {
        self.onenote_create_section_impl(notebook_id, display_name)
            .await
    }

    async fn onenote_create_page(
        &self,
        section_id: &str,
        html_content: &str,
    ) -> Result<Value, SharePointClientError> {
        self.onenote_create_page_impl(section_id, html_content)
            .await
    }

    async fn onenote_update_page(
        &self,
        page_id: &str,
        patch_commands: &[Value],
    ) -> Result<(), SharePointClientError> {
        self.onenote_update_page_impl(page_id, patch_commands).await
    }

    async fn onenote_delete_page(&self, page_id: &str) -> Result<(), SharePointClientError> {
        self.onenote_delete_page_impl(page_id).await
    }

    fn files(&self) -> &dyn DriveSpace {
        self
    }
}

#[async_trait]
impl DriveSpace for SharePointClient {
    fn wire(&self) -> &GraphWire {
        &self.wire
    }

    fn address_prefix(&self) -> &str {
        &self.config.site_path
    }

    /// A library is named by the last part of its address ("Shared
    /// Documents"), as every other tool of this toolkit takes it, and by its
    /// title ("Documents").
    async fn places(&self) -> Result<Vec<Place>, SharePointClientError> {
        self.list_drives()
            .await?
            .iter()
            .map(|drive| {
                let drive = drive.as_object().ok_or_else(invalid_response)?;
                let title = optional_json_text(drive, "name", 8 * 1_024)?;
                let address =
                    drive_library_path(drive, &self.config.site_hostname, &self.config.site_path)?;
                Ok(Place {
                    drive_id: required_json_text(drive, "id", 4 * 1_024)?.to_owned(),
                    label: address.unwrap_or_else(|| title.to_owned()),
                    title: title.to_owned(),
                })
            })
            .collect()
    }
}

fn drive_folder_children_url(drive_id: &str, folder: &str) -> Result<Url, SharePointClientError> {
    let parts = folder
        .trim_matches('/')
        .split('/')
        .filter(|part| !part.is_empty())
        .collect::<Vec<_>>();
    if parts.is_empty() || parts.contains(&"..") {
        return Err(invalid_input());
    }
    let mut url = Url::parse(GRAPH_BASE).map_err(|_| invalid_configuration())?;
    {
        let mut path = url
            .path_segments_mut()
            .map_err(|()| invalid_configuration())?;
        path.pop_if_empty();
        path.push("drives").push(drive_id).push("root:");
        for (index, part) in parts.iter().enumerate() {
            validate_segment(part)?;
            if index + 1 == parts.len() {
                path.push(&format!("{part}:"));
            } else {
                path.push(part);
            }
        }
        path.push("children");
    }
    Ok(url)
}

fn replace_path_segment(
    url: &mut Url,
    index: usize,
    replacement: &str,
) -> Result<(), SharePointClientError> {
    let mut segments = url
        .path_segments()
        .ok_or_else(invalid_configuration)?
        .map(str::to_owned)
        .collect::<Vec<_>>();
    let segment = segments.get_mut(index).ok_or_else(invalid_configuration)?;
    replacement.clone_into(segment);
    url.set_path("");
    {
        let mut path = url
            .path_segments_mut()
            .map_err(|()| invalid_configuration())?;
        path.pop_if_empty();
        for segment in &segments {
            path.push(segment);
        }
    }
    Ok(())
}

fn normalize_folder_path(value: &str) -> Result<String, SharePointClientError> {
    if value.contains('\\') || value.chars().any(char::is_control) {
        return Err(invalid_input());
    }
    let decoded = percent_decode_str(value)
        .decode_utf8()
        .map_err(|_| invalid_input())?;
    let parts = decoded
        .trim_matches('/')
        .split('/')
        .filter(|part| !part.is_empty())
        .collect::<Vec<_>>();
    if parts.iter().any(|part| matches!(*part, "." | "..")) {
        return Err(invalid_input());
    }
    Ok(parts.join("/"))
}

fn drive_library_path(
    drive: &Map<String, Value>,
    site_hostname: &str,
    site_path: &str,
) -> Result<Option<String>, SharePointClientError> {
    let Some(web_url) = drive.get("webUrl").and_then(Value::as_str) else {
        return Ok(None);
    };
    if web_url.len() > 16 * 1_024 || web_url.contains('\\') {
        return Err(invalid_response());
    }
    let url = Url::parse(web_url).map_err(|_| invalid_response())?;
    if url.scheme() != "https"
        || url.host_str() != Some(site_hostname)
        || url.port().is_some()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err(invalid_response());
    }
    let decoded = percent_decode_str(url.path())
        .decode_utf8()
        .map_err(|_| invalid_response())?;
    let path = decoded.trim_matches('/');
    let relative = strip_path_prefix(path, site_path).ok_or_else(invalid_response)?;
    if relative.is_empty() {
        return Err(invalid_response());
    }
    Ok(Some(relative.to_owned()))
}

fn drive_name_matches(
    drive: &Map<String, Value>,
    library_path: Option<&str>,
    expected: &str,
) -> bool {
    drive
        .get("name")
        .and_then(Value::as_str)
        .is_some_and(|name| name.eq_ignore_ascii_case(expected))
        || library_path
            .and_then(|path| path.rsplit('/').next())
            .is_some_and(|name| name.eq_ignore_ascii_case(expected))
}

fn strip_site_prefix<'a>(path: &'a str, site_path: &str) -> &'a str {
    strip_path_prefix(path, site_path).unwrap_or(path)
}

fn strip_path_prefix<'a>(path: &'a str, prefix: &str) -> Option<&'a str> {
    if prefix.is_empty() {
        return Some(path);
    }
    if path.eq_ignore_ascii_case(prefix) {
        return Some("");
    }
    let boundary = prefix.len().checked_add(1)?;
    path.get(..prefix.len())
        .filter(|candidate| candidate.eq_ignore_ascii_case(prefix))?;
    (path.as_bytes().get(prefix.len()) == Some(&b'/')).then(|| &path[boundary..])
}

pub(in crate::toolkits) fn normalize_patterns(
    values: Option<&[String]>,
) -> Result<Vec<String>, SharePointClientError> {
    let Some(values) = values else {
        return Ok(Vec::new());
    };
    if values.len() > 128 {
        return Err(resource_exhausted());
    }
    let mut output = Vec::new();
    for value in values {
        let value = value.trim();
        if value.is_empty() {
            continue;
        }
        if value.len() > 1_024 || value.contains(['/', '\\']) || value.chars().any(char::is_control)
        {
            return Err(invalid_input());
        }
        let pattern = if value.starts_with('*') {
            if value.starts_with("*.") || value.contains('.') {
                value.to_owned()
            } else {
                format!("*.{}", value.trim_start_matches('*'))
            }
        } else if value.starts_with('.') {
            format!("*{value}")
        } else if value.contains('.') {
            value.to_owned()
        } else {
            format!("*.{value}")
        }
        .to_ascii_lowercase();
        if !output.contains(&pattern) {
            output.push(pattern);
        }
    }
    Ok(output)
}

fn matches_any(filename: &str, patterns: &[String]) -> bool {
    let filename = filename.to_ascii_lowercase();
    patterns
        .iter()
        .any(|pattern| wildcard_match(pattern.as_bytes(), filename.as_bytes()))
}

fn wildcard_match(pattern: &[u8], value: &[u8]) -> bool {
    let (mut pattern_index, mut value_index) = (0usize, 0usize);
    let (mut star_index, mut star_value_index) = (None, 0usize);
    while value_index < value.len() {
        if pattern_index < pattern.len() && pattern[pattern_index] == value[value_index] {
            pattern_index += 1;
            value_index += 1;
        } else if pattern_index < pattern.len() && pattern[pattern_index] == b'*' {
            star_index = Some(pattern_index);
            pattern_index += 1;
            star_value_index = value_index;
        } else if let Some(star) = star_index {
            pattern_index = star + 1;
            star_value_index += 1;
            value_index = star_value_index;
        } else {
            return false;
        }
    }
    pattern[pattern_index..].iter().all(|byte| *byte == b'*')
}

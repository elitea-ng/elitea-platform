use std::sync::Arc;

use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::{Map, Value};

use crate::toolkits::families::ado::client::{AdoClientError, IntoAdk};
use crate::toolkits::families::ado::inline_images::bounded_described;
use crate::toolkits::families::ado::toolset::{
    AdoToolExecutor, AdoToolKind, AdoToolsetError, MAX_IDENTIFIER_BYTES, MAX_TEXT_BYTES,
    Retargeting, build_toolset, invalid_arguments, optional_bool, optional_i64, optional_str,
    optional_string_list, reject_unknown_keys, required_id, required_id_list, required_id_text,
    required_str, schema,
};
use crate::toolkits::families::attachment_host::AttachmentHost;
use crate::toolkits::mcp_error::McpErrorRedaction;
use crate::toolkits::policy::ToolAdmissionPolicy;

use super::attach::{AttachFile, MAX_NAME_BYTES, MAX_PATH_BYTES, MAX_URL_BYTES};
use super::client::{AdoBoardsClient, GetComments, SearchWorkItems};
use super::config::AdoBoardsToolkitConfig;
use super::search::SearchByText;

pub(crate) const TOOLKIT_TYPE: &str = "ado_boards";

const CREATE_WI_FIELD: &str = "JSON of the work item fields to create in Azure DevOps, i.e.\n                    {\n                       \"fields\":{\n                          \"System.Title\":\"Implement Registration Form Validation\",\n                          \"field2\":\"Value 2\",\n                       }\n                    }\n                    ";

/// The `ado_boards` tools this runtime serves. `get_image_by_url` (the run's
/// chat model) and `attach_file_to_work_item` (the artifact store) are served
/// only when the run lends an [`AttachmentHost`]; the index tools need
/// indexing and are absent.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum AdoBoardsToolKind {
    SearchWorkItems,
    CreateWorkItem,
    UpdateWorkItem,
    DeleteWorkItem,
    GetWorkItem,
    LinkWorkItems,
    GetRelationTypes,
    GetComments,
    LinkWorkItemsToWikiPage,
    UnlinkWorkItemsFromWikiPage,
    GetWorkItemTypeFields,
    AttachFileToWorkItem,
    GetImageByUrl,
    ListProjects,
    SearchWorkItemsByText,
}

/// The names of every tool the family serves, from its own enumeration. The
/// tool category drift test (ADR-0080) holds each one declared in the
/// category contract or on its `asks_by_design` list.
#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    AdoBoardsToolKind::served(true)
        .into_iter()
        .map(|kind| AdoToolKind::name(kind).to_owned())
        .collect()
}

impl AdoBoardsToolKind {
    pub(crate) const ALL: [Self; 13] = [
        Self::ListProjects,
        Self::SearchWorkItems,
        Self::SearchWorkItemsByText,
        Self::CreateWorkItem,
        Self::UpdateWorkItem,
        Self::DeleteWorkItem,
        Self::GetWorkItem,
        Self::LinkWorkItems,
        Self::GetRelationTypes,
        Self::GetComments,
        Self::LinkWorkItemsToWikiPage,
        Self::UnlinkWorkItemsFromWikiPage,
        Self::GetWorkItemTypeFields,
    ];

    /// The tools that need the run's artifact store or chat model.
    pub(crate) const WITH_HOST: [Self; 2] = [Self::AttachFileToWorkItem, Self::GetImageByUrl];

    /// The tools served: always [`Self::ALL`], plus [`Self::WITH_HOST`] when
    /// the run lends an [`AttachmentHost`].
    pub(crate) fn served(has_host: bool) -> Vec<Self> {
        let mut kinds = Self::ALL.to_vec();
        if has_host {
            kinds.extend(Self::WITH_HOST);
        }
        kinds
    }
}

impl AdoToolKind for AdoBoardsToolKind {
    fn name(self) -> &'static str {
        match self {
            Self::ListProjects => "list_projects",
            Self::SearchWorkItems => "search_work_items",
            Self::SearchWorkItemsByText => "search_work_items_by_text",
            Self::CreateWorkItem => "create_work_item",
            Self::UpdateWorkItem => "update_work_item",
            Self::DeleteWorkItem => "delete_work_item",
            Self::GetWorkItem => "get_work_item",
            Self::LinkWorkItems => "link_work_items",
            Self::GetRelationTypes => "get_relation_types",
            Self::GetComments => "get_comments",
            Self::LinkWorkItemsToWikiPage => "link_work_items_to_wiki_page",
            Self::UnlinkWorkItemsFromWikiPage => "unlink_work_items_from_wiki_page",
            Self::GetWorkItemTypeFields => "get_work_item_type_fields",
            Self::AttachFileToWorkItem => "attach_file_to_work_item",
            Self::GetImageByUrl => "get_image_by_url",
        }
    }

    fn description(self) -> &'static str {
        match self {
            Self::ListProjects => {
                "List the projects of the organization that the credential reaches. Use it to find the value for the `project` argument of the other tools. Each entry has a `target`, the name to pass; a toolkit with an allowed list shows only the projects on it."
            }
            Self::SearchWorkItems => {
                "Search for work items using a WIQL query and dynamically fetch fields based on the query. Returns id, the work item URL and each requested field (\"N/A\" when absent); without fields: Title, State, AssignedTo, CreatedDate and ChangedDate."
            }
            Self::SearchWorkItemsByText => {
                "Search work items in this project by free text, ranked by relevance. Use for keywords, a phrase or a person's name. For a structured query over fields, dates or links use search_work_items, which takes WIQL. Returns one summary per work item - never the full body - so follow up with get_work_item to read one. Set include_highlights to see which field matched. Pass next_skip back as skip while a response supplies one, stopping after two empty windows in a row. Returns JSON with total_count, returned, skip, truncated, next_skip, results and warnings. Search is served from its own address (almsearch.dev.azure.com for dev.azure.com organizations) and needs at least Basic access and a token with the Work Items (read) scope; on Azure DevOps Server it needs the Search extension."
            }
            Self::CreateWorkItem => {
                "Create a work item in Azure DevOps from work_item_json {\"fields\": {...}} using field reference names. Use get_work_item_type_fields to discover required fields. Creation is not safe to retry after an unknown outcome."
            }
            Self::UpdateWorkItem => {
                "Updates existing work item per defined data: every entry of work_item_json.fields is set on the work item."
            }
            Self::DeleteWorkItem => {
                "Delete a work item from Azure DevOps by ID. The item moves to the recycle bin."
            }
            Self::GetWorkItem => {
                "Get a single work item by ID with all fields, or only the listed fields. expand Relations or All also returns the work item's relations. With parse_attachments and process_images, each attachment image in a text field is described by the run's vision model and the description is set as an image-description attribute on its <img> (at most 20 images and 12 MB per call). Attached documents are not parsed in this runtime."
            }
            Self::LinkWorkItems => {
                "Add the relation to the source work item with an appropriate attributes if any. User may pass attributes like name, etc. link_type must be a relation reference name from get_relation_types."
            }
            Self::GetRelationTypes => {
                "Returns dict of possible relation types per syntax: 'relation name': 'relation reference name'. NOTE: reference name is used for adding links to the work item"
            }
            Self::GetComments => {
                "Get comments for work item by ID, up to limit_total (default: the toolkit limit). With process_images, each attachment image in the comments is described by the run's vision model: an <img> gets an image-description attribute, a markdown image gets an [image-description: ...] line (at most 20 images and 12 MB per call; an image that cannot be described gets an [image unavailable: ...] note)."
            }
            Self::LinkWorkItemsToWikiPage => {
                "Links one or more work items to a specific wiki page using an ArtifactLink."
            }
            Self::UnlinkWorkItemsFromWikiPage => {
                "Unlinks one or more work items from a specific wiki page by removing the ArtifactLink."
            }
            Self::GetWorkItemTypeFields => {
                "Get formatted information about available fields for a specific work item type. This method helps discover which fields are required for work item creation."
            }
            Self::AttachFileToWorkItem => {
                "Attach a file from artifact storage (filepath /{bucket}/{filename}; at most 50 MiB in this runtime) to an Azure DevOps work item: uploads it, then adds an AttachedFile relation, optionally appending an <img>/<a> reference to an HTML field (inline_field, existing content is kept) and/or a work item comment (add_as_comment). Attaching the same file name again adds a second attachment. If the upload works but linking fails the reply says the file is uploaded but NOT linked."
            }
            Self::GetImageByUrl => {
                "Analyze an image attached to an Azure DevOps work item (the src of an <img> in work item fields or comments) with the run's vision model and return what it shows. The image is downloaded by its attachment id through the configured connection (png, jpg, jpeg, gif, webp; at most 5 MB)."
            }
        }
    }

    #[allow(clippy::too_many_lines)] // One schema per SDK tool keeps the catalogue auditable.
    fn schema(self) -> Value {
        match self {
            Self::AttachFileToWorkItem => schema::object(
                &[
                    (
                        "work_item_id",
                        schema::integer("ID of the work item to attach the file to"),
                    ),
                    (
                        "filepath",
                        schema::string(
                            "File path in format /{bucket}/{filename} pointing to the artifact to attach. Any file type is supported (image, PDF, document, etc.). Get this from a file/image generation or upload tool response.",
                        ),
                    ),
                    (
                        "filename",
                        schema::optional_string(
                            "Filename to use for the ADO attachment, e.g. 'diagram.png'. If not provided, uses the original filename from the artifact. Should include file extension.",
                            None,
                        ),
                    ),
                    (
                        "inline_field",
                        schema::optional_string(
                            "Optional HTML-typed work item field reference name (e.g. 'System.Description', 'Microsoft.VSTS.TCM.ReproSteps'). If provided, an <img> tag (for images) or <a> link (for other file types) is appended to that field's current value so the attachment renders inline. Requires the field to accept HTML.",
                            None,
                        ),
                    ),
                    (
                        "add_as_comment",
                        schema::optional_bool(
                            "If True, also add a work item comment containing the inline image/link reference. Default is False.",
                            false,
                        ),
                    ),
                    (
                        "comment",
                        schema::optional_string(
                            "Optional 'comment' attribute stored on the AttachedFile relation itself (a short caption/description of the attachment).",
                            None,
                        ),
                    ),
                ],
                &["work_item_id", "filepath"],
            ),
            Self::GetImageByUrl => schema::object(
                &[
                    (
                        "attachment_url",
                        schema::string(
                            "Full Azure DevOps work item attachment URL, e.g. https://dev.azure.com/{org}/{project}/_apis/wit/attachments/{guid}?fileName=screen.png \u{2014} typically the src of an <img> tag or markdown image found in work item fields or comments. Both dev.azure.com and {org}.visualstudio.com URL forms are accepted.",
                        ),
                    ),
                    (
                        "file_name",
                        schema::optional_string(
                            "File name with extension (e.g. 'screen.png'). Overrides or supplies the fileName query parameter; required when the URL does not contain one.",
                            None,
                        ),
                    ),
                    (
                        "prompt",
                        schema::optional_string(
                            "Custom instruction for the image analysis. Defaults to the standard detailed image description prompt.",
                            None,
                        ),
                    ),
                ],
                &["attachment_url"],
            ),
            Self::SearchWorkItems => schema::object(
                &[
                    (
                        "query",
                        schema::string("WIQL query for searching Azure DevOps work items"),
                    ),
                    (
                        "limit",
                        schema::optional_integer(
                            "Number of items to return. IMPORTANT: Tool returns all items if limit=-1. If parameter is not provided then the value will be taken from tool configuration.",
                        ),
                    ),
                    (
                        "fields",
                        schema::optional_string_array("Comma-separated list of requested fields"),
                    ),
                ],
                &["query"],
            ),
            Self::SearchWorkItemsByText => schema::object(
                &[
                    (
                        "query",
                        schema::string(
                            "Free text to search for: keywords, a quoted phrase, or a person's name. Matches work item title, description, acceptance criteria, tags, history and comments. This is not WIQL - do not pass a SELECT statement.",
                        ),
                    ),
                    (
                        "work_item_type",
                        schema::optional_string_array(
                            "Restrict to these work item types, exactly as named in Azure DevOps, e.g. ['Bug', 'User Story'].",
                        ),
                    ),
                    (
                        "state",
                        schema::optional_string_array(
                            "Restrict to these states, exactly as named in Azure DevOps, e.g. ['New', 'Active'].",
                        ),
                    ),
                    (
                        "assigned_to",
                        schema::optional_string_array(
                            "Restrict to these assignees, in the display-name-and-email form Azure DevOps stores, e.g. ['John Doe <jodoe@contoso.com>'].",
                        ),
                    ),
                    (
                        "area_path",
                        schema::optional_string_array(
                            "Restrict to these area paths, e.g. ['MyProject\\Backend'].",
                        ),
                    ),
                    (
                        "top",
                        serde_json::json!({
                            "type":["integer","null"],
                            "default":5,
                            "minimum":1,
                            "maximum":50,
                            "description":"Number of work items to return. Defaults to 5; maximum 50. Matched-field highlights are only attached to the first 5 results, so refine the query rather than raising this."
                        }),
                    ),
                    (
                        "skip",
                        serde_json::json!({
                            "type":["integer","null"],
                            "default":0,
                            "minimum":0,
                            "maximum":1000,
                            "description":"Number of results to skip for paging. Maximum 1000. Pass back the next_skip value of a previous response whenever that response supplied one, including when it returned no results - but stop and refine the query once a second window in a row comes back empty, which means the token cannot read these matches."
                        }),
                    ),
                    (
                        "include_highlights",
                        schema::optional_bool(
                            "Return the matched field snippets that explain why each work item matched. Off by default, so a result set is titles and metadata only. Set true whenever relevance matters - free text also matches description, acceptance criteria, tags, history and comments, so a title alone often does not show why an item was returned.",
                            false,
                        ),
                    ),
                ],
                &["query"],
            ),
            Self::CreateWorkItem => schema::object(
                &[
                    ("work_item_json", schema::string(CREATE_WI_FIELD)),
                    (
                        "wi_type",
                        schema::optional_string(
                            "Work item type, e.g. 'Task', 'Issue' or  'EPIC'",
                            Some("Task"),
                        ),
                    ),
                ],
                &["work_item_json"],
            ),
            Self::UpdateWorkItem => schema::object(
                &[
                    (
                        "id",
                        schema::string("ID of work item required to be updated"),
                    ),
                    ("work_item_json", schema::string(CREATE_WI_FIELD)),
                ],
                &["id", "work_item_json"],
            ),
            Self::DeleteWorkItem => schema::object(
                &[("id", schema::integer("ID of work item to be deleted"))],
                &["id"],
            ),
            Self::GetWorkItem => schema::object(
                &[
                    ("id", schema::integer("The work item id")),
                    (
                        "fields",
                        schema::optional_string_array("Comma-separated list of requested fields"),
                    ),
                    (
                        "as_of",
                        schema::optional_string("AsOf UTC date time string", None),
                    ),
                    (
                        "expand",
                        schema::optional_string(
                            "The expand parameters for work item attributes. Possible options are { None, Relations, Fields, Links, All }.",
                            None,
                        ),
                    ),
                    (
                        "parse_attachments",
                        schema::optional_bool(
                            "Value that defines is attachment should be parsed.",
                            false,
                        ),
                    ),
                    (
                        "image_description_prompt",
                        schema::optional_string("Prompt which is used for image description", None),
                    ),
                    (
                        "process_images",
                        schema::optional_bool(
                            "Whether to process images in work item fields and attachments. Set to False to skip image description processing and return raw content.",
                            true,
                        ),
                    ),
                ],
                &["id"],
            ),
            Self::LinkWorkItems => schema::object(
                &[
                    (
                        "source_id",
                        schema::integer("ID of the work item you plan to add link to"),
                    ),
                    (
                        "target_id",
                        schema::integer("ID of the work item linked to source one"),
                    ),
                    (
                        "link_type",
                        schema::string("Link type: System.LinkTypes.Dependency-forward, etc."),
                    ),
                    (
                        "attributes",
                        serde_json::json!({
                            "type":["object","null"],
                            "default":null,
                            "description":"Dict with attributes used for work items linking. Example: `comment`, etc. and syntax 'comment': 'Some linking comment'"
                        }),
                    ),
                ],
                &["source_id", "target_id", "link_type"],
            ),
            Self::ListProjects | Self::GetRelationTypes => schema::object(&[], &[]),
            Self::GetComments => schema::object(
                &[
                    ("work_item_id", schema::integer("The work item id")),
                    (
                        "limit_total",
                        schema::optional_integer("Max number of total comments to return"),
                    ),
                    (
                        "include_deleted",
                        schema::optional_bool(
                            "Specify if the deleted comments should be retrieved",
                            false,
                        ),
                    ),
                    (
                        "expand",
                        schema::optional_string(
                            "The expand parameters for comments. Possible options are { all, none, reactions, renderedText, renderedTextOnly }.",
                            Some("none"),
                        ),
                    ),
                    (
                        "order",
                        schema::optional_string(
                            "Order in which the comments should be returned. Possible options are { asc, desc }",
                            None,
                        ),
                    ),
                    (
                        "process_images",
                        schema::optional_bool(
                            "Whether to fetch and analyze images embedded in comment text. When True, each embedded ADO attachment image is described by the configured LLM and the description is inserted next to the image reference in the returned comment content.",
                            false,
                        ),
                    ),
                    (
                        "image_description_prompt",
                        schema::optional_string("Prompt which is used for image description", None),
                    ),
                ],
                &["work_item_id"],
            ),
            Self::LinkWorkItemsToWikiPage | Self::UnlinkWorkItemsFromWikiPage => {
                let verb = if self == Self::LinkWorkItemsToWikiPage {
                    "List of work item IDs to link to the wiki page"
                } else {
                    "List of work item IDs to unlink from the wiki page"
                };
                schema::object(
                    &[
                        ("work_item_ids", schema::integer_array(verb)),
                        ("wiki_identified", schema::string("Wiki ID or wiki name")),
                        (
                            "page_name",
                            schema::string("Wiki page path, for example /TargetPage"),
                        ),
                    ],
                    &["work_item_ids", "wiki_identified", "page_name"],
                )
            }
            Self::GetWorkItemTypeFields => schema::object(
                &[
                    (
                        "work_item_type",
                        schema::optional_string(
                            "Work item type to get fields for (e.g., 'Task', 'Bug', 'Test Case', 'Epic'). Default is 'Task'.",
                            Some("Task"),
                        ),
                    ),
                    (
                        "force_refresh",
                        schema::optional_bool(
                            "If True, reload field definitions from Azure DevOps. Use this if project configuration has changed.",
                            false,
                        ),
                    ),
                ],
                &[],
            ),
        }
    }

    fn is_read_only(self) -> bool {
        matches!(
            self,
            Self::GetImageByUrl
                | Self::ListProjects
                | Self::SearchWorkItems
                | Self::SearchWorkItemsByText
                | Self::GetWorkItem
                | Self::GetRelationTypes
                | Self::GetComments
                | Self::GetWorkItemTypeFields
        )
    }

    fn takes_project(self) -> bool {
        self != Self::ListProjects
    }
}

/// Build the served `ado_boards` tools.
pub(crate) fn build_ado_boards_toolset(
    toolkit_name: &str,
    config: AdoBoardsToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<AttachmentHost>,
) -> Result<BasicToolset, AdoToolsetError> {
    let selected = config.selected_tools().to_vec();
    if attachments.is_none() {
        tracing::warn!(
            event = "ado_boards_tools_unserved",
            tools = ?AdoBoardsToolKind::WITH_HOST.map(AdoToolKind::name),
            reason = "this run lends no artifact authority",
            "Azure DevOps tools that need the artifact store or chat model are left out"
        );
    }
    let scope = config.scope();
    let (config, images) = config.into_parts();
    let client = Arc::new(
        AdoBoardsClient::new(config)?
            .with_image_defaults(images)
            .with_scope(scope)
            .with_attachments(attachments),
    );
    build_with_client(toolkit_name, &selected, policy, client)
}

pub(in crate::toolkits) fn build_with_client(
    toolkit_name: &str,
    selected: &[Box<str>],
    policy: &Arc<ToolAdmissionPolicy>,
    client: Arc<AdoBoardsClient>,
) -> Result<BasicToolset, AdoToolsetError> {
    let served = AdoBoardsToolKind::served(client.attachments.is_some());
    let executor: Arc<dyn AdoToolExecutor<AdoBoardsToolKind>> =
        Arc::new(Retargeting::<AdoBoardsToolKind, _>::new(client));
    build_toolset(
        toolkit_name,
        TOOLKIT_TYPE,
        &served,
        selected,
        policy,
        &executor,
        "",
    )
}

#[async_trait]
impl AdoToolExecutor<AdoBoardsToolKind> for AdoBoardsClient {
    async fn execute(
        &self,
        kind: AdoBoardsToolKind,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        dispatch(self, kind, arguments)
            .await?
            .map_err(AdoClientError::into_adk)
    }

    fn redaction(&self) -> McpErrorRedaction {
        McpErrorRedaction::new([self.credential()], "")
    }
}

#[allow(clippy::too_many_lines)] // One source-ordered argument ledger per tool.
async fn dispatch(
    client: &AdoBoardsClient,
    kind: AdoBoardsToolKind,
    arguments: &Map<String, Value>,
) -> adk_core::Result<Result<Value, AdoClientError>> {
    Ok(match kind {
        AdoBoardsToolKind::ListProjects => {
            reject_unknown_keys(arguments, &[])?;
            client.list_projects().await
        }
        AdoBoardsToolKind::AttachFileToWorkItem => {
            reject_unknown_keys(
                arguments,
                &[
                    "work_item_id",
                    "filepath",
                    "filename",
                    "inline_field",
                    "add_as_comment",
                    "comment",
                ],
            )?;
            let work_item_id = required_id(arguments, "work_item_id")?;
            client.require_work_items(&[work_item_id]).await?;
            client
                .attach_file_to_work_item(AttachFile {
                    work_item_id,
                    filepath: required_str(arguments, "filepath", MAX_PATH_BYTES)?,
                    filename: optional_str(arguments, "filename", MAX_NAME_BYTES)?,
                    inline_field: optional_str(arguments, "inline_field", MAX_IDENTIFIER_BYTES)?,
                    add_as_comment: optional_bool(arguments, "add_as_comment", false)?,
                    comment: optional_str(arguments, "comment", MAX_TEXT_BYTES)?,
                })
                .await
        }
        AdoBoardsToolKind::GetImageByUrl => {
            reject_unknown_keys(arguments, &["attachment_url", "file_name", "prompt"])?;
            client
                .get_image_by_url(
                    required_str(arguments, "attachment_url", MAX_URL_BYTES)?,
                    optional_str(arguments, "file_name", MAX_NAME_BYTES)?,
                    optional_str(arguments, "prompt", MAX_TEXT_BYTES)?,
                )
                .await
        }
        AdoBoardsToolKind::SearchWorkItems => {
            reject_unknown_keys(arguments, &["query", "limit", "fields"])?;
            client
                .search_work_items(SearchWorkItems {
                    query: required_str(arguments, "query", MAX_TEXT_BYTES)?,
                    limit: optional_i64(arguments, "limit")?,
                    fields: optional_string_list(arguments, "fields")?,
                })
                .await
        }
        AdoBoardsToolKind::SearchWorkItemsByText => {
            reject_unknown_keys(
                arguments,
                &[
                    "query",
                    "work_item_type",
                    "state",
                    "assigned_to",
                    "area_path",
                    "top",
                    "skip",
                    "include_highlights",
                ],
            )?;
            client
                .search_work_items_by_text(&SearchByText {
                    query: required_str(arguments, "query", MAX_TEXT_BYTES)?,
                    work_item_type: optional_string_list(arguments, "work_item_type")?,
                    state: optional_string_list(arguments, "state")?,
                    assigned_to: optional_string_list(arguments, "assigned_to")?,
                    area_path: optional_string_list(arguments, "area_path")?,
                    top: optional_i64(arguments, "top")?,
                    skip: optional_i64(arguments, "skip")?,
                    include_highlights: optional_bool(arguments, "include_highlights", false)?,
                })
                .await
        }
        AdoBoardsToolKind::CreateWorkItem => {
            reject_unknown_keys(arguments, &["work_item_json", "wi_type"])?;
            let work_item_type =
                optional_str(arguments, "wi_type", MAX_IDENTIFIER_BYTES)?.unwrap_or("Task");
            if work_item_type.trim().is_empty() {
                return Err(invalid_arguments());
            }
            let document = required_str(arguments, "work_item_json", MAX_TEXT_BYTES)?;
            client.require_fields(document)?;
            client.create_work_item(document, work_item_type).await
        }
        AdoBoardsToolKind::UpdateWorkItem => {
            reject_unknown_keys(arguments, &["id", "work_item_json"])?;
            let document = required_str(arguments, "work_item_json", MAX_TEXT_BYTES)?;
            client.require_fields(document)?;
            let id = required_id_text(arguments, "id")?;
            if let Ok(numeric) = id.trim().parse::<u64>() {
                client.require_work_items(&[numeric]).await?;
            }
            client.update_work_item(&id, document).await
        }
        AdoBoardsToolKind::DeleteWorkItem => {
            reject_unknown_keys(arguments, &["id"])?;
            let id = required_id(arguments, "id")?;
            client.require_work_items(&[id]).await?;
            client.delete_work_item(id).await
        }
        AdoBoardsToolKind::GetWorkItem => {
            reject_unknown_keys(
                arguments,
                &[
                    "id",
                    "fields",
                    "as_of",
                    "expand",
                    "parse_attachments",
                    "image_description_prompt",
                    "process_images",
                ],
            )?;
            // The SDK describes the field pictures only with parse_attachments
            // and process_images both on (the call, else the toolkit, else
            // true). Attached documents are not parsed here.
            let parse_attachments = optional_bool(arguments, "parse_attachments", false)?;
            let process_images = client.images.process_images(arguments, true)?;
            let prompt = client.images.image_description_prompt(arguments)?;
            let fields = optional_string_list(arguments, "fields")?;
            let id = required_id(arguments, "id")?;
            client.require_work_items(&[id]).await?;
            let item = client
                .get_work_item(
                    id,
                    fields.as_deref(),
                    optional_str(arguments, "as_of", MAX_IDENTIFIER_BYTES)?,
                    optional_str(arguments, "expand", MAX_IDENTIFIER_BYTES)?,
                )
                .await;
            match item {
                Ok(Value::Object(mut item)) if parse_attachments && process_images => {
                    let plain = Value::Object(item.clone());
                    client.describe_work_item_images(&mut item, prompt).await;
                    bounded_described(plain, Value::Object(item))
                }
                other => other,
            }
        }
        AdoBoardsToolKind::LinkWorkItems => {
            reject_unknown_keys(
                arguments,
                &["source_id", "target_id", "link_type", "attributes"],
            )?;
            let attributes = match arguments.get("attributes") {
                None => None,
                Some(Value::Object(attributes)) => Some(attributes),
                Some(_) => return Err(invalid_arguments()),
            };
            let source = required_id(arguments, "source_id")?;
            let target = required_id(arguments, "target_id")?;
            // Both ends: a link reads and changes the work item of each.
            client.require_work_items(&[source, target]).await?;
            client
                .link_work_items(
                    source,
                    target,
                    required_str(arguments, "link_type", MAX_IDENTIFIER_BYTES)?,
                    attributes,
                )
                .await
        }
        AdoBoardsToolKind::GetRelationTypes => {
            reject_unknown_keys(arguments, &[])?;
            client.relation_types().await.map(|types| {
                Value::Object(
                    types
                        .into_iter()
                        .map(|(name, reference)| (name, Value::String(reference)))
                        .collect(),
                )
            })
        }
        AdoBoardsToolKind::GetComments => {
            reject_unknown_keys(
                arguments,
                &[
                    "work_item_id",
                    "limit_total",
                    "include_deleted",
                    "expand",
                    "order",
                    "process_images",
                    "image_description_prompt",
                ],
            )?;
            let image_description_prompt = client.images.image_description_prompt(arguments)?;
            let work_item_id = required_id(arguments, "work_item_id")?;
            client.require_work_items(&[work_item_id]).await?;
            client
                .get_comments(GetComments {
                    work_item_id,
                    limit_total: optional_i64(arguments, "limit_total")?,
                    include_deleted: optional_bool(arguments, "include_deleted", false)?,
                    expand: Some(
                        optional_str(arguments, "expand", MAX_IDENTIFIER_BYTES)?.unwrap_or("none"),
                    ),
                    order: optional_str(arguments, "order", MAX_IDENTIFIER_BYTES)?,
                    // The call's argument, else the instance setting (#985).
                    process_images: client.images.process_images(arguments, false)?,
                    image_description_prompt,
                })
                .await
        }
        AdoBoardsToolKind::LinkWorkItemsToWikiPage
        | AdoBoardsToolKind::UnlinkWorkItemsFromWikiPage => {
            reject_unknown_keys(
                arguments,
                &["work_item_ids", "wiki_identified", "page_name"],
            )?;
            let ids = required_id_list(arguments, "work_item_ids")?;
            let wiki = required_str(arguments, "wiki_identified", MAX_IDENTIFIER_BYTES)?;
            let page = required_str(arguments, "page_name", MAX_IDENTIFIER_BYTES)?;
            if wiki.is_empty() {
                return Err(invalid_arguments());
            }
            // Every work item is judged before any is linked or unlinked.
            client.require_work_items(&ids).await?;
            if kind == AdoBoardsToolKind::LinkWorkItemsToWikiPage {
                client.link_work_items_to_wiki_page(&ids, wiki, page).await
            } else {
                client
                    .unlink_work_items_from_wiki_page(&ids, wiki, page)
                    .await
            }
        }
        AdoBoardsToolKind::GetWorkItemTypeFields => {
            reject_unknown_keys(arguments, &["work_item_type", "force_refresh"])?;
            let work_item_type =
                optional_str(arguments, "work_item_type", MAX_IDENTIFIER_BYTES)?.unwrap_or("Task");
            if work_item_type.trim().is_empty() {
                return Err(invalid_arguments());
            }
            client
                .get_work_item_type_fields(
                    work_item_type,
                    optional_bool(arguments, "force_refresh", false)?,
                )
                .await
        }
    })
}

/// Every tool this family serves, with whether it needs the run's file store
/// (`materialize::omitted_selection` reads it for the run's notice).
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    AdoBoardsToolKind::ALL
        .iter()
        .map(|kind| (kind.name(), false))
        .chain(
            AdoBoardsToolKind::WITH_HOST
                .iter()
                .map(|kind| (kind.name(), true)),
        )
        .collect()
}

/// The argument schema of `list_projects` (#4594), this family's own tool:
/// what the model is given, and what the toolkit editor lists.
#[cfg(all(test, feature = "toolkit-office"))]
pub(in crate::toolkits) fn list_projects_schema() -> Value {
    AdoBoardsToolKind::ListProjects.schema()
}

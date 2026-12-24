use std::sync::Arc;

use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::{Map, Value, json};

use crate::toolkits::families::ado::client::{AdoClientError, IntoAdk};
use crate::toolkits::families::ado::inline_images::bounded_described;
use crate::toolkits::families::ado::toolset::{
    AdoToolExecutor, AdoToolKind, AdoToolsetError, MAX_IDENTIFIER_BYTES, MAX_TEXT_BYTES,
    Retargeting, build_toolset, invalid_arguments, optional_bool, optional_id, optional_str,
    reject_unknown_keys, required_id, required_str, schema,
};
use crate::toolkits::families::attachment_host::AttachmentHost;
use crate::toolkits::mcp_error::McpErrorRedaction;
use crate::toolkits::policy::ToolAdmissionPolicy;

use super::client::{AdoWikiClient, GetWikiPage, ModifyWikiPage, PageAddress, RenameWikiPage};
use super::config::AdoWikiToolkitConfig;
use super::images::describe_result;

pub(crate) const TOOLKIT_TYPE: &str = "ado_wiki";

const WIKI_IDENTIFIED: &str = "Wiki ID or wiki name. If not provided, uses the default wiki identifier from toolkit configuration.";
const RECURSION_LEVELS: [&str; 4] = ["none", "oneLevel", "oneLevelPlusNestedEmptyFolders", "full"];

/// Every non-index `ado_wiki` tool.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum AdoWikiToolKind {
    GetWiki,
    GetWikiPage,
    GetWikiPageByPath,
    GetWikiPageById,
    DeletePageByPath,
    DeletePageById,
    ModifyWikiPage,
    RenameWikiPage,
    ListProjects,
}

impl AdoWikiToolKind {
    pub(crate) const ALL: [Self; 9] = [
        Self::ListProjects,
        Self::GetWiki,
        Self::GetWikiPage,
        Self::GetWikiPageByPath,
        Self::GetWikiPageById,
        Self::DeletePageByPath,
        Self::DeletePageById,
        Self::ModifyWikiPage,
        Self::RenameWikiPage,
    ];
}

fn wiki() -> Value {
    schema::optional_string(WIKI_IDENTIFIED, None)
}

fn image_prompt() -> Value {
    schema::optional_string("Prompt which is used for image description", None)
}

fn process_images() -> Value {
    schema::optional_bool(
        "Whether to process images in page content. Set to False to get raw content without image description processing.",
        true,
    )
}

fn version_type() -> Value {
    schema::optional_string(
        "Version type (branch, tag, or commit). Determines how Id is interpreted",
        Some("branch"),
    )
}

impl AdoToolKind for AdoWikiToolKind {
    fn name(self) -> &'static str {
        match self {
            Self::ListProjects => "list_projects",
            Self::GetWiki => "get_wiki",
            Self::GetWikiPage => "get_wiki_page",
            Self::GetWikiPageByPath => "get_wiki_page_by_path",
            Self::GetWikiPageById => "get_wiki_page_by_id",
            Self::DeletePageByPath => "delete_page_by_path",
            Self::DeletePageById => "delete_page_by_id",
            Self::ModifyWikiPage => "modify_wiki_page",
            Self::RenameWikiPage => "rename_wiki_page",
        }
    }

    fn description(self) -> &'static str {
        match self {
            Self::ListProjects => {
                "List the projects of the organization that the credential reaches. Use it to find the value for the `project` argument of the other tools. Each entry has a `target`, the name to pass; a toolkit with an allowed list shows only the projects on it."
            }
            Self::GetWiki => "Extract ADO wiki information.",
            Self::GetWikiPage => {
                "Get wiki page metadata and optionally content. Retrieves eTag, id, path, git_item_path, remote_url, url, sub_pages, order, is_parent_page and is_non_conformant, by page_id (takes precedence) or page_path. recursion_level controls sub-page depth: none, oneLevel (default), oneLevelPlusNestedEmptyFolders or full. With include_content and process_images, each wiki attachment image in the content is described by the run's vision model and the description replaces the image URL (at most 20 images and 12 MB per call)."
            }
            Self::GetWikiPageByPath | Self::GetWikiPageById => {
                "Extract ADO wiki page content. With process_images (default on), each wiki attachment image is described by the run's vision model and the description replaces the image URL (at most 20 images and 12 MB per call); a non-image attachment link is left as it is."
            }
            Self::DeletePageByPath => "Delete ADO wiki page by path.",
            Self::DeletePageById => "Delete ADO wiki page by ID.",
            Self::ModifyWikiPage => {
                "Create or Update ADO wiki page content. Creates the wiki when it does not exist and the page when the path is new."
            }
            Self::RenameWikiPage => {
                "Rename page: move old_page_name (e.g. '/old_page_name') to new_page_name (e.g. '/new_page_name') at the given branch, tag or commit version."
            }
        }
    }

    #[allow(clippy::too_many_lines)] // One schema per SDK tool keeps the catalogue auditable.
    fn schema(self) -> Value {
        match self {
            Self::ListProjects => schema::object(&[], &[]),
            Self::GetWiki => schema::object(&[("wiki_identified", wiki())], &[]),
            Self::GetWikiPage => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    (
                        "page_path",
                        schema::optional_string("Wiki page path (e.g., '/MB_Heading/MB_2')", None),
                    ),
                    ("page_id", schema::optional_integer("Wiki page ID")),
                    (
                        "include_content",
                        schema::optional_bool(
                            "Whether to include page content in the response.",
                            false,
                        ),
                    ),
                    ("image_description_prompt", image_prompt()),
                    ("process_images", process_images()),
                    (
                        "recursion_level",
                        json!({
                            "type":["string","null"],
                            "enum":["none","oneLevel","oneLevelPlusNestedEmptyFolders","full",null],
                            "default":"oneLevel",
                            "description":"Controls how many levels of sub-pages are retrieved along with the main page. Options: 'none' (No subpages retrieved - only the requested page metadata), 'oneLevel' (Direct children only - immediate sub-pages) [default], 'oneLevelPlusNestedEmptyFolders' (Direct children plus recursive chains of nested child folders that only contain a single folder), 'full' (All descendants - entire page hierarchy)."
                        }),
                    ),
                ],
                &[],
            ),
            Self::GetWikiPageByPath => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    ("page_name", schema::string("Wiki page path")),
                    ("image_description_prompt", image_prompt()),
                    ("process_images", process_images()),
                ],
                &["page_name"],
            ),
            Self::GetWikiPageById => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    ("page_id", schema::integer("Wiki page ID")),
                    ("image_description_prompt", image_prompt()),
                    ("process_images", process_images()),
                ],
                &["page_id"],
            ),
            Self::DeletePageByPath => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    ("page_name", schema::string("Wiki page path")),
                ],
                &["page_name"],
            ),
            Self::DeletePageById => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    ("page_id", schema::integer("Wiki page ID")),
                ],
                &["page_id"],
            ),
            Self::ModifyWikiPage => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    ("page_name", schema::string("Wiki page name")),
                    ("page_content", schema::string("Wiki page content")),
                    (
                        "version_identifier",
                        schema::string(
                            "Version string identifier (name of tag/branch, SHA1 of commit). Usually for wiki the branch is 'wikiMaster'",
                        ),
                    ),
                    ("version_type", version_type()),
                    (
                        "expanded",
                        schema::optional_bool(
                            "Whether to return the full page object or just its simplified version.",
                            false,
                        ),
                    ),
                ],
                &["page_name", "page_content", "version_identifier"],
            ),
            Self::RenameWikiPage => schema::object(
                &[
                    ("wiki_identified", wiki()),
                    (
                        "old_page_name",
                        schema::string("Old Wiki page name to be renamed, e.g. /TestPageName"),
                    ),
                    (
                        "new_page_name",
                        schema::string("New Wiki page name, e.g. /RenamedName"),
                    ),
                    (
                        "version_identifier",
                        schema::string(
                            "Version string identifier (name of tag/branch, SHA1 of commit)",
                        ),
                    ),
                    ("version_type", version_type()),
                ],
                &["old_page_name", "new_page_name", "version_identifier"],
            ),
        }
    }

    fn is_read_only(self) -> bool {
        matches!(
            self,
            Self::ListProjects
                | Self::GetWiki
                | Self::GetWikiPage
                | Self::GetWikiPageByPath
                | Self::GetWikiPageById
        )
    }

    fn takes_project(self) -> bool {
        self != Self::ListProjects
    }
}

/// Build the served `ado_wiki` tools.
pub(crate) fn build_ado_wiki_toolset(
    toolkit_name: &str,
    config: AdoWikiToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<AttachmentHost>,
) -> Result<BasicToolset, AdoToolsetError> {
    let selected = config.selected_tools().to_vec();
    let (config, images) = config.into_parts();
    let client = Arc::new(
        AdoWikiClient::new(config)?
            .with_image_defaults(images)
            .with_attachments(attachments),
    );
    build_with_client(toolkit_name, &selected, policy, client)
}

pub(in crate::toolkits) fn build_with_client(
    toolkit_name: &str,
    selected: &[Box<str>],
    policy: &Arc<ToolAdmissionPolicy>,
    client: Arc<AdoWikiClient>,
) -> Result<BasicToolset, AdoToolsetError> {
    let suffix = client
        .default_wiki()
        .map(|wiki| format!("\nDefault wiki: {wiki}"))
        .unwrap_or_default();
    let executor: Arc<dyn AdoToolExecutor<AdoWikiToolKind>> =
        Arc::new(Retargeting::<AdoWikiToolKind, _>::new(client));
    build_toolset(
        toolkit_name,
        TOOLKIT_TYPE,
        &AdoWikiToolKind::ALL,
        selected,
        policy,
        &executor,
        &suffix,
    )
}

#[async_trait]
impl AdoToolExecutor<AdoWikiToolKind> for AdoWikiClient {
    async fn execute(
        &self,
        kind: AdoWikiToolKind,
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

fn path_argument<'a>(arguments: &'a Map<String, Value>, key: &str) -> adk_core::Result<&'a str> {
    let path = required_str(arguments, key, MAX_IDENTIFIER_BYTES)?;
    if path.is_empty() {
        return Err(invalid_arguments());
    }
    Ok(path)
}

/// A page read's result with its pictures described when `process_images`
/// is on (images.rs), bounded again because descriptions add text. A
/// page that fits without its descriptions is returned without them, with
/// a note, when they make it too large.
async fn described(
    client: &AdoWikiClient,
    wiki: Option<&str>,
    page: Result<Value, AdoClientError>,
    process_images: bool,
    prompt: Option<&str>,
) -> Result<Value, AdoClientError> {
    match page {
        Ok(value) if process_images => {
            let plain = value.clone();
            bounded_described(plain, describe_result(client, wiki, value, prompt).await)
        }
        other => other,
    }
}

#[allow(clippy::too_many_lines)] // One source-ordered argument ledger per tool.
async fn dispatch(
    client: &AdoWikiClient,
    kind: AdoWikiToolKind,
    arguments: &Map<String, Value>,
) -> adk_core::Result<Result<Value, AdoClientError>> {
    let wiki = optional_str(arguments, "wiki_identified", MAX_IDENTIFIER_BYTES)?;
    Ok(match kind {
        AdoWikiToolKind::ListProjects => {
            reject_unknown_keys(arguments, &[])?;
            client.list_projects().await
        }
        AdoWikiToolKind::GetWiki => {
            reject_unknown_keys(arguments, &["wiki_identified"])?;
            client.get_wiki(wiki).await
        }
        AdoWikiToolKind::GetWikiPage => {
            reject_unknown_keys(
                arguments,
                &[
                    "wiki_identified",
                    "page_path",
                    "page_id",
                    "include_content",
                    "image_description_prompt",
                    "process_images",
                    "recursion_level",
                ],
            )?;
            let prompt = client.images.image_description_prompt(arguments)?;
            let process_images = client.images.process_images(arguments, true)?;
            let recursion_level = optional_str(arguments, "recursion_level", MAX_IDENTIFIER_BYTES)?
                .unwrap_or("oneLevel");
            if !RECURSION_LEVELS.contains(&recursion_level) {
                return Err(invalid_arguments());
            }
            // `if page_id:` takes precedence; zero and "" are falsy.
            let page_id = match arguments.get("page_id") {
                Some(Value::Number(number)) if number.as_i64() == Some(0) => None,
                _ => optional_id(arguments, "page_id")?,
            };
            let page_path = optional_str(arguments, "page_path", MAX_IDENTIFIER_BYTES)?
                .filter(|path| !path.is_empty());
            let address = page_id
                .map(PageAddress::Id)
                .or_else(|| page_path.map(PageAddress::Path));
            let include_content = optional_bool(arguments, "include_content", false)?;
            let page = client
                .get_wiki_page(GetWikiPage {
                    wiki_identified: wiki,
                    address,
                    include_content,
                    recursion_level,
                })
                .await;
            described(
                client,
                wiki,
                page,
                include_content && process_images,
                prompt,
            )
            .await
        }
        AdoWikiToolKind::GetWikiPageByPath => {
            reject_unknown_keys(
                arguments,
                &[
                    "wiki_identified",
                    "page_name",
                    "image_description_prompt",
                    "process_images",
                ],
            )?;
            let prompt = client.images.image_description_prompt(arguments)?;
            let process_images = client.images.process_images(arguments, true)?;
            let page = client
                .page_content(
                    wiki,
                    PageAddress::Path(path_argument(arguments, "page_name")?),
                )
                .await;
            described(client, wiki, page, process_images, prompt).await
        }
        AdoWikiToolKind::GetWikiPageById => {
            reject_unknown_keys(
                arguments,
                &[
                    "wiki_identified",
                    "page_id",
                    "image_description_prompt",
                    "process_images",
                ],
            )?;
            let prompt = client.images.image_description_prompt(arguments)?;
            let process_images = client.images.process_images(arguments, true)?;
            let page = client
                .page_content(wiki, PageAddress::Id(required_id(arguments, "page_id")?))
                .await;
            described(client, wiki, page, process_images, prompt).await
        }
        AdoWikiToolKind::DeletePageByPath => {
            reject_unknown_keys(arguments, &["wiki_identified", "page_name"])?;
            client
                .delete_page(
                    wiki,
                    PageAddress::Path(path_argument(arguments, "page_name")?),
                )
                .await
        }
        AdoWikiToolKind::DeletePageById => {
            reject_unknown_keys(arguments, &["wiki_identified", "page_id"])?;
            client
                .delete_page(wiki, PageAddress::Id(required_id(arguments, "page_id")?))
                .await
        }
        AdoWikiToolKind::ModifyWikiPage => {
            reject_unknown_keys(
                arguments,
                &[
                    "wiki_identified",
                    "page_name",
                    "page_content",
                    "version_identifier",
                    "version_type",
                    "expanded",
                ],
            )?;
            client
                .modify_wiki_page(ModifyWikiPage {
                    wiki_identified: wiki,
                    page_name: path_argument(arguments, "page_name")?,
                    page_content: required_str(arguments, "page_content", MAX_TEXT_BYTES)?,
                    version_identifier: required_str(
                        arguments,
                        "version_identifier",
                        MAX_IDENTIFIER_BYTES,
                    )?,
                    version_type: optional_str(arguments, "version_type", MAX_IDENTIFIER_BYTES)?
                        .unwrap_or("branch"),
                    expanded: optional_bool(arguments, "expanded", false)?,
                })
                .await
        }
        AdoWikiToolKind::RenameWikiPage => {
            reject_unknown_keys(
                arguments,
                &[
                    "wiki_identified",
                    "old_page_name",
                    "new_page_name",
                    "version_identifier",
                    "version_type",
                ],
            )?;
            client
                .rename_wiki_page(RenameWikiPage {
                    wiki_identified: wiki,
                    old_page_name: path_argument(arguments, "old_page_name")?,
                    new_page_name: path_argument(arguments, "new_page_name")?,
                    version_identifier: required_str(
                        arguments,
                        "version_identifier",
                        MAX_IDENTIFIER_BYTES,
                    )?,
                    version_type: optional_str(arguments, "version_type", MAX_IDENTIFIER_BYTES)?
                        .unwrap_or("branch"),
                })
                .await
        }
    })
}

/// Every tool this family serves, with whether it needs the run's file store
/// (`materialize::omitted_selection` reads it for the run's notice).
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    AdoWikiToolKind::ALL
        .iter()
        .map(|kind| (kind.name(), false))
        .collect()
}

/// The argument schema of `list_projects` (#4594), this family's own tool:
/// what the model is given, and what the toolkit editor lists.
#[cfg(all(test, feature = "toolkit-office"))]
pub(in crate::toolkits) fn list_projects_schema() -> Value {
    AdoWikiToolKind::ListProjects.schema()
}

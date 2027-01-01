//! The eleven `OneDrive` tools, and which part of `microsoft_drive` answers
//! each.

use std::sync::Arc;

use adk_core::AdkError;
use async_trait::async_trait;
use serde_json::Value;

use super::catalogue::tool_args_schema;
use super::space::OwnDrive;
use crate::toolkits::families::attachment_host::{AttachmentHost, MAX_ATTACH_BYTES};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::DelegatedToolkitConfig;
use crate::toolkits::families::microsoft_delegated::toolset::{
    Account, DelegatedToolsetError, Failure, Family, MaterializedDelegatedToolset, Service,
    ToolSpec, build,
};
use crate::toolkits::families::microsoft_drive::changes::{NewFile, upload_file};
use crate::toolkits::families::microsoft_drive::files::{self, DriveSpace, refusal};
use crate::toolkits::families::microsoft_drive::reads::{
    list_folder, read_file, search_shared_files,
};
use crate::toolkits::families::microsoft_drive::text::reader_host;
use crate::toolkits::families::microsoft_drive::tools::{FileTool, no_project_files};
use crate::toolkits::families::microsoft_drive::wire::{DriveError, DriveErrorCode, GraphWire};
use crate::toolkits::families::microsoft_graph_common::{
    GraphError, GraphErrorKind, missing_permission_hint,
};
use crate::toolkits::families::office_host::SharedOfficeToolHost;
use crate::toolkits::policy::ToolAdmissionPolicy;

const TOOLKIT_TYPE: &str = "onedrive";

/// A tool that every drive toolkit has.
const fn file_tool(tool: FileTool) -> ToolSpec {
    ToolSpec {
        name: tool.name(),
        effect: tool.is_effect(),
        action: tool.action(),
        description: tool.description(),
    }
}

const TOOLS: &[ToolSpec] = &[
    ToolSpec {
        name: "list_files",
        effect: false,
        action: "list the folder",
        description: "List what is directly in a folder, by name: path, kind, size, dates and link of each. Without folder, the top of the OneDrive. A shortcut to a shared folder has a path that starts with shared:/ and can be listed too",
    },
    file_tool(FileTool::Search),
    ToolSpec {
        name: "search_shared_files",
        effect: false,
        action: "search the shared files",
        description: "Find files that are not in the OneDrive of the person but that the person may open: files that other people and sites of the organization share. By words in the name or content. Each result has a path that starts with shared:/, which read_file, get_file_info and save_file_to_artifacts take",
    },
    ToolSpec {
        name: "read_file",
        effect: false,
        action: "read the file",
        description: "Read a file as text: PDF, Word, Excel, PowerPoint, text and code, up to 20 MB. start_line and end_line read a part; text over 200000 characters comes back as a guide to read a part. Pictures are not described",
    },
    file_tool(FileTool::Info),
    file_tool(FileTool::Save),
    ToolSpec {
        name: "upload_file",
        effect: true,
        action: "upload the file",
        description: "Put a file in an existing folder of the OneDrive: a file of the project (filepath) or text (content with filename), up to 50 MB. A file of that name stays unless replace is true. Sent once: when Microsoft does not confirm it, look before you repeat it",
    },
    file_tool(FileTool::CreateFolder),
    ToolSpec {
        description: "Move a file or folder to another folder of the OneDrive (destination_folder), give it a new name (new_name), or both. Never replaces an existing file. Sent once: when Microsoft does not confirm it, look before you repeat it",
        ..file_tool(FileTool::Move)
    },
    ToolSpec {
        description: "Copy a file or folder to an existing folder of the OneDrive, optionally under a new name. Never replaces an existing file. A long copy goes on in the background: status in_progress is not a failure. Sent once: when Microsoft does not confirm it, look before you repeat it",
        ..file_tool(FileTool::Copy)
    },
    file_tool(FileTool::Delete),
];

const FAMILY: Family = Family {
    toolkit_type: TOOLKIT_TYPE,
    tools: TOOLS,
    schema: tool_args_schema,
};

/// The tools that read or write the files of the project, or read a document.
fn uses_office_host(tool: &str) -> bool {
    matches!(tool, "read_file" | "save_file_to_artifacts" | "upload_file")
}

/// Every tool this family serves, and whether it needs the run's file store.
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    TOOLS
        .iter()
        .map(|tool| (tool.name, uses_office_host(tool.name)))
        .collect()
}

#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    TOOLS.iter().map(|tool| tool.name.to_owned()).collect()
}

/// A run that lends no file store has no tool that needs one; the run's
/// notice names them.
pub(crate) fn build_onedrive_toolset(
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    host: Option<&SharedOfficeToolHost>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    build_over(toolkit_name, config, policy, host, |account| {
        GraphWire::new(account.access_token)
    })
}

fn build_over(
    toolkit_name: &str,
    mut config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    host: Option<&SharedOfficeToolHost>,
    wire: impl FnOnce(Account) -> Result<GraphWire, DriveError>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    if host.is_none() {
        config.selected_tools.retain(|name| !uses_office_host(name));
    }
    let host = host.cloned();
    build(&FAMILY, toolkit_name, config, policy, |account| {
        let wire = wire(account)
            .map_err(|_| GraphError::new(GraphErrorKind::InvalidInput, "no client"))?;
        Ok(Arc::new(Files {
            space: OwnDrive::new(wire),
            host,
        }))
    })
}

/// The toolset over a mocked Graph.
#[cfg(test)]
pub(in crate::toolkits) fn test_build(
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    host: Option<&SharedOfficeToolHost>,
    transport: Arc<dyn crate::toolkits::families::microsoft_drive::wire::DriveTransport>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    build_over("files", config, policy, host, |account| {
        Ok(GraphWire::over(account.access_token, transport))
    })
}

struct Files {
    space: OwnDrive,
    host: Option<SharedOfficeToolHost>,
}

/// The least delegated permission a refused call can lack.
fn permission(spec: &ToolSpec, arguments: &Arguments) -> &'static str {
    let shared = ["path", "folder"].into_iter().any(|name| {
        arguments
            .text(name)
            .is_some_and(|path| path.starts_with(files::SHARED_PREFIX))
    });
    if shared || spec.name == "search_shared_files" {
        "Files.Read.All"
    } else if spec.effect && spec.name != FileTool::Save.name() {
        "Files.ReadWrite"
    } else {
        "Files.Read"
    }
}

fn worded(error: DriveError, needed: &str) -> Failure {
    match error.code() {
        DriveErrorCode::Authentication => Failure::SignIn,
        DriveErrorCode::Authorization => {
            let mut error = error.into_onedrive_adk();
            error.message = format!(
                "{}.{} If the permission is there, the signed-in person has no right to do this",
                error.message,
                missing_permission_hint(Some(needed))
            );
            Failure::Ready(error)
        }
        _ => Failure::Ready(error.into_onedrive_adk()),
    }
}

#[async_trait]
impl Service for Files {
    async fn call(&self, tool: &'static str, arguments: &Arguments) -> Result<Value, Failure> {
        let needed = TOOLS
            .iter()
            .find(|spec| spec.name == tool)
            .map_or("Files.Read", |spec| permission(spec, arguments));
        self.answer(tool, arguments)
            .await
            .map_err(|failure| match failure {
                files::Failure::Client(error) => worded(error, needed),
                files::Failure::Tool(error) => Failure::Ready(error),
            })
    }
}

impl Files {
    async fn answer(&self, tool: &str, arguments: &Arguments) -> Result<Value, files::Failure> {
        let space: &dyn DriveSpace = &self.space;
        match tool {
            "list_files" => {
                let folder = arguments.text("folder").unwrap_or("/");
                list_folder(space, folder, arguments.count("limit")).await
            }
            "search_shared_files" => {
                let query = arguments.required("query").map_err(refusal)?;
                search_shared_files(space, query, arguments.count("limit")).await
            }
            "read_file" => {
                let path = arguments.required("path").map_err(refusal)?;
                let lines = (
                    arguments.optional_count("start_line"),
                    arguments.optional_count("end_line"),
                );
                read_file(space, reader_host(self.host.as_ref())?, path, lines).await
            }
            "upload_file" => self.upload(space, arguments).await,
            _ => {
                let tool = FileTool::ALL
                    .into_iter()
                    .find(|file| file.name() == tool)
                    .ok_or_else(|| refusal("the tool is not served"))?;
                tool.run(space, self.host.as_ref(), arguments).await
            }
        }
    }

    async fn upload(
        &self,
        space: &dyn DriveSpace,
        arguments: &Arguments,
    ) -> Result<Value, files::Failure> {
        let given = arguments.text("filename");
        let (bytes, name) = match (arguments.text("filepath"), arguments.text("content")) {
            (Some(path), None) => {
                let host = self.host.clone().ok_or_else(no_project_files)?;
                let file = AttachmentHost::new(host)
                    .read_artifact(path, MAX_ATTACH_BYTES)
                    .await
                    .map_err(AdkError::from)?;
                let name = given.map_or(file.name, str::to_owned);
                (file.bytes, name)
            }
            (None, Some(content)) => {
                let name = given.ok_or_else(|| refusal("filename is required with content"))?;
                (content.as_bytes().to_vec(), name.to_owned())
            }
            _ => {
                return Err(refusal("give filepath or content, and not both"));
            }
        };
        let file = NewFile {
            folder: arguments.text("folder").unwrap_or("/"),
            name: &name,
            bytes,
            replace: arguments.flag("replace"),
        };
        upload_file(space, file).await
    }
}

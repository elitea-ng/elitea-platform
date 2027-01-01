//! The file tools of a drive: what the model is told of them, and the call.

use serde_json::{Value, json};

use super::files::{DriveSpace, Failure, refusal};
use super::{changes, reads};
use crate::toolkits::families::attachment_host::{AttachmentError, AttachmentHost, Step};
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::office_host::{OfficeFailure, SharedOfficeToolHost};

const MAX_RESULTS: usize = 50;

/// How the arguments explain a path of the toolkit's drives.
pub(in crate::toolkits) struct PathWords {
    pub(in crate::toolkits) item: &'static str,
    pub(in crate::toolkits) search_folder: &'static str,
    pub(in crate::toolkits) new_folder: &'static str,
    pub(in crate::toolkits) move_folder: &'static str,
    pub(in crate::toolkits) copy_folder: &'static str,
}

/// The paths of a site: a document library first.
pub(in crate::toolkits) const SITE_PATHS: PathWords = PathWords {
    item: "Path of the file or folder, as search_files and get_file_info return it: the document library first, then the folders, e.g. 'Shared Documents/Reports/plan.docx'.",
    search_folder: "Library or folder to search in, e.g. 'Shared Documents/Reports'. Leave it out to search everywhere this toolkit works.",
    new_folder: "Path of the new folder, e.g. 'Shared Documents/Reports/2026'.",
    move_folder: "Path of the existing folder to move it to, in the same library. Leave it out to rename only.",
    copy_folder: "Path of the existing folder to copy it to.",
};

/// A file tool that every drive toolkit has.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(in crate::toolkits) enum FileTool {
    Search,
    Info,
    Save,
    CreateFolder,
    Move,
    Copy,
    Delete,
}

impl FileTool {
    pub(in crate::toolkits) const ALL: [Self; 7] = [
        Self::Search,
        Self::Info,
        Self::Save,
        Self::CreateFolder,
        Self::Move,
        Self::Copy,
        Self::Delete,
    ];

    pub(in crate::toolkits) const fn name(self) -> &'static str {
        match self {
            Self::Search => "search_files",
            Self::Info => "get_file_info",
            Self::Save => "save_file_to_artifacts",
            Self::CreateFolder => "create_folder",
            Self::Move => "move_file",
            Self::Copy => "copy_file",
            Self::Delete => "delete_file",
        }
    }

    /// As in "Could not {action}: ...".
    pub(in crate::toolkits) const fn action(self) -> &'static str {
        match self {
            Self::Search => "search the files",
            Self::Info => "get the file information",
            Self::Save => "save the file",
            Self::CreateFolder => "create the folder",
            Self::Move => "move or rename the file or folder",
            Self::Copy => "copy the file or folder",
            Self::Delete => "delete the file or folder",
        }
    }

    /// It changes something in the drive.
    pub(in crate::toolkits) const fn changes_drive(self) -> bool {
        matches!(
            self,
            Self::CreateFolder | Self::Move | Self::Copy | Self::Delete
        )
    }

    /// It changes something somewhere: also a file saved for the project.
    pub(in crate::toolkits) const fn is_effect(self) -> bool {
        self.changes_drive() || matches!(self, Self::Save)
    }

    /// It needs the project's files.
    pub(in crate::toolkits) const fn uses_office_host(self) -> bool {
        matches!(self, Self::Save)
    }

    pub(in crate::toolkits) const fn description(self) -> &'static str {
        match self {
            Self::Search => {
                "Find files and folders by words in their name or content. folder limits the search to one folder. Returns for each its path, kind, size, dates, who changed it and link; more is true when there are more hits than limit. A new file can take some minutes to be found."
            }
            Self::Info => {
                "Get the facts of one file or folder: path, kind, size, media type, dates, who created and changed it, link, and for a folder the number of its direct children. The returned path is the one the tools that change something take."
            }
            Self::Save => {
                "Save the original file, unchanged, in the project's files: a bucket and optionally another file name. Use it to pass a document, picture or archive on; use a read tool for its text. Up to 50 MB. An existing file is not replaced. Returns the filepath in the project's files."
            }
            Self::CreateFolder => {
                "Create one folder. path is the path of the new folder; the folder it goes into must exist. An existing folder is refused. Sent once: when Microsoft does not confirm it, look before you repeat it."
            }
            Self::Move => {
                "Move a file or folder to another folder of the same document library (destination_folder), give it a new name (new_name), or both. Never replaces an existing file. Between libraries use copy_file and then delete_file. Sent once: when Microsoft does not confirm it, look before you repeat it."
            }
            Self::Copy => {
                "Copy a file or folder to an existing folder, also in another library that this toolkit uses, optionally under a new name. Never replaces an existing file. A long copy goes on in the background: status in_progress is not a failure. Sent once: when Microsoft does not confirm it, look before you repeat it."
            }
            Self::Delete => {
                "Move a file or folder to the recycle bin. Call get_file_info first and pass what it says: is_folder, and for a folder direct_children (0 for a file). A person reads both before they approve, and a wrong value is refused. All that is in a folder is deleted with it. Sent once: when Microsoft does not confirm it, look before you repeat it."
            }
        }
    }

    pub(in crate::toolkits) fn schema(self, words: &PathWords) -> Value {
        let text = |description: &str| json!({"type": "string", "minLength": 1, "maxLength": 8192, "description": description});
        let optional = |description: &str| json!({"anyOf": [{"type": "string", "minLength": 1, "maxLength": 8192}, {"type": "null"}], "default": null, "description": description});
        let (properties, required) = match self {
            Self::Search => (
                json!({
                    "query": text("Words to look for in names and content."),
                    "folder": optional(words.search_folder),
                    "limit": {"type": "integer", "minimum": 1, "maximum": MAX_RESULTS, "default": 20, "description": "The most results to return."}
                }),
                json!(["query"]),
            ),
            Self::Info => (json!({"path": text(words.item)}), json!(["path"])),
            Self::Save => (
                json!({
                    "path": text(words.item),
                    "bucket": text("Bucket of the project's files to save to. It must exist."),
                    "filename": optional("Name to save the file under. Leave it out to keep its name.")
                }),
                json!(["path", "bucket"]),
            ),
            Self::CreateFolder => (json!({"path": text(words.new_folder)}), json!(["path"])),
            Self::Move => (
                json!({
                    "path": text(words.item),
                    "destination_folder": optional(words.move_folder),
                    "new_name": optional("New name, with its extension. Leave it out to keep the name.")
                }),
                json!(["path"]),
            ),
            Self::Copy => (
                json!({
                    "path": text(words.item),
                    "destination_folder": text(words.copy_folder),
                    "new_name": optional("Name of the copy, with its extension. Leave it out to keep the name.")
                }),
                json!(["path", "destination_folder"]),
            ),
            Self::Delete => (
                json!({
                    "path": text(words.item),
                    "is_folder": {"type": "boolean", "description": "True when path is a folder: all that is in it is deleted too."},
                    "direct_children": {"type": "integer", "minimum": 0, "description": "How many files and folders are directly in the folder, as get_file_info says. 0 for a file."}
                }),
                json!(["path", "is_folder", "direct_children"]),
            ),
        };
        json!({
            "type": "object",
            "properties": properties,
            "required": required,
            "additionalProperties": false
        })
    }

    pub(in crate::toolkits) async fn run(
        self,
        space: &dyn DriveSpace,
        host: Option<&SharedOfficeToolHost>,
        arguments: &Arguments,
    ) -> Result<Value, Failure> {
        if self == Self::Search {
            let query = arguments.required("query").map_err(refusal)?;
            let limit = arguments.count("limit");
            return reads::search_files(space, query, arguments.text("folder"), limit).await;
        }
        let path = arguments.required("path").map_err(refusal)?;
        match self {
            Self::Search | Self::Info => reads::file_info(space, path).await,
            Self::Save => {
                let bucket = arguments.required("bucket").map_err(refusal)?;
                let host = host.ok_or_else(no_project_files)?;
                let host = AttachmentHost::new(host.clone());
                reads::save_file(space, &host, path, bucket, arguments.text("filename")).await
            }
            Self::CreateFolder => changes::create_folder(space, path).await,
            Self::Move => {
                let folder = arguments.text("destination_folder");
                changes::move_file(space, path, folder, arguments.text("new_name")).await
            }
            Self::Copy => {
                let folder = arguments.required("destination_folder").map_err(refusal)?;
                changes::copy_file(space, path, folder, arguments.text("new_name")).await
            }
            Self::Delete => {
                let children = u64::try_from(arguments.count("direct_children"))
                    .map_err(|_| refusal("direct_children is too large"))?;
                changes::delete_file(space, path, arguments.flag("is_folder"), children).await
            }
        }
    }
}

pub(in crate::toolkits::families) fn no_project_files() -> Failure {
    let error = AttachmentError::Host(Step::Write, OfficeFailure::AccessRefused);
    Failure::Tool(error.into_adk())
}

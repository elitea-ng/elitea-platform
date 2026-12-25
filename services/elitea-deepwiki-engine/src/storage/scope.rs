//! The tenancy key of the index: which platform project owns a wiki.
//!
//! Migration 0005. A `wiki_id` is derived from the repository
//! (`owner--repo--branch`, `artifact--bucket--prefix--branch`), so two
//! projects that index the same repository name derive the same id. Before
//! 0005 every index table was keyed by `wiki_id` alone, in one database
//! shared by all projects.
//!
//! Every index row now carries the owning project, and every statement
//! filters, inserts and deletes by `(project_id, wiki_id)`. The types here
//! make an unscoped access hard to write by accident:
//!
//! * [`ProjectScope`] has no `Default` and no public field. It is made by
//!   [`ProjectScope::new`] (a valid project GUID) or
//!   [`ProjectScope::from_arguments`] (the host's reserved argument).
//! * [`WikiKey`] pairs a scope with a wiki id. The readers
//!   (`IndexReader`, `UnifiedDb`) and a build (`BuildSpace::begin`) take
//!   one, so no reader or build exists without a project.
//!
//! WHERE THE PROJECT COMES FROM. The Go sub-application host sets
//! [`PROJECT_ARG`] on every call to this socket, from the project of the
//! verified identity signature the platform facade put on the hop (the
//! project in the facade's URL, which the facade authorised the caller
//! for). The host overwrites a caller-supplied value. The engine trusts
//! the argument because only the host can reach this Unix socket; it never
//! reads the project from `llm_settings` or from the caller's parameters.

use crate::errors::{EngineError, ErrorType};
use elitea_object_ids::ProjectId;
use serde_json::{Map, Value};
use sqlx::types::Uuid;

/// The reserved argument the host stamps with the authenticated project.
pub const PROJECT_ARG: &str = "_elitea_project_id";

/// The platform project that owns an index (a GUID, stored in a PostgreSQL
/// `uuid` column). Never the all-zero GUID.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct ProjectScope(ProjectId);

impl ProjectScope {
    /// The scope of project `id`; `None` for the all-zero GUID.
    #[must_use]
    pub fn new(id: ProjectId) -> Option<Self> {
        id.is_valid().then_some(Self(id))
    }

    /// The project id.
    #[must_use]
    pub fn id(self) -> ProjectId {
        self.0
    }

    /// The project id as the `project_id` columns store it.
    #[must_use]
    pub fn uuid(self) -> Uuid {
        self.0.as_uuid()
    }

    /// Read [`PROJECT_ARG`] from a tool's arguments. The host sends the
    /// canonical GUID text (lower case, with dashes); nothing else is read,
    /// not a number and not upper case.
    ///
    /// # Errors
    ///
    /// A `ValueError` when the argument is absent or is not the canonical
    /// text of a project GUID. The index is never read or written without it.
    pub fn from_arguments(arguments: &Map<String, Value>) -> Result<Self, EngineError> {
        let refused = || {
            EngineError::new(
                ErrorType::Value,
                format!(
                    "{PROJECT_ARG} is missing or not a project GUID; the sub-application host sets it from the authenticated project, and the wiki index is never read or written without it"
                ),
            )
        };
        arguments
            .get(PROJECT_ARG)
            .and_then(Value::as_str)
            .and_then(|text| text.parse::<ProjectId>().ok())
            .and_then(Self::new)
            .ok_or_else(refused)
    }
}

impl std::fmt::Display for ProjectScope {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", self.0)
    }
}

/// One wiki of one project: the key of every index row.
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct WikiKey {
    project: ProjectScope,
    wiki_id: String,
}

impl WikiKey {
    /// The wiki `wiki_id` of `project`.
    pub fn new(project: ProjectScope, wiki_id: impl Into<String>) -> Self {
        Self {
            project,
            wiki_id: wiki_id.into(),
        }
    }

    /// The owning project.
    #[must_use]
    pub fn project(&self) -> ProjectScope {
        self.project
    }

    /// The project id, for a `project_id = $n` bind.
    #[must_use]
    pub fn project_id(&self) -> Uuid {
        self.project.uuid()
    }

    /// The wiki id.
    #[must_use]
    pub fn wiki_id(&self) -> &str {
        &self.wiki_id
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    /// A GUID with letters in it, which `from_test_number` cannot write.
    const LOWER: &str = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";

    fn args(value: &Value) -> Map<String, Value> {
        value.as_object().cloned().unwrap_or_default()
    }

    fn project(n: u128) -> ProjectId {
        ProjectId::from_test_number(n)
    }

    #[test]
    fn only_a_valid_guid_is_a_scope() {
        assert_eq!(
            ProjectScope::new(project(7)).map(ProjectScope::id),
            Some(project(7))
        );
        assert_eq!(ProjectScope::new(ProjectId::default()), None);
    }

    #[test]
    fn the_reserved_argument_is_read_as_the_host_sends_it() {
        let read = |value: Value| {
            ProjectScope::from_arguments(&args(&value))
                .ok()
                .map(ProjectScope::id)
        };
        let text = project(42).to_string();
        assert_eq!(read(json!({ PROJECT_ARG: text })), Some(project(42)));
        // A GUID with letters in it: the lower-case text is the id, and the
        // same text in upper case is refused (the host sends lower case only).
        assert_eq!(
            read(json!({ PROJECT_ARG: LOWER })),
            LOWER.parse::<ProjectId>().ok()
        );
        assert!(LOWER.parse::<ProjectId>().is_ok());
        for refused in [
            json!({}),
            json!({ PROJECT_ARG: "" }),
            json!({ PROJECT_ARG: "0" }),
            json!({ PROJECT_ARG: "42" }),
            json!({ PROJECT_ARG: 42 }),
            json!({ PROJECT_ARG: "00000000-0000-0000-0000-000000000000" }),
            json!({ PROJECT_ARG: LOWER.to_uppercase() }),
            json!({ PROJECT_ARG: "1 OR 1=1" }),
            json!({ PROJECT_ARG: null }),
            json!({ "project_id": project(42).to_string() }),
        ] {
            assert_eq!(read(refused.clone()), None, "{refused}");
        }
        let error = ProjectScope::from_arguments(&Map::new()).err();
        assert_eq!(error.map(|e| e.error_type), Some(ErrorType::Value));
    }
}

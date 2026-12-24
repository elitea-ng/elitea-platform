use serde_json::{Map, Value};

use super::config::{AdoConfigError, AdoConnection, AdoToolkitConfig};

const DEFAULT_BRANCH: &str = "main";

/// `ado_repos` settings (`tools/ado/repos/__init__.py::get_toolkit`):
/// `ado_configuration`, `project` and `repository_id` (id or name), both
/// optional: a call names its own (a tool that needs a repository the toolkit
/// does not configure says so), and `base_branch`/`active_branch`, each `main` when absent or empty as in
/// `ReposApiWrapper.validate_toolkit`. The SDK also checks the repository and
/// both branches over the network while it validates; materialization here
/// stays network-free and the first call surfaces a wrong repository.
pub struct AdoReposToolkitConfig {
    inner: AdoToolkitConfig,
}

/// The repository settings left once the connection moved into a client.
pub struct AdoRepository {
    pub repository_id: Box<str>,
    pub base_branch: Box<str>,
    pub active_branch: Box<str>,
}

impl AdoReposToolkitConfig {
    pub fn parse(settings: &Map<String, Value>) -> Result<Self, AdoConfigError> {
        Ok(Self {
            inner: AdoToolkitConfig::parse(settings)?,
        })
    }

    /// The toolkit configures a project and a repository: a call that names
    /// neither acts on them. Indexing needs both.
    #[must_use]
    pub fn has_repository(&self) -> bool {
        self.inner.connection().has_project() && self.inner.repository_id().is_some()
    }

    #[must_use]
    pub fn selected_tools(&self) -> &[Box<str>] {
        self.inner.selected_tools()
    }

    pub fn into_parts(self) -> (AdoConnection, AdoRepository) {
        let (connection, settings) = self.inner.into_parts();
        (
            connection,
            AdoRepository {
                repository_id: settings.repository_id.unwrap_or_default(),
                base_branch: settings
                    .base_branch
                    .unwrap_or_else(|| DEFAULT_BRANCH.into()),
                active_branch: settings
                    .active_branch
                    .unwrap_or_else(|| DEFAULT_BRANCH.into()),
            },
        )
    }
}

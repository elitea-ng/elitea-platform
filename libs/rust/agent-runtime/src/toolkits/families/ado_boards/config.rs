use std::sync::Arc;

use serde_json::{Map, Value};

use crate::toolkits::families::ado::config::{AdoConfigError, AdoToolkitConfig};
use crate::toolkits::families::ado::image_defaults::AdoImageDefaults;
use crate::toolkits::target_scope::TargetScope;

use super::tools::TOOLKIT_TYPE;

/// `ado_boards` settings (`tools/ado/work_item/__init__.py::get_toolkit`):
/// `ado_configuration`, `project`, `limit` (default 5) and `selected_tools`.
/// The embedding setting only feeds the index tools, which this runtime does
/// not serve (the SDK's `pgvector_configuration` is retired and never sent).
/// `process_images` and `image_description_prompt` are the instance's image
/// defaults (#985, [`AdoImageDefaults`]). `allowed_targets` is the list of
/// allowed projects (ADR-0044 amendment 2); a toolkit that has one keeps the
/// scope here so the work item tools can judge the project of a work item.
pub(crate) struct AdoBoardsToolkitConfig {
    inner: AdoToolkitConfig,
    images: AdoImageDefaults,
    scope: Option<Arc<TargetScope>>,
}

impl AdoBoardsToolkitConfig {
    pub(crate) fn parse(settings: &Map<String, Value>) -> Result<Self, AdoConfigError> {
        // A list the worker cannot read is invalid settings, never "any
        // project" (the same rule as `guard_toolset`).
        let scope = TargetScope::from_settings(TOOLKIT_TYPE, settings)
            .map_err(|_| AdoConfigError::invalid())?
            .filter(TargetScope::is_restricted)
            .map(Arc::new);
        Ok(Self {
            inner: AdoToolkitConfig::parse(settings)?,
            images: AdoImageDefaults::parse(settings)?,
            scope,
        })
    }

    /// The scope of the toolkit's list of allowed projects; `None` without
    /// a list.
    pub(crate) fn scope(&self) -> Option<Arc<TargetScope>> {
        self.scope.clone()
    }

    #[must_use]
    pub(crate) fn selected_tools(&self) -> &[Box<str>] {
        self.inner.selected_tools()
    }

    pub(crate) fn into_inner(self) -> AdoToolkitConfig {
        self.inner
    }

    /// The connection settings and the instance's image defaults.
    pub(crate) fn into_parts(self) -> (AdoToolkitConfig, AdoImageDefaults) {
        (self.inner, self.images)
    }
}

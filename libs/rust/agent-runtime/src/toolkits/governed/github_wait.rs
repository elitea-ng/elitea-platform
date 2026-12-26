//! A governed run's GitHub toolkit (ADR-0039, ADR-0045 Amendment 1 A1.6).
//!
//! Unlike the other governed adapters, this one gives the worker no
//! credential. Its toolset holds ONE tool, `wait_for_ci`, which only asks the
//! platform to register the wait; the main service polls GitHub, and for each
//! poll the credential broker decides and releases a read-only token narrowed
//! to the one repository. Every other GitHub tool is absent from a governed
//! run: it is not offered and refused, it does not exist, so a model that names
//! one gets "no such tool".
//!
//! The toolkit must name a credential reference (a token or a GitHub App,
//! frozen at admission) and a saved repository. The tool refuses any other
//! repository before the platform is asked, and the toolkit's allowed targets
//! apply too ([`guard_toolset`](crate::toolkits::target_scope::guard_toolset)).

use std::sync::Arc;

use adk_core::Toolset;
use elitea_object_ids::ToolkitId;
use serde_json::{Map, Value};

use super::GovernedError;
use super::client::credential_reference_id;
use crate::toolkits::families::github::external_wait::{ExternalWaitAuthority, WAIT_FOR_CI};
use crate::toolkits::families::github::tools::{WaitBinding, build_governed_wait_toolset};
use crate::toolkits::policy::ToolAdmissionPolicy;
use crate::toolkits::target_scope::{github_repository, guard_toolset};

/// The read-only governed providers of a wait for CI and the one operation
/// each is decided for: the Go descriptors `credentialadapters.GitHub()` and
/// `GitHubApp()`. The shared catalogue lists them under
/// `read_only_governed_providers`; a test compares both sides.
pub const WAIT_PROVIDERS: [(&str, &str); 2] = [
    ("github", "github.checks.read"),
    ("github_app", "github_app.checks.read"),
];

/// The governed toolset of a GitHub toolkit.
///
/// # Errors
///
/// [`GovernedError::ToolkitNotGovernable`] when the run lends no wait
/// authority (a pipeline node, a desktop turn), the toolkit has no id Main
/// can bind a grant to, or it selects tools but not `wait_for_ci`;
/// [`GovernedError::InvalidConfiguration`] when the toolkit names no
/// credential reference or no valid saved repository.
pub fn wait_toolset(
    toolkit_name: &str,
    toolkit_id: Option<ToolkitId>,
    settings: &Map<String, Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    waits: Option<&ExternalWaitAuthority>,
) -> Result<Arc<dyn Toolset>, GovernedError> {
    let authority = waits.ok_or(GovernedError::ToolkitNotGovernable)?;
    let toolkit_id = toolkit_id
        .filter(|id| id.is_valid())
        .ok_or(GovernedError::ToolkitNotGovernable)?;
    if let Some(Value::Array(selected)) = settings.get("selected_tools")
        && !selected.is_empty()
        && !selected
            .iter()
            .any(|name| name.as_str() == Some(WAIT_FOR_CI))
    {
        return Err(GovernedError::ToolkitNotGovernable);
    }
    if credential_reference_id(settings).is_empty() {
        return Err(GovernedError::InvalidConfiguration);
    }
    let repository = settings
        .get("repository")
        .and_then(Value::as_str)
        .and_then(github_repository)
        .ok_or(GovernedError::InvalidConfiguration)?;
    let binding = WaitBinding {
        toolkit_id,
        authority: authority.clone(),
    };
    let toolset = build_governed_wait_toolset(toolkit_name, &repository, policy, &binding)
        .map_err(|_| GovernedError::InvalidConfiguration)?;
    guard_toolset("github", settings, Arc::new(toolset))
        .map_err(|_| GovernedError::InvalidConfiguration)
}

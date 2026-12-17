//! The provider bridge's host for one claim (#3992): a wiki `wikis_query`
//! or an Inventory `inventory_search` toolkit attached to an agent, a chat or
//! a pipeline runs through elitea-main's `InternalToolService` as this
//! claim's actor, in the claim's project (the conversation's), with the
//! claim-bound `eio1.` token. No toolkit setting or credential is lent.

use elitea_platform_rpc::Bearer;
use elitea_platform_rpc::internal_tools::InternalToolClient;

use crate::toolkits::{
    AdmittedToolSnapshot, FrozenToolKind, ProviderToolHost, is_provider_toolkit_type,
};
use crate::transport::model_facade::ModelFacade;
use crate::transport::runtime_context::ClaimScopedEliteaContext;

/// Whether the snapshot attaches a toolkit the bridge serves.
pub(super) fn snapshot_carries_provider_family(snapshot: &AdmittedToolSnapshot<'_>) -> bool {
    snapshot.iter().any(|reference| {
        reference.kind() == FrozenToolKind::Configured
            && is_provider_toolkit_type(reference.tool_type())
    })
}

/// The bridge host, or `None` on a worker with no platform channel or a
/// claim whose credential cannot travel (the provider toolkits are then left
/// out as unsupported, as before the bridge).
pub(super) fn provider_tool_host(
    model_facade: &ModelFacade,
    context: &ClaimScopedEliteaContext,
) -> Option<ProviderToolHost> {
    let channel = model_facade.platform_channel()?;
    let bearer = Bearer::new(context.model_facade_token().as_str())?;
    let project_id = i64::try_from(context.resource_project_id())
        .ok()
        .filter(|id| *id > 0)?;
    let host = ProviderToolHost::new(InternalToolClient::new(channel), bearer, project_id);
    Some(match context.internal_run_token() {
        Some(token) => host.with_internal_run_token(token),
        None => host,
    })
}

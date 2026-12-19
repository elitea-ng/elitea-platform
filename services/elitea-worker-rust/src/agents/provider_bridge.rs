//! The provider bridge's host for one claim (#3992): a wiki `wikis_query`
//! or `wiki_query`, or an Inventory `inventory_search` toolkit attached to an
//! agent, a chat or a pipeline, or to a nested agent or saved pipeline they
//! run (#4015), runs through elitea-main's `InternalToolService` as this
//! claim's actor, in the claim's project (the conversation's), with the
//! claim-bound `eio1.` token. No toolkit setting or credential is lent.

use std::sync::Arc;

use elitea_agent_runtime::host::PlatformWriter;
use elitea_platform_rpc::Bearer;
use elitea_platform_rpc::internal_tools::InternalToolClient;

use crate::toolkits::{
    AdmittedToolSnapshot, ArtifactToolAuthority, FrozenToolKind, ProviderToolHost,
    is_provider_toolkit_type,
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

/// The artifact authority a nested agent or saved pipeline of this claim
/// gets: FU-353 D4(a)'s plain pinned one (no Office, web or browser host)
/// and, since #4015, the claim's provider bridge when it has one, so a
/// sub-agent's `DeepWiki` or Inventory toolkit runs as the root's does. The
/// child's snapshot is frozen only when it is built, so the bridge is lent
/// whenever there is one; it calls nothing until a provider toolkit is
/// materialized.
pub(super) fn nested_artifact_authority(
    writer: Arc<dyn PlatformWriter>,
    provider: Option<ProviderToolHost>,
) -> ArtifactToolAuthority {
    let authority = ArtifactToolAuthority::new(writer).with_pinned_bucket();
    match provider {
        Some(host) => authority.with_provider_tools(host),
        None => authority,
    }
}

/// The wait authority a nested agent of this claim gets: none today.
///
/// A nested agent's authority is the pinned copy of `nested_artifact_authority`,
/// which lends no wait host, so a GitHub toolkit of a nested agent does not
/// offer `wait_for_ci`. A child's wait would have to park the ROOT run: the
/// child's pause is forwarded through its parent, which today refuses a parent
/// that holds tools of its own beside a guarded child.
///
/// NEEDS C0 (#4112, ADR-0045 Amendment 1, A1.6): once a mixed parent may have a
/// guarded child and the nested resume rejoins through the parent's dispatch
/// journal, this returns the root's authority (a wait of a child is the same
/// per-run state) and the child's `external_condition` pause is forwarded like
/// its other pauses.
pub(super) fn nested_external_wait_authority(
    _root: Option<&elitea_agent_runtime::toolkits::ExternalWaitAuthority>,
) -> Option<elitea_agent_runtime::toolkits::ExternalWaitAuthority> {
    None
}

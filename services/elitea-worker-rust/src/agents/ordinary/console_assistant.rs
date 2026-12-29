//! The console assistant's turn (ADR-0064 section 4, issue 3831).
//!
//! A turn is the assistant's when, and only when, elitea-main served the claim
//! the `console_assistant_grant` field of the runtime context. Main serves it
//! for the assistant's hidden project to a run that holds a live turn of an open
//! panel, so nothing the stored agent says (its settings, its toolkits, its
//! instructions) can turn the mode on, and nothing it says can leave it.
//!
//! In this mode the model gets exactly two tools (`list_console_tools` and
//! `call_console_tool`) and nothing else: no skills, memory, web, code, browser,
//! workspace, orchestrator, sub-agents or attached toolkits, whatever the stored
//! agent names. The agent supplies the fixed prompt and the model, no more.
//! Every call carries the run's `eio1.` token and the turn's `eag1.` grant in
//! gRPC metadata, never in the model's context; elitea-main decides on each call.

use std::sync::Arc;

use elitea_agent_runtime::toolkits::{ConsoleAssistantHost, console_assistant_toolset};
use elitea_platform_rpc::internal_tools::InternalToolClient;
use elitea_platform_rpc::{AdminGrant, Bearer};

use super::{
    ApplicationRuntimeProjection, NativeAgentAssemblyError, NativeAgentAssemblyErrorCode,
    OrdinaryNativeAgentAssembler, OrdinaryRuntimeBindings, SensitiveToolCatalog,
    ToolAdmissionPolicy,
};
use crate::toolkits::DelegatedAuthorizationCatalog;
use crate::transport::runtime_context::ClaimScopedEliteaContext;

/// What a claim is assembled as. It is decided by the claim's runtime context
/// alone: the stored agent, its settings, toolkits and instructions are not an
/// argument, so nothing an author writes there can turn the mode on or off.
pub(super) enum TurnMode {
    Ordinary,
    ConsoleAssistant(AdminGrant),
}

pub(super) fn turn_mode(context: &ClaimScopedEliteaContext) -> TurnMode {
    context
        .console_assistant_grant()
        .map_or(TurnMode::Ordinary, TurnMode::ConsoleAssistant)
}

impl OrdinaryNativeAgentAssembler {
    /// The bindings of a console assistant turn: the one toolset, over this
    /// claim's platform channel, actor bearer, `eio1.` token and the turn's grant.
    pub(super) fn console_assistant_runtime(
        &self,
        grant: AdminGrant,
        context: &ClaimScopedEliteaContext,
        tool_policy: &Arc<ToolAdmissionPolicy>,
    ) -> Result<OrdinaryRuntimeBindings, NativeAgentAssemblyError> {
        let channel = self
            .model_facade
            .platform_channel()
            .ok_or_else(unavailable)?;
        let bearer = Bearer::new(context.model_facade_token().as_str()).ok_or_else(unavailable)?;
        let obo = context.internal_run_token().ok_or_else(unavailable)?;
        let host = ConsoleAssistantHost::new(InternalToolClient::new(channel), bearer, obo, grant);
        bindings(&host, tool_policy)
    }
}

/// The bindings over `host`: its toolset and nothing else.
fn bindings(
    host: &ConsoleAssistantHost,
    tool_policy: &Arc<ToolAdmissionPolicy>,
) -> Result<OrdinaryRuntimeBindings, NativeAgentAssemblyError> {
    let toolset = console_assistant_toolset(host, tool_policy).map_err(|_| {
        NativeAgentAssemblyError::new(
            NativeAgentAssemblyErrorCode::InvalidInput,
            "the console assistant's tools could not be offered",
        )
    })?;
    Ok(OrdinaryRuntimeBindings::new(
        vec![Arc::new(toolset)],
        SensitiveToolCatalog::default(),
        DelegatedAuthorizationCatalog::default(),
        ApplicationRuntimeProjection::default(),
    )
    .with_egress(Arc::clone(tool_policy.egress())))
}

/// The turn cannot run: the claim has no platform channel or no credential to
/// carry. It is refused, never run with fewer tools or more.
fn unavailable() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "the console assistant's tools are not available on this worker",
    )
}

/// A cloud workspace or a cloud browser on the claim of an assistant turn: the
/// two are never served together, so the claim is refused.
pub(super) fn refuse_other_sources() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidInput,
        "a console assistant turn carries no workspace or browser",
    )
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use adk_rust::tool::SimpleToolContext;
    use adk_rust::{ReadonlyContext, ToolContext};
    use elitea_platform_rpc::testing::{FakeInternalTools, serve};
    use elitea_platform_rpc::{AdminGrant, Bearer, InternalRunToken};
    use serde_json::json;

    use super::*;

    const ACTOR: &str = "actor-of-the-claim";

    fn policy() -> Arc<ToolAdmissionPolicy> {
        Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"))
    }

    fn host(fake: &FakeInternalTools) -> ConsoleAssistantHost {
        ConsoleAssistantHost::new(
            InternalToolClient::new(serve(None, Some(fake.clone()))),
            Bearer::new(ACTOR).expect("bearer"),
            InternalRunToken::new("eio1.eyJ2IjoxfQ.sig").expect("token"),
            AdminGrant::new("eag1.AbCdEf-123_xyz").expect("grant"),
        )
    }

    fn ctx() -> Arc<dyn ToolContext> {
        Arc::new(SimpleToolContext::new("console-assistant"))
    }

    #[tokio::test]
    async fn the_turn_binds_one_toolset_with_exactly_the_two_tools_and_nothing_else() {
        let fake = FakeInternalTools::new(ACTOR);
        let runtime = bindings(&host(&fake), &policy()).expect("bindings");
        let toolsets = runtime.toolsets_for_test();
        assert_eq!(toolsets.len(), 1);
        let tools = toolsets[0]
            .tools(ctx() as Arc<dyn ReadonlyContext>)
            .await
            .expect("tools");
        let mut names: Vec<&str> = tools.iter().map(|tool| tool.name()).collect();
        names.sort_unstable();
        assert_eq!(names, ["call_console_tool", "list_console_tools"]);
        // No internal tool (skills, memory, web, ask-user...), no sub-agents, no
        // sensitive-tool pause, no delegated authorization.
        assert!(runtime.internal_tools_are_empty_for_test());
        assert!(runtime.sensitive_tools_are_empty_for_test());
    }

    #[tokio::test]
    async fn a_tool_of_the_turn_calls_the_platform_with_the_grant_in_metadata_only() {
        let fake = FakeInternalTools::new(ACTOR).with_admin_result(r#"{"content":[]}"#);
        let runtime = bindings(&host(&fake), &policy()).expect("bindings");
        let tools = runtime.toolsets_for_test()[0]
            .tools(ctx() as Arc<dyn ReadonlyContext>)
            .await
            .expect("tools");
        let call = tools
            .iter()
            .find(|tool| tool.name() == "call_console_tool")
            .expect("call tool");
        call.execute(ctx(), json!({"name": "whoami"}))
            .await
            .expect("answer");
        let recorded = fake.admin_calls().pop().expect("call");
        assert_eq!(recorded.grant.as_deref(), Some("eag1.AbCdEf-123_xyz"));
        assert_eq!(recorded.name, "whoami");
        assert!(!recorded.arguments.is_empty());
        assert!(!String::from_utf8_lossy(&recorded.arguments).contains("eag1."));
    }

    /// ADR-0073: the two tools are small enough that every definition is sent,
    /// so the turn binds no `read_tools` or `call_tool` and keeps its own
    /// `call_console_tool` with its grant and fixed limits.
    #[tokio::test]
    async fn the_two_tools_are_sent_in_full_and_no_deferral_is_bound() {
        let fake = FakeInternalTools::new(ACTOR);
        let runtime = bindings(&host(&fake), &policy()).expect("bindings");
        assert!(runtime.tool_surface().is_none());
        let tools = runtime.toolsets_for_test()[0]
            .tools(ctx() as Arc<dyn ReadonlyContext>)
            .await
            .expect("tools");
        let tokens: u64 = tools
            .iter()
            .map(|tool| {
                let declaration = json!({
                    "description": tool.description(),
                    "parameters": tool.parameters_schema().unwrap_or(json!({})),
                });
                elitea_agent_runtime::tool_deferral::definition_tokens(
                    elitea_agent_runtime::tool_deferral::declaration_bytes(
                        tool.name(),
                        &declaration,
                    ),
                )
            })
            .sum();
        // The lowest threshold is 5 % of the smallest window a model serves
        // (20,000 tokens), which is 1,000.
        assert!(tokens < 1_000, "the console tools cost {tokens} tokens");
    }

    #[test]
    fn the_mode_is_the_servers_field_alone() {
        let plain = ClaimScopedEliteaContext::fixture(17, "token");
        assert!(matches!(turn_mode(&plain), TurnMode::Ordinary));
        let served = ClaimScopedEliteaContext::fixture(17, "token")
            .with_console_assistant_grant("eag1.AbCdEf-123_xyz");
        assert!(matches!(turn_mode(&served), TurnMode::ConsoleAssistant(_)));
        // A credential that is not shaped like a grant is no mode.
        let malformed =
            ClaimScopedEliteaContext::fixture(17, "token").with_console_assistant_grant("eio1.x");
        assert!(matches!(turn_mode(&malformed), TurnMode::Ordinary));
    }
}

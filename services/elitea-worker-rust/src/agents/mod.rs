//! Language-neutral agent execution contracts.

pub(crate) mod agent_memory_tools;
pub(crate) mod application_pipeline;
pub(crate) mod application_tools;
pub(crate) mod approved_calls;
pub(crate) mod assembly;
pub(crate) mod attachment_context;
pub(crate) mod attachment_tools;
pub(crate) mod attachments;
pub(crate) mod hand_floor_tool;
pub(crate) mod marketplace_workforce_tool;
pub(crate) mod propose_agent_tool;
pub(crate) mod propose_dismissal_tool;
pub(crate) use elitea_agent_runtime::context_budget;
mod context_compaction;
pub(crate) use elitea_agent_runtime::context_management;
use elitea_agent_runtime::context_status;
pub(crate) use elitea_agent_runtime::context_summary;
pub(crate) mod direct_hitl;
pub(crate) mod discovery_clearance;
pub(crate) mod dispatch_journal;
pub(crate) mod driven;
pub(crate) mod events;
pub(crate) mod external_wait;
mod governed_nested;
pub mod graph;
pub(crate) mod grounding_model;
pub(crate) mod idle_compaction;
pub(crate) use elitea_agent_runtime::instruction_authority;
pub(crate) mod internal_tools;
pub(crate) mod keep_ready;
mod model_checkpoint;
mod model_scope;
pub(crate) mod native_runtime;
pub(crate) mod node_recovery_checkpoint;
pub(crate) mod orchestrator;
mod orchestrator_list;
mod orchestrator_toolkit;
pub(crate) mod ordinary;
pub(crate) mod output_contract_model;
pub(crate) mod pipeline;
pub mod protocol;
mod provider_bridge;
mod replay_history;
pub use elitea_agent_runtime::request;
pub mod result;
mod runner_history;
pub(crate) mod runner_view;
pub(crate) mod runtime;
pub(crate) mod sensitive_tools;
pub(crate) mod served_tools;
pub(crate) mod session;
pub(crate) mod skills_runtime;
pub(crate) mod skills_search;
pub(crate) mod skipped_capabilities;
pub(crate) mod subagent_lane;
pub(crate) mod subagents;
pub(crate) use elitea_agent_runtime::thinking;
mod tool_notices;
pub(crate) mod turn_hold;
pub(crate) mod unattended;
pub(crate) mod untrusted_gate;
pub(crate) mod webhook_grant_gate;
pub(crate) use elitea_agent_runtime::tool_namespacing;
pub(crate) mod variables;
#[cfg(any(target_os = "linux", target_os = "macos"))]
pub(crate) mod workspace;

#[cfg(test)]
mod application_pipeline_tests;
#[cfg(test)]
mod approved_calls_pg_tests;
#[cfg(test)]
pub(crate) mod assembly_tests;
#[cfg(test)]
mod assembly_user_turn_tests;
#[cfg(test)]
mod client_frames_tests;
#[cfg(test)]
mod context_management_tests;
#[cfg(test)]
mod direct_hitl_tests;
#[cfg(test)]
mod events_tests;
#[cfg(test)]
mod governed_nested_tests;
#[cfg(test)]
mod instruction_authority_tests;
#[cfg(test)]
mod native_runtime_tests;
#[cfg(test)]
mod orchestrator_tests;
#[cfg(test)]
mod ordinary_tests;
#[cfg(test)]
mod pause_frames_tests;
#[cfg(test)]
pub(crate) mod pipeline_tests;
#[cfg(test)]
mod runner_view_pg_tests;
#[cfg(test)]
mod runtime_tests;
#[cfg(test)]
mod session_capacity_pg_tests;
#[cfg(test)]
mod session_counters_pg_tests;
#[cfg(test)]
mod session_tests;
#[cfg(any(test, feature = "stream-merge-bench"))]
#[doc(hidden)]
pub mod stream_merge_bench;
#[cfg(test)]
mod tool_namespacing_tests;

pub use crate::protocol::ProtocolError as AgentProtocolError;
pub use protocol::{AGENT_INPUT_SCHEMA_REVISION, parse_agent_execution_input, request_from};
pub use request::{
    AgentExecutionKind, AgentExecutionPayload, AgentExecutionRequest, AgentInputBinding,
    NextInputSuggestionPolicy, UserInput,
};
pub use result::{
    AGENT_RESULT_CLASSIFICATION, AGENT_RESULT_MEDIA_TYPE, AgentResultArtifact, AgentTerminalState,
    BoundAgentExecutionResult, bind_result_artifact,
};

#[cfg(test)]
mod native_history_tests;

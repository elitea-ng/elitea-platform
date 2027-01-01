//! Elitea-owned graph compilation and durable node extensions.
//!
//! ADK-Rust owns graph execution. This module owns the stricter YAML contract,
//! tenant-safe integrations and durability that are not part of the upstream
//! `Checkpoint` model.
//!
//! The modules without cloud coupling live in `elitea-agent-runtime`
//! (`libs/rust/agent-runtime`, ADR-0029) and are re-exported here at their old
//! paths, so `super::printer::…` and `crate::agents::graph::yaml::…` resolve
//! unchanged.

pub(crate) mod agent;
mod application;
use elitea_agent_runtime::graph::application_activation;
#[cfg(test)]
mod application_tests;
mod code;
pub(crate) mod code_debug;
pub(crate) use code_debug::{
    CodeDebugAdmission, CodeDebugArtifactReference, CodeDebugArtifactSink, CodeDebugFailure,
};
pub(crate) use elitea_agent_runtime::graph::db_action;
pub(crate) use elitea_agent_runtime::graph::http_action;
mod code_remote;
mod code_result;
pub(crate) mod code_result_trace;
mod code_runtime;
mod code_timing;
mod code_tool;
pub(crate) mod code_trace;
mod code_workspace;
pub(crate) mod db_action_runtime;
#[cfg(test)]
mod db_action_tests;
pub(crate) mod http_action_runtime;
#[cfg(test)]
mod http_action_tests;
pub(crate) use code_remote::CodeRuntimeFactory;
mod aggregate;
#[cfg(test)]
mod aggregate_tests;
#[cfg(test)]
mod code_platform_drive_tests;
mod code_state;
#[cfg(test)]
mod code_state_tests;
#[cfg(test)]
mod code_tests;
pub(crate) mod compiler;
#[cfg(test)]
mod compiler_identifier_tests;
#[cfg(test)]
mod compiler_limit_tests;
#[cfg(test)]
mod compiler_tests;
pub(crate) mod continuation_writer;
mod data_shaping;
#[cfg(test)]
mod data_shaping_tests;
mod decision;
mod direct_tool;
#[cfg(test)]
mod direct_tool_tests;
#[cfg(test)]
mod fan_in_tests;
pub(crate) mod fanout_control;
#[cfg(test)]
pub(crate) mod fanout_test_ledger;
pub(crate) mod pipeline_node_trace;
use elitea_agent_runtime::graph::hitl;
pub(crate) use elitea_agent_runtime::graph::{fanout_budget, fanout_trace};
#[cfg(test)]
mod context_view_tests;
pub(crate) mod fanout_frames;
pub(crate) mod fanout_turn;
pub(crate) mod fanout_wake;
#[cfg(test)]
mod hitl_tests;
pub(crate) mod llm;
#[cfg(test)]
mod llm_tests;
#[cfg(test)]
mod map_fanout_tests;
pub(crate) mod map_reduce;
mod map_yaml;
pub(crate) mod model_prompt;
#[cfg(test)]
mod model_prompt_boundary_tests;
mod node_events;
pub(crate) use elitea_agent_runtime::graph::node_recovery;
#[cfg(test)]
mod node_recovery_compiler_tests;
pub(crate) mod node_recovery_owner;
pub(crate) mod node_recovery_receipt;
pub(crate) mod node_recovery_runtime;
#[cfg(test)]
mod node_settings_fanout_tests;
#[cfg(test)]
mod node_settings_llm_direct_tool_tests;
#[cfg(test)]
mod node_settings_pg_tests;
mod node_settings_runtime;
#[cfg(test)]
mod node_settings_tests;
#[cfg(test)]
pub(crate) use node_recovery_runtime::tests::direct_tool_tests::{
    Gate, journaled_node, node_activation, pause_data, recovery_card, state as direct_tool_state,
    with_decision,
};
mod fanout_code_child;
#[cfg(test)]
mod fanout_families_parity_tests;
mod fanout_source;
mod floor_gate;
#[cfg(test)]
pub(crate) use fanout_source::{FanoutSource, MapSource};
mod parallel;
mod parallel_cards;
mod parallel_child_authority;
#[cfg(test)]
mod parallel_tests;
#[cfg(test)]
mod parallel_toolkit_tests;
mod pipeline_result;
#[cfg(test)]
mod pipeline_result_graph_tests;
#[cfg(test)]
mod pipeline_yaml_budget_tests;
pub(crate) mod tool_pipeline_threads;
use elitea_agent_runtime::graph::printer;
#[cfg(test)]
mod printer_tests;
#[cfg(test)]
mod recursion_limit_tests;
pub(crate) mod resume;
use elitea_agent_runtime::graph::router;
#[cfg(test)]
mod node_admission_parity_tests;
#[cfg(feature = "node-settings-bench")]
#[doc(hidden)]
pub mod node_settings_bench;
#[cfg(test)]
mod pipeline_admission_corpus_tests;
#[cfg(test)]
mod pipeline_pg_test_support;
#[cfg(test)]
mod routing_tests;
#[cfg(feature = "graph-shaping-bench")]
#[doc(hidden)]
pub mod shaping_bench;
#[cfg(test)]
mod shaping_compiler_tests;
#[cfg(test)]
mod shaping_pg_tests;
#[cfg(test)]
mod shaping_property_tests;
mod split_out;
#[cfg(test)]
mod split_out_tests;
use elitea_agent_runtime::graph::state_modifier;
pub(crate) mod state_modifier_trace;
#[cfg(test)]
mod state_reducer_compiler_tests;
#[cfg(test)]
mod state_reducer_digest_tests;
#[cfg(test)]
mod state_reducer_parity_tests;
#[cfg(test)]
mod state_reducer_pg_tests;
pub(crate) use elitea_agent_runtime::graph::state_reducers;
pub(crate) mod static_pause;
#[cfg(test)]
mod static_pause_tests;
pub(crate) mod static_tool_pause;
pub(crate) use elitea_agent_runtime::graph::turn_checkpointer;
pub(crate) use elitea_agent_runtime::graph::yaml;

#[cfg(test)]
pub(crate) use agent::EliteaGraphAgent;
pub(crate) use agent::{
    PIPELINE_COMPLETED_CONTENT, PIPELINE_COMPLETED_METADATA_KEY, PIPELINE_COMPLETED_METADATA_VALUE,
    PIPELINE_REUSED_RESULT_METADATA_KEY, pipeline_completed_event, pipeline_result_event,
};
#[cfg(test)]
pub(crate) use application::APPLICATION_VISIT_STATE_KEY;
pub(crate) use application::{
    ApplicationExecutionError, PIPELINE_APPLICATION_HITL_SCHEMA, PipelineApplicationResolver,
    PipelineApplicationSelection, ResolvedApplicationParticipant,
};
pub(crate) use direct_tool::{
    DirectToolExecutionError, DirectToolNodeKind, DirectToolSelection, PipelineDirectToolResolver,
    ResolvedDirectTool, ScopedCallKind, scoped_pipeline_tool_context,
};
pub(crate) use llm::{
    LlmExecutionError, LlmExecutionInput, LlmNodeDefinition, LlmToolkitSelection,
    PipelineLlmAgentBinding, PipelineLlmAgentFactory, PipelineLlmReplayEnvelope,
    PipelineModelScope, PipelineToolGuard, prepare_pipeline_llm_replay,
};
#[cfg(test)]
pub(crate) use node_events::session_lock_tests;
pub(crate) use node_events::{
    PIPELINE_NODE_EVENT_SCOPE_STATE_KEY, PIPELINE_NODE_METADATA_KEY, PipelineNodeEventReceiver,
    PipelineNodeEventScope, PipelineNodeEventSender, PipelineNodeEventStreamingAgent,
    pipeline_node_event_channel,
};

pub use yaml::{
    ParallelBranchDefinition, ParallelConfigurationError, ParallelErrorPolicy,
    ParallelNodeDefinition, ParallelWaitPolicy,
};

#[cfg(test)]
pub(crate) use parallel::{
    AdkParallelBranchRuntime, DeferredBranchLeases, DurableParallelNode, MAX_PARENT_ROWS_PER_VISIT,
    ParallelBranchGraphFactory, ParallelBranchOutcome, ParallelBranchPause, ParallelBranchRuntime,
    ParallelBranchTerminal, ParallelDecision, ParallelOccurrenceCheckpointer, ParallelPauseCard,
    PreparedParallelBranch,
};
pub(crate) use parallel::{
    FANOUT_PARKED_SCHEMA, FanoutChildOrigin, OCCURRENCE_KEY, ParallelActivation,
    ParallelBranchExecution, ParallelCheckpointAppender, ParallelCheckpointAuthority,
    ParallelChildCheckpoint, ParallelChildCheckpointerFactory, ParallelChildOrigin,
    ParallelChildRequest, ParentHead, ParentSaveProbe, PreparedChildCheckpoint,
    holds_parallel_occurrence, is_parallel_resource_exhausted,
};
pub(crate) use printer::{PRINTER_PAUSE_METADATA_KEY, PrinterPauseMetadata};

pub(super) use code_runtime::CodeSandboxRuntime;
#[cfg(test)]
pub(super) use code_runtime::scope_capturing_code_runtime;
pub(super) use code_tool::SandboxAnalysisRunner;

//! Rebind only the frozen admitted participant and its existing capabilities.

use std::collections::BTreeMap;
use std::sync::Arc;

use ring::digest;

use super::{
    ApplicationExecutionError, NativePipelineApplicationParticipant,
    NativePipelineApplicationResolver, PipelineNodeEventSender,
};

impl NativePipelineApplicationResolver {
    pub(super) fn rebind_parallel_events(
        &self,
        events: &PipelineNodeEventSender,
    ) -> Result<Self, ApplicationExecutionError> {
        let nodes = self
            .nodes
            .iter()
            .map(|(node, (alias, participant))| {
                rebind_participant(participant, events)
                    .map(|participant| (node.clone(), (alias.clone(), participant)))
            })
            .collect::<Result<BTreeMap<_, _>, _>>()?;
        let participants = self
            .participants
            .iter()
            .map(|(alias, participant)| {
                rebind_participant(participant, events)
                    .map(|participant| (alias.clone(), participant))
            })
            .collect::<Result<BTreeMap<_, _>, _>>()?;
        let call_owners = self
            .call_owners
            .iter()
            .map(|(node, owner)| {
                (
                    node.clone(),
                    Arc::new(owner.with_parallel_events(events.clone())),
                )
            })
            .collect();
        Ok(Self {
            call_owners,
            nodes,
            participants,
        })
    }

    /// The same participants, their saved pipelines journaling through one
    /// fixed Parallel branch's family (FU-248). Only participants the run
    /// lent journals to are rebound.
    pub(super) fn rebind_branch_journals(
        &self,
        journals: &Arc<dyn crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        let rebind = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } if runtimes.has_direct_tool_recovery() => {
                NativePipelineApplicationParticipant::Pipeline {
                    definition: definition.clone(),
                    runtimes: runtimes.clone().with_branch_journals(journals),
                    events: events.clone(),
                    display_name: display_name.clone(),
                }
            }
            other => other.clone(),
        };
        Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (node.clone(), (alias.clone(), rebind(participant)))
                })
                .collect(),
            participants: self
                .participants
                .iter()
                .map(|(alias, participant)| (alias.clone(), rebind(participant)))
                .collect(),
        }
    }

    /// FU-358: bind a non-member pipeline-tool call's claim-fenced journal
    /// factory onto every nested saved pipeline subgraph beneath the tool,
    /// recursively. Saved-agent participants keep their own `tool_journals`
    /// authority so each nested tool call gets its own isolated call scope.
    pub(super) fn rebind_pipeline_tool_journals(
        &self,
        journals: &Arc<dyn crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        let rebind = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } => NativePipelineApplicationParticipant::Pipeline {
                definition: definition.clone(),
                runtimes: runtimes
                    .clone()
                    .with_nested_pipeline_tool_journals(journals),
                events: events.clone(),
                display_name: display_name.clone(),
            },
            other => other.clone(),
        };
        Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (node.clone(), (alias.clone(), rebind(participant)))
                })
                .collect(),
            participants: self
                .participants
                .iter()
                .map(|(alias, participant)| (alias.clone(), rebind(participant)))
                .collect(),
        }
    }

    /// FU-291 / D2a: the same participants, with the member's durable `/pt1:`
    /// admission bound recursively onto both `ScopedAgent` and nested
    /// `Pipeline` participants.
    pub(super) fn rebind_tool_pipelines(
        &self,
        admission: &Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>,
    ) -> Self {
        let rebind = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::ScopedAgent {
                tool,
                scope,
                fingerprint,
                member,
            } => NativePipelineApplicationParticipant::ScopedAgent {
                tool: Arc::clone(tool),
                scope: Arc::new(scope.with_tool_pipelines(Arc::clone(admission))),
                fingerprint: *fingerprint,
                member: member.clone(),
            },
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } => NativePipelineApplicationParticipant::Pipeline {
                definition: definition.clone(),
                runtimes: runtimes.clone().with_tool_pipelines(Arc::clone(admission)),
                events: events.clone(),
                display_name: display_name.clone(),
            },
            other @ NativePipelineApplicationParticipant::Agent(_) => other.clone(),
        };
        Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (node.clone(), (alias.clone(), rebind(participant)))
                })
                .collect(),
            participants: self
                .participants
                .iter()
                .map(|(alias, participant)| (alias.clone(), rebind(participant)))
                .collect(),
        }
    }

    /// W3-2b: the same participants, their root-level saved pipelines run by
    /// one root fan-out member; their Code names that member in its scope.
    /// `None` (C6) when no participant has a saved Code owner: the resolver
    /// is kept as is, nothing is rebuilt per branch.
    pub(super) fn rebind_saved_code_member(
        &self,
        member: &super::saved_code_child::SavedCodeFanoutMember,
    ) -> Option<Self> {
        let owned = |participant: &NativePipelineApplicationParticipant| {
            matches!(participant, NativePipelineApplicationParticipant::Pipeline { runtimes, .. }
                if runtimes.has_saved_code_owner())
        };
        if !self
            .nodes
            .values()
            .map(|(_, participant)| participant)
            .chain(self.participants.values())
            .any(owned)
        {
            return None;
        }
        let rebind = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } if runtimes.has_saved_code_owner() => {
                NativePipelineApplicationParticipant::Pipeline {
                    definition: definition.clone(),
                    runtimes: runtimes.clone().with_saved_code_member(member.clone()),
                    events: events.clone(),
                    display_name: display_name.clone(),
                }
            }
            other => other.clone(),
        };
        Some(Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (node.clone(), (alias.clone(), rebind(participant)))
                })
                .collect(),
            participants: self
                .participants
                .iter()
                .map(|(alias, participant)| (alias.clone(), rebind(participant)))
                .collect(),
        })
    }

    /// 5d-3: bind a registered saved-child scope provider onto every nested
    /// saved pipeline and scoped Agent participant beneath this resolver,
    /// recursively (SEC-5D3-05b).
    pub(super) fn rebind_saved_child_scope_provider(
        &self,
        provider: &Arc<dyn super::saved_child_scope_provider::SavedChildScopeProvider>,
    ) -> Self {
        let rebind = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                events,
                display_name,
            } => NativePipelineApplicationParticipant::Pipeline {
                definition: definition.clone(),
                runtimes: runtimes
                    .clone()
                    .with_saved_child_scope_provider(Arc::clone(provider)),
                events: events.clone(),
                display_name: display_name.clone(),
            },
            NativePipelineApplicationParticipant::ScopedAgent {
                tool,
                scope,
                fingerprint,
                member,
            } => NativePipelineApplicationParticipant::ScopedAgent {
                tool: Arc::clone(tool),
                scope: Arc::new(scope.with_saved_child_scope(Arc::clone(provider))),
                fingerprint: *fingerprint,
                member: member.clone(),
            },
            other @ NativePipelineApplicationParticipant::Agent(_) => other.clone(),
        };
        Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (node.clone(), (alias.clone(), rebind(participant)))
                })
                .collect(),
            participants: self
                .participants
                .iter()
                .map(|(alias, participant)| (alias.clone(), rebind(participant)))
                .collect(),
        }
    }

    /// 5d-3: bind Main's registered saved-child scope (`NestedHttp`, 0152) onto
    /// saved pipeline participants and scoped Agents run by a fan-out member.
    #[allow(
        clippy::too_many_lines,
        reason = "Keep Pipeline and ScopedAgent member scope binding side-by-side."
    )]
    pub(super) fn rebind_saved_http_member(
        &self,
        execution: &crate::agents::graph::ParallelBranchExecution,
        registrar: &Arc<dyn super::saved_child_scope_provider::SavedChildScopeRegistrar>,
        root_identity: &super::saved_child_scope_provider::SavedChildRootIdentity,
        parent_scope: Option<&Arc<dyn super::saved_child_scope_provider::SavedChildScopeProvider>>,
    ) -> Option<Self> {
        let ordinal = u32::try_from(execution.branch_ordinal()).ok()?;
        let item_count = u32::try_from(execution.family_size()).ok()?;
        let graph_step = execution.activation_step();
        if item_count == 0 || ordinal >= item_count {
            return None;
        }
        let has_target = |participant: &NativePipelineApplicationParticipant| match participant {
            NativePipelineApplicationParticipant::Pipeline { runtimes, .. } => runtimes
                .saved_http_owner()
                .is_some_and(|owner| owner.has_any_capability()),
            NativePipelineApplicationParticipant::ScopedAgent {
                fingerprint: Some(_),
                member: Some(member),
                ..
            } => {
                member.has_http_nodes()
                    || member.has_db_nodes()
                    || member.has_code_nodes()
                    || member.has_code_debug()
                    || member.has_code_workspace()
                    || member.has_platform_broker()
            }
            _ => false,
        };
        if !self
            .nodes
            .values()
            .map(|(_, participant)| participant)
            .any(has_target)
        {
            return None;
        }
        let rebind_node = |node_id: &str, participant: &NativePipelineApplicationParticipant| {
            if execution.owned_node() != node_id {
                return participant.clone();
            }
            match participant {
                NativePipelineApplicationParticipant::Pipeline {
                    definition,
                    runtimes,
                    events,
                    display_name,
                } => {
                    // Only bind a saved-child scope when the pipeline closure
                    // genuinely carries HTTP, DB, or Code capabilities; never
                    // synthesize an empty owner that falls back to `NestedHttp`.
                    let Some(child_owner) = runtimes
                        .saved_http_owner()
                        .filter(|owner| owner.has_any_capability())
                    else {
                        return participant.clone();
                    };
                    let purposes = child_owner.requested_purposes();
                    let provider: Arc<
                        dyn super::saved_child_scope_provider::SavedChildScopeProvider,
                    > = Arc::new(
                        super::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
                            Arc::clone(registrar),
                            parent_scope.cloned(),
                            root_identity,
                            execution.is_map_item(),
                            execution.activation_node_id(),
                            node_id,
                            graph_step,
                            ordinal,
                            execution.activation_root_thread_id(),
                            execution.branch_thread_id(),
                            &child_owner,
                            purposes,
                        ),
                    );
                    NativePipelineApplicationParticipant::Pipeline {
                        definition: definition.clone(),
                        runtimes: runtimes.clone().with_saved_child_scope_provider(provider),
                        events: events.clone(),
                        display_name: display_name.clone(),
                    }
                }
                NativePipelineApplicationParticipant::ScopedAgent {
                    tool,
                    scope,
                    fingerprint: Some(fingerprint),
                    member,
                } => {
                    let has_http = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_http_nodes,
                    );
                    let has_db = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_db_nodes,
                    );
                    let has_code_nodes = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_code_nodes,
                    );
                    let has_code_debug = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_code_debug,
                    );
                    let has_code_workspace = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_code_workspace,
                    );
                    let has_platform_broker = member.as_ref().is_some_and(
                        crate::agents::application_tools::ScopedAgentMember::has_platform_broker,
                    );
                    let agent_owner = super::saved_child_scope_provider::SavedChildHttpOwner::new(
                        fingerprint.application_id(),
                        fingerprint.version_id(),
                        &fingerprint.definition_digest(),
                        std::collections::BTreeSet::new(),
                    )
                    .with_action_kinds(has_http, has_db)
                    .with_code_capabilities(
                        has_code_nodes,
                        has_code_debug,
                        has_code_workspace,
                        has_platform_broker,
                    );
                    if !agent_owner.has_any_capability() {
                        return participant.clone();
                    }
                    let purposes = agent_owner.requested_purposes();
                    let provider: Arc<
                        dyn super::saved_child_scope_provider::SavedChildScopeProvider,
                    > = Arc::new(
                        super::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
                            Arc::clone(registrar),
                            parent_scope.cloned(),
                            root_identity,
                            execution.is_map_item(),
                            execution.activation_node_id(),
                            node_id,
                            graph_step,
                            ordinal,
                            execution.activation_root_thread_id(),
                            execution.branch_thread_id(),
                            &agent_owner,
                            purposes,
                        ),
                    );
                    NativePipelineApplicationParticipant::ScopedAgent {
                        tool: Arc::clone(tool),
                        scope: Arc::new(scope.with_saved_child_scope(provider)),
                        fingerprint: Some(*fingerprint),
                        member: member.clone(),
                    }
                }
                other => other.clone(),
            }
        };
        Some(Self {
            call_owners: self.call_owners.clone(),
            nodes: self
                .nodes
                .iter()
                .map(|(node, (alias, participant))| {
                    (
                        node.clone(),
                        (alias.clone(), rebind_node(node, participant)),
                    )
                })
                .collect(),
            participants: self.participants.clone(),
        })
    }

    pub(super) fn parallel_participant_digest(
        &self,
        node: &str,
    ) -> Result<[u8; 32], ApplicationExecutionError> {
        if !self.call_owners.contains_key(node) {
            return Err(ApplicationExecutionError::Unavailable);
        }
        let (_, participant) = self
            .nodes
            .get(node)
            .ok_or(ApplicationExecutionError::Unavailable)?;
        let (application_id, version_id, definition_digest) = match participant {
            NativePipelineApplicationParticipant::Pipeline {
                definition,
                runtimes,
                ..
            } => {
                let revision = runtimes
                    .checkpoint_catalog()
                    .and_then(|catalog| catalog.root.as_ref())
                    .filter(|revision| {
                        revision.application_id.is_valid()
                            && revision.version_id.is_valid()
                            && revision.definition_digest == definition.definition_digest()
                    })
                    .ok_or(ApplicationExecutionError::Unavailable)?;
                (
                    revision.application_id,
                    revision.version_id,
                    revision.definition_digest,
                )
            }
            NativePipelineApplicationParticipant::ScopedAgent {
                fingerprint: Some(fingerprint),
                ..
            } => (
                fingerprint.application_id(),
                fingerprint.version_id(),
                fingerprint.definition_digest(),
            ),
            NativePipelineApplicationParticipant::ScopedAgent {
                fingerprint: None, ..
            }
            | NativePipelineApplicationParticipant::Agent(_) => {
                return Err(ApplicationExecutionError::Unavailable);
            }
        };
        let mut digest = digest::Context::new(&digest::SHA256);
        digest.update(b"elitea.graph.parallel.saved-participant.v1\0");
        // The canonical GUID text, 36 bytes each.
        digest.update(application_id.to_string().as_bytes());
        digest.update(version_id.to_string().as_bytes());
        digest.update(&definition_digest);
        let mut result = [0; 32];
        result.copy_from_slice(digest.finish().as_ref());
        Ok(result)
    }
}

fn rebind_participant(
    participant: &NativePipelineApplicationParticipant,
    events: &PipelineNodeEventSender,
) -> Result<NativePipelineApplicationParticipant, ApplicationExecutionError> {
    Ok(match participant {
        NativePipelineApplicationParticipant::Pipeline {
            definition,
            runtimes,
            display_name,
            ..
        } => NativePipelineApplicationParticipant::Pipeline {
            definition: definition.clone(),
            runtimes: runtimes.clone().with_parallel_events(events.clone())?,
            events: events.clone(),
            display_name: display_name.clone(),
        },
        // T-2A3: each fan-out member is its own invocation of the saved Agent,
        // with its own event channel (a Map runs one node as N concurrent
        // items, like LangGraph `Send`); the built Agent stays shared.
        NativePipelineApplicationParticipant::ScopedAgent {
            tool,
            scope,
            fingerprint,
            member,
        } => {
            let (tool, scope) = match (member, scope.applications.resume_coordinator()) {
                (Some(member), Some(resume)) => {
                    let (tool, projection, member_events) =
                        member.bind(scope.applications.presentation_catalog(), resume);
                    let scope =
                        scope.for_member(events.clone(), Arc::new(projection), member_events);
                    (tool, scope)
                }
                _ => (Arc::clone(tool), scope.with_parallel_events(events.clone())),
            };
            NativePipelineApplicationParticipant::ScopedAgent {
                tool,
                scope: Arc::new(scope),
                fingerprint: *fingerprint,
                member: member.clone(),
            }
        }
        NativePipelineApplicationParticipant::Agent(_) => {
            return Err(ApplicationExecutionError::Unavailable);
        }
    })
}

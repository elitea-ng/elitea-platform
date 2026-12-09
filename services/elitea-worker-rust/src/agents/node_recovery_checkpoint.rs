//! Exact pending Code frontier and independently fenced node attempt journal.

use crate::agents::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt;
use crate::agents::graph::node_recovery_runtime::{NodeAttemptActivation, NodeAttemptJournal};

/// Returned only by frozen graph admission plus current root/journal inspection.
/// No start method, credential, invocation permit or business state is exposed.
pub(crate) struct OpenedNodeRecoveryVisit {
    pub(crate) activation: NodeAttemptActivation,
    pub(crate) journal: NodeAttemptJournal,
    checkpoint: super::session::ValidatedModelCheckpoint,
    receipt: NodeRecoveryRequiredReceipt,
    context: adk_rust::graph::NodeContext,
    projector: Option<std::sync::Arc<dyn super::graph::node_recovery_runtime::NodeResultRecovery>>,
}
impl OpenedNodeRecoveryVisit {
    pub(crate) async fn advance_no_effect_receipt(
        &mut self,
        receipt: NodeRecoveryRequiredReceipt,
    ) -> Result<(), adk_rust::graph::GraphError> {
        if !receipt.validate()
            || self.receipt.activation_id != receipt.activation_id
            || self.receipt.node_id != receipt.node_id
            || self.receipt.graph_thread != receipt.graph_thread
            || self.receipt.step != receipt.step
            || self.receipt.attempt != receipt.attempt
            || self.receipt.journal_revision.checked_add(1) != Some(receipt.journal_revision)
        {
            return Err(super::graph::node_recovery_runtime::recovery_error(
                "pipeline.node_recovery.continuation_mismatch",
            ));
        }
        self.journal
            .verify_pending_receipt(&self.activation, &receipt)
            .await?;
        self.receipt = receipt;
        Ok(())
    }
    pub(super) fn inspected(
        activation: NodeAttemptActivation,
        journal: NodeAttemptJournal,
        checkpoint: super::session::ValidatedModelCheckpoint,
        receipt: NodeRecoveryRequiredReceipt,
        context: adk_rust::graph::NodeContext,
        projector: Option<
            std::sync::Arc<dyn super::graph::node_recovery_runtime::NodeResultRecovery>,
        >,
    ) -> Self {
        Self {
            activation,
            journal,
            checkpoint,
            receipt,
            context,
            projector,
        }
    }
    pub(crate) fn matches_receipt(&self, receipt: &NodeRecoveryRequiredReceipt) -> bool {
        self.receipt == *receipt
    }
    pub(crate) fn checkpoint(&self) -> &super::session::ValidatedModelCheckpoint {
        &self.checkpoint
    }
    pub(crate) fn into_checkpoint(self) -> super::session::ValidatedModelCheckpoint {
        self.checkpoint
    }
    pub(crate) fn result_projection(
        &self,
    ) -> (
        &adk_rust::graph::NodeContext,
        Option<&dyn super::graph::node_recovery_runtime::NodeResultRecovery>,
    ) {
        (&self.context, self.projector.as_deref())
    }

    #[cfg(test)]
    pub(crate) fn for_test(
        receipt: NodeRecoveryRequiredReceipt,
        lease: std::sync::Arc<dyn crate::state::StateWriterLease>,
    ) -> Self {
        use std::collections::BTreeSet;
        use std::sync::Arc;
        let context = adk_rust::graph::NodeContext::new(
            adk_rust::graph::State::new(),
            adk_rust::graph::ExecutionConfig::new(&receipt.graph_thread),
            usize::try_from(receipt.step).expect("step fits usize"),
        );
        let activation = NodeAttemptActivation::from_context(&receipt.node_id, [1; 32], &context)
            .expect("activation");
        let policy = super::graph::node_recovery::NodeRecoveryPolicy::admit(
            3,
            BTreeSet::from([super::graph::node_recovery::RetryCondition::DependencyUnavailable]),
            Some(super::graph::node_recovery::NodeBackoff {
                initial_ms: 10,
                maximum_ms: 50,
                multiplier: 2,
            }),
            Some(1000),
            None,
        )
        .expect("policy");
        let journal = NodeAttemptJournal::bound(
            Arc::new(TestMemAppender::default()),
            lease,
            "node-journal".to_owned(),
            [1; 32],
            policy,
        );
        Self {
            activation,
            journal,
            checkpoint: super::session::ValidatedModelCheckpoint::test_evidence(
                "test-exec".to_owned(),
                1,
            ),
            receipt,
            context,
            projector: None,
        }
    }

    #[cfg(test)]
    pub(crate) async fn for_test_resumable(
        lease: std::sync::Arc<dyn crate::state::StateWriterLease>,
        execution_id: String,
        generation: u64,
        graph_thread: &str,
        node_id: &str,
        now_ms: u64,
    ) -> (Self, NodeRecoveryRequiredReceipt) {
        let mut visit = Self::for_test(
            NodeRecoveryRequiredReceipt {
                schema: super::graph::node_recovery_receipt::NODE_RECOVERY_RECEIPT_SCHEMA
                    .to_owned(),
                activation_id: "11".repeat(32),
                journal_revision: 1,
                graph_thread: graph_thread.to_owned(),
                node_id: node_id.to_owned(),
                step: 0,
                attempt: 1,
                failure_class: super::graph::node_recovery::NodeFailureClass::DependencyUnavailable,
                stop_reason: super::graph::node_recovery::StopReason::OperatorApprovalRequired,
                replay_safety: super::graph::node_recovery::ReplaySafety::NoExternalEffect,
                allowed_actions: vec![
                    super::graph::node_recovery_receipt::NodeRecoveryAction::Retry,
                ],
            },
            lease.clone(),
        );
        let policy = super::graph::node_recovery::NodeRecoveryPolicy::admit(
            3,
            std::collections::BTreeSet::from([
                super::graph::node_recovery::RetryCondition::DependencyUnavailable,
            ]),
            Some(super::graph::node_recovery::NodeBackoff {
                initial_ms: 10,
                maximum_ms: 50,
                multiplier: 2,
            }),
            Some(60_000),
            None,
        )
        .expect("policy")
        .with_retry_mode(super::graph::node_recovery::NodeRetryMode::Operator)
        .expect("operator retry mode");
        let journal = NodeAttemptJournal::bound(
            std::sync::Arc::new(TestMemAppender::default()),
            lease,
            format!("{graph_thread}:journal"),
            [1; 32],
            policy,
        );
        let receipt = journal
            .seed_operator_retry_pending_for_tests(&visit.activation, now_ms)
            .await
            .expect("seed failed attempt");
        visit.journal = journal;
        visit.checkpoint =
            super::session::ValidatedModelCheckpoint::test_evidence(execution_id, generation);
        visit.receipt = receipt.clone();
        (visit, receipt)
    }
}

#[cfg(test)]
#[derive(Default)]
struct TestMemAppender(adk_rust::graph::MemoryCheckpointer);

#[cfg(test)]
#[async_trait::async_trait]
impl adk_rust::graph::Checkpointer for TestMemAppender {
    async fn save(
        &self,
        checkpoint: &adk_rust::graph::Checkpoint,
    ) -> Result<String, adk_rust::graph::GraphError> {
        self.0.save(checkpoint).await
    }
    async fn load(
        &self,
        thread: &str,
    ) -> Result<Option<adk_rust::graph::Checkpoint>, adk_rust::graph::GraphError> {
        self.0.load(thread).await
    }
    async fn load_by_id(
        &self,
        id: &str,
    ) -> Result<Option<adk_rust::graph::Checkpoint>, adk_rust::graph::GraphError> {
        self.0.load_by_id(id).await
    }
    async fn list(
        &self,
        thread: &str,
    ) -> Result<Vec<adk_rust::graph::Checkpoint>, adk_rust::graph::GraphError> {
        self.0.list(thread).await
    }
    async fn delete(&self, thread: &str) -> Result<(), adk_rust::graph::GraphError> {
        self.0.delete(thread).await
    }
    async fn prune(
        &self,
        thread: &str,
        policy: &adk_rust::graph::checkpoint::RetentionPolicy,
    ) -> Result<usize, adk_rust::graph::GraphError> {
        self.0.prune(thread, policy).await
    }
}

#[cfg(test)]
#[async_trait::async_trait]
impl super::graph::ParallelCheckpointAppender for TestMemAppender {
    async fn append_after(
        &self,
        _expected: Option<&adk_rust::graph::Checkpoint>,
        candidate: &adk_rust::graph::Checkpoint,
    ) -> Result<String, adk_rust::graph::GraphError> {
        use adk_rust::graph::Checkpointer as _;
        self.0.save(candidate).await
    }
}

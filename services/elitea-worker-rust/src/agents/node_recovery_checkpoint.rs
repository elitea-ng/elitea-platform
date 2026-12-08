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
        use adk_rust::graph::Checkpointer as _;
        use std::collections::BTreeSet;
        use std::sync::Arc;
        #[derive(Default)]
        struct MemAppender(adk_rust::graph::MemoryCheckpointer);
        #[async_trait::async_trait]
        impl adk_rust::graph::Checkpointer for MemAppender {
            async fn save(
                &self,
                checkpoint: &adk_rust::graph::Checkpoint,
            ) -> Result<String, adk_rust::graph::GraphError> {
                self.0.save(checkpoint).await
            }
            async fn load(
                &self,
                thread: &str,
            ) -> Result<Option<adk_rust::graph::Checkpoint>, adk_rust::graph::GraphError>
            {
                self.0.load(thread).await
            }
            async fn load_by_id(
                &self,
                id: &str,
            ) -> Result<Option<adk_rust::graph::Checkpoint>, adk_rust::graph::GraphError>
            {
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
        #[async_trait::async_trait]
        impl super::graph::ParallelCheckpointAppender for MemAppender {
            async fn append_after(
                &self,
                _expected: Option<&adk_rust::graph::Checkpoint>,
                candidate: &adk_rust::graph::Checkpoint,
            ) -> Result<String, adk_rust::graph::GraphError> {
                self.0.save(candidate).await
            }
        }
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
            Arc::new(MemAppender::default()),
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
}

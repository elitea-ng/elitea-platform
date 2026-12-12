//! Every tool call of the root agent runs under its call id, so a control
//! that refuses it records the typed kind for the person's blocked notice
//! (ADR-0058 decision 10, story E6.9, #2681;
//! [`elitea_agent_runtime::tool_notice`]).
//!
//! [`NoticeToolset`] wraps each toolset the agent binds; its tools forward
//! every method unchanged and run `execute` inside
//! [`elitea_agent_runtime::tool_notice::call`]. The event projector holds
//! the same [`ToolNotices`] and takes the kind when it projects the call.

use std::sync::Arc;

use adk_rust::{LlmRequest, ReadonlyContext, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use elitea_agent_runtime::tool_notice::ToolNotices;
use serde_json::Value;

/// `toolsets` wrapped so every call runs under its call id (ADR-0058 E6.9),
/// and the record their refusals go to, for the run's projector.
pub(crate) fn with_notices(
    toolsets: Vec<Arc<dyn Toolset>>,
) -> (Vec<Arc<dyn Toolset>>, Arc<ToolNotices>) {
    let notices = ToolNotices::new();
    (wrap_toolsets(toolsets, &notices), notices)
}

/// `toolsets`, each wrapped so its calls record their refusal in `notices`.
pub(crate) fn wrap_toolsets(
    toolsets: Vec<Arc<dyn Toolset>>,
    notices: &Arc<ToolNotices>,
) -> Vec<Arc<dyn Toolset>> {
    toolsets
        .into_iter()
        .map(|inner| {
            Arc::new(NoticeToolset {
                inner,
                notices: Arc::clone(notices),
            }) as Arc<dyn Toolset>
        })
        .collect()
}

struct NoticeToolset {
    inner: Arc<dyn Toolset>,
    notices: Arc<ToolNotices>,
}

#[async_trait]
impl Toolset for NoticeToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        self.inner.tools(context).await.map(|tools| {
            tools
                .into_iter()
                .map(|inner| {
                    Arc::new(NoticeTool {
                        inner,
                        notices: Arc::clone(&self.notices),
                    }) as Arc<dyn Tool>
                })
                .collect()
        })
    }

    async fn process_llm_request(
        &self,
        context: Arc<dyn ReadonlyContext>,
        request: &mut LlmRequest,
    ) -> adk_rust::Result<()> {
        self.inner.process_llm_request(context, request).await
    }
}

struct NoticeTool {
    inner: Arc<dyn Tool>,
    notices: Arc<ToolNotices>,
}

#[async_trait]
impl Tool for NoticeTool {
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn description(&self) -> &str {
        self.inner.description()
    }
    fn declaration(&self) -> Value {
        self.inner.declaration()
    }
    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }
    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }
    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }
    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }
    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }
    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }
    fn is_read_only(&self) -> bool {
        self.inner.is_read_only()
    }
    fn is_concurrency_safe(&self) -> bool {
        self.inner.is_concurrency_safe()
    }
    fn is_agent_delegation(&self) -> bool {
        self.inner.is_agent_delegation()
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let call_id = context.function_call_id().to_owned();
        // A refusal is the call's own: a resumed turn that reuses the id
        // starts with none.
        let _ = self.notices.take(&call_id);
        if self.inner.is_agent_delegation() {
            // A delegation runs another agent in this task: a refusal inside
            // it is the callee's, never this call's, so it gets no scope.
            return self.inner.execute(context, arguments).await;
        }
        elitea_agent_runtime::tool_notice::call(
            Arc::clone(&self.notices),
            &call_id,
            self.inner.execute(context, arguments),
        )
        .await
    }
}

#[cfg(test)]
#[path = "tool_notices_tests.rs"]
mod tests;

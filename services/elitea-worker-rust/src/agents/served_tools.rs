//! Tells the tool-call metric which tools a toolkit or an MCP server serves.
//!
//! Toolkit and MCP tools carry operator-chosen names, so the name alone says
//! nothing about the kind of tool. A wrapped toolset records each tool name it
//! lists with its class; the metric label stays the class (`toolkit`, `mcp`),
//! never the tool or the server.

use std::sync::Arc;

use adk_rust::{LlmRequest, ReadonlyContext, Tool, Toolset};
use async_trait::async_trait;

use crate::metrics::{ToolClass, note_served_tool};

struct ServedToolset {
    class: ToolClass,
    inner: Arc<dyn Toolset>,
}

#[async_trait]
impl Toolset for ServedToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        let tools = self.inner.tools(context).await?;
        for tool in &tools {
            note_served_tool(self.class, tool.name());
        }
        Ok(tools)
    }

    /// A toolset can add guidance to every model request; the wrapper must
    /// not drop it.
    async fn process_llm_request(
        &self,
        context: Arc<dyn ReadonlyContext>,
        request: &mut LlmRequest,
    ) -> adk_rust::Result<()> {
        self.inner.process_llm_request(context, request).await
    }
}

/// Wrap `toolsets` so the tools they list count under `class` in the
/// worker's tool-call metric.
pub(crate) fn served_as(
    class: ToolClass,
    toolsets: Vec<Arc<dyn Toolset>>,
) -> Vec<Arc<dyn Toolset>> {
    toolsets
        .into_iter()
        .map(|inner| Arc::new(ServedToolset { class, inner }) as Arc<dyn Toolset>)
        .collect()
}

#[cfg(test)]
mod tests {
    use adk_rust::tool::{BasicToolset, SimpleToolContext};

    use super::*;
    use crate::metrics::tool_class;

    struct Named(&'static str);

    #[async_trait]
    impl Tool for Named {
        fn name(&self) -> &str {
            self.0
        }
        fn description(&self) -> &'static str {
            "fixture"
        }
        async fn execute(
            &self,
            _context: Arc<dyn adk_rust::ToolContext>,
            _args: serde_json::Value,
        ) -> adk_rust::Result<serde_json::Value> {
            Ok(serde_json::Value::Null)
        }
    }

    /// A toolset that adds a line of guidance to each model request.
    struct Guiding;

    #[async_trait]
    impl Toolset for Guiding {
        fn name(&self) -> &'static str {
            "guiding"
        }
        async fn tools(
            &self,
            _context: Arc<dyn ReadonlyContext>,
        ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
            Ok(Vec::new())
        }
        async fn process_llm_request(
            &self,
            _context: Arc<dyn ReadonlyContext>,
            request: &mut LlmRequest,
        ) -> adk_rust::Result<()> {
            request
                .contents
                .push(adk_rust::Content::new("user").with_text("toolset guidance"));
            Ok(())
        }
    }

    #[tokio::test]
    async fn the_wrapper_forwards_the_toolsets_request_guidance() {
        for class in [ToolClass::Toolkit, ToolClass::Mcp] {
            let wrapped = served_as(class, vec![Arc::new(Guiding) as Arc<dyn Toolset>]);
            let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("fixture"));
            let mut request = LlmRequest::new("fixture-model", Vec::new());
            wrapped[0]
                .process_llm_request(context, &mut request)
                .await
                .expect("guidance");
            assert_eq!(request.contents.len(), 1, "{class:?}");
        }
    }

    #[tokio::test]
    async fn a_listed_tool_is_classed_by_the_wrapper_that_served_it() {
        for (class, name) in [
            (ToolClass::Toolkit, "served_wrapper_toolkit_tool"),
            (ToolClass::Mcp, "served_wrapper_mcp_tool"),
        ] {
            assert_eq!(tool_class(name), ToolClass::Other, "before it is listed");
            let inner: Arc<dyn Toolset> = Arc::new(BasicToolset::new(
                "fixture",
                vec![Arc::new(Named(name)) as Arc<dyn Tool>],
            ));
            let wrapped = served_as(class, vec![inner]);
            assert_eq!(wrapped[0].name(), "fixture");
            let context: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("fixture"));
            let tools = wrapped[0].tools(context).await.expect("tools");
            assert_eq!(tools[0].name(), name);
            assert_eq!(tool_class(name), class);
        }
    }
}

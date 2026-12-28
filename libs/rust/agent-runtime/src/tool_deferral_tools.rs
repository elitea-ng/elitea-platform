//! The two tools of tools on demand (ADR-0073 decision 1) and the state they
//! share with the model facade.
//!
//! Every assembly path binds [`READ_TOOLS`] and [`CALL_TOOL`] beside the
//! agent's other tools, because the agent loop answers a call of an unbound
//! name with "tool not found". The model facade decides for each request
//! which tools are deferred ([`crate::tool_deferral::defer_request`]) and
//! records the plan of the request in the run's [`ToolSurfaceControl`]; these
//! tools read it, so a name resolves against the tools of the latest request
//! of this agent and never against everything the run has bound.
//!
//! A valid `call_tool` never reaches [`CallTool`]: the facade replaces it with
//! the call of the real tool when the model's answer is read. What reaches it
//! is a call that was refused, and it answers with the reason. Nothing runs.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex, PoisonError};

use adk_core::{Tool, ToolContext, Toolset};
use adk_tool::BasicToolset;
use async_trait::async_trait;
use serde_json::{Value, json};

use crate::tool_deferral::{
    CALL_TOOL, CALL_TOOL_DESCRIPTION, DeferralSettings, READ_TOOLS, READ_TOOLS_DESCRIPTION,
    TOOLSET_NAME, ToolPlan, call_tool_parameters, read_tools_parameters,
};

/// What one agent's model facade and its two tools share: the group (toolkit
/// or module) of each bound tool, the settings of the decision, and the plan
/// of the latest model request.
#[derive(Debug)]
pub struct ToolSurfaceControl {
    groups: BTreeMap<String, String>,
    settings: DeferralSettings,
    plan: Mutex<Option<Arc<ToolPlan>>>,
}

impl ToolSurfaceControl {
    /// A control with no request yet. `groups` maps each bound tool's name
    /// to its toolkit or module.
    #[must_use]
    pub fn new(groups: BTreeMap<String, String>, settings: DeferralSettings) -> Arc<Self> {
        Arc::new(Self {
            groups,
            settings,
            plan: Mutex::new(None),
        })
    }

    /// The toolkit or module of each bound tool.
    #[must_use]
    pub const fn groups(&self) -> &BTreeMap<String, String> {
        &self.groups
    }

    /// The settings of the decision.
    #[must_use]
    pub const fn settings(&self) -> &DeferralSettings {
        &self.settings
    }

    /// The plan of the model request just sent (`None`: nothing deferred).
    pub fn record(&self, plan: Option<Arc<ToolPlan>>) {
        *self.plan.lock().unwrap_or_else(PoisonError::into_inner) = plan;
    }

    /// The plan of the latest model request.
    #[must_use]
    pub fn current(&self) -> Option<Arc<ToolPlan>> {
        self.plan
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    /// The two tools as one toolset.
    #[must_use]
    pub fn toolset(self: &Arc<Self>) -> Arc<dyn Toolset> {
        let tools: Vec<Arc<dyn Tool>> = vec![
            Arc::new(ReadTools {
                control: Arc::clone(self),
            }),
            Arc::new(CallTool {
                control: Arc::clone(self),
            }),
        ];
        Arc::new(BasicToolset::new(TOOLSET_NAME, tools))
    }
}

struct ReadTools {
    control: Arc<ToolSurfaceControl>,
}

#[async_trait]
impl Tool for ReadTools {
    fn name(&self) -> &str {
        READ_TOOLS
    }

    fn description(&self) -> &str {
        READ_TOOLS_DESCRIPTION
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(read_tools_parameters())
    }

    // It changes nothing and reaches no outside system.
    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        Ok(self.control.current().map_or_else(
            || {
                json!({
                    "error": "every tool is already in your tool list",
                    "hint": "Nothing was read.",
                })
            },
            |plan| plan.read(&args),
        ))
    }
}

struct CallTool {
    control: Arc<ToolSurfaceControl>,
}

#[async_trait]
impl Tool for CallTool {
    fn name(&self) -> &str {
        CALL_TOOL
    }

    fn description(&self) -> &str {
        CALL_TOOL_DESCRIPTION
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(call_tool_parameters())
    }

    // A call that was refused runs nothing, so it is safe to run beside
    // others.
    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(&self, _ctx: Arc<dyn ToolContext>, args: Value) -> adk_core::Result<Value> {
        Ok(self.control.current().map_or_else(
            || {
                json!({
                    "error": "every tool is already in your tool list: call it by its name",
                    "hint": "Nothing ran.",
                })
            },
            |plan| plan.refusal_for(&args),
        ))
    }
}

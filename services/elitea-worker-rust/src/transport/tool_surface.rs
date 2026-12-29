//! What one model request carries of the tool surface (ADR-0073, story 2).
//!
//! Every request carries a definition of each tool: name, description and
//! argument schema. They cost the model prompt tokens before the user's text,
//! so each request records three numbers beside its tool count: the tools the
//! run has bound, the tools this request sends, and the bytes of the
//! definitions. Both model facades take them where a request starts: they go
//! to the request's span and its `agent_model_request_started` log line, and
//! the bytes to the `elitea_worker_model_request_tool_definition_bytes`
//! histogram.
//!
//! A request can leave tools out (ADR-0073 decision 1): the deferred tools
//! are one line each in an index that goes into the instructions, and the two
//! tools `read_tools` and `call_tool` carry the rest. [`prepare`] is the one
//! place where that is decided, for both model facades, before a request is
//! encoded and before it is measured. [`AdmittedTools`] reads the calls of the
//! answer against the same decision.
//!
//! The size of one definition is its function declaration as the chat
//! completions wire carries it, `{"type":"function","function":{name,
//! description, parameters}}`, before a provider's schema rewrite. The size
//! tests of the whole surface count the same way ([`tool_deferral::definition_bytes`]).

use std::borrow::Cow;
use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use adk_rust::LlmRequest;
use elitea_agent_runtime::tool_deferral::{self, CallOutcome, ToolPlan};
use elitea_agent_runtime::tool_deferral_tools::{self, ToolSurfaceControl};
use serde_json::Value;

use super::openai_compatible_facade::ModelFacadeInvocation;

/// The tool surface of one model request.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct ToolSurface {
    /// Tools the run has bound.
    pub(crate) bound: usize,
    /// Tools this request carries.
    pub(crate) sent: usize,
    /// Bytes of the definitions this request carries.
    pub(crate) bytes: usize,
}

impl ToolSurface {
    /// The surface of a request whose `tools` are the declarations it sends.
    pub(crate) fn of(declarations: &HashMap<String, Value>) -> Self {
        Self {
            bound: declarations.len(),
            sent: declarations.len(),
            bytes: declarations
                .iter()
                .map(|(name, declaration)| declaration_bytes(name, declaration))
                .sum(),
        }
    }

    /// Record the request's bytes on the process-wide metrics.
    pub(crate) fn record(self) {
        crate::metrics::global().model_request_tools(self.bytes);
    }
}

/// Bytes of one declaration as a request's `tools` holds it (`name`, and
/// `description` and `parameters` inside the declaration).
pub(crate) fn declaration_bytes(name: &str, declaration: &Value) -> usize {
    tool_deferral::declaration_bytes(name, declaration)
}

/// The tools a request admits in the answer, and what a call of the answer
/// is read against (ADR-0073 decision 1).
#[derive(Clone, Debug, Default)]
pub(crate) struct AdmittedTools {
    names: HashSet<String>,
    plan: Option<Arc<ToolPlan>>,
    /// Where the run notes how each call was produced.
    record: Option<Arc<tool_deferral::CallRecord>>,
    /// The run's control, which gives out the corrections for a call that
    /// was written as text.
    control: Option<Arc<ToolSurfaceControl>>,
    /// The id of a correction the answer may make: unique to the request's
    /// place in the history, and the same when the run is resumed.
    id_seed: String,
}

impl From<HashSet<String>> for AdmittedTools {
    fn from(names: HashSet<String>) -> Self {
        Self {
            names,
            plan: None,
            record: None,
            control: None,
            id_seed: String::new(),
        }
    }
}

impl AdmittedTools {
    /// Whether the answer may call `name`: a tool of the request, direct or
    /// deferred.
    pub(crate) fn contains(&self, name: &str) -> bool {
        self.names.contains(name)
    }

    /// The name a call is read as. A request that defers tools lists them under
    /// a group, and a small model may write the group in front (`group:name`).
    /// That is the tool only by the rule `call_tool` uses: the group is the one
    /// that holds the tool in this request. Any other name stays as written.
    pub(crate) fn salvage_name(&self, name: String) -> String {
        let Some(plan) = &self.plan else {
            return name;
        };
        if self.names.contains(&name) {
            return name;
        }
        match plan.tool_of_grouped_name(&name) {
            Some(tool) if self.names.contains(&tool) => {
                tracing::info!(
                    event = "model_tool_name_group_dropped",
                    tool_name = %tool_deferral::noted_name(&tool),
                    "a call named its tool with its group in front; it was read as the tool"
                );
                tool
            }
            _ => name,
        }
    }

    /// Whether the request offered `call_tool`: only then can an answer that
    /// writes a call as text be taken for one.
    pub(crate) fn offers_call_tool(&self) -> bool {
        self.plan.is_some() && self.names.contains(tool_deferral::CALL_TOOL)
    }

    /// The text of an answer, when all of it is a call written as text and
    /// the run still has a correction: the refused `call_tool` that takes
    /// its place. Nothing in the text runs.
    pub(crate) fn correction_for(&self, text: &str) -> Option<adk_rust::Part> {
        let control = self.control.as_ref()?;
        // `call_tool` and `read_tools` are always a call; the name of another
        // tool only once this run has used the two.
        let names_a_call = |name: &str| {
            name == tool_deferral::CALL_TOOL
                || name == tool_deferral::READ_TOOLS
                || (control.surface_used() && self.contains(name))
        };
        if !self.offers_call_tool() || !super::text_call::is_written_call(text, &names_a_call) {
            return None;
        }
        let number = control.take_text_correction()?;
        tracing::warn!(
            event = "model_call_written_as_text",
            correction = number,
            "an answer was a call written as text; it is replaced by a correction"
        );
        Some(super::text_call::correction_call(&self.id_seed))
    }

    /// Set the id of the correction this request's answer may make, from the
    /// run's execution and the length of the history it is sent: the same on a
    /// resume, and never the id of an earlier turn's call.
    pub(crate) fn with_id_seed(mut self, execution_id: &str, history_len: usize) -> Self {
        self.id_seed = format!("call-{execution_id}-{history_len}");
        self
    }

    /// Read one admitted call. A valid `call_tool` becomes the call of the
    /// real tool, with its id kept elsewhere; a refused one passes on as
    /// `call_tool`, which answers with the reason and runs nothing. A name the
    /// request does not hold raises the security signal it raises today.
    pub(crate) fn read_call(&self, id: &str, name: String, args: Value) -> (String, Value) {
        let Some(plan) = &self.plan else {
            return (name, args);
        };
        if let Some(control) = &self.control
            && (name == tool_deferral::READ_TOOLS || name == tool_deferral::CALL_TOOL)
        {
            control.note_surface_used();
        }
        let outcome = plan.resolve_call_with(&name, &args, &|tool| {
            self.control
                .as_ref()
                .is_none_or(|control| control.definition_read(tool))
        });
        if let Some(record) = &self.record {
            // How the model produced it, for writing the history back exactly:
            // under the name the call has in the history.
            match &outcome {
                CallOutcome::Replace { name: real, .. } => {
                    record.note(id, real, tool_deferral::Original::Replaced(args.clone()));
                }
                CallOutcome::RefuseAs { .. } => {
                    record.note(
                        id,
                        tool_deferral::CALL_TOOL,
                        tool_deferral::Original::Direct,
                    );
                }
                _ => record.note(id, &name, tool_deferral::Original::Direct),
            }
        }
        match outcome {
            CallOutcome::Keep => (name, args),
            CallOutcome::RefuseAs { args: wrapped } => {
                tracing::warn!(
                    event = "model_tool_call_refused",
                    asked_tool = %tool_deferral::noted_name(&name),
                    "a call of a tool whose definition was not read did not fit it; nothing ran"
                );
                (tool_deferral::CALL_TOOL.to_owned(), wrapped)
            }
            CallOutcome::Replace { name: real, args } => {
                tracing::info!(
                    event = "model_tool_call_replaced",
                    tool_name = %tool_deferral::noted_name(&real),
                    "a call_tool call was read as the call of the tool it names"
                );
                (real, args)
            }
            CallOutcome::Refuse { undeclared } => {
                if let Some(unknown) = undeclared {
                    super::model_facade::signal_undeclared_call(&unknown);
                }
                // The trace names the tool that was asked for when this request
                // holds it, and says plainly when it does not.
                let asked = args
                    .get("name")
                    .and_then(Value::as_str)
                    .filter(|asked| plan.knows(asked))
                    .map(tool_deferral::noted_name);
                tracing::warn!(
                    event = "model_tool_call_refused",
                    asked_tool = asked.as_deref().unwrap_or("a tool that does not exist"),
                    "a call_tool call was refused; nothing ran"
                );
                (name, args)
            }
        }
    }
}

/// One request as it goes on the wire.
pub(crate) struct Prepared<'a> {
    /// The request to encode and to measure.
    pub(crate) request: Cow<'a, LlmRequest>,
    /// The invocation to encode it with: its instructions hold the index.
    pub(crate) invocation: Cow<'a, ModelFacadeInvocation>,
    /// The tools of the request the answer may call.
    pub(crate) admitted: AdmittedTools,
    /// Tools the run has bound.
    pub(crate) bound: usize,
    /// Bytes of the index, which is part of the instructions.
    pub(crate) index_bytes: usize,
}

/// Decide what the request sends of the tool surface (ADR-0073). Without a
/// control on the invocation nothing changes. It is pure: measuring and
/// sending call it alike.
pub(crate) fn prepare<'a>(
    request: &'a LlmRequest,
    invocation: &'a ModelFacadeInvocation,
) -> Prepared<'a> {
    prepare_with(request, invocation, Surface::Switching)
}

/// [`prepare`] for a route whose provider binds a thinking block to the system
/// instruction, the tool list and every earlier message: the split of the run
/// stays as the first request made it.
pub(crate) fn prepare_fixed<'a>(
    request: &'a LlmRequest,
    invocation: &'a ModelFacadeInvocation,
) -> Prepared<'a> {
    prepare_with(request, invocation, Surface::Fixed)
}

/// Whether the tool surface of a run may change after its first request.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Surface {
    /// The run sends every definition from the first refused `call_tool` call.
    Switching,
    /// It does not: a changed tool list would end the thinking blocks of the
    /// run. The one place that decides it is [`Surface::may_switch`].
    Fixed,
}

impl Surface {
    /// A refused call on a fixed surface gets its definition with the refusal
    /// and nothing else changes.
    fn may_switch(self) -> bool {
        self == Self::Switching
    }
}

/// The key of a tool list for [`ToolSurfaceControl::frozen_plan`]: the
/// definitions and the settings. The same tools give the same key in every
/// request of a run.
fn surface_key(request: &LlmRequest, settings: &tool_deferral::DeferralSettings) -> u64 {
    use std::hash::{Hash as _, Hasher as _};
    let tools: std::collections::BTreeMap<&String, &Value> = request.tools.iter().collect();
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    serde_json::to_string(&tools)
        .unwrap_or_default()
        .hash(&mut hasher);
    format!("{settings:?}").hash(&mut hasher);
    hasher.finish()
}

fn prepare_with<'a>(
    request: &'a LlmRequest,
    invocation: &'a ModelFacadeInvocation,
    surface: Surface,
) -> Prepared<'a> {
    let bound = request.tools.len();
    let Some(control) = &invocation.tool_surface else {
        // No control: nothing can be deferred, so the two tools of the
        // decision are not sent either (direct mode).
        let (request, names) = without_deferral_tools(request);
        return Prepared {
            request,
            invocation: Cow::Borrowed(invocation),
            admitted: names.into(),
            bound,
            index_bytes: 0,
        };
    };
    let input_limit = invocation
        .context_budget
        .map(|budget| u64::from(budget.input_limit));
    // The model's own setting is read HERE, from the budget of the model this
    // request is sent to, so it holds for every run that binds a control:
    // the agent, a pipeline node, a nested agent, a sub-agent and a child
    // resumed after a restart (ADR-0073, story 4812). The operator's switch
    // is applied by `settings()` for all of them alike.
    let mut settings = control.settings();
    settings.send_all |= invocation
        .context_budget
        .is_some_and(|budget| budget.limits.send_all_tools);
    // A run whose first call of `call_tool` was refused sends every
    // definition from then on, when they all fit half of the input.
    if surface.may_switch() {
        control.note_reads_in_history(tool_deferral_tools::read_answers_in(&request.contents));
    }
    if surface.may_switch()
        && let Some(reason) = control.fallback_reason()
        && tool_deferral::full_surface_fits(request, input_limit)
        && control.fall_back()
    {
        tracing::warn!(
            event = "tool_surface_fallback",
            reason,
            refused_calls = control.refusals(),
            "the run sends every tool definition from now on"
        );
        crate::metrics::global().tool_surface_fallback(reason);
    }
    let deferred = if control.fell_back() {
        let mut full =
            tool_deferral::full_surface(request.clone(), &control.groups(), Some(control.calls()));
        // The switch to every definition is one change of the tool list: the
        // two tools of the deferral go with it, because a model that still
        // sees `call_tool` goes on calling through it. A late call of either
        // is still admitted and answered.
        full.request.tools.remove(tool_deferral::READ_TOOLS);
        full.request.tools.remove(tool_deferral::CALL_TOOL);
        full
    } else if surface.may_switch() {
        tool_deferral::defer_request_with(
            request.clone(),
            &control.groups(),
            input_limit,
            &settings,
            Some(control.calls()),
        )
    } else {
        let (groups, settings) = (control.groups(), control.settings());
        let key = surface_key(request, &settings);
        let plan = control.frozen_plan(key, || {
            tool_deferral::plan_request(request, &groups, input_limit, &settings)
        });
        tool_deferral::apply_plan(request.clone(), plan, Some(control.calls()))
    };
    let mut names: HashSet<String> = request.tools.keys().cloned().collect();
    if deferred.plan.is_none() {
        names.remove(tool_deferral::READ_TOOLS);
        names.remove(tool_deferral::CALL_TOOL);
    }
    let (invocation, index_bytes) = match &deferred.plan {
        Some(plan) if !plan.index().is_empty() => {
            if !plan.not_kept().is_empty() {
                // ADR-0073: what the author keeps ready never goes past the
                // share of the model's input. What did not fit is deferred
                // and named here, so the trace of the request shows it.
                tracing::warn!(
                    event = "keep_ready_over_share",
                    not_kept = %plan.not_kept().join(","),
                    "tool groups kept ready did not fit the share of the model input and are deferred"
                );
            }
            let mut with_index = invocation.clone();
            if !with_index.system_instruction.is_empty() {
                with_index.system_instruction.push_str("\n\n");
            }
            with_index.system_instruction.push_str(plan.index());
            (Cow::Owned(with_index), plan.index().len())
        }
        _ => (Cow::Borrowed(invocation), 0),
    };
    Prepared {
        request: Cow::Owned(deferred.request),
        invocation,
        admitted: AdmittedTools {
            names,
            plan: deferred.plan,
            record: Some(Arc::clone(control.calls())),
            control: Some(Arc::clone(control)),
            id_seed: String::new(),
        },
        bound,
        index_bytes,
    }
}

/// The request without `read_tools` and `call_tool`, and the names it admits.
fn without_deferral_tools(request: &LlmRequest) -> (Cow<'_, LlmRequest>, HashSet<String>) {
    let held = [tool_deferral::READ_TOOLS, tool_deferral::CALL_TOOL]
        .iter()
        .any(|name| request.tools.contains_key(*name));
    if !held {
        return (
            Cow::Borrowed(request),
            request.tools.keys().cloned().collect(),
        );
    }
    let mut stripped = request.clone();
    stripped.tools.remove(tool_deferral::READ_TOOLS);
    stripped.tools.remove(tool_deferral::CALL_TOOL);
    let names = stripped.tools.keys().cloned().collect();
    (Cow::Owned(stripped), names)
}

impl Prepared<'_> {
    /// The surface of the prepared request, for its span, log line and metric.
    pub(crate) fn surface(&self) -> ToolSurface {
        ToolSurface {
            bound: self.bound,
            sent: self.request.tools.len(),
            bytes: ToolSurface::of(&self.request.tools).bytes + self.index_bytes,
        }
    }

    /// Tell the agent's `read_tools` and `call_tool` what this request sent.
    pub(crate) fn record(&self, invocation: &ModelFacadeInvocation) {
        if let Some(control) = &invocation.tool_surface {
            control.record(self.admitted.plan.clone());
            control.note_history(self.request.contents.len());
            control.note_read_definitions(&self.request.contents);
        }
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    #[test]
    fn a_request_without_tools_has_an_empty_surface() {
        let surface = ToolSurface::of(&HashMap::new());
        assert_eq!(
            surface,
            ToolSurface {
                bound: 0,
                sent: 0,
                bytes: 0
            }
        );
    }

    #[test]
    fn the_surface_adds_up_the_wire_size_of_every_definition() {
        let mut declarations = HashMap::new();
        declarations.insert(
            "lookup".to_owned(),
            json!({"name": "lookup", "description": "Find a thing.", "parameters": {"type": "object"}}),
        );
        declarations.insert("ping".to_owned(), json!({"name": "ping"}));
        let surface = ToolSurface::of(&declarations);
        let lookup = json!({"type": "function", "function": {
            "name": "lookup", "description": "Find a thing.", "parameters": {"type": "object"}
        }})
        .to_string()
        .len();
        let ping = json!({"type": "function", "function": {"name": "ping", "parameters": null}})
            .to_string()
            .len();
        assert_eq!(surface.sent, 2);
        assert_eq!(surface.bound, 2);
        assert_eq!(surface.bytes, lookup + ping);
    }

    #[test]
    fn a_longer_description_is_more_bytes() {
        let short = tool_deferral::definition_bytes("t", Some("a"), &json!({}));
        let long = tool_deferral::definition_bytes("t", Some("abc"), &json!({}));
        assert_eq!(long, short + 2);
    }
}

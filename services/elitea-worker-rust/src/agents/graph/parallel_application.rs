//! Freeze existing Agent mappings before any fixed Parallel branch starts.

use serde::{Deserialize, Serialize};

use super::{
    ApplicationInputMapping, ApplicationNode, ApplicationNodeDefinition, MAX_MAPPING_VALUE_BYTES,
    PromptOrigin, input_origin_value, neutralized_value, node_failure, render_fstring,
};
use crate::agents::graph::model_prompt::PipelineSource;
use adk_rust::graph::{GraphError, Node, State};
use serde_json::{Value, json};
use std::collections::BTreeMap;

pub(in crate::agents::graph) const PARALLEL_AGENT_INPUTS_STATE_KEY: &str =
    "__elitea_parallel_agent_inputs_v1";

/// The bound of a frozen branch's boundary arguments: the mapped values'
/// bound twice over, for envelopes and the turn's attachment blocks.
const MAX_FROZEN_MODEL_ARGUMENTS_BYTES: usize = 2 * MAX_MAPPING_VALUE_BYTES;

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct FrozenAgentInputs {
    task: String,
    variables: BTreeMap<String, Value>,
    /// The saved Agent child's call arguments, built at the model-prompt
    /// boundary when the branch was frozen (ADR-0058 E1.16). A branch frozen
    /// before that has none: its arguments are the mapped values with every
    /// string neutralised.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    model: Option<Value>,
    /// Where a saved child pipeline's `input` came from (see
    /// [`super::INPUT_ORIGIN_STATE_KEY`]); `null` or absent for the person.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    input_origin: Option<Value>,
}

impl ApplicationNodeDefinition {
    pub(in crate::agents::graph) fn freeze_parallel_input(
        &self,
        parent: &State,
    ) -> Result<State, GraphError> {
        super::super::parallel::validate_input_state(parent)?;
        super::super::parallel::validate_values(self.variables.values().filter_map(|mapping| {
            match mapping {
                ApplicationInputMapping::Fixed(value) => Some(value),
                _ => None,
            }
        }))?;
        let task = self.map_task(parent).map_err(|_| node_failure(self.id()))?;
        let mut variables = BTreeMap::new();
        for (key, mapping) in &self.variables {
            let value = match mapping {
                ApplicationInputMapping::Fixed(value) => value.clone(),
                ApplicationInputMapping::Variable(source) => parent
                    .get(source)
                    .cloned()
                    .ok_or_else(|| node_failure(self.id()))?,
                ApplicationInputMapping::Template(template) => Value::String(
                    render_fstring(template, parent).map_err(|_| node_failure(self.id()))?,
                ),
            };
            variables.insert(key.clone(), value);
        }
        let model = self
            .model_arguments(parent)
            .map_err(|_| node_failure(self.id()))?;
        let input_origin = input_origin_value(self.task_origin(parent));
        // The mapped values keep their bound; the boundary's arguments hold
        // the same text plus envelopes and attachment blocks, bounded apart,
        // so a branch freezes whatever it froze before.
        super::super::parallel::ensure_bounded_json(
            &json!({"task": &task, "variables": &variables}),
            MAX_MAPPING_VALUE_BYTES,
            "input",
        )
        .map_err(|_| node_failure(self.id()))?;
        super::super::parallel::ensure_bounded_json(
            &model,
            MAX_FROZEN_MODEL_ARGUMENTS_BYTES,
            "input",
        )
        .map_err(|_| node_failure(self.id()))?;
        let frozen = serde_json::to_value(FrozenAgentInputs {
            task,
            variables,
            model: Some(model),
            input_origin: Some(input_origin),
        })
        .map_err(|_| node_failure(self.id()))?;
        let mut state = self
            .input
            .iter()
            .filter_map(|key| parent.get(key).map(|value| (key.clone(), value.clone())))
            .collect::<State>();
        state.insert(PARALLEL_AGENT_INPUTS_STATE_KEY.to_owned(), frozen);
        Ok(state)
    }
}

impl ApplicationNode {
    pub(in crate::agents::graph) fn with_parallel_inputs(mut self) -> Self {
        self.parallel_inputs = true;
        self
    }

    fn frozen_inputs(&self, state: &State) -> Result<FrozenAgentInputs, GraphError> {
        let raw = state
            .get(PARALLEL_AGENT_INPUTS_STATE_KEY)
            .ok_or_else(|| node_failure(self.name()))?;
        super::super::parallel::validate_values([raw])?;
        let frozen: FrozenAgentInputs =
            serde_json::from_value(raw.clone()).map_err(|_| node_failure(self.name()))?;
        if frozen.task.is_empty()
            || frozen.task.len() > MAX_MAPPING_VALUE_BYTES
            || frozen.task.contains('\0')
            || !frozen.variables.keys().eq(self.definition.variables.keys())
        {
            return Err(node_failure(self.name()));
        }
        Ok(frozen)
    }

    pub(super) fn mapped_task(&self, state: &State) -> Result<String, GraphError> {
        if self.parallel_inputs {
            Ok(self.frozen_inputs(state)?.task)
        } else {
            self.definition
                .map_task(state)
                .map_err(|_| node_failure(self.name()))
        }
    }

    /// A saved Agent child's call arguments ([`ApplicationNodeDefinition::model_arguments`])
    /// and, when they differ, the arguments a worker before the model-prompt
    /// boundary built: a call that started before the upgrade is matched by
    /// those, so it resumes instead of being refused.
    pub(super) fn agent_arguments(
        &self,
        state: &State,
    ) -> Result<(Value, Option<Value>), GraphError> {
        let failure = || node_failure(self.name());
        let (model, legacy) = if self.parallel_inputs {
            let frozen = self.frozen_inputs(state)?;
            let mut legacy =
                serde_json::Map::from_iter([("task".to_owned(), Value::String(frozen.task))]);
            legacy.extend(frozen.variables);
            let legacy = Value::Object(legacy);
            let model = match frozen.model {
                Some(model) => model,
                None => neutralized_value(&legacy),
            };
            (model, legacy)
        } else {
            (
                self.definition
                    .model_arguments(state)
                    .map_err(|_| failure())?,
                self.definition
                    .legacy_arguments(state)
                    .map_err(|_| failure())?,
            )
        };
        let valid = model.as_object().is_some_and(|object| {
            object
                .get("task")
                .and_then(Value::as_str)
                .is_some_and(|task| {
                    !task.is_empty()
                        && task.len() <= MAX_MAPPING_VALUE_BYTES
                        && !task.contains('\0')
                })
                && object.len() == self.definition.variables.len() + 1
        });
        if !valid {
            return Err(failure());
        }
        Ok((model.clone(), (legacy != model).then_some(legacy)))
    }

    /// The [`super::INPUT_ORIGIN_STATE_KEY`] value of a saved child pipeline.
    pub(super) fn child_input_origin(&self, state: &State) -> Result<Value, GraphError> {
        if self.parallel_inputs {
            // A branch frozen before the boundary did not record it: its
            // task is treated as data.
            return Ok(self.frozen_inputs(state)?.input_origin.unwrap_or_else(|| {
                input_origin_value(PromptOrigin::Untrusted(PipelineSource::Task))
            }));
        }
        Ok(input_origin_value(self.definition.task_origin(state)))
    }

    pub(super) fn parallel_variable(&self, state: &State, key: &str) -> Result<Value, GraphError> {
        self.frozen_inputs(state)?
            .variables
            .remove(key)
            .ok_or_else(|| node_failure(self.name()))
    }
}

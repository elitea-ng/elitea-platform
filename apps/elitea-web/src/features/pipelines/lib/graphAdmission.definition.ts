/**
 * The two definition rules of issue 4245 the editor did not check: a state
 * default of the wrong type, and an LLM input mapping field the worker does
 * not have. Main checks the same rules when a run starts
 * (`services/elitea-main/internal/domain/pipelinelimits/definition.go`).
 */
import type { AdmissionGraph, GraphAdmissionIssue, GraphAdmissionRule } from './graphAdmission.types';
import { admissionIssue } from './graphAdmission.types';
import { readStateVariableSpec } from './stateVariableSpec.helpers';

/** `compiler.rs` `state_value_matches`: whether a default is of its normalised type. */
const DEFAULT_CHECKS: Readonly<Record<string, (value: unknown) => boolean>> = {
  str: (value) => typeof value === 'string',
  int: (value) => Number.isInteger(value),
  float: (value) => typeof value === 'number',
  bool: (value) => typeof value === 'boolean',
  list: (value) => Array.isArray(value),
  dict: (value) => typeof value === 'object' && !Array.isArray(value),
};

function stateDefaultIssues(graph: AdmissionGraph, key: string, type: string): readonly GraphAdmissionIssue[] {
  const { defaultValue } = readStateVariableSpec(graph.document.state?.[key]);
  // An empty default is the type's own. An unquoted date is text for the worker.
  if (defaultValue === undefined || defaultValue === null || defaultValue instanceof Date) return [];
  if (DEFAULT_CHECKS[type]?.(defaultValue) ?? true) return [];
  return [
    admissionIssue(
      'state.default',
      'compiler.rs:4810',
      undefined,
      `state.${key}`,
      typeof defaultValue === 'string' ? defaultValue : JSON.stringify(defaultValue),
      `state.${key}: its default value is not of the type ${type}. Correct the value, or remove it.`,
    ),
  ];
}

export const stateDefaultRule: GraphAdmissionRule = {
  id: 'state.default',
  citation: 'compiler.rs:4810',
  summary: 'the default value of a state variable is of the type it declares',
  check: (graph) => [...graph.stateTypes.entries()].flatMap(([key, type]) => stateDefaultIssues(graph, key, type)),
};

/** `llm.rs` `validate_input_mapping`: the only fields an LLM node maps. */
const LLM_MAPPING_FIELDS: ReadonlySet<string> = new Set(['system', 'task', 'chat_history', 'messages']);

export const llmMappingFieldRule: GraphAdmissionRule = {
  id: 'node.mapping-field',
  citation: 'llm.rs:3644',
  summary: 'an LLM node maps only system, task, chat_history and messages',
  check: (graph) =>
    graph.nodes
      .filter((node) => node.type === 'llm')
      .flatMap((node) =>
        Object.keys(node.raw.input_mapping ?? {})
          .filter((field) => !LLM_MAPPING_FIELDS.has(field))
          .map((field) =>
            admissionIssue(
              'node.mapping-field',
              'llm.rs:3644',
              node.id,
              `input_mapping.${field}`,
              field,
              `input_mapping: an LLM node has no field "${field}". Use system, task, chat_history or messages, and read other variables in an F-string.`,
            ),
          ),
      ),
};

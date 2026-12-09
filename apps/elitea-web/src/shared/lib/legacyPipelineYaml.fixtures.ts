/**
 * Legacy pipeline documents for the conversion's tests (issue 2930). Test-only.
 *
 * The first two are the documents of the issues themselves: the pipeline the
 * reporter imported (issue 2930's screenshot: `LLM 1`/`LLM 2`, a `result`
 * state variable, no entry point) and the one pasted into the chat editor
 * (issue 2928's video). The others are written from the legacy format as the
 * legacy editor wrote it and the legacy runtime read it
 * (`elitea_sdk/runtime/langchain/langraph_agent.py` `create_graph`): a Router
 * whose condition template prints a node id, a legacy inline condition, a
 * HITL node, static pauses, and the legacy editor's own `qa` sample.
 */

/** Issue 2930: imported from the legacy platform. */
export const ISSUE_2930_IMPORT = `state:
  input:
    type: str
  messages:
    type: list
  result:
    type: str
    value: ''
nodes:
  - id: LLM 1
    type: llm
    input:
      - input
    input_mapping:
      system:
        type: fixed
        value: You summarise.
      task:
        type: variable
        value: input
    output:
      - result
    transition: LLM 2
  - id: LLM 2
    type: llm
    input:
      - result
    input_mapping:
      task:
        type: fstring
        value: 'Translate: {result}'
    output:
      - messages
    transition: END
`;

/** Issue 2928: pasted into the chat pipeline editor's YAML tab, with the author's comments. */
export const ISSUE_2928_PASTE = `# Pipeline copied from the legacy platform
entry_point: LLM 1
nodes:
  # first step
  - id: LLM 1
    type: llm
    input_mapping:
      task:
        type: variable
        value: input
    output:
      - messages
    transition: LLM 2 # then translate
  - id: "LLM 2"
    type: llm
    input_mapping:
      task:
        type: variable
        value: input
    output:
      - messages
    transition: END
`;

/** A legacy Router: its condition template prints the target's id, spaces and all. */
export const LEGACY_ROUTER = `state:
  input:
    type: str
  messages:
    type: list
  topic:
    type: str
entry_point: Classify topic
nodes:
  - id: Classify topic
    type: router
    condition: |
      {% if 'invoice' in input %}Billing agent{% elif 'bug' in input %}Support agent{% else %}END{% endif %}
    input:
      - input
    routes:
      - Billing agent
      - Support agent
    default_output: END
  - id: Billing agent
    type: agent
    tool: billing
    input:
      - input
    output:
      - messages
    transition: END
  - id: Support agent
    type: agent
    tool: support
    input:
      - input
    output:
      - messages
    transition: END
interrupt_before:
  - Support agent
`;

/** A legacy inline condition on an LLM node, a HITL node, and an error route. */
export const LEGACY_CONDITION_AND_HITL = `entry_point: Draft reply
nodes:
  - id: Draft reply
    type: llm
    input_mapping:
      task:
        type: variable
        value: input
    output:
      - messages
    condition:
      condition_input:
        - messages
      condition_definition: '{% if messages %}Human review{% else %}END{% endif %}'
      conditional_outputs:
        - Human review
      default_output: END
  - id: Human review
    type: hitl
    input:
      - messages
    user_message:
      type: fixed
      value: Approve the reply?
    routes:
      approve: Send reply
      reject: Draft reply
  - id: Send reply
    type: toolkit
    tool: send
    input_mapping: {}
    settings:
      error_transition: Human review
    transition: END
`;

/** The legacy QA client's own pipeline (\`qa/elitea-testing\` \`create_pipeline\`): one LLM node, ids with spaces. */
export const LEGACY_QA_SAMPLE = `entry_point: LLM 1
nodes:
  - id: LLM 1
    type: llm
    input: []
    input_mapping:
      chat_history:
        type: fixed
        value: []
      system:
        type: fixed
        value: ''
      task:
        type: fixed
        value: ''
    output: []
    structured_output: false
    transition: END
`;

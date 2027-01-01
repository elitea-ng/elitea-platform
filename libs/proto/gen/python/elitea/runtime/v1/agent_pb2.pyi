from elitea.runtime.v1 import common_pb2 as _common_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class CapabilityListFormV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    CAPABILITY_LIST_FORM_V1_UNSPECIFIED: _ClassVar[CapabilityListFormV1]
    CAPABILITY_LIST_FORM_V1_LINES: _ClassVar[CapabilityListFormV1]
    CAPABILITY_LIST_FORM_V1_NAMES: _ClassVar[CapabilityListFormV1]
    CAPABILITY_LIST_FORM_V1_COUNTS: _ClassVar[CapabilityListFormV1]

class AgentExecutionTerminalStateV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    AGENT_EXECUTION_TERMINAL_STATE_V1_UNSPECIFIED: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_COMPLETED: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_HITL: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_MCP_AUTH: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_PARKED_CHILDREN: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_CREDENTIAL_AUTHORIZATION: _ClassVar[AgentExecutionTerminalStateV1]
    AGENT_EXECUTION_TERMINAL_STATE_V1_STEP_LIMIT_REACHED: _ClassVar[AgentExecutionTerminalStateV1]
CAPABILITY_LIST_FORM_V1_UNSPECIFIED: CapabilityListFormV1
CAPABILITY_LIST_FORM_V1_LINES: CapabilityListFormV1
CAPABILITY_LIST_FORM_V1_NAMES: CapabilityListFormV1
CAPABILITY_LIST_FORM_V1_COUNTS: CapabilityListFormV1
AGENT_EXECUTION_TERMINAL_STATE_V1_UNSPECIFIED: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_COMPLETED: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_HITL: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_MCP_AUTH: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_PARKED_CHILDREN: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_PAUSED_CREDENTIAL_AUTHORIZATION: AgentExecutionTerminalStateV1
AGENT_EXECUTION_TERMINAL_STATE_V1_STEP_LIMIT_REACHED: AgentExecutionTerminalStateV1

class AgentExecutionCommandV1(_message.Message):
    __slots__ = ("request_entry_id", "client_stream_id", "client_message_id", "sio_event")
    REQUEST_ENTRY_ID_FIELD_NUMBER: _ClassVar[int]
    CLIENT_STREAM_ID_FIELD_NUMBER: _ClassVar[int]
    CLIENT_MESSAGE_ID_FIELD_NUMBER: _ClassVar[int]
    SIO_EVENT_FIELD_NUMBER: _ClassVar[int]
    request_entry_id: str
    client_stream_id: str
    client_message_id: str
    sio_event: str
    def __init__(self, request_entry_id: _Optional[str] = ..., client_stream_id: _Optional[str] = ..., client_message_id: _Optional[str] = ..., sio_event: _Optional[str] = ...) -> None: ...

class AgentExecutionInputV1(_message.Message):
    __slots__ = ("schema_revision", "llm", "chat_history", "user_input", "thread_id", "checkpoint_id", "debug", "tools", "application", "internal_tools", "steps_limit", "mcp_tokens", "ignored_mcp_servers", "user_declined_mcp_servers", "should_continue", "hitl_resume", "hitl_action", "hitl_value", "hitl_decisions", "execution_generation", "is_regenerate", "meta", "conversation_id", "persona", "context_settings", "supports_vision", "return_chat_history", "invoked_skills", "applied_skills", "auto_approve_sensitive_actions", "attached_skills", "input_attachments", "parallel_reconcile", "parallel_terminal_errors", "exception_handling_enabled", "debug_mode", "next_input_suggestion", "toolkit_guardrails", "truncated_content", "project_context", "model_context_limits", "summary_model", "platform_preamble", "unattended_grant", "mcp_token_references", "model_reasoning", "chat_history_refs", "context_view", "floor", "tool_envelope", "current_message_id", "recalled_memory", "subagent_policy", "recalled_memory_tag", "orchestrator_config", "skill_items", "run_caps_carried", "image_generation_model", "keep_ready_toolkits", "keep_ready_modules")
    SCHEMA_REVISION_FIELD_NUMBER: _ClassVar[int]
    LLM_FIELD_NUMBER: _ClassVar[int]
    CHAT_HISTORY_FIELD_NUMBER: _ClassVar[int]
    USER_INPUT_FIELD_NUMBER: _ClassVar[int]
    THREAD_ID_FIELD_NUMBER: _ClassVar[int]
    CHECKPOINT_ID_FIELD_NUMBER: _ClassVar[int]
    DEBUG_FIELD_NUMBER: _ClassVar[int]
    TOOLS_FIELD_NUMBER: _ClassVar[int]
    APPLICATION_FIELD_NUMBER: _ClassVar[int]
    INTERNAL_TOOLS_FIELD_NUMBER: _ClassVar[int]
    STEPS_LIMIT_FIELD_NUMBER: _ClassVar[int]
    MCP_TOKENS_FIELD_NUMBER: _ClassVar[int]
    IGNORED_MCP_SERVERS_FIELD_NUMBER: _ClassVar[int]
    USER_DECLINED_MCP_SERVERS_FIELD_NUMBER: _ClassVar[int]
    SHOULD_CONTINUE_FIELD_NUMBER: _ClassVar[int]
    HITL_RESUME_FIELD_NUMBER: _ClassVar[int]
    HITL_ACTION_FIELD_NUMBER: _ClassVar[int]
    HITL_VALUE_FIELD_NUMBER: _ClassVar[int]
    HITL_DECISIONS_FIELD_NUMBER: _ClassVar[int]
    EXECUTION_GENERATION_FIELD_NUMBER: _ClassVar[int]
    IS_REGENERATE_FIELD_NUMBER: _ClassVar[int]
    META_FIELD_NUMBER: _ClassVar[int]
    CONVERSATION_ID_FIELD_NUMBER: _ClassVar[int]
    PERSONA_FIELD_NUMBER: _ClassVar[int]
    CONTEXT_SETTINGS_FIELD_NUMBER: _ClassVar[int]
    SUPPORTS_VISION_FIELD_NUMBER: _ClassVar[int]
    RETURN_CHAT_HISTORY_FIELD_NUMBER: _ClassVar[int]
    INVOKED_SKILLS_FIELD_NUMBER: _ClassVar[int]
    APPLIED_SKILLS_FIELD_NUMBER: _ClassVar[int]
    AUTO_APPROVE_SENSITIVE_ACTIONS_FIELD_NUMBER: _ClassVar[int]
    ATTACHED_SKILLS_FIELD_NUMBER: _ClassVar[int]
    INPUT_ATTACHMENTS_FIELD_NUMBER: _ClassVar[int]
    PARALLEL_RECONCILE_FIELD_NUMBER: _ClassVar[int]
    PARALLEL_TERMINAL_ERRORS_FIELD_NUMBER: _ClassVar[int]
    EXCEPTION_HANDLING_ENABLED_FIELD_NUMBER: _ClassVar[int]
    DEBUG_MODE_FIELD_NUMBER: _ClassVar[int]
    NEXT_INPUT_SUGGESTION_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_GUARDRAILS_FIELD_NUMBER: _ClassVar[int]
    TRUNCATED_CONTENT_FIELD_NUMBER: _ClassVar[int]
    PROJECT_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    MODEL_CONTEXT_LIMITS_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_MODEL_FIELD_NUMBER: _ClassVar[int]
    PLATFORM_PREAMBLE_FIELD_NUMBER: _ClassVar[int]
    UNATTENDED_GRANT_FIELD_NUMBER: _ClassVar[int]
    MCP_TOKEN_REFERENCES_FIELD_NUMBER: _ClassVar[int]
    MODEL_REASONING_FIELD_NUMBER: _ClassVar[int]
    CHAT_HISTORY_REFS_FIELD_NUMBER: _ClassVar[int]
    CONTEXT_VIEW_FIELD_NUMBER: _ClassVar[int]
    FLOOR_FIELD_NUMBER: _ClassVar[int]
    TOOL_ENVELOPE_FIELD_NUMBER: _ClassVar[int]
    CURRENT_MESSAGE_ID_FIELD_NUMBER: _ClassVar[int]
    RECALLED_MEMORY_FIELD_NUMBER: _ClassVar[int]
    SUBAGENT_POLICY_FIELD_NUMBER: _ClassVar[int]
    RECALLED_MEMORY_TAG_FIELD_NUMBER: _ClassVar[int]
    ORCHESTRATOR_CONFIG_FIELD_NUMBER: _ClassVar[int]
    SKILL_ITEMS_FIELD_NUMBER: _ClassVar[int]
    RUN_CAPS_CARRIED_FIELD_NUMBER: _ClassVar[int]
    IMAGE_GENERATION_MODEL_FIELD_NUMBER: _ClassVar[int]
    KEEP_READY_TOOLKITS_FIELD_NUMBER: _ClassVar[int]
    KEEP_READY_MODULES_FIELD_NUMBER: _ClassVar[int]
    schema_revision: str
    llm: bytes
    chat_history: bytes
    user_input: bytes
    thread_id: str
    checkpoint_id: str
    debug: bool
    tools: bytes
    application: bytes
    internal_tools: bytes
    steps_limit: int
    mcp_tokens: bytes
    ignored_mcp_servers: bytes
    user_declined_mcp_servers: bytes
    should_continue: bool
    hitl_resume: bool
    hitl_action: str
    hitl_value: str
    hitl_decisions: bytes
    execution_generation: str
    is_regenerate: bool
    meta: bytes
    conversation_id: str
    persona: str
    context_settings: bytes
    supports_vision: bool
    return_chat_history: bool
    invoked_skills: bytes
    applied_skills: bytes
    auto_approve_sensitive_actions: bool
    attached_skills: bytes
    input_attachments: bytes
    parallel_reconcile: bytes
    parallel_terminal_errors: bytes
    exception_handling_enabled: bool
    debug_mode: bool
    next_input_suggestion: bytes
    toolkit_guardrails: bytes
    truncated_content: bytes
    project_context: ProjectContextSnapshotV1
    model_context_limits: ModelContextLimitsV1
    summary_model: SummaryModelSnapshotV1
    platform_preamble: PlatformPreambleSnapshotV1
    unattended_grant: UnattendedGrantV1
    mcp_token_references: _containers.RepeatedCompositeFieldContainer[McpTokenReferenceV1]
    model_reasoning: ModelReasoningV1
    chat_history_refs: _containers.RepeatedCompositeFieldContainer[ChatHistoryRefV1]
    context_view: ContextViewV1
    floor: AgentFloorV1
    tool_envelope: AgentToolEnvelopeV1
    current_message_id: str
    recalled_memory: _containers.RepeatedCompositeFieldContainer[RecalledMemoryEntryV1]
    subagent_policy: SubAgentPolicyV1
    recalled_memory_tag: str
    orchestrator_config: OrchestratorConfigV1
    skill_items: _containers.RepeatedCompositeFieldContainer[SkillExecutionItemV1]
    run_caps_carried: RunCapsCarriedV1
    image_generation_model: str
    keep_ready_toolkits: _containers.RepeatedScalarFieldContainer[str]
    keep_ready_modules: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, schema_revision: _Optional[str] = ..., llm: _Optional[bytes] = ..., chat_history: _Optional[bytes] = ..., user_input: _Optional[bytes] = ..., thread_id: _Optional[str] = ..., checkpoint_id: _Optional[str] = ..., debug: _Optional[bool] = ..., tools: _Optional[bytes] = ..., application: _Optional[bytes] = ..., internal_tools: _Optional[bytes] = ..., steps_limit: _Optional[int] = ..., mcp_tokens: _Optional[bytes] = ..., ignored_mcp_servers: _Optional[bytes] = ..., user_declined_mcp_servers: _Optional[bytes] = ..., should_continue: _Optional[bool] = ..., hitl_resume: _Optional[bool] = ..., hitl_action: _Optional[str] = ..., hitl_value: _Optional[str] = ..., hitl_decisions: _Optional[bytes] = ..., execution_generation: _Optional[str] = ..., is_regenerate: _Optional[bool] = ..., meta: _Optional[bytes] = ..., conversation_id: _Optional[str] = ..., persona: _Optional[str] = ..., context_settings: _Optional[bytes] = ..., supports_vision: _Optional[bool] = ..., return_chat_history: _Optional[bool] = ..., invoked_skills: _Optional[bytes] = ..., applied_skills: _Optional[bytes] = ..., auto_approve_sensitive_actions: _Optional[bool] = ..., attached_skills: _Optional[bytes] = ..., input_attachments: _Optional[bytes] = ..., parallel_reconcile: _Optional[bytes] = ..., parallel_terminal_errors: _Optional[bytes] = ..., exception_handling_enabled: _Optional[bool] = ..., debug_mode: _Optional[bool] = ..., next_input_suggestion: _Optional[bytes] = ..., toolkit_guardrails: _Optional[bytes] = ..., truncated_content: _Optional[bytes] = ..., project_context: _Optional[_Union[ProjectContextSnapshotV1, _Mapping]] = ..., model_context_limits: _Optional[_Union[ModelContextLimitsV1, _Mapping]] = ..., summary_model: _Optional[_Union[SummaryModelSnapshotV1, _Mapping]] = ..., platform_preamble: _Optional[_Union[PlatformPreambleSnapshotV1, _Mapping]] = ..., unattended_grant: _Optional[_Union[UnattendedGrantV1, _Mapping]] = ..., mcp_token_references: _Optional[_Iterable[_Union[McpTokenReferenceV1, _Mapping]]] = ..., model_reasoning: _Optional[_Union[ModelReasoningV1, _Mapping]] = ..., chat_history_refs: _Optional[_Iterable[_Union[ChatHistoryRefV1, _Mapping]]] = ..., context_view: _Optional[_Union[ContextViewV1, _Mapping]] = ..., floor: _Optional[_Union[AgentFloorV1, _Mapping]] = ..., tool_envelope: _Optional[_Union[AgentToolEnvelopeV1, _Mapping]] = ..., current_message_id: _Optional[str] = ..., recalled_memory: _Optional[_Iterable[_Union[RecalledMemoryEntryV1, _Mapping]]] = ..., subagent_policy: _Optional[_Union[SubAgentPolicyV1, _Mapping]] = ..., recalled_memory_tag: _Optional[str] = ..., orchestrator_config: _Optional[_Union[OrchestratorConfigV1, _Mapping]] = ..., skill_items: _Optional[_Iterable[_Union[SkillExecutionItemV1, _Mapping]]] = ..., run_caps_carried: _Optional[_Union[RunCapsCarriedV1, _Mapping]] = ..., image_generation_model: _Optional[str] = ..., keep_ready_toolkits: _Optional[_Iterable[str]] = ..., keep_ready_modules: _Optional[_Iterable[str]] = ...) -> None: ...

class RunCapsCarriedV1(_message.Message):
    __slots__ = ("tool_calls", "model_turns", "records_read")
    TOOL_CALLS_FIELD_NUMBER: _ClassVar[int]
    MODEL_TURNS_FIELD_NUMBER: _ClassVar[int]
    RECORDS_READ_FIELD_NUMBER: _ClassVar[int]
    tool_calls: int
    model_turns: int
    records_read: int
    def __init__(self, tool_calls: _Optional[int] = ..., model_turns: _Optional[int] = ..., records_read: _Optional[int] = ...) -> None: ...

class SkillFileManifestEntryV1(_message.Message):
    __slots__ = ("path", "size_bytes", "is_text", "sha256")
    PATH_FIELD_NUMBER: _ClassVar[int]
    SIZE_BYTES_FIELD_NUMBER: _ClassVar[int]
    IS_TEXT_FIELD_NUMBER: _ClassVar[int]
    SHA256_FIELD_NUMBER: _ClassVar[int]
    path: str
    size_bytes: int
    is_text: bool
    sha256: str
    def __init__(self, path: _Optional[str] = ..., size_bytes: _Optional[int] = ..., is_text: _Optional[bool] = ..., sha256: _Optional[str] = ...) -> None: ...

class SkillRunSettingsV1(_message.Message):
    __slots__ = ("model_name", "temperature", "max_tokens", "reasoning_effort", "ignore_project_context")
    MODEL_NAME_FIELD_NUMBER: _ClassVar[int]
    TEMPERATURE_FIELD_NUMBER: _ClassVar[int]
    MAX_TOKENS_FIELD_NUMBER: _ClassVar[int]
    REASONING_EFFORT_FIELD_NUMBER: _ClassVar[int]
    IGNORE_PROJECT_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    model_name: str
    temperature: float
    max_tokens: int
    reasoning_effort: str
    ignore_project_context: bool
    def __init__(self, model_name: _Optional[str] = ..., temperature: _Optional[float] = ..., max_tokens: _Optional[int] = ..., reasoning_effort: _Optional[str] = ..., ignore_project_context: _Optional[bool] = ...) -> None: ...

class SkillExecutionItemV1(_message.Message):
    __slots__ = ("skill_id", "skill_version_id", "publisher_project_id", "name", "description", "instructions", "source_scope", "trust_state", "manifest_sha256", "disable_model_invocation", "argument_hint", "files_manifest", "allowed_tools", "run_settings")
    SKILL_ID_FIELD_NUMBER: _ClassVar[int]
    SKILL_VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    PUBLISHER_PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    INSTRUCTIONS_FIELD_NUMBER: _ClassVar[int]
    SOURCE_SCOPE_FIELD_NUMBER: _ClassVar[int]
    TRUST_STATE_FIELD_NUMBER: _ClassVar[int]
    MANIFEST_SHA256_FIELD_NUMBER: _ClassVar[int]
    DISABLE_MODEL_INVOCATION_FIELD_NUMBER: _ClassVar[int]
    ARGUMENT_HINT_FIELD_NUMBER: _ClassVar[int]
    FILES_MANIFEST_FIELD_NUMBER: _ClassVar[int]
    ALLOWED_TOOLS_FIELD_NUMBER: _ClassVar[int]
    RUN_SETTINGS_FIELD_NUMBER: _ClassVar[int]
    skill_id: str
    skill_version_id: str
    publisher_project_id: str
    name: str
    description: str
    instructions: str
    source_scope: str
    trust_state: str
    manifest_sha256: str
    disable_model_invocation: bool
    argument_hint: str
    files_manifest: _containers.RepeatedCompositeFieldContainer[SkillFileManifestEntryV1]
    allowed_tools: _containers.RepeatedScalarFieldContainer[str]
    run_settings: SkillRunSettingsV1
    def __init__(self, skill_id: _Optional[str] = ..., skill_version_id: _Optional[str] = ..., publisher_project_id: _Optional[str] = ..., name: _Optional[str] = ..., description: _Optional[str] = ..., instructions: _Optional[str] = ..., source_scope: _Optional[str] = ..., trust_state: _Optional[str] = ..., manifest_sha256: _Optional[str] = ..., disable_model_invocation: _Optional[bool] = ..., argument_hint: _Optional[str] = ..., files_manifest: _Optional[_Iterable[_Union[SkillFileManifestEntryV1, _Mapping]]] = ..., allowed_tools: _Optional[_Iterable[str]] = ..., run_settings: _Optional[_Union[SkillRunSettingsV1, _Mapping]] = ...) -> None: ...

class OrchestratorConfigV1(_message.Message):
    __slots__ = ("enabled", "capability_index_json", "search_only_mode", "total_capabilities", "max_delegation_depth", "discovery_floor", "floored_toolkit_ids", "capability_list")
    ENABLED_FIELD_NUMBER: _ClassVar[int]
    CAPABILITY_INDEX_JSON_FIELD_NUMBER: _ClassVar[int]
    SEARCH_ONLY_MODE_FIELD_NUMBER: _ClassVar[int]
    TOTAL_CAPABILITIES_FIELD_NUMBER: _ClassVar[int]
    MAX_DELEGATION_DEPTH_FIELD_NUMBER: _ClassVar[int]
    DISCOVERY_FLOOR_FIELD_NUMBER: _ClassVar[int]
    FLOORED_TOOLKIT_IDS_FIELD_NUMBER: _ClassVar[int]
    CAPABILITY_LIST_FIELD_NUMBER: _ClassVar[int]
    enabled: bool
    capability_index_json: bytes
    search_only_mode: bool
    total_capabilities: int
    max_delegation_depth: int
    discovery_floor: bool
    floored_toolkit_ids: _containers.RepeatedScalarFieldContainer[str]
    capability_list: CapabilityListV1
    def __init__(self, enabled: _Optional[bool] = ..., capability_index_json: _Optional[bytes] = ..., search_only_mode: _Optional[bool] = ..., total_capabilities: _Optional[int] = ..., max_delegation_depth: _Optional[int] = ..., discovery_floor: _Optional[bool] = ..., floored_toolkit_ids: _Optional[_Iterable[str]] = ..., capability_list: _Optional[_Union[CapabilityListV1, _Mapping]] = ...) -> None: ...

class CapabilityListV1(_message.Message):
    __slots__ = ("form", "text", "complete", "limits", "items", "toolkits")
    FORM_FIELD_NUMBER: _ClassVar[int]
    TEXT_FIELD_NUMBER: _ClassVar[int]
    COMPLETE_FIELD_NUMBER: _ClassVar[int]
    LIMITS_FIELD_NUMBER: _ClassVar[int]
    ITEMS_FIELD_NUMBER: _ClassVar[int]
    TOOLKITS_FIELD_NUMBER: _ClassVar[int]
    form: CapabilityListFormV1
    text: str
    complete: bool
    limits: DiscoveryLimitsV1
    items: _containers.RepeatedCompositeFieldContainer[ListedCapabilityV1]
    toolkits: bool
    def __init__(self, form: _Optional[_Union[CapabilityListFormV1, str]] = ..., text: _Optional[str] = ..., complete: _Optional[bool] = ..., limits: _Optional[_Union[DiscoveryLimitsV1, _Mapping]] = ..., items: _Optional[_Iterable[_Union[ListedCapabilityV1, _Mapping]]] = ..., toolkits: _Optional[bool] = ...) -> None: ...

class ListedCapabilityV1(_message.Message):
    __slots__ = ("id", "version_id")
    ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    version_id: str
    def __init__(self, id: _Optional[str] = ..., version_id: _Optional[str] = ...) -> None: ...

class DiscoveryLimitsV1(_message.Message):
    __slots__ = ("searches_per_turn", "describes_per_turn", "launches_per_turn", "child_tokens_per_turn", "child_cost_micros_per_turn")
    SEARCHES_PER_TURN_FIELD_NUMBER: _ClassVar[int]
    DESCRIBES_PER_TURN_FIELD_NUMBER: _ClassVar[int]
    LAUNCHES_PER_TURN_FIELD_NUMBER: _ClassVar[int]
    CHILD_TOKENS_PER_TURN_FIELD_NUMBER: _ClassVar[int]
    CHILD_COST_MICROS_PER_TURN_FIELD_NUMBER: _ClassVar[int]
    searches_per_turn: int
    describes_per_turn: int
    launches_per_turn: int
    child_tokens_per_turn: int
    child_cost_micros_per_turn: int
    def __init__(self, searches_per_turn: _Optional[int] = ..., describes_per_turn: _Optional[int] = ..., launches_per_turn: _Optional[int] = ..., child_tokens_per_turn: _Optional[int] = ..., child_cost_micros_per_turn: _Optional[int] = ...) -> None: ...

class SubAgentPolicyV1(_message.Message):
    __slots__ = ("max_depth", "models")
    MAX_DEPTH_FIELD_NUMBER: _ClassVar[int]
    MODELS_FIELD_NUMBER: _ClassVar[int]
    max_depth: int
    models: _containers.RepeatedCompositeFieldContainer[SubAgentModelV1]
    def __init__(self, max_depth: _Optional[int] = ..., models: _Optional[_Iterable[_Union[SubAgentModelV1, _Mapping]]] = ...) -> None: ...

class SubAgentModelV1(_message.Message):
    __slots__ = ("llm_settings", "model_context_limits", "model_reasoning")
    LLM_SETTINGS_FIELD_NUMBER: _ClassVar[int]
    MODEL_CONTEXT_LIMITS_FIELD_NUMBER: _ClassVar[int]
    MODEL_REASONING_FIELD_NUMBER: _ClassVar[int]
    llm_settings: bytes
    model_context_limits: ModelContextLimitsV1
    model_reasoning: ModelReasoningV1
    def __init__(self, llm_settings: _Optional[bytes] = ..., model_context_limits: _Optional[_Union[ModelContextLimitsV1, _Mapping]] = ..., model_reasoning: _Optional[_Union[ModelReasoningV1, _Mapping]] = ...) -> None: ...

class AgentToolEnvelopeV1(_message.Message):
    __slots__ = ("tool_limits", "max_tool_limit", "unattended_tools", "unattended_tools_set", "unattended_tools_allowlist", "subagent_tools", "subagent_tools_set")
    TOOL_LIMITS_FIELD_NUMBER: _ClassVar[int]
    MAX_TOOL_LIMIT_FIELD_NUMBER: _ClassVar[int]
    UNATTENDED_TOOLS_FIELD_NUMBER: _ClassVar[int]
    UNATTENDED_TOOLS_SET_FIELD_NUMBER: _ClassVar[int]
    UNATTENDED_TOOLS_ALLOWLIST_FIELD_NUMBER: _ClassVar[int]
    SUBAGENT_TOOLS_FIELD_NUMBER: _ClassVar[int]
    SUBAGENT_TOOLS_SET_FIELD_NUMBER: _ClassVar[int]
    tool_limits: _containers.RepeatedCompositeFieldContainer[AgentToolLimitV1]
    max_tool_limit: int
    unattended_tools: _containers.RepeatedScalarFieldContainer[str]
    unattended_tools_set: bool
    unattended_tools_allowlist: _containers.RepeatedScalarFieldContainer[str]
    subagent_tools: _containers.RepeatedScalarFieldContainer[str]
    subagent_tools_set: bool
    def __init__(self, tool_limits: _Optional[_Iterable[_Union[AgentToolLimitV1, _Mapping]]] = ..., max_tool_limit: _Optional[int] = ..., unattended_tools: _Optional[_Iterable[str]] = ..., unattended_tools_set: _Optional[bool] = ..., unattended_tools_allowlist: _Optional[_Iterable[str]] = ..., subagent_tools: _Optional[_Iterable[str]] = ..., subagent_tools_set: _Optional[bool] = ...) -> None: ...

class AgentToolLimitV1(_message.Message):
    __slots__ = ("tool", "max_calls")
    TOOL_FIELD_NUMBER: _ClassVar[int]
    MAX_CALLS_FIELD_NUMBER: _ClassVar[int]
    tool: str
    max_calls: int
    def __init__(self, tool: _Optional[str] = ..., max_calls: _Optional[int] = ...) -> None: ...

class AgentFloorV1(_message.Message):
    __slots__ = ("cause", "peers", "unattended_tools_only")
    CAUSE_FIELD_NUMBER: _ClassVar[int]
    PEERS_FIELD_NUMBER: _ClassVar[int]
    UNATTENDED_TOOLS_ONLY_FIELD_NUMBER: _ClassVar[int]
    cause: str
    peers: _containers.RepeatedCompositeFieldContainer[AgentFloorPeerV1]
    unattended_tools_only: bool
    def __init__(self, cause: _Optional[str] = ..., peers: _Optional[_Iterable[_Union[AgentFloorPeerV1, _Mapping]]] = ..., unattended_tools_only: _Optional[bool] = ...) -> None: ...

class AgentFloorPeerV1(_message.Message):
    __slots__ = ("participant_id", "name", "role")
    PARTICIPANT_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    participant_id: str
    name: str
    role: str
    def __init__(self, participant_id: _Optional[str] = ..., name: _Optional[str] = ..., role: _Optional[str] = ...) -> None: ...

class ContextViewV1(_message.Message):
    __slots__ = ("history", "window_tokens", "digest", "binding")
    HISTORY_FIELD_NUMBER: _ClassVar[int]
    WINDOW_TOKENS_FIELD_NUMBER: _ClassVar[int]
    DIGEST_FIELD_NUMBER: _ClassVar[int]
    BINDING_FIELD_NUMBER: _ClassVar[int]
    history: str
    window_tokens: int
    digest: str
    binding: str
    def __init__(self, history: _Optional[str] = ..., window_tokens: _Optional[int] = ..., digest: _Optional[str] = ..., binding: _Optional[str] = ...) -> None: ...

class RecalledMemoryEntryV1(_message.Message):
    __slots__ = ("entry_id", "content")
    ENTRY_ID_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    entry_id: str
    content: str
    def __init__(self, entry_id: _Optional[str] = ..., content: _Optional[str] = ...) -> None: ...

class ChatHistoryRefV1(_message.Message):
    __slots__ = ("message_id", "readers_own")
    MESSAGE_ID_FIELD_NUMBER: _ClassVar[int]
    READERS_OWN_FIELD_NUMBER: _ClassVar[int]
    message_id: str
    readers_own: bool
    def __init__(self, message_id: _Optional[str] = ..., readers_own: _Optional[bool] = ...) -> None: ...

class ModelReasoningV1(_message.Message):
    __slots__ = ("control", "tool_steps", "off_with_tools")
    CONTROL_FIELD_NUMBER: _ClassVar[int]
    TOOL_STEPS_FIELD_NUMBER: _ClassVar[int]
    OFF_WITH_TOOLS_FIELD_NUMBER: _ClassVar[int]
    control: str
    tool_steps: bool
    off_with_tools: bool
    def __init__(self, control: _Optional[str] = ..., tool_steps: _Optional[bool] = ..., off_with_tools: _Optional[bool] = ...) -> None: ...

class UnattendedGrantV1(_message.Message):
    __slots__ = ("grant_id", "chain_root_execution_id", "owner_user_id", "sensitive_tools", "continue_step_limit", "continue_output_limit", "chain", "continuation_index", "browser_submits", "webhook_grant")
    GRANT_ID_FIELD_NUMBER: _ClassVar[int]
    CHAIN_ROOT_EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    OWNER_USER_ID_FIELD_NUMBER: _ClassVar[int]
    SENSITIVE_TOOLS_FIELD_NUMBER: _ClassVar[int]
    CONTINUE_STEP_LIMIT_FIELD_NUMBER: _ClassVar[int]
    CONTINUE_OUTPUT_LIMIT_FIELD_NUMBER: _ClassVar[int]
    CHAIN_FIELD_NUMBER: _ClassVar[int]
    CONTINUATION_INDEX_FIELD_NUMBER: _ClassVar[int]
    BROWSER_SUBMITS_FIELD_NUMBER: _ClassVar[int]
    WEBHOOK_GRANT_FIELD_NUMBER: _ClassVar[int]
    grant_id: str
    chain_root_execution_id: str
    owner_user_id: str
    sensitive_tools: _containers.RepeatedCompositeFieldContainer[UnattendedGrantToolV1]
    continue_step_limit: bool
    continue_output_limit: bool
    chain: UnattendedChainLimitsV1
    continuation_index: int
    browser_submits: _containers.RepeatedScalarFieldContainer[str]
    webhook_grant: bool
    def __init__(self, grant_id: _Optional[str] = ..., chain_root_execution_id: _Optional[str] = ..., owner_user_id: _Optional[str] = ..., sensitive_tools: _Optional[_Iterable[_Union[UnattendedGrantToolV1, _Mapping]]] = ..., continue_step_limit: _Optional[bool] = ..., continue_output_limit: _Optional[bool] = ..., chain: _Optional[_Union[UnattendedChainLimitsV1, _Mapping]] = ..., continuation_index: _Optional[int] = ..., browser_submits: _Optional[_Iterable[str]] = ..., webhook_grant: _Optional[bool] = ...) -> None: ...

class UnattendedGrantToolV1(_message.Message):
    __slots__ = ("toolkit_name", "tool_name")
    TOOLKIT_NAME_FIELD_NUMBER: _ClassVar[int]
    TOOL_NAME_FIELD_NUMBER: _ClassVar[int]
    toolkit_name: str
    tool_name: str
    def __init__(self, toolkit_name: _Optional[str] = ..., tool_name: _Optional[str] = ...) -> None: ...

class UnattendedChainLimitsV1(_message.Message):
    __slots__ = ("max_continuations", "max_spend_usd", "deadline_unix_seconds")
    MAX_CONTINUATIONS_FIELD_NUMBER: _ClassVar[int]
    MAX_SPEND_USD_FIELD_NUMBER: _ClassVar[int]
    DEADLINE_UNIX_SECONDS_FIELD_NUMBER: _ClassVar[int]
    max_continuations: int
    max_spend_usd: float
    deadline_unix_seconds: int
    def __init__(self, max_continuations: _Optional[int] = ..., max_spend_usd: _Optional[float] = ..., deadline_unix_seconds: _Optional[int] = ...) -> None: ...

class McpTokenReferenceV1(_message.Message):
    __slots__ = ("resource", "reference", "revision", "toolkit_id")
    RESOURCE_FIELD_NUMBER: _ClassVar[int]
    REFERENCE_FIELD_NUMBER: _ClassVar[int]
    REVISION_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    resource: str
    reference: str
    revision: int
    toolkit_id: str
    def __init__(self, resource: _Optional[str] = ..., reference: _Optional[str] = ..., revision: _Optional[int] = ..., toolkit_id: _Optional[str] = ...) -> None: ...

class PlatformPreambleSnapshotV1(_message.Message):
    __slots__ = ("revision", "sha256", "text")
    REVISION_FIELD_NUMBER: _ClassVar[int]
    SHA256_FIELD_NUMBER: _ClassVar[int]
    TEXT_FIELD_NUMBER: _ClassVar[int]
    revision: int
    sha256: str
    text: str
    def __init__(self, revision: _Optional[int] = ..., sha256: _Optional[str] = ..., text: _Optional[str] = ...) -> None: ...

class SummaryModelSnapshotV1(_message.Message):
    __slots__ = ("llm_settings", "model_context_limits", "model_reasoning")
    LLM_SETTINGS_FIELD_NUMBER: _ClassVar[int]
    MODEL_CONTEXT_LIMITS_FIELD_NUMBER: _ClassVar[int]
    MODEL_REASONING_FIELD_NUMBER: _ClassVar[int]
    llm_settings: bytes
    model_context_limits: ModelContextLimitsV1
    model_reasoning: ModelReasoningV1
    def __init__(self, llm_settings: _Optional[bytes] = ..., model_context_limits: _Optional[_Union[ModelContextLimitsV1, _Mapping]] = ..., model_reasoning: _Optional[_Union[ModelReasoningV1, _Mapping]] = ...) -> None: ...

class ModelContextLimitsV1(_message.Message):
    __slots__ = ("context_window_tokens", "max_output_tokens", "context_window_fallback", "max_output_fallback", "max_input_tokens", "send_all_tools")
    CONTEXT_WINDOW_TOKENS_FIELD_NUMBER: _ClassVar[int]
    MAX_OUTPUT_TOKENS_FIELD_NUMBER: _ClassVar[int]
    CONTEXT_WINDOW_FALLBACK_FIELD_NUMBER: _ClassVar[int]
    MAX_OUTPUT_FALLBACK_FIELD_NUMBER: _ClassVar[int]
    MAX_INPUT_TOKENS_FIELD_NUMBER: _ClassVar[int]
    SEND_ALL_TOOLS_FIELD_NUMBER: _ClassVar[int]
    context_window_tokens: int
    max_output_tokens: int
    context_window_fallback: bool
    max_output_fallback: bool
    max_input_tokens: int
    send_all_tools: bool
    def __init__(self, context_window_tokens: _Optional[int] = ..., max_output_tokens: _Optional[int] = ..., context_window_fallback: _Optional[bool] = ..., max_output_fallback: _Optional[bool] = ..., max_input_tokens: _Optional[int] = ..., send_all_tools: _Optional[bool] = ...) -> None: ...

class ProjectContextSnapshotV1(_message.Message):
    __slots__ = ("id", "revision", "scope", "content", "activation_description")
    ID_FIELD_NUMBER: _ClassVar[int]
    REVISION_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    ACTIVATION_DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    id: str
    revision: str
    scope: str
    content: str
    activation_description: str
    def __init__(self, id: _Optional[str] = ..., revision: _Optional[str] = ..., scope: _Optional[str] = ..., content: _Optional[str] = ..., activation_description: _Optional[str] = ...) -> None: ...

class AgentExecutionArtifactReferenceV1(_message.Message):
    __slots__ = ("artifact_id", "immutable_version", "media_type", "byte_length", "digest", "classification")
    ARTIFACT_ID_FIELD_NUMBER: _ClassVar[int]
    IMMUTABLE_VERSION_FIELD_NUMBER: _ClassVar[int]
    MEDIA_TYPE_FIELD_NUMBER: _ClassVar[int]
    BYTE_LENGTH_FIELD_NUMBER: _ClassVar[int]
    DIGEST_FIELD_NUMBER: _ClassVar[int]
    CLASSIFICATION_FIELD_NUMBER: _ClassVar[int]
    artifact_id: str
    immutable_version: str
    media_type: str
    byte_length: int
    digest: _common_pb2.DigestV1
    classification: str
    def __init__(self, artifact_id: _Optional[str] = ..., immutable_version: _Optional[str] = ..., media_type: _Optional[str] = ..., byte_length: _Optional[int] = ..., digest: _Optional[_Union[_common_pb2.DigestV1, _Mapping]] = ..., classification: _Optional[str] = ...) -> None: ...

class AgentExecutionAttachmentContentV1(_message.Message):
    __slots__ = ("item_id", "content")
    ITEM_ID_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    item_id: str
    content: bytes
    def __init__(self, item_id: _Optional[str] = ..., content: _Optional[bytes] = ...) -> None: ...

class AgentExecutionResultV1(_message.Message):
    __slots__ = ("input_bundle_id", "input_bundle_digest", "request_entry_id", "request_immutable_version", "request_content_digest", "terminal_state", "result_artifact", "attachment_contents", "output_attachments")
    INPUT_BUNDLE_ID_FIELD_NUMBER: _ClassVar[int]
    INPUT_BUNDLE_DIGEST_FIELD_NUMBER: _ClassVar[int]
    REQUEST_ENTRY_ID_FIELD_NUMBER: _ClassVar[int]
    REQUEST_IMMUTABLE_VERSION_FIELD_NUMBER: _ClassVar[int]
    REQUEST_CONTENT_DIGEST_FIELD_NUMBER: _ClassVar[int]
    TERMINAL_STATE_FIELD_NUMBER: _ClassVar[int]
    RESULT_ARTIFACT_FIELD_NUMBER: _ClassVar[int]
    ATTACHMENT_CONTENTS_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_ATTACHMENTS_FIELD_NUMBER: _ClassVar[int]
    input_bundle_id: str
    input_bundle_digest: _common_pb2.DigestV1
    request_entry_id: str
    request_immutable_version: str
    request_content_digest: _common_pb2.DigestV1
    terminal_state: AgentExecutionTerminalStateV1
    result_artifact: AgentExecutionArtifactReferenceV1
    attachment_contents: _containers.RepeatedCompositeFieldContainer[AgentExecutionAttachmentContentV1]
    output_attachments: _containers.RepeatedCompositeFieldContainer[AgentExecutionOutputAttachmentV1]
    def __init__(self, input_bundle_id: _Optional[str] = ..., input_bundle_digest: _Optional[_Union[_common_pb2.DigestV1, _Mapping]] = ..., request_entry_id: _Optional[str] = ..., request_immutable_version: _Optional[str] = ..., request_content_digest: _Optional[_Union[_common_pb2.DigestV1, _Mapping]] = ..., terminal_state: _Optional[_Union[AgentExecutionTerminalStateV1, str]] = ..., result_artifact: _Optional[_Union[AgentExecutionArtifactReferenceV1, _Mapping]] = ..., attachment_contents: _Optional[_Iterable[_Union[AgentExecutionAttachmentContentV1, _Mapping]]] = ..., output_attachments: _Optional[_Iterable[_Union[AgentExecutionOutputAttachmentV1, _Mapping]]] = ...) -> None: ...

class AgentExecutionOutputAttachmentV1(_message.Message):
    __slots__ = ("item_id", "name", "bucket", "attachment_type", "content", "media_type", "size_bytes", "sha256")
    ITEM_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    BUCKET_FIELD_NUMBER: _ClassVar[int]
    ATTACHMENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    MEDIA_TYPE_FIELD_NUMBER: _ClassVar[int]
    SIZE_BYTES_FIELD_NUMBER: _ClassVar[int]
    SHA256_FIELD_NUMBER: _ClassVar[int]
    item_id: str
    name: str
    bucket: str
    attachment_type: str
    content: bytes
    media_type: str
    size_bytes: int
    sha256: str
    def __init__(self, item_id: _Optional[str] = ..., name: _Optional[str] = ..., bucket: _Optional[str] = ..., attachment_type: _Optional[str] = ..., content: _Optional[bytes] = ..., media_type: _Optional[str] = ..., size_bytes: _Optional[int] = ..., sha256: _Optional[str] = ...) -> None: ...

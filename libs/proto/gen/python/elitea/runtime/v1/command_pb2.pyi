from elitea.runtime.v1 import agent_pb2 as _agent_pb2
from elitea.runtime.v1 import indexing_pb2 as _indexing_pb2
from elitea.runtime.v1 import input_pb2 as _input_pb2
from elitea.runtime.v1 import security_context_pb2 as _security_context_pb2
from elitea.runtime.v1 import toolkit_pb2 as _toolkit_pb2
from elitea.runtime.v1 import validation_pb2 as _validation_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class WorkerCommandTypeV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    WORKER_COMMAND_TYPE_V1_UNSPECIFIED: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_START: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_RESUME: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_RETRY: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_RECONCILE: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_CONFIGURATION_VALIDATE: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_TOOLKIT_AVAILABLE_TOOLS: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_INDEX_INGEST: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_ADHOC: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_TOOLKIT_CALL_TOOL: _ClassVar[WorkerCommandTypeV1]
    WORKER_COMMAND_TYPE_V1_TOOLKIT_EXECUTE_READ: _ClassVar[WorkerCommandTypeV1]

class WorkerEgressModeV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    WORKER_EGRESS_MODE_V1_UNSPECIFIED: _ClassVar[WorkerEgressModeV1]
    WORKER_EGRESS_MODE_V1_OPEN: _ClassVar[WorkerEgressModeV1]
    WORKER_EGRESS_MODE_V1_ALLOWLIST: _ClassVar[WorkerEgressModeV1]

class WorkerDelegationModeV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    WORKER_DELEGATION_MODE_V1_UNSPECIFIED: _ClassVar[WorkerDelegationModeV1]
    WORKER_DELEGATION_MODE_V1_ENFORCE: _ClassVar[WorkerDelegationModeV1]
    WORKER_DELEGATION_MODE_V1_REPORT: _ClassVar[WorkerDelegationModeV1]

class WorkerCodePackagesModeV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    WORKER_CODE_PACKAGES_MODE_V1_UNSPECIFIED: _ClassVar[WorkerCodePackagesModeV1]
    WORKER_CODE_PACKAGES_MODE_V1_OPEN: _ClassVar[WorkerCodePackagesModeV1]
    WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST: _ClassVar[WorkerCodePackagesModeV1]
    WORKER_CODE_PACKAGES_MODE_V1_MIRROR: _ClassVar[WorkerCodePackagesModeV1]
WORKER_COMMAND_TYPE_V1_UNSPECIFIED: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_START: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_RESUME: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_RETRY: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_RECONCILE: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_CONFIGURATION_VALIDATE: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_TOOLKIT_AVAILABLE_TOOLS: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_INDEX_INGEST: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_ADHOC: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_TOOLKIT_CALL_TOOL: WorkerCommandTypeV1
WORKER_COMMAND_TYPE_V1_TOOLKIT_EXECUTE_READ: WorkerCommandTypeV1
WORKER_EGRESS_MODE_V1_UNSPECIFIED: WorkerEgressModeV1
WORKER_EGRESS_MODE_V1_OPEN: WorkerEgressModeV1
WORKER_EGRESS_MODE_V1_ALLOWLIST: WorkerEgressModeV1
WORKER_DELEGATION_MODE_V1_UNSPECIFIED: WorkerDelegationModeV1
WORKER_DELEGATION_MODE_V1_ENFORCE: WorkerDelegationModeV1
WORKER_DELEGATION_MODE_V1_REPORT: WorkerDelegationModeV1
WORKER_CODE_PACKAGES_MODE_V1_UNSPECIFIED: WorkerCodePackagesModeV1
WORKER_CODE_PACKAGES_MODE_V1_OPEN: WorkerCodePackagesModeV1
WORKER_CODE_PACKAGES_MODE_V1_ALLOWLIST: WorkerCodePackagesModeV1
WORKER_CODE_PACKAGES_MODE_V1_MIRROR: WorkerCodePackagesModeV1

class WorkerCommandV1(_message.Message):
    __slots__ = ("protocol_revision", "command_id", "idempotency_key", "command_type", "execution_id", "generation", "dispatch_ordinal", "root_execution_id", "parent_execution_id", "parent_call_id", "tenant_id", "resource_project_id", "projection_project_id", "principal_ref", "input_bundle_ref", "capability_id", "capability_version", "resource_class", "isolation_class", "priority", "deadline_unix_millis", "traceparent", "tracestate", "limits_revision", "configuration_validation", "toolkit_available_tools", "index_ingest", "agent_execution", "toolkit_call_tool", "toolkit_execute_read", "security_context_ref", "egress_policy", "delegation_policy", "approval_policy", "run_caps", "output_contracts", "content_controls", "root_budget", "code_packages", "run_origin")
    PROTOCOL_REVISION_FIELD_NUMBER: _ClassVar[int]
    COMMAND_ID_FIELD_NUMBER: _ClassVar[int]
    IDEMPOTENCY_KEY_FIELD_NUMBER: _ClassVar[int]
    COMMAND_TYPE_FIELD_NUMBER: _ClassVar[int]
    EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    GENERATION_FIELD_NUMBER: _ClassVar[int]
    DISPATCH_ORDINAL_FIELD_NUMBER: _ClassVar[int]
    ROOT_EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    PARENT_EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    PARENT_CALL_ID_FIELD_NUMBER: _ClassVar[int]
    TENANT_ID_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    PROJECTION_PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    PRINCIPAL_REF_FIELD_NUMBER: _ClassVar[int]
    INPUT_BUNDLE_REF_FIELD_NUMBER: _ClassVar[int]
    CAPABILITY_ID_FIELD_NUMBER: _ClassVar[int]
    CAPABILITY_VERSION_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_CLASS_FIELD_NUMBER: _ClassVar[int]
    ISOLATION_CLASS_FIELD_NUMBER: _ClassVar[int]
    PRIORITY_FIELD_NUMBER: _ClassVar[int]
    DEADLINE_UNIX_MILLIS_FIELD_NUMBER: _ClassVar[int]
    TRACEPARENT_FIELD_NUMBER: _ClassVar[int]
    TRACESTATE_FIELD_NUMBER: _ClassVar[int]
    LIMITS_REVISION_FIELD_NUMBER: _ClassVar[int]
    CONFIGURATION_VALIDATION_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_AVAILABLE_TOOLS_FIELD_NUMBER: _ClassVar[int]
    INDEX_INGEST_FIELD_NUMBER: _ClassVar[int]
    AGENT_EXECUTION_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_CALL_TOOL_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_EXECUTE_READ_FIELD_NUMBER: _ClassVar[int]
    SECURITY_CONTEXT_REF_FIELD_NUMBER: _ClassVar[int]
    EGRESS_POLICY_FIELD_NUMBER: _ClassVar[int]
    DELEGATION_POLICY_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_POLICY_FIELD_NUMBER: _ClassVar[int]
    RUN_CAPS_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_CONTRACTS_FIELD_NUMBER: _ClassVar[int]
    CONTENT_CONTROLS_FIELD_NUMBER: _ClassVar[int]
    ROOT_BUDGET_FIELD_NUMBER: _ClassVar[int]
    CODE_PACKAGES_FIELD_NUMBER: _ClassVar[int]
    RUN_ORIGIN_FIELD_NUMBER: _ClassVar[int]
    protocol_revision: str
    command_id: str
    idempotency_key: str
    command_type: WorkerCommandTypeV1
    execution_id: str
    generation: int
    dispatch_ordinal: int
    root_execution_id: str
    parent_execution_id: str
    parent_call_id: str
    tenant_id: str
    resource_project_id: str
    projection_project_id: str
    principal_ref: str
    input_bundle_ref: _input_pb2.ExecutionInputBundleReferenceV1
    capability_id: str
    capability_version: str
    resource_class: str
    isolation_class: str
    priority: int
    deadline_unix_millis: int
    traceparent: str
    tracestate: str
    limits_revision: str
    configuration_validation: _validation_pb2.ConfigurationValidationCommandV1
    toolkit_available_tools: _toolkit_pb2.ToolkitAvailableToolsCommandV1
    index_ingest: _indexing_pb2.IndexIngestCommandV1
    agent_execution: _agent_pb2.AgentExecutionCommandV1
    toolkit_call_tool: _toolkit_pb2.ToolkitCallToolCommandV1
    toolkit_execute_read: _toolkit_pb2.ToolkitExecuteReadCommandV1
    security_context_ref: _security_context_pb2.ExecutionSecurityContextReferenceV1
    egress_policy: WorkerEgressPolicyV1
    delegation_policy: WorkerDelegationPolicyV1
    approval_policy: WorkerApprovalPolicyV1
    run_caps: WorkerRunCapsV1
    output_contracts: WorkerOutputContractsV1
    content_controls: WorkerContentControlsV1
    root_budget: RootBudgetEnvelopeV1
    code_packages: WorkerCodePackagesV1
    run_origin: WorkerRunOriginV1
    def __init__(self, protocol_revision: _Optional[str] = ..., command_id: _Optional[str] = ..., idempotency_key: _Optional[str] = ..., command_type: _Optional[_Union[WorkerCommandTypeV1, str]] = ..., execution_id: _Optional[str] = ..., generation: _Optional[int] = ..., dispatch_ordinal: _Optional[int] = ..., root_execution_id: _Optional[str] = ..., parent_execution_id: _Optional[str] = ..., parent_call_id: _Optional[str] = ..., tenant_id: _Optional[str] = ..., resource_project_id: _Optional[str] = ..., projection_project_id: _Optional[str] = ..., principal_ref: _Optional[str] = ..., input_bundle_ref: _Optional[_Union[_input_pb2.ExecutionInputBundleReferenceV1, _Mapping]] = ..., capability_id: _Optional[str] = ..., capability_version: _Optional[str] = ..., resource_class: _Optional[str] = ..., isolation_class: _Optional[str] = ..., priority: _Optional[int] = ..., deadline_unix_millis: _Optional[int] = ..., traceparent: _Optional[str] = ..., tracestate: _Optional[str] = ..., limits_revision: _Optional[str] = ..., configuration_validation: _Optional[_Union[_validation_pb2.ConfigurationValidationCommandV1, _Mapping]] = ..., toolkit_available_tools: _Optional[_Union[_toolkit_pb2.ToolkitAvailableToolsCommandV1, _Mapping]] = ..., index_ingest: _Optional[_Union[_indexing_pb2.IndexIngestCommandV1, _Mapping]] = ..., agent_execution: _Optional[_Union[_agent_pb2.AgentExecutionCommandV1, _Mapping]] = ..., toolkit_call_tool: _Optional[_Union[_toolkit_pb2.ToolkitCallToolCommandV1, _Mapping]] = ..., toolkit_execute_read: _Optional[_Union[_toolkit_pb2.ToolkitExecuteReadCommandV1, _Mapping]] = ..., security_context_ref: _Optional[_Union[_security_context_pb2.ExecutionSecurityContextReferenceV1, _Mapping]] = ..., egress_policy: _Optional[_Union[WorkerEgressPolicyV1, _Mapping]] = ..., delegation_policy: _Optional[_Union[WorkerDelegationPolicyV1, _Mapping]] = ..., approval_policy: _Optional[_Union[WorkerApprovalPolicyV1, _Mapping]] = ..., run_caps: _Optional[_Union[WorkerRunCapsV1, _Mapping]] = ..., output_contracts: _Optional[_Union[WorkerOutputContractsV1, _Mapping]] = ..., content_controls: _Optional[_Union[WorkerContentControlsV1, _Mapping]] = ..., root_budget: _Optional[_Union[RootBudgetEnvelopeV1, _Mapping]] = ..., code_packages: _Optional[_Union[WorkerCodePackagesV1, _Mapping]] = ..., run_origin: _Optional[_Union[WorkerRunOriginV1, _Mapping]] = ...) -> None: ...

class WorkerRunOriginV1(_message.Message):
    __slots__ = ("trigger_origin",)
    TRIGGER_ORIGIN_FIELD_NUMBER: _ClassVar[int]
    trigger_origin: str
    def __init__(self, trigger_origin: _Optional[str] = ...) -> None: ...

class RootBudgetEnvelopeV1(_message.Message):
    __slots__ = ("root_execution_id", "max_total_tokens", "max_total_cost_micros", "hard_deadline_unix_ms", "max_child_spawns", "max_delegation_depth")
    ROOT_EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    MAX_TOTAL_TOKENS_FIELD_NUMBER: _ClassVar[int]
    MAX_TOTAL_COST_MICROS_FIELD_NUMBER: _ClassVar[int]
    HARD_DEADLINE_UNIX_MS_FIELD_NUMBER: _ClassVar[int]
    MAX_CHILD_SPAWNS_FIELD_NUMBER: _ClassVar[int]
    MAX_DELEGATION_DEPTH_FIELD_NUMBER: _ClassVar[int]
    root_execution_id: str
    max_total_tokens: int
    max_total_cost_micros: int
    hard_deadline_unix_ms: int
    max_child_spawns: int
    max_delegation_depth: int
    def __init__(self, root_execution_id: _Optional[str] = ..., max_total_tokens: _Optional[int] = ..., max_total_cost_micros: _Optional[int] = ..., hard_deadline_unix_ms: _Optional[int] = ..., max_child_spawns: _Optional[int] = ..., max_delegation_depth: _Optional[int] = ...) -> None: ...

class WorkerEgressPolicyV1(_message.Message):
    __slots__ = ("mode", "allow", "private_allow")
    MODE_FIELD_NUMBER: _ClassVar[int]
    ALLOW_FIELD_NUMBER: _ClassVar[int]
    PRIVATE_ALLOW_FIELD_NUMBER: _ClassVar[int]
    mode: WorkerEgressModeV1
    allow: _containers.RepeatedScalarFieldContainer[str]
    private_allow: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, mode: _Optional[_Union[WorkerEgressModeV1, str]] = ..., allow: _Optional[_Iterable[str]] = ..., private_allow: _Optional[_Iterable[str]] = ...) -> None: ...

class WorkerDelegationPolicyV1(_message.Message):
    __slots__ = ("max_depth", "mode", "root_data_classes", "principal_bound", "grants", "root_application_id", "grants_enforced")
    MAX_DEPTH_FIELD_NUMBER: _ClassVar[int]
    MODE_FIELD_NUMBER: _ClassVar[int]
    ROOT_DATA_CLASSES_FIELD_NUMBER: _ClassVar[int]
    PRINCIPAL_BOUND_FIELD_NUMBER: _ClassVar[int]
    GRANTS_FIELD_NUMBER: _ClassVar[int]
    ROOT_APPLICATION_ID_FIELD_NUMBER: _ClassVar[int]
    GRANTS_ENFORCED_FIELD_NUMBER: _ClassVar[int]
    max_depth: int
    mode: WorkerDelegationModeV1
    root_data_classes: _containers.RepeatedScalarFieldContainer[str]
    principal_bound: WorkerPrincipalBoundV1
    grants: _containers.RepeatedCompositeFieldContainer[WorkerDelegationGrantV1]
    root_application_id: str
    grants_enforced: bool
    def __init__(self, max_depth: _Optional[int] = ..., mode: _Optional[_Union[WorkerDelegationModeV1, str]] = ..., root_data_classes: _Optional[_Iterable[str]] = ..., principal_bound: _Optional[_Union[WorkerPrincipalBoundV1, _Mapping]] = ..., grants: _Optional[_Iterable[_Union[WorkerDelegationGrantV1, _Mapping]]] = ..., root_application_id: _Optional[str] = ..., grants_enforced: _Optional[bool] = ...) -> None: ...

class WorkerDelegationGrantV1(_message.Message):
    __slots__ = ("caller_application_id", "callee_application_id", "edge_kind", "grant_id", "digest", "grant_set")
    CALLER_APPLICATION_ID_FIELD_NUMBER: _ClassVar[int]
    CALLEE_APPLICATION_ID_FIELD_NUMBER: _ClassVar[int]
    EDGE_KIND_FIELD_NUMBER: _ClassVar[int]
    GRANT_ID_FIELD_NUMBER: _ClassVar[int]
    DIGEST_FIELD_NUMBER: _ClassVar[int]
    GRANT_SET_FIELD_NUMBER: _ClassVar[int]
    caller_application_id: str
    callee_application_id: str
    edge_kind: str
    grant_id: str
    digest: str
    grant_set: str
    def __init__(self, caller_application_id: _Optional[str] = ..., callee_application_id: _Optional[str] = ..., edge_kind: _Optional[str] = ..., grant_id: _Optional[str] = ..., digest: _Optional[str] = ..., grant_set: _Optional[str] = ...) -> None: ...

class WorkerPrincipalBoundV1(_message.Message):
    __slots__ = ("bounded", "toolkits", "credentials_bounded", "credential_reference_ids", "data_classes")
    BOUNDED_FIELD_NUMBER: _ClassVar[int]
    TOOLKITS_FIELD_NUMBER: _ClassVar[int]
    CREDENTIALS_BOUNDED_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_REFERENCE_IDS_FIELD_NUMBER: _ClassVar[int]
    DATA_CLASSES_FIELD_NUMBER: _ClassVar[int]
    bounded: bool
    toolkits: _containers.RepeatedCompositeFieldContainer[WorkerPrincipalToolkitV1]
    credentials_bounded: bool
    credential_reference_ids: _containers.RepeatedScalarFieldContainer[str]
    data_classes: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, bounded: _Optional[bool] = ..., toolkits: _Optional[_Iterable[_Union[WorkerPrincipalToolkitV1, _Mapping]]] = ..., credentials_bounded: _Optional[bool] = ..., credential_reference_ids: _Optional[_Iterable[str]] = ..., data_classes: _Optional[_Iterable[str]] = ...) -> None: ...

class WorkerPrincipalToolkitV1(_message.Message):
    __slots__ = ("toolkit_id", "all_tools", "tool_names")
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    ALL_TOOLS_FIELD_NUMBER: _ClassVar[int]
    TOOL_NAMES_FIELD_NUMBER: _ClassVar[int]
    toolkit_id: str
    all_tools: bool
    tool_names: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, toolkit_id: _Optional[str] = ..., all_tools: _Optional[bool] = ..., tool_names: _Optional[_Iterable[str]] = ...) -> None: ...

class WorkerApprovalPolicyV1(_message.Message):
    __slots__ = ("risk_tier", "approval_categories")
    RISK_TIER_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_CATEGORIES_FIELD_NUMBER: _ClassVar[int]
    risk_tier: str
    approval_categories: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, risk_tier: _Optional[str] = ..., approval_categories: _Optional[_Iterable[str]] = ...) -> None: ...

class WorkerContentControlsV1(_message.Message):
    __slots__ = ("disclosure_text", "disclosure_opt_out_toolkit_types", "platform_preamble_sha256", "platform_preamble_revision", "untrusted_read_then_act")
    DISCLOSURE_TEXT_FIELD_NUMBER: _ClassVar[int]
    DISCLOSURE_OPT_OUT_TOOLKIT_TYPES_FIELD_NUMBER: _ClassVar[int]
    PLATFORM_PREAMBLE_SHA256_FIELD_NUMBER: _ClassVar[int]
    PLATFORM_PREAMBLE_REVISION_FIELD_NUMBER: _ClassVar[int]
    UNTRUSTED_READ_THEN_ACT_FIELD_NUMBER: _ClassVar[int]
    disclosure_text: str
    disclosure_opt_out_toolkit_types: _containers.RepeatedScalarFieldContainer[str]
    platform_preamble_sha256: str
    platform_preamble_revision: int
    untrusted_read_then_act: bool
    def __init__(self, disclosure_text: _Optional[str] = ..., disclosure_opt_out_toolkit_types: _Optional[_Iterable[str]] = ..., platform_preamble_sha256: _Optional[str] = ..., platform_preamble_revision: _Optional[int] = ..., untrusted_read_then_act: _Optional[bool] = ...) -> None: ...

class WorkerRunCapsV1(_message.Message):
    __slots__ = ("max_tool_calls", "max_model_turns", "max_records_read")
    MAX_TOOL_CALLS_FIELD_NUMBER: _ClassVar[int]
    MAX_MODEL_TURNS_FIELD_NUMBER: _ClassVar[int]
    MAX_RECORDS_READ_FIELD_NUMBER: _ClassVar[int]
    max_tool_calls: int
    max_model_turns: int
    max_records_read: int
    def __init__(self, max_tool_calls: _Optional[int] = ..., max_model_turns: _Optional[int] = ..., max_records_read: _Optional[int] = ...) -> None: ...

class WorkerOutputContractsV1(_message.Message):
    __slots__ = ("revision",)
    REVISION_FIELD_NUMBER: _ClassVar[int]
    revision: int
    def __init__(self, revision: _Optional[int] = ...) -> None: ...

class WorkerCodePackagesV1(_message.Message):
    __slots__ = ("mode", "allow", "npm_registry", "jsr_registry", "crates_registry", "pyodide_registry", "pypi_registry")
    MODE_FIELD_NUMBER: _ClassVar[int]
    ALLOW_FIELD_NUMBER: _ClassVar[int]
    NPM_REGISTRY_FIELD_NUMBER: _ClassVar[int]
    JSR_REGISTRY_FIELD_NUMBER: _ClassVar[int]
    CRATES_REGISTRY_FIELD_NUMBER: _ClassVar[int]
    PYODIDE_REGISTRY_FIELD_NUMBER: _ClassVar[int]
    PYPI_REGISTRY_FIELD_NUMBER: _ClassVar[int]
    mode: WorkerCodePackagesModeV1
    allow: _containers.RepeatedScalarFieldContainer[str]
    npm_registry: str
    jsr_registry: str
    crates_registry: str
    pyodide_registry: str
    pypi_registry: str
    def __init__(self, mode: _Optional[_Union[WorkerCodePackagesModeV1, str]] = ..., allow: _Optional[_Iterable[str]] = ..., npm_registry: _Optional[str] = ..., jsr_registry: _Optional[str] = ..., crates_registry: _Optional[str] = ..., pyodide_registry: _Optional[str] = ..., pypi_registry: _Optional[str] = ...) -> None: ...

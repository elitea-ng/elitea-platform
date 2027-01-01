from google.protobuf.internal import containers as _containers
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class AdminToolListRequestV1(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class AdminToolListResponseV1(_message.Message):
    __slots__ = ("result_json",)
    RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    result_json: bytes
    def __init__(self, result_json: _Optional[bytes] = ...) -> None: ...

class AdminToolCallRequestV1(_message.Message):
    __slots__ = ("name", "arguments_json")
    NAME_FIELD_NUMBER: _ClassVar[int]
    ARGUMENTS_JSON_FIELD_NUMBER: _ClassVar[int]
    name: str
    arguments_json: bytes
    def __init__(self, name: _Optional[str] = ..., arguments_json: _Optional[bytes] = ...) -> None: ...

class AdminToolCallResponseV1(_message.Message):
    __slots__ = ("result_json",)
    RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    result_json: bytes
    def __init__(self, result_json: _Optional[bytes] = ...) -> None: ...

class InternalToolScopeV1(_message.Message):
    __slots__ = ("project_id", "scope")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    scope: str
    def __init__(self, project_id: _Optional[str] = ..., scope: _Optional[str] = ...) -> None: ...

class InternalToolRefusalV1(_message.Message):
    __slots__ = ("http_status", "body")
    HTTP_STATUS_FIELD_NUMBER: _ClassVar[int]
    BODY_FIELD_NUMBER: _ClassVar[int]
    http_status: int
    body: bytes
    def __init__(self, http_status: _Optional[int] = ..., body: _Optional[bytes] = ...) -> None: ...

class InternalToolRpcErrorV1(_message.Message):
    __slots__ = ("code", "message")
    CODE_FIELD_NUMBER: _ClassVar[int]
    MESSAGE_FIELD_NUMBER: _ClassVar[int]
    code: int
    message: str
    def __init__(self, code: _Optional[int] = ..., message: _Optional[str] = ...) -> None: ...

class InternalToolListRequestV1(_message.Message):
    __slots__ = ("scope",)
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    scope: InternalToolScopeV1
    def __init__(self, scope: _Optional[_Union[InternalToolScopeV1, _Mapping]] = ...) -> None: ...

class InternalToolListResponseV1(_message.Message):
    __slots__ = ("result_json", "error")
    RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    result_json: bytes
    error: InternalToolRpcErrorV1
    def __init__(self, result_json: _Optional[bytes] = ..., error: _Optional[_Union[InternalToolRpcErrorV1, _Mapping]] = ...) -> None: ...

class InternalToolCallRequestV1(_message.Message):
    __slots__ = ("scope", "name", "arguments_json")
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    ARGUMENTS_JSON_FIELD_NUMBER: _ClassVar[int]
    scope: InternalToolScopeV1
    name: str
    arguments_json: bytes
    def __init__(self, scope: _Optional[_Union[InternalToolScopeV1, _Mapping]] = ..., name: _Optional[str] = ..., arguments_json: _Optional[bytes] = ...) -> None: ...

class InternalToolProgressV1(_message.Message):
    __slots__ = ("stage",)
    STAGE_FIELD_NUMBER: _ClassVar[int]
    stage: str
    def __init__(self, stage: _Optional[str] = ...) -> None: ...

class InternalToolCallFrameV1(_message.Message):
    __slots__ = ("progress", "result_json", "error")
    PROGRESS_FIELD_NUMBER: _ClassVar[int]
    RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    progress: InternalToolProgressV1
    result_json: bytes
    error: InternalToolRpcErrorV1
    def __init__(self, progress: _Optional[_Union[InternalToolProgressV1, _Mapping]] = ..., result_json: _Optional[bytes] = ..., error: _Optional[_Union[InternalToolRpcErrorV1, _Mapping]] = ...) -> None: ...

class InternalToolInvokeRequestV1(_message.Message):
    __slots__ = ("project_id", "toolkit_id", "tool_name", "tool_params_json", "request_id")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOL_NAME_FIELD_NUMBER: _ClassVar[int]
    TOOL_PARAMS_JSON_FIELD_NUMBER: _ClassVar[int]
    REQUEST_ID_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    toolkit_id: str
    tool_name: str
    tool_params_json: bytes
    request_id: str
    def __init__(self, project_id: _Optional[str] = ..., toolkit_id: _Optional[str] = ..., tool_name: _Optional[str] = ..., tool_params_json: _Optional[bytes] = ..., request_id: _Optional[str] = ...) -> None: ...

class InternalToolInvokeFrameV1(_message.Message):
    __slots__ = ("progress", "result_json")
    PROGRESS_FIELD_NUMBER: _ClassVar[int]
    RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    progress: InternalToolProgressV1
    result_json: bytes
    def __init__(self, progress: _Optional[_Union[InternalToolProgressV1, _Mapping]] = ..., result_json: _Optional[bytes] = ...) -> None: ...

class SearchCapabilitiesRequestV1(_message.Message):
    __slots__ = ("project_id", "query", "kinds", "tags", "limit")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    QUERY_FIELD_NUMBER: _ClassVar[int]
    KINDS_FIELD_NUMBER: _ClassVar[int]
    TAGS_FIELD_NUMBER: _ClassVar[int]
    LIMIT_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    query: str
    kinds: _containers.RepeatedScalarFieldContainer[str]
    tags: _containers.RepeatedScalarFieldContainer[str]
    limit: int
    def __init__(self, project_id: _Optional[str] = ..., query: _Optional[str] = ..., kinds: _Optional[_Iterable[str]] = ..., tags: _Optional[_Iterable[str]] = ..., limit: _Optional[int] = ...) -> None: ...

class CapabilityIndexEntryV1(_message.Message):
    __slots__ = ("id", "version_id", "kind", "name", "tags", "summary", "trust")
    ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    TAGS_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    TRUST_FIELD_NUMBER: _ClassVar[int]
    id: str
    version_id: str
    kind: str
    name: str
    tags: _containers.RepeatedScalarFieldContainer[str]
    summary: str
    trust: str
    def __init__(self, id: _Optional[str] = ..., version_id: _Optional[str] = ..., kind: _Optional[str] = ..., name: _Optional[str] = ..., tags: _Optional[_Iterable[str]] = ..., summary: _Optional[str] = ..., trust: _Optional[str] = ...) -> None: ...

class SearchCapabilitiesResponseV1(_message.Message):
    __slots__ = ("items", "total_matching", "note")
    ITEMS_FIELD_NUMBER: _ClassVar[int]
    TOTAL_MATCHING_FIELD_NUMBER: _ClassVar[int]
    NOTE_FIELD_NUMBER: _ClassVar[int]
    items: _containers.RepeatedCompositeFieldContainer[CapabilityIndexEntryV1]
    total_matching: int
    note: str
    def __init__(self, items: _Optional[_Iterable[_Union[CapabilityIndexEntryV1, _Mapping]]] = ..., total_matching: _Optional[int] = ..., note: _Optional[str] = ...) -> None: ...

class DescribeCapabilityRequestV1(_message.Message):
    __slots__ = ("project_id", "kind", "id", "version_id")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    kind: str
    id: str
    version_id: str
    def __init__(self, project_id: _Optional[str] = ..., kind: _Optional[str] = ..., id: _Optional[str] = ..., version_id: _Optional[str] = ...) -> None: ...

class DescribeCapabilityResponseV1(_message.Message):
    __slots__ = ("id", "version_id", "kind", "name", "trust", "spec_json", "truncated")
    ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    TRUST_FIELD_NUMBER: _ClassVar[int]
    SPEC_JSON_FIELD_NUMBER: _ClassVar[int]
    TRUNCATED_FIELD_NUMBER: _ClassVar[int]
    id: str
    version_id: str
    kind: str
    name: str
    trust: str
    spec_json: bytes
    truncated: bool
    def __init__(self, id: _Optional[str] = ..., version_id: _Optional[str] = ..., kind: _Optional[str] = ..., name: _Optional[str] = ..., trust: _Optional[str] = ..., spec_json: _Optional[bytes] = ..., truncated: _Optional[bool] = ...) -> None: ...

class AdmitDelegatedLaunchRequestV1(_message.Message):
    __slots__ = ("project_id", "parent_execution_id", "parent_generation", "kind", "id", "version_id", "active_ancestor_ids", "current_depth", "claim_id", "fence_token", "parent_launch_id", "call_id", "batch_event_id", "ordinal", "arguments_sha256", "discovery_floor_supported")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    PARENT_EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    PARENT_GENERATION_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    ACTIVE_ANCESTOR_IDS_FIELD_NUMBER: _ClassVar[int]
    CURRENT_DEPTH_FIELD_NUMBER: _ClassVar[int]
    CLAIM_ID_FIELD_NUMBER: _ClassVar[int]
    FENCE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    PARENT_LAUNCH_ID_FIELD_NUMBER: _ClassVar[int]
    CALL_ID_FIELD_NUMBER: _ClassVar[int]
    BATCH_EVENT_ID_FIELD_NUMBER: _ClassVar[int]
    ORDINAL_FIELD_NUMBER: _ClassVar[int]
    ARGUMENTS_SHA256_FIELD_NUMBER: _ClassVar[int]
    DISCOVERY_FLOOR_SUPPORTED_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    parent_execution_id: str
    parent_generation: int
    kind: str
    id: str
    version_id: str
    active_ancestor_ids: _containers.RepeatedScalarFieldContainer[str]
    current_depth: int
    claim_id: str
    fence_token: bytes
    parent_launch_id: str
    call_id: str
    batch_event_id: str
    ordinal: int
    arguments_sha256: str
    discovery_floor_supported: bool
    def __init__(self, project_id: _Optional[str] = ..., parent_execution_id: _Optional[str] = ..., parent_generation: _Optional[int] = ..., kind: _Optional[str] = ..., id: _Optional[str] = ..., version_id: _Optional[str] = ..., active_ancestor_ids: _Optional[_Iterable[str]] = ..., current_depth: _Optional[int] = ..., claim_id: _Optional[str] = ..., fence_token: _Optional[bytes] = ..., parent_launch_id: _Optional[str] = ..., call_id: _Optional[str] = ..., batch_event_id: _Optional[str] = ..., ordinal: _Optional[int] = ..., arguments_sha256: _Optional[str] = ..., discovery_floor_supported: _Optional[bool] = ...) -> None: ...

class AdmitDelegatedLaunchResponseV1(_message.Message):
    __slots__ = ("admitted", "refusal_code", "refusal_message", "application_id", "version_id", "kind", "name", "frozen_application_json", "grant_json", "required_toolkit_types", "required_data_classes", "launch_id", "launch_digest_sha256", "definition_sha256", "admitted_depth", "durable_thread_supported")
    ADMITTED_FIELD_NUMBER: _ClassVar[int]
    REFUSAL_CODE_FIELD_NUMBER: _ClassVar[int]
    REFUSAL_MESSAGE_FIELD_NUMBER: _ClassVar[int]
    APPLICATION_ID_FIELD_NUMBER: _ClassVar[int]
    VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    FROZEN_APPLICATION_JSON_FIELD_NUMBER: _ClassVar[int]
    GRANT_JSON_FIELD_NUMBER: _ClassVar[int]
    REQUIRED_TOOLKIT_TYPES_FIELD_NUMBER: _ClassVar[int]
    REQUIRED_DATA_CLASSES_FIELD_NUMBER: _ClassVar[int]
    LAUNCH_ID_FIELD_NUMBER: _ClassVar[int]
    LAUNCH_DIGEST_SHA256_FIELD_NUMBER: _ClassVar[int]
    DEFINITION_SHA256_FIELD_NUMBER: _ClassVar[int]
    ADMITTED_DEPTH_FIELD_NUMBER: _ClassVar[int]
    DURABLE_THREAD_SUPPORTED_FIELD_NUMBER: _ClassVar[int]
    admitted: bool
    refusal_code: str
    refusal_message: str
    application_id: str
    version_id: str
    kind: str
    name: str
    frozen_application_json: bytes
    grant_json: bytes
    required_toolkit_types: _containers.RepeatedScalarFieldContainer[str]
    required_data_classes: _containers.RepeatedScalarFieldContainer[str]
    launch_id: str
    launch_digest_sha256: str
    definition_sha256: str
    admitted_depth: int
    durable_thread_supported: bool
    def __init__(self, admitted: _Optional[bool] = ..., refusal_code: _Optional[str] = ..., refusal_message: _Optional[str] = ..., application_id: _Optional[str] = ..., version_id: _Optional[str] = ..., kind: _Optional[str] = ..., name: _Optional[str] = ..., frozen_application_json: _Optional[bytes] = ..., grant_json: _Optional[bytes] = ..., required_toolkit_types: _Optional[_Iterable[str]] = ..., required_data_classes: _Optional[_Iterable[str]] = ..., launch_id: _Optional[str] = ..., launch_digest_sha256: _Optional[str] = ..., definition_sha256: _Optional[str] = ..., admitted_depth: _Optional[int] = ..., durable_thread_supported: _Optional[bool] = ...) -> None: ...

class ReadSkillFileRequestV1(_message.Message):
    __slots__ = ("project_id", "skill_id", "skill_version_id", "manifest_sha256", "path", "offset_bytes", "max_bytes", "allow_binary")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    SKILL_ID_FIELD_NUMBER: _ClassVar[int]
    SKILL_VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    MANIFEST_SHA256_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    OFFSET_BYTES_FIELD_NUMBER: _ClassVar[int]
    MAX_BYTES_FIELD_NUMBER: _ClassVar[int]
    ALLOW_BINARY_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    skill_id: str
    skill_version_id: str
    manifest_sha256: str
    path: str
    offset_bytes: int
    max_bytes: int
    allow_binary: bool
    def __init__(self, project_id: _Optional[str] = ..., skill_id: _Optional[str] = ..., skill_version_id: _Optional[str] = ..., manifest_sha256: _Optional[str] = ..., path: _Optional[str] = ..., offset_bytes: _Optional[int] = ..., max_bytes: _Optional[int] = ..., allow_binary: _Optional[bool] = ...) -> None: ...

class ReadSkillFileResponseV1(_message.Message):
    __slots__ = ("path", "manifest_sha256", "file_sha256", "content_type", "is_text", "total_size_bytes", "offset_bytes", "content", "eof", "truncated")
    PATH_FIELD_NUMBER: _ClassVar[int]
    MANIFEST_SHA256_FIELD_NUMBER: _ClassVar[int]
    FILE_SHA256_FIELD_NUMBER: _ClassVar[int]
    CONTENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    IS_TEXT_FIELD_NUMBER: _ClassVar[int]
    TOTAL_SIZE_BYTES_FIELD_NUMBER: _ClassVar[int]
    OFFSET_BYTES_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    EOF_FIELD_NUMBER: _ClassVar[int]
    TRUNCATED_FIELD_NUMBER: _ClassVar[int]
    path: str
    manifest_sha256: str
    file_sha256: str
    content_type: str
    is_text: bool
    total_size_bytes: int
    offset_bytes: int
    content: bytes
    eof: bool
    truncated: bool
    def __init__(self, path: _Optional[str] = ..., manifest_sha256: _Optional[str] = ..., file_sha256: _Optional[str] = ..., content_type: _Optional[str] = ..., is_text: _Optional[bool] = ..., total_size_bytes: _Optional[int] = ..., offset_bytes: _Optional[int] = ..., content: _Optional[bytes] = ..., eof: _Optional[bool] = ..., truncated: _Optional[bool] = ...) -> None: ...

class SearchSkillsRequestV1(_message.Message):
    __slots__ = ("project_id", "query")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    QUERY_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    query: str
    def __init__(self, project_id: _Optional[str] = ..., query: _Optional[str] = ...) -> None: ...

class SkillSearchEntryV1(_message.Message):
    __slots__ = ("skill_id", "skill_version_id", "name", "description", "argument_hint")
    SKILL_ID_FIELD_NUMBER: _ClassVar[int]
    SKILL_VERSION_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    ARGUMENT_HINT_FIELD_NUMBER: _ClassVar[int]
    skill_id: str
    skill_version_id: str
    name: str
    description: str
    argument_hint: str
    def __init__(self, skill_id: _Optional[str] = ..., skill_version_id: _Optional[str] = ..., name: _Optional[str] = ..., description: _Optional[str] = ..., argument_hint: _Optional[str] = ...) -> None: ...

class SearchSkillsResponseV1(_message.Message):
    __slots__ = ("skills", "total_matching", "capped")
    SKILLS_FIELD_NUMBER: _ClassVar[int]
    TOTAL_MATCHING_FIELD_NUMBER: _ClassVar[int]
    CAPPED_FIELD_NUMBER: _ClassVar[int]
    skills: _containers.RepeatedCompositeFieldContainer[SkillSearchEntryV1]
    total_matching: int
    capped: bool
    def __init__(self, skills: _Optional[_Iterable[_Union[SkillSearchEntryV1, _Mapping]]] = ..., total_matching: _Optional[int] = ..., capped: _Optional[bool] = ...) -> None: ...

class ProviderToolListRequestV1(_message.Message):
    __slots__ = ("project_id", "toolkit_id")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    toolkit_id: str
    def __init__(self, project_id: _Optional[str] = ..., toolkit_id: _Optional[str] = ...) -> None: ...

class ProviderToolV1(_message.Message):
    __slots__ = ("name", "description", "input_schema_json", "read_only")
    NAME_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    INPUT_SCHEMA_JSON_FIELD_NUMBER: _ClassVar[int]
    READ_ONLY_FIELD_NUMBER: _ClassVar[int]
    name: str
    description: str
    input_schema_json: bytes
    read_only: bool
    def __init__(self, name: _Optional[str] = ..., description: _Optional[str] = ..., input_schema_json: _Optional[bytes] = ..., read_only: _Optional[bool] = ...) -> None: ...

class ProviderToolListResponseV1(_message.Message):
    __slots__ = ("toolkit_type", "tools")
    TOOLKIT_TYPE_FIELD_NUMBER: _ClassVar[int]
    TOOLS_FIELD_NUMBER: _ClassVar[int]
    toolkit_type: str
    tools: _containers.RepeatedCompositeFieldContainer[ProviderToolV1]
    def __init__(self, toolkit_type: _Optional[str] = ..., tools: _Optional[_Iterable[_Union[ProviderToolV1, _Mapping]]] = ...) -> None: ...

class ProviderToolInvokeRequestV1(_message.Message):
    __slots__ = ("project_id", "toolkit_id", "tool_name", "tool_params_json", "request_id")
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOL_NAME_FIELD_NUMBER: _ClassVar[int]
    TOOL_PARAMS_JSON_FIELD_NUMBER: _ClassVar[int]
    REQUEST_ID_FIELD_NUMBER: _ClassVar[int]
    project_id: str
    toolkit_id: str
    tool_name: str
    tool_params_json: bytes
    request_id: str
    def __init__(self, project_id: _Optional[str] = ..., toolkit_id: _Optional[str] = ..., tool_name: _Optional[str] = ..., tool_params_json: _Optional[bytes] = ..., request_id: _Optional[str] = ...) -> None: ...

class ProviderToolResultV1(_message.Message):
    __slots__ = ("ok", "result", "truncated", "toolkit_id", "toolkit_type", "invocation_id")
    OK_FIELD_NUMBER: _ClassVar[int]
    RESULT_FIELD_NUMBER: _ClassVar[int]
    TRUNCATED_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_ID_FIELD_NUMBER: _ClassVar[int]
    TOOLKIT_TYPE_FIELD_NUMBER: _ClassVar[int]
    INVOCATION_ID_FIELD_NUMBER: _ClassVar[int]
    ok: bool
    result: str
    truncated: bool
    toolkit_id: str
    toolkit_type: str
    invocation_id: str
    def __init__(self, ok: _Optional[bool] = ..., result: _Optional[str] = ..., truncated: _Optional[bool] = ..., toolkit_id: _Optional[str] = ..., toolkit_type: _Optional[str] = ..., invocation_id: _Optional[str] = ...) -> None: ...

class ProviderToolInvokeFrameV1(_message.Message):
    __slots__ = ("progress", "result")
    PROGRESS_FIELD_NUMBER: _ClassVar[int]
    RESULT_FIELD_NUMBER: _ClassVar[int]
    progress: InternalToolProgressV1
    result: ProviderToolResultV1
    def __init__(self, progress: _Optional[_Union[InternalToolProgressV1, _Mapping]] = ..., result: _Optional[_Union[ProviderToolResultV1, _Mapping]] = ...) -> None: ...

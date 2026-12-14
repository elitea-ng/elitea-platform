from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class EgressSignalTypeV1(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    EGRESS_SIGNAL_TYPE_V1_UNSPECIFIED: _ClassVar[EgressSignalTypeV1]
    EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED: _ClassVar[EgressSignalTypeV1]
    EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT: _ClassVar[EgressSignalTypeV1]
    EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID: _ClassVar[EgressSignalTypeV1]
EGRESS_SIGNAL_TYPE_V1_UNSPECIFIED: EgressSignalTypeV1
EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED: EgressSignalTypeV1
EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT: EgressSignalTypeV1
EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID: EgressSignalTypeV1

class EgressHostReachedV1(_message.Message):
    __slots__ = ("host", "port", "connections", "bytes_up", "bytes_down")
    HOST_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    CONNECTIONS_FIELD_NUMBER: _ClassVar[int]
    BYTES_UP_FIELD_NUMBER: _ClassVar[int]
    BYTES_DOWN_FIELD_NUMBER: _ClassVar[int]
    host: str
    port: int
    connections: int
    bytes_up: int
    bytes_down: int
    def __init__(self, host: _Optional[str] = ..., port: _Optional[int] = ..., connections: _Optional[int] = ..., bytes_up: _Optional[int] = ..., bytes_down: _Optional[int] = ...) -> None: ...

class EgressHostRefusedV1(_message.Message):
    __slots__ = ("host", "port", "reason", "count")
    HOST_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    COUNT_FIELD_NUMBER: _ClassVar[int]
    host: str
    port: int
    reason: str
    count: int
    def __init__(self, host: _Optional[str] = ..., port: _Optional[int] = ..., reason: _Optional[str] = ..., count: _Optional[int] = ...) -> None: ...

class ReportRunSummaryRequestV1(_message.Message):
    __slots__ = ("replica_id", "execution_id", "project_id", "final", "replica_shutdown", "token_expires_at_unix", "connections", "bytes_up", "bytes_down", "hosts_reached", "hosts_refused", "other_hosts")
    REPLICA_ID_FIELD_NUMBER: _ClassVar[int]
    EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    FINAL_FIELD_NUMBER: _ClassVar[int]
    REPLICA_SHUTDOWN_FIELD_NUMBER: _ClassVar[int]
    TOKEN_EXPIRES_AT_UNIX_FIELD_NUMBER: _ClassVar[int]
    CONNECTIONS_FIELD_NUMBER: _ClassVar[int]
    BYTES_UP_FIELD_NUMBER: _ClassVar[int]
    BYTES_DOWN_FIELD_NUMBER: _ClassVar[int]
    HOSTS_REACHED_FIELD_NUMBER: _ClassVar[int]
    HOSTS_REFUSED_FIELD_NUMBER: _ClassVar[int]
    OTHER_HOSTS_FIELD_NUMBER: _ClassVar[int]
    replica_id: str
    execution_id: str
    project_id: int
    final: bool
    replica_shutdown: bool
    token_expires_at_unix: int
    connections: int
    bytes_up: int
    bytes_down: int
    hosts_reached: _containers.RepeatedCompositeFieldContainer[EgressHostReachedV1]
    hosts_refused: _containers.RepeatedCompositeFieldContainer[EgressHostRefusedV1]
    other_hosts: int
    def __init__(self, replica_id: _Optional[str] = ..., execution_id: _Optional[str] = ..., project_id: _Optional[int] = ..., final: _Optional[bool] = ..., replica_shutdown: _Optional[bool] = ..., token_expires_at_unix: _Optional[int] = ..., connections: _Optional[int] = ..., bytes_up: _Optional[int] = ..., bytes_down: _Optional[int] = ..., hosts_reached: _Optional[_Iterable[_Union[EgressHostReachedV1, _Mapping]]] = ..., hosts_refused: _Optional[_Iterable[_Union[EgressHostRefusedV1, _Mapping]]] = ..., other_hosts: _Optional[int] = ...) -> None: ...

class ReportRunSummaryResponseV1(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class EgressSignalV1(_message.Message):
    __slots__ = ("event_id", "type", "reason", "host", "port", "execution_id", "project_id", "client_key", "count", "first_seen_unix_ms", "last_seen_unix_ms")
    EVENT_ID_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    HOST_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    EXECUTION_ID_FIELD_NUMBER: _ClassVar[int]
    PROJECT_ID_FIELD_NUMBER: _ClassVar[int]
    CLIENT_KEY_FIELD_NUMBER: _ClassVar[int]
    COUNT_FIELD_NUMBER: _ClassVar[int]
    FIRST_SEEN_UNIX_MS_FIELD_NUMBER: _ClassVar[int]
    LAST_SEEN_UNIX_MS_FIELD_NUMBER: _ClassVar[int]
    event_id: str
    type: EgressSignalTypeV1
    reason: str
    host: str
    port: int
    execution_id: str
    project_id: int
    client_key: str
    count: int
    first_seen_unix_ms: int
    last_seen_unix_ms: int
    def __init__(self, event_id: _Optional[str] = ..., type: _Optional[_Union[EgressSignalTypeV1, str]] = ..., reason: _Optional[str] = ..., host: _Optional[str] = ..., port: _Optional[int] = ..., execution_id: _Optional[str] = ..., project_id: _Optional[int] = ..., client_key: _Optional[str] = ..., count: _Optional[int] = ..., first_seen_unix_ms: _Optional[int] = ..., last_seen_unix_ms: _Optional[int] = ...) -> None: ...

class ReportSignalsRequestV1(_message.Message):
    __slots__ = ("replica_id", "signals")
    REPLICA_ID_FIELD_NUMBER: _ClassVar[int]
    SIGNALS_FIELD_NUMBER: _ClassVar[int]
    replica_id: str
    signals: _containers.RepeatedCompositeFieldContainer[EgressSignalV1]
    def __init__(self, replica_id: _Optional[str] = ..., signals: _Optional[_Iterable[_Union[EgressSignalV1, _Mapping]]] = ...) -> None: ...

class ReportSignalsResponseV1(_message.Message):
    __slots__ = ("accepted", "refused")
    ACCEPTED_FIELD_NUMBER: _ClassVar[int]
    REFUSED_FIELD_NUMBER: _ClassVar[int]
    accepted: int
    refused: int
    def __init__(self, accepted: _Optional[int] = ..., refused: _Optional[int] = ...) -> None: ...

class EgressUndeliveredSignalsV1(_message.Message):
    __slots__ = ("type", "count")
    TYPE_FIELD_NUMBER: _ClassVar[int]
    COUNT_FIELD_NUMBER: _ClassVar[int]
    type: EgressSignalTypeV1
    count: int
    def __init__(self, type: _Optional[_Union[EgressSignalTypeV1, str]] = ..., count: _Optional[int] = ...) -> None: ...

class ReportUndeliveredSignalsRequestV1(_message.Message):
    __slots__ = ("process_id", "undelivered", "acknowledged")
    PROCESS_ID_FIELD_NUMBER: _ClassVar[int]
    UNDELIVERED_FIELD_NUMBER: _ClassVar[int]
    ACKNOWLEDGED_FIELD_NUMBER: _ClassVar[int]
    process_id: str
    undelivered: _containers.RepeatedCompositeFieldContainer[EgressUndeliveredSignalsV1]
    acknowledged: _containers.RepeatedCompositeFieldContainer[EgressUndeliveredSignalsV1]
    def __init__(self, process_id: _Optional[str] = ..., undelivered: _Optional[_Iterable[_Union[EgressUndeliveredSignalsV1, _Mapping]]] = ..., acknowledged: _Optional[_Iterable[_Union[EgressUndeliveredSignalsV1, _Mapping]]] = ...) -> None: ...

class ReportUndeliveredSignalsResponseV1(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

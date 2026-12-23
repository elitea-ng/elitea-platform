# The gRPC span status attribute is named rpc.status_code

What changed: the internal gRPC spans of the Go services and of the Rust crates carry the call's status code (`OK`, `INTERNAL`, ...) in the attribute `rpc.status_code` instead of `rpc.response.status_code`. OpenTelemetry semantic conventions 1.45, which the Go instrumentation (otelgrpc 0.73) follows, renamed it, and the Rust spans take the same name so one query finds both. Metric names and labels (`rpc_server_requests_total{rpc_grpc_status_code}`) are unchanged.

Who is affected: operators whose trace queries, dashboards or alerts filter on `rpc.response.status_code`. No migration, no API change.

What to do: filter on `rpc.status_code`, or on both names while old traces are still retained.

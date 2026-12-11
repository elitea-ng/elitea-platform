# Audit export webhook: the ocsf format (#2393)

**What changes.**

- A webhook sink (an operator sink of `main.auditExport.sinks[]` or an
  administrator sink) can set `format: ocsf`. Each event is then sent as
  pure OCSF 1.1.0 JSON, not as the `elitea.audit.v1` envelope. `ocsf` takes
  the framing `json_array` (its default) or `ndjson`, never `envelope`. An
  OTLP sink takes `elitea` only.
- The OCSF version is pinned at `1.1.0` and is in `metadata.version` on
  every event. A later pin is a contract change with its own upgrade note,
  never a patch release.
- An `ocsf` sink receives every source it selects in OCSF. A signal gets
  the class of its type. An event of `security_audit`, `admin_audit` or
  `run_step` gets the class its `ocsf` field names. An event that cannot
  fill a required attribute of its class with a true value is a Detection
  Finding (2004), with its own type in `finding_info.types`. No placeholder
  is ever written. Today `admin_audit` and `run_step` events are Detection
  Findings: they record no caller address or workload.
- `egress.*` signals in OCSF are now Network Activity (4001), with
  `dst_endpoint` (the refused host or address and its port) and
  `src_endpoint.svc_name` (the workload that dialled). Before, they were
  Detection Findings. The egress proxy and the gateway now record that
  workload on their egress refusals (`signal.src_endpoint.svc_name`, an
  optional field of the envelope).
- An event that cannot be mapped is dead-lettered on its own, and the rest
  of the batch is delivered.

**Who is affected.** Nobody needs to act. Existing sinks keep `elitea`, and
their bytes on the wire do not change, apart from the new optional
`signal.src_endpoint` on egress refusals from the egress proxy and the
gateway. A receiver that reads `event_id` must read `metadata.uid` once its
sink is switched to `ocsf`.

**No migration.** The sink table already holds any format name. Elitea
checks the value.

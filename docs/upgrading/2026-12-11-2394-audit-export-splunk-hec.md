# Audit export: the Splunk HEC format and its required `ack` field (#2394)

**What changes.**

- A webhook export sink takes the new format `splunk_hec` (ADR-0058
  E4.7). It sends each event as a Splunk HEC event object
  `{time, host, source, sourcetype, index?, event}` to the HEC event
  endpoint (`…/services/collector/event`), authenticated with
  `Authorization: Splunk <token>` (the new `authMode` `hec_token`).
- The token is the new sealed secret `hec_token` of an administrator sink,
  or a file of `main.auditExport.secretName` named by the new entry key
  `hecTokenFile` of an operator sink. It is never logged, audited or
  returned.
- The option `ack` is **required** for a `splunk_hec` sink and has no
  default: `required` (Splunk Enterprise: the position moves on the
  indexer acknowledgement; a batch not acknowledged within `ack_timeout`,
  5 minutes by default, is sent again on a new channel; while a batch
  waits, the sink sends nothing else, for at most that bound) or `off` (Splunk
  Cloud Platform: the position moves on HTTP 200). A `splunk_hec` sink
  without `ack` is refused at save, at start and at chart render. Other
  options: `ack_timeout`, `source`, `sourcetype`, `host`, `index`.
- Shared migration 0385 adds the nullable column `ack_state jsonb` to
  `elitea_runtime.audit_export_cursors`: the batch a sink with
  `ack: required` sent and the indexer has not acknowledged yet. It holds
  no secret, is cleared when the position moves, and stays NULL for every
  other sink.
- The client contract is 1.110: `auth_mode` takes `hec_token` and the
  write-only `secrets` object takes `hec_token`. The web and mobile
  clients are regenerated. No `client` operation changes.

**Who is affected.** Deployments that want to send to Splunk. Existing
sinks do not change: the migration only adds a nullable column.

**What to do.** Nothing for existing sinks. To add a Splunk sink, see
"Splunk HTTP Event Collector" on the Audit trail page of the admin docs:
put the token in the Secret, add the entry with `format: splunk_hec`,
`hecTokenFile` and `options.ack`, and for `ack: required` enable indexer
acknowledgement on the HEC token.

**Rollback.** An older release refuses a `splunk_hec` entry in
`main.auditExport.sinks[]` at start (unknown format): remove the entry
before rolling back. An administrator `splunk_hec` record is not built by
an older release; its events wait. The `ack_state` column is ignored by
an older release and is harmless.

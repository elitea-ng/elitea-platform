# Audit export: the syslog sink type (#2392)

**What changes.**

- A new export sink type `syslog` (ADR-0058 E4.5): RFC 5424 messages over
  TLS (RFC 5425) with octet counting, to `syslog+tls://<host>[:<port>]`
  (port 6514 by default). Plain TCP and UDP are refused at save and at
  start. Formats `cef` (the default) and `json`; framing
  `octet_counting`; `authMode` `tls`.
- The receiver's certificate is always verified (system roots, or
  `options.caFile` of an operator sink). An optional client certificate is
  the new sealed secret `client_key` of an administrator sink, or a file of
  `main.auditExport.secretName` named by the new entry key `clientKeyFile`.
- Delivery is best effort with a replay window: the events of the last
  `replay_window` (at least `user_timeout`, 60 seconds by default) are
  written again on every reconnect, so duplicates are expected. The window
  is in memory only, at most 50,000 events and 64 MiB per sink.
- The structured data element is `elitea@32473`: 32473 is the
  documentation enterprise number until the product's own is registered
  (issue 3613). `options.structured_data_id` overrides it; leave it unset
  unless your receiver requires its own namespace. Key parsers on the
  parameter names.
- The client contract is 1.112 (shared with the OAuth2 change): the sink
  `type` takes `syslog`, `framing` takes `octet_counting`, `auth_mode`
  takes `tls`, and the write-only `secrets` object takes `client_key`. The
  web and mobile clients are regenerated. No `client` operation changes.
- No migration.

**Who is affected.** Deployments that want to send to a syslog receiver.
Existing sinks do not change.

**What to do.** Nothing for existing sinks. To add one, see "Syslog sink"
on the Audit trail page of the admin docs. Allow egress from elitea-main to
the receiver's port (6514 by default) where a network policy or firewall
restricts it.

**Rollback.** An older release refuses a `syslog` entry in
`main.auditExport.sinks[]` at start (unknown type): remove the entry before
rolling back. An administrator `syslog` record is not built by an older
release; its events wait.

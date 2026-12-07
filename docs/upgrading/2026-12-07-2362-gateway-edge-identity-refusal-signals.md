# LLM gateway: edge identity refusals raise security signals (#2362, ADR-0058)

**What changes.**

- A `/llm` request whose signed identity does not verify (no signature, a
  scheme the gateway does not accept, or a signature that does not verify)
  and a gRPC connection the client allowlist refuses (`Unauthenticated`,
  `PermissionDenied`) now each raise an `access.authn_failed` with the
  labels `plane:` (`gateway_http`, `gateway_grpc`) and `reason:`
  (`signature_missing`, `scheme_unsupported`, `signature_invalid`,
  `peer_unverified`, `peer_not_allowed`).
- The gateway folds equal refusals of one reason and client key within one
  second into one signal with `signal.count`, on the volume stream
  `GATEWAY_SECURITY_SIGNALS_VOLUME`. The client key is the socket peer's
  address (IPv4) or /64 (IPv6). The gateway wire type gains the optional
  field `client_key`; elitea-main keeps it on `access.*` signals only.
- The answers are unchanged: the same 403 `permission_error` "invalid
  identity signature" and the same gRPC statuses, never delayed by the
  signal.
- These signals have no table backstop: a message the gateway cannot
  publish is counted on `gateway_security_signal_publish_failed_total` and
  reported as `platform.signal_dropped`.

**Who is affected.** Deployments with security signals on
(`GATEWAY_NATS_URL` set and a signal signing key). The new signals reach the
signal ledger and, with the export switch on, the SIEM. A gateway that keeps
refusing (a wrong `GATEWAY_IDENTITY_SECRET` on one replica, a client
certificate missing from `GATEWAY_GRPC_CLIENTS`) now shows as a steady flow
of `access.authn_failed` from the gateway (one folded signal per reason and
client key per second).

**What to do.** Roll out elitea-main before or with the gateway: an older
elitea-main ignores the `client_key` field and stores the signal without a
client key. No setting, migration or chart value changes.

**Rollback.** Roll back the gateway image; the signals stop. Rows already
stored stay in the ledger under its retention.

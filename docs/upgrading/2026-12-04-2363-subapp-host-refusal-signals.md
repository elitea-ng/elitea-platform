# Sub-application host refusals raise access.authn_failed signals (#2363, ADR-0058)

**What changes.**

- The sub-application host (DeepWiki, Inventory) reports each call it refuses
  to the main service's security signal service as one `access.authn_failed`
  (disposition `rejected`): no verified client certificate
  (`reason:peer_unverified`), a certificate `PLATFORM_CLIENTS` does not name
  (`reason:peer_not_allowed`), a provider call with no identity signature
  (`reason:identity_signature_missing`, also every provider call of a host
  that has no identity secret) or with one that does not verify
  (`reason:identity_signature_invalid`). Each carries the label `rpc:` (the
  routed gRPC method) and the peer's address as the client key; no project,
  no person, no certificate, signature or metadata value.
- The host folds the refusals per second before it reports them: equal
  refusals become one signal with a count; one /24 or /48 gets 16 keys of its
  own per reason per second, then one signal of the prefix (label
  `aggregation:prefix`); a full table folds further keys into one signal per
  reason with no client key (`aggregation:overflow`). What has no place is
  dropped and counted (`elitea_security_signal_report_dropped_total`, reason
  `table_full`). A refused call never waits for the main service.
- The main service's report service now also accepts a client key at the
  prefix level, a canonical IPv4 /24 or IPv6 /48 (beside the IPv4 address
  and the IPv6 /64), on `access.*` types only. Any other prefix length, a
  prefix with host bits set and any non-canonical spelling are still refused.
  The key stays the reporter's unverified claim.
- The host reports over the callback it already has
  (`<PREFIX>ARTIFACT_SERVICE_URL` and the callback client certificate, whose
  identity the chart already lists in `ELITEA_SECURITY_SIGNAL_CLIENTS`). No
  new setting. Without the address, or with a callback it cannot dial, the
  host serves and refuses as before and logs that refusal signals are off.

**Who is affected.** SIEM and audit consumers of the signal export: refused
callers of the host now appear as `access.authn_failed` in the platform
partition. A reporter that sends a prefix-level client key is no longer
refused. No migration, no Helm key, no contract change.

**What to do.** Nothing. A host deployed without the chart reports only when
`<PREFIX>ARTIFACT_SERVICE_URL` is set and its callback identity is in
`ELITEA_SECURITY_SIGNAL_CLIENTS`.

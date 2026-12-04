# NATS: security-signal stream GATEWAY_SECURITY_SIGNALS and its permissions (#2343, ADR-0058)

**What changes.**

- The NATS bootstrap Job creates a new JetStream stream,
  `GATEWAY_SECURITY_SIGNALS`, in the `GATEWAY` account, with subjects
  `gateway.security.signal.v1.*`. It uses file storage, discard policy
  `new` (a full stream refuses new signals and keeps old ones), a 1 GiB byte
  limit and a 12-minute duplicate window. The Job also creates the durable
  pull consumer `security-signal-ingest`.
- The permission table (`nats.config.merge.accounts`) has new rows:
  - `GATEWAY` exports the consumer's info, pull and ack subjects to `MAIN`
    only.
  - `MAIN` imports them under the prefix `JS.GATEWAY.API`.
  - `elitea-llm-gateway` may publish on `gateway.security.signal.v1.*` and
    read the stream's info. It still may not touch any consumer.
  - `elitea-main` may bind, pull and ack the consumer. It may not publish on
    the subject or create a consumer.
  - `elitea-nats-bootstrap-gateway` may create and update the stream and
    create the consumer.
  The chart guards refuse a render that widens any of these rows.
- New chart values: `natsBootstrap.securitySignals.retentionDays`,
  `maxBytes`, `duplicateWindow` and `ingest.{ackWait,maxDeliver,maxAckPending}`.
  elitea-main gets the new setting `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE`.
  Nothing reads it yet: the reconcile routine will (#2350).
- **The reconcile window.** The stream's `max_age` is the shorter of 7 days
  and `natsBootstrap.securitySignals.retentionDays`. The bootstrap Job prints
  the value on every run (`GATEWAY_SECURITY_SIGNALS: effective max_age (the
  security-signal reconcile window) is ...`). The gateway always starts,
  whatever the value is.

**Who is affected.**

- Every chart deployment with the bundled NATS.
- Anyone who runs their own NATS (`nats.enabled: false`) or keeps their own
  copy of the permission table.

**What to do.**

- If your `gateway_request_log` retention is shorter than 7 days, set
  `natsBootstrap.securitySignals.retentionDays` to that number of days. Keep
  it equal to the retention from then on.
- Check that the NATS file store can hold another 1 GiB reservation, on top
  of the 1 GiB of `GATEWAY_BUDGET_DELTAS`. The default 10Gi PVC can. A file
  store that is too small fails the bootstrap Job with "insufficient storage
  resources". Lower `natsBootstrap.securitySignals.maxBytes` or grow the
  store.
- With your own NATS or your own permission table, add the same rows:
  - the three service exports from `GATEWAY` to `MAIN`;
  - the three imports in `MAIN`, the two API subjects mapped under
    `JS.GATEWAY.API`;
  - the `elitea-llm-gateway` publish grants;
  - the `elitea-main` grants on `JS.GATEWAY.API.CONSUMER.{INFO,MSG.NEXT}.GATEWAY_SECURITY_SIGNALS.security-signal-ingest`
    and `$JS.ACK.GATEWAY_SECURITY_SIGNALS.security-signal-ingest.>`;
  - the bootstrap grants.
  `deploy/helm/elitea/values.yaml` and `deploy/helm/elitea/NATS.md` list
  them.

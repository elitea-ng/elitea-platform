# Security signal keys: Elitea loads its keys from mounted files (#2560, ADR-0058)

**What changes.**

- Elitea reads its security signal keys from files named by five new
  environment variables, each pointing at a mounted Secret file (never a key
  value):
  - `ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE`: the deployment HMAC key (the
    keyed `dedup_key` and digests of the signal ledger);
  - `ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE`: the checkpoint, epoch link
    and reference signing key (Ed25519);
  - `ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE`: the LLM gateway's
    signing public keys;
  - `ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR` and
    `ELITEA_SECURITY_SIGNALS_SINK_NAMES`: the pseudonym key file of each
    named operator sink (`<dir>/<sink name>.json`).
  The file formats (JSON with key ids; PEM PKCS#8 for the Ed25519 keys; one
  or two keys, the newest signing) are on the admin guide page *Audit
  evidence and retention*, section *Security signal keys*.
- A missing or invalid key never stops Elitea. It starts and serves; the
  feature that needs the key is off; one log line and the counter
  `elitea_security_signal_key_state_changes_total` record each change of a
  key's state, and the gauge `elitea_security_signal_key_state` reports 1
  (present), 0 (missing) or -1 (invalid). The gauge
  `elitea_security_signal_key_reload_failed` reads 1 while a key is served
  from its last good read because its file could not be read again. Key
  bytes are never logged.
- While the deployment HMAC key is missing, every security signal is refused
  and counted on `elitea_security_signal_ingest_total` with the reason
  `key_missing` (it was `digest_key` before this release: update any alert
  or dashboard that filters on the old value). One `platform.signal_dropped`
  is recorded per episode, with the count of lost signals.
- Once the key file is in place, security signals are recorded: the
  administration and break-glass signals of ADR-0059 start appearing in the
  signal ledger. Files are read again every 30 seconds, so a key mounted
  later is picked up without a restart.

**Who is affected.** Every install, because signals are on by default. This
release does not create or mount the keys: the chart sets none of the new
variables yet, so after the upgrade every key reports `missing`, Elitea logs
one warning per key and keeps serving, and signals stay unrecorded with one
`platform.signal_dropped` per episode. The key bootstrap Job and the chart
values that create and mount the Secrets come with ADR-0058 E0.14b and
E0.14c.

**What to do.** Nothing on a Helm install: signals start being recorded
once the key bootstrap release mounts the keys. A deployment that does not
use the chart may create the key files in the documented format, mount them
into the Elitea containers and set the variables. Either way, back up the
keys with your other Secrets: losing the deployment HMAC key or a pseudonym
key loses the joins between signals, not the signals. Update any alert or
dashboard that filters `elitea_security_signal_ingest_total` on
`reason="digest_key"` to `reason="key_missing"`.

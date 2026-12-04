# LLM gateway: security signal keys and the gateway_signal_key_state gauge (#2640, ADR-0058)

**What changes.**

- The LLM gateway reads two security signal keys from mounted files named
  by two new environment variables (each names a file, never a key value):
  - `ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE`: the content digest
    key, the same on every replica;
  - `ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE`: the gateway's
    Ed25519 signing key (one or two keys during a rotation; the newest
    signs).
  The formats are Elitea's (admin guide, *Audit evidence and retention*,
  section *Security signal keys*).
- A missing or invalid key never stops the gateway, unlike its vault master
  key, which it still refuses to start without. The gateway starts and
  serves model calls; the feature that needs the key is off; one log line
  records each change of a key's state; and the new gauge
  `gateway_signal_key_state{key}` on the gateway's `/metrics` reports each
  key (`gateway_content_digest`, `gateway_signing`) as 1 (present), 0
  (missing) or -1 (invalid). The files are read again every 30 seconds; a
  read that fails after a good one keeps the last good key. Key bytes are
  never logged or exported.
- The gateway's gRPC listener now logs its bound address once at start-up
  (`GatewayService gRPC listener listening`).

**Who is affected.** Every install, but nothing is lost: no gateway feature
uses these keys yet (signed signal publishing and content digests come with
later ADR-0058 stories), and the chart does not set the variables until the
key bootstrap chart release (ADR-0058 E0.14c, #2639). After this upgrade the
gateway logs one warning per key and the gauge reads 0 for both.

**What to do.** Nothing. Optionally add an alert on
`gateway_signal_key_state < 1` for after the key bootstrap release; until
then it fires on every install.

# LLM gateway and elitea-main: signed security signal messages (#2344, ADR-0058)

**What changes.**

- The LLM gateway can now sign the security signal messages it will
  publish on `gateway.security.signal.v1.*`. It signs with the newest key in
  `ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE`. The signature covers
  the key id, the subject, the event id (`Nats-Msg-Id`) and the body exactly
  as sent. It travels in the headers `Elitea-Signature-Key-Id` and
  `Elitea-Signature`.
- elitea-main can verify those messages before it decodes them, against
  the one or two public keys in
  `ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE`. A message that is not
  signed, names a key id elitea-main does not hold, or does not verify is
  refused and never stored.
- New metrics:
  - elitea-main: `elitea_security_signal_signature_refused_total{reason}`
    (`unsigned`, `malformed`, `unknown_key`, `bad_signature`,
    `key_missing`) and `elitea_security_signal_signature_verified_total`.
    A refusal warning with the counts is logged at most once a minute.
    These series appear once elitea-main reads the signal stream (E1.8).
  - Gateway `/metrics`: `gateway_security_signal_sign_total{result}`
    (`signed`, `key_missing`, `bad_message`).
- No key, signature or message content is logged or exported.

**Who is affected.** Every install, but nothing changes at run time yet.
The gateway publishes no signal messages until the publisher ships
(ADR-0058 E1.4a). elitea-main reads none until the consumer ships (E1.8).
The chart sets neither key variable until the key bootstrap chart release
(E0.14c). Until then the gateway's sign counter stays at 0.

**What to do.** Nothing now. When you rotate the gateway signing key, put
the new public key next to the old one in elitea-main's public key file
first (at most two keys), then switch the gateway's private key. A message
signed by a key that is not in elitea-main's file is refused. The signature
protects against a NATS publisher that is not the gateway, not against a
holder of the database credential. See the admin guide, *LLM proxy*,
section *Signed security signal messages*.

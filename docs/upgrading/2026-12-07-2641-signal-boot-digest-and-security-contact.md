# Security signals: start-up configuration comparison and the security contact (#2641, ADR-0058 E0.15b)

**What changes.**

- At every start of the server, elitea-main compares the signal and export
  configuration (every `ELITEA_SECURITY_SIGNALS_*` variable and the
  `ELITEA_AUDIT_EXPORT_*` variables that change where audit data goes; key
  and headers files by an HMAC of their content) with the one
  stored at the last start, in `centry.platform_config` section
  `security_signals_boot`. A change raises `platform.control_disabled`
  (`helm_value_changed`, `store_disabled`, `hmac_key_rotated`) or
  `platform.sink_changed`, once across replicas.
- The **first start** of this release stores the digest and raises nothing.
- New chart value `main.securitySignals.securityContact`
  (`ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT`, default empty): one e-mail
  address mailed on every floor-type signal. elitea-main refuses to start on a
  value that is not one plain address; the chart refuses it too, and refuses
  the variable in `main.env`.
- Shared migration 0335 adds `elitea_runtime.security_contact_mail_outbox`,
  the queue of those mails. It is a new, empty table.
- `main.securitySignals.enabled: false` is **still not honoured**: signals are
  still recorded and a warning is logged at start-up (#3317).

**Who is affected.** Every install. Expect one signal at the first start after
any later chart change of these values. During a rolling upgrade the signal is
raised when the first replica with the new values starts.

**What to do.** Run the migrations before rolling out elitea-main, as for
every release. Optionally set `main.securitySignals.securityContact` (it needs
outbound e-mail configured).

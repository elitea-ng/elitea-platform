# Client and desktop signals never carry a reference or an excerpt (#3661)

**What changes.**

- At export, a security signal whose `origin` is `client` or
  `client_attested` (a request a client assembled, or the parts a registered
  desktop signed) never gets `signal.evidence.ref` or
  `signal.evidence.excerpt`, whatever its locator names. It is sent with the
  existing label `content_unavailable:no_step_content`.
- Before, the export picked a reference for such a signal when its locator
  named a step that was stored for its run. In practice no such step was
  stored, so the exported payloads do not change today; the rule now holds by
  code, not by data.
- The rule is applied at export time. Nothing in the signal ledger or its
  chain changes, and the label value already exists in the schema.

**What you do.** Nothing. A SIEM rule that keys on
`content_unavailable:no_step_content` now also sees it on client-origin
signals at the `reference` and `excerpt` levels.

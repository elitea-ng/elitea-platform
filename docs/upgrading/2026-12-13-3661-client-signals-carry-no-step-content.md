# Client and desktop signals never carry a reference or an excerpt (#3661)

**What changes.**

- At export, a security signal whose `origin` is `client` or
  `client_attested` (a request a client assembled, or the parts a registered
  desktop signed) never gets `signal.evidence.ref` or
  `signal.evidence.excerpt`, whatever its locator names. It is sent with the
  existing label `content_unavailable:no_step_content`.
- Before, the export would have picked a reference for such a signal when
  its locator named a step stored for its run. No producer stores a step for
  a client-assembled or desktop-attested request, so no deployment's exported
  payloads change: such a signal already went with
  `content_unavailable:no_step_content`, and no reference token was ever
  issued for one. The rule now holds by code, not by the absence of data.
- The rule is applied at export time. Nothing in the signal ledger or its
  chain changes, and the label value already exists in the schema.

**What you do.** Nothing. No SIEM rule needs to change.

# Runtime content plane: refused Worker calls raise access.authn_failed (#3340, ADR-0058 E2.4d)

**What changed.**

- The runtime content service (`elitea.runtime.v1.RuntimeContentService`, on
  the runtime listener, port 9446) now raises one `access.authn_failed`
  (`rejected`) for each call it answers `Unauthenticated`, as the control,
  output and workspace planes already did: label `plane:content`, the RPC
  (`rpc:`), the reason (`reason:peer_unverified` for a call without a
  verified client certificate, `reason:claim_invalid` for a call without a
  well-formed execution claim), the verified peer identity (`peer:`) and the
  execution id the call named, as a claim only.
- The signal goes to the same pre-authentication budget and folding as the
  other runtime planes. It never holds the claim id, the fence, the request
  body or the content asked for. The answer, its status and its timing do
  not change.
- The coverage check (`scripts/ci/check-authn-refusal-signals.mjs`) now
  guards the content plane with no exemption.

**Who is affected.** A SIEM rule that matches `access.authn_failed` by
`plane:` sees the new value `content` and the new reason `claim_invalid`.

**What to do.** Nothing.

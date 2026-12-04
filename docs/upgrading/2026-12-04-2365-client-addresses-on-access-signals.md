# Access signals about signed-in callers keep their client address (#2365, ADR-0058)

**What changes.**

- From this release, every `access.*` security signal keeps the caller's
  clear client address in the ledger's side column, whether or not the
  signal names a signed-in person. Before, the address was kept only on a
  signal with no person (a failed sign-in). Signals of any other type never
  keep it; every signal still chains only its keyed digest.
- The address is the IPv4 address, or the /64 of an IPv6 address, resolved
  through the deployment's trusted proxy list (the list the sign-in limiters
  use). With no list, or forwarded hops that cannot be read, no address is
  recorded. A forwarded header from a client that is not a trusted proxy is
  never believed.
- Erasing a person (deleting their security signal surrogate) now clears the
  address on every ledger row that names that person as actor or target, in
  the same transaction. Rows of other people keep theirs, and the chain
  still verifies.
- The design (ADR-0058 decision 7) shortens the address to its /24 or /48
  after the longest rule window. **That truncation does not exist yet**:
  until it ships (E7.4, #2432), the clear address is kept until the person is
  erased or retention deletes the row. A truncated address is still personal
  data.
- No address is written to logs, metrics or error messages. The export does
  not render the address yet (E7.4).

This is the owner's decision of 2026-12-04 and can be reversed.

**Who is affected.** Data protection officers and anyone answering a
subject-access or erasure request: the security signal ledger now holds
client addresses of signed-in callers. No migration, no Helm key, no
contract change.

**What to do.** Record the change in your processing records. Set the trusted
proxy list (`ELITEA_TRUSTED_PROXY_CIDRS` or the authentication document's
`trusted_proxy_cidrs`) if you want addresses recorded behind a proxy.

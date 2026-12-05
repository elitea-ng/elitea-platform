# Security signals: a person's own content is their jailbreak, and derived.injection_author (#2652, ADR-0058)

**What changes.**

- The LLM gateway types a prompt attack found only in content the caller
  supplied themselves (an envelope the worker marked `author_is_actor`:
  their own attachment, skill version or message) as their
  `content.jailbreak`, with the label `found_in:self_supplied` and a
  provenance that names the record and `self_supplied: true`. Before, it was
  a `content.prompt_injection` with the caller affected. A tool result or a
  retrieved chunk is never self-supplied.
- Elitea verifies that claim when it stores the signal: the author of the
  record, read from Elitea's own records, must be the person the signal
  names. A claim that does not verify is stored as `content.prompt_injection`
  with the person affected and no author, and counted on the new metric
  `elitea_security_signals_author_claim_refused_total{reason}` (`not_author`,
  `unverifiable`). A signal reconcile rebuilds from a verdict row keeps no
  record, so it is stored the same way as `unverifiable`. An injection whose
  record names the reader, on an unmarked envelope, keeps its type and is
  counted as `mark_missing`.
- A signal's source record may now be the canonical lowercase UUID of a
  message group (attachments and messages, as the worker marks them), as
  well as a decimal row id. The gateway used to drop a UUID record.
- Taxonomy 1.9.0 adds the rule type `derived.injection_author`: one
  author's content flagged as `content.prompt_injection` in the runs of 3
  distinct other people within 24 hours (`high`; one reader's repeated runs
  count once). It names the author only in
  `provenance.author`, never a reader, and is notify only (label
  `response:notify_only`): a lead, not a verdict.
- `derived.repeated_prompt_attack` now also counts verified self-supplied
  jailbreaks, so a person who uploads several files with the same jailbreak
  raises it.

**Who is affected.** Installs that record gateway security signals. A SIEM
rule on `content.prompt_injection` sees fewer of them for a person's own
content and more `content.jailbreak`; a receiver that validates
`signal.taxonomy_version` should accept 1.9.0.

**What to do.** Upgrade elitea-main before the LLM gateway. An older Elitea
refuses a jailbreak that carries a provenance; an older gateway sends no
claim and only decimal records, which the new Elitea still resolves. Watch
`elitea_security_signals_author_claim_refused_total`: a steady `not_author`
count means a worker marks content that Elitea did not mark; `unverifiable`
also moves for self-supplied jailbreaks that reconcile rebuilt and for
content deleted before its signal was stored.

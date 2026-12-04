# One shared grammar for the untrusted-content envelope (#2563, ADR-0058)

**What changes.**

- The envelope that marks untrusted content in a model request (tool
  results, retrieval, skills from another project, other participants'
  messages, sub-agent briefs, attached documents) has one written grammar,
  version 1, shared by the worker and the LLM gateway. See the docs page
  *Reference > Untrusted envelope grammar*.
- The grammar adds four optional header fields: `provenance`, `record`,
  `author_is_actor` and `step`. This release does not write them yet: every
  envelope the worker writes is byte for byte what it was, so provider
  prompt caches keep matching. Later releases fill them.
- The gateway gains an envelope parser. Nothing uses it yet.

**What to do.** Nothing. A gateway that is older than the release that types
signals from envelopes (#2347) ignores the new fields; a newer gateway
ignores a field it does not know. Upgrade order does not matter for this
change.

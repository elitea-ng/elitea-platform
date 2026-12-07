# Security signals: ingest drops a value that holds a credential (#2339, ADR-0058)

**What changes.**

- Signal ingest already checks every free-text value a producer sets (a
  label, a toolkit or document name, a step or evidence reference, a target
  id, an operation name, a typed login) against its field's grammar. A name
  grammar admits a sentence of letters, digits and spaces, so a value could
  pass it and still hold an API key. Ingest now also drops a value that holds
  a finding of the platform secret rules, whole, and counts it as a grammar
  drop. The signal is kept without that value; nothing is partly masked.
- The platform secret rules gain one rule, `llm-provider-key`, for the
  `sk-` keys that Anthropic, OpenAI and compatible providers issue. It
  matches two shapes. The first is a vendor-prefixed key (`sk-ant-<version>-`,
  `sk-proj-`, `sk-svcacct-`, `sk-admin-`) followed by 32 or more letters,
  digits, `-` or `_`. The second is `sk-` followed by one unbroken run of 32
  or more letters and digits. A hyphenated name that starts with `sk-` (such
  as `sk-learn-2024-…`) is not a finding. The rule set is shared, so the
  `secrets` guardrail detector, the desktop handoff scan and the signal
  excerpt masker now also find these keys. In the gateway, a vendor-prefixed
  key whose body clears the entropy floor is a high-confidence finding; a
  key without a vendor prefix, or a placeholder, is low confidence.

**Who is affected.** Operators whose `secrets` guardrails use every rule
(no `rules` list): those guardrails now also flag, mask or block `sk-`
provider keys in prompts and answers, by their configured action. A long
unbroken `sk-` run of letters and digits that is not a key (rare in
practice) is now a finding too. A
guardrail that lists its `rules` is unchanged until `llm-provider-key` is
added to the list. Ingest drops are visible in the existing grammar-drop
count; there is no new setting, migration or metric.

**What to do.** Nothing. To keep a `secrets` guardrail from acting on
provider keys, give it a `rules` list without `llm-provider-key`.

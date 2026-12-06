# Gateway guardrails read look-alike characters; adjacent values each reported (#3295, #3296, ADR-0058)

**What changes.**

- The LLM gateway's built-in `secrets` and `personal_data` detectors now also
  read a value written in full-width forms (U+FF01 to U+FF5E, common in
  Chinese, Japanese and Korean text), with ideographic spaces (U+3000), or
  split by zero-width, soft-hyphen, bidirectional or other format characters.
  Such a value is a finding; its range is the original text, look-alike
  characters included, so a `mask` action replaces the whole value.
- The `personal_data` detector reports every value of a run of adjacent
  values, for example two IBANs separated by one space, or two card numbers
  in one run of digit groups. Before, it reported the first one only.
- A finding read through look-alike characters has the same confidence as
  the plain value (`high` for a card or an IBAN, `low` for an e-mail address
  or a phone number).
- elitea-main's excerpt masker for security signals masks the same values.
  Where a value read through look-alike characters overlaps the value as
  written, the gateway reports the value as written and the masker masks
  both (more than the gateway reports, never less).

**What to check.** Guardrail entries with a `block` action on `secrets` or
`personal_data` can block requests they let through before, and entries with
`flag`, `warn` or `mask` can record more findings and `content.secret` /
`content.pii` signals. No setting, migration or chart value changes.

**Rollback.** Roll back the gateway and elitea-main images; nothing is
stored differently.

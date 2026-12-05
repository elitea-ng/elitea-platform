# Security signals: derived.repeated_prompt_attack and derived.injection_source rules (#3221, ADR-0058)

**What changes.**

- Two detection rules, on by default, write derived signals (taxonomy
  1.7.0, severity `high`):
  - `derived.repeated_prompt_attack`: one user's `content.jailbreak` in 5
    distinct runs within 1 hour. The user is the subject.
  - `derived.injection_source`: `content.prompt_injection` from one source,
    or with one keyed content digest, in 3 distinct runs within 24 hours.
    It names no user.
- The rules use the existing counter table; no migration.
- Only `medium` and `high` confidence signals count: prompt attacks found by
  a classifier. A `regex` entry's prompt-attack signal (`custom-pattern`,
  `low`) is recorded but counts toward neither rule.

**Who is affected.** Installs with gateway security signals and a
prompt-injection detector.

**What to do.** Nothing. The defaults are in code; the administrator page
for tuning rules comes with a later release (see *Audit evidence and
retention › Detection rules*). If you forward signals to a SIEM by type,
add the two derived types.

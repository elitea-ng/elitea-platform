# Gateway guardrails: built-in injection_heuristic detector, taxonomy 1.8.0 (#2352, ADR-0058)

**What changes.**

- A new guardrail detector type, `injection_heuristic`: a built-in prompt
  attack pattern pack that fills the `prompt_injection` slot. It has no
  options and calls no service.
- Its verdict signals carry the new detector class `injection-heuristic`
  with `low` confidence. Elitea's signal registry declares the class in
  taxonomy 1.8.0. With the default rule settings a `low` signal moves no
  detection rule counter.
- The run view's verdict `detector_type` enum lists `injection_heuristic`
  (client contract 1.71: one enum value added; a client that parses verdicts must accept it).
- No migration.

**Who is affected.** Installs that add the detector to a guardrail entry.
Nothing changes for existing entries.

**What to do.** Upgrade Elitea before the gateway, as for every guardrail
signal change: an older Elitea does not know the `injection-heuristic` class
and counts its signals as `rejected:detector`. Main refuses to save an entry
with the new type until it runs this release. If you forward signals to a
SIEM by detector class, add `injection-heuristic`.

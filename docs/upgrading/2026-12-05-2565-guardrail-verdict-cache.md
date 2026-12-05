# Gateway guardrails: per-run verdict cache for untrusted parts (#2565, ADR-0058)

**What changes.**

- The gateway keeps each detector's result on each tool result and
  untrusted envelope for the run (keyed by tenant, project, execution id,
  the keyed content digest, the part kind and the entry revision), so a part
  is scanned once per run. Each model call still records its verdict and publishes its
  signal; Elitea coalesces the repeats into one ledger row with a count.
- The cache is in each replica's memory: at most 4096 runs and 32 MiB, and
  a run unused for 30 minutes is dropped. No setting, no migration.
- A detector that fails on a new part, on a `fail_mode: open` entry, still
  records the findings the cache holds for the request's other parts
  (labels `detector_error` and `partial_coverage`); a `block` action refuses
  the request and a `mask` action masks them. A served request keeps the
  outcome `error_open`, so `EliteaGuardrailFailOpen` counts it as before.
- Three label-free counters: `gateway_guardrail_verdict_cache_hits_total`,
  `gateway_guardrail_verdict_cache_misses_total` and
  `gateway_guardrail_verdict_cache_evictions_total`.

**Who is affected.** Installs with an input guardrail entry and agents that
use tools. Classifier calls and guardrail latency drop on long runs.

**What to do.** Nothing. The cache needs the gateway content digest key
(`ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE`); without it nothing is
cached and every call scans, as before. Each replica's gateway memory can
grow by up to 32 MiB.

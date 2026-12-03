# Security signal rule evaluator (#2355, ADR-0058)

**What changes.**

- Shared migration 0298 adds two tables:
  `elitea_runtime.security_signal_counters` (one row per detection rule,
  hashed group key and distinct member: a run or a project id) and
  `elitea_runtime.security_signal_rule_fires` (one row per rule, group and
  window, listing at most 20 contributing event ids). Both are new and empty,
  so the migration takes no lock on an existing table. They hold ids, hashed
  group keys and event ids, and no user id.
- Elitea counts every security signal for the registered detection rules
  before coalescing, and records one `derived.*` signal per rule, group and
  window when a rule reaches its threshold. No rule is registered in this
  release: the rules and their `derived.*` types come with later releases,
  each in its own upgrade note.
- No signal is recorded until the deployment key is loaded (ADR-0058
  E0.14a), so nothing is counted yet. No configuration or Helm value.

**Who is affected.** Nobody on upgrade. Database administrators see two new
tables.

**What to do.** Nothing.

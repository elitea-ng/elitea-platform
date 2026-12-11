# Sandbox supervisor: queued sandboxes gauge and dashboard panel (#3485, ADR-0058)

**What changes.**

- The supervisor's metrics port serves a new gauge,
  `elitea_sandbox_supervisor_queued_sandboxes{profile}`: the starts waiting
  now for a free slot of a full profile. Every profile (`execution`,
  `preparation`, `workspace`, `browser`) is served at zero from the first
  scrape.
- Only a browser session start waits (up to its capacity wait, 30 seconds,
  then a `capacity` start failure). The Code and workspace profiles refuse a
  start at capacity at once, so their series stay at zero; their refusals are
  `elitea_sandbox_supervisor_start_failures_total{reason="capacity"}`.
- `workers-and-sandbox.json` gains the panel "Queued sandboxes".

**Who is affected.** A release that scrapes the supervisor's metrics port
(`sandboxKubernetes.supervisor.metrics`, on by default): four more series per
supervisor pod.

**What to do.** Nothing.

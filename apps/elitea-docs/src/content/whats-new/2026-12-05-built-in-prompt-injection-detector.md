---
date: 2026-12-05
---
## A built-in prompt-injection detector, and each tool result scanned once per run

A guardrail entry can now use the `injection_heuristic` detector: a reviewed pattern pack in seven languages that runs inside the gateway, with no classifier to operate. It reads through look-alike letters, accents and combining marks, invisible characters, leetspeak, base64, percent and hex encoding, and phrases split over several tool results. It declares `low` confidence, so it is a floor where no classifier is configured, not a replacement for one: on its test corpus it finds 92.2% of the attacks with a 3.2% false-positive rate, and it misses attacks written in other words. See [The built-in heuristic](/console/enterprise-controls/guardrail-adapters/prompt-injection#the-built-in-heuristic).

The gateway now also keeps each detector's result on each tool result and envelope for the run, so a classifier reads a document once per run instead of on every model call of the agent. Each call still has its verdict and its security signal. See [Scanning once per run](/console/enterprise-controls/content-controls#scanning-once-per-run).

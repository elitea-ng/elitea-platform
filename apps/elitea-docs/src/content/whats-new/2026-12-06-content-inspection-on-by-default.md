---
date: 2026-12-06
---
## Content inspection is on for a new install

A new install now starts with three guardrail entries that only flag: secrets in prompts, secrets in answers, and the heuristic prompt-attack detector. They never block or change content. An upgraded install is unchanged. If every guardrail detector is switched off, Main raises `platform.inspection_disabled` once a day. elitea-main logs the security signal posture at start-up, including when no prompt-attack detector of medium confidence is configured, which leaves the prompt-attack alerts inactive. See [Baseline guardrail rows](/console/enterprise-controls/content-controls#baseline-guardrail-rows).

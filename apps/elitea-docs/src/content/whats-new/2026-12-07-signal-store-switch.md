---
date: 2026-12-07
---
## The security signal store switch is applied

`main.securitySignals.enabled: false` now turns the signal store off: only floor types (the `platform.*` types and the break-glass types) are recorded and mailed to the security contact, and every other signal is refused before it is written and counted as `rejected_store_disabled`. While the switch is off, rules, notifications, console counts and sink export see nothing of the other types, so their counts read zero; that is not a quiet period. The audit event chain and the agent circuit breaker are not affected. elitea-main logs a warning at every start and the signal posture shows the store as off. See [The store switch](/deployment/configuration#the-store-switch).

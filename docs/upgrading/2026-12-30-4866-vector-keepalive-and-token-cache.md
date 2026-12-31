# The vector client pings its connection, and a person's callback token is checked every 5 seconds (#4866)

**What changed.** The Rust clients of elitea-vector (the worker, the DeepWiki and Inventory engines) now send an HTTP/2 ping every 10 seconds and drop a connection whose ping is not answered within 5 seconds. elitea-vector keeps the answer about a callback token that was minted for a person for 5 seconds at most (before: up to `ELITEA_VECTOR_INTROSPECTION_CACHE_MAX_SECONDS`, 60 s by default). The platform's own callback token and the setting are unchanged.

**Who is affected.** Operators of deployments with elitea-vector. The only visible effect is more introspection calls from elitea-vector to elitea-main for callback tokens (at most one per token every 5 seconds). The introspection pool of elitea-main stays at 2 connections; check the dashboards of introspection latency after the upgrade if your deployment runs many engine calls at once.

**What to do.** Nothing. A new worker or engine works with an older elitea-vector and the other way round: the ping is part of HTTP/2, and the shorter cache is a decision of elitea-vector alone.

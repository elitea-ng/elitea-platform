---
date: 2026-12-09
---
## Index failures name the blocked host and carry a support reference

When an index run is refused because a host its source is configured to reach is not on the deployment's indexing egress allowlist, the message now names each refused host, so an administrator knows what to add. A failed run that a person started is no longer described as "scheduled reindexing", and its **Details for support** shows the run's reference. Microsoft Graph (`graph.microsoft.com`) is on the default allowlist; the tenant's SharePoint host is still added by the operator. See [Indexing sources and the document extractor](/deployment/from-scratch).

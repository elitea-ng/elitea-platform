---
date: 2026-12-12
---
## Microsoft Sentinel recipe

**Send the audit export to Microsoft Sentinel.** A new recipe documents two paths. The recommended one is the Azure Monitor Logs Ingestion API: a webhook sink in `json_array` framing with an Entra ID token posts to a data collection endpoint, and a data collection rule writes the events to a custom table. Delivery is at least once and there is no forwarder to run. The other path is syslog CEF through the Azure Monitor Agent, which is best effort. The page gives the table columns, the stream declaration, the sink settings and one analytic rule per main signal type for each path, and CI tests every settings block on it. A Logs Ingestion sink adds `api-version` to each call itself. It also checks that `dataCollectionRuleId` and `entraTenantId` match the rule in its URL and the tenant of its token endpoint. See [Microsoft Sentinel](/integrations/siem/microsoft-sentinel).

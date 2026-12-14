---
date: 2026-12-14
---
## Sentinel with a federated token, and a Secure unlock cookie

**Microsoft Sentinel without a long-term credential.** The chart's new `main.podLabels` value puts the label `azure.workload.identity/use: "true"` on the elitea-main pods, so Azure Workload Identity projects a federated token that the Logs Ingestion sink presents to Entra ID. The [Microsoft Sentinel recipe](/integrations/siem/microsoft-sentinel) now recommends it; a certificate is the alternative. See [Install with Helm](/deployment/helm-install).

**The shared conversation unlock cookie follows the platform's Secure-cookie setting.** After someone enters the password of a shared conversation, the cookie that remembers it is Secure unless `COOKIE_SECURE` is `false`, like every other cookie the platform sets, whatever headers the proxy in front sends.

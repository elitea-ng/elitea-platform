---
date: 2026-12-20
---
## The LLM gateway refuses provider keys stored in plain text

By default the LLM gateway now refuses a provider credential whose key is stored in plain text, with `literal_provider_credential`. Keys kept in the project vault are not affected, and elitea-main moves keys into the vault when it starts. Check the Access posture item `plaintext_provider_credentials` before you upgrade. Administrators can set `ELITEA_GATEWAY_LITERAL_CREDENTIALS=accept` to allow them for one more release. See [Provider credentials in plain text](/console/llm-proxy#provider-credentials-in-plain-text).

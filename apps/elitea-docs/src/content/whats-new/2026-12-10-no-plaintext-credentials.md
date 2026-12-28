---
date: 2026-12-10
---
## Credentials stay in the vault

**Plaintext credentials are refused on save.** A toolkit whose type is not in the catalogue can no longer be saved, and a toolkit or credential that puts a credential in a field its type does not declare is refused. The error names the field. Values in secret fields are moved into the project vault when you save, as before. See [Toolkits](/menus/toolkits) and [Credentials](/menus/credentials).

**Find and move old plaintext credentials.** The new `elitea-main plaintext-credentials report` command lists the stored fields that hold a credential in plain text, without printing a value. `elitea-main plaintext-credentials seal --apply` moves the values of secret fields into the project vault. You can run it again safely. See [Credentials in plain text](/deployment/configuration#credentials-in-plain-text).

**The LLM gateway can refuse plaintext provider keys.** Set `ELITEA_GATEWAY_LITERAL_CREDENTIALS=reject` to let only keys kept in the project vault reach a provider. The default, `accept`, keeps today's behaviour. See [Provider credentials in plain text](/console/llm-proxy#provider-credentials-in-plain-text).

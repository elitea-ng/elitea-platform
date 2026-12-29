---
date: 2026-12-27
---

## A project secret can be limited to the hosts it is meant for

In Settings › Secrets, a secret has a new field, **Allowed hosts**. Leave it empty and the secret works as before. Add hosts such as `api.example.com` or `*.example.com`, and a toolkit or credential can use the secret only for a server on the list. The refusal names the secret and the host. When you save a toolkit that points such a secret at another host, the editor warns you. An administrator can require a list for every project secret in Console › Platform › Secrets.

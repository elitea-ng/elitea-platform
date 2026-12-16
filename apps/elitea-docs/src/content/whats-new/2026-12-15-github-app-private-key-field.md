---
date: 2026-12-15
---
## GitHub App private key: paste the whole .pem

The **App private key** field of a GitHub credential is now a multi-line field, so a pasted `.pem` keeps its line breaks. Before, the field was a single line, the key lost its line breaks when you pasted it, and **Test connection** reported that the App ID and private key could not be used. The field stays masked until you select the eye icon. A key already saved on one line now works too, with no need to enter it again. See [Use a GitHub App instead of a personal token](/integrations/toolkits/github_toolkit#use-a-github-app-instead-of-a-personal-token).

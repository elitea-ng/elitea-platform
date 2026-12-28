---
date: 2026-12-25
---
## Re-bind accounts after an issuer change, from the console

After you save an identity provider with a new issuer, the warning on **Configuration > Authentication** now has a **Re-bind accounts from …** button. Each provider row also has **Re-bind accounts**, to bind the accounts that have no binding yet or to move those of the environment provider. Both ask for a reason and say that the new issuer can sign in to every moved account. Only a super admin can do it; anyone else sees the refusal. Before, this was possible only through the API. See [Authentication](/console/authentication#rotate-an-issuer-re-bind-the-accounts).

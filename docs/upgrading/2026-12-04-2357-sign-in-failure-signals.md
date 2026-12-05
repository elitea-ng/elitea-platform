# Failed sign-ins and limiter refusals raise security signals (#2357, ADR-0058)

**What changes.**

- Each failed Form, OIDC or SAML sign-in raises one `access.authn_failed`
  signal (`low`) with the labels `reason` (a closed set: `bad_credentials`,
  `stale_transaction`, `state_invalid`, `token_invalid`,
  `account_suspended`, and the others listed in the guide) and `plane`
  (`form`, `oidc`, `saml`).
- Each sign-in attempt the attempt limiter refuses (HTTP 429) raises one
  `access.authn_throttled` signal (`medium`, disposition `throttled`) with
  the labels `stage` and `plane`, and the client key the limiter counted.
- A wrong password for a Form login of a configured user names that person
  as the affected account (the signal's target, a surrogate), never as the
  actor. An unknown login names nobody. The email is never stored. A person
  the identity provider or the Form password authenticated and Elitea then
  refused (a suspended account) is the actor. In the OCSF export, the Authentication `user` is
  the actor when it is a person, otherwise that affected account.
- Every status, body and header is unchanged, and the answer for a known
  and an unknown login stays the same. The signals take the
  pre-authentication budget: folded per reason and client key per second
  and row-capped. A dependency fault (HTTP 500 or 503) raises nothing.

**Who is affected.** SIEM and audit consumers of the signal export: the new
signals reach the ledger and, with the export switch on, the SIEM. No
migration, no Helm key, no contract change.

**What to do.** Nothing. See *Sign-in failures and authentication refusals
raise signals* in the audit evidence and retention guide.

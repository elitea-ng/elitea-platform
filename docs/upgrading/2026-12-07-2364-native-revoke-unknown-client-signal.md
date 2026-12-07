# Security signals: a native token revocation for an unknown client raises `access.authn_failed` (#2364, ADR-0058)

**What changes.** A native app token revocation (`POST` to the native revoke
endpoint) that names a client id Elitea does not know is answered as before
(`401 invalid_client`). It now also raises one `access.authn_failed` with plane
`native` and reason `invalid_client`, the same signal the token endpoint already
raises for an unknown client. The authentication refusal coverage check of
ADR-0058 E2.5 found the missing signal.

**Who is affected.** Deployments that alert on `access.authn_failed` or feed it
to a SIEM: such requests now appear there, and they count toward the
identity rules (`derived.authn_burst`, `derived.authn_spray`).

**What to do.** Nothing. If a client is configured with a wrong client id, it
now shows up in security signals as well as in its own errors; fix the client's
configuration.

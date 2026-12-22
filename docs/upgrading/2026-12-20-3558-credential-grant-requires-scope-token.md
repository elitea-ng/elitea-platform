# A credential grant without its scope token is refused (#3558, #3501)

**What changes.** elitea-main refuses a model-route credential grant that arrives
without its scope token (gRPC metadata `x-elitea-credential-scope`, proto field
`grant_scope` of `ResolveProviderCredentials`). Until now such a grant was read as
the project scope. A gateway that drops or strips the token now gets the call
refused: the credential resolution answers `grant refused`, and the gateway returns
the provider-credential error for that call. The grant itself, its format and the
token are unchanged. elitea-main also no longer sends a grant whose scope token it
could not mint.

**Upgrade path.** The token shipped in v7.11.0. Every supported one-release upgrade
path starts from a release that has it, so a gateway and an elitea-main of the release
before this one both send and read the token. Upgrade from a release older than
v7.11.0 in two steps (first to a release from v7.11.0 on, then to this one). The model
scope still applies only when elitea-main and the LLM gateway both carry the token; in
a rolling update of the two, a gateway replica of a release before v7.11.0 gets
provider-credential errors until it is replaced.

**Who is affected.** Only a gateway older than v7.11.0, or a component that forwards
`ResolveProviderCredentials` calls and removes `grant_scope`. A current install is not
affected.

**Check first.** The `elitea_provider_credential_resolutions_total{outcome="grant_refused"}`
counter on elitea-main, and the log line `credential grant refused` with the reason
`scope_missing`: both should be zero before the upgrade completes.

**Rollback.** There is no setting. To roll back, deploy the previous elitea-main
release; it resolves a grant without a token with the project scope.

No migration.

# Agentic administration: the admin assistant's grant on the internal tool service

What changed: `InternalToolService` of the platform listener gains `ListAdminTools` and `CallAdminTool` (ADR-0064, issue 3830). They are how the admin assistant's run reads the administration tools. The run sends its own credentials and the turn's grant in a metadata key of its own, `x-elitea-admin-grant`; the run token gains no claim. The grant is refused on every other HTTP route and gRPC method, on the content listener and on the private control and output servers. The assistant holds the person's standing permissions and reads only: every tool that changes something, `apply_plan` included, is refused. Eight new error codes, `admin_assistant.*`, answer a refused grant.

Who is affected: deployments with agentic administration and the assistant panel on. With them off nothing changes. A worker and elitea-main of this release must run together: a worker of an older release does not call the new methods, and elitea-main of an older release answers `Unimplemented` to a worker that does. No migration beyond the hidden project of the previous change, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing.

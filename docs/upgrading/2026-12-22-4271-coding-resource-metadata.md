# Main: discovery documents of the coding resources (#4271, ADR-0064)

**What changed.** Main can now publish an RFC 9728 document for the model endpoint
(`/.well-known/oauth-protected-resource/llm`) and for the project MCP server
(`/.well-known/oauth-protected-resource/app/<project id>/mcp`), and the RFC 8414
document of its authorization server lists the scopes of every endpoint that is open
to the browser sign-in. A `401` from those endpoints can then carry
`WWW-Authenticate: Bearer resource_metadata="...", scope="..."`.

**Nothing is promised yet.** The two endpoints do not accept the tokens of the
browser sign-in in this release, so these documents answer `404` and their `401`
keeps today's header. A later release turns them on in one place together with the
token acceptance. The documents of the administration endpoint are unchanged.

**New start-up choice.** `ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER` is `native` or
`governed_inbound` and says which sign-in service the project MCP document names.

- Empty: `governed_inbound` when the governed inbound issuer is configured,
  `native` otherwise. A deployment that uses governed inbound MCP sees the same
  document, `401` and tokens as before, byte for byte.
- Any other value, or `governed_inbound` with no inbound issuer configured, stops
  elitea-main at start with a message that names the variable.
- Until the endpoint accepts the tokens of this deployment, `native` changes
  nothing for a deployment that has an inbound issuer.

**What to know.**

- **No migration**, no contract change, no new setting in the console.
- The documents are public, built from `DEPLOYMENT_URL` and never from a request
  header, answer the same for a project that exists and one that does not, and are
  cacheable for at most a minute.

# Agents and pipelines as files in Git, from a pipeline (#4547, ADR-0070)

**What changed.** The `elitea` command line (2.1.0) has `elitea agents export | validate | diff | apply`, and signs in from a pipeline with a personal access token (`ELITEA_API_KEY`). The commands call the plan and apply routes of the deployment. An older deployment answers them with exit code 4 ("this deployment cannot do it").

**Who is affected.** Only a team that sets this up. A deployment that nobody points the command at behaves as before.

**What to do.** Nothing, if no team uses it. For a team that does:

- Keep the deployment and the command line at the same release. The command line of this release needs this release of the server.
- Create a dedicated user for each pipeline, with the Editor role in one project only, and a personal access token for it that is bound to that project, has a short expiry and no administration access. Do not give two pipelines one token.
- A token of the legacy signed form is refused (`ELITEA_PAT_LEGACY_FORMAT=reject`, the default). Create the token again if it does not start with `elitea_pat_`.
- The command line never sends the token to another address and does not follow a redirect. If a proxy in front of the deployment redirects API calls, `ELITEA_URL` must name the final address.

No database change belongs to the command line. The agent key, the plan and apply routes and their migration are described with the server change.

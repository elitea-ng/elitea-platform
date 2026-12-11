# Legacy-format personal access tokens: the platform stops signing them, and a sunset switch (#2961)

**What changes.**

- The platform never signs a stored personal access token again. Before,
  agent runs, scheduled runs, internal MCP toolkits and the DeepWiki and
  Inventory callbacks got a credential by signing an existing token row in the
  legacy format. Now each of them gets a NEW token in the `elitea_pat_` format
  for that one use. The token is marked with a purpose (`run`,
  `project_system` or `callback`, new nullable column
  `auth_core__token.purpose`, shared migration 0375). A run or scheduled-run
  token expires after 24 hours. A callback token keeps the lifetime it had. These
  tokens are not listed to anyone, and elitea-scheduler deletes them a day
  after they expire.
- Signing in (OIDC, SAML or Form) no longer creates a personal access token
  for the person. Provisioning a project no longer stores a token for the
  project's system identity. Deprovisioning deletes every token of that
  identity.
- The token list (`GET /api/v2/auth/token`) has a new field `format` (`v2` or
  `legacy`). A legacy token is shown as `…` and is never revealed again. The
  web app marks it with a **Legacy format** badge.
- New switch `ELITEA_PAT_LEGACY_FORMAT` (`accept`, `warn` or `reject`; empty
  means `accept`; any other value stops elitea-main at start-up):
  - `accept`: legacy tokens authenticate, as before;
  - `warn`: they authenticate, the administration audit record carries
    `credential_format = legacy` (new nullable column
    `centry.audit_events.credential_format`, same migration), and
    `elitea_auth_pat_authentications_total` counts them with
    `result="warned"`;
  - `reject`: they are refused with `401` and the reason `legacy_pat_format`.
- The Access posture check `legacy_format_tokens` now counts every unexpired
  legacy token, including the ones an earlier release wrote for the
  platform's own use, so the count can reach zero.
- The metric's `issuer` label is `platform` for a token with a purpose, and
  its `result` label gains `warned`.

**Who is affected.** Every deployment. Existing tokens keep working under the
default `accept`. No session or token is invalidated by this release.

**What to do.**

- Nothing is required for this release.
- Plan for the next one: a later release changes the default of
  `ELITEA_PAT_LEGACY_FORMAT` to `reject`. Before then:
  1. set `main.env.ELITEA_PAT_LEGACY_FORMAT: warn` (Compose:
     `ELITEA_PAT_LEGACY_FORMAT=warn`);
  2. find the remaining callers in the audit log (`credential_format =
     legacy`) and the metric (`format="legacy"`);
  3. ask their owners to create a new token and delete the old one;
  4. delete the legacy tokens the posture check says an earlier release
     wrote for the platform's own use: the platform no longer uses them;
  5. set `reject` when the posture check reports no legacy token.
- During the rolling update both releases run side by side. A replica of the
  previous release already validates `elitea_pat_` tokens, so a run token a
  new replica created works on either. A replica of the previous release
  still signs stored rows for its own runs until it is replaced, and its token
  list may show a new replica's run tokens until then.
- Database: shared migration 0375 adds two nullable columns, a CHECK and a
  partial index. It rewrites no row.

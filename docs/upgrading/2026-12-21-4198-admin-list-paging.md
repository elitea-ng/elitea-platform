# Admin lists page by limit and offset

Issue: #4198. Client contract 1.139.

What changed: the admin lists that returned a capped page now take `limit` and `offset` and answer the real `total`.

- `GET /api/v2/admin/gateway/models`: `limit` (default 50, at most 200, a larger value is clamped), `offset`, and the filters `provider` (exact), `used_only`, `overridden_only` and `unpriced_only` (`true` to turn one on). The response has `total` (the size of the filtered catalogue; it was the number of rows returned), `limit`, `offset` and `providers` (every provider the catalogue holds). Rows are ordered by provider, model name, id. The default page is 50 rows; it was up to 200.
- `truncated` stays. It is false for a request that names `limit` or `offset`. A request that names neither gets `truncated: true` when the default page left rows out, so a client that predates paging is told; ask for `limit=200` and page on to read the rest.
- `GET /api/v2/admin/gateway/usage`: each breakdown pages on its own with `models_limit` and `models_offset`, `projects_limit` and `projects_offset`, `members_limit` and `members_offset` (default 25, as before; at most 200). The response adds `models_total`, `projects_total`, `members_total` and the page's `_limit` and `_offset`. `models_truncated`, `projects_truncated` and `members_truncated` follow the rule above.
- `GET /api/v2/admin/gateway/logs`: `limit` (default 100, at most 200) and `offset` beside the `cursor`, and the response adds `total` (the filtered window), `limit` and `offset`. The log grows at the top, so an offset drifts while requests arrive; the cursor is the stable way back through time and is unchanged. Send one of the two, not both: an `offset` sent with a `cursor` skips that many more rows.
- `GET /api/v2/admin/connector_requests` (`listAdminConnectorRequests`): `limit` (default 200, the page it always returned; at most 500) and `offset`; `total` is now the size of the filtered list, not of the page. The response adds `limit` and `offset`.

Who is affected: API clients of these routes. A client that sent none of the new parameters gets the page it got before, except `GET /admin/gateway/models`, whose default page is now 50 rows (it was up to 200); such a client sees `truncated: true` and the true `total`. No migration.

The admin console pages these lists too: Models and pricing, LLM usage, LLM logs, Connector requests, Tasks (it stopped at the latest 50), Users, Projects, Access requests, Budgets, Access tokens, Credential inventory, Agent registry and the SCIM group bindings all use one pager, which is hidden when everything fits on a page. The LLM logs page uses `limit` and `offset` in place of its **Load older** button. The audit trail and the security signals keep their cursors.

What to do: nothing, unless a script read the whole models catalogue from one response. Add `limit=200` and walk `offset` until it reaches `total`.

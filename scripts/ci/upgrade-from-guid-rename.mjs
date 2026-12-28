// What the move of the console to /console must show after an upgrade from 9.0.1 (tests T1, T3, T4, T5 and T7 of
// docs/console-rename-inventory.md). The data was made on the old release by RENAME_PREP of upgrade-from-guid-lib.mjs.

export const OLD_ROUTE_ROWS_SQL =
  "SELECT count(*) FROM centry.audit_events WHERE http_route LIKE '/api/v2/admin%' OR action LIKE '% /api/v2/admin%'";

/** Counts to take on the old release, before the upgrade. */
export function renameBefore(sql) {
  return { oldRouteRows: Number(sql("elitea", OLD_ROUTE_ROWS_SQL)) };
}

/**
 * The checks on the database. T3: the sessions and the requests of the old MCP audience ended with the reason of the
 * switch-off. T4: a notice that was not sent is still not sent (its address is built when it goes out). T5: the audit rows
 * that were written keep their old route.
 */
export function renameDatabaseChecks({ sql, report, before }) {
  const sessions = Number(sql("elitea", "SELECT count(*) FROM elitea_auth.native_sessions WHERE client_id = 'rename-prep'"));
  const ended = Number(sql("elitea", "SELECT count(*) FROM elitea_auth.native_sessions WHERE client_id = 'rename-prep' AND revoked_at IS NOT NULL AND revoke_reason = 'setting_off'"));
  report.check("T3: the session of the old MCP address ended, with the reason of the switch-off", sessions > 0 && ended === sessions, `${ended} of ${sessions}`);
  const requests = Number(sql("elitea", "SELECT count(*) FROM elitea_auth.native_authorizations WHERE client_id = 'rename-prep'"));
  const expired = Number(sql("elitea", "SELECT count(*) FROM elitea_auth.native_authorizations WHERE client_id = 'rename-prep' AND expires_at <= now()"));
  report.check("T3: the sign-in request for the old MCP address is expired", requests > 0 && expired === requests, `${expired} of ${requests}`);
  const unsent = Number(sql("elitea", "SELECT count(*) FROM elitea_auth.admin_access_notices WHERE recipient_email = 'rename-prep@example.invalid' AND sent_at IS NULL"));
  report.check("T4: the notice that was not sent is still waiting", unsent === 1, `${unsent} rows`);
  const old = Number(sql("elitea", OLD_ROUTE_ROWS_SQL));
  report.check("T5: the audit rows keep the route they were written with", old >= before.oldRouteRows, `before ${before.oldRouteRows}, after ${old}`);
}

/**
 * The checks on the address. T1: the console is at /console/, and the old address answers not found, with no redirect.
 * T7: the discovery document names a contract of the major the 9.0.1 app speaks.
 */
export async function renameAddressChecks({ base, report, token }) {
  const get = (path) => fetch(`${base}${path}`, { redirect: "manual", headers: token ? { Authorization: `Bearer ${token}` } : {} });
  const console_ = await get("/console/");
  report.check("T1: the console is served at /console/", console_.status === 200, `${console_.status}`);
  for (const path of ["/admin/app/", "/admin/app/users", "/admin"]) {
    const old = await get(path);
    report.check(`T1: ${path} is not found, with no redirect`, old.status === 404 && !old.headers.get("location"), `${old.status} ${old.headers.get("location") ?? ""}`);
  }
  const oldApi = await get("/api/v2/admin/access/tokens");
  report.check("T1: the old API address is not found", oldApi.status === 404, `${oldApi.status}`);
  const newApi = await get("/api/v2/console/access/tokens");
  report.check("T1: the new API address is there", newApi.status !== 404, `${newApi.status}`);
  const discovery = await fetch(`${base}/.well-known/elitea-client`);
  const body = discovery.status === 200 ? await discovery.json().catch(() => ({})) : {};
  report.check("T7: discovery names contract 2.x, which the 9.0.1 app speaks", /^2\.\d+$/.test(body.client_contract ?? ""), `${discovery.status} ${body.client_contract ?? ""}`);
}

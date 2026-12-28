// The hidden project of the admin assistant on the legs that upgrade a release
// (ADR-0064 section 4; story #3829).
//
// The first start of the new release makes ONE hidden project: a project row, a
// tenant schema, and the row of elitea_auth.admin_assistant_project with ready_at set.
// After the upgrade the database holds exactly one project and exactly one project
// schema more than before, and that project is the one the marker names. Every project
// of the old release is still there, under its GUID, with its schema. "At least one
// more" is not enough: a second project or a schema nothing names is the defect this
// check exists to find.
//
// The functions take `sql(db, text)`, which runs a script in the database and returns
// its output, so the kind stack and the Compose stack share them.

const GUID = "[0-9a-f]{32}";

/** assistantproject.SystemUserEmail: the account of the platform, which owns the hidden project. */
const PLATFORM_ACCOUNT = "system@centry.user";

/**
 * What the database holds now: projects|schemas named by a GUID|schemas named by a number.
 * An old number has at most 19 digits. The seeded project's GUID holds digits only
 * (00000000-0000-4000-8000-000000000099), so its 32 digits must not count as a number.
 */
export const COUNTS_SQL = `SELECT (SELECT count(*) FROM centry.project)
  || '|' || (SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_${GUID}$')
  || '|' || (SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]{1,19}$')`;

/** One line per marker: guid|ready|the project row exists|its schema exists. */
export const MARKERS_SQL = `SELECT m.project_guid::text || '|' || (m.ready_at IS NOT NULL)
  || '|' || EXISTS (SELECT 1 FROM centry.project p WHERE p.id = m.project_guid)
  || '|' || EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'p_' || replace(m.project_guid::text, '-', ''))
FROM elitea_auth.admin_assistant_project m ORDER BY 1`;

/** The projects of the old release (the mapping holds their GUIDs) that lack a row or a schema. */
export const MISSING_SQL = `SELECT m.guid::text FROM elitea_audit.guid_number_map m
WHERE m.kind = 'project'
  AND NOT (EXISTS (SELECT 1 FROM centry.project p WHERE p.id = m.guid)
           AND EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'p_' || replace(m.guid::text, '-', '')))
ORDER BY 1`;

/** The schema names of the hidden projects, to leave out of the per-kind count. */
export const HIDDEN_SCHEMAS_SQL = `SELECT 'p_' || replace(project_guid::text, '-', '') FROM elitea_auth.admin_assistant_project ORDER BY 1`;

const lines = (text) => String(text ?? "").split("\n").map((l) => l.trim()).filter(Boolean);

export function parseCounts(text) {
  const [projects, guidSchemas, numberedSchemas] = String(text).trim().split("|").map(Number);
  return { projects, guidSchemas, numberedSchemas };
}

export function parseMarkers(text) {
  return lines(text).map((line) => {
    const [guid, ready, row, schema] = line.split("|");
    return { guid, ready: ready === "true", row: row === "true", schema: schema === "true" };
  });
}

/**
 * The problems of the database after the upgrade. `before` is {projects, schemas} of the
 * old release (its numbered schemas), or null when the leg did not read them (the counts are
 * then not compared; the marker and the old projects are). `after` is parseCounts of the
 * converted database.
 */
export function hiddenProjectProblems({ before, after, markers, missing }) {
  const problems = [];
  if (after.numberedSchemas !== 0) problems.push(`${after.numberedSchemas} project schemas are still named by a number`);
  if (before && after.projects !== before.projects + 1) problems.push(`${after.projects} projects, ${before.projects} before: want exactly one more`);
  if (before && after.guidSchemas !== before.schemas + 1) problems.push(`${after.guidSchemas} project schemas, ${before.schemas} before: want exactly one more`);
  if (markers.length !== 1) {
    problems.push(`${markers.length} hidden project markers, want exactly one`);
  } else {
    const [marker] = markers;
    if (!marker.ready) problems.push("the marker of the hidden project has no ready_at");
    if (!marker.row) problems.push("the project that the marker names has no row");
    if (!marker.schema) problems.push("the project that the marker names has no schema");
  }
  if (missing.length > 0) problems.push(`${missing.length} projects of the old release lack their row or schema by GUID: ${missing.slice(0, 3).join(", ")}`);
  return problems;
}

/** True while the hidden project is still being made: no marker, or one that is not ready. */
export function hiddenProjectPending(markers) {
  return markers.length === 0 || markers.some((m) => !m.ready);
}

/**
 * Waits for the first start to finish the hidden project, then checks the counts. `wait` is
 * (fn) => Promise: it calls fn until it returns something truthy.
 */
export async function checkHiddenProject(sql, report, { before, label, db = "elitea", wait }) {
  const pending = () => hiddenProjectPending(parseMarkers(sql(db, MARKERS_SQL)));
  const settled = await wait(() => !pending()).then(() => true, () => false);
  const markers = parseMarkers(sql(db, MARKERS_SQL));
  const problems = hiddenProjectProblems({
    before,
    after: parseCounts(sql(db, COUNTS_SQL)),
    markers,
    missing: lines(sql(db, MISSING_SQL)),
  });
  if (!settled) problems.unshift("the hidden project was not ready in time");
  report.check(
    `${label}: exactly one project and one project schema were added, the hidden project, ready; every old project is still there by its GUID`,
    problems.length === 0,
    problems.join("; "),
  );
  return problems;
}

/** The accounts whose ids were not there before: `before` and `after` are Sets of ids. One email per line. */
export function newAccountsSql(before, after) {
  const ids = [...after].filter((id) => !before.has(id) && /^[0-9a-f-]{36}$/.test(id));
  return ids.length === 0 ? null : `SELECT email FROM public.auth_core__user WHERE id::text IN (${ids.map((id) => `'${id}'`).join(", ")}) ORDER BY 1`;
}

/**
 * The start that makes the hidden project adds the account of that project, and the account of the
 * platform when the deployment has none. Any other new account is a problem.
 */
export function accountProblems(emails, guid) {
  const allowed = new Set([`system_user_${guid}@centry.user`, PLATFORM_ACCOUNT]);
  return lines(emails).filter((email) => !allowed.has(email)).length === 0 ? [] : ["an account was added that is not of the hidden project"];
}

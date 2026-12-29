// Scenarios for scripts/console-rename/api-paths.mjs and apply.mjs (epic 4671).
// Fixture files only: no git, no network.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { test } from "node:test";

import { OVERRIDES, classify, plan, rename, shape, specPaths, surfaceRoutes } from "../console-rename/api-paths.mjs";
import { USAGE, applyDocPaths, applyGoMounts, applyModeSegment, applyPrefix, applyText, buildRules, parseOptions, releasedNotes, rewriteDocLinks, run } from "../console-rename/apply.mjs";

const SPEC = `openapi: 3.0.3
paths:
  /admin/users:
    get:
      operationId: listUsers
  /admin/users/{mode}/{project_id}:
    get:
      operationId: listProjectUsers
  /admin/branding/administration:
    get:
      operationId: getBranding
  /admin/console:
    get:
      operationId: getConsole
  /admin/administration_roles/{role_id}:
    get:
      operationId: getRole
  /projects:
    get:
      operationId: listProjects
`;

function tree(t, files) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "console-rename-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  for (const [name, text] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(root, name)), { recursive: true });
    fs.writeFileSync(path.join(root, name), text);
  }
  return root;
}

const spec = "services/elitea-main/api/openapi/v2.yaml";
const surface = "services/elitea-main/internal/adminaccess/administration_surface.txt";

test("a segment that is exactly admin or administration becomes console, a longer word stays", () => {
  assert.equal(rename("/admin/users"), "/console/users");
  assert.equal(rename("/admin/branding/administration"), "/console/branding/console");
  assert.equal(rename("/admin/administration_roles/{role_id}"), "/console/administration_roles/{role_id}");
  assert.equal(rename("/elitea_core/admin/administration"), "/elitea_core/console/console");
});

test("the capabilities document is the one override", () => {
  assert.equal(OVERRIDES.get("/admin/console")[0], "/console/capabilities");
  assert.equal(OVERRIDES.get("/admin/console/items/{item_id}")[0], "/console/capabilities/items/{item_id}");
  assert.equal(classify("/admin/console").cls, "special");
});

test("the parameter name does not change a shape", () => {
  assert.equal(shape("/a/{projectID}/b"), shape("/a/{project_id}/b"));
});

test("specPaths and surfaceRoutes read their files", () => {
  const paths = specPaths(SPEC);
  assert.deepEqual([...paths.get("/admin/users")], ["GET"]);
  assert.equal(paths.size, 6);
  const routes = surfaceRoutes("# header\nGET /api/v2/admin/users\nPOST /api/v2/admin/users\nnot a route\n");
  assert.deepEqual([...routes.get("/admin/users")].sort(), ["GET", "POST"]);
});

test("the table fails when two old paths meet on one new path", (t) => {
  const root = tree(t, {
    [spec]: "paths:\n  /admin/x:\n    get: {}\n  /administration/x:\n    get: {}\n",
    [surface]: "",
  });
  const { failures } = plan({ root });
  assert.ok(failures.some((f) => f.includes("two old paths meet on /console/x")), failures.join("\n"));
});

test("the table fails when the new path exists already", (t) => {
  const root = tree(t, {
    [spec]: "paths:\n  /admin/x:\n    get: {}\n  /console/x:\n    get: {}\n",
    [surface]: "",
  });
  const { failures } = plan({ root });
  assert.ok(failures.some((f) => f.includes("exists already")), failures.join("\n"));
});

test("a segment holding the word that nobody handled fails", (t) => {
  const root = tree(t, { [spec]: "paths:\n  /admin/administrators:\n    get: {}\n", [surface]: "" });
  const { failures } = plan({ root });
  assert.ok(failures.some((f) => f.includes("NOT HANDLED")), failures.join("\n"));
});

test("a route that only the router walk lists joins the table", (t) => {
  const root = tree(t, {
    [spec]: SPEC,
    [surface]: "",
    "walk.txt": "GET /api/v2/admin/index_schedules/{projectID}/{toolkitID}/{indexName}\n",
  });
  const { rows, failures } = plan({ root, routes: "walk.txt" });
  assert.deepEqual(failures, []);
  const row = rows.find((r) => r.old === "/admin/index_schedules/{projectID}/{toolkitID}/{indexName}");
  assert.equal(row.source, "router");
  assert.equal(row.next, "/console/index_schedules/{projectID}/{toolkitID}/{indexName}");
});

test("a {mode} route keeps its text and changes the accepted value", (t) => {
  const root = tree(t, { [spec]: SPEC, [surface]: "" });
  const { rows } = plan({ root });
  const row = rows.find((r) => r.old === "/admin/users/{mode}/{project_id}");
  assert.equal(row.next, "/console/users/{mode}/{project_id}");
  assert.ok(row.notes.some((n) => n.includes("accepted value")));
});

const rulesOf = (t) => {
  const root = tree(t, { [spec]: SPEC, [surface]: "" });
  return buildRules(plan({ root }).rows);
};

test("applyText rewrites a path at a boundary, longest first, and nothing else", (t) => {
  const rules = rulesOf(t);
  const text = [
    'fetch("/api/v2/admin/users")',
    "`${base}/admin/users/{mode}/{project_id}`",
    "GET /api/v2/admin/branding/administration",
    "GET /api/v2/admin/console",
    "a path /administrator/users and /admin/usersX and /xadmin/users",
    "a role /admin/administration_roles/{role_id}",
    "the console at /admin/app/plans/7 and the tools at /mcp/admin and /.well-known/oauth-protected-resource/mcp/admin",
  ].join("\n");
  const out = applyText(text, rules);
  assert.equal(
    out,
    [
      'fetch("/api/v2/console/users")',
      "`${base}/console/users/{mode}/{project_id}`",
      "GET /api/v2/console/branding/console",
      "GET /api/v2/console/capabilities",
      "a path /administrator/users and /admin/usersX and /xadmin/users",
      "a role /console/administration_roles/{role_id}",
      "the console at /console/plans/7 and the tools at /mcp/console and /.well-known/oauth-protected-resource/mcp/console",
    ].join("\n"),
  );
  assert.equal(applyText(out, rules), out, "a second run changes nothing");
});

test("doc links into the moved section are rewritten", () => {
  assert.equal(rewriteDocLinks("see [roles](/admin/roles/) and [x](/other/)"), "see [roles](/console/roles/) and [x](/other/)");
});

test("without a ref every upgrade note is history", () => {
  const set = releasedNotes("/nonexistent", ["docs/upgrading/9.0.md", "docs/x.md"], "");
  assert.deepEqual([...set], ["docs/upgrading/9.0.md"]);
});

test("run rewrites files, moves the docs section, and leaves history and the inventory alone", (t) => {
  const old = "GET /api/v2/admin/users and [roles](/admin/roles/)\n";
  const files = {
    [spec]: SPEC,
    [surface]: "",
    "services/elitea-main/internal/x/x.go": 'const p = "/api/v2/admin/users"\n',
    "services/elitea-main/internal/x/x_test.go": "nothing here\n",
    "docs/upgrading/9.0.md": old,
    "docs/console-rename-inventory.md": old,
    "apps/elitea-docs/src/content/docs/admin/roles.mdx": old,
    "apps/elitea-docs/src/content/docs/menus/a.mdx": old,
    "apps/elitea-docs/src/content/whats-new/2026-01-01-a.md": old,
    "scripts/ci/upgrade-from-guid-x.mjs": old,
    "docs/UPGRADING.md": old,
    "legacy/old.py": old,
    "apps/x/logo.png": old,
  };
  const root = tree(t, files);
  const list = Object.keys(files);
  const dry = run({ root, files: list, dryRun: true, log() {} });
  assert.equal(fs.readFileSync(path.join(root, "services/elitea-main/internal/x/x.go"), "utf8"), 'const p = "/api/v2/admin/users"\n');
  assert.ok(dry.changed.length > 0 && dry.moved.length === 1);

  const result = run({ root, files: list, log() {} });
  const read = (f) => fs.readFileSync(path.join(root, f), "utf8");
  assert.equal(read("services/elitea-main/internal/x/x.go"), 'const p = "/api/v2/console/users"\n');
  assert.equal(read("apps/elitea-docs/src/content/docs/console/roles.mdx"), "GET /api/v2/console/users and [roles](/console/roles/)\n");
  assert.equal(read("apps/elitea-docs/src/content/docs/menus/a.mdx"), "GET /api/v2/console/users and [roles](/console/roles/)\n");
  assert.equal(fs.existsSync(path.join(root, "apps/elitea-docs/src/content/docs/admin/roles.mdx")), false);
  assert.equal(read("apps/elitea-docs/src/content/whats-new/2026-01-01-a.md"), "GET /api/v2/admin/users and [roles](/console/roles/)\n", "an entry of a release: the link target only");
  for (const untouched of ["scripts/ci/upgrade-from-guid-x.mjs", "docs/UPGRADING.md", "docs/upgrading/9.0.md", "docs/console-rename-inventory.md", "legacy/old.py", "apps/x/logo.png"]) {
    assert.equal(read(untouched), old, untouched);
  }
  assert.deepEqual(result.moved, [["apps/elitea-docs/src/content/docs/admin/roles.mdx", "apps/elitea-docs/src/content/docs/console/roles.mdx"]]);

  const again = run({ root, files: list.map((f) => f.replace("docs/admin/", "docs/console/")), log() {} });
  assert.deepEqual(again.changed, [], "a second run changes nothing");
});

test("run refuses a table that fails", (t) => {
  const root = tree(t, { [spec]: "paths:\n  /admin/x:\n    get: {}\n  /administration/x:\n    get: {}\n", [surface]: "" });
  assert.throws(() => run({ root, files: [], log() {} }), /the table fails/);
});

test("the options are read, and one that is not listed is an error", () => {
  assert.deepEqual(parseOptions(["--dry-run", "--root", "/x", "--routes", "r.txt", "--released-ref", "v9.0.1", "--table-ref", "abc", "--only", "a/,b/"]).options, { root: "/x", dryRun: true, routes: "r.txt", releasedRef: "v9.0.1", tableRef: "abc", only: ["a/", "b/"] });
  assert.match(parseOptions(["--dryrun"]).error, /unknown option --dryrun/);
  assert.match(parseOptions(["--dry-run", "--released"]).error, /unknown option --released/);
  assert.match(parseOptions(["--root"]).error, /needs a value/);
  assert.match(parseOptions(["--root", "--dry-run"]).error, /needs a value/);
  assert.ok(parseOptions(["--help"]).help);
});

test("the script prints its usage for --help and changes nothing for an unknown option", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apply-opt-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  fs.writeFileSync(path.join(root, "a.txt"), "/admin/app\n");
  const script = fileURLToPath(new URL("../console-rename/apply.mjs", import.meta.url));
  const help = spawnSync("node", [script, "--help"], { encoding: "utf8", cwd: root });
  assert.equal(help.status, 0);
  assert.equal(help.stdout.trim(), USAGE);
  const bad = spawnSync("node", [script, "--dryrun", "--root", root], { encoding: "utf8", cwd: root });
  assert.equal(bad.status, 2);
  assert.match(bad.stderr, /unknown option --dryrun/);
  assert.equal(fs.readFileSync(path.join(root, "a.txt"), "utf8"), "/admin/app\n", "nothing was rewritten");
});

test("a route with parameters is renamed in its filled-in forms too, and the mode value follows only a mode parameter", () => {
  const rows = [
    { old: "/admin/roles/{mode}/{projectID}", next: "/console/roles/{mode}/{projectID}" },
    { old: "/admin/users/{id}", next: "/console/users/{id}" },
    { old: "/elitea_core/audit/{mode}", next: "/elitea_core/audit/{mode}" },
  ];
  const rules = buildRules(rows);
  const text = 'GET /api/v2/admin/roles/administration/12 "/admin/roles/{mode}/{projectID}" /api/v2/admin/roles/default/7 /api/v2/admin/users/administration /api/v2/elitea_core/audit/administration?x=1 /api/v2/elitea_core/audit/default';
  const out = applyText(text, rules);
  assert.equal(
    out,
    'GET /api/v2/console/roles/console/12 "/console/roles/{mode}/{projectID}" /api/v2/console/roles/default/7 /api/v2/console/users/administration /api/v2/elitea_core/audit/console?x=1 /api/v2/elitea_core/audit/default',
    "`administration` is a value after a {mode}, and stays a name after an {id}",
  );
  assert.equal(applyText(out, rules), out, "a second run changes nothing");
});

test("a handler mounted under the group by its first segment follows, and a path that merely starts with it does not", () => {
  const text = 'r.Get("/admin"+AdminPath, h)\nrouter.Route("/api/v2", func(r chi.Router) { r.Mount("/admin", admin) })\nr.Route("/admin", func(r chi.Router) {\nx := "/administrator"\ny := "/admin"\n';
  assert.equal(applyGoMounts(text), 'r.Get("/console"+AdminPath, h)\nrouter.Route("/api/v2", func(r chi.Router) { r.Mount("/console", admin) })\nr.Route("/console", func(r chi.Router) {\nx := "/administrator"\ny := "/admin"\n');
});

test("a text that names a host and the old address is rewritten, and a table read from a commit makes the difference of a rewritten tree", () => {
  const rules = buildRules([]);
  assert.equal(applyText('"https://ai.acme.example/admin/app/security/signals" and https://x.test:8443/mcp/admin', rules), '"https://ai.acme.example/console/security/signals" and https://x.test:8443/mcp/console');
  assert.equal(applyText("/foo/admin/app", rules), "/foo/admin/app", "a path of another tree is not the console");
});

test("a path into the moved docs folder follows, and the old folder name stays elsewhere", () => {
  assert.equal(applyDocPaths('"../apps/elitea-docs/src/content/docs/admin/break-glass.mdx" "/docs/admin/authentication" /docs/administration/x'), '"../apps/elitea-docs/src/content/docs/console/break-glass.mdx" "/docs/console/authentication" /docs/administration/x');
});

test("the prefix of the API follows as a whole segment, not as a folder or a longer word", () => {
  assert.equal(applyPrefix('"/api/v2/admin" "/api/v2/admin/gated" internal/api/v2/admin/roles.go /api/v2/adminaccess/x /api/v2/admin-x'), '"/api/v2/console" "/api/v2/console/gated" internal/api/v2/admin/roles.go /api/v2/adminaccess/x /api/v2/admin-x');
});

test("the mode as a literal segment of a pattern follows, and a docs folder of the same name does not", () => {
  assert.equal(
    applyModeSegment('admin("/native_devices/administration/{deviceID}") r.Get("/status/administration", h) "/elitea_core/"+path+"/administration?x" Page: "how-tos/administration/set-up/" mode := "administration"'),
    'admin("/native_devices/console/{deviceID}") r.Get("/status/console", h) "/elitea_core/"+path+"/console?x" Page: "how-tos/administration/set-up/" mode := "administration"',
  );
});

test("the words gate finds an old address and an old word, and leaves a comment, a released file and a Microsoft term alone", async () => {
  const { findings } = await import("./check-console-words.mjs");
  const files = {
    "a.md": "Open the admin console at /admin/app/users.\n",
    "b.go": '// the admin console is mentioned in a comment\nconst x = "/api/v2/admin/users"\nconst y = "admin ui"\n',
    "c.mdx": "Admin consent URL for the app.\n",
    "docs/upgrading/old.md": "the admin console\n",
    "services/elitea-main/migrations/0001.sql": "-- /api/v2/admin\n",
    "d.go": "// see /admin/app in a comment\n",
  };
  const found = findings(Object.keys(files), (f) => files[f]);
  assert.deepEqual(
    found.map((f) => `${f.file}:${f.line}`).sort(),
    ["a.md:1", "a.md:1", "b.go:2", "b.go:3", "d.go:1"].sort(),
  );
});

test("the words gate names the files it could not read", async () => {
  const { findings } = await import("./check-console-words.mjs");
  const unread = [];
  const read = (f) => {
    if (f === "gone.go") throw new Error("ENOENT");
    return "nothing\n";
  };
  assert.deepEqual(findings(["here.go", "gone.go"], read, [], unread), []);
  assert.deepEqual(unread, ["gone.go"]);
});

test("the words gate finds an old address in the pattern of a client's test, and only there", async () => {
  const { findings } = await import("./check-console-words.mjs");
  const text = "page.route('**/admin/gateway/x')\nexpect(uri).toContain('/admin')\nimport './admin/x'\nread('e2e/admin/x')\n";
  const found = findings(["apps/elitea-web/e2e/a.spec.ts", "services/x/a.go"], () => text, []);
  assert.deepEqual(found.map((f) => `${f.file}:${f.line}`), ["apps/elitea-web/e2e/a.spec.ts:1", "apps/elitea-web/e2e/a.spec.ts:2"]);
});

test("the words gate finds the old menu written as a path with commas, in the apps and the services, and not a list of names", async () => {
  const { findings } = await import("./check-console-words.mjs");
  const lines = [
    "An administrator can turn it on in Admin, Configuration, Cloud executor.",
    "Ein Administrator kann ihn unter Admin, Konfiguration aktivieren.",
    "Un administrador puede activarlo en Administración, Configuración.",
    "Администратор может включить его в разделе «Админ», «Конфигурация».",
    "Bo Admin, Cy Admin",
    "An administrator can turn it on in Console › Platform › Client applications.",
  ];
  const found = findings(["apps/elitea-web/src/x.json"], () => lines.join("\n"), []);
  assert.deepEqual(found.map((f) => f.line), [1, 2, 3, 4]);
  assert.deepEqual(findings(["services/x/a.go"], () => lines.join("\n"), []).map((f) => f.line), [1, 2, 3, 4]);
});

import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import {
  ADMIN_PATH,
  BASE_WEB_POLICY,
  DESKTOP_PATH,
  NGINX_PATH,
  SIGN_IN_PATH,
  checkAdmin,
  checkDesktop,
  checkNginx,
  checkSignIn,
  checkTree,
  goConstant,
  reportDirectives,
} from "./check-csp-report-endpoint.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
const read = (relative) => fs.readFileSync(path.join(ROOT, relative), "utf8").replace(/\r\n/g, "\n");

const NGINX = read(NGINX_PATH);
const ADMIN = read(ADMIN_PATH);
const SIGN_IN = read(SIGN_IN_PATH);
const DESKTOP = JSON.parse(read(DESKTOP_PATH));

describe("the current tree", () => {
  it("passes", () => {
    assert.deepEqual(checkTree(ROOT), []);
  });
});

describe("reportDirectives", () => {
  it("finds report-uri and report-to only", () => {
    assert.deepEqual(reportDirectives("default-src 'self'; report-uri /x;  report-to   csp ;"), ["report-uri /x", "report-to csp"]);
    assert.deepEqual(reportDirectives("default-src 'self'"), []);
  });
});

describe("goConstant", () => {
  it("reads a quoted and a raw string", () => {
    assert.equal(goConstant('const a = "x \\"y\\""', "a"), 'x "y"');
    assert.equal(goConstant("const b = `csp=\"/p\"`", "b"), 'csp="/p"');
    assert.equal(goConstant("const c = 1", "a"), undefined);
  });
});

describe("the web application's nginx policy", () => {
  it("fails without report-uri", () => {
    const conf = NGINX.replace(" report-uri /api/v2/telemetry/csp;", "");
    assert.match(checkNginx(conf).join("\n"), /lacks `report-uri \/api\/v2\/telemetry\/csp`/);
  });

  it("fails without report-to", () => {
    const conf = NGINX.replace("; report-to csp", "");
    assert.match(checkNginx(conf).join("\n"), /lacks `report-to csp`/);
  });

  it("fails without the Reporting-Endpoints header", () => {
    const conf = NGINX.replace(/^add_header Reporting-Endpoints .*$/m, "");
    assert.match(checkNginx(conf).join("\n"), /Reporting-Endpoints/);
  });

  it("fails when another directive changed with it", () => {
    const conf = NGINX.replace("connect-src 'self';", "connect-src 'self' https:;");
    assert.match(checkNginx(conf).join("\n"), /BASE_WEB_POLICY/);
  });

  it("fails when another report target is named", () => {
    const conf = NGINX.replace("report-to csp", "report-to csp; report-uri https://collector.example.com/r");
    assert.match(checkNginx(conf).join("\n"), /another report target/);
  });

  it("does not depend on the script hash", () => {
    const conf = NGINX.replace(/'sha256-[A-Za-z0-9+/=]+'/, "'sha256-AAAA'");
    assert.deepEqual(checkNginx(conf), []);
  });

  it("holds the base policy without the endpoint", () => {
    assert.ok(!BASE_WEB_POLICY.includes("report-"));
  });
});

describe("the admin console's policy", () => {
  it("fails without the report directives in the builder", () => {
    const source = ADMIN.replace(/^\s*cspReportDirectives,\n/m, "");
    assert.match(checkAdmin(source).join("\n"), /does not list cspReportDirectives/);
  });

  it("fails when the constant loses the endpoint", () => {
    const source = ADMIN.replace('"report-uri /api/v2/telemetry/csp; report-to csp"', '"report-to csp"');
    assert.match(checkAdmin(source).join("\n"), /lacks `report-uri/);
  });

  it("fails without the Reporting-Endpoints header", () => {
    const source = ADMIN.replace('w.Header().Set("Reporting-Endpoints", cspReportingEndpoints)', "");
    assert.match(checkAdmin(source).join("\n"), /does not set Reporting-Endpoints/);
  });
});

describe("the sign-in pages' policy", () => {
  it("fails when the builder does not append the endpoint", () => {
    const source = SIGN_IN.replace(/ \+\n\t\t"; " \+ authPageReportDirectives/, "");
    assert.match(checkSignIn(source, []).join("\n"), /does not end with authPageReportDirectives/);
  });

  it("fails when the constant loses report-to", () => {
    const source = SIGN_IN.replace('"report-uri /api/v2/telemetry/csp; report-to csp"', '"report-uri /api/v2/telemetry/csp"');
    assert.match(checkSignIn(source, []).join("\n"), /lacks `report-to csp`/);
  });

  it("fails when a page sets the policy without the header", () => {
    const page = ["handler.go", 'w.Header().Set("Content-Security-Policy", authPageCSP("\'self\'", ""))'];
    assert.match(checkSignIn(SIGN_IN, [page]).join("\n"), /handler\.go: sets an authPageCSP policy directly/);
  });

  it("fails when the setter drops the header", () => {
    const source = SIGN_IN.replace('header.Set("Reporting-Endpoints", authPageReportingEndpoints)', "");
    assert.match(checkSignIn(source, []).join("\n"), /setAuthPagePolicy must set/);
  });
});

describe("the desktop webview's policy", () => {
  it("passes as it is", () => {
    assert.deepEqual(checkDesktop(DESKTOP), []);
  });

  it("fails when it names a report endpoint", () => {
    const config = structuredClone(DESKTOP);
    config.app.security.csp["report-uri"] = "/api/v2/telemetry/csp";
    assert.match(checkDesktop(config).join("\n"), /names a report endpoint/);
  });

  it("fails for a string policy with report-to", () => {
    const config = structuredClone(DESKTOP);
    config.app.security.csp = "default-src 'self'; report-to csp";
    assert.match(checkDesktop(config).join("\n"), /names a report endpoint/);
  });
});

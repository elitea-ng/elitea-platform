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
  MICROSOFT_PATH,
  SAML_HOP_PATH,
  SIGN_IN_PATH,
  checkAdmin,
  checkDesktop,
  checkMicrosoft,
  checkNginx,
  checkSamlHop,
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
const MICROSOFT = read(MICROSOFT_PATH);
const SAML_HOP = read(SAML_HOP_PATH);
const SIGN_IN_FILES = [[SIGN_IN_PATH, SIGN_IN]];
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

describe("the browserauth package's policies", () => {
  it("passes as it is, its setter allowed", () => {
    assert.deepEqual(checkSignIn(SIGN_IN, SIGN_IN_FILES), []);
  });

  it("fails when the setter does not append the endpoint", () => {
    const source = SIGN_IN.replace('policy+"; "+authPageReportDirectives)', "policy)");
    assert.match(checkSignIn(source, [[SIGN_IN_PATH, source]]).join("\n"), /setAuthPagePolicy must set/);
  });

  it("fails when the constant loses report-to", () => {
    const source = SIGN_IN.replace('"report-uri /api/v2/telemetry/csp; report-to csp"', '"report-uri /api/v2/telemetry/csp"');
    assert.match(checkSignIn(source, []).join("\n"), /lacks `report-to csp`/);
  });

  it("fails when any other line sets the policy (a page, the sealed page, the default headers)", () => {
    for (const line of [
      'w.Header().Set("Content-Security-Policy", authPageCSP("\'self\'", ""))',
      'w.Header().Set("Content-Security-Policy", SealedCSP)',
      'writer.Header().Set("Content-Security-Policy", "default-src \'none\'")',
    ]) {
      const page = ["handler.go", `func f() {\n\t${line}\n}\n`];
      assert.match(checkSignIn(SIGN_IN, [page]).join("\n"), /handler\.go: .*sets Content-Security-Policy itself/);
    }
  });

  it("fails when the setter drops the header", () => {
    const source = SIGN_IN.replace('header.Set("Reporting-Endpoints", authPageReportingEndpoints)', "");
    assert.match(checkSignIn(source, []).join("\n"), /setAuthPagePolicy must set/);
  });
});

describe("the Microsoft sign-in window's policy", () => {
  it("passes as it is", () => {
    assert.deepEqual(checkMicrosoft(MICROSOFT, [[MICROSOFT_PATH, MICROSOFT]]), []);
  });

  it("fails when writePage does not append the endpoint", () => {
    const source = MICROSOFT.replace('csp+"; "+reportDirectives)', "csp)");
    assert.match(checkMicrosoft(source, [[MICROSOFT_PATH, source]]).join("\n"), /writePage must set/);
  });

  it("fails without the Reporting-Endpoints header", () => {
    const source = MICROSOFT.replace('w.Header().Set("Reporting-Endpoints", reportingEndpoints)', "");
    assert.match(checkMicrosoft(source, []).join("\n"), /writePage must set/);
  });

  it("fails when another file sets the policy", () => {
    const other = ["handler.go", 'func f() {\n\tw.Header().Set("Content-Security-Policy", "default-src \'none\'")\n}\n'];
    assert.match(checkMicrosoft(MICROSOFT, [other]).join("\n"), /handler\.go: .*outside writePage/);
  });
});

describe("the SAML sign-in's hop page policy", () => {
  it("passes as it is", () => {
    assert.deepEqual(checkSamlHop(SAML_HOP, [[SAML_HOP_PATH, SAML_HOP]]), []);
  });

  it("fails when writeSameSiteHop does not append the endpoint", () => {
    const source = SAML_HOP.replace('samlHopPolicy()+"; "+samlHopReportDirectives)', "samlHopPolicy())");
    assert.match(checkSamlHop(source, [[SAML_HOP_PATH, source]]).join("\n"), /writeSameSiteHop must set/);
  });

  it("fails when the constant loses report-uri", () => {
    const source = SAML_HOP.replace('"report-uri /api/v2/telemetry/csp; report-to csp"', '"report-to csp"');
    assert.match(checkSamlHop(source, [[SAML_HOP_PATH, source]]).join("\n"), /report-uri/);
  });

  it("fails without the Reporting-Endpoints header", () => {
    const source = SAML_HOP.replace('header.Set("Reporting-Endpoints", samlHopReportingEndpoints)', "");
    assert.match(checkSamlHop(source, []).join("\n"), /writeSameSiteHop must set/);
  });

  it("fails when another file of the package sets the policy", () => {
    const other = ["oidc.go", 'func f() {\n\tw.Header().Set("Content-Security-Policy", "default-src \'none\'")\n}\n'];
    assert.match(checkSamlHop(SAML_HOP, [other]).join("\n"), /oidc\.go: .*outside writeSameSiteHop/);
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

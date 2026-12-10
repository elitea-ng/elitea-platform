#!/usr/bin/env node
// The content security policies the platform serves name its report endpoint,
// and the desktop webview's policy names none (ADR-0058 E9.9b, issue 2701).
//
// A browser sends a report of a blocked load only when the policy names an
// endpoint. Four sources of policy are served to a browser from the
// deployment's own origin, and each must carry `report-uri /api/v2/telemetry/csp` and
// `report-to csp`, with the `Reporting-Endpoints: csp="/api/v2/telemetry/csp"`
// header the second one names:
//
//   1. the web application, the one `add_header Content-Security-Policy` line
//      of apps/elitea-web/nginx/security-headers.conf, and an
//      `add_header Reporting-Endpoints` line in the same file. With the two
//      report directives removed, the line must equal BASE_WEB_POLICY: the
//      endpoint was added and nothing else moved. The script hash is compared
//      as a placeholder: apps/elitea-web/src/app/securityHeadersConf.test.ts
//      owns it and proves it matches the inline script.
//   2. the admin console, `spaContentSecurityPolicy` in
//      services/elitea-main/internal/api/adminui/handler.go: the constant
//      `cspReportDirectives` holds the pair, the policy builder lists it, and
//      the handler sets `Reporting-Endpoints`.
//   3. every policy of services/elitea-main/internal/api/browserauth (the
//      sign-in pages, the sealed sign-in page and the default headers of the
//      package's other answers): the constant `authPageReportDirectives` in
//      page.go holds the pair, and `setAuthPagePolicy` appends it to the
//      policy it sets and sets `Reporting-Endpoints`. It is the package's only
//      setter of Content-Security-Policy: any other line that sets the header
//      fails.
//   4. the Microsoft sign-in window,
//      services/elitea-main/internal/api/v2/microsoftlogin/page.go: the
//      constants `reportDirectives` and `reportingEndpoints`, and `writePage`
//      sets the policy with the pair appended and the header; nothing else in
//      the package sets the policy.
//   5. the same-site hop page of the SAML sign-in (issue 3178),
//      services/elitea-main/internal/api/v2/auth/saml_hop.go: the constants
//      `samlHopReportDirectives` and `samlHopReportingEndpoints`, and
//      `writeSameSiteHop` sets the policy with the pair appended and the
//      header; nothing else in the package sets the policy.
//
// Other answers that set a policy (`sandbox` on downloads, the API docs page)
// are not pages of the platform's UI and are out of this check's scope.
// The Go tests compare the policies with their golden copies; this guard
// holds the source they come from in step.
//
// The desktop webview's policy (`app.security.csp` of
// apps/elitea-desktop/src-tauri/tauri.conf.json) must name no report
// endpoint: it is part of the signed application bundle and runs on the
// person's own computer, not a page of a site, and the webview sends no report.
//
// Standard library only, so the job installs nothing for it.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const SELF = fileURLToPath(import.meta.url);
const REPOSITORY_ROOT = path.resolve(path.dirname(SELF), "..", "..");

export const ENDPOINT = "/api/v2/telemetry/csp";
export const REPORT_DIRECTIVES = [`report-uri ${ENDPOINT}`, "report-to csp"];
export const REPORTING_ENDPOINTS = `csp="${ENDPOINT}"`;

export const NGINX_PATH = "apps/elitea-web/nginx/security-headers.conf";
export const ADMIN_PATH = "services/elitea-main/internal/api/adminui/handler.go";
export const SIGN_IN_PATH = "services/elitea-main/internal/api/browserauth/page.go";
export const SIGN_IN_DIR = "services/elitea-main/internal/api/browserauth";
export const MICROSOFT_DIR = "services/elitea-main/internal/api/v2/microsoftlogin";
export const MICROSOFT_PATH = `${MICROSOFT_DIR}/page.go`;
export const SAML_HOP_DIR = "services/elitea-main/internal/api/v2/auth";
export const SAML_HOP_PATH = `${SAML_HOP_DIR}/saml_hop.go`;
export const DESKTOP_PATH = "apps/elitea-desktop/src-tauri/tauri.conf.json";

/** The web policy before the report endpoint, the script hash as a placeholder. */
export const BASE_WEB_POLICY =
  "default-src 'self'; script-src 'self' 'sha256-HASH'; style-src 'self' 'unsafe-inline'; " +
  "img-src 'self' data: blob: https:; font-src 'self' data:; connect-src 'self'; media-src 'self' blob: data:; " +
  "worker-src 'self'; frame-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'";

/** The policy's directives, trimmed, in order. */
export function directives(policy) {
  return policy
    .split(";")
    .map((part) => part.trim().replace(/\s+/g, " "))
    .filter((part) => part !== "");
}

/** The directives of `policy` that name a report endpoint (`report-uri`, `report-to`). */
export function reportDirectives(policy) {
  return directives(policy).filter((part) => /^report-(uri|to)\b/i.test(part));
}

/** The problems of one served policy: both report directives, exactly. */
export function checkServedPolicy(name, policy) {
  const got = reportDirectives(policy);
  const problems = [];
  for (const want of REPORT_DIRECTIVES) {
    if (!got.includes(want)) problems.push(`${name}: the policy lacks \`${want}\``);
  }
  for (const extra of got.filter((part) => !REPORT_DIRECTIVES.includes(part))) {
    problems.push(`${name}: the policy names another report target \`${extra}\``);
  }
  return problems;
}

/** The web application's nginx snippet: the policy, its header, and nothing else changed. */
export function checkNginx(conf) {
  const problems = [];
  const policies = [...conf.matchAll(/^\s*add_header\s+Content-Security-Policy\s+"([^"]*)"\s+always;/gm)];
  if (policies.length !== 1) {
    return [`${NGINX_PATH}: want one \`add_header Content-Security-Policy "..." always;\` line, found ${policies.length}`];
  }
  const policy = policies[0][1];
  problems.push(...checkServedPolicy(NGINX_PATH, policy));
  const rest = directives(policy)
    .filter((part) => !REPORT_DIRECTIVES.includes(part))
    .join("; ")
    .replace(/'sha256-[A-Za-z0-9+/=]+'/g, "'sha256-HASH'");
  if (rest !== BASE_WEB_POLICY) {
    problems.push(
      `${NGINX_PATH}: with the report endpoint removed the policy is not the one this guard holds; ` +
        `a change to another directive is out of this check's scope, update BASE_WEB_POLICY with it\n` +
        `  got:  ${rest}\n  want: ${BASE_WEB_POLICY}`,
    );
  }
  const headers = [...conf.matchAll(/^\s*add_header\s+Reporting-Endpoints\s+(?:'([^']*)'|"((?:[^"\\]|\\.)*)")\s+always;/gm)];
  const values = headers.map((match) => match[1] ?? match[2].replace(/\\"/g, '"'));
  if (values.length !== 1 || values[0] !== REPORTING_ENDPOINTS) {
    problems.push(`${NGINX_PATH}: want one \`add_header Reporting-Endpoints '${REPORTING_ENDPOINTS}' always;\` line, found ${JSON.stringify(values)}`);
  }
  return problems;
}

/** The Go string constant `name` (a "..." or `...` literal), or undefined. */
export function goConstant(source, name) {
  const match = new RegExp(`\\b${name}\\s*=\\s*(?:"((?:[^"\\\\]|\\\\.)*)"|\`([^\`]*)\`)`).exec(source);
  if (match === null) return undefined;
  return match[2] ?? match[1].replace(/\\"/g, '"');
}

/** The body of the Go function `name`, from its signature to the next top-level `}`. */
export function goFunction(source, name) {
  const start = source.search(new RegExp(`^func ${name}\\(`, "m"));
  if (start < 0) return undefined;
  const end = source.indexOf("\n}\n", start);
  return source.slice(start, end < 0 ? undefined : end + 2);
}

function checkGoPair(file, source, directivesName, endpointsName) {
  const problems = [];
  const pair = goConstant(source, directivesName);
  if (pair === undefined) problems.push(`${file}: no constant \`${directivesName}\``);
  else problems.push(...checkServedPolicy(`${file} (${directivesName})`, pair));
  const endpoints = goConstant(source, endpointsName);
  if (endpoints !== REPORTING_ENDPOINTS) {
    problems.push(`${file}: \`${endpointsName}\` is ${JSON.stringify(endpoints)}, want ${JSON.stringify(REPORTING_ENDPOINTS)}`);
  }
  return problems;
}

/** The admin console's handler: the pair, listed in the builder, and the header set. */
export function checkAdmin(source) {
  const problems = checkGoPair(ADMIN_PATH, source, "cspReportDirectives", "cspReportingEndpoints");
  const builder = goFunction(source, "spaContentSecurityPolicy");
  if (builder === undefined) problems.push(`${ADMIN_PATH}: no func spaContentSecurityPolicy`);
  else if (!/^\s*cspReportDirectives,\s*$/m.test(builder)) problems.push(`${ADMIN_PATH}: spaContentSecurityPolicy does not list cspReportDirectives`);
  if (!/Header\(\)\.Set\("Reporting-Endpoints",\s*cspReportingEndpoints\)/.test(source)) {
    problems.push(`${ADMIN_PATH}: the handler does not set Reporting-Endpoints to cspReportingEndpoints`);
  }
  return problems;
}

const SETS_POLICY = /"Content-Security-Policy"/g;

/** The lines of `files` ([path, text]) that name the policy header, outside `allowed` (one function's text). */
function strayPolicySetters(files, allowed) {
  const problems = [];
  for (const [file, text] of files) {
    const rest = allowed !== undefined && text.includes(allowed) ? text.replace(allowed, "") : text;
    for (const line of rest.split("\n")) {
      if (SETS_POLICY.test(line) && !/^\s*\/\//.test(line)) problems.push(`${file}: \`${line.trim()}\``);
      SETS_POLICY.lastIndex = 0;
    }
  }
  return problems;
}

/** The browserauth package: the pair, appended by its only setter of the policy, with the header. */
export function checkSignIn(source, packageFiles) {
  const problems = checkGoPair(SIGN_IN_PATH, source, "authPageReportDirectives", "authPageReportingEndpoints");
  const setter = goFunction(source, "setAuthPagePolicy");
  if (
    setter === undefined ||
    !setter.includes('Set("Content-Security-Policy", policy+"; "+authPageReportDirectives)') ||
    !setter.includes('Set("Reporting-Endpoints", authPageReportingEndpoints)')
  ) {
    problems.push(`${SIGN_IN_PATH}: setAuthPagePolicy must set Content-Security-Policy with authPageReportDirectives appended, and Reporting-Endpoints`);
  }
  for (const stray of strayPolicySetters(packageFiles, setter)) {
    problems.push(`${stray}: sets Content-Security-Policy itself; use setAuthPagePolicy so the report endpoint and its header go with it`);
  }
  return problems;
}

/** The Microsoft sign-in window: the pair, appended where `writePage` sets the policy, with the header. */
export function checkMicrosoft(source, packageFiles) {
  const problems = checkGoPair(MICROSOFT_PATH, source, "reportDirectives", "reportingEndpoints");
  const writer = goFunction(source, "writePage");
  if (
    writer === undefined ||
    !writer.includes('Set("Content-Security-Policy", csp+"; "+reportDirectives)') ||
    !writer.includes('Set("Reporting-Endpoints", reportingEndpoints)')
  ) {
    problems.push(`${MICROSOFT_PATH}: writePage must set Content-Security-Policy with reportDirectives appended, and Reporting-Endpoints`);
  }
  for (const stray of strayPolicySetters(packageFiles, writer)) {
    problems.push(`${stray}: sets Content-Security-Policy outside writePage`);
  }
  return problems;
}

/** The SAML sign-in's hop page: the pair, appended where `writeSameSiteHop` sets the policy, with the header. */
export function checkSamlHop(source, packageFiles) {
  const problems = checkGoPair(SAML_HOP_PATH, source, "samlHopReportDirectives", "samlHopReportingEndpoints");
  const writer = goFunction(source, "writeSameSiteHop");
  if (
    writer === undefined ||
    !writer.includes('Set("Content-Security-Policy", samlHopPolicy()+"; "+samlHopReportDirectives)') ||
    !writer.includes('Set("Reporting-Endpoints", samlHopReportingEndpoints)')
  ) {
    problems.push(`${SAML_HOP_PATH}: writeSameSiteHop must set Content-Security-Policy with samlHopReportDirectives appended, and Reporting-Endpoints`);
  }
  for (const stray of strayPolicySetters(packageFiles, writer)) {
    problems.push(`${stray}: sets Content-Security-Policy outside writeSameSiteHop`);
  }
  return problems;
}

/** The desktop webview's policy names no report endpoint. */
export function checkDesktop(config) {
  const csp = config?.app?.security?.csp;
  if (csp === undefined || csp === null) return [`${DESKTOP_PATH}: no app.security.csp`];
  const policy = typeof csp === "string" ? csp : Object.entries(csp).map(([name, value]) => `${name} ${value}`).join("; ");
  const named = reportDirectives(policy);
  return named.length === 0
    ? []
    : [`${DESKTOP_PATH}: the desktop webview's policy names a report endpoint (${named.join(", ")}); its policy sends none`];
}

function read(root, relative) {
  return fs.readFileSync(path.join(root, relative), "utf8").replace(/\r\n/g, "\n");
}

/** Every problem in the tree at `root`. */
function goFiles(root, dir) {
  return fs
    .readdirSync(path.join(root, dir))
    .filter((name) => name.endsWith(".go") && !name.endsWith("_test.go"))
    .map((name) => [`${dir}/${name}`, read(root, `${dir}/${name}`)]);
}

export function checkTree(root = REPOSITORY_ROOT) {
  return [
    ...checkNginx(read(root, NGINX_PATH)),
    ...checkAdmin(read(root, ADMIN_PATH)),
    ...checkSignIn(read(root, SIGN_IN_PATH), goFiles(root, SIGN_IN_DIR)),
    ...checkMicrosoft(read(root, MICROSOFT_PATH), goFiles(root, MICROSOFT_DIR)),
    ...checkSamlHop(read(root, SAML_HOP_PATH), goFiles(root, SAML_HOP_DIR)),
    ...checkDesktop(JSON.parse(read(root, DESKTOP_PATH))),
  ];
}

if (process.argv[1] && path.resolve(process.argv[1]) === SELF) {
  const problems = checkTree();
  if (problems.length > 0) {
    for (const problem of problems) console.error(`::error::${problem}`);
    process.exit(1);
  }
  console.log("check-csp-report-endpoint: the web, admin console, sign-in, Microsoft sign-in and SAML hop policies name the report endpoint; the desktop policy names none");
}

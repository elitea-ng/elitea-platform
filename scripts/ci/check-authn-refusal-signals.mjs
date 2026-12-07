// Every authentication refusal raises its security signal (ADR-0058 section 3
// "Detection points", story E2.5, issue 2364).
//
// The list of authentication planes is a list a person must remember. This
// guard reads the Go sources of services/elitea-main, services/elitea-llm-gateway
// and services/elitea-subapp-host and finds every writer of an authentication
// refusal:
//
//   - HTTP 401: http.StatusUnauthorized anywhere but a comparison or a case,
//     or the literal 401 passed as a call argument;
//   - gRPC Unauthenticated: codes.Unauthenticated anywhere but a comparison
//     or a case;
//   - the runtime planes' in-band code: an identifier that names
//     AUTHENTICATION_FAILED, anywhere but a comparison or a case;
//   - the gateway edge identity refusal, which answers 403, not 401: a call
//     of writeIdentityRefusal or the literal "invalid identity signature".
//
// A writer passes when
//
//   1. its enclosing top-level function calls a signal entry point
//      (SIGNAL_CALLS), or calls a function of the same package that does,
//      followed through the package (Main's authentication middleware writes
//      every refusal through two layers before the signal), or the writer
//      calls a refusal callback parameter and every caller of its function
//      raises a signal; or
//   2. it is a no-principal guard: the if that holds it tests a principal
//      read from the request context (PRINCIPAL_READS), so the request already
//      passed the authentication middleware, which raised the signal of any
//      refusal. The guards are counted per file in the exemption file
//      (noPrincipalGuards), so a new guard is a reviewed change of a count; or
//   3. the exemption file names its file and function with a reason from the
//      closed set (REASONS) and a note; a tracked_gap entry also names the
//      open issue that adds the signal.
//
// A function on the exemption file's helpers list builds a refusal for its
// callers (a status mapping that a signalling caller writes): its own writers
// are not checked, and every call of it is checked as a writer instead. A
// helper that signals on some calls only names them with signalledWhen, a
// pattern over the call's text.
//
// An exemption or a helper that names a function the file no longer has, an
// exemption that covers no failing writer, and a guard count that differs
// from the tree fail the run, so the list cannot rot.
//
// Tests, generated code (*.pb.go, gen/), testdata and test-double packages
// (a directory whose name ends in "test", such as spitest) are not read: a
// test double that answers 401 refuses no real caller. The Rust services
// answer to Main, not to a person, and are out of scope.
//
// Usage: node scripts/ci/check-authn-refusal-signals.mjs

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { isEntrypoint } from "./py-compat.mjs";

const SELF = fileURLToPath(import.meta.url);
export const REPO_ROOT = path.resolve(path.dirname(SELF), "..", "..");
export const EXEMPTIONS_FILE = path.join(path.dirname(SELF), "check-authn-refusal-signals.exemptions.json");
export const ROOTS = ["services/elitea-main", "services/elitea-llm-gateway", "services/elitea-subapp-host"];

/** The closed set of exemption reasons (issue 2364). */
export const REASONS = new Set([
  // The request already passed the authentication middleware, which raised
  // the signal of any refusal; the 401 answers a context with no principal.
  "no_principal_guard",
  // The answer asks for a credential (a locked link asking for its
  // password); it refuses nothing.
  "prompt_not_refusal",
  // A precondition the mutual-TLS handshake already enforces.
  "mtls_peer_precondition",
  // A table or function that maps another status to 401 or Unauthenticated
  // (an upstream answer, a status-to-code map); the caller that writes it
  // is checked.
  "upstream_status_mapping",
  // A 401 kept as the contract answer of the earlier runtime on a route that
  // checks no credential; it refuses nobody's authentication.
  "legacy_contract_status",
  // The session probe reports a signed-out or expired browser session and
  // points to sign-in; it guards no resource.
  "session_probe",
  // A real refusal without a signal yet, owned by an open issue: the entry
  // must name it ("issue": <number>), and the entry goes when it lands.
  "tracked_gap",
]);

/**
 * The signal entry points: the request-path emit of Main (accesssignal.Emit,
 * which offers to the E0.6a buffer, and the browser sign-in recorders), the
 * runtime planes' refusal sink (runtimesignal.Emit, E2.4b), the report
 * client of E2.4a (a securitysignalclient.Signal offered to its aggregator,
 * used by the sub-application host, E2.4d) and the gateway publish helper
 * (PublishEdgeRefusal, E2.4c).
 */
export const SIGNAL_CALLS = [
  /\baccesssignal\.Emit\(/,
  /\bruntimesignal\.Emit\(/,
  /\bRecordSignIn(?:Failure|Throttled)\(/,
  /\bsecuritysignalclient\.Signal\{/,
  /\.PublishEdgeRefusal\(/,
  // The refused remote agent assertion sink of E2.7 (#2366).
  /\.RemoteAgentRefused\(/,
];

/**
 * Reads of the request's principal from its context (rule 2): the readers
 * of the authentication middleware's result (internal/auth,
 * internal/identity, platformauth).
 */
export const PRINCIPAL_READS = [
  /\b(?:auth|identity|platformauth)\.(?:UserFromContext|RuntimePrincipalFromContext|CallingApplicationFromContext)\(/,
];

const SKIP_DIRS = new Set(["testdata", "gen", "node_modules", "vendor", "target"]);

/** The Go files of the roots that the scan reads. */
export function goFiles(repoRoot, roots) {
  const out = [];
  const walk = (dir) => {
    let entries;
    try {
      entries = fs.readdirSync(dir, { withFileTypes: true });
    } catch {
      return;
    }
    for (const e of entries) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) {
        if (SKIP_DIRS.has(e.name) || e.name.startsWith(".") || /test$/.test(e.name)) continue;
        walk(p);
      } else if (e.name.endsWith(".go") && !e.name.endsWith("_test.go") && !e.name.endsWith(".pb.go")) {
        out.push(p);
      }
    }
  };
  for (const root of roots) {
    const abs = path.resolve(repoRoot, root);
    if (fs.statSync(abs, { throwIfNoEntry: false })?.isFile()) out.push(abs);
    else walk(abs);
  }
  return out.sort();
}

/**
 * The source with comments blanked and string and rune contents blanked
 * (offsets and newlines kept), and the string literals with their offsets.
 */
export function strip(src) {
  const out = src.split("");
  const strings = [];
  let i = 0;
  const blank = (from, to) => {
    for (let k = from; k < to; k++) if (out[k] !== "\n") out[k] = " ";
  };
  while (i < src.length) {
    const c = src[i];
    if (c === "/" && src[i + 1] === "/") {
      const end = src.indexOf("\n", i);
      const stop = end === -1 ? src.length : end;
      blank(i, stop);
      i = stop;
    } else if (c === "/" && src[i + 1] === "*") {
      const end = src.indexOf("*/", i + 2);
      const stop = end === -1 ? src.length : end + 2;
      blank(i, stop);
      i = stop;
    } else if (c === '"' || c === "'") {
      let j = i + 1;
      while (j < src.length && src[j] !== c && src[j] !== "\n") j += src[j] === "\\" ? 2 : 1;
      if (c === '"') strings.push({ offset: i, value: src.slice(i + 1, j) });
      blank(i + 1, j);
      i = j + 1;
    } else if (c === "`") {
      const end = src.indexOf("`", i + 1);
      const stop = end === -1 ? src.length : end;
      strings.push({ offset: i, value: src.slice(i + 1, stop) });
      blank(i + 1, stop);
      i = stop + 1;
    } else {
      i++;
    }
  }
  return { code: out.join(""), strings };
}

function matchBrace(code, open) {
  let depth = 0;
  for (let k = open; k < code.length; k++) {
    if (code[k] === "{") depth++;
    else if (code[k] === "}" && --depth === 0) return k;
  }
  return code.length - 1;
}

/** The top-level functions of stripped code: name, body start and end offsets. */
export function functions(code) {
  const out = [];
  const re = /^func\s+(?:\(\s*(?:\w+\s+)?\*?\s*(\w+)(?:\[[^\]]*\])?\s*\)\s*)?(\w+)/gm;
  let m;
  while ((m = re.exec(code)) !== null) {
    const name = m[1] ? `${m[1]}.${m[2]}` : m[2];
    let k = re.lastIndex;
    let paren = 0;
    let open = -1;
    for (; k < code.length; k++) {
      const ch = code[k];
      if (ch === "(" || ch === "[") paren++;
      else if (ch === ")" || ch === "]") paren--;
      else if (ch === "{" && paren === 0) {
        if (/(?:struct|interface)\s*$/.test(code.slice(Math.max(0, k - 12), k))) {
          k = matchBrace(code, k);
          continue;
        }
        open = k;
        break;
      } else if (ch === "\n" && paren === 0 && /^\s*$/.test(code.slice(k + 1, code.indexOf("\n", k + 1)))) {
        break; // a declaration without a body
      }
    }
    if (open === -1) continue;
    const close = matchBrace(code, open);
    out.push({ name, simple: m[2], method: Boolean(m[1]), start: m.index, open, close });
    re.lastIndex = close;
  }
  return out;
}

function closeParen(code, open) {
  let depth = 0;
  for (let k = open; k < code.length; k++) {
    if (code[k] === "(") depth++;
    else if (code[k] === ")" && --depth === 0) return k;
  }
  return code.length - 1;
}

function lineOf(code, offset) {
  let n = 1;
  for (let k = 0; k < offset; k++) if (code[k] === "\n") n++;
  return n;
}

function lineText(code, offset) {
  const from = code.lastIndexOf("\n", offset - 1) + 1;
  const to = code.indexOf("\n", offset);
  return code.slice(from, to === -1 ? code.length : to);
}

/** Is the occurrence at [at, at+len) a comparison or a case label? */
export function isComparison(code, at, len) {
  const before = code.slice(Math.max(0, at - 40), at).replace(/\s+$/, "");
  const after = code.slice(at + len, at + len + 40).replace(/^\s+/, "");
  if (/(?:==|!=)$/.test(before) || /^(?:==|!=)/.test(after)) return true;
  if (/^\s*case\b/.test(lineText(code, at))) return true;
  return false;
}

const KIND_PATTERNS = [
  { kind: "http_401", re: /\bhttp\.StatusUnauthorized\b/g },
  { kind: "http_401", re: /[(,]\s*(401)\s*[,)]/g, group: 1 },
  { kind: "grpc_unauthenticated", re: /\bcodes\.Unauthenticated\b/g },
  { kind: "inband_authentication_failed", re: /\b\w*AUTHENTICATION_FAILED\b/g },
  { kind: "gateway_identity", re: /(?<![.\w])writeIdentityRefusal\(/g, call: true },
];

const GATEWAY_IDENTITY_TEXT = "invalid identity signature";

/** The writer sites of one file: kind, offset, line. */
export function writerSites(code, strings) {
  const sites = [];
  for (const p of KIND_PATTERNS) {
    p.re.lastIndex = 0;
    let m;
    while ((m = p.re.exec(code)) !== null) {
      const at = p.group ? m.index + m[0].indexOf(m[p.group]) : m.index;
      const len = p.group ? m[p.group].length : m[0].length;
      if (p.call && /^func\s/.test(lineText(code, at).trim())) continue;
      if (!p.call && isComparison(code, at, len)) continue;
      sites.push({ kind: p.kind, offset: at, line: lineOf(code, at) });
    }
  }
  for (const s of strings) {
    if (s.value === GATEWAY_IDENTITY_TEXT) sites.push({ kind: "gateway_identity", offset: s.offset, line: lineOf(code, s.offset) });
  }
  return sites.sort((a, b) => a.offset - b.offset);
}


/** The if header whose block holds offset, or "" when none does. */
export function enclosingIfHeader(code, from, offset) {
  let depth = 0;
  for (let k = offset; k > from; k--) {
    const ch = code[k];
    if (ch === "}") depth++;
    else if (ch === "{") {
      if (depth > 0) {
        depth--;
        continue;
      }
      const lineStart = code.lastIndexOf("\n", k - 1) + 1;
      // A header may wrap: walk back over continuation lines.
      let start = lineStart;
      while (start > from) {
        const prevEnd = start - 1;
        const prevStart = code.lastIndexOf("\n", prevEnd - 1) + 1;
        const prev = code.slice(prevStart, prevEnd).trim();
        if (/(?:&&|\|\||[(,])$/.test(prev)) start = prevStart;
        else break;
      }
      const header = code.slice(start, k).trim();
      if (/^(?:\}\s*else\s+)?if\b/.test(header)) return { header, start };
      // A composite literal ({...} after a type) is inside the block: go on
      // outwards. Any other block (for, switch, select, func, a bare block)
      // ends the search.
      if (/[\w\]})]\s*$/.test(code.slice(lineStart, k)) && !/^(?:\}\s*else\b|for\b|switch\b|select\b|func\b|go\s+func\b|defer\s+func\b|else\b)/.test(header) && !/\bfunc\b[^{]*\)\s*[\w.*\[\]]*\s*$/.test(header)) {
        continue;
      }
      return { header: "", start };
    }
  }
  return { header: "", start: from };
}

const IDENT = /\b[A-Za-z_]\w*\b/g;

/**
 * Rule 2: the writer is guarded by a failed principal read. The if that
 * holds it reads the principal in its header, or tests a variable that holds
 * the principal or a value read from it (assigned from a principal read, from
 * a field or method of such a variable, such as principal.OwningUserID(), or
 * from a call of a function of the same package that reads the principal:
 * followed one level). A value computed with the principal as an argument
 * (a verification result) is not a principal read.
 */
export function isNoPrincipalGuard(code, fn, offset, readsPrincipal = (text) => PRINCIPAL_READS.some((re) => re.test(text))) {
  const { header, start } = enclosingIfHeader(code, fn.open, offset);
  if (!header) return false;
  if (readsPrincipal(header)) return true;
  const ids = new Set(header.replace(/^(?:\}\s*else\s+)?if\b/, "").match(IDENT) ?? []);
  const tainted = new Set();
  for (const l of code.slice(fn.open + 1, start).split("\n")) {
    const m = /^\s*([\w\s,.]+?)\s*(?::=|(?<![=!<>])=(?!=))\s*(.+)$/.exec(l);
    if (!m) continue;
    const rhs = m[2];
    const head = /^(?:[\w.]+\(\s*)*&?([A-Za-z_]\w*)/.exec(rhs.trim());
    if (readsPrincipal(rhs) || (head && tainted.has(head[1]))) {
      for (const id of m[1].match(IDENT) ?? []) if (id !== "_") tainted.add(id);
    }
  }
  return [...ids].some((id) => tainted.has(id));
}

function serviceOf(rel) {
  return rel.split("/").slice(0, 2).join("/");
}

function pkgKey(rel) {
  return path.posix.dirname(rel);
}

/** The pattern of a call of fn (a method by its selector, a function by name). */
function callPattern(simple, method, flags = "") {
  return method ? new RegExp(`\\.${simple}\\(`, flags) : new RegExp(`(?<![.\\w])${simple}\\(`, flags);
}

/**
 * The functions of one package that raise a signal: a body that calls a
 * signal entry point, or calls a function of the package that does. The
 * walk follows calls through the package (a fixed point), not one level:
 * Main's authentication middleware writes every refusal through two layers
 * (writeCredentialRefusal, then the refusal log writer that signals), and
 * the runtime servers through a refused helper.
 */
function signallingFunctions(pkg, isHelper = () => false) {
  // A helper never makes its callers signal: its calls are checked as
  // writers themselves (signalledWhen).
  const all = [];
  for (const g of pkg) for (const fn of g.fns) if (!isHelper(g, fn)) all.push({ fn, body: g.code.slice(fn.open, fn.close) });
  const on = new Set(all.filter((x) => SIGNAL_CALLS.some((re) => re.test(x.body))).map((x) => x.fn));
  for (let changed = true; changed; ) {
    changed = false;
    for (const x of all) {
      if (on.has(x.fn)) continue;
      for (const callee of on) {
        if (callee !== x.fn && callPattern(callee.simple, callee.method).test(x.body)) {
          on.add(x.fn);
          changed = true;
          break;
        }
      }
    }
  }
  return on;
}

/**
 * A writer that calls a function-typed parameter of its function (a refusal
 * callback such as nativeauth's fail) is covered when the function has
 * callers in its package and every one of them raises a signal: the
 * callback is the caller's signalling closure.
 */
function writesThroughSignallingParameter(code, fn, offset, pkg) {
  const signature = code.slice(fn.start, fn.open);
  const params = new Set();
  for (const m of signature.matchAll(/\b([A-Za-z_]\w*)\s+func\s*\(/g)) params.add(m[1]);
  if (params.size === 0) return false;
  const lineStart = code.lastIndexOf("\n", offset - 1) + 1;
  const call = /^\s*([A-Za-z_]\w*)\(/.exec(code.slice(lineStart, offset + 1));
  if (!call || !params.has(call[1])) return false;
  const re = callPattern(fn.simple, fn.method);
  const callers = [];
  for (const g of pkg.files) {
    for (const other of g.fns) {
      if (other !== fn && re.test(g.code.slice(other.open, other.close))) callers.push(other);
    }
  }
  return callers.length > 0 && callers.every((c) => pkg.signalling.has(c));
}

/**
 * Scans the files and checks them against an exemptions document. Returns
 * { errors, sites }: errors is empty when every writer is covered.
 */
export function scan(files, exemptions, repoRoot = REPO_ROOT) {
  const errors = [];
  const doc = exemptions ?? {};
  const entries = Array.isArray(doc.exemptions) ? doc.exemptions : [];
  const helpers = Array.isArray(doc.helpers) ? doc.helpers : [];
  const guards = doc.noPrincipalGuards && typeof doc.noPrincipalGuards === "object" ? doc.noPrincipalGuards : {};

  const parsed = files.map((abs) => {
    const rel = path.relative(repoRoot, abs).split(path.sep).join("/");
    const { code, strings } = strip(fs.readFileSync(abs, "utf8"));
    return { rel, code, strings, fns: functions(code) };
  });
  const byPkg = new Map();
  for (const f of parsed) {
    const k = pkgKey(f.rel);
    if (!byPkg.has(k)) byPkg.set(k, { files: [], signalling: null, readsPrincipal: null });
    byPkg.get(k).files.push(f);
  }
  const helperSet = new Set();
  for (const h of helpers) {
    const label = `${h?.file} ${h?.function}`;
    const f = parsed.find((p) => p.rel === h?.file);
    if (!f || !f.fns.some((fn) => fn.name === h.function)) {
      errors.push(`exemptions: helper ${label} names a function that does not exist; remove the entry`);
    }
    if (typeof h?.note !== "string" || h.note.trim() === "") errors.push(`exemptions: helper ${label} has no note`);
    if (h?.signalledWhen !== undefined && typeof h.signalledWhen !== "string") errors.push(`exemptions: helper ${label} has a signalledWhen that is not a pattern`);
    helperSet.add(`${h?.file}#${h?.function}`);
  }

  const direct = (text) => PRINCIPAL_READS.some((re) => re.test(text));
  for (const pkg of byPkg.values()) {
    pkg.signalling = signallingFunctions(pkg.files, (g, fn) => helperSet.has(`${g.rel}#${fn.name}`));
    // A principal read, or a call of an unexported function of the package
    // that reads the principal and raises no signal (an accessor such as
    // h.caller(r); followed one level). Exported functions are handlers,
    // not accessors, and their selectors are too common to match by name.
    const readers = [];
    for (const g of pkg.files) {
      for (const fn of g.fns) {
        if (/^[A-Z]/.test(fn.simple) || pkg.signalling.has(fn)) continue;
        if (direct(g.code.slice(fn.open, fn.close))) readers.push(callPattern(fn.simple, fn.method));
      }
    }
    pkg.readsPrincipal = (text) => direct(text) || readers.some((re) => re.test(text));
  }

  const sites = [];
  for (const f of parsed) {
    const pkg = byPkg.get(pkgKey(f.rel));
    const raw = writerSites(f.code, f.strings);
    // A call of a helper is a writer: in its own package by name, elsewhere
    // in its service (an exported function) through any package qualifier.
    for (const h of helpers) {
      if (typeof h?.function !== "string" || typeof h?.file !== "string") continue;
      const simple = h.function.split(".").pop();
      const method = h.function.includes(".");
      let re;
      if (pkgKey(h.file) === pkgKey(f.rel)) re = callPattern(simple, method, "g");
      else if (!method && /^[A-Z]/.test(simple) && serviceOf(h.file) === serviceOf(f.rel)) re = new RegExp(`\\b[A-Za-z_]\\w*\\.${simple}\\(`, "g");
      else continue;
      // signalledWhen: a call whose text matches signals inside the helper
      // (the sealed break-glass refusal records its audit row only when
      // its audited argument is true).
      const when = typeof h.signalledWhen === "string" ? new RegExp(h.signalledWhen) : null;
      let m;
      while ((m = re.exec(f.code)) !== null) {
        if (/^func\s/.test(lineText(f.code, m.index).trim())) continue;
        const call = f.code.slice(m.index, closeParen(f.code, m.index + m[0].length - 1) + 1);
        raw.push({ kind: `helper ${h.function}`, offset: m.index, line: lineOf(f.code, m.index), signalled: Boolean(when?.test(call)) });
      }
    }
    raw.sort((a, b) => a.offset - b.offset);
    for (const s of raw) {
      const fn = f.fns.find((x) => s.offset > x.open && s.offset < x.close) ?? null;
      if (fn && helperSet.has(`${f.rel}#${fn.name}`)) continue;
      const site = { file: f.rel, line: s.line, kind: s.kind, function: fn ? fn.name : "(top level)", status: "uncovered" };
      if (s.signalled) site.status = "signal";
      else if (fn && pkg.signalling.has(fn)) site.status = "signal";
      else if (fn && writesThroughSignallingParameter(f.code, fn, s.offset, pkg)) site.status = "signal";
      else if (fn && isNoPrincipalGuard(f.code, fn, s.offset, pkg.readsPrincipal)) site.status = "guard";
      sites.push(site);
    }
  }

  // Exemptions.
  const seen = new Set();
  for (const e of entries) {
    const label = `${e?.file} ${e?.function}`;
    if (typeof e?.file !== "string" || typeof e?.function !== "string") {
      errors.push(`exemptions: an entry has no file or function: ${JSON.stringify(e)}`);
      continue;
    }
    if (seen.has(label)) errors.push(`exemptions: ${label} is listed twice`);
    seen.add(label);
    if (!REASONS.has(e.reason)) errors.push(`exemptions: ${label} has reason ${JSON.stringify(e.reason)}, not one of ${[...REASONS].join(", ")}`);
    if (typeof e.note !== "string" || e.note.trim() === "") errors.push(`exemptions: ${label} has no note saying why it is reviewed`);
    if (e.reason === "tracked_gap" && !(Number.isInteger(e.issue) && e.issue > 0)) {
      errors.push(`exemptions: ${label} is a tracked_gap without "issue": the number of the open issue that adds its signal`);
    }
    const f = parsed.find((p) => p.rel === e.file);
    if (!f || !(e.function === "(top level)" || f.fns.some((fn) => fn.name === e.function))) {
      errors.push(`exemptions: ${label} names a function that no longer exists; remove the entry`);
      continue;
    }
    const covered = sites.filter((s) => s.file === e.file && s.function === e.function && s.status === "uncovered");
    if (covered.length === 0) {
      errors.push(`exemptions: ${label} covers no unsignalled writer (it signals now, or the writer is gone); remove the entry`);
    }
    for (const s of covered) s.status = `exempt:${e.reason}`;
  }

  // Guard counts.
  const counted = {};
  for (const s of sites) if (s.status === "guard") counted[s.file] = (counted[s.file] ?? 0) + 1;
  for (const file of new Set([...Object.keys(counted), ...Object.keys(guards)])) {
    const want = guards[file] ?? 0;
    const got = counted[file] ?? 0;
    if (want !== got) {
      errors.push(
        `${file}: ${got} no-principal guard(s) found, the exemption file counts ${want}; ` +
          "a 401 after a failed principal read is exempt only by a reviewed count (noPrincipalGuards)",
      );
    }
  }

  for (const s of sites) {
    if (s.status !== "uncovered") continue;
    errors.push(
      `${s.file}:${s.line}: ${s.kind} writer in ${s.function} raises no security signal: call a signal entry point ` +
        "(SIGNAL_CALLS in scripts/ci/check-authn-refusal-signals.mjs) or add a reviewed exemption",
    );
  }
  return { errors, sites };
}

export function main(argv = process.argv.slice(2), log = console.log) {
  const exemptions = JSON.parse(fs.readFileSync(EXEMPTIONS_FILE, "utf8"));
  const { errors, sites } = scan(goFiles(REPO_ROOT, ROOTS), exemptions);
  if (argv.includes("--list")) for (const s of sites) log(`${s.status}\t${s.file}:${s.line}\t${s.function}\t${s.kind}`);
  for (const e of errors) log(`::error::${e}`);
  if (errors.length === 0) {
    const n = (st) => sites.filter((s) => s.status === st || s.status.startsWith(`${st}:`)).length;
    log(`authentication refusal signals: ${sites.length} writer(s): ${n("signal")} signal, ${n("guard")} no-principal guard(s), ${n("exempt")} exempt`);
  }
  return errors.length === 0 ? 0 : 1;
}

if (isEntrypoint(import.meta.url)) {
  process.exitCode = main();
}

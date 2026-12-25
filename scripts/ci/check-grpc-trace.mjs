#!/usr/bin/env node
// Every internal Go gRPC server and client carries trace context (ADR-0058
// section 11, issue 2439).
//
// libs/go/observability/grpctrace owns the one server option and the one
// client option: W3C traceparent and tracestate between the platform's own
// services, never baggage, a span per call with a bounded name. This check
// reads every non-test Go file of every module go.work names and fails when
// a `grpc.NewServer(` has no `grpctrace.ServerOption(` in the same function,
// or a `grpc.NewClient(` (or the deprecated `grpc.Dial(` and
// `grpc.DialContext(`) has no `grpctrace.ClientOption(` in the same
// function. Comments do not count.
//
// Test helpers that are compiled into a non-test file are listed in
// ALLOWLIST with the reason; an entry whose file no longer constructs a
// server or client fails too, so the list cannot go stale.
//
// The LLM gateway is outside go.work (GOWORK=off), so it is named in
// OUTSIDE_WORK and read too, when the directory exists: its listener adopted
// the option with E8.4 (issue 2437).
//
//   node scripts/ci/check-grpc-trace.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

// Modules outside go.work that are read as well (when they exist).
export const OUTSIDE_WORK = ['services/elitea-llm-gateway'];

export const ALLOWLIST = new Map([
  ['services/elitea-main/internal/llmproxy/llmproxytest/server.go', 'test gateway the llmproxy tests start'],
  ['services/elitea-main/internal/providerhost/proxy/providertest/providertest.go', 'test provider host the proxy tests start'],
  ['services/elitea-subapp-host/internal/engine/enginetest/enginetest.go', 'test engine the engine client tests start'],
  ['services/elitea-subapp-host/internal/spi/spitest/spitest.go', 'test client of the platform listener'],
  ['services/elitea-main/cmd/elitea-grpc-health/main.go', 'the container health probe: one grpc.health.v1 call, never in a trace'],
]);

// calls answers the constructions to look for, for the name the file
// imports google.golang.org/grpc under (`grpc` unless it is aliased).
export function calls(alias = 'grpc') {
  const q = alias.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return [
    { re: new RegExp(`\\b${q}\\.NewServer\\(`, 'g'), option: 'grpctrace.ServerOption(', kind: 'server' },
    { re: new RegExp(`\\b${q}\\.(?:NewClient|Dial|DialContext)\\(`, 'g'), option: 'grpctrace.ClientOption(', kind: 'client' },
  ];
}

// grpcAlias answers the name text imports google.golang.org/grpc under
// (`.` or `_` as written), or null when it does not import it. A blank
// import builds nothing; a dot import that builds a server or client is
// refused by problemsIn, since its calls carry no qualifier to read.
//
// The white space is that of one line: `\s` also takes line breaks, and over the
// long blank runs that blankComments leaves, the search was quadratic.
export function grpcAlias(code) {
  const m = /^[ \t]*(?:import[ \t]+)?([A-Za-z_][A-Za-z0-9_]*|\.|_)?[ \t]*"google\.golang\.org\/grpc"[ \t\r]*$/m.exec(code);
  if (m === null) return null;
  return m[1] ?? 'grpc';
}

// blankComments replaces every Go comment with spaces, keeping offsets and
// newlines, and leaves string and rune literals alone.
export function blankComments(text) {
  let out = '';
  let i = 0;
  while (i < text.length) {
    const c = text[i];
    if (c === '/' && text[i + 1] === '/') {
      while (i < text.length && text[i] !== '\n') {
        out += ' ';
        i++;
      }
    } else if (c === '/' && text[i + 1] === '*') {
      const end = text.indexOf('*/', i + 2);
      const stop = end < 0 ? text.length : end + 2;
      out += text.slice(i, stop).replace(/[^\n]/g, ' ');
      i = stop;
    } else if (c === '"' || c === "'" || c === '`') {
      let j = i + 1;
      while (j < text.length && text[j] !== c) {
        if (c !== '`' && text[j] === '\\') j++;
        j++;
      }
      out += text.slice(i, j + 1);
      i = j + 1;
    } else {
      out += c;
      i++;
    }
  }
  return out;
}

// enclosingFunction answers the [start, end) of the top-level declaration
// holding offset: from the last line starting with `func ` (or `var `) at or
// before it to the next line that is a lone `}` or `)` at column 0.
export function enclosingFunction(text, offset) {
  const before = text.slice(0, offset);
  const starts = [...before.matchAll(/^(?:func|var) /gm)];
  const start = starts.length > 0 ? starts[starts.length - 1].index : 0;
  const rest = text.slice(offset);
  const close = /^[})]\s*$/m.exec(rest);
  const end = close === null ? text.length : offset + close.index + 1;
  return [start, end];
}

// mentionsGrpc says that text can import google.golang.org/grpc at all. Most files
// cannot, and need no reading of their comments.
function mentionsGrpc(text) {
  return text.includes('"google.golang.org/grpc"');
}

// problemsIn answers one line per construction in text without its option.
// Within one function there must be at least as many options as
// constructions, so two servers built side by side each need their own.
export function problemsIn(file, text) {
  if (!mentionsGrpc(text)) return [];
  const code = blankComments(text);
  const alias = grpcAlias(code);
  if (alias === null) return [];
  if (alias === '.' || alias === '_') {
    return alias === '.' && /\b(?:NewServer|NewClient|Dial|DialContext)\(/.test(code)
      ? [`${file}: google.golang.org/grpc is dot-imported; import it by name so the trace check can read it`]
      : [];
  }
  const out = [];
  for (const { re, option, kind } of calls(alias)) {
    const byFunction = new Map();
    for (const m of code.matchAll(re)) {
      const [start, end] = enclosingFunction(code, m.index);
      const key = `${start}:${end}`;
      if (!byFunction.has(key)) byFunction.set(key, { start, end, at: [] });
      byFunction.get(key).at.push(m.index);
    }
    for (const { start, end, at } of byFunction.values()) {
      const options = code.slice(start, end).split(option).length - 1;
      if (options >= at.length) continue;
      for (const index of at.slice(options)) {
        const line = code.slice(0, index).split('\n').length;
        out.push(`${file}:${line}: a gRPC ${kind} is built without ${option}) (libs/go/observability/grpctrace)`);
      }
    }
  }
  return out;
}

// constructs reports whether text builds a gRPC server or client at all.
export function constructs(text) {
  if (!mentionsGrpc(text)) return false;
  const code = blankComments(text);
  const alias = grpcAlias(code);
  return alias !== null && calls(alias).some(({ re }) => new RegExp(re.source).test(code));
}

// workModules reads the `use` directives of go.work, line by line: a `use (`
// block runs to the line that is a lone `)`, so a comment holding `)` cannot
// end it early. A go.work that names no module is an error.
export function workModules(goWork) {
  const out = [];
  let inBlock = false;
  for (const raw of goWork.split('\n')) {
    const line = raw.replace(/\/\/.*$/, '').trim();
    if (inBlock) {
      if (line === ')') inBlock = false;
      else if (line !== '') out.push(line.replace(/^\.\//, ''));
      continue;
    }
    if (/^use\s*\($/.test(line)) inBlock = true;
    else {
      const single = /^use\s+(\S+)$/.exec(line);
      if (single !== null) out.push(single[1].replace(/^\.\//, ''));
    }
  }
  if (out.length === 0) throw new Error('go.work names no module');
  return out;
}

// goFiles lists the non-test Go files under dir, skipping testdata, vendor,
// node_modules and any nested module (a directory with its own go.mod).
export function goFiles(repo, dir) {
  const out = [];
  const walk = (rel, top) => {
    const abs = path.join(repo, rel);
    const entries = fs.readdirSync(abs, { withFileTypes: true });
    if (!top && entries.some((e) => e.isFile() && e.name === 'go.mod')) return;
    for (const e of entries) {
      const child = path.posix.join(rel, e.name);
      if (e.isDirectory()) {
        if (['testdata', 'vendor', 'node_modules'].includes(e.name) || e.name.startsWith('.')) continue;
        walk(child, false);
      } else if (e.name.endsWith('.go') && !e.name.endsWith('_test.go')) {
        out.push(child);
      }
    }
  };
  walk(dir, true);
  return out;
}

export function check(repo) {
  const problems = [];
  const seen = new Set();
  const outside = OUTSIDE_WORK.filter((m) => fs.existsSync(path.join(repo, m, 'go.mod')));
  for (const module of [...workModules(fs.readFileSync(path.join(repo, 'go.work'), 'utf8')), ...outside]) {
    for (const file of goFiles(repo, module)) {
      const text = fs.readFileSync(path.join(repo, file), 'utf8');
      if (ALLOWLIST.has(file)) {
        if (constructs(text)) seen.add(file);
        continue;
      }
      problems.push(...problemsIn(file, text));
    }
  }
  for (const file of ALLOWLIST.keys()) {
    if (!seen.has(file)) problems.push(`${file} is allowlisted but builds no gRPC server or client: remove it from ALLOWLIST`);
  }
  return problems;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const problems = check(repo);
  for (const p of problems) console.error(`::error::${p}`);
  if (problems.length > 0) {
    console.error('Add grpctrace.ServerOption() or grpctrace.ClientOption() (issue 2439; see scripts/ci/check-grpc-trace.mjs).');
    process.exit(1);
  }
  console.log('every internal Go gRPC server and client carries the trace option');
}

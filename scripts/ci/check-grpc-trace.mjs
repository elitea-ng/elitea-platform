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
// The LLM gateway is outside go.work (GOWORK=off) and is not read: its own
// server adopts the option with E8.4 (issue 2437).
//
//   node scripts/ci/check-grpc-trace.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const ALLOWLIST = new Map([
  ['services/elitea-main/internal/llmproxy/llmproxytest/server.go', 'test gateway the llmproxy tests start'],
  ['services/elitea-main/internal/providerhost/proxy/providertest/providertest.go', 'test provider host the proxy tests start'],
  ['services/elitea-subapp-host/internal/engine/enginetest/enginetest.go', 'test engine the engine client tests start'],
  ['services/elitea-subapp-host/internal/spi/spitest/spitest.go', 'test client of the platform listener'],
  ['services/elitea-main/cmd/elitea-grpc-health/main.go', 'the container health probe: one grpc.health.v1 call, never in a trace'],
]);

const CALLS = [
  { re: /\bgrpc\.NewServer\(/g, option: 'grpctrace.ServerOption(', kind: 'server' },
  { re: /\bgrpc\.(?:NewClient|Dial|DialContext)\(/g, option: 'grpctrace.ClientOption(', kind: 'client' },
];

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

// problemsIn answers one line per construction in text without its option.
export function problemsIn(file, text) {
  const code = blankComments(text);
  const out = [];
  for (const { re, option, kind } of CALLS) {
    for (const m of code.matchAll(re)) {
      const [start, end] = enclosingFunction(code, m.index);
      if (!code.slice(start, end).includes(option)) {
        const line = code.slice(0, m.index).split('\n').length;
        out.push(`${file}:${line}: a gRPC ${kind} is built without ${option}) (libs/go/observability/grpctrace)`);
      }
    }
  }
  return out;
}

// constructs reports whether text builds a gRPC server or client at all.
export function constructs(text) {
  const code = blankComments(text);
  return CALLS.some(({ re }) => new RegExp(re.source).test(code));
}

// workModules reads the `use` directives of go.work.
export function workModules(goWork) {
  const out = [];
  const block = /^use\s*\(([^)]*)\)/m.exec(goWork);
  const lines = block === null ? [] : block[1].split('\n');
  for (const m of goWork.matchAll(/^use\s+([^\s(]\S*)\s*$/gm)) lines.push(m[1]);
  for (const raw of lines) {
    const entry = raw.replace(/\/\/.*$/, '').trim();
    if (entry !== '') out.push(entry.replace(/^\.\//, ''));
  }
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
  for (const module of workModules(fs.readFileSync(path.join(repo, 'go.work'), 'utf8'))) {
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

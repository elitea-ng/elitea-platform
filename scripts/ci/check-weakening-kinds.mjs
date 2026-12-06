#!/usr/bin/env node
// Every detection-weakening change kind is either raised or owned (ADR-0058
// decision 8, story E0.15a, issue 2561).
//
// services/elitea-main/internal/securitysignal/weakening.go declares each
// change kind of platform.control_disabled as a `Change<Name> = "<kind>"`
// constant and lists it in the catalog. A kind passes when:
//
//   - its catalog entry names the story that will raise it
//     (`WiredBy: "<story>"`), or
//   - a raise site exists: a non-test Go file of services/elitea-main other
//     than weakening.go that marks or raises platform.control_disabled
//     (it calls MarkControlDisabled, or builds a signal literal with
//     `Type: TypeControlDisabled`) and names the kind, by its constant or as
//     the quoted kind. A mention of TypeControlDisabled elsewhere (its
//     definition, an event id) is no raise site, and a registry file
//     (taxonomy*.go), which lists every kind as an attribute value, never
//     counts.
//
// A kind with neither fails the check, so a kind cannot be catalogued and
// silently left unwired. A constant missing from the catalog fails too.
//
//   node scripts/ci/check-weakening-kinds.mjs

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const PATHS = {
  main: 'services/elitea-main',
  weakening: 'services/elitea-main/internal/securitysignal/weakening.go',
};

const stripGoComments = (text) => text.replace(/\/\/[^\n]*/g, '');

// kindConstants reads the `Change<Name> = "<kind>"` constants of weakening.go.
export function kindConstants(text) {
  const out = [];
  for (const m of stripGoComments(text).matchAll(/^\s*(Change[A-Z][A-Za-z0-9]*)\s*=\s*"([a-z][a-z0-9_]*)"/gm)) {
    out.push({ name: m[1], kind: m[2] });
  }
  return out;
}

// catalogEntries reads the `{Kind: Change<Name>, ...}` entries of the
// catalog, with their WiredBy (or "").
export function catalogEntries(text) {
  const out = new Map();
  for (const m of stripGoComments(text).matchAll(/\{\s*Kind:\s*(Change[A-Za-z0-9]+)\s*,([^}]*)\}/g)) {
    const wired = /WiredBy:\s*"([^"]*)"/.exec(m[2]);
    out.set(m[1], wired ? wired[1] : '');
  }
  return out;
}

// raises reports whether a Go source marks or raises platform.control_disabled.
export function raises(text) {
  return /\bMarkControlDisabled\s*\(|\bType:\s*(?:securitysignal\.)?TypeControlDisabled\b/.test(stripGoComments(text));
}

// isRegistry reports whether a file is a registry file, which names every
// kind without raising any.
export const isRegistry = (file) => /(^|\/)taxonomy[^/]*\.go$/.test(file);

// names reports whether a Go source names the constant or the quoted kind.
export function names(text, { name, kind }) {
  const code = stripGoComments(text);
  return new RegExp(`\\b${name}\\b`).test(code) || code.includes(`"${kind}"`);
}

// check answers the problems: sources is [{file, text}] of the non-test Go
// files other than weakening.go.
export function check(weakeningText, sources) {
  const constants = kindConstants(weakeningText);
  if (constants.length === 0) return [`no Change<Name> = "<kind>" constant in ${PATHS.weakening}`];
  const catalog = catalogEntries(weakeningText);
  const raisers = sources.filter((s) => !isRegistry(s.file) && raises(s.text));
  const problems = [];
  for (const c of constants) {
    if (!catalog.has(c.name)) {
      problems.push(`${c.name} ("${c.kind}") is not in the catalog of ${PATHS.weakening}`);
      continue;
    }
    if (catalog.get(c.name) !== '') continue;
    if (!raisers.some((s) => names(s.text, c))) {
      problems.push(`${c.name} ("${c.kind}") has no raise site and no WiredBy story: raise it where its surface writes, or name the story that will`);
    }
  }
  return problems;
}

function goSources(root, dir) {
  const out = [];
  const walk = (d) => {
    for (const entry of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, entry.name);
      if (entry.isDirectory()) {
        if (entry.name !== 'node_modules' && entry.name !== 'testdata') walk(p);
      } else if (entry.name.endsWith('.go') && !entry.name.endsWith('_test.go')) {
        out.push(p);
      }
    }
  };
  walk(path.join(root, dir));
  return out;
}

function main() {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
  const weakeningPath = path.join(root, PATHS.weakening);
  const sources = goSources(root, PATHS.main)
    .filter((p) => p !== weakeningPath)
    .map((file) => ({ file, text: fs.readFileSync(file, 'utf8') }));
  const problems = check(fs.readFileSync(weakeningPath, 'utf8'), sources);
  for (const p of problems) console.error(`check-weakening-kinds: ${p}`);
  if (problems.length > 0) process.exit(1);
  console.log('check-weakening-kinds: every detection-weakening kind is raised or owned');
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();

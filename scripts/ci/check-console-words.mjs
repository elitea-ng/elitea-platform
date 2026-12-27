#!/usr/bin/env node
// Gate 2 of the rename (epic 4671): the old name of the console is in no text a person reads and in no old
// address. Gate 1 is a Go test (services/elitea-main/internal/api/console_name_gate_test.go) that reads the
// routes of the router and the paths of v2.yaml.
//
//   node scripts/ci/check-console-words.mjs            check the tracked files
//   node scripts/ci/check-console-words.mjs --list     print every finding
//
// What stays is named here, with the reason, so that a reviewer reads one list (inventory section 5):
//   - the files that describe the past: migrations, released upgrade notes, earlier what's-new entries,
//     the rename's own documents and scripts, legacy and vendored trees;
//   - names that are stored or belong to others: `admin_scopes`, `administration_roles`, the stored mode
//     `administration`, role and permission names, "Admin consent URL" (a Microsoft term), the agent tab
//     "Admin", "administrator" for a person. These do not match the patterns below.

import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

// The words and the addresses that must be gone.
export const PATTERNS = [
  ['an old address of the console', /(?<![A-Za-z0-9_])\/admin\/app(?![A-Za-z0-9_-])/],
  ['an old address of the MCP endpoint', /(?<![A-Za-z0-9_])\/mcp\/admin(?![A-Za-z0-9_-])/],
  ['an old address of the API', /(?<![A-Za-z0-9_])\/api\/v2\/admin(?![A-Za-z0-9_-])/],
  ['the old docs folder', /(content\/docs|\/docs)\/admin\//],
  ['the old name of the product part', /\b(Elitea|Elitea AI) Admin\b/],
  ['the old name of the console', /\badmin (console|app|panel|UI|dashboard)\b/i],
  ['the old name of the console', /\badministration (console|app|panel|UI)\b/i],
];

// Files that say what was true then, or that are about the rename itself.
export const PAST = [
  /^services\/elitea-main\/migrations\//,
  /^services\/elitea-main\/internal\/infra\/db\/migrations\//,
  /^docs\/upgrading\//,
  /^docs\/UPGRADING\.md$/,
  /^docs\/console-rename/,
  /^docs\/plans\//,
  /^scripts\/console-rename\//,
  /^scripts\/ci\/console-rename/,
  /^scripts\/ci\/check-console-words/,
  /^scripts\/ci\/upgrade-from-guid/,
  /^services\/elitea-main\/internal\/adminaccess\/recorded_routes/,
  // Tests that say the old address is refused: they must name it.
  /^services\/elitea-main\/internal\/api\/adminui\/handler_address_test\.go$/,
  /^services\/elitea-main\/internal\/api\/nativeauth\/mcp_(consent|kind)_postgres_integration_test\.go$/,
  /^services\/elitea-main\/internal\/nativeauth\/resource_test\.go$/,
  // A schema text of a third-party toolkit.
  /^services\/elitea-main\/internal\/runtimecomposition\/current_toolkit_schema_snapshot\.json$/,
  /^services\/elitea-worker-rust\/docs\/source-mapping\//,
  /^apps\/elitea-docs\/src\/content\/whats-new\//,
  /^(legacy|frontends|elitea-sdk|node_modules)\//,
  /(^|\/)node_modules\//,
  /\.(png|jpe?g|webp|gif|ico|woff2?|ttf|zip|gz|lock|sum)$/i,
  /(^|\/)(v1\.lock\.json|package-lock\.json|pnpm-lock\.yaml|tsconfig\.tsbuildinfo)$/,
];

// Lines that hold the old words on purpose.
export const ALLOWED_LINE = [
  /Admin consent URL/i, // a Microsoft term
  /admin consent/i,
  /\bbefore: /, // an upgrade note says what the address was
  /Until 9\.x/,
];

// A comment in a source file is not read by the person the rename is for; names inside the code are story 8.
// The old ADDRESSES are refused in comments too (they are copied into docs and tests); the old WORDS are not.
const CODE_FILE = /\.(go|rs|tsx?|mjs|cjs|js|sh|py|hcl|tpl)$/;
const COMMENT_LINE = /^\s*(\/\/|\/\*|\*|#|--)/;
const ADDRESS_LABELS = new Set(['an old address of the console', 'an old address of the MCP endpoint', 'an old address of the API', 'the old docs folder']);

export function findings(files, read = (f) => readFileSync(f, 'utf8')) {
  const out = [];
  for (const file of files) {
    if (PAST.some((re) => re.test(file))) continue;
    let text;
    try {
      text = read(file);
    } catch {
      continue;
    }
    if (text.includes('\0')) continue;
    text.split('\n').forEach((line, i) => {
      if (ALLOWED_LINE.some((re) => re.test(line))) return;
      const comment = CODE_FILE.test(file) && COMMENT_LINE.test(line);
      for (const [label, re] of PATTERNS) {
        if (comment && !ADDRESS_LABELS.has(label)) continue;
        if (re.test(line)) out.push({ file, line: i + 1, label, text: line.trim().slice(0, 160) });
      }
    });
  }
  return out;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const files = execFileSync('git', ['ls-files', '-z'], { maxBuffer: 1 << 28 }).toString().split('\0').filter(Boolean);
  const found = findings(files);
  if (!found.length) {
    console.log('check-console-words: the old name is in no address and no text.');
    process.exit(0);
  }
  const shown = process.argv.includes('--list') ? found : found.slice(0, 40);
  for (const f of shown) console.error(`${f.file}:${f.line}: ${f.label}: ${f.text}`);
  console.error(`check-console-words: ${found.length} finding(s) in ${new Set(found.map((f) => f.file)).size} file(s).`);
  process.exit(1);
}

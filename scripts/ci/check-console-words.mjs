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
  ['an old address of the API', /(?<![A-Za-z0-9_.])\/api\/v2\/admin(?![A-Za-z0-9_-])/],
  // A test that answers or refuses a request by a pattern: `**/admin/gateway/...`, `*/admin/x`, `'/admin'`. A pattern
  // that names an address nobody calls any more makes the test pass for nothing, or wait for ever.
  ['an old address in a pattern', /\*\/admin(?=[\/'"`])|(?<=['"`])\/admin(?=[\/'"`?#])/, /^apps\/elitea-(web|mobile|desktop|cli)\//],
  ['the old docs folder', /(content\/docs|\/docs)\/admin\//],
  ['the old name of the product part', /\b(Elitea|Elitea AI) Admin\b/],
  ['the old name of the console', /\badmin (console|app|panel|UI|dashboard)\b/i],
  ['the old name of the console', /\badministration (console|app|panel|UI)\b/i],
  ['the old name of the console, in a menu path', /\bAdmin (→|›|>) /],
  // A path through the old menu written with commas (`in Admin, Configuration, Cloud executor`), in English and in
  // the Latin-script languages (`unter Admin, Konfiguration`, `en Administración, Configuración`), and in the
  // Cyrillic ones (`«Админ», «Конфигурация»`). A preposition before the name keeps "Bo Admin, Cy Admin" out. Limited to
  // the apps: the same words in the services and the chart are a story of their own (listed in the rename's backlog).
  ['the old name of the console, in a path with commas', /\b(in|under|from|via|at|en|unter|dans|in der|nel|em|w|via) (the )?Admin(istration|istración)?, /u, /^apps\/elitea-(web|mobile|desktop|cli)\//],
  ['the old name of the console, in a path with commas', /«(Админ|Адмін)»,/, /^apps\/elitea-(web|mobile|desktop|cli)\//],
  ['the old name of the assistant', /\b(admin|administration) assistant\b/i],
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
  /^services\/elitea-main\/internal\/consoleaddr\/consoleaddr_test\.go$/,
  // Recorded inputs and results: a manifest pinned to one revision, and the fixtures of the engines.
  /^tools\/graph-search-test\/(corpus\.json|questions\.jsonl|review-sample\.md)$/,
  /^libs\/rust\/inventory-core\/tests\/fixtures\/retrieval\//,
  /^services\/elitea-deepwiki-engine\/tests\/fixtures\//,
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
const ADDRESS_LABELS = new Set(['an old address in a pattern', 'an old address of the console', 'an old address of the MCP endpoint', 'an old address of the API', 'the old docs folder']);

// Reasoned exceptions, one per file and per text. An exception that matches no line fails the gate, so a list
// never outlives the text it excuses.
export const EXCEPTIONS = [
  { file: 'apps/elitea-docs/src/content/docs/deployment/hardening-checklist.mdx', text: /identity provider's admin console/, why: 'the console of another vendor\'s product' },
  { file: 'apps/elitea-docs/src/content/docs/deployment/upgrade-administrative-roles.mdx', text: /Admin console/i, why: 'the history of releases: the titles of the pull requests of those releases' },
  { file: 'apps/elitea-mobile/contract/README.md', text: /Admin console only/, why: 'history rows of the client contract: what each earlier minor changed' },
  { file: 'apps/elitea-docs/scripts/content.test.mjs', text: /admin console areas|Administration console/, why: 'the removed switch: the test says its upgrade note exists and no page names it' },
  { file: 'apps/elitea-docs/src/content/docs/integrations/mcp/remote-mcp.mdx', text: /admin console/i, why: 'the administration console of another vendor\'s product' },
  { file: 'apps/elitea-docs/src/content/docs/console/features-and-configuration.mdx', text: /legacy admin UI/, why: 'a legacy name of the past, said as such' },
  { file: 'apps/elitea-docs/src/content/docs/console/overview.mdx', text: /Administration console\*\*|former admin screen/, why: 'legacy names of the past, said as such' },
  { file: 'apps/elitea-web/src/pages/admin/Access.test.tsx', text: /\/api\/v2\/admin\/legacy_route/, why: 'a route recorded before the rename that the suggestion cannot place' },
];

// A file that is tracked and cannot be read is reported through `unread`: a sparse checkout lacks whole folders, and a
// gate that skips them in silence reads as green for text nobody looked at.
export function findings(files, read = (f) => readFileSync(f, 'utf8'), exceptions = EXCEPTIONS, unread = []) {
  const used = new Set();
  const out = [];
  for (const file of files) {
    if (PAST.some((re) => re.test(file))) continue;
    let text;
    try {
      text = read(file);
    } catch {
      unread.push(file);
      continue;
    }
    if (text.includes('\0')) continue;
    text.split('\n').forEach((line, i) => {
      if (ALLOWED_LINE.some((re) => re.test(line))) return;
      const comment = CODE_FILE.test(file) && COMMENT_LINE.test(line);
      for (const [label, re, only] of PATTERNS) {
        if (only && !only.test(file)) continue;
        if (comment && !ADDRESS_LABELS.has(label)) continue;
        if (!re.test(line)) continue;
        const excuse = exceptions.findIndex((e) => e.file === file && e.text.test(line));
        if (excuse >= 0) {
          used.add(excuse);
          continue;
        }
        out.push({ file, line: i + 1, label, text: line.trim().slice(0, 160) });
      }
    });
  }
  exceptions.forEach((e, i) => {
    if (!used.has(i) && files.includes(e.file)) out.push({ file: e.file, line: 0, label: 'an exception that matches no line', text: String(e.text) });
  });
  return out;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const files = execFileSync('git', ['ls-files', '-z'], { maxBuffer: 1 << 28 }).toString().split('\0').filter(Boolean);
  const unread = [];
  const found = findings(files, undefined, undefined, unread);
  if (unread.length) {
    const say = `check-console-words: ${unread.length} tracked file(s) are not in this checkout and were not read, for example ${unread[0]}`;
    if (process.env.CI) {
      console.error(say);
      process.exit(1);
    }
    console.error(`${say}. This run proves nothing about them.`);
  }
  if (!found.length) {
    console.log('check-console-words: the old name is in no address and no text.');
    process.exit(0);
  }
  const shown = process.argv.includes('--list') ? found : found.slice(0, 40);
  for (const f of shown) console.error(`${f.file}:${f.line}: ${f.label}: ${f.text}`);
  console.error(`check-console-words: ${found.length} finding(s) in ${new Set(found.map((f) => f.file)).size} file(s).`);
  process.exit(1);
}

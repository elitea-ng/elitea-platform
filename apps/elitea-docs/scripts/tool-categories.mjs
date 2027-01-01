#!/usr/bin/env node
/**
 * tool-categories.mjs — the Category column of the toolkit reference pages.
 *
 * The single source is libs/proto/contracts/tool-categories-v1.json
 * (ADR-0041 decision 5). The Rust worker reads it for the approval policy and
 * elitea-main reads it for the pipeline approval rule. The docs show the same
 * value, so this script GENERATES the column from the contract. Do not edit
 * the column by hand.
 *
 * Each toolkit page lists its tools in a "| Tool | Category |" table under
 * "## Available tools". A tool name is the display form of the tool id
 * ("Apply git patch" is apply_git_patch). A tool that the contract does not
 * list has the contract's default category (write).
 *
 * Usage (from apps/elitea-docs):
 *   node scripts/tool-categories.mjs           write the column into the pages
 *   node scripts/tool-categories.mjs --check   fail when a page does not match
 *
 * The check also fails when the contract names a tool that its page does not
 * list, or names a toolkit that no page maps to, so a stale page cannot hide.
 *
 * "Asks by design" (ADR-0080): the contract's `asks_by_design` key lists, per
 * toolkit type, the tools that stay undeclared on purpose because they notify
 * people, publish, remove something, take a raw request or call a model. When
 * auto-discovery starts a toolkit in a chat, these tools always ask before
 * they run, and they keep the default category (write) in the table. The list
 * is data: it changes no approval decision. The check fails when a listed tool
 * is also declared, is listed twice, or is missing from its page.
 */
import { readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const CONTRACT_PATH = fileURLToPath(
  new URL('../../../libs/proto/contracts/tool-categories-v1.json', import.meta.url),
);
export const PAGES_DIR = fileURLToPath(new URL('../src/content/docs/integrations/toolkits/', import.meta.url));

/**
 * The toolkit type of each page whose file name is not "<type>_toolkit.mdx".
 * null: the page has no tool table (the tools are defined by the user).
 */
export const PAGE_TOOLKIT = {
  'calendar_toolkit.mdx': 'outlook_calendar',
  'cloud_browser_toolkit.mdx': 'browser',
  'custom_toolkit.mdx': null,
  'onedrive_toolkit.mdx': 'onedrive',
  'openapi_toolkit.mdx': null,
  'powerpoint_toolkit.mdx': 'pptx',
  'web_search_toolkit.mdx': null,
  'reportportal_toolkit.mdx': 'report_portal',
  'servicenow_toolkit.mdx': 'service_now',
  'xray_toolkit.mdx': 'xray_cloud',
};

/**
 * Contract toolkits that have no reference page of their own. They are
 * listed on other-toolkits.mdx or are internal. A new contract toolkit that
 * is in neither list fails the check, so someone decides where it goes.
 */
export const NO_PAGE = new Set([
  'azure',
  'azure_search',
  'bigquery',
  'carrier',
  'data_analysis',
  'delta_lake',
  'docx',
  'elastic',
  'kubernetes',
  'localgit',
  'pyodide',
  'sandbox',
  'vectorstore',
  'wiki_query',
  'wikis_query',
  'xlsx',
  'yagmail',
  'zephyr',
  'zephyr_essential',
  'zephyr_squad',
]);

/** The line above the table. It is part of the generated block. */
export const NOTE =
  'The category of a tool decides when a run needs human approval to call it. ' +
  'See [Runtime safety](/console/enterprise-controls/runtime-safety#tool-categories-and-approval-policy).';
const HEADER = '| Tool | Category |\n|---|---|\n';
const TABLE = /^(?:The category of a tool decides[^\n]*\n\n)?\| Tool \|(?: Category \|)?\n\|---\|(?:---\|)?\n((?:\|.*\|\n)*)/m;

/** apply_git_patch for "Apply git patch". */
export function toolId(displayName) {
  return displayName.trim().toLowerCase().replace(/\s+/g, '_');
}

/** The toolkit type a page documents, null for a page with no tool table. */
export function pageToolkit(file) {
  if (Object.hasOwn(PAGE_TOOLKIT, file)) return PAGE_TOOLKIT[file];
  return file.endsWith('_toolkit.mdx') ? file.slice(0, -'_toolkit.mdx'.length) : null;
}

/**
 * Renders a page with its Category column taken from the contract. Returns
 * the new text and the problems found (an empty list when the page is good).
 */
export function renderPage(text, toolkit, contract) {
  const match = TABLE.exec(text);
  if (!match) return { text, problems: [`no "| Tool |" table under "## Available tools"`] };
  const categories = contract.toolkits[toolkit] ?? {};
  const names = match[1]
    .split('\n')
    .filter((line) => line.startsWith('|'))
    .map((line) => line.split('|')[1].trim());
  const problems = [];
  const listed = new Set(names.map(toolId));
  for (const tool of Object.keys(categories)) {
    if (!listed.has(tool)) problems.push(`the contract names ${toolkit}.${tool}, but the page does not list it`);
  }
  for (const tool of contract.asks_by_design?.[toolkit] ?? []) {
    if (!listed.has(tool)) problems.push(`asks_by_design names ${toolkit}.${tool}, but the page does not list it`);
  }
  for (const [tool, category] of Object.entries(categories)) {
    if (!contract.categories.includes(category)) problems.push(`${toolkit}.${tool}: unknown category ${category}`);
  }
  const rows = names
    .map((name) => `| ${name} | \`${categories[toolId(name)] ?? contract.default_category}\` |\n`)
    .join('');
  const table = `${NOTE}\n\n${HEADER}${rows}`;
  return { text: text.slice(0, match.index) + table + text.slice(match.index + match[0].length), problems };
}

/** What is wrong with the contract's `asks_by_design` list itself. */
export function asksProblems(contract) {
  const problems = [];
  const asks = contract.asks_by_design ?? {};
  if (typeof asks !== 'object' || Array.isArray(asks)) return ['asks_by_design is not an object'];
  for (const [toolkit, tools] of Object.entries(asks)) {
    if (!Array.isArray(tools) || tools.some((tool) => typeof tool !== 'string')) {
      problems.push(`asks_by_design.${toolkit} is not a list of tool names`);
      continue;
    }
    if (new Set(tools).size !== tools.length) problems.push(`asks_by_design.${toolkit} lists a tool twice`);
    for (const tool of tools) {
      if (Object.hasOwn(contract.toolkits[toolkit] ?? {}, tool)) {
        problems.push(`${toolkit}.${tool} is both declared and in asks_by_design`);
      }
    }
    if (!Object.hasOwn(contract.toolkits, toolkit) && !NO_PAGE.has(toolkit) && !mappedByPage(toolkit)) {
      problems.push(`asks_by_design names toolkit ${toolkit}, which no page maps to and which is not in NO_PAGE`);
    }
  }
  return problems;
}

/** Whether a page documents the toolkit type. */
function mappedByPage(toolkit) {
  return readdirSync(PAGES_DIR).some((file) => pageToolkit(file) === toolkit);
}

/** Runs over every page. Returns { changed: [file], problems: [string] }. */
export function run({ write }) {
  const contract = JSON.parse(readFileSync(CONTRACT_PATH, 'utf8'));
  const changed = [];
  const problems = [];
  const mapped = new Set();
  problems.push(...asksProblems(contract));
  for (const file of readdirSync(PAGES_DIR).filter((f) => f.endsWith('_toolkit.mdx')).sort()) {
    const toolkit = pageToolkit(file);
    if (toolkit === null) continue;
    mapped.add(toolkit);
    const path = join(PAGES_DIR, file);
    const before = readFileSync(path, 'utf8');
    const { text, problems: pageProblems } = renderPage(before, toolkit, contract);
    problems.push(...pageProblems.map((p) => `${file}: ${p}`));
    if (text !== before) {
      changed.push(file);
      if (write) writeFileSync(path, text);
    }
  }
  for (const toolkit of Object.keys(contract.toolkits)) {
    if (!mapped.has(toolkit) && !NO_PAGE.has(toolkit)) {
      problems.push(`the contract names toolkit ${toolkit}, but no page maps to it and it is not in NO_PAGE`);
    }
  }
  return { changed, problems };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const check = process.argv.includes('--check');
  const { changed, problems } = run({ write: !check });
  for (const p of problems) console.error(`tool-categories: ${p}`);
  if (check && changed.length > 0) {
    console.error(
      `tool-categories: ${changed.length} page(s) do not match ${CONTRACT_PATH}: ${changed.join(', ')}. ` +
        'Run "node scripts/tool-categories.mjs" in apps/elitea-docs and commit the result.',
    );
  }
  if (problems.length > 0 || (check && changed.length > 0)) process.exit(1);
  console.log(check ? 'tool-categories --check: OK' : `tool-categories: wrote ${changed.length} page(s)`);
}

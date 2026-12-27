/**
 * The names of the settings pages, as the docs write them.
 *
 * The labels of the Configuration forms are server texts
 * (services/elitea-main/internal/api/v2/admin/config_form_texts.go, and the
 * builders in the same folder for a section the texts leave untitled). A docs
 * page that points at a setting writes a menu path in bold, such as
 * **Agent rules › Limits › Circuit breaker** or
 * **Configuration › Share links › Longest lifetime**. This module reads the
 * labels from the server source and says which part of such a path is not a
 * label the page shows.
 */
import { readdirSync, readFileSync } from 'node:fs';

const REPO = new URL('../../../', import.meta.url);
const ADMIN = new URL('services/elitea-main/internal/api/v2/admin/', REPO);

/** The tabs of the Agent rules page, as the page shows them. */
export const AGENT_RULES_TABS = ['Limits', 'Approvals', 'Publishing and instructions', 'Toolkits and runtime'];
/** A page that is not a form page itself but opens one under "Settings". */
const SETTINGS_PAGES = ['Access', 'Client applications', 'Security signals', 'Toolkits'];

/** Every section of the Configuration forms: its title and its field labels. */
export function readSections() {
  const sections = new Map(); // id -> { title, fields: Set }
  const section = (id) => {
    if (!sections.has(id)) sections.set(id, { title: '', fields: new Set() });
    return sections.get(id);
  };
  let current = null;
  for (const line of readFileSync(new URL('config_form_texts.go', ADMIN), 'utf8').split('\n')) {
    let m = line.match(/^\t"([a-z_0-9]+)": \{$/);
    if (m) current = section(m[1]);
    m = line.match(/^\t\ttitle:\s+"([^"]*)"/);
    if (m && current) current.title = m[1];
    m = line.match(/^\t\t\t"[a-z_0-9]+":\s+\{title: "([^"]*)"/);
    if (m && current) current.fields.add(m[1]);
  }
  // A section the texts leave untitled keeps the title of its builder.
  // `pkg.SectionX` constants, read from the package folder they name.
  const INTERNAL = new URL('services/elitea-main/internal/', REPO);
  const constants = new Map();
  const idOf = (pkg, name) => {
    if (!constants.has(pkg)) {
      const ids = new Map();
      let files = [];
      try {
        files = readdirSync(new URL(`${pkg}/`, INTERNAL)).filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'));
      } catch {
        files = [];
      }
      for (const file of files) {
        for (const m of readFileSync(new URL(`${pkg}/${file}`, INTERNAL), 'utf8').matchAll(/\b(Section\w*)\s*=\s*"([a-z_0-9]+)"/g)) ids.set(m[1], m[2]);
      }
      constants.set(pkg, ids);
    }
    return constants.get(pkg).get(name);
  };
  for (const file of readdirSync(ADMIN)) {
    if (!file.endsWith('.go') || file.endsWith('_test.go')) continue;
    const text = readFileSync(new URL(file, ADMIN), 'utf8');
    for (const m of text.matchAll(/"id":\s+([\w."]+),[^}]{0,300}?"title":\s+"([^"]+)"/g)) {
      let token = m[1];
      if (token === 'section') {
        const before = [...text.slice(0, m.index).matchAll(/const section = (\w+\.Section\w*)/g)].pop();
        token = before === undefined ? '' : before[1];
      }
      const [pkg, name] = token.split('.');
      const id = token.startsWith('"') ? token.replaceAll('"', '') : name === undefined ? undefined : idOf(pkg, name);
      if (id !== undefined && section(id).title === '') section(id).title = m[2];
    }
  }
  return [...sections.values()].filter((s) => s.title !== '');
}

/**
 * What is wrong with a menu path, as a sentence, or undefined when it is fine
 * or does not name a settings page.
 */
export function problemWithPath(segments, sections) {
  let start = -1;
  for (let i = 0; i < segments.length; i += 1) {
    const here = segments[i];
    if (here === 'Agent rules' || here === 'Configuration') start = i + 1;
    else if (here === 'Settings' && SETTINGS_PAGES.includes(segments[i - 1])) start = i + 1;
    else if (here === 'Search and web providers' && segments[i - 1] === 'Providers and models') start = i + 1;
    if (start >= 0) break;
  }
  if (start < 0) return undefined;
  let rest = segments.slice(start);
  const page = segments[start - 1];
  let tab;
  if (page === 'Agent rules' && AGENT_RULES_TABS.includes(rest[0])) [tab, ...rest] = rest;
  const byTitle = (title) => sections.find((s) => s.title === title);
  if (rest.length === 0) return undefined;
  let section = byTitle(rest[0]);
  if (section !== undefined) rest = rest.slice(1);
  else if (tab !== undefined && byTitle(tab) !== undefined) section = byTitle(tab); // a tab named like its section
  if (section === undefined) return `"${rest[0]}" is not a section of ${page}`;
  if (rest.length === 0 || section.fields.size === 0) return undefined;
  if (!section.fields.has(rest[0])) return `"${rest[0]}" is not a field of "${section.title}"`;
  return undefined;
}

/** The bold menu paths of a page: `**A › B › C**`, with the separator `›` or `>`. */
export function menuPaths(text) {
  const paths = [];
  const body = text.replace(/^---\n[\s\S]*?\n---\n/, '');
  for (const m of body.matchAll(/\*\*([^*\n]{3,200}?)\*\*/g)) {
    const inner = m[1];
    if (!inner.includes(' › ') && !inner.includes(' > ')) continue;
    paths.push(inner.split(/ [›>] /).map((s) => s.trim().replace(/[.,:;]$/, '')));
  }
  return paths;
}

/**
 * theme-gate check 10, the kind `page-off-template` (R-T20, ADR-0062 Amendment
 * 8): which pages the routes of the app draw, and which of them take none of the
 * six templates of `widgets/page-templates`. Pure logic: it reads a tree through
 * the `read` function it is given. scripts/theme-gate.mjs runs it on both trees.
 *
 * oxlint reads one file at a time, and a route, its page and the parts of the
 * page are in different files. So this counter starts at the routes, follows the
 * imports, and gives its findings in the form of oxlint's diagnostics.
 *
 * A page is the component that a route draws, by file and name: two addresses of
 * one component are one page, and two pages in one file are two. These are not
 * pages: a redirect, an address that draws nothing of its own, a frame around an
 * outlet, a child route in the outlet of a page, and a desktop screen.
 *
 * Known limits, held by review: a template that a page only mentions counts as
 * taken, a member name (`<Parts.Body />`) is not followed, a page handed over in a
 * prop is not told from its wrapper (the wrapper is counted), options given later
 * by `.update()` are not read, and names are bound per file without scope analysis.
 */
import { posix } from 'node:path';

import { parse } from '@babel/parser';

import { isCounted } from './style-ratchet-core.mjs';

const KIND = 'page-off-template';
const TEMPLATE_HOME_RE = /^src\/widgets\/page-templates(\/|$)/;
const SERVICE_TEMPLATE = 'ServicePageTemplate';
/** The templates that make a page by being used. `SettingsLayoutTemplate` is the menu around pages. */
const TEMPLATES = new Set([
  'AdminPageTemplate',
  'ListPageTemplate',
  'SettingsPageTemplate',
  'WorkPageTemplate',
  'EditorPageTemplate',
]);

/** Printed once under a folder that grew (Amendment 8, items 3 and 5). */
export const PAGE_TEMPLATE_GUIDE = [
  'A new page is built on a template of src/widgets/page-templates. The structure of the page decides which one:',
  '  AdminPageTemplate     in the admin console: a title, then tabs or filters, the content and a pager',
  '  ListPageTemplate      a toolbar (tabs or a count, search, filters, buttons) over cards, a table or rows',
  '  SettingsPageTemplate  one section of Settings: a header row with search and buttons, and the content',
  '  WorkPageTemplate      a conversation and its composer in one column, with an editor beside it',
  '  EditorPageTemplate    the form of one entity, with its toolbar and a test pane',
  '  ServicePageTemplate   one message in the middle: not found, no access, a failure, sign in; it counts',
  '                        only when it is the whole page and stands in the file of the page',
  'A page in src/features takes its template around it in the route file. If no template fits:',
  '  1. extend the template with a zone and a story, in the same PR; or',
  '  2. add the page to scripts/page-template-exceptions.json with the reason; the ADR-0062 decision owner approves it.',
];

/** Desktop screens have no template (item 2). */
const DESKTOP_RE = /^src\/(widgets\/desktop-shell|entries\/desktop|pages\/workspace|features\/workspace(-[a-z]+)*)\//;
/** Where a part can use a template: `features` and `shared` cannot import `widgets`. */
const FOLLOWED_RE = /^src\/(routes|pages|processes|widgets)\//;
const BESIDE_PAGE_RE = /^src\/(routes|widgets)\//;
/** The layers that hold a page, the first one wins: a guard in `features` around a page is not the page. */
const PAGE_LAYERS = [/^src\/(pages|routes\/-pages)\//, /^src\/processes\//, /^src\/features\//];
const layerOf = (path) => PAGE_LAYERS.findIndex((re) => re.test(path));

const OUTLETS = new Set(['Outlet', 'ExclusiveOutlet']);
/** What a route can draw with no content of its own: a redirect and the shared states of a route. */
const NOT_CONTENT = new Set(['Navigate', 'RoutePending', 'RouteError']);
const FILE_ROUTES = new Set(['createFileRoute', 'createLazyFileRoute', 'createLazyRoute']);
const ROUTE_CALL_RE = /\bcreate(File|LazyFile|Lazy)?Route\s*[(<]/;
const ASSET_RE = /\.(svg|png|jpe?g|gif|webp|css|json|md)(\?|$)/;
const EXTENSIONS = ['', '.tsx', '.ts', '.jsx', '.js', '/index.ts', '/index.tsx', '/index.js'];

// ── reading one file ────────────────────────────────────────────────────────

const TYPE_KEYS = new Set([
  'typeAnnotation',
  'typeParameters',
  'typeArguments',
  'returnType',
  'superTypeArguments',
  'implements',
]);

/** Visits each node that is not a type. The visitor returns false to stay out of a node. */
function walk(node, visit, parent = null, key = null) {
  if (Array.isArray(node)) {
    for (const child of node) walk(child, visit, parent, key);
    return;
  }
  if (typeof node?.type !== 'string' || visit(node, parent, key) === false) return;
  for (const [name, child] of Object.entries(node)) {
    if (child && typeof child === 'object' && !TYPE_KEYS.has(name)) walk(child, visit, node, name);
  }
}

const isFunction = (node) => /^(Function(Declaration|Expression)|ArrowFunctionExpression)$/.test(node?.type ?? '');
/** An argument of a call that is a component: `PageFrame`, not a constant such as `MATRIX_TAB`. */
const isComponentName = (name) => /^[A-Z].*[a-z]/.test(name);
const propertyOf = (object, name) =>
  object.properties.find((p) => p.type === 'Property' && !p.computed && (p.key.name ?? p.key.value) === name)?.value;

/** Each name a node reads: not a member after a dot, not a key, not the name of a prop. */
const namesOf = new WeakMap();
function namesIn(node) {
  if (namesOf.has(node)) return namesOf.get(node);
  const names = new Set();
  namesOf.set(node, names);
  walk(node, (n, parent, key) => {
    if (parent?.type === 'JSXAttribute' && key === 'name') return false;
    if (parent?.type === 'MemberExpression' && key === 'property' && !parent.computed) return false;
    if (parent?.type === 'Property' && key === 'key' && !parent.computed) return false;
    if (n.type === 'Identifier' || n.type === 'JSXIdentifier') names.add(n.name);
    return true;
  });
  return names;
}

/** The components handed to a call whose result is drawn: `memo(Page)`, `withRules(rules)(memo(Page))`. */
function handedTo(value) {
  if (value?.type === 'TSAsExpression') return handedTo(value.expression);
  if (value?.type !== 'CallExpression') return [];
  return value.arguments.flatMap((arg) =>
    arg.type === 'Identifier' && isComponentName(arg.name) ? [arg.name] : handedTo(arg),
  );
}

/**
 * The components a node draws: JSX names, an alias and a component handed to a
 * call that makes the component or its result. Not drawn: the JSX of a prop
 * (`fallback={<Wait />}`) and an argument of another call (`useForm(Schema)`).
 */
function drawnBy(node) {
  const names = new Set(node.type === 'Identifier' ? [node.name] : []);
  for (const value of [node, ...resultsOf(node)]) for (const name of handedTo(value)) names.add(name);
  walk(node, (n) => {
    if (n.type === 'JSXAttribute') return n.name.name === 'children';
    if (n.type === 'JSXOpeningElement' && n.name.type === 'JSXIdentifier' && /^[A-Z]/.test(n.name.name))
      names.add(n.name.name);
    if (n.type === 'CallExpression' && (n.callee.name ?? n.callee.property?.name) === 'createElement')
      for (const name of handedTo(n)) names.add(name);
    return true;
  });
  return [...names];
}

/** Does an element with this name have one of the other names inside it? A guard around a page does. */
function wrapsOne(node, name, others) {
  let wraps = false;
  walk(node, (n) => {
    if (n.type === 'JSXElement' && n.openingElement.name.name === name)
      wraps ||= drawnBy(n).some((inner) => inner !== name && others.has(inner));
    return !wraps;
  });
  return wraps;
}

const hasJsx = (node) => {
  let found = false;
  walk(node, (n) => {
    if (n.type === 'JSXElement' && !NOT_CONTENT.has(n.openingElement.name.name)) found = true;
    return !found;
  });
  return found;
};

/** `lazy(() => import('./X'))`, `lazyRouteComponent(() => import('./X'), 'Name')`, or with `.then((m) => ({ default: m.Name }))`. */
function lazyTarget(node) {
  if (node?.type !== 'CallExpression' || !isFunction(node.arguments[0])) return null;
  let from = null;
  let name = node.arguments[1]?.value ?? 'default';
  walk(node.arguments[0], (n) => {
    if (n.type === 'ImportExpression' && typeof n.source.value === 'string') from = n.source.value;
    if (n.type === 'Property' && n.key.name === 'default' && n.value.type === 'MemberExpression')
      name = n.value.property.name;
  });
  return from && { from, name };
}

const nameOf = (node) => node.name ?? node.value;

/** One file: what it imports, exports and declares, and the routes it makes. */
function readModule(path, text) {
  let program;
  try {
    program = parse(text, {
      sourceType: 'module',
      attachComment: false,
      createImportExpressions: true,
      plugins: ['estree', 'typescript', ...(path.endsWith('x') ? ['jsx'] : [])],
    }).program;
  } catch (error) {
    throw new Error(`${path}: ${error.message}`, { cause: error });
  }
  const file = { path, imports: new Map(), exports: new Map(), stars: [], locals: new Map(), routes: [] };
  const declare = (name, node) => {
    const lazy = lazyTarget(node);
    if (lazy) file.imports.set(name, lazy);
    else file.locals.set(name, node);
  };
  const declareAll = (node, exported) => {
    const found =
      node.type === 'VariableDeclaration'
        ? node.declarations.filter((d) => d.id.type === 'Identifier' && d.init).map((d) => [d.id.name, d.init])
        : /^(Function|Class)Declaration$/.test(node.type) && node.id
          ? [[node.id.name, node]]
          : [];
    for (const [name, init] of found) {
      declare(name, init);
      if (exported) file.exports.set(name, { local: name });
    }
  };
  for (const node of program.body) {
    if (node.importKind === 'type' || node.exportKind === 'type') continue;
    if (node.type === 'ImportDeclaration') {
      for (const spec of node.specifiers) {
        const name =
          spec.type === 'ImportSpecifier'
            ? nameOf(spec.imported)
            : spec.type === 'ImportDefaultSpecifier'
              ? 'default'
              : '*';
        if (spec.importKind !== 'type') file.imports.set(spec.local.name, { from: node.source.value, name });
      }
    } else if (node.type === 'ExportAllDeclaration') {
      file.stars.push(node.source.value);
    } else if (node.type === 'ExportNamedDeclaration') {
      if (node.declaration) declareAll(node.declaration, true);
      for (const spec of node.specifiers) {
        const name = nameOf(spec.local);
        file.exports.set(nameOf(spec.exported), node.source ? { from: node.source.value, name } : { local: name });
      }
    } else if (node.type === 'ExportDefaultDeclaration') {
      const isAlias = node.declaration.type === 'Identifier';
      const name = isAlias ? node.declaration.name : (node.declaration.id?.name ?? 'default');
      if (!isAlias) declare(name, node.declaration);
      file.exports.set('default', { local: name });
    } else {
      declareAll(node, false);
    }
  }
  if (ROUTE_CALL_RE.test(text)) file.routes = routesIn(program, text, file);
  return file;
}

/**
 * The routes of one file: `createFileRoute('/x')({ component })` of the web and
 * `createRoute({ path, component, getParentRoute })` of the console. A function
 * that hands its own parameter to `createRoute` as the component (`pageRoute` in
 * pages/admin/router.tsx) makes a route at each of its calls.
 */
function routesIn(program, text, file) {
  const routes = [];
  const makers = new Map();
  const variables = new Map();
  const functions = [];
  const add = (call, route) =>
    routes.push({ variable: variables.get(call), line: call.loc.start.line, start: call.start, ...route });
  const address = (node) =>
    node ? (typeof node.value === 'string' ? node.value : text.slice(node.start, node.end)) : 'no path';
  const optionsOf = (options) => {
    if (options?.type !== 'ObjectExpression') return { unread: true };
    const parentRoute = propertyOf(options, 'getParentRoute');
    return {
      component: propertyOf(options, 'component'),
      parent: isFunction(parentRoute) ? parentRoute.body.name : undefined,
      unread: options.properties.some((p) => p.type === 'SpreadElement') && !propertyOf(options, 'component'),
    };
  };
  walk(program, (node, parent) => {
    if (node.type === 'VariableDeclarator' && node.init) variables.set(node.init, node.id.name);
    if (isFunction(node))
      functions.push({
        node,
        name: node.id?.name ?? (parent.type === 'VariableDeclarator' ? parent.id.name : undefined),
      });
    if (node.type !== 'CallExpression') return;
    const { callee } = node;
    if (callee.type === 'CallExpression' && FILE_ROUTES.has(callee.callee.name)) {
      add(node, { at: address(callee.arguments[0]), ...optionsOf(node.arguments[0]) });
    }
    if (callee.name !== 'createRoute') return;
    const options = optionsOf(node.arguments[0]);
    const maker = functions.findLast(
      (f) =>
        f.node.start < node.start &&
        node.end <= f.node.end &&
        f.node.params.some((p) => p.name === options.component?.name),
    );
    if (options.component?.type === 'Identifier' && maker?.name) {
      const index = (value) => maker.node.params.findIndex((p) => p.name === value?.name);
      const path = propertyOf(node.arguments[0], 'path');
      makers.set(maker.name, {
        component: index(options.component),
        path: index(path),
        parent: options.parent,
        parentAt: index({ name: options.parent ?? null }),
        line: node.loc.start.line,
      });
    } else {
      add(node, {
        at: address(
          node.arguments[0]?.properties &&
            (propertyOf(node.arguments[0], 'path') ?? propertyOf(node.arguments[0], 'id')),
        ),
        ...options,
      });
    }
  });
  walk(program, (node) => {
    const maker = node.type === 'CallExpression' && makers.get(node.callee.name);
    if (maker)
      add(node, {
        at: address(node.arguments[maker.path]),
        component: node.arguments[maker.component],
        parent: maker.parentAt < 0 ? maker.parent : node.arguments[maker.parentAt]?.name,
      });
  });
  for (const [name, maker] of makers) {
    // Its calls in other files would not be seen.
    if (file.exports.has(name))
      routes.push({ at: `the routes of ${name}()`, line: maker.line, start: 0, unread: true });
  }
  return routes;
}

// ── following names through the tree ────────────────────────────────────────

/** Stands for a name of a package, also one that a file of the tree passes on: it is found, and it is no page. */
const FROM_PACKAGE = { path: '' };

function createReader({ paths, read, modules }) {
  const known = new Set(paths);
  const moduleOf = (path) => {
    if (!modules.has(path)) modules.set(path, readModule(path, read(path)));
    return modules.get(path);
  };
  /** The path an import names, with no extension; null for a package. */
  const target = (from, source) => {
    if (source.startsWith('@/')) return `src/${source.slice(2)}`;
    return source.startsWith('.') ? posix.join(posix.dirname(from), source) : null;
  };
  const fileOf = (from, source) => {
    const base = target(from, source);
    return base && EXTENSIONS.map((extension) => base + extension).find((path) => known.has(path));
  };
  /** What an import gives: a component of the tree, `FROM_PACKAGE`, or null when the tree does not have it. */
  const follow = (path, from, name, seen) =>
    target(path, from) === null ? FROM_PACKAGE : exported(fileOf(path, from), name, seen);
  /** The same for an exported name, through barrels. */
  const exported = (path, name, seen = new Set()) => {
    const key = `${path}#${name}`;
    if (!path || seen.has(key)) return null;
    seen.add(key);
    const file = moduleOf(path);
    const own = file.exports.get(name);
    if (own?.local) return declared(path, own.local, seen);
    if (own) return follow(path, own.from, own.name, seen);
    const found = file.stars.map((source) => follow(path, source, name, seen)).filter(Boolean);
    // The names of a package are not known here, so a file of the tree goes first.
    return found.find((part) => part !== FROM_PACKAGE) ?? found[0] ?? null;
  };
  /** The component behind a name that a file uses. */
  const declared = (path, name, seen = new Set()) => {
    const file = moduleOf(path);
    const imported = file.imports.get(name);
    if (imported) return follow(path, imported.from, imported.name, seen);
    const node = file.locals.get(name);
    return node ? { path, name, node } : null;
  };
  /** The template a name of this file is, or null. */
  const templateOf = (path, name) => {
    const imported = moduleOf(path).imports.get(name);
    const base = imported && target(path, imported.from);
    return base && TEMPLATE_HOME_RE.test(base) ? imported.name : null;
  };
  return { moduleOf, declared, exported, fileOf, templateOf };
}

const keyOf = ({ path, name }) => `${path}#${name}`;

/** Does a component, or a part that it draws in the layers `follow` allows, take a template? */
function takesTemplate(reader, component, follow, seen = new Set()) {
  if (seen.has(keyOf(component))) return false;
  seen.add(keyOf(component));
  for (const name of namesIn(component.node)) {
    const template = reader.templateOf(component.path, name);
    if (TEMPLATES.has(template)) return true;
    if (template) continue;
    const imported = reader.moduleOf(component.path).imports.get(name);
    if (imported && !follow.test(reader.fileOf(component.path, imported.from) ?? '')) continue;
    const part = reader.declared(component.path, name);
    if (part && (!imported || follow.test(part.path)) && takesTemplate(reader, part, follow, seen)) return true;
  }
  return false;
}

/** What a component can give back: each `return` of its own, both sides of a condition. */
function resultsOf(node) {
  const component = isFunction(node) ? node : node.arguments?.find(isFunction);
  if (!component) return [node];
  const results = [];
  const add = (value) => {
    if (value?.type === 'ConditionalExpression') [value.consequent, value.alternate].forEach(add);
    else if (value?.type === 'LogicalExpression')
      [...(value.operator === '&&' ? [] : [value.left]), value.right].forEach(add);
    else results.push(value);
  };
  if (component.body.type !== 'BlockStatement') add(component.body);
  walk(component.body, (n) => {
    if (n.type === 'ReturnStatement') add(n.argument);
    return !isFunction(n);
  });
  return results;
}

/**
 * Is `ServicePageTemplate` the whole page? It must stand in the page's own file,
 * with nothing beside it but `null` and a redirect: a page with a hand-made frame
 * and one "not found" state on this template is still off a template, and so is a
 * page that shows a shared loading state (Amendment 8, item 4).
 */
function isServicePage(reader, component, seen = new Set()) {
  if (seen.has(component.name)) return false;
  seen.add(component.name);
  let taken = false;
  for (const result of resultsOf(component.node)) {
    if (!result || (result.type === 'Literal' && !result.value) || result.name === 'undefined') continue;
    const name = result.type === 'JSXElement' ? result.openingElement.name.name : null;
    if (name === 'Navigate') continue;
    const part = name && reader.declared(component.path, name);
    const isTemplate = name && reader.templateOf(component.path, name) === SERVICE_TEMPLATE;
    if (!isTemplate && !(part?.path === component.path && isServicePage(reader, part, seen))) return false;
    taken = true;
  }
  return taken;
}

/** The parts of a route's component that can be its page, and the names whose file is not in the tree. */
function pageParts(reader, component, seen = new Set()) {
  const found = { parts: [], lost: [] };
  if (seen.has(component.name)) return found;
  seen.add(component.name);
  const drawn = drawnBy(component.node);
  const held = new Set();
  for (const name of drawn) {
    if (reader.templateOf(component.path, name)) continue;
    const imported = reader.moduleOf(component.path).imports.get(name);
    const part = reader.declared(component.path, name);
    if (imported && part) {
      if (layerOf(part.path) >= 0) {
        held.add(name);
        found.parts.push({ ...part, usedAs: name });
      }
    } else if (imported) {
      if (!ASSET_RE.test(imported.from)) found.lost.push(name);
    } else if (part) {
      const inner = pageParts(reader, part, seen);
      found.parts.push(...inner.parts);
      found.lost.push(...inner.lost);
    }
  }
  for (const part of found.parts) if (held.has(part.usedAs)) part.wraps = wrapsOne(component.node, part.usedAs, held);
  return found;
}

/** A route needs a component of the tree: one of a package is not read. */
const inTree = (part) => (part === FROM_PACKAGE ? null : part);

/** The component of a route, from the value of its `component` option; null when it is an outlet, a string says why it is not found. */
function routeComponent(reader, path, route) {
  const node = route.component;
  if (node.type === 'Identifier') {
    const imported = reader.moduleOf(path).imports.get(node.name);
    if (imported && OUTLETS.has(imported.name)) return null;
    return inTree(reader.declared(path, node.name)) ?? `${node.name} is not found`;
  }
  const lazy = lazyTarget(node);
  if (lazy)
    return (
      inTree(reader.exported(reader.fileOf(path, lazy.from), lazy.name)) ?? `${lazy.name} of ${lazy.from} is not found`
    );
  // A component written in place, or a call around one: `memo(Page)`.
  if (isFunction(node) || node.type === 'CallExpression') return { path, name: `the component of ${route.at}`, node };
  return 'its component is not a name, a lazy import or a function';
}

/** One route: `{ page, on }`, `{ why }` when its page is not found, or null when it is not a page. */
function readRoute(reader, path, route) {
  if (route.unread) return { why: 'its options or its calls are not in this file' };
  if (!route.component) return null;
  const component = routeComponent(reader, path, route);
  if (component === null) return null;
  if (typeof component === 'string') return { why: component };

  const isPart = component.path !== path && layerOf(component.path) >= 0;
  const { parts, lost } = isPart ? { parts: [component], lost: [] } : pageParts(reader, component);
  if (lost.length > 0) return { why: `${lost.join(', ')} is not found` };
  const web = parts.filter((part) => !DESKTOP_RE.test(part.path));
  if (DESKTOP_RE.test(component.path) || (parts.length > 0 && web.length === 0)) return null;
  // By the layer; in one layer, a part that wraps another one is a guard and not the page.
  const rank = (part) => layerOf(part.path) * 2 + (part.wraps ? 1 : 0);
  const page = web.toSorted((a, b) => rank(a) - rank(b))[0] ?? component;
  const draws = drawnBy(page.node);
  if (page === component && !isPart && [...OUTLETS].some((name) => namesIn(page.node).has(name))) return null;
  if (!hasJsx(page.node) && draws.every((name) => NOT_CONTENT.has(name))) return null;
  const on =
    takesTemplate(reader, page, FOLLOWED_RE) ||
    isServicePage(reader, page) ||
    (page !== component && takesTemplate(reader, component, BESIDE_PAGE_RE));
  return { page, on };
}

/**
 * Every page of a tree, with its addresses and the files of its routes, and the routes whose page is not found.
 * `paths` are the files as the routes import them (`src/...`); `read` gives the text of one.
 * `modules` keeps the parsed files by path; the replay hands in one that lasts over many trees.
 */
export function findPages(tree) {
  const paths = tree.paths.filter((path) => isCounted(path) && /\.[jt]sx?$/.test(path));
  const reader = createReader({ paths, read: tree.read, modules: tree.modules ?? new Map() });
  const pages = new Map();
  const unresolved = [];
  for (const path of paths) {
    if (DESKTOP_RE.test(path) || !ROUTE_CALL_RE.test(tree.read(path))) continue;
    const { routes } = reader.moduleOf(path);
    const drawsPage = new Map();
    for (const route of routes.toSorted((a, b) => a.start - b.start)) {
      const parent = routes.findLast(
        (r) => r.variable !== undefined && r.variable === route.parent && r.start < route.start,
      );
      // A child in the outlet of a page is a part of that page.
      const inPage = drawsPage.get(parent) === true;
      const found = inPage ? null : readRoute(reader, path, route);
      drawsPage.set(route, inPage || found?.page !== undefined);
      if (found?.why) unresolved.push({ path, line: route.line, at: route.at, why: found.why });
      if (!found?.page) continue;
      const key = keyOf(found.page);
      const page = pages.get(key) ?? {
        path: found.page.path,
        name: found.page.name,
        line: found.page.node.loc.start.line,
        at: [],
        routes: [],
        on: false,
      };
      page.at.push(route.at);
      page.routes.push(path);
      page.on ||= found.on;
      pages.set(key, page);
    }
  }
  return { pages: [...pages.values()], unresolved };
}

/**
 * The pages off a template as diagnostics for `countFindings`. `renames` gives the
 * path a file of the base has on the head: the base is read with the old paths,
 * because its routes import them, and counted under the new ones. `exceptions` is
 * scripts/page-template-exceptions.json, by the paths of the head.
 */
export function pageFindings(pages, { renames = new Map(), exceptions = {} } = {}) {
  return pages
    .filter((page) => !page.on)
    .map((page) => ({ ...page, path: renames.get(page.path) ?? page.path }))
    .filter((page) => !Object.hasOwn(exceptions, keyOf(page)))
    .map(({ path, name, line, at }) => ({
      filename: path,
      code: 'page-template-core',
      message: `[${KIND}] R-T20: ${name} (${at.join(', ')}) is a page on no page template`,
      labels: [{ span: { line } }],
    }));
}

/** Each route whose page is not found, under one line that says what to do; no lines when there is none. */
export function formatUnresolved(unresolved) {
  if (unresolved.length === 0) return [];
  return [
    `${unresolved.length} route(s) whose page the check cannot find. Write the component as a name, a lazy import or a function in the route:`,
    ...unresolved.map(({ path, line, at, why }) => `  ${path}:${line} ${at}: ${why}`),
  ];
}

/** Throws with these routes: one must not pass as "no page" (Amendment 8, item 4). */
export function requireResolved(unresolved) {
  if (unresolved.length > 0) throw new Error(formatUnresolved(unresolved).join('\n'));
}

/** Reads the exceptions: `{ "src/pages/x/ui/Page.tsx#Page": "the reason" }`. */
export function parseExceptions(text) {
  const exceptions = JSON.parse(text);
  for (const [page, reason] of Object.entries(exceptions)) {
    if (!/^src\/.+#.+$/.test(page) || typeof reason !== 'string' || reason.trim() === '') {
      throw new Error(`page-template-exceptions.json: "${page}" needs the form "src/<file>#<Component>" and a reason`);
    }
  }
  return exceptions;
}

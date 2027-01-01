import { describe, expect, it } from 'vitest';

import {
  PAGE_TEMPLATE_GUIDE,
  findPages,
  formatUnresolved,
  formatUnused,
  pageFindings,
  parseExceptions,
  requireResolved,
  requireUsed,
  unusedExceptions,
} from './page-template-core.mjs';

const treeOf = (files) => ({ paths: Object.keys(files), read: (path) => files[path] });
const ROUTE = 'src/routes/_shell/x.tsx';
const PAGE = 'src/pages/x/Page.tsx';
const TEMPLATES =
  "import { AdminPageTemplate, ListPageTemplate, ServicePageTemplate, SettingsLayoutTemplate } from '@/widgets/page-templates';";
const fileRoute = (component, imports = "import { Page } from '@/pages/x/Page';") =>
  `import { createFileRoute, Navigate, Outlet } from '@tanstack/react-router';\n${imports}\nexport const Route = createFileRoute('/_shell/x')({ component: ${component} });\n`;
const PLAIN = 'export function Page() { return <main />; }';
const ON = `${TEMPLATES}\nexport function Page() { return <ListPageTemplate />; }`;

/** The pages of a tree as `path#name` or `path#name on`. */
const pagesOf = (files) => {
  const { pages, unresolved } = findPages(treeOf(files));
  expect(unresolved).toEqual([]);
  return pages.map(({ path, name, on }) => `${path}#${name}${on ? ' on' : ''}`);
};
const whyOf = (files) => findPages(treeOf(files)).unresolved.map(({ why }) => why);
const web = (component, page = PLAIN, more = {}, imports) => ({
  [ROUTE]: fileRoute(component, imports),
  [PAGE]: page,
  ...more,
});

describe('findPages, the page of a route', () => {
  it('finds the component of a web route, with its address and its line', () => {
    expect(findPages(treeOf(web('Page', `\n${PLAIN}`)))).toEqual({
      pages: [{ path: PAGE, name: 'Page', line: 2, at: ['/_shell/x'], routes: [ROUTE], on: false }],
      unresolved: [],
    });
  });

  it.each([
    ['a barrel', { 'src/pages/x/index.ts': "export { Page } from './Page';" }, "import { Page } from '@/pages/x';"],
    [
      'a star barrel',
      {
        'src/pages/x/index.ts': "export * from './Other'; export * from './Page';",
        'src/pages/x/Other.tsx': 'export const other = 1;',
      },
      "import { Page } from '@/pages/x';",
    ],
    [
      'a barrel that imports first',
      { 'src/pages/x/index.ts': "import { Page } from './Page'; export { Page as X };" },
      "import { X as Page } from '../../pages/x';",
    ],
    ['a lazy import', {}, "const Page = lazy(() => import('@/pages/x/Page').then((m) => ({ default: m.Page })));"],
    ['a lazy route component', {}, "const Page = lazyRouteComponent(() => import('@/pages/x/Page'), 'Page');"],
    [
      'a lazy import with its key in quotes',
      {},
      "const Page = lazy(() => import('@/pages/x/Page').then((m) => ({ 'default': m['Page'] })));",
    ],
    [
      'a lazy import that takes the name apart',
      {},
      "const Page = lazy(() => import('@/pages/x/Page').then(({ Page: Shown }) => ({ default: Shown })));",
    ],
    [
      'a lazy import that takes the name apart with more beside it',
      {},
      "const Page = lazy(() => import('@/pages/x/Page').then(({ Page, parts: { Row }, ...rest }) => ({ default: Page })));",
    ],
    [
      'a lazy import that waits for the file',
      {},
      "const Page = lazy(async () => { const { Page } = await import('@/pages/x/Page'); return { default: Page }; });",
    ],
  ])('follows %s', (_, more, imports) => {
    expect(pagesOf(web('Page', PLAIN, more, imports))).toEqual([`${PAGE}#Page`]);
  });

  it.each([
    ['export default function Page() { return <main />; }', 'Page'],
    ['export default () => <main />;', 'default'],
    ['const Page = () => <main />; export default Page;', 'Page'],
    ['export default class Page extends Component { render() { return <main />; } }', 'Page'],
  ])('follows a default export: %s', (page, name) => {
    const found = pagesOf(web("lazyRouteComponent(() => import('@/pages/x/Page'))", page, {}, ''));
    expect(found).toEqual([`${PAGE}#${name}`]);
  });

  it('parses a file once for many trees, when it is given the parsed files', () => {
    const modules = new Map();
    const files = web('Page');
    const first = findPages({ ...treeOf(files), modules });
    const parsed = modules.get(PAGE);
    expect(findPages({ ...treeOf(files), modules })).toEqual(first);
    expect(modules.get(PAGE)).toBe(parsed);
  });

  it('reads an option with its name in quotes', () => {
    const files = web('Page');
    files[ROUTE] = files[ROUTE].replace('{ component:', "{ 'component':");
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it('counts two addresses of one component once, and two pages of one file twice', () => {
    const files = web('Page', `${PLAIN} export const Second = () => <main />;`, {
      'src/routes/_shell/y.tsx': fileRoute('Page'),
      'src/routes/_shell/z.tsx': fileRoute('Second', "import { Second } from '@/pages/x/Page';"),
    });
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`, `${PAGE}#Second`]);
    expect(findPages(treeOf(files)).pages[0].at).toHaveLength(2);
  });

  it('takes a component written in the route, or handed to a call', () => {
    expect(pagesOf(web('() => <main />'))).toEqual([`${ROUTE}#the component of /_shell/x`]);
    expect(pagesOf(web('() => <Page />'))).toEqual([`${PAGE}#Page`]);
    expect(pagesOf(web('memo(Page)'))).toEqual([`${PAGE}#Page`]);
  });

  it('follows an alias, a name in quotes and a file with a namespace import', () => {
    expect(
      pagesOf(
        web(
          'Alias',
          PLAIN,
          {},
          "import * as React from 'react'; import { Page } from '@/pages/x/Page'; const Alias = Page;",
        ),
      ),
    ).toEqual([`${PAGE}#Page`]);
    const quoted = `const Page = () => <main />; export { Page as 'the page' };`;
    expect(pagesOf(web('Page', quoted, {}, "import { 'the page' as Page } from '@/pages/x/Page';"))).toEqual([
      `${PAGE}#Page`,
    ]);
  });

  it('takes the wrapper as the page, when it draws no part of a page layer', () => {
    const files = web(
      'Wiki',
      PLAIN,
      { 'src/widgets/wiki/Tree.tsx': 'export const Tree = () => <nav />;' },
      "import { Tree } from '@/widgets/wiki/Tree';",
    );
    files[ROUTE] += 'function Wiki() { return <main><Tree /></main>; }';
    expect(pagesOf(files)).toEqual([`${ROUTE}#Wiki`]);
  });

  it('takes a widget that a route draws as the page', () => {
    const files = web(
      'Wiki',
      PLAIN,
      { 'src/widgets/wiki/Wiki.tsx': 'export const Wiki = () => <main />;' },
      "import { Wiki } from '@/widgets/wiki/Wiki';",
    );
    expect(pagesOf(files)).toEqual(['src/widgets/wiki/Wiki.tsx#Wiki']);
  });

  it('reads past types, assets and names in capitals', () => {
    const imports = `import type { Kind } from './kind'; import { type Row, Page } from '@/pages/x/Page'; import Logo from './logo.svg?react'; import { TAB } from '@/pages/x/tab';
      export type { Kind }; export type Pair = [Row]; interface Props { readonly row: Row }`;
    const files = web('Shell', PLAIN, { 'src/pages/x/tab.ts': "export const TAB = <string>'a';" }, imports);
    files[ROUTE] += 'function Shell({ row }: Props) { return <><Logo /><Page {...open(TAB)} row={row as Row} /></>; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });
});

describe('findPages, a route that draws several parts', () => {
  const GUARD = { 'src/features/access/Guard.tsx': 'export const Guard = ({ children }) => <>{children}</>;' };
  const guard = "import { Guard } from '@/features/access/Guard'; import { Page } from '@/pages/x/Page';";

  it('takes the page and not the guard of a lower layer', () => {
    const files = web('Guarded', PLAIN, GUARD, guard);
    files[ROUTE] += 'function Guarded() { return <Guard><Page /></Guard>; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it('takes a page with a name in capitals', () => {
    const imports = "import { Guard } from '@/features/access/Guard'; import { FAQ } from '@/pages/x/Page';";
    const files = web('Guarded', 'export const FAQ = () => <main />;', GUARD, imports);
    files[ROUTE] += 'function Guarded() { return <Guard><FAQ /></Guard>; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#FAQ`]);
  });

  it('takes the part inside, when a guard is in the same layer', () => {
    const files = web(
      'Guarded',
      `${PLAIN} export const Gate = ({ children }) => <>{children}</>;`,
      {},
      "import { Gate, Page } from '@/pages/x/Page';",
    );
    files[ROUTE] += 'function Guarded() { return <><Gate><Page /></Gate><Outlet /></>; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it('takes the page and not a part of a lower layer beside it', () => {
    const files = web('Guarded', PLAIN, GUARD, guard);
    files[ROUTE] += 'function Guarded() { return <><Guard /><Page /></>; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it.each([
    ['in a fallback', '<Suspense fallback={<Wait />}><Page /></Suspense>'],
    ['in a prop of a guard', '<Gate fallback={<Wait />}><Page /></Gate>'],
  ])('does not take a part %s for the page', (_, jsx) => {
    const files = web(
      'Shell',
      `export const Wait = () => <p />; export const Gate = ({ children }) => <>{children}</>; ${PLAIN}`,
      {},
      "import { Gate, Page, Wait } from '@/pages/x/Page';",
    );
    files[ROUTE] += `const Shell = () => ${jsx};`;
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it.each([
    ['a hook', 'const form = useForm(Schema); return <Page form={form} />;'],
    ['a call in a callback', 'const rows = useMemo(() => parse(Schema), []); return <Page rows={rows} />;'],
  ])('does not take the argument of %s for the page', (_, body) => {
    const schema = { 'src/pages/x/Schema.ts': 'export const Schema = object({});' };
    const imports = "import { Schema } from '@/pages/x/Schema'; import { Page } from '@/pages/x/Page';";
    const files = web('Shell', PLAIN, schema, imports);
    files[ROUTE] += `function Shell() { ${body} }`;
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it.each([
    'const Shell = memo(Page);',
    'const Shell = withRules(rules)(memo(Page)) as Shown;',
    'function Shell() { return createElement(Page); }',
    'const Shell = () => <Suspense>{React.createElement(Page)}</Suspense>;',
    'const Shell = () => (ready ? draw(Page) : null);',
  ])('takes the page that a call draws: %s', (shell) => {
    const files = web('Shell');
    files[ROUTE] += shell;
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  const TWO = `${TEMPLATES} export const Old = () => <main />; export const New = () => <ListPageTemplate />;`;
  const two = (shell, page = TWO) => {
    const files = web('Shell', page, GUARD, `${guard.split(';')[0]}; import { Old, New } from '@/pages/x/Page';`);
    files[ROUTE] += shell;
    return pagesOf(files).sort();
  };

  it.each([
    ['a condition', 'const Shell = () => (flag ? <New /> : <Old />);'],
    ['a condition in a guard', 'const Shell = () => <Guard>{flag ? <New /> : <Old />}</Guard>;'],
    ['an early return', 'function Shell() { if (flag) return <New />; return <Old />; }'],
    ['a fallback', 'const Shell = () => (flag && <New />) || <Old />;'],
    ['a fallback in a guard', 'const Shell = () => <Guard>{(flag && <New />) || <Old />}</Guard>;'],
    [
      'a variable',
      'function Shell() { let body; if (flag) { body = <New />; } else { body = <Old />; } return <p>{body}</p>; }',
    ],
    [
      'two wrappers',
      'const Shell = () => (flag ? <First /> : <Last />); const First = () => <New />; const Last = () => <Old />;',
    ],
    ['a wrapper inside', 'const Shell = () => <Inner />; const Inner = () => (flag ? <New /> : <Old />);'],
  ])('takes both pages that %s chooses between', (_, shell) => {
    expect(two(shell)).toEqual([`${PAGE}#New on`, `${PAGE}#Old`]);
  });

  it('takes one page of two that stand together, and one page chosen twice', () => {
    expect(two('const Shell = () => <><Old /><New /></>;')).toEqual([`${PAGE}#Old`]);
    expect(two('const Shell = () => (flag ? <Old /> : <><Old /><New /></>);')).toEqual([`${PAGE}#Old`]);
    expect(
      two(
        'const Shell = () => (flag ? <First /> : <Last />); const First = () => <Old />; const Last = () => <Old />;',
      ),
    ).toEqual([`${PAGE}#Old`]);
  });

  it('takes a page that stands on the other side of a redirect', () => {
    const moved = `${TWO.replace('<ListPageTemplate />', '<Navigate />')}`;
    expect(two('const Shell = () => (flag ? <New /> : <Old />);', moved)).toEqual([`${PAGE}#Old`]);
  });

  it('counts a template around one of two pages for that page only', () => {
    const files = web(
      'Shell',
      `${PLAIN} export const Old = () => <main />;`,
      {},
      `${TEMPLATES} import { Old, Page } from '@/pages/x/Page';`,
    );
    files[ROUTE] += 'const Shell = () => (flag ? <ListPageTemplate><Page /></ListPageTemplate> : <Old />);';
    expect(pagesOf(files).sort()).toEqual([`${PAGE}#Old`, `${PAGE}#Page on`]);
  });

  it('looks through a wrapper of the route file, also one that draws itself', () => {
    const files = web('Outer');
    files[ROUTE] +=
      'function Outer() { return <Inner />; } function Inner({ deep }) { return deep ? <Inner /> : <Page />; }';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });
});

describe('findPages, what is not a page', () => {
  const nothing = (files) => expect(pagesOf(files)).toEqual([]);

  it('skips a route with no component and an outlet', () => {
    nothing({ [ROUTE]: "export const Route = createFileRoute('/_shell/x')({ beforeLoad: go });" });
    nothing(web('Outlet', PLAIN, {}, ''));
  });

  it('skips a redirect and the shared states of a route, and keeps a page that draws more', () => {
    nothing(
      web('Page', "import { TAB } from './tab'; export const Page = () => <Navigate {...to(TAB)} />;", {
        'src/pages/x/tab.ts': 'export const TAB = 1;',
      }),
    );
    nothing(web('Page', 'export function Page() { useEffect(go, []); return null; }'));
    nothing(web('Wait', PLAIN, {}, 'const Wait = () => <RoutePending />;'));
    expect(pagesOf(web('Page', 'export const Page = () => <p><Navigate /></p>;'))).toEqual([`${PAGE}#Page`]);
    expect(pagesOf(web('Page', 'export const Page = () => createElement(Body);'))).toEqual([`${PAGE}#Page`]);
  });

  it('skips a frame around an outlet that is not in a page layer', () => {
    nothing(web('Menu', PLAIN, {}, 'const Menu = () => <nav><Outlet /></nav>;'));
    nothing(web('Menu', PLAIN, {}, 'const Menu = () => <Frame body={<Outlet />} />;'));
  });

  it('skips a desktop screen, and the web page beside it stays', () => {
    const desktop = {
      'src/widgets/desktop-shell/ui/Screen.tsx': 'export const Screen = () => <main />;',
      'src/pages/workspace/Work.tsx': 'export const Work = () => <main />;',
    };
    nothing(web('Screen', PLAIN, desktop, "import { Screen } from '@/widgets/desktop-shell/ui/Screen';"));
    nothing({
      ...web('Work', PLAIN, desktop, "import { Work } from '@/pages/workspace/Work'; const both = () => <Work />;"),
    });
    nothing({ 'src/entries/desktop/harness.tsx': 'createRoute({ path: "/x", component: () => <main /> });' });
    nothing({
      ...web('Both', PLAIN, desktop, "import { Work } from '@/pages/workspace/Work'; const Both = () => <Work />;"),
    });
    expect(
      pagesOf(
        web(
          'Both',
          PLAIN,
          desktop,
          "import { Work } from '@/pages/workspace/Work'; import { Page } from '@/pages/x/Page'; const Both = () => (native ? <Work /> : <Page />);",
        ),
      ),
    ).toEqual([`${PAGE}#Page`]);
  });

  it('skips a frame that draws a part of a folder with no count', () => {
    const vendor = { 'src/widgets/support-assistant/vendor/Help.tsx': 'export const Help = () => <aside />;' };
    const imports = "import { Help } from '@/widgets/support-assistant/vendor/Help';";
    nothing(web('Shell', PLAIN, vendor, `${imports} const Shell = () => <><Help /><Outlet /></>;`));
  });

  it('skips tests and stories', () => {
    nothing({
      'src/pages/x/x.test.tsx': fileRoute('() => <main />', ''),
      'src/pages/x/x.stories.tsx': fileRoute('() => <main />', ''),
    });
  });
});

describe('findPages, the routes of the console', () => {
  const ROUTER = 'src/pages/admin/router.tsx';
  const console_ = (routes) => ({
    [ROUTER]: `import { A, B, C } from './pages';\nconst rootRoute = createRootRoute({ component: AdminLayout });\n${routes}`,
    'src/pages/admin/pages.tsx':
      'export const A = () => <main><Outlet /></main>; export const B = () => <main />; export const C = () => <main />;',
  });
  const at = (files) => findPages(treeOf(files)).pages.map((page) => `${page.at} ${page.name}`);

  it('reads createRoute and a function that makes routes', () => {
    const files =
      console_(`const pageRoute = (path: string, component: typeof A) => createRoute({ getParentRoute: () => rootRoute, path, component });
      const a = pageRoute('/a', A); const b = createRoute({ getParentRoute: () => rootRoute, path: PATHS.b, component: B }); createRoute({ id: 'c', component: C });`);
    expect(at(files)).toEqual(['/a A', 'PATHS.b B', 'c C']);
  });

  it.each([
    [
      'takes one object',
      "const make = ({ path, component: shown }: Options) => createRoute({ path, component: shown }); make({ path: '/a', component: A }); make({ component: B, path: '/b' });",
    ],
    [
      'has a default',
      "const make = (path, component = B) => createRoute({ path, component }); make('/a', A); make('/b');",
    ],
    [
      'has a default in its object',
      "function make({ path, component = B } = {}) { return createRoute({ path, component }); } make({ path: '/a', component: A }); make({ path: '/b' });",
    ],
    [
      'hands on the rest of its object',
      "const make = ({ path, component, ...rest }) => createRoute({ getParentRoute: () => rootRoute, path, component, ...rest }); make({ path: '/a', component: A }); make({ path: '/b', component: B });",
    ],
  ])('reads a function that makes routes and %s', (_, routes) => {
    expect(at(console_(routes))).toEqual(['/a A', '/b B']);
  });

  it('reads a function that makes routes and writes the address itself', () => {
    const routes = "const home = (component) => createRoute({ path: '/home', component }); home(A);";
    expect(at(console_(routes))).toEqual(['/home A']);
  });

  it.each([
    [
      'a method',
      "const make = { page(path, component) { return createRoute({ path, component }); } }; make.page('/a', A);",
    ],
    ['a list', 'Object.entries(PAGES).map(([path, component]) => createRoute({ path, component }));'],
    ['a function with no name', 'export default (path, component) => createRoute({ path, component });'],
    [
      'the rest of the arguments',
      "const make = (path, ...[component]) => createRoute({ path, component }); make('/a', A);",
    ],
    [
      'a key that is made on the way',
      "const make = ({ path, [KEY]: component }) => createRoute({ path, component }); make({ path: '/a', shown: A });",
    ],
  ])('names a route whose component comes from %s', (_, routes) => {
    expect(whyOf(console_(routes))).toEqual([
      'its component is a parameter of a function that the check does not follow',
    ]);
  });

  it.each([
    ['with a spread', 'make(...options);'],
    ['with a variable for its object', 'makeOne(options);'],
    ['with a spread in its object', "makeOne({ path: '/a', ...options });"],
    ['by another function', 'list.map(make);'],
  ])('names a maker of routes that is called %s', (_, call) => {
    const makers =
      'const make = (path, component) => createRoute({ path, component }); const makeOne = ({ path, component }) => createRoute({ path, component });';
    expect(whyOf(console_(`${makers} ${call}`))).toEqual(['its options or its calls are not in this file']);
  });

  it('does not take the default of a parameter for the parameter', () => {
    const files = console_(
      "const add = (parent = A) => createRoute({ getParentRoute: () => rootRoute, path: '/a', component: A });",
    );
    expect(at(files)).toEqual(['/a A']);
  });

  it('skips a child that is written above its page, and one whose parent comes from a return', () => {
    const files = console_(`const leaf = createRoute({ getParentRoute: () => tab, path: '/$id', component: C });
      const tab = createRoute({ getParentRoute() { return parent; }, path: '/t', component: B });
      const parent = createRoute({ getParentRoute: () => rootRoute, path: '/a', component: A });`);
    expect(at(files)).toEqual(['/a A']);
  });

  it('reads routes that are parents of each other', () => {
    const files = console_(`const one = createRoute({ getParentRoute: () => two, path: '/a', component: A });
      const two = createRoute({ getParentRoute: () => one, path: '/b' });`);
    expect(at(files)).toEqual(['/a A']);
  });

  it('counts a web route under the address of another one: its outlet can take the place of that page', () => {
    const files = web(
      'List',
      `${PLAIN} export const List = () => <main />;`,
      {
        'src/routes/_shell/x.$id.tsx': fileRoute('Page').replace("'/_shell/x'", "'/_shell/x/$id'"),
      },
      "import { List } from '@/pages/x/Page'; import { ExclusiveOutlet } from '../-ui/ExclusiveOutlet';",
    );
    expect(pagesOf(files).sort()).toEqual([`${PAGE}#List`, `${PAGE}#Page`]);
  });

  it('skips a child in the outlet of a page, and its children', () => {
    const files = console_(`function tabs(rootRoute) {
      const parent = createRoute({ getParentRoute: () => rootRoute, path: '/a', component: A });
      const tab = createRoute({ getParentRoute: () => parent, path: '/', component: B });
      createRoute({ getParentRoute: () => tab, path: '/$id', component: C }); }`);
    expect(at(files)).toEqual(['/a A']);
  });

  it('skips a child whose maker takes the parent, and counts it under the root', () => {
    const files =
      console_(`const make = (parent, path, component) => createRoute({ getParentRoute: () => parent, path, component });
      const a = make(rootRoute, '/a', A); const tab = make(a, '/tab', B); const c = make(rootRoute, '/c', C);`);
    expect(at(files)).toEqual(['/a A', '/c C']);
  });

  it('counts a child of a route that draws no page', () => {
    const files = console_(`const group = createRoute({ getParentRoute: () => rootRoute, id: 'group' });
      createRoute({ getParentRoute: () => group, path: '/b', component: B }); createRoute({ component: C });`);
    expect(at(files)).toEqual(['/b B', 'no path C']);
  });
});

describe('findPages, a route whose page is not found', () => {
  it.each([
    ['a name with no import', web('Lost'), 'Lost is not found'],
    [
      'a file that is not in the tree',
      web('Gone', PLAIN, {}, "import { Gone } from '@/pages/gone';"),
      'Gone is not found',
    ],
    ['a name its file does not export', web('Page', 'export const Other = 1;'), 'Page is not found'],
    [
      'a barrel that goes in a circle',
      web(
        'Page',
        PLAIN,
        { 'src/pages/x/index.ts': "export { Page } from './index';" },
        "import { Page } from '@/pages/x';",
      ),
      'Page is not found',
    ],
    [
      'a lazy import of a file that is gone',
      web("lazyRouteComponent(() => import('./gone'), 'Page')"),
      'Page of ./gone is not found',
    ],
    [
      'a lazy import whose name is made on the way',
      web(
        "lazy(async () => { const m = await import('@/pages/x/Page'); const Shown = memo(m.Page); return { default: Shown }; })",
      ),
      'default of @/pages/x/Page is not found',
    ],
    ['a choice of two', web('flag ? Page : Other'), 'its component is not a name, a lazy import or a function'],
    [
      'options from a variable',
      { [ROUTE]: "export const Route = createFileRoute('/_shell/x')(options);" },
      'its options or its calls are not in this file',
    ],
    [
      'options with a spread',
      { [ROUTE]: "export const Route = createFileRoute('/_shell/x')({ ...options });" },
      'its options or its calls are not in this file',
    ],
    [
      'createRoute with a variable',
      { [ROUTE]: 'createRoute(options);' },
      'its options or its calls are not in this file',
    ],
    [
      'an exported maker of routes',
      { [ROUTE]: 'export const make = (path, component) => createRoute({ path, component });' },
      'its options or its calls are not in this file',
    ],
  ])('names %s', (_, files, why) => {
    expect(whyOf(files)).toEqual([why]);
  });

  it('names a lost part of a wrapper and not the guard beside it', () => {
    const files = web('Shell', PLAIN, {}, "import { Page } from '@/pages/x/Page'; import { Gone } from './gone';");
    files[ROUTE] += 'const Shell = () => <Page><Gone /></Page>;';
    expect(whyOf(files)).toEqual(['Gone is not found']);
  });

  it.each([
    ["export { Trans } from 'react-i18next';"],
    ["import { Trans } from 'react-i18next'; export { Trans };"],
    ["export * from 'react-i18next';"],
  ])('does not name a part that a file of the tree takes from a package: %s', (barrel) => {
    const imports = "import { Trans } from '@/shared/lib'; import { Page } from '@/pages/x/Page';";
    const files = web('Shell', PLAIN, { 'src/shared/lib/index.ts': barrel }, imports);
    files[ROUTE] += 'const Shell = () => <><Trans /><Page /></>;';
    expect(pagesOf(files)).toEqual([`${PAGE}#Page`]);
  });

  it('finds a page in a barrel that also gives a whole package', () => {
    const barrel = { 'src/pages/x/index.ts': "export * from 'react-i18next'; export * from './Page';" };
    expect(pagesOf(web('Page', PLAIN, barrel, "import { Page } from '@/pages/x';"))).toEqual([`${PAGE}#Page`]);
  });

  it('names a page that is a component of a package', () => {
    expect(whyOf(web('Trans', PLAIN, {}, "import { Trans } from 'react-i18next';"))).toEqual(['Trans is not found']);
  });

  it('throws with every such route, and with the file that does not parse', () => {
    expect(formatUnresolved([])).toEqual([]);
    expect(() => requireResolved([])).not.toThrow();
    expect(() => requireResolved(findPages(treeOf(web('Lost'))).unresolved)).toThrow(
      `${ROUTE}:3 /_shell/x: Lost is not found`,
    );
    expect(() => findPages(treeOf(web('Page', 'export const = ;')))).toThrow(PAGE);
  });
});

describe('findPages, a page on a template', () => {
  const isOn = (files) => findPages(treeOf(files)).pages[0].on;

  it('sees the template in the page, in a part and in a part of a widget', () => {
    expect(isOn(web('Page', ON))).toBe(true);
    expect(
      isOn(web('Page', `${TEMPLATES} export const Page = () => <Body />; const Body = () => <AdminPageTemplate />;`)),
    ).toBe(true);
    const widget = { 'src/widgets/wiki/Wiki.tsx': `${TEMPLATES} export const Wiki = () => <ListPageTemplate />;` };
    expect(
      isOn(web('Page', "import { Wiki } from '@/widgets/wiki/Wiki'; export const Page = () => <Wiki />;", widget)),
    ).toBe(true);
  });

  it('does not take an import with no use, a type, a prop name or the menu of Settings for a template', () => {
    expect(isOn(web('Page', `${TEMPLATES} ${PLAIN}`))).toBe(false);
    expect(
      isOn(
        web(
          'Page',
          `${TEMPLATES} export function Page(p: Props<typeof ListPageTemplate>) { return <main ListPageTemplate={p.ListPageTemplate} {...{ ListPageTemplate: 1 }} />; }`,
        ),
      ),
    ).toBe(false);
    expect(isOn(web('Page', `${TEMPLATES} export const Page = () => <SettingsLayoutTemplate />;`))).toBe(false);
  });

  it('answers for each page of a file, and for pages that draw each other', () => {
    const files = web(
      'Page',
      `${TEMPLATES} export const Page = () => <main />; export const Second = () => <ListPageTemplate />;`,
    );
    expect(isOn(files)).toBe(false);
    expect(isOn(web('Page', 'export const Page = () => <Body />; const Body = () => <p><Page /></p>;'))).toBe(false);
  });

  it('does not look into features and shared, which cannot take a template', () => {
    const feature = { 'src/features/f/Part.tsx': `${TEMPLATES} export const Part = () => <ListPageTemplate />;` };
    expect(
      isOn(web('Page', "import { Part } from '@/features/f/Part'; export const Page = () => <Part />;", feature)),
    ).toBe(false);
  });

  it('sees the template around the page in the route file, and not a service template there', () => {
    const wrap = (template) => {
      const files = web('Framed', PLAIN, {}, `${TEMPLATES} import { Page } from '@/pages/x/Page';`);
      files[ROUTE] += `const Framed = () => <${template}><Page /></${template}>;`;
      return isOn(files);
    };
    expect(wrap('ListPageTemplate')).toBe(true);
    expect(wrap('ServicePageTemplate')).toBe(false);
  });

  it.each([
    ['the whole page', 'export const Page = () => <ServicePageTemplate />;', true],
    [
      'the page with a redirect and null',
      'export function Page() { if (a) return null; if (b) return undefined; if (c) return; if (d) return <Navigate />; const f = () => { return <p />; }; return e && <ServicePageTemplate />; }',
      true,
    ],
    [
      'both sides of a condition',
      'export const Page = () => (a ? <ServicePageTemplate /> : b || <Body />); const Body = () => <ServicePageTemplate />;',
      false,
    ],
    [
      'a part of the same file',
      'export const Page = memo(() => (a ? <ServicePageTemplate /> : <Body />)); const Body = () => <ServicePageTemplate />;',
      true,
    ],
    [
      'one state of a page',
      'export function Page() { if (a) return <ServicePageTemplate />; return <main />; }',
      false,
    ],
    ['a page that draws only itself', 'export const Page = () => <Page />;', false],
    ['a class', 'export class Page extends Component { render() { return <ServicePageTemplate />; } }', false],
  ])('ServicePageTemplate as %s', (_, page, on) => {
    expect(isOn(web('Page', `${TEMPLATES} ${page}`))).toBe(on);
  });

  it('does not take a service template of another file', () => {
    const shared = {
      'src/routes/-ui/Pending.tsx': `${TEMPLATES} export const Pending = () => <ServicePageTemplate />;`,
    };
    expect(
      isOn(
        web('Page', "import { Pending } from '@/routes/-ui/Pending'; export const Page = () => <Pending />;", shared),
      ),
    ).toBe(false);
  });
});

describe('pageFindings', () => {
  const pages = findPages(
    treeOf(
      web('Page', PLAIN, {
        'src/routes/y.tsx': fileRoute('Second', "import { Second } from '@/pages/y/Second';"),
        'src/pages/y/Second.tsx': `${TEMPLATES} export const Second = () => <ListPageTemplate />;`,
      }),
    ),
  ).pages;

  it('gives a page off a template as a diagnostic, under the path of the head', () => {
    const renames = new Map([[PAGE, 'src/pages/z/Page.tsx']]);
    expect(pageFindings(pages, { renames })).toEqual([
      {
        filename: 'src/pages/z/Page.tsx',
        code: 'page-template-core',
        message: '[page-off-template] R-T20: Page (/_shell/x) is a page on no page template',
        labels: [{ span: { line: 1 } }],
      },
    ]);
  });

  it('leaves out a page of the list of exceptions', () => {
    expect(pageFindings(pages)).toHaveLength(1);
    expect(pageFindings(pages, { exceptions: { [`${PAGE}#Page`]: 'has two title rows' } })).toEqual([]);
  });

  it('reads the exceptions, each with a reason', () => {
    expect(parseExceptions(`{ "${PAGE}#Page": "has two title rows" }`)).toEqual({
      [`${PAGE}#Page`]: 'has two title rows',
    });
    for (const bad of [`{ "${PAGE}#Page": " " }`, `{ "${PAGE}": "why" }`, `{ "${PAGE}#Page": 1 }`]) {
      expect(() => parseExceptions(bad)).toThrow('and a reason');
    }
  });

  it('names the file of exceptions that is not a list of pages', () => {
    for (const bad of ['null', '[]', '"why"', '1', '{']) {
      expect(() => parseExceptions(bad)).toThrow('page-template-exceptions.json');
    }
  });

  it('names an exception that no page needs: its page is gone, or is on a template', () => {
    const gone = 'src/pages/gone/Page.tsx#Page';
    const on = 'src/pages/y/Second.tsx#Second';
    const exceptions = { [`${PAGE}#Page`]: 'has two title rows', [gone]: 'why', [on]: 'why' };
    expect(unusedExceptions(exceptions, pages)).toEqual([gone, on]);
    const moved = new Map([[PAGE, 'src/pages/gone/Page.tsx']]);
    expect(unusedExceptions(exceptions, pages, moved)).toEqual([`${PAGE}#Page`, on]);
    expect(formatUnused([])).toEqual([]);
    expect(() => requireUsed([])).not.toThrow();
    expect(() => requireUsed([gone])).toThrow(gone);
  });

  it('names each template in the guide', () => {
    for (const name of ['Admin', 'List', 'Settings', 'Work', 'Editor', 'Service']) {
      expect(PAGE_TEMPLATE_GUIDE.join('\n')).toContain(`  ${name}PageTemplate `);
    }
  });
});

/**
 * One page frame for the console (issue 4789): title, description, tabs,
 * content. The strip of an item that spans pages (`../AdminItemTabs`) stands
 * under the title of every page it links, not above it. A page claims the
 * strip with `useItemTabs()` (or `<ItemTabsHere />`); one that does not leaves
 * the outlet to draw it above the title.
 *
 * The scan reads the paths of every strip, finds the component each route
 * mounts, and requires the claim in its file. A page behind a shared frame
 * that claims for it is listed with the frame.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

const ADMIN_DIR = join(process.cwd(), 'src/pages/admin');
const read = (file: string): string => readFileSync(join(ADMIN_DIR, file), 'utf8');

/** Strip pages that still sit above their title, with the issue that moves them. */
const UNTIL_4788: readonly string[] = [];

function stripPaths(): string[] {
  return [...read('AdminItemTabs.tsx').matchAll(/path: '(\/[^']+)'/gu)].map((match) => match[1] as string);
}

function componentFile(path: string): string | undefined {
  const router = read('router.tsx');
  const name =
    new RegExp(`pageRoute\\('${path}',\\s*(\\w+)\\)`, 'u').exec(router)?.[1] ??
    new RegExp(`path: '${path}',[^}]*?component: (\\w+)`, 'u').exec(router)?.[1];
  if (name === undefined) {
    const inline = new RegExp(
      `pageRoute\\('${path}',\\s*lazyRouteComponent\\(\\(\\) => import\\('\\./(\\w+)'\\)`,
      'u',
    ).exec(router)?.[1];
    return inline === undefined ? undefined : `${inline}.tsx`;
  }
  const file = new RegExp(`const ${name} = lazyRouteComponent\\(\\s*\\(\\) => import\\('\\./(\\w+)'\\)`, 'u').exec(
    router,
  )?.[1];
  return file === undefined ? undefined : `${file}.tsx`;
}

describe('the item tab strip stands under the title', () => {
  const paths = stripPaths();

  it('reads the strips', () => {
    expect(paths.length).toBeGreaterThan(15);
  });

  it.each(paths)('%s claims it', (path) => {
    if (UNTIL_4788.includes(path)) return;
    const file = componentFile(path);
    expect(file, `no component found for ${path}`).toBeDefined();
    const source = read(file as string);
    expect(source, `${file} draws no strip of its own place`).toMatch(/useItemTabs\(|<ItemTabsHere \/>/u);
  });
});

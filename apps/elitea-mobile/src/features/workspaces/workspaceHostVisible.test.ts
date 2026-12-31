/**
 * F1: with two or more workspaces the user always sees which workspace a list belongs to
 * (docs/design.md). The bar of these tabs does not name it (Chats and Marketplace have no title, a
 * large title is the plain screen name), so each must (1) be rooted in a scroll view that adjusts
 * its content inset and (2) show the host in the list: WorkspacePill.
 */
declare const __dirname: string;
const fs = require('fs') as { readFileSync(path: string, encoding: 'utf8'): string; readdirSync(path: string): string[]; existsSync(path: string): boolean };
const path = require('path') as { join(...parts: string[]): string };

const TABS = path.join(__dirname, '../../app/(app)/(tabs)');
/** Tab roots whose scroll view lives in a shared view: the tag the route renders, and its file. */
const SHARED_VIEWS: Record<string, string> = {
  '<ConversationList': '../chats/ConversationList.tsx',
  '<DiscoverView': '../discover/DiscoverView.tsx',
  '<SearchView': '../chats/ConversationList.tsx',
};

const roots = fs
  .readdirSync(TABS)
  .filter((dir) => fs.existsSync(path.join(TABS, dir, '_layout.tsx')))
  .filter((dir) => fs.readFileSync(path.join(TABS, dir, '_layout.tsx'), 'utf8').match(/(largeTitle|untitledTab)Options\(/));

describe('list tabs keep the workspace host on screen (F1)', () => {
  it('finds the list tabs', () => {
    expect(roots).toEqual(expect.arrayContaining(['chats', 'discover', 'search']));
  });

  it.each(roots)('%s is rooted in an inset-adjusting scroll view and shows the host', (dir) => {
    const source = fs.readFileSync(path.join(TABS, dir, 'index.tsx'), 'utf8');
    // A list drawn by a shared view (the tab and its preview, D2) has its scroll view there.
    const shared = Object.entries(SHARED_VIEWS).find(([tag]) => source.includes(tag));
    const scroller = shared ? fs.readFileSync(path.join(__dirname, shared[1]), 'utf8') : source;
    expect(scroller).toMatch(/contentInsetAdjustmentBehavior="automatic"/);
    expect(source).toMatch(/<WorkspacePill\s*\/>/);
  });
});

import { closeSheets, noteStack, sheetsOnTop, stackRoutes } from '@/linking/openSheets';

const mockDismiss = jest.fn();
jest.mock('expo-router', () => ({ router: { dismiss: (n: number) => mockDismiss(n) } }));

const routes = (...names: string[]) => names.map((name) => ({ name }));

it('counts only the sheets on top', () => {
  expect(sheetsOnTop(routes('(tabs)', 'c/[id]', 'new', 'projects'))).toBe(2);
  expect(sheetsOnTop(routes('(tabs)', 'new', 'c/[id]'))).toBe(0);
  expect(sheetsOnTop([])).toBe(0);
});

it('closes them once, and never a chat', () => {
  noteStack(stackRoutes({ state: { routes: routes('(tabs)', 'c/[id]', 'workspaces') } }));
  closeSheets();
  closeSheets();
  expect(mockDismiss.mock.calls).toEqual([[1]]);
  expect(stackRoutes(undefined)).toEqual([]);
});

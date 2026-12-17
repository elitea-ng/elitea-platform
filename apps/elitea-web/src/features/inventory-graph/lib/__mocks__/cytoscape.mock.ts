/**
 * Replaces Cytoscape and its fcose layout with the recorder in
 * `__tests__/fakeCytoscape.ts`, at the library boundary, so the canvas and
 * its loader are tested without a canvas jsdom does not have (R-M1:
 * `vi.mock` lives only under `__mocks__/`).
 *
 * Import this module BEFORE the module under test. `cytoscapeDouble` records
 * every instance created and every extension registered, and can make the
 * next registration or the next creation fail.
 */
import { vi } from 'vitest';

import type { FakeCore } from '../../__tests__/fakeCytoscape';

/**
 * A plain object, not `vi.hoisted`: an export cannot be hoisted. The mock
 * factories below read it only when Cytoscape is imported, which the loader
 * does lazily, long after this module has run.
 */
export const cytoscapeDouble = {
  created: [] as FakeCore[],
  registered: [] as unknown[],
  failNextUse: false,
  failCreate: false,
  /** Layouts of the next instances end inside `run()`, as a non-animated layout does. */
  settleOnRun: false,
  reset(): void {
    this.created.length = 0;
    this.registered.length = 0;
    this.failNextUse = false;
    this.failCreate = false;
    this.settleOnRun = false;
  },
};

vi.mock('cytoscape', async () => {
  const { FakeCore: Core } = await import('../../__tests__/fakeCytoscape');
  const factory = (): unknown => {
    if (cytoscapeDouble.failCreate) throw new Error('cytoscape could not start');
    const core = new Core();
    core.settleOnRun = cytoscapeDouble.settleOnRun;
    cytoscapeDouble.created.push(core);
    return core;
  };
  return {
    default: Object.assign(factory, {
      use: (extension: unknown) => {
        if (cytoscapeDouble.failNextUse) {
          cytoscapeDouble.failNextUse = false;
          throw new Error('register failed');
        }
        cytoscapeDouble.registered.push(extension);
      },
    }),
  };
});
vi.mock('cytoscape-fcose', () => ({ default: 'fcose-extension' }));
